//go:build cgo

package top

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/telemetry"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
	"tangled.org/olix0r.net/sealab/service"
)

// The line of a task that called a model by its tether says the calls, the
// tokens and the model as the line of a task that called by the relay does,
// both from the Usage of the real telemetry service.
func TestTheLineOfATaskShowsACallByTheTetherAsOneByTheRelay(t *testing.T) {
	tel, err := telemetry.New(telemetry.Config{Name: "sealab.telemetry.write", ReadName: "sealab.telemetry.read", Dir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tel.Close() })
	h := service.Handler(append(tel.Services(), tel.ReadServices()...)...)
	send := func(scope, speaker, span string) {
		t.Helper()
		r := httptest.NewRequest("POST", "http://sealab/sealab.telemetry.write/Traces", strings.NewReader(`{"resourceSpans":[{"scopeSpans":[{"spans":[`+span+`]}]}]}`))
		r.Header.Set(service.ScopeHeader, scope)
		r.Header.Set("Content-Type", "application/json")
		if speaker != "" {
			r.Header.Set(service.SpeakerHeader, speaker)
		}
		w := httptest.NewRecorder()
		if h.ServeHTTP(w, r); w.Code != http.StatusOK {
			t.Fatalf("the export: %d %s", w.Code, w.Body)
		}
	}
	const connection = "00000000000000c1"
	at := noon.UnixNano()
	facts := `{"key":"gen_ai.response.model","value":{"stringValue":"big"}},{"key":"gen_ai.usage.input_tokens","value":{"intValue":"100"}},{"key":"gen_ai.usage.output_tokens","value":{"intValue":"7"}}`
	// The lead calls by its tether: the Linker states the connection, and the
	// server, which is no task of the realm, states the call.
	send(leadPath, service.SpeakerSystem, fmt.Sprintf(`{"traceId":%q,"spanId":%q,"name":%q,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[{"key":"sealab.service","value":{"stringValue":"model"}},{"key":%q,"value":{"stringValue":"/srv/s1"}}]}`,
		traceA, connection, otlp.ConnectionSpanName, at, at+2e9, otlp.ServerPathAttr))
	send("/srv/s1", "", fmt.Sprintf(`{"traceId":%q,"spanId":%q,"name":"model/Messages","startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[%s],"links":[{"traceId":%q,"spanId":%q,"attributes":[{"key":%q,"value":{"boolValue":true}}]}]}`,
		traceA, sid(2), at+1e9, at+2e9, facts, traceA, connection, service.ConnectionLinkAttr))
	// The other task calls by the relay: the Linker states the call.
	send("/rrrr0001/tttt0002", service.SpeakerSystem, fmt.Sprintf(`{"traceId":%q,"spanId":%q,"name":"model/Messages","startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[{"key":"sealab.service","value":{"stringValue":"model"}},%s]}`,
		traceB, sid(3), at, at+1e9, facts))

	lists := teamHost()
	lists.usageBy = func(in readapi.UsageInput) (out readapi.UsageOutput) {
		body, _ := json.Marshal(in)
		r := httptest.NewRequest("POST", "http://sealab/sealab.telemetry.read/Usage", strings.NewReader(string(body)))
		r.Header.Set(service.ScopeHeader, "/")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	sim, _ := screen(t, serveHost(t, lists))
	wait(t, sim, "tttt0001   lead", "1", "100", "7", "big")
	// The other task has ended: the key e shows it.
	key(sim, tcell.KeyRune, 'e')
	wait(t, sim, "tttt0002", "1", "100", "7", "big")
}
