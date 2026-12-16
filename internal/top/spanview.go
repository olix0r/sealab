package top

import (
	"context"
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"sealab/internal/rex"
)

// spanView is the view of one span: its detail fills the pane. Left and Right
// show the span before and after it that has the same parent.
type spanView struct {
	*traceData
	nav *nav
	// seek is the id of the span that the view starts on.
	seek string
	// leave is what Esc does, or nil when Esc ends the program.
	leave func()

	body   *tview.TextView
	status *statusBar
	root   *tview.Flex

	// The fields below are read and written on the application's goroutine
	// alone. shown is the span that shows, once the view found it.
	shown   spanKey
	hasSpan bool
	// note is the answer to a key that did nothing, and missed says that the
	// trace lacks the span. nth is the place of the span among those that have
	// its parent, from 1, and of is how many they are.
	note, missed string
	noteFailed   bool
	nth, of      int
}

// newSpanView makes the view of the span that target names. It shows nothing
// until start.
func newSpanView(ctx context.Context, app *tview.Application, c *client, n *nav, target rex.View, leave func()) *spanView {
	sv := &spanView{traceData: newTraceData(ctx, app, c, strings.ToLower(target.ID)), nav: n, seek: strings.ToLower(target.Span), leave: leave}
	sv.update, sv.redraw, sv.showStatus, sv.more = sv.take1, func() { sv.show(false) }, sv.fillStatus, sv.canChange
	sv.body = tview.NewTextView().SetDynamicColors(false).SetRegions(false).SetWrap(true)
	sv.body.SetBorder(true).SetTitle(strongTitle(" span " + sv.seek + " "))
	sv.status = newStatusBar()
	sv.root = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(sv.body, 0, 1, true).AddItem(sv.status, 1, 0, false)
	sv.fillStatus()
	return sv
}

func (sv *spanView) frame() *frame {
	return &frame{root: sv.root, focus: func() tview.Primitive { return sv.body }, key: sv.key, hush: func() { sv.say("") }, start: sv.traceData.start, stop: sv.cancel}
}

// span returns the span that shows: the one that the view found, and before
// that the first span of the id in the order of Trace, as "view trace --span"
// takes it. It is nil when the trace holds none.
func (sv *spanView) span() *tspan {
	if sv.tr == nil {
		return nil
	}
	if sv.hasSpan {
		return sv.tr.byKey[sv.shown]
	}
	for _, s := range sv.tr.spans {
		if s.key.id == sv.seek {
			return s
		}
	}
	return nil
}

// canChange says that the span or its parent is open: the span can end, and
// a span after it can come.
func (sv *spanView) canChange() bool {
	s := sv.span()
	return s != nil && (s.open || s.parent != nil && s.parent.open)
}

// take1 shows a read.
func (sv *spanView) take1(r traceRead) {
	if _, ok := sv.take(r); !ok {
		sv.fillStatus()
		return
	}
	sv.show(false)
	sv.finishFollows()
}

// siblings returns the spans that have the parent of s, in the order of the
// tree: the spans at the left edge for a span with no parent.
func (sv *spanView) siblings(s *tspan) []*tspan {
	if s.parent != nil {
		return s.parent.kids
	}
	return sv.tr.roots
}

// show writes the detail of the span and its title. A move starts at the top
// of the detail, and a read keeps the scroll.
func (sv *spanView) show(moved bool) {
	s := sv.span()
	if s == nil {
		if sv.tr != nil && !sv.hasSpan {
			sv.missed = "no span " + sv.seek
		}
		sv.fillStatus()
		return
	}
	sv.shown, sv.hasSpan, sv.missed = s.key, true, ""
	sv.want(s.key.path)
	sibs := sv.siblings(s)
	n := 0
	for i, o := range sibs {
		if o == s {
			n = i + 1
		}
	}
	sv.nth, sv.of = n, len(sibs)
	title := cell(s.name, maxTitle)
	if s.isLife() {
		title += " " + cell(sv.taskName(s), maxWhere)
	}
	sv.body.SetTitle(strongTitle(fmt.Sprintf(" span %s: %d of %d ", title, n, len(sibs))))
	row, col := sv.body.GetScrollOffset()
	sv.body.SetText(sv.detailOf(s))
	if moved {
		sv.body.ScrollToBeginning()
	} else {
		sv.body.ScrollTo(row, col)
	}
	sv.fillStatus()
}

// step shows the span before the shown one among those of its parent, for dir
// -1, or after it, for dir 1. At the first and at the last it does nothing.
func (sv *spanView) step(dir int) {
	s := sv.span()
	if s == nil {
		return
	}
	sibs := sv.siblings(s)
	for i, o := range sibs {
		if o == s && i+dir >= 0 && i+dir < len(sibs) {
			sv.shown = sibs[i+dir].key
			sv.show(true)
			sv.idle.Store(!sv.canChange())
			return
		}
	}
}

// fillStatus writes the line of status: the keys and one fact, or the text
// that takes the line.
func (sv *spanView) fillStatus() {
	fact, warn := "", true
	switch {
	case sv.noReader:
		fact = "no read service"
	case sv.followErr != "":
		fact = "Follow starts again"
	case sv.missed != "":
		fact = sv.missed
	case sv.of > 1:
		fact, warn = fmt.Sprintf("%d of %d siblings", sv.nth, sv.of), false
	default:
		warn = false
	}
	sv.status.set(spanKeys(sv.leave != nil), fact, takesOf(sv.note, sv.err))
	sv.status.warn = warn
	sv.status.failed = sv.noteFailed && sv.note != ""
}

// say shows text in the line of status, or clears it when text is empty.
func (sv *spanView) say(text string) {
	sv.note = text
	sv.noteFailed = false
	sv.fillStatus()
}

// fail shows text in the line of status as a failure.
func (sv *spanView) fail(text string) {
	sv.note, sv.noteFailed = text, true
	sv.fillStatus()
}

// key acts on the keys that hold for the whole screen, and passes the others
// to the text.
func (sv *spanView) key(ev *tcell.EventKey) *tcell.EventKey {
	switch {
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'q':
		sv.app.Stop()
	case ev.Key() == tcell.KeyEscape:
		if sv.leave != nil {
			sv.leave()
		} else {
			sv.app.Stop()
		}
	case ev.Key() == tcell.KeyRune && (ev.Rune() == 'o' || ev.Rune() == 't'):
		sv.openTrace()
	case ev.Key() == tcell.KeyLeft:
		sv.step(-1)
	case ev.Key() == tcell.KeyRight:
		sv.step(1)
	default:
		return ev
	}
	return nil
}

// openTrace opens the trace at the span that shows.
func (sv *spanView) openTrace() {
	s := sv.span()
	if s == nil {
		return
	}
	if !rex.IsSpanID(s.key.id) {
		sv.say("this span has no id of 16 hexadecimal digits: t opens no trace")
		return
	}
	sv.nav.open(rex.View{Kind: rex.Trace, ID: sv.id, Span: strings.ToLower(s.key.id)}, sv)
}
