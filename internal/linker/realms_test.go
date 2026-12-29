package linker

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// The host holds test.A and both services. The realm that it makes holds
// anthropic and sealab.task.
const madeNames = `{"name":"team-work","bind":{"/anthropic":"/` + serviceA + `","/` + TaskService + `":"/` + TaskService + `"},"memory_max":268435456,"processes_max":128}`

func TestNewMakesARealmWithNoTaskAndNoSocket(t *testing.T) {
	fr := newFakeRunner()
	var log lockedBuffer
	l, dir := newTestLinker(t, fr, logTo(&log))
	id := newNamed(t, rootCaller(l), madeNames)

	want := []runner.MakeInput{{ID: id, Label: ptr("team-work"), MemoryMax: 268435456, ProcessesMax: 128}}
	if got := fr.made(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the Runner made %+v, want %+v", got, want)
	}
	if got := fr.callLog(); !slices.Equal(got, []string{"List /", "Make / " + id}) {
		t.Fatalf("the Runner's calls %q", got)
	}
	// The directory reserves the id, and holds no socket: no process is in
	// the realm to call one.
	if got := entries(t, filepath.Join(dir, id)); len(got) != 0 {
		t.Fatalf("the realm's directory holds %v", got)
	}
	data, err := os.ReadFile(recordFile(l, id))
	if err != nil {
		t.Fatal(err)
	}
	var rec map[string]any
	json.Unmarshal(data, &rec)
	bareRecord(t, rec)
	wantRec := map[string]any{
		"id": id, "parent": RootRealm, "name": "team-work", "no_run": true,
		"services":   map[string]any{"anthropic": serviceA, sysTask: sysTask},
		"memory_max": float64(268435456), "processes_max": float64(128),
		"images": map[string]any{"img": "@root:img"},
	}
	if !reflect.DeepEqual(rec, wantRec) {
		t.Fatalf("the record is %s, want %v", data, wantRec)
	}
	lines := linesOf(t, &log, "realm made", id)
	if len(lines) != 1 || lines[0]["name"] != "team-work" || lines[0]["parent"] != RootRealm {
		t.Fatalf("the log lines of the make: %v", lines)
	}
}

func TestATaskHoldsEveryNameOfItsRealmUnderTheSameName(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) { c.Services = namesTable() })
	root := rootCaller(l)
	h := newNamed(t, root, madeNames)
	id := spawnIn(t, root, `{"realm":"team-work","image":"img","args":["x"],"label":"t1"}`)

	if got := fr.callLog(); got[len(got)-1] != "Start /"+h+" "+id {
		t.Fatalf("the Runner's calls %q: the task starts below its realm", got)
	}
	c := socketCaller(socketOf(dir, id))
	if got := heldNames(t, c); !slices.Equal(got, []string{"anthropic", sysTask}) {
		t.Fatalf("the task lists %v", got)
	}
	if got := pathSeen(t, mustCall(t, c, "POST", "/anthropic/Call", `{}`)); got != "/"+serviceA+"/Call" {
		t.Fatalf("the task's anthropic reached %s", got)
	}
	wantCodeOf(t, mustCall(t, c, "POST", "/"+serviceA+"/Call", `{}`), http.StatusNotFound, service.NotFound)

	rec := readRecordMap(t, l, id)
	if rec["parent"] != h || rec["inherits"] != true || rec["label"] != "t1" || rec["image"] != "localhost/img" {
		t.Fatalf("the task's record %v", rec)
	}

	// The maker reads each name of the realm, its protocol, and the
	// maker's own name that it leads to.
	shown := callOK(t, root, realmSvc+"/Show", `{"realm":"team-work"}`)
	wantNames := []any{
		map[string]any{"name": "anthropic", "protocol": proto, "to": serviceA, "given": serviceA},
		map[string]any{"name": sysTask, "protocol": TaskProtocol, "to": sysTask, "given": sysTask},
	}
	if !reflect.DeepEqual(shown["services"], wantNames) || shown["memory_max"] != float64(268435456) {
		t.Fatalf("Show answered %v", shown)
	}
	if tasks, _ := shown["tasks"].([]any); len(tasks) != 1 || tasks[0].(map[string]any)["label"] != "t1" {
		t.Fatalf("Show gives the tasks %v", shown["tasks"])
	}
	// The task reads itself.
	self := callOK(t, root, realmSvc+"/Show", `{}`)
	if self["name"] != nil || self["task"] != nil {
		t.Fatalf("the host's own Show says %v", self)
	}
}

func TestATasksEndDoesNotEndItsRealm(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	h := newNamed(t, root, `{"name":"a"}`)
	tk := spawnIn(t, root, `{"realm":"a","image":"img"}`)
	endRun(fr, tk, "exited", ptr(0))
	reconciled(t, l)
	if !exists(dir, h) {
		t.Fatal("the realm went with its task's end")
	}
	spawnIn(t, root, `{"realm":"a","image":"img"}`)
	list := callOK(t, root, realmSvc+"/List", `{}`)
	realms := list["realms"].([]any)
	if len(realms) != 1 || realms[0].(map[string]any)["tasks_running"] != float64(1) || realms[0].(map[string]any)["tasks_ended"] != float64(1) {
		t.Fatalf("List answered %v", list)
	}
}

func TestARealmCountsTowardTheCap(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, func(c *Config) { c.MaxRealms = 2 })
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a"}`)
	spawnIn(t, root, `{"realm":"a","image":"img"}`)
	r := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"b"}`)
	wantCodeOf(t, r, http.StatusServiceUnavailable, service.Unavailable)
	if !strings.Contains(string(r.body), "2 live realms and tasks") {
		t.Fatalf("the refusal %s does not name the cap and its value", r.body)
	}
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"a","image":"img"}`), http.StatusServiceUnavailable, service.Unavailable)
}

// deepTask returns a task at depth d, at least 2 and below the greatest
// depth, that holds both of the system's services, in a realm at depth d-1.
// Each realm of the chain is below the one before it, and a task in the one
// before made it.
func deepTask(t *testing.T, l *Linker, dir string, d int) string {
	t.Helper()
	id := startTask(t, rootCaller(l), spawning)
	for depth := 2; depth < d; depth++ {
		id = startTaskBelow(t, socketCaller(socketOf(dir, id)), spawning)
	}
	l.mu.Lock()
	got := l.realms[id].path.Depth()
	l.mu.Unlock()
	if got != d {
		t.Fatalf("the task is at depth %d, want %d", got, d)
	}
	return id
}

// The rule on depth, at its limit: a realm whose tasks are at the greatest
// depth holds any service name, and each call that would put a realm or a task
// below that depth is refused.
func TestTheRuleOnDepthHoldsAtTheLimit(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	refused := func(c caller, path, body, want string) {
		t.Helper()
		a := mustCall(t, c, "POST", path, body)
		wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
		wantMessage(t, a, want)
	}
	max := strconv.Itoa(runner.MaxDepth)
	realmTooDeep := "the realm would be " + max + " levels below the root and its tasks " + strconv.Itoa(runner.MaxDepth+1) + ", and the greatest depth is " + max
	taskTooDeep := "the task would be " + strconv.Itoa(runner.MaxDepth+1) + " levels below the root, and the greatest depth is " + max
	// A task at depth 15, in a realm at depth 14.
	at15 := socketCaller(socketOf(dir, deepTask(t, l, dir, runner.MaxDepth-1)))
	// The tasks of a realm at depth 15 are at depth 16. Such a realm is made
	// with both services, or is bound to them later.
	newBelow(t, at15, `{"name":"deep","bind":`+spawning+`}`)
	newBelow(t, at15, `{"name":"later"}`)
	callOK(t, at15, realmSvc+"/Bind", `{"realm":"later","bind":`+spawning+`}`)
	lastSocket := socketOf(dir, spawnIn(t, at15, `{"realm":"later","image":"img"}`))
	last := socketCaller(lastSocket)
	if got := heldNames(t, last); !slices.Equal(got, []string{sysRealm, sysTask}) {
		t.Fatalf("the task at the greatest depth holds %v", got)
	}
	// A task at depth 15 runs a task with no realm, which holds its names.
	spawnIn(t, at15, `{"image":"img"}`)
	// A task at the greatest depth holds the services and can use neither to
	// go deeper.
	refused(last, realmSvc+"/New", `{"name":"x"}`, realmTooDeep)
	refused(last, taskSvc+"/Spawn", `{"image":"img"}`, taskTooDeep)
	resp := runCall(t, lastSocket, strings.NewReader(`{"image":"img"}`+"\n"))
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	ran := answer{status: resp.StatusCode, body: body}
	wantCodeOf(t, ran, http.StatusBadRequest, service.InvalidArgument)
	wantMessage(t, ran, taskTooDeep)
	// No realm is below one at depth 15, for a task or for the host.
	refused(at15, realmSvc+"/New", `{"name":"deep/x"}`, realmTooDeep)
	name := "h"
	newNamed(t, rootCaller(l), `{"name":"h","bind":`+spawning+`}`)
	for range runner.MaxDepth - 2 {
		name += "/r"
		newNamed(t, rootCaller(l), `{"name":"`+name+`","bind":`+spawning+`}`)
	}
	refused(rootCaller(l), realmSvc+"/New", `{"name":"`+name+`/x"}`, realmTooDeep)
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.realms {
		if d := c.path.Depth(); d > runner.MaxDepth {
			t.Fatalf("%s is at depth %d", c.id, d)
		}
	}
}

// No realm and no task reaches a name that its chain of makers does not hold,
// or a service of the Runner.
func TestARealmReachesNothingThatItsSourceDoesNotHold(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	a := startTask(t, root, `["/`+RealmService+`","/`+TaskService+`","/`+serviceA+`"]`)
	ca := socketCaller(socketOf(dir, a))

	for _, c := range []struct {
		who  caller
		bind string
	}{
		{root, `["/` + runner.WriteService + `"]`},
		{root, `{"/w":"/` + runner.ReadService + `"}`},
		{ca, `{"/r":"/` + runner.ReadService + `"}`},
		{ca, `["/test.B"]`},
	} {
		got := mustCall(t, c.who, "POST", realmSvc+"/New", `{"name":"x","bind":`+c.bind+`}`)
		missing := mustCall(t, c.who, "POST", realmSvc+"/New", `{"name":"x","bind":["/no.such.Service"]}`)
		wantCodeOf(t, got, http.StatusNotFound, service.NotFound)
		wantIdentical(t, got, missing)
	}
	// The spelling of a path gives and takes nothing: a path that reads as
	// the Runner's leads to the service that it is bound to.
	for i, bind := range []string{`{"/` + runner.WriteService + `":"/` + serviceA + `"}`, `{"/x":"/` + RealmService + `"}`} {
		newNamed(t, root, fmt.Sprintf(`{"name":"x%d","bind":%s}`, i, bind))
	}
	spelled := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"x0","image":"img"}`)))
	if got := pathSeen(t, mustCall(t, spelled, "POST", "/"+runner.WriteService+"/Start", `{}`)); got != "/"+serviceA+"/Start" {
		t.Fatalf("the path that is spelled as the Runner's reached %s", got)
	}
	n := len(fr.made())
	newBelow(t, ca, `{"name":"h","bind":{"/m":"/`+serviceA+`","/`+TaskService+`":"/`+TaskService+`"}}`)
	c := socketCaller(socketOf(dir, spawnIn(t, ca, `{"realm":"h","image":"img"}`)))
	if got := heldNames(t, c); !slices.Equal(got, []string{"m", sysTask}) {
		t.Fatalf("the task lists %v", got)
	}
	for _, path := range []string{"/" + runner.WriteService + "/Start", "/" + runner.ReadService + "/List", "/" + serviceA + "/Call", "/anthropic/Call", realmSvc + "/New"} {
		wantCodeOf(t, mustCall(t, c, "POST", path, `{}`), http.StatusNotFound, service.NotFound)
	}
	if got := pathSeen(t, mustCall(t, c, "POST", "/m/Call", `{}`)); got != "/"+serviceA+"/Call" {
		t.Fatalf("the task's m reached %s", got)
	}
	// A realm below another binds only names of the realm above it.
	wantCodeOf(t, mustCall(t, ca, "POST", realmSvc+"/New", `{"name":"h/k","bind":["/`+serviceA+`"]}`), http.StatusNotFound, service.NotFound)
	newBelow(t, ca, `{"name":"h/k","bind":{"/mm":"/m"}}`)
	if got := len(fr.made()); got != n+2 {
		t.Fatalf("the Runner made %d realms, want %d", got, n+2)
	}
}

// After a restart of the Linker, a realm is live again with its names, its
// tasks are below it, and a task runs in it. Neither the restore nor the
// search for tasks with no record ends it.
func TestARestartRestoresARealmAndItsTasks(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, func(c *Config) { c.Services = namesTable() })
	root1 := rootCaller(l1)
	h := newNamed(t, root1, madeNames)
	newNamed(t, root1, `{"name":"team-work/below","bind":["/anthropic"]}`)
	t1 := spawnIn(t, root1, `{"realm":"team-work","image":"img","label":"one"}`)
	before := callOK(t, root1, realmSvc+"/Show", `{"realm":"team-work"}`)
	beforeList := callOK(t, root1, realmSvc+"/List", `{}`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}

	var log lockedBuffer
	l2 := relink(t, fr, l1, func(c *Config) { c.Services = namesTable(); logTo(&log)(c) })
	root := rootCaller(l2)
	l2.cascade.Wait()
	if got := fr.stopped(); len(got) != 0 {
		t.Fatalf("the restore stopped %v", got)
	}
	if got := callOK(t, root, realmSvc+"/Show", `{"realm":"team-work"}`); !reflect.DeepEqual(got, before) {
		t.Fatalf("after the restart the realm shows %v, want %v", got, before)
	}
	if got := callOK(t, root, realmSvc+"/List", `{}`); !reflect.DeepEqual(got, beforeList) {
		t.Fatalf("after the restart the realms are %v, want %v", got, beforeList)
	}
	if got := pathSeen(t, mustCall(t, socketCaller(socketOf(dir, t1)), "POST", "/anthropic/Call", `{}`)); got != "/"+serviceA+"/Call" {
		t.Fatalf("the restored task's anthropic reached %s", got)
	}
	if shown := callOK(t, root, taskSvc+"/Show", `{"realm":"team-work","task":"one"}`); shown["id"] != t1 {
		t.Fatalf("the label of the restored task shows %v", shown)
	}
	if lines := linesOf(t, &log, "realm restored", h); len(lines) != 1 || lines[0]["name"] != "team-work" {
		t.Fatalf("the lines of the restore of %s: %v", h, lines)
	}
	t2 := spawnIn(t, root, `{"realm":"team-work","image":"img"}`)
	if err := l2.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{h, t1, t2} {
		if !exists(dir, id) {
			t.Errorf("%s closed", id)
		}
	}
	callOK(t, root, realmSvc+"/Remove", `{"realm":"team-work"}`)
	if got := fr.stopped(); !slices.Equal(got, []string{h}) {
		t.Fatalf("the Runner stopped %v", got)
	}
}

// A record and the Runner must agree on whether it is a realm or a task. One
// on which they differ goes, at a restore and at a reconcile, and so does a
// realm that the Runner no longer holds and does not make again.
func TestARecordAndTheRunnerThatDisagreeOnTheKindGo(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, quickRetries)
	root := rootCaller(l1)
	asTask := newNamed(t, root, `{"name":"a"}`)
	gone := newNamed(t, root, `{"name":"b"}`)
	newNamed(t, root, `{"name":"c"}`)
	asOpen := spawnIn(t, root, `{"realm":"c","image":"img"}`)
	kept := newNamed(t, root, `{"name":"d"}`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	endRun(fr, asTask, "running", nil)
	endRun(fr, asOpen, runner.StateOpen, nil)
	fr.lose(gone)

	l2 := relink(t, fr, l1, quickRetries)
	for _, id := range []string{asTask, gone, asOpen} {
		waitClosed(t, dir, id)
	}
	if !exists(dir, kept) {
		t.Fatal("a realm that the Runner lists as open went")
	}
	endRun(fr, kept, "exited", nil)
	if err := l2.reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, dir, kept)
}

// Each example of sealab.realm and sealab.task is a call that works: its input,
// sent in the order of a realm's life, succeeds, and the answer fits the
// endpoint's output schema. An id in an example names the task or the realm
// whose id an earlier example's output gives.
func TestEveryExampleOfTheSystemsServicesIsACallThatWorks(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) {
		c.Services = hostOf(map[string]http.Handler{
			"team.anthropic": stating("team.anthropic", "anthropic.com/messages/v1"),
			"team.search":    answering("team.search"),
		})
	})
	root := rootCaller(l)
	examples := map[string][]servicetest.Example{}
	for _, svc := range []string{RealmService, TaskService} {
		for _, e := range servicetest.Check(t, bareDescriptions(t, l.Root()), keyShown(svc)).Endpoints {
			examples[svc+"/"+e.Name] = e.Examples
		}
	}
	// ids maps an id of an example's output to the id that the same call
	// gave here.
	ids := map[string]string{}
	sent := map[string]int{}
	send := func(c caller, endpoint string, i int) {
		t.Helper()
		x := examples[endpoint]
		if i >= len(x) {
			t.Fatalf("%s has no example %d", endpoint, i)
		}
		in := string(x[i].Input)
		for from, to := range ids {
			in = strings.ReplaceAll(in, from, to)
		}
		a := mustCall(t, c, "POST", "/"+endpoint, in)
		if a.status != http.StatusOK {
			t.Fatalf("%s, example %d, %s: answer %d %s", endpoint, i, in, a.status, a.body)
		}
		svc, name, _ := strings.Cut(endpoint, "/")
		servicetest.Output(t, l.Root(), svc, name, a.body)
		type names struct {
			ID       string
			Services []struct{ Name, Protocol string }
		}
		var want, got names
		json.Unmarshal(x[i].Output, &want)
		json.Unmarshal(a.body, &got)
		// An example shows for each name the protocol that the answer gives,
		// and none where the answer gives none.
		for _, n := range want.Services {
			found := false
			for _, g := range got.Services {
				if g.Name == n.Name {
					found = true
					if g.Protocol != n.Protocol {
						t.Errorf("%s, example %d: the example shows the protocol %q for %s, and the answer gives %q", endpoint, i, n.Protocol, n.Name, g.Protocol)
					}
				}
			}
			if !found {
				t.Errorf("%s, example %d: the example shows the name %s, and the answer has none", endpoint, i, n.Name)
			}
		}
		if want.ID != "" && got.ID != "" {
			ids[want.ID] = got.ID
		}
		sent[endpoint]++
	}
	realm, task := RealmService, TaskService
	giveRoot(t, root, `"images":{"client":"localhost/client:dev","tools":"localhost/tools:dev"}`)
	send(root, realm+"/New", 0)
	send(root, realm+"/New", 1)
	send(root, realm+"/List", 0)
	send(root, realm+"/Show", 0)
	send(root, realm+"/Explain", 0)
	send(root, realm+"/Explain", 1)
	send(root, realm+"/Bind", 0)
	send(root, task+"/Spawn", 0)
	send(root, task+"/List", 0)
	send(root, task+"/Show", 0)
	send(root, task+"/NewDaemon", 0)
	send(root, task+"/ListDaemons", 0)
	send(root, task+"/ShowDaemon", 0)
	send(root, task+"/StopDaemon", 0)
	send(root, task+"/StartDaemon", 0)
	send(root, task+"/RemoveDaemon", 0)
	// A task asks about its own realm and runs a task below itself: its
	// realm must hold the two services that it calls.
	callOK(t, root, realmSvc+"/Bind", `{"realm":"daftpunk","bind":["/`+RealmService+`"]}`)
	build := socketCaller(socketOf(dir, ids["p07dq4ze"]))
	send(build, realm+"/Show", 1)
	send(build, task+"/Spawn", 1)
	// Wait answers at once for a task that ended.
	endRun(fr, ids["p07dq4ze"], "exited", ptr(0))
	reconciled(t, l)
	send(root, task+"/Wait", 0)
	send(root, task+"/Stop", 0)
	send(root, task+"/Remove", 0)
	send(root, realm+"/Bind", 1)
	send(root, realm+"/Remove", 0)
	for endpoint, x := range examples {
		if sent[endpoint] != len(x) {
			t.Errorf("%s has %d examples, and the test sent %d", endpoint, len(x), sent[endpoint])
		}
	}
}

func TestACapThatPassesTheRunnersListIsRefused(t *testing.T) {
	top := runner.MaxListTasks - DefaultMaxEnded
	_, err := newLinkerAt(t, newFakeRunner(), shortDir(t), filepath.Join(shortDir(t), "state"), func(c *Config) { c.MaxRealms = top + 1 })
	if err == nil {
		t.Fatalf("a cap of %d started, and the Runner lists at most %d tasks", top+1, runner.MaxListTasks)
	}
	if want := strconv.Itoa(top); !strings.Contains(err.Error(), strconv.Itoa(top+1)) || !strings.Contains(err.Error(), want) {
		t.Fatalf("the refusal %q does not name the cap %d and the greatest cap %s", err, top+1, want)
	}
	if _, err := newLinkerAt(t, newFakeRunner(), shortDir(t), filepath.Join(shortDir(t), "state"), func(c *Config) { c.MaxRealms = top }); err != nil {
		t.Fatalf("the greatest cap, %d, did not start: %v", top, err)
	}
}
