package linker

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// The tests of this file call the services of the system over HTTP alone.

func TestTheHostHoldsTheSystemsServicesAndNoOtherNameOfTheSystem(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	got := heldNames(t, rootCaller(l))
	if !slices.Equal(got, []string{sysRealm, sysTask, sysVersion, sysVolume, serviceA}) {
		t.Fatalf("the host holds %v", got)
	}
	for _, old := range []string{"/sealab.linker.Realm/Start", "/sealab.runner.Read/List", "/sealab.runner.Write/Stop"} {
		wantCodeOf(t, mustCall(t, rootCaller(l), "POST", old, `{}`), 404, "not_found")
	}
}

func TestANameIsRequiredHasItsFormAndIsUniqueAmongTheMakersRealms(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	for _, bad := range []string{`{}`, `{"name":""}`, `{"name":"Daft"}`, `{"name":"9lives"}`, `{"name":"a_b"}`, `{"name":"a/"}`, `{"name":"/a"}`} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", bad), 400, "invalid_argument")
	}
	newI(t, root, `{"name":"daftpunk"}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"daftpunk"}`), 409, "already_exists")
	wantMessage(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"daftpunk"}`), "realm daftpunk already exists")
	// A name that the maker does not have as a realm is no parent.
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"nope/helper"}`), 404, "not_found")
	wantMessage(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"nope/helper"}`), "realm nope not found")
	newI(t, root, `{"name":"daftpunk/helper-2"}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"daftpunk/helper-2"}`), 409, "already_exists")
	// The same last part below another parent is another name.
	newI(t, root, `{"name":"helper-2"}`)
}

func TestARealmBelowAnotherBindsOnlyWhatItsParentHoldsAndHasNoLimitOfItsOwn(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	top := newI(t, root, `{"name":"top","bind":{"anthropic":"`+serviceA+`"}}`)
	// The root holds test.A, and top does not hold it under that name.
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"top/sub","bind":["`+serviceA+`"]}`), 404, "not_found")
	newI(t, root, `{"name":"top/sub","bind":{"m":"anthropic"}}`)
	made := fr.made()
	if len(made) != 2 {
		t.Fatalf("%d Makes", len(made))
	}
	if made[0].MemoryMax == 0 || made[0].ProcessesMax != 512 {
		t.Fatalf("the top realm got the limits %d and %d, want the defaults", made[0].MemoryMax, made[0].ProcessesMax)
	}
	if made[1].MemoryMax != 0 || made[1].ProcessesMax != 0 {
		t.Fatalf("the realm below got the limits %d and %d, want none of its own", made[1].MemoryMax, made[1].ProcessesMax)
	}
	if got := fr.callLog(); !slices.Contains(got, "Make /"+top+" "+fr.made()[1].ID) {
		t.Fatalf("the realm below is not made below its parent: %v", got)
	}
}

func TestTheHostRunsATaskOnlyInANamedRealm(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"image":"i"}`), 400, "invalid_argument")
	newI(t, root, `{"name":"daftpunk","bind":{"anthropic":"`+serviceA+`"}}`)
	id := spawnIn(t, root, `{"realm":"daftpunk","image":"i","label":"one"}`)
	if got := heldNames(t, socketCaller(socketOf(dir, id))); !slices.Equal(got, []string{"anthropic"}) {
		t.Fatalf("the task holds %v", got)
	}
	// A task cannot narrow or rename.
	for _, bad := range []string{`{"realm":"daftpunk","image":"i","services":["anthropic"]}`, `{"realm":"daftpunk","image":"i","bind":["anthropic"]}`} {
		wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", bad), 400, "invalid_argument")
	}
}

func TestATaskInsideARealmRunsATaskWithItsOwnNames(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newI(t, root, `{"name":"work","bind":{"anthropic":"`+serviceA+`","sealab.task":"sealab.task"}}`)
	t1 := spawnIn(t, root, `{"realm":"work","image":"i"}`)
	inside := socketCaller(socketOf(dir, t1))
	t2 := spawnIn(t, inside, `{"image":"i"}`)
	if got := heldNames(t, socketCaller(socketOf(dir, t2))); !slices.Equal(got, []string{"anthropic", sysTask}) {
		t.Fatalf("the task's task holds %v", got)
	}
	// The task can name no realm that it did not make.
	wantCodeOf(t, mustCall(t, inside, "POST", taskSvc+"/Spawn", `{"realm":"work","image":"i"}`), 404, "not_found")
}

func TestEachServiceNeedsItsNameAndGETRootAlwaysSaysWhereTheCallerIs(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newI(t, root, `{"name":"bare","bind":{"anthropic":"`+serviceA+`"}}`)
	id := spawnIn(t, root, `{"realm":"bare","image":"i"}`)
	inside := socketCaller(socketOf(dir, id))
	for _, path := range []string{taskSvc + "/Spawn", taskSvc + "/List", realmSvc + "/New", realmSvc + "/List", realmSvc + "/Show", volumeSvc + "/List"} {
		wantCodeOf(t, mustCall(t, inside, "POST", path, `{}`), 404, "not_found")
	}
	var got struct {
		Realm struct {
			Name string `json:"name"`
			Task string `json:"task"`
		} `json:"realm"`
	}
	if err := json.Unmarshal(mustCall(t, inside, "GET", "/", "").body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Realm.Name != "bare" || got.Realm.Task != id {
		t.Fatalf("GET / says the realm %+v", got.Realm)
	}
}

func TestTheTwoServicesBindUnderAnyName(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	for _, body := range []string{
		`{"name":"b","bind":{"tasks":"sealab.task"}}`,
		`{"name":"c","bind":{"sealab.task":"sealab.realm"}}`,
		`{"name":"d","bind":{"Sealab.realm":"sealab.realm"}}`,
	} {
		newI(t, root, body)
	}
	// The path of the task service leads to the realm service, and answers
	// as that service does.
	inside := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"c","image":"i"}`)))
	if got := callOK(t, inside, taskSvc+"/Show", `{}`)["name"]; got != "c" {
		t.Errorf("the path of the task service, bound to the realm service, shows %v", got)
	}
	// The names that went are held by no one, so they answer as a name
	// that does not exist.
	for _, gone := range []string{`{"name":"a","bind":["sealab.linker.Realm"]}`, `{"name":"a","bind":["sealab.runner.Read"]}`} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", gone), 404, "not_found")
	}
}

func TestBindAddsANameThatARunningTaskReachesAtItsNextCall(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newI(t, root, `{"name":"grow"}`)
	id := spawnIn(t, root, `{"realm":"grow","image":"i"}`)
	inside := socketCaller(socketOf(dir, id))
	wantCodeOf(t, mustCall(t, inside, "POST", "/anthropic/Call", `{}`), 404, "not_found")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"grow","bind":{"anthropic":"`+serviceA+`"}}`)
	if a := mustCall(t, inside, "POST", "/anthropic/Call", `{}`); a.status != 200 || !strings.Contains(string(a.body), "/"+serviceA+"/Call") {
		t.Fatalf("after Bind the task's call answered %d %s", a.status, a.body)
	}
	// A Bind of a name to another source waits for the tasks, and a Bind of
	// the same name to the same source changes nothing.
	l.host.(*fakeHost).put("test.B", answering("test.B"))
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"grow","bind":{"anthropic":"test.B"}}`), 400, "invalid_argument")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"grow","bind":{"anthropic":"`+serviceA+`"}}`)
}

func TestATasksLabelIsUniqueInItsRealmAndFreeAgainWhenItsTaskIsRemoved(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newI(t, root, `{"name":"a"}`)
	newI(t, root, `{"name":"b"}`)
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"a","image":"i","label":"Bad"}`), 400, "invalid_argument")
	id := spawnIn(t, root, `{"realm":"a","image":"i","label":"build"}`)
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"a","image":"i","label":"build"}`), 409, "already_exists")
	spawnIn(t, root, `{"realm":"b","image":"i","label":"build"}`)
	shown := callOK(t, root, taskSvc+"/Show", `{"realm":"a","task":"build"}`)
	if shown["id"] != id {
		t.Fatalf("the label shows %v", shown)
	}
	endRun(fr, id, "exited", ptr(0))
	if err := l.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	// An ended task keeps its label.
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"a","image":"i","label":"build"}`), 409, "already_exists")
	callOK(t, root, taskSvc+"/Remove", `{"realm":"a","task":"build"}`)
	spawnIn(t, root, `{"realm":"a","image":"i","label":"build"}`)
}

func TestAnEndedTaskStaysUntilItIsRemoved(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newI(t, root, `{"name":"a"}`)
	id := spawnIn(t, root, `{"realm":"a","image":"i"}`)
	endRun(fr, id, "failed", ptr(3))
	if err := l.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	l.cascade.Wait()
	wantClosed(t, dir, id)
	shown := callOK(t, root, taskSvc+"/Show", `{"task":"`+id+`"}`)
	if shown["state"] != "failed" || shown["exit_code"] != float64(3) || shown["image"] != "localhost/i" {
		t.Fatalf("the ended task shows %v", shown)
	}
	if !listed(fr, id) {
		t.Fatal("the Runner no longer holds the ended task")
	}
	callOK(t, root, taskSvc+"/Remove", `{"task":"`+id+`"}`)
	if listed(fr, id) {
		t.Fatal("the Runner still holds the removed task")
	}
	wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Show", `{"task":"`+id+`"}`), 404, "not_found")
}

func TestARealmHoldsAtMost64EndedTasksAndDropsTheOldest(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newI(t, root, `{"name":"many"}`)
	var ids []string
	for i := range 65 {
		id := spawnIn(t, root, fmt.Sprintf(`{"realm":"many","image":"i","label":"t%d"}`, i))
		ids = append(ids, id)
		endRun(fr, id, "exited", ptr(0))
		if err := l.reconcile(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	l.cascade.Wait()
	if listed(fr, ids[0]) {
		t.Fatal("the oldest ended task stays beyond 64")
	}
	for _, id := range ids[1:] {
		if !listed(fr, id) {
			t.Fatalf("the ended task %s is gone", id)
		}
	}
}

func TestRemoveOfARealmCountsWhatItStoppedAndRemoved(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newI(t, root, `{"name":"demo"}`)
	newI(t, root, `{"name":"demo/helper"}`)
	spawnIn(t, root, `{"realm":"demo","image":"i"}`)
	ended := spawnIn(t, root, `{"realm":"demo","image":"i"}`)
	spawnIn(t, root, `{"realm":"demo/helper","image":"i"}`)
	endRun(fr, ended, "exited", ptr(0))
	if err := l.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	out := callOK(t, root, realmSvc+"/Remove", `{"realm":"demo"}`)
	if out["tasks_stopped"] != float64(2) || out["tasks_removed"] != float64(1) || out["realms"] != float64(2) {
		t.Fatalf("Remove answered %v", out)
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"demo"}`), 404, "not_found")
	// The name is free again.
	newI(t, root, `{"name":"demo"}`)
}

// newI makes a realm that holds the image i, and returns its id.
func newI(t *testing.T, c caller, body string) string {
	t.Helper()
	return newWords(t, c, body, "i")
}
