package top

import (
	"context"
	"fmt"
	"strconv"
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
	status *tview.TextView
	root   *tview.Flex

	// The fields below are read and written on the application's goroutine
	// alone. shown is the span that shows, once the view found it.
	shown   spanKey
	hasSpan bool
	note    string
}

// newSpanView makes the view of the span that target names. It shows nothing
// until start.
func newSpanView(ctx context.Context, app *tview.Application, c *client, n *nav, target rex.View, leave func()) *spanView {
	sv := &spanView{traceData: newTraceData(ctx, app, c, strings.ToLower(target.ID)), nav: n, seek: strings.ToLower(target.Span), leave: leave}
	sv.update, sv.redraw, sv.showStatus, sv.more = sv.take1, func() { sv.show(false) }, sv.fillStatus, sv.canChange
	sv.body = tview.NewTextView().SetDynamicColors(false).SetRegions(false).SetWrap(true)
	sv.body.SetBorder(true).SetTitle(" span " + sv.seek + " ")
	sv.status = tview.NewTextView().SetDynamicColors(false).SetRegions(false).SetWrap(false)
	sv.root = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(sv.body, 0, 1, true).AddItem(sv.status, 1, 0, false)
	sv.fillStatus()
	return sv
}

func (sv *spanView) frame() *frame {
	return &frame{root: sv.root, focus: func() tview.Primitive { return sv.body }, key: sv.key, start: sv.traceData.start, stop: sv.cancel}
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
			sv.note = "the trace holds no span " + sv.seek
		}
		sv.fillStatus()
		return
	}
	sv.shown, sv.hasSpan, sv.note = s.key, true, ""
	sv.want(s.key.path)
	sibs := sv.siblings(s)
	n := 0
	for i, o := range sibs {
		if o == s {
			n = i + 1
		}
	}
	title := cell(s.name, maxTitle)
	if s.isLife() {
		title += " " + cell(sv.taskName(s), maxWhere)
	}
	sv.body.SetTitle(fmt.Sprintf(" span %s: %d of %d ", title, n, len(sibs)))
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

// fillStatus writes the line of status: what went wrong first, and the
// socket last.
func (sv *spanView) fillStatus() {
	// What went wrong first of all, then the keys, and then the count and the
	// socket.
	var parts []string
	if sv.note != "" {
		parts = append(parts, sv.note)
	}
	if sv.err != "" {
		parts = append(parts, "the last read failed: "+sv.err)
	}
	if sv.followErr != "" {
		parts = append(parts, sv.followErr)
	}
	esc := "Esc ends"
	if sv.leave != nil {
		esc = "Esc back"
	}
	parts = append(parts, "q quits, Left and Right step, o opens trace, "+esc)
	if sv.read {
		parts = append(parts, strconv.Itoa(sv.count)+" spans in the trace")
	}
	parts = append(parts, sv.c.socket)
	sv.status.SetText(cell("sealab view span  "+strings.Join(parts, "  ·  "), 1024))
}

// say shows text in the line of status, or clears it when text is empty.
func (sv *spanView) say(text string) {
	sv.note = text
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
		sv.say("this span has no id of 16 hexadecimal digits: o opens no trace")
		return
	}
	sv.nav.open(rex.View{Kind: rex.Trace, ID: sv.id, Span: strings.ToLower(s.key.id)}, sv.say)
}
