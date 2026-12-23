//go:build cgo

package telemetry

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
)

// The ids of the span of a task's life in these tests. The record of the
// start names lifeParent, and the span of the life names endParent and
// links to linkedSpan, so that a row that took only part of the span keeps
// a column of the record.
const (
	lifeTrace  = "4bf92f3577b34da6a3ce929d0e0e4736"
	lifeSpan   = "0000000000000a11"
	lifeParent = "00000000000000a1"
	endParent  = "00000000000000b2"
	linkedSpan = "00000000000000c3"
)

// startRecord is the Linker's record of a task's start, at noon, with the
// ids of the span of the task's life and its parent.
func startRecord() string {
	return `{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"sealab-linker"}}]},` +
		`"scopeLogs":[{"scope":{"name":"sealab.linker"},"logRecords":[{"timeUnixNano":"` + strconv.FormatInt(noon.UnixNano(), 10) + `",` +
		`"eventName":"` + otlp.TaskStartedEvent + `","severityNumber":9,"traceId":"` + lifeTrace + `","spanId":"` + lifeSpan + `",` +
		`"attributes":[{"key":"sealab.task.label","value":{"stringValue":"bot"}},` +
		`{"key":"` + service.TraceByAttr + `","value":{"stringValue":"linker"}},` +
		`{"key":"` + otlp.ParentSpanAttr + `","value":{"stringValue":"` + lifeParent + `"}}]}]}]}]}`
}

// lifeOfTask is a span with the ids of the span of the task's life, which
// differs from the record of the start in every column that a row holds:
// another parent, name, start and word, a link, and an end a minute after
// its start, with an error.
func lifeOfTask() string {
	return tracesOf(`{"traceId":"` + lifeTrace + `","spanId":"` + lifeSpan + `","parentSpanId":"` + endParent + `","name":"task.ended","kind":1,` +
		`"startTimeUnixNano":"` + strconv.FormatInt(noon.Add(time.Second).UnixNano(), 10) + `","endTimeUnixNano":"` + strconv.FormatInt(noon.Add(time.Second+time.Minute).UnixNano(), 10) + `",` +
		`"links":[{"traceId":"` + lifeTrace + `","spanId":"` + linkedSpan + `"}],` +
		`"attributes":[{"key":"` + service.TraceByAttr + `","value":{"stringValue":"client"}}],"status":{"code":2}}`)
}

// wantLifeOfTask fails the test unless s is the row of lifeOfTask, whole.
func wantLifeOfTask(t *testing.T, s Span) {
	t.Helper()
	if s.Open || s.DurationNS != int64(time.Minute) || !s.Error || s.ParentSpanID != endParent || s.Name != "task.ended" ||
		s.Start != instant(noon.Add(time.Second).UnixNano()) || s.TraceBy != "client" || len(s.Links) != 1 || s.Links[0].SpanID != linkedSpan {
		t.Errorf("Trace gives %+v, want the span of the life whole, with its end, in place of the open row", s)
	}
}

// sendAs sends one export to endpoint from the path scope, as the system
// when system is set, and fails the test unless the service takes it.
func sendAs(t *testing.T, h http.Handler, scope, endpoint, body string, system bool) {
	t.Helper()
	r := servicetest.NewRequest(scope, "POST", "/"+svcName+"/"+endpoint, body)
	r.Header.Set("Content-Type", "application/json")
	if system {
		r.Header.Set(service.SpeakerHeader, service.SpeakerSystem)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("the export to %s from %s: the answer is %d %s", endpoint, scope, w.Code, w.Body)
	}
}

// The store makes a row of the Linker's record of a task's start: the span
// of the task's life, with no end. Trace gives it as open, with its parent,
// the word of its trace and no duration. The span of the life, when it
// comes, takes the row's place: one row, with its end.
func TestTheRecordOfATasksStartIsASpanWithNoEnd(t *testing.T) {
	h, _, _ := newService(t, nil)
	sendAs(t, h, "/ab/t1", "Logs", startRecord(), true)
	out := traceOf(t, h, "/", `{"trace_id":"`+lifeTrace+`"}`)
	if len(out.Spans) != 1 {
		t.Fatalf("Trace gives %v, want the open span of the task's life", out.Spans)
	}
	if s := out.Spans[0]; !s.Open || s.Name != "sealab.task" || s.SpanID != lifeSpan || s.ParentSpanID != lifeParent || s.Speaker != "system" || s.TraceBy != "linker" || s.DurationNS != 0 || s.Error || s.Path != "/ab/t1" {
		t.Errorf("Trace gives %+v, want the open span task %s below %s of /ab/t1, with no duration, of the system and the word linker", s, lifeSpan, lifeParent)
	}
	sendAs(t, h, "/ab/t1", "Traces", lifeOfTask(), true)
	out = traceOf(t, h, "/", `{"trace_id":"`+lifeTrace+`"}`)
	if len(out.Spans) != 1 {
		t.Fatalf("Trace gives %v, want the one span of the task's life", out.Spans)
	}
	wantLifeOfTask(t, out.Spans[0])
	// A record that comes again changes nothing.
	sendAs(t, h, "/ab/t1", "Logs", startRecord(), true)
	if s := traceOf(t, h, "/", `{"trace_id":"`+lifeTrace+`"}`).Spans; len(s) != 1 {
		t.Errorf("after the record came again, Trace gives %+v, want the span with its end", s)
	} else {
		wantLifeOfTask(t, s[0])
	}
}

// The span of the life can come before the record of the start: the record
// then makes no row, and the span stays as it came.
func TestARecordOfAStartAfterItsSpanMakesNoRow(t *testing.T) {
	h, _, _ := newService(t, nil)
	sendAs(t, h, "/ab/t1", "Traces", lifeOfTask(), true)
	sendAs(t, h, "/ab/t1", "Logs", startRecord(), true)
	if s := traceOf(t, h, "/", `{"trace_id":"`+lifeTrace+`"}`).Spans; len(s) != 1 {
		t.Errorf("Trace gives %+v, want the span of the life alone, with its end", s)
	} else {
		wantLifeOfTask(t, s[0])
	}
}

// A task's own log record with the same event name and ids makes no row,
// and a task's span with the ids of the system's open row does not take its
// place: the system's row stays open, and the task's span is a row of its
// own.
func TestATaskMakesNoOpenRowAndTakesNoneOver(t *testing.T) {
	h, _, _ := newService(t, nil)
	sendAs(t, h, "/ab/t1", "Logs", startRecord(), false)
	if s := traceOf(t, h, "/", `{"trace_id":"`+lifeTrace+`"}`).Spans; len(s) != 0 {
		t.Fatalf("a task's record makes the rows %+v, want none", s)
	}
	sendAs(t, h, "/ab/t1", "Logs", startRecord(), true)
	sendAs(t, h, "/ab/t1", "Traces", lifeOfTask(), false)
	s := traceOf(t, h, "/", `{"trace_id":"`+lifeTrace+`"}`).Spans
	if len(s) != 2 {
		t.Fatalf("Trace gives %+v, want the system's open row and the task's span", s)
	}
	for _, sp := range s {
		if (sp.Speaker == "system") != sp.Open {
			t.Errorf("Trace gives %+v: want the system's row open and the task's ended", sp)
		}
	}
}
