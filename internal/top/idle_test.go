package top

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
)

// idleRealms has sealab, sealab/lenttest, and below that review and work.
const idleRealms = `{"realms":[
 {"id":"rrrr0001","name":"sealab"},
 {"id":"rrrr0002","name":"sealab/lenttest"},
 {"id":"rrrr0003","name":"sealab/lenttest/review"},
 {"id":"rrrr0004","name":"sealab/lenttest/work"}]}`

const (
	endedReview = `{"id":"tttt0002","realm":"sealab/lenttest/review","label":"rev","state":"exited"}`
	endedWork   = `{"id":"tttt0003","realm":"sealab/lenttest/work","label":"made","state":"exited"}`
	leadRuns    = `{"id":"tttt0001","realm":"sealab","label":"lead","state":"running"}`
	workerRuns  = `{"id":"tttt0004","realm":"sealab/lenttest/work","label":"worker","state":"running"}`
	workerEnded = `{"id":"tttt0004","realm":"sealab/lenttest/work","label":"worker","state":"exited"}`
)

func tasksOf(tasks ...string) string { return `{"tasks":[` + strings.Join(tasks, ",") + `]}` }

func idleHost(tasks ...string) *host {
	return &host{realms: idleRealms, tasks: tasksOf(tasks...)}
}

func (h *host) setTasks(tasks ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.tasks = tasksOf(tasks...)
}

// quickFolds polls often and folds a realm after d with nothing that runs.
func quickFolds(t *testing.T, d time.Duration) {
	t.Helper()
	poll, after := pollEvery, foldAfter
	pollEvery, foldAfter = 50*time.Millisecond, d
	t.Cleanup(func() { pollEvery, foldAfter = poll, after })
}

// reads waits until the view read the list of the tasks n more times.
func reads(t *testing.T, h *host, n int) {
	t.Helper()
	count := func() int {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.taskLists
	}
	want := count() + n
	waitFor(t, "more reads", func() bool { return count() >= want })
}

func wantUnfolded(t *testing.T, sim tcell.SimulationScreen, name string) {
	t.Helper()
	l := wait(t, sim, name)
	if strings.Contains(l, name+" +") {
		t.Fatalf("%s is folded: %q", name, l)
	}
}

// The tree opens with each realm folded that has lines below it and in which
// nothing runs, the highest one that holds: its parent, in which something
// runs, is open.
func TestTheTreeOpensWithIdleRealmsFolded(t *testing.T) {
	quickFolds(t, time.Hour)
	sim, _ := screen(t, serveHost(t, idleHost(leadRuns, endedReview, endedWork)))
	wait(t, sim, "tttt0001", "lead", "run")
	wait(t, sim, "lenttest/ +2")
	wantUnfolded(t, sim, "sealab/")
	screenLacks(t, sim, "review/")
	screenLacks(t, sim, "work/")
}

// A tree in which nothing runs shows its top level. With top REALM the rule
// holds for what is below the realm.
func TestATreeWithNothingThatRunsShowsItsTopLevel(t *testing.T) {
	quickFolds(t, time.Hour)
	socket := serveHost(t, idleHost(endedReview, endedWork))
	sim, _ := screen(t, socket)
	wait(t, sim, "sealab/ +3")
	screenLacks(t, sim, "lenttest")

	scoped, _ := screen(t, socket, WithRealm("rrrr0001"))
	wait(t, scoped, "lenttest/ +2")
	wantUnfolded(t, scoped, "sealab/")
}

// A task that starts or runs, and a daemon in any state, keep each realm above
// them open.
func TestWhatRunsAndADaemonKeepARealmOpen(t *testing.T) {
	task := func(state string) string {
		return `{"tasks":[{"id":"tttt0009","realm":"sealab/lenttest/work","label":"x","state":"` + state + `"}]}`
	}
	daemon := func(state, last string) string {
		return `{"tasks":[],"daemons":[{"id":"dddd0001","name":"bot","realm":"sealab/lenttest/work","state":"` + state + `","last_state":"` + last + `"}]}`
	}
	for name, tasks := range map[string]string{
		"a task that starts":    task("starting"),
		"a task that runs":      task("running"),
		"a daemon that waits":   daemon("waiting", "exited"),
		"a daemon that failed":  daemon("waiting", "failed"),
		"a daemon that stopped": daemon("stopped", ""),
		"a daemon that runs":    daemon("running", ""),
		"a daemon that stops":   daemon("stopping", ""),
	} {
		t.Run(name, func(t *testing.T) {
			quickFolds(t, 0)
			h := idleHost()
			h.tasks = tasks
			sim, _ := screen(t, serveHost(t, h))
			wait(t, sim, "work")
			reads(t, h, 3)
			wantUnfolded(t, sim, "lenttest/")
			wantUnfolded(t, sim, "sealab/")
		})
	}
}

// A realm unfolds when a task starts below it, and folds a time after the last
// one ended, not at once.
func TestARealmUnfoldsForATaskAndFoldsAfterTheLastEnds(t *testing.T) {
	quickFolds(t, 2*time.Second)
	h := idleHost(leadRuns, endedReview, endedWork)
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "lenttest/ +2")
	h.setTasks(leadRuns, endedReview, endedWork, workerRuns)
	wait(t, sim, "work#worker", "run")
	wantUnfolded(t, sim, "lenttest/")
	h.setTasks(leadRuns, endedReview, endedWork, workerEnded)
	wait(t, sim, "work/")
	ended := time.Now()
	reads(t, h, 5)
	wantUnfolded(t, sim, "lenttest/")
	wait(t, sim, "lenttest/ +2")
	if waited := time.Since(ended); waited < time.Second {
		t.Errorf("the realm folded %v after the task ended", waited)
	}
}

// A person's Right and Left on a realm win over the rule while the view runs.
func TestAPersonsLeftAndRightWinOverTheRule(t *testing.T) {
	quickFolds(t, 0)
	h := idleHost(leadRuns, endedReview, endedWork)
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001", "lead", "run")
	clickOn(t, sim, "lenttest/ +2")
	selected(t, sim, "lenttest/")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "review/")
	// The selection leaves the realm, so only the person's choice holds it open.
	clickOn(t, sim, "tttt0001")
	selected(t, sim, "tttt0001")
	reads(t, h, 3)
	wantUnfolded(t, sim, "lenttest/")
	wait(t, sim, "work/")

	clickOn(t, sim, "sealab/")
	selected(t, sim, "sealab/")
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "sealab/ +4")
	h.setTasks(leadRuns, endedReview, endedWork, workerRuns, strings.Replace(workerRuns, "tttt0004", "tttt0005", 1))
	wait(t, sim, "sealab/ +6")
	reads(t, h, 3)
	wait(t, sim, "sealab/ +6")
}

// A Right that splits a shared line keeps the realm open when its task ends.
func TestARightOnASharedLineKeepsTheRealmOpen(t *testing.T) {
	quickFolds(t, 0)
	// The task in review keeps lenttest open.
	reviewRuns := strings.Replace(endedReview, "exited", "running", 1)
	h := idleHost(leadRuns, reviewRuns, workerRuns)
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001", "lead", "run")
	clickOn(t, sim, "work#worker")
	selected(t, sim, "work#worker")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "tttt0004", "worker")
	clickOn(t, sim, "tttt0001")
	selected(t, sim, "tttt0001")
	h.setTasks(leadRuns, reviewRuns, workerEnded)
	waitFor(t, "the end", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "tttt0004") })
	rune_(sim, 'e')
	wait(t, sim, "tttt0004", "worker")
	wantUnfolded(t, sim, "work/")
}

// A realm that holds the selection does not fold by itself. It folds when the
// selection leaves it.
func TestARealmWithTheSelectionInsideDoesNotFold(t *testing.T) {
	quickFolds(t, 0)
	h := idleHost(leadRuns, endedReview, workerRuns)
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001", "lead", "run")
	clickOn(t, sim, "work#worker")
	selected(t, sim, "work#worker")
	h.setTasks(leadRuns, endedReview, workerEnded)
	wait(t, sim, "tttt0004", "worker", "exit")
	reads(t, h, 3)
	wantUnfolded(t, sim, "lenttest/")
	selected(t, sim, "tttt0004")
	clickOn(t, sim, "tttt0001")
	wait(t, sim, "lenttest/ +2")
}

// e counts the ended tasks in the +N of a fold, and a filter shows a line
// below a fold that the rule made.
func TestEAndTheFilterWithAnIdleFold(t *testing.T) {
	quickFolds(t, time.Hour)
	h := idleHost(leadRuns, endedReview, endedWork)
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001", "lead", "run")
	wait(t, sim, "lenttest/ +2")
	rune_(sim, 'e')
	wait(t, sim, "lenttest/ +4")
	rune_(sim, 'e')
	wait(t, sim, "lenttest/ +2")
	rune_(sim, '/')
	for _, r := range "review" {
		rune_(sim, r)
	}
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "review/")
	if slices.ContainsFunc(text(sim), func(l string) bool { return strings.Contains(l, " +") }) {
		t.Errorf("the filter leaves a fold:\n%s", strings.Join(text(sim), "\n"))
	}
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "lenttest/ +2")
}

// A Left that joins the lines again undoes the Right: the rule holds again.
func TestALeftThatJoinsALineGivesTheRealmBackToTheRule(t *testing.T) {
	quickFolds(t, 0)
	reviewRuns := strings.Replace(endedReview, "exited", "running", 1)
	h := idleHost(leadRuns, reviewRuns, workerRuns)
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001", "lead", "run")
	clickOn(t, sim, "work#worker")
	selected(t, sim, "work#worker")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "tttt0004", "worker")
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "work#worker")
	clickOn(t, sim, "tttt0001")
	selected(t, sim, "tttt0001")
	h.setTasks(leadRuns, reviewRuns, workerEnded)
	waitFor(t, "the end", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "work#") })
	rune_(sim, 'e')
	wait(t, sim, "work/ +1")
}

// A person's Right on a realm stays when the realm comes to share its line.
func TestARightStaysWhenTheRealmSharesItsLine(t *testing.T) {
	quickFolds(t, 0)
	reviewRuns := strings.Replace(endedReview, "exited", "running", 1)
	h := idleHost(leadRuns, reviewRuns, endedWork)
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001", "lead", "run")
	rune_(sim, 'e')
	clickOn(t, sim, "work/ +1")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "tttt0003", "made")
	clickOn(t, sim, "tttt0001")
	selected(t, sim, "tttt0001")
	rune_(sim, 'e')
	h.setTasks(leadRuns, reviewRuns, endedWork, workerRuns)
	wait(t, sim, "work#worker")
	h.setTasks(leadRuns, reviewRuns, endedWork)
	waitFor(t, "the end", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "work#") })
	rune_(sim, 'e')
	wait(t, sim, "tttt0003", "made")
	wantUnfolded(t, sim, "work/")
}
