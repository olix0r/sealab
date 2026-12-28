package linker

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/service"
)

// factsName is the old name of the attribute of facts, as a client writes it.
const factsName = "sealab.telemetry.facts"

// lendFacts lends the attribute of facts to each realm, in order, from the
// host. A realm below another takes it from the one above, which must hold it
// first.
func lendFacts(t *testing.T, root caller, realms ...string) {
	t.Helper()
	for _, r := range realms {
		callOK(t, root, realmSvc+"/Bind", `{"realm":"`+r+`",`+factsAttrs+`}`)
	}
}

// spanOfServerCall calls NAME/Call as who, and returns the span that the
// Linker sends of the call.
func (f *serveFixture) spanOfServerCall(t *testing.T, who caller, name string) map[string]any {
	t.Helper()
	if a := mustCall(t, who, "POST", "/"+name+"/Call", `{}`); a.status != http.StatusOK || string(a.body) != `{"ok":true}` {
		t.Fatalf("a call of %s answers %d %s", name, a.status, a.body)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case s := <-f.telemetry:
			for _, sp := range s.spans {
				if attrValue(sp, "sealab.service")["stringValue"] == name && attrValue(sp, "sealab.endpoint")["stringValue"] == "Call" {
					return sp
				}
			}
		case <-deadline:
			t.Fatalf("no span of the call of %s", name)
		}
	}
}

// wantFacts checks whether the span has the fact of answersOK.
func wantFacts(t *testing.T, what string, sp map[string]any, want bool) {
	t.Helper()
	if got := attrValue(sp, "gen_ai.usage.output_tokens") != nil; got != want {
		t.Errorf("%s: the span has the fact of the server: %v, want %v: %v", what, got, want, sp)
	}
	if attrValue(sp, "sealab.facts_dropped") != nil {
		t.Errorf("%s: the span says that facts were dropped: %v", what, sp)
	}
}

func (f *serveFixture) taskOf(t *testing.T, realm string) caller {
	t.Helper()
	return socketCaller(socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"`+realm+`","image":"img"}`)))
}

// A server has its facts by every way to it: a name of the root, by the host and
// by a realm that is lent it, a path from the root, a lent name, an inward name
// and the served name itself. No realm on the way holds anything for them.
func TestEveryWayToAServerHasItsFacts(t *testing.T) {
	f := newServeFixture(t)
	inA, inB, inC := f.wired(t)
	f.bind(t, f.daemon, "inbox", answersOK)
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"post":"a/b/inbox"}}`)
	newNamed(t, root, `{"name":"y","bind":{"mail":"post"}}`)
	for _, way := range []struct {
		what, name string
		who        caller
	}{
		{"a name of the root, from the host", "post", root},
		{"a name of the root, lent to a realm", "mail", f.taskOf(t, "y")},
		{"a lent name", "inbox", socketCaller(socketOf(f.dir, inC))},
		{"an inward name", "bot", socketCaller(socketOf(f.dir, inA))},
		{"the served name", "inbox", socketCaller(socketOf(f.dir, inB))},
	} {
		wantFacts(t, way.what, f.spanOfServerCall(t, way.who, way.name), true)
	}
}

// The old name stands for the attribute only under itself. Under another name,
// and as a left side, it is a name like any other, and no unit of the host
// serves it.
func TestTheOldNameStandsForTheAttributeOnlyUnderItself(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"other","bind":["`+RealmService+`"]}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"other/x","bind":["`+factsName+`"]}`), http.StatusNotFound, service.NotFound)
	if got := callOK(t, root, realmSvc+"/Bind", `{"realm":"other","bind":{"x":"`+factsName+`"}}`)["attrs"]; got != nil {
		t.Errorf("a bind of another name to %s gives the attributes %v", factsName, got)
	}
	newNamed(t, root, `{"name":"other/y"}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"other/y","bind":["`+factsName+`"]}`), http.StatusNotFound, service.NotFound)
	for i, bind := range []string{`{"facts":"` + factsName + `"}`, `{"` + factsName + `":"` + RealmService + `"}`} {
		if got := callOK(t, root, realmSvc+"/New", fmt.Sprintf(`{"name":"x%d","bind":%s,"images":{"img":"img"}}`, i, bind))["attrs"]; got != nil {
			t.Errorf("a New with %s gives the attributes %v", bind, got)
		}
	}
	if host.ValidName(factsName) {
		t.Errorf("a unit of the host can serve %s", factsName)
	}
}
