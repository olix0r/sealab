package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// standin is a stand-in for the gate.
type standin struct {
	mu sync.Mutex
	// ran are the commits of the calls of Check, in order.
	ran []string
	// answer gives the answer of the n-th call, from 1, of a commit. nil
	// passes each commit.
	answer func(n int, commit string, w http.ResponseWriter)
	// hold, when not nil, holds each call until it closes.
	hold chan struct{}
	// list is the answer of List, and "" that of a gate that cannot say.
	list string
}

// mainFails is a List of a gate whose newest whole run of main failed.
const mainFails = `{"running":null,"main_failed":{"commit":"0123456789012345678901234567890123456789","at":"2027-01-01T10:00:00Z","failures":[{"package":"p","test":"TestBad"}]}}`

// says sets the answer of List.
func (s *standin) says(list string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = list
}

func pass(w http.ResponseWriter, commit string) {
	fmt.Fprintf(w, `{"commit":%q,"result":"passed","failures":[],"flaky":[],"covers":{"host":[]}}`, commit)
}

func (s *standin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Commit string
		First  bool
	}
	body, _ := io.ReadAll(r.Body)
	json.Unmarshal(body, &in)
	if r.URL.Path == "/List" {
		s.mu.Lock()
		list := s.list
		s.mu.Unlock()
		if list != "" {
			io.WriteString(w, list)
			return
		}
	}
	// Each call of the queue goes ahead of the calls of teams.
	if r.URL.Path != "/Check" || len(in.Commit) != 40 || !in.First {
		service.WriteError(w, service.Errorf(service.InvalidArgument, "%s %s", r.URL.Path, body))
		return
	}
	s.mu.Lock()
	s.ran = append(s.ran, in.Commit)
	n, answer, hold := len(s.ran), s.answer, s.hold
	s.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	if answer == nil {
		pass(w, in.Commit)
		return
	}
	answer(n, in.Commit, w)
}

func (s *standin) calls() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ran)
}

// harness is a queue with its remote and its gate.
type harness struct {
	t *testing.T
	// remote is the bare repository, and work a clone of it in which the test
	// writes commits.
	remote, work string
	// marks holds the files by which the hooks of the remote hold a push of
	// main and count them.
	marks string
	gate  *standin
	cfg   config
	q     *queue
	stop  func()
}

const preReceive = `#!/bin/sh
while read old new ref; do
  [ "$ref" = refs/heads/main ] || continue
  [ -e MARKS/hold-pre ] || continue
  touch MARKS/in-pre
  while [ -e MARKS/hold-pre ]; do sleep 0.05; done
  exit 1
done
`

const postReceive = `#!/bin/sh
while read old new ref; do
  [ "$ref" = refs/heads/main ] || continue
  echo "$new" >> MARKS/pushes
  [ -e MARKS/hold-post ] || continue
  touch MARKS/in-post
  while [ -e MARKS/hold-post ]; do sleep 0.05; done
done
`

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, remote: t.TempDir(), work: t.TempDir(), marks: t.TempDir(), gate: &standin{}}
	h.in(h.remote, "init", "-q", "--bare", "-b", "main")
	for name, text := range map[string]string{"pre-receive": preReceive, "post-receive": postReceive} {
		if err := os.WriteFile(filepath.Join(h.remote, "hooks", name), []byte(strings.ReplaceAll(text, "MARKS", h.marks)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	h.in(h.work, "init", "-q", "-b", "main")
	h.commit("main", map[string]string{"a.go": "package a\n\nconst A = 1\n", "CHANGES.md": head + "## one\n\nOne.\n"})
	linker := connecttest.New(t)
	linker.Serve("/ci/gate", "h2c", h.gate)
	h.cfg = config{Name: "merge", State: t.TempDir(), Remote: h.remote, Gate: "/ci/gate", Main: "main", Try: "queue/try", Socket: linker.Socket}
	h.start()
	// A hook that still holds a push ends with the test.
	t.Cleanup(func() { h.release("hold-pre"); h.release("hold-post") })
	return h
}

const head = "# Changes\n\nThe newest entry is first.\n\n"

func (h *harness) start() {
	h.t.Helper()
	q, err := newQueue(h.cfg, slog.New(slog.NewTextHandler(h.t.Output(), nil)))
	if err != nil {
		h.t.Fatal(err)
	}
	q.pause = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		q.work(ctx)
	}()
	h.q, h.stop = q, sync.OnceFunc(func() {
		cancel()
		<-done
	})
	h.t.Cleanup(h.stop)
}

func (h *harness) in(dir string, args ...string) string {
	h.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=Ada", "-c", "user.email=ada@example.test"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		h.t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// commit puts files on branch, which it makes from the remote's main when the
// remote does not have it, pushes it, and returns the id. A text "-" removes
// the file.
func (h *harness) commit(branch string, files map[string]string) string {
	h.t.Helper()
	if h.in(h.remote, "for-each-ref", "refs/heads/main") != "" {
		h.in(h.work, "fetch", "-q", h.remote, "+refs/heads/*:refs/remotes/o/*")
		from := "o/main"
		if h.in(h.remote, "for-each-ref", "refs/heads/"+branch) != "" {
			from = "o/" + branch
		}
		h.in(h.work, "checkout", "-q", "--detach", from)
	}
	for name, text := range files {
		path := filepath.Join(h.work, name)
		if text == "-" {
			os.Remove(path)
			continue
		}
		os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			h.t.Fatal(err)
		}
	}
	h.in(h.work, "add", "-A")
	h.in(h.work, "commit", "-q", "--allow-empty", "-m", branch)
	h.in(h.work, "push", "-q", h.remote, "HEAD:refs/heads/"+branch)
	return h.in(h.work, "rev-parse", "HEAD")
}

func (h *harness) tip(branch string) string {
	h.t.Helper()
	return h.in(h.remote, "rev-parse", "refs/heads/"+branch)
}

// diverged gives a branch that needs a merge commit, and the tip of main.
func (h *harness) diverged() (id, main string) {
	h.t.Helper()
	id = h.commit("dev/x", map[string]string{"x.go": "package a\n"})
	return id, h.commit("main", map[string]string{"y.go": "package a\n"})
}

func (h *harness) mark(name string) {
	if err := os.WriteFile(filepath.Join(h.marks, name), nil, 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) release(name string) { os.Remove(filepath.Join(h.marks, name)) }

func (h *harness) marked(name string) bool {
	_, err := os.Stat(filepath.Join(h.marks, name))
	return err == nil
}

func (h *harness) pushes() []string {
	data, _ := os.ReadFile(filepath.Join(h.marks, "pushes"))
	all := strings.Fields(string(data))
	return all
}

type reply struct {
	a   Answer
	err error
}

// ask calls Merge in the background.
func (h *harness) ask(in mergeInput) <-chan reply {
	if in.Branch == "" {
		in.Branch = "dev/x"
	}
	out := make(chan reply, 1)
	q := h.q
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		a, err := q.merge(ctx, in)
		out <- reply{a, err}
	}()
	return out
}

func (h *harness) merge(in mergeInput) Answer {
	h.t.Helper()
	r := <-h.ask(in)
	if r.err != nil {
		h.t.Fatalf("Merge %s: %v", in.Commit, r.err)
	}
	return r.a
}

func (h *harness) list() listOutput {
	h.t.Helper()
	l, err := h.q.list(h.t.Context(), none{})
	if err != nil {
		h.t.Fatal(err)
	}
	return l
}

func await(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no " + what)
		}
	}
}

func code(err error) string {
	var e *service.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return fmt.Sprint(err)
}

func TestABranchThatHoldsMainLandsAsItself(t *testing.T) {
	h := newHarness(t)
	id := h.commit("dev/x", map[string]string{"x.go": "package a\n"})
	// The queue takes the commit that the caller named, not the branch's tip.
	h.commit("dev/x", map[string]string{"later.go": "package a\n"})
	a := h.merge(mergeInput{Commit: id})
	if a.Result != merged || a.Commit != id || a.Main != id || a.Branch != "dev/x" || h.tip("main") != id {
		t.Errorf("%+v, main %s", a, h.tip("main"))
	}
	if !slices.Equal(h.gate.calls(), []string{id}) || h.tip("queue/try") != id {
		t.Errorf("the gate ran %v", h.gate.calls())
	}
}

func TestAMergeCommitHasMainFirstAndTheCallersWords(t *testing.T) {
	h := newHarness(t)
	id, main := h.diverged()
	a := h.merge(mergeInput{Commit: id, Message: "x: a part\n\nWhy.\n", Author: "Grace <grace@example.test>"})
	got := h.tip("main")
	if a.Result != merged || a.Main != got || !slices.Equal(h.gate.calls(), []string{got}) {
		t.Fatalf("%+v, main %s, ran %v", a, got, h.gate.calls())
	}
	want := main + " " + id + "|Grace <grace@example.test>|merge queue <noreply@sealab.invalid>|x: a part\n\nWhy."
	if said := h.in(h.remote, "log", "-1", "--format=%P|%an <%ae>|%cn <%ce>|%B", got); said != want {
		t.Errorf("the commit:\n%s\nwant:\n%s", said, want)
	}
	// With no author in the call, that of the caller's commit stands.
	id = h.commit("dev/y", map[string]string{"z.go": "package a\n"})
	h.commit("main", map[string]string{"w.go": "package a\n"})
	h.merge(mergeInput{Commit: id, Message: "y"})
	if said := h.in(h.remote, "log", "-1", "--format=%an <%ae>", "main"); said != "Ada <ada@example.test>" {
		t.Errorf("the author: %s", said)
	}
}

func TestAFailedGateLeavesMain(t *testing.T) {
	h := newHarness(t)
	h.gate.answer = func(_ int, commit string, w http.ResponseWriter) {
		fmt.Fprintf(w, `{"commit":%q,"result":"failed","failures":[{"package":"p","test":"TestA","text":"no"}],"flaky":[]}`, commit)
	}
	id, main := h.diverged()
	a := h.merge(mergeInput{Commit: id, Message: "x"})
	if a.Result != failed || a.Main != main || h.tip("main") != main || len(a.Failures) != 1 || a.Failures[0].Test != "TestA" {
		t.Fatalf("%+v", a)
	}
	// A caller that asks again gets the kept answer while main is where it was.
	if again := h.merge(mergeInput{Commit: id, Message: "x"}); again.Result != failed || len(h.gate.calls()) != 1 {
		t.Errorf("%+v, %d calls", again, len(h.gate.calls()))
	}
	h.commit("main", map[string]string{"more.go": "package a\n"})
	h.merge(mergeInput{Commit: id, Message: "x"})
	if len(h.gate.calls()) != 2 {
		t.Errorf("main moved, and there are %d calls", len(h.gate.calls()))
	}
}

func TestAGateThatAnswersForAnotherCommitMovesNothing(t *testing.T) {
	h := newHarness(t)
	id, main := h.diverged()
	h.gate.answer = func(n int, commit string, w http.ResponseWriter) {
		switch n {
		case 1:
			pass(w, id)
		case 2:
			fmt.Fprintf(w, `{"commit":%q,"result":"failed"}`, id)
		default:
			fmt.Fprintf(w, `{"commit":%q,"result":"failed"}`, commit)
		}
	}
	if a := h.merge(mergeInput{Commit: id, Message: "x"}); a.Result != failed || h.tip("main") != main || len(h.gate.calls()) != 3 {
		t.Errorf("%+v, %d calls", a, len(h.gate.calls()))
	}
}

func TestAMainThatMovesDuringTheRunStartsTheTryAgain(t *testing.T) {
	h := newHarness(t)
	id, _ := h.diverged()
	var moved string
	h.gate.answer = func(n int, commit string, w http.ResponseWriter) {
		if n == 1 {
			moved = h.commit("main", map[string]string{"moved.go": "package a\n"})
		}
		pass(w, commit)
	}
	a := h.merge(mergeInput{Commit: id, Message: "x"})
	calls := h.gate.calls()
	if a.Result != merged || len(calls) != 2 || h.tip("main") != calls[1] || a.Main != calls[1] {
		t.Fatalf("%+v, ran %v, main %s", a, calls, h.tip("main"))
	}
	if parents := h.in(h.remote, "log", "-1", "--format=%P", "main"); parents != moved+" "+id {
		t.Errorf("the parents: %s", parents)
	}
}

// A push of the old joined commit fast-forwards a main that somebody rewound,
// and puts back what the rewind took out: the queue joins the new tip.
func TestAMainThatIsRewoundDuringTheRunIsJoinedAnew(t *testing.T) {
	h := newHarness(t)
	first := h.tip("main")
	h.commit("main", map[string]string{"gone.go": "package a\n"})
	id := h.commit("dev/x", map[string]string{"x.go": "package a\n"})
	h.commit("main", map[string]string{"y.go": "package a\n"})
	h.gate.answer = func(n int, commit string, w http.ResponseWriter) {
		if n == 1 {
			h.in(h.remote, "update-ref", "refs/heads/main", first)
		}
		pass(w, commit)
	}
	h.merge(mergeInput{Commit: id, Message: "x"})
	calls := h.gate.calls()
	if len(calls) != 2 || h.tip("main") != calls[1] {
		t.Errorf("ran %v, main %s", calls, h.tip("main"))
	}
}

func TestAStopAtEachStepLandsTheCommitOnce(t *testing.T) {
	for _, step := range []string{"gate", "push", "note"} {
		t.Run(step, func(t *testing.T) {
			h := newHarness(t)
			id, _ := h.diverged()
			h.gate.answer = func(_ int, commit string, w http.ResponseWriter) {
				fmt.Fprintf(w, `{"commit":%q,"result":"passed","flaky":[{"package":"p","test":"TestA"}],"covers":{"host":[]}}`, commit)
			}
			hold, before := make(chan struct{}), len(h.pushes())
			switch step {
			case "gate":
				h.gate.hold = hold
			case "push":
				h.mark("hold-pre")
			case "note":
				h.mark("hold-post")
			}
			h.ask(mergeInput{Commit: id, Message: "x", HostChecked: true})
			await(t, step, func() bool {
				switch step {
				case "gate":
					return len(h.gate.calls()) == 1
				case "push":
					return h.marked("in-pre")
				}
				return h.marked("in-post")
			})
			h.stop()
			h.release("hold-pre")
			h.release("hold-post")
			close(hold)
			landed := h.tip("main")
			if step == "note" {
				// The answer names what landed, also when main went on.
				h.commit("main", map[string]string{"after.go": "package a\n"})
			}
			h.start()
			a := h.merge(mergeInput{Commit: id, Message: "x"})
			if step != "note" {
				landed = h.tip("main")
			}
			calls := h.gate.calls()
			if a.Result != merged || a.Main != landed || calls[0] != landed || calls[len(calls)-1] != landed || !slices.Equal(a.Flaky, []string{"p TestA"}) {
				t.Errorf("%+v, ran %v, landed %s", a, calls, landed)
			}
			// A gate that passed the commit is not asked again.
			if want := map[string]int{"gate": 2, "push": 1, "note": 1}[step]; len(calls) != want {
				t.Errorf("%d calls of the gate, want %d", len(calls), want)
			}
			pushes := h.pushes()[before:]
			if len(pushes) == 0 || pushes[0] != landed || slices.Contains(pushes[1:], landed) || step != "note" && len(pushes) != 1 {
				t.Errorf("the pushes of main: %v", pushes)
			}
		})
	}
}

func TestABrokenCallOfTheGateIsMadeAgain(t *testing.T) {
	h := newHarness(t)
	h.gate.answer = func(n int, commit string, w http.ResponseWriter) {
		switch {
		case n == 1:
			panic(http.ErrAbortHandler)
		case n < 8:
			// A gate that is away, and not one that could not tell.
			service.WriteError(w, service.Errorf(service.Unavailable, "the call ends before the run of %s, which goes on", commit))
		default:
			pass(w, commit)
		}
	}
	id, _ := h.diverged()
	if a := h.merge(mergeInput{Commit: id, Message: "x"}); a.Result != merged {
		t.Errorf("%+v", a)
	}
	if calls := h.gate.calls(); len(calls) != 8 || calls[0] != calls[7] {
		t.Errorf("ran %v", calls)
	}
}

func TestAGateThatCannotTellEndsTheTry(t *testing.T) {
	h := newHarness(t)
	id, main := h.diverged()
	other := h.commit("dev/y", map[string]string{"z.go": "package a\n"})
	h.gate.answer = func(n int, commit string, w http.ResponseWriter) {
		if n <= maxBroke {
			service.WriteError(w, service.Errorf(service.Unavailable, "the run of %s broke: its task failed", commit))
			return
		}
		pass(w, commit)
	}
	hold := make(chan struct{})
	h.gate.hold = hold
	first := h.ask(mergeInput{Commit: id, Message: "x"})
	await(t, "call", func() bool { return len(h.gate.calls()) == 1 })
	second := h.ask(mergeInput{Commit: other, Message: "y"})
	await(t, "line", func() bool { return len(h.list().Waiting) == 1 })
	close(hold)
	if r := <-first; code(r.err) != service.Unavailable {
		t.Errorf("%+v", r)
	}
	if r := <-second; r.err != nil || r.a.Result != merged {
		t.Errorf("%+v", r)
	}
	if h.in(h.remote, "rev-list", "--count", main+"..main", "--", "x.go") != "0" {
		t.Error("the branch that had no result landed")
	}
}

// The queue tells a run that broke from a gate that is away by the words of
// the gate.
func TestTheGateSaysThatARunBrokeInTheseWords(t *testing.T) {
	src, err := os.ReadFile("../gate/lane.go")
	if err != nil || !strings.Contains(string(src), `"`+brokeForm+`: %v"`) {
		t.Errorf("ci/gate has no %q: %v", brokeForm, err)
	}
}

func TestARemoteThatIsAwayKeepsTheLine(t *testing.T) {
	h := newHarness(t)
	id, _ := h.diverged()
	away := h.remote + ".away"
	h.gate.answer = func(n int, commit string, w http.ResponseWriter) {
		if n == 1 {
			os.Rename(h.remote, away)
		}
		pass(w, commit)
	}
	got := h.ask(mergeInput{Commit: id, Message: "x"})
	await(t, "trouble", func() bool {
		l := h.list()
		return l.UnderWay != nil && l.UnderWay.Trouble != ""
	})
	time.Sleep(200 * time.Millisecond)
	if err := os.Rename(away, h.remote); err != nil {
		t.Fatal(err)
	}
	if r := <-got; r.err != nil || r.a.Result != merged || r.a.Main != h.tip("main") {
		t.Errorf("%+v", r)
	}
}

func TestAConflictGoesBackToTheCaller(t *testing.T) {
	h := newHarness(t)
	// An attribute of main or of a branch chooses no merge driver.
	h.commit("main", map[string]string{".gitattributes": "*.go merge=union\n"})
	id := h.commit("dev/x", map[string]string{"a.go": "package a\n\nconst A = 2\n"})
	main := h.commit("main", map[string]string{"a.go": "package a\n\nconst A = 3\n"})
	a := h.merge(mergeInput{Commit: id, Message: "x"})
	if a.Result != conflict || !slices.Equal(a.Files, []string{"a.go"}) || h.tip("main") != main || len(h.gate.calls()) != 0 {
		t.Errorf("%+v, main %s", a, h.tip("main"))
	}
}

// leaves is an answer of a gate that passes each commit, with covers as the
// member of that name. An empty covers leaves the member out.
func leaves(covers string) func(int, string, http.ResponseWriter) {
	if covers != "" {
		covers = `,"covers":` + covers
	}
	return func(_ int, commit string, w http.ResponseWriter) {
		fmt.Fprintf(w, `{"commit":%q,"result":"passed","flaky":[{"package":"p","test":"TestA"}]%s}`, commit, covers)
	}
}

// hostWords are two entries of covers.host.
var hostWords = []string{"`nix build` of the checks `runsc` & <co>", "bridge/try.sh"}

const hostCovers = `{"host":["` + "`nix build` of the checks `runsc` & <co>" + `","bridge/try.sh"]}`

func TestWhatTheGateLeavesForTheHostNeedsTheHost(t *testing.T) {
	h := newHarness(t)
	h.gate.answer = leaves(hostCovers)
	id, main := h.diverged()
	in := mergeInput{Commit: id, Message: "x"}
	for range 2 {
		a := h.merge(in)
		if a.Result != needsHost || a.Main != main || !slices.Equal(a.HostChecks, hostWords) || a.Why != "" || a.Files != nil ||
			!slices.Equal(a.Flaky, []string{"p TestA"}) || h.tip("main") != main || len(h.gate.calls()) != 1 {
			t.Fatalf("%+v, main %s, ran %v", a, h.tip("main"), h.gate.calls())
		}
	}
	// The queue keeps what the gate passed, also over a new start.
	h.stop()
	h.start()
	in.HostChecked = true
	a := h.merge(in)
	calls := h.gate.calls()
	if a.Result != merged || len(calls) != 1 || a.Main != calls[0] || h.tip("main") != calls[0] || !slices.Equal(a.Flaky, []string{"p TestA"}) {
		t.Errorf("after the host check: %+v, ran %v", a, calls)
	}
}

// The gate alone says what stays for the host: no path of a file does.
func TestWhatTheGateLeavesNothingOfLands(t *testing.T) {
	h := newHarness(t)
	id := h.commit("dev/x", map[string]string{"tether/a": "1", "bridge/a": "1", "nix/a": "1", "internal/runner/a": "1", "flake.lock": "1"})
	if a := h.merge(mergeInput{Commit: id}); a.Result != merged || h.tip("main") != id {
		t.Errorf("%+v, main %s", a, h.tip("main"))
	}
}

// A first call with host_checked lands what the gate leaves for the host.
func TestAHostThatWasCheckedLandsAtOnce(t *testing.T) {
	h := newHarness(t)
	h.gate.answer = leaves(hostCovers)
	id, _ := h.diverged()
	if a := h.merge(mergeInput{Commit: id, Message: "x", HostChecked: true}); a.Result != merged || a.HostChecks != nil {
		t.Errorf("%+v", a)
	}
}

func TestAGateThatDoesNotSayWhatStaysForTheHost(t *testing.T) {
	for name, covers := range map[string]string{"no covers": "", "null": "null", "no host": `{"whole":true}`, "a null host": `{"host":null}`} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.gate.answer = leaves(covers)
			id, main := h.diverged()
			in := mergeInput{Commit: id, Message: "x"}
			a := h.merge(in)
			if a.Result != needsHost || a.HostChecks != nil || !strings.Contains(a.Why, "covers.host") || h.tip("main") != main {
				t.Fatalf("%+v, main %s", a, h.tip("main"))
			}
			in.HostChecked = true
			if a = h.merge(in); a.Result != merged || len(h.gate.calls()) != 1 {
				t.Errorf("after the host check: %+v, ran %v", a, h.gate.calls())
			}
		})
	}
}

// The queue uses what the gate passed only for the same main, and for a merge
// commit of the same message and author.
func TestWhatNeedsANewRunAfterTheHostCheck(t *testing.T) {
	for name, change := range map[string]func(*harness, *mergeInput){
		"main moved":      func(h *harness, _ *mergeInput) { h.commit("main", map[string]string{"z.go": "package a\n"}) },
		"another message": func(_ *harness, in *mergeInput) { in.Message = "y" },
		"another author":  func(_ *harness, in *mergeInput) { in.Author = "Grace <grace@example.test>" },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.gate.answer = leaves(hostCovers)
			id, _ := h.diverged()
			in := mergeInput{Commit: id, Message: "x"}
			h.merge(in)
			change(h, &in)
			main := h.tip("main")
			in.HostChecked = true
			a := h.merge(in)
			calls := h.gate.calls()
			if a.Result != merged || len(calls) != 2 || calls[0] == calls[1] || h.tip("main") != calls[1] {
				t.Fatalf("%+v, ran %v, main %s", a, calls, h.tip("main"))
			}
			want := main + " " + id + "|" + in.Message
			if got := h.in(h.remote, "log", "-1", "--format=%P|%s", "main"); got != want {
				t.Errorf("the commit: %s, want %s", got, want)
			}
		})
	}
}

// A commit that lands as it is has no message of a caller: another message and
// author ask for no new run.
func TestAForwardCommitKeepsWhatTheGatePassedForAnyMessage(t *testing.T) {
	h := newHarness(t)
	h.gate.answer = leaves(hostCovers)
	id := h.commit("dev/x", map[string]string{"x.txt": "x"})
	in := mergeInput{Commit: id, Message: "x"}
	h.merge(in)
	in.Message, in.Author, in.HostChecked = "y", "Grace <grace@example.test>", true
	if a := h.merge(in); a.Result != merged || len(h.gate.calls()) != 1 || h.tip("main") != id {
		t.Errorf("%+v, ran %v, main %s", a, h.gate.calls(), h.tip("main"))
	}
}

// A kept needs_host with no commit that the gate passed, as a state file can
// hold, is not an answer: the queue asks the gate.
func TestAKeptNeedsHostThatNoGateGaveIsTriedAnew(t *testing.T) {
	h := newHarness(t)
	id, main := h.diverged()
	h.stop()
	old := fmt.Sprintf(`{"line":null,"answers":[{"branch":"dev/x","commit":%q,"result":"needs_host","main":%q,"files":["nix/a"],"waited":0,"seconds":0}]}`, id, main)
	if err := os.WriteFile(h.q.stateFile(), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	h.start()
	if a := h.merge(mergeInput{Commit: id, Message: "x"}); a.Result != merged || len(h.gate.calls()) != 1 {
		t.Errorf("%+v, ran %v", a, h.gate.calls())
	}
}

func TestWhatMainHoldsIsMergedAtOnce(t *testing.T) {
	h := newHarness(t)
	id := h.tip("main")
	main := h.commit("main", map[string]string{"y.go": "package a\n"})
	a := h.merge(mergeInput{Commit: id})
	if a.Result != merged || a.Main != main || len(h.gate.calls()) != 0 || len(h.pushes()) != 2 {
		t.Errorf("%+v, pushes %v", a, h.pushes())
	}
}

func TestWhatMergeRefuses(t *testing.T) {
	h := newHarness(t)
	gone := h.commit("dev/gone", map[string]string{"g.go": "package a\n"})
	id, main := h.diverged()
	// The copy has the commit of a branch that the remote no longer has.
	if err := h.q.git.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.in(h.remote, "update-ref", "-d", "refs/heads/dev/gone")
	for name, c := range map[string]struct {
		in   mergeInput
		code string
	}{
		"no branch holds it": {mergeInput{Branch: "dev/gone", Commit: gone, Message: "g"}, service.NotFound},
		"no commit":          {mergeInput{Branch: "dev/x", Commit: strings.Repeat("0123456789", 4), Message: "x"}, service.NotFound},
		"not an id":          {mergeInput{Branch: "dev/x", Commit: "main", Message: "x"}, service.InvalidArgument},
		"no branch":          {mergeInput{Commit: id, Message: "x"}, service.InvalidArgument},
		"author":             {mergeInput{Branch: "dev/x", Commit: id, Message: "x", Author: "Grace"}, service.InvalidArgument},
		"no message":         {mergeInput{Branch: "dev/x", Commit: id}, service.InvalidArgument},
	} {
		if _, err := h.q.merge(t.Context(), c.in); code(err) != c.code {
			t.Errorf("%s: %v", name, err)
		}
	}
	if len(h.gate.calls()) != 0 || h.tip("main") != main {
		t.Errorf("ran %v", h.gate.calls())
	}
}

// A branch can come to hold another commit with the same first digits, which
// the caller never read, so Merge takes no short id. It refuses one before it
// fetches, and also while the try of the commit goes on.
func TestMergeTakesAFullIDAlone(t *testing.T) {
	h := newHarness(t)
	id, _ := h.diverged()
	refused := func() {
		t.Helper()
		// A call that joins a held try ends with its context.
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		for _, n := range []int{4, 8, 39} {
			_, err := h.q.merge(ctx, mergeInput{Branch: "dev/x", Commit: id[:n], Message: "x"})
			if code(err) != service.InvalidArgument || !strings.Contains(err.Error(), "give the full id") {
				t.Errorf("%d digits: %v", n, err)
			}
		}
	}
	// With the remote away, a call that fetches answers unavailable.
	if err := os.Rename(h.remote, h.remote+".away"); err != nil {
		t.Fatal(err)
	}
	refused()
	var examples []string
	for _, e := range h.q.services()[0].Endpoints {
		if e.Name == "Merge" {
			for _, x := range e.Examples {
				examples = append(examples, x.Input)
			}
		}
	}
	for _, x := range examples {
		var in mergeInput
		if err := json.Unmarshal([]byte(x), &in); err != nil {
			t.Fatal(err)
		}
		if _, err := h.q.merge(t.Context(), in); code(err) != service.Unavailable {
			t.Errorf("the example %s: %v", x, err)
		}
	}
	if len(examples) == 0 {
		t.Error("Merge has no example")
	}
	if err := os.Rename(h.remote+".away", h.remote); err != nil {
		t.Fatal(err)
	}
	hold := make(chan struct{})
	h.gate.hold = hold
	whole := h.ask(mergeInput{Commit: id, Message: "x"})
	await(t, "call", func() bool { return len(h.gate.calls()) == 1 })
	refused()
	close(hold)
	if r := <-whole; r.err != nil || r.a.Result != merged {
		t.Errorf("%+v, %v", r.a, r.err)
	}
}

// A main that moves while a branch waits can make it need a message.
func TestABranchThatComesToNeedAMessageEndsBeforeTheRun(t *testing.T) {
	h := newHarness(t)
	first := h.commit("dev/x", map[string]string{"x.go": "package a\n"})
	second := h.commit("dev/y", map[string]string{"z.go": "package a\n"})
	hold := make(chan struct{})
	h.gate.hold = hold
	a := h.ask(mergeInput{Commit: first})
	await(t, "call", func() bool { return len(h.gate.calls()) == 1 })
	b := h.ask(mergeInput{Commit: second})
	await(t, "line", func() bool { return len(h.list().Waiting) == 1 })
	close(hold)
	if r := <-a; r.err != nil {
		t.Fatal(r.err)
	}
	if r := <-b; code(r.err) != service.InvalidArgument || len(h.gate.calls()) != 1 {
		t.Errorf("%+v, ran %v", r, h.gate.calls())
	}
}

func TestTheLineIsFirstComeFirstServedAndDropTakesABranchOut(t *testing.T) {
	h := newHarness(t)
	var ids []string
	for i := range 4 {
		ids = append(ids, h.commit(fmt.Sprint("dev/", i), map[string]string{fmt.Sprintf("f%d.go", i): "package a\n"}))
	}
	hold := make(chan struct{})
	h.gate.hold = hold
	ask := func(i int) <-chan reply {
		return h.ask(mergeInput{Branch: fmt.Sprint("dev/", i), Commit: ids[i], Message: "m"})
	}
	first := ask(0)
	await(t, "call", func() bool { return len(h.gate.calls()) == 1 })
	var waiting []<-chan reply
	for i := 1; i < 4; i++ {
		waiting = append(waiting, ask(i))
		await(t, "line", func() bool { return len(h.list().Waiting) == i })
	}
	// A caller that ends ends no try, and a second caller shares it.
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := h.q.merge(ended, mergeInput{Branch: "dev/0", Commit: ids[0]}); code(err) != service.Unavailable {
		t.Errorf("an ended call: %v", err)
	}
	shared := ask(0)
	l := h.list()
	if l.UnderWay == nil || l.UnderWay.Commit != ids[0] || l.UnderWay.Step != "gate" || len(l.Waiting) != 3 || l.Waiting[0].Commit != ids[1] {
		t.Fatalf("List: %+v", l)
	}
	out, err := h.q.drop(t.Context(), commitInput{ids[2][:8]})
	if err != nil || out.Commit != ids[2] || out.Note != "" {
		t.Errorf("Drop of one that waits: %+v, %v", out, err)
	}
	if r := <-waiting[1]; r.a.Result != dropped {
		t.Errorf("%+v", r)
	}
	out, err = h.q.drop(t.Context(), commitInput{ids[0]})
	if err != nil || !strings.Contains(out.Note, "goes on") {
		t.Errorf("Drop of the try: %+v, %v", out, err)
	}
	for _, c := range []<-chan reply{first, shared} {
		if r := <-c; r.a.Result != dropped {
			t.Errorf("%+v", r)
		}
	}
	if _, err := h.q.drop(t.Context(), commitInput{ids[0]}); code(err) != service.NotFound {
		t.Errorf("Drop again: %v", err)
	}
	close(hold)
	for _, c := range []<-chan reply{waiting[0], waiting[2]} {
		if r := <-c; r.err != nil || r.a.Result != merged {
			t.Errorf("%+v", r)
		}
	}
	calls := h.gate.calls()
	if len(calls) != 3 || h.in(h.remote, "rev-list", "--count", "main", "--", "f0.go", "f2.go") != "0" || h.tip("main") != calls[2] {
		t.Errorf("ran %v", calls)
	}
	var results []string
	for _, a := range h.list().Answers {
		results = append(results, a.Branch+" "+a.Result)
	}
	if want := []string{"dev/3 merged", "dev/1 merged", "dev/0 dropped", "dev/2 dropped"}; !slices.Equal(results, want) {
		t.Errorf("the answers: %v", results)
	}
}

// A drop that a push overtakes would call a branch dropped that is on main.
func TestDropDoesNotTakeABranchWhoseMainIsBeingPushed(t *testing.T) {
	h := newHarness(t)
	id, _ := h.diverged()
	h.mark("hold-post")
	got := h.ask(mergeInput{Commit: id, Message: "x"})
	await(t, "push", func() bool { return h.marked("in-post") })
	if _, err := h.q.drop(t.Context(), commitInput{id}); code(err) != service.Unavailable {
		t.Errorf("%v", err)
	}
	h.release("hold-post")
	if r := <-got; r.a.Result != merged {
		t.Errorf("%+v", r)
	}
}

// A push of main that the remote refuses leaves the branch in the line, and
// Drop takes it out.
func TestAPushThatIsRefusedIsMadeAgainAndCanBeDropped(t *testing.T) {
	h := newHarness(t)
	id, main := h.diverged()
	hook := filepath.Join(h.remote, "hooks", "update")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\n[ \"$1\" != refs/heads/main ]\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	got := h.ask(mergeInput{Commit: id, Message: "x"})
	await(t, "trouble", func() bool {
		l := h.list()
		return l.UnderWay != nil && l.UnderWay.Step == "push" && l.UnderWay.Trouble != ""
	})
	await(t, "drop", func() bool {
		_, err := h.q.drop(t.Context(), commitInput{id})
		return err == nil
	})
	if r := <-got; r.a.Result != dropped || h.tip("main") != main || len(h.gate.calls()) != 1 {
		t.Errorf("%+v, ran %v", r, h.gate.calls())
	}
}

func TestTheFlakyTestsAreNamed(t *testing.T) {
	h := newHarness(t)
	h.gate.answer = func(_ int, commit string, w http.ResponseWriter) {
		fmt.Fprintf(w, `{"commit":%q,"result":"passed","failures":[],"flaky":[{"package":"p","test":"TestA","text":"no"}],"covers":{"host":[]}}`, commit)
	}
	id, _ := h.diverged()
	if a := h.merge(mergeInput{Commit: id, Message: "x"}); !slices.Equal(a.Flaky, []string{"p TestA"}) {
		t.Errorf("%+v", a)
	}
}

func TestTheLineAndTheAnswersHaveABound(t *testing.T) {
	h := newHarness(t)
	h.stop()
	for i := range maxAnswers + 5 {
		h.q.mu.Lock()
		h.q.keep(record{Answer: Answer{Commit: fmt.Sprintf("%040x", i)}})
		h.q.mu.Unlock()
	}
	if n := len(h.q.st.Answers); n != maxAnswers || h.q.st.Answers[0].Commit != fmt.Sprintf("%040x", 5) {
		t.Errorf("%d answers", n)
	}
	for i := range maxLine {
		h.q.st.Line = append(h.q.st.Line, &entry{Commit: fmt.Sprintf("%040x", i)})
	}
	id := h.commit("dev/x", map[string]string{"x.go": "package a\n"})
	if _, err := h.q.merge(t.Context(), mergeInput{Branch: "dev/x", Commit: id}); code(err) != service.Unavailable || !strings.Contains(err.Error(), "full") {
		t.Errorf("%v", err)
	}
}

func TestTheDescriptionIsComplete(t *testing.T) {
	q, err := newQueue(config{Name: "merge", State: t.TempDir(), Main: "main"}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	d := servicetest.Check(t, service.Handler(q.services()...), "merge")
	var endpoints []string
	for _, e := range d.Endpoints {
		endpoints = append(endpoints, e.Name)
	}
	if !slices.Equal(endpoints, []string{"Merge", "List", "Drop"}) {
		t.Errorf("the endpoints: %v", endpoints)
	}
}

// A git that cannot say whether main holds the commit that passed is no word
// that it landed.
func TestAGitThatFailsIsNoLanding(t *testing.T) {
	h := newHarness(t)
	h.stop()
	id, main := h.diverged()
	got := h.ask(mergeInput{Commit: id, Message: "x"})
	await(t, "line", func() bool { return h.list().UnderWay != nil })
	h.q.mu.Lock()
	e := h.q.st.Line[0]
	e.Base, e.Joined, e.Passed = main, strings.Repeat("1", 40), true
	h.q.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.q.work(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	if r := <-got; code(r.err) != service.Unavailable || h.tip("main") != main {
		t.Errorf("%+v", r)
	}
}

// git calls the split of a directory a conflict, and names no file for it.
func TestASplitOfADirectoryIsAConflict(t *testing.T) {
	for name, c := range map[string]struct {
		changes bool
		files   []string
	}{
		"alone": {},
		// The list of files has CHANGES.md alone, whose rule would hide the split.
		"beside CHANGES.md": {changes: true, files: []string{"CHANGES.md"}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.commit("main", map[string]string{"a/1": "1\n", "a/2": "2\n", "a/3": "3\n", "a/4": "4\n"})
			ours := map[string]string{"a/new": "new\n"}
			theirs := map[string]string{"a/1": "-", "a/2": "-", "a/3": "-", "a/4": "-", "b/1": "1\n", "b/2": "2\n", "c/3": "3\n", "c/4": "4\n"}
			if c.changes {
				ours["CHANGES.md"] = head + "## b\n\n## one\n\nOne.\n"
				theirs["CHANGES.md"] = head + "## m\n\n## one\n\nOne.\n"
			}
			id := h.commit("dev/x", ours)
			main := h.commit("main", theirs)
			a := h.merge(mergeInput{Commit: id, Message: "x"})
			if a.Result != conflict || !slices.Equal(a.Files, c.files) || h.tip("main") != main || len(h.gate.calls()) != 0 {
				t.Errorf("%+v, main %s, ran %v", a, h.tip("main"), h.gate.calls())
			}
		})
	}
}

// A try that waits for its working branch has no run of the gate to speak of.
func TestDropBeforeTheCallOfTheGateHasNoNote(t *testing.T) {
	h := newHarness(t)
	id, _ := h.diverged()
	hook := filepath.Join(h.remote, "hooks", "update")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\n[ \"$1\" != refs/heads/queue/try ]\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.ask(mergeInput{Commit: id, Message: "x"})
	await(t, "trouble", func() bool {
		l := h.list()
		return l.UnderWay != nil && l.UnderWay.Step == "gate" && l.UnderWay.Trouble != ""
	})
	out, err := h.q.drop(t.Context(), commitInput{id})
	if err != nil || out.Note != "" || len(h.gate.calls()) != 0 {
		t.Errorf("%+v, %v, ran %v", out, err, h.gate.calls())
	}
}

// host_checked of a second caller counts for the try that both share.
func TestASecondCallerChecksTheHostForABranchThatWaits(t *testing.T) {
	h := newHarness(t)
	first := h.commit("dev/a", map[string]string{"a.txt": "a"})
	id := h.commit("dev/x", map[string]string{"x.txt": "x"})
	hold := make(chan struct{})
	h.gate.hold = hold
	h.gate.answer = func(n int, commit string, w http.ResponseWriter) {
		if n == 1 {
			pass(w, commit)
			return
		}
		leaves(hostCovers)(n, commit, w)
	}
	a := h.ask(mergeInput{Commit: first})
	await(t, "call", func() bool { return len(h.gate.calls()) == 1 })
	in := mergeInput{Commit: id, Message: "x"}
	one := h.ask(in)
	await(t, "line", func() bool { return len(h.list().Waiting) == 1 })
	in.HostChecked = true
	two := h.ask(in)
	await(t, "host_checked", func() bool {
		h.q.mu.Lock()
		defer h.q.mu.Unlock()
		return h.q.st.Line[1].HostChecked
	})
	close(hold)
	for _, c := range []<-chan reply{a, one, two} {
		if r := <-c; r.err != nil || r.a.Result != merged {
			t.Errorf("%+v", r)
		}
	}
}

// git itself refuses to rewind main: the queue's own look at main is not the
// only thing that keeps it.
func TestAPushOfMainDoesNotRewindIt(t *testing.T) {
	h := newHarness(t)
	h.stop()
	old := h.tip("main")
	tip := h.commit("main", map[string]string{"y.go": "package a\n"})
	if err := h.q.git.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := h.q.git.push(t.Context(), old, "main", false); err == nil || h.tip("main") != tip {
		t.Errorf("main is at %s, want %s: %v", h.tip("main"), tip, err)
	}
}

// main moves after the queue's last look at it, and before its push reads the
// remote: a git on PATH moves it there, once. A push with force would take the
// move back.
func TestAMainThatMovesBeforeThePushIsJoinedAnew(t *testing.T) {
	h := newHarness(t)
	id, _ := h.diverged()
	other := h.commit("dev/other", map[string]string{"other.go": "package a\n"})
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, once := t.TempDir(), filepath.Join(h.marks, "move")
	h.mark("move")
	script := fmt.Sprintf(`#!/bin/sh
case "$*" in *" push "*:refs/heads/main)
  [ -e %[1]s ] && rm %[1]s && %[2]s -C %[3]s update-ref refs/heads/main %[4]s ;;
esac
exec %[2]s "$@"
`, once, git, h.remote, other)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	a := h.merge(mergeInput{Commit: id, Message: "x"})
	calls := h.gate.calls()
	if h.marked("move") || a.Result != merged || len(calls) != 2 || h.tip("main") != calls[1] {
		t.Fatalf("%+v, ran %v, main %s", a, calls, h.tip("main"))
	}
	if parents := h.in(h.remote, "log", "-1", "--format=%P", "main"); parents != other+" "+id {
		t.Errorf("the parents: %s", parents)
	}
}

// While the newest whole run of main failed, a branch keeps its place, and List
// says why.
func TestAMainThatFailsHoldsTheLine(t *testing.T) {
	h := newHarness(t)
	h.gate.says(mainFails)
	id, main := h.diverged()
	got := h.ask(mergeInput{Commit: id, Message: "x"})
	await(t, "trouble", func() bool {
		u := h.list().UnderWay
		return u != nil && strings.Contains(u.Trouble, "TestBad")
	})
	time.Sleep(100 * time.Millisecond)
	if u := h.list().UnderWay; u == nil || u.Commit != id || h.tip("main") != main || len(h.gate.calls()) != 0 {
		t.Fatalf("%+v, main %s, ran %v", u, h.tip("main"), h.gate.calls())
	}
	h.gate.says(`{"tested":null}`)
	if r := <-got; r.err != nil || r.a.Result != merged || r.a.Main != h.tip("main") {
		t.Errorf("%+v", r)
	}
}

// A main that fails during the run of a commit stops its push.
func TestAMainThatFailsDuringTheRunStopsThePush(t *testing.T) {
	h := newHarness(t)
	id, main := h.diverged()
	before := len(h.pushes())
	h.gate.answer = func(_ int, commit string, w http.ResponseWriter) {
		h.gate.says(mainFails)
		pass(w, commit)
	}
	got := h.ask(mergeInput{Commit: id, Message: "x"})
	await(t, "trouble", func() bool {
		u := h.list().UnderWay
		return u != nil && strings.Contains(u.Trouble, "TestBad")
	})
	if h.tip("main") != main || len(h.pushes()) != before {
		t.Fatalf("main %s, the pushes %v", h.tip("main"), h.pushes())
	}
	h.gate.says("")
	if r := <-got; r.err != nil || r.a.Result != merged || len(h.gate.calls()) != 1 {
		t.Errorf("%+v, ran %v", r, h.gate.calls())
	}
}

// A repair goes before a branch that waits for a main that fails, and lands.
func TestARepairOfMainGoesFirstAndLands(t *testing.T) {
	h := newHarness(t)
	h.gate.says(mainFails)
	id, _ := h.diverged()
	other := h.commit("dev/y", map[string]string{"z.go": "package a\n"})
	first := h.ask(mergeInput{Commit: id, Message: "x"})
	await(t, "trouble", func() bool { u := h.list().UnderWay; return u != nil && u.Trouble != "" })
	a := h.merge(mergeInput{Branch: "dev/y", Commit: other, Message: "repair", RepairsMain: true})
	if a.Result != merged || a.Main != h.tip("main") || h.in(h.remote, "rev-list", "--count", "main", "--", "x.go") != "0" {
		t.Errorf("%+v", a)
	}
	if u := h.list().UnderWay; u == nil || u.Commit != id {
		t.Errorf("the branch lost its place: %+v", h.list())
	}
	h.gate.says("")
	if r := <-first; r.err != nil || r.a.Result != merged {
		t.Errorf("%+v", r)
	}
}

// A repair does not wait for a run that is under way, and goes behind a repair
// that came first. A second call with repairs_main moves a branch that waits.
func TestTheOrderOfTheRepairs(t *testing.T) {
	h := newHarness(t)
	hold := make(chan struct{})
	h.gate.hold = hold
	var ids []string
	h.commit("main", map[string]string{"m.go": "package a\n"})
	for _, name := range []string{"a", "b", "c", "d"} {
		ids = append(ids, h.commit("dev/"+name, map[string]string{name + "_.go": "package a\n"}))
	}
	var all []<-chan reply
	ask := func(i int, repairs bool) {
		all = append(all, h.ask(mergeInput{Commit: ids[i], Message: "x", RepairsMain: repairs}))
	}
	line := func() (got []string) {
		l := h.list()
		if l.UnderWay != nil {
			got = append(got, l.UnderWay.Commit)
		}
		for _, p := range l.Waiting {
			got = append(got, p.Commit)
		}
		return got
	}
	ask(0, false)
	await(t, "call", func() bool { return len(h.gate.calls()) == 1 })
	ask(1, false)
	await(t, "line", func() bool { return len(line()) == 2 })
	ask(2, true)
	await(t, "the repair first", func() bool { return slices.Equal(line(), []string{ids[2], ids[0], ids[1]}) })
	ask(3, false)
	await(t, "line", func() bool { return len(line()) == 4 })
	ask(3, true)
	await(t, "the second repair", func() bool { return slices.Equal(line(), []string{ids[2], ids[3], ids[0], ids[1]}) })
	close(hold)
	for _, c := range all {
		if r := <-c; r.err != nil || r.a.Result != merged {
			t.Errorf("%+v", r)
		}
	}
}

// A full line takes a repair, and has a bound on the repairs too.
func TestAFullLineTakesARepair(t *testing.T) {
	h := newHarness(t)
	h.gate.says(mainFails)
	h.stop()
	id := h.commit("dev/x", map[string]string{"x.go": "package a\n"})
	for i := range maxLine {
		h.q.st.Line = append(h.q.st.Line, &entry{Commit: fmt.Sprintf("%040x", i)})
	}
	in := mergeInput{Branch: "dev/x", Commit: id}
	if _, _, err := h.q.enter(t.Context(), in); code(err) != service.Unavailable {
		t.Errorf("a branch in a full line: %v", err)
	}
	in.RepairsMain = true
	if c, _, err := h.q.enter(t.Context(), in); c == nil || err != nil || h.q.st.Line[0].Commit != id {
		t.Errorf("a repair in a full line: %v, first %s", err, h.q.st.Line[0].Commit)
	}
	for _, e := range h.q.st.Line {
		e.Repairs = true
	}
	in.Commit = h.commit("dev/y", map[string]string{"y.go": "package a\n"})
	if _, _, err := h.q.enter(t.Context(), in); code(err) != service.Unavailable {
		t.Errorf("a repair beside %d repairs: %v", len(h.q.st.Line), err)
	}
}

// The gate tells of main alone, so a queue of another branch does not ask it.
func TestAQueueOfAnotherBranchLandsWhileMainFails(t *testing.T) {
	h := newHarness(t)
	h.stop()
	h.commit("next", nil)
	h.cfg.Main = "next"
	h.gate.says(mainFails)
	h.start()
	id := h.commit("dev/x", map[string]string{"x.go": "package a\n"})
	if a := h.merge(mergeInput{Commit: id, Message: "x"}); a.Result != merged || a.Main != h.tip("next") {
		t.Errorf("%+v", a)
	}
}

// A repair is still one after a new start of the queue.
func TestANewStartKeepsTheRepair(t *testing.T) {
	h := newHarness(t)
	h.gate.says(mainFails)
	hold := make(chan struct{})
	h.gate.hold = hold
	id := h.commit("dev/x", map[string]string{"x.go": "package a\n"})
	h.ask(mergeInput{Commit: id, RepairsMain: true})
	await(t, "call", func() bool { return len(h.gate.calls()) == 1 })
	h.stop()
	close(hold)
	h.start()
	// This call does not say that it repairs: the state must.
	if a := h.merge(mergeInput{Commit: id}); a.Result != merged || a.Main != id {
		t.Errorf("%+v", a)
	}
}
