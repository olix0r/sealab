package runner

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// A Start of a task with tethers starts the task's logger before the task's
// unit, in the slice of the task's realm, and orders the task's unit after it, so that a stop of the slice
// ends the task first. The logger runs sealab-tether on the task's log in the
// output directory, and the task's standard error is the pipe that it reads: its
// input reads what the task writes, and ends with EOF when the task's last copy
// of the pipe closes.
func TestStartStartsTheLoggerBeforeTheTaskWithThePipeAsItsStandardError(t *testing.T) {
	f := newFake()
	out := t.TempDir()
	r := &Runner{Manager: f, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out, SealabTether: "/opt/sealab-tether"}
	if err := os.Mkdir(filepath.Join(r.Realms, "ab12"), 0o700); err != nil {
		t.Fatal(err)
	}
	h := service.Handler(r.Services()...)
	f.keepStderr = true
	call(t, h, "/sealab.runner.Write/Start", `{"id":"ab12","image":"localhost/i","tethers":["out tls to api.example.com:443"]}`, &struct{}{})
	logger, facts, unit := "sealab-log-ab12.service", "sealab-tetherlog-ab12.service", "sealab-realm-ab12.service"
	if want := []string{"sealab.slice", "sealab-realm.slice", "sealab-realm-ab12.slice", logger, facts, unit}; !slices.Equal(f.order, want) {
		t.Fatalf("made %q, want %q", f.order, want)
	}
	lc := f.loggers[logger]
	if want := []string{"/opt/sealab-tether", "log", "--keep", "16777216", filepath.Join(out, "ab12.log")}; lc.slice != "sealab-realm-ab12.slice" || !slices.Equal(lc.argv, want) {
		t.Fatalf("the logger is in %q and runs %q, want sealab-realm-ab12.slice and %q", lc.slice, lc.argv, want)
	}
	if got := f.started[unit].After; !slices.Equal(got, []string{logger, facts}) {
		t.Fatalf("the task's unit starts after %q, want the loggers", got)
	}
	if f.started[unit].Stderr == nil {
		t.Fatal("the task's command has no Stderr")
	}
	if _, err := f.stderrs[unit].WriteString("a line\n"); err != nil {
		t.Fatal(err)
	}
	f.stderrs[unit].Close()
	got, err := io.ReadAll(lc.input)
	if err != nil || string(got) != "a line\n" {
		t.Fatalf("the logger's input gave %q and %v, want what the task wrote and EOF: the Runner holds an end of writing", got, err)
	}
}

// A logger that cannot start takes the path of a task unit that cannot start:
// the task's slice is stopped, no task unit starts, and the caller gets the
// error.
func TestAStartWhoseLoggerFailsStartsNoTaskAndStopsItsSlice(t *testing.T) {
	h, f, _ := newRunner(t, "ab12")
	f.loggerErr = fmt.Errorf("refused")
	w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ab12","image":"localhost/i"}`, nil)
	if w.Code == http.StatusOK {
		t.Fatalf("Start answered %d %s", w.Code, w.Body)
	}
	if len(f.started) != 0 || !slices.Contains(f.stops, "sealab-realm-ab12") {
		t.Fatalf("started %v, stopped %v: want no task unit and a stop of the slice", f.started, f.stops)
	}
}

// A task unit that fails to start leaves the logger to end by itself: the
// Runner closes its end of the pipe, so the logger reads EOF at once.
func TestAStartWhoseTaskFailsLeavesTheLoggerAnEndedPipe(t *testing.T) {
	f := newFake()
	r := &Runner{Manager: &startFails{f}, Podman: "/usr/bin/podman", Realms: t.TempDir()}
	os.Mkdir(filepath.Join(r.Realms, "ab12"), 0o700)
	h := service.Handler(r.Services()...)
	w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ab12","image":"localhost/i"}`, nil)
	if w.Code == http.StatusOK {
		t.Fatalf("Start answered %d", w.Code)
	}
	got, err := io.ReadAll(f.loggers["sealab-log-ab12.service"].input)
	if err != nil || len(got) != 0 {
		t.Fatalf("the logger's input gave %q and %v, want EOF at once", got, err)
	}
}

// The logger's name is not a realm's: no Runner takes it for a unit of a task,
// so no listing, no watch and no stop of a stem takes it for one.
func TestTheNameOfALoggerIsNoRealmsUnit(t *testing.T) {
	for _, n := range []names{{}, {base: "sealabother"}} {
		name := n.logger("ab12")
		if name != n.baseName()+"-log-ab12.service" {
			t.Errorf("the logger's name is %q", name)
		}
		if n.owns(name) {
			t.Errorf("%+v owns %q", n, name)
		}
		if _, _, ok := n.parseUnit(name); ok {
			t.Errorf("%+v parses %q as a unit of a realm", n, name)
		}
		for _, p := range append(n.patterns(service.RootPath()), n.ofID("ab12")...) {
			if ok, _ := filepath.Match(p, name); ok {
				t.Errorf("the pattern %q matches %q", p, name)
			}
		}
	}
}

// logged is a manager whose task a runs until the test sets over, and whose
// loggers are loaded until the test sets gone.
type logged struct {
	*endable
	gone atomic.Bool
}

func (m *logged) List(ctx context.Context, patterns ...string) ([]Unit, error) {
	if len(patterns) == 1 && strings.HasSuffix(patterns[0], "log-a.service") {
		if m.gone.Load() {
			return nil, nil
		}
		return []Unit{{Name: patterns[0], Active: "active"}}, nil
	}
	return m.endable.List(ctx, patterns...)
}

// logRunner returns a Runner whose task a has its files in the directory out.
func logRunner(t *testing.T, limit int64) (r *Runner, m *logged, sock, out string) {
	t.Helper()
	m = &logged{endable: &endable{fakeManager: newFake()}}
	out = t.TempDir()
	r = &Runner{Manager: m, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out, OutputLimit: limit}
	m.add("/a", "sealab task", "active")
	printed(t, out, "a", nil)
	return r, m, servicetest.Listen(t, service.Handler(r.Services()...)), out
}

// block is the size of a block of the tests' file system: the unit of a free.
const block = 4096

// appendLog appends text to the file name of the directory out.
func appendLog(t *testing.T, out, name, text string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(out, name), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

// freeLog frees the first n blocks of the file name, as sealab-tether does.
func freeLog(t *testing.T, out, name string, n int64) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(out, name), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := punch(int(f.Fd()), 0, n*block); err != nil {
		t.Fatal(err)
	}
}

func answerOf(t *testing.T, sock, body string) string {
	t.Helper()
	resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(body))
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || resp.ContentLength != int64(len(got)) {
		t.Fatalf("%s: answer %d with %q, length %d, %v", body, resp.StatusCode, got, resp.ContentLength, err)
	}
	if _, ok := resp.Header[OutputDroppedHeader]; ok {
		t.Fatalf("the answer has the header %s", OutputDroppedHeader)
	}
	return string(got)
}

// follow starts a follow and returns a function that reads exactly the bytes of
// want from it.
func follow(t *testing.T, sock, body string) (*http.Response, func(want string)) {
	t.Helper()
	resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(body))
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Length") != "" {
		t.Fatalf("answer %d with headers %v", resp.StatusCode, resp.Header)
	}
	return resp, func(want string) {
		t.Helper()
		b := make([]byte, len(want))
		if _, err := io.ReadFull(resp.Body, b); err != nil || string(b) != want {
			t.Fatalf("the follow gave %q and %v, want %q", b, err, want)
		}
	}
}

// wantCleanEnd ends the task and its logger, and wants a clean end after rest.
func wantCleanEnd(t *testing.T, m *logged, resp *http.Response, rest string) {
	t.Helper()
	m.over.Store(true)
	m.gone.Store(true)
	if got, err := io.ReadAll(resp.Body); err != nil || string(got) != rest {
		t.Fatalf("the rest %q and %v, want %q and a clean end", got, err, rest)
	}
}

// Output of stderr gives the last lines of a file with no hole that fit in the
// limit, byte for byte.
func TestOutputOfStderrGivesTheEndOfTheFile(t *testing.T) {
	for _, c := range []struct {
		limit      int64
		text, want string
	}{
		{100, "a\r\n\n\x00\xff\nlast", "a\r\n\n\x00\xff\nlast"},
		{8, "first\nbb\nccc\n", "bb\nccc\n"},
		{7, "first\nbb\nccc\n", "bb\nccc\n"},
		{6, "first\nbb\nccc\n", "ccc\n"},
		// A line that is longer than the limit shows its end.
		{4, "a\nlonger\n", "ger\n"},
	} {
		_, _, sock, out := logRunner(t, c.limit)
		appendLog(t, out, "a.log", c.text)
		if got := answerOf(t, sock, `{"id":"a","stream":"stderr"}`); got != c.want {
			t.Errorf("limit %d of %q: %q, want %q", c.limit, c.text, got, c.want)
		}
	}
}

// The end of a log whose first block is free starts at the first line that
// begins after the first kept byte.
func TestTheEndOfALogThatStartsInTheMiddleOfALine(t *testing.T) {
	_, _, sock, out := logRunner(t, 0)
	appendLog(t, out, "a.log", strings.Repeat("x", block+10)+"\nsecond\nthird\n")
	freeLog(t, out, "a.log", 1)
	if got := answerOf(t, sock, `{"id":"a","stream":"stderr"}`); got != "second\nthird\n" {
		t.Errorf("the end %.60q, want the lines that begin after the hole", got)
	}
}

// A block that the logger frees while the Runner reads the end reads as zeros,
// and no byte of it is in the answer.
func TestTheEndOfALogDropsWhatWasFreedWhileItWasRead(t *testing.T) {
	atTheNextRead := freeingReads(t)
	_, _, sock, out := logRunner(t, 0)
	appendLog(t, out, "a.log", strings.Repeat("x", block+10)+"\nkept\n")
	atTheNextRead(func() { freeLog(t, out, "a.log", 1) })
	if got := answerOf(t, sock, `{"id":"a","stream":"stderr"}`); got != "kept\n" {
		t.Errorf("the end %.60q, want the kept line alone", got)
	}
}

// freeingReads makes the Runner's reads of a log run what the returned function
// is given, once, just before the next read. Call it before the server starts.
func freeingReads(t *testing.T) (atTheNextRead func(func())) {
	t.Helper()
	read := readLog
	t.Cleanup(func() { readLog = read })
	var next atomic.Pointer[func()]
	readLog = func(f *os.File, b []byte, off int64) (int, error) {
		if do := next.Swap(nil); do != nil {
			(*do)()
		}
		return read(f, b, off)
	}
	return func(do func()) { next.Store(&do) }
}

// A lines above 0 bounds the end to that many last lines. A last line with no
// newline counts as one.
func TestOutputOfStderrWithLinesGivesTheLastLines(t *testing.T) {
	_, _, sock, out := logRunner(t, 100)
	appendLog(t, out, "a.log", "first\nbb\n\nccc")
	for lines, want := range map[int]string{0: "first\nbb\n\nccc", 1: "ccc", 2: "\nccc", 3: "bb\n\nccc", 9: "first\nbb\n\nccc"} {
		if got := answerOf(t, sock, fmt.Sprintf(`{"id":"a","stream":"stderr","lines":%d}`, lines)); got != want {
			t.Errorf("lines %d: %q, want %q", lines, got, want)
		}
	}
}

// A task with no file of its log has printed nothing.
func TestOutputOfStderrOfATaskWithNoLogIsEmpty(t *testing.T) {
	_, _, sock, _ := logRunner(t, 0)
	if got := answerOf(t, sock, `{"id":"a","stream":"stderr"}`); got != "" {
		t.Fatalf("answer %q", got)
	}
}

// sealab-tether says the line "ready" before its first fact, which is no fact.
func TestTheFactsLeaveOutTheLineReady(t *testing.T) {
	_, m, sock, out := logRunner(t, 0)
	resp, read := follow(t, sock, `{"id":"a","stream":"tether","follow":true}`)
	appendLog(t, out, "a.facts", "rea")
	time.Sleep(3 * followPoll)
	appendLog(t, out, "a.facts", "dy\nfact\n")
	read("fact\n")
	wantCleanEnd(t, m, resp, "")
	for _, body := range []string{`{"id":"a","stream":"tether"}`, `{"id":"a","stream":"tether","lines":9}`} {
		if got := answerOf(t, sock, body); got != "fact\n" {
			t.Errorf("%s: %q, want the fact alone", body, got)
		}
	}
}

// A call for stderr of a task outside the scope is not found, as for stdout.
func TestOutputOfStderrOfATaskOutsideTheScopeIsNotFound(t *testing.T) {
	r, m, _, out := logRunner(t, 0)
	m.add("/b", "sealab task", "active")
	printed(t, out, "b", nil)
	appendLog(t, out, "b.log", "secret\n")
	w := servicetest.Serve(service.Handler(r.Services()...), "/a", "POST", outputPath, `{"id":"b","stream":"stderr"}`)
	wantCode(t, w, service.NotFound)
}

// A follow of stderr sends the end, then what the file gains, and ends cleanly
// once the task has ended and the logger's unit is gone.
func TestAFollowOfStderrReadsAsTheFileGrows(t *testing.T) {
	_, m, sock, out := logRunner(t, 0)
	appendLog(t, out, "a.log", "one\ntwo\n")
	resp, read := follow(t, sock, `{"id":"a","stream":"stderr","follow":true,"lines":1}`)
	read("two\n")
	appendLog(t, out, "a.log", "three\n")
	read("three\n")
	// The task has ended, and the logger still writes what the pipe held.
	m.over.Store(true)
	time.Sleep(5 * followPoll)
	appendLog(t, out, "a.log", "four\n")
	read("four\n")
	m.gone.Store(true)
	wantCleanEnd(t, m, resp, "")
}

// A follow that starts before the logger made its file reads the file from its
// start.
func TestAFollowOfStderrOfALogWithNoFileReadsItFromTheStart(t *testing.T) {
	_, m, sock, out := logRunner(t, 0)
	resp, read := follow(t, sock, `{"id":"a","stream":"stderr","follow":true}`)
	appendLog(t, out, "a.log", "late\n")
	read("late\n")
	wantCleanEnd(t, m, resp, "")
}

// A follow of the log of a task that ended goes on while the logger's unit is
// listed as active, and ends when the unit is gone.
func TestAFollowOfStderrOfAnEndedTaskEndsWhenTheLoggerIsGone(t *testing.T) {
	_, m, sock, out := logRunner(t, 0)
	m.over.Store(true)
	appendLog(t, out, "a.log", "one\n")
	resp, read := follow(t, sock, `{"id":"a","stream":"stderr","follow":true}`)
	read("one\n")
	// Some polls of the follow pass while the unit is listed.
	time.Sleep(5 * followPoll)
	appendLog(t, out, "a.log", "two\n")
	read("two\n")
	wantCleanEnd(t, m, resp, "")
}

// A free of blocks below a follow's position takes nothing from the follow.
func TestAFollowOfStderrGoesOnAcrossAFreeOfBlocks(t *testing.T) {
	_, m, sock, out := logRunner(t, 0)
	start := strings.Repeat("x", 2*block) + "\n"
	appendLog(t, out, "a.log", start)
	resp, read := follow(t, sock, `{"id":"a","stream":"stderr","follow":true}`)
	read(start)
	freeLog(t, out, "a.log", 2)
	appendLog(t, out, "a.log", "after\n")
	read("after\n")
	wantCleanEnd(t, m, resp, "")
}

// A follow that fell behind jumps to the first kept byte.
func TestAFollowOfStderrThatFellBehindJumpsToTheFirstKeptByte(t *testing.T) {
	_, m, sock, out := logRunner(t, 0)
	start := strings.Repeat("x", block-1) + "\n"
	appendLog(t, out, "a.log", start)
	resp, read := follow(t, sock, `{"id":"a","stream":"stderr","follow":true}`)
	read(start)
	freeLog(t, out, "a.log", 1)
	// One write far past the end leaves a hole from the follow's position on.
	f, err := os.OpenFile(filepath.Join(out, "a.log"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte("kept\n"), 8*block); err != nil {
		t.Fatal(err)
	}
	read("kept\n")
	wantCleanEnd(t, m, resp, "")
}

// A follow drops what was freed while it read it.
func TestAFollowOfStderrDropsWhatWasFreedWhileItWasRead(t *testing.T) {
	atTheNextRead := freeingReads(t)
	_, m, sock, out := logRunner(t, 0)
	appendLog(t, out, "a.log", "")
	resp, read := follow(t, sock, `{"id":"a","stream":"stderr","follow":true}`)
	atTheNextRead(func() { freeLog(t, out, "a.log", 1) })
	appendLog(t, out, "a.log", strings.Repeat("x", block)+"kept\n")
	read("kept\n")
	wantCleanEnd(t, m, resp, "")
}

// The followers of the two streams of one task share one check of its end.
func TestTheFollowersOfBothStreamsOfATaskShareOneCheckOfItsEnd(t *testing.T) {
	r, _, sock, _ := logRunner(t, 0)
	for _, body := range []string{`{"id":"a","follow":true}`, `{"id":"a","stream":"stderr","follow":true}`} {
		follow(t, sock, body)
	}
	o := r.outputs()
	eventually(t, "the check of the end of the two followers", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		for _, e := range o.ends {
			if e.refs == 2 {
				return len(o.ends) == 1
			}
		}
		return false
	})
}

// A removal of a task removes its log and the facts of its tethers with its
// result.
func TestARemovalTakesTheLogsOfATask(t *testing.T) {
	r, m, _, out := logRunner(t, 0)
	m.over.Store(true)
	appendLog(t, out, "a.log", "one\n")
	appendLog(t, out, "a.facts", "ready\n")
	call(t, service.Handler(r.Services()...), "/"+WriteService+"/Remove", `{"id":"a"}`, &struct{}{})
	for _, name := range []string{"a", "a.log", "a.facts"} {
		if _, err := os.Lstat(filepath.Join(out, name)); !os.IsNotExist(err) {
			t.Errorf("the file %s of a removed task: %v", name, err)
		}
	}
}

// The sweep removes the logs of a task that has no unit, and keeps those of one
// that has.
func TestTheSweepTakesTheLogsOfNoTask(t *testing.T) {
	r, m, _, out := logRunner(t, 0)
	for _, name := range []string{"a.log", "a.facts", "gone.log", "gone.facts"} {
		appendLog(t, out, name, "")
	}
	units, err := m.fakeManager.List(context.Background(), "*")
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, err := r.sweepOutputLocked(units); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"a", "a.facts", "a.log"}; !slices.Equal(names, want) {
		t.Errorf("the directory holds %q, want %q", names, want)
	}
}

// A logger appends to the file that it finds, so no task starts over the log of
// an earlier task of its id.
func TestAStartOverALeftOverLogIsRefused(t *testing.T) {
	for _, name := range []string{"ab12.log", "ab12.facts"} {
		f := newFake()
		out := t.TempDir()
		r := &Runner{Manager: f, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out}
		os.Mkdir(filepath.Join(r.Realms, "ab12"), 0o700)
		appendLog(t, out, name, "earlier\n")
		w := call(t, service.Handler(r.Services()...), "/"+WriteService+"/Start", `{"id":"ab12","image":"localhost/i"}`, nil)
		wantCode(t, w, service.AlreadyExists)
	}
}

// A write to a log wakes no pass that frees results: the logger bounds its own
// file, and a task that floods its log costs the Runner at most one read of the
// watch for each pause.
func TestAWriteToALogWakesNoPassOfTheResults(t *testing.T) {
	out := t.TempDir()
	printed(t, out, "a", nil)
	appendLog(t, out, "a.log", "")
	appendLog(t, out, "a.facts", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wrote := make(chan struct{}, 1)
	if err := (&outputs{dir: out}).watch(ctx, wrote); err != nil {
		t.Fatal(err)
	}
	appendLog(t, out, "a.log", "x")
	appendLog(t, out, "a.facts", "x")
	select {
	case <-wrote:
		t.Fatal("a write to a log woke a pass")
	case <-time.After(200 * time.Millisecond):
	}
	appendLog(t, out, "a", "x")
	select {
	case <-wrote:
	case <-time.After(5 * time.Second):
		t.Fatal("a write to a result woke no pass")
	}
}

// The check of the logs runs sealab-tether on the output directory as a unit,
// and gives what it said when it fails.
func TestCheckLogsRunsTheCheckOfSealabTetherOnTheOutputDirectory(t *testing.T) {
	f := newFake()
	r := &Runner{Manager: f, SealabTether: "/opt/sealab-tether", Output: "/srv/output"}
	f.answer = func([]string) ([]byte, error) { return []byte("ok\n"), nil }
	if err := r.CheckLogs(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := f.asks[0]; !slices.Equal(got[len(got)-2:], []string{"/opt/sealab-tether", "/srv/output"}) || got[2] != checkLogsScript {
		t.Fatalf("the check ran %q", got)
	}
	for answer, want := range map[string]string{
		"1\nsealab-tether log: cannot free blocks\n": "cannot free blocks",
		"": "gave no answer",
	} {
		f.answer = func([]string) ([]byte, error) { return []byte(answer), nil }
		if err := r.CheckLogs(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("an answer %q gives %v, want %q", answer, err, want)
		}
	}
}

// The script of the check says "ok" for a check that passes, and the status
// with every word for one that fails, also for a program that is not there.
func TestTheScriptOfTheCheckOfLogs(t *testing.T) {
	program := filepath.Join(t.TempDir(), "sealab-tether")
	script := "#!/bin/sh\n[ \"$1 $2\" = 'log --check' ] || exit 9\n[ \"$3\" = /good ] && exit 0\necho \"cannot: $3\" >&2\nexit 1\n"
	if err := os.WriteFile(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ program, dir, want string }{
		{program, "/good", "ok\n"},
		{program, "/bad", "1\ncannot: /bad\n"},
		{program + "-absent", "/good", "127\n"},
	} {
		out, err := exec.Command("/bin/sh", "-c", checkLogsScript, "sh", c.program, c.dir).Output()
		if err != nil || !strings.HasPrefix(string(out), c.want) {
			t.Errorf("%s %s: %q and %v, want %q", c.program, c.dir, out, err, c.want)
		}
	}
}
