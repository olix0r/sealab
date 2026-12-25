package cli

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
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

// A bind cannot go below a server, so realm apply refuses a source below a
// server that answers with a set before it makes anything.
func TestApplyLendsNoPathBelowTheSetOfAServer(t *testing.T) {
	h, kid := servedHostWith(t, farSet, "sealab.realm")
	code, out, errb := h.inWith(`{"protocol":"sealab.olix0r.net/realm/v1","realms":{"x":{"bind":{"/g":"/inbox/git"}}}}`, kid, "realm", "apply", "-")
	if code == 0 || !strings.Contains(errb, "the name /inbox/git") {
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
