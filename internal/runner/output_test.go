package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

const outputPath = "/" + ReadService + "/Output"

// outputRunner returns a Runner on a fake manager with an output directory and
// a limit, ready as after its first reconcile.
func outputRunner(t *testing.T, limit int64) (*Runner, http.Handler, *fakeManager, string) {
	t.Helper()
	f := newFake()
	out := t.TempDir()
	r := &Runner{PodmanSocket: f.service(t), Manager: f, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out, OutputLimit: limit}
	return r, service.Handler(r.Services()...), f, out
}

// printed writes b to the end of the file name of the output of a task, as the
// task's unit would, and makes the file.
func printed(t *testing.T, dir, name string, b []byte) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
}

// outputOf calls Output in scope and returns the answer.
func outputOf(t *testing.T, h http.Handler, scope, id string) (int, http.Header, []byte) {
	t.Helper()
	w := servicetest.Serve(h, scope, "POST", outputPath, `{"id":"`+id+`"}`)
	return w.Code, w.Header(), w.Body.Bytes()
}

// sequence returns n bytes of a known sequence that is not text: each byte is
// a function of its offset, and a part of it shows where it came from.
func sequence(from, n int64) []byte {
	b := make([]byte, n)
	for i := range b {
		o := from + int64(i)
		b[i] = byte(o*7 + o>>8 + o>>16)
	}
	return b
}

// The file of a task's result is there, empty, before sealab-tether writes it,
// and the stop command runs under systemd-cat.
func TestStartMakesAnEmptyOutputFileAndStopRunsUnderSystemdCat(t *testing.T) {
	r, h, f, out := outputRunner(t, 0)
	r.SystemdCat, r.SealabTether = "/usr/bin/systemd-cat", "/opt/sealab-tether"
	h = service.Handler(r.Services()...)
	os.Mkdir(filepath.Join(r.Realms, "ab12"), 0o700)
	call(t, h, "/sealab.runner.Write/Start", `{"id":"ab12","image":"localhost/i","tethers":["out tls to api.example.com:443"]}`, &struct{}{})
	cmd := f.started["sealab-realm-ab12.service"]
	info, err := os.Stat(filepath.Join(out, "ab12"))
	if err != nil || info.Size() != 0 || info.Mode().Perm() != 0o600 {
		t.Fatalf("the output file: %v, %v", info, err)
	}
	want := []string{"/usr/bin/systemd-cat", "--identifier=sealab-stop", "--", "/usr/bin/podman", "rm", "--force", "--ignore", "--volumes", "--time=10", "--", "sealab-task-ab12"}
	if strings.Join(cmd.Stop, " ") != strings.Join(want, " ") {
		t.Fatalf("stop %q, want %q", cmd.Stop, want)
	}
}

func TestAStartThatFailsLeavesNoOutputFile(t *testing.T) {
	r, h, f, out := outputRunner(t, 0)
	os.Mkdir(filepath.Join(r.Realms, "ab12"), 0o700)
	r.Manager = &startFails{f}
	w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ab12","image":"localhost/i"}`, nil)
	if w.Code == http.StatusOK {
		t.Fatalf("Start answered %d %s", w.Code, w.Body)
	}
	if _, err := os.Stat(filepath.Join(out, "ab12")); !os.IsNotExist(err) {
		t.Fatalf("the output file of a task that did not start: %v", err)
	}
}

type startFails struct{ *fakeManager }

func (s *startFails) Start(context.Context, string, string, string, Command) error {
	return fmt.Errorf("refused")
}

func TestOutputReturnsTheKeptBytesExactlyWithTheirLength(t *testing.T) {
	_, h, f, out := outputRunner(t, 0)
	f.add("/a", "sealab task", "active")
	// A line above 1 MiB, then bytes that are not UTF-8, a NUL, a carriage
	// return, and no newline at the end. The whole is above the limit, so the
	// answer is its first DefaultOutputLimit bytes.
	printedAll := append([]byte("head\n"), bytes.Repeat([]byte("x"), 1<<20+5<<10)...)
	printedAll = append(printedAll, "\na\xff\xfe\x00b\r\nend\xc3"...)
	printed(t, out, "a", printedAll)
	want := printedAll[:DefaultOutputLimit]
	code, hdr, got := outputOf(t, h, "/", "a")
	if code != http.StatusOK || !bytes.Equal(got, want) {
		t.Fatalf("answer %d with %d bytes, want 200 with the first %d", code, len(got), len(want))
	}
	if hdr.Get("Content-Type") != "application/octet-stream" || hdr.Get("Content-Length") != strconv.Itoa(len(want)) {
		t.Fatalf("headers %v", hdr)
	}
}

func TestOutputOfATaskWithNoFileIsEmpty(t *testing.T) {
	_, h, f, _ := outputRunner(t, 0)
	f.add("/a", "sealab task", "active")
	code, hdr, got := outputOf(t, h, "/", "a")
	if code != http.StatusOK || len(got) != 0 || hdr.Get("Content-Length") != "0" {
		t.Fatalf("answer %d %q %v", code, got, hdr)
	}
}

func TestOutputOutsideTheScopeIsNotFoundAsAnUnknownID(t *testing.T) {
	_, h, f, out := outputRunner(t, 0)
	f.add("/a", "sealab task", "active")
	f.add("/b", "sealab task", "active")
	f.add("/a/c", "sealab task", "active")
	for _, id := range []string{"a", "b", "c"} {
		printed(t, out, id, []byte("secret of "+id))
	}
	code, _, got := outputOf(t, h, "/a", "c")
	if code != http.StatusOK || string(got) != "secret of c" {
		t.Fatalf("the parent reads its child: %d %q", code, got)
	}
	_, _, unknown := outputOf(t, h, "/a/c", "zzzz")
	for _, c := range []struct{ scope, id string }{{"/a/c", "a"}, {"/a", "b"}, {"/a/c", "b"}, {"/a", "zzzz"}} {
		code, _, got := outputOf(t, h, c.scope, c.id)
		if code != http.StatusNotFound || !bytes.Equal(got, unknown) {
			t.Errorf("%s reads %s: %d %q, want the answer for an unknown id %q", c.scope, c.id, code, got, unknown)
		}
	}
}

func TestOutputRefusesABodyThatIsNotOneObjectWithAnID(t *testing.T) {
	_, h, f, _ := outputRunner(t, 0)
	f.add("/a", "sealab task", "active")
	for _, body := range []string{``, `{}`, `{"id":"A"}`, `{"id":"a","x":1}`, `["a"]`, `{"id":"../a"}`, strings.Repeat(" ", 5000) + `{"id":"a"}`} {
		w := servicetest.Serve(h, "/", "POST", outputPath, body)
		wantCode(t, w, service.InvalidArgument)
	}
	w := servicetest.Serve(h, "/", "GET", outputPath, ``)
	if w.Code == http.StatusOK {
		t.Fatalf("GET of Output answered 200")
	}
}

func TestARemoveRemovesTheOutputOfEveryTaskThatItClears(t *testing.T) {
	_, h, f, out := outputRunner(t, 0)
	f.add("/a", "sealab task", "failed")
	f.add("/a/b", "sealab task", "active")
	f.add("/c", "sealab task", "active")
	for _, id := range []string{"a", "b", "c"} {
		printed(t, out, id, []byte(id))
	}
	call(t, h, "/sealab.runner.Write/Remove", `{"id":"a"}`, &struct{}{})
	left, _ := filepath.Glob(filepath.Join(out, "*"))
	if len(left) != 1 || filepath.Base(left[0]) != "c" {
		t.Fatalf("files left %v, want c alone", left)
	}
}

// The sweep removes the files of tasks that are gone, and the mark of a live
// task that no stop is ending: a Runner that ended between the mark and the
// stop left it. A task with a stop job, and a task that ended, keep their
// marks.
func TestTheSweepRemovesEveryFileWhoseTaskIsGone(t *testing.T) {
	r, _, f, out := outputRunner(t, 0)
	f.add("/a", "sealab task", "")
	f.add("/a/b", "sealab task", "active")
	f.add("/c", "sealab task", "active")
	f.units["sealab-realm-c.service"] = Unit{Name: "sealab-realm-c.service", Description: "sealab task", Active: "active", Job: "stop"}
	f.add("/d", "sealab task", "failed")
	for _, name := range []string{"a", "b", "c", "d", "gone", "gone" + stoppedSuffix, "b" + stoppedSuffix, "c" + stoppedSuffix, "d" + stoppedSuffix, "NotAnID"} {
		printed(t, out, name, nil)
	}
	units, _ := f.List(t.Context(), names{}.patterns(service.RootPath())...)
	n, err := r.sweepOutputLocked(units)
	if err != nil || n != 3 {
		t.Fatalf("removed %d: %v", n, err)
	}
	var left []string
	entries, _ := os.ReadDir(out)
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if got := strings.Join(left, " "); got != "NotAnID a b c c"+stoppedSuffix+" d d"+stoppedSuffix {
		t.Fatalf("left %q", got)
	}
}

// stopEnds is a manager whose Stop and StopServices make the task's unit end,
// as systemd does, and feed the end to the log before they act as the fake's.
type stopEnds struct {
	*fakeManager
	r *Runner
}

func (s *stopEnds) feed(stem string) {
	for name, u := range s.units {
		if strings.HasPrefix(name, stem) && strings.HasSuffix(name, serviceSuffix) && u.Active == "active" {
			p, _, _ := names{}.parseUnit(name)
			ends(s.r, p.String(), cldExited, 137, "failed")
		}
	}
}

func (s *stopEnds) Stop(ctx context.Context, stem string) error {
	s.feed(stem)
	return s.fakeManager.Stop(ctx, stem)
}

func (s *stopEnds) StopServices(ctx context.Context, stem string) error {
	s.feed(stem)
	return s.fakeManager.StopServices(ctx, stem)
}

func reasonOfEnd(t *testing.T, evs []Event, id string) string {
	t.Helper()
	for _, e := range evs {
		if e.ID == id && e.State != "running" {
			return e.Reason
		}
	}
	t.Fatalf("no end of %s in %s", id, showEvents(evs))
	return ""
}

func TestAStopMarksEveryLiveTaskBelowItAndTheirEndsAreStopped(t *testing.T) {
	r, _, f, out := outputRunner(t, 0)
	r.Manager = &stopEnds{f, r}
	h := service.Handler(r.Services()...)
	for _, p := range []string{"/a", "/a/b", "/a/b/c", "/d"} {
		f.add(p, "sealab task", "active")
		runs(r, p)
	}
	from := waitAs(t, h, "/", WaitInput{})
	call(t, h, "/sealab.runner.Write/Stop", `{"id":"a"}`, &struct{}{})
	got := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor})
	for _, id := range []string{"a", "b", "c"} {
		if reason := reasonOfEnd(t, got.Events, id); reason != ReasonStopped {
			t.Errorf("the end of %s has the reason %q, want %q", id, reason, ReasonStopped)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "d"+stoppedSuffix)); !os.IsNotExist(err) {
		t.Errorf("d is marked: %v", err)
	}
	call(t, h, "/sealab.runner.Write/Remove", `{"id":"a"}`, &struct{}{})
	if left, _ := filepath.Glob(filepath.Join(out, "*"+stoppedSuffix)); len(left) != 0 {
		t.Errorf("marks left after the Remove: %v", left)
	}
}

// A task that ended by itself keeps its reason when a later Stop of a task
// above it comes.
func TestATaskThatEndedByItselfKeepsSelfWhenAStopComes(t *testing.T) {
	r, _, f, _ := outputRunner(t, 0)
	r.Manager = &stopEnds{f, r}
	h := service.Handler(r.Services()...)
	f.add("/a", "sealab task", "active")
	f.add("/a/b", "sealab task", "active")
	runs(r, "/a")
	runs(r, "/a/b")
	from := waitAs(t, h, "/", WaitInput{})
	// b ends by itself, and is listed failed with its status.
	ends(r, "/a/b", cldExited, 3, "failed")
	f.units["sealab-realm-a-b.service"] = Unit{Name: "sealab-realm-a-b.service", Description: "sealab task", Active: "failed", ExitCode: code(3)}
	var task Task
	call(t, h, "/"+ReadService+"/Get", `{"id":"b"}`, &task)
	if task.Reason != ReasonSelf {
		t.Fatalf("Get of b before the stop: reason %q", task.Reason)
	}
	call(t, h, "/sealab.runner.Write/Stop", `{"id":"a"}`, &struct{}{})
	got := waitAs(t, h, "/", WaitInput{Cursor: from.Cursor})
	if a, b := reasonOfEnd(t, got.Events, "a"), reasonOfEnd(t, got.Events, "b"); a != ReasonStopped || b != ReasonSelf {
		t.Fatalf("a ended %q and b %q, want stopped and self: %s", a, b, showEvents(got.Events))
	}
}

// Get and List of a task that a Stop ended give stopped; the mark is a file,
// so a new Runner gives it too.
func TestGetGivesTheEndOfAStoppedTaskAlsoAfterARestart(t *testing.T) {
	r, h, f, out := outputRunner(t, 0)
	f.add("/a", "sealab task", "active")
	runs(r, "/a")
	rm := &realm{path: mustRealmPath(t, "/a"), slice: &Unit{Active: "active"}, service: &Unit{Active: "active"}}
	r.markStopped([]*realm{rm})
	f.units["sealab-realm-a.service"] = Unit{Name: "sealab-realm-a.service", Description: "sealab task", Active: "failed", ExitCode: code(137)}
	r2 := &Runner{PodmanSocket: f.service(t), Manager: f, Podman: "/usr/bin/podman", Realms: r.Realms, Output: out}
	for _, h := range []http.Handler{h, service.Handler(r2.Services()...)} {
		var task Task
		call(t, h, "/"+ReadService+"/Get", `{"id":"a"}`, &task)
		if task.State != StateStopped || task.ExitCode == nil || *task.ExitCode != 137 || task.Reason != ReasonStopped {
			t.Fatalf("Get gives %+v", task)
		}
		var list struct{ Tasks []Task }
		call(t, h, "/"+ReadService+"/List", `{}`, &list)
		if list.Tasks[0].Reason != ReasonStopped {
			t.Fatalf("List gives %+v", list.Tasks)
		}
	}
}

// followed collects what a follow writes, and tells a test when a byte has
// arrived.
type followed struct {
	mu  sync.Mutex
	buf []byte
}

func (f *followed) Write(b []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.buf = append(f.buf, b...)
	return len(b), nil
}

func (f *followed) bytes() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return bytes.Clone(f.buf)
}

// eventually waits until cond holds.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not come to hold", what)
		}
	}
}

// A follow sends the kept bytes, then each byte that the file gains, and ends
// when the task has ended and the file is read to its size: the bytes that the
// task prints before its end are in the answer, also those that come after the
// follow has seen no growth.
func TestAFollowSendsTheKeptBytesThenEachNewByteAndEndsAfterTheTaskEnds(t *testing.T) {
	r, _, _, out := outputRunner(t, 0)
	o := r.outputs()
	printed(t, out, "a", sequence(0, 200<<10))
	a, err := o.open("a")
	if err != nil {
		t.Fatal(err)
	}
	defer o.release(a)
	var over atomic.Bool
	w := &followed{}
	done := make(chan error, 1)
	go func() {
		done <- a.follow(context.Background(), w, func() (bool, error) { return over.Load(), nil })
	}()
	eventually(t, "the kept bytes", func() bool { return len(w.bytes()) == 200<<10 })
	printed(t, out, "a", sequence(200<<10, 10))
	eventually(t, "a new byte", func() bool { return len(w.bytes()) == 200<<10+10 })
	select {
	case err := <-done:
		t.Fatalf("the follow ended before the task: %v", err)
	case <-time.After(3 * followPoll):
	}
	// The task prints once more and ends: the follow ends when it has sent that.
	printed(t, out, "a", sequence(200<<10+10, 5))
	over.Store(true)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := w.bytes(); !bytes.Equal(got, sequence(0, 200<<10+15)) {
		t.Fatalf("the follow sent %d bytes, want the %d bytes of the file, exactly", len(got), 200<<10+15)
	}
}

// A task that prints nothing and ends gives an empty answer, with a file or
// with none.
func TestAFollowOfATaskThatPrintsNothingEndsWhenTheTaskEnds(t *testing.T) {
	r, _, _, out := outputRunner(t, 0)
	o := r.outputs()
	for _, id := range []string{"a", "b"} {
		if id == "a" {
			printed(t, out, id, nil)
		}
		a, err := o.open(id)
		if err != nil {
			t.Fatal(err)
		}
		var over atomic.Bool
		done := make(chan error, 1)
		go func() {
			done <- a.follow(context.Background(), &followed{}, func() (bool, error) { return over.Load(), nil })
		}()
		over.Store(true)
		if err := <-done; err != nil {
			t.Fatalf("the follow of %s: %v", id, err)
		}
		o.release(a)
	}
}

// A caller that goes away ends its follow.
func TestAFollowEndsWhenItsContextEnds(t *testing.T) {
	r, _, _, out := outputRunner(t, 0)
	o := r.outputs()
	printed(t, out, "a", []byte("x"))
	a, _ := o.open("a")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- a.follow(ctx, &followed{}, func() (bool, error) { return false, nil })
	}()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("the follow ended with %v, want the end of its context", err)
	}
	o.release(a)
}

// endable is a manager whose task's unit has failed once over is set.
type endable struct {
	*fakeManager
	over atomic.Bool
	// r is the Runner whose log end tells of the end.
	r *Runner
}

// end fails every task, and tells the log of each.
func (e *endable) end() {
	e.over.Store(true)
	log := e.r.ev()
	log.mu.Lock()
	paths := slices.Collect(maps.Keys(log.realms))
	log.mu.Unlock()
	for _, p := range paths {
		ends(e.r, p.String(), cldExited, 1, "failed")
	}
}

func (e *endable) List(ctx context.Context, patterns ...string) ([]Unit, error) {
	units, err := e.fakeManager.List(ctx, patterns...)
	for i := range units {
		if e.over.Load() && strings.HasSuffix(units[i].Name, serviceSuffix) {
			units[i].Active = "failed"
		}
	}
	return units, err
}

// Output with follow answers with no Content-Length, as the task prints, and
// ends when the task's unit has ended; a caller that goes away leaves no check of the end.
func TestOutputWithFollowStreamsAsTheTaskPrintsAndEndsWithTheTask(t *testing.T) {
	m := &endable{fakeManager: newFake()}
	out := t.TempDir()
	r := &Runner{PodmanSocket: m.service(t), Manager: m, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out, OutputLimit: 1 << 10}
	m.add("/a", "sealab task", "active")
	m.r = r
	runs(r, "/a")
	printed(t, out, "a", []byte("one\n"))
	sock := servicetest.Listen(t, service.Handler(r.Services()...))
	post := func(body string) *http.Response {
		return servicetest.Post(t, sock, "/", outputPath, strings.NewReader(body))
	}
	resp := post(`{"id":"a","follow":true}`)
	if resp.StatusCode != http.StatusOK || resp.ContentLength != -1 || resp.Header.Get("Content-Length") != "" || resp.Header.Get(OutputDroppedHeader) != "0" {
		t.Fatalf("answer %d, length %d, headers %v", resp.StatusCode, resp.ContentLength, resp.Header)
	}
	read := func(n int) string {
		b := make([]byte, n)
		if _, err := io.ReadFull(resp.Body, b); err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read(4); got != "one\n" {
		t.Fatalf("kept bytes %q", got)
	}
	printed(t, out, "a", []byte("two\n"))
	if got := read(4); got != "two\n" {
		t.Fatalf("new bytes %q", got)
	}
	printed(t, out, "a", []byte("last\n"))
	m.end()
	rest, err := io.ReadAll(resp.Body)
	if err != nil || string(rest) != "last\n" {
		t.Fatalf("the rest of the answer: %q, %v; want the last bytes and a clean end", rest, err)
	}
	resp.Body.Close()

	// The answer without follow is what the Runner keeps, at once.
	plain := post(`{"id":"a"}`)
	defer plain.Body.Close()
	if plain.ContentLength != int64(len("one\ntwo\nlast\n")) {
		t.Fatalf("Output with no follow: Content-Length %d", plain.ContentLength)
	}

	// A caller that goes away leaves no check of the task's end and no
	// descriptor.
	m.over.Store(false)
	unloads(r, "/a")
	runs(r, "/a")
	gone := post(`{"id":"a","follow":true}`)
	read = func(n int) string {
		b := make([]byte, n)
		io.ReadFull(gone.Body, b)
		return string(b)
	}
	read(13)
	gone.Body.Close()
	eventually(t, "the release of the check and the descriptor", func() bool {
		o := r.outputs()
		o.mu.Lock()
		defer o.mu.Unlock()
		return len(o.ends) == 0 && !holds(filepath.Join(out, "a"))
	})
}

// holds reports whether this process has path open.
func holds(path string) bool {
	es, _ := os.ReadDir("/proc/self/fd")
	for _, e := range es {
		if to, err := os.Readlink("/proc/self/fd/" + e.Name()); err == nil && to == path {
			return true
		}
	}
	return false
}

// A task that ended has written every byte before ended says so: the follow
// sends the bytes that came with the end.
func TestAFollowSendsTheBytesThatComeWithTheEnd(t *testing.T) {
	r, _, _, out := outputRunner(t, 0)
	o := r.outputs()
	printed(t, out, "a", []byte("one\n"))
	a, _ := o.open("a")
	defer o.release(a)
	w := &followed{}
	err := a.follow(context.Background(), w, func() (bool, error) {
		printed(t, out, "a", []byte("last\n"))
		return true, nil
	})
	if got := string(w.bytes()); err != nil || got != "one\nlast\n" {
		t.Fatalf("the follow sent %q, %v; want %q", got, err, "one\nlast\n")
	}
}

// The followers of one task share one check of its end, which asks systemd
// nothing while the task runs, and learns of the end from the change that ends
// the task.
func TestAFollowOfARunningTaskAsksSystemdNothingAndEndsWithItsChange(t *testing.T) {
	m := &listCounter{fakeManager: newFake()}
	out := t.TempDir()
	r := &Runner{PodmanSocket: m.service(t), Manager: m, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out, OutputLimit: 1 << 10}
	m.add("/a", "sealab task", "active")
	runs(r, "/a")
	printed(t, out, "a", []byte("x"))
	sock := servicetest.Listen(t, service.Handler(r.Services()...))
	var last *http.Response
	for range 8 {
		last = servicetest.Post(t, sock, "/", outputPath, strings.NewReader(`{"id":"a","follow":true}`))
		defer last.Body.Close()
		if _, err := io.ReadFull(last.Body, make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
	}
	o := r.outputs()
	var end *ending
	eventually(t, "the one check of eight followers", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		for _, g := range o.ends {
			end = g
		}
		return len(o.ends) == 1 && end.refs == 8
	})
	before := m.lists.Load()
	time.Sleep(500 * time.Millisecond)
	if got := m.lists.Load() - before; got != 0 {
		t.Fatalf("the followers of a running task listed the units %d times, want none", got)
	}
	start := time.Now()
	ends(r, "/a", cldExited, 0, "inactive")
	for over, _ := end.ended(); !over; over, _ = end.ended() {
		if time.Since(start) > 50*time.Millisecond {
			t.Fatal("the check does not know of the end 50 ms after its change")
		}
		time.Sleep(time.Millisecond)
	}
	if rest, err := io.ReadAll(last.Body); err != nil || len(rest) != 0 {
		t.Fatalf("the rest %q, %v; want a clean end", rest, err)
	}
}

// listCounter counts the listings that the manager gives.
type listCounter struct {
	*fakeManager
	lists atomic.Int64
}

func (c *listCounter) List(ctx context.Context, patterns ...string) ([]Unit, error) {
	c.lists.Add(1)
	return c.fakeManager.List(ctx, patterns...)
}

// A Start that fails takes its task from the log with no event. A check of its
// end learns of that too.
func TestTheCheckOfTheEndOfATaskThatDidNotStartEnds(t *testing.T) {
	r, _, _, _ := outputRunner(t, 0)
	p := mustRealmPath(t, "/a")
	r.ev().expect(p, nil)
	end := r.watchEnd(p, &answer{id: "a"})
	defer end.release()
	time.Sleep(20 * time.Millisecond)
	if over, err := end.ended(); over || err != nil {
		t.Fatalf("a task that Start makes: %v, %v", over, err)
	}
	r.ev().forget(p)
	eventually(t, "the end", func() bool { over, _ := end.ended(); return over })

	// So does a task that goes with its slice before a signal showed it.
	q := mustRealmPath(t, "/b")
	r.ev().expect(q, nil)
	gone := r.watchEnd(q, &answer{id: "b"})
	defer gone.release()
	time.Sleep(20 * time.Millisecond)
	r.ev().apply(Change{Unit: sliceUnitOf("/b"), Removed: true})
	eventually(t, "the end of the removed task", func() bool { over, _ := gone.ended(); return over })
}

// A task that truncates its file below the end that the answer promised, or
// below a place that the follow has reached, cuts the follow: the bytes that
// the follow would send from the smaller file are not the output.
func TestAFollowThatSeesTheFileShrinkIsCut(t *testing.T) {
	for _, c := range []struct {
		name  string
		after func(t *testing.T, out string, w *followed)
	}{
		{"before the first read", nil},
		{"behind the place that the follow reached", func(t *testing.T, out string, w *followed) {
			eventually(t, "the bytes", func() bool { return len(w.bytes()) == 100 })
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, _, _, out := outputRunner(t, 0)
			o := r.outputs()
			printed(t, out, "a", sequence(0, 100))
			a, _ := o.open("a")
			defer o.release(a)
			w := &followed{}
			if c.after == nil {
				if err := os.Truncate(filepath.Join(out, "a"), 40); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan error, 1)
			go func() {
				done <- a.follow(context.Background(), w, func() (bool, error) { return false, nil })
			}()
			if c.after != nil {
				c.after(t, out, w)
				if err := os.Truncate(filepath.Join(out, "a"), 50); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case err := <-done:
				if err != errShrunk {
					t.Fatalf("the follow ended with %v, want %v", err, errShrunk)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("the follow goes on from the smaller file, after %d bytes", len(w.bytes()))
			}
		})
	}
}

// A stop of the Runner cuts each follow at once, whatever its task does, and
// a Runner that starts after it serves the kept bytes.
func TestACloseOfTheRunnerCutsEachFollowAndANewRunnerServesTheKeptBytes(t *testing.T) {
	m := &endable{fakeManager: newFake()}
	out := t.TempDir()
	r := &Runner{PodmanSocket: m.service(t), Manager: m, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out, OutputLimit: 1 << 10}
	m.add("/a", "sealab task", "active")
	runs(r, "/a")
	printed(t, out, "a", []byte("one\n"))
	sock := servicetest.Listen(t, service.Handler(r.Services()...))
	resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(`{"id":"a","follow":true}`))
	defer resp.Body.Close()
	if _, err := io.ReadFull(resp.Body, make([]byte, 4)); err != nil {
		t.Fatal(err)
	}
	r.Close()
	got := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(resp.Body)
		got <- err
	}()
	select {
	case err := <-got:
		if err == nil {
			t.Fatal("a follow that the stop of the Runner ended came to a clean end")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the stop of the Runner leaves its follow open")
	}
	o := r.outputs()
	eventually(t, "the release of the check of the end", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		return len(o.ends) == 0
	})

	m2 := &endable{fakeManager: newFake()}
	m2.add("/a", "sealab task", "active")
	m2.over.Store(true)
	r2 := &Runner{Manager: m2, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out, OutputLimit: 1 << 10}
	again := servicetest.Post(t, servicetest.Listen(t, service.Handler(r2.Services()...)), "/", outputPath, strings.NewReader(`{"id":"a","follow":true}`))
	defer again.Body.Close()
	if b, err := io.ReadAll(again.Body); err != nil || string(b) != "one\n" {
		t.Fatalf("a new Runner served %q, %v; want the kept bytes and a clean end", b, err)
	}
}

// outputFrom calls Output with a body and returns the answer.
func outputFrom(t *testing.T, h http.Handler, body string) (int, http.Header, []byte) {
	t.Helper()
	w := servicetest.Serve(h, "/", "POST", outputPath, body)
	return w.Code, w.Header(), w.Body.Bytes()
}

// A from counts the bytes of stdout alone: a call for stderr with a from above
// 0 is refused, with follow and without it, and a from of 0 is no from.
func TestOutputOfStderrRefusesAFrom(t *testing.T) {
	_, h, f, out := outputRunner(t, 64<<10)
	f.add("/a", "sealab task", "active")
	printed(t, out, "a.stderr", sequence(0, 200<<10))
	// The task has ended: a follow that is not refused ends at once.
	f.units["sealab-realm-a.service"] = Unit{Name: "sealab-realm-a.service", Description: "sealab task", Active: "failed"}
	for _, body := range []string{`{"id":"a","stream":"stderr","from":1}`, `{"id":"a","stream":"stderr","from":1,"follow":true}`} {
		code, _, got := outputFrom(t, h, body)
		if code != http.StatusBadRequest || !strings.Contains(string(got), "invalid_argument") || !strings.Contains(string(got), "stdout alone") {
			t.Errorf("%s: answer %d %s, want invalid_argument that says from counts the bytes of stdout alone", body, code, got)
		}
	}
	if code, _, _ := outputFrom(t, h, `{"id":"a","stream":"stderr","from":0}`); code != http.StatusOK {
		t.Errorf("a from of 0: answer %d", code)
	}
}

// A lines counts the lines of stderr and of tether alone: a call for stdout
// with a lines above 0 is refused, and so is a lines below 0 for stdout and for
// stderr.
func TestOutputRefusesALinesThatStdoutCannotTake(t *testing.T) {
	_, h, f, out := outputRunner(t, 64<<10)
	f.add("/a", "sealab task", "active")
	printed(t, out, "a", []byte("x"))
	for _, c := range []struct{ body, say string }{
		{`{"id":"a","lines":1}`, "stderr and of tether alone"},
		{`{"id":"a","stream":"stdout","lines":1}`, "stderr and of tether alone"},
		{`{"id":"a","stream":"stderr","lines":-1}`, "lines"},
		{`{"id":"a","lines":-1}`, "lines"},
	} {
		code, _, got := outputFrom(t, h, c.body)
		if code != http.StatusBadRequest || !strings.Contains(string(got), "invalid_argument") || !strings.Contains(string(got), c.say) {
			t.Errorf("%s: answer %d %s, want invalid_argument that says %q", c.body, code, got, c.say)
		}
	}
	if code, _, _ := outputFrom(t, h, `{"id":"a","lines":0}`); code != http.StatusOK {
		t.Errorf("a lines of 0: answer %d", code)
	}
}

// A from beyond the size of the output says that the output is shorter than
// the caller's count, and does not say that the task truncated it: a caller that
// never saw those bytes only counted too high.
func TestOutputWithFromBeyondTheSizeIsAnErrorThatClaimsNoTruncation(t *testing.T) {
	_, h, f, out := outputRunner(t, 0)
	f.add("/a", "sealab task", "active")
	printed(t, out, "a", []byte("12345"))
	for _, body := range []string{`{"id":"a","from":6}`, `{"id":"a","from":6,"follow":true}`} {
		code, _, got := outputFrom(t, h, body)
		if code != http.StatusBadRequest || !strings.Contains(string(got), "invalid_argument") || !strings.Contains(string(got), "shorter") || strings.Contains(string(got), "truncated") {
			t.Fatalf("%s: answer %d %s", body, code, got)
		}
		if !strings.Contains(string(got), `"message":"from is 6, and the output of the task is shorter: it has 5 bytes"`) {
			t.Fatalf("%s: the message is not the one clause: %s", body, got)
		}
	}
	if code, _, got := outputFrom(t, h, `{"id":"a","from":-1}`); code != http.StatusBadRequest || !strings.Contains(string(got), "from") {
		t.Fatalf("a negative from: answer %d %s", code, got)
	}
}

// The check of a task's end belongs to the task's file. An id that comes back
// while a follower of the removed task still holds its file gets a check of
// its own, which does not say that the task has ended.
func TestAnIdThatComesBackWhileAnOldFollowerHoldsOnHasACheckOfItsOwn(t *testing.T) {
	m := &endable{fakeManager: newFake()}
	out := t.TempDir()
	r := &Runner{PodmanSocket: m.service(t), Manager: m, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out}
	o := r.outputs()
	m.add("/a", "sealab task", "active")
	m.r = r
	runs(r, "/a")
	printed(t, out, "a", []byte("old\n"))
	pathOf := func() service.RealmPath {
		byID, err := r.realms(t.Context(), service.RootPath())
		if err != nil || byID["a"] == nil {
			t.Fatalf("the task a: %v", err)
		}
		return byID["a"].path
	}
	old, err := o.open("a")
	if err != nil {
		t.Fatal(err)
	}
	defer o.release(old)
	oldEnd := r.watchEnd(pathOf(), old)
	defer oldEnd.release()
	// The task ends, and its follower holds on.
	m.end()
	eventually(t, "the old check's end", func() bool { over, _ := oldEnd.ended(); return over })
	os.Remove(filepath.Join(out, "a"))
	m.over.Store(false)
	unloads(r, "/a")
	runs(r, "/a")
	printed(t, out, "a", []byte("new\n"))
	fresh, err := o.open("a")
	if err != nil {
		t.Fatal(err)
	}
	defer o.release(fresh)
	freshEnd := r.watchEnd(pathOf(), fresh)
	defer freshEnd.release()
	time.Sleep(3 * followPoll)
	if over, err := freshEnd.ended(); over || err != nil {
		t.Fatalf("the task that runs has ended: %v, %v", over, err)
	}
}

// A follow checks for the close of its context before it sends a part and
// before it ends cleanly.
func TestAFollowEndsAtTheCloseOfItsContextAndNeverCleanly(t *testing.T) {
	t.Run("before a clean end", func(t *testing.T) {
		r, _, _, out := outputRunner(t, 0)
		o := r.outputs()
		printed(t, out, "a", []byte("x"))
		a, _ := o.open("a")
		defer o.release(a)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := a.follow(ctx, &followed{}, func() (bool, error) { return true, nil })
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the follow ended with %v, want the end of its context", err)
		}
	})
	t.Run("between two parts", func(t *testing.T) {
		r, _, _, out := outputRunner(t, 0)
		o := r.outputs()
		printed(t, out, "a", sequence(0, 5*outputChunk))
		a, _ := o.open("a")
		defer o.release(a)
		ctx, cancel := context.WithCancel(t.Context())
		w := &cancelAfterWrite{cancel: cancel}
		err := a.follow(ctx, w, func() (bool, error) { return true, nil })
		if !errors.Is(err, context.Canceled) || w.n != outputChunk {
			t.Fatalf("the follow ended with %v after %d bytes, want the end of its context after one part", err, w.n)
		}
	})
}

// cancelAfterWrite ends a context at its first write.
type cancelAfterWrite struct {
	cancel context.CancelFunc
	n      int
}

func (c *cancelAfterWrite) Write(b []byte) (int, error) {
	c.n += len(b)
	c.cancel()
	return len(b), nil
}

// A stop of the Runner lets go of a follower that reads nothing: its write is
// blocked, and the stop ends it at once, long before the grace of a shutdown.
func TestACloseOfTheRunnerLetsGoOfAFollowerThatReadsNothing(t *testing.T) {
	m := &endable{fakeManager: newFake()}
	out := t.TempDir()
	r := &Runner{PodmanSocket: m.service(t), Manager: m, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out}
	m.add("/a", "sealab task", "active")
	runs(r, "/a")
	printed(t, out, "a", sequence(0, DefaultOutputLimit))
	sock := servicetest.Listen(t, service.Handler(r.Services()...))
	resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(`{"id":"a","follow":true}`))
	defer resp.Body.Close()
	o := r.outputs()
	eventually(t, "the check of the end of the follow", func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		return len(o.ends) == 1
	})
	// The follower has read nothing: the bytes fill the buffers of the
	// connection, and the write blocks.
	time.Sleep(200 * time.Millisecond)
	start := time.Now()
	r.Close()
	for {
		o.mu.Lock()
		n := len(o.ends)
		o.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Since(start) > 2*time.Second {
			t.Fatal("the follow whose write is blocked outlives the stop of the Runner by 2 s")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// failable is a manager whose List fails once broken is set.
type failable struct {
	*fakeManager
	broken atomic.Bool
}

func (f *failable) List(ctx context.Context, patterns ...string) ([]Unit, error) {
	if f.broken.Load() {
		return nil, errors.New("systemd does not answer")
	}
	return f.fakeManager.List(ctx, patterns...)
}

// While the Runner cannot learn of a task's end from its watch, a follow asks
// systemd once, and waits for the watch. It ends cleanly once the Runner has
// listed the task and its end.
func TestAFollowWithNoWatchAsksOnceAndEndsWhenTheRunnerListsTheEnd(t *testing.T) {
	for _, name := range []string{"it has not listed yet", "its subscription ends", "it cannot subscribe again"} {
		t.Run(name, func(t *testing.T) {
			m := &listCounter{fakeManager: newFake()}
			lm := &lockedList{listCounter: m}
			w := newFakeWatcher()
			out := t.TempDir()
			r := &Runner{PodmanSocket: m.service(t), Manager: lm, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out, OutputLimit: 1 << 10}
			r.Watcher = w
			var refuse *refusing
			if name == "it cannot subscribe again" {
				refuse = &refusing{fakeWatcher: w}
				r.Watcher = refuse
			}
			m.add("/a", "sealab task", "active")
			printed(t, out, "a", []byte("one\n"))
			sock := servicetest.Listen(t, service.Handler(r.Services()...))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			p := mustRealmPath(t, "/a")
			known := func() bool { _, known, _ := r.ev().over(p); return known }
			var ch chan Change
			gate := make(chan struct{})
			if name != "it has not listed yet" {
				go r.Watch(ctx)
				ch = w.next(t)
				waitUntil(t, known)
			}
			resp, read := follow(t, sock, `{"id":"a","follow":true}`)
			read("one\n")
			before := m.lists.Load()
			switch name {
			case "its subscription ends":
				// The next subscription waits.
				w.mu.Lock()
				w.gate = gate
				w.mu.Unlock()
				close(ch)
			case "it cannot subscribe again":
				refuse.on.Store(true)
				close(ch)
			}
			time.Sleep(300 * time.Millisecond)
			// The follow asked once, or twice where a try to subscribe
			// failed at once after the subscription ended.
			most := int64(1)
			if refuse != nil {
				most = 2
			}
			if got := m.lists.Load() - before; got > most {
				t.Fatalf("the follow listed the units %d times in 300 ms with no watch, want at most %d", got, most)
			}
			lm.fail("/a")
			switch name {
			case "it has not listed yet":
				go r.Watch(ctx)
			case "its subscription ends":
				close(gate)
			case "it cannot subscribe again":
				// The next try to subscribe fails too, and the
				// follow asks again.
			}
			got := make(chan error, 1)
			go func() {
				rest, err := io.ReadAll(resp.Body)
				if err == nil && len(rest) != 0 {
					err = fmt.Errorf("more bytes: %q", rest)
				}
				got <- err
			}()
			select {
			case err := <-got:
				if err != nil {
					t.Fatalf("%v; want a clean end", err)
				}
			case <-time.After(5 * time.Second):
				cancel()
				r.Close()
				t.Fatal("the follow stays open after its task ended")
			}
		})
	}
}

// refusing is a Watcher that refuses each subscription once on is set.
type refusing struct {
	*fakeWatcher
	on atomic.Bool
}

func (w *refusing) Watch(ctx context.Context, owns func(unit string) bool) (Subscription, error) {
	if w.on.Load() {
		return Subscription{}, errors.New("the bus refuses")
	}
	return w.fakeWatcher.Watch(ctx, owns)
}

// lockedList is a listCounter whose task can fail while the Runner lists.
type lockedList struct {
	*listCounter
	mu sync.Mutex
}

func (m *lockedList) List(ctx context.Context, patterns ...string) ([]Unit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.listCounter.List(ctx, patterns...)
}

func (m *lockedList) fail(p string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.add(p, "sealab task", "failed")
}

// A follow whose check of the task's end fails after the first bytes does not
// end cleanly: a clean end says that the task ended and that every byte was
// sent, and the check cannot say it. The client sees a cut and asks again.
func TestAFollowWhoseCheckOfTheEndFailsAfterItsFirstBytesIsCut(t *testing.T) {
	m := &failable{fakeManager: newFake()}
	w := newFakeWatcher()
	out := t.TempDir()
	r := &Runner{PodmanSocket: m.service(t), Manager: m, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out, OutputLimit: 1 << 10, Watcher: w}
	m.add("/a", "sealab task", "active")
	printed(t, out, "a", []byte("one\n"))
	sock := servicetest.Listen(t, service.Handler(r.Services()...))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go r.Watch(ctx)
	ch := w.next(t)
	p := mustRealmPath(t, "/a")
	waitUntil(t, func() bool { _, known, _ := r.ev().over(p); return known })
	resp, read := follow(t, sock, `{"id":"a","follow":true}`)
	read("one\n")
	// The listing after a reload fails, and so does the question.
	m.broken.Store(true)
	yes, no := true, false
	ch <- Change{Reloading: &yes}
	ch <- Change{Reloading: &no}
	if rest, err := io.ReadAll(resp.Body); err == nil {
		t.Fatalf("a follow whose check of the end failed ended as a clean stream, after %q", rest)
	}
}

// The result is the first limit bytes of the file <id>.
func TestStandardOutputKeepsItsFirstBytesAndTheRunnerCountsTheRest(t *testing.T) {
	const limit = 64 << 10
	_, h, f, out := outputRunner(t, limit)
	f.add("/a", "sealab task", "active")
	printed(t, out, "a", sequence(0, limit+1000))
	code, hdr, got := outputOf(t, h, "/", "a")
	if code != http.StatusOK || !bytes.Equal(got, sequence(0, limit)) || hdr.Get(OutputDroppedHeader) != "0" ||
		hdr.Get("Content-Length") != strconv.Itoa(limit) {
		t.Fatalf("answer %d with %d bytes, %s %q: want the first %d bytes", code, len(got), OutputDroppedHeader, hdr.Get(OutputDroppedHeader), limit)
	}
	var run Task
	call(t, h, "/"+ReadService+"/Get", `{"id":"a"}`, &run)
	if run.OutputKept != limit || run.OutputDropped != 1000 {
		t.Fatalf("Get gives kept %d and dropped %d, want %d and 1000", run.OutputKept, run.OutputDropped, limit)
	}
}

// A from from the limit to the size is a start past the kept bytes: the answer
// is empty, and Output-Dropped is that from. A from above the size is refused.
func TestOutputOfStandardOutputWithFromPastTheKeptBytesIsEmpty(t *testing.T) {
	const limit = 64 << 10
	_, h, f, out := outputRunner(t, limit)
	f.add("/a", "sealab task", "active")
	printed(t, out, "a", sequence(0, limit+1000))
	for _, from := range []int64{limit - 10, limit, limit + 500, limit + 1000} {
		code, hdr, got := outputFrom(t, h, fmt.Sprintf(`{"id":"a","from":%d}`, from))
		var want []byte
		if from < limit {
			want = sequence(from, limit-from)
		}
		if code != http.StatusOK || !bytes.Equal(got, want) || hdr.Get(OutputDroppedHeader) != strconv.FormatInt(from, 10) {
			t.Fatalf("from %d: answer %d with %d bytes, %s %q", from, code, len(got), OutputDroppedHeader, hdr.Get(OutputDroppedHeader))
		}
	}
	if code, _, _ := outputFrom(t, h, fmt.Sprintf(`{"id":"a","from":%d}`, limit+1001)); code != http.StatusBadRequest {
		t.Fatalf("a from above the size: answer %d", code)
	}
}

// A follow of standard output sends no byte at or past the limit, and ends
// after the task's end.
func TestAFollowOfStandardOutputSendsNoByteAtOrPastTheLimit(t *testing.T) {
	const limit = 64 << 10
	r, _, _, out := outputRunner(t, limit)
	o := r.outputs()
	printed(t, out, "a", sequence(0, limit-5))
	a, err := o.open("a")
	if err != nil {
		t.Fatal(err)
	}
	defer o.release(a)
	var got bytes.Buffer
	polls := 0
	err = a.follow(t.Context(), &got, func() (bool, error) {
		polls++
		if polls == 1 {
			printed(t, out, "a", sequence(limit-5, 3*outputChunk))
			return false, nil
		}
		return true, nil
	})
	if err != nil || !bytes.Equal(got.Bytes(), sequence(0, limit)) {
		t.Fatalf("the follow gave %d bytes and %v: want the first %d bytes", got.Len(), err, limit)
	}
}

// The member stream is stdout, stderr or tether when it is there, and stdout
// when it is not. Any other value is refused: an empty string and null too.
func TestOutputRefusesAStreamThatIsNeitherStdoutNorStderr(t *testing.T) {
	_, h, f, out := outputRunner(t, 0)
	f.add("/a", "sealab task", "active")
	printed(t, out, "a", []byte("x"))
	for _, stream := range []string{`""`, `null`, `"bogus"`, `"STDERR"`, `1`, `["stdout"]`, `true`} {
		w := servicetest.Serve(h, "/", "POST", outputPath, `{"id":"a","stream":`+stream+`}`)
		if w.Code != http.StatusBadRequest {
			t.Errorf("stream %s: answer %d", stream, w.Code)
		}
	}
	for _, body := range []string{`{"id":"a"}`, `{"id":"a","stream":"stdout"}`, `{"id":"a","stream":"stderr"}`} {
		if w := servicetest.Serve(h, "/", "POST", outputPath, body); w.Code != http.StatusOK {
			t.Errorf("%s: answer %d", body, w.Code)
		}
	}
}

// Get gives the counts of stdout from its file, and none of stderr.
func TestGetGivesTheCountsOfStdoutAlone(t *testing.T) {
	_, h, f, out := outputRunner(t, 4)
	f.add("/a", "sealab task", "active")
	printed(t, out, "a", sequence(0, 6))
	var run Task
	call(t, h, "/"+ReadService+"/Get", `{"id":"a"}`, &run)
	if run.OutputKept != 4 || run.OutputDropped != 2 {
		t.Fatalf("Get gives %+v: want 4 kept and 2 dropped of standard output", run)
	}
	w := call(t, h, "/"+ReadService+"/Get", `{"id":"a"}`, nil)
	if strings.Contains(w.Body.String(), "stderr_") {
		t.Fatalf("Get gives %s: want no count of standard error", w.Body.String())
	}
}

// An answer holds the generation of its task by its file <id>: the key of the
// check of the end names the inode, and an answer of a task that was removed is
// no longer current when its id comes back.
func TestAnAnswerKeysTheGenerationOfItsTask(t *testing.T) {
	r, _, _, _ := outputRunner(t, 0)
	o := r.outputs()
	if _, err := o.create("a"); err != nil {
		t.Fatal(err)
	}
	old, _ := o.open("a")
	defer o.release(old)
	if old.key().ino == 0 {
		t.Fatalf("key %v: want one with an inode", old.key())
	}
	if err := o.removeNow("a"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.create("a"); err != nil {
		t.Fatal(err)
	}
	if old.current() {
		t.Fatal("an answer of the removed task is current after its id came back")
	}
	fresh, _ := o.open("a")
	defer o.release(fresh)
	if fresh.key() == old.key() {
		t.Fatal("a later task of the id shares the key of the removed one")
	}
}

// lockedManager is a fakeManager whose units a follow can list while a Stop or
// a Remove changes them, as systemd's can be.
type lockedManager struct {
	*fakeManager
	mu sync.Mutex
}

func (m *lockedManager) List(ctx context.Context, patterns ...string) ([]Unit, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fakeManager.List(ctx, patterns...)
}

func (m *lockedManager) Stop(ctx context.Context, stem string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fakeManager.Stop(ctx, stem)
}

func (m *lockedManager) StopServices(ctx context.Context, stem string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fakeManager.StopServices(ctx, stem)
}

// A follow that is open when the Runner's own Stop and Remove end and remove
// its task ends cleanly, and its answer holds every byte that the file held at
// the end, also when the Remove deletes the file before the follow has read
// it all. The client reads one byte and no more until the Remove is done, so the
// follow is blocked in the middle of the file.
func TestAFollowOfATaskThatARemoveEndsAndRemovesHasEveryByteOfItsFile(t *testing.T) {
	r, h, f, out := outputRunner(t, 1<<30)
	r.Manager = &lockedManager{fakeManager: f}
	f.add("/a", "sealab task", "active")
	runs(r, "/a")
	want := sequence(0, 16<<20)
	printed(t, out, "a", want)
	sock := servicetest.Listen(t, service.Handler(r.Services()...))
	resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(`{"id":"a","follow":true}`))
	defer resp.Body.Close()
	first := make([]byte, 1)
	if _, err := io.ReadFull(resp.Body, first); err != nil {
		t.Fatal(err)
	}
	call(t, h, "/sealab.runner.Write/Stop", `{"id":"a"}`, &struct{}{})
	ends(r, "/a", cldExited, 137, "failed")
	call(t, h, "/sealab.runner.Write/Remove", `{"id":"a"}`, &struct{}{})
	unloads(r, "/a")
	if _, err := os.Lstat(filepath.Join(out, "a")); !os.IsNotExist(err) {
		t.Fatalf("the Remove left the file: %v", err)
	}
	type result struct {
		rest []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		rest, err := io.ReadAll(resp.Body)
		done <- result{rest, err}
	}()
	select {
	case got := <-done:
		if all := append(first, got.rest...); got.err != nil || !bytes.Equal(all, want) {
			t.Fatalf("the follow gave %d bytes of %d, error %v; want every byte and a clean end", len(all), len(want), got.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the follow stays open after its task was removed")
	}
}
