package linker

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

func TestNewPassesCPUMaxAndRecordsIt(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	id := newNamed(t, rootCaller(l), `{"name":"work-a","cpu_max":2500}`)
	if got := fr.made()[0]; got.ID != id || got.CPUMax != 2500 {
		t.Fatalf("the Runner got %+v", got)
	}
	if rec := readRecordMap(t, l, id); rec["cpu_max"] != float64(2500) {
		t.Fatalf("the record is %v", rec)
	}
	newNamed(t, rootCaller(l), `{"name":"free"}`)
	if got := fr.made()[1]; got.CPUMax != 0 {
		t.Fatalf("a realm that names no bound got %d", got.CPUMax)
	}
}

func TestNewRefusesACPUMaxByTheRunnersRulesBeforeItActs(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	a := mustCall(t, rootCaller(l), "POST", realmSvc+"/New", `{"name":"a","cpu_max":9}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	var e service.Error
	json.Unmarshal(a.body, &e)
	if !strings.Contains(e.Message, "10") {
		t.Fatalf("the refusal %q does not name the least cpu_max", e.Message)
	}
	wantCodeOf(t, mustCall(t, rootCaller(l), "POST", realmSvc+"/New", `{"name":"b","cpu_max":18446744073709551615}`), http.StatusBadRequest, service.InvalidArgument)
	if len(fr.made()) != 0 {
		t.Fatalf("the Linker acted: %v", fr.callLog())
	}
}

// A task's container gets the least bound on its path, from the realm that
// holds it up through each realm above.
func TestAStartGivesTheLeastCPUMaxOnThePath(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`,"cpu_max":4000}`)
	newNamed(t, root, `{"name":"top/none"}`)
	newNamed(t, root, `{"name":"top/small","bind":`+spawning+`,"cpu_max":1000}`)
	newNamed(t, root, `{"name":"top/large","bind":`+spawning+`,"cpu_max":8000}`)
	newNamed(t, root, `{"name":"free"}`)
	for realm, want := range map[string]uint64{"top": 4000, "top/none": 4000, "top/small": 1000, "top/large": 4000, "free": 0} {
		spawnIn(t, root, `{"realm":"`+realm+`","image":"img"}`)
		starts := fr.started()
		if got := starts[len(starts)-1].CPUMax; got != want {
			t.Errorf("a task in %s got cpu_max %d, want %d", realm, got, want)
		}
	}
	// A task that a task runs with no realm named runs in the caller's realm.
	tk := spawnIn(t, root, `{"realm":"top/small","image":"img"}`)
	spawnIn(t, socketCaller(socketOf(dir, tk)), `{"image":"img"}`)
	starts := fr.started()
	if got := starts[len(starts)-1].CPUMax; got != 1000 {
		t.Errorf("a task that a task ran with no realm got cpu_max %d, want 1000", got)
	}
}

// Show gives the maker's value, and GET / the least that binds the caller.
func TestShowGivesTheMakersCPUMaxAndGETSlashTheLeast(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`,"cpu_max":1000}`)
	newNamed(t, root, `{"name":"top/large","bind":`+spawning+`,"cpu_max":8000}`)
	if got := callOK(t, root, realmSvc+"/Show", `{"realm":"top/large"}`)["cpu_max"]; got != float64(8000) {
		t.Errorf("Show gives cpu_max %v, want 8000", got)
	}
	tk := spawnIn(t, root, `{"realm":"top/large","image":"img"}`)
	c := socketCaller(socketOf(dir, tk))
	var self struct {
		Realm selfInfo `json:"realm"`
	}
	json.Unmarshal(mustCall(t, c, "GET", "/", "").body, &self)
	if self.Realm.CPUMax != 1000 {
		t.Errorf("GET / gives cpu_max %d, want 1000", self.Realm.CPUMax)
	}
	if got := callOK(t, c, realmSvc+"/Show", `{}`)["cpu_max"]; got != float64(1000) {
		t.Errorf("Show of the caller's realm gives cpu_max %v, want 1000", got)
	}
}
