package top

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// wheel turns the wheel n steps over the line y.
func wheel(sim tcell.SimulationScreen, b tcell.ButtonMask, y, n int) {
	for range n {
		sim.InjectMouse(4, y, b, tcell.ModNone)
	}
}

// first returns the first line of a span on the screen.
func first(sim tcell.SimulationScreen) string {
	for _, l := range text(sim) {
		if i := strings.Index(l, "span-"); i >= 0 {
			return l[i : i+len("span-00")]
		}
	}
	return ""
}

// The wheel moves the selection with the lines, so a read that writes the
// lines again keeps the place: a table brings its selection back in sight.
func TestTheWheelMovesTheSelectionWithTheLines(t *testing.T) {
	open := sp("/r/d", "system", sid(1), "", otlp.TaskSpanName, 0, 0)
	open.Open = true
	spans := []readapi.Span{open}
	for i := range 40 {
		spans = append(spans, sp("/r/d", "task", sid(i+2), sid(1), fmt.Sprintf("span-%02d", i), i+1, 1))
	}
	h := traceHost(spans)
	sim, _ := traceScreen(t, serveHost(t, h), 100, 13, "")
	wait(t, sim, "team driver-earlyanswer", "+40")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "span-00")
	clickOn(t, sim, "span-03")
	selected(t, sim, "span-03")

	wheel(sim, tcell.WheelDown, 4, 12)
	selected(t, sim, "span-15")
	top := first(sim)
	if top != "span-11" {
		t.Errorf("after 12 steps down the first span is %q, want span-11", top)
	}
	reads := func() int { h.mu.Lock(); defer h.mu.Unlock(); return len(h.traced) }
	n := reads()
	waitFor(t, "two more reads", func() bool { return reads() >= n+3 })
	selected(t, sim, "span-15")
	if got := first(sim); got != top {
		t.Errorf("a read moved the first span from %s to %s", top, got)
	}

	wheel(sim, tcell.WheelUp, 4, 2)
	selected(t, sim, "span-13")
	wheel(sim, tcell.WheelDown, 4, 60)
	selected(t, sim, "span-39")
	wheel(sim, tcell.WheelUp, 4, 60)
	selected(t, sim, "driver-earlyanswer")
}

// In the tree of the realms the wheel goes up to the line / and never to the head.
func TestTheWheelMovesTheSelectionInTheTreeOfTheRealms(t *testing.T) {
	sim, _ := screen(t, serveHost(t, teamHost()))
	wait(t, sim, "tttt0001   lead")
	clickOn(t, sim, "tttt0001   lead")
	selected(t, sim, "tttt0001   lead")
	wheel(sim, tcell.WheelUp, 4, 30)
	selected(t, sim, rootRow)
	wheel(sim, tcell.WheelDown, 4, 1)
	selected(t, sim, "idle")
	wheel(sim, tcell.WheelUp, 4, 1)
	selected(t, sim, rootRow)
}

// With a fixed line selected, such as the line /, a step down selects the first
// line that shows below the fixed ones, and the lines stay where they are.
func TestTheWheelFromAFixedLineKeepsTheLines(t *testing.T) {
	sim := initialized(20, 12)
	table := &fitTable{Table: tview.NewTable().SetFixed(2, 0).SetSelectable(true, false), fixed: 2}
	for i := range 40 {
		table.SetCell(i, 0, tview.NewTableCell(fmt.Sprint("line ", i)).SetSelectable(i > 0))
	}
	table.SetRect(0, 0, 20, 12)
	table.Select(2, 0)
	table.Draw(sim)
	for range 7 {
		table.wheel(1)
		table.Draw(sim)
	}
	check := func(what string, wantOff, wantRow int) {
		t.Helper()
		table.Draw(sim)
		off, _ := table.GetOffset()
		if row, _ := table.GetSelection(); off != wantOff || row != wantRow {
			t.Errorf("%s: the offset is %d and the selection %d, want %d and %d", what, off, row, wantOff, wantRow)
		}
	}
	check("seven steps down", 7, 9)
	table.Select(1, 0)
	check("the fixed line selected", 7, 1)
	table.wheel(-1)
	check("a step up from the fixed line", 6, 1)
	table.wheel(1)
	check("a step down from the fixed line", 6, 8)
	table.wheel(1)
	check("the next step down", 7, 9)
}
