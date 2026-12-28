//go:build cgo

package telemetry

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"testing"
	"time"
)

// rowCount returns the result of a query of one integer on the store.
func rowCount(t *testing.T, f *fixture, q string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := f.s.store.r.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// spansAt returns n spans of traceA, with the ids from first on, each of a
// second, which start at the times from start on, a millisecond apart.
func spansAt(first, n int, start time.Time) []string {
	var out []string
	for i := range n {
		out = append(out, spanOf(traceA, spanID(first+i), "", "s", start.Add(time.Duration(i)*time.Millisecond), time.Second, ""))
	}
	return out
}

// countedSizes returns, for each export, the sum of the sizes of its rows as
// a count of the rows gives it, and as the table arrival holds it, with no
// export of no bytes.
func countedSizes(t *testing.T, f *fixture) (counted, kept map[int64]int64) {
	t.Helper()
	counted, kept = map[int64]int64{}, map[int64]int64{}
	rows, err := f.s.store.r.Query("SELECT seq, path, speaker, trace_id, span_id, parent, name, trace_by, links, facts FROM span")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var seq int64
		var k, speaker, links, facts string
		var sp tracedSpan
		if err := rows.Scan(&seq, &k, &speaker, &sp.traceID, &sp.spanID, &sp.parent, &sp.name, &sp.traceBy, &links, &facts); err != nil {
			t.Fatal(err)
		}
		sp.links = linksOf(links)
		sp.setFactsColumn(facts)
		counted[seq] += spanSize(k, speaker, sp)
	}
	rows.Close()
	rows, err = f.s.store.r.Query("SELECT seq, path, model, trace_id FROM model_call")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var seq int64
		var k string
		var c modelCall
		if err := rows.Scan(&seq, &k, &c.model, &c.traceID); err != nil {
			t.Fatal(err)
		}
		counted[seq] += callSize(k, c)
	}
	rows.Close()
	rows, err = f.s.store.r.Query("SELECT seq, speaker, path, trace_id, span_id FROM counted")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var seq int64
		var speaker, from string
		var c modelCall
		if err := rows.Scan(&seq, &speaker, &from, &c.traceID, &c.spanID); err != nil {
			t.Fatal(err)
		}
		counted[seq] += countedSize(speaker, from, c)
	}
	rows.Close()
	rows, err = f.s.store.r.Query("SELECT seq, speaker, path, link_trace, link_span, model, trace_id, span_id FROM waiting")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var seq int64
		var speaker, path string
		var link spanLink
		var c modelCall
		if err := rows.Scan(&seq, &speaker, &path, &link.traceID, &link.spanID, &c.model, &c.traceID, &c.spanID); err != nil {
			t.Fatal(err)
		}
		counted[seq] += waitingSize(speaker, key(path), link, c)
	}
	rows.Close()
	rows, err = f.s.store.r.Query("SELECT seq, speaker, path, trace_id, span_id, link_trace, link_span, caller, name, host FROM served")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var seq int64
		var speaker, path, trace, span, caller string
		var names serverNames
		var link spanLink
		if err := rows.Scan(&seq, &speaker, &path, &trace, &span, &link.traceID, &link.spanID, &caller, &names.caller, &names.host); err != nil {
			t.Fatal(err)
		}
		counted[seq] += servedSize(speaker, path, trace, span, link, caller, names)
	}
	rows.Close()
	rows, err = f.s.store.r.Query("SELECT seq, bytes FROM arrival WHERE bytes != 0")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var seq, n int64
		if err := rows.Scan(&seq, &n); err != nil {
			t.Fatal(err)
		}
		kept[seq] = n
	}
	rows.Close()
	return counted, kept
}

// wantCounted fails the test unless arrival equals a count of the rows, and
// the store's sum equals arrival.
func wantCounted(t *testing.T, f *fixture) {
	t.Helper()
	if counted, kept := countedSizes(t, f); fmt.Sprint(counted) != fmt.Sprint(kept) {
		t.Fatalf("arrival holds %v, and the rows count %v", kept, counted)
	}
	if n := rowCount(t, f, "SELECT coalesce(sum(bytes), 0) FROM arrival"); f.s.store.rows != n {
		t.Fatalf("the store counts %d bytes of rows, and arrival %d", f.s.store.rows, n)
	}
}

// Under a flood of spans, from one path and from 40, the rows stay at their
// bound: each export above it takes the rows of the exports that arrived
// first, down to the bound, and the store holds the rows that arrived last.
func TestTheRowsStayAtTheirBoundUnderAFlood(t *testing.T) {
	for _, paths := range []int{1, 40} {
		f := newFixture(t, nil)
		sendSpans(t, f.h, "/ab/t0", spansAt(1, 1, noon)...)
		one := f.s.store.rows
		bound := 30 * one
		f.s.store.maxRows = bound
		id := 10
		for e := range 200 {
			sendSpans(t, f.h, fmt.Sprintf("/ab/t%d", e%paths), spansAt(id, 3, noon)...)
			id += 3
			// From the tenth export on, the rows fill the bound, less at
			// most one export of 3 spans, a path of two digits among them.
			if f.s.store.rows > bound || e >= 10 && f.s.store.rows <= bound-4*one {
				t.Fatalf("%d paths, export %d: the rows hold %d bytes, want above %d and at most the bound of %d", paths, e, f.s.store.rows, bound-4*one, bound)
			}
		}
		// The store holds the spans of the last exports and no other.
		if n := rowCount(t, f, "SELECT count(*) FROM span WHERE span_id < ?", spanID(id-30)); n != 0 {
			t.Errorf("%d paths: the store holds %d spans that arrived before the last 30", paths, n)
		}
		wantCounted(t, f)
	}
}

// The rows of the export that arrived first go first, whatever times their
// sender states: the year 2200, the time 0, and a time before it.
func TestTheRowsThatArrivedFirstGoWhateverTheirTimes(t *testing.T) {
	f := newFixture(t, nil)
	dates := []time.Time{time.Date(2200, 1, 1, 0, 0, 0, 0, time.UTC), time.Unix(0, 0), time.Date(1900, 1, 1, 0, 0, 0, 0, time.UTC), noon}
	for i, d := range dates {
		sendSpans(t, f.h, fmt.Sprintf("/ab/s%d", i), spansAt(100*i+1, 5, d)...)
		send(t, f.h, fmt.Sprintf("/ab/c%d", i), call{"m", d, 1, 1, 1, 1}, call{"m", d, 1, 1, 1, 1})
	}
	var order []string
	for i := range dates {
		order = append(order, fmt.Sprintf("/ab/s%d/", i), fmt.Sprintf("/ab/c%d/", i))
	}
	for i := range order {
		// A bound at the rows that the store holds: one span of the next
		// export takes the rows of one export.
		f.s.store.maxRows = f.s.store.rows
		sendSpans(t, f.h, "/ab/next", spansAt(1000+i, 1, noon)...)
		for j, p := range order {
			n := rowCount(t, f, "SELECT (SELECT count(*) FROM span WHERE path = ?1) + (SELECT count(*) FROM model_call WHERE path = ?1)", p)
			if j <= i && n != 0 || j > i && n == 0 {
				t.Fatalf("after %d trims, %s holds %d rows: the exports go in the order of their arrival, %v", i+1, p, n, order)
			}
		}
	}
	wantCounted(t, f)
}

// The store never takes the rows of the export that brings it above its
// bound, so one export above the whole bound is kept alone.
func TestTheRowsOfTheExportThatComesStay(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxRowsBytes = 1 })
	sendSpans(t, f.h, "/ab/t1", spansAt(1, 5, noon)...)
	sendSpans(t, f.h, "/ab/t2", spansAt(10, 5, noon)...)
	if n := rowCount(t, f, "SELECT count(*) FROM span WHERE path = '/ab/t2/'"); n != 5 {
		t.Errorf("the last export keeps %d of its 5 spans", n)
	}
	if n := rowCount(t, f, "SELECT count(*) FROM span WHERE path = '/ab/t1/'"); n != 0 {
		t.Errorf("the export before keeps %d spans above the bound", n)
	}
	wantCounted(t, f)
}

// Usage and Trace say the time of the latest export whose rows went, by the
// service's clock, and nothing while no row went.
func TestUsageAndTraceSayWhenTheRowsThatWentArrived(t *testing.T) {
	f := newFixture(t, nil)
	send(t, f.h, "/ab/t1", call{"m", noon, 1, 1, 1, 1})
	sendSpans(t, f.h, "/ab/t1", spansAt(1, 2, noon)...)
	if u, tr := usage(t, f.h, "/", `{}`), traceOf(t, f.h, "/", `{"trace_id":"`+traceA+`"}`); u.RowsAfter != "" || tr.RowsAfter != "" {
		t.Fatalf("with no row gone, Usage says %q and Trace %q", u.RowsAfter, tr.RowsAfter)
	}
	var at int64
	if err := f.s.store.r.QueryRow("SELECT max(at) FROM arrival").Scan(&at); err != nil {
		t.Fatal(err)
	}
	f.s.store.maxRows = 1
	sendSpans(t, f.h, "/ab/t2", spansAt(10, 1, noon)...)
	u, tr := usage(t, f.h, "/", `{}`), traceOf(t, f.h, "/", `{"trace_id":"`+traceA+`"}`)
	if u.RowsAfter != instant(at) || tr.RowsAfter != instant(at) {
		t.Errorf("Usage says %q and Trace %q, want the time of the second export, %s", u.RowsAfter, tr.RowsAfter, instant(at))
	}
	if len(u.Rows) != 0 || len(tr.Spans) != 1 {
		t.Errorf("Usage gives %d rows and Trace %d spans, want none and the last one", len(u.Rows), len(tr.Spans))
	}
}

// A server's span that waits for its connection is a row as another: it has a
// size in the bound, goes with the rows of its export, and leaves that size
// when the record comes.
func TestASpanThatWaitsForItsConnectionIsARow(t *testing.T) {
	f := newFixture(t, nil)
	sendSpans(t, f.h, "/svc/s1", linkedCall(2, 1, true, noon.Add(time.Second), "counts"))
	wantCounted(t, f)
	connectionBegins(t, f.h, "/ab/t1", "/svc/s1")
	wantCounted(t, f)
	if n := rowCount(t, f, "SELECT count(*) FROM waiting"); n != 0 {
		t.Errorf("%d spans wait after the record came, want none", n)
	}
	sendSpans(t, f.h, "/svc/s1", linkedCall(3, 7, true, noon, "of-no-connection"))
	f.s.store.maxRows = 1
	sendSpans(t, f.h, "/ab/t2", spansAt(10, 1, noon)...)
	if n := rowCount(t, f, "SELECT count(*) FROM waiting"); n != 0 {
		t.Errorf("%d spans wait after the trim of their export, want none", n)
	}
	wantCounted(t, f)
}

// A server's span that counts, and one that waits for its connection, is a row
// with a size in the bound, and goes with the rows of its export. One that
// fails the rule when the record comes leaves that size.
func TestAServersSpanIsARowOfServed(t *testing.T) {
	f := newFixture(t, nil)
	sendSpans(t, f.h, "/svc/s1",
		linkedCall(2, 1, true, noon.Add(time.Second), "counts"),
		linkedCall(3, 1, true, noon.Add(-time.Second), "before-the-connection"))
	wantCounted(t, f)
	connectionBegins(t, f.h, "/ab/t1", "/svc/s1")
	wantCounted(t, f)
	if n := rowCount(t, f, "SELECT count(*) FROM served WHERE caller != ''"); n != 1 {
		t.Errorf("%d spans have a caller, want the one that counts", n)
	}
	if n := rowCount(t, f, "SELECT count(*) FROM served"); n != 1 {
		t.Errorf("served holds %d rows, want 1", n)
	}
	f.s.store.maxRows = 1
	sendSpans(t, f.h, "/ab/t2", spansAt(10, 1, noon)...)
	if n := rowCount(t, f, "SELECT count(*) FROM served"); n != 0 {
		t.Errorf("served holds %d rows after the trim of their export, want none", n)
	}
	wantCounted(t, f)
}

// An open row goes with the rows of its export, as any row. The span of the
// life that takes its place moves it to its own export, and keeps it there;
// a span of the life whose open row went is a new row.
func TestAnOpenRowGoesInItsTurn(t *testing.T) {
	f := newFixture(t, nil)
	sendAs(t, f.h, "/ab/t1", "Logs", startRecord(), true)
	sendAs(t, f.h, "/ab/t2", "Logs", strings.Replace(startRecord(), lifeSpan, "0000000000000b22", 1), true)
	sendAs(t, f.h, "/ab/t1", "Traces", lifeOfTask(), true)
	// The bound takes the first two exports: the open row of t1 moved to
	// the third, and that of t2 goes.
	second := rowCount(t, f, "SELECT bytes FROM arrival WHERE seq = (SELECT min(seq) FROM arrival WHERE bytes > 0)")
	next := spanSize("/ab/t3/", speakerTask, tracedSpan{traceID: traceA, spanID: spanID(1), name: "s"})
	f.s.store.maxRows = f.s.store.rows + next - second
	sendSpans(t, f.h, "/ab/t3", spansAt(1, 1, noon)...)
	out := traceOf(t, f.h, "/", `{"trace_id":"`+lifeTrace+`"}`)
	if len(out.Spans) != 1 || out.Spans[0].Path != "/ab/t1" {
		t.Fatalf("Trace gives %+v, want the span of the life of t1 alone", out.Spans)
	}
	wantLifeOfTask(t, out.Spans[0])
	if out.RowsAfter == "" {
		t.Error("Trace does not say that rows went")
	}
	f.s.store.maxRows = 1 << 30
	sendAs(t, f.h, "/ab/t2", "Traces", strings.Replace(lifeOfTask(), lifeSpan, "0000000000000b22", 1), true)
	if n := rowCount(t, f, "SELECT count(*) FROM span WHERE path = '/ab/t2/' AND open = 0"); n != 1 {
		t.Errorf("the span of the life whose open row went makes %d rows, want 1", n)
	}
	wantCounted(t, f)
}

// The sum of the sizes of the rows of each export, in arrival, equals a count
// of the rows after random writes and trims: spans of both speakers, spans
// that come twice, records of a start and spans of a life, and model calls.
// A store that opens again has the same sum.
func TestTheSizesOfTheExportsAreACountOfTheirRows(t *testing.T) {
	f := newFixture(t, nil)
	r := rand.New(rand.NewPCG(5, 6))
	sendSpans(t, f.h, "/ab/t0", spansAt(1, 1, noon)...)
	f.s.store.maxRows = 40 * f.s.store.rows
	paths := []string{"/ab/t1", "/ab/t2", "/ab/cd/t3"}
	trims := 0
	for step := range 400 {
		p := paths[r.IntN(len(paths))]
		before := rowCount(t, f, "SELECT coalesce(min(seq), 0) FROM arrival")
		switch r.IntN(6) {
		case 0, 1:
			// Ids from a small range come twice.
			first := 1 + r.IntN(300)
			sendAs(t, f.h, p, "Traces", tracesOf(spansAt(first, 1+r.IntN(6), noon)...), r.IntN(2) == 0)
		case 2:
			var calls []call
			for range 1 + r.IntN(4) {
				calls = append(calls, call{fmt.Sprintf("m%d", r.IntN(2)), noon, 1, 2, 3, 4})
			}
			send(t, f.h, p, calls...)
		case 3, 4:
			sendAs(t, f.h, p, "Logs", strings.Replace(startRecord(), lifeSpan, spanID(5000+r.IntN(8)), 1), true)
		case 5:
			sendAs(t, f.h, p, "Traces", strings.Replace(lifeOfTask(), lifeSpan, spanID(5000+r.IntN(8)), 1), true)
		}
		if rowCount(t, f, "SELECT coalesce(min(seq), 0) FROM arrival") != before {
			trims++
		}
		if counted, kept := countedSizes(t, f); fmt.Sprint(counted) != fmt.Sprint(kept) {
			t.Fatalf("step %d: arrival holds %v, and the rows count %v", step, kept, counted)
		}
		if f.s.store.rows > f.s.store.maxRows {
			t.Fatalf("step %d: the rows hold %d bytes above their bound of %d", step, f.s.store.rows, f.s.store.maxRows)
		}
	}
	if trims < 50 || rowCount(t, f, "SELECT count(*) FROM span WHERE open = 1") == 0 {
		t.Errorf("the steps trimmed %d times and left no open row: the test holds less than it says", trims)
	}
	wantCounted(t, f)
	rows := f.s.store.rows
	f.s.Close()
	g := newFixture(t, func(c *Config) { c.Dir = f.dir })
	if g.s.store.rows != rows {
		t.Errorf("the store opens with %d bytes of rows, and closed with %d", g.s.store.rows, rows)
	}
}

// A trim removes the rows of the first exports as one range of an index.
func TestATrimReadsTheRowsFromAnIndex(t *testing.T) {
	f := newFixture(t, nil)
	for q, index := range map[string]string{
		"DELETE FROM span WHERE seq <= ?":       "span_seq",
		"DELETE FROM model_call WHERE seq <= ?": "model_call_seq",
		"DELETE FROM waiting WHERE seq <= ?":    "waiting_seq",
		"DELETE FROM counted WHERE seq <= ?":    "counted_seq",
		"DELETE FROM served WHERE seq <= ?":     "served_seq",
	} {
		if plan := planOf(t, f, q, 10); !strings.Contains(plan, index) {
			t.Errorf("the plan of %q is %q, want the index %s", q, plan, index)
		}
	}
}

// One trim takes the rows of every export that the excess needs, however
// many: an operator who lowers the bound makes the next export remove the
// whole excess.
func TestATrimTakesTheRowsOfManyExports(t *testing.T) {
	f := newFixture(t, nil)
	for i := range 100 {
		sendSpans(t, f.h, fmt.Sprintf("/ab/t%d", i%7), spansAt(i+1, 1, noon)...)
	}
	f.s.store.maxRows = 1
	sendSpans(t, f.h, "/ab/last", spansAt(1000, 1, noon)...)
	if n := rowCount(t, f, "SELECT count(*) FROM span"); n != 1 {
		t.Errorf("after a trim of 100 exports, the store holds %d spans, want the last one", n)
	}
	wantCounted(t, f)
}

// A span that comes twice holds the row of its first export, and goes with
// it; when it comes again after the trim, it is a new row of that export.
func TestASpanThatComesTwiceGoesWithItsFirstExport(t *testing.T) {
	f := newFixture(t, nil)
	sendSpans(t, f.h, "/ab/t1", spansAt(1, 1, noon)...)
	sendSpans(t, f.h, "/ab/t1", spansAt(1, 1, noon)...)
	if n := rowCount(t, f, "SELECT count(*) FROM arrival"); n != 1 {
		t.Fatalf("a span that comes twice makes %d entries of arrival, want 1", n)
	}
	f.s.store.maxRows = f.s.store.rows
	sendSpans(t, f.h, "/ab/t2", spansAt(2, 1, noon)...)
	if n := rowCount(t, f, "SELECT count(*) FROM span WHERE path = '/ab/t1/'"); n != 0 {
		t.Fatalf("the span of the first export holds %d rows after its export went", n)
	}
	f.s.store.maxRows = 1 << 30
	sendSpans(t, f.h, "/ab/t1", spansAt(1, 1, noon)...)
	if n := rowCount(t, f, "SELECT count(*) FROM span WHERE path = '/ab/t1/' AND seq = (SELECT max(seq) FROM arrival)"); n != 1 {
		t.Errorf("the span that comes again after the trim makes %d rows of its export, want 1", n)
	}
	wantCounted(t, f)
}

// A put that fails after its trim leaves the rows and their size as they were.
func TestAPutThatFailsAfterItsTrimChangesNothing(t *testing.T) {
	f := newFixture(t, nil)
	sendSpans(t, f.h, "/ab/t1", spansAt(1, 3, noon)...)
	if _, err := f.s.store.w.Exec("CREATE TRIGGER fail BEFORE INSERT ON rows_gone BEGIN SELECT RAISE(ABORT, 'a fault'); END"); err != nil {
		t.Fatal(err)
	}
	rows := f.s.store.rows
	f.s.store.maxRows = 1
	if w := export(f.h, "/ab/t2", "Traces", "application/json", tracesOf(spansAt(10, 1, noon)...)); w.Code == http.StatusOK {
		t.Fatal("the put whose trim fails is taken")
	}
	if f.s.store.rows != rows || rowCount(t, f, "SELECT count(*) FROM span") != 3 {
		t.Errorf("after the failed put, the store counts %d bytes of rows, want %d, and holds %d spans, want 3", f.s.store.rows, rows, rowCount(t, f, "SELECT count(*) FROM span"))
	}
	wantCounted(t, f)
}

// rows_after is the latest time of the exports whose rows went, also when a
// later export has an earlier time.
func TestRowsAfterIsTheLatestTimeOfTheExportsThatWent(t *testing.T) {
	f := newFixture(t, nil)
	ctx := t.Context()
	for i, at := range []int64{200, 100} {
		if err := f.s.store.put(ctx, at, "/ab/t1", speakerTask, "traces", []byte("{}"), []tracedSpan{{traceID: traceA, spanID: spanID(i + 1)}}); err != nil {
			t.Fatal(err)
		}
	}
	f.s.store.maxRows = 1
	if err := f.s.store.put(ctx, 300, "/ab/t1", speakerTask, "traces", []byte("{}"), []tracedSpan{{traceID: traceA, spanID: spanID(3)}}); err != nil {
		t.Fatal(err)
	}
	if out := traceOf(t, f.h, "/", `{"trace_id":"`+traceA+`"}`); out.RowsAfter != instant(200) {
		t.Errorf("Trace says %q, want the later time of the two exports that went, %s", out.RowsAfter, instant(200))
	}
}

// A trim that passes only entries whose rows a span moved frees nothing and
// says that no row went.
func TestATrimOfMovedRowsAloneSaysNothingWent(t *testing.T) {
	f := newFixture(t, nil)
	sendAs(t, f.h, "/ab/t1", "Logs", startRecord(), true)
	f.s.store.maxRows = 1
	sendAs(t, f.h, "/ab/t1", "Traces", lifeOfTask(), true)
	if out := traceOf(t, f.h, "/", `{"trace_id":"`+lifeTrace+`"}`); out.RowsAfter != "" || len(out.Spans) != 1 {
		t.Errorf("Trace gives %d spans and says %q, want the span of the life and no time", len(out.Spans), out.RowsAfter)
	}
	wantCounted(t, f)
}

// The id of a span is never used again, also after a trim took the span of
// the greatest id: a cursor of Trace holds an id.
func TestTheIDOfASpanIsNeverUsedAgain(t *testing.T) {
	f := newFixture(t, nil)
	sendSpans(t, f.h, "/ab/t1", spansAt(1, 2, noon)...)
	before := rowCount(t, f, "SELECT max(id) FROM span")
	f.s.store.maxRows = 1
	send(t, f.h, "/ab/t1", call{"m", noon, 1, 1, 1, 1})
	f.s.store.maxRows = 1 << 30
	sendSpans(t, f.h, "/ab/t1", spansAt(10, 1, noon)...)
	if id := rowCount(t, f, "SELECT id FROM span"); id <= before {
		t.Errorf("the span after the trim has the id %d, which a span that went had", id)
	}
}
