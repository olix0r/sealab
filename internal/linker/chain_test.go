package linker

import (
	"io"
	"maps"
	"net/http"
	"strings"
	"testing"
)

// chainFixture has the realms svc/bsky/mods, svc/bsky and svc, a daemon in
// svc/bsky/mods that serves inbox, and a realm team beside svc.
type chainFixture struct {
	*serveFixture
	root   caller
	daemon string
}

func newChainFixture(t *testing.T) *chainFixture {
	t.Helper()
	f := &chainFixture{serveFixture: newServeFixture(t)}
	f.root = rootCaller(f.l)
	for _, n := range []string{"svc", "svc/bsky", "svc/bsky/mods", "team"} {
		newNamed(t, f.root, `{"name":"`+n+`"}`)
	}
	f.daemon = callOK(t, f.root, taskSvc+"/NewDaemon", `{"name":"mods","realm":"svc/bsky/mods","image":"img","args":["run"],"serve":["inbox"]}`)["id"].(string)
	return f
}

// taskLives says that a task of the daemon has not ended for the Linker.
func (f *chainFixture) taskLives() bool {
	f.l.mu.Lock()
	defer f.l.mu.Unlock()
	return len(f.l.liveTasksLocked(f.l.realms[f.daemon])) > 0
}

// up binds the served name at each level up to the root, each to the daemon
// by its realms: a bind of a level below is no step of the path.
func (f *chainFixture) up(t *testing.T) {
	t.Helper()
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc/bsky","bind":{"/mods":"./mods/inbox"}}`)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc","bind":{"/bsky.mods":"./bsky/mods/inbox"}}`)
	refusedAtBind(t, mustCall(t, f.root, "POST", realmSvc+"/Bind", `{"bind":{"/bsky.mods":"./svc/bsky.mods"}}`), "the bind through svc",
		"./svc/bsky.mods meets the bind of /bsky.mods of the realm svc, and a local path reads no bind: give ./svc/bsky/mods/inbox")
	callOK(t, f.root, realmSvc+"/Bind", `{"bind":{"/bsky.mods":"./svc/bsky/mods/inbox"}}`)
}

func (f *chainFixture) sourcesOf(t *testing.T, realm string) map[string]string {
	t.Helper()
	body := `{}`
	if realm != "" {
		body = `{"realm":"` + realm + `"}`
	}
	out := map[string]string{}
	services, _ := callOK(t, f.root, realmSvc+"/Show", body)["services"].([]any)
	for _, s := range services {
		e := s.(map[string]any)
		out[e["name"].(string)], _ = e["source"].(string)
	}
	return out
}

// The maker of the realms binds a served name up through two realms to the
// root while the daemon runs, and a realm beside them calls it. Show gives the
// path of each bind.
func TestAMakerBindsAServedNameUpThroughTheRealmsBetween(t *testing.T) {
	f := newChainFixture(t)
	s := f.bind(t, f.daemon, "inbox", answersOK)
	f.up(t)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"team","bind":["/bsky.mods"]}`)
	call := func(l *Linker) {
		t.Helper()
		before := len(s.calls())
		team := socketCaller(socketOf(f.dir, spawnIn(t, rootCaller(l), `{"realm":"team","image":"img"}`)))
		if a := mustCall(t, team, "POST", "/bsky.mods/Call", `{}`); a.status != http.StatusOK {
			t.Fatalf("the call answers %d %s", a.status, a.body)
		}
		if got := s.calls()[before:]; len(got) != 1 || got[0].path != "/inbox/Call" {
			t.Errorf("the server got %v, want one call of /inbox/Call", got)
		}
	}
	call(f.l)
	for realm, want := range map[string]map[string]string{
		"":              {"bsky.mods": "svc/bsky/mods/inbox"},
		"svc":           {"bsky.mods": "bsky/mods/inbox"},
		"svc/bsky":      {"mods": "mods/inbox"},
		"svc/bsky/mods": {"inbox": "daemon mods"},
	} {
		got := f.sourcesOf(t, realm)
		for name, source := range want {
			if got[name] != source {
				t.Errorf("Show of %q gives %s the source %q, want %q", realm, name, got[name], source)
			}
		}
	}
	// A restart of the Linker keeps the binds.
	f.restart(t, nil)
	call(f.l)
}

// A daemon or a realm that goes from the path leaves the names above it, which
// answer unavailable, and the call works again when the daemon is back, with no
// bind of a realm between.
func TestAChainWithAMissingStepAnswersUnavailable(t *testing.T) {
	f := newChainFixture(t)
	f.bind(t, f.daemon, "inbox", answersOK)
	f.up(t)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"team","bind":["/bsky.mods"]}`)
	team := socketCaller(socketOf(f.dir, spawnIn(t, f.root, `{"realm":"team","image":"img"}`)))
	away := func() {
		t.Helper()
		wantCodeOf(t, mustCall(t, team, "POST", "/bsky.mods/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
	}
	callOK(t, f.root, taskSvc+"/StopDaemon", `{"realm":"svc/bsky/mods","daemon":"mods"}`)
	away()
	callOK(t, f.root, realmSvc+"/Remove", `{"realm":"svc/bsky"}`)
	away()
	for _, n := range []string{"svc/bsky", "svc/bsky/mods"} {
		newNamed(t, f.root, `{"name":"`+n+`"}`)
	}
	d := callOK(t, f.root, taskSvc+"/NewDaemon", `{"name":"mods","realm":"svc/bsky/mods","image":"img","args":["run"],"serve":["inbox"]}`)["id"].(string)
	f.daemonLive(t, d)
	f.bind(t, d, "inbox", answersOK)
	if a := mustCall(t, team, "POST", "/bsky.mods/Call", `{}`); a.status != http.StatusOK {
		t.Errorf("the name answers %d %s when the step is back", a.status, a.body)
	}
}

// A bind above goes to the daemon by its realms, so a move of the bind between
// moves that name alone, and Show gives each the protocol of its own server.
func TestAChainThatMovesToAnotherNameOfItsDaemonShowsThatProtocol(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	for _, n := range []string{"svc", "svc/bsky", "svc/bsky/mods"} {
		newNamed(t, root, `{"name":"`+n+`","bind":["/sealab.realm","/sealab.task"],"images":{"img":"img"}}`)
	}
	d := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"mods","realm":"svc/bsky/mods","image":"img","args":["run"],"serve":["inbox","outbox"]}`)["id"].(string)
	f.daemonLive(t, d)
	for _, n := range []string{"inbox", "outbox"} {
		f.bind(t, d, n, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, strings.ReplaceAll(describes, "inbox", n))
		}))
	}
	callOK(t, root, realmSvc+"/Bind", `{"realm":"svc/bsky","bind":{"/m":"./mods/inbox"}}`)
	refusedAtBind(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"svc","bind":{"/up":"./bsky/m"}}`), "the bind through bsky",
		"./bsky/m meets the bind of /m of the realm bsky, and a local path reads no bind: give ./bsky/mods/inbox")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"svc","bind":{"/up":"./bsky/mods/inbox"}}`)
	want := func(moved string) {
		t.Helper()
		for realm, name := range map[string]string{"svc": "up", "svc/bsky": "m"} {
			protocol := "x.example/inbox/v1"
			if name == "m" {
				protocol = moved
			}
			if got := protocolOf(t, f, realm, name); got != protocol {
				t.Errorf("Show of %s gives %s the protocol %q, want %q", realm, name, got, protocol)
			}
		}
	}
	want("x.example/inbox/v1")
	inside := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"svc/bsky","image":"img"}`)))
	callOK(t, inside, realmSvc+"/Bind", `{"exact":true,"bind":{"/m":"./mods/outbox"}}`)
	want("x.example/outbox/v1")
}

// The maker's Bind takes a source that the realm below serves, and no other. It says what is missing, and changes nothing.
func TestAMakersInwardBindIsChecked(t *testing.T) {
	f := newChainFixture(t)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc/bsky","bind":{"/mods":"./mods/inbox"}}`)
	for body, want := range map[string][2]string{
		`{"realm":"svc","bind":{"/x":"./gone/inbox"}}`:               {"not_found", "no realm gone below it"},
		`{"realm":"svc","bind":{"/x":"./bsky/inbox"}}`:               {"not_found", "inbox"},
		`{"realm":"svc","bind":{"/x":"bsky//mods"}}`:                 {"invalid_argument", "REALM/.../NAME2"},
		`{"realm":"svc","bind":{"/x":"/mods"}}`:                      {"not_found", "holds no such name"},
		`{"realm":"svc/bsky","bind":{"/mods":"./mods/inbox"}}`:       {"already_exists", "mods"},
		`{"realm":"svc/bsky/mods","bind":{"/inbox":"./mods/inbox"}}`: {"already_exists", "inbox"},
		`{"name":"new","bind":{"/x":"./bsky/mods"}}`:                 {"", ""},
	} {
		path, code := realmSvc+"/Bind", want[0]
		if strings.HasPrefix(body, `{"name"`) {
			path = realmSvc + "/New"
		}
		a := mustCall(t, f.root, "POST", path, body)
		if a.status == http.StatusOK || !strings.Contains(string(a.body), code) || !strings.Contains(string(a.body), want[1]) {
			t.Errorf("%s answers %d %s, want %q", body, a.status, a.body, want)
		}
	}
	if own := f.sourcesOf(t, "svc"); len(own) != 0 {
		t.Errorf("svc holds %v", own)
	}
	// A name of today is a path like any other on the left of an inward bind.
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc","bind":{"/sealab.task":"./bsky/mods"}}`)
	if got, want := f.sourcesOf(t, "svc"), (map[string]string{sysTask: "bsky/mods"}); !maps.Equal(got, want) {
		t.Errorf("svc holds %v, want %v", got, want)
	}
}

// An inward name that is no path gets the form of a path, and not the form of a
// name, which the next call refuses.
func TestAnInwardNameThatIsNoPathGetsTheForm(t *testing.T) {
	f := newChainFixture(t)
	for _, body := range []string{`{"realm":"svc","bind":{"9a":"./bsky/mods"}}`, `{"bind":{"9a":"./svc/mods"}}`} {
		wantMessage(t, mustCall(t, f.root, "POST", realmSvc+"/Bind", body),
			`bind gives "9a", which is not a path: /PART, or ./PART on the right, with more parts after a "/", each a letter, then letters, digits, ".", "_" or "-", at most 32 parts`)
	}
}

// One Bind gives a name from above and an inward name, and an exact Bind keeps
// an inward name whose daemon is stopped. An exact Bind that gives the inward
// name another target moves it, and takes no target that reads a bind.
func TestAnExactBindOfTheMakerKeepsAChain(t *testing.T) {
	f := newChainFixture(t)
	f.up(t)
	callOK(t, f.root, taskSvc+"/StopDaemon", `{"realm":"svc/bsky/mods","daemon":"mods"}`)
	// The answer of StopDaemon can come before the Linker lets go of the task.
	waitFor(t, func() bool { return !f.taskLives() })
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc","exact":true,"images":{"img":"img"},"memory_max":4294967296,"bind":{"/sealab.task":"/sealab.task"}}`)
	if got, want := f.sourcesOf(t, "svc"), (map[string]string{"bsky.mods": "bsky/mods/inbox", sysTask: ""}); !maps.Equal(got, want) {
		t.Errorf("svc holds %v, want %v", got, want)
	}
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc/bsky","bind":{"/other":"./mods/inbox"}}`)
	refusedAtBind(t, mustCall(t, f.root, "POST", realmSvc+"/Bind", `{"realm":"svc","exact":true,"images":{"img":"img"},"bind":{"/bsky.mods":"./bsky/other","/more":"./bsky/mods"}}`), "the exact Bind",
		"./bsky/other meets the bind of /other of the realm bsky, and a local path reads no bind: give ./bsky/mods/inbox")
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc","exact":true,"images":{"img":"img"},"bind":{"/bsky.mods":"./bsky/mods","/more":"./bsky/mods"}}`)
	if got, want := f.sourcesOf(t, "svc"), (map[string]string{"bsky.mods": "bsky/mods", "more": "bsky/mods"}); !maps.Equal(got, want) {
		t.Errorf("svc holds %v, want %v", got, want)
	}
}
