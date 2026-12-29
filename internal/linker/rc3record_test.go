package linker

import (
	"net/http"
	"testing"
)

// The records of a Linker of v0.1.0-rc.3 give a realm the member attrs. After
// an update the servers of such a realm have their facts as before.

// rc3Attrs are the attributes of a record of rc.3.
var rc3Attrs = map[string]any{"attrs": map[string]string{"sealab.telemetry/facts": "enabled"}}

// serversAnswer serves the names of wired anew, and checks that each call of them
// reaches the server.
func (f *serveFixture) serversAnswer(t *testing.T, inA, inB, inC string) {
	t.Helper()
	f.daemonLive(t, f.daemon)
	f.bind(t, f.daemon, "inbox", answersOK)
	for _, c := range []struct{ task, name string }{{inB, "inbox"}, {inC, "inbox"}, {inA, "bot"}} {
		wantAnswer(t, f.callName(t, c.task, c.name), `{"ok":true}`)
	}
}

func TestALiveRealmOfRC3KeepsItsServers(t *testing.T) {
	f := newServeFixture(t)
	inA, inB, inC := f.wired(t)
	f.restart(t, map[string]map[string]any{f.a: rc3Attrs, f.b: rc3Attrs})
	f.serversAnswer(t, inA, inB, inC)
}

// A held realm keeps its record, with attrs, until a restart restores it. A
// network word that the realm a lacks holds the realm a/b, and what is below
// it.
func TestAHeldRealmOfRC3KeepsItsServers(t *testing.T) {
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
	f.serversAnswer(t, spawnIn(t, root, `{"realm":"a","image":"img"}`), spawnIn(t, root, `{"realm":"a/b","image":"img"}`), spawnIn(t, root, `{"realm":"a/b/c","image":"img"}`))
}

// rc.3 holds a realm that has an attribute which the realm above it lacks. No
// attribute holds a realm now: it restores, and its servers answer.
func TestARealmThatRC3HoldsForAnAttributeRestores(t *testing.T) {
	f := newServeFixture(t)
	inA, inB, inC := f.wired(t)
	f.restart(t, map[string]map[string]any{f.b: rc3Attrs})
	f.serversAnswer(t, inA, inB, inC)
}
