package top

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	system "tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// The view of the usage: what the model calls of a path and below it spent,
// by model and by time. This file reads and sums; usageview.go draws. The
// screen and the rows as JSON are made of the same UsageRows.

// usageNow is the clock of the view of the usage, and usageLoc the zone whose
// days and hours the bars follow. A test sets both.
var (
	usageNow = time.Now
	usageLoc = func() *time.Location { return time.Local }
)

// usageWindow is how far back the view of the usage looks, and the time that
// one bar covers.
type usageWindow struct {
	// name is the word of --window, title the word of the title of the view.
	name, title string
	// step is the time of one bar, or 0 for a day of the local calendar, and
	// n is the count of bars, or 0 for each day since the first call.
	step time.Duration
	n    int
}

// usageWindows are the windows, from the shortest. Left and Right of the view
// step through them.
var usageWindows = []usageWindow{
	{"1h", "1 h", 5 * time.Minute, 12},
	{"24h", "24 h", time.Hour, 24},
	{"all", "all", 0, 0},
}

// defaultWindow is the index of the window that a view starts with.
const defaultWindow = 1

// maxDays is the most bars of the window all: the newest days. The calls of
// the older days count in the rows.
const maxDays = 366

// windowOf returns the window that --window names.
func windowOf(name string) (usageWindow, bool) {
	i := slices.IndexFunc(usageWindows, func(w usageWindow) bool { return w.name == name })
	if i < 0 {
		return usageWindow{}, false
	}
	return usageWindows[i], true
}

// starts returns the start of each bar, the oldest first, and the end of the
// newest, for the time now in loc. A bar of 5 minutes or of an hour starts at
// a multiple of that time on the clock of loc; a bar of a day starts at the
// local midnight, and the window all begins with the day of first, which is
// zero when no call is known. The bars of a window of a fixed step are
// counted in seconds, so a change to summer time gives a bar of the hour that
// the clock repeats or skips, not a bar of another length.
func (w usageWindow) starts(now, first time.Time, loc *time.Location) ([]time.Time, time.Time) {
	now = now.In(loc)
	if w.step > 0 {
		_, off := now.Zone()
		shift := time.Duration(off) * time.Second
		newest := now.Add(shift).Truncate(w.step).Add(-shift)
		starts := make([]time.Time, w.n)
		for i := range starts {
			starts[i] = newest.Add(-time.Duration(w.n-1-i) * w.step)
		}
		return starts, newest.Add(w.step)
	}
	y, m, d := now.Date()
	end := time.Date(y, m, d+1, 0, 0, 0, 0, loc)
	if first.IsZero() {
		return nil, end
	}
	fy, fm, fd := first.In(loc).Date()
	firstDay := time.Date(fy, fm, fd, 0, 0, 0, 0, loc)
	var starts []time.Time
	for k := 0; k < maxDays; k++ {
		start := time.Date(y, m, d-k, 0, 0, 0, 0, loc)
		starts = append(starts, start)
		if !start.After(firstDay) {
			break
		}
	}
	slices.Reverse(starts)
	return starts, end
}

// UsageRow is the model calls of one model in a window, summed over the paths:
// the counts of Usage, by their names.
type UsageRow struct {
	Model            string `json:"model"`
	Calls            int64  `json:"calls"`
	UncountedCalls   int64  `json:"uncounted_calls"`
	InputTokens      int64  `json:"input_tokens"`
	OutputTokens     int64  `json:"output_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
}

// input returns the whole input: what no cache held, what a cache gave and
// what was written to a cache.
func (r UsageRow) input() int64 {
	return plus(r.InputTokens, plus(r.CacheReadTokens, r.CacheWriteTokens))
}

// add adds the counts of o, which has the same model or is a total.
func (r *UsageRow) add(o UsageRow) {
	r.Calls = plus(r.Calls, o.Calls)
	r.UncountedCalls = plus(r.UncountedCalls, o.UncountedCalls)
	r.InputTokens = plus(r.InputTokens, o.InputTokens)
	r.OutputTokens = plus(r.OutputTokens, o.OutputTokens)
	r.CacheReadTokens = plus(r.CacheReadTokens, o.CacheReadTokens)
	r.CacheWriteTokens = plus(r.CacheWriteTokens, o.CacheWriteTokens)
}

// UsageBar is the calls of one time of a window and the output that they
// wrote.
type UsageBar struct {
	Start        string `json:"start"`
	Calls        int64  `json:"calls"`
	OutputTokens int64  `json:"output_tokens"`
}

// UsageRows is the first picture of the view of the usage as rows. Path is
// the path that was read, Since and Until are the instants of its window in
// RFC 3339, and Until is the first instant after it. Since is absent for the
// window all. RowsAfter is there when the read service dropped rows. The rows
// have the most output first, and the bars the oldest first.
type UsageRows struct {
	Path      string     `json:"path"`
	Since     string     `json:"since,omitempty"`
	Until     string     `json:"until"`
	RowsAfter string     `json:"rows_after,omitempty"`
	Rows      []UsageRow `json:"rows"`
	Bars      []UsageBar `json:"bars"`
}

// UsageOut is the object that "sealab view usage --json" prints.
type UsageOut struct {
	Usage UsageRows `json:"usage"`
}

// rowsOf sums the rows of Usage over the paths, one row for each model, the
// most output first and then by model.
func rowsOf(in []readapi.UsageRow) []UsageRow {
	by := map[string]*UsageRow{}
	for _, r := range in {
		sum, ok := by[r.Model]
		if !ok {
			sum = &UsageRow{Model: r.Model}
			by[r.Model] = sum
		}
		sum.add(UsageRow{Calls: r.Calls, UncountedCalls: r.UncountedCalls, InputTokens: r.InputTokens, OutputTokens: r.OutputTokens, CacheReadTokens: r.CacheReadTokens, CacheWriteTokens: r.CacheWriteTokens})
	}
	rows := make([]UsageRow, 0, len(by))
	for _, r := range by {
		rows = append(rows, *r)
	}
	slices.SortFunc(rows, func(a, b UsageRow) int {
		return cmp.Or(cmp.Compare(b.OutputTokens, a.OutputTokens), strings.Compare(a.Model, b.Model))
	})
	return rows
}

// usageTarget says what a view of the usage counts: the path that Usage
// takes, and the name that the title shows.
type usageTarget struct{ path, name string }

// usageTargetOf finds what v counts in the lists. The host, and at a task's
// socket the task, is the path "/". A realm or a task that the lists do not
// hold is not_found, and one that the view knows no path of is unavailable.
func (s *snapshot) usageTargetOf(v rex.View) (usageTarget, *Error) {
	if v.Kind == rex.Usage && v.ID == "" {
		if s.self != "" {
			return usageTarget{"/", "this task"}, nil
		}
		return usageTarget{"/", rex.Host}, nil
	}
	for _, l := range s.lines(nil) {
		var name string
		switch {
		case v.Kind == rex.Usage && l.kind == realmLine && l.id == v.ID:
			name = l.id
			for _, r := range s.realms {
				if r.ID == v.ID {
					name = r.Name
				}
			}
		case v.Kind == rex.UsageTask && l.kind == taskLine && l.name == v.ID:
			name = cmp.Or(l.label, l.name)
		default:
			continue
		}
		if l.path == "" {
			return usageTarget{}, &Error{"unavailable", "the view knows no path of " + v.ID + ": " + l.noPath}
		}
		return usageTarget{l.path, name}, nil
	}
	what := "realm"
	if v.Kind == rex.UsageTask {
		what = "task"
	}
	return usageTarget{}, &Error{"not_found", "no " + what + " " + v.ID}
}

// usageReader reads the picture of one target and window. It keeps the bars
// of the last read, so that the next read asks for the newest two.
type usageReader struct {
	c      *client
	reader string
	target usageTarget
	win    usageWindow
	loc    *time.Location
	// prev are the bars of the last read, and prevStarts their starts.
	prev       []UsageBar
	prevStarts []time.Time
}

// read reads the rows and the bars of the window at now. A read that fails
// returns the error and keeps the bars of the read before.
func (u *usageReader) read(ctx context.Context, now time.Time) (*UsageRows, error) {
	loc := u.loc
	starts, end := u.win.starts(now, time.Time{}, loc)
	in := readapi.UsageInput{Path: u.target.path, Until: end.UTC().Format(time.RFC3339)}
	pic := &UsageRows{Path: u.target.path, Until: in.Until}
	if u.win.step > 0 {
		in.Since = starts[0].UTC().Format(time.RFC3339)
		pic.Since = in.Since
	}
	rows, after, err := u.c.usage(ctx, u.reader, in)
	if err != nil {
		return nil, err
	}
	pic.Rows, pic.RowsAfter = rowsOf(rows), after
	if u.win.step == 0 {
		var first time.Time
		for _, r := range rows {
			if t, err := time.Parse(time.RFC3339Nano, r.First); err == nil && (first.IsZero() || t.Before(first)) {
				first = t
			}
		}
		starts, _ = u.win.starts(now, first, loc)
	}
	bars, after, err := u.bars(ctx, starts, end, after)
	if err != nil {
		return nil, err
	}
	pic.Bars, pic.RowsAfter = bars, after
	u.prev, u.prevStarts = bars, starts
	return pic, nil
}

// bars reads the bar of each start. When the starts but the newest two are
// those of the last read, the bars before them are kept.
func (u *usageReader) bars(ctx context.Context, starts []time.Time, end time.Time, after string) ([]UsageBar, string, error) {
	bars := make([]UsageBar, 0, len(starts))
	if keep := len(starts) - 2; keep > 0 && len(u.prev) == len(starts) && slices.EqualFunc(u.prevStarts[:keep], starts[:keep], time.Time.Equal) {
		bars = append(bars, u.prev[:keep]...)
	}
	for i := len(bars); i < len(starts); i++ {
		until := end
		if i+1 < len(starts) {
			until = starts[i+1]
		}
		in := readapi.UsageInput{Path: u.target.path, Since: starts[i].UTC().Format(time.RFC3339), Until: until.UTC().Format(time.RFC3339)}
		rows, rowsAfter, err := u.c.usage(ctx, u.reader, in)
		if err != nil {
			return nil, "", err
		}
		after = later(after, rowsAfter)
		bar := UsageBar{Start: in.Since}
		for _, r := range rowsOf(rows) {
			bar.Calls = plus(bar.Calls, r.Calls)
			bar.OutputTokens = plus(bar.OutputTokens, r.OutputTokens)
		}
		bars = append(bars, bar)
	}
	return bars, after, nil
}

// ReadUsage reads the first picture of the view of the usage v once, as rows:
// v is a realm or the host (Usage), or a task (UsageTask), with the window of
// v.Window, or 24 hours. A read that fails gives an error with a code.
func ReadUsage(ctx context.Context, socket string, v rex.View) (*UsageOut, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	win, ok := windowOf(cmp.Or(v.Window, usageWindows[defaultWindow].name))
	if !ok {
		return nil, &Error{"invalid_argument", "the window is not 1h, 24h or all"}
	}
	c := newClient(socket)
	snap, err := c.lists(ctx, usageNow())
	if err != nil {
		return nil, failed(err)
	}
	if snap.reader == "" {
		return nil, &Error{"unavailable", "no service " + system.TelemetryReadName + " of the protocol " + readapi.Protocol + " answers at the socket"}
	}
	target, terr := snap.usageTargetOf(v)
	if terr != nil {
		return nil, terr
	}
	pic, err := (&usageReader{c: c, reader: snap.reader, target: target, win: win, loc: usageLoc()}).read(ctx, usageNow())
	if err != nil {
		return nil, failed(err)
	}
	return &UsageOut{Usage: *pic}, nil
}
