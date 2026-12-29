//go:build cgo

package telemetry

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
)

// taskConnection is a span of a task with the name of the Linker's span of a
// connection and a marked link to the connection span 1, with the attributes.
func taskConnection(id int, attrs []string) string {
	s := spanOf(traceA, spanID(id), "", otlp.ConnectionSpanName, noon.Add(time.Second), time.Second, "")
	return s[:len(s)-1] + `,"links":[{"traceId":"` + traceA + `","spanId":"` + spanID(1) + `","attributes":[{"key":"` + service.ConnectionLinkAttr + `","value":{"boolValue":true}}]}],` +
		`"attributes":[` + strings.Join(attrs, ",") + `]}`
}

func jsonAttr(k, v string) string {
	return fmt.Sprintf(`{"key":%q,"value":{"stringValue":%q}}`, k, v)
}

func factsColumnOf(t *testing.T, f *fixture, id int, speaker string) string {
	t.Helper()
	var facts string
	if err := f.s.store.r.QueryRow("SELECT facts FROM span WHERE span_id = ? AND speaker = ?", spanID(id), speaker).Scan(&facts); err != nil {
		t.Fatal(err)
	}
	return facts
}

// A task that names its span as the Linker names the span of a connection
// gets no more of a row than any span: the first maxSpanFacts facts, one for
// each key. No reader gets them.
func TestATasksSpanNamedForAConnectionHasTheBoundOfAnySpan(t *testing.T) {
	f := newFixture(t, nil)
	asked(t, f.h, 1, "/ab/t1", "/svc/s1", 101)
	attrs := []string{
		jsonAttr(otlp.ServerPathAttr, "/svc/s1"),
		jsonAttr("sealab.service", "a"),
		`{"key":"http.response.status_code","value":{"intValue":"200"}}`,
	}
	for i := range 20 {
		attrs = append(attrs, jsonAttr(fmt.Sprintf("k%02d", i), "of-the-task"), jsonAttr(fmt.Sprintf("k%02d", i), "again"))
	}
	sendSpans(t, f.h, "/svc/s1", taskConnection(2, attrs))
	facts := factsOf(factsColumnOf(t, f, 2, speakerTask))
	if len(facts) != maxSpanFacts || slices.ContainsFunc(facts, func(f service.Fact) bool { return f.Value == "again" || f.Key == serverPathKey && f.Value != "/svc/s1" }) {
		t.Errorf("the row has the facts %v, want the first %d, one for each key", facts, maxSpanFacts)
	}
	for _, scope := range []string{"/ab/t1", "/"} {
		for _, sp := range traceOf(t, f.h, scope, `{"trace_id":"`+traceA+`"}`).Spans {
			if sp.Name == otlp.ConnectionSpanName && len(sp.Facts) != 0 {
				t.Errorf("%s: Trace gives the facts %v", scope, sp.Facts)
			}
		}
	}
	lines := followed(t, f.h, "/ab/t1", `{"once":true}`)
	if len(lines) != 2 {
		t.Fatalf("Follow gives %d lines, want the Linker's span and the call", len(lines))
	}
	if got := string(lines[1].Export); !strings.Contains(got, spanID(2)) || strings.Contains(got, "of-the-task") {
		t.Errorf("Follow gives %s, want the call with no facts", got)
	}
}

// The row of a span, and so what a read of it takes, is bounded whatever a
// sender writes, for a task's span and for each statement of the Linker's
// form.
func TestARowOfAConnectionIsBounded(t *testing.T) {
	long := "/" + strings.Repeat(strings.Repeat("a", 31)+"/", 8)
	long = long[:len(long)-1]
	var attrs []string
	for i := range 3000 {
		switch i % 3 {
		case 0:
			attrs = append(attrs, jsonAttr(otlp.ServerPathAttr, long))
		case 1:
			attrs = append(attrs, jsonAttr("sealab.service", strings.Repeat("n", 256)))
		default:
			attrs = append(attrs, jsonAttr(fmt.Sprintf("k%d", i), strings.Repeat("v", 128)))
		}
	}
	const rowMost, answerMost = 4096, 4096
	f := newFixture(t, nil)
	sendSpans(t, f.h, "/svc/s1", taskConnection(2, attrs))
	if w := exportAs(f.h, "/ab/t1", tracesOf(taskConnection(3, attrs)), service.SpeakerSystem); w.Code != 200 {
		t.Fatalf("the system's span: %d %s", w.Code, w.Body)
	}
	record := fmt.Sprintf(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"eventName":%q,"traceId":%q,"spanId":%q,"attributes":[%s]}]}]}]}`,
		otlp.ConnectionStartedEvent, traceA, spanID(4), strings.Join(attrs, ","))
	if code := exportWith(f.h, "/ab/t1", "Logs", "application/json", record, "", service.SpeakerSystem); code != 200 {
		t.Fatalf("the system's record: %d", code)
	}
	for id, speaker := range map[int]string{2: speakerTask, 3: speakerSystem, 4: speakerSystem} {
		if got := len(factsColumnOf(t, f, id, speaker)); got > rowMost {
			t.Errorf("the row of span %d of the speaker %s has %d bytes of facts", id, speaker, got)
		}
	}
	if got := readOf(t, f.h, "/", "Trace", `{"trace_id":"`+traceA+`"}`); len(got) > answerMost {
		t.Errorf("Trace answers with %d bytes", len(got))
	}
}

// wantCallOfT1 fails the test unless each read endpoint gives /ab/t1 the call
// of the server span id.
func wantCallOfT1(t *testing.T, f *fixture, id int, model string) {
	t.Helper()
	if got := usageCalls(t, f.h); !slices.Equal(got, []string{"/ab/t1 " + model + " 1"}) {
		t.Errorf("Usage gives %q, want one call of /ab/t1", got)
	}
	var found bool
	for _, sp := range traceOf(t, f.h, "/ab/t1", `{"trace_id":"`+traceA+`"}`).Spans {
		found = found || sp.SpanID == spanID(id) && sp.Speaker == speakerServer
	}
	if !found {
		t.Errorf("Trace lacks the call")
	}
	if got := callLines(t, f.h, "/ab", "/svc/model"); len(got) != 1 || !strings.HasPrefix(got[0], "/t1 ") {
		t.Errorf("Calls gives %q, want the call of /t1", got)
	}
	lines := followed(t, f.h, "/ab/t1", `{"once":true,"last":1}`)
	if len(lines) != 1 || !strings.Contains(string(lines[0].Export), spanID(id)) {
		t.Errorf("Follow gives %+v, want the call", lines)
	}
}

// The bound of the rows takes the Linker's span of a connection, and the
// record of the connection stays: a call on it counts for its caller.
func TestACallCountsAfterTheRowOfItsConnectionWent(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.MaxRowsBytes = 20000 })
	asked(t, f.h, 1, "/ab/t1", "/svc/s1", 101)
	for i := range 100 {
		sendSpans(t, f.h, "/cd/t2", spansAt(100+10*i, 10, noon)...)
	}
	if n := rowCount(t, f, "SELECT count(*) FROM span WHERE name = ?", otlp.ConnectionSpanName); n != 0 {
		t.Fatalf("the row of the connection did not go: %d", n)
	}
	sendSpans(t, f.h, "/svc/s1", servedSpan(2, 1, "counts"))
	wantCallOfT1(t, f, 2, "counts")
}

// The records of connections have a bound of their own, a count. A call
// refreshes its record, so the record unused the longest goes first, and a
// call whose record went counts for nobody.
func TestTheRecordUnusedTheLongestGoes(t *testing.T) {
	f := newFixture(t, nil)
	f.s.store.maxConnections = 2
	asked(t, f.h, 1, "/ab/t1", "/svc/s1", 101)
	asked(t, f.h, 8, "/cd/t2", "/svc/s1", 101)
	sendSpans(t, f.h, "/svc/s1", servedSpan(2, 1, "first"))
	asked(t, f.h, 9, "/ef/t3", "/svc/s1", 101)
	if n := rowCount(t, f, "SELECT count(*) FROM connection"); n != 2 {
		t.Errorf("the store holds %d records, want 2", n)
	}
	sendSpans(t, f.h, "/svc/s1", servedSpan(3, 1, "of-t1"), servedSpan(4, 8, "of-t2"), servedSpan(5, 9, "of-t3"))
	want := []string{"/ab/t1 first 1", "/ab/t1 of-t1 1", "/ef/t3 of-t3 1"}
	if got := usageCalls(t, f.h); !slices.Equal(got, want) {
		t.Errorf("Usage gives %q, want %q", got, want)
	}
}

// A refused ask gives no connection, so it has no record and takes no place.
func TestARefusedAskHasNoRecord(t *testing.T) {
	f := newFixture(t, nil)
	asked(t, f.h, 1, "/ab/t1", "/svc/s1", 503)
	if n := rowCount(t, f, "SELECT count(*) FROM connection"); n != 0 {
		t.Errorf("the store holds %d records, want none", n)
	}
}

// A program of a task makes no record of a connection.
func TestOnlyTheSystemWritesTheRecordsOfConnections(t *testing.T) {
	f := newFixture(t, nil)
	sendSpans(t, f.h, "/ab/t1", spanOf(traceA, spanID(1), "", otlp.ConnectionSpanName, noon, time.Second, ""))
	if n := rowCount(t, f, "SELECT count(*) FROM connection"); n != 0 {
		t.Errorf("the store holds %d records, want none", n)
	}
}

// A store file with no table of connections gets one at its open, filled from
// the rows of the spans of the connections.
func TestAStoreWithNoRecordsGetsThemFromItsSpans(t *testing.T) {
	f := newFixture(t, nil)
	asked(t, f.h, 1, "/ab/t1", "/svc/s1", 101)
	asked(t, f.h, 8, "/cd/t2", "/svc/s1", 503)
	sendSpans(t, f.h, "/ab/t1", spanOf(traceA, spanID(9), "", otlp.ConnectionSpanName, noon, time.Second, ""))
	if _, err := f.s.store.w.Exec("DROP TABLE connection"); err != nil {
		t.Fatal(err)
	}
	f.s.Close()
	g := newFixture(t, func(c *Config) { c.Dir = f.dir })
	if n := rowCount(t, g, "SELECT count(*) FROM connection"); n != 1 {
		t.Errorf("the store holds %d records, want the one of the connection", n)
	}
	sendSpans(t, g.h, "/svc/s1", servedSpan(2, 1, "counts"))
	if got := usageCalls(t, g.h); !slices.Equal(got, []string{"/ab/t1 counts 1"}) {
		t.Errorf("Usage gives %q, want one call of /ab/t1", got)
	}
}
