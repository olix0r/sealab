package cli

import (
	"io"
	"net/http"
	"testing"
)

// realm unbind takes away what its options name, each by its key alone, and
// keeps the rest.
func TestUnbindTakesKeysAndSaysWhatElseChanges(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "other=localhost/other:dev", "--image", "spare=localhost/spare:dev", "--tether", "/a=out tls to a.example:443")
	h.must(t, "realm", "new", "dev", "--bind", "/sealab.task", "--image", "runs", "--image", "other", "--tether", "/a", "--bind", "/p=/sys", "--bind", "/p/q=/sys/task")
	h.must(t, "realm", "new", "two", "--image", "other", "--image", "runs")
	out := h.must(t, "realm", "unbind", "dev", "--image", "other", "--bind", "/p/q", "--tether", "/a")
	wantAbsent(t, "realm unbind", out, `other=localhost/other:dev`, `/a `)
	wantLines(t, "realm unbind", out, `/p/q leads to /sys/q now`)
	out = h.must(t, "realm", "unbind", "dev", "two", "--image", "runs")
	wantAbsent(t, "realm unbind", out, `runs=localhost/runs:dev`)
	h.must(t, "realm", "unbind", "--image", "spare")
	code, out, errb := h.sealab("realm", "unbind", "dev", "--image", "a=b")
	wantRefusal(t, "a source", code, out, errb, 2, `invalid_argument: --image "a=b" has a source: unbind takes a key alone`, "  sealab realm unbind [options] [NAME]...\n")
	code, out, errb = h.sealab("realm", "unbind", "dev", "--image", "")
	wantRefusal(t, "an empty key", code, out, errb, 2, `invalid_argument: --image is empty: unbind takes a key`, "  sealab realm unbind [options] [NAME]...\n")
	code, out, errb = h.sealab("realm", "unbind", "dev")
	wantRefusal(t, "no option", code, out, errb, 2, `invalid_argument: "sealab realm unbind" needs at least one option: --bind, --image, --network, --device or --tether`, "  sealab realm unbind [options] [NAME]...\n")
}

// A system that is older than this client knows no unbind and changes
// nothing, and the client says so.
func TestUnbindSaysThatAnOlderSystemHasNone(t *testing.T) {
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"code":"invalid_argument","message":"the body does not fit inputSchema: unknown member \"unbind\"; the members are \"realm\""}`)
	}))
	code, out, errb := sealabAt(sock, "realm", "unbind", "dev", "--image", "other")
	wantRefusal(t, "an older system", code, out, errb, 1, `invalid_argument: the system is older than this sealab and has no unbind: nothing changed`, "")
}

// The command says of each daemon that the answer names that its next task has
// other tethers.
func TestUnbindPrintsTheDaemonsThatItChanges(t *testing.T) {
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"k3v9x2ma","name":"svc","services":[],"unbound":{"daemons":[{"daemon":"idle","realm":"svc"}]}}`)
	}))
	code, out, errb := sealabAt(sock, "realm", "unbind", "svc", "--tether", "/a")
	if code != 0 {
		t.Fatalf("realm unbind exits %d: %s", code, errb)
	}
	wantLines(t, "realm unbind", out, `the next task of the daemon idle in svc has other tethers`)
}
