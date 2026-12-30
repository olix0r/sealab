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

// Show names the source of a name that leads to no service of the system: the
// daemon that serves it, the target of an inward name, or nothing for a name
// that nothing serves now. A name that a realm above serves or takes inward has
// an absolute path, from the root. It gives no protocol and no to for such a name.
func TestShowGivesTheSourceOfAServedAnInwardAndAKeptName(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"a/b/c"}`)
	k := newNamed(t, root, `{"name":"a/k"}`)
	m := newNamed(t, root, `{"name":"a/k/m"}`)
	set := map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		f.a:      {"own": map[string]string{"bot": "b/inbox", "idle": ""}},
		k:        {"services": map[string]string{"bot": "bot"}},
		m:        {"services": map[string]string{"deep": "bot"}},
		callOK(t, root, realmSvc+"/Show", `{"realm":"a/b/c"}`)["id"].(string): {"services": map[string]string{"inbox": "inbox"}},
	}
	f.restart(t, set)
	root = rootCaller(f.l)
	for _, c := range []struct{ realm, name, source string }{
		{"a/b", "inbox", "daemon srv"},
		{"a/b/c", "inbox", "/a/b/inbox"},
		{"a", "bot", "b/inbox"},
		{"a/k", "bot", "/a/b/inbox"},
		{"a/k/m", "deep", "/a/b/inbox"},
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
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","bind":["/`+RealmService+`"]}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a/b","bind":["/`+RealmService+`"]}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a/b/c","bind":["/`+RealmService+`"]}`)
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

// For a task, an absolute path starts at the task's own realm: it names no
// realm above, and not the task's realm either.
func TestAnAbsoluteSourceForATaskStartsAtItsRealm(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","bind":["/`+RealmService+`"]}`)
	c := newNamed(t, root, `{"name":"a/b/c"}`)
	k := newNamed(t, root, `{"name":"a/k"}`)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		f.a:      {"own": map[string]string{"bot": "b/inbox"}},
		c:        {"services": map[string]string{"inbox": "inbox"}},
		k:        {"services": map[string]string{"bot": "bot"}},
	})
	task := socketCaller(socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"a","image":"img"}`)))
	for _, c := range []struct{ realm, name, source string }{
		{"b", "inbox", "daemon srv"},
		{"b/c", "inbox", "/b/inbox"},
		{"k", "bot", "/b/inbox"},
	} {
		if e := nameEntryOf(t, showOf(t, task, c.realm), c.name); e["source"] != c.source || e["to"] != nil {
			t.Errorf("Show of %s gives %v for %s, want the source %q alone", c.realm, e, c.name, c.source)
		}
	}
}

// Show with no realm gives an inward name with the empty target a source while
// nothing serves it, so that a caller can tell it from a name of a realm above,
// which has none.
func TestShowOfTheCallersRealmSaysThatNothingServesAName(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","bind":["/`+RealmService+`"]}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a/b","bind":["/`+RealmService+`"]}`)
	k := newNamed(t, root, `{"name":"a/k"}`)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		f.a:      {"own": map[string]string{"bot": "b/inbox", "idle": ""}},
		f.b:      {"own": map[string]string{"inbox": ""}},
		k:        {"services": map[string]string{"idle": "idle", RealmService: RealmService}},
	})
	entry := func(realm, name string) map[string]any {
		task := socketCaller(socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"`+realm+`","image":"img"}`)))
		return nameEntryOf(t, callOK(t, task, realmSvc+"/Show", `{}`), name)
	}
	check := func(realm, name string, source any) {
		t.Helper()
		if e := entry(realm, name); e["source"] != source || e["to"] != nil || e["given"] != nil {
			t.Errorf("Show in %s gives %v for %s, want the source %v", realm, e, name, source)
		}
	}
	check("a", "idle", "nothing serves it now")
	check("a", "bot", "b/inbox")
	check("a", serviceA, nil)
	// The name of a realm above that nothing serves is lent: no source.
	check("a/k", "idle", nil)
	// A live daemon serves the name of the empty target.
	check("a/b", "inbox", nil)
	f.restart(t, map[string]map[string]any{f.daemon: {"stopped": true}})
	check("a/b", "inbox", "nothing serves it now")
}

// A name that the root binds no more has no source, in the realm that holds it
// and in one below, and Explain names no local path: nobody wrote one.
func TestANameThatTheRootUnboundHasNoSource(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "srv", "x")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/jev":"./svc/x"}}`)
	newNamed(t, root, `{"name":"r","bind":["/jev"]}`)
	newNamed(t, root, `{"name":"r/k","bind":["/jev"]}`)
	callOK(t, root, realmSvc+"/Bind", `{"unbind":{"bind":["/jev"]}}`)
	for _, realm := range []string{"r", "r/k"} {
		if e := nameEntryOf(t, showOf(t, root, realm), "jev"); e["source"] != nil || e["to"] != "jev" {
			t.Errorf("Show of %s gives %v, want the to /jev and no source", realm, e)
		}
		if _, why := explain(t, root, `{"realm":"`+realm+`","path":"/jev"}`); why != "/jev leads to nothing: a bind leads to nothing" {
			t.Errorf("Explain in %s gives the reason %q", realm, why)
		}
		wantCodeOf(t, mustCall(t, f.taskIn(t, realm), "POST", "/jev/Call", `{}`), 503, "unavailable")
	}
}
