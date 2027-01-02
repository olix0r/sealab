package linker

import (
	"net/http"
	"strings"
	"testing"
)

// lockedBehindALongerBind is the tree of a locked realm whose path takes a
// longer bind: /x of top/up/mid/low takes the bind /s/more of top/up/mid, and
// not its bind /s. The set blue has a daemon that serves git, so a change of
// /s or of what /s leads to can put /s/more below a server. below names the
// daemon's realm, q the right side of /q of top/up, and also more binds of
// top/up.
func lockedBehindALongerBind(t *testing.T, blue, up, upBinds, s string) *lockFixture {
	t.Helper()
	f := newTreeFixture(t)
	make := func(body string) {
		t.Helper()
		callOK(t, f.task, "/sys/realm/New", body)
	}
	// The maker of up lends it the sets of its own realm.
	if blue == "top/blue" {
		make(`{"name":"blue","images":{"img":"img"}}`)
		callOK(t, f.task, "/sys/realm/Bind", `{"bind":{"/blue":"./blue","/good":"./good"}}`)
	}
	make(`{"name":"up","images":{"img":"img"},"bind":["/sys/realm","/sys/task"]}`)
	if blue == "top/up/blue" {
		make(`{"name":"up/blue","images":{"img":"img"}}`)
		make(`{"name":"up/good"}`)
	}
	callOK(t, f.root, taskSvc+"/NewDaemon", `{"name":"git","realm":"`+blue+`","image":"img","serve":["git"]}`)
	callOK(t, f.task, "/sys/realm/Bind", `{"realm":"`+up+`","bind":`+upBinds+`}`)
	make(`{"name":"up/mid","images":{"img":"img"},"bind":{"/s":"` + s + `","/s/more":"/b"}}`)
	make(`{"name":"up/mid/low","images":{"img":"img"},"bind":{"/x":"/s/more"}}`)
	f.lockBelow(t, "top/up/mid/low", daemonStopped)
	return f
}

// The lock refuses a change after which a bind on the way up from a locked
// realm is below a server, though no path of the locked realm takes the bind
// that changes.
func TestTheLockRefusesAChangeThatPutsABindOnTheWayUpBelowAServer(t *testing.T) {
	for _, c := range []struct {
		name, blue, binds, s, call string
		own                        bool
	}{
		{"a moved bind", "top/blue", `{"/q":"/blue","/b":"/good"}`, "/q",
			`{"realm":"up","bind":{"/q":"/blue/git"}}`, false},
		{"an unbind that uncovers a server", "top/blue", `{"/q":"/blue","/q/git":"/good","/b":"/good"}`, "/q/git",
			`{"realm":"up","unbind":{"bind":["/q/git"]}}`, false},
		{"a bind of its own that moves", "top/up/blue", `{"/q":"./blue","/b":"./good"}`, "/q",
			`{"exact":true,"bind":{"/q":"./blue/git","/b":"./good"}}`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			up := "up"
			f := lockedBehindALongerBind(t, c.blue, up, c.binds, c.s)
			caller := f.task
			if c.own {
				caller = socketCaller(socketOf(f.dir, spawnIn(t, f.root, `{"realm":"top/up","image":"img"}`)))
			}
			a := mustCall(t, caller, "POST", "/sys/realm/Bind", c.call)
			wantCodeOf(t, a, http.StatusForbidden, "permission_denied")
			why := callOK(t, f.root, realmSvc+"/Explain", `{"realm":"top/up/mid/low","path":"/x"}`)
			if why["end"] != "set" {
				t.Errorf("Explain of /x of the locked realm is %v", why)
			}
			// The host passes the lock.
			if !c.own {
				callOK(t, f.root, realmSvc+"/Bind", strings.Replace(c.call, `"realm":"up"`, `"realm":"top/up"`, 1))
			}
		})
	}
}

// A change that puts a bind below a server waits for a task whose path takes
// that bind, though the task's path does not take the bind that changes.
func TestAChangeThatPutsABindOfARunningPathBelowAServerWaitsForTheTask(t *testing.T) {
	for _, c := range []struct{ name, up, s, call string }{
		{"an added bind", `{"/q":"/blue","/b":"/good"}`, "/q/z",
			`{"realm":"up","bind":{"/q/z":"/blue/git"}}`},
		{"an unbind that uncovers a server", `{"/q":"/blue","/q/git":"/good","/b":"/good"}`, "/q/git",
			`{"realm":"up","unbind":{"bind":["/q/git"]}}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newServeFixture(t)
			root := rootCaller(f.l)
			f.realms(t, "b", "g")
			f.daemonIn(t, "b", "git", "git")
			f.daemonIn(t, "g", "w", "w")
			callOK(t, root, realmSvc+"/Bind", `{"bind":{"/blue":"./b","/good":"./g"}}`)
			newNamed(t, root, `{"name":"up","bind":`+c.up+`}`)
			newNamed(t, root, `{"name":"up/mid","bind":{"/s":"`+c.s+`","/s/more":"/b"}}`)
			newNamed(t, root, `{"name":"up/mid/low","bind":{"/x":"/s/more"}}`)
			task := f.taskIn(t, "up/mid/low")
			reaches(t, task, "/x/w/Call", "g /w/Call")
			a := mustCall(t, root, "POST", realmSvc+"/Bind", c.call)
			wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
			if !strings.Contains(string(a.body), "runs in the realm up/mid/low") {
				t.Errorf("the refusal is %s", a.body)
			}
			reaches(t, task, "/x/w/Call", "g /w/Call")
			stopAll(t, root, "up/mid/low")
			callOK(t, root, realmSvc+"/Bind", c.call)
			reaches(t, f.taskIn(t, "up/mid/low"), "/x/w/Call", "unavailable")
		})
	}
}
