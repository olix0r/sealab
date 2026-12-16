package top

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"sealab/internal/telemetry/readapi"
)

// colorFault says what is wrong with the colors of the screen: a cell that
// has a color of its own, or a line that is reversed and does not hold
// selected, or that holds it and is not reversed. It is empty for no fault.
func colorFault(sim tcell.SimulationScreen, selected string) string {
	cells, w, h := sim.GetContents()
	// As in text, the read holds the screen's lock.
	lock := sim.(sync.Locker)
	lock.Lock()
	defer lock.Unlock()
	found := false
	for y := range h {
		var line strings.Builder
		reversed := false
		for _, c := range cells[y*w : (y+1)*w] {
			line.WriteString(cellText(c))
			fg, bg, attr := c.Style.Decompose()
			if fg != tcell.ColorDefault || bg != tcell.ColorDefault {
				return fmt.Sprintf("row %d has the colors %v on %v", y, fg, bg)
			}
			reversed = reversed || attr&tcell.AttrReverse != 0
		}
		if y == h-1 {
			// The keys of the bar are reversed.
			continue
		}
		holds := strings.Contains(line.String(), selected)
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

// The tree, the filter and a view have the terminal's own colors, so that
// they can be read on a light theme too, and the selected line shows.
func TestTheViewsHaveTheTerminalsOwnColors(t *testing.T) {
	h := tracesHost(map[string][]readapi.Span{traceA: agentTrace(leadPath, 0, 1, true)})
	h.tasks = strings.Replace(fourTasks, `"id":"tttt0001"`, `"id":"tttt0001","trace_id":"`+traceA+`"`, 1)
	sim, _ := screen(t, serveHost(t, h))
	clickOn(t, sim, "tttt0001 lead")
	wantOwnColors(t, sim, "tttt0001 lead")
	rune_(sim, '/')
	wait(t, sim, "filter:")
	wantOwnColors(t, sim, "tttt0001 lead")
	key(sim, tcell.KeyEscape, 0)
	rune_(sim, 'o')
	wait(t, sim, "⏎ Span  t Trace")
	wait(t, sim, "claude_code.tool")
	wantOwnColors(t, sim, "claude_code.tool")
}
