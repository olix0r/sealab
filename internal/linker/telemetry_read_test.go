package linker

import (
	"io"
	"net/http"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// The Linker sends the read service no span (a request that speaks as the
// system is the Linker's): the spans go to the intake alone.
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
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.system.(*fakeHost).put(TelemetryReadPath, readStandIn)
		c.system.(*fakeHost).put(TelemetryWritePath, telemetryStandIn(got, http.StatusOK))
	})
	task := socketCaller(socketOf(dir, startTask(t, rootCaller(l), `["/`+serviceA+`","/`+TelemetryReadPath+`"]`)))
	mustCall(t, task, "POST", "/"+serviceA+"/Echo", `{}`)
	mustCall(t, task, "POST", "/"+TelemetryReadPath+"/Traces", `{}`)
	next(t, got)
	time.Sleep(100 * time.Millisecond)
	select {
	case p := <-fromLinker:
		t.Fatalf("the Linker sent %s to the read service, want nothing", p)
	default:
	}
}
