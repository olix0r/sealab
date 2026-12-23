package linker

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// removedTask makes a task, lets the Runner end it, and returns its id.
func removedTask(t *testing.T, fr *fakeRunner, root caller, label string) string {
	t.Helper()
	id := spawnIn(t, root, `{"realm":"a","image":"img","label":"`+label+`"}`)
	endRun(fr, id, "exited", ptr(0))
	return id
}

// holdingWait waits until the Linker holds a Wait of a call, which is a Wait
// with a time to hold.
func holdingWait(t *testing.T, fr *fakeRunner) {
	t.Helper()
	waitFor(t, func() bool {
		return slices.ContainsFunc(fr.callLog(), func(c string) bool { return strings.HasPrefix(c, "Wait ") && !strings.HasSuffix(c, " 0") })
	})
}

// A call of Wait that comes after the removal answers not_found, by id and by
// label.
func TestWaitOfARemovedTaskIsNotFound(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newImgs(t, root, `{"name":"a"}`)
	id := removedTask(t, fr, root, "k")
	callOK(t, root, taskSvc+"/Remove", `{"task":"`+id+`"}`)
	for _, body := range []string{`{"task":"` + id + `","timeout_seconds":5}`, `{"realm":"a","task":"k"}`} {
		wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Wait", body), http.StatusNotFound, service.NotFound)
	}
}

// A Wait that is open when the removal lands ends with not_found, and does not
// hold for the rest of its time.
func TestAnOpenWaitEndsWhenTheTaskIsRemoved(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newImgs(t, root, `{"name":"a"}`)
	id := spawnIn(t, root, `{"realm":"a","image":"img","label":"k"}`)
	answered := make(chan answer, 1)
	go func() {
		answered <- mustCall(t, root, "POST", taskSvc+"/Wait", `{"task":"`+id+`","timeout_seconds":30}`)
	}()
	holdingWait(t, fr)
	endRun(fr, id, "exited", ptr(0))
	callOK(t, root, taskSvc+"/Remove", `{"task":"`+id+`"}`)
	fr.emit(runner.Event{ID: id, State: "exited", ExitCode: ptr(0), Reason: "self"})
	select {
	case a := <-answered:
		wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
	case <-time.After(10 * time.Second):
		t.Fatal("the open Wait did not end after the removal")
	}
}

// A call of Output that comes after the removal answers not_found, by id and
// by label, with follow and without it.
func TestOutputOfARemovedTaskIsNotFound(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newImgs(t, root, `{"name":"a"}`)
	id := removedTask(t, fr, root, "k")
	callOK(t, root, taskSvc+"/Remove", `{"task":"`+id+`"}`)
	for _, body := range []string{`{"task":"` + id + `"}`, `{"realm":"a","task":"k","follow":true}`} {
		wantCodeOf(t, mustCall(t, root, "POST", taskSvc+"/Output", body), http.StatusNotFound, service.NotFound)
	}
}

// A followed Output that is open when the removal lands is the Runner's
// stream: the Linker passes it through and ends it when the Runner does.
func TestAnOpenFollowedOutputEndsWithTheRunnersStreamWhenTheTaskIsRemoved(t *testing.T) {
	opened, release := make(chan struct{}), make(chan struct{})
	read := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "a")
		w.(http.Flusher).Flush()
		close(opened)
		<-release
	})
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, func(c *Config) { c.Read = Upstream(serveUnix(t, read)) })
	root := rootCaller(l)
	newImgs(t, root, `{"name":"a"}`)
	id := spawnIn(t, root, `{"realm":"a","image":"img","label":"k"}`)
	answered := make(chan answer, 1)
	go func() {
		answered <- mustCall(t, root, "POST", taskSvc+"/Output", `{"task":"`+id+`","follow":true}`)
	}()
	<-opened
	endRun(fr, id, "exited", ptr(0))
	callOK(t, root, taskSvc+"/Remove", `{"task":"`+id+`"}`)
	close(release)
	select {
	case a := <-answered:
		if a.status != http.StatusOK || string(a.body) != "a" {
			t.Fatalf("the open follow answered %d %q, want 200 and the bytes that the Runner sent", a.status, a.body)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the open follow did not end after the removal")
	}
}
