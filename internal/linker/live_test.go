package linker

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// wantBounded fails the test when a does not refuse a start by a bound of a
// realm, and returns the message.
func wantBounded(t *testing.T, a answer) string {
	t.Helper()
	wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
	var e service.Error
	json.Unmarshal(a.body, &e)
	if !strings.Contains(e.Message, "a bound on live realms and tasks is reached") {
		t.Fatalf("the refusal %q is not one of a bound", e.Message)
	}
	return e.Message
}

func TestARealmWithABoundRefusesTheStartThatPassesItUntilARemoval(t *testing.T) {
	setup := func(t *testing.T) (*fakeRunner, *Linker, caller) {
		fr := newFakeRunner()
		l, _ := newTestLinker(t, fr, nil)
		root := rootCaller(l)
		newNamed(t, root, `{"name":"team","live_max":1}`)
		return fr, l, root
	}
	t.Run("New", func(t *testing.T) {
		_, _, root := setup(t)
		newNamed(t, root, `{"name":"team/a"}`)
		wantBounded(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"team/b"}`))
		callOK(t, root, realmSvc+"/Remove", `{"realm":"team/a"}`)
		newNamed(t, root, `{"name":"team/b"}`)
	})
	t.Run("NewDaemon", func(t *testing.T) {
		_, _, root := setup(t)
		const daemon = `{"name":"%","realm":"team","image":"img","cron":"0 0 1 1 *"}`
		callOK(t, root, taskSvc+"/NewDaemon", strings.Replace(daemon, "%", "a", 1))
		wantBounded(t, mustCall(t, root, "POST", taskSvc+"/NewDaemon", strings.Replace(daemon, "%", "b", 1)))
		callOK(t, root, taskSvc+"/RemoveDaemon", `{"daemon":"a","realm":"team"}`)
		callOK(t, root, taskSvc+"/NewDaemon", strings.Replace(daemon, "%", "b", 1))
	})
	t.Run("Spawn", func(t *testing.T) {
		_, _, root := setup(t)
		id := spawnIn(t, root, `{"realm":"team","image":"img"}`)
		wantBounded(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"team","image":"img"}`))
		callOK(t, root, taskSvc+"/Stop", `{"task":"`+id+`"}`)
		callOK(t, root, taskSvc+"/Remove", `{"task":"`+id+`"}`)
		spawnIn(t, root, `{"realm":"team","image":"img"}`)
	})
	t.Run("Run", func(t *testing.T) {
		fr := newFakeRunner()
		l, dir := newTestLinker(t, fr, nil)
		root := rootCaller(l)
		newNamed(t, root, `{"name":"team","bind":`+spawning+`,"live_max":2}`)
		socket := socketOf(dir, spawnIn(t, root, `{"realm":"team","image":"img"}`))
		other := spawnIn(t, root, `{"realm":"team","image":"img"}`)
		const run = `{"image":"img"}` + "\n"
		refused := runCall(t, socket, strings.NewReader(run))
		body, _ := io.ReadAll(refused.Body)
		wantBounded(t, answer{refused.StatusCode, body, refused.Header})
		callOK(t, root, taskSvc+"/Stop", `{"task":"`+other+`"}`)
		callOK(t, root, taskSvc+"/Remove", `{"task":"`+other+`"}`)
		if resp := runCall(t, socket, strings.NewReader(run)); resp.StatusCode != http.StatusOK {
			t.Fatalf("Run answered %d", resp.StatusCode)
		}
	})
}

// A bound holds for each realm below that has none, a task that a task runs
// with no realm named included, and the least bound of a path binds.
func TestTheBoundOfARealmAboveBindsBelowAndTheLeastOnAPathBinds(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`,"live_max":5}`)
	newNamed(t, root, `{"name":"top/none","bind":`+spawning+`}`)
	newNamed(t, root, `{"name":"top/small","bind":`+spawning+`,"live_max":1}`)
	newNamed(t, root, `{"name":"top/large","bind":`+spawning+`,"live_max":20}`)
	const spawn = `{"realm":"top/small","image":"img"}`
	spawnIn(t, root, spawn)
	wantBounded(t, mustCall(t, root, "POST", taskSvc+"/Spawn", spawn))
	// Three realms and a task are below top. One more fits, in a realm
	// whose own bound is larger.
	tk := spawnIn(t, root, `{"realm":"top/large","image":"img"}`)
	for _, realm := range []string{"top", "top/none", "top/large"} {
		wantBounded(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"`+realm+`","image":"img"}`))
	}
	wantBounded(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"top/none/x"}`))
	wantBounded(t, mustCall(t, socketCaller(socketOf(dir, tk)), "POST", taskSvc+"/Spawn", `{"image":"img"}`))
}

func TestAFullRealmDoesNotStopAStartInARealmBesideIt(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"full","live_max":1}`)
	newNamed(t, root, `{"name":"beside"}`)
	spawnIn(t, root, `{"realm":"full","image":"img"}`)
	wantBounded(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"full","image":"img"}`))
	spawnIn(t, root, `{"realm":"beside","image":"img"}`)
	newNamed(t, root, `{"name":"beside/x"}`)
	newNamed(t, root, `{"name":"third"}`)
}

func TestAnEndedTaskThatStaysDoesNotCountTowardTheBoundOfARealm(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"team","live_max":1}`)
	endTaskNow(t, l, fr, spawnIn(t, root, `{"realm":"team","image":"img"}`))
	spawnIn(t, root, `{"realm":"team","image":"img"}`)
}

// A stop and a removal that have not landed count toward the bound of each
// realm above, as toward the cap of the host.
func TestWhatAStopOrARemovalHoldsCountsTowardTheBoundOfARealm(t *testing.T) {
	const spawn = `{"realm":"team/sub","image":"img"}`
	setup := func(t *testing.T) (*fakeRunner, *Linker, caller, string) {
		fr := newFakeRunner()
		l, _ := newTestLinker(t, fr, quickRetries)
		root := rootCaller(l)
		newNamed(t, root, `{"name":"team","live_max":2}`)
		newNamed(t, root, `{"name":"team/sub"}`)
		return fr, l, root, spawnIn(t, root, spawn)
	}
	t.Run("stop", func(t *testing.T) {
		fr, _, root, id := setup(t)
		setNotDone(fr, true)
		callOK(t, root, taskSvc+"/Stop", `{"task":"`+id+`"}`)
		wantBounded(t, mustCall(t, root, "POST", taskSvc+"/Spawn", spawn))
		setNotDone(fr, false)
		waitFor(t, func() bool {
			a, _ := root("POST", taskSvc+"/Spawn", spawn)
			return a.status == http.StatusOK
		})
	})
	removal := func(t *testing.T, restart bool) {
		fr, l, root, _ := setup(t)
		setNotDone(fr, true)
		callOK(t, root, realmSvc+"/Remove", `{"realm":"team/sub"}`)
		if restart {
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			l = relink(t, fr, l, quickRetries)
			root = rootCaller(l)
		}
		// The realm and its task are both still held.
		wantBounded(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"team/x"}`))
		setNotDone(fr, false)
		waitFor(t, func() bool {
			l.mu.Lock()
			defer l.mu.Unlock()
			return l.closing == 0
		})
		newNamed(t, root, `{"name":"team/x"}`)
		newNamed(t, root, `{"name":"team/y"}`)
		wantBounded(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"team/z"}`))
	}
	t.Run("removal", func(t *testing.T) { removal(t, false) })
	t.Run("removal that a restore resumes", func(t *testing.T) { removal(t, true) })
}

func TestAStartInFlightCountsTowardTheBoundOfARealm(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"team","live_max":1}`)
	starting, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	t.Cleanup(free)
	fr.mu.Lock()
	fr.onStart = func(runner.StartInput) error { close(starting); <-release; return nil }
	fr.mu.Unlock()
	done := make(chan answer)
	go func() {
		a, _ := root("POST", taskSvc+"/Spawn", `{"realm":"team","image":"img"}`)
		done <- a
	}()
	<-starting
	wantBounded(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"team/x"}`))
	free()
	if a := <-done; a.status != http.StatusOK {
		t.Fatalf("Spawn answered %d %s", a.status, a.body)
	}
}

func TestARestartRestoresTheBoundOfARealm(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	id := newNamed(t, rootCaller(l), `{"name":"team","live_max":1}`)
	if rec := readRecordMap(t, l, id); rec["live_max"] != float64(1) {
		t.Fatalf("the record is %v", rec)
	}
	spawnIn(t, rootCaller(l), `{"realm":"team","image":"img"}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	root := rootCaller(relink(t, fr, l, nil))
	if got := showOf(t, root, "team")["live_max"]; got != float64(1) {
		t.Errorf("Show gives live_max %v, want 1", got)
	}
	wantBounded(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"team","image":"img"}`))
}

// A Bind sets and clears the bound by the rule of the other limits. It is
// taken while tasks run, also below what lives, stops nothing, and asks the
// Runner nothing.
func TestABindChangesTheBoundWhileTasksRun(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	id := newNamed(t, root, `{"name":"team"}`)
	const spawn = `{"realm":"team","image":"img"}`
	first := spawnIn(t, root, spawn)
	spawnIn(t, root, spawn)
	shown := func(want any) {
		t.Helper()
		if got := showOf(t, root, "team")["live_max"]; got != want {
			t.Errorf("Show gives live_max %v, want %v", got, want)
		}
		if got := readRecordMap(t, l, id)["live_max"]; got != want {
			t.Errorf("the record has live_max %v, want %v", got, want)
		}
	}
	callOK(t, root, realmSvc+"/Bind", `{"realm":"team","live_max":1}`)
	shown(float64(1))
	if got := fr.stopped(); len(got) != 0 {
		t.Errorf("the Bind stopped %v", got)
	}
	if got := fr.limited(); len(got) != 0 {
		t.Errorf("the Bind set the limits %+v", got)
	}
	wantBounded(t, mustCall(t, root, "POST", taskSvc+"/Spawn", spawn))
	endTaskNow(t, l, fr, first)
	// One lives, and the bound is one.
	wantBounded(t, mustCall(t, root, "POST", taskSvc+"/Spawn", spawn))
	callOK(t, root, realmSvc+"/Bind", `{"realm":"team","live_max":0,"images":{"img":"img"}}`)
	shown(float64(1))
	// An exact Bind of the realm as it is, with no live_max, clears it.
	callOK(t, root, realmSvc+"/Bind", `{"realm":"team","exact":true,"images":{"img":"img","img2":"img2"}}`)
	shown(nil)
	spawnIn(t, root, spawn)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"team","exact":true,"live_max":9,"images":{"img":"img","img2":"img2"}}`)
	shown(float64(9))
}

func TestTheRootAndAnUnbindTakeNoBound(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"team"}`)
	for body, want := range map[string]string{
		`{"live_max":1,"exact":true}`:                               "a Bind with no realm takes only bind, images, networks, devices, tethers and exact on the host, and the call gives live_max",
		`{"realm":"team","live_max":1,"unbind":{"images":["img"]}}`: "unbind stands alone in its call: give it with realm and no other member",
	} {
		a := mustCall(t, root, "POST", realmSvc+"/Bind", body)
		wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
		wantMessage(t, a, want)
	}
}

// The refusal names the realm that has the bound to a caller that may know
// it: the host, or a task of that realm or of one above it. Show of a task's
// own realm and GET / give the least bound of the path.
func TestTheRefusalOfABoundNamesNoRealmAboveTheCaller(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"secret","bind":`+spawning+`,"live_max":3}`)
	newNamed(t, root, `{"name":"secret/mine","bind":`+spawning+`}`)
	outer := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"secret","image":"img"}`)))
	inner := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"secret/mine","image":"img"}`)))
	const spawn = `{"image":"img"}`
	for _, c := range []struct {
		who  string
		c    caller
		body string
		want string
	}{
		{"the host", root, `{"realm":"secret/mine","image":"img"}`, "the realm secret has"},
		{"a task of the realm", outer, spawn, "the caller's realm has"},
		{"a task below", inner, spawn, "a realm above the caller's has"},
	} {
		if got := wantBounded(t, mustCall(t, c.c, "POST", taskSvc+"/Spawn", c.body)); !strings.Contains(got, c.want) {
			t.Errorf("%s reads %q, which lacks %q", c.who, got, c.want)
		} else if c.who == "a task below" && strings.Contains(got, "secret") {
			t.Errorf("%s reads %q, which names a realm above it", c.who, got)
		}
	}
	var self struct {
		Realm map[string]any `json:"realm"`
	}
	json.Unmarshal(mustCall(t, inner, "GET", "/", "").body, &self)
	if got := self.Realm["live_max"]; got != float64(3) {
		t.Errorf("GET / gives live_max %v, want 3", got)
	}
	if got := callOK(t, inner, realmSvc+"/Show", `{}`)["live_max"]; got != float64(3) {
		t.Errorf("Show of the caller's realm gives live_max %v, want 3", got)
	}
}

// A realm below the caller's is named as the caller writes it.
func TestTheRefusalOfABoundNamesARealmBelowTheCaller(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`}`)
	c := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"top","image":"img"}`)))
	newWordsBelow(t, c, `{"name":"sub","live_max":1}`, "img")
	spawnIn(t, c, `{"realm":"sub","image":"img"}`)
	if got := wantBounded(t, mustCall(t, c, "POST", taskSvc+"/Spawn", `{"realm":"sub","image":"img"}`)); !strings.Contains(got, "the realm sub has") {
		t.Errorf("the refusal is %q", got)
	}
}

// A start of a daemon's own task meets the bound too, and the daemon tries it
// again after its wait.
func TestTheStartOfADaemonsTaskWaitsUntilTheBoundOfARealmLetsIt(t *testing.T) {
	d := newDaemonTest(t)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","live_max":1}`)
	// The daemon is the one that the bound lets live.
	d.make("live", "")
	d.clk.waitWaits(t, 1)
	if got := d.show("live"); got["state"] != daemonWaiting || got["last_state"] != runner.StateFailed {
		t.Fatalf("at the bound the daemon is %v", got)
	}
	if got := d.fr.started(); len(got) != 0 {
		t.Fatalf("at the bound the Runner started %+v", got)
	}
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","live_max":2}`)
	d.clk.advance(time.Second)
	d.starts(1)
}
