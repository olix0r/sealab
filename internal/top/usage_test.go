package top

import (
	"context"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"

	_ "time/tzdata"
)

// zone returns a zone of the database that the test binary holds.
func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// clockAt sets the clock of the view of the usage and the zone of the bars until
// the end of the test.
// It returns the function that sets the time again.
func clockAt(t *testing.T, now time.Time, loc *time.Location) func(time.Time) {
	t.Helper()
	var at atomic.Pointer[time.Time]
	at.Store(&now)
	oldNow, oldLoc := usageNow, usageLoc
	usageNow, usageLoc = func() time.Time { return *at.Load() }, func() *time.Location { return loc }
	t.Cleanup(func() { usageNow, usageLoc = oldNow, oldLoc })
	return func(n time.Time) { at.Store(&n) }
}

// call is one model call of a store of the tests.
type call struct {
	at              time.Time
	path, model     string
	in, out, cr, cw int64
	uncounted       bool
}

// store answers Usage as the read service does: the calls from since up to
// until, below path, one row for each path and model in that order, in parts
// of page rows.
type store struct {
	mu    sync.Mutex
	calls []call
	page  int
	after string
}

func (s *store) answer(in readapi.UsageInput) readapi.UsageOutput {
	s.mu.Lock()
	defer s.mu.Unlock()
	var since, until time.Time
	if in.Since != "" {
		since, _ = time.Parse(time.RFC3339, in.Since)
	}
	if in.Until != "" {
		until, _ = time.Parse(time.RFC3339, in.Until)
	}
	path := strings.TrimSuffix(in.Path, "/")
	var rows []readapi.UsageRow
	at := func(p, m string) int {
		for i, r := range rows {
			if r.Path == p && r.Model == m {
				return i
			}
		}
		rows = append(rows, readapi.UsageRow{Path: p, Model: m})
		return len(rows) - 1
	}
	for _, c := range s.calls {
		if !since.IsZero() && c.at.Before(since) || !until.IsZero() && !c.at.Before(until) {
			continue
		}
		if path != "" && c.path != path && !strings.HasPrefix(c.path, path+"/") {
			continue
		}
		r := &rows[at(strings.TrimPrefix(c.path, path), c.model)]
		r.Calls++
		r.InputTokens += c.in
		r.OutputTokens += c.out
		r.CacheReadTokens += c.cr
		r.CacheWriteTokens += c.cw
		stamp := c.at.UTC().Format(time.RFC3339)
		if r.First == "" || stamp < r.First {
			r.First = stamp
		}
		if stamp > r.Last {
			r.Last = stamp
		}
	}
	from := 0
	if in.After != "" {
		from, _ = strconv.Atoi(in.After)
	}
	out := readapi.UsageOutput{Rows: []readapi.UsageRow{}, Cursor: "c", RowsAfter: s.after}
	rows = rows[min(from, len(rows)):]
	if s.page > 0 && len(rows) > s.page {
		out.More = strconv.Itoa(from + s.page)
		rows = rows[:s.page]
	}
	out.Rows = append(out.Rows, rows...)
	return out
}

// usageHost serves the store on a host with the read service and two
// realms with tasks.
func usageHost(st *store) *host {
	return &host{read: "sealab.telemetry.read", realms: twoRealms, tasks: fourTasks, usageBy: st.answer}
}

var usageNoon = time.Date(2026, 12, 15, 14, 7, 30, 0, time.UTC)

// threeModels are the calls of three models over two paths, in the last
// three hours.
func threeModels() *store {
	t := func(ago time.Duration) time.Time { return usageNoon.Add(-ago) }
	return &store{calls: []call{
		{t(10 * time.Minute), "/rrrr0001/tttt0001", "claude-sonnet-5-5", 100, 1500, 4000, 400, false},
		{t(20 * time.Minute), "/rrrr0001/tttt0002", "claude-sonnet-5-5", 300, 500, 6000, 200, false},
		{t(70 * time.Minute), "/rrrr0001/tttt0001", "claude-opus-5-5", 50, 2000, 1000, 50, false},
		{t(80 * time.Minute), "/rrrr0001/tttt0002", "claude-opus-5-5", 50, 1000, 1000, 50, false},
		{t(3 * time.Hour), "/rrrr0001/tttt0002", "/models/qwen.gguf", 20, 10, 0, 0, false},
	}}
}

// The windows start at the clock of the zone: 5 minutes, hours and days, the
// newest at the end, over a change of the hour and of the day.
func TestTheWindowsStartAtTheLocalClock(t *testing.T) {
	utc := time.UTC
	w1, _ := windowOf("1h")
	starts, end := w1.starts(time.Date(2026, 12, 15, 14, 7, 30, 0, utc), time.Time{}, utc)
	if len(starts) != 12 || starts[0].Format("15:04") != "13:10" || starts[11].Format("15:04") != "14:05" || end.Format("15:04") != "14:10" {
		t.Errorf("1h: %v to %v", starts, end)
	}
	// The change of the hour: a bar of 5 minutes at 00:02 reaches back across midnight.
	starts, _ = w1.starts(time.Date(2026, 12, 16, 0, 2, 0, 0, utc), time.Time{}, utc)
	if starts[0].Format("01-02 15:04") != "12-15 23:05" || starts[11].Format("01-02 15:04") != "12-16 00:00" {
		t.Errorf("1h over midnight: %v", starts)
	}
	w24, _ := windowOf("24h")
	starts, end = w24.starts(time.Date(2026, 12, 16, 0, 30, 0, 0, utc), time.Time{}, utc)
	if len(starts) != 24 || starts[0].Format("01-02 15:04") != "12-15 01:00" || starts[23].Format("01-02 15:04") != "12-16 00:00" || end.Format("15:04") != "01:00" {
		t.Errorf("24h over midnight: %v to %v", starts, end)
	}
	// A zone of a half hour starts its hours at its own clock.
	kolkata := zone(t, "Asia/Kolkata")
	starts, _ = w24.starts(time.Date(2026, 12, 15, 14, 7, 0, 0, utc), time.Time{}, kolkata)
	if got := starts[23].In(utc).Format("15:04"); got != "13:30" {
		t.Errorf("the newest hour in Kolkata starts at %s UTC, want 13:30", got)
	}
	// The window all has a bar for each day since the first call.
	wall, _ := windowOf("all")
	starts, end = wall.starts(time.Date(2026, 12, 16, 1, 0, 0, 0, utc), time.Date(2026, 12, 13, 22, 0, 0, 0, utc), utc)
	if len(starts) != 4 || starts[0].Format("01-02") != "12-13" || end.Format("01-02 15:04") != "12-17 00:00" {
		t.Errorf("all: %v to %v", starts, end)
	}
	if starts, _ = wall.starts(usageNoon, time.Time{}, utc); len(starts) != 0 {
		t.Errorf("all with no call has %d bars", len(starts))
	}
}

// A zone that changes to summer time in the window has bars of an hour on the
// clock, and days of 23 and of 25 hours.
func TestTheWindowsOverAChangeToSummerTime(t *testing.T) {
	ny := zone(t, "America/New_York")
	w24, _ := windowOf("24h")
	// 2026-03-08 02:00 EST does not exist: the clock goes from 01:59 to 03:00.
	starts, _ := w24.starts(time.Date(2026, 3, 8, 12, 30, 0, 0, ny), time.Time{}, ny)
	var hours []string
	for _, s := range starts {
		hours = append(hours, s.In(ny).Format("15"))
	}
	if got := strings.Join(hours, " "); !strings.Contains(got, "00 01 03 04") || len(starts) != 24 {
		t.Errorf("the hours of the day of the change: %s", got)
	}
	for i := 1; i < len(starts); i++ {
		if d := starts[i].Sub(starts[i-1]); d != time.Hour {
			t.Errorf("hours %d and %d are %v apart", i-1, i, d)
		}
	}
	wall, _ := windowOf("all")
	starts, _ = wall.starts(time.Date(2026, 3, 9, 8, 0, 0, 0, ny), time.Date(2026, 3, 7, 9, 0, 0, 0, ny), ny)
	if len(starts) != 3 || starts[1].Sub(starts[0]) != 24*time.Hour || starts[2].Sub(starts[1]) != 23*time.Hour {
		t.Errorf("the days over the change to summer time: %v", starts)
	}
	// The change back: a day of 25 hours, and the hour 01 twice.
	starts, _ = w24.starts(time.Date(2026, 11, 1, 12, 30, 0, 0, ny), time.Time{}, ny)
	hours = nil
	for _, s := range starts {
		hours = append(hours, s.In(ny).Format("15"))
	}
	if got := strings.Join(hours, " "); !strings.Contains(got, "01 01 02") {
		t.Errorf("the hours of the day of the change back: %s", got)
	}
	starts, _ = wall.starts(time.Date(2026, 11, 2, 8, 0, 0, 0, ny), time.Date(2026, 10, 31, 9, 0, 0, 0, ny), ny)
	if len(starts) != 3 || starts[2].Sub(starts[1]) != 25*time.Hour {
		t.Errorf("the days over the change back: %v", starts)
	}
}

// The rows are the sums over the paths, the most output first; the bars have
// one entry for each time, the oldest first, and a time with no call has 0.
func TestTheRowsAndTheBarsOfAWindow(t *testing.T) {
	clockAt(t, usageNoon, time.UTC)
	h := usageHost(threeModels())
	out, err := ReadUsage(context.Background(), serveHost(t, h), rex.View{Kind: rex.Usage, ID: "rrrr0001"})
	if err != nil {
		t.Fatal(err)
	}
	u := out.Usage
	if u.Path != "/rrrr0001" || u.Since != "2026-12-14T15:00:00Z" || u.Until != "2026-12-15T15:00:00Z" {
		t.Errorf("path %q since %q until %q", u.Path, u.Since, u.Until)
	}
	want := []UsageRow{
		{Model: "claude-opus-5-5", Calls: 2, InputTokens: 100, OutputTokens: 3000, CacheReadTokens: 2000, CacheWriteTokens: 100},
		{Model: "claude-sonnet-5-5", Calls: 2, InputTokens: 400, OutputTokens: 2000, CacheReadTokens: 10000, CacheWriteTokens: 600},
		{Model: "/models/qwen.gguf", Calls: 1, InputTokens: 20, OutputTokens: 10},
	}
	if len(u.Rows) != 3 || u.Rows[0] != want[0] || u.Rows[1] != want[1] || u.Rows[2] != want[2] {
		t.Errorf("rows\n%+v\nwant\n%+v", u.Rows, want)
	}
	if len(u.Bars) != 24 || u.Bars[0].Start != "2026-12-14T15:00:00Z" || u.Bars[23].Start != "2026-12-15T14:00:00Z" {
		t.Fatalf("bars %+v", u.Bars)
	}
	// The clock is 14:07, so the calls of 13:57 and of 13:47 are of the bar of 13:00.
	if b := u.Bars[22]; b.Calls != 2 || b.OutputTokens != 2000 {
		t.Errorf("the bar of 13:00 is %+v", b)
	}
	if b := u.Bars[23]; b.Calls != 0 || b.OutputTokens != 0 {
		t.Errorf("the bar of 14:00 is %+v", b)
	}
	var calls int64
	for _, b := range u.Bars {
		calls += b.Calls
	}
	if calls != 5 {
		t.Errorf("the bars hold %d calls, and the rows 5", calls)
	}
	// The members of the object are the ones that the spec lists.
	b, _ := json.Marshal(out)
	for _, m := range []string{`{"usage":{"path":"/rrrr0001","since":"`, `"until":"`, `"rows":[{"model":"claude-opus-5-5","calls":2,"uncounted_calls":0,"input_tokens":100,"output_tokens":3000,"cache_read_tokens":2000,"cache_write_tokens":100}`, `"bars":[{"start":"2026-12-14T15:00:00Z","calls":0,"output_tokens":0}`} {
		if !strings.Contains(string(b), m) {
			t.Errorf("the JSON lacks %s:\n%s", m, b)
		}
	}
	if strings.Contains(string(b), "rows_after") {
		t.Errorf("rows_after is there with no dropped row:\n%s", b)
	}
}

// The window all has no since, and a bar for each day since the first call.
func TestTheWindowAllHasNoSince(t *testing.T) {
	clockAt(t, usageNoon, time.UTC)
	st := threeModels()
	st.calls = append(st.calls, call{at: usageNoon.Add(-50 * time.Hour), path: "/rrrr0001/tttt0001", model: "old", out: 7})
	out, err := ReadUsage(context.Background(), serveHost(t, usageHost(st)), rex.View{Kind: rex.Usage, Window: "all"})
	if err != nil {
		t.Fatal(err)
	}
	u := out.Usage
	if u.Path != "/" || u.Since != "" || u.Until != "2026-12-16T00:00:00Z" || len(u.Bars) != 3 || u.Bars[0].Start != "2026-12-13T00:00:00Z" || u.Bars[0].Calls != 1 || u.Bars[2].Calls != 5 {
		t.Errorf("%+v", u)
	}
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), `"since"`) {
		t.Errorf("all has a since: %s", b)
	}
}

// An answer in two parts is summed, the latest rows_after shows, a count at
// the greatest integer stays there, and a model with no name has a row.
func TestAnswersInPartsAndCountsAtTheGreatestInteger(t *testing.T) {
	clockAt(t, usageNoon, time.UTC)
	st := threeModels()
	st.page, st.after = 1, "2026-12-15T09:00:00Z"
	st.calls = append(st.calls,
		call{at: usageNoon.Add(-5 * time.Minute), path: "/rrrr0001/tttt0001", model: "", out: math.MaxInt64 - 5},
		call{at: usageNoon.Add(-4 * time.Minute), path: "/rrrr0001/tttt0002", model: "", out: math.MaxInt64 - 5})
	out, err := ReadUsage(context.Background(), serveHost(t, usageHost(st)), rex.View{Kind: rex.Usage, ID: "rrrr0001"})
	if err != nil {
		t.Fatal(err)
	}
	u := out.Usage
	if u.RowsAfter != "2026-12-15T09:00:00Z" {
		t.Errorf("rows_after is %q", u.RowsAfter)
	}
	if len(u.Rows) != 4 || u.Rows[0].Model != "" || u.Rows[0].OutputTokens != math.MaxInt64 || u.Rows[0].Calls != 2 {
		t.Errorf("rows %+v", u.Rows)
	}
	if b := u.Bars[23]; b.Calls != 2 || b.OutputTokens != math.MaxInt64 {
		t.Errorf("the newest bar is %+v", b)
	}
}

// A realm or a task that the lists do not hold is not_found; a socket with no
// read service is unavailable.
func TestTheRowsRefuseWhatDoesNotExist(t *testing.T) {
	clockAt(t, usageNoon, time.UTC)
	socket := serveHost(t, usageHost(&store{}))
	for _, v := range []rex.View{{Kind: rex.Usage, ID: "zzzz0001"}, {Kind: rex.UsageTask, ID: "rrrr0001"}} {
		_, err := ReadUsage(context.Background(), socket, v)
		var e *Error
		if !asError(err, &e) || e.Code != "not_found" {
			t.Errorf("%+v: %v", v, err)
		}
	}
	h := usageHost(&store{})
	h.read = ""
	_, err := ReadUsage(context.Background(), serveHost(t, h), rex.View{Kind: rex.Usage})
	var e *Error
	if !asError(err, &e) || e.Code != "unavailable" {
		t.Errorf("no read service: %v", err)
	}
}

func asError(err error, e **Error) bool {
	x, ok := err.(*Error)
	*e = x
	return ok
}

// usageScreen runs the view of the usage of v on a screen of w by h, with the
// clock set.
func usageScreen(t *testing.T, h *host, v rex.View, w, rows int, opts ...Option) (tcell.SimulationScreen, <-chan error) {
	t.Helper()
	clockAt(t, usageNoon, time.UTC)
	return sizedView(t, serveHost(t, h), v, w, rows, opts...)
}

// quickPolls makes the views that start after it read each 30 ms.
func quickPolls(t *testing.T) {
	t.Helper()
	old := pollEvery
	pollEvery = 30 * time.Millisecond
	t.Cleanup(func() { pollEvery = old })
}

// inputs returns the inputs of Usage that the host got.
func (h *host) inputs() []readapi.UsageInput {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]readapi.UsageInput(nil), h.usageIn...)
}

// The picture of three models over two paths: the rows, TOTAL, the bars and
// the times, at 110 cells.
func TestThePictureOfThreeModelsAt110Cells(t *testing.T) {
	sim, _ := usageScreen(t, usageHost(threeModels()), rex.View{Kind: rex.Usage, ID: "rrrr0001"}, 110, 30)
	wait(t, sim, "TOTAL")
	rows := text(sim)
	for i, want := range []string{
		"usage  team  24 h",
		"MODEL",
		"claude-opus-5-5",
		"claude-sonnet-5-5",
		"qwen.gguf",
		"TOTAL",
	} {
		_ = i
		found := false
		for _, l := range rows {
			found = found || strings.Contains(l, want)
		}
		if !found {
			t.Errorf("the screen lacks %q:\n%s", want, strings.Join(rows, "\n"))
		}
	}
	wantRow := func(name string, cols ...string) {
		t.Helper()
		l := wait(t, sim, name)
		if !inOrder(l, cols) {
			t.Errorf("the row of %s is %q, want %q in it", name, l, cols)
		}
	}
	wait(t, sim, "MODEL", "CALLS", "IN", "CACHED", "OUT")
	wantRow("claude-opus-5-5", "2", "2200", "90%", "3000")
	wantRow("claude-sonnet-5-5", "2", "11.0k", "90%", "2000")
	wantRow("qwen.gguf", "1", "20", "0%", "10")
	wantRow("TOTAL", "5", "13.2k", "90%", "5010")
	wait(t, sim, "OUT by hour")
	wait(t, sim, "█")
	wait(t, sim, "5 calls")
	if r := rowOf(t, sim, "claude-opus-5-5"); r >= rowOf(t, sim, "claude-sonnet-5-5") || rowOf(t, sim, "claude-sonnet-5-5") >= rowOf(t, sim, "qwen.gguf") || rowOf(t, sim, "qwen.gguf") >= rowOf(t, sim, "TOTAL") {
		t.Errorf("the rows are not in the order of the output: %d", r)
	}
	wantBar(t, sim, 110, "q Quit  ←→ Window", "5 calls")
}

// The columns go with the width: CACHED first, then CALLS, and the name of the
// model is cut last.
func TestTheColumnsGoWithTheWidth(t *testing.T) {
	for _, c := range []struct {
		width         int
		head, cutName string
		missing       []string
	}{
		{110, "MODEL              CALLS     IN  CACHED   OUT", "claude-sonnet-5-5", nil},
		{60, "MODEL              CALLS     IN  CACHED   OUT", "claude-sonnet-5-5", nil},
		{40, "MODEL              CALLS     IN   OUT", "claude-sonnet-5-5", []string{"CACHED"}},
		{30, "MODEL               IN   OUT", "claude-sonnet-…", []string{"CACHED", "CALLS"}},
		{20, "MODEL     IN   OUT", "clau…", []string{"CACHED", "CALLS"}},
	} {
		t.Run(strconv.Itoa(c.width), func(t *testing.T) {
			sim, _ := usageScreen(t, usageHost(threeModels()), rex.View{Kind: rex.Usage, ID: "rrrr0001"}, c.width, 30)
			wait(t, sim, c.head)
			wait(t, sim, c.cutName)
			for _, m := range c.missing {
				screenLacks(t, sim, m)
			}
			for _, l := range text(sim) {
				if strings.Contains(l, "TOTAL") && !strings.Contains(l, "13.2k") {
					t.Errorf("the line of TOTAL lacks the input: %q", l)
				}
			}
		})
	}
}

// The bars of 5 minutes, of an hour and of a day have the times below them in
// local time, and the oldest bars go from a narrow pane.
func TestTheTimesBelowTheBars(t *testing.T) {
	zone := time.FixedZone("plus2", 2*3600)
	clockAt(t, usageNoon, zone)
	sim, _ := sizedView(t, serveHost(t, usageHost(threeModels())), rex.View{Kind: rex.Usage, ID: "rrrr0001", Window: "1h"}, 110, 30)
	// 14:07 UTC is 16:07 in the zone: the bars are 15:10 to 16:05.
	wait(t, sim, "OUT by 5 min")
	wait(t, sim, "15:10    15:15", "16:00    16:05")
	wait(t, sim, "usage  team  1 h")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "usage  team  24 h")
	wait(t, sim, "OUT by hour")
	wait(t, sim, "17  18  19  20  21  22  23  00  01")
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "usage  team  all")
	wait(t, sim, "OUT by day")
	wait(t, sim, "12-15")
	// Left and Right stop at the ends.
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "usage  team  all")
	key(sim, tcell.KeyLeft, 0)
	key(sim, tcell.KeyLeft, 0)
	key(sim, tcell.KeyLeft, 0)
	wait(t, sim, "usage  team  1 h")
}

// The highest bar fills the height, a time with a call has at least the
// lowest bar, and a time with no call has none.
func TestTheBarsFillTheHeightAndKeepTheLowest(t *testing.T) {
	bars := []UsageBar{{Start: "2026-12-15T10:00:00Z"}, {Start: "2026-12-15T11:00:00Z", Calls: 1, OutputTokens: 1}, {Start: "2026-12-15T12:00:00Z", Calls: 3, OutputTokens: 1000}, {Start: "2026-12-15T13:00:00Z", Calls: 1, OutputTokens: 0}}
	w24, _ := windowOf("24h")
	got := usageBars(bars, w24, 16, 6, time.UTC)
	want := []string{"OUT by hour, hi…", "        ███", "        ███", "        ███", "    ▁▁▁ ███ ▁▁▁", "10  11  12  13"}
	if len(got) != len(want) {
		t.Fatalf("%d rows, want %d: %q", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("row %d is %q, want %q", i, got[i], want[i])
		}
	}
}

// A model that holds an escape character, a newline and a style tag shows as
// text on one line; a model with no name has a row.
func TestTheNameOfAModelIsTextOnOneLine(t *testing.T) {
	st := threeModels()
	st.calls = append(st.calls,
		call{at: usageNoon.Add(-time.Minute), path: "/rrrr0001/tttt0001", model: "bad\x1b[2J\n[red]x\x1b[0m", out: 9000},
		call{at: usageNoon.Add(-time.Minute), path: "/rrrr0001/tttt0001", model: "", out: 5})
	st.calls[len(st.calls)-2].model = "bad\x1b[2J\n[red]x"
	sim, _ := usageScreen(t, usageHost(st), rex.View{Kind: rex.Usage, ID: "rrrr0001"}, 110, 30)
	wait(t, sim, "bad?[2J?[red]x")
	for _, l := range text(sim) {
		if strings.ContainsAny(l, "\x1b") {
			t.Errorf("an escape reached the screen: %q", l)
		}
	}
	wait(t, sim, "-", "1", "5")
}

// A read that fails keeps the picture and says so in the line of status, and
// the next read that works heals it.
func TestAFailedReadKeepsThePictureAndHeals(t *testing.T) {
	quickPolls(t)
	h := usageHost(threeModels())
	sim, _ := usageScreen(t, h, rex.View{Kind: rex.Usage, ID: "rrrr0001"}, 110, 30)
	wait(t, sim, "claude-opus-5-5", "2", "2200")
	h.mu.Lock()
	h.usageError = "the store\x1b[2J cannot be read"
	h.mu.Unlock()
	wait(t, sim, "read failed: /sealab.telemetry.read/Usage answers 503 unavailable: the store?[2J cannot be read")
	wait(t, sim, "claude-opus-5-5", "2", "2200")
	h.mu.Lock()
	h.usageError = ""
	h.mu.Unlock()
	wantBar(t, sim, 110, "q Quit  ←→ Window", "5 calls")
}

// With no read service the view says so, and it has no call to show.
func TestTheViewOfTheUsageWithNoReadService(t *testing.T) {
	h := usageHost(threeModels())
	h.read = ""
	sim, _ := usageScreen(t, h, rex.View{Kind: rex.Usage}, 110, 30)
	wantBar(t, sim, 110, "q Quit  ←→ Window", "no read service")
}

// A window with no call says so, and has no row and no bar.
func TestAWindowWithNoCall(t *testing.T) {
	sim, _ := usageScreen(t, usageHost(&store{}), rex.View{Kind: rex.Usage}, 110, 30)
	wait(t, sim, "no model calls in this window")
	wantBar(t, sim, 110, "q Quit  ←→ Window", "0 calls")
	screenLacks(t, sim, "MODEL")
	screenLacks(t, sim, "OUT by")
}

// When the store dropped rows, the line of status says since when the counts
// are whole.
func TestTheLineOfStatusSaysSinceWhenTheCountsAreWhole(t *testing.T) {
	st := threeModels()
	st.after = "2026-12-15T09:30:00Z"
	sim, _ := usageScreen(t, usageHost(st), rex.View{Kind: rex.Usage, ID: "rrrr0001"}, 110, 30)
	wantBar(t, sim, 110, "q Quit  ←→ Window", "5 calls, whole since 09:30")
}

// The view reads all the bars at the start and when the hour changes, and
// the newest two between.
func TestTheBarsAreReadAllThenTheNewestTwo(t *testing.T) {
	quickPolls(t)
	h := usageHost(threeModels())
	set := clockAt(t, usageNoon, time.UTC)
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Usage, ID: "rrrr0001"}, 110, 30)
	wait(t, sim, "5 calls")
	// One read of the rows and 24 of the bars, and then 3 for each poll.
	waitFor(t, "two polls after the first", func() bool { return len(h.inputs()) >= 25+6 })
	in := h.inputs()
	if in[0].Since != "2026-12-14T15:00:00Z" || in[0].Until != "2026-12-15T15:00:00Z" {
		t.Errorf("the rows are asked as %+v", in[0])
	}
	if in[1].Since != "2026-12-14T15:00:00Z" || in[1].Until != "2026-12-14T16:00:00Z" || in[24].Since != "2026-12-15T14:00:00Z" {
		t.Errorf("the bars are asked as %+v ... %+v", in[1], in[24])
	}
	for i, want := range map[int]string{26: "2026-12-15T13:00:00Z", 27: "2026-12-15T14:00:00Z", 29: "2026-12-15T13:00:00Z", 30: "2026-12-15T14:00:00Z"} {
		if in[i].Since != want || in[i].Path != "/rrrr0001" {
			t.Errorf("input %d is %+v, want the bar of %s", i, in[i], want)
		}
	}
	// The hour changes: every bar is read again.
	n := len(h.inputs())
	set(usageNoon.Add(time.Hour))
	waitFor(t, "a read of all the bars after the hour changed", func() bool {
		for _, in := range h.inputs()[n:] {
			if in.Since == "2026-12-14T16:00:00Z" && in.Until == "2026-12-14T17:00:00Z" {
				return true
			}
		}
		return false
	})
}

// A low pane drops the bars before it drops a model, and then the models with
// the least output; a narrow one drops the oldest bars.
func TestALowPaneDropsTheBarsBeforeAModel(t *testing.T) {
	for _, c := range []struct {
		rows       int
		has, lacks []string
	}{
		{30, []string{"claude-opus-5-5", "claude-sonnet-5-5", "qwen.gguf", "TOTAL", "OUT by hour"}, nil},
		{10, []string{"claude-opus-5-5", "claude-sonnet-5-5", "qwen.gguf", "TOTAL"}, []string{"OUT by"}},
		{5, []string{"MODEL", "claude-opus-5-5"}, []string{"claude-sonnet-5-5", "TOTAL", "OUT by"}},
	} {
		t.Run(strconv.Itoa(c.rows), func(t *testing.T) {
			sim, _ := usageScreen(t, usageHost(threeModels()), rex.View{Kind: rex.Usage, ID: "rrrr0001"}, 110, c.rows)
			for _, x := range c.has {
				wait(t, sim, x)
			}
			wait(t, sim, "5 calls")
			for _, x := range c.lacks {
				screenLacks(t, sim, x)
			}
		})
	}
}

// The bars take the width of the pane: each is as wide as they all can be, up
// to a bound, and a bar of 2 cells or more has a space beside it.
func TestTheBarsTakeTheWidthOfThePane(t *testing.T) {
	w24, _ := windowOf("24h")
	var bars []UsageBar
	for i := 0; i < 24; i++ {
		bars = append(bars, UsageBar{Start: time.Date(2026, 12, 15, i, 0, 0, 0, time.UTC).Format(time.RFC3339), Calls: 1, OutputTokens: 7})
	}
	for _, c := range []struct {
		n, width int
		want     string
	}{
		{24, 109, strings.TrimRight(strings.Repeat("███ ", 24), " ")},
		{24, 72, strings.TrimRight(strings.Repeat("██ ", 24), " ")},
		{24, 60, strings.TrimRight(strings.Repeat("█ ", 24), " ")},
		{24, 42, strings.Repeat("█", 24)},
		{2, 109, "█████████ █████████"},
	} {
		rows := usageBars(bars[:c.n], w24, c.width, 4, time.UTC)
		if rows[0] != bound("OUT by hour, highest 7", c.width) {
			t.Errorf("%d bars at %d cells: the head is %q", c.n, c.width, rows[0])
		}
		if rows[1] != c.want {
			t.Errorf("%d bars at %d cells are\n%q, want\n%q", c.n, c.width, rows[1], c.want)
		}
	}
}

// At each width each time stands under the left edge of its own bar, and the
// newest alone moves left when it would pass the edge of the pane.
func TestEachTimeStandsUnderItsBar(t *testing.T) {
	for name, step := range map[string]time.Duration{"1h": 5 * time.Minute, "24h": time.Hour, "all": 24 * time.Hour} {
		win, _ := windowOf(name)
		layout := map[string]string{"1h": "15:04", "24h": "15", "all": "01-02"}[name]
		for _, n := range []int{1, 2, 4, 12, 24} {
			under := map[string]int{}
			var bars []UsageBar
			for i := 0; i < n; i++ {
				at := usageNoon.Add(time.Duration(i) * step)
				under[at.Format(layout)] = i
				bars = append(bars, UsageBar{Start: at.Format(time.RFC3339), Calls: 1, OutputTokens: 1})
			}
			for w := n; w <= 130; w++ {
				rows := usageBars(bars, win, w, 3, time.UTC)
				last := rows[len(rows)-1]
				if len(last) > w {
					t.Fatalf("%s, %d bars at %d cells: the times have %d cells", name, n, w, len(last))
				}
				slot := min(max(w/n, 1), maxSlot)
				for _, label := range strings.Fields(last) {
					i, ok := under[label]
					if !ok {
						t.Fatalf("%s, %d bars at %d cells: %q is the time of no bar in %q", name, n, w, label, last)
					}
					at := strings.Index(last, label)
					if at != i*slot && (i != n-1 || at != w-len(label)) {
						t.Errorf("%s, %d bars at %d cells: %q stands at %d, and its bar at %d", name, n, w, label, at, i*slot)
					}
				}
			}
		}
	}
}

// A time with no call has no bar, and its counts set no scale.
func TestATimeWithNoCallSetsNoScale(t *testing.T) {
	w24, _ := windowOf("24h")
	rows := usageBars([]UsageBar{{Start: "2026-12-15T10:00:00Z", OutputTokens: 1000}, {Start: "2026-12-15T11:00:00Z", Calls: 1, OutputTokens: 10}}, w24, 40, 4, time.UTC)
	if rows[0] != "OUT by hour, highest 10" || rows[1] != strings.Repeat(" ", 10)+strings.Repeat("█", 9) {
		t.Errorf("the picture is %q", rows)
	}
}

// The room at the right of the numbers shows the part of the output that each
// model wrote; one model alone has no part, and a narrow pane has no room.
func TestTheRoomBesideTheNumbersShowsThePartOfEachModel(t *testing.T) {
	rows := []UsageRow{{Model: "a", Calls: 1, OutputTokens: 75}, {Model: "b", Calls: 1, OutputTokens: 25}}
	got := usageTable(rows, 60, 10)
	head := "MODEL  CALLS  IN  CACHED  OUT  SHARE"
	if got[0] != head {
		t.Errorf("the head is %q, want %q", got[0], head)
	}
	// 60 cells less the 29 of the numbers and the 9 of the part leave 22.
	for i, want := range []string{"  75%  " + strings.Repeat("█", 16) + "▌", "  25%  " + strings.Repeat("█", 5) + "▌"} {
		if !strings.HasSuffix(got[i+1], want) {
			t.Errorf("the row is %q, want the end %q", got[i+1], want)
		}
	}
	if strings.ContainsAny(got[3], "█%") {
		t.Errorf("TOTAL has a part: %q", got[3])
	}
	for _, l := range got {
		if w := len([]rune(l)); w > 60 {
			t.Errorf("a row has %d cells: %q", w, l)
		}
	}
	for name, lines := range map[string][]string{"one model": usageTable(rows[:1], 60, 10), "narrow": usageTable(rows, 40, 10)} {
		if strings.Contains(lines[0], "SHARE") {
			t.Errorf("%s: the head is %q", name, lines[0])
		}
	}
	// Counts of a sender at the greatest integer pass no bound.
	big := []UsageRow{{Model: "a", OutputTokens: 1<<63 - 1}, {Model: "b", OutputTokens: 1<<63 - 1}}
	for _, l := range usageTable(big, 60, 10) {
		if w := len([]rune(l)); w > 60 {
			t.Errorf("a row has %d cells: %q", w, l)
		}
	}
}

// A wide pane shows more of a long name, and a long name drops no column.
func TestALongNameTakesTheRoomThatIsLeft(t *testing.T) {
	long := "Inkling-2-Mini-Base-nvfp4-q8.gguf"
	rows := []UsageRow{{Model: long, Calls: 4, InputTokens: 10, OutputTokens: 5}}
	if got := usageTable(rows, 109, 10)[1]; !strings.HasPrefix(got, long+" ") {
		t.Errorf("the row at 109 cells is %q", got)
	}
	two := append(rows, UsageRow{Model: "b", Calls: 1, OutputTokens: 5})
	if got := usageTable(two, 70, 10); !strings.Contains(got[0], "SHARE") || !strings.Contains(got[1], "…") {
		t.Errorf("the name takes the room of SHARE: %q", got)
	}
	if got := usageTable(two, 109, 10); !strings.Contains(got[0], "SHARE") || !strings.HasPrefix(got[1], long+" ") {
		t.Errorf("the rows at 109 cells are %q", got)
	}
	if got := usageTable(rows, 52, 10); !strings.Contains(got[0], "CACHED") || !strings.Contains(got[1], "…") {
		t.Errorf("the rows at 52 cells are %q", got)
	}
}

func TestANarrowPaneDropsTheOldestBars(t *testing.T) {
	var bars []UsageBar
	for i := 0; i < 24; i++ {
		bars = append(bars, UsageBar{Start: time.Date(2026, 12, 15, i, 0, 0, 0, time.UTC).Format(time.RFC3339), Calls: 1, OutputTokens: int64(i + 1)})
	}
	w24, _ := windowOf("24h")
	rows := usageBars(bars, w24, 15, 4, time.UTC)
	if got := strings.Count(rows[1]+rows[2], "█"); got == 0 {
		t.Errorf("no bar: %q", rows)
	}
	if n := len([]rune(rows[2])); n != 15 {
		t.Errorf("%d bars at 15 cells, want 15: %q", n, rows[2])
	}
	if !strings.HasSuffix(rows[3], "23") {
		t.Errorf("the times do not end with the hour of the newest bar: %q", rows[3])
	}
}
