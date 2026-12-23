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

// up binds the served name up to the root, one Bind for each level.
func (f *chainFixture) up(t *testing.T) {
	t.Helper()
	for _, body := range []string{
		`{"realm":"svc/bsky","bind":{"mods":"mods/inbox"}}`,
		`{"realm":"svc","bind":{"bsky.mods":"bsky/mods"}}`,
		`{"bind":{"bsky.mods":"svc/bsky.mods"}}`,
	} {
		callOK(t, f.root, realmSvc+"/Bind", body)
	}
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
// root while the daemon runs, and a realm beside them calls it. Show gives one
// hop for each realm.
func TestAMakerBindsAServedNameUpThroughTheRealmsBetween(t *testing.T) {
	f := newChainFixture(t)
	s := f.bind(t, f.daemon, "inbox", answersOK)
	f.up(t)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"team","bind":["bsky.mods"]}`)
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
		"":              {"bsky.mods": "svc/bsky.mods"},
		"svc":           {"bsky.mods": "bsky/mods"},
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
	// A restart of the Linker keeps the chain.
	f.restart(t, nil)
	call(f.l)
}

// A daemon or a realm that goes from the chain leaves the names above it, which
// answer unavailable, and the call works again when the step is back.
func TestAChainWithAMissingStepAnswersUnavailable(t *testing.T) {
	f := newChainFixture(t)
	f.bind(t, f.daemon, "inbox", answersOK)
	f.up(t)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"team","bind":["bsky.mods"]}`)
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
	away()
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc/bsky","bind":{"mods":"mods/inbox"}}`)
	if a := mustCall(t, team, "POST", "/bsky.mods/Call", `{}`); a.status != http.StatusOK {
		t.Errorf("the name answers %d %s when the step is back", a.status, a.body)
	}
}

// Show gives the protocol of the name at the end of the chain, also when a name
// between moves to another name of the same daemon.
func TestAChainThatMovesToAnotherNameOfItsDaemonShowsThatProtocol(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	for _, n := range []string{"svc", "svc/bsky", "svc/bsky/mods"} {
		newNamed(t, root, `{"name":"`+n+`","bind":["sealab.realm","sealab.task"],"images":{"img":"img"}}`)
	}
	d := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"mods","realm":"svc/bsky/mods","image":"img","args":["run"],"serve":["inbox","outbox"]}`)["id"].(string)
	f.daemonLive(t, d)
	for _, n := range []string{"inbox", "outbox"} {
		f.bind(t, d, n, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, strings.ReplaceAll(describes, "inbox", n))
		}))
	}
	callOK(t, root, realmSvc+"/Bind", `{"realm":"svc/bsky","bind":{"m":"mods/inbox"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"svc","bind":{"up":"bsky/m"}}`)
	want := func(protocol string) {
		t.Helper()
		for realm, name := range map[string]string{"svc": "up", "svc/bsky": "m"} {
			if got := protocolOf(t, f, realm, name); got != protocol {
				t.Errorf("Show of %s gives %s the protocol %q, want %q", realm, name, got, protocol)
			}
		}
	}
	want("x.example/inbox/v1")
	inside := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"svc/bsky","image":"img"}`)))
	callOK(t, inside, realmSvc+"/Bind", `{"exact":true,"bind":{"m":"mods/outbox"}}`)
	want("x.example/outbox/v1")
}

// The maker's Bind takes a source that the realm below serves or holds inward,
// and no other. It says what is missing, and changes nothing.
func TestAMakersInwardBindIsChecked(t *testing.T) {
	f := newChainFixture(t)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc/bsky","bind":{"mods":"mods/inbox"}}`)
	for body, want := range map[string][2]string{
		`{"realm":"svc","bind":{"x":"gone/inbox"}}`:               {"not_found", "no realm gone below it"},
		`{"realm":"svc","bind":{"x":"bsky/inbox"}}`:               {"not_found", "inbox"},
		`{"realm":"svc","bind":{"x":"bsky//mods"}}`:               {"invalid_argument", "REALM/.../NAME2"},
		`{"realm":"svc","bind":{"x":"/mods"}}`:                    {"invalid_argument", "REALM/.../NAME2"},
		`{"realm":"svc","bind":{"sealab.task":"bsky/mods"}}`:      {"invalid_argument", "sealab.task"},
		`{"realm":"svc/bsky","bind":{"mods":"mods/inbox"}}`:       {"already_exists", "mods"},
		`{"realm":"svc/bsky/mods","bind":{"inbox":"mods/inbox"}}`: {"already_exists", "inbox"},
		`{"name":"new","bind":{"x":"bsky/mods"}}`:                 {"", ""},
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
}

// An inward name that is no service name gets the form of one, in the words of
// NewDaemon's serve.
func TestAnInwardNameThatIsNoServiceNameGetsTheForm(t *testing.T) {
	f := newChainFixture(t)
	for _, body := range []string{`{"realm":"svc","bind":{"a-b":"bsky/mods"}}`, `{"bind":{"a-b":"svc/mods"}}`} {
		wantMessage(t, mustCall(t, f.root, "POST", realmSvc+"/Bind", body),
			`bind gives "a-b", which is not a service name: one or more parts joined by dots, each a letter and then letters, digits and underscores`)
	}
}

// One Bind gives a name from above and an inward name, and an exact Bind keeps
// an inward name that leads to a name that the realm below holds inward. An
// exact Bind that gives the inward name another target moves it.
func TestAnExactBindOfTheMakerKeepsAChain(t *testing.T) {
	f := newChainFixture(t)
	f.up(t)
	callOK(t, f.root, taskSvc+"/StopDaemon", `{"realm":"svc/bsky/mods","daemon":"mods"}`)
	// The answer of StopDaemon can come before the Linker lets go of the task.
	waitFor(t, func() bool { return !f.taskLives() })
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc","exact":true,"images":{"img":"img"},"memory_max":4294967296,"bind":{"sealab.task":"sealab.task"}}`)
	if got, want := f.sourcesOf(t, "svc"), (map[string]string{"bsky.mods": "bsky/mods", "sealab.task": ""}); !maps.Equal(got, want) {
		t.Errorf("svc holds %v, want %v", got, want)
	}
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc/bsky","bind":{"other":"mods/inbox"}}`)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc","exact":true,"images":{"img":"img"},"bind":{"bsky.mods":"bsky/other","more":"bsky/mods"}}`)
	if got, want := f.sourcesOf(t, "svc"), (map[string]string{"bsky.mods": "bsky/other", "more": "bsky/mods"}); !maps.Equal(got, want) {
		t.Errorf("svc holds %v, want %v", got, want)
	}
}
