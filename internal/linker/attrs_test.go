package linker

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"slices"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// factsAttrs is the member attrs that gives the attribute of facts.
const factsAttrs = `"attrs":{"sealab.telemetry/facts":"enabled"}`

// wantAttrs checks the member attrs of an answer of New, Show or Bind.
func wantAttrs(t *testing.T, what string, out map[string]any, facts bool) {
	t.Helper()
	got, _ := out["attrs"].(map[string]any)
	want := map[string]any{}
	if facts {
		want["sealab.telemetry/facts"] = "enabled"
	}
	if !maps.Equal(got, want) {
		t.Errorf("%s: attrs are %v, want %v", what, out["attrs"], want)
	}
}

// shown is the answer of Show about the realm, or about the caller's own for "".
func shown(t *testing.T, c caller, realm string) map[string]any {
	t.Helper()
	if realm == "" {
		return callOK(t, c, realmSvc+"/Show", `{}`)
	}
	return callOK(t, c, realmSvc+"/Show", `{"realm":"`+realm+`"}`)
}

// The root holds the attribute, a maker lends it only when it holds it, and no
// name stands for it.
func TestAMakerLendsOnlyAnAttributeThatItHolds(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	wantAttrs(t, "the root", shown(t, root, ""), true)
	if got := heldNames(t, root); contains(got, factsName) {
		t.Errorf("the host holds %v, want no %s", got, factsName)
	}
	wantCodeOf(t, mustCall(t, root, "GET", "/"+factsName, ""), http.StatusNotFound, service.NotFound)
	made := callOK(t, root, realmSvc+"/New", `{"name":"holder","bind":["`+RealmService+`"],"images":{"img":"img"},`+factsAttrs+`}`)
	wantAttrs(t, "New", made, true)
	newNamed(t, root, `{"name":"other","bind":["`+RealmService+`"]}`)
	wantAttrs(t, "a realm that was not lent it", shown(t, root, "other"), false)
	newNamed(t, root, `{"name":"holder/below"}`)
	wantAttrs(t, "below a holder, not lent", shown(t, root, "holder/below"), false)
	newNamed(t, root, `{"name":"holder/lent",`+factsAttrs+`}`)
	newNamed(t, root, `{"name":"other/y"}`)
	for _, call := range [][2]string{
		{"/New", `{"name":"other/x",` + factsAttrs + `}`},
		{"/Bind", `{"realm":"other/y",` + factsAttrs + `}`},
		{"/New", `{"name":"holder/below/x",` + factsAttrs + `}`},
	} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+call[0], call[1]), http.StatusNotFound, service.NotFound)
	}
	// A task in the realm sees what it holds, and lends it.
	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"holder","image":"img"}`)))
	wantAttrs(t, "a task's own realm", shown(t, task, ""), true)
	var described struct{ Realm map[string]any }
	if err := json.Unmarshal(mustCall(t, task, "GET", "/", "").body, &described); err != nil {
		t.Fatal(err)
	}
	wantAttrs(t, "GET / of a task", described.Realm, true)
	wantAttrs(t, "a task's New", callOK(t, task, realmSvc+"/New", `{"name":"mine",`+factsAttrs+`}`), true)
	// A lent attribute goes with an exact Bind of the maker alone when no
	// realm below holds it, and a realm below is refused the loss.
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"holder","bind":["`+RealmService+`"],"images":{"img":"img"},"exact":true}`), http.StatusBadRequest, service.InvalidArgument)
}

// A task cannot set the attribute on its own realm.
func TestATaskCannotGiveItsOwnRealmTheAttribute(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"r","bind":["`+RealmService+`"]}`)
	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"r","image":"img"}`)))
	wantCodeOf(t, mustCall(t, task, "POST", realmSvc+"/Bind", `{`+factsAttrs+`}`), http.StatusBadRequest, service.InvalidArgument)
	wantCodeOf(t, mustCall(t, task, "POST", realmSvc+"/Bind", `{"realm":"r",`+factsAttrs+`}`), http.StatusNotFound, service.NotFound)
	wantCodeOf(t, mustCall(t, task, "POST", realmSvc+"/New", `{"name":"sub",`+factsAttrs+`}`), http.StatusNotFound, service.NotFound)
	wantAttrs(t, "the realm of the task", shown(t, root, "r"), false)
}

// A key of another form, a key that the Linker does not know and a value that
// it does not know are refused.
func TestAnUnknownAttributeIsRefused(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"r"}`)
	for _, attrs := range []string{
		`{"facts":"enabled"}`,
		`{"sealab.telemetry":"enabled"}`,
		`{"sealab.telemetry/":"enabled"}`,
		`{"/facts":"enabled"}`,
		`{"sealab.telemetry/facts/more":"enabled"}`,
		`{"sealab.telemetry/other":"enabled"}`,
		`{"sealab.telemetry/facts":"disabled"}`,
		`{"sealab.telemetry/facts":""}`,
	} {
		for _, call := range [][2]string{{"/New", `{"name":"x","attrs":` + attrs + `}`}, {"/Bind", `{"realm":"r","attrs":` + attrs + `}`}} {
			a := mustCall(t, root, "POST", realmSvc+call[0], call[1])
			if a.status != http.StatusBadRequest {
				t.Errorf("%s %s answers %d %s, want 400", call[0], call[1], a.status, a.body)
			}
		}
	}
	// The old name beside another value is refused, and not overwritten.
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"x","bind":["`+factsName+`"],"attrs":{"sealab.telemetry/facts":"disabled"}}`), http.StatusBadRequest, service.InvalidArgument)
}

// A Bind adds the attribute, and an exact Bind sets the attributes to those of
// the body.
func TestABindSetsAttributes(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"r"}`)
	wantAttrs(t, "a Bind", callOK(t, root, realmSvc+"/Bind", `{"realm":"r",`+factsAttrs+`}`), true)
	wantAttrs(t, "a Bind of another member", callOK(t, root, realmSvc+"/Bind", `{"realm":"r","env":{"A":"b"}}`), true)
	wantAttrs(t, "an exact Bind with it", callOK(t, root, realmSvc+"/Bind", `{"realm":"r",`+factsAttrs+`,"exact":true}`), true)
	wantAttrs(t, "an exact Bind without it", callOK(t, root, realmSvc+"/Bind", `{"realm":"r","exact":true}`), false)
}

// The old name in a body is the attribute, and no name.
func TestABodyWithTheOldNameGivesTheAttribute(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	for _, out := range []map[string]any{
		callOK(t, root, realmSvc+"/New", `{"name":"r","bind":["`+factsName+`"]}`),
		callOK(t, root, realmSvc+"/New", `{"name":"s","bind":{"`+factsName+`":"`+factsName+`"}}`),
		callOK(t, root, realmSvc+"/New", `{"name":"r/below","bind":["`+factsName+`"]}`),
		shown(t, root, "r"),
		callOK(t, root, realmSvc+"/Bind", `{"realm":"r","bind":["`+factsName+`"],"exact":true,"images":{"img":"img"}}`),
	} {
		wantAttrs(t, "the old name", out, true)
		if got := nameList(out); len(got) != 0 {
			t.Errorf("the realm holds the names %v, want none", got)
		}
	}
}

// A record with the old name restores to the attribute. The restore does not
// write it, and its next change does.
func TestARecordWithTheOldNameRestoresAsTheAttribute(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	f.bind(t, f.daemon, "inbox", answersOK)
	old := map[string]any{"services": map[string]string{factsName: factsName}}
	root := rootCaller(f.l)
	lendFacts(t, root, "a", "a/b")
	withTest := map[string]any{"services": map[string]string{"test.B": "test.B", factsName: factsName}}
	f.restart(t, map[string]map[string]any{f.a: withTest, f.b: old})
	before, err := os.ReadFile(f.l.recordPath(f.b))
	if err != nil {
		t.Fatal(err)
	}
	f.restart(t, nil)
	after, err := os.ReadFile(f.l.recordPath(f.b))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("a restore wrote the record: %s, was %s", after, before)
	}
	root = rootCaller(f.l)
	out := shown(t, root, "a/b")
	wantAttrs(t, "the restored realm", out, true)
	if got := nameList(out); contains(got, factsName) {
		t.Errorf("Show gives the names %v, want no %s", got, factsName)
	}
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a/b","bind":["test.B"]}`)
	rec := readRecordMap(t, f.l, f.b)
	if got, _ := rec["attrs"].(map[string]any); got["sealab.telemetry/facts"] != "enabled" {
		t.Errorf("the record holds attrs %v", rec["attrs"])
	}
	if got, _ := rec["services"].(map[string]any); got[factsName] != nil {
		t.Errorf("the record still binds %s: %v", factsName, got)
	}
}

// A tree of realms whose records all hold the old name restores in one start,
// and a daemon at the bottom states facts.
func TestATreeOfRecordsWithTheOldNameRestoresInOneStart(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	f.bind(t, f.daemon, "inbox", answersOK)
	f.restart(t, map[string]map[string]any{
		f.a: {"services": map[string]string{serviceA: serviceA, factsName: factsName}},
		f.b: {"services": map[string]string{factsName: factsName}},
	})
	wantFacts(t, "after one start", f.spanOfServerCall(t, f.taskOf(t, "a/b"), "inbox"), true)
}

// A restore checks an attribute against the realm above, and holds a realm
// that fails, or that holds an attribute that the Linker does not know.
func TestARestoreHoldsARealmWhoseMakerLacksTheAttribute(t *testing.T) {
	for what, set := range map[string]map[string]any{
		"the maker lacks it": {"attrs": map[string]string{"sealab.telemetry/facts": "enabled"}},
		"an unknown value":   {"attrs": map[string]string{"sealab.telemetry/facts": "disabled"}},
		"the old name":       {"services": map[string]string{factsName: factsName}},
	} {
		t.Run(what, func(t *testing.T) {
			f := newServeFixture(t)
			f.restart(t, map[string]map[string]any{f.b: set})
			var names []string
			for _, e := range callOK(t, rootCaller(f.l), realmSvc+"/List", `{}`)["realms"].([]any) {
				names = append(names, e.(map[string]any)["name"].(string))
			}
			if !slices.Equal(names, []string{"a"}) {
				t.Errorf("the realms are %v, want a alone", names)
			}
		})
	}
}

// A maker cannot lose an attribute that a realm below holds.
func TestAMakerKeepsAnAttributeThatARealmBelowHolds(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a",`+factsAttrs+`}`)
	newNamed(t, root, `{"name":"a/b",`+factsAttrs+`}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","images":{"img":"img"},"exact":true}`), http.StatusBadRequest, service.InvalidArgument)
	wantAttrs(t, "after the refused Bind", shown(t, root, "a"), true)
}

// A daemon that comes to serve a name changes the names of its realm, and the
// attributes stay.
func TestAServedNameKeepsTheAttributesOfItsRealm(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a",`+factsAttrs+`}`)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"srv","realm":"a","image":"img","args":["run"],"serve":["inbox"]}`)
	waitFor(t, func() bool { return contains(nameList(shown(t, root, "a")), "inbox") })
	wantAttrs(t, "with a served name", shown(t, root, "a"), true)
}

// dropAttrsLocked takes the attributes of the realm p with an exact Bind from
// the host, as far as the change under the lock. The caller holds l.mu.
func dropAttrsLocked(t *testing.T, l *Linker, p *child) {
	ch, err := l.planBind(p, nil, bindInput{Images: map[string]string{"img": "img"}, Exact: true}, nil)
	if err == nil {
		err = l.commitBind(p, ch)
	}
	if err != nil {
		t.Errorf("the realm above cannot drop its attributes: %v", err)
	}
}

func realmAt(t *testing.T, l *Linker, name string) *child {
	t.Helper()
	x, err := l.realmNamed(nil, name)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// The realm above loses the attribute while a Bind that lends it sets its
// limits, with no lock held. The plan that the Bind makes again refuses it.
func TestABindRefusesAnAttributeThatItsMakerLostDuringTheCall(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"p",`+factsAttrs+`}`)
	newNamed(t, root, `{"name":"p/x"}`)
	p := realmAt(t, l, "p")
	dropped := false
	fr.onLimit = func(runner.LimitInput) {
		if dropped {
			return
		}
		dropped = true
		l.mu.Lock()
		defer l.mu.Unlock()
		dropAttrsLocked(t, l, p)
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"p/x","memory_max":1073741824,`+factsAttrs+`}`), http.StatusNotFound, service.NotFound)
	if !dropped {
		t.Fatal("the Bind set no limit")
	}
	wantAttrs(t, "after the refusal", shown(t, root, "p/x"), false)
}

// The realm above loses the attribute after New read the held set above, and
// before New checks the attribute again. The check answers as for an attribute
// that the maker does not hold, and without it launch answers that the realm
// above changed. A loss before that read meets this check alone, and no hook
// of a test is there.
func TestANewRefusesAnAttributeThatItsMakerLostDuringTheCall(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"p",`+factsAttrs+`}`)
	p := realmAt(t, l, "p")
	draw, dropped := l.drawID, false
	// The Linker draws the id of the new realm with l.mu held.
	l.drawID = func() string {
		if !dropped {
			dropped = true
			dropAttrsLocked(t, l, p)
		}
		return draw()
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"p/x",`+factsAttrs+`}`), http.StatusNotFound, service.NotFound)
	if !dropped {
		t.Fatal("New drew no id")
	}
}
