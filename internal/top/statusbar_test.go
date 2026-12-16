package top

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/uniseg"
)

// keyLists are the lists of keys that the views use.
func keyLists() map[string][]barKey {
	lists := map[string][]barKey{
		"top":        topKeys(false),
		"top filter": topKeys(true),
		"span":       spanKeys(false),
		"span back":  spanKeys(true),
		"output":     outputKeys(false, "log"),
		"log back":   outputKeys(true, "output"),
	}
	for name, kind := range map[string]viewKind{"trace": traceKind, "task": taskKind, "realm": realmKind} {
		lists[name], lists[name+" back"] = spansKeys(kind, false), spansKeys(kind, true)
	}
	return lists
}

// At each width a line is no wider than the pane, holds whole keys alone,
// drops them from the right, and keeps the fact at the right, cut to half of
// the line.
func TestTheBarAtEachWidthHoldsWholeKeysAndDropsThemFromTheRight(t *testing.T) {
	for name, keys := range keyLists() {
		for _, fact := range []string{"", "39 ended", "filter " + strings.Repeat("long ", 30)} {
			for width := 0; width <= 120; width++ {
				runs := layoutBar(keys, fact, "", width)
				var shown []string
				factW, end := 0, 0
				for _, r := range runs {
					w := uniseg.StringWidth(r.text)
					if r.x < 0 || r.x+w > width {
						t.Fatalf("%s, fact %q, width %d: %q at %d is outside the pane", name, fact, width, r.text, r.x)
					}
					switch {
					case r.key:
						shown = append(shown, r.text)
					case strings.HasPrefix(r.text, " "):
						shown[len(shown)-1] += r.text
						end = r.x + w
					default:
						factW = w
					}
				}
				if factW > width/2 {
					t.Errorf("%s, width %d: the fact has %d cells, over half of the line", name, width, factW)
				}
				if fact != "" && width >= 2 && factW > 0 {
					last := runs[0]
					if last.x+factW != width {
						t.Errorf("%s, width %d: the fact ends at %d", name, width, last.x+factW)
					}
				}
				if end > 0 && factW > 0 && end+keyGap > width-factW {
					t.Errorf("%s, width %d: the keys end at %d and meet the fact", name, width, end)
				}
				if len(shown) > len(keys) {
					t.Fatalf("%s, width %d: more keys than the list", name, width)
				}
				for i, s := range shown {
					if want := keys[i].key + " " + keys[i].word; s != want {
						t.Errorf("%s, width %d: key %d is %q, want %q", name, width, i, s, want)
					}
				}
				// A key that shows leaves no room that the next key
				// would have used.
				if len(shown) < len(keys) {
					next := uniseg.StringWidth(keys[len(shown)].key + " " + keys[len(shown)].word)
					room := width
					if factW > 0 {
						room = width - factW - keyGap
					}
					if used := end; len(shown) > 0 && used+keyGap+next <= room || len(shown) == 0 && next <= room {
						t.Errorf("%s, width %d: key %d fits and is dropped", name, width, len(shown))
					}
				}
			}
		}
	}
}

// A text that takes the line is the whole line, with no key and no fact.
func TestATextThatTakesTheLineTakesAllOfIt(t *testing.T) {
	runs := layoutBar(topKeys(false), "39 ended", "read failed: down", 110)
	if len(runs) != 1 || runs[0].text != "read failed: down" || runs[0].key || runs[0].x != 0 {
		t.Errorf("runs are %+v", runs)
	}
	if got := layoutBar(topKeys(false), "x", strings.Repeat("w", 200), 20)[0].text; got != strings.Repeat("w", 19)+"…" {
		t.Errorf("a long text is %q", got)
	}
}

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

// The key of the bar is reversed on the screen, and its word is not.
func TestTheBarReversesTheKeyAndNotTheWord(t *testing.T) {
	sim := initialized(40, 2)
	b := newStatusBar()
	b.SetRect(0, 1, 40, 1)
	b.set([]barKey{keyQuit, keyFold}, "x", "")
	b.Draw(sim)
	sim.Show()
	cells, w, _ := sim.GetContents()
	var rev, plain strings.Builder
	for _, c := range cells[w : 2*w] {
		fg, bg, attr := c.Style.Decompose()
		if fg != tcell.ColorDefault || bg != tcell.ColorDefault {
			t.Fatalf("a cell has the colors %v on %v", fg, bg)
		}
		if attr&tcell.AttrReverse != 0 {
			rev.WriteString(cellText(c))
		} else {
			plain.WriteString(cellText(c))
		}
	}
	if rev.String() != "q←→" {
		t.Errorf("the reversed cells are %q", rev.String())
	}
	if !strings.HasPrefix(plain.String(), " Quit   Fold") {
		t.Errorf("the plain cells are %q", plain.String())
	}
}

// Of two states that last, the first of the list shows.
func TestOfTwoStatesTheFirstShows(t *testing.T) {
	v := newTestView(t)
	v.filterOn = "worker"
	v.fillStatus()
	if got := v.status.fact; got != "filter worker" {
		t.Errorf("a filter: %q", got)
	}
	v.gone = true
	v.fillStatus()
	if got := v.status.fact; got != "removed" {
		t.Errorf("a removed realm and a filter: %q", got)
	}
	v.note = "this line has no spans"
	v.err = "down"
	v.fillStatus()
	if got := v.status.takes; got != "this line has no spans" {
		t.Errorf("an answer and a failed read: %q", got)
	}
	v.say("")
	if got := v.status.takes; got != "read failed: down" {
		t.Errorf("a failed read after the answer: %q", got)
	}
	v.err = ""
	v.fillStatus()
	if got := v.status.takes; got != "" {
		t.Errorf("a read that works: %q", got)
	}
}

// Esc shows in the tree while a filter holds, after q Quit.
func TestEscClearShowsWhileAFilterHolds(t *testing.T) {
	v := newTestView(t)
	v.fillStatus()
	if got := v.status.keys[1]; got == keyClear {
		t.Errorf("Esc shows with no filter")
	}
	v.filterOn = "x"
	v.fillStatus()
	if got := v.status.keys[1]; got != keyClear {
		t.Errorf("the second key is %v", got)
	}
}
