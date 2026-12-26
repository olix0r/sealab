package top

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
)

// rootRow finds the line of the root, "/", on the screen of the tree: its cell of
// ID is empty, and the bar of the keys has "/" with one blank after it.
const rootRow = "  /  "

// joinLines has the realm jev with the one daemon jev, the realm lab with the
// one task lead, and the realm team with two tasks.
func joinLines() []line {
	return []line{
		{kind: realmLine, name: "jev", id: "rrrr0001", key: "realm jev", path: "/rrrr0001", sums: sums{calls: 9}},
		{kind: daemonLine, depth: 1, name: "dddd0001", label: "jev", state: "running", stateText: "run", image: "jev", network: heldNetwork, devices: "gpu", detail: "running, task tttt0001", key: "daemon dddd0001", opens: &line{kind: taskLine, name: "tttt0001", path: "/rrrr0001/tttt0001"}, sums: sums{calls: 4}},
		{kind: realmLine, name: "lab", id: "rrrr0002", key: "realm lab", path: "/rrrr0002"},
		{kind: taskLine, depth: 1, name: "tttt0002", label: "lead", state: "running", stateText: "run", image: "claude", key: "task tttt0002"},
		{kind: realmLine, name: "team", id: "rrrr0003", key: "realm team", path: "/rrrr0003"},
		{kind: taskLine, depth: 1, name: "tttt0003", label: "a", state: "running", key: "task tttt0003"},
		{kind: taskLine, depth: 1, name: "tttt0004", label: "b", state: "running", key: "task tttt0004"},
		{kind: totalLine, name: "/", key: "total"},
	}
}

func lineKeys(lines []line) string {
	var out []string
	for _, l := range lines {
		out = append(out, l.key)
	}
	return strings.Join(out, ", ")
}

// A realm with one line below it, of a daemon or a task, is one line: the
// realm's, with the state, the image and the network of the other.
// Its numbers stay those of the realm. A realm with two tasks is as it was.
func TestARealmWithOneTaskIsOneLine(t *testing.T) {
	out := joined(joinLines(), nil, "")
	if got, want := lineKeys(out), "realm jev, realm lab, realm team, task tttt0003, task tttt0004, total"; got != want {
		t.Fatalf("the lines are %s, want %s", got, want)
	}
	jev, lab := out[0], out[1]
	if jev.stateText != "run" || jev.imageOf() != "jev" || jev.networkOf() != heldNetwork || jev.devicesOf() != "gpu" || jev.sums.calls != 9 {
		t.Errorf("the line of jev has state %q, image %q, network %q and %d calls", jev.stateText, jev.imageOf(), jev.networkOf(), jev.sums.calls)
	}
	// The daemon has the name of its realm, which stands once.
	if id, name := jev.idName(); id != "rrrr0001" || name != "jev&" {
		t.Errorf("the line of jev is %q %q", id, name)
	}
	if _, name := lab.idName(); name != "lab#lead" {
		t.Errorf("the line of lab has the name %q, want both names", name)
	}

	if _, name := (line{kind: realmLine, name: "lab", one: &line{kind: taskLine, name: "tttt0002"}}).idName(); name != "lab#" {
		t.Errorf("a realm whose task has no label has the name %q", name)
	}
	// The line of a realm has its whole name when the lists lack the realm above.
	if _, name := (line{kind: realmLine, name: "x/jev", one: &line{kind: daemonLine, name: "dddd0001", label: "jev"}}).idName(); name != "x/jev&" {
		t.Errorf("the line has the name %q, want the label once", name)
	}
	for _, l := range []line{out[2], {kind: topLine, name: "team"}} {
		if _, name := l.idName(); name != "team/" {
			t.Errorf("a realm that shares no line has the name %q", name)
		}
	}
	if _, name := (line{kind: realmLine, name: "bot", one: &line{kind: daemonLine, label: "simhorse"}}).idName(); name != "bot&simhorse" {
		t.Errorf("a realm with a daemon of another name has the name %q", name)
	}
	if got := out[2].one; got != nil {
		t.Errorf("the realm with two tasks has the line %+v", got)
	}
}

// A realm that the person split, one that holds a task that ended, one with a
// task that ran another and one with a realm alone below it keep their lines.
func TestTheLinesThatAreNotJoined(t *testing.T) {
	all := joinLines()
	if got := joined(all, map[string]bool{"realm jev": true, "realm lab": true}, ""); len(got) != len(all) {
		t.Errorf("the split realms give %s", lineKeys(got))
	}
	for name, below := range map[string][]line{
		"ended":        {{kind: taskLine, depth: 1, state: "exited", key: "a"}},
		"a task below": {{kind: taskLine, depth: 1, state: "running", key: "a"}, {kind: taskLine, depth: 2, state: "running", key: "b"}},
		"a realm":      {{kind: realmLine, depth: 1, key: "a"}},
		"nothing":      nil,
	} {
		all := append([]line{{kind: realmLine, key: "realm r"}}, below...)
		if got := joined(all, nil, ""); len(got) != len(all) {
			t.Errorf("%s: the lines are %s", name, lineKeys(got))
		}
	}
}

// Right splits the line and Left joins it again. A filter, and e, show each
// line apart, and the lines join again after.
func TestRightSplitsAJoinedLineAndLeftJoinsIt(t *testing.T) {
	const whole = "realm jev, daemon dddd0001, realm lab, task tttt0002, realm team, task tttt0003, task tttt0004, total"
	const one = "realm jev, realm lab, realm team, task tttt0003, task tttt0004, total"
	v := newView(t.Context(), nil)
	v.all, v.selected = joinLines(), "realm jev"
	is := func(when, want string) {
		t.Helper()
		if got := lineKeys(v.shown); got != want || v.selected != "realm jev" {
			t.Fatalf("%s: the lines are %s, and the selection is %q", when, got, v.selected)
		}
	}
	v.fillTree()
	is("at first", one)
	v.key(tcell.NewEventKey(tcell.KeyRight, 0, 0))
	is("after Right", strings.Replace(one, "realm jev", "realm jev, daemon dddd0001", 1))
	v.key(tcell.NewEventKey(tcell.KeyLeft, 0, 0))
	is("after Left", one)
	v.key(tcell.NewEventKey(tcell.KeyRune, 'e', 0))
	is("with e", whole)
	v.key(tcell.NewEventKey(tcell.KeyRune, 'e', 0))
	is("without e", one)
	v.filterOn = "dddd0001"
	v.fillTree()
	is("with a filter", "realm jev, daemon dddd0001, total")
	v.key(tcell.NewEventKey(tcell.KeyEscape, 0, 0))
	is("after Esc", one)
}

// A selected line does not join: the selection stays on it when the other
// tasks of its realm end, and it joins when the selection goes.
func TestTheSelectedLineDoesNotJoin(t *testing.T) {
	v := newView(t.Context(), nil)
	v.all, v.selected = joinLines(), "task tttt0003"
	v.fillTree()
	v.all = joinLines()
	v.all[6].state = "exited"
	for range 3 {
		v.fillTree()
		if got := lineKeys(v.shown); got != "realm jev, realm lab, realm team, task tttt0003, total" || v.selected != "task tttt0003" {
			t.Fatalf("the lines are %s, and the selection is %q", got, v.selected)
		}
	}
	v.selected = "realm jev"
	v.fillTree()
	if got := lineKeys(v.shown); got != "realm jev, realm lab, realm team, total" {
		t.Errorf("the lines are %s with the selection away", got)
	}
}

// When the task on the selected line of a realm ends, the selection goes to
// the task, which stays with its state and its output until the selection
// moves, also when another task starts in the same poll.
func TestATaskThatEndsOnTheSelectedJoinedLineStays(t *testing.T) {
	for _, starts := range []bool{false, true} {
		v := newView(t.Context(), nil)
		v.all, v.selected = joinLines(), "realm lab"
		v.fillTree()
		v.all = joinLines()
		v.all[3].state, v.all[3].stateText = "failed", "fail"
		if starts {
			next := line{kind: taskLine, depth: 1, name: "tttt0009", state: "running", key: "task tttt0009"}
			v.all = append(append(append([]line{}, v.all[:4]...), next), v.all[4:]...)
		}
		for range 3 {
			v.fillTree()
			l, _ := v.selectedLine()
			if out, why := l.outputOf(); l.key != "task tttt0002" || l.stateText != "fail" || out.ID != "tttt0002" {
				t.Fatalf("the selected line is %q with state %q, and p gives %+v %s", l.key, l.stateText, out, why)
			}
		}
		v.selected = "realm jev"
		v.fillTree()
		if got := lineKeys(v.shown); strings.Contains(got, "tttt0002") {
			t.Errorf("the ended task stays with the selection away: %s", got)
		}
	}
}

// The state of a daemon that waits after a run that failed is red on the
// joined line as on its own.
func TestAJoinedLineHasTheRoleOfTheState(t *testing.T) {
	r := joined([]line{{kind: realmLine, key: "realm r"}, {kind: daemonLine, depth: 1, state: "waiting", failed: true, key: "a"}}, nil, "")[0]
	if got, ok := r.stateRole(); !ok || got != roleFailed {
		t.Errorf("the role is %v %v, want that of a failure", got, ok)
	}
}

// Enter and u act on the realm of a joined line, and t, p and i on its task.
func TestTheKeysOfAJoinedLine(t *testing.T) {
	jev := joined(joinLines(), nil, "")[0]
	if got, _ := jev.viewOf(); got != (rex.View{Kind: rex.Realm, ID: "rrrr0001"}) {
		t.Errorf("Enter opens %+v", got)
	}
	if got, _ := jev.usageOf(); got != (rex.View{Kind: rex.Usage, ID: "rrrr0001"}) {
		t.Errorf("u opens %+v", got)
	}
	if got, why := jev.outputOf(); got.ID != "tttt0001" {
		t.Errorf("p opens %+v, %s", got, why)
	}
	if _, why := jev.traceOf(); why != "the lists give no trace of this task" {
		t.Errorf("t says %q, want the answer of the task", why)
	}
	if jev.detail != "running, task tttt0001" {
		t.Errorf("i says %q", jev.detail)
	}
}

// splitSub splits the line of the realm team/sub and its one task, worker.
func splitSub(t *testing.T, sim tcell.SimulationScreen) {
	t.Helper()
	wait(t, sim, "sub#worker", "run")
	clickOn(t, sim, "sub#worker")
	selected(t, sim, "sub#worker")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "tttt0003", " worker")
}

// A joined line holds no fold that the screen does not show: the task that
// ends on it stays, and a second task shows when it starts.
func TestAJoinedLineHoldsNoFold(t *testing.T) {
	v := newView(t.Context(), nil)
	v.all, v.selected = joinLines(), "task tttt0002"
	v.fillTree()
	v.key(tcell.NewEventKey(tcell.KeyLeft, 0, 0))
	v.key(tcell.NewEventKey(tcell.KeyLeft, 0, 0))
	if l, _ := v.selectedLine(); l.key != "realm lab" || l.one == nil {
		t.Fatalf("after Left twice the selected line is %+v", l)
	}
	if len(v.folded) != 0 {
		t.Errorf("the joined line holds the fold %v", v.folded)
	}
	v.all = joinLines()
	v.all[3].state = "failed"
	v.fillTree()
	if v.selected != "task tttt0002" {
		t.Errorf("the selection is %q, want the task that ended", v.selected)
	}
}
