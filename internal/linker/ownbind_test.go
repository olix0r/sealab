package linker

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// ownFixture has the realm a, which holds sealab.realm, the realm a/b below it,
// and a daemon in a/b that serves inbox and other.
type ownFixture struct {
	*serveFixture
	daemon2 string
}

func newOwnFixture(t *testing.T) *ownFixture {
	t.Helper()
	f := &ownFixture{serveFixture: newServeFixture(t)}
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","bind":["/sealab.realm"]}`)
	f.daemon2 = callOK(t, root, taskSvc+"/NewDaemon", `{"name":"srv2","realm":"a/b","image":"img","args":["run"],"serve":["inbox","other"]}`)["id"].(string)
	return f
}

// inA returns a caller that is a task of the realm a.
func (f *ownFixture) inA(t *testing.T) caller {
	t.Helper()
	return socketCaller(socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"a","image":"img"}`)))
}

func bindOwn(t *testing.T, c caller, body string) answer {
	t.Helper()
	return mustCall(t, c, "POST", realmSvc+"/Bind", body)
}

func ownOf(t *testing.T, f *ownFixture) map[string]any {
	t.Helper()
	own, _ := readRecordMap(t, f.l, f.a)["own"].(map[string]any)
	return own
}

// A task of a realm that holds sealab.realm gives its own realm a name for a
// name that a daemon of a realm below serves, and calls it.
func TestATaskBindsAServedNameOfARealmBelowAndCallsIt(t *testing.T) {
	f := newOwnFixture(t)
	task := f.inA(t)
	s := f.bind(t, f.daemon2, "inbox", answersOK)
	a := bindOwn(t, task, `{"bind":{"/bot":"./b/inbox"}}`)
	if a.status != http.StatusOK {
		t.Fatalf("Bind answers %d %s", a.status, a.body)
	}
	if !strings.Contains(string(a.body), `"/bot"`) {
		t.Errorf("the answer does not hold bot: %s", a.body)
	}
	if got := ownOf(t, f); got["bot"] != "b/inbox" || len(got) != 1 {
		t.Errorf("the record of a holds %v, want bot=b/inbox", got)
	}
	// Another task of a, started before and after, sees the name at once.
	other := f.inA(t)
	for _, c := range []caller{task, other} {
		if g := mustCall(t, c, "GET", "/", ""); !strings.Contains(string(g.body), `"/bot"`) {
			t.Errorf("GET / does not hold bot: %s", g.body)
		}
		if r := mustCall(t, c, "POST", "/bot/Call", `{}`); r.status != http.StatusOK {
			t.Errorf("a call of bot answers %d %s", r.status, r.body)
		}
	}
	posts := 0
	for _, c := range s.calls() {
		if c.path == "/inbox/Call" {
			posts++
		}
	}
	if posts != 2 {
		t.Errorf("the server got %d calls of /inbox/Call, want 2", posts)
	}
	// A realm below does not hold it, and a Bind of the same name again is refused.
	if got := nameList(showOf(t, rootCaller(f.l), "a/b")); strings.Contains(strings.Join(got, " "), "bot") {
		t.Errorf("the realm below holds %v", got)
	}
}

// A task that holds no sealab.realm is refused. The host binds for the root,
// which has no realm b directly below it.
func TestABindWithNoRealmNeedsARealmThatTheCallerHolds(t *testing.T) {
	f := newOwnFixture(t)
	root := rootCaller(f.l)
	a := bindOwn(t, root, `{"bind":{"/bot":"./b/inbox"}}`)
	wantCodeOf(t, a, http.StatusNotFound, "not_found")
	if m := messageOf(a); !strings.Contains(m, "the host has no realm b below it") {
		t.Errorf("the message is %q, want it to say that the host has no realm b", m)
	}
	below := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"a/b","image":"img"}`)))
	wantCodeOf(t, bindOwn(t, below, `{"bind":{"/bot":"./b/inbox"}}`), http.StatusNotFound, "not_found")
	// A realm whose own task holds no sealab.realm.
	newNamed(t, root, `{"name":"a/plain"}`)
	plain := socketCaller(socketOf(f.dir, spawnIn(t, root, `{"realm":"a/plain","image":"img"}`)))
	wantCodeOf(t, bindOwn(t, plain, `{"bind":{"/bot":"./b/inbox"}}`), http.StatusNotFound, "not_found")
	if got := ownOf(t, f); len(got) != 0 {
		t.Errorf("the record of a holds %v", got)
	}
}

// Each member but bind and exact is refused, and the message names it.
func TestAnOwnBindTakesOnlyBind(t *testing.T) {
	f := newOwnFixture(t)
	task := f.inA(t)
	for _, c := range []struct{ member, body string }{
		{"images", `"images":{"x":"img"}`},
		{"networks", `"networks":{"x":"pasta"}`},
		{"devices", `"devices":{"x":"nvidia.com/gpu=0"}`},
		{"volumes", `"volumes":["team.src:src"]`},
		{"env", `"env":{"A":"1"}`},
		{"workdir", `"workdir":"/vol/src"`},
		{"memory_max", `"memory_max":1073741824`},
		{"processes_max", `"processes_max":100`},
		{"cpu_max", `"cpu_max":2000`},
	} {
		a := bindOwn(t, task, `{"bind":{"/bot":"./b/inbox"},`+c.body+`}`)
		wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
		if m := messageOf(a); !strings.Contains(m, c.member) {
			t.Errorf("the message for %s is %q", c.member, m)
		}
	}
	wantCodeOf(t, bindOwn(t, task, `{}`), http.StatusBadRequest, "invalid_argument")
	if got := ownOf(t, f); len(got) != 0 {
		t.Errorf("the record of a holds %v", got)
	}
}

// Each source that is no served name of a realm directly below is refused, and
// the message says why. A name that the realm below holds from above, or
// inward, is a bind, and no source.
func TestAnOwnBindRefusesASourceThatNoDaemonBelowServes(t *testing.T) {
	f := newOwnFixture(t)
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a/b","bind":{"/above":"/test.B"}}`)
	newNamed(t, root, `{"name":"a/b/c"}`)
	d := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"deep","realm":"a/b/c","image":"img","args":["run"],"serve":["deep"]}`)["id"].(string)
	f.restart(t, map[string]map[string]any{f.b: {"own": map[string]string{"in2": "c/deep"}}, d: {}})
	task := f.inA(t)
	for _, c := range []struct{ name, source, want string }{
		{"no realm", "none/inbox", "no realm none below"},
		{"no name", "b/missing", "holds no served name missing"},
		{"served below b", "b/deep", "holds no served name deep"},
	} {
		a := bindOwn(t, task, `{"bind":{"/bot":"./`+c.source+`"}}`)
		wantCodeOf(t, a, http.StatusNotFound, "not_found")
		if m := messageOf(a); !strings.Contains(m, c.want) {
			t.Errorf("%s: the message is %q, want %q", c.name, m, c.want)
		}
	}
	refusedAtBind(t, bindOwn(t, task, `{"bind":{"/bot":"./b/above"}}`), "a name from above",
		"./b/above meets the bind of /above of the realm b, and a local path reads no bind")
	refusedAtBind(t, bindOwn(t, task, `{"bind":{"/up":"./b/in2"}}`), "an inward name",
		"./b/in2 meets the bind of /in2 of the realm b, and a local path reads no bind: give ./b/c/deep")
	callOK(t, task, realmSvc+"/Bind", `{"bind":{"/up":"./b/c/deep"}}`)
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"a/b","bind":{"/in3":"./c/deep"}}`)
	for _, source := range []string{"inbox", "b/", "/inbox", "b//deep", "b/c/Bad name"} {
		wantCodeOf(t, bindOwn(t, task, `{"bind":{"/bot":"`+source+`"}}`), http.StatusBadRequest, "invalid_argument")
	}
	if got := ownOf(t, f); len(got) != 1 || got["up"] != "b/c/deep" {
		t.Errorf("the record of a holds %v, want up alone", got)
	}
	// A name that starts with sealab is a name like any other.
	callOK(t, task, realmSvc+"/Bind", `{"bind":{"/sealab.x":"./b/inbox"}}`)
	if got := ownOf(t, f); len(got) != 2 || got["sealab.x"] != "b/inbox" {
		t.Errorf("the record of a holds %v, want up and sealab.x", got)
	}
}

// A name that the realm holds in any kind is refused, and a call that holds
// one such name among others changes nothing.
func TestAnOwnBindOnlyAdds(t *testing.T) {
	f := newOwnFixture(t)
	root := rootCaller(f.l)
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"srva","realm":"a","image":"img","args":["run"],"serve":["served"]}`)
	f.restart(t, map[string]map[string]any{f.a: {"own": map[string]string{"inward": "b/other", "kept": ""}}})
	task := f.inA(t)
	for _, name := range []string{serviceA, "test.B", "served", "inward", "kept"} {
		a := bindOwn(t, task, `{"bind":{"/fresh":"./b/inbox","/`+name+`":"./b/inbox"}}`)
		wantCodeOf(t, a, http.StatusConflict, "already_exists")
	}
	if got := ownOf(t, f); len(got) != 2 {
		t.Errorf("the record of a holds %v, want its two names", got)
	}
}

// The inward names count toward maxNames with the names that the maker bound.
func TestAnOwnBindCountsTowardTheBound(t *testing.T) {
	f := newOwnFixture(t)
	root := rootCaller(f.l)
	// a holds serviceA, test.B and sealab.realm: leave room for one more.
	bind := map[string]string{}
	for i := 0; i < maxNames-4; i++ {
		bind["/m"+strings.Repeat("x", 1)+string(rune('a'+i/26))+string(rune('a'+i%26))] = "/test.B"
	}
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","bind":`+jsonOf(bind)+`}`)
	task := f.inA(t)
	if a := bindOwn(t, task, `{"bind":{"/one":"./b/inbox"}}`); a.status != http.StatusOK {
		t.Fatalf("the Bind that makes %d names answers %d %s", maxNames, a.status, a.body)
	}
	wantCodeOf(t, bindOwn(t, task, `{"bind":{"/two":"./b/other"}}`), http.StatusBadRequest, "invalid_argument")
	if got := len(nameList(showOf(t, root, "a"))); got != maxNames {
		t.Errorf("a holds %d names, want %d", got, maxNames)
	}
}

// A removal of the realm below, or of its daemon, leaves the name, which answers
// unavailable. A realm below and a daemon made again serve it again, and a
// restore keeps it.
func TestAnInwardNameSurvivesTheRemovalOfWhatItLeadsTo(t *testing.T) {
	f := newOwnFixture(t)
	root := rootCaller(f.l)
	wantOK := func(t *testing.T, task string, want int) {
		t.Helper()
		a := mustCall(t, socketCaller(socketOf(f.dir, task)), "POST", "/bot/Call", `{}`)
		if a.status != want {
			t.Fatalf("a call of bot answers %d %s, want %d", a.status, a.body, want)
		}
	}
	f.bind(t, f.daemon2, "inbox", answersOK)
	if a := bindOwn(t, f.inA(t), `{"bind":{"/bot":"./b/inbox"}}`); a.status != http.StatusOK {
		t.Fatalf("Bind answers %d %s", a.status, a.body)
	}
	callOK(t, root, taskSvc+"/RemoveDaemon", `{"daemon":"srv2","realm":"a/b"}`)
	inA := spawnIn(t, root, `{"realm":"a","image":"img"}`)
	wantOK(t, inA, http.StatusServiceUnavailable)
	again := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"again","realm":"a/b","image":"img","args":["run"],"serve":["inbox"]}`)["id"].(string)
	f.bind(t, again, "inbox", answersOK)
	wantOK(t, inA, http.StatusOK)
	// The realm below goes, with its daemon.
	callOK(t, root, realmSvc+"/Remove", `{"realm":"a/b"}`)
	wantOK(t, inA, http.StatusServiceUnavailable)
	if got := ownOf(t, f); got["bot"] != "b/inbox" {
		t.Fatalf("the record of a holds %v after the removal", got)
	}
	// A restore keeps the name, and a realm below made again with a daemon
	// that serves inbox serves it again with no new Bind.
	f.restart(t, nil)
	root = rootCaller(f.l)
	inA = spawnIn(t, root, `{"realm":"a","image":"img"}`)
	wantOK(t, inA, http.StatusServiceUnavailable)
	newNamed(t, root, `{"name":"a/b"}`)
	d := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"srv3","realm":"a/b","image":"img","args":["run"],"serve":["inbox"]}`)["id"].(string)
	f.bind(t, d, "inbox", answersOK)
	wantOK(t, inA, http.StatusOK)
}

// A Bind with no realm that is recorded answers with no error, also when no
// place for descriptions is free: the answer lacks the protocols.
func TestInwardBindThatIsRecordedAnswersWithNoError(t *testing.T) {
	f := newOwnFixture(t)
	// No start of a daemon's task makes a Realm after this: each runs.
	f.daemonLive(t, f.daemon)
	f.daemonLive(t, f.daemon2)
	f.l.describeTimeout = 100 * time.Millisecond
	m := realmAt(socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"a","image":"img"}`)))
	// Take each place here, and not with requests: a request gives its place
	// back when its describeTimeout ends, and that can be before it reaches its
	// server.
	for range maxDescribing {
		m.describing <- struct{}{}
	}
	// The task's socket serves another Realm, with places of its own, so the
	// Bind goes to m.
	a := newAnswerBuffer()
	bind := httptest.NewRequest("POST", "/Bind", strings.NewReader(`{"bind":{"/bot":"./b/inbox"}}`))
	bind.Header.Set("Content-Type", "application/json")
	m.serveCall(a, bind, m.readParts([]string{RealmService}), callTrace{})
	if got := ownOf(t, f); got["bot"] == "b/inbox" && a.status != http.StatusOK {
		t.Fatalf("the record of a holds bot=b/inbox, and Bind answered %d %s", a.status, a.body.Bytes())
	}
	if !strings.Contains(f.log.String(), "the answer of a change lacks the protocols, which could not be read") {
		t.Errorf("the Bind answered %d %s, and no description lacks: a place was free", a.status, a.body.Bytes())
	}
}

// An inward Bind of a name that a daemon in its start serves is refused, as when
// the daemon serves it. The realm holds the name once, and a restart restores
// it.
func TestInwardBindOfANameThatADaemonInItsStartServesIsRefused(t *testing.T) {
	f := newOwnFixture(t)
	root := rootCaller(f.l)
	task := f.inA(t)
	entered, release := f.holdMake("ghost")
	made := make(chan answer, 1)
	go func() { made <- mustCall(t, root, "POST", taskSvc+"/NewDaemon", serveBody("ghost", "bot")) }()
	<-entered
	a := bindOwn(t, task, `{"bind":{"/bot":"./b/inbox"}}`)
	release()
	if got := <-made; got.status != http.StatusOK {
		t.Fatalf("NewDaemon answers %d %s", got.status, got.body)
	}
	wantCodeOf(t, a, http.StatusConflict, "already_exists")
	f.restores(t, "a", "after an inward Bind of bot, which a daemon in its start serves")
}
