package top

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

// streamPane is the stream of the spans of one path, and the detail of a
// span. The view of a task, of a realm and of the host each have one.
type streamPane struct {
	ctx context.Context
	app *tview.Application
	c   *client

	stream *fitTable
	// state says why the stream has no lines or no more: no read service,
	// a Follow that ended or failed. It sits below the stream, with no
	// height when it is empty, and wraps, so a long reason shows whole.
	state     *tview.TextView
	streamBox *tview.Flex
	*detailPane

	// The fields below are read and written on the application's goroutine
	// alone, but dirty.
	following string
	lines     []spanLine
	// next is the seq of the next line.
	next int
	// gen counts the streams, so that a line of an earlier stream that
	// arrives late is dropped.
	gen          int
	cancelFollow context.CancelFunc
	// dropped is the count of lines that left the head of the stream since
	// its last fill, so that a selection stays on its span.
	dropped int
	// dirty says that the stream has lines that its table does not show;
	// flush reads it on a goroutine of its own.
	dirty atomic.Bool
	// labels holds the label of each task that the lists gave, by id, for
	// the place of a span. The follow goroutine reads them.
	labelMu sync.Mutex
	labels  map[string]string
}

func newStreamPane(ctx context.Context, app *tview.Application, c *client) *streamPane {
	p := &streamPane{ctx: ctx, app: app, c: c}
	p.stream = &fitTable{Table: tview.NewTable().SetSelectedStyle(selectedStyle).SetSelectable(false, false).SetFixed(1, 0)}
	p.stream.SetBorder(true).SetTitle(" stream ")
	p.stream.SetSelectedFunc(func(row, _ int) { p.openRow(row) })
	// As in the tree, the second of two quick clicks on two lines selects
	// its line and opens nothing: tview gives it as a double click.
	p.stream.double = func(row int) {
		if selected, _ := p.stream.GetSelection(); row != selected {
			if row >= 1 && row < p.stream.GetRowCount() {
				p.stream.Select(row, 0)
			}
			return
		}
		p.openRow(row)
	}
	p.state = tview.NewTextView().SetDynamicColors(false).SetRegions(false).SetWrap(true).SetWordWrap(true)
	p.streamBox = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(p.stream, 0, 1, true).AddItem(p.state, 0, 0, false)
	p.detailPane = newDetailPane(app, p.streamBox, p.stream)
	p.items = func() []spanLine { return p.lines }
	p.fill = p.fillStream
	p.pick = func(i int) { p.stream.Select(i+1, 0) }
	return p
}

// detailPane is the detail of a span, in the place of a list of spans: the
// stream's, or the tree of a trace. It steps through the lines of the list
// that are spans.
type detailPane struct {
	app *tview.Application
	// detail is the text of the span, and right holds it beside the list.
	detail *tview.TextView
	right  *tview.Pages
	// list is the primitive that has the focus when the list shows.
	list tview.Primitive
	// items gives the lines of the list in their order, with seqs that grow.
	// fill writes the list, and pick selects line i of it.
	items func() []spanLine
	fill  func()
	pick  func(i int)
	// onShow, when it is not nil, is called with the index of each line whose
	// detail starts to show.
	onShow func(i int)
	// shown is the seq of the line whose detail shows, or 0 for none. A seq
	// names a line while lines come and go, as an index does not.
	shown int
}

// newDetailPane makes the detail beside page, which holds list.
func newDetailPane(app *tview.Application, page, list tview.Primitive) *detailPane {
	d := &detailPane{app: app, list: list}
	d.detail = tview.NewTextView().SetDynamicColors(false).SetRegions(false).SetWrap(true)
	d.detail.SetBorder(true)
	d.right = tview.NewPages().AddPage("list", page, true, true).AddPage("detail", d.detail, true, false)
	return d
}

// openAt shows the detail of line i, if it is a span.
func (p *detailPane) openAt(i int) {
	if lines := p.items(); i < 0 || i >= len(lines) || lines[i].detail == "" {
		return
	}
	p.showDetail(i)
	p.right.SwitchToPage("detail")
	p.app.SetFocus(p.detail)
}

// showDetail writes the detail of line i, from its top.
func (p *detailPane) showDetail(i int) {
	if p.onShow != nil {
		p.onShow(i)
	}
	p.shown = p.items()[i].seq
	p.detail.SetText(p.items()[i].detail).ScrollToBeginning()
	p.titleDetail()
}

// indexOf returns the index of the line with the seq, or where it would be
// when the line has left the list.
func (p *detailPane) indexOf(seq int) (int, bool) {
	lines := p.items()
	i := sort.Search(len(lines), func(i int) bool { return lines[i].seq >= seq })
	return i, i < len(lines) && lines[i].seq == seq
}

// titleDetail says where the span of the detail is in the list, and which
// keys act.
func (p *detailPane) titleDetail() {
	at, found := p.indexOf(p.shown)
	n, total := 0, 0
	for i, l := range p.items() {
		if l.detail != "" {
			total++
			if i < at {
				n++
			}
		}
	}
	title := " span has left the stream: Right goes to the first, Esc goes back "
	if found {
		title = fmt.Sprintf(" span %d of %d: Left and Right go to the next, Esc goes back ", n+1, total)
	}
	p.detail.SetTitle(title)
}

// step shows the detail of the span before the shown one, for dir -1, or
// after it, for dir 1, passing the lines that are no span. At the first and
// at the last span it does nothing. When the shown span has left the list,
// Left does nothing and Right shows the first span.
func (p *detailPane) step(dir int) {
	i, found := p.indexOf(p.shown)
	switch {
	case found:
		i += dir
	case dir < 0:
		return
	}
	lines := p.items()
	for ; i >= 0 && i < len(lines); i += dir {
		if lines[i].detail != "" {
			p.showDetail(i)
			return
		}
	}
}

// closeDetail goes back from the detail of a span to the list, with that
// span selected when it is still there, and says whether it was in the
// detail.
func (p *detailPane) closeDetail() bool {
	if page, _ := p.right.GetFrontPage(); page != "detail" {
		return false
	}
	p.right.SwitchToPage("list")
	p.app.SetFocus(p.list)
	p.fill()
	if i, ok := p.indexOf(p.shown); ok {
		p.pick(i)
	}
	p.shown = 0
	return true
}

// detailKey acts on Left and Right while the detail shows, and says whether
// it took the key.
func (p *detailPane) detailKey(ev *tcell.EventKey) bool {
	if page, _ := p.right.GetFrontPage(); page != "detail" {
		return false
	}
	switch ev.Key() {
	case tcell.KeyLeft:
		p.step(-1)
	case tcell.KeyRight:
		p.step(1)
	default:
		return false
	}
	return true
}

// openRow shows the detail of the span that row of the stream's table
// shows. The table shows the lines of the last fill: add has since dropped
// p.dropped lines from the head of p.lines.
func (p *streamPane) openRow(row int) {
	if row >= 1 {
		p.openAt(row - 1 - p.dropped)
	}
}

// setLabels takes the labels of the tasks of snap.
func (p *streamPane) setLabels(snap *snapshot) {
	p.labelMu.Lock()
	defer p.labelMu.Unlock()
	p.labels = map[string]string{}
	for _, t := range snap.tasks {
		p.labels[t.ID] = t.Label
	}
}

// labelOf returns the label of the task id, or "".
func (p *streamPane) labelOf(id string) string {
	p.labelMu.Lock()
	defer p.labelMu.Unlock()
	return p.labels[id]
}

// queue runs f on the application's goroutine and draws, and returns when f
// is queued or ctx has ended.
func (v *streamPane) queue(f func()) { queueOf(v.ctx, v.app.QueueUpdateDraw, f) }

// queueOnly runs f on the application's goroutine with no draw, and
// returns when f is queued or ctx has ended.
func (v *streamPane) queueOnly(f func()) { queueOf(v.ctx, v.app.QueueUpdate, f) }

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

// flush fills and draws the stream, at most each drawEvery, when it has
// lines that its table does not show, until ctx ends.
func (v *streamPane) flush(ctx context.Context) {
	tick := time.NewTicker(drawEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if v.dirty.Swap(false) {
			v.queue(v.fillStream)
		}
	}
}

// follow ends the stream before, and starts the stream of path: Follow of
// it from its maxStream-th newest export, with title over it. A
// path that is empty has no stream, and noPath says why. A nil snap, before
// the first read, gives no stream and no reason. A Follow that ends starts
// again after a wait, from the cursor of its last line, and the line of
// state says so.
func (v *streamPane) follow(path, noPath, title string, snap *snapshot) {
	if v.cancelFollow != nil {
		v.cancelFollow()
		v.cancelFollow = nil
	}
	v.gen++
	gen := v.gen
	v.lines, v.following, v.dropped = nil, path, 0
	v.stream.SetTitle(title)
	v.setState("")
	switch {
	case snap == nil:
	case snap.reader == "":
		v.setState("no stream: no read service answers at this socket")
	case path == "":
		v.setState("no stream: " + noPath)
	default:
		ctx, cancel := context.WithCancel(v.ctx)
		v.cancelFollow = cancel
		reader := snap.reader
		v.setLabels(snap)
		go func() {
			// goneAt is the cursor of the last line "gone": a Follow that
			// starts again at that cursor gives the line again, and it is
			// no new gap.
			cursor, wait, goneAt := "", retryFirst, "-"
			for {
				got, began := false, time.Now()
				// With a cursor, the Follow goes on from it: last and cursor
				// each say where to start.
				last := 0
				if cursor == "" {
					last = maxStream
				}
				err := v.c.follow(ctx, reader, path, cursor, last, func(fl followLine) {
					if fl.Gone {
						if goneAt == cursor {
							return
						}
						goneAt = cursor
					}
					if fl.Cursor != "" {
						cursor = fl.Cursor
					}
					spans, why := spansOf(fl, path, v.labelOf)
					if len(spans) == 0 {
						return
					}
					got = true
					v.queueOnly(func() {
						if gen != v.gen {
							return
						}
						v.add(spans...)
						if why != "" {
							v.setState("the view cannot read an export: " + why)
							v.dirty.Store(true)
						}
					})
				})
				if ctx.Err() != nil {
					return
				}
				// A Follow that gave a line, or that lived longer than its
				// wait, is no failure that repeats at once.
				if got || time.Since(began) > wait {
					wait = retryFirst
				}
				what := "the stream ended"
				if !errors.Is(err, io.EOF) {
					what = "the stream failed: " + err.Error()
				}
				what += "; it starts again in " + wait.String()
				v.queue(func() {
					if gen == v.gen {
						v.setState(what)
					}
				})
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
				v.queue(func() {
					if gen == v.gen {
						v.setState("")
					}
				})
				wait = min(2*wait, retryMost)
			}
		}()
	}
	v.fillStream()
}

// setState writes the line of the stream's state, and gives it three rows
// when it holds text and none when it is empty.
func (v *streamPane) setState(text string) {
	v.state.SetText(cell(text, 1024))
	rows := 0
	if text != "" {
		rows = 3
	}
	v.streamBox.ResizeItem(v.state, rows, 0)
}

// add appends lines to the stream, which keeps its last maxStream lines,
// and marks the stream for the next flush.
func (v *streamPane) add(lines ...spanLine) {
	for i := range lines {
		v.next++
		lines[i].seq = v.next
	}
	v.lines = append(v.lines, lines...)
	if over := len(v.lines) - maxStream; over > 0 {
		v.lines = v.lines[over:]
		v.dropped += over
	}
	v.dirty.Store(true)
}

// fillStream writes the stream. A selection on the last line, or none,
// moves to the new last line, so the stream shows the newest; another
// selection stays on its span, or on the first line when its span left the
// stream.
func (v *streamPane) fillStream() {
	row, _ := v.stream.GetSelection()
	atEnd := row <= 0 || row >= v.stream.GetRowCount()-1
	row -= v.dropped
	v.dropped = 0
	v.stream.Clear()
	v.stream.SetSelectable(len(v.lines) > 0, false)
	for i, head := range streamHead {
		v.stream.SetCell(0, i, tview.NewTableCell(head).SetSelectable(false))
	}
	for i, l := range v.lines {
		for j, text := range l.cells {
			v.stream.SetCell(i+1, j, tview.NewTableCell(text))
		}
	}
	if v.shown != 0 {
		v.titleDetail()
	}
	switch {
	case len(v.lines) == 0:
	case atEnd:
		v.stream.Select(len(v.lines), 0)
	default:
		v.stream.Select(max(row, 1), 0)
	}
}
