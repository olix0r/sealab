package runner

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// maxStartBody bounds the body of StartForeground, as service.Typed bounds the
// body of Start.
const maxStartBody = 1 << 20

// aliveEvery is the time after which the answer of StartForeground gets an
// alive frame when the Runner wrote no frame. It is a variable so that a test
// can lower it.
var aliveEvery = time.Minute

// startForeground serves StartForeground: it starts the task that the first
// line of the body describes, with a pipe for each of the task's standard
// streams, sends the rest of the body to the task's input, and answers with
// frames of what the task writes to its output and its log. The Runner keeps the
// output, as for Start.
//
// The answer ends in order when every pipe reads EOF, and when the task has
// ended and no pipe holds a byte. It does not wait for EOF alone: a failed unit
// stays loaded until a Stop resets it, so systemd's copy of each pipe's end
// stays open. The Runner stops the task when the answer ends before the task
// does, unless the Runner is closing or the answer ends in order. The Linker stops it too, and the second
// stop finds the task stopped. When the Runner closes, the Linker's stop after
// the cut stops the task.
func (r *Runner) startForeground(w http.ResponseWriter, req *http.Request) {
	scope, err := service.Scope(req.Context())
	if err != nil {
		service.WriteError(w, err)
		return
	}
	every := aliveEvery
	br := bufio.NewReader(req.Body)
	line, err := readLine(br)
	if err != nil {
		service.WriteError(w, err)
		return
	}
	var in StartInput
	if err := service.Decode(line, &in); err != nil {
		service.WriteError(w, service.Errorf(service.InvalidArgument, "the body must be one JSON object, the input of Start: %v", err))
		return
	}
	if in.Serve {
		service.WriteError(w, service.Errorf(service.InvalidArgument, "StartForeground takes no serve: a task with a serve directory is a daemon's"))
		return
	}
	// Index 0 is the task's input, 1 its output, 2 its log. The unit's end
	// of each pipe is closed after start, because systemd keeps a copy of
	// its own, as Systemd.Start says.
	reads, writes, err := pipes(3)
	if err != nil {
		service.WriteError(w, err)
		return
	}
	inW, outR, logR := writes[0], reads[1], reads[2]
	// Whatever ends the handler closes the Runner's end of each pipe of the
	// task's output, so that the next write of the task fails with EPIPE.
	defer outR.Close()
	defer logR.Close()
	_, logW, kept, err := r.start(req.Context(), in, reads[0], writes[1], writes[2])
	reads[0].Close()
	writes[1].Close()
	writes[2].Close()
	if err != nil {
		inW.Close()
		service.WriteError(w, err)
		return
	}
	// An answer that ends in any way but in order leaves the task running
	// with pipes that fail its writes. A closing Runner leaves the stop to
	// the Linker.
	inOrder := false
	defer func() {
		select {
		case <-r.ev().done:
			return
		default:
		}
		if inOrder {
			return
		}
		if _, err := r.stop(context.WithoutCancel(req.Context()), idInput{ID: in.ID}); err != nil && r.Log != nil {
			r.Log.Warn("the task is not stopped after its answer ended", slog.String("task", in.ID), slog.Any("error", err))
		}
	}()
	// The Runner writes the log to the task's logger, which copies it to the
	// journal: the logger's pipe is not the unit's standard error, which is
	// the handler's own pipe. The logger ends when this end closes and the
	// task's unit has ended.
	defer logW.Close()
	// The file of the task's standard output is the result, as for Start. It
	// is nil when the Runner has no output directory.
	if kept != nil {
		defer kept.Close()
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	rc := http.NewResponseController(w)
	rc.Flush()
	// The copy of the input ends before the handler returns, and after the
	// stop of letGoOfWrite below: a read that fails ends the request's
	// context, and the last frames still need their write. A write that
	// waits ends by a deadline in the past: systemd keeps a copy of the pipe's
	// end of reading, so the write does not fail by itself. A read of the
	// body that waits ends by a deadline too.
	broke := make(chan struct{})
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		defer inW.Close()
		if _, err := io.Copy(inW, br); err != nil && !errors.Is(err, syscall.EPIPE) && !errors.Is(err, os.ErrDeadlineExceeded) {
			close(broke)
		}
	}()
	defer func() {
		inW.SetWriteDeadline(time.Now())
		rc.SetReadDeadline(time.Now())
		<-copied
	}()

	// The stop of the Runner ends the answer, as the end of its caller does.
	ctx, stop := r.ev().bind(req.Context())
	defer stop()
	defer letGoOfWrite(ctx, w)()
	// A logger that is stopped takes no byte, and a write to it waits.
	defer context.AfterFunc(ctx, func() { logW.SetWriteDeadline(time.Now()) })()

	chunks := make(chan chunk)
	quit := make(chan struct{})
	defer close(quit)
	var pumps sync.WaitGroup
	for _, p := range []struct {
		f    *os.File
		kind byte
	}{{outR, service.FrameOutput}, {logR, service.FrameLog}} {
		pumps.Add(1)
		go func() {
			defer pumps.Done()
			r.pump(ctx, scope, in.ID, p.f, p.kind, chunks, quit)
		}()
	}
	go func() {
		pumps.Wait()
		close(chunks)
	}()

	// One goroutine, this one, writes the frames, so they keep one order.
	send := func(kind byte, payload []byte) {
		if err := service.WriteFrame(w, kind, payload); err != nil || rc.Flush() != nil {
			panic(http.ErrAbortHandler)
		}
	}
	alive := time.NewTimer(every)
	defer alive.Stop()
	for {
		select {
		case c, ok := <-chunks:
			if !ok {
				send(service.FrameOutput, nil)
				send(service.FrameLog, nil)
				inOrder = true
				return
			}
			if c.err != nil {
				panic(http.ErrAbortHandler)
			}
			// The log goes to the logger before its frame is sent, so that
			// the journal holds what the caller has seen.
			// The output goes to its file before its frame is sent, so
			// that the result holds what the caller has seen.
			if c.kind == service.FrameLog {
				if _, err := logW.Write(c.data); err != nil {
					panic(http.ErrAbortHandler)
				}
			} else if kept != nil {
				if _, err := kept.Write(c.data); err != nil {
					panic(http.ErrAbortHandler)
				}
			}
			send(c.kind, c.data)
		case <-alive.C:
			send(service.FrameAlive, nil)
		case <-broke:
			panic(http.ErrAbortHandler)
		case <-ctx.Done():
			panic(http.ErrAbortHandler)
		}
		alive.Reset(every)
	}
}

// chunk is a part of a pipe's bytes, or the error that ended the read of it.
type chunk struct {
	kind byte
	data []byte
	err  error
}

// pump reads f and sends its bytes as chunks of kind until it has read the
// end: EOF, or the end of the task and a read that gives no byte. The read has
// a deadline that has not passed until then, because a read whose deadline
// has passed reads nothing. A chunk that nobody takes before quit closes is
// dropped.
func (r *Runner) pump(ctx context.Context, scope service.RealmPath, id string, f *os.File, kind byte, chunks chan<- chunk, quit <-chan struct{}) {
	give := func(c chunk) bool {
		select {
		case chunks <- c:
			return true
		case <-quit:
			return false
		}
	}
	buf := make([]byte, outputChunk)
	// over says that the task has ended, so that it has no writer left.
	over := false
	for {
		f.SetReadDeadline(time.Now().Add(followPoll))
		n, err := f.Read(buf)
		if n > 0 && !give(chunk{kind: kind, data: append([]byte(nil), buf[:n]...)}) {
			return
		}
		switch {
		case err == nil:
		case errors.Is(err, io.EOF):
			return
		case errors.Is(err, os.ErrDeadlineExceeded):
			if over {
				return
			}
			if over, err = r.taskEnded(ctx, scope, id); err != nil {
				give(chunk{err: err})
				return
			}
		default:
			give(chunk{err: err})
			return
		}
	}
}

// readLine reads the first line of the body: the bytes up to the first
// newline, or to the end of the body. It is at most maxStartBody bytes.
func readLine(br *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		b, err := br.ReadByte()
		switch {
		case errors.Is(err, io.EOF):
			return line, nil
		case err != nil:
			return nil, service.Errorf(service.InvalidArgument, "the body cannot be read: %v", err)
		case b == '\n':
			return line, nil
		}
		if len(line) == maxStartBody {
			return nil, service.Errorf(service.InvalidArgument, "the body is larger than %d bytes", maxStartBody)
		}
		line = append(line, b)
	}
}

// pipes makes n pipes, and closes every end when one fails.
func pipes(n int) (reads, writes []*os.File, err error) {
	for range n {
		pr, pw, perr := os.Pipe()
		if perr != nil {
			for _, f := range append(reads, writes...) {
				f.Close()
			}
			return nil, nil, perr
		}
		reads, writes = append(reads, pr), append(writes, pw)
	}
	return reads, writes, nil
}
