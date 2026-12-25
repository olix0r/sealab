package linker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// List answers a tree: each task, then the tasks below it, which name it in
// below. With a realm, the tasks of the realm and of the realms below it.
func TestListAnswersATree(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newImgs(t, root, `{"name":"top","bind":`+spawning+`}`)
	newImgs(t, root, `{"name":"top/below"}`)
	newImgs(t, root, `{"name":"other"}`)
	a := spawnIn(t, root, `{"realm":"top","image":"img","label":"a"}`)
	inside := socketCaller(socketOf(dir, a))
	b := spawnIn(t, inside, `{"image":"img2"}`)
	newWordsBelow(t, inside, `{"name":"mine"}`, "img", "img2")
	c := spawnIn(t, inside, `{"realm":"mine","image":"img"}`)
	d := spawnIn(t, root, `{"realm":"top/below","image":"img"}`)
	e := spawnIn(t, root, `{"realm":"other","image":"img"}`)
	endRun(fr, b, "exited", ptr(0))
	reconciled(t, l)

	type entry struct{ ID, Below, Realm, Label, Image, State string }
	list := func(c caller, body string) []entry {
		t.Helper()
		var out struct{ Tasks []entry }
		a := mustCall(t, c, "POST", taskSvc+"/List", body)
		if err := json.Unmarshal(a.body, &out); err != nil || a.status != 200 {
			t.Fatalf("List %s answered %d %s", body, a.status, a.body)
		}
		return out.Tasks
	}
	got := list(root, `{"realm":"top"}`)
	want := []entry{
		{ID: a, Realm: "top", Label: "a", Image: "localhost/img", State: "running"},
		{ID: b, Below: a, Realm: "top", Image: "localhost/img2", State: "exited"},
		{ID: c, Realm: "top/mine", Image: "localhost/img", State: "running"},
		{ID: d, Realm: "top/below", Image: "localhost/img", State: "running"},
	}
	byID := map[string]entry{}
	order := map[string]int{}
	for i, g := range got {
		byID[g.ID] = g
		order[g.ID] = i
	}
	if len(got) != len(want) {
		t.Fatalf("List of top: %+v", got)
	}
	for _, w := range want {
		if byID[w.ID] != w {
			t.Errorf("List of top gives %+v, want %+v", byID[w.ID], w)
		}
		if w.Below != "" && order[w.Below] > order[w.ID] {
			t.Errorf("%s comes before the task above it", w.ID)
		}
	}
	if all := list(root, `{}`); len(all) != 5 {
		t.Fatalf("List of everything: %+v", all)
	}
	// Inside a: its own tasks, and the tasks of the realms below top,
	// whoever made them, each named as a names it.
	wantRealm := map[string]string{b: "", c: "mine", d: "below"}
	if _, ok := wantRealm[e]; ok {
		t.Fatal("a task of other is among the tasks of top")
	}
	mine := list(inside, `{}`)
	if len(mine) != len(wantRealm) {
		t.Fatalf("List inside a: %+v", mine)
	}
	for _, m := range mine {
		if r, ok := wantRealm[m.ID]; !ok || m.Realm != r {
			t.Errorf("inside a, %s runs in %q", m.ID, m.Realm)
		}
	}
}

// A task that holds sealab.task reads itself by its id with Show, and its own
// List omits it. The descriptions of both calls say so. The task holds
// sealab.task alone: the read of itself asks for no other name.
func TestATaskReadsItselfWithShowAndItsListOmitsIt(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newImgs(t, root, `{"name":"top","bind":["sealab.task"]}`)
	a := spawnIn(t, root, `{"realm":"top","image":"img"}`)
	inside := socketCaller(socketOf(dir, a))
	b := spawnIn(t, inside, `{"image":"img"}`)
	var shown taskOutput
	if r := mustCall(t, inside, "POST", taskSvc+"/Show", `{"task":"`+a+`"}`); r.status != 200 || json.Unmarshal(r.body, &shown) != nil || shown.ID != a {
		t.Fatalf("Show of the caller by its id answered %d %s", r.status, r.body)
	}
	var listed taskListOutput
	if r := mustCall(t, inside, "POST", taskSvc+"/List", `{}`); r.status != 200 || json.Unmarshal(r.body, &listed) != nil {
		t.Fatalf("List answered %d %s", r.status, r.body)
	}
	if len(listed.Tasks) != 1 || listed.Tasks[0].ID != b {
		t.Errorf("List of the caller gave %+v, want its task %s alone", listed.Tasks, b)
	}
	var d struct {
		Description string
		Endpoints   []struct{ Name, Description string }
	}
	if err := json.Unmarshal(mustCall(t, root, "GET", "/"+TaskService, "").body, &d); err != nil {
		t.Fatal(err)
	}
	// The text that says what a caller reads leaves no task out that the call
	// reads, and the description of List does not promise the caller itself.
	for _, want := range []string{"A calling task can also read itself by id."} {
		if !strings.Contains(d.Description, want) {
			t.Errorf("the description of %s does not say %q", TaskService, want)
		}
	}
	for _, e := range d.Endpoints {
		if e.Name == "List" && !strings.Contains(e.Description, "Without realm, List returns every readable task except the caller itself.") {
			t.Errorf("the description of List does not say what it returns without realm:\n%s", e.Description)
		}
	}
	const sentence = "A task that holds /sys/task can read itself by its id with Show, and its own List omits it."
	var seen int
	for _, e := range d.Endpoints {
		if e.Name != "Show" && e.Name != "List" {
			continue
		}
		seen++
		if !strings.Contains(e.Description, sentence) {
			t.Errorf("the description of %s does not say %q:\n%s", e.Name, sentence, e.Description)
		}
	}
	if seen != 2 {
		t.Fatalf("the description of %s has %d of the endpoints Show and List", TaskService, seen)
	}
}

// Show of a realm gives the realms below it that the caller made, each with
// what it holds and its counts, and the tasks in it as a tree: a task that a
// task in it ran with no realm named is in it too.
func TestShowOfARealmGivesTheRealmsBelowItAndItsTree(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newImgs(t, root, `{"name":"proj","bind":["`+TaskService+`"]}`)
	newImgs(t, root, `{"name":"proj/a","bind":["`+TaskService+`"]}`)
	newImgs(t, root, `{"name":"proj/a/deep"}`)
	newImgs(t, root, `{"name":"proj/b"}`)
	newImgs(t, root, `{"name":"other"}`)
	outer := spawnIn(t, root, `{"realm":"proj/a","image":"img","label":"outer"}`)
	helper := spawnIn(t, socketCaller(socketOf(dir, outer)), `{"image":"img2"}`)
	failed := spawnIn(t, root, `{"realm":"proj/b","image":"img"}`)
	endRun(fr, helper, "exited", ptr(0))
	endRun(fr, failed, "failed", ptr(1))
	reconciled(t, l)

	type entry struct {
		ID, Name string
		Services []struct{ Name, To string }
		Running  int `json:"tasks_running"`
		Ended    int `json:"tasks_ended"`
	}
	type task struct{ ID, Below, Realm, Label, State string }
	var proj struct {
		Tasks  []task
		Realms []entry
	}
	if err := json.Unmarshal(mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"proj"}`).body, &proj); err != nil {
		t.Fatal(err)
	}
	if len(proj.Tasks) != 0 {
		t.Errorf("proj has tasks of its own: %+v", proj.Tasks)
	}
	var got []string
	for _, r := range proj.Realms {
		var held []string
		for _, n := range r.Services {
			held = append(held, bare(t, n.Name, "/")+"="+bare(t, n.To, "/"))
		}
		got = append(got, fmt.Sprintf("%s %s %d %d", r.Name, strings.Join(held, ","), r.Running, r.Ended))
	}
	want := []string{"proj/a /sys/task=/sys/task 1 1", "proj/a/deep  0 0", "proj/b  0 1"}
	if !slices.Equal(got, want) {
		t.Errorf("the realms below proj:\n%q\nwant\n%q", got, want)
	}

	var a struct {
		Tasks  []task
		Realms []entry
	}
	if err := json.Unmarshal(mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"proj/a"}`).body, &a); err != nil {
		t.Fatal(err)
	}
	wantTasks := []task{
		{ID: outer, Realm: "proj/a", Label: "outer", State: "running"},
		{ID: helper, Below: outer, Realm: "proj/a", State: "exited"},
	}
	if !slices.Equal(a.Tasks, wantTasks) {
		t.Errorf("the tasks of proj/a: %+v\nwant %+v", a.Tasks, wantTasks)
	}
	if len(a.Realms) != 1 || a.Realms[0].Name != "proj/a/deep" {
		t.Errorf("the realms below proj/a: %+v", a.Realms)
	}
	// Show of a task that a task ran names the realm that it is in.
	if got := callOK(t, root, taskSvc+"/Show", `{"task":"`+helper+`"}`); got["realm"] != "proj/a" {
		t.Errorf("Show of the helper: %v", got)
	}
}

func TestShowTakesAnIDOrALabelAndARealmChecksAnID(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newImgs(t, root, `{"name":"a"}`)
	newImgs(t, root, `{"name":"b"}`)
	id := spawnIn(t, root, `{"realm":"a","image":"img","label":"one"}`)
	for _, body := range []string{`{"task":"` + id + `"}`, `{"task":"` + id + `","realm":"a"}`, `{"task":"one","realm":"a"}`} {
		if got := callOK(t, root, taskSvc+"/Show", body); got["id"] != id || got["realm"] != "a" || got["label"] != "one" {
			t.Fatalf("Show %s answered %v", body, got)
		}
	}
	none := mustCall(t, root, "POST", taskSvc+"/Show", `{"task":"zzzzzzzz"}`)
	wantCodeOf(t, none, http.StatusNotFound, service.NotFound)
	// A label needs its realm, and an id in another realm is not found.
	for _, body := range []string{`{"task":"one"}`, `{"task":"one","realm":"b"}`, `{"task":"` + id + `","realm":"b"}`} {
		wantAlike(t, mustCall(t, root, "POST", taskSvc+"/Show", body), none)
	}
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Show", `{"task":"one","realm":"Bad/"}`), http.StatusBadRequest, service.InvalidArgument)
}

func TestWaitHoldsUntilTheTaskEnds(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newImgs(t, root, `{"name":"a"}`)
	id := spawnIn(t, root, `{"realm":"a","image":"img","label":"w"}`)
	if got := callOK(t, root, taskSvc+"/Wait", `{"task":"`+id+`"}`); got["state"] != "running" {
		t.Fatalf("Wait with no time answered %v", got)
	}
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Wait", `{"task":"`+id+`","timeout_seconds":61}`), http.StatusBadRequest, service.InvalidArgument)
	go func() {
		time.Sleep(100 * time.Millisecond)
		endRun(fr, id, "failed", ptr(4))
		fr.emit(runner.Event{ID: id, State: "failed", ExitCode: ptr(4), Reason: "self"})
	}()
	start := time.Now()
	got := callOK(t, root, taskSvc+"/Wait", `{"realm":"a","task":"w","timeout_seconds":5}`)
	if got["state"] != "failed" || got["exit_code"] != float64(4) || got["reason"] != "self" {
		t.Fatalf("Wait answered %v", got)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("Wait answered after %v", took)
	}
	// A task that ended answers at once.
	if got := callOK(t, root, taskSvc+"/Wait", `{"task":"`+id+`","timeout_seconds":5}`); got["state"] != "failed" {
		t.Fatalf("Wait of an ended task answered %v", got)
	}
}

// Output reads the task in a scope of the caller's: here the realm that the
// task runs in, which the caller acts on.
func TestOutputPassesTheRunnersAnswerInTheCallersScope(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	inside := socketCaller(socketOf(dir, startTask(t, root, spawning)))
	newWordsBelow(t, inside, `{"name":"mine"}`, "img", "img2")
	id := spawnIn(t, inside, `{"realm":"mine","image":"img","label":"o"}`)
	l.mu.Lock()
	scope := l.realms[id].parent.path
	l.mu.Unlock()
	a := mustCall(t, inside, "POST", taskSvc+"/Output", `{"realm":"mine","task":"o"}`)
	if a.status != http.StatusOK || a.header.Get("Content-Type") != "application/octet-stream" || a.header.Get(runner.OutputDroppedHeader) != "0" {
		t.Fatalf("Output answered %d %v %s", a.status, a.header, a.body)
	}
	if want := "/" + runner.ReadService + "/Output " + scope.String() + ` {"id":"` + id + `","stream":"stdout"}`; string(a.body) != want {
		t.Fatalf("the Runner got %q, want %q", a.body, want)
	}
	for _, body := range []string{``, `{}`, `{"task":1}`, `{"task":"o","x":1}`, strings.Repeat(" ", maxOutputBody+1)} {
		wantCodeOf(t, mustCall(t, inside, "POST", taskSvc+"/Output", body), http.StatusBadRequest, service.InvalidArgument)
	}
	wantCodeOf(t, mustCall(t, inside, "POST", taskSvc+"/Output", `{"task":"zzzzzzzz"}`), http.StatusNotFound, service.NotFound)
}

// A task inside a realm that holds sealab.task runs a task with no realm
// named: it holds the caller's names, is in the caller's realm, and the host
// refuses the same.
func TestATaskWithNoRealmNamedRunsInTheCallersOwnRealm(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newImgs(t, root, `{"name":"work","bind":{"anthropic":"`+serviceA+`","`+TaskService+`":"`+TaskService+`"}}`)
	a := spawnIn(t, root, `{"realm":"work","image":"img"}`)
	inside := socketCaller(socketOf(dir, a))
	b := spawnIn(t, inside, `{"image":"img","label":"helper"}`)
	if got := callOK(t, inside, taskSvc+"/Show", `{"task":"helper"}`); got["id"] != b {
		t.Fatalf("the label in the caller's own realm shows %v", got)
	}
	var self struct{ Realm selfInfo }
	json.Unmarshal(mustCall(t, socketCaller(socketOf(dir, b)), "GET", "/", "").body, &self)
	if self.Realm.Task != b || self.Realm.Name != "work" {
		t.Fatalf("GET / of the task's task says %+v", self.Realm)
	}
	if calls := fr.callLog(); !slices.Contains(calls, "Start /"+realmOfTask(t, l, a)+"/"+a+" "+b) {
		t.Fatalf("the task's task is not below the task: %v", calls)
	}
}

// Show gives the counts of standard output of a task: the Linker passes the two
// counts of the Runner on, and gives none of standard error.
func TestShowGivesTheCountsOfStandardOutput(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	id := startTask(t, root, "")
	fr.set(id, runAnswer{run: runner.Task{ID: id, State: "exited", OutputKept: 11, OutputDropped: 22}})
	got := callOK(t, root, taskSvc+"/Show", `{"task":"`+id+`"}`)
	for member, want := range map[string]float64{"output_kept": 11, "output_dropped": 22} {
		if got[member] != want {
			t.Fatalf("Show gives %v: %s is %v, want %v", got, member, got[member], want)
		}
	}
	for member := range got {
		if strings.HasPrefix(member, "stderr_") {
			t.Fatalf("Show gives %v: a count of standard error", got)
		}
	}
}

// Output passes the member stream to the Runner, which refuses a value that
// names no stream.
func TestOutputPassesTheStreamToTheRunner(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	inside := socketCaller(socketOf(dir, startTask(t, root, spawning)))
	newWordsBelow(t, inside, `{"name":"mine"}`, "img", "img2")
	id := spawnIn(t, inside, `{"realm":"mine","image":"img","label":"o"}`)
	a := mustCall(t, inside, "POST", taskSvc+"/Output", `{"realm":"mine","task":"o","stream":"stderr"}`)
	if want := ` {"id":"` + id + `","stream":"stderr"}`; a.status != http.StatusOK || !strings.HasSuffix(string(a.body), want) {
		t.Fatalf("Output answered %d %s, want the Runner to get the stream", a.status, a.body)
	}
}

// The stream of the facts of a task's tethers goes to the Runner as the two streams of a
// task do: in the scope of the task, for a task that the caller can see, and
// for no other.
func TestOutputPassesTheStreamOfTheTethersByTheRuleOfTheOthers(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	inside := socketCaller(socketOf(dir, startTask(t, root, spawning)))
	outside := socketCaller(socketOf(dir, startTask(t, root, spawning)))
	newWordsBelow(t, inside, `{"name":"mine"}`, "img", "img2")
	id := spawnIn(t, inside, `{"realm":"mine","image":"img","label":"o"}`)
	sent := map[string]string{}
	for _, stream := range []string{"stderr", "tether"} {
		a := mustCall(t, inside, "POST", taskSvc+"/Output", `{"realm":"mine","task":"o","stream":"`+stream+`","lines":2,"follow":true}`)
		if want := ` {"id":"` + id + `","lines":2,"follow":true,"stream":"` + stream + `"}`; a.status != http.StatusOK || !strings.HasSuffix(string(a.body), want) {
			t.Fatalf("Output answered %d %s, want the Runner to get %s", a.status, a.body, want)
		}
		// The path and the scope of the call of the Runner.
		sent[stream], _, _ = strings.Cut(string(a.body), " {")
		wantCodeOf(t, mustCall(t, outside, "POST", taskSvc+"/Output", `{"task":"`+id+`","stream":"`+stream+`"}`), http.StatusNotFound, service.NotFound)
	}
	if sent["tether"] != sent["stderr"] {
		t.Errorf("the facts are asked as %q, and the log as %q", sent["tether"], sent["stderr"])
	}
}

// The Runner gets lines, and gets none when the call gave none. A lines below
// 0 is refused before the Runner: a lost task never reaches it.
func TestOutputPassesTheLinesToTheRunner(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	inside := socketCaller(socketOf(dir, startTask(t, root, spawning)))
	newWordsBelow(t, inside, `{"name":"mine"}`, "img", "img2")
	id := spawnIn(t, inside, `{"realm":"mine","image":"img","label":"o"}`)
	a := mustCall(t, inside, "POST", taskSvc+"/Output", `{"realm":"mine","task":"o","stream":"stderr","lines":1}`)
	if want := ` {"id":"` + id + `","lines":1,"stream":"stderr"}`; a.status != http.StatusOK || !strings.HasSuffix(string(a.body), want) {
		t.Fatalf("Output answered %d %s, want the Runner to get lines", a.status, a.body)
	}
	wantCodeOf(t, mustCall(t, inside, "POST", taskSvc+"/Output", `{"realm":"mine","task":"o","stream":"stderr","lines":-1}`), http.StatusBadRequest, service.InvalidArgument)
}

// A member stream that is present holds stdout, stderr or tether, and nothing else: an
// empty string, null, a number, an array and a name that the Runner does not
// know are refused, and a body with no member is stdout.
func TestOutputRefusesAStreamThatIsNeitherStdoutNorStderr(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	inside := socketCaller(socketOf(dir, startTask(t, root, spawning)))
	newWordsBelow(t, inside, `{"name":"mine"}`, "img", "img2")
	spawnIn(t, inside, `{"realm":"mine","image":"img","label":"o"}`)
	for _, stream := range []string{`""`, `null`, `"bogus"`, `"STDOUT"`, `1`, `["stdout"]`, `true`} {
		wantCodeOf(t, mustCall(t, inside, "POST", taskSvc+"/Output", `{"realm":"mine","task":"o","stream":`+stream+`}`), http.StatusBadRequest, service.InvalidArgument)
	}
}

// newImgs makes a realm that holds the images img and img2, and returns its id.
func newImgs(t *testing.T, c caller, body string) string {
	t.Helper()
	return newWords(t, c, body, "img", "img2")
}

// A task has started_at from the moment that the Linker accepts it, in List and
// in Show, and its record holds it. It has no ended_at while it runs.
func TestATaskGivesWhenItStartedAndHasNoEndWhileItRuns(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newImgs(t, root, `{"name":"a"}`)
	before := time.Now()
	id := spawnIn(t, root, `{"realm":"a","image":"img","label":"s"}`)
	after := time.Now()
	check := func(what string, got map[string]any) {
		t.Helper()
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(got["started_at"]))
		if err != nil || at.Before(before) || at.After(after) {
			t.Fatalf("%s gives started_at %v (%v), want a time between %v and %v", what, got["started_at"], err, before, after)
		}
		if _, ok := got["ended_at"]; ok {
			t.Fatalf("%s gives ended_at %v for a running task", what, got["ended_at"])
		}
	}
	check("Show", callOK(t, root, taskSvc+"/Show", `{"task":"`+id+`"}`))
	var list struct{ Tasks []map[string]any }
	if err := json.Unmarshal(mustCall(t, root, "POST", taskSvc+"/List", `{"realm":"a"}`).body, &list); err != nil || len(list.Tasks) != 1 {
		t.Fatalf("List answered %v, %v", list, err)
	}
	check("List", list.Tasks[0])
	if got := readRecordMap(t, l, id)["started_at"]; got != callOK(t, root, taskSvc+"/Show", `{"task":"`+id+`"}`)["started_at"] {
		t.Fatalf("the record holds started_at %v", got)
	}
}

// A task that ended gives ended_at, not before started_at, in Show and List.
func TestATaskThatEndedGivesWhenItEnded(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, watching)
	root := rootCaller(l)
	newImgs(t, root, `{"name":"a"}`)
	id := spawnIn(t, root, `{"realm":"a","image":"img","label":"e"}`)
	holding(t, fr)
	endRun(fr, id, "exited", ptr(0))
	fr.emit(runner.Event{ID: id, State: "exited", ExitCode: ptr(0), Reason: "self"})
	waitClosed(t, dir, id)
	show := callOK(t, root, taskSvc+"/Show", `{"task":"`+id+`"}`)
	var list struct{ Tasks []map[string]any }
	json.Unmarshal(mustCall(t, root, "POST", taskSvc+"/List", `{"realm":"a"}`).body, &list)
	if len(list.Tasks) != 1 {
		t.Fatalf("List answered %v", list)
	}
	for what, got := range map[string]map[string]any{"Show": show, "List": list.Tasks[0]} {
		start, err1 := time.Parse(time.RFC3339Nano, fmt.Sprint(got["started_at"]))
		end, err2 := time.Parse(time.RFC3339Nano, fmt.Sprint(got["ended_at"]))
		if err1 != nil || err2 != nil || end.Before(start) {
			t.Fatalf("%s gives %v: want started_at, then ended_at", what, got)
		}
	}
}

// The descriptions say that a realm and an id find a task of a daemon of the
// realm too, in each endpoint that names a task.
func TestTheDescriptionsOfRealmNameTheTasksOfADaemon(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	var d struct {
		Endpoints []struct {
			Name        string
			Description string
			InputSchema struct {
				Properties map[string]struct{ Description string }
			}
		}
	}
	if err := json.Unmarshal(mustCall(t, rootCaller(l), "GET", "/"+TaskService, "").body, &d); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, e := range d.Endpoints {
		var text string
		switch e.Name {
		case "Show", "Wait", "Stop", "Remove":
			text = e.InputSchema.Properties["realm"].Description
		case "Output":
			text = e.Description
		default:
			continue
		}
		seen++
		if !strings.Contains(text, "or a daemon of that realm must have started it") {
			t.Errorf("%s does not say that a task of a daemon is found:\n%s", e.Name, text)
		}
	}
	if seen != 5 {
		t.Errorf("the description has %d of the five endpoints", seen)
	}
}
