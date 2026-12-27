package linker

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// runCall posts body to Run on the task's socket, on HTTP/2,
// and returns the head of the answer, so that a test reads the frames by part.
func runCall(t *testing.T, socket string, body io.Reader) *http.Response {
	t.Helper()
	resp, err := clientH2(socket).Post("http://sealab"+taskSvc+"/Run", "application/octet-stream", body)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// runPipe is runCall with a body that the test feeds: the first
// line is sent, and the test writes the rest.
func runPipe(t *testing.T, socket, line string) (*http.Response, *io.PipeWriter) {
	t.Helper()
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	go io.WriteString(pw, line+"\n")
	return runCall(t, socket, pr), pw
}

const runBody = `{"image":"img","args":["tar","c","/vol/src"]}`

// runRig returns a Linker with a fake Runner, and the caller and the
// socket of a task that holds the task service.
func runRig(t *testing.T) (*fakeRunner, caller, string) {
	t.Helper()
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	socket := socketOf(dir, startTask(t, rootCaller(l), spawning))
	return fr, socketCaller(socket), socket
}

// runnerFrame writes a frame as the tether does.
func runnerFrame(t *testing.T, w io.Writer, kind byte, payload string) {
	t.Helper()
	if err := service.WriteFrame(w, kind, []byte(payload)); err != nil {
		t.Fatal(err)
	}
}

// wantFrame reads the next frame of the caller's answer.
func wantFrame(t *testing.T, resp *http.Response, kind byte, payload string) {
	t.Helper()
	k, p, err := service.ReadFrame(resp.Body)
	if err != nil || k != kind || string(p) != payload {
		t.Fatalf("frame of kind %d with %q, %v; want kind %d with %q", k, p, err, kind, payload)
	}
}

// wantStatus reads the status frame, and then a clean end.
func wantStatus(t *testing.T, resp *http.Response, id, state string, code *int) {
	t.Helper()
	k, p, err := service.ReadFrame(resp.Body)
	if err != nil || k != service.FrameStatus {
		t.Fatalf("frame of kind %d with %q, %v; want a status frame", k, p, err)
	}
	var got struct {
		ID       string `json:"id"`
		State    string `json:"state"`
		ExitCode *int   `json:"exit_code"`
	}
	if err := json.Unmarshal(p, &got); err != nil || got.ID != id || got.State != state || (code == nil) != (got.ExitCode == nil) || code != nil && *code != *got.ExitCode {
		t.Fatalf("status %s, %v; want %s in state %s with status %v", p, err, id, state, code)
	}
	if k, p, err := service.ReadFrame(resp.Body); err != io.EOF {
		t.Fatalf("after the status: kind %d, %q, %v; want a clean end", k, p, err)
	}
}

// endFrames ends the two streams of the tether's connection of the task id, as
// sealab-tether does at the task's end, closes it, and gives the event of the
// end that the test set with endRun.
func endFrames(t *testing.T, fr *fakeRunner, id string, w net.Conn) {
	t.Helper()
	runnerFrame(t, w, service.FrameOutput, "")
	runnerFrame(t, w, service.FrameLog, "")
	w.Close()
	fr.emit(runner.Event{ID: id})
}

// A call on HTTP/1.1 gets invalid_argument, whose message names HTTP/2 and
// Spawn, and the task does not start.
func TestRunOnHTTP1IsInvalidArgument(t *testing.T) {
	fr, inside, _ := runRig(t)
	a := mustCall(t, inside, "POST", taskSvc+"/Run", runBody)
	if a.status != http.StatusBadRequest || !bytes.Contains(a.body, []byte(service.InvalidArgument)) || !bytes.Contains(a.body, []byte("HTTP/2")) || !bytes.Contains(a.body, []byte("Spawn")) || a.header.Get(TaskHeader) != "" {
		t.Fatalf("answer %d %s with headers %v, want invalid_argument that names HTTP/2 and Spawn", a.status, a.body, a.header)
	}
	fr.mu.Lock()
	starts := len(fr.starts)
	fr.mu.Unlock()
	if starts != 1 {
		t.Fatalf("the Runner started %d tasks, want only the rig's own", starts)
	}
}

// The frames of the tether reach the caller as the tether writes them, with
// the id in a header; the task is a task of List and Show; and the answer ends
// in a status frame when the task has exited.
func TestRunAnswersTheFramesAndEndsInTheStatusOfATaskThatExited(t *testing.T) {
	fr, inside, socket := runRig(t)
	resp := runCall(t, socket, strings.NewReader(runBody))
	id := resp.Header.Get(TaskHeader)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/octet-stream" || !idForm.MatchString(id) {
		t.Fatalf("answer %d, headers %v", resp.StatusCode, resp.Header)
	}
	w := fr.pipe(t, id)
	runnerFrame(t, w, service.FrameOutput, "one\n")
	wantFrame(t, resp, service.FrameOutput, "one\n")
	runnerFrame(t, w, service.FrameLog, "warn\n")
	wantFrame(t, resp, service.FrameLog, "warn\n")
	var list struct{ Tasks []struct{ ID, State string } }
	if err := json.Unmarshal(mustCall(t, inside, "POST", taskSvc+"/List", `{}`).body, &list); err != nil || len(list.Tasks) != 1 || list.Tasks[0].ID != id || list.Tasks[0].State != "running" {
		t.Fatalf("List: %+v, %v", list, err)
	}
	endRun(fr, id, "exited", ptr(0))
	endFrames(t, fr, id, w)
	wantFrame(t, resp, service.FrameOutput, "")
	wantFrame(t, resp, service.FrameLog, "")
	wantStatus(t, resp, id, "exited", ptr(0))
}

// A task that failed ends in a status frame, with its status, and never in a
// cut; and the Runner gets no Stop for a task that had ended.
func TestRunOfATaskThatFailedWith7EndsInAStatusAndGetsNoStop(t *testing.T) {
	fr, _, socket := runRig(t)
	resp := runCall(t, socket, strings.NewReader(runBody))
	id := resp.Header.Get(TaskHeader)
	w := fr.pipe(t, id)
	runnerFrame(t, w, service.FrameLog, "boom\n")
	endRun(fr, id, "failed", ptr(7))
	endFrames(t, fr, id, w)
	wantFrame(t, resp, service.FrameLog, "boom\n")
	wantFrame(t, resp, service.FrameOutput, "")
	wantFrame(t, resp, service.FrameLog, "")
	wantStatus(t, resp, id, "failed", ptr(7))
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("the Runner got a Stop of %v for a task that had ended", got)
	}
}

// The first line starts the task, and the rest of the body is the task's
// input, which ends with the body.
func TestRunSendsTheRestOfTheBodyToTheRunnerAsInput(t *testing.T) {
	fr, _, socket := runRig(t)
	resp, body := runPipe(t, socket, runBody)
	id := resp.Header.Get(TaskHeader)
	in := fr.input(t, id)
	io.WriteString(body, "hello\n")
	waitFor(t, func() bool { return string(in.bytes()) == "hello\n" })
	io.WriteString(body, "more")
	body.Close()
	select {
	case <-in.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the end of the body did not end the tether's input")
	}
	if in.err != io.EOF || string(in.bytes()) != "hello\nmore" || in.frames[len(in.frames)-1] != "" {
		t.Fatalf("input %q ended with %v, want hello and more, and EOF", in.bytes(), in.err)
	}
}

// A task that ends while the caller still sends gives the caller the whole
// answer and the status, and the Linker stops reading the caller's body.
func TestRunOfATaskThatEndsBeforeTheCallersInputGivesTheWholeAnswer(t *testing.T) {
	fr, _, socket := runRig(t)
	resp, body := runPipe(t, socket, runBody)
	id := resp.Header.Get(TaskHeader)
	w := fr.pipe(t, id)
	in := fr.input(t, id)
	runnerFrame(t, w, service.FrameOutput, "data")
	endRun(fr, id, "exited", ptr(0))
	endFrames(t, fr, id, w)
	wantFrame(t, resp, service.FrameOutput, "data")
	wantFrame(t, resp, service.FrameOutput, "")
	wantFrame(t, resp, service.FrameLog, "")
	wantStatus(t, resp, id, "exited", ptr(0))
	select {
	case <-in.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the Runner's request still reads the caller's body")
	}
	// The stream is over: the caller's send fails.
	waitFor(t, func() bool { _, err := body.Write([]byte("late")); return err != nil })
}

// A task whose state the Linker cannot read, for longer than it waits for the
// Runner, ends in an error frame, and the Linker stops it.
func TestRunWithAFailedGetTaskEndsInAnErrorFrame(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) { c.restoreWait, c.watchPause = 200*time.Millisecond, 10*time.Millisecond })
	socket := socketOf(dir, startTask(t, rootCaller(l), spawning))
	resp := runCall(t, socket, strings.NewReader(runBody))
	id := resp.Header.Get(TaskHeader)
	w := fr.pipe(t, id)
	fr.mu.Lock()
	fr.getErr = service.Errorf(service.Unavailable, "the Runner is away")
	fr.mu.Unlock()
	endFrames(t, fr, id, w)
	wantFrame(t, resp, service.FrameOutput, "")
	wantFrame(t, resp, service.FrameLog, "")
	wantErrorFrame(t, resp)
}

// A connection of the tether that ends before both streams have ended gives an
// error frame, and ends the task.
func TestRunEndsInAnErrorFrameWhenTheConnectionEndsBeforeTheStreams(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) { c.cutWait = 100 * time.Millisecond })
	socket := socketOf(dir, startTask(t, rootCaller(l), spawning))
	resp := runCall(t, socket, strings.NewReader(runBody))
	id := resp.Header.Get(TaskHeader)
	w := fr.pipe(t, id)
	runnerFrame(t, w, service.FrameOutput, "")
	w.Close()
	wantFrame(t, resp, service.FrameOutput, "")
	wantErrorFrame(t, resp)
	waitFor(t, func() bool { return len(fr.stopped()) == 1 && fr.stopped()[0] == id })
}

// wantErrorFrame reads an error frame, and then a clean end.
func wantErrorFrame(t *testing.T, resp *http.Response) {
	t.Helper()
	k, p, err := service.ReadFrame(resp.Body)
	if err != nil || k != service.FrameError {
		t.Fatalf("frame of kind %d with %q, %v; want an error frame", k, p, err)
	}
	var e service.Error
	if err := json.Unmarshal(p, &e); err != nil || e.Code == "" || e.Message == "" {
		t.Fatalf("error frame %s, %v; want an error with a code and a message", p, err)
	}
	if _, _, err := service.ReadFrame(resp.Body); err != io.EOF {
		t.Fatalf("after the error frame: %v, want a clean end", err)
	}
}

// A run that cannot launch is the error of Spawn, with no header.
func TestRunOfAnImageThatTheRealmDoesNotHoldIsTheErrorOfSpawn(t *testing.T) {
	_, inside, socket := runRig(t)
	body := `{"image":"nope"}`
	want := mustCall(t, inside, "POST", taskSvc+"/Spawn", body)
	resp := runCall(t, socket, strings.NewReader(body))
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want.status || resp.StatusCode == http.StatusOK || string(got) != string(want.body) || resp.Header.Get(TaskHeader) != "" {
		t.Fatalf("answer %d %q with headers %v, want %d %q and no %s", resp.StatusCode, got, resp.Header, want.status, want.body, TaskHeader)
	}
}

// A caller that goes ends the task.
func TestRunStopsTheTaskWhenTheCallerGoes(t *testing.T) {
	fr, _, socket := runRig(t)
	resp, _ := runPipe(t, socket, runBody)
	id := resp.Header.Get(TaskHeader)
	w := fr.pipe(t, id)
	runnerFrame(t, w, service.FrameOutput, "x")
	wantFrame(t, resp, service.FrameOutput, "x")
	resp.Body.Close()
	waitFor(t, func() bool { return len(fr.stopped()) == 1 && fr.stopped()[0] == id })
}

// A body that Spawn refuses, Run refuses with the same code: Decode
// alone takes a null where the schema of Spawn does not.
func TestRunRefusesWhatSpawnRefuses(t *testing.T) {
	_, inside, socket := runRig(t)
	for _, body := range []string{`{"image":"img","args":null}`, `{"image":"img","label":null}`, `{}`, ``, `{"image":"img","extra":1}`} {
		want := mustCall(t, inside, "POST", taskSvc+"/Spawn", body)
		resp := runCall(t, socket, strings.NewReader(body))
		if resp.StatusCode != want.status || resp.Header.Get(TaskHeader) != "" {
			t.Errorf("%q: answer %d with headers %v, want %d", body, resp.StatusCode, resp.Header, want.status)
		}
	}
}

// A refusal names the first line, which the Linker checks, and not the body.
func TestRunRefusalNamesTheFirstLine(t *testing.T) {
	_, _, socket := runRig(t)
	resp := runCall(t, socket, strings.NewReader("{\n\"image\":\"img\"}\n"))
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(got), "the first line of the body") {
		t.Errorf("answer %d with %q, want 400 naming the first line of the body", resp.StatusCode, got)
	}
}

// The first line is bounded as the body of Spawn is.
func TestRunRefusesAFirstLineAboveTheBound(t *testing.T) {
	_, _, socket := runRig(t)
	resp := runCall(t, socket, strings.NewReader(`{"image":"`+strings.Repeat("x", maxRunBody)+`"}`+"\n"))
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("answer %d, want 400", resp.StatusCode)
	}
}

// RunForeground is no endpoint: the service answers the path as it answers
// any path that it does not have, with not_found, whatever the protocol.
func TestRunForegroundIsNoEndpoint(t *testing.T) {
	fr, inside, socket := runRig(t)
	a := mustCall(t, inside, "POST", taskSvc+"/RunForeground", runBody)
	if a.status != http.StatusNotFound || !bytes.Contains(a.body, []byte(service.NotFound)) {
		t.Fatalf("answer %d %s, want not_found", a.status, a.body)
	}
	resp, err := clientH2(socket).Post("http://sealab"+taskSvc+"/RunForeground", "application/octet-stream", strings.NewReader(runBody))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || resp.Header.Get(TaskHeader) != "" {
		t.Fatalf("answer %d on HTTP/2, want 404 with no task", resp.StatusCode)
	}
	fr.mu.Lock()
	starts := len(fr.starts)
	fr.mu.Unlock()
	if starts != 1 {
		t.Fatalf("the Runner started %d tasks, want only the rig's own", starts)
	}
}
