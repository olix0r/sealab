package linker

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// sandboxFixture is a serve fixture whose Runner says whether it has runsc.
func sandboxFixture(t *testing.T, runsc bool) *serveFixture {
	t.Helper()
	f := newServeFixture(t)
	runnerSays(f, runnerAnswers(runner.VersionOutput{Sandbox: runsc}, nil))
	return f
}

// spawnedUnder spawns a task with body from c, and says whether its start is
// under sandbox.
func spawnedUnder(t *testing.T, f *serveFixture, c caller, body string) bool {
	t.Helper()
	id := spawnIn(t, c, body)
	for _, start := range f.fr.started() {
		if start.ID == id {
			return start.Sandbox
		}
	}
	t.Fatalf("the Runner got no start of %s", id)
	return false
}

// sandboxStarts returns the starts under sandbox that the Runner got.
func sandboxStarts(f *serveFixture) []runner.StartInput {
	var out []runner.StartInput
	for _, start := range f.fr.started() {
		if start.Sandbox {
			out = append(out, start)
		}
	}
	return out
}

// ranUnder asks for /sys/task/Run with object on the socket of the task
// caller, and says whether the start of the task is under sandbox.
func ranUnder(t *testing.T, f *serveFixture, caller, object string) bool {
	t.Helper()
	starts, deliveries := tether(t, f)
	sendAsk(t, socketOf(f.dir, caller), askHead("/sys/task/Run")+object+"\n")
	select {
	case start := <-starts:
		// The stand-in reads the delivery until the test ends: wait for it.
		nextDelivery(t, deliveries)
		return start.Sandbox
	case <-time.After(5 * time.Second):
		t.Fatal("no start with listen")
	}
	return false
}

// A realm with sandbox gives each Spawn and each Run in it and below it a
// start under sandbox: one that names the realm, one of a task of the realm,
// one in a realm below, also one whose own member is false, and the start of
// a daemon's task.
func TestARealmUnderSandboxStartsEachTaskInItAndBelowItUnderSandbox(t *testing.T) {
	f := sandboxFixture(t, true)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"s","sandbox":true,"bind":`+spawning+`}`)
	newNamed(t, root, `{"name":"s/below","sandbox":false}`)
	newNamed(t, root, `{"name":"s/below/deep"}`)
	for _, realm := range []string{"s", "s/below", "s/below/deep"} {
		if !spawnedUnder(t, f, root, `{"realm":"`+realm+`","image":"img"}`) {
			t.Errorf("a Spawn in %s starts without sandbox", realm)
		}
	}
	task := spawnIn(t, root, `{"realm":"s","image":"img"}`)
	if !spawnedUnder(t, f, socketCaller(socketOf(f.dir, task)), `{"image":"img"}`) {
		t.Error("a Spawn of a task of the realm starts without sandbox")
	}
	if !ranUnder(t, f, task, `{"image":"img","args":["cat"]}`) {
		t.Error("a Run of a task of the realm starts without sandbox")
	}
	f.fr.mu.Lock()
	f.fr.onStart = nil
	f.fr.mu.Unlock()
	d := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"d","realm":"s/below","image":"img","args":["run"]}`)["id"].(string)
	f.daemonLive(t, d)
	id := lastTaskOf(f.fr, d)
	for _, start := range f.fr.started() {
		if start.ID == id && !start.Sandbox {
			t.Error("the task of a daemon in a realm below starts without sandbox")
		}
	}
	// A daemon has no member of its own: its tasks follow its realm.
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/NewDaemon", `{"name":"e","realm":"a","image":"img","args":["run"],"sandbox":true}`), http.StatusBadRequest, service.InvalidArgument)
	// A realm beside it is not under sandbox.
	if spawnedUnder(t, f, root, `{"realm":"a","image":"img"}`) {
		t.Error("a Spawn in a realm that is not under sandbox starts under it")
	}
}

// A Spawn or a Run with sandbox in a realm without it gives that one start
// under sandbox, and none to the next start or to a start of its task.
func TestAStartWithSandboxInARealmWithoutItIsUnderSandboxAlone(t *testing.T) {
	f := sandboxFixture(t, true)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"plain","bind":`+spawning+`}`)
	if !spawnedUnder(t, f, root, `{"realm":"plain","image":"img","sandbox":true}`) {
		t.Error("a Spawn with sandbox starts without it")
	}
	if spawnedUnder(t, f, root, `{"realm":"plain","image":"img"}`) {
		t.Error("the Spawn after one with sandbox starts under it")
	}
	task := spawnIn(t, root, `{"realm":"plain","image":"img"}`)
	if !ranUnder(t, f, task, `{"image":"img","args":["cat"],"sandbox":true}`) {
		t.Error("a Run with sandbox starts without it")
	}
	if ranUnder(t, f, task, `{"image":"img","args":["cat"]}`) {
		t.Error("the Run after one with sandbox starts under it")
	}
	under := spawnIn(t, root, `{"realm":"plain","image":"img","sandbox":true}`)
	if spawnedUnder(t, f, socketCaller(socketOf(f.dir, under)), `{"image":"img"}`) {
		t.Error("a start of a task under sandbox is under it with no member of its own")
	}
}

// A Bind sets and clears sandbox of a realm with no task, and an exact Bind
// that does not name it clears it. A Bind that changes it is refused while a
// task runs in the realm or below it, and a Bind that names it as it is, is
// not.
func TestABindSetsAndClearsSandboxAndWaitsForTheTasks(t *testing.T) {
	f := sandboxFixture(t, true)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"r"}`)
	newNamed(t, root, `{"name":"r/below"}`)
	shown := func() any {
		t.Helper()
		return callOK(t, root, realmSvc+"/Show", `{"realm":"r"}`)["sandbox"]
	}
	if out := callOK(t, root, realmSvc+"/Bind", `{"realm":"r","sandbox":true}`); out["sandbox"] != true || shown() != true {
		t.Fatalf("Bind with sandbox answers %v, and Show %v", out["sandbox"], shown())
	}
	if !spawnedUnder(t, f, root, `{"realm":"r/below","image":"img"}`) {
		t.Error("after the Bind, a Spawn in the realm below starts without sandbox")
	}
	// The task in the realm below runs.
	for _, body := range []string{`{"realm":"r","sandbox":false}`, `{"realm":"r","exact":true,"images":{"img":"img"}}`} {
		a := mustCall(t, root, "POST", realmSvc+"/Bind", body)
		if a.status != http.StatusBadRequest || !strings.Contains(messageOf(a), "is taken while a task runs") {
			t.Errorf("Bind %s with a task answers %d %s", body, a.status, a.body)
		}
	}
	if shown() != true {
		t.Error("a Bind that was refused cleared sandbox")
	}
	callOK(t, root, realmSvc+"/Bind", `{"realm":"r","sandbox":true}`)
	callOK(t, root, realmSvc+"/Remove", `{"realm":"r/below"}`)
	newNamed(t, root, `{"name":"r/below"}`)
	if out := callOK(t, root, realmSvc+"/Bind", `{"realm":"r","sandbox":false}`); out["sandbox"] != nil || shown() != nil {
		t.Fatalf("Bind with sandbox false answers %v, and Show %v", out["sandbox"], shown())
	}
	if spawnedUnder(t, f, root, `{"realm":"r/below","image":"img"}`) {
		t.Error("after the Bind that clears it, a Spawn starts under sandbox")
	}
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"r","sandbox":true}`)
	if a.status != http.StatusBadRequest || !strings.Contains(messageOf(a), "is taken while a task runs") {
		t.Errorf("Bind that sets sandbox with a task answers %d %s", a.status, a.body)
	}
	callOK(t, root, realmSvc+"/Remove", `{"realm":"r/below"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"r","sandbox":true}`)
	if out := callOK(t, root, realmSvc+"/Bind", `{"realm":"r","exact":true,"images":{"img":"img"}}`); out["sandbox"] != nil || shown() != nil {
		t.Errorf("an exact Bind with no sandbox answers %v, and Show %v", out["sandbox"], shown())
	}
}

// A Bind with no realm takes no sandbox: the root and a caller's own realm
// are not the caller's to put under it.
func TestABindWithNoRealmTakesNoSandbox(t *testing.T) {
	f := sandboxFixture(t, true)
	a := mustCall(t, rootCaller(f.l), "POST", realmSvc+"/Bind", `{"sandbox":true,"bind":{"/x":"./a/b/srv"}}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	if !strings.Contains(messageOf(a), "sandbox") {
		t.Errorf("the refusal %s does not name sandbox", a.body)
	}
}

// A restore keeps sandbox of a realm: Show says it, and each start in the
// realm and below it is under sandbox.
func TestARestoreKeepsSandbox(t *testing.T) {
	f := sandboxFixture(t, true)
	newNamed(t, rootCaller(f.l), `{"name":"s","sandbox":true}`)
	newNamed(t, rootCaller(f.l), `{"name":"s/below"}`)
	f.restart(t, nil)
	root := rootCaller(f.l)
	if out := callOK(t, root, realmSvc+"/Show", `{"realm":"s"}`); out["sandbox"] != true {
		t.Errorf("after the restore Show says sandbox %v", out["sandbox"])
	}
	for _, realm := range []string{"s", "s/below"} {
		if !spawnedUnder(t, f, root, `{"realm":"`+realm+`","image":"img"}`) {
			t.Errorf("after the restore a Spawn in %s starts without sandbox", realm)
		}
	}
}

// Show and List of /sys/realm, Show with no realm and the realm of List of
// /sys/service say sandbox for a realm that is under it by its own member or
// by that of a realm above, and for no other realm.
func TestTheAnswersSayThatARealmIsUnderSandbox(t *testing.T) {
	f := sandboxFixture(t, true)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"s","sandbox":true,"bind":["/`+ServicePath+`","/`+RealmService+`"]}`)
	newNamed(t, root, `{"name":"s/below","bind":["/`+ServicePath+`","/`+RealmService+`"]}`)
	newNamed(t, root, `{"name":"plain","bind":["/`+ServicePath+`","/`+RealmService+`"]}`)
	for realm, want := range map[string]any{"s": true, "s/below": true, "plain": nil} {
		if got := callOK(t, root, realmSvc+"/Show", `{"realm":"`+realm+`"}`)["sandbox"]; got != want {
			t.Errorf("Show of %s says sandbox %v, want %v", realm, got, want)
		}
	}
	listed := map[string]any{}
	for _, e := range callOK(t, root, realmSvc+"/List", `{}`)["realms"].([]any) {
		listed[e.(map[string]any)["name"].(string)] = e.(map[string]any)["sandbox"]
	}
	if listed["s"] != true || listed["s/below"] != true || listed["plain"] != nil || listed["a"] != nil {
		t.Errorf("List says sandbox %v", listed)
	}
	for realm, want := range map[string]any{"s/below": true, "plain": nil} {
		task := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"`+realm+`","image":"img"}`)))
		if got := callOK(t, task, realmSvc+"/Show", `{}`)["sandbox"]; got != want {
			t.Errorf("Show with no realm, of a task of %s, says sandbox %v, want %v", realm, got, want)
		}
		self, _ := callOK(t, task, "/"+ServicePath+"/List", `{}`)["realm"].(map[string]any)
		if self == nil || self["sandbox"] != want {
			t.Errorf("List of /sys/service, of a task of %s, has the realm %v, want sandbox %v", realm, self, want)
		}
	}
}

// When the Runner says that it has no runsc, or is one from before sandbox,
// New, Bind, Spawn and Run refuse sandbox with unavailable, and no start
// reaches the Runner. A realm under sandbox that a record restores on such a
// host stays, and each start in it and below it is refused in the same way.
func TestAHostWithNoRunscRefusesSandbox(t *testing.T) {
	for name, version := range map[string]func(*serveFixture){
		"no runsc":        func(f *serveFixture) { runnerSays(f, runnerAnswers(runner.VersionOutput{Tethers: true}, nil)) },
		"an older Runner": func(f *serveFixture) { runnerSays(f, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			f := sandboxFixture(t, true)
			root := rootCaller(f.l)
			newNamed(t, root, `{"name":"s","sandbox":true,"bind":`+spawning+`}`)
			newNamed(t, root, `{"name":"s/below"}`)
			newNamed(t, root, `{"name":"plain","bind":`+spawning+`}`)
			task := spawnIn(t, root, `{"realm":"plain","image":"img"}`)
			under := spawnIn(t, root, `{"realm":"s","image":"img"}`)
			f.restart(t, nil)
			version(f)
			root = rootCaller(f.l)
			before := len(sandboxStarts(f))
			refused := func(what string, a answer) {
				t.Helper()
				wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
				if m := messageOf(a); !strings.Contains(m, "without the path of runsc") || !strings.Contains(m, `"The sandbox" in docs/reference/install.md`) {
					t.Errorf("%s: the refusal says %q", what, m)
				}
			}
			refused("New", mustCall(t, root, "POST", realmSvc+"/New", `{"name":"t","sandbox":true}`))
			newNamed(t, root, `{"name":"empty"}`)
			refused("Bind", mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"empty","sandbox":true}`))
			refused("Spawn", mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"plain","image":"img","sandbox":true}`))
			for _, realm := range []string{"s", "s/below"} {
				refused("Spawn in "+realm, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"`+realm+`","image":"img"}`))
			}
			for caller, object := range map[string]string{task: `{"image":"img","sandbox":true}`, under: `{"image":"img"}`} {
				status, code, message := sendAsk(t, socketOf(f.dir, caller), askHead("/sys/task/Run")+object+"\n").refusal(t)
				if status != http.StatusServiceUnavailable || code != service.Unavailable || !strings.Contains(message, "without the path of runsc") {
					t.Errorf("Run %s answers %d %s %q", object, status, code, message)
				}
			}
			if got := sandboxStarts(f); len(got) != before {
				t.Errorf("the Runner got the starts under sandbox %+v", got[before:])
			}
			// The realm stays under sandbox, and a Bind takes it out.
			if out := callOK(t, root, realmSvc+"/Show", `{"realm":"s"}`); out["sandbox"] != true {
				t.Errorf("the restored realm says sandbox %v", out["sandbox"])
			}
			if spawnedUnder(t, f, root, `{"realm":"plain","image":"img"}`) {
				t.Error("a Spawn with no sandbox starts under it")
			}
		})
	}
}

// NewDaemon takes a device in a realm under sandbox, and the Runner refuses
// each start of the daemon's task: the daemon waits, as after any start that
// fails. TestAStartThatFailsCountsAsARunThatFailed has no realm under sandbox
// and no device, so it does not hold that NewDaemon takes the device there,
// or that the start which the Runner refuses is under sandbox.
func TestADaemonWithADeviceUnderSandboxWaitsAfterEachStart(t *testing.T) {
	f := sandboxFixture(t, true)
	root := rootCaller(f.l)
	refusal := service.Errorf(service.InvalidArgument, "a task under sandbox has no device")
	f.fr.mu.Lock()
	f.fr.onStart = func(in runner.StartInput) error {
		if in.Sandbox && len(in.Devices) > 0 {
			return refusal
		}
		return nil
	}
	f.fr.mu.Unlock()
	giveRoot(t, root, `"devices":{"gpu":"`+gpu+`"}`)
	newNamed(t, root, `{"name":"s","sandbox":true,"devices":{"gpu":"gpu"}}`)
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"s","image":"img","devices":["gpu"]}`), http.StatusBadRequest, service.InvalidArgument)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"d","realm":"s","image":"img","args":["run"],"devices":["gpu"]}`)
	var got map[string]any
	waitFor(t, func() bool {
		got = callOK(t, root, taskSvc+"/ShowDaemon", `{"daemon":"d","realm":"s"}`)
		return got["last_state"] == runner.StateFailed
	})
	if got["state"] != daemonWaiting || got["starts"] != nil && got["starts"] != float64(0) {
		t.Errorf("after the start that the Runner refused the daemon is %v", got)
	}
	if starts := sandboxStarts(f); len(starts) == 0 || len(starts[len(starts)-1].Devices) != 1 {
		t.Errorf("the Runner got the starts under sandbox %+v, want one with the device", starts)
	}
}

// Show of a realm directly below the caller's gives sandbox_given for the
// realm's own member alone, and Show of a realm further below gives none. The
// nearest test, TestShowGivesNoGivenForARealmTwoLevelsDown, reads no member.
func TestShowGivesSandboxGivenForTheOwnMemberOfARealmDirectlyBelow(t *testing.T) {
	f := sandboxFixture(t, true)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"s","sandbox":true,"bind":`+spawning+`}`)
	newNamed(t, root, `{"name":"s/own","sandbox":true}`)
	newNamed(t, root, `{"name":"s/plain"}`)
	task := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"s","image":"img"}`)))
	for _, c := range []struct {
		from  caller
		realm string
		want  bool
	}{
		{root, "s", true},
		{root, "s/own", false},
		{task, "own", true},
		{task, "plain", false},
	} {
		got := callOK(t, c.from, realmSvc+"/Show", `{"realm":"`+c.realm+`"}`)
		if own, _ := got["sandbox_given"].(bool); own != c.want || got["sandbox"] != true {
			t.Errorf("Show of %s: sandbox %v, sandbox_given %v, want %t", c.realm, got["sandbox"], got["sandbox_given"], c.want)
		}
	}
}

// A realm under sandbox has a limit on processes of at least
// runner.MinSandboxProcesses: New, Bind and a start under sandbox refuse less,
// by the realm's own limit or by that of a realm above. A realm that is not
// under sandbox takes less, and so does a start in it that is not under it.
func TestARealmUnderSandboxRefusesAProcessLimitBelowTheFloor(t *testing.T) {
	f := sandboxFixture(t, true)
	root := rootCaller(f.l)
	low, floor := runner.MinSandboxProcesses-1, runner.MinSandboxProcesses
	refused := func(what string, a answer) {
		t.Helper()
		wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
		if m := messageOf(a); !strings.Contains(m, fmt.Sprint(floor)) || !strings.Contains(m, "sandbox") {
			t.Errorf("%s: the refusal says %q", what, m)
		}
	}
	post := func(call, body string) answer { return mustCall(t, root, "POST", call, body) }
	refused("New", post(realmSvc+"/New", fmt.Sprintf(`{"name":"toolow","sandbox":true,"processes_max":%d}`, low)))
	newNamed(t, root, fmt.Sprintf(`{"name":"s","sandbox":true,"processes_max":%d}`, floor))
	newNamed(t, root, `{"name":"s/none"}`)
	refused("New below a realm under sandbox", post(realmSvc+"/New", fmt.Sprintf(`{"name":"s/a","processes_max":%d}`, low)))
	refused("Bind of the limit", post(realmSvc+"/Bind", fmt.Sprintf(`{"realm":"s/none","processes_max":%d}`, low)))
	newNamed(t, root, fmt.Sprintf(`{"name":"plain","processes_max":%d,"bind":%s}`, low, spawning))
	refused("Bind of sandbox", post(realmSvc+"/Bind", `{"realm":"plain","sandbox":true}`))
	refused("New below a low limit", post(realmSvc+"/New", `{"name":"plain/a","sandbox":true}`))
	refused("Spawn", post(taskSvc+"/Spawn", `{"realm":"plain","image":"img","sandbox":true}`))
	if spawnedUnder(t, f, root, `{"realm":"plain","image":"img"}`) {
		t.Error("a Spawn with no sandbox starts under it")
	}
	// A Bind of another member passes, also for a realm under sandbox whose
	// limit a realm above has lowered since. A Bind that lifts the limit and
	// sets sandbox passes too.
	newNamed(t, root, fmt.Sprintf(`{"name":"above","processes_max":%d,"bind":%s}`, floor, spawning))
	newNamed(t, root, `{"name":"above/s","sandbox":true}`)
	callOK(t, root, realmSvc+"/Bind", fmt.Sprintf(`{"realm":"above","processes_max":%d}`, low))
	callOK(t, root, realmSvc+"/Bind", `{"realm":"above/s","env":{"A":"1"}}`)
	refused("Spawn below a lowered limit", post(taskSvc+"/Spawn", `{"realm":"above/s","image":"img"}`))
	newNamed(t, root, fmt.Sprintf(`{"name":"other","processes_max":%d}`, low))
	callOK(t, root, realmSvc+"/Bind", fmt.Sprintf(`{"realm":"other","sandbox":true,"processes_max":%d}`, floor))
	if got := sandboxStarts(f); len(got) != 0 {
		t.Errorf("the Runner got the starts under sandbox %+v", got)
	}
}

// The lines "realm made" and "realm restored" of a realm with sandbox say
// sandbox, and those of a realm without the member do not.
func TestTheLogLinesOfARealmSaySandbox(t *testing.T) {
	fr := newFakeRunner()
	fr.version = runnerAnswers(runner.VersionOutput{Sandbox: true}, nil)
	var log lockedBuffer
	l1, _ := newTestLinker(t, fr, logTo(&log))
	root := rootCaller(l1)
	under := newNamed(t, root, `{"name":"s","sandbox":true}`)
	plain := newNamed(t, root, `{"name":"plain"}`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	relink(t, fr, l1, logTo(&log))
	for _, msg := range []string{"realm made", "realm restored"} {
		got := map[any]any{}
		for _, line := range logLines(t, &log, msg) {
			got[line["realm"]] = line["sandbox"]
		}
		if len(got) != 2 || got[under] != true || got[plain] != nil {
			t.Errorf("the lines %q give sandbox %v for %s and %s", msg, got, under, plain)
		}
	}
}
