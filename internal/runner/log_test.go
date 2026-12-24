package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// fakeJournal stands for the journal that journalctl reads: the entries of one
// logger, oldest first. Its read serves a Manager.Read of journalctl: with
// --reverse, the entries newest first, and with --follow, the entries after the
// cursor and then each later one, until ctx ends and then EOF.
type fakeJournal struct {
	mu      sync.Mutex
	entries []string
	argvs   [][]string
	wake    chan struct{}
	// early makes a follow end at once after the entries that it holds, as a
	// journalctl that dies does.
	early bool
}

func newFakeJournal() *fakeJournal { return &fakeJournal{wake: make(chan struct{})} }

// say adds a line to the journal, with a JSON entry as journalctl prints it.
func (j *fakeJournal) say(message string) { j.add(message, "") }

// add adds an entry whose _LINE_BREAK is lineBreak, when it is not empty.
func (j *fakeJournal) add(message, lineBreak string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	m, _ := json.Marshal(message)
	lb := ""
	if lineBreak != "" {
		lb = fmt.Sprintf(`,"_LINE_BREAK":%q`, lineBreak)
	}
	j.entries = append(j.entries, fmt.Sprintf(`{"MESSAGE":%s%s,"__CURSOR":"c%d"}`, m, lb, len(j.entries)+1))
	close(j.wake)
	j.wake = make(chan struct{})
}

func (j *fakeJournal) argvOf(i int) []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.argvs[i]
}

func (j *fakeJournal) read(ctx context.Context, argv []string) io.ReadCloser {
	j.mu.Lock()
	j.argvs = append(j.argvs, argv)
	j.mu.Unlock()
	if slices.Contains(argv, "--reverse") {
		j.mu.Lock()
		defer j.mu.Unlock()
		var b strings.Builder
		for _, e := range slices.Backward(j.entries) {
			b.WriteString(e + "\n")
		}
		return io.NopCloser(strings.NewReader(b.String()))
	}
	next := 0
	for _, a := range argv {
		if c, ok := strings.CutPrefix(a, "--after-cursor=c"); ok {
			next, _ = strconv.Atoi(c)
		}
	}
	pr, pw := io.Pipe()
	go func() {
		defer pw.Close()
		for {
			j.mu.Lock()
			batch, wake := slices.Clone(j.entries[next:]), j.wake
			j.mu.Unlock()
			for _, e := range batch {
				if _, err := io.WriteString(pw, e+"\n"); err != nil {
					return
				}
			}
			next += len(batch)
			if j.early || ctx.Err() != nil && len(batch) == 0 {
				return
			}
			select {
			case <-wake:
			case <-ctx.Done():
			}
		}
	}()
	return pr
}

// logRunner returns a Runner whose manager's reads come from the journal j, and
// whose task a runs until the test sets over.
func logRunner(t *testing.T, limit int64, j *fakeJournal) (*Runner, *endable, string) {
	t.Helper()
	m := &endable{fakeManager: newFake()}
	m.readAnswer = j.read
	out := t.TempDir()
	r := &Runner{Manager: m, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out, OutputLimit: limit, Journalctl: "/usr/bin/journalctl"}
	m.add("/a", "sealab task", "active")
	printed(t, out, "a", nil)
	return r, m, servicetest.Listen(t, service.Handler(r.Services()...))
}

// A Start starts the task's logger before the task's unit, in the top slice,
// with the task's id as its identifier, and the task's standard error is the
// pipe that the logger reads: the logger's input reads what the task writes,
// and ends with EOF when the task's last copy of the pipe closes.
func TestStartStartsTheLoggerBeforeTheTaskWithThePipeAsItsStandardError(t *testing.T) {
	h, f, _ := newRunner(t, "ab12")
	f.keepStderr = true
	call(t, h, "/sealab.runner.Write/Start", `{"id":"ab12","image":"localhost/i"}`, &struct{}{})
	logger, unit := "sealab-log-ab12.service", "sealab-realm-ab12.service"
	if want := []string{"sealab.slice", "sealab-realm.slice", "sealab-realm-ab12.slice", logger, unit}; !slices.Equal(f.order, want) {
		t.Fatalf("made %q, want %q", f.order, want)
	}
	lc := f.loggers[logger]
	if lc.slice != "sealab.slice" || lc.identifier != "ab12" {
		t.Fatalf("the logger is in %q with the identifier %q, want sealab.slice and ab12", lc.slice, lc.identifier)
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
// so no stop of a stem and no watch reaches it.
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

// Output of stderr gives the end of the journal's bytes that fit in the limit,
// in the journal's order, with its length and no header Output-Dropped. It
// reads the journal of the logger's unit by the exact field, newest first.
func TestOutputOfStderrGivesTheTailOfTheJournal(t *testing.T) {
	j := newFakeJournal()
	for _, line := range []string{"first", "bb", "ccc"} {
		j.say(line)
	}
	_, _, sock := logRunner(t, 8, j)
	resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(`{"id":"a","stream":"stderr"}`))
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || string(got) != "bb\nccc\n" || resp.ContentLength != int64(len(got)) {
		t.Fatalf("answer %d with %q, length %d, %v: want the last lines that fit in 8 bytes", resp.StatusCode, got, resp.ContentLength, err)
	}
	if _, ok := resp.Header[OutputDroppedHeader]; ok {
		t.Fatalf("the answer has the header %s", OutputDroppedHeader)
	}
	want := []string{"/usr/bin/journalctl", "--user", "--output=json", "--all", "--quiet", "--reverse", "_SYSTEMD_USER_UNIT=sealab-log-a.service"}
	if got := j.argvOf(0); !slices.Equal(got, want) {
		t.Fatalf("the Runner read the journal with %q, want %q", got, want)
	}
}

// A lines of 1 gives the last line, with follow and without it.
func TestOutputOfStderrWithLinesGivesTheLastLines(t *testing.T) {
	j := newFakeJournal()
	for _, line := range []string{"first", "bb", "ccc"} {
		j.say(line)
	}
	_, _, sock := logRunner(t, 100, j)
	for _, c := range []struct{ body, want string }{
		{`{"id":"a","stream":"stderr","lines":1}`, "ccc\n"},
		{`{"id":"a","stream":"stderr","lines":2}`, "bb\nccc\n"},
		{`{"id":"a","stream":"stderr","lines":0}`, "first\nbb\nccc\n"},
	} {
		resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(c.body))
		got, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || string(got) != c.want || resp.ContentLength != int64(len(got)) {
			t.Errorf("%s: answer %d with %q, length %d, %v; want %q", c.body, resp.StatusCode, got, resp.ContentLength, err, c.want)
		}
	}
}

// A log with no entry gives an empty answer, with its length.
func TestOutputOfStderrOfALogWithNoEntryIsEmpty(t *testing.T) {
	_, _, sock := logRunner(t, 0, newFakeJournal())
	resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(`{"id":"a","stream":"stderr"}`))
	defer resp.Body.Close()
	got, err := io.ReadAll(resp.Body)
	if err != nil || len(got) != 0 || resp.ContentLength != 0 {
		t.Fatalf("answer %d with %q, length %d, %v", resp.StatusCode, got, resp.ContentLength, err)
	}
}

// A call for stderr of a task outside the scope is not found, as for stdout:
// the journal is read only for a task that the scope holds.
func TestOutputOfStderrOfATaskOutsideTheScopeIsNotFoundAndReadsNoJournal(t *testing.T) {
	j := newFakeJournal()
	j.say("secret")
	m := &endable{fakeManager: newFake()}
	m.readAnswer = j.read
	out := t.TempDir()
	r := &Runner{Manager: m, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out}
	m.add("/a", "sealab task", "active")
	m.add("/b", "sealab task", "active")
	printed(t, out, "b", nil)
	w := servicetest.Serve(service.Handler(r.Services()...), "/a", "POST", outputPath, `{"id":"b","stream":"stderr"}`)
	wantCode(t, w, service.NotFound)
	if len(m.reads) != 0 {
		t.Fatalf("the Runner read the journal: %q", m.reads)
	}
}

// A follow of stderr sends the tail, then each line that the journal gains
// after the tail's newest entry, and ends cleanly once the task has ended and
// the read has given what the journal held.
func TestAFollowOfStderrEndsCleanlyAfterTheEndOfTheTaskAndTheEOFOfTheRead(t *testing.T) {
	j := newFakeJournal()
	j.say("one")
	j.say("two")
	_, m, sock := logRunner(t, 0, j)
	resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(`{"id":"a","stream":"stderr","follow":true}`))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Length") != "" {
		t.Fatalf("answer %d with headers %v", resp.StatusCode, resp.Header)
	}
	read := func(n int) string {
		b := make([]byte, n)
		if _, err := io.ReadFull(resp.Body, b); err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read(8); got != "one\ntwo\n" {
		t.Fatalf("the tail %q", got)
	}
	j.say("three")
	if got := read(6); got != "three\n" {
		t.Fatalf("a later line %q", got)
	}
	j.say("four")
	m.over.Store(true)
	rest, err := io.ReadAll(resp.Body)
	if err != nil || string(rest) != "four\n" {
		t.Fatalf("the rest %q and %v, want the last line and a clean end", rest, err)
	}
	want := []string{"/usr/bin/journalctl", "--user", "--output=json", "--all", "--quiet", "--follow", "--synchronize-on-exit=yes", "--after-cursor=c2", "_SYSTEMD_USER_UNIT=sealab-log-a.service"}
	if got := j.argvOf(1); !slices.Equal(got, want) {
		t.Fatalf("the follow read the journal with %q, want %q", got, want)
	}
}

// A follow with a lines of 1 sends the last line as its first part, then each
// line that the journal gains after the cursor of that line.
func TestAFollowOfStderrWithLinesBoundsItsFirstPart(t *testing.T) {
	j := newFakeJournal()
	j.say("one")
	j.say("two")
	_, m, sock := logRunner(t, 0, j)
	resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(`{"id":"a","stream":"stderr","follow":true,"lines":1}`))
	defer resp.Body.Close()
	read := func(n int) string {
		b := make([]byte, n)
		if _, err := io.ReadFull(resp.Body, b); err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read(4); got != "two\n" {
		t.Fatalf("the first part %q, want the last line", got)
	}
	j.say("three")
	if got := read(6); got != "three\n" {
		t.Fatalf("a later line %q", got)
	}
	m.over.Store(true)
	if rest, err := io.ReadAll(resp.Body); err != nil || len(rest) != 0 {
		t.Fatalf("the rest %q and %v, want a clean end", rest, err)
	}
	if got := j.argvOf(1); !slices.Contains(got, "--after-cursor=c2") {
		t.Fatalf("the follow read the journal with %q, want --after-cursor=c2", got)
	}
}

// A follow of a log with no entry reads all lines from the start.
func TestAFollowOfStderrOfALogWithNoEntryReadsFromTheStart(t *testing.T) {
	j := newFakeJournal()
	_, m, sock := logRunner(t, 0, j)
	resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(`{"id":"a","stream":"stderr","follow":true}`))
	defer resp.Body.Close()
	j.say("late")
	got := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, got); err != nil || string(got) != "late\n" {
		t.Fatalf("the first line %q and %v", got, err)
	}
	m.over.Store(true)
	if rest, err := io.ReadAll(resp.Body); err != nil || len(rest) != 0 {
		t.Fatalf("the rest %q and %v, want a clean end", rest, err)
	}
	if !slices.Contains(j.argvOf(1), "--lines=all") {
		t.Fatalf("the follow read the journal with %q, want --lines=all", j.argvOf(1))
	}
}

// A follow whose read ends before the task has ended is cut, and not a clean
// end: a clean end says that the task ended and that every line was sent.
func TestAFollowOfStderrWhoseReadEndsWhileTheTaskRunsIsCut(t *testing.T) {
	j := newFakeJournal()
	j.say("one")
	j.early = true
	_, _, sock := logRunner(t, 0, j)
	resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(`{"id":"a","stream":"stderr","follow":true}`))
	defer resp.Body.Close()
	rest, err := io.ReadAll(resp.Body)
	if err == nil {
		t.Fatalf("a follow whose read ended while the task ran came to a clean end, after %q", rest)
	}
}

// A read of the journal that fails is internal, and says nothing of the
// journal's own words.
func TestOutputOfStderrWhoseReadFailsIsInternal(t *testing.T) {
	m := &endable{fakeManager: newFake()}
	m.readAnswer = func(context.Context, []string) io.ReadCloser {
		return io.NopCloser(strings.NewReader("not json\n"))
	}
	out := t.TempDir()
	r := &Runner{Manager: m, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out}
	m.add("/a", "sealab task", "active")
	printed(t, out, "a", nil)
	w := servicetest.Serve(service.Handler(r.Services()...), "/", "POST", outputPath, `{"id":"a","stream":"stderr"}`)
	wantCode(t, w, service.Internal)
}

// The followers of the two streams of one task share one check of its end.
func TestTheFollowersOfBothStreamsOfATaskShareOneCheckOfItsEnd(t *testing.T) {
	r, _, sock := logRunner(t, 0, newFakeJournal())
	for _, body := range []string{`{"id":"a","follow":true}`, `{"id":"a","stream":"stderr","follow":true}`} {
		resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(body))
		defer resp.Body.Close()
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

// The task's logger runs the cat that the Runner is given.
func TestTheLoggerRunsTheCatOfTheRunner(t *testing.T) {
	f := newFake()
	r := &Runner{Manager: f, Podman: "/usr/bin/podman", Realms: t.TempDir(), Cat: "/nix/bin/cat"}
	if err := os.Mkdir(filepath.Join(r.Realms, "ab12"), 0o700); err != nil {
		t.Fatal(err)
	}
	h := service.Handler(r.Services()...)
	call(t, h, "/sealab.runner.Write/Start", `{"id":"ab12","image":"localhost/i"}`, &struct{}{})
	if got := f.loggers["sealab-log-ab12.service"].cat; got != "/nix/bin/cat" {
		t.Fatalf("the logger runs %q, want /nix/bin/cat", got)
	}
}

// The Runner reads the journal with the journalctl that it is given.
func TestTheJournalIsReadWithTheJournalctlOfTheRunner(t *testing.T) {
	j := newFakeJournal()
	r, _, sock := logRunner(t, 0, j)
	r.Journalctl = "/nix/bin/journalctl"
	resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(`{"id":"a","stream":"stderr"}`))
	defer resp.Body.Close()
	if _, err := io.ReadAll(resp.Body); err != nil {
		t.Fatal(err)
	}
	if got := j.argvOf(0)[0]; got != "/nix/bin/journalctl" {
		t.Fatalf("the Runner read the journal with %q, want /nix/bin/journalctl", got)
	}
}
