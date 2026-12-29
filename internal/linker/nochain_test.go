package linker

import (
	"slices"
	"testing"
)

// A local path reads no bind, also after a restore. A bind whose local path
// lands on a bind leads to nothing.

const metMessage = "a local path lands on a bind, and leads to nothing"

// chainRecords restarts f with the record of o in the form NAME to
// REALM/.../NAME, where /e lands on the bind /f of o/r.
func chainRecords(t *testing.T, f *serveFixture) {
	t.Helper()
	f.restart(t, map[string]map[string]any{
		realmIDOf(t, f.l, "o"):   {"own": map[string]string{"e": "r/f"}},
		realmIDOf(t, f.l, "o/r"): {"own": map[string]string{"f": "x/s"}},
	})
}

// noChainFixture has o/r/x, which serves s.
func noChainFixture(t *testing.T) *serveFixture {
	t.Helper()
	f := newServeFixture(t)
	f.realms(t, "o", "o/r", "o/r/x")
	f.daemonIn(t, "o/r/x", "s", "s")
	return f
}

// A restore follows no chain: the bind stays as the record writes it, a call of
// it reaches no server, the listing gives it an error, and each restore logs it
// once. The record takes the new form at the next change.
func TestARestoreFollowsNoChain(t *testing.T) {
	f := noChainFixture(t)
	root := rootCaller(f.l)
	f.daemonIn(t, "o/r", "q", "q")
	newNamed(t, root, `{"name":"o/k"}`)
	newNamed(t, root, `{"name":"h","bind":{"/m":"./o/r/q"}}`)
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"realm":"o/r","daemon":"q"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o/r","bind":{"/q":"./x/s"}}`)
	o, r, k, h := realmIDOf(t, f.l, "o"), realmIDOf(t, f.l, "o/r"), realmIDOf(t, f.l, "o/k"), realmIDOf(t, f.l, "h")
	f.restart(t, map[string]map[string]any{
		o:            {"own": map[string]string{"e": "r/f"}},
		r:            {"own": map[string]string{"f": "x/s", "q": "x/s"}},
		k:            {"services": map[string]string{"e": "e"}},
		rootRecordID: {"id": rootRecordID, "own": map[string]string{"ra": "o/e"}},
	})
	root = rootCaller(f.l)
	newNamed(t, root, `{"name":"j","bind":["/ra"]}`)
	for _, c := range []struct{ realm, path, want string }{
		{"o", "/e/Call", "unavailable"},
		{"o/r", "/f/Call", "o/r/x /s/Call"},
		{"o/k", "/e/Call", "unavailable"},
		{"j", "/ra/Call", "unavailable"},
		{"h", "/m/Call", "unavailable"},
	} {
		reaches(t, f.taskIn(t, c.realm), c.path, c.want)
	}
	entryHasError(t, f.taskIn(t, "o"), "/", "services", "/e")
	entryHasError(t, f.taskIn(t, "o/k"), "/", "services", "/e")
	var got []string
	for _, line := range logLines(t, f.log, metMessage) {
		got = append(got, line["realm"].(string)+" "+line["left"].(string)+" "+line["met_realm"].(string)+" "+line["met"].(string))
	}
	want := []string{RootRealm + " /ra " + o + " /e", o + " /e " + r + " /f", h + " /m " + r + " /q"}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the restore logged %q, want %q", got, want)
	}
	if own := rawRecord(t, f.l, o)["own"].(map[string]any); own["e"] != "r/f" {
		t.Errorf("the restore wrote the record of o: %v", own)
	}
	stopAll(t, root, "o")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/b":"./r"}}`)
	if own := rawRecord(t, f.l, o)["own"].(map[string]any); own["/e"] != "./r/f" {
		t.Errorf("the record of o is %v, want /e=./r/f", own)
	}
}

// Explain of a bind whose local path lands on a bind names the bind, from the
// realm that the path starts at.
func TestExplainNamesTheBindThatALocalPathMeets(t *testing.T) {
	f := noChainFixture(t)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"o","bind":{"/sealab.realm":"/sealab.realm"}}`)
	chainRecords(t, f)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"o","bind":{"/s":"./r"}}`)
	task := f.taskIn(t, "o")
	const want = "./r/f meets the bind of /f of the realm r, and a local path reads no bind: give ./r/x/s"
	for _, c := range []struct {
		from caller
		body string
	}{
		{rootCaller(f.l), `{"realm":"o","path":"/e"}`},
		{task, `{"path":"/e"}`},
		{task, `{"path":"./r/f"}`},
	} {
		got := callOK(t, c.from, realmSvc+"/Explain", c.body)
		if got["end"] != "unavailable" || got["reason"] != want {
			t.Errorf("Explain of %s ends at %v with %q, want unavailable with %q", c.body, got["end"], got["reason"], want)
		}
	}
	// The set /s does not hold f, which a bind of o/r takes.
	if got := callOK(t, task, realmSvc+"/Explain", `{"path":"/s/f"}`); got["end"] != "not_found" || got["reason"] != want {
		t.Errorf("Explain of /s/f ends at %v with %q, want not_found with %q", got["end"], got["reason"], want)
	}
}

// endOf returns what Explain says that the path of the realm leads to.
func endOf(t *testing.T, l *Linker, realm, path string) any {
	t.Helper()
	return callOK(t, rootCaller(l), realmSvc+"/Explain", `{"realm":"`+realm+`","path":"`+path+`"}`)["end"]
}

// A root record that a restore holds, and that the operator repairs, is read
// as any other: no restore follows its chain.
func TestARootRecordThatWasHeldFollowsNoChain(t *testing.T) {
	f := noChainFixture(t)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"o/r","bind":{"/f":"./x/s"}}`)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"bind":{"/lib":"./o/r/x/s"}}`)
	f.restart(t, map[string]map[string]any{rootRecordID: {"own": map[string]string{"lib": "o"}}})
	f.restart(t, map[string]map[string]any{rootRecordID: {"own": map[string]string{"lib": "o/r/f"}}})
	newNamed(t, rootCaller(f.l), `{"name":"k","bind":["/lib"]}`)
	if got := endOf(t, f.l, "k", "/lib"); got != "unavailable" {
		t.Errorf("/lib ends at %v, want unavailable", got)
	}
}

// A held record writes nothing into the binds that go through it: after its
// repair they lead as the record says.
func TestABindThroughAHeldRecordLeadsAfterItsRepair(t *testing.T) {
	f := noChainFixture(t)
	o, r := realmIDOf(t, f.l, "o"), realmIDOf(t, f.l, "o/r")
	f.restart(t, map[string]map[string]any{
		o: {"own": map[string]string{"e": "r/x/s"}},
		r: {"parent": "zzzzzzzz"},
	})
	if got := endOf(t, f.l, "o", "/e"); got != "unavailable" {
		t.Errorf("with r held, /e ends at %v, want unavailable", got)
	}
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"o","images":{"img":"img"}}`)
	f.restart(t, map[string]map[string]any{r: {"parent": o}})
	if got := endOf(t, f.l, "o", "/e"); got != "server" {
		t.Errorf("after the repair, /e ends at %v, want server", got)
	}
}

// A record of the form from before that cannot be written refuses no change of
// another realm, and no restore after it follows a chain.
func TestAFailedWriteLetsNoRestoreFollowAChain(t *testing.T) {
	f := noChainFixture(t)
	o, r := realmIDOf(t, f.l, "o"), realmIDOf(t, f.l, "o/r")
	if err := f.l.Close(); err != nil {
		t.Fatal(err)
	}
	putRecord(t, f.l, o, map[string]any{"own": map[string]string{"e": "r/f"}})
	putRecord(t, f.l, r, map[string]any{"own": map[string]string{"f": "x/s"}})
	f.l = relink(t, f.fr, f.l, func(c *Config) {
		f.config(c)
		c.storeFault = func(_, id string) error {
			if id == o {
				return errFull
			}
			return nil
		}
	})
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"o/r","bind":{"/y":"./x/s"}}`)
	f.restart(t, nil)
	reaches(t, f.taskIn(t, "o"), "/e/Call", "unavailable")
}
