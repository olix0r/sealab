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

// islandTexts are the allowances of the realm "isle" of islandStartTest, as a
// start gives them: sorted, each one once. The paths are not in the order of
// their texts, and two paths hold one text.
var islandTexts = []string{anthropicOut, openaiOut}

const isleIsland = `{"/a":"/openai","/b":"/anthropic","/c":"/again"}`

// islandStartTest gives a Linker whose root holds allowances and the network
// inet, and the realm isle that holds them all and the realm service.
func islandStartTest(t *testing.T) (*fakeRunner, *Linker, caller) {
	t.Helper()
	fr := newFakeRunner()
	l, root := newIslandLinker(t, fr, nil, map[string]string{"/openai": openaiOut, "/anthropic": anthropicOut, "/again": openaiOut})
	giveRoot(t, root, `"networks":{"inet":"`+inet+`"}`)
	newWords(t, root, `{"name":"isle","bind":["/sys/task","/sys/realm"],"networks":{"inet":"inet"},"island":`+isleIsland+`}`, "img")
	return fr, l, root
}

// wantStart compares the island and the network of the last start.
func wantStart(t *testing.T, fr *fakeRunner, what, network string, island []string) {
	t.Helper()
	starts := fr.started()
	got := starts[len(starts)-1]
	if got.Network != network || !slices.Equal(got.Tethers, island) {
		t.Errorf("%s: the Runner got the network %q and the island %q, want %q and %q", what, got.Network, got.Tethers, network, island)
	}
}

// A start that names no network has the island of its realm, and a start that
// names one has the network alone.
func TestAStartWithNoNetworkHasTheIslandOfItsRealm(t *testing.T) {
	fr, _, root := islandStartTest(t)
	spawnIn(t, root, `{"realm":"isle","image":"img"}`)
	wantStart(t, fr, "Spawn", "", islandTexts)
	spawnIn(t, root, `{"realm":"isle","image":"img","network":"inet"}`)
	wantStart(t, fr, "Spawn with a network", inet, nil)
}

// Run is a foreground start. A task starts another in its own realm, and in a
// realm that it made, by Spawn and by Run.
func TestEveryStartOfACallerHasTheIsland(t *testing.T) {
	fr, l, root := islandStartTest(t)
	task := socketOf(l.dir, spawnIn(t, root, `{"realm":"isle","image":"img"}`))
	own := socketCaller(task)
	newWordsBelow(t, own, `{"name":"sub","island":{"/x":"/b"}}`, "img")
	for _, c := range []struct {
		body string
		want []string
	}{
		{`{"image":"img"}`, islandTexts},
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

// A task of a daemon has the island of its realm, as each other task.
func TestTheTaskOfADaemonHasTheIsland(t *testing.T) {
	d := newDaemonTest(t)
	giveRoot(t, d.root, `"island":{"/a":"`+anthropicOut+`"}`)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","island":{"/a":"/a"}}`)
	d.make("live", "")
	d.starts(1)
	wantStart(t, d.fr, "a daemon", "", []string{anthropicOut})
}

// A realm with no island starts its tasks with a body that has no member
// island, as before a start could name one.
func TestAStartOfARealmWithNoIslandHasNoMemberIsland(t *testing.T) {
	fr, _, root := islandStartTest(t)
	newWords(t, root, `{"name":"plain","networks":{"inet":"inet"}}`, "img")
	for _, body := range []string{`{"realm":"plain","image":"img"}`, `{"realm":"plain","image":"img","network":"inet"}`} {
		spawnIn(t, root, body)
		starts := fr.started()
		got, err := json.Marshal(starts[len(starts)-1])
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(got), `"island"`) {
			t.Errorf("%s: the Runner got %s", body, got)
		}
	}
}

// No call that starts a task takes an allowance, a path of an island or a
// switch for one: the texts come from the held set alone.
func TestNoStartTakesAnIsland(t *testing.T) {
	fr, l, root := islandStartTest(t)
	n := len(fr.started())
	for _, member := range []string{`"island":["out tls to evil.example:443"]`, `"island":{"/a":"/a"}`, `"island":true`} {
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

// The island of a task is the one of its start: an added allowance reaches the
// next task, and not one that runs.
func TestAnAddedAllowanceReachesTheNextTask(t *testing.T) {
	fr, _, root := islandStartTest(t)
	spawnIn(t, root, `{"realm":"isle","image":"img"}`)
	giveRoot(t, root, `"island":{"/more":"out tcp to more.example:1"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"isle","island":{"/d":"/more"}}`)
	wantStart(t, fr, "the task that runs", "", islandTexts)
	spawnIn(t, root, `{"realm":"isle","image":"img"}`)
	wantStart(t, fr, "the next task", "", []string{"out tcp to more.example:1", anthropicOut, openaiOut})
}

const noRasta = "this host has no rasta, so no task runs in an island"

func refuseIslands(in runner.StartInput) error {
	if len(in.Tethers) > 0 {
		return service.Errorf(service.Unavailable, noRasta)
	}
	return nil
}

// The refusal of the Runner of an island reaches the caller as it is.
func TestTheRefusalOfAnIslandReachesTheCaller(t *testing.T) {
	fr, _, root := islandStartTest(t)
	fr.onStart = refuseIslands
	a := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"isle","image":"img"}`)
	wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
	if m := messageOf(a); m != noRasta {
		t.Errorf("the message is %q, want %q", m, noRasta)
	}
}

// A daemon that gets the refusal waits and tries again, as after each start
// that fails.
func TestADaemonOfAnIslandTriesAgainAfterARefusal(t *testing.T) {
	d := newDaemonTest(t)
	giveRoot(t, d.root, `"island":{"/a":"`+anthropicOut+`"}`)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","island":{"/a":"/a"}}`)
	d.fr.mu.Lock()
	d.fr.onStart = refuseIslands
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
		t.Fatalf("after the host took an island the daemon is %v", got)
	}
}

// islandMember returns the member island of an answer about a task, as
// PATH=TEXT, and nil when the answer has no such member.
func islandMember(t *testing.T, out map[string]any) []string {
	t.Helper()
	if _, ok := out["island"]; !ok {
		return nil
	}
	body, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	return islandOf(t, body)
}

// Show and the record give each allowance that the task started with, and
// keep it when the realm holds more, also across a restart. List and Wait do
// not give it, and a task in no island has none.
func TestATaskKeepsTheIslandOfItsStart(t *testing.T) {
	fr, l, root := islandStartTest(t)
	id := spawnIn(t, root, `{"realm":"isle","image":"img"}`)
	networked := spawnIn(t, root, `{"realm":"isle","image":"img","network":"inet"}`)
	want := []string{"/a=" + openaiOut, "/b=" + anthropicOut, "/c=" + openaiOut}
	giveRoot(t, root, `"island":{"/more":"out tcp to more.example:1"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"isle","island":{"/d":"/more"}}`)
	check := func(l *Linker) {
		t.Helper()
		root := rootCaller(l)
		show := func(task string) map[string]any {
			return callOK(t, root, taskSvc+"/Show", `{"realm":"isle","task":"`+task+`"}`)
		}
		if got := islandMember(t, show(id)); !slices.Equal(got, want) {
			t.Errorf("Show gives the island %q, want %q", got, want)
		}
		if got := show(networked); got["island"] != nil {
			t.Errorf("Show of a task with a network gives the island %v", got["island"])
		}
		for _, call := range []struct{ endpoint, body string }{
			{"/List", `{"realm":"isle"}`},
			{"/Wait", `{"realm":"isle","task":"` + id + `"}`},
		} {
			if a := mustCall(t, root, "POST", taskSvc+call.endpoint, call.body); a.status != http.StatusOK || strings.Contains(string(a.body), `"island"`) {
				t.Errorf("%s answers %d %s", call.endpoint, a.status, a.body)
			}
		}
	}
	check(l)
	// The member has the form of a realm's record, so that an earlier Linker
	// reads the record.
	if got := readRecordMap(t, l, id)["island"]; !jsonEqual(got, map[string]string{"/a": openaiOut, "/b": anthropicOut, "/c": openaiOut}) {
		t.Errorf("the record holds the island %v", got)
	}
	if got, ok := readRecordMap(t, l, networked)["island"]; ok {
		t.Errorf("the record of a task with a network holds the island %v", got)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	check(relink(t, fr, l, nil))
}

// The record holds the island before the Runner gets the start, so that no
// task runs in an island that its record does not give. A start whose record
// cannot take it starts nothing.
func TestTheRecordHoldsTheIslandBeforeTheStart(t *testing.T) {
	fr, l, root := islandStartTest(t)
	var seen any
	fr.onStart = func(in runner.StartInput) error {
		seen = readRecordMap(t, l, in.ID)["island"]
		return nil
	}
	spawnIn(t, root, `{"realm":"isle","image":"img"}`)
	if seen == nil {
		t.Error("the record had no island when the Runner got the start")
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
