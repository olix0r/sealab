package runner

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

const startForegroundPath = "/" + WriteService + "/StartForeground"

// piped is a manager that keeps a copy of each descriptor that a unit has as
// a standard stream, as systemd keeps one, and whose task's unit ends when the
// test says so.
type piped struct {
	*fakeManager
	mu sync.Mutex
	// in is the copy of the unit's end for reading, out and log the copies of
	// the ends for writing.
	in, out, log *os.File
	// end is the state that the task's unit has: "" while it runs.
	end atomic.Value
	// onList, when set, runs once, at the next List, before List answers.
	onList atomic.Pointer[func()]
}

func dupFile(f *os.File) (*os.File, error) {
	if f == nil {
		return nil, nil
	}
	fd, err := syscall.Dup(int(f.Fd()))
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "the unit's copy"), nil
}

func (p *piped) Start(ctx context.Context, unit, slice, description string, cmd Command) error {
	var err [3]error
	p.mu.Lock()
	p.in, err[0] = dupFile(cmd.Stdin)
	p.out, err[1] = dupFile(cmd.Stdout)
	p.log, err[2] = dupFile(cmd.Stderr)
	p.mu.Unlock()
	if e := errors.Join(err[:]...); e != nil {
		return e
	}
	return p.fakeManager.Start(ctx, unit, slice, description, cmd)
}

func (p *piped) List(ctx context.Context, patterns ...string) ([]Unit, error) {
	if f := p.onList.Swap(nil); f != nil {
		(*f)()
	}
	units, err := p.fakeManager.List(ctx, patterns...)
	for i := range units {
		if s, _ := p.end.Load().(string); s != "" && strings.HasSuffix(units[i].Name, serviceSuffix) {
			units[i].Active = s
		}
	}
	return units, err
}

// StopServices records the stem under mu, because the handler calls it from
// its own goroutine while the test reads ended.
func (p *piped) StopServices(ctx context.Context, stem string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.fakeManager.StopServices(ctx, stem)
}

func (p *piped) stopped() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.ended...)
}

func (p *piped) unitCopy() *os.File {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.out
}

func (p *piped) unitLog() *os.File {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.log
}

func (p *piped) unitIn() *os.File {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.in
}

func foregroundRunner(t *testing.T) (*Runner, *piped, string) {
	t.Helper()
	return foregroundRunnerWithLimit(t, 0)
}

// foregroundRunnerWithLimit is foregroundRunner with an output limit; 0 is the
// default.
func foregroundRunnerWithLimit(t *testing.T, limit int64) (*Runner, *piped, string) {
	t.Helper()
	m := &piped{fakeManager: newFake()}
	realms, out := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(realms, "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := &Runner{Manager: m, Podman: "/usr/bin/podman", Realms: realms, Output: out, OutputLimit: limit}
	// The cleanup runs after the server closes and before the directories go: a
	// handler that the close cut still stops its task, and the stop writes in Output.
	var handlers sync.WaitGroup
	t.Cleanup(handlers.Wait)
	h := service.Handler(r.Services()...)
	return r, m, servicetest.Listen(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		handlers.Add(1)
		defer handlers.Done()
		h.ServeHTTP(w, req)
	}))
}

const startLine = `{"id":"a","image":"localhost/client:dev"}`

// startForeground calls with the first line alone, and no input.
func startForeground(t *testing.T, sock string) *http.Response {
	t.Helper()
	return servicetest.Post(t, sock, "/", startForegroundPath, strings.NewReader(startLine))
}

// startWithBody calls with a body that the test feeds, and returns the end of
// the body that the test writes.
func startWithBody(t *testing.T, sock string) (*http.Response, *io.PipeWriter) {
	t.Helper()
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	go io.WriteString(pw, startLine+"\n")
	return servicetest.Post(t, sock, "/", startForegroundPath, pr), pw
}

// frame reads the next frame of the answer.
func frame(t *testing.T, resp *http.Response) (byte, string) {
	t.Helper()
	kind, payload, err := service.ReadFrame(resp.Body)
	if err != nil {
		t.Fatalf("the next frame: %v", err)
	}
	return kind, string(payload)
}

// wantFrame reads the next frame, and wants it to be this one.
func wantFrame(t *testing.T, resp *http.Response, kind byte, payload string) {
	t.Helper()
	if k, p := frame(t, resp); k != kind || p != payload {
		t.Fatalf("frame of kind %d with %q, want kind %d with %q", k, p, kind, payload)
	}
}

// wantEnd reads the end of an answer that ended in order: an empty output
// frame, an empty log frame, and then no other frame.
func wantEnd(t *testing.T, resp *http.Response) {
	t.Helper()
	wantFrame(t, resp, service.FrameOutput, "")
	wantFrame(t, resp, service.FrameLog, "")
	if k, p, err := service.ReadFrame(resp.Body); err != io.EOF {
		t.Fatalf("after the empty frames: kind %d, %q, %v; want a clean end", k, p, err)
	}
}

// A byte that the unit writes reaches the answer as it comes, and the answer
// ends in order when the unit has ended, also while systemd's copy of each
// pipe stays open: a failed unit stays loaded.
func TestStartForegroundAnswersWhatTheUnitWritesAndEndsWithTheUnit(t *testing.T) {
	for _, end := range []string{"inactive", "failed"} {
		t.Run(end, func(t *testing.T) {
			_, m, sock := foregroundRunner(t)
			resp := startForeground(t, sock)
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/octet-stream" {
				t.Fatalf("answer %d, headers %v", resp.StatusCode, resp.Header)
			}
			c := m.unitCopy()
			defer c.Close()
			for _, part := range []string{"one\n", "two\n"} {
				if _, err := c.WriteString(part); err != nil {
					t.Fatal(err)
				}
				wantFrame(t, resp, service.FrameOutput, part)
			}
			c.WriteString("last\n")
			m.end.Store(end)
			wantFrame(t, resp, service.FrameOutput, "last\n")
			wantEnd(t, resp)
		})
	}
}

// The unit's output and its log come in frames of their own kinds.
func TestStartForegroundSendsOutputAndLogInFramesOfTheirOwn(t *testing.T) {
	_, m, sock := foregroundRunner(t)
	resp := startForeground(t, sock)
	defer resp.Body.Close()
	m.unitLog().WriteString("warning\n")
	wantFrame(t, resp, service.FrameLog, "warning\n")
	m.unitCopy().WriteString("data\n")
	wantFrame(t, resp, service.FrameOutput, "data\n")
}

// The Runner keeps the output as for Start: Get counts it, and Output of
// stdout gives it.
func TestStartForegroundKeepsTheStandardOutputItSends(t *testing.T) {
	r, m, sock := foregroundRunner(t)
	resp := startForeground(t, sock)
	defer resp.Body.Close()
	m.unitCopy().WriteString("data\n")
	wantFrame(t, resp, service.FrameOutput, "data\n")
	h := service.Handler(r.Services()...)
	var task Task
	callAs(t, h, "/", "/"+ReadService+"/Get", `{"id":"a"}`, &task)
	if task.OutputKept != 5 || task.OutputDropped != 0 {
		t.Fatalf("output_kept %d, output_dropped %d, want 5 and 0", task.OutputKept, task.OutputDropped)
	}
	if code, _, body := outputOf(t, h, "/", "a"); code != http.StatusOK || string(body) != "data\n" {
		t.Fatalf("Output of stdout gave %d %q, want 200 and the bytes sent", code, body)
	}
}

// The limit binds an attached task as it binds any task.
func TestStartForegroundDropsTheOutputPastTheLimit(t *testing.T) {
	r, m, sock := foregroundRunnerWithLimit(t, 4)
	resp := startForeground(t, sock)
	defer resp.Body.Close()
	m.unitCopy().WriteString("data\n")
	wantFrame(t, resp, service.FrameOutput, "data\n")
	var task Task
	callAs(t, service.Handler(r.Services()...), "/", "/"+ReadService+"/Get", `{"id":"a"}`, &task)
	if task.OutputKept != 4 || task.OutputDropped != 1 {
		t.Fatalf("output_kept %d, output_dropped %d, want 4 and 1", task.OutputKept, task.OutputDropped)
	}
}

// The Runner writes each part of the log to the task's logger before it sends
// the part's frame, so the journal holds what the caller has seen. The task's
// own standard error is the handler's pipe, and not the logger's.
func TestStartForegroundWritesTheLogToTheLoggerAsForAnyTask(t *testing.T) {
	_, m, sock := foregroundRunner(t)
	resp := startForeground(t, sock)
	defer resp.Body.Close()
	input := m.loggers["sealab-log-a.service"].input
	for _, part := range []string{"one\n", "two\n"} {
		m.unitLog().WriteString(part)
		wantFrame(t, resp, service.FrameLog, part)
		got := make([]byte, len(part))
		if _, err := io.ReadFull(input, got); err != nil || string(got) != part {
			t.Fatalf("the logger's input gave %q and %v, want %q", got, err, part)
		}
	}
}

// The logger's pipe ends when the answer ends and the task's unit is over: the
// Runner closes its end of writing when the handler returns.
func TestStartForegroundClosesTheLoggersPipeWhenTheAnswerEnds(t *testing.T) {
	_, m, sock := foregroundRunner(t)
	resp := startForeground(t, sock)
	defer resp.Body.Close()
	m.unitCopy().Close()
	m.unitLog().Close()
	m.end.Store("inactive")
	wantEnd(t, resp)
	rest, err := io.ReadAll(m.loggers["sealab-log-a.service"].input)
	if err != nil || len(rest) != 0 {
		t.Fatalf("the logger's input gave %q and %v, want EOF at once", rest, err)
	}
}

// A start that fails answers its error, and no pipe stays open.
func TestStartForegroundAnswersTheErrorOfAStartThatFails(t *testing.T) {
	_, m, sock := foregroundRunner(t)
	m.add("/a", "sealab task", "active")
	resp := startForeground(t, sock)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), service.AlreadyExists) {
		t.Fatalf("answer %d %s, want already_exists", resp.StatusCode, body)
	}
	if m.unitCopy() != nil {
		t.Fatal("the failed start reached the manager")
	}
}

// A caller that goes closes the Runner's end of each pipe of output, so the
// unit's next write fails with EPIPE.
func TestStartForegroundMakesAWriteFailWhenTheCallerGoes(t *testing.T) {
	_, m, sock := foregroundRunner(t)
	resp := startForeground(t, sock)
	for name, c := range map[string]*os.File{"output": m.unitCopy(), "log": m.unitLog()} {
		defer c.Close()
		c.WriteString("x")
		if name == "output" {
			wantFrame(t, resp, service.FrameOutput, "x")
		} else {
			wantFrame(t, resp, service.FrameLog, "x")
		}
	}
	resp.Body.Close()
	for name, c := range map[string]*os.File{"output": m.unitCopy(), "log": m.unitLog()} {
		deadline := time.Now().Add(5 * time.Second)
		for {
			_, err := c.WriteString("y")
			if errors.Is(err, syscall.EPIPE) {
				break
			}
			if err != nil || time.Now().After(deadline) {
				t.Fatalf("a write to the %s after the caller went: %v, want EPIPE", name, err)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

// The caller closes the answer while the task runs: the Runner stops the task.
func TestStartForegroundStopsTheTaskWhenTheCallerGoes(t *testing.T) {
	_, m, sock := foregroundRunner(t)
	resp := startForeground(t, sock)
	c := m.unitCopy()
	defer c.Close()
	c.WriteString("x")
	wantFrame(t, resp, service.FrameOutput, "x")
	resp.Body.Close()
	deadline := time.Now().Add(5 * time.Second)
	for len(m.stopped()) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the Runner did not stop the task after the caller went")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := m.stopped(); len(got) != 1 || !strings.HasSuffix(got[0], "-a") {
		t.Fatalf("stopped %v, want the stem of the task a", got)
	}
}

// An answer that ends in order stops no task, even when the task runs on.
func TestStartForegroundDoesNotStopTheTaskWhenTheAnswerEndsInOrder(t *testing.T) {
	_, m, sock := foregroundRunner(t)
	resp := startForeground(t, sock)
	defer resp.Body.Close()
	m.unitCopy().Close()
	m.unitLog().Close()
	wantEnd(t, resp)
	resp.Body.Close()
	time.Sleep(200 * time.Millisecond)
	if got := m.stopped(); len(got) != 0 {
		t.Fatalf("stopped %v after an answer that ended in order", got)
	}
}

// A Runner that closes cuts the answer and leaves the task to the Linker.
func TestStartForegroundDoesNotStopTheTaskWhenTheRunnerCloses(t *testing.T) {
	r, m, sock := foregroundRunner(t)
	resp := startForeground(t, sock)
	defer resp.Body.Close()
	c := m.unitCopy()
	defer c.Close()
	c.WriteString("x")
	wantFrame(t, resp, service.FrameOutput, "x")
	r.Close()
	if _, _, err := service.ReadFrame(resp.Body); err == nil {
		t.Fatal("a frame came after the Runner closed")
	}
	time.Sleep(200 * time.Millisecond)
	if got := m.stopped(); len(got) != 0 {
		t.Fatalf("stopped %v after the Runner closed", got)
	}
}

// The task writes its last bytes, and ends, after a read of the answer ended
// at its deadline and before the Runner asked for the task's state. The answer
// holds those bytes and ends in order.
func TestStartForegroundSendsTheBytesThatComeBeforeTheStateIsKnown(t *testing.T) {
	_, m, sock := foregroundRunner(t)
	resp := startForeground(t, sock)
	defer resp.Body.Close()
	c := m.unitCopy()
	defer c.Close()
	last := func() {
		c.WriteString("last\n")
		m.end.Store("inactive")
	}
	m.onList.Store(&last)
	wantFrame(t, resp, service.FrameOutput, "last\n")
	wantEnd(t, resp)
}

// When every copy of the end of writing of each pipe closes while the task
// runs, the answer ends in order at EOF.
func TestStartForegroundEndsAtEOFWhenNoWriterIsLeft(t *testing.T) {
	_, m, sock := foregroundRunner(t)
	resp := startForeground(t, sock)
	defer resp.Body.Close()
	c := m.unitCopy()
	c.WriteString("data\n")
	c.Close()
	m.unitLog().Close()
	wantFrame(t, resp, service.FrameOutput, "data\n")
	wantEnd(t, resp)
}

// The bytes of the body after the first line reach the unit's input, and the
// end of the body is the end of the input.
func TestStartForegroundSendsTheRestOfTheBodyToTheInputAndItsEndAsEOF(t *testing.T) {
	_, m, sock := foregroundRunner(t)
	resp, body := startWithBody(t, sock)
	defer resp.Body.Close()
	in := m.unitIn()
	defer in.Close()
	go io.WriteString(body, "first\nsecond")
	got := make([]byte, len("first\nsecond"))
	if _, err := io.ReadFull(in, got); err != nil || string(got) != "first\nsecond" {
		t.Fatalf("the unit read %q, %v", got, err)
	}
	body.Close()
	if rest, err := io.ReadAll(in); err != nil || len(rest) != 0 {
		t.Fatalf("after the end of the body the unit read %q, %v; want an end of input", rest, err)
	}
}

// A body with no newline is the first line alone, and the task's input is empty.
func TestStartForegroundTakesABodyWithoutNewlineAsTheFirstLine(t *testing.T) {
	_, m, sock := foregroundRunner(t)
	resp := startForeground(t, sock)
	defer resp.Body.Close()
	if rest, err := io.ReadAll(m.unitIn()); err != nil || len(rest) != 0 {
		t.Fatalf("the unit read %q, %v; want an end of input", rest, err)
	}
}

// The answer is the frames of the output and the log, ends with an empty
// output frame and an empty log frame, and holds no other frame.
func TestStartForegroundEndsWithTheTwoEmptyFramesAndNoOther(t *testing.T) {
	_, m, sock := foregroundRunner(t)
	resp := startForeground(t, sock)
	defer resp.Body.Close()
	m.unitCopy().WriteString("a")
	m.unitLog().WriteString("b")
	m.end.Store("inactive")
	var kinds []byte
	for {
		kind, payload, err := service.ReadFrame(resp.Body)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if kind == service.FrameStatus || kind == service.FrameError || kind == service.FrameAlive {
			t.Fatalf("the answer holds a frame of kind %d with %q", kind, payload)
		}
		if len(payload) == 0 {
			kinds = append(kinds, kind)
		}
	}
	if !bytes.Equal(kinds, []byte{service.FrameOutput, service.FrameLog}) {
		t.Fatalf("the empty frames are of kinds %v, want output and log", kinds)
	}
}

// A quiet task gets an alive frame when the Runner wrote no frame for aliveEvery.
func TestStartForegroundWritesAnAliveFrameWhenItWroteNoFrame(t *testing.T) {
	was := aliveEvery
	aliveEvery = 50 * time.Millisecond
	t.Cleanup(func() { aliveEvery = was })
	// The Runner reads aliveEvery when a call starts, so the server starts
	// after the change and the test ends after a use of the manager.
	_, m, sock := foregroundRunner(t)
	resp := startForeground(t, sock)
	defer resp.Body.Close()
	wantFrame(t, resp, service.FrameAlive, "")
	m.unitCopy().WriteString("x")
	wantFrame(t, resp, service.FrameOutput, "x")
}

// A body that breaks cuts the answer: the caller sees no clean end.
func TestStartForegroundIsCutWhenTheBodyBreaks(t *testing.T) {
	_, _, sock := foregroundRunner(t)
	resp, body := startWithBody(t, sock)
	defer resp.Body.Close()
	body.CloseWithError(errors.New("the caller broke"))
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("the answer ended clean after the body broke")
	}
}

// A task that ends while the body stays open ends the answer, and the handler
// returns: it ends the copy of the input, and the unit then reads its end.
func TestStartForegroundEndsWhenTheTaskEndsWhileTheBodyIsOpen(t *testing.T) {
	_, m, sock := foregroundRunner(t)
	resp, _ := startWithBody(t, sock)
	defer resp.Body.Close()
	in := m.unitIn()
	defer in.Close()
	m.end.Store("inactive")
	wantEnd(t, resp)
	done := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(in)
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the handler returned and the input pipe stays open")
	}
}

// A task of StartForeground has no serve directory: the call refuses serve.
// The call comes from a parent with a serve directory, and the task has one,
// so that only startForeground refuses it.
func TestStartForegroundRefusesServe(t *testing.T) {
	r, m, sock := foregroundRunner(t)
	if err := os.Mkdir(filepath.Join(r.Realms, "p"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"p", "a"} {
		if err := os.Mkdir(filepath.Join(r.Realms, id, "serve"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	resp := servicetest.Post(t, sock, "/p", startForegroundPath, strings.NewReader(`{"id":"a","image":"localhost/client:dev","serve":true}`))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d, want %d", resp.StatusCode, http.StatusBadRequest)
	}
	if len(m.started) != 0 {
		t.Errorf("a unit started: %v", m.started)
	}
}
