package linker

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// unbind makes a Bind that removes what members, the body of unbind, names,
// from the realm ref, or from the caller's own realm or the root for an empty
// ref.
func unbind(t *testing.T, c caller, ref, members string) answer {
	t.Helper()
	return mustCall(t, c, "POST", realmSvc+"/Bind", `{"realm":"`+ref+`","unbind":`+members+`}`)
}

// unbound is unbind that must be taken.
func unbound(t *testing.T, c caller, ref, members string) map[string]any {
	t.Helper()
	return callOK(t, c, realmSvc+"/Bind", `{"realm":"`+ref+`","unbind":`+members+`}`)
}

// unbindRefused is unbind that must get the status and the code, and returns
// the message.
func unbindRefused(t *testing.T, c caller, ref, members string, status int, code string) string {
	t.Helper()
	a := unbind(t, c, ref, members)
	wantCodeOf(t, a, status, code)
	return messageOf(a)
}

func wantSays(t *testing.T, message string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(message, w) {
			t.Errorf("the refusal %q does not say %q", message, w)
		}
	}
}

// newUnbindLinker is a Linker whose root holds two words of each kind and two
// tethers, and whose realm svc holds each of them.
func newUnbindLinker(t *testing.T, fr *fakeRunner, mod func(*Config)) (*Linker, caller, string) {
	t.Helper()
	l, _ := newBareLinker(t, fr, mod)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"img":"localhost/img","old":"localhost/old"},"networks":{"inet":"`+inet+`","lan":"lan"},"devices":{"gpu":"`+gpu+`"},"tethers":{"/a":"out a","/b":"out b"}`)
	svc := callOK(t, root, realmSvc+"/New", `{"name":"svc","bind":["/`+serviceA+`"],"images":{"img":"img","old":"old"},"networks":{"inet":"inet","lan":"lan"},"devices":{"gpu":"gpu"},"tethers":{"/a":"/a","/b":"/b"}}`)["id"].(string)
	return l, root, svc
}

// What the call does not name stays in the record as it was, and a restart
// keeps the realm without what went.
func TestUnbindTakesWhatItNamesAndKeepsTheRest(t *testing.T) {
	fr := newFakeRunner()
	l, root, svc := newUnbindLinker(t, fr, nil)
	want := readRecordMap(t, l, svc)
	unbound(t, root, "svc", `{"bind":["/`+serviceA+`"],"images":["old","old"],"networks":["inet"],"devices":["gpu"],"tethers":["/a"]}`)
	delete(want["images"].(map[string]any), "old")
	delete(want["networks"].(map[string]any), "inet")
	delete(want["tethers"].(map[string]any), "/a")
	delete(want, "devices")
	want["services"] = map[string]any{}
	if got := readRecordMap(t, l, svc); !jsonEqual(got, want) {
		t.Errorf("the record is %v, want %v", got, want)
	}
	check := func(l *Linker) {
		t.Helper()
		shown := callOK(t, rootCaller(l), realmSvc+"/Show", `{"realm":"svc"}`)
		if !jsonEqual(shown["images"], []map[string]string{{"given": "img", "image": "img", "source": "localhost/img"}}) || shown["devices"] != nil || len(shown["services"].([]any)) != 0 {
			t.Errorf("Show gives %v", shown)
		}
		wantTethers(t, rootCaller(l), "svc", "/b=out b|/b=/b")
	}
	check(l)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	check(relink(t, fr, l, nil))
}

// A call with one key that the realm does not hold names it and takes nothing,
// and a name that a prefix provides is no key of its own.
func TestUnbindOfAKeyThatTheRealmDoesNotHoldTakesNothing(t *testing.T) {
	l, root, svc := newUnbindLinker(t, newFakeRunner(), nil)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"svc","bind":{"/p":"/`+serviceA+`"},"tethers":{"/net":"/a"}}`)
	kept := readRecordMap(t, l, svc)
	m := unbindRefused(t, root, "svc", `{"images":["old","nope"],"networks":["wan"]}`, http.StatusNotFound, service.NotFound)
	wantSays(t, m, "image nope", "network wan")
	m = unbindRefused(t, root, "svc", `{"images":["old"],"bind":["/p/q"]}`, http.StatusNotFound, service.NotFound)
	wantSays(t, m, "/p/q", "unbind /p ")
	wantSays(t, m, "(the bind /p is above it: unbind /p takes away all that /p gives)")
	unbindRefused(t, root, "svc", `{"devices":["cpu"]}`, http.StatusNotFound, service.NotFound)
	if got := readRecordMap(t, l, svc); !jsonEqual(got, kept) {
		t.Errorf("a refused call left the record %v, want %v", got, kept)
	}
}

// unbind stands alone in its call.
func TestUnbindIsAloneInItsCall(t *testing.T) {
	_, root, _ := newUnbindLinker(t, newFakeRunner(), nil)
	for _, body := range []string{
		`{"realm":"svc","exact":true,"unbind":{"images":["old"]}}`,
		`{"realm":"svc","images":{"x":"img"},"unbind":{"images":["old"]}}`,
		`{"realm":"svc","cpu_max":2,"unbind":{"images":["old"]}}`,
		`{"realm":"svc","unbind":{}}`,
		`{"unbind":{}}`,
	} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", body), http.StatusBadRequest, service.InvalidArgument)
	}
}

// A word that a running task names does not go, and one that it does not name
// does.
func TestUnbindOfAWordWaitsOnlyForATaskThatNamesIt(t *testing.T) {
	_, root, _ := newUnbindLinker(t, newFakeRunner(), nil)
	task := spawnIn(t, root, `{"realm":"svc","image":"img","network":"lan","devices":["gpu"],"label":"build"}`)
	for members, word := range map[string]string{`{"images":["img"]}`: "image img", `{"networks":["lan"]}`: "network lan", `{"devices":["gpu"]}`: "device gpu"} {
		m := unbindRefused(t, root, "svc", members, http.StatusBadRequest, service.InvalidArgument)
		wantSays(t, m, task, "build", "svc", word)
	}
	unbound(t, root, "svc", `{"images":["old"],"networks":["inet"]}`)
}

// A daemon names its words in any state, stopped too.
func TestUnbindOfAWordThatAStoppedDaemonNamesIsRefused(t *testing.T) {
	_, root, _ := newUnbindLinker(t, newFakeRunner(), nil)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"relay","realm":"svc","image":"img","network":"inet","devices":["gpu"]}`)
	callOK(t, root, taskSvc+"/StopDaemon", `{"daemon":"relay","realm":"svc"}`)
	for _, members := range []string{`{"images":["img"]}`, `{"networks":["inet"]}`, `{"devices":["gpu"]}`} {
		wantSays(t, unbindRefused(t, root, "svc", members, http.StatusBadRequest, service.InvalidArgument), "the daemon relay")
	}
	unbound(t, root, "svc", `{"images":["old"],"networks":["lan"]}`)
}

// The task of a realm that is being removed names its words until the removal
// lands. The word of a realm below is the word of the realm above that it gives.
func TestUnbindOfAWordWaitsForARemovalThatHasNotLanded(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newBareLinker(t, fr, quickRetries)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"img":"localhost/img"}`)
	callOK(t, root, realmSvc+"/New", `{"name":"top","images":{"i":"img"}}`)
	callOK(t, root, realmSvc+"/New", `{"name":"top/low","images":{"j":"i"}}`)
	spawnIn(t, root, `{"realm":"top/low","image":"j"}`)
	fail := func(err error) {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		fr.removeErr = err
	}
	fail(errDown)
	callOK(t, root, realmSvc+"/Remove", `{"realm":"top/low"}`)
	unbindRefused(t, root, "top", `{"images":["i"]}`, http.StatusBadRequest, service.InvalidArgument)
	unbindRefused(t, root, "", `{"images":["img"]}`, http.StatusBadRequest, service.InvalidArgument)
	fail(nil)
	waitFor(t, func() bool { return unbind(t, root, "top", `{"images":["i"]}`).status == http.StatusOK })
}

// A task with no network word has the tethers of its record, and hinders the
// removal of each. A task with a network word has none. A stopped daemon does
// not hinder, and the answer names it.
func TestUnbindOfATetherWaitsForATaskThatHasIt(t *testing.T) {
	_, root, _ := newUnbindLinker(t, newFakeRunner(), nil)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"relay","realm":"svc","image":"img","network":"lan"}`)
	callOK(t, root, taskSvc+"/StopDaemon", `{"daemon":"relay","realm":"svc"}`)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"idle","realm":"svc","image":"img"}`)
	callOK(t, root, taskSvc+"/StopDaemon", `{"daemon":"idle","realm":"svc"}`)
	waitFor(t, func() bool {
		return unbind(t, root, "svc", `{"images":["old"]}`).status == http.StatusOK
	})
	spawnIn(t, root, `{"realm":"svc","image":"img","network":"lan"}`)
	task := spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	m := unbindRefused(t, root, "svc", `{"tethers":["/a"]}`, http.StatusBadRequest, service.InvalidArgument)
	wantSays(t, m, task, "/a")
	callOK(t, root, taskSvc+"/Stop", `{"realm":"svc","task":"`+task+`"}`)
	var a answer
	waitFor(t, func() bool {
		a = unbind(t, root, "svc", `{"tethers":["/a"]}`)
		return a.status == http.StatusOK
	})
	var out map[string]any
	if err := json.Unmarshal(a.body, &out); err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(out["unbound"], map[string]any{"daemons": []map[string]string{{"daemon": "idle", "realm": "svc"}}}) {
		t.Errorf("the answer says %v", out["unbound"])
	}
}

// A task hinders a removal by the paths and texts of its record, and not by
// its rules: a second path with a rule that the task keeps hinders all the
// same. A task of a realm below that keeps its paths does not.
func TestUnbindComparesThePathsOfATaskAndNotItsRules(t *testing.T) {
	l, root := newTetherLinker(t, newFakeRunner(), nil, map[string]string{"/tunnel": "out a; out b; out c; out d; out e", "/old": "out a"})
	svc := newTetherRealm(t, root, "svc", `{"/tunnel":"/tunnel","/old":"/old"}`)
	task := spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	kept := readRecordMap(t, l, svc)
	wantSays(t, unbindRefused(t, root, "svc", `{"tethers":["/old"]}`, http.StatusBadRequest, service.InvalidArgument), task, "/old")
	wantSays(t, unbindRefused(t, root, "", `{"tethers":["/old"]}`, http.StatusBadRequest, service.InvalidArgument), "svc")
	if got := readRecordMap(t, l, svc); !jsonEqual(got, kept) {
		t.Errorf("a refused call left the record %v, want %v", got, kept)
	}
	newTetherRealm(t, root, "svc/low", `{"/t":"/tunnel"}`)
	spawnIn(t, root, `{"realm":"svc/low","image":"img"}`)
	callOK(t, root, taskSvc+"/Stop", `{"realm":"svc","task":"`+task+`"}`)
	waitFor(t, func() bool { return unbind(t, root, "svc", `{"tethers":["/old"]}`).status == http.StatusOK })
}

// A start with no network has the tethers of its realm before its record
// holds them.
func TestUnbindOfATetherWaitsForAStartThatHasNotRecordedItsTethers(t *testing.T) {
	fr := newFakeRunner()
	l, root, _ := newUnbindLinker(t, fr, nil)
	var during answer
	fr.onStart = func(in runner.StartInput) error {
		l.mu.Lock()
		for c := range l.launching {
			c.rec.Tethers = nil
		}
		l.mu.Unlock()
		during = unbind(t, root, "svc", `{"tethers":["/a"]}`)
		return nil
	}
	spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	wantCodeOf(t, during, http.StatusBadRequest, service.InvalidArgument)
	wantSays(t, messageOf(during), "/a")
}

// A removal that comes between the read of a word and the start's place in the
// Linker is taken, and the start is refused.
func TestUnbindRacesAStartThatTakesTheWord(t *testing.T) {
	fr := newFakeRunner()
	c := &hookedClock{hook: func() {}}
	_, root, _ := newUnbindLinker(t, fr, func(cfg *Config) { cfg.clock = c })
	var during answer
	c.hook = func() {
		c.hook = func() {}
		during = unbind(t, root, "svc", `{"networks":["lan"]}`)
	}
	a := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"svc","image":"img","network":"lan"}`)
	if during.status != http.StatusOK {
		t.Fatalf("the removal answered %d %s", during.status, during.body)
	}
	wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
	if n := len(fr.started()); n != 0 {
		t.Errorf("the Runner started %d tasks", n)
	}
}

// NewDaemon checks its words again when it records the daemon: a Bind that
// takes one in between refuses it.
func TestADaemonIsNotMadeWithAWordThatABindTookDuringTheCall(t *testing.T) {
	for _, members := range []string{`"networks":{}`, `"devices":{}`, `"images":{"other":"img"}`} {
		fr := newFakeRunner()
		c := &hookedClock{hook: func() {}}
		_, root, _ := newUnbindLinker(t, fr, func(cfg *Config) { cfg.clock = c })
		var bind answer
		c.hook = func() {
			c.hook = func() {}
			bind = mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"svc","exact":true,`+members+`}`)
		}
		a := mustCall(t, root, "POST", taskSvc+"/NewDaemon", `{"name":"relay","realm":"svc","image":"img","network":"lan","devices":["gpu"],"cron":"0 3 1 * *"}`)
		if bind.status != http.StatusOK {
			t.Fatalf("the Bind answered %d %s", bind.status, bind.body)
		}
		wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
		if got := callOK(t, root, taskSvc+"/ListDaemons", `{}`)["daemons"].([]any); len(got) != 0 {
			t.Errorf("after %s there are the daemons %v", members, got)
		}
	}
}

// A bind goes only while nothing runs in the realm, or in a realm below that
// reaches the path.
func TestUnbindOfABindWaitsForTheTasksThatReachIt(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"top","bind":["/`+serviceA+`","/sys/task"]}`)
	newNamed(t, root, `{"name":"top/near","bind":{"/b":"/sys/task"}}`)
	newNamed(t, root, `{"name":"aside"}`)
	spawnIn(t, root, `{"realm":"aside","image":"img"}`)
	spawnIn(t, root, `{"realm":"top/near","image":"img"}`)
	unbound(t, root, "top", `{"bind":["/`+serviceA+`"]}`)
	newNamed(t, root, `{"name":"top/low","bind":["/sys/task"]}`)
	spawnIn(t, root, `{"realm":"top","image":"img"}`)
	wantSays(t, unbindRefused(t, root, "top", `{"bind":["/sys/task"]}`, http.StatusBadRequest, service.InvalidArgument), "top/near", "top/low")
	unbound(t, root, "top/low", `{"bind":["/sys/task"]}`)
}

// A realm directly below that holds what goes refuses the call, and one
// message names each and the left side to unbind there.
func TestUnbindNamesEachRealmBelowThatWouldLose(t *testing.T) {
	l, root, svc := newUnbindLinker(t, newFakeRunner(), nil)
	callOK(t, root, realmSvc+"/New", `{"name":"svc/one","images":{"mine":"old"},"tethers":{"/out":"/a"}}`)
	callOK(t, root, realmSvc+"/New", `{"name":"svc/two","bind":{"/s":"/`+serviceA+`/x"},"images":{"old":"old"},"networks":{"n":"inet"}}`)
	kept := readRecordMap(t, l, svc)
	m := unbindRefused(t, root, "svc", `{"bind":["/`+serviceA+`"],"images":["old"],"networks":["inet"],"tethers":["/a"]}`, http.StatusBadRequest, service.InvalidArgument)
	wantSays(t, m, "svc/one", "--image mine", "--tether /out", "svc/two", "--image old", "--network n", "--bind /s")
	if got := readRecordMap(t, l, svc); !jsonEqual(got, kept) {
		t.Errorf("a refused call left the record %v, want %v", got, kept)
	}
	m = unbindRefused(t, root, "", `{"images":["old"],"tethers":["/a"]}`, http.StatusBadRequest, service.InvalidArgument)
	wantSays(t, m, "svc", "--image old", "--tether /a")
}

// A longer bind that goes uncovers a shorter one, and the answer says where
// the path leads now. A shorter bind can give more rules than the realm holds.
func TestUnbindSaysWhereAnUncoveredPathLeads(t *testing.T) {
	_, root := newTetherLinker(t, newFakeRunner(), nil, map[string]string{"/wide/one": "out w", "/wide/two": "out x", "/small": "out s"})
	newTetherRealm(t, root, "svc", `{"/net":"/wide","/net/one":"/small"}`)
	out := unbound(t, root, "svc", `{"tethers":["/net/one"]}`)
	if !jsonEqual(out["unbound"], map[string]any{"uncovered": []map[string]string{{"name": "/net/one", "to": "/wide/one"}}}) {
		t.Errorf("the answer says %v", out["unbound"])
	}
	wantTethers(t, root, "svc", "/net/one=out w|/net=/wide", "/net/two=out x|/net=/wide")
}

func TestUnbindOfABindSaysWhereThePathLeads(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"top","bind":{"/p":"/sys","/p/q":"/`+serviceA+`"}}`)
	out := unbound(t, root, "top", `{"bind":["/p/q"]}`)
	if !jsonEqual(out["unbound"], map[string]any{"uncovered": []map[string]string{{"name": "/p/q", "to": "/sys/q"}}}) {
		t.Errorf("the answer says %v", out["unbound"])
	}
}

// A removal that gives a realm more than 64 rules of tethers changes nothing.
func TestUnbindThatPassesTheBoundOfRulesIsRefused(t *testing.T) {
	many := func(n int, prefix string) string {
		var rules []string
		for i := range n {
			rules = append(rules, "out "+prefix+string(rune('a'+i/26))+string(rune('a'+i%26)))
		}
		return strings.Join(rules, "; ")
	}
	l, root := newTetherLinker(t, newFakeRunner(), nil, map[string]string{"/wide/one": many(25, "w"), "/wide/two": many(8, "x"), "/small": "out s"})
	svc := newTetherRealm(t, root, "svc", `{"/net":"/wide","/net/one":"/small","/more":"/wide"}`)
	kept := readRecordMap(t, l, svc)
	wantSays(t, unbindRefused(t, root, "svc", `{"tethers":["/net/one"]}`, http.StatusBadRequest, service.InvalidArgument), "64")
	if got := readRecordMap(t, l, svc); !jsonEqual(got, kept) {
		t.Errorf("a refused call left the record %v, want %v", got, kept)
	}
}

// A removal of the root asks the Runner nothing, so it works on a host with no
// sealab-tether.
func TestUnbindOfARootTetherAsksTheRunnerNothing(t *testing.T) {
	fr := newFakeRunner()
	_, root := newTetherLinker(t, fr, nil, map[string]string{"/a": "out a", "/b": "out b"})
	fr.checkFault = func(string) error { return service.Errorf(service.Unavailable, noSealabTether) }
	fr.asked()
	unbound(t, root, "", `{"tethers":["/a"]}`)
	if got := fr.asked(); len(got) != 0 {
		t.Errorf("the removal asked the Runner for %q", got)
	}
	wantTethers(t, root, "", "/b=out b")
}

// On the host, unbind takes the words, the tethers and the inward names of the
// root, and a restart keeps the root without them.
func TestUnbindOfTheRootTakesWordsAndNames(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	giveRoot(t, root, `"bind":{"/bot":"./svc/inbox","/adm":"./svc/other"},"images":{"held":"localhost/held","free":"localhost/free"},"networks":{"inet":"pasta"}`)
	out := unbound(t, root, "", `{"bind":["/adm"],"images":["free"],"networks":["inet"]}`)
	if out["unbound"] != nil {
		t.Errorf("the answer says %v", out["unbound"])
	}
	got := readRecordMap(t, f.l, rootRecordID)
	images := got["images"].(map[string]any)
	if got["networks"] != nil || images["free"] != nil || images["held"] == nil || !jsonEqual(got["own"], map[string]string{"bot": "svc/inbox"}) {
		t.Errorf("the record of the root is %v", got)
	}
	unbindRefused(t, root, "", `{"bind":["/adm"]}`, http.StatusNotFound, service.NotFound)
	unbindRefused(t, root, "", `{"images":["free"]}`, http.StatusNotFound, service.NotFound)
}

// In a realm, unbind with no realm takes the inward names that the realm made,
// and nothing else.
func TestUnbindWithNoRealmTakesInwardNamesOnly(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	id := newNamed(t, root, `{"name":"top","bind":`+spawning+`}`)
	callOK(t, root, realmSvc+"/New", `{"name":"top/kid"}`)
	inside := f.taskIn(t, "top")
	callOK(t, inside, realmSvc+"/Bind", `{"bind":{"/k":"./kid"}}`)
	for _, members := range []string{`{"images":["img"]}`, `{"tethers":["/a"]}`} {
		unbindRefused(t, inside, "", members, http.StatusBadRequest, service.InvalidArgument)
	}
	wantSays(t, unbindRefused(t, inside, "", `{"bind":["/sys/task"]}`, http.StatusBadRequest, service.InvalidArgument), "maker")
	for _, name := range []string{"one", "two"} {
		callOK(t, inside, realmSvc+"/New", `{"name":"`+name+`","bind":["/k"]}`)
	}
	wantSays(t, unbindRefused(t, inside, "", `{"bind":["/k"]}`, http.StatusBadRequest, service.InvalidArgument), "one --bind /k", "two --bind /k")
	for _, name := range []string{"top/one", "top/two"} {
		unbound(t, root, name, `{"bind":["/k"]}`)
	}
	unbound(t, inside, "", `{"bind":["/k"]}`)
	if got := readRecordMap(t, f.l, id)["own"]; got != nil {
		t.Errorf("the record holds the inward names %v", got)
	}
}

// The maker takes an inward name that still serves from a named realm, which
// may run no task to take it.
func TestUnbindTakesAnInwardNameThatServes(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	id := newNamed(t, root, `{"name":"top"}`)
	callOK(t, root, realmSvc+"/New", `{"name":"top/kid","images":{"img":"img"}}`)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"box","realm":"top/kid","image":"img","args":["run"],"serve":["box"]}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","bind":{"/k":"./kid","/box":"./kid/box"}}`)
	unbound(t, root, "top", `{"bind":["/k","/box"]}`)
	if got := readRecordMap(t, f.l, id)["own"]; got != nil {
		t.Errorf("the record holds the inward names %v", got)
	}
}

// Each other refusal of a removal holds for an inward name that serves.
func TestUnbindKeepsAnInwardNameThatServesAndIsInUse(t *testing.T) {
	for _, c := range []struct {
		name, takes string
		use         func(t *testing.T, f *rootFixture, root caller)
		says        string
	}{
		{"a task reaches it", "/k", func(t *testing.T, f *rootFixture, _ caller) {
			f.taskIn(t, "top")
		}, "no removal of a bind that it reaches"},
		{"a task of a realm below reaches it", "/s/k", func(t *testing.T, f *rootFixture, root caller) {
			callOK(t, root, realmSvc+"/Bind", `{"realm":"top","bind":{"/s/k":"./kid","/s/j":"./kid"}}`)
			newNamed(t, root, `{"name":"top/user","bind":["/s"]}`)
			f.taskIn(t, "top/user")
		}, "runs in the realm top/user: no removal of a bind that it reaches"},
		{"a realm below holds it", "/k", func(t *testing.T, _ *rootFixture, root caller) {
			newNamed(t, root, `{"name":"top/user","bind":["/k"]}`)
		}, "top/user --bind /k"},
		{"a held realm needs it", "/k", func(t *testing.T, f *rootFixture, root caller) {
			holdByReconcile(t, f.fr, f.l, newNamed(t, root, `{"name":"top/low","bind":["/k"]}`))
		}, "a realm below holds the name k,"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRootFixture(t)
			root := rootCaller(f.l)
			id := newNamed(t, root, `{"name":"top"}`)
			callOK(t, root, realmSvc+"/New", `{"name":"top/kid"}`)
			callOK(t, root, realmSvc+"/Bind", `{"realm":"top","bind":{"/k":"./kid"}}`)
			c.use(t, f, root)
			kept := readRecordMap(t, f.l, id)
			wantSays(t, unbindRefused(t, root, "top", `{"bind":["`+c.takes+`"]}`, http.StatusBadRequest, service.InvalidArgument), c.says)
			if got := readRecordMap(t, f.l, id); !jsonEqual(got, kept) {
				t.Errorf("a refused call left the record %v, want %v", got, kept)
			}
		})
	}
}

// The maker takes no inward name that serves from a locked realm. A locked
// realm below that holds the name refuses the call as each holder does, and one
// that holds a path above the name refuses it by its lock.
func TestTheLockKeepsAnInwardNameThatServes(t *testing.T) {
	for _, c := range []struct {
		name, locked      string
		made, held, takes string
		status            int
		code, says        string
	}{
		{"up", "up", `{"/k":"./kid"}`, "/k", "/k", http.StatusForbidden, service.PermissionDenied, ""},
		{"up/user holds the name", "up/user", `{"/k":"./kid"}`, "/k", "/k", http.StatusBadRequest, service.InvalidArgument, ""},
		{"up/user holds a path above it", "up/user", `{"/s/k":"./kid","/s/j":"./kid"}`, "/s", "/s/k", http.StatusForbidden, service.PermissionDenied, "the change reaches a realm below that is locked"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newTreeFixture(t)
			callOK(t, f.task, "/sys/realm/New", `{"name":"up","images":{"img":"img"}}`)
			callOK(t, f.task, "/sys/realm/New", `{"name":"up/kid"}`)
			callOK(t, f.task, "/sys/realm/Bind", `{"realm":"up","bind":`+c.made+`}`)
			callOK(t, f.task, "/sys/realm/New", `{"name":"up/user","images":{"img":"img"},"bind":["`+c.held+`"]}`)
			f.lockBelow(t, "top/"+c.locked, daemonStopped)
			wantSays(t, unbindRefused(t, f.task, "up", `{"bind":["`+c.takes+`"]}`, c.status, c.code), c.says)
		})
	}
}

// A name that a daemon serves is no bind to take away.
func TestUnbindOfAServedNameIsRefused(t *testing.T) {
	f := newServeFixture(t)
	f.restart(t, map[string]map[string]any{f.daemon: {"serve": []string{"inbox"}}})
	root := rootCaller(f.l)
	wantSays(t, unbindRefused(t, root, "a/b", `{"bind":["/inbox"]}`, http.StatusBadRequest, service.InvalidArgument), "serves")
}

// The task of a realm that is being removed has its tethers until the removal
// lands.
func TestUnbindOfATetherWaitsForARemovalThatHasNotLanded(t *testing.T) {
	fr := newFakeRunner()
	_, root := newTetherLinker(t, fr, quickRetries, map[string]string{"/a": "out a"})
	newTetherRealm(t, root, "top", `{"/a":"/a"}`)
	newTetherRealm(t, root, "top/low", `{"/b":"/a"}`)
	spawnIn(t, root, `{"realm":"top/low","image":"img"}`)
	fail := func(err error) {
		fr.mu.Lock()
		defer fr.mu.Unlock()
		fr.removeErr = err
	}
	fail(errDown)
	callOK(t, root, realmSvc+"/Remove", `{"realm":"top/low"}`)
	wantSays(t, unbindRefused(t, root, "top", `{"tethers":["/a"]}`, http.StatusBadRequest, service.InvalidArgument), "/b")
	fail(nil)
	waitFor(t, func() bool { return unbind(t, root, "top", `{"tethers":["/a"]}`).status == http.StatusOK })
}

// A removal is refused as a Bind is when it leaves a realm with the volume
// service and not the realm service.
func TestUnbindThatLeavesTheVolumeServiceAloneIsRefused(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"top","bind":["/sys/realm","/sys/volume"]}`)
	wantSays(t, unbindRefused(t, root, "top", `{"bind":["/sys/realm"]}`, http.StatusBadRequest, service.InvalidArgument), "volume service")
}

// The inward name with the empty target stands for a daemon that serves it.
func TestUnbindOfAnInwardNameThatStandsForADaemonIsRefused(t *testing.T) {
	f := newServeFixture(t)
	f.restart(t, map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		f.b:      {"own": map[string]string{"inbox": ""}},
	})
	wantSays(t, unbindRefused(t, rootCaller(f.l), "a/b", `{"bind":["/inbox"]}`, http.StatusBadRequest, service.InvalidArgument), "stands for a daemon")
}

// The refusal of a path of tethers names a shorter bind only when the realm
// holds, through that bind, a tether at the path or below it.
func TestUnbindNamesTheBindThatGivesATether(t *testing.T) {
	_, root := newTetherLinker(t, newFakeRunner(), nil, map[string]string{"/wide/one": "out w", "/a": "out a"})
	newTetherRealm(t, root, "svc", `{"/net":"/wide","/net/more/x":"/a","/p":"/a"}`)
	wantSays(t, unbindRefused(t, root, "svc", `{"tethers":["/net/one"]}`, http.StatusNotFound, service.NotFound), "(the bind /net gives it: unbind /net takes it away)")
	for _, path := range []string{"/net/typo", "/p/typo", "/net/more"} {
		if m := unbindRefused(t, root, "svc", `{"tethers":["`+path+`"]}`, http.StatusNotFound, service.NotFound); strings.Contains(m, "the bind") {
			t.Errorf("the refusal of %s names a bind: %q", path, m)
		}
	}
}

// With no realm, an inward name with the empty target stays, as it does for
// exact, whether or not a daemon serves it.
func TestUnbindWithNoRealmKeepsAnInwardNameWithTheEmptyTarget(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	id := newNamed(t, root, `{"name":"top","bind":`+spawning+`}`)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"box","realm":"top","image":"img","args":["run"],"serve":["box"]}`)
	f.restart(t, map[string]map[string]any{id: {"own": map[string]string{"box": "", "ghost": ""}}})
	inside := f.taskIn(t, "top")
	kept := readRecordMap(t, f.l, id)
	for _, name := range []string{"/box", "/ghost"} {
		wantSays(t, unbindRefused(t, inside, "", `{"bind":["`+name+`"]}`, http.StatusBadRequest, service.InvalidArgument), name, "empty target")
	}
	if got := readRecordMap(t, f.l, id); !jsonEqual(got, kept) {
		t.Errorf("a refused call left the record %v, want %v", got, kept)
	}
}

// With no realm too, a served name is no key, and the refusal of a path below
// a shorter bind names that bind.
func TestUnbindWithNoRealmSaysWhyAKeyIsNone(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"top","bind":{"/sys/realm":"/sys/realm","/sys/task":"/sys/task","/m":"/sys"}}`)
	callOK(t, root, realmSvc+"/New", `{"name":"top/kid"}`)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"box","realm":"top","image":"img","args":["run"],"serve":["box"]}`)
	inside := f.taskIn(t, "top")
	callOK(t, inside, realmSvc+"/Bind", `{"bind":{"/k":"./kid"}}`)
	wantSays(t, unbindRefused(t, inside, "", `{"bind":["/box"]}`, http.StatusBadRequest, service.InvalidArgument), "serves /box")
	wantSays(t, unbindRefused(t, inside, "", `{"bind":["/k/x"]}`, http.StatusNotFound, service.NotFound),
		"(the bind /k is above it: unbind /k takes away all that /k gives)")
	wantSays(t, unbindRefused(t, inside, "", `{"bind":["/m/task"]}`, http.StatusNotFound, service.NotFound),
		"(the bind /m of the realm's maker is above it: unbind with the realm's name takes away all that /m gives)")
}

// A tether of the root that a realm below holds through a prefix waits for the
// tasks that have it, and the answer names the daemons that are stopped.
func TestUnbindOfARootTetherCountsTheTasksAndDaemonsBelow(t *testing.T) {
	_, root := newTetherLinker(t, newFakeRunner(), nil, map[string]string{"/p/x": "out a", "/p/y": "out b"})
	newTetherRealm(t, root, "svc", `{"/net":"/p"}`)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"idle","realm":"svc","image":"img"}`)
	callOK(t, root, taskSvc+"/StopDaemon", `{"daemon":"idle","realm":"svc"}`)
	task := spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	wantSays(t, unbindRefused(t, root, "", `{"tethers":["/p/x"]}`, http.StatusBadRequest, service.InvalidArgument), task, "/net/x")
	callOK(t, root, taskSvc+"/Stop", `{"realm":"svc","task":"`+task+`"}`)
	var a answer
	waitFor(t, func() bool {
		a = unbind(t, root, "", `{"tethers":["/p/x"]}`)
		return a.status == http.StatusOK
	})
	var out map[string]any
	if err := json.Unmarshal(a.body, &out); err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(out["unbound"], map[string]any{"daemons": []map[string]string{{"daemon": "idle", "realm": "svc"}}}) {
		t.Errorf("the answer says %v", out["unbound"])
	}
}

// A path that a task has and that a shorter bind gives with another text
// hinders the removal of the longer bind.
func TestUnbindOfATetherWaitsForATaskWhoseTextWouldChange(t *testing.T) {
	_, root := newTetherLinker(t, newFakeRunner(), nil, map[string]string{"/wide/one": "out w", "/wide/two": "out x", "/small": "out s"})
	newTetherRealm(t, root, "svc", `{"/net":"/wide","/net/one":"/small"}`)
	task := spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	wantSays(t, unbindRefused(t, root, "svc", `{"tethers":["/net/one"]}`, http.StatusBadRequest, service.InvalidArgument), task, "/net/one")
}

// uncovered gives a path that a shorter inward name gives. No call makes a
// bind below an inward name, so a record states the two.
func TestUnbindSaysWhereAPathBelowAnInwardNameLeads(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	id := newNamed(t, root, `{"name":"top"}`)
	callOK(t, root, realmSvc+"/New", `{"name":"top/kid"}`)
	f.restart(t, map[string]map[string]any{id: {"services": map[string]string{"/k/x": "/sys/task"}, "own": map[string]string{"k": "./kid"}}})
	out := unbound(t, rootCaller(f.l), "top", `{"bind":["/k/x"]}`)
	if !jsonEqual(out["unbound"], map[string]any{"uncovered": []map[string]string{{"name": "/k/x", "to": "./kid/x"}}}) {
		t.Errorf("the answer says %v", out["unbound"])
	}
}

// A name of the root goes while a realm holds it and a task runs there.
func TestUnbindTakesANameOfTheRootThatARealmHolds(t *testing.T) {
	f := newRootFixture(t)
	root := rootCaller(f.l)
	giveRoot(t, root, `"bind":{"/bot":"./svc/inbox"}`)
	newNamed(t, root, `{"name":"user","bind":["/bot"]}`)
	f.taskIn(t, "user")
	unbound(t, root, "", `{"bind":["/bot"]}`)
	if got := readRecordMap(t, f.l, rootRecordID)["own"]; got != nil {
		t.Errorf("the record of the root holds the inward names %v", got)
	}
}

// A realm that a restart holds keeps the binds that it needs to restore.
func TestUnbindKeepsABindThatAHeldRealmBelowHolds(t *testing.T) {
	fr := newFakeRunner()
	l1, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l1)
	top := newNamed(t, root, `{"name":"top","bind":["/`+serviceA+`"]}`)
	low := newNamed(t, root, `{"name":"top/low","bind":["/`+serviceA+`"]}`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	fr.lose(low)
	l2 := relink(t, fr, l1, nil)
	l2.cascade.Wait()
	wantKept(t, fr, l2, low)
	kept := readRecordMap(t, l2, top)
	wantSays(t, unbindRefused(t, rootCaller(l2), "top", `{"bind":["/`+serviceA+`"]}`, http.StatusBadRequest, service.InvalidArgument), "a realm below holds the name "+serviceA+",")
	if got := readRecordMap(t, l2, top); !jsonEqual(got, kept) {
		t.Errorf("a refused call left the record %v, want %v", got, kept)
	}
}

// A change of a realm above that gives a realm below the volume service and no
// realm service is taken, by a removal, by a Bind that replaces a source, and by
// a Bind that only adds a name, and a restart restores that realm. /team is a
// set: the root's name for a realm.
func TestAChangeAboveMayGiveARealmBelowTheVolumeServiceAlone(t *testing.T) {
	for _, tc := range []struct{ name, top, low, members string }{
		{"unbind", `{"/p":"/sys","/p/volume":"/` + serviceA + `"}`, `{"/v":"/p/volume"}`, `"unbind":{"bind":["/p/volume"]}`},
		{"replace", `{"/r":"/sys/realm","/p":"/team","/p/vol":"/` + serviceA + `"}`, `{"/q":"/p"}`, `"bind":{"/p/vol":"/sys/volume"}`},
		{"add", `{"/r":"/sys/realm","/p":"/team"}`, `{"/q":"/p"}`, `"bind":{"/p/vol":"/sys/volume"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fr := newFakeRunner()
			l, _ := newTestLinker(t, fr, nil)
			root := rootCaller(l)
			newNamed(t, root, `{"name":"team"}`)
			callOK(t, root, realmSvc+"/Bind", `{"bind":{"/team":"./team"}}`)
			newNamed(t, root, `{"name":"top","bind":`+tc.top+`}`)
			newNamed(t, root, `{"name":"top/low","bind":`+tc.low+`}`)
			callOK(t, root, realmSvc+"/Bind", `{"realm":"top",`+tc.members+`}`)
			l2 := relink(t, fr, l, nil)
			wantNoneHeld(t, l2)
			callOK(t, rootCaller(l2), realmSvc+"/Show", `{"realm":"top/low"}`)
		})
	}
}

// rewriteRecord closes l, changes the record of the realm id by edit, and
// returns a new Linker on the same state.
func rewriteRecord(t *testing.T, fr *fakeRunner, l *Linker, id string, edit func(rec map[string]any)) *Linker {
	t.Helper()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	rec := readRecordMap(t, l, id)
	edit(rec)
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(recordFile(l, id), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return relink(t, fr, l, nil)
}

// A record from before the root held words has a source of the host as the
// source of a word. It is no word of the root, though they are spelled alike.
func TestUnbindOfARootWordPassesATaskWhoseWordIsASourceOfTheHost(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newBareLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"img":"localhost/img"},"networks":{"lan":"lan"}`)
	svc := newNamed(t, root, `{"name":"svc"}`)
	l = rewriteRecord(t, fr, l, svc, func(rec map[string]any) { rec["networks"] = map[string]any{"mynet": "lan"} })
	root = rootCaller(l)
	spawnIn(t, root, `{"realm":"svc","image":"img","network":"mynet"}`)
	unbound(t, root, "", `{"networks":["lan"]}`)
}

// A removal of a bind of tethers says that a shorter bind gives the path only
// when that bind gives a tether there, and not when a longer one does.
func TestUnbindOfATetherBindSaysNothingOfAPathThatOnlyALongerBindGives(t *testing.T) {
	_, root := newTetherLinker(t, newFakeRunner(), nil, map[string]string{"/src/x": "out x", "/other/z": "out z", "/third": "out t"})
	newTetherRealm(t, root, "svc", `{"/p":"/src","/p/a":"/other","/p/a/y":"/third"}`)
	if got := unbound(t, root, "svc", `{"tethers":["/p/a"]}`)["unbound"]; got != nil {
		t.Errorf("the answer says %v", got)
	}
}

// A task that started with no tether has none of those that its realm got
// later, also while its start has not landed.
func TestUnbindOfATetherPassesAStartThatTookNoTether(t *testing.T) {
	fr := newFakeRunner()
	_, root := newTetherLinker(t, fr, nil, map[string]string{"/a": "out a"})
	newNamed(t, root, `{"name":"svc","images":{"img":"img"}}`)
	var during answer
	fr.onStart = func(runner.StartInput) error {
		callOK(t, root, realmSvc+"/Bind", `{"realm":"svc","tethers":{"/a":"/a"}}`)
		during = unbind(t, root, "svc", `{"tethers":["/a"]}`)
		return nil
	}
	spawnIn(t, root, `{"realm":"svc","image":"img"}`)
	if during.status != http.StatusOK {
		t.Fatalf("the removal answered %d %s", during.status, during.body)
	}
}

// The answer names each daemon whose next task has fewer tethers, one that
// runs too: its task has not the tether that goes.
func TestUnbindOfATetherNamesARunningDaemonWhoseNextTaskHasFewer(t *testing.T) {
	fr := newFakeRunner()
	_, root := newTetherLinker(t, fr, nil, map[string]string{"/a": "out a", "/b": "out b"})
	newTetherRealm(t, root, "svc", `{"/a":"/a"}`)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"worker","realm":"svc","image":"img","args":["run"]}`)
	waitFor(t, func() bool { return len(fr.started()) == 1 })
	callOK(t, root, realmSvc+"/Bind", `{"realm":"svc","tethers":{"/b":"/b"}}`)
	got := unbound(t, root, "svc", `{"tethers":["/b"]}`)["unbound"]
	if !jsonEqual(got, map[string]any{"daemons": []any{map[string]any{"daemon": "worker", "realm": "svc"}}}) {
		t.Errorf("the answer says %v", got)
	}
	if len(fr.stops) != 0 {
		t.Errorf("the Runner stopped %v", fr.stops)
	}
}

// holdByReconcile has the Runner list the realm id below another parent, so
// that the next check of its list holds the realm.
func holdByReconcile(t *testing.T, fr *fakeRunner, l *Linker, id string) {
	t.Helper()
	setParent(fr, id, "zzzzzzzz")
	if err := l.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// A realm that a later check holds keeps a bind above it from an unbind and
// from an exact Bind that name the realm.
func TestUnbindAndAnExactBindKeepABindThatARealmHeldByAReconcileHolds(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	top := newNamed(t, root, `{"name":"top","bind":["/`+serviceA+`"]}`)
	holdByReconcile(t, fr, l, newNamed(t, root, `{"name":"top/low","bind":["/`+serviceA+`"]}`))
	kept := readRecordMap(t, l, top)
	wantSays(t, unbindRefused(t, root, "top", `{"bind":["/`+serviceA+`"]}`, http.StatusBadRequest, service.InvalidArgument), "a realm below holds the name "+serviceA+",")
	if got := readRecordMap(t, l, top); !jsonEqual(got, kept) {
		t.Errorf("a refused call left the record %v, want %v", got, kept)
	}
	got := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"top","exact":true,"bind":[],"images":{"img":"img"}}`)
	wantCodeOf(t, got, http.StatusBadRequest, service.InvalidArgument)
	wantSays(t, string(got.body), "top/low --bind /"+serviceA)
	if got := readRecordMap(t, l, top); !jsonEqual(got, kept) {
		t.Errorf("a refused Bind left the record %v, want %v", got, kept)
	}
}

// A call of a realm's own task does not take away an inward name that a realm
// which a later check holds binds.
func TestABindOfAnOwnTaskKeepsANameThatARealmHeldByAReconcileHolds(t *testing.T) {
	for name, body := range map[string]string{
		"unbind": `{"unbind":{"bind":["/x"]}}`,
		"exact":  `{"exact":true,"bind":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			fr := newFakeRunner()
			l, dir := newTestLinker(t, fr, nil)
			root := rootCaller(l)
			top := newNamed(t, root, `{"name":"top","bind":["/sys/realm"]}`)
			newNamed(t, root, `{"name":"top/set"}`)
			inside := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"top","image":"img"}`)))
			callOK(t, inside, realmSvc+"/Bind", `{"bind":{"/x":"./set"}}`)
			holdByReconcile(t, fr, l, newNamed(t, root, `{"name":"top/low","bind":["/x"]}`))
			kept := readRecordMap(t, l, top)
			a := mustCall(t, inside, "POST", realmSvc+"/Bind", body)
			wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
			wantSays(t, messageOf(a), "a realm below holds the name x,")
			if got := readRecordMap(t, l, top); !jsonEqual(got, kept) {
				t.Errorf("a refused call left the record %v, want %v", got, kept)
			}
		})
	}
}
