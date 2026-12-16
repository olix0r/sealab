package top

import (
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"
)

// barKey is a key of the bar of keys and the word that says what it does.
type barKey struct{ key, word string }

// The keys of the views. One key has one word in each view that has it.
var (
	keyQuit   = barKey{"q", "Quit"}
	keyBack   = barKey{"Esc", "Back"}
	keyClear  = barKey{"Esc", "Clear"}
	keyFold   = barKey{"←→", "Fold"}
	keyStep   = barKey{"←→", "Step"}
	keyScroll = barKey{"↑↓", "Scroll"}
	keyTrace  = barKey{"t", "Trace"}
	keyOutput = barKey{"p", "Output"}
	keyUsage  = barKey{"u", "Usage"}
	keyWindow = barKey{"←→", "Window"}
)

// keyGap is the space between two keys, and between the keys and the fact.
const keyGap = 2

// barRun is text of the bar at column x, reversed when it is a key.
type barRun struct {
	x    int
	text string
	key  bool
}

// layoutBar returns what a bar of width cells shows. The text that takes the
// line, when it is not empty, is the whole line. Otherwise the keys stand at
// the left and the fact at the right, cut to half of the width: a key that
// does not fit is dropped with each key after it. Every text that a view
// did not write passes the bounds of cell.
func layoutBar(keys []barKey, fact, takes string, width int) []barRun {
	if width <= 0 {
		return nil
	}
	if takes != "" {
		return []barRun{{0, bound(takes, width), false}}
	}
	var runs []barRun
	room := width
	if fact = bound(fact, width/2); width/2 > 0 && fact != "" {
		w := uniseg.StringWidth(fact)
		runs = append(runs, barRun{width - w, fact, false})
		room = width - w - keyGap
	}
	x := 0
	for i, k := range keys {
		if i > 0 {
			x += keyGap
		}
		w := uniseg.StringWidth(k.key) + 1 + uniseg.StringWidth(k.word)
		if x+w > room {
			break
		}
		runs = append(runs,
			barRun{x, k.key, true},
			barRun{x + uniseg.StringWidth(k.key), " " + k.word, false})
		x += w
	}
	return runs
}

// takesOf returns the text that takes the line: the answer to a key that did
// nothing first, and else the failure of a read.
func takesOf(note, failed string) string {
	switch {
	case note != "":
		return note
	case failed != "":
		return "read failed: " + failed
	}
	return ""
}

// statusBar is the last line of a view. It draws the keys reversed and their
// words in the terminal's own colors, as htop does.
type statusBar struct {
	*tview.Box
	keys  []barKey
	fact  string
	takes string
}

func newStatusBar() *statusBar { return &statusBar{Box: tview.NewBox()} }

// set replaces what the bar shows.
func (b *statusBar) set(keys []barKey, fact, takes string) {
	b.keys, b.fact, b.takes = keys, fact, takes
}

func (b *statusBar) Draw(screen tcell.Screen) {
	b.DrawForSubclass(screen, b)
	x, y, width, _ := b.GetInnerRect()
	plain, key := tcell.StyleDefault, tcell.StyleDefault.Reverse(true)
	for _, r := range layoutBar(b.keys, b.fact, b.takes, width) {
		style := plain
		if r.key {
			style = key
		}
		col := x + r.x
		for rest, state := r.text, -1; rest != ""; {
			var c string
			var w int
			c, rest, w, state = uniseg.FirstGraphemeClusterInString(rest, state)
			runes := []rune(c)
			screen.SetContent(col, y, runes[0], runes[1:], style)
			col += max(w, 1)
		}
	}
}

// capital returns word with its first letter in capitals.
func capital(word string) string {
	if word == "" {
		return word
	}
	return strings.ToUpper(word[:1]) + word[1:]
}

// escKey returns the key of Esc for a view that has a view to go back to,
// and none for one that has not: there Esc does what no one can guess.
func escKey(back bool) []barKey {
	if back {
		return []barKey{keyBack}
	}
	return nil
}

// keysOf joins the groups of keys in order.
func keysOf(groups ...[]barKey) []barKey {
	var keys []barKey
	for _, g := range groups {
		keys = append(keys, g...)
	}
	return keys
}

// topKeys are the keys of the tree. Esc shows while a filter holds.
func topKeys(filtered bool) []barKey {
	var esc []barKey
	if filtered {
		esc = []barKey{keyClear}
	}
	return keysOf([]barKey{keyQuit}, esc, []barKey{keyFold, {"⏎", "Open"}, keyTrace, keyOutput, keyUsage, {"/", "Filter"}, {"e", "Ended"}})
}

// spansKeys are the keys of a view of a trace, of a task and of a realm.
func spansKeys(kind viewKind, back bool) []barKey {
	enter, open := barKey{"⏎", "Span"}, keyTrace
	switch kind {
	case traceKind:
		open = barKey{"o", "Task"}
	case realmKind:
		enter = barKey{"⏎", "Task"}
	}
	return keysOf([]barKey{keyQuit}, escKey(back), []barKey{keyFold, enter, open, keyOutput})
}

// spanKeys are the keys of the view of a span.
func spanKeys(back bool) []barKey {
	return keysOf([]barKey{keyQuit}, escKey(back), []barKey{keyStep, keyTrace})
}

// outputKeys are the keys of the view of an output. other is the stream that
// l shows.
func outputKeys(back bool, other string) []barKey {
	return keysOf([]barKey{keyQuit}, escKey(back), []barKey{keyScroll, {"l", capital(other)}})
}

// usageKeys are the keys of the view of the usage.
func usageKeys(back bool) []barKey {
	return keysOf([]barKey{keyQuit}, escKey(back), []barKey{keyWindow})
}
