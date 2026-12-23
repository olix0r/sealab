package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// The tests of this file are about a task's life: its five states, a stop that
// leaves it readable, a removal that clears it, and the events of both. They
// read the answers as JSON, as a client does.

// taskJSON is a task as Get, List and an event give it.
type taskJSON struct {
	ID       string  `json:"id"`
	Parent   string  `json:"parent"`
	Label    *string `json:"label"`
	State    string  `json:"state"`
	ExitCode *int    `json:"exit_code"`
	Reason   string  `json:"reason"`
}

func (j taskJSON) String() string {
	b, _ := json.Marshal(j)
	return string(b)
}

// getTask returns the task id as Get gives it in scope, and the status.
func getTask(t *testing.T, h http.Handler, scope, id string) (taskJSON, int) {
	t.Helper()
	w := servicetest.Serve(h, scope, "POST", "/"+ReadService+"/Get", `{"id":"`+id+`"}`)
	var got taskJSON
	if w.Code == http.StatusOK {
		json.Unmarshal(w.Body.Bytes(), &got)
	}
	return got, w.Code
}

// listTasks returns the member tasks of List in scope.
func listTasks(t *testing.T, h http.Handler, scope string) []taskJSON {
	t.Helper()
	w := servicetest.Serve(h, scope, "POST", "/"+ReadService+"/List", `{}`)
	var out struct {
		Tasks []taskJSON `json:"tasks"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Tasks == nil {
		t.Fatalf("List answers %d %s, want a member tasks", w.Code, w.Body)
	}
	return out.Tasks
}

// stopTask calls Stop and returns the member done of its answer.
func stopTask(t *testing.T, h http.Handler, scope, id string) bool {
	t.Helper()
	w := servicetest.Serve(h, scope, "POST", "/"+WriteService+"/Stop", `{"id":"`+id+`"}`)
	var out struct {
		Done *bool `json:"done"`
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Done == nil {
		t.Fatalf("Stop of %s answers %d %s, want a member done", id, w.Code, w.Body)
	}
	return *out.Done
}

func intp(n int) *int { return &n }

// A stop ends a task that runs, and the task then stays, as stopped, with what
// it printed, until a removal.
func TestAStopLeavesTheTaskReadableAsStoppedWithItsOutput(t *testing.T) {
	r, f, out := outputRunnerAt(t)
	h := service.Handler(r.Services()...)
	mkdirs(t, r.Realms, "a")
	call(t, h, "/"+WriteService+"/Start", `{"id":"a","image":"localhost/i","label":"work-a"}`, &struct{}{})
	printed(t, out, "a", []byte("printed before the stop\n"))
	if !stopTask(t, h, "/", "a") {
		t.Fatal("a stop that landed is not done")
	}
	got, status := getTask(t, h, "/", "a")
	want := taskJSON{ID: "a", Label: label("work-a"), State: "stopped", ExitCode: intp(137), Reason: "stopped"}
	if status != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Fatalf("Get after the stop: %d %s, want %s", status, got, want)
	}
	if tasks := listTasks(t, h, "/"); len(tasks) != 1 || !reflect.DeepEqual(tasks[0], want) {
		t.Fatalf("List after the stop: %v", tasks)
	}
	if code, _, b := outputOf(t, h, "/", "a"); code != http.StatusOK || string(b) != "printed before the stop\n" {
		t.Fatalf("Output after the stop: %d %q", code, b)
	}
	if _, ok := f.units["sealab-realm-a.slice"]; !ok {
		t.Fatal("the stop removed the task's slice")
	}
}

// A task that a stop ends while it is still starting is stopped too, and it
// has no exit status: it never ran.
func TestATaskStoppedWhileItStartsIsStoppedWithNoStatus(t *testing.T) {
	h, f, _ := newRunner(t, "a")
	call(t, h, "/"+WriteService+"/Start", `{"id":"a","image":"localhost/i"}`, &struct{}{})
	u := f.units["sealab-realm-a.service"]
	u.Active = "activating"
	f.units["sealab-realm-a.service"] = u
	if !stopTask(t, h, "/", "a") {
		t.Fatal("a stop that landed is not done")
	}
	got, status := getTask(t, h, "/", "a")
	if want := (taskJSON{ID: "a", State: "stopped", Reason: "stopped"}); status != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Fatalf("Get after the stop: %d %s, want %s", status, got, want)
	}
}

// A stop of a task that has ended changes nothing of it, and ends what still
// runs below it.
func TestAStopOfAnEndedTaskKeepsItsEndAndEndsTheTasksBelow(t *testing.T) {
	r, f, _ := outputRunnerAt(t)
	h := service.Handler(r.Services()...)
	f.add("/a", "sealab task", "failed")
	u := f.units["sealab-realm-a.service"]
	u.ExitCode = intp(3)
	f.units["sealab-realm-a.service"] = u
	f.add("/a/b", "sealab task", "active")
	if !stopTask(t, h, "/", "a") {
		t.Fatal("a stop that landed is not done")
	}
	if got, _ := getTask(t, h, "/", "a"); got.State != "failed" || got.ExitCode == nil || *got.ExitCode != 3 || got.Reason != "self" {
		t.Fatalf("the ended task after a stop: %s", got)
	}
	if got, _ := getTask(t, h, "/", "b"); got.State != "stopped" {
		t.Fatalf("the task below after a stop: %s", got)
	}
}

// A removal clears a task that has ended, with its output, and refuses a task
// that is starting or running: a stop comes first.
func TestARemovalClearsAnEndedTaskAndRefusesALiveOne(t *testing.T) {
	r, f, out := outputRunnerAt(t)
	h := service.Handler(r.Services()...)
	mkdirs(t, r.Realms, "a")
	call(t, h, "/"+WriteService+"/Start", `{"id":"a","image":"localhost/i"}`, &struct{}{})
	printed(t, out, "a", []byte("x"))
	w := servicetest.Serve(h, "/", "POST", "/"+WriteService+"/Remove", `{"id":"a"}`)
	wantCode(t, w, service.InvalidArgument)
	if !strings.Contains(w.Body.String(), `"message":"the task a is running"`) {
		t.Fatalf("the refusal %s is not the one clause \"the task a is running\"", w.Body)
	}
	if _, status := getTask(t, h, "/", "a"); status != http.StatusOK {
		t.Fatal("a refused removal removed the task")
	}
	stopTask(t, h, "/", "a")
	call(t, h, "/"+WriteService+"/Remove", `{"id":"a"}`, &struct{}{})
	if _, status := getTask(t, h, "/", "a"); status != http.StatusNotFound {
		t.Fatalf("Get after the removal answers %d", status)
	}
	if _, err := os.Lstat(filepath.Join(out, "a")); !os.IsNotExist(err) {
		t.Fatalf("the output of a removed task: %v", err)
	}
	if len(f.units) != 2 {
		t.Fatalf("units remain: %v", f.units)
	}
	wantCode(t, servicetest.Serve(h, "/", "POST", "/"+WriteService+"/Remove", `{"id":"a"}`), service.NotFound)
}

// A task that exited cleanly shows the exit status 0 in every answer and in the
// event of its end, also when the end comes from a listing.
func TestATaskThatExitedShowsStatus0Everywhere(t *testing.T) {
	r, h, f := watched(t, 0)
	r.ev().reconcile(nil, true)
	f.add("/a", "sealab task", "active")
	units, _ := f.List(context.Background(), names{}.patterns(service.RootPath())...)
	r.ev().reconcile(units, false)
	from := waitAs(t, h, "/", WaitInput{})
	delete(f.units, "sealab-realm-a.service")
	units, _ = f.List(context.Background(), names{}.patterns(service.RootPath())...)
	r.ev().reconcile(units, false)
	if got, _ := getTask(t, h, "/", "a"); got.State != "exited" || got.ExitCode == nil || *got.ExitCode != 0 {
		t.Fatalf("Get: %s, want exited with status 0", got)
	}
	if tasks := listTasks(t, h, "/"); len(tasks) != 1 || tasks[0].ExitCode == nil || *tasks[0].ExitCode != 0 {
		t.Fatalf("List: %v", tasks)
	}
	wantEvents(t, waitAs(t, h, "/", WaitInput{Cursor: from.Cursor}).Events,
		Event{ID: "a", State: "exited", ExitCode: intp(0), Reason: "self"})
}

// A removal is an event, so that a client that waits learns that a task is
// gone, also one that had ended before.
func TestARemovalIsAnEvent(t *testing.T) {
	r, h, _ := watched(t, 0)
	r.ev().expect(mustRealmPath(t, "/a"), label("work-a"))
	runs(r, "/a")
	ends(r, "/a", cldExited, 0, "inactive")
	from := waitAs(t, h, "/", WaitInput{})
	unloads(r, "/a")
	wantEvents(t, waitAs(t, h, "/", WaitInput{Cursor: from.Cursor}).Events,
		Event{ID: "a", Label: label("work-a"), State: "removed"})
}

// pendingStop is a manager whose stop systemd takes and whose end the Runner
// does not see in time.
type pendingStop struct{ *fakeManager }

func (p *pendingStop) Stop(context.Context, string) error         { return context.DeadlineExceeded }
func (p *pendingStop) StopServices(context.Context, string) error { return context.DeadlineExceeded }

// A stop that systemd took and that has not landed is accepted, and not done.
// The event of the task's end tells when it lands.
func TestAStopThatCannotLandAtOnceIsAcceptedAndNotDone(t *testing.T) {
	r, h, f := watched(t, 0)
	r.ev().reconcile(nil, true)
	mkdirs(t, r.Realms, "a")
	call(t, h, "/"+WriteService+"/Start", `{"id":"a","image":"localhost/i"}`, &struct{}{})
	runs(r, "/a")
	from := waitAs(t, h, "/", WaitInput{})
	r.Manager = &pendingStop{f}
	h = service.Handler(r.Services()...)
	if stopTask(t, h, "/", "a") {
		t.Fatal("a stop that has not landed is done")
	}
	ends(r, "/a", cldExited, 137, "failed")
	wantEvents(t, waitAs(t, h, "/", WaitInput{Cursor: from.Cursor}).Events,
		Event{ID: "a", State: "stopped", ExitCode: intp(137), Reason: "stopped"})
}

// After a stop of a task, nothing new starts below it: not in its own realm,
// and not in a realm with no task below it.
func TestNothingStartsBelowAStoppedTask(t *testing.T) {
	h, f, _ := newRunner(t, "m", "x")
	f.add("/t", "sealab task", "active")
	callAs(t, h, "/t", "/"+WriteService+"/Make", `{"id":"m"}`, &struct{}{})
	stopTask(t, h, "/", "t")
	wantCode(t, callAs(t, h, "/t", "/"+WriteService+"/Start", `{"id":"x","image":"localhost/i"}`, nil), service.NotFound)
	wantCode(t, callAs(t, h, "/t/m", "/"+WriteService+"/Start", `{"id":"x","image":"localhost/i"}`, nil), service.NotFound)
}

// serial makes a fakeManager safe for calls from several goroutines, as the
// sweep makes them.
type serial struct {
	mu sync.Mutex
	*fakeManager
}

func (s *serial) List(ctx context.Context, patterns ...string) ([]Unit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fakeManager.List(ctx, patterns...)
}

func (s *serial) Stop(ctx context.Context, stem string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fakeManager.Stop(ctx, stem)
}

// A unit that this Runner did not make is no task: List shows none, and Get
// answers as for an id that no task has.
func TestTheRunnerShowsNoUnitOfAnotherForm(t *testing.T) {
	r, f, _ := outputRunnerAt(t)
	h := service.Handler(r.Services()...)
	f.add("/old1", `sealab realm "work-a"`, "active")
	f.add("/old2", "sealab realm", "")
	f.add("/old3", "sealab realm with no run", "")
	f.add("/old3/old4", "sealab realm", "active")
	f.add("/new1", "sealab task", "active")
	f.add("/new2", "sealab realm with no task", "")
	var ids []string
	for _, task := range listTasks(t, h, "/") {
		ids = append(ids, task.ID)
	}
	if !reflect.DeepEqual(ids, []string{"new1", "new2"}) {
		t.Fatalf("List shows %v", ids)
	}
	for _, id := range []string{"old1", "old2", "old3", "old4"} {
		wantCode(t, call(t, h, "/"+ReadService+"/Get", `{"id":"`+id+`"}`, nil), service.NotFound)
	}
}

// The descriptions of the Runner's services name the caller as "the caller",
// and never as "you".
func TestTheDescriptionsOfTheRunnerNeverSayYou(t *testing.T) {
	r, _, _ := outputRunnerAt(t)
	h := service.Handler(r.Services()...)
	second := regexp.MustCompile(`(?i)\byou(r|rs)?\b`)
	for _, svc := range []string{ReadService, WriteService} {
		body := servicetest.Serve(h, "/", "GET", "/"+svc, "").Body.String()
		if !strings.Contains(body, "description") {
			t.Fatalf("GET /%s answered %s", svc, body)
		}
		for _, m := range second.FindAllStringIndex(body, -1) {
			t.Errorf("GET /%s says %q", svc, body[max(0, m[0]-40):min(len(body), m[1]+40)])
		}
	}
}
