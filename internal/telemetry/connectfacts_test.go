//go:build cgo

package telemetry

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
)

// connectionSent sends the Linker's span id of a connection of caller, with the
// attributes of pairs, which are keys and string values, and with the status.
func connectionSent(t *testing.T, h http.Handler, id int, caller string, status int, pairs ...string) {
	t.Helper()
	var attrs []string
	for i := 0; i < len(pairs); i += 2 {
		v, _ := json.Marshal(pairs[i+1])
		attrs = append(attrs, fmt.Sprintf(`{"key":%q,"value":{"stringValue":%s}}`, pairs[i], v))
	}
	if status != 0 {
		attrs = append(attrs, fmt.Sprintf(`{"key":"http.response.status_code","value":{"intValue":"%d"}}`, status))
	}
	span := fmt.Sprintf(`{"traceId":%q,"spanId":%q,"name":%q,"kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[%s]}`,
		traceA, spanID(id), otlp.ConnectionSpanName, noon.Add(time.Duration(id)*time.Millisecond).UnixNano(), noon.Add(time.Second).UnixNano(), strings.Join(attrs, ","))
	if w := exportAs(h, caller, tracesOf(span), service.SpeakerSystem); w.Code != http.StatusOK {
		t.Fatalf("the span of the connection: %d %s", w.Code, w.Body)
	}
}

// Trace says of the span of a connection what was asked, the two names, the
// status and the reason, and a refusal is an error. A row of an older Linker
// has none of the new facts.
func TestTraceSaysWhatAConnectionAskedAndReached(t *testing.T) {
	// The column facts divides at "," and "=": neither may forge a fact.
	const forged = "/x%2C,refused=500,server.path=/out/in/evil"
	for name, c := range map[string]struct {
		status int
		pairs  []string
		facts  map[string]string
		failed bool
	}{
		"a connection": {101,
			[]string{"url.path", "/svc/messages", "sealab.service", "svc/messages", "sealab.host_service", "bot"},
			map[string]string{"url.path": "/svc/messages", "sealab.service": "svc/messages", "sealab.host_service": "bot", "http.response.status_code": "101"}, false},
		"a name that is none": {404,
			[]string{"url.path", "/svc/mesages", "error.message", "not found"},
			map[string]string{"url.path": "/svc/mesages", "http.response.status_code": "404", "error.message": "not found"}, true},
		"texts with the marks of the column": {400,
			[]string{"url.path", forged, "error.message", "a=b, c"},
			map[string]string{"url.path": forged, "http.response.status_code": "400", "error.message": "a=b, c"}, true},
		"an older Linker's": {101,
			[]string{"sealab.service", "model"},
			map[string]string{"sealab.service": "model", "http.response.status_code": "101"}, false},
		"a row with no status": {0,
			[]string{"sealab.service", "model"},
			map[string]string{"sealab.service": "model"}, false},
		"texts above the bounds": {404,
			[]string{"url.path", "/" + strings.Repeat("a", 3000), "error.message", "\x1b" + strings.Repeat("b", 3000)},
			map[string]string{"url.path": "/" + strings.Repeat("a", 1023), "http.response.status_code": "404", "error.message": "?" + strings.Repeat("b", 511)}, true},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := newService(t, nil)
			connectionSent(t, h, 1, "/out/in/t1", c.status, c.pairs...)
			got := traceOf(t, h, "/out/in", `{"trace_id":"`+traceA+`"}`).Spans
			if len(got) != 1 || !maps.Equal(got[0].Facts, c.facts) || got[0].Error != c.failed {
				t.Errorf("Trace gives %+v, want the facts %v and the error %v", got, c.facts, c.failed)
			}
		})
	}
}

// The server's path is given to a reader whose own path holds it, and relative
// to that path. The path of the question does not count.
func TestTraceGivesTheServersPathOfAConnectionInTheReadersRealmAlone(t *testing.T) {
	h, _, _ := newService(t, nil)
	connectionSent(t, h, 1, "/out/in/t1", 101, otlp.ServerPathAttr, "/out/in/daemon/task")
	connectionSent(t, h, 2, "/out/in/t1", 101, otlp.ServerPathAttr, "/out/inner/task")
	connectionSent(t, h, 3, "/out/in/t1", 101, otlp.ServerPathAttr, "/out")
	for reader, want := range map[string][]string{
		"/":          {"/out/in/daemon/task", "/out/inner/task", "/out"},
		"/out":       {"/in/daemon/task", "/inner/task", "/"},
		"/out/in":    {"/daemon/task", "", ""},
		"/out/in/t1": {"", "", ""},
	} {
		var got []string
		for _, sp := range traceOf(t, h, reader, `{"trace_id":"`+traceA+`"}`).Spans {
			got = append(got, sp.Facts["sealab.server.path"])
		}
		if fmt.Sprintf("%q", got) != fmt.Sprintf("%q", want) {
			t.Errorf("%s reads the server paths %q, want %q", reader, got, want)
		}
	}
}

// The size of the row of a connection's span counts its new texts, and the
// record of the connection does not hold them.
func TestTheTextsOfAConnectionAreCountedInItsRowAndAreInNoRecord(t *testing.T) {
	size := func(pairs ...string) int64 {
		f := newFixture(t, nil)
		connectionSent(t, f.h, 1, "/out/in/t1", 101, append([]string{otlp.ServerPathAttr, "/svc/s1"}, pairs...)...)
		if n := rowCount(t, f, "SELECT count(*) FROM connection WHERE instr(facts, 'aaaa') > 0"); n != 0 {
			t.Errorf("%d records of connections hold the asked path", n)
		}
		return rowCount(t, f, "SELECT sum(bytes) FROM arrival")
	}
	if grew := size("url.path", "/"+strings.Repeat("a", 1000)) - size(); grew < 1000 {
		t.Errorf("an asked path of 1001 bytes adds %d bytes to the size of the rows", grew)
	}
}
