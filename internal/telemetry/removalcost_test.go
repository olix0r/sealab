//go:build cgo

package telemetry

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// A removal reads the exports that go and no others: a read of an index of
// every export makes the cost of a write at the bound grow with the count of
// exports. The store has no ANALYZE, as a store in use has none.
func TestARemovalNotesTheExportsThatGoAndReadsNoOther(t *testing.T) {
	f := newFixture(t, nil)
	rows, err := f.s.store.w.Query("EXPLAIN QUERY PLAN "+goneInsert, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(plan, "; "); !strings.Contains(got, "SEARCH export USING INTEGER PRIMARY KEY (rowid<?)") || strings.Contains(got, "SCAN export") {
		t.Fatalf("the plan of the note of a removal is %q, want the range of seq alone", got)
	}
}

// BenchmarkAWriteAtTheBounds is one write of an export of one span to a store
// whose exports and rows are both at their bounds, so that each write removes
// the oldest export and the rows of one. The store holds the given count of
// exports: 3730000 is the order of a store at the default bounds with
// small exports. It is in TMPDIR, whose disk sets the time.
func BenchmarkAWriteAtTheBounds(b *testing.B) {
	for _, exports := range []int{20000, 3730000} {
		b.Run(fmt.Sprintf("exports=%d", exports), func(b *testing.B) { writeAtTheBounds(b, exports) })
	}
}

func writeAtTheBounds(b *testing.B, exports int) {
	s, err := openStore(b.TempDir(), 1<<62, 1<<62)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { s.close() })
	const paths = 64
	body := []byte(strings.Repeat("x", 144))
	span := func(n int) tracedSpan {
		return tracedSpan{traceID: fmt.Sprintf("%032x", n), spanID: fmt.Sprintf("%016x", n), name: "Echo", start: int64(n), duration: 1}
	}
	size := spanSize("/ab/t00/", speakerTask, span(1))
	// The store is filled by SQL, in one transaction: a put for each export
	// takes minutes.
	const count = "WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i < ?1) "
	tx, err := s.w.Begin()
	if err != nil {
		b.Fatal(err)
	}
	defer tx.Rollback()
	for _, q := range []struct {
		text string
		args []any
	}{
		{count + "INSERT INTO export(seq, at, path, signal, bytes, body) SELECT i, i, printf('/ab/t%02d/', i % ?2), 'Traces', length(?3), ?3 FROM n", []any{exports, paths, string(body)}},
		{count + "INSERT INTO span(seq, path, speaker, trace_id, span_id, parent, name, start, duration, failed, trace_by, links, facts, open) SELECT i, printf('/ab/t%02d/', i % ?2), ?3, printf('%032x', i), printf('%016x', i), '', 'Echo', i, 1, 0, '', '', '', 0 FROM n", []any{exports, paths, speakerTask}},
		{count + "INSERT INTO arrival(seq, at, bytes) SELECT i, i, ?2 FROM n", []any{exports, size}},
	} {
		if _, err := tx.Exec(q.text, q.args...); err != nil {
			b.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	s.total, s.rows = int64(exports*len(body)), int64(exports)*size
	s.maxBytes, s.maxRows = s.total, s.rows
	n := exports
	for b.Loop() {
		n++
		if err := s.put(context.Background(), int64(n), fmt.Sprintf("/ab/t%02d", n%paths), speakerTask, "Traces", body, []tracedSpan{span(n)}); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	// Both removals ran: the oldest export and its rows are gone.
	var first, rows int64
	if err := s.r.QueryRow("SELECT (SELECT min(seq) FROM export), (SELECT min(seq) FROM span)").Scan(&first, &rows); err != nil {
		b.Fatal(err)
	}
	if first == 1 || rows == 1 {
		b.Fatalf("the oldest export is %d and the oldest row is of %d: the store was not at its bounds", first, rows)
	}
}
