//go:build cgo

package telemetry

import (
	"database/sql"
	_ "embed"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

// schema-main.sql is the schema of a release that had no table of a server's
// calls, in the same form of the store.
//
//go:embed testdata/schema-main.sql
var schemaOfMain string

// A store that the release before made opens: it gets the tables that it lacks,
// keeps its rows, and counts a server's call from then on.
func TestAStoreOfTheReleaseBeforeOpensAndGetsTheNewTables(t *testing.T) {
	dir := t.TempDir()
	db, err := sql.Open(storeDriver, "file:"+filepath.Join(dir, storeFile))
	if err != nil {
		t.Fatal(err)
	}
	body := tracesOf(spanOf(traceA, spanID(9), "", "old", noon, time.Second, ""))
	for _, q := range []string{
		schemaOfMain,
		"PRAGMA user_version = 8",
		fmt.Sprintf("INSERT INTO export(seq, at, path, signal, bytes, body) VALUES(1, %d, '/ab/t1/', 'traces', %d, '%s')", noon.UnixNano(), len(body), body),
		fmt.Sprintf("INSERT INTO span(seq, path, speaker, trace_id, span_id, parent, name, start, duration, failed, trace_by, links, facts, open) VALUES(1, '/ab/t1/', 'task', '%s', '%s', '', 'old', %d, 1, 0, '', '', '', 0)", traceA, spanID(9), noon.UnixNano()),
		fmt.Sprintf("INSERT INTO model_call(seq, at, path, model, output, trace_id) VALUES(1, %d, '/ab/t1/', 'of-before', 1, '%s')", noon.UnixNano(), traceA),
		fmt.Sprintf("INSERT INTO arrival(seq, at, bytes) VALUES(1, %d, 100)", noon.UnixNano()),
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	h, _, _ := newService(t, func(c *Config) { c.Dir = dir })
	connectionBegins(t, h, "/ab/t1", "/svc/s1")
	sendSpans(t, h, "/svc/s1", linkedCall(2, 1, true, noon.Add(time.Second), "of-after"))
	want := []string{"/ab/t1 of-after 1", "/ab/t1 of-before 1"}
	if got := usageCalls(t, h); !slices.Equal(got, want) {
		t.Errorf("Usage gives %q, want %q", got, want)
	}
	want = []string{fmt.Sprintf("/t1 model Messages %s %s", traceA, spanID(2))}
	if got := callLines(t, h, "/ab", "model"); !slices.Equal(got, want) {
		t.Errorf("Calls gives %q, want %q", got, want)
	}
	if got := traceLines(t, h, "/ab", traceA); !slices.Contains(got, "task /t1 old") {
		t.Errorf("Trace gives %q, want the span of the store among them", got)
	}
}
