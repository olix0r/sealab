package top

import (
	"cmp"
	"context"
	"math/bits"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"

	"tangled.org/olix0r.net/sealab/internal/rex"
)

// usageHead names the columns of the rows of the view of the usage, and the
// view drops CACHED first and then CALLS on a narrow pane.
var usageHead = [5]string{"MODEL", "CALLS", "IN", "CACHED", "OUT"}

// usageGap is the space between two columns.
const usageGap = 2

const (
	// maxWideModel is the most cells of the name of a model where the pane has
	// room beside the other columns. With no such room it is maxModel.
	maxWideModel = 40
	// shareHead names the column of the part of the output that a model wrote,
	// and minMeter is the fewest cells of its bar: with fewer the column goes.
	shareHead = "SHARE"
	minMeter  = 10
	// maxSlot is the most cells of one bar of time with the space beside it.
	maxSlot = 10
)

// scaled returns units times n / whole, rounded down, for n from 0 to whole.
// The product of two counts can pass 64 bits, so it divides in 128.
func scaled(n, whole int64, units uint64) uint64 {
	if whole <= 0 {
		return 0
	}
	hi, lo := bits.Mul64(uint64(min(max(n, 0), whole)), units)
	q, _ := bits.Div64(hi, lo, uint64(whole))
	return q
}

// noCalls is what the view says of a window with no call.
const noCalls = "no model calls in this window"

// cachedOf writes the part of the input that a cache gave, in whole percent
// rounded down, or "-" when the input is 0.
func cachedOf(r UsageRow) string {
	whole := r.input()
	if whole <= 0 {
		return "-"
	}
	return strconv.FormatUint(scaled(r.CacheReadTokens, whole, 100), 10) + "%"
}

// modelName writes the name of a model as the column MODEL of the tree does.
func modelName(model string) string {
	if model == "" {
		return "-"
	}
	return modelsOf(sums{models: map[string]struct{}{model: {}}})
}

// usageRun is a style for the cells of a line from the cell from up to the
// cell to, and a cell that no run holds has the text color.
type usageRun struct {
	from, to int
	style    tcell.Style
}

// usageLines draws the picture p for a pane of w cells and h rows, as the
// rows of text of the inside of the pane, and the runs of each. The rows come
// first and the bars after them, so a low pane drops the bars before it drops
// a model. The clock of loc names the times of the bars. A line is never
// wider than w, and each text that a sender wrote is bounded.
func usageLines(p *UsageRows, win usageWindow, w, h int, loc *time.Location) ([]string, [][]usageRun) {
	if w < 1 || h < 1 {
		return nil, nil
	}
	var calls int64
	for _, b := range p.Bars {
		calls = plus(calls, b.Calls)
	}
	if len(p.Rows) == 0 && calls == 0 {
		return []string{bound(noCalls, w)}, nil
	}
	lines, runs := usageLayout(p.Rows, w, h)
	if room := h - len(lines); room >= 3 {
		bars := usageBars(p.Bars, win, w, room, loc)
		for i, l := range bars {
			// What the bars count and the times are to look up. The bars of
			// time count all models together: the text color.
			var quiet []usageRun
			if i == 0 || i == len(bars)-1 {
				quiet = []usageRun{{0, uniseg.StringWidth(l), styleOf(roleQuiet)}}
			}
			runs = append(runs, quiet)
		}
		lines = append(lines, bars...)
	}
	return lines, runs
}

// modelRanks returns the rank of each row by output, the most first, with the
// first of two equal rows first: the color of a model follows it.
func modelRanks(rows []UsageRow) []int {
	order := make([]int, len(rows))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(rows[b].OutputTokens, rows[a].OutputTokens) })
	ranks := make([]int, len(rows))
	for rank, i := range order {
		ranks[i] = rank
	}
	return ranks
}

// usageTable draws the head, the rows and TOTAL. When the pane is too low
// for all of them, the models with the least output go, and TOTAL stays. The
// room at the right of the numbers shows the part of the output that each
// model wrote, when there is more than one model.
func usageTable(rows []UsageRow, w, h int) []string {
	lines, _ := usageLayout(rows, w, h)
	return lines
}

// usageLayout is usageTable with the runs of each line: the head is quiet, a
// model has its color in its name and in its share, TOTAL is strong, and a
// zero and the "-" of an empty cell are quiet.
func usageLayout(rows []UsageRow, w, h int) ([]string, [][]usageRun) {
	ranks := modelRanks(rows)
	shown := rows
	var total *UsageRow
	var out int64
	if len(rows) > 1 {
		total = &UsageRow{Model: "TOTAL"}
		for _, r := range rows {
			total.add(r)
		}
		out = total.OutputTokens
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
	// The columns stay in this order of dropping: CACHED, then CALLS. A long
	// name drops no column: it takes more than maxModel cells only of the room
	// that the columns leave.
	var widths [5]int
	for _, row := range cells {
		for j, c := range row {
			widths[j] = max(widths[j], uniseg.StringWidth(c))
		}
	}
	name := widths[0]
	widths[0] = min(name, maxModel)
	use := []int{0, 1, 2, 3, 4}
	for _, drop := range []int{3, 1} {
		if usageWidth(use, widths) <= w {
			break
		}
		use = remove(use, drop)
	}
	// What is left after the columns goes to SHARE first, and then to a long
	// name. With too little left, the name is cut last.
	share := 2*usageGap + len(shareHead) + minMeter
	if out <= 0 || w-usageWidth(use, widths) < share {
		share = 0
	}
	widths[0] = max(min(name, w-share-(usageWidth(use, widths)-widths[0])), 1)
	meter := 0
	if share > 0 {
		meter = w - usageWidth(use, widths) - share + minMeter
	}
	var lines []string
	var runs [][]usageRun
	for i, row := range cells {
		var b strings.Builder
		var line []usageRun
		// put writes text in style, and a style of the text color is no run.
		put := func(text string, style tcell.Style) {
			from := uniseg.StringWidth(b.String())
			b.WriteString(text)
			if style != textStyle {
				line = append(line, usageRun{from, from + uniseg.StringWidth(text), style})
			}
		}
		for k, j := range use {
			if k > 0 {
				put(strings.Repeat(" ", usageGap), textStyle)
			}
			c := row[j]
			style := textStyle
			switch {
			case i == 0:
				style = styleOf(roleQuiet)
			case j == 0 && i <= len(shown):
				style = modelStyle(ranks[i-1])
			case j == 0:
				style = styleOf(roleStrong)
			case quietText(c):
				style = styleOf(roleQuiet)
			}
			if j == 0 {
				c = bound(c, widths[0])
				put(c+strings.Repeat(" ", max(widths[0]-uniseg.StringWidth(c), 0)), style)
				continue
			}
			put(strings.Repeat(" ", widths[j]-uniseg.StringWidth(c))+c, style)
		}
		switch gap := strings.Repeat(" ", usageGap); {
		case meter == 0:
		case i == 0:
			put(gap+shareHead, styleOf(roleQuiet))
		case i <= len(shown):
			n := shown[i-1].OutputTokens
			pct := strconv.FormatUint(scaled(n, out, 100), 10) + "%"
			put(gap, textStyle)
			put(strings.Repeat(" ", len(shareHead)-len(pct))+pct+gap+meterOf(scaled(n, out, uint64(meter*8))), modelStyle(ranks[i-1]))
		}
		lines = append(lines, bound(strings.TrimRight(b.String(), " "), w))
		runs = append(runs, line)
	}
	return lines, runs
}

// meterOf draws a bar that lies, of so many eighths of a cell.
func meterOf(eighths uint64) string {
	s := strings.Repeat("█", int(eighths/8))
	if part := eighths % 8; part > 0 {
		s += string([]rune("▏▎▍▌▋▊▉")[part-1])
	}
	return s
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

// usageCells are the cells of one row. The name is cut to maxWideModel cells.
func usageCells(name string, r UsageRow) []string {
	return []string{cut(oneLine(name), maxWideModel), count(r.Calls), count(r.input()), cachedOf(r), count(r.OutputTokens)}
}

// usageLevels are the eighths of a cell of a bar, from the lowest.
var usageLevels = []rune("▁▂▃▄▅▆▇█")

// usageBars draws the bars in rows rows and w cells: what they count and the
// highest first, then the bars, and the times below them. Each bar is as wide
// as the pane lets them all be, up to a bound, with a space at its right where
// it has 2 cells or more. The oldest bars go when they do not fit.
func usageBars(bars []UsageBar, win usageWindow, w, rows int, loc *time.Location) []string {
	if len(bars) > w {
		bars = bars[len(bars)-w:]
	}
	slot := min(max(w/max(len(bars), 1), 1), maxSlot)
	cells := max(slot-1, 1)
	var top int64
	for _, b := range bars {
		if b.Calls > 0 {
			top = max(top, b.OutputTokens)
		}
	}
	height := rows - 2
	eighths := make([]uint64, len(bars))
	for i, b := range bars {
		if b.Calls > 0 {
			eighths[i] = max(scaled(b.OutputTokens, top, uint64(height*8)), 1)
		}
	}
	by := map[string]string{"1h": "5 min", "24h": "hour", "all": "day"}[win.name]
	lines := append(make([]string, 0, rows), bound("OUT by "+by+", highest "+count(top), w))
	for r := height - 1; r >= 0; r-- {
		var b strings.Builder
		for _, e := range eighths {
			level := " "
			if fill := int64(e) - int64(r)*8; fill > 0 {
				level = string(usageLevels[min(fill, 8)-1])
			}
			b.WriteString(strings.Repeat(level, cells) + strings.Repeat(" ", slot-cells))
		}
		lines = append(lines, strings.TrimRight(b.String(), " "))
	}
	return append(lines, usageTimes(bars, win, loc, slot, w))
}

// usageTimes writes the times of the bars, in local time, each under the left
// edge of its bar of slot cells: the time of the newest bar, and then each one
// that has a space after it. The newest alone moves left when it would pass w
// cells, so that the others stay under their bars.
func usageTimes(bars []UsageBar, win usageWindow, loc *time.Location, slot, w int) string {
	layout := map[string]string{"1h": "15:04", "24h": "15", "all": "01-02"}[win.name]
	row := []rune(strings.Repeat(" ", max(w, 0)))
	next := w + 1
	for i := len(bars) - 1; i >= 0; i-- {
		start := i * slot
		if i == len(bars)-1 {
			start = min(start, w-len(layout))
		}
		t, err := time.Parse(time.RFC3339, bars[i].Start)
		if start < 0 || start+len(layout) >= next || err != nil {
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
	lines, runs := b.uv.lines(w, h)
	for i, l := range lines {
		col := 0
		for rest, state := l, -1; rest != ""; {
			var c string
			var cw int
			c, rest, cw, state = uniseg.FirstGraphemeClusterInString(rest, state)
			runes := []rune(c)
			style := textStyle
			if i < len(runs) {
				for _, r := range runs[i] {
					if col >= r.from && col < r.to {
						style = r.style
					}
				}
			}
			screen.SetContent(x+col, y+i, runes[0], runes[1:], style)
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
	pic        *UsageRows
	name       string
	err        string
	noReader   bool
	note       string
	noteFailed bool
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

// lines returns the rows of text of the inside of the pane, and the runs of
// each.
func (uv *usageView) lines(w, h int) ([]string, [][]usageRun) {
	if uv.pic == nil {
		return nil, nil
	}
	return usageLines(uv.pic, uv.window(), w, h, uv.loc)
}

// fill writes the title and the line of status: the keys and the count of
// the calls, or what takes the line.
func (uv *usageView) fill() {
	win := uv.window()
	uv.body.SetTitle(strongTitle(" usage  " + cell(uv.name, maxWhere) + "  " + win.title + " "))
	fact, warn := "", false
	switch {
	case uv.noReader:
		fact, warn = "no read service", true
	case uv.pic != nil:
		fact = uv.pic.fact(uv.now(), uv.loc)
		// The store dropped rows: the counts are whole since a time.
		warn = uv.pic.RowsAfter != ""
	}
	uv.status.set(usageKeys(uv.leave != nil), fact, takesOf(uv.note, uv.err))
	uv.status.warn = warn
	uv.status.failed = uv.noteFailed && uv.note != ""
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
	uv.noteFailed = false
	uv.fill()
}

// fail shows text in the line of status as a failure.
func (uv *usageView) fail(text string) {
	uv.note, uv.noteFailed = text, true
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
