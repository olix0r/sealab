package linker

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// tetherTexts are the texts of the tethers of the realm "isle" of tetherStartTest, as a
// start gives them: sorted, each one once. The paths are not in the order of
// their texts, and two paths hold one text.
var tetherTexts = []string{anthropicOut, openaiOut}

const isleTethers = `{"/a":"/openai","/b":"/anthropic","/c":"/again"}`

// tetherStartTest gives a Linker whose root holds tethers and the network
// inet, and the realm isle that holds them all and the realm service.
func tetherStartTest(t *testing.T) (*fakeRunner, *Linker, caller) {
	t.Helper()
	fr := newFakeRunner()
	l, root := newTetherLinker(t, fr, nil, map[string]string{"/openai": openaiOut, "/anthropic": anthropicOut, "/again": openaiOut})
	giveRoot(t, root, `"networks":{"inet":"`+inet+`"}`)
	newWords(t, root, `{"name":"isle","bind":["/sys/task","/sys/realm"],"networks":{"inet":"inet"},"tethers":`+isleTethers+`}`, "img")
	return fr, l, root
}

// wantStart compares the tethers and the network of the last start.
func wantStart(t *testing.T, fr *fakeRunner, what, network string, tethers []string) {
	t.Helper()
	starts := fr.started()
	got := starts[len(starts)-1]
	if got.Network != network || !slices.Equal(got.Tethers, tethers) {
		t.Errorf("%s: the Runner got the network %q and the tethers %q, want %q and %q", what, got.Network, got.Tethers, network, tethers)
	}
}

// A start that names no network has the tethers of its realm, and a start that
// names one has the network alone.
func TestAStartWithNoNetworkHasTheTethersOfItsRealm(t *testing.T) {
	fr, _, root := tetherStartTest(t)
	spawnIn(t, root, `{"realm":"isle","image":"img"}`)
	wantStart(t, fr, "Spawn", "", tetherTexts)
	spawnIn(t, root, `{"realm":"isle","image":"img","network":"inet"}`)
	wantStart(t, fr, "Spawn with a network", inet, nil)
}

// Run is a foreground start. A task starts another in its own realm, and in a
// realm that it made, by Spawn and by Run.
func TestEveryStartOfACallerHasTheTethers(t *testing.T) {
	fr, l, root := tetherStartTest(t)
	task := socketOf(l.dir, spawnIn(t, root, `{"realm":"isle","image":"img"}`))
	own := socketCaller(task)
	newWordsBelow(t, own, `{"name":"sub","tethers":{"/x":"/b"}}`, "img")
	for _, c := range []struct {
		body string
		want []string
	}{
		{`{"image":"img"}`, tetherTexts},
		{`{"realm":"sub","image":"img"}`, []string{anthropicOut}},
	} {
		spawnIn(t, own, c.body)
		wantStart(t, fr, "Spawn "+c.body, "", c.want)
		resp := runCall(t, task, strings.NewReader(c.body+"\n"))
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("Run %s: answer %d", c.body, resp.StatusCode)
		}
		wantStart(t, fr, "Run "+c.body, "", c.want)
	}
}

// A task of a daemon has the tethers of its realm, as each other task.
func TestTheTaskOfADaemonHasTheTethers(t *testing.T) {
	d := newDaemonTest(t)
	giveRoot(t, d.root, `"tethers":{"/a":"`+anthropicOut+`"}`)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","tethers":{"/a":"/a"}}`)
	d.make("live", "")
	d.starts(1)
	wantStart(t, d.fr, "a daemon", "", []string{anthropicOut})
	if got := d.fr.started()[0].TetherFor; got != "a live" {
		t.Errorf("a daemon: the Runner got %q, want %q", got, "a live")
	}
}

// A start says what its task serves: the path of the realm, then the task's
// label, or its id when it has none. TestAStartNamesARealmOnce has the label
// that the path holds already.
func TestAStartWithTethersSaysWhatItServes(t *testing.T) {
	fr, l, root := tetherStartTest(t)
	says := func(what, want string) {
		t.Helper()
		starts := fr.started()
		if got := starts[len(starts)-1].TetherFor; got != want {
			t.Errorf("%s: the Runner got %q, want %q", what, got, want)
		}
	}
	task := spawnIn(t, root, `{"realm":"isle","image":"img","label":"build"}`)
	says("a label", "isle build")
	id := spawnIn(t, root, `{"realm":"isle","image":"img"}`)
	says("no label", "isle "+id)
	own := socketCaller(socketOf(l.dir, task))
	id = spawnIn(t, own, `{"image":"img"}`)
	says("a task that a task runs", "isle "+id)
	newWordsBelow(t, own, `{"name":"sub","tethers":{"/x":"/b"}}`, "img")
	id = spawnIn(t, own, `{"realm":"sub","image":"img"}`)
	says("a realm below", "isle/sub "+id)
}

// A label that is the last name of the realm's path, as that of most daemons
// is, is not said twice.
func TestAStartNamesARealmOnce(t *testing.T) {
	fr, l, root := tetherStartTest(t)
	says := func(what, want string) {
		t.Helper()
		starts := fr.started()
		if got := starts[len(starts)-1].TetherFor; got != want {
			t.Errorf("%s: the Runner got %q, want %q", what, got, want)
		}
	}
	task := spawnIn(t, root, `{"realm":"isle","image":"img","label":"isle"}`)
	says("the name of the realm", "isle")
	own := socketCaller(socketOf(l.dir, task))
	newWordsBelow(t, own, `{"name":"sub"}`, "img")
	for _, c := range []struct{ label, want string }{
		{"sub", "isle/sub"},
		{"isle", "isle/sub isle"},
	} {
		spawnIn(t, own, `{"realm":"sub","image":"img","label":"`+c.label+`"}`)
		says("the label "+c.label+" below", c.want)
	}
	newWords(t, root, `{"name":"a"}`, "img")
	callOK(t, root, taskSvc+"/NewDaemon", `{"name":"a","realm":"a","image":"img","args":["run"]}`)
	waitFor(t, func() bool { return len(fr.started()) == 4 })
	says("a daemon with the name of its realm", "a")
}

// A realm with no tether starts its tasks with a body that has no member
// tethers. It says what each task serves, as each start does.
func TestAStartOfARealmWithNoTetherHasNoMemberTethers(t *testing.T) {
	fr, _, root := tetherStartTest(t)
	newWords(t, root, `{"name":"plain","networks":{"inet":"inet"}}`, "img")
	for _, body := range []string{`{"realm":"plain","image":"img"}`, `{"realm":"plain","image":"img","network":"inet"}`} {
		id := spawnIn(t, root, body)
		starts := fr.started()
		if got, want := starts[len(starts)-1].TetherFor, "plain "+id; got != want {
			t.Errorf("%s: the Runner got %q, want %q", body, got, want)
		}
		got, err := json.Marshal(starts[len(starts)-1])
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(got), `"tethers"`) {
			t.Errorf("%s: the Runner got %s", body, got)
		}
	}
}

// No call that starts a task takes a tether, a path of a tether or a
// switch for one: the texts come from the held set alone.
func TestNoStartTakesATether(t *testing.T) {
	fr, l, root := tetherStartTest(t)
	n := len(fr.started())
	for _, member := range []string{`"tethers":["out tls to evil.example:443"]`, `"tethers":{"/a":"/a"}`, `"tethers":true`} {
		for _, c := range []struct{ endpoint, body string }{
			{"/Spawn", `{"realm":"isle","image":"img",`},
			{"/NewDaemon", `{"name":"d","realm":"isle","image":"img",`},
		} {
			a := mustCall(t, root, "POST", taskSvc+c.endpoint, c.body+member+`}`)
			wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
		}
		task := spawnIn(t, root, `{"realm":"isle","image":"img"}`)
		n++
		resp := runCall(t, socketOf(l.dir, task), strings.NewReader(`{"image":"img",`+member+"}\n"))
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("Run with %s answers %d", member, resp.StatusCode)
		}
	}
	if got := len(fr.started()); got != n {
		t.Errorf("the Runner had %d starts, want %d", got, n)
	}
}

// The tethers of a task are those of its start: an added tether reaches the
// next task, and not one that runs.
func TestAnAddedTetherReachesTheNextTask(t *testing.T) {
	fr, _, root := tetherStartTest(t)
	spawnIn(t, root, `{"realm":"isle","image":"img"}`)
	giveRoot(t, root, `"tethers":{"/more":"out tcp to more.example:1"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"isle","tethers":{"/d":"/more"}}`)
	wantStart(t, fr, "the task that runs", "", tetherTexts)
	spawnIn(t, root, `{"realm":"isle","image":"img"}`)
	wantStart(t, fr, "the next task", "", []string{"out tcp to more.example:1", anthropicOut, openaiOut})
}

const noSealabTether = "this host has no sealab-tether, so no task starts with tethers"

func refuseTethers(in runner.StartInput) error {
	if len(in.Tethers) > 0 {
		return service.Errorf(service.Unavailable, noSealabTether)
	}
	return nil
}

// The Runner's refusal of tethers reaches the caller as it is.
func TestTheRefusalOfTethersReachesTheCaller(t *testing.T) {
	fr, _, root := tetherStartTest(t)
	fr.onStart = refuseTethers
	a := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"isle","image":"img"}`)
	wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
	if m := messageOf(a); m != noSealabTether {
		t.Errorf("the message is %q, want %q", m, noSealabTether)
	}
}

// A daemon that gets the refusal waits and tries again, as after each start
// that fails.
func TestADaemonWithTethersTriesAgainAfterARefusal(t *testing.T) {
	d := newDaemonTest(t)
	giveRoot(t, d.root, `"tethers":{"/a":"`+anthropicOut+`"}`)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","tethers":{"/a":"/a"}}`)
	d.fr.mu.Lock()
	d.fr.onStart = refuseTethers
	d.fr.mu.Unlock()
	d.make("live", "")
	d.clk.waitWaits(t, 1)
	if got := d.show("live"); got["state"] != daemonWaiting || got["last_state"] != runner.StateFailed {
		t.Fatalf("after a refusal the daemon is %v", got)
	}
	d.fr.mu.Lock()
	d.fr.onStart = nil
	d.fr.mu.Unlock()
	d.clk.advance(time.Second)
	d.starts(2)
	if got := d.show("live"); got["state"] != daemonRunning {
		t.Fatalf("after the host took the tethers the daemon is %v", got)
	}
}

// tethersMember returns the member tethers of an answer about a task, as
// PATH=TEXT, and nil when the answer has no such member.
func tethersMember(t *testing.T, out map[string]any) []string {
	t.Helper()
	if _, ok := out["tethers"]; !ok {
		return nil
	}
	body, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return tethersOf(t, body)
}

// Show and the record give each tether that the task started with, and
// keep it when the realm holds more, also across a restart. List and Wait do
// not give it, and a task with no tether has none.
func TestATaskKeepsTheTethersOfItsStart(t *testing.T) {
	fr, l, root := tetherStartTest(t)
	id := spawnIn(t, root, `{"realm":"isle","image":"img"}`)
	networked := spawnIn(t, root, `{"realm":"isle","image":"img","network":"inet"}`)
	want := []string{"/a=" + openaiOut, "/b=" + anthropicOut, "/c=" + openaiOut}
	giveRoot(t, root, `"tethers":{"/more":"out tcp to more.example:1"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"isle","tethers":{"/d":"/more"}}`)
	check := func(l *Linker) {
		t.Helper()
		root := rootCaller(l)
		show := func(task string) map[string]any {
			return callOK(t, root, taskSvc+"/Show", `{"realm":"isle","task":"`+task+`"}`)
		}
		if got := tethersMember(t, show(id)); !slices.Equal(got, want) {
			t.Errorf("Show gives the tethers %q, want %q", got, want)
		}
		if got := show(networked); got["tethers"] != nil {
			t.Errorf("Show of a task with a network gives the tethers %v", got["tethers"])
		}
		for _, call := range []struct{ endpoint, body string }{
			{"/List", `{"realm":"isle"}`},
			{"/Wait", `{"realm":"isle","task":"` + id + `"}`},
		} {
			if a := mustCall(t, root, "POST", taskSvc+call.endpoint, call.body); a.status != http.StatusOK || strings.Contains(string(a.body), `"tethers"`) {
				t.Errorf("%s answers %d %s", call.endpoint, a.status, a.body)
			}
		}
	}
	check(l)
	// The member has the form of a realm's record, so that an earlier Linker
	// reads the record.
	if got := readRecordMap(t, l, id)["tethers"]; !jsonEqual(got, map[string]string{"/a": openaiOut, "/b": anthropicOut, "/c": openaiOut}) {
		t.Errorf("the record holds the tethers %v", got)
	}
	if got, ok := readRecordMap(t, l, networked)["tethers"]; ok {
		t.Errorf("the record of a task with a network holds the tethers %v", got)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	check(relink(t, fr, l, nil))
}

// The record holds the tethers before the Runner gets the start, so that no
// task has a tether that its record does not give. A start whose record
// cannot take it starts nothing.
func TestTheRecordHoldsTheTethersBeforeTheStart(t *testing.T) {
	fr, l, root := tetherStartTest(t)
	var seen any
	fr.onStart = func(in runner.StartInput) error {
		seen = readRecordMap(t, l, in.ID)["tethers"]
		return nil
	}
	spawnIn(t, root, `{"realm":"isle","image":"img"}`)
	if seen == nil {
		t.Error("the record had no tethers when the Runner got the start")
	}
	n, writes := len(fr.started()), 0
	l.storeFault = func(op, _ string) error {
		if op == "write" {
			if writes++; writes == 2 {
				return errors.New("the disk is full")
			}
		}
		return nil
	}
	a := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"isle","image":"img"}`)
	wantCodeOf(t, a, http.StatusInternalServerError, service.Internal)
	if got := len(fr.started()); got != n {
		t.Errorf("the Runner had %d starts, want %d", got, n)
	}
}
