package linker

import (
	"net/http"
	"testing"
)

// A restore leaves each bind as its record holds it, so no call reaches a
// server that the bind does not name.

// A set stays a set, and does not become the server that the realm binds for
// itself at a name of the set.
func TestARestoreKeepsABindToASet(t *testing.T) {
	f := newServeFixture(t)
	newNamed(t, rootCaller(f.l), `{"name":"svc","bind":["sealab.realm"]}`)
	f.realms(t, "svc/bsky")
	f.daemonIn(t, "svc/bsky", "read", "read")
	f.daemonIn(t, "svc/bsky", "secret", "secret")
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"bind":{"/lib":"./svc/bsky"}}`)
	newNamed(t, rootCaller(f.l), `{"name":"r","bind":{"/b":"/lib"}}`)
	callOK(t, f.taskIn(t, "svc"), realmSvc+"/Bind", `{"bind":{"/bsky":"./bsky/secret"}}`)
	task := f.taskIn(t, "r")
	reaches(t, task, "/b/read/Call", "svc/bsky /read/Call")
	f.restart(t, nil)
	reaches(t, task, "/b/read/Call", "svc/bsky /read/Call")
}

// A bind to a realm of a realm does not move to the server that the realm
// between binds under the same name.
func TestARestoreKeepsABindToARealmThatABindNames(t *testing.T) {
	f := newServeFixture(t)
	f.realms(t, "o", "o/r", "o/r/x")
	f.daemonIn(t, "o/r/x", "q", "q")
	f.daemonIn(t, "o/r/x", "s", "s")
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"o","bind":{"/v":"./r/x"}}`)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"o/r","bind":{"/x":"./x/s"}}`)
	task := f.taskIn(t, "o")
	reaches(t, task, "/v/q/Call", "o/r/x /q/Call")
	f.restart(t, nil)
	reaches(t, task, "/v/q/Call", "o/r/x /q/Call")
}

// A removed daemon is not replaced by what its realm then binds under its name.
func TestARestoreGivesTheNameOfARemovedDaemonToNoOtherServer(t *testing.T) {
	f := newServeFixture(t)
	f.realms(t, "o", "o/r", "o/r/x")
	d := f.daemonIn(t, "o/r", "q", "q")
	f.daemonIn(t, "o/r/x", "s", "s")
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"o","bind":{"/v":"./r/q"}}`)
	callOK(t, rootCaller(f.l), taskSvc+"/RemoveDaemon", `{"realm":"o/r","daemon":"`+d+`"}`)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"o/r","bind":{"/q":"./x/s"}}`)
	task := f.taskIn(t, "o")
	reaches(t, task, "/v/Call", "unavailable")
	f.restart(t, nil)
	reaches(t, task, "/v/Call", "unavailable")
}

// A daemon that is removed after the first restore is not replaced, at a later
// restore, by what its realm then binds under its name.
func TestASecondRestoreGivesTheNameOfARemovedDaemonToNoOtherServer(t *testing.T) {
	f := newServeFixture(t)
	f.realms(t, "o", "o/r", "o/r/x")
	d := f.daemonIn(t, "o/r", "q", "q")
	f.daemonIn(t, "o/r/x", "s", "s")
	f.restart(t, map[string]map[string]any{realmIDOf(t, f.l, "o"): {"own": map[string]string{"e": "r/q"}}})
	task := f.taskIn(t, "o")
	reaches(t, task, "/e/Call", "o/r /q/Call")
	callOK(t, rootCaller(f.l), taskSvc+"/RemoveDaemon", `{"realm":"o/r","daemon":"`+d+`"}`)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"o/r","bind":{"/q":"./x/s"}}`)
	reaches(t, task, "/e/Call", "unavailable")
	f.restart(t, nil)
	reaches(t, task, "/e/Call", "unavailable")
}

// The same holds for the record of the root.
func TestASecondRestoreGivesAPathOfTheRootToNoOtherServer(t *testing.T) {
	f := newServeFixture(t)
	f.realms(t, "r", "r/x")
	d := f.daemonIn(t, "r", "q", "q")
	f.daemonIn(t, "r/x", "s", "s")
	// The root's record is there, and a realm holds its name.
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"bind":{"/lib":"./r/q"}}`)
	newNamed(t, rootCaller(f.l), `{"name":"k","bind":{"/v":"/lib"}}`)
	f.restart(t, map[string]map[string]any{rootRecordID: {"own": map[string]string{"lib": "r/q"}}})
	task := f.taskIn(t, "k")
	reaches(t, task, "/v/Call", "r /q/Call")
	callOK(t, rootCaller(f.l), taskSvc+"/RemoveDaemon", `{"realm":"r","daemon":"`+d+`"}`)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"r","bind":{"/q":"./x/s"}}`)
	reaches(t, task, "/v/Call", "unavailable")
	f.restart(t, nil)
	reaches(t, task, "/v/Call", "unavailable")
}

// A path that a set of the root does not hold is not found, as in a set of a
// realm below, and no longer bind is below a server there.
func TestAPathThatASetOfTheRootDoesNotHoldIsNotFound(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "q", "q")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/lib/a":"./svc/q"}}`)
	// A longer bind below a path that the set of the root does not hold.
	newNamed(t, root, `{"name":"r","bind":{"/s":"/lib","/s/x/y":"/test.B"}}`)
	task := f.taskIn(t, "r")
	reaches(t, task, "/s/a/Call", "svc /q/Call")
	reaches(t, task, "/s/b/Call", "not_found")
	reaches(t, task, "/s/x/y/Call", hostAnswer("test.B", "/Call"))
	wantCodeOf(t, mustCall(t, task, "GET", "/s/b", ""), http.StatusNotFound, "not_found")
	if got := callOK(t, root, realmSvc+"/Explain", `{"realm":"r","path":"/s/b"}`)["end"]; got != "not_found" {
		t.Errorf("Explain of /s/b ends at %v, want not_found", got)
	}
	// A change of the root that moves the set is taken.
	callOK(t, root, realmSvc+"/Bind", `{"exact":true,"bind":{"/lib/a":"./svc"},"images":{"i":"localhost/i","img":"localhost/img","img2":"localhost/img2"}}`)
	reaches(t, task, "/s/x/y/Call", hostAnswer("test.B", "/Call"))
}

// A service of the host that takes the name of a set of the root is a server:
// it takes each path below it that the root does not bind.
func TestAServiceOfTheHostTakesThePathsThatASetOfItsNameDoesNotHold(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "q", "q")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/lib/a":"./svc/q"}}`)
	newNamed(t, root, `{"name":"r","bind":{"/s":"/lib"}}`)
	task := f.taskIn(t, "r")
	reaches(t, task, "/s/b/Call", "not_found")
	f.l.host.(*fakeHost).put("lib", answering("lib"))
	if a := mustCall(t, task, "POST", "/s/b/Call", `{}`); a.status != http.StatusOK {
		t.Errorf("POST /s/b/Call answers %d %s, want the service of the host", a.status, a.body)
	}
}

// Explain of a given path that is a set says set.
func TestExplainOfAGivenPathThatIsASet(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "q", "q")
	newNamed(t, root, `{"name":"r","bind":{"/s":"./svc","/lib/a":"/test.A"}}`)
	for _, path := range []string{"/s", "/lib"} {
		if got := callOK(t, root, realmSvc+"/Explain", `{"realm":"r","path":"`+path+`"}`)["end"]; got != "set" {
			t.Errorf("Explain of %s ends at %v, want set", path, got)
		}
	}
}

// A bind that a realm below holds under a longer bind of the realm between does
// not reach the path that the longer bind takes, so it does not wait.
func TestABindDoesNotWaitForATaskBehindALongerBind(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/y")
	f.daemonIn(t, "svc/y", "q", "q")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/m":"./svc"}}`)
	newNamed(t, root, `{"name":"z","bind":["/m"]}`)
	newNamed(t, root, `{"name":"z/f","bind":{"/m":"/m","/m/x":"/m/y"}}`)
	newNamed(t, root, `{"name":"z/f/k","bind":{"/v":"/m/x"}}`)
	f.taskIn(t, "z/f/k")
	bindTaken(t, root, `{"realm":"z","bind":{"/m/x":"/test.A"}}`)
}

// A task that reaches the added path through a shorter bind of the realm
// between waits.
func TestABindWaitsForATaskThatReachesThePathThroughTheRealmBetween(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc", "svc/y")
	f.daemonIn(t, "svc/y", "q", "q")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/m":"./svc"}}`)
	newNamed(t, root, `{"name":"z","bind":["/m"]}`)
	newNamed(t, root, `{"name":"z/f","bind":["/m"]}`)
	newNamed(t, root, `{"name":"z/f/k","bind":{"/v":"/m/x"}}`)
	f.taskIn(t, "z/f/k")
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"z","bind":{"/m/x":"/test.A"}}`)
	wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
}

// Show of a task says that its names are local.
func TestShowOfATaskSaysThatItsNamesAreLocal(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "r")
	for body, want := range map[string]any{
		`{"realm":"r","image":"img","serve":["mail"],"local":true}`: true,
		`{"realm":"r","image":"img","serve":["post"]}`:              nil,
	} {
		id := spawnIn(t, root, body)
		if got := callOK(t, root, taskSvc+"/Show", `{"realm":"r","task":"`+id+`"}`)["local"]; got != want {
			t.Errorf("Show of the task of %s gives local %v, want %v", body, got, want)
		}
	}
}

// A name that a realm keeps with the empty target is a bind to ./NAME: a daemon
// that then serves it with local is reached there. The maker of the realm binds
// a name that a local daemon alone serves.
func TestALocalDaemonIsReachedAtANameThatItsRealmKept(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"r"}`)
	d := f.daemonIn(t, "r", "one", "inbox")
	newNamed(t, root, `{"name":"r/k","bind":["/inbox"]}`)
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"realm":"r","daemon":"`+d+`"}`)
	d = callOK(t, root, taskSvc+"/NewDaemon", `{"name":"two","realm":"r","image":"img","args":["run"],"serve":["inbox","outbox"],"local":true}`)["id"].(string)
	f.daemonLive(t, d)
	f.bind(t, d, "inbox", answersOK)
	if a := mustCall(t, f.taskIn(t, "r"), "POST", "/inbox/Call", `{}`); a.status != http.StatusOK {
		t.Errorf("POST /inbox/Call answers %d %s, want the daemon", a.status, a.body)
	}
	bindTaken(t, root, `{"realm":"r","bind":{"/outbox":"/test.A"}}`)
}
