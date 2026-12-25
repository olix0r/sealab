package linker

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

// GET of a set lists each bind below it, in the realm that binds and in a realm
// below that holds the set, and GET / lists each: a bind that goes on below a
// server has the description that the server gives of its path.
func TestGETOfASetListsABindThatGoesOnBelowAServer(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "o", "o/r")
	f.daemonIn(t, "o/r", "q", "q")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/b":"./r"}}`)
	newNamed(t, root, `{"name":"o/k","bind":{"/w/v":"/b/q"}}`)
	newNamed(t, root, `{"name":"o/k/j","bind":{"/z":"/w"}}`)
	k, j := f.taskIn(t, "o/k"), f.taskIn(t, "o/k/j")
	// The daemon makes /b a server of o.
	f.daemonIn(t, "o", "r", "r")
	for _, x := range []struct {
		c          caller
		from, path string
	}{{k, "/", "/w/v"}, {k, "/w", "/w/v"}, {j, "/z", "/z/v"}, {j, "/", "/z/v"}} {
		a := mustCall(t, x.c, "GET", x.from, "")
		if !strings.Contains(string(a.body), `"service":"`+x.path+`"`) || !strings.Contains(string(a.body), `"protocol":"x.example/r/v1"`) {
			t.Errorf("GET %s gives no description of %s: %s", x.from, x.path, a.body)
		}
	}
}

// moveFixture has o, whose tasks call the realm service, over o/r, which serves
// q, and o/r/x, which serves nothing.
func moveFixture(t *testing.T) (*serveFixture, caller) {
	t.Helper()
	f := newServeFixture(t)
	newNamed(t, rootCaller(f.l), `{"name":"o","bind":["sealab.realm","sealab.task"]}`)
	f.realms(t, "o/r", "o/r/x")
	f.daemonIn(t, "o/r", "q", "q")
	return f, f.taskIn(t, "o")
}

// A realm that moves a bind of its own gets the refusal that it gets when it
// takes the bind away, and a realm below reaches what it reached.
func TestAnOwnBindMovesNoBindFromUnderARealmBelow(t *testing.T) {
	for name, x := range map[string]struct{ binds, below, move string }{
		// The realm below holds the path, and its own realm below holds it too.
		"a realm below":       {`{"/b":"./r"}`, `{"/b/q":"/b/q"}`, `{"/b":"./r/x"}`},
		"two realms below":    {`{"/b":"./r"}`, `{"/b":"/b"}`, `{"/b":"./r/x"}`},
		"a set above the two": {`{"/s/b":"./r","/s/c":"./r"}`, `{"/s":"/s"}`, `{"/s/b":"./r/x","/s/c":"./r"}`},
	} {
		t.Run(name, func(t *testing.T) {
			f, o := moveFixture(t)
			root := rootCaller(f.l)
			callOK(t, o, realmSvc+"/Bind", `{"bind":`+x.binds+`}`)
			newNamed(t, root, `{"name":"o/k","bind":`+x.below+`}`)
			holder, path := "o/k", "/b/q"
			switch name {
			case "two realms below":
				newNamed(t, root, `{"name":"o/k/j","bind":["/b/q"]}`)
				holder = "o/k/j"
			case "a set above the two":
				newNamed(t, root, `{"name":"o/k/j","bind":["/s/b/q"]}`)
				holder, path = "o/k/j", "/s/b/q"
			}
			below := f.taskIn(t, holder)
			move := mustCall(t, o, "POST", realmSvc+"/Bind", `{"exact":true,"bind":`+x.move+`}`)
			wantCodeOf(t, move, http.StatusBadRequest, "invalid_argument")
			// Over a set, the removal of the one bind takes no name above the
			// path of the realm below, so there is no refusal to compare.
			if name != "a set above the two" {
				wantIdentical(t, move, mustCall(t, o, "POST", realmSvc+"/Bind", `{"exact":true}`))
			}
			reaches(t, below, path+"/Call", "o/r /q/Call")
		})
	}
}

// The maker that moves a bind of a realm gets the refusal that it gets when the
// bind goes. New refuses the path that the move would have left.
func TestAMakerMovesNoBindFromUnderARealmBelow(t *testing.T) {
	f, _ := moveFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"m","bind":{"/b":"./o/r"}}`)
	newNamed(t, root, `{"name":"m/k","bind":["/b/q"]}`)
	stopAll(t, root, "m")
	gone := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"m","exact":true,"images":{"img":"img"}}`)
	wantCodeOf(t, gone, http.StatusBadRequest, "invalid_argument")
	wantIdentical(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"m","exact":true,"images":{"img":"img"},"bind":{"/b":"./o/r/x"}}`), gone)
	reaches(t, f.taskIn(t, "m/k"), "/b/q/Call", "o/r /q/Call")

	// A bind of the realm's own, which the maker moves. The maker cannot take
	// it away, and gets the words of a bind that it can.
	stopAll(t, root, "m")
	stopAll(t, root, "o")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/b":"./r"}}`)
	newNamed(t, root, `{"name":"o/k","bind":["/b/q"]}`)
	moved := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"o","exact":true,"images":{"img":"img"},"bind":{"sealab.realm":"sealab.realm","sealab.task":"sealab.task","/b":"./r/x"}}`)
	wantCodeOf(t, moved, http.StatusBadRequest, "invalid_argument")
	if want := "the realm o/k below would lose what it holds through the realm above: its name /b/q is bound to /b/q, which its source does not hold"; messageOf(moved) != want {
		t.Errorf("the refusal says %q, want %q", messageOf(moved), want)
	}
	if got := bindsOf(t, root, "o"); !slices.Contains(got, "/b=./r") {
		t.Errorf("Show of o gives %v, want /b=./r", got)
	}
}

// A name of the root goes when a realm holds it, so the root moves one too.
func TestTheRootMovesABindThatARealmHolds(t *testing.T) {
	f, _ := moveFixture(t)
	root := rootCaller(f.l)
	for _, body := range []string{`{"exact":true,"images":{"img":"localhost/img"}}`, `{"exact":true,"images":{"img":"localhost/img"},"bind":{"/rb":"./o/r/x"}}`} {
		callOK(t, root, realmSvc+"/Bind", `{"bind":{"/rb":"./o/r"}}`)
		if body == `{"exact":true,"images":{"img":"localhost/img"}}` {
			newNamed(t, root, `{"name":"h","bind":["/rb/q"]}`)
		}
		callOK(t, root, realmSvc+"/Bind", body)
	}
	reaches(t, f.taskIn(t, "h"), "/rb/q/Call", "unavailable")
}

// The refusal of a local path names the local path of a server or a realm that
// the bind that it met leads to, wherever on the way up that path starts.
func TestARefusalNamesALocalPathThatStartsAboveTheReader(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"o","bind":["sealab.realm","sealab.task"]}`)
	f.realms(t, "o/r", "o/k", "o/k/j")
	f.daemonIn(t, "o/r", "q", "q")
	f.daemonIn(t, "o/k/j", "s", "s")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/rb":"./o/r"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/h":"/rb","/g":"./k/j"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"o/k","bind":{"/b":"/g","/e":"/h"}}`)
	for _, c := range []struct{ realm, to, want string }{
		// The path starts at the root, and goes through o.
		{"o", "./h", "./h meets the bind of /h, and a local path reads no bind: give ./r"},
		// The path starts at o, and goes through o/k.
		{"o", "./k/b", "./k/b meets the bind of /b of the realm k, and a local path reads no bind: give ./k/j"},
		// The path does not go through o/k: no local path of o/k names it.
		{"o", "./k/e", "./k/e meets the bind of /e of the realm k, and a local path reads no bind: give ./r"},
	} {
		a := mustCall(t, f.taskIn(t, c.realm), "POST", realmSvc+"/Bind", `{"bind":{"/z":"`+c.to+`"}}`)
		refusedAtBind(t, a, c.to, c.want)
	}
}

// A refusal of a Bind that moves two names gives the words of the name whose
// move leaves the path with nowhere to lead.
func TestARefusedMoveNamesTheBindThatTookTheLostPath(t *testing.T) {
	f, o := moveFixture(t)
	root := rootCaller(f.l)
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/a":"./r","/b":"./r"}}`)
	newNamed(t, root, `{"name":"o/k","bind":["/a","/b/q"]}`)
	a := mustCall(t, o, "POST", realmSvc+"/Bind", `{"exact":true,"bind":{"/a":"./r/x","/b":"./r/x"}}`)
	wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
	if want := "a realm below holds /b/q, and a call cannot take away the name b above it"; messageOf(a) != want {
		t.Errorf("the refusal says %q, want %q", messageOf(a), want)
	}
}

// A stopped daemon keeps its path from a realm of its name: the path leads to
// nothing and is no set, and a longer bind below it is refused as while the
// daemon runs.
func TestAStoppedDaemonBesideARealmOfItsNameIsNoSet(t *testing.T) {
	f, o := moveFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "o/z")
	f.daemonIn(t, "o/r/x", "q", "q")
	f.daemonIn(t, "o/z", "w", "w")
	lend(t, root, "o", map[string]string{"/b": "./r/x", "/s": "./r"})
	longer := `{"realm":"o","bind":{"/b/y":"` + lentPath(t, root, "o/z/w") + `"}}`
	o = f.taskIn(t, "o")
	x := f.daemonIn(t, "o/r", "x", "x")
	newNamed(t, root, `{"name":"o/k","bind":["/b"]}`)
	k := f.taskIn(t, "o/k")
	refused := mustCall(t, root, "POST", realmSvc+"/Bind", longer)
	wantCodeOf(t, refused, http.StatusBadRequest, "invalid_argument")
	callOK(t, root, taskSvc+"/StopDaemon", `{"realm":"o/r","daemon":"`+x+`"}`)

	for _, c := range []struct {
		from         caller
		method, path string
	}{{o, "POST", "/b/Call"}, {o, "GET", "/b"}, {k, "GET", "/b"}, {o, "GET", "/s/x"}} {
		a := mustCall(t, c.from, c.method, c.path, "")
		if a.status != http.StatusServiceUnavailable {
			t.Errorf("%s %s answers %d %s, want 503", c.method, c.path, a.status, a.body)
		}
	}
	// The entry has an error and is no set.
	entryHasError(t, o, "/s", "entries", "/s/x")
	if a := mustCall(t, o, "GET", "/s", ""); strings.Contains(string(a.body), `"set"`) {
		t.Errorf("GET /s gives a set: %s", a.body)
	}
	if a := mustCall(t, root, "POST", realmSvc+"/Bind", longer); a.status != refused.status {
		t.Errorf("the longer bind answers %d %s, want %s", a.status, a.body, refused.body)
	} else {
		wantIdentical(t, a, refused)
	}
}

// A longer bind that a set gaining a server leaves below that server is no set:
// GET of it, in the realm and in a realm below, answers as a call does, and
// GET / gives it an entry with an error.
func TestALongerBindToASetBelowAServerIsNoSet(t *testing.T) {
	f, o := moveFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "o/z")
	lend(t, root, "o", map[string]string{"/b": "./r", "/b/y": "./z"})
	f.daemonIn(t, "o/z", "w", "w")
	o = f.taskIn(t, "o")
	newNamed(t, root, `{"name":"o/k","bind":{"/v":"/b/y"}}`)
	k := f.taskIn(t, "o/k")
	f.daemonIn(t, "o", "r", "r")
	for _, c := range []struct {
		from caller
		path string
	}{{o, "/b/y"}, {k, "/v"}} {
		wantCodeOf(t, mustCall(t, c.from, "POST", c.path+"/Call", ""), http.StatusServiceUnavailable, "unavailable")
		if a := mustCall(t, c.from, "GET", c.path, ""); a.status != http.StatusServiceUnavailable {
			t.Errorf("GET %s answers %d %s, want 503", c.path, a.status, a.body)
		}
		entryHasError(t, c.from, "/", "services", c.path)
	}
}

// A removal that leaves a set above a path that a realm below holds, and takes
// the path, is refused.
func TestARemovalThatLeavesASetStrandsNoRealmBelow(t *testing.T) {
	f, o := moveFixture(t)
	root := rootCaller(f.l)
	callOK(t, o, realmSvc+"/Bind", `{"bind":{"/s/b":"./r","/s/c":"./r"}}`)
	newNamed(t, root, `{"name":"o/k","bind":["/s"]}`)
	newNamed(t, root, `{"name":"o/k/j","bind":["/s/b/q"]}`)
	j := f.taskIn(t, "o/k/j")
	wantCodeOf(t, mustCall(t, o, "POST", realmSvc+"/Bind", `{"exact":true,"bind":{"/s/c":"./r"}}`), http.StatusBadRequest, "invalid_argument")
	reaches(t, j, "/s/b/q/Call", "o/r /q/Call")
}

// A Bind that makes a server of a set above the left side of a bind of a realm
// below is refused, as New refuses the two binds, and the realm below reaches
// what it reached. The right sides of that realm lead where they led.
func TestABindMakesNoServerAboveALongerBindOfARealmBelow(t *testing.T) {
	const set, server = `{"/b":"./r"}`, `{"/b":"./r/q"}`
	for name, x := range map[string]struct {
		// binds is the Bind that binds the set, move the one that moves it, and
		// realm the realm below that holds below.
		binds, move, realm, below string
		// own says that a task of o calls, and not the root.
		own bool
	}{
		"an own Bind":      {`{"bind":` + set + `}`, `{"exact":true,"bind":` + server + `}`, "o/k", `{"/v":"/b","/v/y":"./z/w"}`, true},
		"a maker's Bind":   {`{"realm":"o","bind":` + set + `}`, `{"realm":"o","exact":true,"images":{"img":"img"},"bind":{"sealab.realm":"sealab.realm","sealab.task":"sealab.task","/b":"./r/q"}}`, "o/k", `{"/v":"/b","/v/y":"./z/w"}`, false},
		"the root":         {`{"bind":{"/b":"./o/r"}}`, `{"exact":true,"images":{"img":"localhost/img"},"bind":{"/b":"./o/r/q"}}`, "h", `{"/v":"/b","/v/y":"./o/z/w"}`, false},
		"a given path":     {`{"bind":{"/b":"./r","/c":"./z"}}`, `{"exact":true,"bind":{"/b":"./r/q","/c":"./z"}}`, "o/k", `{"/v":"/b","/v/y":"/c/w"}`, true},
		"two realms below": {`{"bind":` + set + `}`, `{"exact":true,"bind":` + server + `}`, "o/k/j", `{"/v":"/b","/v/y":"./z/w"}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			f, o := moveFixture(t)
			root := rootCaller(f.l)
			f.realms(t, "o/z")
			f.daemonIn(t, "o/z", "w", "w")
			by := root
			if x.own {
				by = o
			}
			callOK(t, by, realmSvc+"/Bind", x.binds)
			below := x.below
			if x.realm == "o/k/j" {
				// The local path of j starts at k, so k holds the set and w.
				newNamed(t, root, `{"name":"o/k","bind":{"/b":"/b","/c":"./z"}}`)
				below = `{"/v":"/b","/v/y":"/c/w"}`
			}
			newNamed(t, root, `{"name":"`+x.realm+`","bind":`+below+`}`)
			holder := f.taskIn(t, x.realm)
			reaches(t, holder, "/v/y/Call", "o/z /w/Call")
			stopAll(t, root, x.realm)
			// A maker's Bind that moves a name waits for the daemons of o too.
			want := "o/z /w/Call"
			if name == "a maker's Bind" {
				stopAll(t, root, "o")
				want = "unavailable"
			}
			a := mustCall(t, by, "POST", realmSvc+"/Bind", x.move)
			wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
			if want := "its bind of /v/y is below /v, which leads to a server"; !strings.HasSuffix(messageOf(a), want) {
				t.Errorf("the refusal says %q, want the end %q", messageOf(a), want)
			}
			reaches(t, f.taskIn(t, x.realm), "/v/y/Call", want)
		})
	}
}

// hiddenFixture is moveFixture with o/z, which serves w. The maker of o binds
// /b=./r, /b/y=./z and /c=./z/w. below makes the realms below while /b is a
// set, and then a daemon that serves r starts in o: /b is a server, and /b/y
// leads nowhere.
func hiddenFixture(t *testing.T, below func(root caller)) (*serveFixture, caller) {
	t.Helper()
	f, _ := moveFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "o/z")
	f.daemonIn(t, "o/z", "w", "w")
	lend(t, root, "o", map[string]string{"/b": "./r", "/b/y": "./z", "/c": "./z/w"})
	o := f.taskIn(t, "o")
	below(root)
	f.daemonIn(t, "o", "r", "r")
	return f, o
}

// A source lends no path below a bind that leads through a bind below a server:
// such a bind leads to nothing, and to no set.
func TestASourceLendsNoPathBelowABindThatIsBelowAServer(t *testing.T) {
	f, _ := hiddenFixture(t, func(root caller) {
		newNamed(t, root, `{"name":"o/k","bind":{"/v":"/b/y","/s/v":"/b/y"}}`)
		newNamed(t, root, `{"name":"o/k/j","bind":["/v"]}`)
	})
	root := rootCaller(f.l)
	k := f.taskIn(t, "o/k")
	reaches(t, k, "/v/w/Call", "unavailable")
	for _, to := range []string{"/v/w", "/s/v/w"} {
		for _, body := range []struct{ path, body string }{
			{"/New", `{"name":"o/k/n","bind":{"/m":"` + to + `"}}`},
			{"/Bind", `{"realm":"o/k/j","bind":{"/m":"` + to + `"}}`},
		} {
			a := mustCall(t, root, "POST", realmSvc+body.path, body.body)
			wantCodeOf(t, a, http.StatusNotFound, "not_found")
		}
	}
	// The source holds the bind, and lends it.
	newNamed(t, root, `{"name":"o/k/n","bind":{"/m":"/v"}}`)
}

// A path that leads through a bind below a server leads nowhere. A change that
// keeps it so is taken.
func TestAPathThroughABindBelowAServerRefusesNoChange(t *testing.T) {
	t.Run("a move of the server", func(t *testing.T) {
		f, _ := hiddenFixture(t, func(root caller) {
			newNamed(t, root, `{"name":"o/k","bind":{"/v":"/b/y/w"}}`)
		})
		reaches(t, f.taskIn(t, "o/k"), "/v/Call", "unavailable")
		root := rootCaller(f.l)
		to := lentPath(t, root, "o/r/x")
		stopAll(t, root, "o/k")
		stopAll(t, root, "o")
		callOK(t, root, realmSvc+"/Bind", `{"realm":"o","bind":{"/b":"`+to+`","/b/y":"`+to+`"}}`)
	})
	// The move of /v gives it a server. The path of j through /v led nowhere,
	// and so did the longer bind of j below /m.
	for name, below := range map[string]string{
		"a right side": `{"/m":"/v/w"}`,
		"a left side":  `{"/m":"/v","/m/y":"/v/w"}`,
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := hiddenFixture(t, func(root caller) {
				newNamed(t, root, `{"name":"o/k","bind":{"/v":"/b/y"}}`)
				newNamed(t, root, `{"name":"o/k/j","bind":`+below+`}`)
			})
			callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"o/k","bind":{"/v":"/c"}}`)
		})
	}
}
