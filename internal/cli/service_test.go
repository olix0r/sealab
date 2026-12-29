package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
)

func TestServiceVerbsOnTheHost(t *testing.T) {
	h := newTestHost(t)
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	out := h.must(t, "service", "list")
	want := "SERVICE          PROTOCOL                      ENDPOINTS\n" +
		"/sys/realm       sealab.olix0r.net/realm/v1    New, List, Show, Explain, Bind, Remove\n" +
		"/sys/service     sealab.olix0r.net/service/v1  List, Describe\n" +
		"/sys/task        sealab.olix0r.net/task/v1     Run, Spawn, List, Show, Wait, Output, Stop, Remove, NewDaemon, ListDaemons, ShowDaemon, StopDaemon, StartDaemon, RemoveDaemon\n" +
		"/sys/version     sealab.olix0r.net/version/v1  Get\n" +
		"/sys/volume      sealab.olix0r.net/volume/v1   New, List, Show, Remove\n" +
		"/team.anthropic  anthropic.com/messages/v1     Ask\n"
	if out != want {
		t.Errorf("service list on the host:\n%s\nwant:\n%s", out, want)
	}
	var root struct{ Services []struct{ Service string } }
	if json.Unmarshal([]byte(h.must(t, "service", "list", "--json")), &root) != nil || len(root.Services) != 6 {
		t.Errorf("service list --json is not GET /")
	}

	out = h.must(t, "service", "describe", "sealab.task/Spawn")
	if !strings.HasPrefix(out, "== /sys/task/Spawn\n") || strings.Contains(out, "== /sys/task/List") || strings.Contains(out, "Runs tasks in realms") {
		t.Errorf("describe of one endpoint prints more than the endpoint:\n%s", out)
	}
	if !strings.Contains(out, "$ sealab service call /sys/task/Spawn args=make args=test image=tools label=build realm=daftpunk\n") {
		t.Errorf("describe lacks the example as a command line:\n%s", out)
	}
	wantLines(t, "describe of Spawn", out, `  image +string, required`)
	wantAbsent(t, "describe of Spawn", out, "additionalProperties")
	out = h.must(t, "service", "describe", "sealab.task")
	wantLines(t, "describe of a system service", out, `/sys/task`, `protocol sealab\.olix0r\.net/task/v1`, `  Spawn +Starts a task and returns its id\.`)
	out = h.must(t, "service", "describe", "team.anthropic")
	wantLines(t, "describe of a service", out, `/team\.anthropic`, `protocol anthropic\.com/messages/v1`, `  Ask  Answers where it is from\.`)

	if out := h.must(t, "service", "call", "team.anthropic/Ask", "text=hi"); out != `{"from":"team.anthropic"}`+"\n" {
		t.Errorf("service call: %q", out)
	}
	out = h.must(t, "service", "call", "sealab.realm/New", "name=daftpunk", "bind./model/anthropic=/team.anthropic")
	if !strings.Contains(out, `"name":"daftpunk"`) || !strings.HasSuffix(out, "}\n") {
		t.Errorf("service call of sealab.realm/New: %q", out)
	}

	code, out, errb := h.sealab("service", "describe", "team.nosuch")
	wantRefusal(t, "describe of no service", code, out, errb, 1,
		"not_found: the host holds no service team.nosuch; it holds /sys/realm, /sys/service, /sys/task, /sys/version, /sys/volume, /team.anthropic", "")
	code, out, errb = h.sealab("service", "call", "team.anthropic/Nope")
	wantRefusal(t, "call of no endpoint", code, out, errb, 1,
		"not_found: team.anthropic has no endpoint Nope; its endpoints are Ask", "")
	code, out, errb = h.sealab("service", "call", "team.anthropic/Ask")
	wantRefusal(t, "call that lacks a member", code, out, errb, 2,
		"invalid_argument: team.anthropic/Ask needs the member text", "  sealab service call [options] SERVICE/ENDPOINT [KEY=VALUE]... | BODY\n")
}

// --realm on the host answers for a realm that the caller made: each of its
// names, the description of what the name leads to, and a call of it.
func TestServiceVerbsForARealm(t *testing.T) {
	h := newTestHost(t)
	stop := h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	h.must(t, "realm", "new", "daftpunk", "--bind", "/anthropic=/team.anthropic", "--bind", "/sealab.task")
	out := h.must(t, "service", "list", "--realm", "daftpunk")
	want := "SERVICE     PROTOCOL                   ENDPOINTS\n" +
		"/anthropic  anthropic.com/messages/v1  Ask\n" +
		"/sys/task   sealab.olix0r.net/task/v1  Run, Spawn, List, Show, Wait, Output, Stop, Remove, NewDaemon, ListDaemons, ShowDaemon, StopDaemon, StartDaemon, RemoveDaemon\n"
	if out != want {
		t.Errorf("service list --realm:\n%s\nwant:\n%s", out, want)
	}
	var listed struct {
		Services []struct{ Service, Protocol string }
	}
	if json.Unmarshal([]byte(h.must(t, "service", "list", "--realm", "daftpunk", "--json")), &listed) != nil ||
		len(listed.Services) != 2 || listed.Services[0].Service != "/anthropic" || listed.Services[0].Protocol != "anthropic.com/messages/v1" {
		t.Errorf("service list --realm --json: %+v", listed)
	}
	out = h.must(t, "service", "describe", "--realm", "daftpunk", "anthropic/Ask")
	if !strings.HasPrefix(out, "== /anthropic/Ask\n") || !strings.Contains(out, "$ sealab service call --realm daftpunk /anthropic/Ask text=hi") {
		t.Errorf("describe --realm:\n%s", out)
	}
	if out := h.must(t, "service", "call", "--realm", "daftpunk", "anthropic/Ask", "text=hi"); out != `{"from":"team.anthropic"}`+"\n" {
		t.Errorf("call --realm: %q", out)
	}
	code, out, errb := h.sealab("service", "call", "--realm", "daftpunk", "sealab.task/List")
	wantRefusal(t, "call --realm of a service of the system", code, out, errb, 2,
		`invalid_argument: "sealab service call --realm" cannot call sealab.task`,
		"  sealab service call [options] SERVICE/ENDPOINT [KEY=VALUE]... | BODY\n")
	code, out, errb = h.sealab("service", "call", "--realm", "daftpunk", "sealab.volume/List")
	wantRefusal(t, "call --realm of the volume service", code, out, errb, 2,
		`invalid_argument: "sealab service call --realm" cannot call sealab.volume`,
		"  sealab service call [options] SERVICE/ENDPOINT [KEY=VALUE]... | BODY\n")
	h.must(t, "realm", "new", "bare")
	code, out, errb = h.sealab("service", "call", "--realm", "bare", "sealab.task/List")
	wantRefusal(t, "call --realm of a service of the system that the realm lacks", code, out, errb, 2,
		`invalid_argument: "sealab service call --realm" cannot call sealab.task`,
		"  sealab service call [options] SERVICE/ENDPOINT [KEY=VALUE]... | BODY\n")
	code, out, errb = h.sealab("service", "describe", "--realm", "daftpunk", "search")
	wantRefusal(t, "describe --realm of a name that the realm lacks", code, out, errb, 1,
		"not_found: the realm daftpunk holds no name search; it holds /anthropic, /sys/task", "")
	code, out, errb = h.sealab("service", "describe", "--realm", "daftpunk", "anthropic/Nope")
	wantRefusal(t, "describe --realm of an endpoint that the service lacks", code, out, errb, 1,
		"not_found: anthropic of the realm daftpunk has no endpoint Nope; its endpoints are Ask", "")
	code, out, errb = h.sealab("service", "call", "--realm", "daftpunk", "anthropic/Nope")
	wantRefusal(t, "call --realm of an endpoint that the service lacks", code, out, errb, 1,
		"not_found: anthropic of the realm daftpunk has no endpoint Nope; its endpoints are Ask", "")
	stop()
	out = h.must(t, "service", "list", "--realm", "daftpunk")
	wantLines(t, "service list --realm of a service that is down", out, `/anthropic +does not answer: .* +-`)
}

func TestServiceVerbsInsideARealm(t *testing.T) {
	h := newTestHost(t)
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	h.must(t, "realm", "new", "daftpunk", "--bind", "/sys/service", "--bind", "/anthropic=/team.anthropic", "--bind", "/sealab.task", "--image", "runs")
	id := h.task(t, "daftpunk")
	_, out, _ := h.in(id, "service", "list")
	want := "SERVICE       PROTOCOL                      ENDPOINTS\n" +
		"/anthropic    anthropic.com/messages/v1     Ask\n" +
		"/sys/service  sealab.olix0r.net/service/v1  List, Describe\n" +
		"/sys/task     sealab.olix0r.net/task/v1     Run, Spawn, List, Show, Wait, Output, Stop, Remove, NewDaemon, ListDaemons, ShowDaemon, StopDaemon, StartDaemon, RemoveDaemon\n"
	if out != want {
		t.Errorf("service list inside:\n%s\nwant:\n%s", out, want)
	}
	if _, out, _ = h.in(id, "service", "call", "anthropic/Ask", "text=hi"); out != `{"from":"team.anthropic"}`+"\n" {
		t.Errorf("service call inside: %q", out)
	}
	_, out, _ = h.in(id, "service", "describe", "anthropic")
	wantLines(t, "describe inside", out, `/anthropic`, `  Ask  Answers where it is from\.`, `For one endpoint: sealab service describe /anthropic/ENDPOINT`)
	_, out, _ = h.in(id, "service", "describe", "anthropic/Ask")
	wantLines(t, "describe of an endpoint inside", out, `  \$ sealab service call /anthropic/Ask text=hi`)
	code, out, errb := h.in(id, "service", "describe", "team.anthropic")
	wantRefusal(t, "describe of a name that the realm lacks", code, out, errb, 1,
		"not_found: the caller's realm holds no service team.anthropic; it holds /anthropic, /sys/service, /sys/task", "")
	code, out, errb = h.in(id, "service", "describe", "sealab.realm")
	wantRefusal(t, "describe of a service of the system that the realm lacks", code, out, errb, 1,
		`not_found: realm daftpunk does not hold /sys/realm`, "")
}

// No socket that the command line reaches holds a service of the Runner:
// neither the host's nor a task's lists one, describes one or calls one.
func TestNoSocketReachesTheRunner(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "daftpunk", "--bind", "/sealab.task", "--bind", "/sealab.realm", "--image", "runs")
	id := h.task(t, "daftpunk")
	for _, sealab := range []func(...string) (int, string, string){h.sealab, func(a ...string) (int, string, string) { return h.in(id, a...) }} {
		_, out, _ := sealab("service", "list", "--json")
		if strings.Contains(out, "sealab.runner") {
			t.Errorf("a list holds the Runner: %s", out)
		}
		for _, svc := range []string{runner.WriteService, runner.ReadService} {
			if code, _, errb := sealab("service", "describe", svc); code != 1 || !strings.Contains(errb, "not_found") {
				t.Errorf("describe %s: exit %d, %q", svc, code, errb)
			}
			if code, _, errb := sealab("service", "call", svc+"/List", "{}"); code != 1 || !strings.Contains(errb, "not_found") {
				t.Errorf("call %s: exit %d, %q", svc, code, errb)
			}
		}
	}
	// A realm cannot bind a service of the Runner, from the host or from a
	// task.
	code, _, errb := h.sealab("realm", "new", "x", "--bind", "/"+runner.WriteService)
	if code != 1 || !strings.Contains(errb, "not_found") {
		t.Errorf("realm new --bind %s: exit %d, %q", runner.WriteService, code, errb)
	}
	code, _, errb = h.in(id, "realm", "new", "x", "--bind", "/w=/"+runner.ReadService)
	if code != 1 || !strings.Contains(errb, "not_found") {
		t.Errorf("realm new --bind from a task: exit %d, %q", code, errb)
	}
}

// With --realm, a name that the caller's base holds from above, which has
// no source and no to in Show, is not read: service list marks it, and
// service describe and service call refuse it.
func TestANameHeldFromAboveTheBaseIsNotRead(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "a", "--bind", "/sealab.realm", "--image", "runs")
	h.must(t, "daemon", "new", "srv", "--realm", "a", "--serve", "inbox", "runs")
	h.eventually(t, `state   running`, "daemon", "show", "srv", "--realm", "a")
	h.must(t, "realm", "new", "a/b", "--bind", "/inbox", "--bind", "/sealab.realm", "--image", "runs=runs")
	b := h.task(t, "a/b")
	if code, _, errb := h.in(b, "realm", "new", "c", "--bind", "/inbox"); code != 0 {
		t.Fatalf("realm new c: exit %d: %s", code, errb)
	}
	code, out, errb := h.in(b, "service", "list", "--realm", "c")
	if code != 0 {
		t.Fatalf("service list --realm c: exit %d: %s", code, errb)
	}
	if regexp.MustCompile(`(?m)^inbox +- +-$`).MatchString(out) {
		t.Errorf("service list --realm c gives a name with no protocol and no endpoints:\n%s", out)
	}
	for _, args := range [][]string{
		{"service", "describe", "inbox", "--realm", "c"},
		{"service", "describe", "inbox/Say", "--realm", "c"},
		{"service", "call", "inbox/Say", "{}", "--realm", "c"},
	} {
		code, out, errb := h.in(b, args...)
		if code != 2 {
			t.Errorf("sealab %s: exit %d, stdout %q, stderr %q; want the refusal of a name that leads to no service of the host", quoteArgs(args), code, out, errb)
		}
	}
}

// When the name goes from the realm between the two reads of Show,
// service call --realm refuses it and calls no service of the host.
func TestServiceCallRefusesANameGoneBetweenTheReads(t *testing.T) {
	h := newTestHost(t)
	h.serve(t, "foo", "x.example/foo/v1")
	h.serve(t, "bar", "x.example/bar/v1")
	h.must(t, "realm", "new", "team", "--bind", "/foo=/bar", "--image", "runs")
	shows := 0
	pass := passTo(h.root)
	proxy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/Show") {
			pass.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		pass.ServeHTTP(rec, r)
		body := rec.Body.Bytes()
		if shows++; shows == 2 {
			// A Bind --exact took foo from the realm after the first read.
			var m map[string]any
			json.Unmarshal(body, &m)
			m["services"] = []any{}
			body, _ = json.Marshal(m)
		}
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.Header().Del("Content-Length")
		w.WriteHeader(rec.Code)
		w.Write(body)
	})
	socket := findListen(t, proxy)
	code, out, errb := sealabAt(socket, "service", "call", "foo/Ask", `{"text":"hi"}`, "--realm", "team")
	if shows != 2 {
		t.Fatalf("Show was read %d times", shows)
	}
	if code == 0 || strings.Contains(out, `"from":"foo"`) {
		t.Errorf("exit %d, stdout %q, stderr %q: the call reached the host's foo", code, out, errb)
	}
	if !strings.Contains(errb, "not_found") || !strings.Contains(errb, "holds no name foo now") {
		t.Errorf("stderr %q: want not_found, and that the realm holds no name foo now", errb)
	}
}
