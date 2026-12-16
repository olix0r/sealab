package top

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"

	"sealab/internal/rex"
)

// maxPrinted is the most bytes of one stream that the view holds: the newest
// ones. The Runner keeps as many of a task's output unless the host sets
// another limit.
const maxPrinted = 1 << 20

// outputView is the view of what one task prints: its standard output, and
// with l its log, which is its standard error. The two never mix, because
// the Runner keeps no order between them.
type outputView struct {
	ctx    context.Context
	cancel context.CancelFunc
	app    *tview.Application
	c      *client
	id     string
	// every is the time between two reads of Show, as in view.
	every time.Duration
	// leave is what Esc does, or nil when Esc ends the program.
	leave func()

	pages  *tview.Pages
	status *tview.TextView
	root   *tview.Flex

	// The fields below are read and written on the application's goroutine
	// alone. task is what Show said last, or nil. at is the stream that
	// shows.
	task    *taskShow
	err     string
	removed bool
	out     *printed
	log     *printed
	at      *printed
}

// printed is one stream of a task.
type printed struct {
	// stream names it for Output, title in the title of the view, and other
	// in the line of status of the other stream.
	stream, title string
	text          *tview.TextView

	// The fields below are read and written on the application's goroutine
	// alone. moved says that the person scrolled, filled that the stream
	// showed text, tail that text after the first moves the view to its end,
	// and started that the reads began. got counts the bytes of the stream
	// that came before the last draw.
	moved, filled, tail, started bool
	got                          int64

	mu sync.Mutex
	// raw is the newest bytes that the task printed, after left bytes that
	// the view holds no more. ended says that the stream is whole, and err
	// why the last read failed.
	raw   []byte
	left  int64
	ended bool
	err   string
	// changed has one element while the screen lacks a change.
	changed chan struct{}
}

func newPrinted(stream, title string) *printed {
	p := &printed{stream: stream, title: title, changed: make(chan struct{}, 1)}
	p.text = tview.NewTextView().SetDynamicColors(false).SetRegions(false).SetWrap(true).SetWordWrap(true)
	p.text.SetBorder(true)
	p.text.SetMouseCapture(func(a tview.MouseAction, ev *tcell.EventMouse) (tview.MouseAction, *tcell.EventMouse) {
		if a == tview.MouseScrollUp || a == tview.MouseScrollDown {
			p.moved = true
		}
		return a, ev
	})
	return p
}

// newOutputView makes the view of the output of the task id. It shows
// nothing until start.
func newOutputView(ctx context.Context, app *tview.Application, c *client, id string, leave func()) *outputView {
	ctx, cancel := context.WithCancel(ctx)
	ov := &outputView{ctx: ctx, cancel: cancel, app: app, c: c, id: id, every: pollEvery, leave: leave}
	ov.out, ov.log = newPrinted("stdout", "output"), newPrinted("stderr", "log")
	ov.at = ov.out
	// A log is read at its end.
	ov.log.text.ScrollToEnd()
	ov.pages = tview.NewPages().AddPage("stdout", ov.out.text, true, true).AddPage("stderr", ov.log.text, true, false)
	ov.status = tview.NewTextView().SetDynamicColors(false).SetRegions(false).SetWrap(false)
	ov.root = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(ov.pages, 0, 1, true).AddItem(ov.status, 1, 0, false)
	ov.fill()
	return ov
}

func (ov *outputView) frame() *frame {
	return &frame{root: ov.root, focus: func() tview.Primitive { return ov.at.text }, key: ov.key, start: func() { go ov.poll() }, stop: ov.cancel}
}

// queue runs f on the application's goroutine and draws.
func (ov *outputView) queue(f func()) { queueOf(ov.ctx, ov.app.QueueUpdateDraw, f) }

// poll reads Show until the task has ended or is removed, or ctx ends. The
// first read comes before the output, so that the view knows whether the
// output is whole.
func (ov *outputView) poll() {
	for first := true; ; first = false {
		var t taskShow
		err := ov.c.call(ov.ctx, "POST", "/sealab.task/Show", map[string]any{"task": ov.id}, &t)
		if ov.ctx.Err() != nil {
			return
		}
		gone := isCode(err, "not_found")
		ov.queue(func() {
			switch {
			case gone:
				ov.removed = true
			case err != nil:
				ov.err = err.Error()
			default:
				ov.err, ov.task = "", &t
			}
			if first {
				ov.out.tail = !t.ended()
				ov.read(ov.out)
			}
			ov.fill()
		})
		if gone || err == nil && t.ended() {
			return
		}
		select {
		case <-ov.ctx.Done():
			return
		case <-time.After(ov.every):
		}
	}
}

// read starts the reads of p, once.
func (ov *outputView) read(p *printed) {
	if p.started {
		return
	}
	p.started = true
	go ov.follow(p)
	go func() {
		for {
			select {
			case <-ov.ctx.Done():
				return
			case <-p.changed:
			}
			// What arrives within drawEvery is one change of the screen.
			select {
			case <-ov.ctx.Done():
				return
			case <-time.After(drawEvery):
			}
			ov.queue(func() { ov.show(p) })
		}
	}()
}

// change changes the state that the reads of p keep, and asks for a draw.
func (p *printed) change(f func()) {
	p.mu.Lock()
	f()
	p.mu.Unlock()
	select {
	case p.changed <- struct{}{}:
	default:
	}
}

// add takes b, the next bytes of the stream, and drops the oldest bytes past
// maxPrinted.
func (p *printed) add(b []byte) {
	p.change(func() {
		p.raw = append(p.raw, b...)
		// The drop waits for twice the bound, so that a long stream is not
		// copied at each read.
		if len(p.raw) > 2*maxPrinted {
			p.left += int64(len(p.raw) - maxPrinted)
			p.raw = append([]byte(nil), p.raw[len(p.raw)-maxPrinted:]...)
		}
	})
}

// follow reads the stream p until it is whole or ctx ends. A follow that is
// cut, as when the task is silent for long, starts again after a wait: the
// output from the byte after the last one that the view has, and the log from
// its end, as the log has no positions.
func (ov *outputView) follow(p *printed) {
	for wait := retryFirst; ; {
		began := time.Now()
		answered, err := ov.copy(p, true)
		if ov.ctx.Err() != nil {
			return
		}
		if err == nil || isCode(err, "not_found") {
			break
		}
		if isCode(err, "invalid_argument") {
			// The task cut its output shorter than what the view has: the view
			// reads the output that is there now.
			p.change(func() { p.raw, p.left = nil, 0 })
		}
		if answered || time.Since(began) > wait {
			wait = retryFirst
		}
		// A cut of an answer is no failure to tell: the next read heals it.
		if !answered {
			p.change(func() { p.err = err.Error() + "; the view reads again in " + wait.String() })
		}
		select {
		case <-ov.ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, retryMost)
	}
	if p == ov.log {
		// A follow of the log can end before its last lines reach it, and a
		// read after the end gives them.
		ov.copy(p, false)
	}
	p.change(func() { p.ended, p.err = true, "" })
}

// copy reads Output of p once, and says whether an answer came, and why it
// ended: nil for an answer that is whole.
func (ov *outputView) copy(p *printed, follow bool) (bool, error) {
	in := map[string]any{"task": ov.id, "stream": p.stream, "follow": follow}
	p.mu.Lock()
	at := p.left + int64(len(p.raw))
	p.mu.Unlock()
	if p == ov.out {
		in["from"] = at
	}
	resp, err := ov.c.send(ov.ctx, ov.c.stream, http.MethodPost, "/sealab.task/Output", in)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	p.change(func() {
		p.err = ""
		if p == ov.log {
			p.raw, p.left = nil, 0
		}
	})
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			p.add(buf[:n])
		}
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		if err != nil {
			return true, err
		}
	}
}

// show writes what the reads of p have, and keeps the scroll. The first text
// shows from its top, because an agent prints one report, at its end. Text
// that a running task prints after it moves the view to the end, until the
// person scrolls.
func (ov *outputView) show(p *printed) {
	p.mu.Lock()
	raw, left := p.raw, p.left
	if n := len(raw) - maxPrinted; n > 0 {
		raw, left = raw[n:], left+int64(n)
	}
	// The newline at the end starts no line.
	text := strings.TrimSuffix(printable(raw), "\n")
	p.mu.Unlock()
	if left > 0 {
		text = fmt.Sprintf("… %d older bytes are not here\n", left) + text
	}
	p.got = left + int64(len(raw))
	if old := p.text.GetText(false); text != "" && text != old {
		if p.filled && p.tail && !p.moved {
			p.text.ScrollToEnd()
		}
		p.filled = true
		p.text.SetText(text)
	}
	ov.fill()
}

// fill writes the titles, what stands in the place of no text, and the line
// of status: what went wrong first, then the state of the task, then the
// keys, and the socket last.
func (ov *outputView) fill() {
	name := ov.id
	if t := ov.task; t != nil {
		if t.Label != "" {
			name = cell(t.Label, maxWhere)
		}
		if t.Realm != "" {
			name += "  " + cell(t.Realm, maxTitle)
		}
	}
	var errs []string
	for _, p := range []*printed{ov.out, ov.log} {
		p.text.SetTitle(" " + p.title + "  " + name + " ")
		p.mu.Lock()
		ended, err := p.ended, p.err
		p.mu.Unlock()
		if !p.filled {
			empty := "nothing printed yet"
			switch {
			case ov.removed:
				empty = "the task is removed, and what it printed is gone"
			case p.got > 0:
				empty = fmt.Sprintf("no text in the %d bytes that the task printed", p.got)
			case ended:
				empty = "the task printed nothing"
			}
			if p == ov.out {
				empty += "; l shows the log"
			}
			p.text.SetText("(" + empty + ")")
		}
		if err != "" {
			errs = append(errs, "the last read of the "+p.title+" failed: "+err)
		}
	}
	var parts []string
	if ov.removed {
		parts = append(parts, "the task is removed: the view keeps what it has")
	}
	if ov.err != "" {
		parts = append(parts, "the last read failed: "+ov.err)
	}
	parts = append(parts, errs...)
	if t := ov.task; t != nil {
		if t.OutputDropped > 0 {
			parts = append(parts, fmt.Sprintf("cut: the Runner dropped the last %d bytes", t.OutputDropped))
		}
		parts = append(parts, t.ending())
	}
	other, esc := ov.log, "Esc ends"
	if ov.at == ov.log {
		other = ov.out
	}
	if ov.leave != nil {
		esc = "Esc back"
	}
	parts = append(parts, "q quits, arrows scroll, l shows the "+other.title+", "+esc, ov.c.socket)
	ov.status.SetText(cell("sealab view output  "+strings.Join(parts, "  ·  "), 1024))
}

// ending says how the task stands: its state, and for a task that has ended
// its status and the time that it ran.
func (t *taskShow) ending() string {
	s := dash(t.State)
	if !t.ended() {
		return s
	}
	if t.ExitCode != nil {
		s += " " + strconv.Itoa(*t.ExitCode)
	}
	if !t.StartedAt.IsZero() && t.EndedAt.After(t.StartedAt) {
		s += " after " + t.EndedAt.Sub(t.StartedAt).Round(time.Second).String()
	}
	return s
}

// key acts on the keys that hold for the whole screen, and passes the others
// to the text, which they scroll.
func (ov *outputView) key(ev *tcell.EventKey) *tcell.EventKey {
	switch {
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'q':
		ov.app.Stop()
	case ev.Key() == tcell.KeyEscape:
		if ov.leave != nil {
			ov.leave()
		} else {
			ov.app.Stop()
		}
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'l':
		if ov.at == ov.out {
			ov.at = ov.log
			ov.read(ov.log)
		} else {
			ov.at = ov.out
		}
		ov.pages.SwitchToPage(ov.at.stream)
		ov.app.SetFocus(ov.at.text)
		ov.fill()
	default:
		ov.at.moved = true
		return ev
	}
	return nil
}

// printable returns what a terminal would show of raw, the bytes of another
// program, as plain text of many lines. An escape sequence, which can color
// the text, move the cursor or set the clipboard, is left out whole. A
// carriage return starts a new line. Each other control character but the
// newline and the tab becomes "?", and so does each character that oneLine
// replaces. A character that more than maxJoined code points make is cut
// there: the screen's library needs minutes for one of a million.
func printable(raw []byte) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); {
		if raw[i] == 0x1b {
			i += escapeLen(raw[i:])
			continue
		}
		r, n := utf8.DecodeRune(raw[i:])
		i += n
		switch {
		case r == '\n' || r == '\t':
		case r == '\r':
			if i < len(raw) && raw[i] == '\n' {
				continue
			}
			r = '\n'
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.In(r, unicode.Zl, unicode.Zp):
			r = '?'
		}
		b.WriteRune(r)
	}
	return cutJoined(b.String())
}

// maxJoined is the most code points of one character that printable keeps.
const maxJoined = 8

// cutJoined returns text with each character cut to its first maxJoined code
// points. Two bytes of ASCII in a row are two characters, so only other text
// is taken apart.
func cutJoined(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for len(text) > 0 {
		n := 0
		for n < len(text) && text[n] < utf8.RuneSelf && (n+1 == len(text) || text[n+1] < utf8.RuneSelf) {
			n++
		}
		b.WriteString(text[:n])
		if text = text[n:]; text == "" {
			break
		}
		c, rest, _, _ := uniseg.FirstGraphemeClusterInString(text, -1)
		end, left := 0, maxJoined
		for ; end < len(c) && left > 0; left-- {
			_, n := utf8.DecodeRuneInString(c[end:])
			end += n
		}
		b.WriteString(c[:end])
		text = rest
	}
	return b.String()
}

// escapeLen returns the length of the escape sequence that b starts with: a
// control sequence up to its final byte, a string of the terminal up to its
// end, or a short one. No sequence goes past the end of its line, so one with
// no end hides no line after it.
func escapeLen(b []byte) int {
	if len(b) < 2 {
		return len(b)
	}
	i := 2
	switch b[1] {
	case '[':
		for ; i < len(b); i++ {
			switch {
			case b[i] >= 0x40 && b[i] <= 0x7e:
				return i + 1
			case b[i] < 0x20 || b[i] > 0x7e:
				return i
			}
		}
	case ']', 'P', 'X', '^', '_':
		for ; i < len(b); i++ {
			switch {
			case b[i] == 0x07:
				return i + 1
			case b[i] == 0x1b && i+1 < len(b) && b[i+1] == '\\':
				return i + 2
			case b[i] == '\n' || b[i] == '\r' || b[i] == 0x1b && i+1 < len(b):
				return i
			}
		}
	default:
		for i = 1; i < len(b) && b[i] >= 0x20 && b[i] <= 0x2f; i++ {
		}
		if i < len(b) && b[i] >= 0x30 && b[i] <= 0x7e {
			i++
		}
	}
	return i
}

// outputOf returns the view of the output of a task's line, or why the line
// opens none.
func (l line) outputOf() (rex.View, string) {
	if l.kind != taskLine {
		return rex.View{}, "this line is no task: p opens the output of a task"
	}
	return rex.View{Kind: rex.Output, ID: l.name}, ""
}
