package linker

import (
	"net/http"
	"strconv"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/service"
)

func TestALabelOutsideTheCallersReachAnswersAsOneThatDoesNotExist(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Services = namesTable() })
	root := rootCaller(l)
	a, _ := twoLevels(t, l, dir)
	ca := socketCaller(socketOf(dir, a))
	before := mustCall(t, ca, "POST", taskSvc+"/Show", `{"task":"mine"}`)
	wantCodeOf(t, before, http.StatusNotFound, service.NotFound)
	wantMessage(t, before, "task mine not found")
	newNamed(t, root, `{"name":"sibling"}`)
	spawnIn(t, root, `{"realm":"sibling","image":"img","label":"mine"}`)
	after := mustCall(t, ca, "POST", taskSvc+"/Show", `{"task":"mine"}`)
	wantCodeOf(t, after, http.StatusNotFound, service.NotFound)
	wantMessage(t, after, "task mine not found")
}

func TestTheRefusalsOfNamesLabelsAndRunsSayTheFaultAndTheThing(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services = namesTable()
		// The task's id is also the label of a later Spawn, so each id
		// starts with a letter, as a label must.
		drawFrom("a1000000", "b1000000", "c1000000", "d1000000", "e1000000")(c)
	})
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a","bind":{"x":"`+serviceA+`"}}`)
	id := spawnIn(t, root, `{"realm":"a","image":"img","label":"one"}`)
	refuse := func(path, body string, status int, code, msg string) {
		t.Helper()
		a := mustCall(t, root, "POST", path, body)
		wantCodeOf(t, a, status, code)
		wantMessage(t, a, msg)
	}
	refuse(taskSvc+"/Spawn", `{"realm":"a","image":"img","label":"one"}`, http.StatusConflict, service.AlreadyExists, "task one already exists")
	refuse(taskSvc+"/Spawn", `{"realm":"a","image":"img","label":"`+id+`"}`, http.StatusBadRequest, service.InvalidArgument, "label "+id+" is the id of a realm or a task")
	refuse(realmSvc+"/New", `{"name":"`+id+`"}`, http.StatusBadRequest, service.InvalidArgument, "name "+id+" is the id of a realm or a task")
	refuse(taskSvc+"/Spawn", `{"image":"img"}`, http.StatusBadRequest, service.InvalidArgument, "on the host, realm is required")
	refuse(realmSvc+"/Bind", `{"realm":"a","bind":{"x":"test.B"}}`, http.StatusBadRequest, service.InvalidArgument, "the task b1000000 (label one) runs in the realm a: only a change that adds names, images, networks or devices, or that leads a word to the same source, is taken while a task runs")
	refuse(taskSvc+"/Remove", `{"task":"one","realm":"a"}`, http.StatusBadRequest, service.InvalidArgument, "task one has not ended")
}

func TestARealmAtTheGreatestDepthRefusesInOneClause(t *testing.T) {
	err := checkRealmDepth(runner.MaxDepth-1, true)
	want := "the realm would be " + strconv.Itoa(runner.MaxDepth-1) + " levels below the root and its tasks " + strconv.Itoa(runner.MaxDepth) + ", the greatest depth; it cannot hold " + RealmService + " or " + TaskService
	if err == nil || err.(*service.Error).Message != want {
		t.Fatalf("checkRealmDepth: %v, want %q", err, want)
	}
}

func TestTheAdviceOfTheLinkerLeftItsMessages(t *testing.T) {
	if m := errStopping.(*service.Error).Message; m != "sealab is restarting" {
		t.Errorf("errStopping: %q", m)
	}
	if m := errNotRecorded.(*service.Error).Message; m != "the Linker cannot record the change" {
		t.Errorf("errNotRecorded: %q", m)
	}
}
