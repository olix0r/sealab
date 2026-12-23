package linker

import (
	"net/http"
	"slices"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// A Bind reaches every task of the realm and every task that such a task ran,
// and no realm below the realm, whose names its maker bound apart.
func TestABindReachesEveryTaskOfTheRealmAndTheTasksThatTheyRan(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"grow","bind":`+spawning+`}`)
	newNamed(t, root, `{"name":"grow/below"}`)
	a := spawnIn(t, root, `{"realm":"grow","image":"img"}`)
	b := spawnIn(t, socketCaller(socketOf(dir, a)), `{"image":"img"}`)
	c := spawnIn(t, root, `{"realm":"grow/below","image":"img"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"grow","bind":{"anthropic":"`+serviceA+`"}}`)
	for _, id := range []string{a, b} {
		if got := heldNames(t, socketCaller(socketOf(dir, id))); !slices.Equal(got, []string{"anthropic", RealmService, TaskService}) {
			t.Fatalf("task %s holds %v", id, got)
		}
	}
	if got := heldNames(t, socketCaller(socketOf(dir, c))); len(got) != 0 {
		t.Fatalf("the task of the realm below holds %v", got)
	}
	// The realm below may now bind the name.
	callOK(t, root, realmSvc+"/Bind", `{"realm":"grow/below","bind":["anthropic"]}`)
	if got := heldNames(t, socketCaller(socketOf(dir, c))); !slices.Equal(got, []string{"anthropic"}) {
		t.Fatalf("the task of the realm below holds %v", got)
	}
}

// A Bind is recorded before it answers: a Bind whose record cannot be written
// changes nothing.
func TestABindThatCannotBeRecordedChangesNothing(t *testing.T) {
	fr := newFakeRunner()
	store := &refusing{ops: []string{"write"}}
	l, dir := newTestLinker(t, fr, store.config)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"grow"}`)
	tk := spawnIn(t, root, `{"realm":"grow","image":"img"}`)
	store.on.Store(true)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"grow","bind":["`+serviceA+`"]}`), http.StatusInternalServerError, service.Internal)
	if got := heldNames(t, socketCaller(socketOf(dir, tk))); len(got) != 0 {
		t.Fatalf("the task holds %v after a Bind that failed", got)
	}
	if got := callOK(t, root, realmSvc+"/Show", `{"realm":"grow"}`)["services"]; len(got.([]any)) != 0 {
		t.Fatalf("the realm shows %v", got)
	}
}

// A Bind while a task of the realm starts reaches that task, at once and after
// a restart.
func TestABindThatRacesATasksStartReachesTheTask(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l1)
	newNamed(t, root, `{"name":"grow"}`)
	fr.mu.Lock()
	fr.onStart = func(runner.StartInput) error {
		// The task's record is written and the Runner is asked: the
		// task has not entered yet.
		callOK(t, root, realmSvc+"/Bind", `{"realm":"grow","bind":{"anthropic":"`+serviceA+`"}}`)
		return nil
	}
	fr.mu.Unlock()
	tk := spawnIn(t, root, `{"realm":"grow","image":"img"}`)
	if got := heldNames(t, socketCaller(socketOf(dir, tk))); !slices.Equal(got, []string{"anthropic"}) {
		t.Fatalf("the task holds %v", got)
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	relink(t, fr, l1, nil)
	if got := heldNames(t, socketCaller(socketOf(dir, tk))); !slices.Equal(got, []string{"anthropic"}) {
		t.Fatalf("after a restart the task holds %v", got)
	}
}

// A Bind of a realm that is restored, before its tasks are, reaches its tasks
// when they are restored; and the next restart restores the names again.
func TestABindThatRacesARestartReachesTheTasks(t *testing.T) {
	fr := newFakeRunner()
	l1, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l1)
	realm := newNamed(t, root, `{"name":"grow","bind":["`+TaskService+`"]}`)
	a := spawnIn(t, root, `{"realm":"grow","image":"img"}`)
	b := spawnIn(t, socketCaller(socketOf(dir, a)), `{"image":"img"}`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	bound := false
	l2 := relink(t, fr, l1, afterRestoreOf(&realm, func(l *Linker) {
		bound = true
		// The host is served once New returns; here the Bind is the
		// Linker's own call, as the host's would be.
		if _, err := l.bind(t.Context(), nil, l.root, bindInput{Realm: "grow", Bind: boundNames{"anthropic": serviceA}}); err != nil {
			t.Error(err)
		}
	}))
	if !bound {
		t.Fatal("the hook never ran")
	}
	for _, id := range []string{a, b} {
		if got := heldNames(t, socketCaller(socketOf(dir, id))); !slices.Equal(got, []string{"anthropic", TaskService}) {
			t.Fatalf("task %s holds %v", id, got)
		}
	}
	if err := l2.Close(); err != nil {
		t.Fatal(err)
	}
	relink(t, fr, l1, nil)
	for _, id := range []string{a, b} {
		if got := heldNames(t, socketCaller(socketOf(dir, id))); !slices.Equal(got, []string{"anthropic", TaskService}) {
			t.Fatalf("after a second restart task %s holds %v", id, got)
		}
	}
}

// A Bind of a realm that is being removed answers as a realm that does not
// exist.
func TestABindOfARealmThatGoesIsRefused(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"grow"}`)
	release := make(chan struct{})
	stopping := make(chan struct{})
	fr.mu.Lock()
	fr.beforeStop = func(string) {
		close(stopping)
		<-release
	}
	fr.mu.Unlock()
	done := make(chan answer)
	go func() { done <- removeOf(t, root, "grow") }()
	<-stopping
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"grow","bind":["`+serviceA+`"]}`), http.StatusNotFound, service.NotFound)
	close(release)
	<-done
}
