package top

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"sealab/internal/rex"
)

// frame is a view that has the screen: the tree, or a view that a line of
// another view opened in place of it.
type frame struct {
	root tview.Primitive
	// focus returns the primitive that has the focus when the view starts.
	focus func() tview.Primitive
	// key acts on the keys that hold for the whole screen, and passes the
	// others on.
	key func(*tcell.EventKey) *tcell.EventKey
	// hush, when it is not nil, clears the answer to a key that did nothing:
	// it runs at each key and click, before the view acts on it.
	hush func()
	// layout, when it is not nil, sizes the view for a screen of height rows
	// before each draw.
	layout func(height int)
	// start and stop, when they are not nil, start and end what the view
	// reads.
	start, stop func()
	// saved is the focus of the view while another view has the screen.
	saved tview.Primitive
}

// sayer is a view that shows a text in its line of status: say an answer, and
// fail a failure.
type sayer interface {
	say(text string)
	fail(text string)
}

// job is a view that waits to open in a pane of Rex, and say, which shows
// what went wrong in the line of status of the view that asked.
type job struct {
	target rex.View
	say    sayer
}

// nav opens the views that each view of one screen asks for. With Rex, each
// opens in a pane; with none, each takes the screen in place of the view
// that asked, and Esc gives that view back as it was, however deep the views
// go.
type nav struct {
	ctx context.Context
	app *tview.Application
	c   *client
	// rex opens a pane, or is nil when Rex is absent. jobs hold the views
	// that wait to open; loop alone reads and writes opened and paneOf.
	rex  *rex.Rex
	jobs chan job
	// opened are the panes that this run opened, the newest last, and paneOf
	// holds the pane of each view that is no span. spanPane is the one pane
	// that this run keeps for a span, and spanOf the span that it opened last,
	// or the zero View when it opened none.
	opened   []string
	paneOf   map[rex.View]string
	spanPane string
	spanOf   rex.View
	// frames are the views in place of each other, the one that has the
	// screen last.
	frames []*frame
}

func newNav(ctx context.Context, app *tview.Application, c *client, r *rex.Rex) *nav {
	return &nav{ctx: ctx, app: app, c: c, rex: r}
}

// start gives the screen to the first view, which the caller starts.
func (n *nav) start(f *frame) {
	n.frames = []*frame{f}
	n.app.SetRoot(f.root, true).SetFocus(f.focus())
	n.app.SetInputCapture(n.key)
	n.app.SetMouseCapture(n.mouse)
	n.app.SetBeforeDrawFunc(func(screen tcell.Screen) bool {
		if f := n.frames[len(n.frames)-1]; f.layout != nil {
			_, h := screen.Size()
			f.layout(h)
		}
		return false
	})
}

func (n *nav) key(ev *tcell.EventKey) *tcell.EventKey {
	f := n.frames[len(n.frames)-1]
	if f.hush != nil {
		f.hush()
	}
	return f.key(ev)
}

// mouse clears the answer of the view that has the screen at a click, and
// passes the event on.
func (n *nav) mouse(ev *tcell.EventMouse, action tview.MouseAction) (*tcell.EventMouse, tview.MouseAction) {
	switch action {
	case tview.MouseLeftDown, tview.MouseLeftClick, tview.MouseLeftDoubleClick:
		if f := n.frames[len(n.frames)-1]; f.hush != nil {
			f.hush()
		}
	}
	return ev, action
}

// queue runs f on the application's goroutine and draws.
func (n *nav) queue(f func()) { queueOf(n.ctx, n.app.QueueUpdateDraw, f) }

// open opens the view target: in a new pane of Rex when Rex is here, and
// else in place of the view that has the screen. It says in say what went
// wrong, or "" when nothing did.
func (n *nav) open(target rex.View, say sayer) {
	say.say("")
	if n.rex == nil {
		n.push(n.build(target, n.pop))
		return
	}
	if n.jobs == nil {
		n.jobs = make(chan job, maxWaiting)
		go n.loop(n.jobs)
	}
	select {
	case n.jobs <- job{target, say}:
	default:
		say.say("rex has calls under way, and more wait: no line opens now")
	}
}

// build makes the view of target. Esc calls leave at the view's first
// screen, when leave is not nil.
func (n *nav) build(target rex.View, leave func()) *frame {
	switch target.Kind {
	case rex.Trace:
		return newTraceView(n.ctx, n.app, n.c, n, target, leave).frame()
	case rex.Span:
		return newSpanView(n.ctx, n.app, n.c, n, target, leave).frame()
	case rex.Output:
		return newOutputView(n.ctx, n.app, n.c, target.ID, leave).frame()
	case rex.Usage, rex.UsageTask:
		return newUsageView(n.ctx, n.app, n.c, target, leave).frame()
	}
	return newObjView(n.ctx, n.app, n.c, n, subjectOf(target), leave).frame()
}

// push gives the screen to f, and starts it.
func (n *nav) push(f *frame) {
	cur := n.frames[len(n.frames)-1]
	cur.saved = n.app.GetFocus()
	n.frames = append(n.frames, f)
	n.app.SetRoot(f.root, true).SetFocus(f.focus())
	if f.start != nil {
		f.start()
	}
}

// pop ends the view that has the screen, and gives the screen back to the
// view below it.
func (n *nav) pop() {
	if len(n.frames) < 2 {
		return
	}
	f := n.frames[len(n.frames)-1]
	if f.stop != nil {
		f.stop()
	}
	n.frames = n.frames[:len(n.frames)-1]
	cur := n.frames[len(n.frames)-1]
	n.app.SetRoot(cur.root, true).SetFocus(cur.saved)
}

// queueOf runs f on the application's goroutine by q, and returns when f is
// queued or ctx has ended.
func queueOf(ctx context.Context, q func(func()) *tview.Application, f func()) {
	done := make(chan struct{})
	go func() {
		q(f)
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// maxWaiting is the most opens that wait for a call of rex that is under
// way.
const maxWaiting = 8

// loop opens the views that jobs gives, one call of rex at a time, off the
// application's goroutine, and says each failure in the line of status of
// the view that asked.
func (n *nav) loop(jobs <-chan job) {
	for {
		select {
		case <-n.ctx.Done():
			return
		case j := <-jobs:
			err := n.openPane(j.target)
			n.queue(func() {
				if err != nil {
					j.say.fail(err.Error())
				}
			})
		}
	}
}

// openPane gives the focus to the pane of the view, or opens one: below the
// newest pane that still exists, or below the pane of this process when none
// does. A span has one pane for all the spans of this run: openSpan. It runs
// on loop's goroutine.
func (n *nav) openPane(target rex.View) error {
	if target.Kind == rex.Span {
		return n.openSpan(target)
	}
	if p, ok := n.paneOf[target]; ok {
		err := n.rex.Focus(n.ctx, p)
		if !errors.Is(err, rex.ErrGone) {
			return err
		}
		n.forget(p)
	}
	p, err := n.openBelow(target)
	return n.remember(target, p, err)
}

// openBelow opens the view below the newest pane that this run opened and
// that still exists, and below the pane of this process when none does.
func (n *nav) openBelow(target rex.View) (string, error) {
	for len(n.opened) > 0 {
		near := n.opened[len(n.opened)-1]
		p, err := n.rex.Open(n.ctx, "below", near, target)
		if errors.Is(err, rex.ErrGone) {
			n.forget(near)
			continue
		}
		return p, err
	}
	return n.rex.Open(n.ctx, "below", "", target)
}

// openSpan opens the view of a span below the pane that this run kept for a
// span, and then closes that pane, so the new pane has its place. The run
// closes no pane but one that it opened for a span. When the old pane is gone,
// the new pane opens as any new view does.
func (n *nav) openSpan(target rex.View) error {
	if old := n.spanPane; old != "" {
		p, err := n.rex.Open(n.ctx, "below", old, target)
		switch {
		case errors.Is(err, rex.ErrGone):
			n.forget(old)
		case err != nil:
			return err
		default:
			return n.replaceSpan(old, p, target)
		}
	}
	p, err := n.openBelow(target)
	if err != nil {
		return err
	}
	n.opened = append(n.opened, p)
	n.spanPane, n.spanOf = p, target
	return nil
}

// replaceSpan takes the new pane p of target in the place of the old pane of
// a span, and closes the old one. A pane that is already gone is no failure.
// A close that fails leaves both panes, and the failure is the answer.
// The span that the run opened last gives its new pane the focus.
func (n *nav) replaceSpan(old, p string, target rex.View) error {
	again := target == n.spanOf
	at := slices.Index(n.opened, old)
	if at < 0 {
		at = len(n.opened) - 1
	}
	n.opened = slices.Insert(n.opened, at+1, p)
	n.spanPane, n.spanOf = p, target
	closeErr := n.rex.Close(n.ctx, old)
	if closeErr == nil || errors.Is(closeErr, rex.ErrGone) {
		n.forget(old)
		closeErr = nil
	} else {
		closeErr = fmt.Errorf("the new pane is open, and the old pane did not close: %w", closeErr)
	}
	if again {
		if err := n.rex.Focus(n.ctx, p); err != nil {
			return errors.Join(closeErr, err)
		}
	}
	return closeErr
}

func (n *nav) remember(target rex.View, pane string, err error) error {
	if err == nil {
		if n.paneOf == nil {
			n.paneOf = map[rex.View]string{}
		}
		n.opened = append(n.opened, pane)
		n.paneOf[target] = pane
	}
	return err
}

// forget drops a pane that is gone.
func (n *nav) forget(pane string) {
	if n.spanPane == pane {
		n.spanPane = ""
	}
	n.opened = slices.DeleteFunc(n.opened, func(p string) bool { return p == pane })
	for target, p := range n.paneOf {
		if p == pane {
			delete(n.paneOf, target)
		}
	}
}
