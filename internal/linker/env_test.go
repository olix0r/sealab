package linker

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// startedEnv returns the environment of the last task that the Runner
// started.
func startedEnv(t *testing.T, fr *fakeRunner) map[string]string {
	t.Helper()
	starts := fr.started()
	if len(starts) == 0 {
		t.Fatal("the Runner started no task")
	}
	return starts[len(starts)-1].Env
}

// wantEnv holds what a maker gave. The Linker's own variable, the trace
// context of the call, differs at each call, and
// TestATaskHasTheTraceContextOfTheCallThatStartedIt holds it.
func wantEnv(t *testing.T, what string, got, want map[string]string) {
	t.Helper()
	got = maps.Clone(got)
	delete(got, service.TraceEnv)
	if !maps.Equal(got, want) {
		t.Fatalf("%s: the environment is %v, want %v", what, got, want)
	}
}

// Each task of a realm has the realm's environment: a task that runs in the
// realm, and a task that such a task runs with no realm named. A task's own
// variable wins over the realm's of the same key. The record holds the
// environment, so a task after a restart has it too, and Show gives it.
func TestEachTaskOfARealmHasItsEnvironment(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	dev := newNamed(t, root, `{"name":"dev","bind":["sealab.task"],"env":{"GOCACHE":"/vol/gocache","MODE":"realm"}}`)
	id := spawnIn(t, root, `{"realm":"dev","image":"img"}`)
	wantEnv(t, "a task of the realm", startedEnv(t, fr), map[string]string{"GOCACHE": "/vol/gocache", "MODE": "realm"})
	spawnIn(t, root, `{"realm":"dev","image":"img","env":{"MODE":"task","MORE":"x"}}`)
	wantEnv(t, "a task with its own env", startedEnv(t, fr), map[string]string{"GOCACHE": "/vol/gocache", "MODE": "task", "MORE": "x"})
	spawnIn(t, socketCaller(socketOf(dir, id)), `{"image":"img"}`)
	wantEnv(t, "a task that a task ran with no realm named", startedEnv(t, fr), map[string]string{"GOCACHE": "/vol/gocache", "MODE": "realm"})
	shown := callOK(t, root, realmSvc+"/Show", `{"realm":"dev"}`)
	if got, want := fmt.Sprint(shown["env"]), "map[GOCACHE:/vol/gocache MODE:realm]"; got != want {
		t.Fatalf("Show gives the env %s, want %s", got, want)
	}
	if rec := readRecordMap(t, l, dev); fmt.Sprint(rec["env"]) != "map[GOCACHE:/vol/gocache MODE:realm]" {
		t.Fatalf("the record holds the env %v", rec["env"])
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l, nil)
	spawnIn(t, rootCaller(l2), `{"realm":"dev","image":"img"}`)
	wantEnv(t, "a task after a restart", startedEnv(t, fr), map[string]string{"GOCACHE": "/vol/gocache", "MODE": "realm"})
}

// A realm below gets no environment from the realm above: its maker states
// its environment, as it states its volumes.
func TestARealmBelowGetsNoEnvironmentFromAbove(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","bind":["sealab.realm","sealab.task"],"env":{"MODE":"dev"}}`)
	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"dev","image":"img"}`)))
	newBelow(t, task, `{"name":"bare"}`)
	spawnIn(t, task, `{"realm":"bare","image":"img"}`)
	wantEnv(t, "a task of a realm below with no env", startedEnv(t, fr), nil)
	newBelow(t, task, `{"name":"own","env":{"OTHER":"own"}}`)
	spawnIn(t, task, `{"realm":"own","image":"img"}`)
	wantEnv(t, "a task of a realm below with an env", startedEnv(t, fr), map[string]string{"OTHER": "own"})
	newNamed(t, root, `{"name":"dev/kid"}`)
	spawnIn(t, root, `{"realm":"dev/kid","image":"img"}`)
	wantEnv(t, "a task of dev/kid", startedEnv(t, fr), nil)
}

// A key has the form of the name of a variable of the task's env, and a value
// holds no NUL. A realm has at most maxEnv variables and maxEnvBytes in its
// keys and values, and a New over a bound is refused before any key is
// checked. A Bind takes no env. Nothing is made for a refused New.
func TestAnEnvironmentIsCheckedAtNew(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	for _, env := range []string{`{"":"x"}`, `{"1A":"x"}`, `{"A-B":"x"}`, `{"A=B":"x"}`, `{"A B":"x"}`, `{"A":"x\u0000y"}`, `[]`, `"A=x"`} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"dev","env":`+env+`}`), http.StatusBadRequest, service.InvalidArgument)
	}
	many := map[string]string{"0bad": "x"}
	for i := range maxEnv {
		many[fmt.Sprintf("K%d", i)] = "x"
	}
	big := map[string]string{"0bad": "x", "BIG": strings.Repeat("x", maxEnvBytes)}
	for what, env := range map[string]map[string]string{"too many": many, "too big": big} {
		raw, _ := json.Marshal(env)
		a := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"dev","env":`+string(raw)+`}`)
		wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
		if strings.Contains(string(a.body), "0bad") {
			t.Errorf("%s: the refusal %s checked a key before the bound", what, a.body)
		}
	}
	fits := map[string]string{"A": strings.Repeat("x", maxEnvBytes-1)}
	raw, _ := json.Marshal(fits)
	newNamed(t, root, `{"name":"fits","env":`+string(raw)+`}`)
	if m := fr.made(); len(m) != 1 {
		t.Fatalf("the Runner made %+v, want fits alone", m)
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"fits","bind":["`+serviceA+`"],"env":{"B":"y"}}`), http.StatusBadRequest, service.InvalidArgument)
	spawnIn(t, root, `{"realm":"fits","image":"img"}`)
	wantEnv(t, "a task of fits after the refused Bind", startedEnv(t, fr), fits)
}

// A New over a bound of its environment is refused before any other check of
// the call but the bound on its names: before the check of what its source
// holds, and before the check of its volumes, which may ask the Runner.
func TestAnEnvironmentOverItsBoundIsRefusedFirst(t *testing.T) {
	l, _ := newTestLinker(t, volumeRunner("team.src"), nil)
	many := map[string]string{}
	for i := range maxEnv + 1 {
		many[fmt.Sprintf("K%d", i)] = "x"
	}
	raw, _ := json.Marshal(many)
	for what, rest := range map[string]string{
		"a name that the source does not hold": `"bind":["no.such"]`,
		"a volume that the host does not give": `"volumes":["team.gone:gone"]`,
	} {
		a := mustCall(t, rootCaller(l), "POST", realmSvc+"/New", `{"name":"big","env":`+string(raw)+`,`+rest+`}`)
		if a.status != http.StatusBadRequest {
			t.Errorf("with %s, the New answered %d %s", what, a.status, a.body)
		}
	}
}

// The count of an environment is checked before any length, and the sum of
// the lengths stops at its bound: a map of many keys costs no walk over them.
// A walk over 2^20 keys takes milliseconds; the least of five checks of the
// count alone takes less than one.
func TestTheCountOfAnEnvironmentIsCheckedBeforeItsLengths(t *testing.T) {
	env := make(map[string]string, 1<<20)
	for i := range 1 << 20 {
		env[fmt.Sprintf("K%d", i)] = ""
	}
	least := time.Hour
	for range 5 {
		start := time.Now()
		if checkEnv(env) == nil {
			t.Fatal("the environment passed")
		}
		least = min(least, time.Since(start))
	}
	if least > time.Millisecond {
		t.Fatalf("the check of %d keys took %v at least", len(env), least)
	}
}

// taskStartKeys are the members that only Show gives about a task's start.
var taskStartKeys = []string{"args", "env", "workdir"}

func taskStartOf(shown map[string]any) string {
	return fmt.Sprintf("%v%v%v", shown["args"], shown["env"], shown["workdir"])
}

// Show gives a task's own args, env and workdir, and none of its realm's. List
// and Wait give none of the three. A restart of the Linker keeps them.
func TestShowGivesTheArgsEnvAndWorkdirThatTheStartGave(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","bind":["sealab.task"],"env":{"MODE":"realm","R":"1"},"workdir":"/vol/realm"}`)
	id := spawnIn(t, root, `{"realm":"dev","image":"img","args":["sh","-c","echo hi"],"env":{"MODE":"task"},"workdir":"/vol/task"}`)
	bare := spawnIn(t, root, `{"realm":"dev","image":"img"}`)

	want := "[sh -c echo hi]map[MODE:task]/vol/task"
	shown := callOK(t, root, taskSvc+"/Show", `{"realm":"dev","task":"`+id+`"}`)
	if got := taskStartOf(shown); got != want {
		t.Errorf("Show gives %q, want %q", got, want)
	}
	for _, k := range taskStartKeys {
		if _, ok := callOK(t, root, taskSvc+"/Show", `{"realm":"dev","task":"`+bare+`"}`)[k]; ok {
			t.Errorf("Show of a task started with no %s gives it", k)
		}
	}
	for what, got := range map[string]map[string]any{
		"Wait": callOK(t, root, taskSvc+"/Wait", `{"realm":"dev","task":"`+id+`"}`),
		"List": callOK(t, root, taskSvc+"/List", `{"realm":"dev"}`)["tasks"].([]any)[0].(map[string]any),
	} {
		for _, k := range taskStartKeys {
			if _, ok := got[k]; ok {
				t.Errorf("%s gives %s", what, k)
			}
		}
	}

	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l, nil)
	shown = callOK(t, rootCaller(l2), taskSvc+"/Show", `{"realm":"dev","task":"`+id+`"}`)
	if got := taskStartOf(shown); got != want {
		t.Errorf("after a restart, Show gives %q, want %q", got, want)
	}
}
