package cli

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// servedHost makes the realm team with a daemon inbox that serves inbox, and
// the realm team/kid that holds inbox. It binds the socket where a task of the
// daemon would, and answers GET /inbox with a description. It returns the id
// of a task in team/kid.
func servedHost(t *testing.T) (h *testHost, kid string) {
	t.Helper()
	h = newTestHost(t)
	h.must(t, "realm", "new", "team", "--image", "runs=localhost/runs:dev")
	out := h.must(t, "daemon", "new", "inbox", "--realm", "team", "--serve", "inbox", "runs", "--", "python3", "-m", "app.inbox")
	id := regexp.MustCompile(`id      ([a-z0-9]{8})`).FindStringSubmatch(out)[1]
	h.eventually(t, `state   running`, "daemon", "show", "inbox", "--realm", "team")
	h.must(t, "realm", "new", "team/kid", "--bind", "inbox", "--image", "runs=runs")
	path := filepath.Join(h.realms, id, "serve", "inbox.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"service":"inbox","description":"A server of the tests.","endpoints":[{"name":"Say","description":"Says it.","inputSchema":{"type":"object"},"outputSchema":{"type":"object"},"examples":[]}]}`)
			return
		}
		io.WriteString(w, `{"said":true}`)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return h, h.task(t, "team/kid")
}

// A name that leads to no service of the host shows the kind of its source.
// The host does not read a description for it, so no protocol is given and
// none fails.
func TestRealmShowNamesTheSourceOfAServedName(t *testing.T) {
	h, _ := servedHost(t)
	for _, realm := range []string{"team", "team/kid"} {
		out := h.must(t, "realm", "show", realm)
		wantLines(t, "realm show "+realm, out, `SERVICE +PROTOCOL +SOURCE`, `inbox +- +daemon inbox`)
		wantAbsent(t, "realm show "+realm, out, "does not answer")
	}
	out := h.must(t, "realm", "show", "team/kid", "--json")
	if !strings.Contains(out, `"source":"daemon inbox"`) || strings.Contains(out, `"protocol"`) {
		t.Errorf("realm show --json:\n%s", out)
	}
	// A name that nothing serves now stays in the realm below.
	h.must(t, "daemon", "remove", "inbox", "--realm", "team")
	for _, realm := range []string{"team", "team/kid"} {
		out := h.must(t, "realm", "show", realm)
		wantLines(t, "realm show "+realm+" after the removal", out, `inbox +- +nothing serves it now`)
		wantAbsent(t, "realm show "+realm+" after the removal", out, "does not answer", "daemon inbox")
	}
}

// A task marks a name that a server serves in the same word in each command,
// because a task gives the description.
func TestATaskMarksTheDescriptionThatAServerGives(t *testing.T) {
	h, kid := servedHost(t)
	code, out, errb := h.in(kid, "realm", "show")
	if code != 0 {
		t.Fatalf("realm show: exit %d: %s", code, errb)
	}
	wantLines(t, "realm show", out, `inbox +claimed`)
	code, out, errb = h.in(kid, "realm", "show", "--json")
	if code != 0 || !strings.Contains(out, `"server":true`) {
		t.Errorf("realm show --json: exit %d: %s", code, out)
	}
	code, out, errb = h.in(kid, "service", "list")
	if code != 0 {
		t.Fatalf("service list: exit %d: %s", code, errb)
	}
	wantLines(t, "service list", out, `inbox +claimed +Say`)
	code, out, errb = h.in(kid, "service", "describe", "inbox")
	if code != 0 {
		t.Fatalf("service describe: exit %d: %s", code, errb)
	}
	wantLines(t, "service describe", out, `inbox`, `claimed by a task`)
	code, out, _ = h.in(kid, "service", "call", "inbox/Say", "{}")
	if code != 0 || !strings.Contains(out, "said") {
		t.Errorf("service call: exit %d: %s", code, out)
	}
}

// The host does not call a name of a realm that a server serves. Its answer
// says where to describe and to call the name.
func TestTheHostRefusesAServedNameOfARealmWithAWayToGo(t *testing.T) {
	h, _ := servedHost(t)
	for _, args := range [][]string{
		{"service", "describe", "inbox", "--realm", "team"},
		{"service", "describe", "inbox/Say", "--realm", "team/kid"},
		{"service", "call", "inbox/Say", "--realm", "team"},
	} {
		code, out, errb := h.sealab(args...)
		if code != 2 || out != "" || !strings.Contains(errb, "inbox of the realm") || !strings.Contains(errb, "daemon inbox") || !strings.Contains(errb, "in a task of the realm") {
			t.Errorf("sealab %s: exit %d, stdout %q, stderr %q", quoteArgs(args), code, out, errb)
		}
		wantAbsent(t, "stderr", errb, "//", "has no endpoint")
	}
	out := h.must(t, "service", "list", "--realm", "team")
	wantLines(t, "service list --realm", out, `inbox +not read \(daemon inbox\) +-`)
	wantAbsent(t, "service list --realm", out, "does not answer")
}

// A daemon's list and its JSON show what it serves.
func TestDaemonListShowsTheServedNames(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "team", "--image", "runs=localhost/runs:dev")
	h.must(t, "daemon", "new", "inbox", "--realm", "team", "--serve", "inbox", "--serve", "admin", "runs")
	h.must(t, "daemon", "new", "plain", "--realm", "team", "runs")
	out := h.must(t, "daemon", "list")
	wantLines(t, "daemon list", out, `DAEMON +ID +REALM +IMAGE +STATE +STARTS +LAST +CRON +SERVE`,
		`inbox +[a-z0-9]{8} +team +runs +.* +inbox, admin`, `plain +[a-z0-9]{8} +team +runs +.* +-`)
	out = h.must(t, "daemon", "list", "--json")
	if !strings.Contains(out, `"serve":["inbox","admin"]`) {
		t.Errorf("daemon list --json:\n%s", out)
	}
}

// A call with --realm reads Show twice. When the name leads to no service of
// the host at the second read, the command refuses and does not build the
// path //ENDPOINT.
func TestServiceCallRefusesANameThatBecameServedBetweenTheReads(t *testing.T) {
	h := newTestHost(t)
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	h.must(t, "realm", "new", "team", "--bind", "anthropic=team.anthropic", "--image", "runs=localhost/runs:dev")
	shows := 0
	proxy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/Show") {
			h.handler.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, r)
		body := rec.Body.Bytes()
		if shows++; shows == 2 {
			body = regexp.MustCompile(`"to":"[^"]*"`).ReplaceAll(body, []byte(`"to":""`))
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.Header().Del("Content-Length")
		w.WriteHeader(rec.Code)
		w.Write(body)
	})
	socket := filepath.Join(filepath.Dir(h.root), "proxy.sock")
	serveFor(t, socket, proxy)
	code, out, errb := sealabAt(socket, "service", "call", "anthropic/Ask", "{}", "--realm", "team")
	if code != 2 || out != "" || !strings.Contains(errb, "in a task of the realm") {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	wantAbsent(t, "stderr", errb, "//", "the host calls no name")
}
