package telemetry

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// A span of a task is one model call of the caller of a connection only when
// its parent, or a span that it links to, is the Linker's span of the
// connection, that span says that the connection led to the path that the
// export came from, and the span starts within the life of the connection.
func TestAServersSpanCountsForTheCallerOfItsConnection(t *testing.T) {
	h, _, _ := newService(t, nil)
	connection := fmt.Sprintf(`{"traceId":%q,"spanId":%q,"name":%q,"kind":1,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[{"key":%q,"value":{"stringValue":"/svc/s1"}}]}`,
		traceA, spanID(1), otlp.ConnectionSpanName, noon.UnixNano(), noon.Add(10*time.Second).UnixNano(), otlp.ServerPathAttr)
	if w := exportAs(h, "/ab/t1", tracesOf(connection), service.SpeakerSystem); w.Code != http.StatusOK {
		t.Fatalf("the Linker's export: %d %s", w.Code, w.Body)
	}
	call := func(id int, parent string, start time.Time, model string) string {
		s := spanOf(traceA, spanID(id), parent, "Messages", start, time.Second, "")
		return s[:len(s)-1] + `,"attributes":[{"key":"gen_ai.response.model","value":{"stringValue":"` + model + `"}},{"key":"gen_ai.usage.output_tokens","value":{"stringValue":"3"}}]}`
	}
	sendSpans(t, h, "/svc/s1",
		call(2, spanID(1), noon.Add(time.Second), "counts"),
		call(3, spanID(1), noon.Add(-time.Second), "before-the-connection"),
		call(4, spanID(1), noon.Add(11*time.Second), "after-the-connection"),
		call(5, "", noon.Add(time.Second), "of-no-connection"))
	sendSpans(t, h, "/svc/other", call(6, spanID(1), noon.Add(time.Second), "from-another-path"))

	w := servicetest.Serve(h, "/", "POST", "/"+readName+"/Usage", `{}`)
	var out readapi.UsageOutput
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("Usage answers %d %s", w.Code, w.Body)
	}
	if len(out.Rows) != 1 || out.Rows[0].Path != "/ab/t1" || out.Rows[0].Model != "counts" || out.Rows[0].Calls != 1 || out.Rows[0].OutputTokens != 3 {
		t.Errorf("Usage gives %+v, want one call of /ab/t1 with the model counts", out.Rows)
	}
}
