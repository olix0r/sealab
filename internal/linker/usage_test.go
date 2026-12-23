package linker

import (
	"net/http"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// List and Show with usage give the memory and the processor time of a
// running task as the Runner gives them, 0 as a value, and neither for a
// task that does not run, whatever the Runner's answer holds. Without
// usage, and in Wait and Show of sealab.realm, no task has them.
func TestListAndShowWithUsageGiveTheUsageOfARunningTask(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","bind":["sealab.task"]}`)
	id := spawnIn(t, root, `{"realm":"dev","image":"img"}`)
	mem, cpu := uint64(16<<20), uint64(0)
	fr.mu.Lock()
	a := fr.runs[id]
	fr.mu.Unlock()
	if a.run.State != runner.StateRunning {
		t.Fatalf("the spawned task is %s", a.run.State)
	}
	a.run.MemoryBytes, a.run.CPUUsec = &mem, &cpu
	fr.set(id, a)
	ref := `"realm":"dev","task":"` + id + `"`
	first := func(list map[string]any) map[string]any { return list["tasks"].([]any)[0].(map[string]any) }
	for what, got := range map[string]map[string]any{
		"List": first(callOK(t, root, taskSvc+"/List", `{"realm":"dev","usage":true}`)),
		"Show": callOK(t, root, taskSvc+"/Show", `{`+ref+`,"usage":true}`),
	} {
		if got["memory_bytes"] != float64(mem) || got["cpu_usec"] != float64(cpu) {
			t.Errorf("%s with usage gives memory_bytes %v and cpu_usec %v, want %d and %d", what, got["memory_bytes"], got["cpu_usec"], mem, cpu)
		}
	}
	realm, _ := callOK(t, root, realmSvc+"/Show", `{"realm":"dev"}`)["tasks"].([]any)
	if len(realm) != 1 {
		t.Fatalf("Show of the realm gives the tasks %v", realm)
	}
	for what, got := range map[string]map[string]any{
		"List":            first(callOK(t, root, taskSvc+"/List", `{"realm":"dev"}`)),
		"Show":            callOK(t, root, taskSvc+"/Show", `{`+ref+`}`),
		"Wait":            callOK(t, root, taskSvc+"/Wait", `{`+ref+`,"timeout_seconds":1}`),
		"Show of a realm": realm[0].(map[string]any),
	} {
		if _, has := got["memory_bytes"]; has || got["cpu_usec"] != nil {
			t.Errorf("%s with no usage gives memory_bytes %v and cpu_usec %v", what, got["memory_bytes"], got["cpu_usec"])
		}
	}
	zero := 0
	a.run.State, a.run.ExitCode, a.run.Reason = runner.StateExited, &zero, "self"
	fr.set(id, a)
	for what, got := range map[string]map[string]any{
		"List": first(callOK(t, root, taskSvc+"/List", `{"realm":"dev","usage":true}`)),
		"Show": callOK(t, root, taskSvc+"/Show", `{`+ref+`,"usage":true}`),
	} {
		if _, has := got["memory_bytes"]; has || got["cpu_usec"] != nil {
			t.Errorf("%s of a task that ended gives memory_bytes %v and cpu_usec %v", what, got["memory_bytes"], got["cpu_usec"])
		}
	}
}

// realmUsage is the Usage that the fake Runner gives the realm id, as its
// slice's.
func realmUsage(fr *fakeRunner, id string, mem, cpu uint64) {
	fr.mu.Lock()
	a := fr.runs[id]
	fr.mu.Unlock()
	a.run.MemoryBytes, a.run.CPUUsec = &mem, &cpu
	fr.set(id, a)
}

// List of sealab.realm with usage gives each realm the memory and the
// processor time of its run, 0 as a value; without usage, it gives none, and
// it reads no usage.
func TestRealmListWithUsageGivesTheUsageOfEachRealm(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	id := newNamed(t, root, `{"name":"dev","bind":["sealab.task"]}`)
	realmUsage(fr, id, 16<<20, 0)
	first := func(in string) map[string]any {
		return callOK(t, root, realmSvc+"/List", in)["realms"].([]any)[0].(map[string]any)
	}
	got := first(`{"usage":true}`)
	if got["memory_bytes"] != float64(16<<20) || got["cpu_usec"] != float64(0) {
		t.Errorf("List with usage gives memory_bytes %v and cpu_usec %v, want %d and 0", got["memory_bytes"], got["cpu_usec"], 16<<20)
	}
	for _, in := range []string{`{}`, `{"usage":false}`} {
		got := first(in)
		if _, has := got["memory_bytes"]; has || got["cpu_usec"] != nil {
			t.Errorf("List %s gives memory_bytes %v and cpu_usec %v", in, got["memory_bytes"], got["cpu_usec"])
		}
	}
}

// Show of sealab.realm with a realm and usage gives the realm the figures of
// its own run, and the realms below it none. Without usage, and without
// realm, it gives none.
func TestRealmShowWithUsageGivesTheUsageOfTheRealm(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	id := newNamed(t, root, `{"name":"dev","bind":["sealab.task"]}`)
	below := newBelow(t, root, `{"name":"dev/sub"}`)
	realmUsage(fr, id, 5, 6)
	realmUsage(fr, below, 7, 8)
	got := callOK(t, root, realmSvc+"/Show", `{"realm":"dev","usage":true}`)
	if got["memory_bytes"] != float64(5) || got["cpu_usec"] != float64(6) {
		t.Errorf("Show with usage gives memory_bytes %v and cpu_usec %v, want 5 and 6", got["memory_bytes"], got["cpu_usec"])
	}
	for _, sub := range got["realms"].([]any) {
		if e := sub.(map[string]any); e["memory_bytes"] != nil || e["cpu_usec"] != nil {
			t.Errorf("Show gives the realm below %v the figures %v and %v", e["id"], e["memory_bytes"], e["cpu_usec"])
		}
	}
	for what, in := range map[string]string{"no usage": `{"realm":"dev"}`, "no realm": `{"usage":true}`} {
		if got := callOK(t, root, realmSvc+"/Show", in); got["memory_bytes"] != nil || got["cpu_usec"] != nil {
			t.Errorf("Show with %s gives memory_bytes %v and cpu_usec %v", what, got["memory_bytes"], got["cpu_usec"])
		}
	}
}

// A Runner that answers not_found for the realm leaves Show with usage
// without the figures, and with no error.
func TestRealmShowWithUsageWhenTheRunnerHasNoRealm(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	id := newNamed(t, root, `{"name":"dev","bind":["sealab.task"]}`)
	fr.forget(id)
	got := callOK(t, root, realmSvc+"/Show", `{"realm":"dev","usage":true}`)
	if got["id"] != id || got["memory_bytes"] != nil || got["cpu_usec"] != nil {
		t.Errorf("Show gives %v", got)
	}
}

// A Runner error is the answer's error of List and of Show with usage, and
// neither call fails without usage.
func TestRealmListAndShowWithUsageFailWhenTheRunnerFails(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","bind":["sealab.task"]}`)

	fr.listErr = errDown
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/List", `{"usage":true}`), http.StatusServiceUnavailable, service.Unavailable)
	callOK(t, root, realmSvc+"/List", `{}`)
	fr.listErr = nil

	fr.getErr = errDown
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"dev","usage":true}`), http.StatusServiceUnavailable, service.Unavailable)
	callOK(t, root, realmSvc+"/Show", `{"realm":"dev"}`)
}
