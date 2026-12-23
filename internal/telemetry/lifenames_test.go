//go:build cgo

package telemetry

import (
	"database/sql"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
)

// lifeRecord is the record of a task's start, as startRecord is, with the
// label and the realm name that the arguments give: an empty text leaves the
// attribute out.
func lifeRecord(label, realm string) string {
	attr := func(key, value string) string {
		return `{"key":"` + key + `","value":{"stringValue":` + strconv.Quote(value) + `}}`
	}
	var attrs []string
	if label != "" {
		attrs = append(attrs, attr(otlp.TaskLabelAttr, label))
	}
	if realm != "" {
		attrs = append(attrs, attr(otlp.RealmNameAttr, realm))
	}
	return `{"resourceLogs":[{"resource":{"attributes":[]},"scopeLogs":[{"scope":{"name":"sealab.linker"},"logRecords":[{"timeUnixNano":"` +
		strconv.FormatInt(noon.UnixNano(), 10) + `","eventName":"` + otlp.TaskStartedEvent + `","traceId":"` + lifeTrace + `","spanId":"` + lifeSpan +
		`","attributes":[` + strings.Join(attrs, ",") + `]}]}]}]}`
}

// lifeEnd is the span of a task's life with the label and the realm name
// that the arguments give.
func lifeEnd(label, realm string) string {
	attr := func(key, value string) string {
		return `{"key":"` + key + `","value":{"stringValue":` + strconv.Quote(value) + `}}`
	}
	var attrs []string
	if label != "" {
		attrs = append(attrs, attr(otlp.TaskLabelAttr, label))
	}
	if realm != "" {
		attrs = append(attrs, attr(otlp.RealmNameAttr, realm))
	}
	return tracesOf(`{"traceId":"` + lifeTrace + `","spanId":"` + lifeSpan + `","name":"` + otlp.TaskSpanName + `","kind":1,` +
		`"startTimeUnixNano":"` + strconv.FormatInt(noon.UnixNano(), 10) + `","endTimeUnixNano":"` + strconv.FormatInt(noon.Add(time.Minute).UnixNano(), 10) + `",` +
		`"attributes":[` + strings.Join(attrs, ",") + `]}`)
}

// lifeSpans returns the spans of the trace of the life, as the root reads it.
func lifeSpans(t *testing.T, h http.Handler) []Span {
	t.Helper()
	return traceOf(t, h, "/", `{"trace_id":"`+lifeTrace+`"}`).Spans
}

// Trace gives the label and the realm name of a task's life on the open row
// and on the span that replaces it, and on no other span.
func TestTraceGivesTheLabelAndTheRealmNameOfALife(t *testing.T) {
	h, _, _ := newService(t, nil)
	sendAs(t, h, "/ab/t1", "Logs", lifeRecord("bot", "viewnear"), true)
	s := lifeSpans(t, h)
	if len(s) != 1 || !s[0].Open || s[0].Label != "bot" || s[0].RealmName != "viewnear" || s[0].Facts != nil {
		t.Fatalf("Trace gives %+v, want the open row with the label bot, the realm name viewnear and no facts", s)
	}
	sendAs(t, h, "/ab/t1", "Traces", lifeEnd("bot", "viewnear"), true)
	s = lifeSpans(t, h)
	if len(s) != 1 || s[0].Open || s[0].Label != "bot" || s[0].RealmName != "viewnear" || s[0].Facts != nil {
		t.Fatalf("Trace gives %+v, want the ended row with the label bot, the realm name viewnear and no facts", s)
	}

	// Another span of the system has neither member, whatever it states.
	sendAs(t, h, "/ab/t2", "Traces", tracesOf(`{"traceId":"`+lifeTrace+`","spanId":"0000000000000a22","name":"anthropic/Messages","startTimeUnixNano":"1","attributes":[`+
		`{"key":"`+otlp.TaskLabelAttr+`","value":{"stringValue":"bot"}},{"key":"`+otlp.RealmNameAttr+`","value":{"stringValue":"viewnear"}}]}`), true)
	for _, sp := range lifeSpans(t, h) {
		if sp.Name != otlp.TaskSpanName && (sp.Label != "" || sp.RealmName != "" || len(sp.Facts) != 0) {
			t.Errorf("Trace gives %+v for a span that is no life, want no label and no realm name", sp)
		}
	}
}

// A task states a span or a record with the name, the ids and the attributes
// of a life: Trace gives it neither member.
func TestATaskCannotStateTheLabelOrTheRealmNameOfALife(t *testing.T) {
	h, _, _ := newService(t, nil)
	sendAs(t, h, "/ab/t1", "Traces", lifeEnd("forged", "forged"), false)
	sendAs(t, h, "/ab/t1", "Logs", lifeRecord("forged", "forged"), false)
	s := lifeSpans(t, h)
	if len(s) != 1 || s[0].Speaker != "task" {
		t.Fatalf("Trace gives %+v, want the task's span alone", s)
	}
	if s[0].Label != "" || s[0].RealmName != "" || len(s[0].Facts) != 0 {
		t.Errorf("Trace gives %+v for a task's span, want no label, no realm name and no facts", s[0])
	}
}

// A value that is no part of a realm's name is dropped, and the span stays.
func TestAValueThatIsNoPartOfANameIsDropped(t *testing.T) {
	for name, bad := range map[string]string{
		"a comma":        "a,b",
		"an equals sign": "a=b",
		"a newline":      "a\nb",
		"64 bytes":       "a" + strings.Repeat("b", 63),
		"an upper case":  "Bot",
		"a space":        "a b",
	} {
		h, _, _ := newService(t, nil)
		sendAs(t, h, "/ab/t1", "Logs", lifeRecord(bad, "good"), true)
		s := lifeSpans(t, h)
		if len(s) != 1 || s[0].Label != "" || s[0].RealmName != "good" {
			t.Errorf("%s in the label of a record: Trace gives %+v, want the span, no label and the realm name good", name, s)
		}
		sendAs(t, h, "/ab/t1", "Traces", lifeEnd("good", bad), true)
		s = lifeSpans(t, h)
		if len(s) != 1 || s[0].Open || s[0].Label != "good" || s[0].RealmName != "" {
			t.Errorf("%s in the realm name of a span: Trace gives %+v, want the ended span, the label good and no realm name", name, s)
		}
	}
	h, _, _ := newService(t, nil)
	sendAs(t, h, "/ab/t1", "Logs", lifeRecord("a"+strings.Repeat("b", 62), "good"), true)
	if s := lifeSpans(t, h); len(s) != 1 || len(s[0].Label) != 63 {
		t.Errorf("Trace gives %+v, want the label of 63 bytes", s)
	}
}

// A store of the form of now can hold a row of a life that lacks both
// members, as a build before the change wrote it.
func TestARowOfALifeFromBeforeHasNeitherMember(t *testing.T) {
	h, dir, _ := newService(t, nil)
	db, err := sql.Open(storeDriver, "file:"+filepath.Join(dir, storeFile)+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO span(seq, path, speaker, trace_id, span_id, parent, name, start, duration, failed, trace_by, links, facts, open)
		VALUES(1, ?, 'system', ?, ?, '', ?, ?, 0, 0, 'linker', '', '', 1)`, key("/ab/t1"), lifeTrace, lifeSpan, otlp.TaskSpanName, noon.UnixNano()); err != nil {
		t.Fatal(err)
	}
	s := lifeSpans(t, h)
	if len(s) != 1 || !s[0].Open || s[0].Label != "" || s[0].RealmName != "" {
		t.Fatalf("Trace gives %+v, want the open row with neither member", s)
	}
}
