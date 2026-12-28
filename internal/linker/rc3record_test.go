package linker

import (
	"net/http"
	"testing"
)

// The records of a Linker of v0.1.0-rc.3 give a realm the member attrs. After
// an update the servers of such a realm have their facts as before.

// rc3Attrs are the attributes of a record of rc.3.
var rc3Attrs = map[string]any{"attrs": map[string]string{"sealab.telemetry/facts": "enabled"}}

// serversHaveFacts serves the names of wired anew, and checks that each call
// of them has the facts of the server.
func (f *serveFixture) serversHaveFacts(t *testing.T, inA, inB, inC string) {
	t.Helper()
	f.daemonLive(t, f.daemon)
	f.bind(t, f.daemon, "inbox", answersOK)
	for _, c := range []struct{ task, name string }{{inB, "inbox"}, {inC, "inbox"}, {inA, "bot"}} {
		wantFacts(t, "a call of "+c.name, f.spanOfServerCall(t, socketCaller(socketOf(f.dir, c.task)), c.name), true)
	}
}

func TestALiveRealmOfRC3KeepsTheFactsOfItsServers(t *testing.T) {
	f := newServeFixture(t)
	inA, inB, inC := f.wired(t)
	f.restart(t, map[string]map[string]any{f.a: rc3Attrs, f.b: rc3Attrs})
	f.serversHaveFacts(t, inA, inB, inC)
}

// A held realm keeps its record, with attrs, until a restart restores it. A
// network word that the realm a lacks holds the realm a/b, and what is below
// it.
func TestAHeldRealmOfRC3KeepsTheFactsOfItsServers(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	f.restart(t, map[string]map[string]any{f.a: rc3Attrs, f.b: {"attrs": rc3Attrs["attrs"], "networks": map[string]string{"gone": "gone"}}})
	if a := mustCall(t, rootCaller(f.l), "POST", realmSvc+"/Show", `{"realm":"a/b"}`); a.status != http.StatusNotFound {
		t.Fatalf("Show of a held realm answers %d %s", a.status, a.body)
	}
	if _, ok := readRecordMap(t, f.l, f.b)["attrs"]; !ok {
		t.Fatal("the record of the held realm lost attrs")
	}
	f.restart(t, map[string]map[string]any{f.b: {"networks": nil}})
	// The socket of a task of a held realm is gone, so new tasks call.
	root := rootCaller(f.l)
	f.serversHaveFacts(t, spawnIn(t, root, `{"realm":"a","image":"img"}`), spawnIn(t, root, `{"realm":"a/b","image":"img"}`), spawnIn(t, root, `{"realm":"a/b/c","image":"img"}`))
}

// rc.3 holds a realm that has an attribute which the realm above it lacks. No
// attribute holds a realm now: it restores, and its servers have their facts.
func TestARealmThatRC3HoldsForAnAttributeRestores(t *testing.T) {
	f := newServeFixture(t)
	inA, inB, inC := f.wired(t)
	f.restart(t, map[string]map[string]any{f.b: rc3Attrs})
	f.serversHaveFacts(t, inA, inB, inC)
}
