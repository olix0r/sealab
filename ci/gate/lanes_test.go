package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// laneHarness is a harness whose gate runs main after each merge, in the realms
// that limits holds.
func laneHarness(t *testing.T, limits realms) *harness {
	t.Helper()
	old := mergePoll
	mergePoll = 20 * time.Millisecond
	t.Cleanup(func() { mergePoll = old })
	h := newHarness(t)
	h.stop()
	h.linker.Serve("/sys/realm", "h2c", limits)
	// A realm that limits lacks: the gate has no machine.
	h.cfg.Machine = "machine"
	h.cfg.AfterMerge = true
	return h
}

// ownRealms are the realms of a gate in which each lane has its suite.
var ownRealms = realms{"": 40 << 30, "suite": 16 << 30, "suite-main": 16 << 30}

// holdSuites holds each suite until the caller sends to the channel or closes
// it.
func (h *harness) holdSuites() chan struct{} {
	release := make(chan struct{})
	h.tasks.mu.Lock()
	defer h.tasks.mu.Unlock()
	h.tasks.holdOf = map[string]chan struct{}{"suite": release}
	return release
}

// suites are the tasks of the suites, in the order in which they started.
func (h *harness) suites() (all []map[string]any) {
	h.tasks.mu.Lock()
	defer h.tasks.mu.Unlock()
	for _, spawn := range h.tasks.spawns {
		if spawn["args"].([]any)[1] == "suite" {
			all = append(all, spawn)
		}
	}
	return all
}

// ask calls Check in the background.
func (h *harness) ask(t *testing.T, commit string) <-chan Result {
	t.Helper()
	out := make(chan Result, 1)
	go func() {
		defer close(out)
		out <- h.check(t, commit, false)
	}()
	return out
}

func (h *harness) listed(t *testing.T) listOutput {
	t.Helper()
	l, err := h.g.list(t.Context(), none{})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func (h *harness) awaitTested(t *testing.T, commit string) {
	t.Helper()
	await(t, "tested "+commit, func() bool { l := h.listed(t); return l.Tested != nil && l.Tested.Commit == commit })
}

const failing = "package b\n\nimport \"testing\"\n\nfunc TestBad(t *testing.T) { t.Error(\"always\") }\n"

// A call of Check runs beside the run of main, and neither has a file, a label
// or a realm of the other.
func TestACheckRunsBesideTheRunOfMain(t *testing.T) {
	h := laneHarness(t, ownRealms)
	release := h.holdSuites()
	main := h.git("rev-parse", "main")
	id := h.commit("change", map[string]string{"x": "x"})
	h.start(t)
	await(t, "the run of main", func() bool { return len(h.suites()) == 1 })
	answer := h.ask(t, id)
	await(t, "the run of the check beside that of main", func() bool { return len(h.suites()) == 2 })
	l := h.listed(t)
	if l.Running == nil || l.Running.Commit != id || l.MainRun == nil || l.MainRun.Commit != main || len(l.Waiting) != 0 {
		t.Errorf("List: %+v", l)
	}
	a, b := h.suites()[0], h.suites()[1]
	env := func(spawn map[string]any, name string) any { return spawn["env"].(map[string]any)[name] }
	if a["realm"] != "suite-main" || b["realm"] != "suite" || a["workdir"] == b["workdir"] || env(a, "GOCACHE") == env(b, "GOCACHE") || env(a, "CARGO_HOME") == env(b, "CARGO_HOME") {
		t.Errorf("the tasks:\n%v\n%v", a, b)
	}
	if !strings.HasPrefix(a["label"].(string), "gate-main-") || strings.HasPrefix(b["label"].(string), "gate-main-") {
		t.Errorf("the labels: %v, %v", a["label"], b["label"])
	}
	close(release)
	if res := <-answer; res.Result != passed {
		t.Errorf("the check: %+v", res)
	}
	h.awaitTested(t, main)
}

// A part starts beside the other lane only when the limit that binds holds
// both, and when each lane has a realm for it.
func TestAPartWaitsForTheOtherLane(t *testing.T) {
	for name, limits := range map[string]realms{
		"the limit of the gate holds one": {"": 30 << 30, "suite": 16 << 30, "suite-main": 16 << 30},
		"the lanes have one realm":        {"": 64 << 30, "suite": 16 << 30},
		"a realm of no limit":             {"": 64 << 30, "suite": 16 << 30, "suite-main": 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := laneHarness(t, limits)
			release := h.holdSuites()
			main := h.git("rev-parse", "main")
			id := h.commit("change", map[string]string{"x": "x"})
			h.start(t)
			await(t, "the run of main", func() bool { return len(h.suites()) == 1 })
			answer := h.ask(t, id)
			time.Sleep(500 * time.Millisecond)
			if n := len(h.suites()); n != 1 {
				t.Fatalf("%d suites at one time", n)
			}
			release <- struct{}{}
			await(t, "the run of the check", func() bool { return len(h.suites()) == 2 })
			close(release)
			if res := <-answer; res.Result != passed {
				t.Errorf("the check: %+v", res)
			}
			h.awaitTested(t, main)
		})
	}
}

// The merges that come during a run of main are tested together by the next
// one, of the tip, with no -race.
func TestAWholeRunAfterTheMergesHasTheTip(t *testing.T) {
	h := laneHarness(t, ownRealms)
	release := h.holdSuites()
	first := h.git("rev-parse", "main")
	h.start(t)
	await(t, "the run of main", func() bool { return len(h.suites()) == 1 })
	h.commit("main", map[string]string{"x": "x"})
	tip := h.commit("main", map[string]string{"y": "y"})
	close(release)
	h.awaitTested(t, tip)
	time.Sleep(200 * time.Millisecond)
	if !slices.Equal(h.tasks.order, []string{first, tip}) {
		t.Errorf("the runs: %v, want %v", h.tasks.order, []string{first, tip})
	}
	res := h.check(t, tip, false)
	if !res.Covers.Whole || res.Covers.Race {
		t.Errorf("covers: %+v", res.Covers)
	}
}

func TestAfterMergeFalseStartsNoRunOfMain(t *testing.T) {
	h := laneHarness(t, ownRealms)
	h.cfg.AfterMerge = false
	h.start(t)
	time.Sleep(300 * time.Millisecond)
	if n := h.tasks.started(); n != 0 {
		t.Errorf("%d tasks", n)
	}
	var help strings.Builder
	serve(t.Context(), []string{"-h"}, &help)
	if !strings.Contains(help.String(), "-after-merge") || !strings.Contains(help.String(), "(default true)") {
		t.Errorf("the help:\n%s", help.String())
	}
}

// A failed main takes no tested commit away, and a pass of a later commit
// takes the failure away. A new start keeps both.
func TestListHasTheTestedCommitAndTheFailureOfMain(t *testing.T) {
	h := laneHarness(t, ownRealms)
	h.start(t)
	good := h.git("rev-parse", "main")
	h.awaitTested(t, good)
	bad := h.commit("main", map[string]string{"b/b_test.go": failing})
	await(t, "the failure", func() bool { return h.listed(t).MainFailed != nil })
	h.stop()
	h.cfg.AfterMerge = false
	h.start(t)
	l := h.listed(t)
	if l.Tested == nil || l.Tested.Commit != good || l.Tested.At.IsZero() {
		t.Errorf("tested: %+v", l.Tested)
	}
	if f := l.MainFailed; f == nil || f.Commit != bad || f.At.IsZero() || !slices.Equal(f.Failures, []failedTest{{"example.test/m/b", "TestBad"}}) {
		t.Errorf("main_failed: %+v", f)
	}
	// An older commit that passes says nothing of the tip.
	h.check(t, good, true)
	if f := h.listed(t).MainFailed; f == nil || f.Commit != bad {
		t.Errorf("after a pass of an older commit: %+v", f)
	}
	h.stop()
	h.cfg.AfterMerge = true
	h.start(t)
	h.git("rm", "-q", "b/b_test.go")
	h.git("commit", "-q", "-m", "undo")
	fixed := h.git("rev-parse", "HEAD")
	h.awaitTested(t, fixed)
	if f := h.listed(t).MainFailed; f != nil {
		t.Errorf("after the repair: %+v", f)
	}
}

// A commit of a branch that passed whole and lands as it is needs no run.
func TestATipThatPassedWholeOnItsBranchIsTested(t *testing.T) {
	h := laneHarness(t, ownRealms)
	h.start(t)
	h.awaitTested(t, h.git("rev-parse", "main"))
	id := h.commit("change", map[string]string{"x": "x"})
	h.check(t, id, false)
	h.git("merge", "-q", "--ff-only", "change")
	h.awaitTested(t, id)
	if n := h.tasks.started(); n != 2 {
		t.Errorf("%d tasks", n)
	}
}

func TestANewStartJoinsBothLanes(t *testing.T) {
	h := laneHarness(t, ownRealms)
	release := h.holdSuites()
	main := h.git("rev-parse", "main")
	id := h.commit("change", map[string]string{"x": "x"})
	h.start(t)
	await(t, "the run of main", func() bool { return len(h.suites()) == 1 })
	// The stop of the gate ends this call.
	go h.g.check(t.Context(), checkInput{Commit: id})
	await(t, "the run of the check", func() bool { return len(h.suites()) == 2 })
	h.stop()
	h.start(t)
	l := h.listed(t)
	if l.Running == nil || l.Running.Commit != id || l.MainRun == nil || l.MainRun.Commit != main {
		t.Fatalf("List after a new start: %+v", l)
	}
	close(release)
	if res := h.check(t, id, false); res.Result != passed {
		t.Errorf("the check: %+v", res)
	}
	h.awaitTested(t, main)
	if n := h.tasks.started(); n != 2 {
		t.Errorf("%d tasks", n)
	}
}

// A new start holds what the tasks under way hold, before either lane starts a
// part.
func TestANewStartHoldsTheRealmOfTheTaskUnderWay(t *testing.T) {
	h := laneHarness(t, realms{"": 64 << 30, "suite": 16 << 30})
	release := h.holdSuites()
	main := h.git("rev-parse", "main")
	id := h.commit("change", map[string]string{"x": "x"})
	h.start(t)
	await(t, "the run of main", func() bool { return len(h.suites()) == 1 })
	h.stop()
	h.start(t)
	answer := h.ask(t, id)
	time.Sleep(500 * time.Millisecond)
	if n := len(h.suites()); n != 1 {
		t.Fatalf("%d suites in one realm", n)
	}
	close(release)
	if res := <-answer; res.Result != passed {
		t.Errorf("the check: %+v", res)
	}
	h.awaitTested(t, main)
}

// The state file of a gate with one line loads: a run of the day that has not
// started goes to the second lane.
func TestTheStateOfAnEarlierGateLoads(t *testing.T) {
	h := laneHarness(t, ownRealms)
	h.cfg.AfterMerge = false
	main := h.git("rev-parse", "main")
	id := h.commit("change", map[string]string{"x": "x"})
	old := `{"queue":[{"commit":"` + id + `"},{"commit":"` + main + `","full":true,"daily":true}],"results":[],"flakes":null,"logs":null}`
	if err := os.WriteFile(filepath.Join(h.cfg.State, "state.json"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	h.start(t)
	h.awaitTested(t, main)
	if res := h.check(t, id, false); res.Result != passed {
		t.Errorf("the check: %+v", res)
	}
	own := 0
	for _, spawn := range h.suites() {
		if strings.HasPrefix(spawn["label"].(string), "gate-main-") {
			own++
		}
	}
	if n := len(h.suites()); n != 2 || own != 1 {
		t.Errorf("%d runs, %d in the second lane", n, own)
	}
}

// A run empties no file of the other lane.
func TestARunEmptiesNoFileOfTheOtherLane(t *testing.T) {
	h := newMachineHarness(t, nil)
	var marks []string
	for _, dir := range []string{h.cfg.Work, h.cfg.VM, h.cfg.Crates} {
		mark := filepath.Join(dir, "main", "run", "mark")
		put(t, mark, "of the other lane")
		marks = append(marks, mark)
	}
	if res := h.check(t, h.git("rev-parse", "main"), false); res.Result != passed || res.Machine != machineRan {
		t.Errorf("the result: %+v", res)
	}
	for _, mark := range marks {
		if _, err := os.Stat(mark); err != nil {
			t.Error(err)
		}
	}
}

// The lanes take turns at the Nix part: the disk of its build and the volume of
// the closure are one.
func TestTheNixPartRunsInOneLaneAtATime(t *testing.T) {
	old := mergePoll
	mergePoll = 20 * time.Millisecond
	t.Cleanup(func() { mergePoll = old })
	h, marks := nixHarness(t, realms{"": 128 << 30, "suite": 16 << 30, "suite-main": 16 << 30, "nix": 16 << 30, "check": 12 << 30})
	h.stop()
	withFlake(h)
	release := make(chan struct{})
	h.tasks.holdOf = map[string]chan struct{}{"build": release}
	h.cfg.AfterMerge = true
	main := h.git("rev-parse", "main")
	id := h.commit("change", map[string]string{"flake.nix": "{\n  checks.x86_64-linux.switch = 2;\n}\n"})
	h.start(t)
	await(t, "the build of main", func() bool { return len(h.spawned("nix")) == 1 })
	go h.g.check(t.Context(), checkInput{Commit: id})
	await(t, "the suite of the check", func() bool { return len(h.suites()) == 2 })
	time.Sleep(500 * time.Millisecond)
	if n := len(h.spawned("nix")); n != 1 {
		t.Fatalf("%d builds at one time", n)
	}
	// A new start reads no report of the other lane.
	h.stop()
	h.start(t)
	close(release)
	res := h.check(t, id, false)
	h.awaitTested(t, main)
	if res.Result != passed || len(h.spawned("nix")) != 2 || count(marks, "switch") != 2 {
		t.Errorf("the result: %+v, builds %q", res, h.spawned("nix"))
	}
}

// A machine that waited for the other lane has its whole time.
func TestAMachineThatWaitedForTheOtherLaneKeepsItsTime(t *testing.T) {
	old := mergePoll
	mergePoll = 20 * time.Millisecond
	t.Cleanup(func() { mergePoll = old })
	h := newMachineHarness(t, realms{"": 64 << 30, "suite": 16 << 30, "suite-main": 16 << 30, "machine": 8 << 30})
	h.stop()
	release := make(chan struct{})
	h.tasks.holdOf = map[string]chan struct{}{"machine": release}
	h.cfg.AfterMerge = true
	id := h.commit("change", map[string]string{"x": "x"})
	h.start(t)
	await(t, "the machine of main", func() bool { return len(h.machineTasks()) == 1 })
	answer := h.ask(t, id)
	await(t, "the check that waits for the machine", func() bool {
		h.g.parts.mu.Lock()
		defer h.g.parts.mu.Unlock()
		return h.g.parts.waits == 1
	})
	h.g.mu.Lock()
	before := h.g.st.Queue[0].Deadline
	h.g.mu.Unlock()
	// The gate counts the wait in whole seconds.
	time.Sleep(2 * time.Second)
	if n := len(h.machineTasks()); n != 1 {
		t.Fatalf("%d machines in one realm", n)
	}
	close(release)
	if res := <-answer; res.Result != passed {
		t.Errorf("the check: %+v", res)
	}
	args := h.machineTasks()[1]["args"].([]any)
	deadline, err := time.Parse(time.RFC3339, args[len(args)-1].(string))
	if err != nil || deadline.Sub(before) < 2*time.Second {
		t.Errorf("the wait moved the end of the machine by %v: %v", deadline.Sub(before), err)
	}
}

// wholePass is a result of the commit that passed whole.
func wholePass(commit string) Result {
	covers := wholeCovers()
	return Result{Commit: commit, Result: passed, Covers: &covers}
}

// A run that started on an older main takes no newer record away.
func TestARunOfAnOlderMainKeepsTheNewerRecord(t *testing.T) {
	h := laneHarness(t, ownRealms)
	h.cfg.AfterMerge = false
	older := h.git("rev-parse", "main")
	newer := h.commit("main", map[string]string{"x": "x"})
	h.start(t)
	if err := h.g.git.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.g.note(t.Context(), wholePass(newer), true)
	h.g.note(t.Context(), wholePass(older), true)
	if l := h.listed(t); l.Tested == nil || l.Tested.Commit != newer {
		t.Errorf("tested: %+v", l.Tested)
	}
}

// The run of main leaves a call the realm of the suites that they share, also
// before the call asks for it, and starts no part while a call waits for one.
func TestACallOfCheckGoesFirst(t *testing.T) {
	h := newHarness(t)
	h.stop()
	h.linker.Serve("/sys/realm", "h2c", realms{"": 64 << 30, "suite": 16 << 30, "machine": 8 << 30, "nix": 16 << 30})
	calls, main := h.g.lane(false), h.g.lane(true)
	takes := func(l *lane, label, realm string) bool {
		t.Helper()
		ok, err := l.take(t.Context(), label, realm, false)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	h.g.st.Queue = []entry{{Commit: "c"}}
	if takes(main, "main-suite", "suite") {
		t.Error("the run of main takes the suite before the call has had it")
	}
	if !takes(calls, "suite", "suite") {
		t.Fatal("the call has no suite")
	}
	calls.release("suite")
	if !takes(main, "main-suite", "suite") {
		t.Error("the run of main has no suite after that of the call")
	}
	ctx, cancel := context.WithCancel(t.Context())
	left := make(chan error)
	go func() {
		_, err := calls.take(ctx, "suite", "suite", true)
		left <- err
	}()
	await(t, "the call that waits", func() bool {
		h.g.parts.mu.Lock()
		defer h.g.parts.mu.Unlock()
		return h.g.parts.waits == 1
	})
	if takes(main, "main-machine", "machine") {
		t.Error("the run of main starts a part while a call waits")
	}
	cancel()
	<-left
	if !takes(main, "main-machine", "machine") {
		t.Error("the run of main has no machine after the call left")
	}
}

// A commit that main does not have says nothing of main, whatever it passed.
func TestOnlyACommitOfMainIsTested(t *testing.T) {
	h := laneHarness(t, ownRealms)
	h.cfg.AfterMerge = false
	id := h.commit("change", map[string]string{"x": "x"})
	h.start(t)
	if err := h.g.git.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.g.note(t.Context(), wholePass(id), true)
	if l := h.listed(t); l.Tested != nil {
		t.Errorf("tested: %+v", l.Tested)
	}
}

func TestACallOfCheckJoinsTheRunOfMain(t *testing.T) {
	h := laneHarness(t, ownRealms)
	release := h.holdSuites()
	main := h.git("rev-parse", "main")
	h.start(t)
	await(t, "the run of main", func() bool { return len(h.suites()) == 1 })
	answer := h.ask(t, main)
	time.Sleep(500 * time.Millisecond)
	if n := len(h.suites()); n != 1 {
		t.Errorf("%d suites of one commit", n)
	}
	close(release)
	if res := <-answer; res.Result != passed {
		t.Errorf("the check: %+v", res)
	}
}

// A run of the tip that gave no result does not run again at the next look.
func TestARunOfMainWithNoResultWaits(t *testing.T) {
	h := laneHarness(t, ownRealms)
	h.tasks.end = "stopped"
	h.start(t)
	await(t, "the run of main", func() bool { return len(h.suites()) == 1 })
	time.Sleep(500 * time.Millisecond)
	if n := len(h.suites()); n != 1 {
		t.Errorf("%d runs", n)
	}
}

// main_failed has the bound of a result, and no entry that names no test.
func TestMainFailedHasFiftyTests(t *testing.T) {
	h := laneHarness(t, ownRealms)
	h.cfg.AfterMerge = false
	h.start(t)
	if err := h.g.git.fetch(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := wholePass(h.git("rev-parse", "main"))
	r.Result, r.Failures = failed, []Failure{{Text: "20 more failures: Log has them"}}
	for i := range maxFailures + 20 {
		r.Failures = append(r.Failures, Failure{Package: "p", Test: fmt.Sprintf("Test%d", i)})
	}
	h.g.note(t.Context(), r, true)
	f := h.listed(t).MainFailed
	if f == nil || len(f.Failures) != maxFailures || f.Failures[0].Test != "Test0" || f.Failures[maxFailures-1].Test != "Test49" {
		t.Errorf("main_failed: %+v", f)
	}
}
