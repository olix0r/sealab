//go:build cgo

package telemetry

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// exportAs sends one export of traces as the Linker sends its own: with the
// path that the export is about, and the speaker header with each value.
func exportAs(h http.Handler, scope, body string, speaker ...string) *httptest.ResponseRecorder {
	r := servicetest.NewRequest(scope, "POST", "/"+svcName+"/Traces", body)
	r.Header.Set("Content-Type", "application/json")
	for _, v := range speaker {
		r.Header.Add(service.SpeakerHeader, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// An export that the Linker states as the system's has the speaker system
// on its resources, with the path that the Linker gave. An export with no
// such header from the same path is a task's. Any other value of the header
// is refused: the Linker sends one value, and no caller sends any.
func TestTheLinkersOwnExportHasTheSpeakerSystem(t *testing.T) {
	h, dir, _ := newService(t, nil)
	body := tracesOf(spanOf(traceA, spanID(1), "", "anthropic/Messages", noon, time.Second, ""))
	if w := exportAs(h, "/ab/t1", body, service.SpeakerSystem); w.Code != http.StatusOK {
		t.Fatalf("the Linker's export: %d %s", w.Code, w.Body)
	}
	if w := exportAs(h, "/ab/t1", body); w.Code != http.StatusOK {
		t.Fatalf("the task's export: %d %s", w.Code, w.Body)
	}
	lines := kept(t, dir, "traces")
	if len(lines) != 2 {
		t.Fatalf("the store holds %d exports, want 2", len(lines))
	}
	for i, want := range []string{"system", "task"} {
		attrs, _ := attributes(t, lines[i], "resourceSpans", 0)
		if attrs[speakerAttr] != want || attrs[pathAttr] != "/ab/t1" {
			t.Errorf("export %d has the speaker %q and the path %q, want %s and /ab/t1", i, attrs[speakerAttr], attrs[pathAttr], want)
		}
	}
	for name, speaker := range map[string][]string{
		"another speaker": {"task"},
		"an empty value":  {""},
		"two values":      {service.SpeakerSystem, service.SpeakerSystem},
		"upper case":      {"System"},
	} {
		if w := exportAs(h, "/ab/t1", body, speaker...); w.Code != http.StatusBadRequest {
			t.Errorf("%s: the answer is %d %s, want invalid_argument", name, w.Code, w.Body)
		}
	}
	if got := len(keptRaw(t, dir, "traces")); got != 2 {
		t.Errorf("the store holds %d exports after the refusals, want 2", got)
	}
}

// Trace says who stated each span. A span of the system's and a span of a
// task's are two spans, also with one id and one path: a task that sends
// the id of the Linker's span, before the Linker or after it, does not take
// its place.
func TestTraceSaysWhoStatedEachSpan(t *testing.T) {
	h, _, _ := newService(t, nil)
	forged := tracesOf(spanOf(traceA, spanID(1), "", "a task's own", noon, time.Second, ""))
	if w := exportAs(h, "/ab/t1", forged); w.Code != http.StatusOK {
		t.Fatalf("the task's export: %d %s", w.Code, w.Body)
	}
	if w := exportAs(h, "/ab/t1", tracesOf(spanOf(traceA, spanID(1), "", "anthropic/Messages", noon.Add(time.Second), time.Second, "")), service.SpeakerSystem); w.Code != http.StatusOK {
		t.Fatalf("the Linker's export: %d %s", w.Code, w.Body)
	}
	// Each comes once more, and stays one span.
	exportAs(h, "/ab/t1", forged)
	out := traceOf(t, h, "/", `{"trace_id":"`+traceA+`"}`)
	var got []string
	for _, s := range out.Spans {
		got = append(got, s.Speaker+" "+s.Path+" "+s.SpanID+" "+s.Name)
	}
	want := []string{
		"task /ab/t1 " + spanID(1) + " a task's own",
		"system /ab/t1 " + spanID(1) + " anthropic/Messages",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("the spans are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
