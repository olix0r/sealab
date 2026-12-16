package top

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
)

// tl returns the line of a task at depth, with name and state.
func tl(depth int, name, state string) line {
	return line{kind: taskLine, depth: depth, name: name, state: state, key: "task " + name}
}

func names(lines []line) string {
	var n []string
	for _, l := range lines {
		n = append(n, l.name)
	}
	return strings.Join(n, " ")
}

// With e off, a task that ended has no line, but for one with a task below it that has
// not ended, and the selected line with the lines above it.
func TestWithoutEndedKeepsTheShapeAndTheSelection(t *testing.T) {
	realm := line{kind: realmLine, name: "team", key: "realm team"}
	total := line{kind: totalLine, name: "TOTAL", key: "total"}
	for _, c := range []struct {
		what     string
		selected string
		lines    []line
		want     string
	}{
		{"an ended task goes", "", []line{realm, tl(1, "a", "exited"), tl(1, "b", "running"), total}, "team b TOTAL"},
		{"an ended task above a running one stays", "", []line{realm, tl(1, "a", "failed"), tl(2, "b", "running"), total}, "team a b TOTAL"},
		{"a chain of ended tasks goes whole", "", []line{realm, tl(1, "a", "stopped"), tl(2, "b", "exited"), tl(3, "c", "failed"), total}, "team TOTAL"},
		{"a running task deep in a chain keeps the chain", "", []line{realm, tl(1, "a", "stopped"), tl(2, "b", "exited"), tl(3, "c", "starting"), total}, "team a b c TOTAL"},
		{"the selected ended task stays with the lines above it", "task c", []line{realm, tl(1, "a", "stopped"), tl(2, "b", "exited"), tl(3, "c", "failed"), tl(1, "d", "exited"), total}, "team a b c TOTAL"},
		{"a realm with only ended tasks stays", "", []line{realm, tl(1, "a", "exited"), total}, "team TOTAL"},
		{"a task with no state has not ended", "", []line{realm, tl(1, "a", ""), tl(1, "b", "starting"), tl(1, "c", "running"), total}, "team a b c TOTAL"},
	} {
		if got := names(withoutEnded(c.lines, c.selected)); got != c.want {
			t.Errorf("%s: the lines are %q, want %q", c.what, got, c.want)
		}
	}
}

// Each of the three states is a state of a task that ended.
func TestEachEndedStateEnds(t *testing.T) {
	for _, s := range []string{"exited", "failed", "stopped"} {
		if !tl(1, "a", s).ended() {
			t.Errorf("the state %q has not ended", s)
		}
	}
	for _, s := range []string{"", "starting", "running"} {
		if tl(1, "a", s).ended() {
			t.Errorf("the state %q has ended", s)
		}
	}
	if (line{kind: realmLine, state: "exited"}).ended() {
		t.Error("a realm has ended")
	}
}

// endedHost is teamHost with the task tttt0002 ended with calls. The task tttt0004 ended and called no model.
func endedHost() *host {
	h := teamHost()
	h.usage.Rows = append(h.usage.Rows, row("/rrrr0001/tttt0002", "big", 2, 1, 1, 1, 1, "2026-12-14T11:58:30Z"))
	return h
}

// The realm's line and TOTAL hold the calls of the tasks that are hidden.
func TestTheSumsHoldTheHiddenTasks(t *testing.T) {
	h := endedHost()
	s := snap(t, h.realms, h.tasks, h.usage.Rows...)
	all := s.lines(nil)
	hidden := withoutEnded(all, "")
	if len(hidden) != len(all)-2 {
		t.Fatalf("%d lines hidden, want 2", len(all)-len(hidden))
	}
	calls := map[string]int64{}
	for _, l := range all {
		calls[l.key] = l.sums.calls
	}
	for _, l := range hidden {
		if (l.name == "team" || l.kind == totalLine) && l.sums.calls != calls[l.key] || l.kind == totalLine && l.sums.calls != 7 {
			t.Errorf("%s has %d calls with the ended tasks hidden, and %d shown", l.name, l.sums.calls, calls[l.key])
		}
	}
}

// The screen has no ended task at the start, and the status counts it: e
// shows it and e hides it again.
// The poll is longer than the wait, so only the key can change the screen.
func TestEShowsAndHidesTheEndedTasks(t *testing.T) {
	old := pollEvery
	pollEvery = 10 * waitMost
	t.Cleanup(func() { pollEvery = old })
	sim, _ := screen(t, serveHost(t, endedHost()))
	wait(t, sim, "tttt0001 lead")
	wait(t, sim, "2 ended, e shows them")
	waitFor(t, "no line of the ended task", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "tttt0002") })
	key(sim, tcell.KeyRune, 'e')
	wait(t, sim, "tttt0002", "exited")
	wait(t, sim, "tttt0004", "exited")
	wait(t, sim, "e hides the ended")
	key(sim, tcell.KeyRune, 'e')
	wait(t, sim, "2 ended, e shows them")
	waitFor(t, "no line of the ended task", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "tttt0002") })
}

// A filter that names a hidden task shows it, with no count of the hidden.
func TestAFilterSearchesTheHiddenTasks(t *testing.T) {
	sim, _ := screen(t, serveHost(t, endedHost()))
	wait(t, sim, "2 ended, e shows them")
	key(sim, tcell.KeyRune, '/')
	for _, r := range "exited" {
		key(sim, tcell.KeyRune, r)
	}
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "filter exited")
	wait(t, sim, "tttt0002", "exited")
	wait(t, sim, "tttt0004", "exited")
	if all := strings.Join(text(sim), "\n"); strings.Contains(all, "ended, e shows") {
		t.Errorf("the status counts the hidden under a filter:\n%s", all)
	}
}

// An e in the input of the filter is a letter.
func TestAnEInTheFilterIsText(t *testing.T) {
	sim, _ := screen(t, serveHost(t, endedHost()))
	wait(t, sim, "2 ended, e shows them")
	key(sim, tcell.KeyRune, '/')
	key(sim, tcell.KeyRune, 'e')
	wait(t, sim, "filter: e")
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "filter e")
	if all := strings.Join(text(sim), "\n"); strings.Contains(all, "e hides the ended") {
		t.Errorf("the e toggled the hiding:\n%s", all)
	}
}
