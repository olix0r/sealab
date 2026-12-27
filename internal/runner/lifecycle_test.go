package runner

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// The tests of this file are about the life of one id's files: a file is made
// on a fresh inode, read and punched through one descriptor, and removed with
// its task. An id is unique on the host, so the cases where an id comes back
// are made by hand.

// swapList is a manager whose next List calls swap, before or after it takes
// its listing.
type swapList struct {
	*fakeManager
	before bool
	swap   func()
}

func (s *swapList) List(ctx context.Context, patterns ...string) ([]Unit, error) {
	f := s.swap
	s.swap = nil
	if f != nil && s.before {
		f()
	}
	units, err := s.fakeManager.List(ctx, patterns...)
	if f != nil && !s.before {
		f()
	}
	return units, err
}

// comesBack clears the task /a/x with its file, and starts a task /b/x of the
// same id with a file of its own.
func comesBack(f *fakeManager, out string) func() {
	return func() {
		f.Stop(context.Background(), "sealab-realm-a-x")
		os.Remove(filepath.Join(out, "x"))
		f.add("/b/x", "sealab task", "active")
		os.WriteFile(filepath.Join(out, "x"), []byte("secret of /b/x"), 0o600)
	}
}

// Output never gives one task's bytes to a caller that sees another task of
// the same id, whichever side of the listing the id comes back on.
func TestOutputOfAnIDThatComesBackGivesNoByteOfTheOtherTask(t *testing.T) {
	for _, c := range []struct {
		before bool
		scope  string
		other  string
	}{
		// The listing finds /a/x, and then /b/x takes the id.
		{false, "/a", "secret of /b/x"},
		// /a/x's file is open, and then /b/x takes the id before the listing.
		{true, "/b", "secret of /a/x"},
	} {
		r, _, f, out := outputRunner(t, 0)
		for _, p := range []string{"/a", "/b", "/a/x"} {
			f.add(p, "sealab task", "active")
		}
		printed(t, out, "x", []byte("secret of /a/x"))
		r.Manager = &swapList{fakeManager: f, before: c.before, swap: comesBack(f, out)}
		h := service.Handler(r.Services()...)
		code, _, got := outputOf(t, h, c.scope, "x")
		if bytes.Contains(got, []byte(c.other)) {
			t.Errorf("swap before the listing %v: %s reads %q (%d)", c.before, c.scope, got, code)
		}
	}
}

// A pass punches a file by the size of that file, also when the id's file
// changed between its first look and its open.
func TestAPassNeverPunchesAFileByTheSizeOfAnother(t *testing.T) {
	const limit = 64 << 10
	r, _, _, out := outputRunner(t, limit)
	p := filepath.Join(out, "x")
	printed(t, out, "x", sequence(0, 2<<20))
	t.Cleanup(func() { lstat = os.Lstat })
	lstat = func(name string) (fs.FileInfo, error) {
		info, err := os.Lstat(name)
		if name == p {
			// The task is removed and its id comes back, with a short file.
			os.Remove(p)
			printed(t, out, "x", []byte("the start of a later run"))
		}
		return info, err
	}
	if err := r.outputs().free(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); string(got) != "the start of a later run" {
		t.Fatalf("the later task's file holds %q", got)
	}
}

// A Start refuses an id whose file or mark is still there, and leaves both as
// they are: they are an earlier task's, and its removal may still act on
// them.
func TestStartRefusesAnIDWhoseFileOrMarkIsStillThere(t *testing.T) {
	for _, name := range []string{"ab12", "ab12" + stoppedSuffix} {
		r, h, f, out := outputRunner(t, 0)
		os.Mkdir(filepath.Join(r.Realms, "ab12"), 0o700)
		printed(t, out, name, []byte("old"))
		w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ab12","image":"localhost/i"}`, nil)
		wantCode(t, w, service.AlreadyExists)
		if len(f.started) != 0 {
			t.Fatalf("with %s left: a unit started", name)
		}
		if b, _ := os.ReadFile(filepath.Join(out, name)); string(b) != "old" {
			t.Fatalf("with %s left: it now holds %q", name, b)
		}
		// The refused Start leaves no file that it made.
		left, _ := filepath.Glob(filepath.Join(out, "*"))
		left = slices.DeleteFunc(left, func(p string) bool { return filepath.Base(p) == seccompFile })
		if len(left) != 1 || filepath.Base(left[0]) != name {
			t.Fatalf("with %s left: the directory holds %v", name, left)
		}
	}
}

// A mark that cannot be removed does not leave the file of a Start that
// failed.
func TestAStartThatFindsAMarkLeavesNoFile(t *testing.T) {
	r, h, _, out := outputRunner(t, 0)
	os.Mkdir(filepath.Join(r.Realms, "ab12"), 0o700)
	// A mark that os.Remove cannot remove.
	os.MkdirAll(filepath.Join(out, "ab12"+stoppedSuffix, "x"), 0o700)
	w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ab12","image":"localhost/i"}`, nil)
	if w.Code == http.StatusOK {
		t.Fatalf("Start answered %d %s", w.Code, w.Body)
	}
	if _, err := os.Lstat(filepath.Join(out, "ab12")); !os.IsNotExist(err) {
		t.Fatalf("the file of a Start that failed is there: %v", err)
	}
}

// stopHook is a manager whose Stop and StopServices act as the fake's and then
// call during, or fail with err.
type stopHook struct {
	*fakeManager
	during func()
	err    error
}

func (s *stopHook) Stop(ctx context.Context, stem string) error {
	if s.err != nil {
		return s.err
	}
	err := s.fakeManager.Stop(ctx, stem)
	if s.during != nil {
		s.during()
	}
	return err
}

func (s *stopHook) StopServices(ctx context.Context, stem string) error {
	if s.err != nil {
		return s.err
	}
	err := s.fakeManager.StopServices(ctx, stem)
	if s.during != nil {
		s.during()
	}
	return err
}

// While a Remove is in progress, no task starts below the realm that it
// clears, and the id of a task that it clears cannot start again until its
// files are gone, so the Remove removes no later task's file.
func TestARemoveAdmitsNoTaskBelowItAndClearsNoLaterTask(t *testing.T) {
	r, _, f, out := outputRunner(t, 0)
	for _, id := range []string{"x", "y"} {
		os.Mkdir(filepath.Join(r.Realms, id), 0o700)
	}
	f.add("/a", "sealab realm with no task", "")
	f.add("/a/x", "sealab task", "active")
	printed(t, out, "x", []byte("x"))
	var below, again int
	h := service.Handler(r.Services()...)
	r.Manager = &stopHook{fakeManager: f, during: func() {
		// The units are gone, and the removal of the files has not begun.
		f.add("/a", "sealab realm with no task", "")
		below = callAs(t, h, "/a", "/sealab.runner.Write/Start", `{"id":"y","image":"localhost/i"}`, nil).Code
		f.Stop(context.Background(), "sealab-realm-a")
		again = call(t, h, "/sealab.runner.Write/Start", `{"id":"x","image":"localhost/i"}`, nil).Code
	}}
	h = service.Handler(r.Services()...)
	call(t, h, "/sealab.runner.Write/Remove", `{"id":"a"}`, &struct{}{})
	if below != http.StatusNotFound {
		t.Errorf("a Start below the realm that is being removed answered %d", below)
	}
	if again != http.StatusConflict {
		t.Errorf("a Start of a removed id whose file is there answered %d", again)
	}
	// After the Remove, both ids start again with files of their own.
	call(t, h, "/sealab.runner.Write/Start", `{"id":"x","image":"localhost/i"}`, &struct{}{})
	if _, err := os.Stat(filepath.Join(out, "x")); err != nil {
		t.Fatalf("the new task x has no file: %v", err)
	}
}

func TestCheckOutputRefusesADirectoryThatOthersCouldReach(t *testing.T) {
	dir := t.TempDir()
	os.Chmod(dir, 0o700)
	if err := CheckOutput(dir); err != nil {
		t.Fatalf("a directory of mode 0700: %v", err)
	}
	link := filepath.Join(t.TempDir(), "link")
	os.Symlink(dir, link)
	file := filepath.Join(t.TempDir(), "file")
	os.WriteFile(file, nil, 0o600)
	open := t.TempDir()
	os.Chmod(open, 0o755)
	for _, c := range []struct{ dir, want string }{
		{link, "is a link"},
		{file, "not a directory"},
		{open, "mode 0755"},
		{filepath.Join(dir, "none"), "no such file"},
	} {
		if err := CheckOutput(c.dir); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want an error with %q", c.dir, err, c.want)
		}
	}
}

func TestCheckOutputRefusesAFileSystemThatCannotPunch(t *testing.T) {
	real := punch
	t.Cleanup(func() { punch = real })
	punch = func(int, int64, int64) error { return syscall.EOPNOTSUPP }
	dir := t.TempDir()
	os.Chmod(dir, 0o700)
	err := CheckOutput(dir)
	if err == nil || !strings.Contains(err.Error(), "FALLOC_FL_PUNCH_HOLE") {
		t.Fatalf("CheckOutput: %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("the probe left %v", left)
	}
}

// A link or a FIFO in place of a task's file gives an error, and neither the
// bytes of the link's target nor a wait.
func TestOutputAndGetFollowNoLinkAndWaitOnNoFIFO(t *testing.T) {
	_, h, f, out := outputRunner(t, 0)
	f.add("/a", "sealab task", "active")
	f.add("/b", "sealab task", "active")
	secret := filepath.Join(t.TempDir(), "secret")
	os.WriteFile(secret, []byte("not the task's"), 0o600)
	os.Symlink(secret, filepath.Join(out, "a"))
	syscall.Mkfifo(filepath.Join(out, "b"), 0o600)
	type result struct {
		output, get int
		body        []byte
	}
	done := make(chan map[string]result, 1)
	go func() {
		got := map[string]result{}
		for _, id := range []string{"a", "b"} {
			w := servicetest.Serve(h, "/", "POST", outputPath, `{"id":"`+id+`"}`)
			g := servicetest.Serve(h, "/", "POST", "/"+ReadService+"/Get", `{"id":"`+id+`"}`)
			got[id] = result{w.Code, g.Code, w.Body.Bytes()}
		}
		done <- got
	}()
	select {
	case got := <-done:
		for id, res := range got {
			if res.output != http.StatusInternalServerError || res.get != http.StatusInternalServerError || bytes.Contains(res.body, []byte("not the task's")) {
				t.Errorf("%s: Output %d %q, Get %d; want internal for both", id, res.output, res.body, res.get)
			}
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a call waits on the FIFO")
	}
}

// A task that truncates its own output harms only that output: no count goes
// below zero, and an answer that the truncate cuts ends short.
func TestATaskThatTruncatesItsOutputGetsNoCountBelowZero(t *testing.T) {
	const limit = 64 << 10
	r, h, f, out := outputRunner(t, limit)
	f.add("/a", "sealab task", "active")
	p := filepath.Join(out, "a")
	printed(t, out, "a", sequence(0, 1<<20))
	r.outputs().free()
	a, err := r.outputs().open("a")
	if err != nil {
		t.Fatal(err)
	}
	os.Truncate(p, 100)
	var b bytes.Buffer
	if err := a.send(&b); err == nil {
		t.Fatalf("an answer that the truncate cut ended without an error, with %d bytes", b.Len())
	}
	r.outputs().release(a)
	printed(t, out, "a", []byte("more"))
	r.outputs().free()
	var task Task
	call(t, h, "/"+ReadService+"/Get", `{"id":"a"}`, &task)
	code, hdr, got := outputOf(t, h, "/", "a")
	if task.OutputKept < 0 || task.OutputDropped < 0 || task.OutputKept+task.OutputDropped != 104 || code != http.StatusOK ||
		int64(len(got)) != task.OutputKept || hdr.Get(OutputDroppedHeader) != strconv.FormatInt(task.OutputDropped, 10) {
		t.Fatalf("Get gives kept %d and dropped %d; Output %d with %d bytes and %v", task.OutputKept, task.OutputDropped, code, len(got), hdr)
	}
}

// An answer of stdout says in a header how many bytes the task printed before
// it, from the same look at the file as its length.
func TestAnAnswerOfOutputSaysHowManyBytesWereDroppedBeforeIt(t *testing.T) {
	_, h, f, out := outputRunner(t, 64<<10)
	f.add("/a", "sealab task", "active")
	printed(t, out, "a", sequence(0, 1000))
	code, hdr, got := outputFrom(t, h, `{"id":"a","from":100}`)
	if code != http.StatusOK || hdr.Get(OutputDroppedHeader) != "100" || !bytes.Equal(got, sequence(100, 900)) {
		t.Fatalf("answer %d with %d bytes and %s %q", code, len(got), OutputDroppedHeader, hdr.Get(OutputDroppedHeader))
	}
	_, hdr, _ = outputOf(t, h, "/", "zz")
	if hdr.Get(OutputDroppedHeader) != "" {
		t.Fatalf("an error has the header")
	}
}

// A Runner with a larger limit than the one that freed a file shows no byte of
// a hole as kept: the kept bytes of standard output end where its data ends,
// and the kept bytes of standard error start where its data starts. Standard
// output is checked after the task's end, as a Runner with a larger limit
// finds it.
func TestALargerLimitAfterARestartShowsNoHoleOfStandardOutputAsKeptBytes(t *testing.T) {
	const small, large = 64 << 10, 1 << 20
	r, _, f, out := outputRunner(t, small)
	f.add("/a", "sealab task", "failed")
	total := int64(large)
	printed(t, out, "a", sequence(0, total))
	if err := r.outputs().free(); err != nil {
		t.Fatal(err)
	}
	r2 := &Runner{Manager: f, Podman: "/usr/bin/podman", Realms: r.Realms, Output: out, OutputLimit: large}
	h2 := service.Handler(r2.Services()...)
	code, hdr, got := outputOf(t, h2, "/", "a")
	if code != http.StatusOK || int64(len(got)) > small+int64(4096) || !bytes.Equal(got, sequence(0, int64(len(got)))) || hdr.Get(OutputDroppedHeader) != "0" {
		t.Fatalf("answer %d with %d bytes: holes show as kept bytes", code, len(got))
	}
	var task Task
	call(t, h2, "/"+ReadService+"/Get", `{"id":"a"}`, &task)
	if task.OutputKept != int64(len(got)) || task.OutputDropped != total-int64(len(got)) {
		t.Fatalf("Get gives kept %d and dropped %d, and Output %d bytes of %d", task.OutputKept, task.OutputDropped, len(got), total)
	}
}

func TestALargerLimitAfterARestartShowsNoHoleAsKeptBytes(t *testing.T) {
	const small, large = 64 << 10, 1 << 20
	r, _, f, out := outputRunner(t, small)
	f.add("/a", "sealab task", "active")
	total := int64(2<<20 + 333)
	printed(t, out, "a.stderr", sequence(0, total))
	if err := r.outputs().free(); err != nil {
		t.Fatal(err)
	}
	r2 := &Runner{Manager: f, Podman: "/usr/bin/podman", Realms: r.Realms, Output: out, OutputLimit: large}
	h2 := service.Handler(r2.Services()...)
	code, _, got := outputOfErr(t, h2, "a")
	dropped := total - int64(len(got))
	if code != http.StatusOK || int64(len(got)) >= large || dropped+int64(len(got)) != total || !bytes.Equal(got, sequence(dropped, int64(len(got)))) {
		t.Fatalf("answer %d with %d bytes from %d: holes show as kept bytes, or the counts do not add up", code, len(got), dropped)
	}
}

// A removal of a file that fails is tried again by the next pass, once the
// name can go.
func TestARemoveThatCannotRemoveAFileTriesAgain(t *testing.T) {
	r, h, f, out := outputRunner(t, 0)
	f.add("/a", "sealab task", "failed")
	// A name that os.Remove cannot remove, until its content goes.
	os.MkdirAll(filepath.Join(out, "a", "x"), 0o700)
	call(t, h, "/sealab.runner.Write/Remove", `{"id":"a"}`, &struct{}{})
	if err := r.outputs().free(); err == nil {
		t.Fatal("a pass while the name cannot go reports no error")
	}
	os.Remove(filepath.Join(out, "a", "x"))
	if err := r.outputs().free(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(out, "a")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the name is still there: %v", err)
	}
	if len(r.outputs().pending) != 0 {
		t.Fatalf("still pending: %v", r.outputs().pending)
	}
}

// startHook is a manager whose Start calls before and then makes the unit.
type startHook struct {
	*fakeManager
	before func()
}

func (s *startHook) Start(ctx context.Context, unit, slice, desc string, cmd Command) error {
	s.before()
	return s.fakeManager.Start(ctx, unit, slice, desc, cmd)
}

func TestATaskWhoseUnitDoesNotExistYetIsStarting(t *testing.T) {
	f := newFake()
	realms := t.TempDir()
	os.Mkdir(filepath.Join(realms, "a"), 0o700)
	r := &Runner{Manager: f, Podman: "/usr/bin/podman", Realms: realms}
	r.ev().reconcile(nil, true)
	h := service.Handler(r.Services()...)
	cur := waitAs(t, h, "/", WaitInput{}).Cursor
	var got Task
	r.Manager = &startHook{fakeManager: f, before: func() {
		// The slice exists, and the unit does not.
		callAs(t, h, "/", "/sealab.runner.Read/Get", `{"id":"a"}`, &got)
		units, _ := f.List(context.Background(), names{}.patterns(service.RootPath())...)
		r.ev().reconcile(units, false)
	}}
	h = service.Handler(r.Services()...)
	call(t, h, "/sealab.runner.Write/Start", `{"id":"a","image":"localhost/i"}`, &struct{}{})
	if got.State != "starting" {
		t.Errorf("Get between the slice and the unit: state %q, want starting", got.State)
	}
	r.ev().apply(Change{Unit: unitOf("/a"), Active: "active"})
	wantEvents(t, waitAs(t, h, "/", WaitInput{Cursor: cur}).Events, Event{ID: "a", State: "running"})
}

// The first reconcile of a Runner makes no event, and a Start may be making a
// task while it lists. The task must not read as ended there, or the events of
// its start and of its real end are lost.
func TestTheFirstReconcileDuringAStartLosesNoEventOfTheTask(t *testing.T) {
	f := newFake()
	realms := t.TempDir()
	os.Mkdir(filepath.Join(realms, "a"), 0o700)
	r := &Runner{Manager: f, Podman: "/usr/bin/podman", Realms: realms, Watcher: newFakeWatcher()}
	r.Manager = &startHook{fakeManager: f, before: func() {
		units, _ := f.List(context.Background(), names{}.patterns(service.RootPath())...)
		r.ev().reconcile(units, true)
	}}
	h := service.Handler(r.Services()...)
	call(t, h, "/sealab.runner.Write/Start", `{"id":"a","image":"localhost/i"}`, &struct{}{})
	cur := waitAs(t, h, "/", WaitInput{}).Cursor
	r.ev().apply(Change{Unit: unitOf("/a"), Active: "active"})
	ends(r, "/a", cldExited, 3, "failed")
	wantEvents(t, waitAs(t, h, "/", WaitInput{Cursor: cur}).Events,
		Event{ID: "a", State: "running"},
		Event{ID: "a", State: "failed", ExitCode: code(3), Reason: "self"})
}

// A unit's first signal is inactive, before its start job runs. After a
// reconcile that read the task as starting from its slice alone, that signal
// is no end: the task ends once, as failed, and Get says the same.
func TestAnInactiveUnitBeforeItsStartIsNoEnd(t *testing.T) {
	f := newFake()
	realms := t.TempDir()
	os.Mkdir(filepath.Join(realms, "a"), 0o700)
	r := &Runner{Manager: f, Podman: "/usr/bin/podman", Realms: realms, Watcher: newFakeWatcher()}
	r.Manager = &startHook{fakeManager: f, before: func() {
		units, _ := f.List(context.Background(), names{}.patterns(service.RootPath())...)
		r.ev().reconcile(units, true)
	}}
	h := service.Handler(r.Services()...)
	call(t, h, "/sealab.runner.Write/Start", `{"id":"a","image":"localhost/i"}`, &struct{}{})
	cur := waitAs(t, h, "/", WaitInput{}).Cursor
	r.ev().apply(Change{Unit: unitOf("/a"), Active: "inactive"})
	runs(r, "/a")
	ends(r, "/a", cldExited, 3, "failed")
	f.units["sealab-realm-a.service"] = Unit{Name: "sealab-realm-a.service", Description: "sealab task", Active: "failed", ExitCode: code(3)}
	wantEvents(t, waitAs(t, h, "/", WaitInput{Cursor: cur}).Events,
		Event{ID: "a", State: "running"},
		Event{ID: "a", State: "failed", ExitCode: code(3), Reason: "self"})
	var task Task
	call(t, h, "/"+ReadService+"/Get", `{"id":"a"}`, &task)
	if task.State != StateFailed || task.ExitCode == nil || *task.ExitCode != 3 {
		t.Fatalf("Get gives %s", show(task))
	}
}

// reconcile is reconcileSince of units listed now.
func (e *events) reconcile(units []Unit, first bool) {
	since := e.enter()
	defer e.leave()
	e.reconcileSince(units, first, since)
}
