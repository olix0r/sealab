package top

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

const jobPath = "/r/job"

// distinct gives each span of the spans a name of its own, so that no spans
// are repeats, and each of them has a line when it is unfolded.
func distinct(spans []readapi.Span) []readapi.Span {
	for i := range spans {
		if spans[i].Name != otlp.TaskSpanName {
			spans[i].Name = fmt.Sprintf("%s %d", spans[i].Name, i)
		}
	}
	return spans
}

func readOf(spans []readapi.Span) traceRead {
	return traceRead{snap: &snapshot{at: time.Now(), reader: "x"}, parts: []tracePart{{id: traceA, spans: spans}}, got: true, path: jobPath, at: time.Now()}
}

// repeatView is a view of the trace that spans give, with no line unfolded.
func repeatView(t testing.TB, spans []readapi.Span) *traceView { return seekView(t, spans, "") }

// seekView is a view that starts on the span of the id seek.
func seekView(t testing.TB, spans []readapi.Span, seek string) *traceView {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	app := tview.NewApplication()
	c := newClient("")
	tv := newTraceView(ctx, app, c, newNav(ctx, app, c, nil), rex.View{ID: traceA, Span: seek}, nil)
	tv.take1(readOf(spans))
	return tv
}

// pressKey gives the view a key that the person pressed.
func pressKey(tv *traceView, k tcell.Key, r rune) {
	tv.key(tcell.NewEventKey(k, r, tcell.ModNone))
}

func pressRune(tv *traceView, r rune) { pressKey(tv, tcell.KeyRune, r) }

// rowTexts writes the rows of the table: the cells but the bar, in words.
func rowTexts(tv *traceView) []string {
	var out []string
	for i := range tv.tree.GetRowCount() {
		var cells []string
		for j := range tv.tree.GetColumnCount() {
			if text := tv.tree.GetCell(i, j).Text; !strings.HasPrefix(text, "|") {
				cells = append(cells, text)
			}
		}
		out = append(out, strings.Join(strings.Fields(strings.Join(cells, " ")), " "))
	}
	return out
}

func selectedRow(tv *traceView) int {
	row, _ := tv.tree.GetSelection()
	return row
}

// kid is a span below the span job: its start in milliseconds is unique, and
// its id comes from it, so that a span keeps its id when others come.
type kid struct {
	name  string
	err   bool
	ms    int
	dur   int
	child []kid
}

// jobSpans is the span job at the left edge, and the kids below it.
func jobSpans(kids ...kid) []readapi.Span {
	spans := []readapi.Span{sp(jobPath, "task", sid(1), "", "job", 0, 1000)}
	var add func(parent string, ks []kid)
	add = func(parent string, ks []kid) {
		for _, k := range ks {
			id := sid(100 + k.ms)
			s := sp(jobPath, "task", id, parent, k.name, k.ms, k.dur)
			s.Error = k.err
			spans = append(spans, s)
			add(id, k.child)
		}
	}
	add(sid(1), kids)
	return spans
}

func polls(n int) []kid {
	var out []kid
	for i := range n {
		d := 10
		if i == n-1 {
			d = 60
		}
		out = append(out, kid{name: "poll", ms: 10 * (i + 1), dur: d})
	}
	return out
}

// Below one parent, the children with one name and one outcome are one row:
// the name, the count, the longest, and the total time.
func TestRepeatsBelowOneParentAreOneRow(t *testing.T) {
	tv := repeatView(t, jobSpans(polls(5)...))
	if got, want := rowTexts(tv), []string{"job 1.0s +5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %q, want %q", got, want)
	}
	pressKey(tv, tcell.KeyRight, 0)
	if got, want := rowTexts(tv), []string{"job 1.0s", "poll ×5 (longest 60ms) 0.1s"}; !reflect.DeepEqual(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
}

// An error among repeats is a row of its own, in the order of the starts.
func TestAnErrorAmongRepeatsIsItsOwnRow(t *testing.T) {
	tv := repeatView(t, jobSpans(
		kid{name: "poll", ms: 10, dur: 10}, kid{name: "poll", ms: 20, dur: 10},
		kid{name: "poll", err: true, ms: 30, dur: 10}, kid{name: "poll", ms: 40, dur: 10}))
	pressKey(tv, tcell.KeyRight, 0)
	want := []string{"job 1.0s", "poll ×3 (longest 10ms) 30ms", "poll 10ms error"}
	if got := rowTexts(tv); !reflect.DeepEqual(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
}

// A different name between repeats splits nothing but itself.
func TestADifferentNameBetweenRepeatsSplitsNothing(t *testing.T) {
	tv := repeatView(t, jobSpans(
		kid{name: "poll", ms: 10, dur: 10}, kid{name: "poll", ms: 20, dur: 10},
		kid{name: "other", ms: 30, dur: 10}, kid{name: "poll", ms: 40, dur: 10}))
	pressKey(tv, tcell.KeyRight, 0)
	want := []string{"job 1.0s", "poll ×3 (longest 10ms) 30ms", "other 10ms"}
	if got := rowTexts(tv); !reflect.DeepEqual(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
}

// Right opens a group into its spans, and Left on a span of the group closes
// the group and selects its row.
func TestRightOpensAGroupAndLeftOnASpanClosesIt(t *testing.T) {
	tv := repeatView(t, jobSpans(polls(5)...))
	pressKey(tv, tcell.KeyRight, 0)
	tv.tree.Select(1, 0)
	pressKey(tv, tcell.KeyRight, 0)
	if got := rowTexts(tv); len(got) != 6 || got[3] != "poll 10ms" || got[5] != "poll 60ms" {
		t.Fatalf("rows %q, want the job and 5 polls", got)
	}
	tv.tree.Select(3, 0)
	pressKey(tv, tcell.KeyLeft, 0)
	if got, want := rowTexts(tv), []string{"job 1.0s", "poll ×5 (longest 60ms) 0.1s"}; !reflect.DeepEqual(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
	if got := selectedRow(tv); got != 1 {
		t.Errorf("row %d is selected, want the group's row 1", got)
	}
}

func chainOf(levels int) []kid {
	k := kid{name: fmt.Sprintf("level %d", levels), ms: 10 * levels, dur: 1000 - 10*levels}
	for i := levels - 1; i >= 1; i-- {
		k = kid{name: fmt.Sprintf("level %d", i), ms: 10 * i, dur: 1000 - 10*i, child: []kid{k}}
	}
	return []kid{k}
}

// A span with one child, and that child, are one row while the chain goes on,
// with the time of the first. Right opens it into its levels, and Left on the
// first closes it.
func TestAChainIsOneRowAndRightOpensItsLevels(t *testing.T) {
	spans := jobSpans(chainOf(8)...)
	spans[0].Name = "round 41"
	tv := repeatView(t, spans)
	if got, want := rowTexts(tv), []string{"round 41 › level 1 › … › level 8 1.0s +8"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %q, want %q", got, want)
	}
	pressKey(tv, tcell.KeyRight, 0)
	got := rowTexts(tv)
	if len(got) != 9 || got[0] != "round 41 1.0s" || !strings.HasPrefix(got[8], "level 8 ") {
		t.Fatalf("rows %q, want 9 levels", got)
	}
	pressKey(tv, tcell.KeyLeft, 0)
	if got := rowTexts(tv); len(got) != 1 {
		t.Errorf("rows %q after Left on the first, want the chain again", got)
	}
}

// Esc on a span of an open group closes the group.
func TestEscOnASpanOfAnOpenGroupClosesIt(t *testing.T) {
	tv := repeatView(t, jobSpans(polls(5)...))
	pressKey(tv, tcell.KeyRight, 0)
	tv.tree.Select(1, 0)
	pressKey(tv, tcell.KeyRight, 0)
	tv.tree.Select(4, 0)
	pressKey(tv, tcell.KeyEscape, 0)
	if got, want := rowTexts(tv), []string{"job 1.0s", "poll ×5 (longest 60ms) 0.1s"}; !reflect.DeepEqual(got, want) {
		t.Errorf("rows %q, want %q", got, want)
	}
}

// A view that starts on a span of repeats opens the group and selects the span.
func TestAViewThatStartsOnASpanOfRepeatsOpensTheGroup(t *testing.T) {
	tv := seekView(t, jobSpans(polls(5)...), sid(130))
	if got := rowTexts(tv); len(got) != 6 {
		t.Fatalf("rows %q, want the job and 5 polls", got)
	}
	if got := selectedRow(tv); got != 3 {
		t.Errorf("row %d is selected, want the third poll at row 3", got)
	}
}

// A span with a task below it is no repeat: a fold of repeats must not hide a
// task.
func TestSpansWithATaskBelowThemAreNoRepeats(t *testing.T) {
	spans := jobSpans(kid{name: "call", ms: 10, dur: 10}, kid{name: "call", ms: 20, dur: 10})
	for i, id := range []string{sid(110), sid(120)} {
		path := fmt.Sprintf("/r/job/t%d", i)
		spans = append(spans, sp(path, "system", sid(500+i), id, otlp.TaskSpanName, 11+10*i, 5))
	}
	tv := repeatView(t, spans)
	pressKey(tv, tcell.KeyRight, 0)
	got := rowTexts(tv)
	if len(got) != 5 || strings.Contains(strings.Join(got, "\n"), "×") {
		t.Errorf("rows %q, want the job, two calls and their two tasks", got)
	}
}

// n and N select the next and the previous sibling, and skip all that a
// sibling holds. Left goes to the row of the parent.
func TestSiblingKeysSkipWhatASiblingHolds(t *testing.T) {
	tv := repeatView(t, jobSpans(
		kid{name: "A", ms: 10, dur: 100, child: []kid{{name: "x", ms: 11, dur: 5}, {name: "y", ms: 20, dur: 5}}},
		kid{name: "B", ms: 200, dur: 10}, kid{name: "C", ms: 300, dur: 10}))
	pressKey(tv, tcell.KeyRight, 0)
	tv.tree.Select(1, 0)
	pressKey(tv, tcell.KeyRight, 0)
	if got := rowTexts(tv); len(got) != 6 {
		t.Fatalf("rows %q, want 6", got)
	}
	steps := []struct {
		press func()
		want  int
	}{
		{func() { pressRune(tv, 'n') }, 4},
		{func() { pressRune(tv, 'n') }, 5},
		{func() { pressRune(tv, 'n') }, 5},
		{func() { pressRune(tv, 'N') }, 4},
		{func() { pressRune(tv, 'N') }, 1},
		{func() { pressRune(tv, 'N') }, 1},
		{func() { tv.tree.Select(3, 0); pressKey(tv, tcell.KeyLeft, 0) }, 1},
		{func() { pressKey(tv, tcell.KeyLeft, 0) }, 1},
		{func() { pressKey(tv, tcell.KeyLeft, 0) }, 0},
	}
	for i, s := range steps {
		s.press()
		if got := selectedRow(tv); got != s.want {
			t.Fatalf("step %d: row %d is selected, want %d", i, got, s.want)
		}
	}
	if got := rowTexts(tv); len(got) != 4 {
		t.Errorf("rows %q: the second Left on A should have closed it", got)
	}
}

// A span that arrives below a closed group or a closed row changes the row of
// that group or that row, and no other.
func TestASpanBelowAClosedRowChangesOneRow(t *testing.T) {
	kids := []kid{{name: "poll", ms: 10, dur: 10}, {name: "poll", ms: 20, dur: 10}, {name: "A", ms: 100, dur: 50, child: []kid{{name: "x", ms: 101, dur: 5}}}}
	tv := repeatView(t, jobSpans(kids...))
	pressKey(tv, tcell.KeyRight, 0)
	before := rowTexts(tv)
	if len(before) != 3 {
		t.Fatalf("rows %q, want 3", before)
	}
	changed := func(after []string) (rows []int) {
		if len(after) != len(before) {
			t.Fatalf("rows %q, were %q", after, before)
		}
		for i := range after {
			if after[i] != before[i] {
				rows = append(rows, i)
			}
		}
		return rows
	}
	more := append(append([]kid{}, kids[:2]...), kid{name: "poll", ms: 30, dur: 10}, kids[2])
	tv.take1(readOf(jobSpans(more...)))
	if got := changed(rowTexts(tv)); !reflect.DeepEqual(got, []int{1}) {
		t.Errorf("rows %v changed for a span below a group, want [1]", got)
	}
	before = rowTexts(tv)
	more[3].child = append(more[3].child, kid{name: "y", ms: 120, dur: 5})
	tv.take1(readOf(jobSpans(more...)))
	if got := changed(rowTexts(tv)); !reflect.DeepEqual(got, []int{2}) {
		t.Errorf("rows %v changed for a span below a closed row, want [2]", got)
	}
}

// The selection stays on its group while spans arrive, also when one of them
// starts before the first span of the group.
func TestTheSelectionStaysOnItsGroupWhileSpansArrive(t *testing.T) {
	kids := append([]kid{{name: "A", ms: 5, dur: 5}}, polls(3)...)
	tv := repeatView(t, jobSpans(kids...))
	pressKey(tv, tcell.KeyRight, 0)
	tv.tree.Select(2, 0)
	for _, more := range [][]kid{
		append(append([]kid{}, kids...), kid{name: "poll", ms: 90, dur: 10}),
		append(append([]kid{{name: "poll", ms: 6, dur: 10}}, kids...), kid{name: "poll", ms: 90, dur: 10}),
	} {
		tv.take1(readOf(jobSpans(more...)))
		row := selectedRow(tv)
		if got := rowTexts(tv)[row]; !strings.HasPrefix(got, "poll ×") {
			t.Fatalf("row %d is selected, %q: want the group", row, got)
		}
	}
}

// The bar of the keys names the keys of the siblings.
func TestTheKeysOfATraceViewHaveTheSiblingKeys(t *testing.T) {
	var got []string
	for _, k := range spansKeys(traceKind, false) {
		got = append(got, k.key+" "+k.word)
	}
	if !strings.Contains(strings.Join(got, ","), "nN Sibling") {
		t.Errorf("the keys are %q, want nN Sibling", got)
	}
}

// The rows as JSON are the rows as shown: a group has its count, its total
// and its longest, a chain its levels.
func TestTheRowsAsJSONHaveTheCountOfAGroupAndTheLevelsOfAChain(t *testing.T) {
	spans := jobSpans(append(polls(5), kid{name: "c1", ms: 100, dur: 50, child: []kid{{name: "c2", ms: 101, dur: 5, child: []kid{{name: "c3", ms: 102, dur: 1}}}}})...)
	rows := spansOf(t, readJSON(t, serveHost(t, traceHost(spans)), rex.View{Kind: rex.Trace, ID: traceID, Span: sid(1)}))
	if len(rows) != 3 {
		t.Fatalf("%d rows, want 3: %v", len(rows), rows)
	}
	g := rows[1]
	for k, v := range map[string]any{"name": "poll", "count": 5.0, "duration_ns": float64(100 * time.Millisecond), "longest_ns": float64(60 * time.Millisecond)} {
		if g[k] != v {
			t.Errorf("the group has %s %v, want %v", k, g[k], v)
		}
	}
	if c := rows[2]; c["name"] != "c1" || c["levels"] != 3.0 {
		t.Errorf("the chain is %v, want c1 with 3 levels", c)
	}
}

// A trace view that follows 10,000 spans of one name and 1,000 chains of 9
// levels: each iteration is the arrival of one more span of that name, then a
// step to the next chain, its open and its close. It counts the rows that the
// tree built and the whole writes of the table for each iteration.
func BenchmarkTraceViewRepeatsAndChains(b *testing.B) {
	var kids []kid
	ms := 1
	for range 10000 {
		kids = append(kids, kid{name: "poll", ms: ms, dur: 1})
		ms++
	}
	for i := range 1000 {
		k := chainOf(8)
		k[0].name = fmt.Sprintf("round %d", i)
		var set func(k []kid)
		set = func(ks []kid) {
			for j := range ks {
				ks[j].ms += ms
				set(ks[j].child)
			}
		}
		set(k)
		ms += 100
		kids = append(kids, k...)
	}
	tv := repeatView(b, jobSpans(kids...))
	pressKey(tv, tcell.KeyRight, 0)
	if len(tv.lines) != 1002 {
		b.Fatalf("%d lines, want 1002", len(tv.lines))
	}
	built, fills := 0, tv.fills
	b.ResetTimer()
	for i := range b.N {
		kids = append(kids, kid{name: "poll", ms: ms + 1000 + i, dur: 1})
		tv.take1(readOf(jobSpans(kids...)))
		built += tv.tr.built
		tv.tree.Select(1, 0)
		pressRune(tv, 'n')
		before := tv.tr.built
		pressKey(tv, tcell.KeyRight, 0)
		pressKey(tv, tcell.KeyLeft, 0)
		built += tv.tr.built - before
	}
	b.ReportMetric(float64(built)/float64(b.N), "rowsbuilt/op")
	b.ReportMetric(float64(tv.fills-fills)/float64(b.N), "wholedraws/op")
}

// A span below a member of closed repeats has no line, so the view opens the
// repeats of each span above it: a start on it selects it.
func TestAViewThatStartsOnASpanBelowAMemberOfRepeatsSelectsIt(t *testing.T) {
	kids := []kid{{name: "turn", ms: 10, dur: 10}, {name: "turn", ms: 20, dur: 50, child: []kid{{name: "tool", ms: 25, dur: 5}}}, {name: "turn", ms: 30, dur: 10}}
	tv := seekView(t, jobSpans(kids...), sid(125))
	if tv.missed != "" {
		t.Fatalf("missed %q", tv.missed)
	}
	row := selectedRow(tv)
	if got := rowTexts(tv); row >= len(got) || !strings.HasPrefix(got[row], "tool") {
		t.Errorf("row %d is selected in %q, want the tool", row, got)
	}
}

// A span that arrives before the turn that holds it stays selected when the
// turn joins repeats.
func TestASelectedToolStaysSelectedWhenItsTurnJoinsRepeats(t *testing.T) {
	turns := []kid{{name: "turn", ms: 10, dur: 10}, {name: "turn", ms: 20, dur: 10}}
	spans := jobSpans(turns...)
	tool := sp(jobPath, "task", sid(500), sid(130), "tool", 31, 5)
	tv := repeatView(t, append(append([]readapi.Span{}, spans...), tool))
	for _, s := range tv.tr.spans {
		if s.key.id == tool.SpanID {
			tv.picked, tv.hasPick = s.key, true
		}
	}
	tv.take1(readOf(append(jobSpans(append(turns, kid{name: "turn", ms: 30, dur: 10})...), tool)))
	row := selectedRow(tv)
	if got := rowTexts(tv); row >= len(got) || !strings.HasPrefix(got[row], "tool") {
		t.Errorf("row %d is selected in %q, want the tool", row, got)
	}
}

// Repeats that all run have no longest.
func TestRepeatsThatAllRunHaveNoLongest(t *testing.T) {
	spans := jobSpans(kid{name: "poll", ms: 10}, kid{name: "poll", ms: 20}, kid{name: "poll", ms: 30})
	for i := 1; i < len(spans); i++ {
		spans[i].Open, spans[i].DurationNS = true, 0
	}
	tv := repeatView(t, spans)
	pressKey(tv, tcell.KeyRight, 0)
	if got := rowTexts(tv)[1]; got != "poll ×3 open" {
		t.Errorf("row %q, want %q", got, "poll ×3 open")
	}
}

// Repeats of which one runs are a running line, and the line shows the time
// of the members that ended.
func TestRepeatsWithARunningSpanAreARunningLine(t *testing.T) {
	spans := jobSpans(kid{name: "poll", ms: 10, dur: 10}, kid{name: "poll", ms: 20})
	spans[2].Open, spans[2].DurationNS = true, 0
	tv := repeatView(t, spans)
	pressKey(tv, tcell.KeyRight, 0)
	if got := rowTexts(tv)[1]; got != "poll ×2 (longest 10ms) 10ms" {
		t.Errorf("row %q", got)
	}
	if !tv.lines[1].running() {
		t.Error("the line of repeats with a running span does not run")
	}
}

// Open repeats stay open across a read: the key of the repeats is their
// parent, their name and their outcome.
func TestOpenRepeatsStayOpenAcrossARead(t *testing.T) {
	tv := repeatView(t, jobSpans(polls(3)...))
	pressKey(tv, tcell.KeyRight, 0)
	tv.tree.Select(1, 0)
	pressKey(tv, tcell.KeyRight, 0)
	tv.take1(readOf(jobSpans(polls(4)...)))
	if got := len(rowTexts(tv)); got != 5 {
		t.Errorf("%d rows, want the job and 4 polls: %q", got, rowTexts(tv))
	}
}
