package cli

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// farSet answers below the served name inbox as the Linker of another host
// does, with paths of its own side: a set at the name and a description and a
// set below it.
func farSet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPost:
		io.WriteString(w, `{"said":true}`)
	case r.URL.Path == "/inbox":
		io.WriteString(w, `{"entries":[{"service":"/apple/git","protocol":"x.example/git/v1"},{"service":"/apple/tools","set":true}]}`)
	case r.URL.Path == "/inbox/git":
		io.WriteString(w, `{"service":"/apple/git","server":true,"protocol":"x.example/git/v1","description":"Git\u001b[2J of far.","endpoints":[{"name":"Refs","description":"Gives\u009b the refs.","inputSchema":{"type":"object"},"outputSchema":{"type":"object"},"examples":[]},{"name":"Raw","description":"Takes\u001b bytes."}]}`)
	case r.URL.Path == "/inbox/tools":
		io.WriteString(w, `{"entries":[{"service":"/apple/tools/saw"}]}`)
	default:
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"code":"invalid_argument","message":"this endpoint takes POST"}`)
	}
}

// The commands list a server that answers with a set as a set, and describe it
// and each path below it with the paths of the caller.
func TestTheCommandsReadTheSetOfAServer(t *testing.T) {
	h, kid := servedHostWith(t, farSet)
	run := func(args ...string) string {
		t.Helper()
		code, out, errb := h.in(kid, args...)
		if code != 0 {
			t.Fatalf("sealab %s: exit %d: %s", quoteArgs(args), code, errb)
		}
		wantAbsent(t, quoteArgs(args), out, "apple", "does not answer", "\x1b", "\u009b")
		return out
	}
	wantLines(t, "service list", run("service", "list"), `/inbox +a set +-`)
	if out := run("service", "list", "--json"); !strings.Contains(out, `{"service":"/inbox","server":true,"set":true}`) {
		t.Errorf("service list --json:\n%s", out)
	}
	wantLines(t, "describe /inbox", run("service", "describe", "/inbox"), `/inbox`, `  /inbox/git +x\.example/git/v1`, `  /inbox/tools +a set`)
	wantLines(t, "describe /inbox/git", run("service", "describe", "/inbox/git"), `/inbox/git`, `Git\?\[2J of far\.`, `  Refs +Gives\? the refs\.`)
	wantLines(t, "describe /inbox/git/Refs", run("service", "describe", "/inbox/git/Refs"), `== /inbox/git/Refs`, `Gives\? the refs\.`)
	wantLines(t, "describe /inbox/tools", run("service", "describe", "/inbox/tools"), `  /inbox/tools/saw +-`)
	wantLines(t, "describe an endpoint with no schemas", run("service", "describe", "/inbox/git/Raw"), `Takes\? bytes\.`)
	if out := run("service", "call", "/inbox/git/Refs", "{}"); !strings.Contains(out, "said") {
		t.Errorf("service call: %s", out)
	}
}

// The host reads the set of a server, and what is below it, by the names of a
// realm.
func TestTheHostDescribesTheSetOfAServer(t *testing.T) {
	h, _ := servedHostWith(t, farSet)
	wantLines(t, "service list --realm", h.must(t, "service", "list", "--realm", "team/kid"), `/inbox +a set +-`)
	wantLines(t, "describe --realm", h.must(t, "service", "describe", "/inbox", "--realm", "team/kid"), `  /inbox/tools +a set`)
	wantLines(t, "describe --realm below", h.must(t, "service", "describe", "/inbox/git", "--realm", "team/kid"), `/inbox/git`, `  Refs +Gives\? the refs\.`)
	wantLines(t, "describe --realm an endpoint", h.must(t, "service", "describe", "/inbox/git/Refs", "--realm", "team/kid"), `== /inbox/git/Refs`)
}

// describe asks GET of the whole path first, so a set above that the Linker
// refuses costs a server below it nothing.
func TestDescribeAsksForTheWholePathFirst(t *testing.T) {
	h, kid := servedHostWith(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/inbox/git" {
			farSet(w, r)
			return
		}
		io.WriteString(w, `{"entries":[{"set":true}]}`)
	})
	code, out, errb := h.in(kid, "service", "describe", "/inbox/git")
	if code != 0 {
		t.Fatalf("describe: exit %d: %s", code, errb)
	}
	wantLines(t, "describe", out, `/inbox/git`)
}

// realm apply lends a path below a server, also one that the server's set
// lists.
func TestApplyLendsAPathBelowTheSetOfAServer(t *testing.T) {
	h, kid := servedHostWith(t, farSet, "/sealab.realm")
	code, out, errb := h.inWith(`{"protocol":"sealab.olix0r.net/realm/v1","realms":{"x":{"bind":{"/g":"/inbox/git"}}}}`, kid, "realm", "apply", "-")
	if code != 0 {
		t.Errorf("realm apply: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// An error of a server below its set reaches a terminal with no control
// character, in a task and with --realm.
func TestAnErrorOfAServerIsPrintedClean(t *testing.T) {
	h, kid := servedHostWith(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/inbox" {
			farSet(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"code":"unavailable","message":"no \u001b[2Jpath \u009b31m"}`)
	})
	for _, path := range []string{"/inbox/git", "/inbox/git/Refs"} {
		for _, in := range []struct {
			id   string
			args []string
		}{{kid, nil}, {"", []string{"--realm", "team/kid"}}} {
			args := append([]string{"service", "describe", path}, in.args...)
			var code int
			var errb string
			if in.id == "" {
				code, _, errb = h.sealab(args...)
			} else {
				code, _, errb = h.in(in.id, args...)
			}
			if want := "sealab: unavailable: no ?[2Jpath ?31m\n"; code != 1 || errb != want {
				t.Errorf("sealab %s: exit %d, stderr %q, want %q", quoteArgs(args), code, errb, want)
			}
		}
	}
}

// The code of an error reaches a terminal with no control character.
func TestTheCodeOfAnErrorIsPrintedClean(t *testing.T) {
	var out, errb bytes.Buffer
	report(&apiError{Code: "a\u009bb", Message: "c\u202ed"}, false, "", &out, &errb)
	if want := "sealab: a?b: c?d\n"; errb.String() != want {
		t.Errorf("report writes %q, want %q", errb.String(), want)
	}
}

// With --realm, a held name whose answer is an error of a server has a row with
// no control character. A held name leads below a server when a daemon takes
// the place of a set.
func TestTheListOfARealmPrintsAnErrorOfAServerClean(t *testing.T) {
	socket := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/":
			io.WriteString(w, `{"services":[]}`)
		case strings.HasSuffix(r.URL.Path, "/Show"):
			io.WriteString(w, `{"id":"abcdefgh","services":[{"name":"/g"}]}`)
		default:
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"code":"invalid_argument","message":"no \u001b[2J\u009b"}`)
		}
	}))
	code, out, errb := sealabAt(socket, "service", "list", "--realm", "kid")
	if code != 0 {
		t.Fatalf("service list: exit %d: %s", code, errb)
	}
	wantLines(t, "service list", out, `/g +does not answer: no \?\[2J\? +-`)
}

// With --realm, a path that a server's set lists and that the server then does
// not have is said to be the server's, and no service of the host.
func TestDescribeWithRealmOfAnEntryThatTheServerDoesNotHave(t *testing.T) {
	h, _ := servedHostWith(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/inbox" {
			io.WriteString(w, `{"entries":[{"service":"/apple/gone"}]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"code":"not_found","message":"no gone here"}`)
	})
	code, _, errb := h.sealab("service", "describe", "/inbox/gone", "--realm", "team/kid")
	if code != 1 || !strings.Contains(errb, "the daemon inbox") || !strings.Contains(errb, "no gone here") || strings.Contains(errb, "service of the host") {
		t.Errorf("describe: exit %d, %q", code, errb)
	}
}

// A list ends within the bound that the Linker gives a server that never
// answers, and names that server.
func TestServiceListEndsWhenAServerNeverAnswers(t *testing.T) {
	never := make(chan struct{})
	var silent atomic.Bool
	h, kid := servedHostWith(t, func(w http.ResponseWriter, r *http.Request) {
		if silent.Load() {
			<-never
		}
		farSet(w, r)
	})
	// The cleanups run last first: this one frees the handler before the
	// server closes.
	t.Cleanup(func() { close(never) })
	silent.Store(true)
	began := time.Now()
	code, out, errb := h.in(kid, "service", "list")
	if took := time.Since(began); code != 0 || took > 8*time.Second {
		t.Fatalf("service list: exit %d after %s, %q%q", code, took, out, errb)
	}
	wantLines(t, "service list", out, `/inbox +does not answer: .*`)
}

// realm show says that a path below a server has no description only when the
// path gives neither a description nor a set. A description that states no
// protocol is a description.
func TestShowMarksAPathWithNoDescription(t *testing.T) {
	h, _ := servedHostWith(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/inbox", "/inbox/set":
			io.WriteString(w, `{"entries":[{"service":"leaf"}]}`)
		case "/inbox/plain":
			io.WriteString(w, `{"service":"plain","description":"d","endpoints":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"code":"not_found","message":"no such path"}`)
		}
	})
	h.must(t, "realm", "bind", "--bind", "/team=./team")
	h.must(t, "realm", "new", "p", "--bind", "/plain=/team/inbox/plain", "--bind", "/set=/team/inbox/set", "--bind", "/none=/team/inbox/none")
	out := h.must(t, "realm", "show", "p")
	wantLines(t, "realm show p", out, `/none +no description of /team/inbox/none +\S+`)
	for _, part := range []string{"of /team/inbox/plain", "of /team/inbox/set"} {
		wantAbsent(t, "realm show p", out, part)
	}
}

// A name that a set does not list is the set's to lack, and no service that
// the caller or the host holds.
func TestDescribeOfANameThatTheSetOfAServerLacks(t *testing.T) {
	h, kid := servedHostWith(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/inbox" {
			io.WriteString(w, `{"entries":[{"service":"/apple/git"}]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"code":"not_found","message":"no such path of apple"}`)
	})
	code, _, errb := h.in(kid, "service", "describe", "/inbox/nosuch")
	if want := "sealab: not_found: the set /inbox holds no nosuch; it holds /inbox/git\n"; code != 1 || errb != want {
		t.Errorf("describe: exit %d, stderr %q, want %q", code, errb, want)
	}
	// A name that the set lists, and that the server then lacks, gets the
	// server's answer.
	code, _, errb = h.in(kid, "service", "describe", "/inbox/git")
	if want := "sealab: not_found: no such path of apple\n"; code != 1 || errb != want {
		t.Errorf("describe: exit %d, stderr %q, want %q", code, errb, want)
	}
}

// A right side that goes on below a server can hold a part with a hyphen.
// service list, service describe and realm show read it.
func TestTheHostReadsARightSideBelowAServerWithAHyphen(t *testing.T) {
	h, _ := servedHostWith(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/inbox/my-app":
			io.WriteString(w, `{"service":"my-app","protocol":"x.example/p/v1","description":"d","endpoints":[{"name":"Go","description":"g"}]}`)
		case "/inbox/my-plain":
			io.WriteString(w, `{"service":"plain","description":"d","endpoints":[{"name":"Go","description":"g"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"code":"not_found","message":"no such path"}`)
		}
	})
	h.must(t, "realm", "bind", "--bind", "/team=./team")
	h.must(t, "realm", "new", "c", "--bind", "/s/v=/team/inbox/my-app", "--bind", "/s/p=/team/inbox/my-plain", "--bind", "/s/n=/team/inbox/my-none")
	out := h.must(t, "service", "list", "--realm", "c")
	wantLines(t, "service list", out, `/s/v +x\.example/p/v1 +Go`, `/s/p +- +Go`, `/s/n +does not answer: .*`)
	if out := h.must(t, "service", "describe", "/s/v/Go", "--realm", "c"); !strings.Contains(out, "Go") {
		t.Errorf("describe: %q", out)
	}
	out = h.must(t, "realm", "show", "c")
	wantLines(t, "realm show c", out, `/s/n +no description of /team/inbox/my-none +\S+`)
	for _, part := range []string{"of /team/inbox/my-app", "of /team/inbox/my-plain"} {
		wantAbsent(t, "realm show c", out, part)
	}
	// Through a lent set the set of c lists the name, and the server may not,
	// so the message says only what the server answers.
	h.must(t, "realm", "new", "c/d", "--bind", "/t=/s")
	code, _, errb := h.sealab("service", "describe", "/t/n", "--realm", "c/d")
	if want := "sealab: not_found: /t/n of the realm c/d leads to the server of the daemon inbox, which answers not_found: no such path\n"; code != 1 || errb != want {
		t.Errorf("describe: exit %d, stderr %q, want %q", code, errb, want)
	}
}

// The verbs of service show and call a part with a hyphen directly below a
// server, from a set of the server, and from a right side that goes on there.
func TestTheCommandsCallAPartWithAHyphenBelowAServer(t *testing.T) {
	long := "a" + strings.Repeat("-b", 31)
	parts := []string{"my-app", "v1", "a-b-c", long}
	h, kid := servedHostWith(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		below, call := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/inbox/"), "/Go")
		switch {
		case r.URL.Path == "/inbox":
			var entries []string
			for _, p := range parts {
				entries = append(entries, `{"service":"/apple/`+p+`"}`)
			}
			io.WriteString(w, `{"entries":[`+strings.Join(entries, ",")+`]}`)
		case !slices.Contains(parts, below):
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"code":"not_found","message":"no such path"}`)
		case call:
			io.WriteString(w, `{"from":"`+below+`"}`)
		default:
			io.WriteString(w, `{"service":"x","description":"d","endpoints":[{"name":"Go","description":"g","inputSchema":{"type":"object"},"outputSchema":{"type":"object"},"examples":[]}]}`)
		}
	})
	h.must(t, "realm", "bind", "--bind", "/team=./team")
	args := []string{"realm", "new", "c"}
	for i, p := range parts {
		args = append(args, "--bind", fmt.Sprintf("/s/n%d=/team/inbox/%s", i, p))
	}
	h.must(t, args...)
	out := h.must(t, "service", "list", "--realm", "c")
	for i, p := range parts {
		wantLines(t, "service list", out, fmt.Sprintf(`/s/n%d +- +Go`, i))
		if out := h.must(t, "service", "call", fmt.Sprintf("/s/n%d/Go", i), "--realm", "c"); !strings.Contains(out, p) {
			t.Errorf("call of n%d: %q", i, out)
		}
		code, out, errb := h.in(kid, "service", "describe", "/inbox")
		if code != 0 || !strings.Contains(out, "/inbox/"+p) {
			t.Errorf("describe /inbox: exit %d\n%s%s", code, out, errb)
		}
		code, out, errb = h.in(kid, "service", "call", "/inbox/"+p+"/Go")
		if code != 0 || !strings.Contains(out, p) {
			t.Errorf("call of %s: exit %d\n%s%s", p, code, out, errb)
		}
	}
}

// A right side that goes on below a server can lead where the server has
// nothing. A call then gives the server's answer, and does not say that the
// realm lacks the name, which it holds.
func TestACallOfANameBelowAServerThatLacksItGivesTheServersAnswer(t *testing.T) {
	h, _ := servedHostWith(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"code":"not_found","message":"no such path of apple"}`)
	})
	h.must(t, "realm", "bind", "--bind", "/team=./team")
	h.must(t, "realm", "bind", "--bind", "/typo=./team/inbox/nosuch")
	h.must(t, "realm", "new", "c", "--bind", "/typo=/team/inbox/nosuch", "--bind", "/sys/realm", "--image", "runs")
	task := h.task(t, "c")
	const want = "sealab: not_found: no such path of apple\n"
	for _, id := range []string{"", task} {
		for _, verb := range []string{"call", "describe"} {
			run := h.sealab
			if id != "" {
				run = func(args ...string) (int, string, string) { return h.in(id, args...) }
			}
			if code, _, errb := run("service", verb, "/typo/Press"); code != 1 || errb != want {
				t.Errorf("service %s from %q: exit %d, stderr %q, want %q", verb, id, code, errb, want)
			}
		}
	}
	for _, verb := range []string{"call", "describe"} {
		code, _, errb := h.sealab("service", verb, "/typo/Press", "--realm", "c")
		if code != 1 || !strings.Contains(errb, "no such path of apple") {
			t.Errorf("service %s --realm: exit %d, stderr %q", verb, code, errb)
		}
	}
}

// A task reads no path of a realm below. service list says that a name whose
// server has nothing there does not answer. No caller can write a part with a
// hyphen directly below a service of the host, so service list then says that it
// did not read such a name.
func TestATaskDoesNotReadARightSideBelowAServiceOfTheHostWithAHyphen(t *testing.T) {
	h, _ := servedHostWith(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/inbox" {
			io.WriteString(w, `{"service":"inbox","description":"d","endpoints":[{"name":"Go","description":"g"}]}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"code":"not_found","message":"no such path"}`)
	})
	h.serve(t, "demo.Echo", "x.example/echo/v1")
	h.must(t, "realm", "bind", "--bind", "/team=./team")
	h.must(t, "realm", "new", "m", "--image", "runs", "--bind", "/sys/service", "--bind", "/sys/realm", "--bind", "/team", "--bind", "/demo.Echo")
	task := h.task(t, "m")
	if code, out, errb := h.in(task, "realm", "new", "c", "--bind", "/s/v=/demo.Echo/my-app", "--bind", "/s/s=/team/inbox/my-app", "--bind", "/s/n=/team/inbox/none"); code != 0 {
		t.Fatalf("realm new: exit %d\n%s%s", code, out, errb)
	}
	code, out, errb := h.in(task, "service", "list", "--realm", "c")
	if code != 0 {
		t.Fatalf("service list: exit %d\n%s%s", code, out, errb)
	}
	wantLines(t, "service list", out, `/s/v +not read +-`, `/s/s +does not answer: .*no such path.*`, `/s/n +does not answer: .*`)
}
