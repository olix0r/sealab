package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// The log of a task, and the facts of its tethers, are each a file that
// "sealab-tether log" appends to. The size of the file is the count of the
// bytes that it took. The command frees whole blocks before the last LogKeep
// bytes, so the kept bytes stand at their own places, and SEEK_DATA finds the
// first of them. To read the bytes, the Runner needs the file alone: its path,
// its size and its first kept byte. A follow also asks systemd for the
// logger's unit, to learn whether the log can still grow.

const (
	// LogKeep is the number of bytes of each log that its logger keeps.
	LogKeep = 16 << 20
	// The suffixes of the files of the logs beside the result <id>. Each has a
	// ".", which no id has, so no pass takes such a file for a result.
	logSuffix   = ".log"
	factsSuffix = ".facts"
)

// logGrace bounds how long a follow waits for a logger's unit after its first
// look that finds the task ended. It is a variable so that a test can lower it.
var logGrace = 5 * time.Second

// readLog reads a part of the file of a log. A test replaces it to free blocks
// while the Runner reads.
var readLog = (*os.File).ReadAt

// checkLogsScript runs "sealab-tether log --check", with the program as its
// first argument and the directory as its second. Ask gives no exit status and
// no standard error, so the script prints what CheckLogs reads: "ok", or the
// status and then what the program or the shell said, on either stream.
const checkLogsScript = `said=$("$1" log --check "$2" 2>&1)
status=$?
[ "$status" -eq 0 ] || { printf '%s\n%s\n' "$status" "$said"; exit 0; }
echo ok`

// CheckLogs asks sealab-tether, in one unit of the host, whether the output
// directory can hold the logs. The command runner does so once, before it
// serves, so that a broken install shows before the first task.
func (r *Runner) CheckLogs(ctx context.Context) error {
	argv := []string{"/bin/sh", "-c", checkLogsScript, "sh", r.SealabTether, r.Output}
	out, err := r.Manager.Ask(ctx, r.names.once("check"), argv)
	if err != nil {
		return fmt.Errorf("the check of the logs cannot run: %w", err)
	}
	status, said, _ := strings.Cut(string(out), "\n")
	switch status {
	case "ok":
		return nil
	case "":
		return fmt.Errorf("the check of the logs gave no answer: the Runner's journal has what %s said", r.SealabTether)
	}
	return fmt.Errorf("%s log --check %s failed with status %s: %s", r.SealabTether, r.Output, status, strings.TrimSpace(said))
}

// logPath returns the file of one log of the task id: its standard error, or
// the facts of its tethers for StreamTether.
func (o *outputs) logPath(id, stream string) (string, bool) {
	if o.logs == "" || !service.ValidID(id) {
		return "", false
	}
	suffix := logSuffix
	if stream == StreamTether {
		suffix = factsSuffix
	}
	return filepath.Join(o.logs, id+suffix), true
}

// logNames returns the paths of the files of the logs of the task id.
func (o *outputs) logNames(id string) []string {
	var names []string
	for _, stream := range []string{StreamStderr, StreamTether} {
		if p, ok := o.logPath(id, stream); ok {
			names = append(names, p)
		}
	}
	return names
}

// startLogger starts the unit that appends input to one log of the task id, in
// slice. systemd keeps the unit of a task that failed until the task's removal,
// with its copy of the pipe, so the task's logger stays until then: one process,
// and a second one for a task with tethers, which count in the bound on the
// processes of the task's realm.
func (r *Runner) startLogger(ctx context.Context, unit, slice, id, stream string, input *os.File) error {
	path, _ := r.outputs().logPath(id, stream)
	argv := []string{r.SealabTether, "log", "--keep", strconv.Itoa(LogKeep), path}
	return r.Manager.StartLogger(ctx, unit, slice, argv, input)
}

// logFile is one log of a task.
type logFile struct {
	// unit is the logger that writes the file at path. path is "" for a
	// Runner with no directory.
	unit, path string
	// head is a first line of the file that is no part of the log, or "".
	head string
}

// logOf returns the log of the task id that the stream names: the standard
// error of its processes, or the facts of its tethers. sealab-tether says the
// line "ready" first, which is no fact.
func (r *Runner) logOf(id, stream string) logFile {
	l := logFile{unit: r.names.logger(id)}
	l.path, _ = r.outputs().logPath(id, stream)
	if stream == StreamTether {
		l.unit, l.head = r.names.tetherLogger(id), "ready\n"
	}
	return l
}

// openLog opens the file of l for the task of a. It returns nil for a log with
// no file yet, and for a task whose files are gone: the path may then name the
// log of a later task of the id.
func (a *answer) openLog(l logFile) (*os.File, error) {
	if l.path == "" {
		return nil, nil
	}
	f, err := openFile(l.path, os.O_RDONLY)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err == nil && !a.current() {
		f.Close()
		return nil, nil
	}
	return f, err
}

// firstKept returns the offset of the first byte of f that is in no hole, and
// the size of a file that holds no such byte.
func firstKept(f *os.File) (int64, error) {
	at, err := syscall.Seek(int(f.Fd()), 0, seekData)
	if errors.Is(err, syscall.ENXIO) {
		info, err := f.Stat()
		if err != nil {
			return 0, err
		}
		return info.Size(), nil
	}
	return at, err
}

// begin returns the offset of the first byte of the log in f, of the size
// given: after head when the file starts with it. A file that holds only a
// part of head has no byte of the log yet.
func (l logFile) begin(f *os.File, size int64) (int64, error) {
	b := make([]byte, min(size, int64(len(l.head))))
	n, err := f.ReadAt(b, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	if string(b[:n]) != l.head[:n] {
		return 0, nil
	}
	return int64(n), nil
}

// tail returns the end of the log in f: the bytes from the first kept byte to
// the size, at most limit, and the offset after them. When bytes of the log are
// before them, they start at the first line that begins among them; a line that
// is longer than all of them shows its end. When lines is above 0, they are at
// most that many last lines.
func (l logFile) tail(f *os.File, limit, lines int64) ([]byte, int64, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	size := info.Size()
	begin, err := l.begin(f, size)
	if err != nil {
		return nil, 0, err
	}
	first, err := firstKept(f)
	if err != nil {
		return nil, 0, err
	}
	kept := max(first, begin)
	from := max(kept, size-limit)
	if from >= size {
		return nil, size, nil
	}
	cut := from > begin
	// The byte before from, when it is kept, tells whether a line begins at
	// from.
	read, extra := from, from > kept
	if extra {
		read--
	}
	b := make([]byte, size-read)
	n, err := readLog(f, b, read)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, 0, err
	}
	b, end := b[:n], read+int64(n)
	// A block that was freed during the read reads as zeros.
	if first, err = firstKept(f); err != nil {
		return nil, 0, err
	}
	if first > read {
		b = b[min(first-read, int64(len(b))):]
		cut, extra = true, false
	}
	if cut {
		if i := bytes.IndexByte(b, '\n'); i >= 0 && i+1 < len(b) {
			b = b[i+1:]
		} else if extra && len(b) > 0 {
			b = b[1:]
		}
	}
	if lines > 0 {
		b = lastLines(b, lines)
	}
	return b, end, nil
}

// lastLines returns the last n lines of b. A last line with no newline counts
// as one.
func lastLines(b []byte, n int64) []byte {
	end := len(bytes.TrimSuffix(b, []byte("\n")))
	for ; n > 0; n-- {
		if end = bytes.LastIndexByte(b[:end], '\n'); end < 0 {
			return b
		}
	}
	return b[end+1:]
}

// logGrows returns the one question that a follow of a log asks: whether the
// log that the logger unit writes can still grow. It can until the task has
// ended and the unit no longer runs. systemd can keep the pipe of a task whose
// unit failed, and the logger then stays. So the log counts as whole also
// logGrace after the first call that finds the task ended, which can be long
// after the task's end.
func (r *Runner) logGrows(ctx context.Context, end *ending, unit string) func() (bool, error) {
	var since time.Time
	return func() (bool, error) {
		ended, err := end.ended()
		if err != nil || !ended {
			return true, err
		}
		if since.IsZero() {
			since = time.Now()
		}
		units, err := r.Manager.List(ctx, unit)
		if err != nil {
			return false, err
		}
		for _, u := range units {
			if u.Active != "inactive" && u.Active != "failed" {
				return time.Since(since) < logGrace, nil
			}
		}
		return false, nil
	}
}

// followLog writes to w each byte of the log from off, as the file grows, until
// grows says that it cannot, or ctx ends. f is the open file, or nil while the
// log has none; followLog closes it. A follow whose offset is below the first
// kept byte jumps to it.
func (a *answer) followLog(ctx context.Context, w http.ResponseWriter, l logFile, f *os.File, off int64, grows func() (bool, error)) error {
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	buf := make([]byte, outputChunk)
	over := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if f == nil {
			var err error
			if f, err = a.openLog(l); err != nil {
				return err
			}
		}
		if f != nil {
			info, err := f.Stat()
			if err != nil {
				return err
			}
			size := info.Size()
			begin, err := l.begin(f, size)
			if err != nil {
				return err
			}
			if off = max(off, begin); off < size {
				n, err := readLog(f, buf[:min(int64(len(buf)), size-off)], off)
				if err != nil && !errors.Is(err, io.EOF) {
					return err
				}
				// What was freed during the read reads as zeros: drop it.
				first, err := firstKept(f)
				if err != nil {
					return err
				}
				b := buf[:n]
				if first > off {
					b = b[min(first-off, int64(n)):]
					off = first
				}
				if len(b) > 0 {
					if _, err := w.Write(b); err != nil {
						return err
					}
					http.NewResponseController(w).Flush()
					off += int64(len(b))
				}
				continue
			}
		}
		// grows said that the log was whole before this last look.
		if over {
			return nil
		}
		more, err := grows()
		if err != nil {
			return err
		}
		if over = !more; over {
			continue
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(followPoll):
		}
	}
}
