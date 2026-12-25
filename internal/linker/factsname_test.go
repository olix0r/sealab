package linker

import (
	"fmt"
	"io"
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

// The server whose realm holds the attribute has its facts by every way to it: a
// name of the root, by the host and by a realm that is lent it, a path from the
// root, a lent name, an inward name and the served name itself.
func TestEveryWayToAServerWhoseRealmHoldsTheAttributeHasItsFacts(t *testing.T) {
	f := newServeFixture(t)
	inA, inB, inC := f.wired(t)
	f.bind(t, f.daemon, "inbox", answersOK)
	root := rootCaller(f.l)
	lendFacts(t, root, "a", "a/b")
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

// A server whose realm lacks the attribute has no facts, though the root binds
// its name, the caller's realm holds the attribute and so does the realm that
// holds the name of the service. A list that breaks the rules is not read either.
func TestAServerWhoseRealmLacksTheAttributeHasNoFacts(t *testing.T) {
	f := newServeFixture(t)
	inA, _, _ := f.wired(t)
	broken := false
	f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !broken {
			answersOK(w, r)
			return
		}
		w.Header().Set(http.TrailerPrefix+service.FactsTrailer, "sec ret")
		io.WriteString(w, `{"ok":true}`)
	}))
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"post":"a/b/inbox"}}`)
	lendFacts(t, root, "a")
	wantFacts(t, "a name of the root", f.spanOfServerCall(t, root, "post"), false)
	caller := socketCaller(socketOf(f.dir, inA))
	wantAttrs(t, "the caller", shown(t, root, "a"), true)
	wantFacts(t, "a caller and a holder of the service name that hold the attribute", f.spanOfServerCall(t, caller, "bot"), false)
	broken = true
	wantFacts(t, "a list that breaks the rules", f.spanOfServerCall(t, root, "post"), false)
}

// The realm at the end of a path decides, and no realm on the way.
func TestARealmBetweenDoesNotGiveTheServerFacts(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"a/b/c"}`)
	d := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"deep","realm":"a/b/c","image":"img","args":["run"]}`)["id"].(string)
	f.restart(t, map[string]map[string]any{
		d:   {"serve": []string{"inbox"}},
		f.a: {"own": map[string]string{"bot": "b/c/inbox"}},
	})
	f.bind(t, d, "inbox", answersOK)
	root = rootCaller(f.l)
	lendFacts(t, root, "a", "a/b")
	inA := f.taskOf(t, "a")
	wantFacts(t, "the realms above hold the attribute", f.spanOfServerCall(t, inA, "bot"), false)
	lendFacts(t, root, "a/b/c")
	wantFacts(t, "the realm of the daemon holds the attribute", f.spanOfServerCall(t, inA, "bot"), true)
}

// The attribute lent between two calls of one running daemon gives the second its
// facts. A Bind that takes it from the realm waits, as every Bind that takes a
// name does, until the daemon stops.
func TestTheAttributeLentAndTakenFromTheRealmOfARunningDaemon(t *testing.T) {
	f := newServeFixture(t)
	_, inB, inC := f.wired(t)
	f.bind(t, f.daemon, "inbox", answersOK)
	root, task := rootCaller(f.l), socketCaller(socketOf(f.dir, inB))
	wantFacts(t, "before the loan", f.spanOfServerCall(t, task, "inbox"), false)
	lendFacts(t, root, "a", "a/b")
	wantFacts(t, "after the loan", f.spanOfServerCall(t, task, "inbox"), true)
	take := `{"realm":"a/b","exact":true,"images":{"img":"img"}}`
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", take), http.StatusBadRequest, service.InvalidArgument)
	wantFacts(t, "after the refused Bind", f.spanOfServerCall(t, task, "inbox"), true)
	for _, id := range []string{inB, inC} {
		callOK(t, root, taskSvc+"/Stop", `{"task":"`+id+`"}`)
	}
	callOK(t, root, taskSvc+"/StopDaemon", `{"daemon":"srv","realm":"a/b"}`)
	callOK(t, root, realmSvc+"/Bind", take)
	f.seenCalls = len(f.fr.callLog())
	callOK(t, root, taskSvc+"/StartDaemon", `{"daemon":"srv","realm":"a/b"}`)
	f.bind(t, f.daemon, "inbox", answersOK)
	wantFacts(t, "after the attribute is taken", f.spanOfServerCall(t, f.taskOf(t, "a/b"), "inbox"), false)
}

// A restore keeps the attribute, and the facts with it.
func TestARestoredRealmThatHoldsTheAttributeHasFacts(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	f.bind(t, f.daemon, "inbox", answersOK)
	lendFacts(t, rootCaller(f.l), "a", "a/b")
	f.restart(t, nil)
	wantFacts(t, "after a restart", f.spanOfServerCall(t, f.taskOf(t, "a/b"), "inbox"), true)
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
