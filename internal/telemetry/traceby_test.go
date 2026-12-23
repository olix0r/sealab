//go:build cgo

package telemetry

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// markedBy returns span with the attribute that says who chose its trace.
func markedBy(span, by string) string {
	return strings.Replace(span, `"attributes":[`, `"attributes":[{"key":"sealab.trace_by","value":{"stringValue":"`+by+`"}},`, 1)
}

// Trace says, for a span of the system's, who chose the trace that the span
// is in, as the Linker states it on the span. The word is one of three. A
// span that a task sent has none, whatever the task states: a task chooses
// each member of its own span.
func TestTraceSaysWhoChoseTheTraceOfASpanOfTheSystems(t *testing.T) {
	h, _, _ := newService(t, nil)
	at := noon
	var body []string
	for i, by := range []string{"linker", "client", "maker", "task", "Linker", ""} {
		sp := spanOf(traceA, spanID(i+1), "", "a/B", at.Add(time.Duration(i)*time.Second), time.Second, "")
		if by != "" {
			sp = markedBy(sp, by)
		}
		body = append(body, sp)
	}
	if w := exportAs(h, "/ab/t1", tracesOf(body...), service.SpeakerSystem); w.Code != http.StatusOK {
		t.Fatalf("the Linker's export: %d %s", w.Code, w.Body)
	}
	// A task states the word on a span of its own.
	if w := exportAs(h, "/ab/t1", tracesOf(markedBy(spanOf(traceA, spanID(9), "", "a task's own", at.Add(time.Minute), time.Second, ""), "linker"))); w.Code != http.StatusOK {
		t.Fatalf("the task's export: %d %s", w.Code, w.Body)
	}
	w := servicetest.Serve(h, "/", "POST", "/"+readName+"/Trace", `{"trace_id":"`+traceA+`"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("Trace: %d %s", w.Code, w.Body)
	}
	var out struct {
		Spans []map[string]any `json:"spans"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Spans) != 7 {
		t.Fatalf("Trace gives %d spans, want 7: %s", len(out.Spans), w.Body)
	}
	for i, want := range []any{"linker", "client", "maker", nil, nil, nil, nil} {
		if got := out.Spans[i]["trace_by"]; got != want {
			t.Errorf("span %d, %v of the speaker %v, has trace_by %v, want %v", i, out.Spans[i]["name"], out.Spans[i]["speaker"], got, want)
		}
	}
}

// The service reads the word under the one name of its attribute, and a
// span that comes twice keeps the word of its first export: a span is one
// by its trace, its id, its path and its speaker.
func TestTheWordOfATraceIsReadUnderItsNameAndKeptFromTheFirstExport(t *testing.T) {
	h, _, _ := newService(t, nil)
	other := strings.Replace(markedBy(spanOf(traceA, spanID(1), "", "a/B", noon, time.Second, ""), "linker"), "sealab.trace_by", "Sealab.Trace_By", 1)
	twice := spanOf(traceA, spanID(2), "", "a/C", noon.Add(time.Second), time.Second, "")
	for _, body := range []string{tracesOf(other, markedBy(twice, "client")), tracesOf(markedBy(twice, "linker"))} {
		if w := exportAs(h, "/ab/t1", body, service.SpeakerSystem); w.Code != http.StatusOK {
			t.Fatalf("the Linker's export: %d %s", w.Code, w.Body)
		}
	}
	out := traceOf(t, h, "/", `{"trace_id":"`+traceA+`"}`)
	if len(out.Spans) != 2 || out.Spans[0].TraceBy != "" || out.Spans[1].TraceBy != "client" {
		t.Fatalf("Trace gives %+v, want two spans: one with no word, and one with the word client of its first export", out.Spans)
	}
}

// A store of another form is refused at the open: form 1 kept no word of
// who chose a trace, form 2 no links, form 3 no mark of an open row, form 4
// no sizes of the rows of an export, forms 5 and 6 are of builds that were
// never merged, with other tables, and a later form is one that this program
// does not know.
func TestAStoreOfAFormBeforeIsRefused(t *testing.T) {
	for form, span := range map[int]string{
		1:             `CREATE TABLE span(id INTEGER PRIMARY KEY, seq INTEGER NOT NULL, path TEXT NOT NULL, speaker TEXT NOT NULL, trace_id TEXT NOT NULL, span_id TEXT NOT NULL, parent TEXT NOT NULL, name TEXT NOT NULL, start INTEGER NOT NULL, duration INTEGER NOT NULL, failed INTEGER NOT NULL) STRICT`,
		storeForm + 1: schema,
		2:             `CREATE TABLE span(id INTEGER PRIMARY KEY, seq INTEGER NOT NULL, path TEXT NOT NULL, speaker TEXT NOT NULL, trace_id TEXT NOT NULL, span_id TEXT NOT NULL, parent TEXT NOT NULL, name TEXT NOT NULL, start INTEGER NOT NULL, duration INTEGER NOT NULL, failed INTEGER NOT NULL, trace_by TEXT NOT NULL) STRICT`,
		3:             `CREATE TABLE span(id INTEGER PRIMARY KEY, seq INTEGER NOT NULL, path TEXT NOT NULL, speaker TEXT NOT NULL, trace_id TEXT NOT NULL, span_id TEXT NOT NULL, parent TEXT NOT NULL, name TEXT NOT NULL, start INTEGER NOT NULL, duration INTEGER NOT NULL, failed INTEGER NOT NULL, trace_by TEXT NOT NULL, links TEXT NOT NULL) STRICT`,
		5:             `CREATE TABLE span(id INTEGER PRIMARY KEY, seq INTEGER NOT NULL, ends INTEGER NOT NULL, size INTEGER NOT NULL) STRICT`,
		6:             `CREATE TABLE span(id INTEGER PRIMARY KEY, seq INTEGER NOT NULL, taken INTEGER NOT NULL, size INTEGER NOT NULL) STRICT`,
		4:             `CREATE TABLE span(id INTEGER PRIMARY KEY, seq INTEGER NOT NULL, path TEXT NOT NULL, speaker TEXT NOT NULL, trace_id TEXT NOT NULL, span_id TEXT NOT NULL, parent TEXT NOT NULL, name TEXT NOT NULL, start INTEGER NOT NULL, duration INTEGER NOT NULL, failed INTEGER NOT NULL, trace_by TEXT NOT NULL, links TEXT NOT NULL, open INTEGER NOT NULL) STRICT`,
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, storeFile)
		db, err := sql.Open(storeDriver, "file:"+path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(span + "; PRAGMA user_version = " + strconv.Itoa(form)); err != nil {
			t.Fatal(err)
		}
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		if s, err := openStore(dir, 1<<20, 1<<20); err == nil {
			s.close()
			t.Fatalf("a store of the form %d opens", form)
		} else if !strings.Contains(err.Error(), path) {
			t.Fatalf("the open of the form %d fails with %q, want a message that names %s", form, err, path)
		}
	}
}
