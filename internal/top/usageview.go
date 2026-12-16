package top

import (
	"cmp"
	"context"
	"math/bits"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"

	"sealab/internal/rex"
)

// usageHead names the columns of the rows of the view of the usage, and the
// view drops CACHED first and then CALLS on a narrow pane.
var usageHead = [5]string{"MODEL", "CALLS", "IN", "CACHED", "OUT"}

// usageGap is the space between two columns.
const usageGap = 2

// noCalls is what the view says of a window with no call.
const noCalls = "no model calls in this window"

// cachedOf writes the part of the input that a cache gave, in whole percent
// rounded down, or "-" when the input is 0.
func cachedOf(r UsageRow) string {
	whole := r.input()
	if whole <= 0 {
		return "-"
	}
	// 100 times a count of 2^63 does not fit in 64 bits: divide in 128.
	// The cache read is a part of the whole input, so the quotient is at most 100.
	hi, lo := bits.Mul64(uint64(max(r.CacheReadTokens, 0)), 100)
	pct, _ := bits.Div64(hi, lo, uint64(whole))
	return strconv.FormatUint(pct, 10) + "%"
}

// modelName writes the name of a model as the column MODEL of the tree does.
func modelName(model string) string {
	if model == "" {
		return "-"
	}
	return modelsOf(sums{models: map[string]struct{}{model: {}}})
}

// usageLines draws the picture p for a pane of w cells and h rows, as the
// rows of text of the inside of the pane. The rows come first and the bars
// after them, so a low pane drops the bars before it drops a model. The
// clock of loc names the times of the bars. A line is never wider than w, and
// each text that a sender wrote is bounded.
func usageLines(p *UsageRows, win usageWindow, w, h int, loc *time.Location) []string {
	if w < 1 || h < 1 {
		return nil
	}
	var calls int64
	for _, b := range p.Bars {
		calls = plus(calls, b.Calls)
	}
	if len(p.Rows) == 0 && calls == 0 {
		return []string{bound(noCalls, w)}
	}
	lines := usageTable(p.Rows, w, h)
	if room := h - len(lines); room >= 3 {
		lines = append(lines, "")
		lines = append(lines, usageBars(p.Bars, win, w, room-1, loc)...)
	}
	return lines
}

// usageTable draws the head, the rows and TOTAL. When the pane is too low
// for all of them, the models with the least output go, and TOTAL stays.
func usageTable(rows []UsageRow, w, h int) []string {
	shown := rows
	var total *UsageRow
	if len(rows) > 1 {
		total = &UsageRow{Model: "TOTAL"}
		for _, r := range rows {
			total.add(r)
		}
	}
	// TOTAL needs a model above it, so a pane with room for one line shows the
	// first model.
	room := h - 1
	if room < 2 {
		total = nil
	}
	if n := len(shown); n+boolInt(total != nil) > room {
		shown = shown[:max(room-boolInt(total != nil), 0)]
	}
	cells := [][]string{usageHead[:]}
	for _, r := range shown {
		cells = append(cells, usageCells(modelName(r.Model), r))
	}
	if total != nil {
		cells = append(cells, usageCells("TOTAL", *total))
	}
	// The columns stay in this order of dropping: CACHED, then CALLS.
	var widths [5]int
	for _, row := range cells {
		for j, c := range row {
			widths[j] = max(widths[j], uniseg.StringWidth(c))
		}
	}
	use := []int{0, 1, 2, 3, 4}
	for _, drop := range []int{3, 1} {
		if usageWidth(use, widths) <= w {
			break
		}
		use = remove(use, drop)
	}
	// The name is cut last, to what the other columns leave.
	widths[0] = max(min(widths[0], w-(usageWidth(use, widths)-widths[0])), 1)
	var lines []string
	for _, row := range cells {
		var b strings.Builder
		for k, j := range use {
			if k > 0 {
				b.WriteString(strings.Repeat(" ", usageGap))
			}
			c := row[j]
			if j == 0 {
				c = bound(c, widths[0])
				b.WriteString(c + strings.Repeat(" ", max(widths[0]-uniseg.StringWidth(c), 0)))
				continue
			}
			b.WriteString(strings.Repeat(" ", widths[j]-uniseg.StringWidth(c)) + c)
		}
		lines = append(lines, bound(strings.TrimRight(b.String(), " "), w))
	}
	return lines
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// remove returns the columns without j.
func remove(use []int, j int) []int {
	out := make([]int, 0, len(use))
	for _, k := range use {
		if k != j {
			out = append(out, k)
		}
	}
	return out
}

// usageWidth is the width of the columns of use with the gaps between them.
func usageWidth(use []int, widths [5]int) int {
	n := usageGap * (len(use) - 1)
	for _, j := range use {
		n += widths[j]
	}
	return n
}

// usageCells are the cells of one row. The name is cut to maxModel cells.
func usageCells(name string, r UsageRow) []string {
	return []string{cut(oneLine(name), maxModel), count(r.Calls), count(r.input()), cachedOf(r), count(r.OutputTokens)}
}

// usageLevels are the eighths of a cell of a bar, from the lowest.
var usageLevels = []rune("▁▂▃▄▅▆▇█")

// usageBars draws the bars and the times below them, in rows rows and w
// cells. The newest bar is at the right of the bars, and the oldest bars go
// when they do not fit.
func usageBars(bars []UsageBar, win usageWindow, w, rows int, loc *time.Location) []string {
	label := "OUT by " + map[string]string{"1h": "5 min", "24h": "hour", "all": "day"}[win.name]
	gutter := uniseg.StringWidth(label) + usageGap
	if w-gutter < 4 {
		label, gutter = "", 0
	}
	if n := w - gutter; len(bars) > n {
		bars = bars[len(bars)-n:]
	}
	var top uint64
	for _, b := range bars {
		top = max(top, uint64(max(b.OutputTokens, 0)))
	}
	height := rows - 1
	eighths := make([]uint64, len(bars))
	for i, b := range bars {
		if b.Calls <= 0 {
			continue
		}
		eighths[i] = 1
		if top > 0 {
			// The product of two counts can pass 64 bits.
			hi, lo := bits.Mul64(uint64(max(b.OutputTokens, 0)), uint64(height*8))
			q, _ := bits.Div64(hi, lo, top)
			eighths[i] = max(q, 1)
		}
	}
	lines := make([]string, 0, rows)
	for r := height - 1; r >= 0; r-- {
		var b strings.Builder
		for _, e := range eighths {
			switch fill := int64(e) - int64(r)*8; {
			case fill <= 0:
				b.WriteRune(' ')
			case fill >= 8:
				b.WriteRune(usageLevels[7])
			default:
				b.WriteRune(usageLevels[fill-1])
			}
		}
		prefix := strings.Repeat(" ", gutter)
		if r == height-1 && label != "" {
			prefix = label + strings.Repeat(" ", usageGap)
		}
		lines = append(lines, strings.TrimRight(prefix+b.String(), " "))
	}
	return append(lines, strings.Repeat(" ", gutter)+usageTimes(bars, win, loc, w-gutter))
}

// usageTimes writes the times of the bars, in local time, under them: the
// time of the newest bar, and then one of each label and a space before it.
// The newest label stands under its bar, and moves left when it would pass
// room cells.
func usageTimes(bars []UsageBar, win usageWindow, loc *time.Location, room int) string {
	layout := map[string]string{"1h": "15:04", "24h": "15", "all": "01-02"}[win.name]
	row := []rune(strings.Repeat(" ", max(room, 0)))
	next := len(row)
	for i := len(bars) - 1; i >= 0; i -= len(layout) + 1 {
		start := min(i, next-len(layout)-1)
		if next == len(row) {
			start = min(i, len(row)-len(layout))
		}
		t, err := time.Parse(time.RFC3339, bars[i].Start)
		if start < 0 || err != nil {
			continue
		}
		copy(row[start:], []rune(t.In(loc).Format(layout)))
		next = start
	}
	return strings.TrimRight(string(row), " ")
}

// usageBody is the primitive of the picture.
type usageBody struct {
	*tview.Box
	uv *usageView
}

func (b *usageBody) Draw(screen tcell.Screen) {
	b.DrawForSubclass(screen, b)
	x, y, w, h := b.GetInnerRect()
	for i, l := range b.uv.lines(w, h) {
		col := x
		for rest, state := l, -1; rest != ""; {
			var c string
			var cw int
			c, rest, cw, state = uniseg.FirstGraphemeClusterInString(rest, state)
			runes := []rune(c)
			screen.SetContent(col, y+i, runes[0], runes[1:], tcell.StyleDefault)
			col += max(cw, 1)
		}
	}
}

// usageView is the view of the usage of a realm, of a task or of the host.
type usageView struct {
	ctx    context.Context
	cancel context.CancelFunc
	app    *tview.Application
	c      *client
	target rex.View
	// every is the time between two reads. The view takes the clock and the
	// zone when it is made, because a read can outlive the test that sets them.
	every time.Duration
	now   func() time.Time
	loc   *time.Location
	// leave is what Esc does, or nil when Esc ends the program.
	leave func()

	body   *usageBody
	status *statusBar
	root   *tview.Flex

	// mu guards win, which the application's goroutine changes and the
	// reads take; wake asks for a read at once.
	mu   sync.Mutex
	win  usageWindow
	wake chan struct{}

	// The fields below are read and written on the application's goroutine
	// alone. pic is the last picture that the window gave, name what the
	// title counts, err why the last read failed, and noReader says that the
	// socket has no read service.
	pic      *UsageRows
	name     string
	err      string
	noReader bool
	note     string
}

// newUsageView makes the view of the usage that target names. It shows
// nothing until start.
func newUsageView(ctx context.Context, app *tview.Application, c *client, target rex.View, leave func()) *usageView {
	ctx, cancel := context.WithCancel(ctx)
	win, ok := windowOf(target.Window)
	if !ok {
		win = usageWindows[defaultWindow]
	}
	uv := &usageView{ctx: ctx, cancel: cancel, app: app, c: c, target: target, every: pollEvery, now: usageNow, loc: usageLoc(), leave: leave, win: win, wake: make(chan struct{}, 1)}
	uv.body = &usageBody{Box: tview.NewBox(), uv: uv}
	uv.body.SetBorder(true)
	uv.status = newStatusBar()
	uv.root = tview.NewFlex().SetDirection(tview.FlexRow).AddItem(uv.body, 0, 1, true).AddItem(uv.status, 1, 0, false)
	uv.name = cmp.Or(target.ID, rex.Host)
	uv.fill()
	return uv
}

func (uv *usageView) frame() *frame {
	return &frame{root: uv.root, focus: func() tview.Primitive { return uv.body }, key: uv.key, hush: func() { uv.say("") }, start: func() { go uv.poll() }, stop: uv.cancel}
}

// queue runs f on the application's goroutine and draws.
func (uv *usageView) queue(f func()) { queueOf(uv.ctx, uv.app.QueueUpdateDraw, f) }

// window returns the window that the view shows.
func (uv *usageView) window() usageWindow {
	uv.mu.Lock()
	defer uv.mu.Unlock()
	return uv.win
}

// result is what one read gave.
type usageResult struct {
	win      usageWindow
	name     string
	pic      *UsageRows
	err      error
	noReader bool
}

// poll reads the picture each uv.every, and at once when the window changes,
// until ctx ends. It finds the path of the target in the lists first, and
// asks for them again until it has one.
func (uv *usageView) poll() {
	var snap *snapshot
	var target usageTarget
	var rd *usageReader
	for {
		win := uv.window()
		res := usageResult{win: win}
		now := uv.now()
		if snap == nil {
			s, err := uv.c.lists(uv.ctx, now)
			switch {
			case err != nil:
				res.err = err
			case s.reader == "":
				res.noReader = true
			default:
				snap = s
			}
		}
		if snap != nil && rd == nil {
			t, terr := snap.usageTargetOf(uv.target)
			if terr != nil {
				res.err = terr
				snap = nil
			} else {
				target = t
			}
		}
		if snap != nil && res.err == nil {
			if rd == nil || rd.win != win {
				rd = &usageReader{c: uv.c, reader: snap.reader, target: target, win: win, loc: uv.loc}
			}
			res.name = target.name
			res.pic, res.err = rd.read(uv.ctx, now)
		}
		if uv.ctx.Err() != nil {
			return
		}
		uv.queue(func() { uv.take(res) })
		select {
		case <-uv.ctx.Done():
			return
		case <-uv.wake:
		case <-time.After(uv.every):
		}
	}
}

// take shows what a read gave. A read that failed keeps the picture, and the
// line of status says why. A read of another window than the one that shows
// is dropped.
func (uv *usageView) take(r usageResult) {
	if r.win != uv.window() {
		return
	}
	uv.noReader = r.noReader
	uv.err = ""
	if r.err != nil {
		uv.err = r.err.Error()
	}
	if r.name != "" {
		uv.name = r.name
	}
	if r.pic != nil {
		uv.pic = r.pic
	}
	uv.fill()
}

// lines returns the rows of text of the inside of the pane.
func (uv *usageView) lines(w, h int) []string {
	if uv.pic == nil {
		return nil
	}
	return usageLines(uv.pic, uv.window(), w, h, uv.loc)
}

// fill writes the title and the line of status: the keys and the count of
// the calls, or what takes the line.
func (uv *usageView) fill() {
	win := uv.window()
	uv.body.SetTitle(" usage  " + cell(uv.name, maxWhere) + "  " + win.title + " ")
	fact := ""
	switch {
	case uv.noReader:
		fact = "no read service"
	case uv.pic != nil:
		fact = uv.pic.fact(uv.now(), uv.loc)
	}
	uv.status.set(usageKeys(uv.leave != nil), fact, takesOf(uv.note, uv.err))
}

// fact is the count of the calls of the picture, and when the read service
// dropped rows, the time since which the counts are whole.
func (p *UsageRows) fact(now time.Time, loc *time.Location) string {
	var calls int64
	for _, r := range p.Rows {
		calls = plus(calls, r.Calls)
	}
	fact := count(calls) + " calls"
	if calls == 1 {
		fact = "1 call"
	}
	if t, err := time.Parse(time.RFC3339Nano, p.RowsAfter); err == nil {
		layout := "15:04"
		if y, m, d := t.In(loc).Date(); y != now.In(loc).Year() || m != now.In(loc).Month() || d != now.In(loc).Day() {
			layout = "01-02 15:04"
		}
		fact += ", whole since " + t.In(loc).Format(layout)
	}
	return fact
}

// say shows text in the line of status, or clears it when text is empty.
func (uv *usageView) say(text string) {
	uv.note = text
	uv.fill()
}

// key acts on the keys of the view. Left shows the shorter window and Right
// the longer one.
func (uv *usageView) key(ev *tcell.EventKey) *tcell.EventKey {
	switch {
	case ev.Key() == tcell.KeyRune && ev.Rune() == 'q':
		uv.app.Stop()
	case ev.Key() == tcell.KeyEscape:
		if uv.leave != nil {
			uv.leave()
		} else {
			uv.app.Stop()
		}
	case ev.Key() == tcell.KeyLeft:
		uv.step(-1)
	case ev.Key() == tcell.KeyRight:
		uv.step(1)
	default:
		return ev
	}
	return nil
}

// step shows the window dir places on, and reads it at once. At the first
// and at the last window it does nothing.
func (uv *usageView) step(dir int) {
	uv.mu.Lock()
	i := 0
	for j, w := range usageWindows {
		if w.name == uv.win.name {
			i = j
		}
	}
	if i+dir < 0 || i+dir >= len(usageWindows) {
		uv.mu.Unlock()
		return
	}
	uv.win = usageWindows[i+dir]
	uv.mu.Unlock()
	uv.pic = nil
	select {
	case uv.wake <- struct{}{}:
	default:
	}
	uv.fill()
}
