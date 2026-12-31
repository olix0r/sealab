package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// Make makes the slice of a realm with no task below the caller, with its
// label and its limits, and no unit, no output file and no container.
func TestMakeMakesASliceWithNoTaskBelowTheCaller(t *testing.T) {
	r, f, out := outputRunnerAt(t)
	h := service.Handler(r.Services()...)
	f.add("/ab12", `sealab task "work-a"`, "active")
	var got struct{ ID string }
	callAs(t, h, "/ab12", "/sealab.runner.Write/Make", `{"id":"cd34","label":"team-work","memory_max":268435456,"processes_max":128}`, &got)
	if got.ID != "cd34" {
		t.Fatalf("id %q", got.ID)
	}
	if want := []string{"sealab.slice", "sealab-realm.slice", "sealab-realm-ab12-cd34.slice"}; !reflect.DeepEqual(f.order, want) {
		t.Fatalf("made %q, want %q", f.order, want)
	}
	if got, want := f.slices["sealab-realm-ab12-cd34.slice"], (Slice{Description: `sealab realm with no task "team-work"`, MemoryMax: 268435456, TasksMax: 128}); got != want {
		t.Fatalf("the slice %+v, want %+v", got, want)
	}
	if len(f.started) != 0 {
		t.Fatalf("Make started a unit: %v", f.started)
	}
	if es, _ := os.ReadDir(out); len(es) != 0 {
		t.Fatalf("Make left a file of output: %v", es)
	}
}

// A realm with no task gets the default memory limit, as a task's realm does:
// its tasks share it.
func TestMakeGivesARealmWithNoMemoryLimitTheDefault(t *testing.T) {
	h, f, _ := newRunner(t)
	call(t, h, "/sealab.runner.Write/Make", `{"id":"one"}`, &struct{}{})
	if got, want := f.slices["sealab-realm-one.slice"], (Slice{Description: "sealab realm with no task", MemoryMax: DefaultMemoryMax}); got != want {
		t.Fatalf("the slice %+v, want %+v", got, want)
	}
}

// A realm with no task below another realm gets no memory limit of its own
// when it names none: every realm and task above it has one, so the lowest
// above it binds it. Below the root it gets the default, as above.
func TestMakeBelowARealmGivesNoMemoryLimitOfItsOwn(t *testing.T) {
	r, f, _ := outputRunnerAt(t)
	h := service.Handler(r.Services()...)
	call(t, h, "/sealab.runner.Write/Make", `{"id":"top","memory_max":1073741824}`, &struct{}{})
	callAs(t, h, "/top", "/sealab.runner.Write/Make", `{"id":"sub"}`, &struct{}{})
	if got, want := f.slices["sealab-realm-top-sub.slice"], (Slice{Description: "sealab realm with no task"}); got != want {
		t.Fatalf("the slice %+v, want %+v", got, want)
	}
}

// A slice with no unit is a task that exited, unless it is the slice of a
// realm with no task. Such a realm never reads as exited or failed, and it has
// no reason and no output.
func TestARealmWithNoTaskIsOpenAndNeverExited(t *testing.T) {
	h, f, _ := newRunner(t)
	call(t, h, "/sealab.runner.Write/Make", `{"id":"hold","label":"team-work"}`, &struct{}{})
	f.add("/gone", "sealab task", "")
	var list struct{ Tasks []Task }
	call(t, h, "/sealab.runner.Read/List", ``, &list)
	want := []Task{
		{ID: "gone", State: "exited", ExitCode: code(0), Reason: ReasonSelf},
		{ID: "hold", Label: label("team-work"), State: StateOpen},
	}
	if !reflect.DeepEqual(list.Tasks, want) {
		t.Fatalf("runs\n got %s\nwant %s", showAll(list.Tasks), showAll(want))
	}
	var one Task
	callAs(t, h, "/hold", "/sealab.runner.Read/Get", `{"id":"hold"}`, &one)
	if !reflect.DeepEqual(one, want[1]) {
		t.Fatalf("Get gives %s", show(one))
	}
}

// A label cannot make the slice of a task read as the slice of a realm with no
// task: the description quotes it.
func TestALabelCannotMakeATaskReadAsARealmWithNoTask(t *testing.T) {
	h, f, _ := newRunner(t, "r")
	call(t, h, "/sealab.runner.Write/Start", `{"id":"r","image":"localhost/i","label":"with no task"}`, &struct{}{})
	delete(f.units, "sealab-realm-r.service")
	var task Task
	call(t, h, "/sealab.runner.Read/Get", `{"id":"r"}`, &task)
	if task.State != "exited" || *task.Label != "with no task" {
		t.Fatalf("task %s", show(task))
	}
	wantCode(t, callAs(t, h, "/r", "/sealab.runner.Write/Start", `{"id":"x","image":"localhost/i"}`, nil), service.NotFound)
}

// A task starts below a realm with no task, in its slice, as below a live
// task.
func TestStartBelowARealmWithNoTaskPutsTheTaskInItsSlice(t *testing.T) {
	h, f, _ := newRunner(t, "task")
	call(t, h, "/sealab.runner.Write/Make", `{"id":"hold"}`, &struct{}{})
	callAs(t, h, "/hold", "/sealab.runner.Write/Start", `{"id":"task","image":"localhost/i"}`, &struct{}{})
	if got := f.sliceOf["sealab-realm-hold-task.service"]; got != "sealab-realm-hold-task.slice" {
		t.Fatalf("the task is in the slice %q", got)
	}
	var list struct{ Tasks []Task }
	call(t, h, "/sealab.runner.Read/List", ``, &list)
	if len(list.Tasks) != 2 || list.Tasks[0].ID != "hold" || list.Tasks[0].State != StateOpen || list.Tasks[1].ID != "task" || list.Tasks[1].Parent != "hold" {
		t.Fatalf("tasks %s", showAll(list.Tasks))
	}
}

// Make returns once systemd has queued the start of the slice, and the job
// may not yet have run: the slice is then inactive, with a start job. The
// realm takes a task already; systemd runs the job of the slice before the
// job of a unit in it.
func TestStartBelowARealmWithNoTaskWhoseSliceIsStillStartingPutsTheTaskInIt(t *testing.T) {
	h, f, _ := newRunner(t, "task")
	call(t, h, "/sealab.runner.Write/Make", `{"id":"hold"}`, &struct{}{})
	u := f.units["sealab-realm-hold.slice"]
	u.Active, u.Job = "inactive", "start"
	f.units["sealab-realm-hold.slice"] = u
	callAs(t, h, "/hold", "/sealab.runner.Write/Start", `{"id":"task","image":"localhost/i"}`, &struct{}{})
	if got := f.sliceOf["sealab-realm-hold-task.service"]; got != "sealab-realm-hold-task.slice" {
		t.Fatalf("the task is in the slice %q", got)
	}
}

// A realm with no task that is being stopped, or whose slice is not active,
// takes no task.
func TestStartBelowARealmWithNoTaskThatIsNotLiveIsNotFound(t *testing.T) {
	h, f, _ := newRunner(t, "task")
	call(t, h, "/sealab.runner.Write/Make", `{"id":"hold"}`, &struct{}{})
	u := f.units["sealab-realm-hold.slice"]
	u.Job = "stop"
	f.units["sealab-realm-hold.slice"] = u
	wantCode(t, callAs(t, h, "/hold", "/sealab.runner.Write/Start", `{"id":"task","image":"localhost/i"}`, nil), service.NotFound)
	u.Job, u.Active = "", "deactivating"
	f.units["sealab-realm-hold.slice"] = u
	wantCode(t, callAs(t, h, "/hold", "/sealab.runner.Write/Start", `{"id":"task","image":"localhost/i"}`, nil), service.NotFound)
}

// A Remove of a realm with no task stops its slice, which ends every task in
// it, and removes their output. A realm with no task gets no mark of a stop.
func TestRemoveOfARealmWithNoTaskEndsAndClearsEveryTaskInIt(t *testing.T) {
	r, f, out := outputRunnerAt(t)
	h := service.Handler(r.Services()...)
	for _, id := range []string{"t1", "t2"} {
		os.Mkdir(filepath.Join(r.Realms, id), 0o700)
	}
	call(t, h, "/sealab.runner.Write/Make", `{"id":"hold"}`, &struct{}{})
	callAs(t, h, "/hold", "/sealab.runner.Write/Start", `{"id":"t1","image":"localhost/i"}`, &struct{}{})
	callAs(t, h, "/hold", "/sealab.runner.Write/Start", `{"id":"t2","image":"localhost/i"}`, &struct{}{})
	call(t, h, "/sealab.runner.Write/Remove", `{"id":"hold"}`, &struct{}{})
	if !reflect.DeepEqual(f.stops, []string{"sealab-realm-hold"}) {
		t.Fatalf("stops %v", f.stops)
	}
	if len(f.units) != 2 {
		t.Fatalf("units remain: %v", f.units)
	}
	es, _ := os.ReadDir(out)
	var names []string
	for _, e := range es {
		if e.Name() != seccompFile {
			names = append(names, e.Name())
		}
	}
	if len(names) != 0 {
		t.Fatalf("files remain: %v", names)
	}
	wantCode(t, call(t, h, "/sealab.runner.Read/Get", `{"id":"hold"}`, nil), service.NotFound)
}

func TestMakeRefusesWhatStartRefuses(t *testing.T) {
	h, f, _ := newRunner(t)
	f.add("/one", "sealab task", "active")
	f.add("/gone", "sealab task", "")
	deep := ""
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n", "o", "p"} {
		deep += "/" + id
	}
	f.add(deep, "sealab task", "active")
	for _, c := range []struct{ scope, body, code string }{
		{"/", `{"id":"one"}`, service.AlreadyExists},
		{"/one", `{"id":"one"}`, service.AlreadyExists},
		{"/", `{"id":"Bad"}`, service.InvalidArgument},
		{"/", `{"id":"x","label":"a\u0001"}`, service.InvalidArgument},
		{"/", `{"id":"x","processes_max":8}`, service.InvalidArgument},
		{"/gone", `{"id":"x"}`, service.NotFound},
		{"/absent", `{"id":"x"}`, service.NotFound},
		{deep, `{"id":"x"}`, service.InvalidArgument},
	} {
		wantCode(t, callAs(t, h, c.scope, "/sealab.runner.Write/Make", c.body, nil), c.code)
	}
	if len(f.order) != 0 {
		t.Fatalf("made %v", f.order)
	}
}

// A Make of a realm with no task that exists already at the same place, with
// the same label and limits, answers as one that made it, and makes nothing:
// the Linker makes sure of a recorded realm's slice by a Make, and does not
// ask first. A task of the id, and a realm of the id at another place or with
// other limits or another label, still answer already_exists.
func TestAMakeOfARealmThatExistsAtItsPlaceMakesNothing(t *testing.T) {
	h, f, _ := newRunner(t)
	f.add("/task", "sealab task", "active")
	for range 2 {
		call(t, h, "/sealab.runner.Write/Make", `{"id":"top"}`, &struct{}{})
		callAs(t, h, "/top", "/sealab.runner.Write/Make", `{"id":"low"}`, &struct{}{})
	}
	if len(f.order) != 4 {
		t.Fatalf("made %v, want the two slices above every realm, top and low", f.order)
	}
	wantCode(t, call(t, h, "/sealab.runner.Write/Make", `{"id":"task"}`, nil), service.AlreadyExists)
	wantCode(t, call(t, h, "/sealab.runner.Write/Make", `{"id":"low"}`, nil), service.AlreadyExists)
	for _, in := range []string{`{"id":"top","memory_max":1073741824}`, `{"id":"top","processes_max":100}`, `{"id":"top","label":"other"}`} {
		wantCode(t, call(t, h, "/sealab.runner.Write/Make", in, nil), service.AlreadyExists)
	}
	wantCode(t, callAs(t, h, "/top", "/sealab.runner.Write/Make", `{"id":"low","memory_max":1073741824}`, nil), service.AlreadyExists)
	call(t, h, "/sealab.runner.Write/Make", `{"id":"lim","memory_max":1073741824,"processes_max":100,"label":"lim"}`, &struct{}{})
	call(t, h, "/sealab.runner.Write/Make", `{"id":"lim","memory_max":1073741824,"processes_max":100,"label":"lim"}`, &struct{}{})
	if len(f.order) != 5 {
		t.Fatalf("made %v, want the slices above every realm, top, low and lim", f.order)
	}
}

// Make takes a realm's place and its limits, and nothing else: no image, no command, no variable, no network and no
// mount.
func TestMakeTakesNoMemberForATask(t *testing.T) {
	h, f, _ := newRunner(t)
	for _, member := range []string{`"image":"localhost/i"`, `"args":["sh"]`, `"env":{"A":"1"}`, `"network":"host"`, `"mounts":[]`, `"cap_add":["ALL"]`, `"volume":true`} {
		wantCode(t, call(t, h, "/sealab.runner.Write/Make", `{"id":"x",`+member+`}`, nil), service.InvalidArgument)
	}
	if len(f.order) != 0 {
		t.Fatalf("made %v", f.order)
	}
	for _, e := range servicetest.Check(t, h, WriteService).Endpoints {
		if e.Name != "Make" {
			continue
		}
		var in struct{ Properties map[string]json.RawMessage }
		json.Unmarshal(e.InputSchema, &in)
		var got []string
		for k := range in.Properties {
			got = append(got, k)
		}
		slices.Sort(got)
		if want := []string{"cpu_max", "id", "label", "memory_max", "processes_max"}; !slices.Equal(got, want) {
			t.Fatalf("Make takes %v, want %v", got, want)
		}
		return
	}
	t.Fatal("the Write service has no Make")
}

// The Read service reaches no Make, as it reaches no Start.
func TestTheReadServiceCannotMake(t *testing.T) {
	h, f, _ := newRunner(t)
	wantCode(t, call(t, h, "/sealab.runner.Read/Make", `{"id":"one"}`, nil), service.NotFound)
	if len(f.order) != 0 {
		t.Fatalf("made %v", f.order)
	}
}

// A realm with no task makes no event, and a task below it has it as its
// parent.
func TestWaitGivesNoEventOfARealmWithNoTask(t *testing.T) {
	r, h, f := watched(t, 0)
	cursor := waitAs(t, h, "/", WaitInput{}).Cursor
	os.Mkdir(filepath.Join(r.Realms, "task"), 0o700)
	call(t, h, "/sealab.runner.Write/Make", `{"id":"hold","label":"team-work"}`, &struct{}{})
	r.ev().apply(Change{Unit: "sealab-realm-hold.slice", Active: "active"})
	callAs(t, h, "/hold", "/sealab.runner.Write/Start", `{"id":"task","image":"localhost/i"}`, &struct{}{})
	runs(r, "/hold/task")
	got := waitAs(t, h, "/", WaitInput{Cursor: cursor})
	wantEvents(t, got.Events, Event{ID: "task", Parent: "hold", State: "running"})
	// A reconcile lists the realm with no task, and makes no event of it.
	units, _ := f.List(t.Context(), "sealab-realm-*")
	r.ev().reconcile(units, false)
	call(t, h, "/sealab.runner.Write/Remove", `{"id":"hold"}`, &struct{}{})
	r.ev().apply(Change{Unit: "sealab-realm-hold.slice", Removed: true})
	unloads(r, "/hold/task")
	got = waitAs(t, h, "/", WaitInput{Cursor: got.Cursor})
	for _, ev := range got.Events {
		if ev.ID == "hold" {
			t.Fatalf("an event of the realm with no task: %s", showEvents(got.Events))
		}
	}
}

// outputRunnerAt is a Runner on a fake manager with a directory of output and
// a realms directory, and returns the directory of output.
func outputRunnerAt(t *testing.T) (*Runner, *fakeManager, string) {
	t.Helper()
	f := newFake()
	out := t.TempDir()
	r := &Runner{PodmanSocket: f.service(t), Manager: f, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: out}
	if !strings.HasPrefix(out, "/") {
		t.Fatal("no absolute directory")
	}
	return r, f, out
}
