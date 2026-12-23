package linker

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// A realm made from inside a realm belongs to that realm, and a task run in a
// named realm belongs to that realm: docs/realm-contract.md, "A realm's
// maker", gives the rule that these tests hold.

// outerNames is what the host binds into outer: test.A as anthropic, and both of
// the system's services.
const outerNames = `{"anthropic":"` + serviceA + `","` + RealmService + `":"` + RealmService + `","` + TaskService + `":"` + TaskService + `"}`

// tasksIn makes the realm name on the host with bind, runs n tasks in it, and
// returns the realm's id, the tasks' ids and a caller for each task.
func tasksIn(t *testing.T, l *Linker, dir, name, bind string, n int) (string, []string, []caller) {
	t.Helper()
	root := rootCaller(l)
	realm := newNamed(t, root, `{"name":"`+name+`","bind":`+bind+`}`)
	var ids []string
	var callers []caller
	for range n {
		id := spawnIn(t, root, `{"realm":"`+name+`","image":"img"}`)
		ids = append(ids, id)
		callers = append(callers, socketCaller(socketOf(dir, id)))
	}
	return realm, ids, callers
}

// childOf returns the Linker's child of id, or nil.
func childOf(l *Linker, id string) *child {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.realms[id]
}

// endTaskNow ends the task id by itself, as the Runner reports it.
func endTaskNow(t *testing.T, l *Linker, fr *fakeRunner, id string) {
	t.Helper()
	endRun(fr, id, runner.StateExited, ptr(0))
	reconciled(t, l)
	if c := childOf(l, id); c == nil || !c.ended {
		t.Fatalf("the task %s did not end", id)
	}
}

// namesIn returns the member of each entry of the list key of out.
func namesIn(out map[string]any, key, member string) []string {
	var got []string
	list, _ := out[key].([]any)
	for _, e := range list {
		s, _ := e.(map[string]any)[member].(string)
		got = append(got, s)
	}
	return got
}

// Rule 1: a task in outer that makes nest makes outer/nest. It is below outer,
// binds what outer holds, has no limit of its own, and stays when the task
// that made it ends. It goes with outer.
func TestARealmMadeInsideARealmBelongsToThatRealm(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	outer, ids, cs := tasksIn(t, l, dir, "outer", outerNames, 1)

	made := callOK(t, cs[0], realmSvc+"/New", `{"name":"nest","bind":["anthropic"]}`)
	nest, _ := made["id"].(string)
	if made["name"] != "nest" || made["memory_max"] != nil || made["processes_max"] != nil {
		t.Fatalf("New answered %v: the name as the task wrote it, and no limit of its own", made)
	}
	if got := fr.callLog(); !slices.Contains(got, "Make /"+outer+" "+nest) {
		t.Fatalf("the Runner's calls %q: the realm is made below outer", got)
	}
	if got := fr.made(); got[len(got)-1].MemoryMax != 0 || got[len(got)-1].ProcessesMax != 0 {
		t.Fatalf("the Runner made %+v, with a limit of its own", got[len(got)-1])
	}
	if rec := readRecordMap(t, l, nest); rec["parent"] != outer {
		t.Fatalf("the record of nest is %v: its parent is outer", rec)
	}
	// The maker of outer acts on it as outer/nest, and its anthropic leads to
	// the host's own name.
	shown := callOK(t, root, realmSvc+"/Show", `{"realm":"outer/nest"}`)
	if shown["id"] != nest || shown["name"] != "outer/nest" {
		t.Fatalf("the host's Show of outer/nest answered %v", shown)
	}
	if got := namesIn(shown, "services", "to"); !slices.Equal(got, []string{serviceA}) {
		t.Fatalf("the host reads that nest's names lead to %v", got)
	}

	endTaskNow(t, l, fr, ids[0])
	if !exists(dir, nest) || childOf(l, nest) == nil {
		t.Fatal("nest went with the task that made it")
	}
	if got := namesIn(callOK(t, root, realmSvc+"/List", `{}`), "realms", "name"); !slices.Equal(got, []string{"outer", "outer/nest"}) {
		t.Fatalf("the host lists %v", got)
	}
	// A later task of outer finds it by its name.
	later := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"outer","image":"img"}`)))
	if got := callOK(t, later, realmSvc+"/Show", `{"realm":"nest"}`); got["id"] != nest || got["name"] != "nest" {
		t.Fatalf("a later task of outer shows %v", got)
	}

	callOK(t, root, realmSvc+"/Remove", `{"realm":"outer"}`)
	if exists(dir, nest) || childOf(l, nest) != nil {
		t.Fatal("nest stayed when outer was removed")
	}
}

// Rule 2: every task of outer that holds sealab.realm acts on the realms of
// outer, whichever of them made one. A task of a realm that does not hold
// sealab.realm cannot make, see or change one, until a Bind gives it.
func TestEveryTaskOfARealmActsOnTheRealmsOfThatRealm(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	_, _, cs := tasksIn(t, l, dir, "outer", outerNames, 2)
	one, two := cs[0], cs[1]

	nest := newBelow(t, one, `{"name":"nest"}`)
	if got := namesIn(callOK(t, two, realmSvc+"/List", `{}`), "realms", "name"); !slices.Equal(got, []string{"nest"}) {
		t.Fatalf("the second task lists %v", got)
	}
	wantCodeOf(t, mustCall(t, two, "POST", realmSvc+"/New", `{"name":"nest"}`), http.StatusConflict, service.AlreadyExists)
	bound := callOK(t, two, realmSvc+"/Bind", `{"realm":"nest","bind":{"m":"anthropic"}}`)
	if got := namesIn(bound, "services", "to"); !slices.Equal(got, []string{"anthropic"}) {
		t.Fatalf("Bind answered %v: m leads to the task's own anthropic", bound)
	}
	if got := callOK(t, one, realmSvc+"/Show", `{"realm":"`+nest+`"}`); !slices.Equal(namesIn(got, "services", "name"), []string{"m"}) {
		t.Fatalf("the first task reads the Bind of the second as %v", got)
	}
	callOK(t, two, realmSvc+"/Remove", `{"realm":"nest"}`)
	wantCodeOf(t, mustCall(t, one, "POST", realmSvc+"/Show", `{"realm":"nest"}`), http.StatusNotFound, service.NotFound)
	newBelow(t, one, `{"name":"nest"}`)

	// plain holds sealab.task alone, and the host made plain/nest with a
	// task in it.
	_, _, ps := tasksIn(t, l, dir, "plain", `["`+TaskService+`"]`, 1)
	inPlain := ps[0]
	newNamed(t, root, `{"name":"plain/nest","bind":["`+TaskService+`"]}`)
	x := spawnIn(t, root, `{"realm":"plain/nest","image":"img"}`)
	wantCodeOf(t, mustCall(t, inPlain, "POST", realmSvc+"/New", `{"name":"other"}`), http.StatusNotFound, service.NotFound)
	for _, c := range []struct{ path, body string }{
		{taskSvc + "/List", `{"realm":"nest"}`},
		{taskSvc + "/Spawn", `{"realm":"nest","image":"img"}`},
		{taskSvc + "/Show", `{"task":"` + x + `"}`},
		{taskSvc + "/Stop", `{"task":"` + x + `"}`},
	} {
		wantCodeOf(t, mustCall(t, inPlain, "POST", c.path, c.body), http.StatusNotFound, service.NotFound)
	}
	if got := namesIn(callOK(t, inPlain, taskSvc+"/List", `{}`), "tasks", "id"); len(got) != 0 {
		t.Fatalf("a task of plain lists %v", got)
	}
	// A Bind of sealab.realm into plain gives its task the realms of plain
	// at its next call.
	callOK(t, root, realmSvc+"/Bind", `{"realm":"plain","bind":["`+RealmService+`"]}`)
	if got := namesIn(callOK(t, inPlain, taskSvc+"/List", `{}`), "tasks", "id"); !slices.Equal(got, []string{x}) {
		t.Fatalf("after the Bind, the task of plain lists %v", got)
	}
}

// Rule 3: a task run in a named realm belongs to that realm, whoever ran it.
// It holds that realm's names, and does not end with the task that ran it.
// Every task of outer that holds sealab.task acts on it.
func TestATaskRunInANamedRealmBelongsToThatRealm(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	_, ids, cs := tasksIn(t, l, dir, "outer", outerNames, 2)
	one, two := cs[0], cs[1]
	nest := newBelow(t, one, `{"name":"nest","bind":["anthropic","`+TaskService+`"]}`)
	x := spawnIn(t, one, `{"realm":"nest","image":"img","label":"job"}`)
	if rec := readRecordMap(t, l, x); rec["parent"] != nest {
		t.Fatalf("the record of the task is %v: its parent is nest", rec)
	}
	if got := heldNames(t, socketCaller(socketOf(dir, x))); !slices.Equal(got, []string{"anthropic", TaskService}) {
		t.Fatalf("the task in nest holds %v", got)
	}

	endTaskNow(t, l, fr, ids[0])
	if c := childOf(l, x); c == nil || c.ended || slices.Contains(fr.stopped(), x) {
		t.Fatal("the task in nest ended with the task that ran it")
	}

	tasks := callOK(t, two, taskSvc+"/List", `{}`)
	if got := namesIn(tasks, "tasks", "id"); !slices.Equal(got, []string{x}) {
		t.Fatalf("the second task lists %v", tasks)
	}
	if got := namesIn(tasks, "tasks", "realm"); !slices.Equal(got, []string{"nest"}) {
		t.Fatalf("the second task reads the realm of the task as %v", got)
	}
	if got := callOK(t, two, taskSvc+"/Show", `{"realm":"nest","task":"job"}`); got["id"] != x {
		t.Fatalf("Show by the label in nest answered %v", got)
	}
	if got := callOK(t, two, taskSvc+"/Wait", `{"task":"`+x+`"}`); got["state"] != runner.StateRunning {
		t.Fatalf("Wait answered %v", got)
	}
	out := mustCall(t, two, "POST", taskSvc+"/Output", `{"task":"`+x+`"}`)
	if out.status != http.StatusOK || !strings.Contains(string(out.body), " /"+childOf(l, nest).parent.id+"/"+nest+" ") {
		t.Fatalf("Output answered %d %s: the Runner reads it in the scope of nest", out.status, out.body)
	}
	if got := callOK(t, two, taskSvc+"/Stop", `{"task":"`+x+`"}`); got["done"] != true {
		t.Fatalf("Stop answered %v", got)
	}
	reconciled(t, l)
	callOK(t, two, taskSvc+"/Remove", `{"realm":"nest","task":"job"}`)
	if childOf(l, x) != nil || listed(fr, x) {
		t.Fatal("the removed task stayed")
	}

	// A realm below nest is the realms of outer too, and so are its tasks.
	newBelow(t, two, `{"name":"nest/deeper","bind":["`+TaskService+`"]}`)
	y := spawnIn(t, two, `{"realm":"nest/deeper","image":"img"}`)
	if got := callOK(t, one2(t, l, dir), taskSvc+"/Show", `{"task":"`+y+`"}`); got["realm"] != "nest/deeper" {
		t.Fatalf("a later task of outer reads the task in nest/deeper as %v", got)
	}
	if got := callOK(t, root, taskSvc+"/Show", `{"task":"`+y+`"}`); got["realm"] != "outer/nest/deeper" {
		t.Fatalf("the host reads the task in outer/nest/deeper as %v", got)
	}
	callOK(t, two, taskSvc+"/Stop", `{"task":"`+y+`"}`)
}

// one2 runs a new task in outer, from the host, and returns its caller.
func one2(t *testing.T, l *Linker, dir string) caller {
	t.Helper()
	return socketCaller(socketOf(dir, spawnIn(t, rootCaller(l), `{"realm":"outer","image":"img"}`)))
}

// Rule 4: a task run with no realm from inside a task is below that task,
// holds its names, and ends when it ends.
func TestATaskRunWithNoRealmIsBelowItsRunnerAndEndsWithIt(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	_, ids, cs := tasksIn(t, l, dir, "outer", outerNames, 1)
	y := spawnIn(t, cs[0], `{"image":"img"}`)
	if rec := readRecordMap(t, l, y); rec["parent"] != ids[0] {
		t.Fatalf("the record of the task is %v: its parent is the task that ran it", rec)
	}
	if got := heldNames(t, socketCaller(socketOf(dir, y))); !slices.Equal(got, []string{"anthropic", RealmService, TaskService}) {
		t.Fatalf("the task holds %v", got)
	}
	endTaskNow(t, l, fr, ids[0])
	if c := childOf(l, y); c == nil || !c.ended {
		t.Fatal("the task did not end with the task that ran it")
	}
}

// Rule 5: two tasks that the host ran in outer do not see each other, nor
// each other's tasks. What they share is the realms below outer and the tasks
// in those.
func TestTasksDirectlyInOneRealmDoNotSeeEachOther(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	_, ids, cs := tasksIn(t, l, dir, "outer", outerNames, 2)
	a, b := cs[0], cs[1]
	bsOwn := spawnIn(t, b, `{"image":"img","label":"mine"}`)
	for _, id := range []string{ids[1], bsOwn} {
		for _, path := range []string{"/Show", "/Wait", "/Output", "/Stop", "/Remove"} {
			got := mustCall(t, a, "POST", taskSvc+path, `{"task":"`+id+`"}`)
			missing := mustCall(t, a, "POST", taskSvc+path, `{"task":"zz000000"}`)
			wantCodeOf(t, got, http.StatusNotFound, service.NotFound)
			wantAlike(t, got, missing)
		}
	}
	wantCodeOf(t, mustCall(t, a, "POST", taskSvc+"/Show", `{"task":"mine"}`), http.StatusNotFound, service.NotFound)
	if got := namesIn(callOK(t, a, taskSvc+"/List", `{}`), "tasks", "id"); len(got) != 0 {
		t.Fatalf("a task of outer lists %v", got)
	}
	newBelow(t, a, `{"name":"shared","bind":["`+TaskService+`"]}`)
	z := spawnIn(t, a, `{"realm":"shared","image":"img"}`)
	if got := namesIn(callOK(t, b, taskSvc+"/List", `{}`), "tasks", "id"); !slices.Equal(got, []string{bsOwn, z}) && !slices.Equal(got, []string{z, bsOwn}) {
		t.Fatalf("the other task of outer lists %v, want its own and the task in shared", got)
	}
}

// What rule 2 gives, and nothing more: a task of outer binds no name that
// outer does not hold, acts neither on outer nor on a realm beside it, and
// learns no id above its own realm and no name of the host that outer holds
// under another name.
func TestATaskOfARealmGainsNothingAboveOrBesideIt(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	outer, _, cs := tasksIn(t, l, dir, "outer", outerNames, 1)
	c := cs[0]
	side := newNamed(t, root, `{"name":"side","bind":["`+TaskService+`"]}`)
	sideTask := spawnIn(t, root, `{"realm":"side","image":"img"}`)
	newNamed(t, root, `{"name":"side/nest"}`)

	var bodies []string
	keep := func(a answer) answer { bodies = append(bodies, string(a.body)); return a }
	made := keep(mustCall(t, c, "POST", realmSvc+"/New", `{"name":"nest","bind":["anthropic","`+TaskService+`"],"images":{"img":"img"}}`))
	if made.status != http.StatusOK {
		t.Fatalf("New answered %d %s", made.status, made.body)
	}
	// A name that outer does not hold, under its own name or another.
	for _, body := range []string{
		`{"name":"x","bind":["` + serviceA + `"]}`,
		`{"name":"x","bind":{"m":"` + serviceA + `"}}`,
	} {
		wantIdentical(t, mustCall(t, c, "POST", realmSvc+"/New", body), mustCall(t, c, "POST", realmSvc+"/New", `{"name":"x","bind":["no.such"]}`))
	}
	wantIdentical(t, mustCall(t, c, "POST", realmSvc+"/Bind", `{"realm":"nest","bind":["`+serviceA+`"]}`), mustCall(t, c, "POST", realmSvc+"/Bind", `{"realm":"nest","bind":["no.such"]}`))
	// Neither outer nor a realm beside it, by name or by id.
	for _, ref := range []string{"outer", outer, "side", side, "side/nest"} {
		for _, call := range []struct{ path, body string }{
			{realmSvc + "/Show", `{"realm":"` + ref + `"}`},
			{realmSvc + "/Bind", `{"realm":"` + ref + `","bind":["anthropic"]}`},
			{realmSvc + "/Remove", `{"realm":"` + ref + `"}`},
			{taskSvc + "/List", `{"realm":"` + ref + `"}`},
			{taskSvc + "/Spawn", `{"realm":"` + ref + `","image":"img"}`},
		} {
			got := mustCall(t, c, "POST", call.path, call.body)
			missing := mustCall(t, c, "POST", call.path, strings.Replace(call.body, `"`+ref+`"`, `"nosuch"`, 1))
			wantCodeOf(t, got, http.StatusNotFound, service.NotFound)
			wantAlike(t, got, missing)
		}
	}
	wantCodeOf(t, mustCall(t, c, "POST", taskSvc+"/Show", `{"task":"`+sideTask+`"}`), http.StatusNotFound, service.NotFound)
	wantCodeOf(t, mustCall(t, c, "POST", realmSvc+"/New", `{"name":"outer/x"}`), http.StatusNotFound, service.NotFound)
	if childOf(l, outer) == nil || childOf(l, side) == nil {
		t.Fatal("a task of outer removed a realm above or beside it")
	}

	// What it reads names no id above its realm, and no name of the host
	// that outer holds as anthropic.
	x := spawnIn(t, c, `{"realm":"nest","image":"img"}`)
	keep(mustCall(t, c, "POST", realmSvc+"/Show", `{"realm":"nest"}`))
	keep(mustCall(t, c, "POST", realmSvc+"/List", `{}`))
	keep(mustCall(t, c, "POST", realmSvc+"/Show", `{}`))
	keep(mustCall(t, c, "POST", taskSvc+"/List", `{}`))
	keep(mustCall(t, c, "POST", taskSvc+"/Show", `{"task":"`+x+`"}`))
	keep(mustCall(t, c, "POST", taskSvc+"/Wait", `{"task":"`+x+`"}`))
	keep(mustCall(t, socketCaller(socketOf(dir, x)), "GET", "/", ""))
	for _, b := range bodies {
		for _, above := range []string{outer, side, serviceA} {
			if strings.Contains(b, above) {
				t.Errorf("an answer to a task of outer names %s: %s", above, b)
			}
		}
	}
}

// The rule on depth: a realm that a task makes is one level below the realm
// that the task is in, however deep the task is below that realm.
func TestTheRuleOnDepthReadsTheRealmThatATaskIsIn(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	// A task at depth 15 in a realm at depth 14: the realm that it makes is
	// at depth 15, and its tasks would be at the greatest depth.
	at15 := socketCaller(socketOf(dir, deepTask(t, l, dir, runner.MaxDepth-1)))
	deep := newBelow(t, at15, `{"name":"deep","bind":["`+TaskService+`"]}`)
	if d := childOf(l, deep).path.Depth(); d != runner.MaxDepth-1 {
		t.Fatalf("the realm is at depth %d", d)
	}
	if got := heldNames(t, socketCaller(socketOf(dir, spawnIn(t, at15, `{"realm":"deep","image":"img"}`)))); !slices.Equal(got, []string{TaskService}) {
		t.Fatalf("a task at the greatest depth holds %v", got)
	}

	// A task at depth 15 that a chain of tasks ran with no realm, in a realm
	// at depth 1, makes a realm at depth 2 that holds both services.
	_, _, cs := tasksIn(t, l, dir, "shallow", outerNames, 1)
	c := cs[0]
	for d := 2; d < runner.MaxDepth-1; d++ {
		c = socketCaller(socketOf(dir, spawnIn(t, c, `{"image":"img"}`)))
	}
	low := newBelow(t, c, `{"name":"low","bind":`+spawning+`}`)
	if d := childOf(l, low).path.Depth(); d != 2 {
		t.Fatalf("the realm is at depth %d, want 2", d)
	}
	if got := heldNames(t, socketCaller(socketOf(dir, spawnIn(t, c, `{"realm":"low","image":"img"}`)))); !slices.Equal(got, []string{RealmService, TaskService}) {
		t.Fatalf("a task in low holds %v", got)
	}
	// Its task with no realm is at the greatest depth, and that task runs
	// none with no realm. It makes a realm at depth 2 and runs a task in it.
	c = socketCaller(socketOf(dir, spawnIn(t, c, `{"image":"img"}`)))
	wantCodeOf(t, mustCall(t, c, "POST", taskSvc+"/Spawn", `{"image":"img"}`), http.StatusBadRequest, service.InvalidArgument)
	newBelow(t, c, `{"name":"last","bind":`+spawning+`}`)
	spawnIn(t, c, `{"realm":"last","image":"img"}`)
}

// Records and restore: a realm that a task made restores below the realm
// above it after the task ended and the Linker restarted, with the task run
// in it. A realm whose record names a task as its parent is held.
func TestARealmMadeInsideSurvivesItsMakersEndAndARestart(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, quickRetries)
	outer, ids, cs := tasksIn(t, l1, dir, "outer", outerNames, 1)
	nest := newBelow(t, cs[0], `{"name":"nest","bind":["anthropic","`+TaskService+`"]}`)
	x := spawnIn(t, cs[0], `{"realm":"nest","image":"img","label":"job"}`)
	endTaskNow(t, l1, fr, ids[0])

	// A record of the form before this rule: a realm below a task.
	old := "o1000000"
	taskPath := childOf(l1, ids[0]).path
	if err := fr.Make(t.Context(), taskPath, runner.MakeInput{ID: old, Label: ptr("old")}); err != nil {
		t.Fatal(err)
	}
	if err := l1.writeRecord(record{ID: old, Parent: ids[0], Name: "old", IsRealm: true, Services: boundNames{}}); err != nil {
		t.Fatal(err)
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}

	l2 := relink(t, fr, l1, quickRetries)
	root := rootCaller(l2)
	if c := childOf(l2, nest); c == nil || c.parent == nil || c.parent.id != outer {
		t.Fatalf("nest restored as %+v, want below outer", c)
	}
	if got := namesIn(callOK(t, root, realmSvc+"/List", `{}`), "realms", "name"); !slices.Equal(got, []string{"outer", "outer/nest"}) {
		t.Fatalf("after the restart the host lists %v", got)
	}
	if c := childOf(l2, x); c == nil || c.ended {
		t.Fatal("the task in nest did not restore live")
	}
	later := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"outer","image":"img"}`)))
	if got := callOK(t, later, taskSvc+"/Show", `{"realm":"nest","task":"job"}`); got["id"] != x {
		t.Fatalf("a task of outer after the restart shows %v", got)
	}
	if childOf(l2, old) != nil {
		t.Fatal("a realm below a task restored")
	}
	l2.cascade.Wait()
	wantKept(t, fr, l2, old)
	if !listed(fr, old) {
		t.Fatal("the Runner no longer holds the realm below a task, which is held")
	}
}

// A label with no realm names a task that the caller ran with no realm named;
// a label in a realm of outer needs that realm; an id names one task on the
// whole host, to everyone who can see it.
func TestALabelWithNoRealmNamesATaskThatTheCallerRan(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	_, _, cs := tasksIn(t, l, dir, "outer", outerNames, 2)
	one, two := cs[0], cs[1]
	own := spawnIn(t, one, `{"image":"img","label":"job"}`)
	newBelow(t, one, `{"name":"nest","bind":["`+TaskService+`"]}`)
	inNest := spawnIn(t, one, `{"realm":"nest","image":"img","label":"job"}`)

	if got := callOK(t, one, taskSvc+"/Show", `{"task":"job"}`); got["id"] != own {
		t.Fatalf("the label with no realm names %v", got)
	}
	if got := callOK(t, one, taskSvc+"/Show", `{"realm":"nest","task":"job"}`); got["id"] != inNest {
		t.Fatalf("the label in nest names %v", got)
	}
	wantCodeOf(t, mustCall(t, two, "POST", taskSvc+"/Show", `{"task":"job"}`), http.StatusNotFound, service.NotFound)
	if got := callOK(t, two, taskSvc+"/Show", `{"task":"`+inNest+`"}`); got["id"] != inNest {
		t.Fatalf("the id names %v to the other task of outer", got)
	}
	if got := callOK(t, root, taskSvc+"/Show", `{"task":"`+inNest+`"}`); got["id"] != inNest {
		t.Fatalf("the id names %v to the host", got)
	}
}

// A task that makes a realm directly below its own realm cannot give it the
// id of a realm below its own, even one that another task there made, so that
// an id names one realm to all of them.
func TestANameInsideARealmIsNeverTheIDOfOneOfItsRealms(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	_, _, cs := tasksIn(t, l, dir, "outer", outerNames, 2)
	id := letterID(t, cs[0], "n")
	wantCodeOf(t, mustCall(t, cs[1], "POST", realmSvc+"/New", `{"name":"`+id+`"}`), http.StatusBadRequest, service.InvalidArgument)
	if got := callOK(t, cs[1], realmSvc+"/Show", `{"realm":"`+id+`"}`); got["id"] != id {
		t.Fatalf("the id names %v", got)
	}
}

// The cap counts a realm that a task made until it is removed, and no longer
// only until the task that made it ends.
func TestARealmMadeInsideCountsTowardTheCapUntilItIsRemoved(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) { c.MaxRealms = 4 })
	root := rootCaller(l)
	_, ids, cs := tasksIn(t, l, dir, "outer", outerNames, 1)
	newBelow(t, cs[0], `{"name":"nest"}`)
	endTaskNow(t, l, fr, ids[0])
	// outer and nest are live; the ended task does not count.
	two := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"outer","image":"img"}`)))
	newBelow(t, two, `{"name":"more"}`)
	wantCodeOf(t, mustCall(t, two, "POST", realmSvc+"/New", `{"name":"over"}`), http.StatusServiceUnavailable, service.Unavailable)
	callOK(t, two, realmSvc+"/Remove", `{"realm":"nest"}`)
	newBelow(t, two, `{"name":"over"}`)
}
