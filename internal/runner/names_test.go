package runner

import (
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// A Runner takes as its own only the units of its own names. Two Runners
// with other names on one manager each see their own task alone: neither
// lists, gets, stops, removes or watches the other's, and an id that one
// holds is free for the other.
func TestARunnerTakesNoUnitOfARunnerWithOtherNames(t *testing.T) {
	f := newFake()
	realms := t.TempDir()
	if err := os.Mkdir(filepath.Join(realms, "a1"), 0o700); err != nil {
		t.Fatal(err)
	}
	mine := &Runner{PodmanSocket: f.service(t), Manager: f, Podman: "/usr/bin/podman", Output: t.TempDir(), Realms: realms}
	other := &Runner{PodmanSocket: f.service(t), Manager: f, Podman: "/usr/bin/podman", Output: t.TempDir(), Realms: realms, names: names{base: "sealabother"}}
	hm, ho := service.Handler(mine.Services()...), service.Handler(other.Services()...)

	call(t, hm, "/"+WriteService+"/Start", `{"id":"a1","image":"localhost/i"}`, &startOutput{})
	if _, ok := f.units["sealab-realm-a1.service"]; !ok {
		t.Fatalf("the installed names made %v", f.order)
	}

	from := waitAs(t, ho, "/", WaitInput{})
	for _, active := range []string{"activating", "active"} {
		other.ev().apply(Change{Unit: "sealab-realm-a1.service", Active: active})
	}
	wantEvents(t, waitAs(t, ho, "/", WaitInput{Cursor: from.Cursor}).Events)
	if tasks := listTasks(t, ho, "/"); len(tasks) != 0 {
		t.Fatalf("the other Runner lists %+v", tasks)
	}
	for _, endpoint := range []string{ReadService + "/Get", WriteService + "/Stop", WriteService + "/Remove"} {
		wantCode(t, call(t, ho, "/"+endpoint, `{"id":"a1"}`, nil), service.NotFound)
	}
	if len(f.stops) != 0 || len(f.ended) != 0 {
		t.Fatalf("the other Runner stopped %v and ended %v", f.stops, f.ended)
	}

	call(t, ho, "/"+WriteService+"/Start", `{"id":"a1","image":"localhost/i"}`, &startOutput{})
	cmd := f.started["sealabother-realm-a1.service"]
	if !slices.Contains(cmd.Argv, "--name=sealabother-task-a1") || len(cmd.Stop) == 0 || cmd.Stop[len(cmd.Stop)-1] != "sealabother-task-a1" {
		t.Fatalf("the other Runner's task runs %q and stops with %q", cmd.Argv, cmd.Stop)
	}
	if got := f.sliceOf["sealabother-realm-a1.service"]; got != "sealabother-realm-a1.slice" {
		t.Fatalf("the other Runner's task is in %q", got)
	}
	if want := []string{"sealab.slice", "sealab-realm.slice", "sealab-realm-a1.slice", "sealab-realm-a1.service", "sealabother.slice", "sealabother-realm.slice", "sealabother-realm-a1.slice", "sealabother-realm-a1.service"}; !reflect.DeepEqual(f.order, want) {
		t.Fatalf("made %q, want %q", f.order, want)
	}
	for _, h := range []http.Handler{hm, ho} {
		if tasks := listTasks(t, h, "/"); len(tasks) != 1 || tasks[0].ID != "a1" || tasks[0].State != StateRunning {
			t.Fatalf("a Runner lists %+v, want its own a1 alone", tasks)
		}
	}
}

// The same on the host: a Runner of other names does not see, stop or watch
// a task that runs in real units and a real container.
func TestOnTheHostARunnerTakesNoTaskOfARunnerWithOtherNames(t *testing.T) {
	t.Parallel()
	a, b := testPodman(t), testPodman(t)
	if a.names == b.names {
		t.Fatalf("two Runners of the tests share the names %+v", a.names)
	}
	id := a.newRun(t)
	from := b.cursor(t)
	a.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sleep", "300"}})
	a.waitState(t, id, StateRunning, 30*time.Second)
	c := a.inspect(t, id)

	if tasks := listTasks(t, b.h, "/"); len(tasks) != 0 {
		t.Fatalf("the other Runner lists %+v", tasks)
	}
	for _, endpoint := range []string{ReadService + "/Get", WriteService + "/Stop", WriteService + "/Remove"} {
		wantCode(t, call(t, b.h, "/"+endpoint, `{"id":"`+id+`"}`, nil), service.NotFound)
	}
	var out WaitOutput
	call(t, b.h, "/"+ReadService+"/Wait", `{"cursor":"`+from+`","timeout_seconds":1}`, &out)
	wantEvents(t, out.Events)
	if !c.alive() {
		t.Fatal("the task's container ended")
	}
	if task, ok := a.get(t, id); !ok || task.State != StateRunning {
		t.Fatalf("the task is %s (listed: %v), want running", show(task), ok)
	}
	a.stop(t, id)
	a.assertNothingLeft(t, id, c)
}
