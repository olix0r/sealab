package top

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// colorFault says what is wrong with the selection of the screen: a cell of
// the selected line that has a color of its own, or a line that is reversed
// and does not hold selected, or that holds it and is not reversed. It is
// empty for no fault.
func colorFault(sim tcell.SimulationScreen, selected string) string {
	cells, w, h := sim.GetContents()
	// As in text, the read holds the screen's lock.
	lock := sim.(sync.Locker)
	lock.Lock()
	defer lock.Unlock()
	found := false
	for y := range h {
		var line strings.Builder
		reversed, colored := false, ""
		for _, c := range cells[y*w : (y+1)*w] {
			line.WriteString(cellText(c))
			fg, bg, attr := c.Style.Decompose()
			if fg != tcell.ColorDefault || bg != tcell.ColorDefault {
				colored = fmt.Sprintf("row %d has the colors %v on %v", y, fg, bg)
			}
			reversed = reversed || attr&tcell.AttrReverse != 0
		}
		if y == h-1 {
			// The keys of the bar are reversed.
			continue
		}
		holds := strings.Contains(line.String(), selected)
		if holds && colored != "" {
			return colored
		}
		found = found || holds
		if reversed != holds {
			return fmt.Sprintf("row %d: reversed is %v: %q", y, reversed, line.String())
		}
	}
	if !found {
		return "no row holds " + selected
	}
	return ""
}

func wantOwnColors(t *testing.T, sim tcell.SimulationScreen, selected string) {
	t.Helper()
	fault := ""
	for range 200 {
		if fault = colorFault(sim, selected); fault == "" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error(fault)
}

// The selected line of the tree, of the filter and of a view is reversed and
// has no color of its own, so that it shows on any theme.
func TestTheSelectedLineHasNoColorOfItsOwn(t *testing.T) {
	h := tracesHost(map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)})
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	sim, _ := screen(t, serveHost(t, h))
	clickOn(t, sim, "tttt0001   lead")
	wantOwnColors(t, sim, "tttt0001   lead")
	rune_(sim, '/')
	wait(t, sim, "filter:")
	wantOwnColors(t, sim, "tttt0001   lead")
	key(sim, tcell.KeyEscape, 0)
	rune_(sim, 'o')
	wait(t, sim, "⏎ Span  Tab Detail")
	wait(t, sim, "claude_code.tool")
	wantOwnColors(t, sim, "claude_code.tool")
}
