package top

import (
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// place names the place that a modifier chooses: "below" for none.
func wantPlace(m tcell.ModMask) string {
	switch {
	case m&tcell.ModCtrl != 0:
		return "tab"
	case m&tcell.ModAlt != 0:
		return "right"
	}
	return "below"
}

// pressWith injects Enter or the rune r with mod: a Ctrl with a letter as the
// key that tcell gives for it when ctrlKey is set.
func pressWith(sim tcell.SimulationScreen, name string, mod tcell.ModMask, ctrlKey bool) {
	if name == "Enter" {
		sim.InjectKey(tcell.KeyEnter, 0, mod)
		return
	}
	r := rune(name[0])
	if ctrlKey && mod == tcell.ModCtrl {
		sim.InjectKey(tcell.KeyCtrlA+tcell.Key(r-'a'), 0, tcell.ModNone)
		return
	}
	sim.InjectKey(tcell.KeyRune, r, mod)
}

// doubleClickWith clicks twice on the line that holds x with mod, when no
// click waits: the first click selects the line, and the second is the double
// click.
func doubleClickWith(t *testing.T, sim tcell.SimulationScreen, x string, mod tcell.ModMask) {
	t.Helper()
	y := rowOf(t, sim, x)
	for range 2 {
		tap(sim, 4, y, mod)
	}
}

// openWhere returns the arguments of the call of rex that opens v in the
// place, next to the pane of this process.
func openWhere(socket, where string, v rex.View) []string {
	if where != "tab" {
		return openView(socket, where, ownBlock, v)
	}
	a := openView(socket, "below", ownBlock, v)
	return append([]string{"run", "-s", ownBlock}, a[6:]...)
}

// The tests of the places of a view run each key of each view that opens
// another view with no modifier, with Alt and with Ctrl, in the two forms of
// Ctrl with a letter. The stand-in holds the arguments of each call.
type placeCase struct {
	view  string
	how   string // Enter, a letter, or "double click"
	line  string // the line to select
	setup func(t *testing.T) (tcell.SimulationScreen, *rextest.Stub, string)
	want  rex.View
}

func treeSetup(t *testing.T) (tcell.SimulationScreen, *rextest.Stub, string) {
	s := rextest.New(t, "")
	socket := serveHost(t, tracedHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	return sim, s, socket
}

func taskViewSetup(t *testing.T) (tcell.SimulationScreen, *rextest.Stub, string) {
	traces := map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)}
	h := tracesHost(traces)
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	sim, s, socket := withRex(t, h, rex.View{Kind: rex.Task, ID: "tttt0001"})
	// Show of the task can answer after the spans. Its answer fills the box
	// task and adds the part detail, which move the spans down.
	wait(t, sim, "state   running")
	wait(t, sim, " detail ")
	wait(t, sim, "session")
	selected(t, sim, "claude_code.tool")
	return sim, s, socket
}

func traceViewSetup(t *testing.T) (tcell.SimulationScreen, *rextest.Stub, string) {
	return traceWithRex(t, "")
}

func lifeViewSetup(t *testing.T) (tcell.SimulationScreen, *rextest.Stub, string) {
	traces := map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)}
	h := tracesHost(traces)
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	sim, s, socket := withRex(t, h, rex.View{Kind: rex.Trace, ID: traceA})
	wait(t, sim, "team lead open |")
	selected(t, sim, "team lead open |")
	return sim, s, socket
}

func realmViewSetup(t *testing.T) (tcell.SimulationScreen, *rextest.Stub, string) {
	traces, lines := jobs(1, false)
	traces[traceID] = driverTrace()
	h := realmHost(traces, append(lines, exportLine(dPath, otlpSpan(traceID, sid(2), otlp.TaskSpanName)))...)
	h.tasks = `{"tasks":[{"id":"d","realm":"team","label":"driver-earlyanswer","state":"running"}]}`
	sim, s, socket := withRex(t, h, rex.View{Kind: rex.Host})
	wait(t, sim, "job-0")
	wait(t, sim, "driver-earlyanswer", "+12")
	wait(t, sim, realmKeysText)
	return sim, s, socket
}

// holdSetup is the view of a realm with its services open, so that a line is
// one of them.
func holdSetup(t *testing.T) (tcell.SimulationScreen, *rextest.Stub, string) {
	h := teamHost()
	h.realmShow = holdRealm
	sim, s, socket := withRex(t, h, rex.View{Kind: rex.Realm, ID: "rrrr0001"})
	wait(t, sim, "reaches    6")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  alpha.read  p/v1")
	return sim, s, socket
}

func spanViewSetup(t *testing.T) (tcell.SimulationScreen, *rextest.Stub, string) {
	s := rextest.New(t, "")
	socket := serveHost(t, traceHost(threeTools()))
	sim, _ := spanScreen(t, socket, 140, 30, sid(13), WithRex(stubRex(t, s, socket)))
	wait(t, sim, "span tool-two")
	return sim, s, socket
}

func placeCases() []placeCase {
	task := func(id string) rex.View { return rex.View{Kind: rex.Task, ID: id} }
	var cs []placeCase
	for _, c := range []struct {
		how  string
		want rex.View
	}{
		{"Enter", task("tttt0001")},
		{"o", task("tttt0001")},
		{"t", rex.View{Kind: rex.Trace, ID: traceA}},
		{"p", rex.View{Kind: rex.Output, ID: "tttt0001"}},
		{"u", rex.View{Kind: rex.UsageTask, ID: "tttt0001"}},
		{"double click", task("tttt0001")},
	} {
		cs = append(cs, placeCase{"tree", c.how, "tttt0001   lead", treeSetup, c.want})
	}
	span := rex.View{Kind: rex.Span, ID: traceA, Span: sid(12)}
	trace := rex.View{Kind: rex.Trace, ID: traceA, Span: sid(12)}
	for _, c := range []struct {
		how  string
		want rex.View
	}{
		{"Enter", span},
		{"o", trace},
		{"t", trace},
		{"p", rex.View{Kind: rex.Output, ID: "tttt0001"}},
		{"double click", span},
	} {
		// The setup selects the line: a click on a row that moves while the
		// trace loads would select another.
		line := ""
		if c.how == "double click" {
			line = "claude_code.tool"
		}
		cs = append(cs, placeCase{"task view", c.how, line, taskViewSetup, c.want})
	}
	cs = append(cs,
		placeCase{"trace view", "Enter", "driver-earlyanswer", traceViewSetup, spanTarget(2)},
		placeCase{"trace view", "double click", "driver-earlyanswer", traceViewSetup, spanTarget(2)},
	)
	life := rex.View{Kind: rex.Span, ID: traceA, Span: sid(1)}
	for _, c := range []struct {
		how  string
		want rex.View
	}{
		{"Enter", life},
		{"o", task("tttt0001")},
		{"p", rex.View{Kind: rex.Output, ID: "tttt0001"}},
		{"double click", life},
	} {
		cs = append(cs, placeCase{"trace view of a task", c.how, "team lead open |", lifeViewSetup, c.want})
	}
	realmTrace := rex.View{Kind: rex.Trace, ID: traceID, Span: sid(2)}
	for _, c := range []struct {
		how  string
		want rex.View
	}{
		{"Enter", task("d")},
		{"o", realmTrace},
		{"t", realmTrace},
		{"p", rex.View{Kind: rex.Output, ID: "d"}},
		{"double click", task("d")},
	} {
		cs = append(cs, placeCase{"realm view", c.how, "driver-earlyanswer", realmViewSetup, c.want})
	}
	service := rex.View{Kind: rex.Service, ID: "alpha.read", Realm: "rrrr0001"}
	cs = append(cs,
		placeCase{"holds of a realm", "Enter", "alpha.read", holdSetup, service},
		placeCase{"holds of a realm", "double click", "alpha.read", holdSetup, service},
		placeCase{"span view", "o", "", spanViewSetup, rex.View{Kind: rex.Trace, ID: traceID, Span: sid(13)}},
		placeCase{"span view", "t", "", spanViewSetup, rex.View{Kind: rex.Trace, ID: traceID, Span: sid(13)}},
	)
	return cs
}

// Each key and the double click that opens a view in a pane opens it below
// with no modifier, to the right with Alt, and in a new tab with Ctrl, which
// wins over Alt; Shift and Meta change nothing. Ctrl with a letter holds as
// the key of tcell and as the rune with Ctrl.
func TestAModifierChoosesThePlaceOfEachOpen(t *testing.T) {
	mods := []struct {
		name  string
		mod   tcell.ModMask
		ctrlK bool
	}{
		{"none", tcell.ModNone, false},
		{"Alt", tcell.ModAlt, false},
		{"Ctrl", tcell.ModCtrl, false},
		{"Ctrl key", tcell.ModCtrl, true},
		{"Ctrl+Alt", tcell.ModCtrl | tcell.ModAlt, false},
		{"Shift", tcell.ModShift, false},
		{"Meta", tcell.ModMeta, false},
	}
	for _, c := range placeCases() {
		for _, m := range mods {
			t.Run(c.view+"/"+c.how+"/"+m.name, func(t *testing.T) {
				if m.ctrlK && (c.how == "Enter" || c.how == "double click") {
					t.Skip("Ctrl with a letter")
				}
				sim, s, socket := c.setup(t)
				if c.line != "" && c.how != "double click" {
					clickOn(t, sim, c.line)
				}
				if c.how == "double click" {
					clickOn(t, sim, c.line)
					selected(t, sim, c.line)
					doubleClickWith(t, sim, c.line, m.mod)
				} else {
					pressWith(sim, c.how, m.mod, m.ctrlK)
				}
				callsAre(t, s, openWhere(socket, wantPlace(m.mod), c.want))
			})
		}
	}
}

// A modifier opens a new pane also when the view has one. A second open with
// no modifier gives the focus to the newest pane of the view.
func TestAModifierAlwaysOpensANewPane(t *testing.T) {
	s := rextest.New(t, "")
	socket := serveHost(t, teamHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, 'o')
	callsAre(t, s, open(socket, "below", ownBlock, "tttt0001"))
	sim.InjectKey(tcell.KeyRune, 'o', tcell.ModAlt)
	sim.InjectKey(tcell.KeyRune, 'o', tcell.ModCtrl)
	rune_(sim, 'o')
	callsAre(t, s,
		open(socket, "below", ownBlock, "tttt0001"),
		openWhere(socket, "right", rex.View{Kind: rex.Task, ID: "tttt0001"}),
		openWhere(socket, "tab", rex.View{Kind: rex.Task, ID: "tttt0001"}),
		focusOf(pane(3)))
}

// A pane that Alt opened is a pane of the run: the next view opens below it.
// A pane in a tab is not: the next view opens below the newest pane of the
// run, and a second open of the view in the tab gives that pane the focus.
func TestAPaneOfAnAltOpenIsOfTheRunAndATabIsNot(t *testing.T) {
	s := rextest.New(t, "")
	socket := serveHost(t, teamHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	splitSub(t, sim)
	clickOn(t, sim, "tttt0001   lead")
	sim.InjectKey(tcell.KeyRune, 'o', tcell.ModAlt)
	callsAre(t, s, openWhere(socket, "right", rex.View{Kind: rex.Task, ID: "tttt0001"}))
	clickOn(t, sim, "tttt0003     worker")
	sim.InjectKey(tcell.KeyRune, 'o', tcell.ModCtrl)
	callsAre(t, s,
		openWhere(socket, "right", rex.View{Kind: rex.Task, ID: "tttt0001"}),
		openWhere(socket, "tab", rex.View{Kind: rex.Task, ID: "tttt0003"}))
	rune_(sim, 'e')
	wait(t, sim, "tttt0002")
	clickOn(t, sim, "tttt0002")
	rune_(sim, 'o')
	rune_(sim, 'o')
	callsAre(t, s,
		openWhere(socket, "right", rex.View{Kind: rex.Task, ID: "tttt0001"}),
		openWhere(socket, "tab", rex.View{Kind: rex.Task, ID: "tttt0003"}),
		open(socket, "below", pane(1), "tttt0002"),
		focusOf(pane(3)))
	clickOn(t, sim, "tttt0003     worker")
	rune_(sim, 'o')
	callsAre(t, s,
		openWhere(socket, "right", rex.View{Kind: rex.Task, ID: "tttt0001"}),
		openWhere(socket, "tab", rex.View{Kind: rex.Task, ID: "tttt0003"}),
		open(socket, "below", pane(1), "tttt0002"),
		focusOf(pane(3)),
		focusOf(pane(2)))
}

// A span that a modifier opens has a pane of its own: the kept pane of the
// spans stays, and no later span closes the pane of the modifier.
func TestASpanOfAModifierNeverTakesTheKeptPane(t *testing.T) {
	sim, s, socket := traceWithRex(t, "")
	key(sim, tcell.KeyEnter, 0)
	key(sim, tcell.KeyDown, 0)
	selected(t, sim, "worker")
	sim.InjectKey(tcell.KeyEnter, 0, tcell.ModAlt)
	sim.InjectKey(tcell.KeyEnter, 0, tcell.ModCtrl)
	key(sim, tcell.KeyEnter, 0)
	callsAre(t, s,
		openView(socket, "below", ownBlock, spanTarget(2)),
		openWhere(socket, "right", spanTarget(110)),
		openWhere(socket, "tab", spanTarget(110)),
		openView(socket, "below", pane(1), spanTarget(110)),
		closeOf(pane(1)))
}

// With no Rex a modifier changes nothing: the view takes the place of the
// tree.
func TestWithNoRexAModifierOpensInPlaceOfTheTree(t *testing.T) {
	for _, mod := range []tcell.ModMask{tcell.ModAlt, tcell.ModCtrl} {
		h := teamHost()
		h.show = func(id string) (int, string) {
			return 200, `{"id":"` + id + `","label":"lead","realm":"team","image":"docker.io/library/ubuntu:24.04","word":"base","state":"running"}`
		}
		sim, _ := screen(t, serveHost(t, h))
		clickOn(t, sim, "tttt0001   lead")
		sim.InjectKey(tcell.KeyRune, 'o', mod)
		wait(t, sim, "base=docker.io/library/ubuntu:24.04")
		screenLacks(t, sim, "realms and tasks")
	}
}

// A failure of rex shows in the line of status, also with a modifier.
func TestAFailureOfRexWithAModifierIsSaid(t *testing.T) {
	s := rextest.New(t, `echo 'Error: no server' >&2; exit 1`)
	socket := serveHost(t, teamHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	clickOn(t, sim, "tttt0001   lead")
	sim.InjectKey(tcell.KeyRune, 'o', tcell.ModAlt)
	wait(t, sim, "rex split failed: Error: no server")
	sim.InjectKey(tcell.KeyRune, 'o', tcell.ModCtrl)
	wait(t, sim, "rex run failed: Error: no server")
}

// In the field of the filter each key keeps its meaning: Ctrl with U deletes
// the text, and no key opens a view.
func TestInTheFilterCtrlKeysKeepTheirMeaning(t *testing.T) {
	s := rextest.New(t, "")
	socket := serveHost(t, teamHost())
	sim, _ := screen(t, socket, WithRex(stubRex(t, s, socket)))
	clickOn(t, sim, "tttt0001   lead")
	rune_(sim, '/')
	wait(t, sim, "filter: ")
	for _, r := range "lead" {
		rune_(sim, r)
	}
	wait(t, sim, "filter: lead")
	for _, k := range []tcell.Key{tcell.KeyCtrlO, tcell.KeyCtrlT, tcell.KeyCtrlP} {
		key(sim, k, 0)
	}
	key(sim, tcell.KeyCtrlU, 0)
	waitFor(t, "the text goes", func() bool {
		for _, l := range text(sim) {
			if strings.Contains(l, "filter: lead") {
				return false
			}
		}
		return true
	})
	rune_(sim, 'o')
	wait(t, sim, "filter: o")
	time.Sleep(200 * time.Millisecond)
	if n := len(s.Calls()); n != 0 {
		t.Errorf("the filter opened %d views: %q", n, s.Calls())
	}
}

// A double click on the mark plays one call with any modifier, and opens
// nothing.
func TestADoubleClickOnTheMarkWithAModifierOpensNothing(t *testing.T) {
	v, _ := markView(t, 100, 40, 60, "exited")
	l := v.logo
	x, y := l.x+3, l.y+2
	for _, mod := range []tcell.ModMask{tcell.ModAlt, tcell.ModCtrl} {
		l.phase, l.at = rests, 0
		ev := tcell.NewEventMouse(x, y, tcell.Button1, mod)
		v.tree.MouseHandler()(tview.MouseLeftDoubleClick, ev, func(tview.Primitive) {})
		if l.phase != comesIn || l.at != 0 {
			t.Errorf("a double click with %v gives the phase %d, want %d", mod, l.phase, comesIn)
		}
	}
}
