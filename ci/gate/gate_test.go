package main

import (
	"cmp"
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"go/format"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/internal/itemservice"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// repo is the remote of a test: a small module in place of sealab.
type repo struct {
	t   *testing.T
	dir string
	// marks holds the files by which a test of the module knows that it has
	// run: once fails when it makes the file, and passes when the file is
	// there.
	marks string
}

const onceFunc = `
func once(t *testing.T, path string) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		f.Close()
		t.Fatal("the first time of ", filepath.Base(path))
	}
}
`

// flaky is the source of a test file whose test name fails once, until its
// mark is there.
func (r *repo) flaky(pkg, name string) string {
	return fmt.Sprintf("package %s\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n\t\"testing\"\n)\n\nfunc %s(t *testing.T) { once(t, %q) }\n%s",
		pkg, name, filepath.Join(r.marks, pkg+name), onceFunc)
}

func newRepo(t *testing.T) *repo {
	t.Helper()
	r := &repo{t: t, dir: t.TempDir(), marks: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	r.commit("main", map[string]string{
		"go.mod": "module example.test/m\n\ngo 1.27\n",
		"a/a_test.go": `package a

import "testing"

func TestPass(t *testing.T) {}

func TestSkip(t *testing.T) { t.Skip("no podman here") }

func TestSub(t *testing.T) {
	t.Run("one", func(*testing.T) {})
	t.Run("two", func(*testing.T) {})
}
`,
		"f/f_test.go": r.flaky("f", "TestFlaky"),
	})
	r.mark("fTestFlaky")
	return r
}

// mark makes the file by which a flaky test passes.
func (r *repo) mark(name string) {
	if err := os.WriteFile(filepath.Join(r.marks, name), nil, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) unmark(name string) {
	if err := os.Remove(filepath.Join(r.marks, name)); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir, "-c", "user.name=t", "-c", "user.email=t@example.test"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit puts files, formatted, on branch, which it makes from main when it is
// not there, and returns the id. A file whose name starts with "raw:" keeps its
// form.
func (r *repo) commit(branch string, files map[string]string) string {
	r.t.Helper()
	if branch != "main" {
		r.git("checkout", "-q", "-B", branch, "main")
		defer r.git("checkout", "-q", "main")
	}
	for name, text := range files {
		data := []byte(text)
		if raw, ok := strings.CutPrefix(name, "raw:"); ok {
			name = raw
		} else if strings.HasSuffix(name, ".go") {
			var err error
			if data, err = format.Source(data); err != nil {
				r.t.Fatalf("%s: %v", name, err)
			}
		}
		path := filepath.Join(r.dir, name)
		os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	r.git("add", "-A")
	r.git("commit", "-q", "--allow-empty", "-m", branch)
	return r.git("rev-parse", "HEAD")
}

// standin is a stand-in for /sys/task: a task of it runs the suite in this
// process, as the task of the gate runs it with its args.
type standin struct {
	mu     sync.Mutex
	tasks  map[string]*standinTask
	spawns []map[string]any
	// hold, when not nil, holds each task before it runs.
	hold chan struct{}
	// end, when not empty, is the state in which each task ends, with no run.
	end string
	// order are the commits of the runs, as they started.
	order []string
	// stopped are the tasks of each Stop.
	stopped []string
	// holdOf and endOf are hold and end for the tasks of one command, such as
	// "suite", by the command.
	holdOf map[string]chan struct{}
	endOf  map[string]string
	// refused is the command of which each Spawn is refused.
	refused string
	// after, when not nil, runs at the end of each task, with its args.
	after func(args []string)
}

type standinTask struct {
	state string
	done  chan struct{}
}

func (s *standin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Realm, Image, Label, Task, Workdir string
		Args                               []string
		Env                                map[string]string
	}
	body, _ := io.ReadAll(r.Body)
	json.Unmarshal(body, &in)
	s.mu.Lock()
	task := s.tasks[in.Task]
	s.mu.Unlock()
	switch r.URL.Path {
	case "/Spawn":
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.tasks[in.Label] != nil {
			service.WriteError(w, service.Errorf(service.AlreadyExists, "the label is taken"))
			return
		}
		if in.Args[1] == s.refused {
			service.WriteError(w, service.Errorf(service.InvalidArgument, "no device kvm"))
			return
		}
		var all map[string]any
		json.Unmarshal(body, &all)
		// The Linker takes no env that is not an object, as null is not.
		if env, ok := all["env"]; ok {
			if _, object := env.(map[string]any); !object {
				service.WriteError(w, service.Errorf(service.InvalidArgument, "the body does not fit inputSchema at env: want object"))
				return
			}
		}
		s.spawns = append(s.spawns, all)
		if in.Args[1] == "suite" {
			head, _ := exec.Command("git", "-C", in.Workdir, "rev-parse", "HEAD").Output()
			s.order = append(s.order, strings.TrimSpace(string(head)))
		}
		t := &standinTask{state: "running", done: make(chan struct{})}
		s.tasks[in.Label] = t
		hold, end := cmp.Or(s.holdOf[in.Args[1]], s.hold), cmp.Or(s.endOf[in.Args[1]], s.end)
		go func() {
			defer close(t.done)
			if hold != nil {
				<-hold
			}
			s.mu.Lock()
			stopped := t.state == "stopped"
			s.mu.Unlock()
			if stopped {
				return
			}
			state := end
			if state == "" {
				state = "exited"
				if run(in.Args[1:]) != 0 {
					state = "failed"
				}
				if s.after != nil {
					s.after(in.Args[1:])
				}
			}
			s.mu.Lock()
			t.state = state
			s.mu.Unlock()
		}()
		io.WriteString(w, `{"id":"abcdefgh"}`)
	case "/Show", "/Wait":
		if task == nil {
			service.WriteError(w, service.Errorf(service.NotFound, "no task"))
			return
		}
		if r.URL.Path == "/Wait" {
			select {
			case <-task.done:
			case <-time.After(100 * time.Millisecond):
			}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		fmt.Fprintf(w, `{"id":"abcdefgh","state":%q}`, task.state)
	case "/Stop":
		if task == nil {
			service.WriteError(w, service.Errorf(service.NotFound, "no task"))
			return
		}
		s.mu.Lock()
		s.stopped = append(s.stopped, in.Task)
		task.state = "stopped"
		s.mu.Unlock()
		io.WriteString(w, `{"done":true}`)
	case "/Remove":
		s.mu.Lock()
		delete(s.tasks, in.Task)
		s.mu.Unlock()
		io.WriteString(w, `{}`)
	default:
		service.WriteError(w, service.Errorf(service.NotFound, "no endpoint"))
	}
}

func (s *standin) started() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.spawns)
}

// harness is a gate with its remote and its stand-ins.
type harness struct {
	*repo
	linker *connecttest.Linker
	tasks  *standin
	cfg    config
	g      *gate
	// stop ends the worker of g, as a stop of the daemon does.
	stop func()
	// logTo, when not nil, gets the log of g in place of the output of the test.
	logTo io.Writer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{repo: newRepo(t), linker: connecttest.New(t), tasks: &standin{tasks: map[string]*standinTask{}}}
	h.linker.Serve("/sys/task", "h2c", h.tasks)
	h.cfg = config{Name: "gate", State: t.TempDir(), Work: t.TempDir(), Crates: t.TempDir(), Fetch: "fetch", Realm: "suite", Image: "dev", Remote: h.repo.dir, Socket: h.linker.Socket}
	h.start(t)
	return h
}

func (h *harness) start(t *testing.T) {
	t.Helper()
	to := h.logTo
	if to == nil {
		to = t.Output()
	}
	g, err := newGate(h.cfg, slog.New(slog.NewTextHandler(to, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.work(ctx)
	}()
	h.g, h.stop = g, sync.OnceFunc(func() {
		cancel()
		<-done
	})
	t.Cleanup(h.stop)
}

func (h *harness) check(t *testing.T, commit string, again bool) Result {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	res, err := h.g.check(ctx, checkInput{Commit: commit, Again: again})
	if err != nil {
		t.Fatalf("Check %s: %v", commit, err)
	}
	return res
}

// daily0 gives the result of a run of the commit as the run of the day, which
// has -race.
func (h *harness) daily0(t *testing.T, commit string) Result {
	t.Helper()
	h.stop()
	h.g.mu.Lock()
	h.g.st.Queue = []entry{{Commit: commit, Full: true, Daily: true}}
	err := h.g.save()
	h.g.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	h.start(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	res, err := h.g.check(ctx, checkInput{Commit: commit, Full: true})
	if err != nil {
		t.Fatalf("Check %s: %v", commit, err)
	}
	return res
}

// names are the package and the test of each failure, sorted.
func names(failures []Failure) []string {
	var all []string
	for _, f := range failures {
		all = append(all, f.Package+" "+f.Test)
	}
	slices.Sort(all)
	return all
}

func await(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(time.Minute); !cond(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no " + what)
		}
	}
}

func TestACheckRunsTheSuiteOnceAndKeepsTheResult(t *testing.T) {
	h := newHarness(t)
	id := h.git("rev-parse", "main")
	res := h.check(t, id[:8], false)
	if res.Commit != id || res.Result != passed || res.Passed != 5 || res.Failed != 0 || res.NotRun != 1 || len(res.Failures) != 0 || len(res.Flaky) != 0 || res.Machine != noMachine {
		t.Errorf("the result: %+v", res)
	}
	spawn := h.tasks.spawns[0]
	if env, _ := spawn["env"].(map[string]any); spawn["realm"] != "suite" || spawn["image"] != "dev" || env["GOCACHE"] != filepath.Join(h.cfg.Work, "gocache") {
		t.Errorf("the task: %v", spawn)
	}
	if again := h.check(t, id, false); again.Seconds != res.Seconds || h.tasks.started() != 1 {
		t.Errorf("a commit with a result ran again: %d tasks", h.tasks.started())
	}
	if h.check(t, id, true); h.tasks.started() != 2 {
		t.Errorf("again: %d tasks", h.tasks.started())
	}
	out, err := h.g.log(t.Context(), commitInput{Commit: id[:8]})
	for _, want := range []string{"--- PASS: TestPass", "example.test/m/a TestSkip: ", "no podman here", "== machine\n" + noMachine} {
		if err != nil || !strings.Contains(out.Log, want) {
			t.Errorf("Log: %v, no %q in:\n%s", err, want, out.Log)
		}
	}
	list, err := h.g.list(t.Context(), none{})
	if err != nil || list.Running != nil || len(list.Waiting) != 0 || len(list.Results) != 1 || list.Results[0].Commit != id {
		t.Errorf("List: %+v, %v", list, err)
	}
}

func TestAFlakyTestOfMainPassesTheCommitAndIsFiled(t *testing.T) {
	h := newHarness(t)
	items, err := itemservice.New("ci", t.TempDir(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	inner := items.Handler()
	h.linker.Discovery(`{"services":[{"service":"/items/ci","protocol":"`+itemservice.Protocol+`"}]}`, nil)
	h.linker.Serve("/items/ci", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/ci" + r.URL.Path
		r.Header.Set(service.ScopeHeader, "/")
		inner.ServeHTTP(w, r)
	}))
	item := func() string {
		return servicetest.Serve(inner, "/", "POST", "/ci/List", "{}").Body.String()
	}
	h.unmark("fTestFlaky")
	id := h.git("rev-parse", "main")
	res := h.check(t, id, false)
	if !slices.ContainsFunc(res.Slowest, func(p Part) bool { return p.Name == "rest" }) {
		t.Errorf("the slowest parts: %+v", res.Slowest)
	}
	if res.Result != passed || len(res.Failures) != 0 || !slices.Equal(names(res.Flaky), []string{"example.test/m/f TestFlaky"}) || res.Failed != 1 {
		t.Errorf("the result: %+v", res)
	}
	flakes, err := h.g.flakes(t.Context(), none{})
	if err != nil || len(flakes.Flakes) != 1 {
		t.Fatalf("Flakes: %+v, %v", flakes, err)
	}
	if f := flakes.Flakes[0]; f.Test != "TestFlaky" || f.Flaked != 1 || f.Runs != 1 || f.NewFlaky || !slices.Equal(f.Commits, []string{id}) || !strings.Contains(f.Said, "the first time") {
		t.Errorf("the flake: %+v", f)
	}
	await(t, "item", func() bool { return strings.Contains(item(), "flaky-tests") })
	if got := item(); !strings.Contains(got, `"for":"sealab"`) || !strings.Contains(got, "example.test/m/f TestFlaky") {
		t.Errorf("the item: %s", got)
	}
	h.check(t, id, true)
	if flakes, _ := h.g.flakes(t.Context(), none{}); flakes.Flakes[0].Flaked != 1 || flakes.Flakes[0].Runs != 2 {
		t.Errorf("after a run with no flake: %+v", flakes.Flakes[0])
	}
}

func TestANewTestThatIsFlakyFailsTheCommit(t *testing.T) {
	h := newHarness(t)
	// main has a test of the name TestPass, but not in this package.
	id := h.commit("change", map[string]string{"b/b_test.go": h.flaky("b", "TestPass")})
	res := h.check(t, id, false)
	if res.Result != failed || len(res.Flaky) != 0 || len(res.Failures) != 1 {
		t.Fatalf("the result: %+v", res)
	}
	if f := res.Failures[0]; f.Package != "example.test/m/b" || f.Test != "TestPass" || !f.NewFlaky || !strings.Contains(f.Text, "the first time") {
		t.Errorf("the failure: %+v", f)
	}
	if flakes, _ := h.g.flakes(t.Context(), none{}); len(flakes.Flakes) != 1 || !flakes.Flakes[0].NewFlaky {
		t.Errorf("Flakes: %+v", flakes)
	}
}

func TestWhatFailsOutsideATestOrTwiceFailsTheCommit(t *testing.T) {
	h := newHarness(t)
	id := h.commit("change", map[string]string{
		"c/c_test.go": "package c\n\nimport \"testing\"\n\nfunc TestBad(t *testing.T) { t.Error(\"always\") }\n",
		// A race after the tests, beside a failed test: testing says
		// nothing of it, and only the report of the detector does. The
		// race is there in the second try of TestOnce too.
		"d/d_test.go": `package d

import (
	"os"
	"testing"
	"time"
)

var v int

func TestOnce(t *testing.T) { once(t, "` + filepath.Join(h.marks, "d") + `") }

func TestMain(m *testing.M) {
	code := m.Run()
	go func() { v = 1 }()
	v = 2
	time.Sleep(10 * time.Millisecond)
	os.Exit(code)
}
`,
		"d/once_test.go": "package d\n\nimport (\n\t\"os\"\n\t\"path/filepath\"\n\t\"testing\"\n)\n" + onceFunc,
		"e/e_test.go": `package e

import "testing"

func TestBoom(t *testing.T) { panic("boom") }

func TestNever(t *testing.T) {}
`,
		"raw:g/g.go": "package g\nimport \"fmt\"\nfunc F() {   fmt.Printf(\"%d\", \"x\") }\n",
	})
	res := h.daily0(t, id)
	want := []string{" gofmt", " vet", "example.test/m/c TestBad", "example.test/m/d ", "example.test/m/d TestOnce", "example.test/m/e ", "example.test/m/e TestBoom", "example.test/m/g "}
	if res.Result != failed || !slices.Equal(names(res.Failures), want) || res.NotRun != 2 {
		t.Errorf("the result: %s %d, the failures %q and flaky %q, want %q", res.Result, res.NotRun, names(res.Failures), names(res.Flaky), want)
	}
	for _, f := range res.Failures {
		// A second try with a race does not clear a test.
		if f.NewFlaky {
			t.Errorf("new_flaky of %s %s", f.Package, f.Test)
		}
		if f.Package == "example.test/m/d" && f.Test == "" && !strings.Contains(f.Text, "WARNING: DATA RACE") {
			t.Errorf("the race: %q", f.Text)
		}
	}
}

// A panic ends the test binary, and no test of its package has a second try,
// also one that would pass then.
func TestAPanicHasNoSecondTry(t *testing.T) {
	h := newHarness(t)
	id := h.commit("change", map[string]string{"b/b_test.go": fmt.Sprintf(`package b

import (
	"os"
	"testing"
)

func TestBoom(t *testing.T) {
	if f, err := os.OpenFile(%q, os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		f.Close()
		panic("boom")
	}
}
`, filepath.Join(h.marks, "boom"))})
	res := h.check(t, id, false)
	out, err := h.g.log(t.Context(), commitInput{Commit: id})
	if res.Result != failed || len(res.Flaky) != 0 || err != nil || strings.Contains(out.Log, "== again") {
		t.Errorf("the result: %+v, %v, the log:\n%s", res, err, out.Log)
	}
	for _, f := range res.Failures {
		if f.NewFlaky {
			t.Errorf("new_flaky of %s %s", f.Package, f.Test)
		}
	}
	if flakes, _ := h.g.flakes(t.Context(), none{}); len(flakes.Flakes) != 0 {
		t.Errorf("Flakes: %+v", flakes)
	}
}

// main is the remote's main when the run starts: not when the caller asks, and
// not when the run ends.
func TestMainIsTheRemotesMainAtTheStartOfTheRun(t *testing.T) {
	h := newHarness(t)
	h.tasks.hold = make(chan struct{})
	first := h.git("rev-parse", "main")
	late := h.commit("change", map[string]string{"b/b_test.go": h.flaky("b", "TestLate")})
	var all sync.WaitGroup
	var res Result
	all.Go(func() { h.check(t, first, false) })
	await(t, "task", func() bool { return h.tasks.started() == 1 })
	all.Go(func() { res = h.check(t, late, false) })
	await(t, "queue", func() bool { l, _ := h.g.list(t.Context(), none{}); return len(l.Waiting) == 1 })
	// main gets the test before the run of late starts.
	h.git("merge", "-q", "--ff-only", "change")
	h.tasks.hold <- struct{}{}
	await(t, "second task", func() bool { return h.tasks.started() == 2 })
	// main loses it again while that run is under way.
	h.git("rm", "-q", "b/b_test.go")
	h.git("commit", "-q", "-m", "drop")
	if err := h.g.git.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.tasks.hold <- struct{}{}
	all.Wait()
	if res.Result != passed || !slices.Equal(names(res.Flaky), []string{"example.test/m/b TestLate"}) {
		t.Errorf("the result: %+v", res)
	}
}

// A short id of two commits says so.
func TestAShortIDOfTwoCommits(t *testing.T) {
	h := newHarness(t)
	tree := h.git("rev-parse", "main^{tree}")
	seen := map[string]string{}
	var short string
	var both []string
	for i := 0; short == ""; i++ {
		body := fmt.Sprintf("tree %s\nauthor t <t@example.test> 0 +0000\ncommitter t <t@example.test> 0 +0000\n\n%d\n", tree, i)
		prefix := fmt.Sprintf("%x", sha1.Sum(fmt.Appendf(nil, "commit %d\x00%s", len(body), body)))[:4]
		if other, ok := seen[prefix]; ok {
			short, both = prefix, []string{other, body}
		}
		seen[prefix] = body
	}
	for i, body := range both {
		cmd := exec.Command("git", "-C", h.dir, "hash-object", "-t", "commit", "-w", "--stdin")
		cmd.Stdin = strings.NewReader(body)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		h.git("tag", fmt.Sprintf("twin%d", i), strings.TrimSpace(string(out)))
	}
	_, err := h.g.check(t.Context(), checkInput{Commit: short})
	want := "the id " + short + " names more than one commit: give more of it"
	if e, ok := err.(*service.Error); !ok || e.Code != service.InvalidArgument || e.Message != want {
		t.Errorf("Check %s: %v", short, err)
	}
}

// A result has a bound on its failures, and says how many it leaves out.
func TestAResultHoldsFiftyFailures(t *testing.T) {
	h := newHarness(t)
	h.stop()
	res := &Result{Commit: "c", Result: failed, Flaky: []Failure{}}
	for i := range maxFailures + 3 {
		res.Failures = append(res.Failures, Failure{Package: "p", Test: fmt.Sprint("Test", i)})
	}
	h.g.finish(entry{Commit: "c"}, res, &report{}, nil)
	got := h.g.st.Results[0].Failures
	if len(got) != maxFailures+1 || got[maxFailures] != (Failure{Text: "3 more failures: Log has them"}) {
		t.Errorf("%d failures, the last %+v", len(got), got[len(got)-1])
	}
}

// The item names the tests that flaked in the last 7 days, the worst first.
func TestTheItemHasTheWorstFirstAndTheLastSevenDays(t *testing.T) {
	now := time.Now()
	old := now.Add(-recent - time.Hour)
	g := &gate{st: state{Flakes: []*flake{
		{testName: testName{"p", "TestOnce"}, At: []time.Time{now}},
		{testName: testName{"p", "TestOld"}, At: []time.Time{old, old, old}},
		{testName: testName{"p", "TestTwice"}, At: []time.Time{old, now, now}},
	}}}
	const want = "Flaky tests of the last 7 days, the worst first:\np TestTwice: 2\np TestOnce: 1"
	if got := g.whatFlaked(); got != want {
		t.Errorf("the item: %q", got)
	}
}

// The item has the runs of a part over budget, by the part that took longest.
func TestTheItemOfTheSlowRunsGroupsThemByTheirSlowestPart(t *testing.T) {
	now := time.Now()
	run := func(commit string, at time.Time, seconds int, part string) shortRun {
		return shortRun{commit, at, seconds, Part{part, seconds - 50}}
	}
	g := &gate{st: state{Short: []shortRun{
		run("old", now.Add(-recent-time.Hour), 900, "linker-5"),
		run("a", now, 300, "cli-3"),
		run("b", now, 301, "gate-1"),
		run("c", now, 1200, "nix build"),
		run("d", now, 400, "gate-1"),
	}}}
	const want = "In the last 7 days, 3 of 4 runs of a part took over 300 s. By the part that took longest:" +
		"\ngate-1: 2, the longest 400 s at d, with 350 s in that part" +
		"\nnix build: 1, the longest 1200 s at c, with 1150 s in that part"
	if got := g.whatSlow(); got != want {
		t.Errorf("the item: %q", got)
	}
	g.st.Short = g.st.Short[:2]
	if got := g.whatSlow(); got != "" {
		t.Errorf("the item with no slow run: %q", got)
	}
}

// A run of a part is kept with its time, and a whole one is not.
func TestTheGateKeepsTheTimeOfARunOfAPart(t *testing.T) {
	h := newHarness(t)
	h.stop()
	h.g.st.Short = []shortRun{{Commit: "old", At: time.Now().Add(-recent - time.Hour)}}
	parts := slowest([]Part{{"vet", 1}, {"cli-1", 40}, {"cli-3", 60}, {"rest", 2}, {"cli-2", 45}, {"gofmt", 0}, {strings.Repeat("x", 300), 50}})
	if len(parts) != 5 || parts[0] != (Part{"cli-3", 60}) || parts[1].Name != strings.Repeat("x", 100) || parts[4] != (Part{"rest", 2}) {
		t.Errorf("the slowest parts: %+v", parts)
	}
	whole := wholeCovers()
	h.g.finish(entry{Commit: "w"}, &Result{Commit: "w", Result: passed, Seconds: 900, Covers: &whole}, &report{}, nil)
	h.g.finish(entry{Commit: "s"}, &Result{Commit: "s", Result: passed, Seconds: 350, Slowest: parts, Covers: &Covers{}}, &report{}, nil)
	if got := h.g.st.Short; len(got) != 1 || got[0].Commit != "s" || got[0].Seconds != 350 || got[0].Slowest != parts[0] {
		t.Errorf("the runs of a part: %+v", got)
	}
}

// The gate closes its item when no test flaked.
func TestTheGateClosesItsItemWhenNoTestFlaked(t *testing.T) {
	h := newHarness(t)
	h.stop()
	var mu sync.Mutex
	var calls []string
	h.linker.Discovery(`{"services":[{"service":"/items/ci","protocol":"`+itemservice.Protocol+`"}]}`, nil)
	h.linker.Serve("/items/ci", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.URL.Path+" "+string(body))
		io.WriteString(w, `{}`)
	}))
	h.g.fileItem(t.Context())
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(calls, []string{`/Close {"key":"flaky-tests"}`}) {
		t.Errorf("the calls: %q", calls)
	}
}

func TestCallersShareARunAndRunsAreInTurn(t *testing.T) {
	h := newHarness(t)
	h.tasks.hold = make(chan struct{})
	first := h.git("rev-parse", "main")
	second := h.commit("change", map[string]string{"x": "x"})
	var all sync.WaitGroup
	results := make([]Result, 3)
	ask := func(i int, id string) {
		all.Go(func() { results[i] = h.check(t, id, false) })
	}
	ask(0, first)
	await(t, "task", func() bool { return h.tasks.started() == 1 })
	ask(1, second)
	await(t, "queue", func() bool { l, _ := h.g.list(t.Context(), none{}); return len(l.Waiting) == 1 })
	// A caller that leaves ends no run, and a second caller of a commit
	// joins it, also with again.
	ctx, cancel := context.WithCancel(t.Context())
	left := make(chan error)
	go func() {
		_, err := h.g.check(ctx, checkInput{Commit: second, Again: true})
		left <- err
	}()
	cancel()
	if err := <-left; err == nil {
		t.Error("a call that ended has no error")
	}
	ask(2, first)
	l, _ := h.g.list(t.Context(), none{})
	if l.Running == nil || l.Running.Commit != first || !slices.Equal(l.Waiting, []string{second}) {
		t.Errorf("List: %+v", l)
	}
	close(h.tasks.hold)
	all.Wait()
	if !slices.Equal(h.tasks.order, []string{first, second}) || results[0].Commit != first || results[2].Commit != first || results[1].Commit != second {
		t.Errorf("the tasks %v, the results %+v", h.tasks.order, results)
	}
}

// A commit of the merge queue goes ahead of the calls that wait, and not of the
// run that is under way. One that waits already moves up, and keeps its caller.
func TestACallWithFirstGoesAheadOfThoseThatWait(t *testing.T) {
	h := newHarness(t)
	h.tasks.hold = make(chan struct{})
	ids := []string{h.git("rev-parse", "main")}
	for _, name := range []string{"team1", "team2", "merge1", "merge2"} {
		ids = append(ids, h.commit(name, map[string]string{name: name}))
	}
	running, team1, team2, merge1, merge2 := ids[0], ids[1], ids[2], ids[3], ids[4]
	var all sync.WaitGroup
	waiting := func() []string { l, _ := h.g.list(t.Context(), none{}); return l.Waiting }
	ask := func(id string, first bool, want ...string) {
		t.Helper()
		all.Go(func() {
			if r, err := h.g.check(t.Context(), checkInput{Commit: id, First: first}); err != nil || r.Commit != id {
				t.Errorf("the result of %s: %+v, %v", id, r, err)
			}
		})
		await(t, "the line", func() bool { return slices.Equal(waiting(), want) })
	}
	ask(running, false)
	await(t, "task", func() bool { return h.tasks.started() == 1 })
	ask(team1, false, team1)
	ask(team2, false, team1, team2)
	ask(merge1, true, merge1, team1, team2)
	ask(merge2, true, merge1, merge2, team1, team2)
	ask(team2, true, merge1, merge2, team2, team1)
	// A call for the run under way, and one for a commit that is first already,
	// move nothing.
	ask(running, true, merge1, merge2, team2, team1)
	ask(merge1, true, merge1, merge2, team2, team1)
	close(h.tasks.hold)
	all.Wait()
	if want := []string{running, merge1, merge2, team2, team1}; !slices.Equal(h.tasks.order, want) {
		t.Errorf("the order %v, not %v", h.tasks.order, want)
	}
}

func TestANewStartJoinsTheTaskThatIsUnderWay(t *testing.T) {
	h := newHarness(t)
	h.tasks.hold = make(chan struct{})
	first := h.git("rev-parse", "main")
	second := h.commit("change", map[string]string{"x": "x"})
	for _, id := range []string{first, second} {
		ctx, cancel := context.WithCancel(t.Context())
		go h.g.check(ctx, checkInput{Commit: id})
		await(t, "entry", func() bool {
			l, _ := h.g.list(t.Context(), none{})
			return l.Running != nil && (id == first || len(l.Waiting) == 1)
		})
		cancel()
	}
	await(t, "task", func() bool { return h.tasks.started() == 1 })
	h.stop()
	h.start(t)
	l, _ := h.g.list(t.Context(), none{})
	if l.Running == nil || l.Running.Commit != first || !slices.Equal(l.Waiting, []string{second}) {
		t.Fatalf("the queue after a new start: %+v", l)
	}
	close(h.tasks.hold)
	if res := h.check(t, first, false); res.Result != passed {
		t.Errorf("the result: %+v", res)
	}
	h.check(t, second, false)
	if !slices.Equal(h.tasks.order, []string{first, second}) {
		t.Errorf("the tasks: %v", h.tasks.order)
	}
}

func TestARunThatBreaksIsAnErrorAndNoResult(t *testing.T) {
	h := newHarness(t)
	h.tasks.end = "stopped"
	id := h.git("rev-parse", "main")
	for i := range 2 {
		_, err := h.g.check(t.Context(), checkInput{Commit: id})
		if e, ok := err.(*service.Error); !ok || e.Code != service.Unavailable || !strings.Contains(e.Message, "stopped") {
			t.Errorf("Check: %v", err)
		}
		if h.tasks.started() != i+1 {
			t.Errorf("%d tasks", h.tasks.started())
		}
	}
	if l, _ := h.g.list(t.Context(), none{}); len(l.Results) != 0 || l.Running != nil {
		t.Errorf("List: %+v", l)
	}
}

// A panic that a test binary prints after its last line, as in a TestMain after
// m.Run, is a fault of the package: no test of it gets a second try.
func TestAPanicAfterTheTestsHasNoSecondTry(t *testing.T) {
	h := newHarness(t)
	id := h.commit("change", map[string]string{
		"b/b_test.go": h.flaky("b", "TestLate"),
		"b/main_test.go": fmt.Sprintf(`package b

import (
	"flag"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	// go test -list runs this too.
	if flag.Lookup("test.list").Value.String() == "" {
		if f, err := os.OpenFile(%q, os.O_CREATE|os.O_EXCL, 0o600); err == nil {
			f.Close()
			panic("after the tests")
		}
	}
	os.Exit(code)
}
`, filepath.Join(h.marks, "after")),
	})
	res := h.check(t, id, false)
	out, err := h.g.log(t.Context(), commitInput{Commit: id})
	if res.Result != failed || len(res.Flaky) != 0 || err != nil || strings.Contains(out.Log, "== again") {
		t.Errorf("the result: %+v, %v", res, err)
	}
	if i := slices.IndexFunc(res.Failures, func(f Failure) bool { return f.Test == "" }); i < 0 || !strings.HasPrefix(res.Failures[i].Text, "panic: after the tests") {
		t.Errorf("the failures: %+v", res.Failures)
	}
	if flakes, _ := h.g.flakes(t.Context(), none{}); len(flakes.Flakes) != 0 {
		t.Errorf("Flakes: %+v", flakes)
	}
}

// A test can leave a pipe where the gate reads a file of the run. The gate
// does not wait for a writer.
func TestAPipeHoldsNoRun(t *testing.T) {
	for name, c := range map[string]struct {
		// in is the path below the volume of the runs that the pipe takes.
		in    string
		fails bool
	}{
		"log":       {in: "run/" + logFile},
		"directory": {in: "run", fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			pipe := filepath.Join(h.cfg.Work, c.in)
			id := h.commit("change", map[string]string{"b/b_test.go": fmt.Sprintf(`package b

import (
	"os"
	"syscall"
	"testing"
)

func TestPipe(t *testing.T) {
	if err := os.RemoveAll(%[1]q); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(%[1]q, 0o600); err != nil {
		t.Fatal(err)
	}
}
`, pipe)})
			answer := make(chan error, 1)
			go func() {
				_, err := h.g.check(t.Context(), checkInput{Commit: id})
				answer <- err
			}()
			select {
			case err := <-answer:
				if (err != nil) != c.fails {
					t.Errorf("Check: %v", err)
				}
			case <-time.After(time.Minute):
				t.Error("the gate waits on the pipe")
				// A writer frees the gate, so that the test ends.
				f, err := os.OpenFile(pipe, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer f.Close()
				<-answer
			}
		})
	}
}

// lines holds what a log says.
type lines struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lines) count(sub string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.b.String(), sub)
}

// A remote that does not answer takes no commit out of the queue.
func TestACommitWaitsForARemoteThatDoesNotAnswer(t *testing.T) {
	h := newHarness(t)
	h.stop()
	id := h.git("rev-parse", "main")
	// The queue holds the commit, and the copy of the gate does not.
	if _, _, err := h.g.join(checkInput{Commit: id}); err != nil {
		t.Fatal(err)
	}
	away := h.repo.dir + ".away"
	if err := os.Rename(h.repo.dir, away); err != nil {
		t.Fatal(err)
	}
	log := &lines{}
	h.logTo = log
	for i := range 2 {
		h.start(t)
		await(t, "second try", func() bool { return log.count("the gate cannot fetch") >= 2*(i+1) })
		h.stop()
		if l, _ := h.g.list(t.Context(), none{}); l.Running == nil || l.Running.Commit != id {
			t.Fatalf("the queue: %+v", l)
		}
	}
	h.start(t)
	if err := os.Rename(away, h.repo.dir); err != nil {
		t.Fatal(err)
	}
	await(t, "result", func() bool { l, _ := h.g.list(t.Context(), none{}); return len(l.Results) == 1 })
	if res := h.check(t, id, false); res.Result != passed {
		t.Errorf("the result: %+v", res)
	}
}

// A run goes on with the commit and main of the copy when the remote does not
// answer.
func TestARunGoesOnWithWhatTheCopyHolds(t *testing.T) {
	h := newHarness(t)
	id := h.git("rev-parse", "main")
	if err := h.g.git.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(h.repo.dir, h.repo.dir+".away"); err != nil {
		t.Fatal(err)
	}
	if res := h.check(t, id, false); res.Result != passed {
		t.Errorf("the result: %+v", res)
	}
}

// A fetch that was killed leaves its lock files, which a new start removes.
func TestANewStartRemovesTheLocksOfTheCopy(t *testing.T) {
	h := newHarness(t)
	h.stop()
	if err := h.g.git.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, lock := range []string{"refs/heads/main.lock", "packed-refs.lock"} {
		if err := os.WriteFile(filepath.Join(h.cfg.State, "repo.git", lock), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	id := h.commit("main", map[string]string{"x": "x"})
	h.start(t)
	if res := h.check(t, id, false); res.Result != passed {
		t.Errorf("the result: %+v", res)
	}
}

// A lock file that a killed fetch leaves in the copy of a gate that runs keeps
// no fetch from the remote, so main is not old.
func TestAFetchRemovesTheLocksOfTheCopy(t *testing.T) {
	h := newHarness(t)
	if err := h.g.git.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(h.cfg.State, "repo.git", "refs/heads/main.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	h.commit("main", map[string]string{"b/b_test.go": h.flaky("b", "TestNew")})
	id := h.commit("change", map[string]string{"x": "x"})
	if res := h.check(t, id, false); res.Result != passed || !slices.Equal(names(res.Flaky), []string{"example.test/m/b TestNew"}) {
		t.Errorf("the result: %+v", res)
	}
}

// A fetch ends at its time limit, also when the remote helper of git hangs and
// holds its standard error open.
func TestAFetchThatHangsEnds(t *testing.T) {
	h := newHarness(t)
	id := h.git("rev-parse", "main")
	if err := h.g.git.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.stop()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git-remote-hang"), []byte("#!/bin/sh\nexec sleep 40\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	h.cfg.Remote = "hang::remote"
	h.start(t)
	h.g.git.limit = time.Second
	began := time.Now()
	res := h.check(t, id, false)
	if took := time.Since(began); res.Result != passed || took > 30*time.Second {
		t.Errorf("the result after %v: %+v", took, res)
	}
}

// A go.mod that does not parse is the fault of its commit.
func TestAGoModThatDoesNotParseFailsTheCommit(t *testing.T) {
	h := newHarness(t)
	id := h.commit("change", map[string]string{"go.mod": "module example.test/m\n\nnonsense x\n"})
	res := h.check(t, id, false)
	if res.Result != failed || !slices.Equal(names(res.Failures), []string{" go.mod"}) || !strings.Contains(res.Failures[0].Text, "unknown directive") {
		t.Errorf("the result: %+v", res)
	}
}

// A report that says that the suite could not tell is an error, and no result.
func TestABrokenReportIsAnErrorAndNoResult(t *testing.T) {
	h := newHarness(t)
	id := h.commit("change", map[string]string{"b/b_test.go": `package b

import (
	"syscall"
	"testing"
)

func TestKill(t *testing.T) { syscall.Kill(syscall.Getpid(), syscall.SIGKILL) }
`})
	for i := range 2 {
		_, err := h.g.check(t.Context(), checkInput{Commit: id})
		if e, ok := err.(*service.Error); !ok || e.Code != service.Unavailable || !strings.Contains(e.Message, "a signal ended its tests") {
			t.Errorf("Check: %v", err)
		}
		if h.tasks.started() != i+1 {
			t.Errorf("%d tasks", h.tasks.started())
		}
	}
	if l, _ := h.g.list(t.Context(), none{}); len(l.Results) != 0 || l.Running != nil {
		t.Errorf("List: %+v", l)
	}
}

func TestNoSuchCommit(t *testing.T) {
	h := newHarness(t)
	for id, code := range map[string]string{"0123456789": service.NotFound, "main": service.InvalidArgument, "--all": service.InvalidArgument, "abc": service.InvalidArgument} {
		_, err := h.g.check(t.Context(), checkInput{Commit: id})
		if e, ok := err.(*service.Error); !ok || e.Code != code {
			t.Errorf("%s: %v, want %s", id, err, code)
		}
	}
	if h.tasks.started() != 0 {
		t.Error("a task started")
	}
}

// What the gate keeps has a bound.
func TestTheGateKeepsTheLastResultsAndOutputs(t *testing.T) {
	h := newHarness(t)
	h.stop()
	id := func(i int) string { return fmt.Sprintf("%040x", i) }
	for i := range maxResults + 5 {
		h.g.finish(entry{Commit: id(i)}, &Result{Commit: id(i), Result: passed, Failures: []Failure{}, Flaky: []Failure{}}, &report{}, nil)
		h.g.saveLog(id(i), []byte("x"))
	}
	h.start(t)
	list, _ := h.g.list(t.Context(), none{})
	if len(list.Results) == 0 {
		t.Fatal("no results after a new start")
	}
	if len(h.g.st.Results) != maxResults || h.g.st.Results[0].Commit != id(5) || list.Results[0].Commit != id(maxResults+4) {
		t.Errorf("%d results", len(h.g.st.Results))
	}
	logs, err := os.ReadDir(filepath.Join(h.cfg.State, "logs"))
	if err != nil || len(logs) != maxLogs {
		t.Errorf("%d outputs, %v", len(logs), err)
	}
	h.g.saveLog(id(0), []byte("head\n"+strings.Repeat("y", 2*maxLog)+"\ntail\n"))
	out, _ := h.g.log(t.Context(), commitInput{Commit: id(0)})
	if len(out.Log) > maxLog+200 || !strings.HasPrefix(out.Log, "head\n") || !strings.HasSuffix(out.Log, "\ntail\n") {
		t.Errorf("an output of %d bytes", len(out.Log))
	}
}

func TestTheDescriptionIsComplete(t *testing.T) {
	g, err := newGate(config{Name: "gate", State: t.TempDir()}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	d := servicetest.Check(t, service.Handler(g.services()...), "gate")
	var endpoints []string
	for _, e := range d.Endpoints {
		endpoints = append(endpoints, e.Name)
	}
	if !slices.Equal(endpoints, []string{"Check", "List", "Log", "Flakes"}) {
		t.Errorf("the endpoints: %v", endpoints)
	}
}

// With two lists in its realm, the gate files at /s/items, whatever the order
// of their names.
func TestTheGateFilesAtTheListOfItsJob(t *testing.T) {
	h := newHarness(t)
	h.stop()
	var mu sync.Mutex
	var calls []string
	h.linker.Discovery(`{"services":[{"service":"/items/ci","protocol":"`+itemservice.Protocol+`"},{"service":"/s/items","protocol":"`+itemservice.Protocol+`"}]}`, nil)
	for _, name := range []string{"/items/ci", "/s/items"} {
		h.linker.Serve(name, "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			calls = append(calls, name+r.URL.Path)
			io.WriteString(w, `{}`)
		}))
	}
	h.g.fileItem(t.Context())
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(calls, []string{"/s/items/Close"}) {
		t.Errorf("the calls: %q", calls)
	}
}
