package linker

import (
	"net/http"
	"strings"
	"testing"
)

// The Linker makes and reserves no name below /s. The root binds the intake of
// telemetry as the job /s/telemetry as it binds any path, and takes it away.
func TestTheRootBindsAJobAsAnyPath(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	jobs := func() (held []string) {
		for _, n := range heldNames(t, root) {
			if n == "/s" || strings.HasPrefix(n, "/s/") {
				held = append(held, n)
			}
		}
		return held
	}
	if got := jobs(); got != nil {
		t.Fatalf("the Linker makes %v", got)
	}
	bind := func(body string) { callOK(t, root, realmSvc+"/Bind", body) }
	bind(`{"bind":{"/s/telemetry":"./sys/telemetry/write"}}`)
	// A second bind of a local path is refused, and changes nothing.
	refusedWith(t, root, realmSvc+"/Bind", `{"bind":{"/s/telemetry":"./sys/telemetry/write"}}`, "already_exists")
	bind(`{"unbind":{"bind":["/s/telemetry"]}}`)
	bind(`{"bind":{"/s/telemetry":"./sys/task"}}`)
	bind(`{"unbind":{"bind":["/s/telemetry"]}}`)
	if a := mustCall(t, root, "GET", "/s/telemetry", ""); a.status != http.StatusNotFound || jobs() != nil {
		t.Errorf("after the unbind GET /s/telemetry answers %d %s, and the root holds %v", a.status, a.body, jobs())
	}
}
