package linker

import (
	"net/http"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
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
	refuse(realmSvc+"/Bind", `{"realm":"a","bind":{"x":"test.B"}}`, http.StatusBadRequest, service.InvalidArgument, "the task b1000000 (label one) runs in the realm a: only a change that adds names, attributes, images, networks, devices or allowances, or that leads a word to the same source or a path of the island to the same text, is taken while a task runs")
	refuse(realmSvc+"/Bind", `{"realm":"a"}`, http.StatusBadRequest, service.InvalidArgument, "bind gives no name, attribute, image, network, device, allowance, volume, variable, working directory or limit, and no exact")
	refuse(taskSvc+"/Remove", `{"task":"one","realm":"a"}`, http.StatusBadRequest, service.InvalidArgument, "task one has not ended")
}

func TestTheAdviceOfTheLinkerLeftItsMessages(t *testing.T) {
	if m := errStopping.(*service.Error).Message; m != "sealab is restarting" {
		t.Errorf("errStopping: %q", m)
	}
	if m := errNotRecorded.(*service.Error).Message; m != "the Linker cannot record the change" {
		t.Errorf("errNotRecorded: %q", m)
	}
}
