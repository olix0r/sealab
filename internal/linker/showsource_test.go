package linker

import (
	"testing"
)

// nameEntryOf returns the entry of name in the services of a Show.
func nameEntryOf(t *testing.T, shown map[string]any, name string) map[string]any {
	t.Helper()
	list, _ := shown["services"].([]any)
	for _, e := range list {
		if m, _ := e.(map[string]any); m["name"] == name {
			return m
		}
	}
	t.Fatalf("Show has no name %s: %v", name, shown["services"])
	return nil
}

// Show names the source of a name that leads to no service of the host: the
// daemon that serves it, the target of an inward name, or nothing for a name
// that nothing serves now. It gives no protocol and no to for such a name.
func TestShowGivesTheSourceOfAServedAnInwardAndAKeptName(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"a/b/c"}`)
	set := map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		f.a:      {"own": map[string]string{"bot": "b/inbox", "idle": ""}},
		callOK(t, root, realmSvc+"/Show", `{"realm":"a/b/c"}`)["id"].(string): {"services": map[string]string{"inbox": "inbox"}},
	}
	f.restart(t, set)
	root = rootCaller(f.l)
	for _, c := range []struct{ realm, name, source string }{
		{"a/b", "inbox", "daemon srv"},
		{"a/b/c", "inbox", "daemon srv"},
		{"a", "bot", "b/inbox"},
		{"a", "idle", "nothing serves it now"},
	} {
		e := nameEntryOf(t, showOf(t, root, c.realm), c.name)
		if e["source"] != c.source || e["to"] != nil || e["protocol"] != nil {
			t.Errorf("Show of %s gives %v for %s, want the source %q alone", c.realm, e, c.name, c.source)
		}
	}
	// A daemon that is stopped serves nothing now.
	f.restart(t, map[string]map[string]any{f.daemon: {"stopped": true}})
	root = rootCaller(f.l)
	if e := nameEntryOf(t, showOf(t, root, "a/b/c"), "inbox"); e["source"] != "nothing serves it now" {
		t.Errorf("Show of a/b/c gives %v for inbox after the daemon stops", e)
	}
}

// A caller whose base holds a name from above sees an entry with no to and no
// source for it in a realm below the base: nothing above the base is named.
func TestShowOfARealmBelowTheBaseNamesNothingAboveTheBase(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	c := newNamed(t, root, `{"name":"a/b/c"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","bind":["`+RealmService+`"]}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a/b","bind":["`+RealmService+`"]}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a/b/c","bind":["`+RealmService+`"]}`)
	d := newNamed(t, root, `{"name":"a/b/c/d"}`)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		c:        {"services": map[string]string{"inbox": "inbox", RealmService: RealmService}},
		d:        {"services": map[string]string{"inbox": "inbox"}},
	})
	task := socketCaller(socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"a/b/c","image":"img"}`)))
	e := nameEntryOf(t, showOf(t, task, "d"), "inbox")
	if e["source"] != nil || e["to"] != nil || e["protocol"] != nil {
		t.Errorf("Show of d gives %v for inbox, want no to and no source", e)
	}
}
