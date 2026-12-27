package top

import (
	"strings"
	"testing"
)

// What a filter, an error and a label bring passes the bounds of cell: no
// control character, no newline and no tag of tview reaches the line.
func TestTheBarBoundsTheTextOfOthers(t *testing.T) {
	hostile := "a\x1b[2Jb\nc[red]d[:::https://x[]"
	for _, runs := range [][]barRun{
		layoutBar(topKeys(true), "filter "+hostile, "", 110),
		layoutBar(topKeys(true), "", hostile, 110),
	} {
		var all string
		for _, r := range runs {
			all += r.text
		}
		if strings.ContainsAny(all, "\x1b\n") {
			t.Errorf("the line holds a control character: %q", all)
		}
		if !strings.Contains(all, "a?[2Jb?c[red]d") {
			t.Errorf("the line is %q", all)
		}
	}
	// A screen draws the text as it is: tview reads no tag in it.
	sim := initialized(60, 3)
	b := newStatusBar()
	b.SetRect(0, 2, 60, 1)
	b.set(nil, "", hostile)
	b.Draw(sim)
	sim.Show()
	if got := lastRow(sim); got != "a?[2Jb?c[red]d[:::https://x[]" {
		t.Errorf("the screen shows %q", got)
	}
}
