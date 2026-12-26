package top

import (
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"
)

// barKey is a key of the bar of keys and the word that says what it does.
type barKey struct{ key, word string }

// The keys of the views. One key has one word in each view that has it, but t
// in a small pane of a realm, which shows the traces and not one of them.
var (
	keyQuit    = barKey{"q", "Quit"}
	keyBack    = barKey{"Esc", "Back"}
	keyClear   = barKey{"Esc", "Clear"}
	keyFold    = barKey{"←→", "Fold"}
	keyStep    = barKey{"←→", "Step"}
	keyScroll  = barKey{"↑↓", "Scroll"}
	keyTrace   = barKey{"t", "Trace"}
	keyTraces  = barKey{"t", "Traces"}
	keyOutput  = barKey{"p", "Output"}
	keyUsage   = barKey{"u", "Usage"}
	keyWindow  = barKey{"←→", "Window"}
	keySibling = barKey{"nN", "Sibling"}
	keyDaemon  = barKey{"d", "Daemon"}
	keyDetail  = barKey{"Tab", "Detail"}
	keySpans   = barKey{"Tab", "Spans"}
)

// keyGap is the space between two keys, and between the keys and the fact.
const keyGap = 2

// barRun is text of the bar at column x, reversed when it is a key. fact says
// that it is the fact at the right.
type barRun struct {
	x    int
	text string
	key  bool
	fact bool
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
		return []barRun{{0, bound(takes, width), false, false}}
	}
	var runs []barRun
	room := width
	if fact = bound(fact, width/2); width/2 > 0 && fact != "" {
		w := uniseg.StringWidth(fact)
		runs = append(runs, barRun{width - w, fact, false, true})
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
			barRun{x, k.key, true, false},
			barRun{x + uniseg.StringWidth(k.key), " " + k.word, false, false})
		x += w
	}
	return runs
}

// readFailed starts the text that a failed read takes the line with.
const readFailed = "read failed: "

// takesOf returns the text that takes the line: the answer to a key that did
// nothing first, and else the failure of a read.
func takesOf(note, failed string) string {
	switch {
	case note != "":
		return note
	case failed != "":
		return readFailed + failed
	}
	return ""
}

// statusBar is the last line of a view. It draws the keys reversed and their
// words in the terminal's own colors, as htop does. A failed read and a failed
// call are the role failed, and the fact is the role warning when warn is set.
type statusBar struct {
	*tview.Box
	keys  []barKey
	fact  string
	takes string
	warn  bool
	// failed says that takes is the failure of a call, and not a read.
	failed bool
}

func newStatusBar() *statusBar { return &statusBar{Box: tview.NewBox()} }

// set replaces what the bar shows, and the fact is no warning: the caller sets
// warn for a fact that a person should know.
func (b *statusBar) set(keys []barKey, fact, takes string) {
	b.keys, b.fact, b.takes, b.warn, b.failed = keys, fact, takes, false, false
}

func (b *statusBar) Draw(screen tcell.Screen) {
	b.DrawForSubclass(screen, b)
	x, y, width, _ := b.GetInnerRect()
	for _, r := range layoutBar(b.keys, b.fact, b.takes, width) {
		style := textStyle
		switch {
		case r.key:
			style = styleOf(roleKey)
		case r.fact && b.warn:
			style = styleOf(roleWarning)
		case b.failed && !r.fact, strings.HasPrefix(r.text, readFailed):
			style = styleOf(roleFailed)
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
	return keysOf([]barKey{keyQuit}, esc, []barKey{keyFold, {"⏎", "Open"}, keyTrace, keyOutput, keyUsage, {"i", "Info"}, {"/", "Filter"}, {"e", "Ended"}})
}

// spansKeys are the keys of a view of a trace, of a task and of a realm.
func spansKeys(kind viewKind, back bool) []barKey {
	enter, open := barKey{"⏎", "Span"}, keyTrace
	switch kind {
	case traceKind:
		open = barKey{"o", "Task"}
	case realmKind:
		enter = barKey{"⏎", "Task"}
	case taskKind:
		// A view of a task has its detail beside its spans.
		return keysOf([]barKey{keyQuit}, escKey(back), []barKey{keyFold, enter, keyDetail, open, keyOutput})
	}
	return keysOf([]barKey{keyQuit}, escKey(back), []barKey{keyFold, keySibling, enter, open, keyOutput})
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

// holdKeys are the keys of the part of a view of a realm that shows what the
// realm holds. A small pane shows no trace beside it, so t shows them.
func holdKeys(back, small bool) []barKey {
	var traces []barKey
	if small {
		traces = []barKey{keyTraces}
	}
	return keysOf([]barKey{keyQuit}, escKey(back), traces, []barKey{keyFold, {"⏎", "Open"}})
}

// detailKeys are the keys of the part detail of a view of a task.
func detailKeys(back bool) []barKey {
	return keysOf([]barKey{keyQuit}, escKey(back), []barKey{keyFold, keySpans, keyTrace, keyOutput})
}

// serviceKeys are the keys of the view of a service.
func serviceKeys(back bool) []barKey {
	return keysOf([]barKey{keyQuit}, escKey(back), []barKey{{"⏎", "Open"}, {"o", "Task"}, keyDaemon})
}
