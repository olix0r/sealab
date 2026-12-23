package linker

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
)

// Output with follow asks the Runner to follow, and a call without it asks for
// the kept bytes alone.
func TestOutputPassesFollowToTheRunnerAndNothingElseChanges(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	inside := socketCaller(socketOf(dir, startTask(t, root, spawning)))
	newBelow(t, inside, `{"name":"mine"}`)
	id := spawnIn(t, inside, `{"realm":"mine","image":"img","label":"o"}`)
	l.mu.Lock()
	scope := l.realms[id].parent.path
	l.mu.Unlock()
	for body, want := range map[string]string{
		`{"realm":"mine","task":"o","follow":true}`:          `{"id":"` + id + `","follow":true,"stream":"stdout"}`,
		`{"realm":"mine","task":"o","from":7}`:               `{"id":"` + id + `","from":7,"stream":"stdout"}`,
		`{"realm":"mine","task":"o","from":7,"follow":true}`: `{"id":"` + id + `","from":7,"follow":true,"stream":"stdout"}`,
		`{"realm":"mine","task":"o","follow":false}`:         `{"id":"` + id + `","stream":"stdout"}`,
		`{"realm":"mine","task":"o"}`:                        `{"id":"` + id + `","stream":"stdout"}`,
	} {
		a := mustCall(t, inside, "POST", taskSvc+"/Output", body)
		if wantBody := "/" + runner.ReadService + "/Output " + scope.String() + " " + want; a.status != http.StatusOK || string(a.body) != wantBody {
			t.Fatalf("%s: answer %d %q, want %q", body, a.status, a.body, wantBody)
		}
	}
	wantCodeOf(t, mustCall(t, inside, "POST", taskSvc+"/Output", `{"task":"o","follow":"yes"}`), http.StatusBadRequest, "invalid_argument")
	wantCodeOf(t, mustCall(t, inside, "POST", taskSvc+"/Output", `{"task":"o","from":"7"}`), http.StatusBadRequest, "invalid_argument")
}

// A followed call is bound by the stillness of a call as every call is:
// a task that is silent for longer than the stillness is cut, and the caller
// sees a stream that ends with no last chunk, so that it asks again. The
// Runner is behind a socket, as in
// TestAFollowedOutputThatTheRunnerCutsReachesTheCallerAsACut, because the
// stillness binds a call that passes through Upstream.
//
// The stillness binds each call on a socket, and on a busy machine a Spawn can
// be silent for longer. So the root makes the realm and the task, in process,
// and the followed call is the one call on the socket. The task is silent until
// the cut ends its call, and prints again only when no cut comes.
func TestAFollowedOutputThatIsSilentForTheStillnessIsCut(t *testing.T) {
	const still, silent = 200 * time.Millisecond, 5 * time.Second
	read := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The server sees that the caller goes only after the whole body.
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, "a")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(silent):
			io.WriteString(w, "b")
		}
	})
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) { c.Read, c.stillTimeout = Upstream(serveUnix(t, read)), still })
	root := rootCaller(l)
	newWords(t, root, `{"name":"above","bind":`+spawning+`}`, "img")
	caller := spawnIn(t, root, `{"realm":"above","image":"img"}`)
	newWords(t, root, `{"name":"above/mine"}`, "img")
	spawnIn(t, root, `{"realm":"above/mine","image":"img","label":"o"}`)
	inside := socketCaller(socketOf(dir, caller))
	a, err := inside("POST", taskSvc+"/Output", `{"realm":"mine","task":"o","follow":true}`)
	if err == nil || strings.Contains(string(a.body), "b") {
		t.Fatalf("a followed call that is silent for %v: %v, %d %q; want a cut before the next byte", silent, err, a.status, a.body)
	}
}

// A followed answer that the Runner cuts reaches the caller as a cut, and not
// as a clean end. The Runner is behind a socket, so that the answer passes
// through Upstream: a handler that the Linker calls in process would carry its
// own abort to the caller, and the test would not hold Upstream's.
func TestAFollowedOutputThatTheRunnerCutsReachesTheCallerAsACut(t *testing.T) {
	read := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "a")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	})
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) { c.Read = Upstream(serveUnix(t, read)) })
	root := rootCaller(l)
	inside := socketCaller(socketOf(dir, startTask(t, root, spawning)))
	newBelow(t, inside, `{"name":"mine"}`)
	spawnIn(t, inside, `{"realm":"mine","image":"img","label":"o"}`)
	a, err := inside("POST", taskSvc+"/Output", `{"realm":"mine","task":"o","follow":true}`)
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("a cut followed call: error %v, want a stream that ends with no last chunk (%d %q)", err, a.status, a.body)
	}
}
