package linker

import (
	"io"
	"net/http"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/service"
)

// The Linker sends the read service no span (a request that speaks as the
// system is the Linker's): a host that has it and not the
// intake gets no span, and a host that has both sends the spans to the intake
// alone.
func TestTheLinkerSendsNoSpanToTheReadService(t *testing.T) {
	got := make(chan sent, 16)
	fromLinker := make(chan string, 16)
	readStandIn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(service.SpeakerHeader) == service.SpeakerSystem {
			fromLinker <- r.URL.Path
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, "{}")
	})
	var table *fakeHost
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		table = c.Services.(*fakeHost)
		table.put(host.TelemetryReadName, readStandIn)
	})
	task := socketCaller(socketOf(dir, startTask(t, rootCaller(l), `["/`+serviceA+`","/`+host.TelemetryReadName+`"]`)))
	for range 3 {
		mustCall(t, task, "POST", "/"+serviceA+"/Echo", `{}`)
		mustCall(t, task, "POST", "/"+host.TelemetryReadName+"/Traces", `{}`)
	}
	if n := len(l.spans.queue); n != 0 || l.spans.dropped.Load() != 0 {
		t.Fatalf("with the read service alone, %d spans wait and %d are dropped, want none made", n, l.spans.dropped.Load())
	}
	table.put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
	mustCall(t, task, "POST", "/"+serviceA+"/Echo", `{}`)
	mustCall(t, task, "POST", "/"+host.TelemetryReadName+"/Traces", `{}`)
	next(t, got)
	time.Sleep(100 * time.Millisecond)
	select {
	case p := <-fromLinker:
		t.Fatalf("the Linker sent %s to the read service, want nothing", p)
	default:
	}
}
