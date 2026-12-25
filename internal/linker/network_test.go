package linker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

const inet = "pasta:--map-guest-addr,none"

// showNetworks returns the networks that Show gives of the realm ref, for c.
func showNetworks(t *testing.T, c caller, ref string) []networkEntry {
	t.Helper()
	var shown struct{ Networks []networkEntry }
	raw, _ := json.Marshal(callOK(t, c, realmSvc+"/Show", `{"realm":"`+ref+`"}`))
	json.Unmarshal(raw, &shown)
	return shown.Networks
}

// A task that gives a word gets the host's network that the word leads to, and
// Show says the word. A task that gives none has none, in the same realm.
func TestATaskTakesANetworkOfItsRealmByItsWord(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"networks":{"inet":"`+inet+`","db":"backend"}`)
	newNamed(t, root, `{"name":"top","networks":{"inet":"inet","db":"db"}}`)
	wantVolumes(t, "the networks", showNetworks(t, root, "top"), []networkEntry{{"db", "backend", "db"}, {"inet", inet, "inet"}})
	with := spawnIn(t, root, `{"realm":"top","image":"img","network":"inet"}`)
	without := spawnIn(t, root, `{"realm":"top","image":"img"}`)
	if got := fr.started(); got[0].Network != inet || got[1].Network != "" {
		t.Fatalf("the Runner started the networks %q and %q, want %q and none", got[0].Network, got[1].Network, inet)
	}
	if shown := taskShown(t, root, "top", with); shown["network"] != "inet" {
		t.Errorf("Show of the task gives %v", shown)
	}
	if shown, ok := taskShown(t, root, "top", without)["network"]; ok {
		t.Errorf("Show of a task with no network gives %v", shown)
	}
}

// A word that the realm lacks starts nothing, and the refusal lists the words.
func TestATaskIsRefusedANetworkThatItsRealmDoesNotHold(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"networks":{"inet":"`+inet+`","db":"backend"}`)
	newNamed(t, root, `{"name":"top","networks":{"inet":"inet","db":"db"}}`)
	newNamed(t, root, `{"name":"bare"}`)
	a := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"top","image":"img","network":"lan"}`)
	wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
	wantMessage(t, a, "the realm holds no network lan; its networks: db, inet")
	a = mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"bare","image":"img","network":"inet"}`)
	wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
	wantMessage(t, a, "the realm holds no network inet; its networks: none")
	a = mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"top","image":"img","network":"`+inet+`"}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	wantMessage(t, a, `"`+inet+`" is no word of the realm's networks; its networks: db, inet`)
	if n := len(fr.started()); n != 0 {
		t.Fatalf("the Runner received %d starts", n)
	}
}

// A realm that holds a network gives it to no realm below, unless the maker
// lends it by the word of the realm above.
func TestARealmBelowHoldsANetworkOnlyWhenItIsLent(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"networks":{"inet":"`+inet+`"}`)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`,"networks":{"inet":"inet"}}`)
	inside := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"top","image":"img"}`)))
	newBelow(t, inside, `{"name":"bare"}`)
	newBelow(t, inside, `{"name":"lent","networks":{"out":"inet"}}`)
	wantCodeOf(t, mustCall(t, inside, "POST", taskSvc+"/Spawn", `{"realm":"bare","image":"img","network":"inet"}`), http.StatusNotFound, service.NotFound)
	spawnIn(t, inside, `{"realm":"lent","image":"img","network":"out"}`)
	if got := fr.started()[1].Network; got != inet {
		t.Fatalf("the Runner started the network %q, want %q", got, inet)
	}
	wantCodeOf(t, mustCall(t, inside, "POST", realmSvc+"/New", `{"name":"full","networks":{"out":"`+inet+`"}}`), http.StatusBadRequest, service.InvalidArgument)
	a := mustCall(t, inside, "POST", realmSvc+"/New", `{"name":"lost","networks":{"out":"backend"}}`)
	wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
	wantMessage(t, a, "the source holds no network backend")
}

// The host's source passes the Runner's rule at a Bind of the root, and the
// refusal gives the rule.
func TestTheHostRefusesANetworkThatIsNoSourceOrNoWord(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	for _, networks := range []string{`{"x":"host"}`, `{"x":"container:abc"}`, `{"x":"pasta:--pcap,/tmp/x"}`, `{"x":""}`, `{"Bad":"pasta"}`} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"networks":`+networks+`}`), http.StatusBadRequest, service.InvalidArgument)
	}
	wantMessage(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"networks":{"x":"host"}}`), `"host" is not a network of the host: `+runner.NetworkRule)
}

// A source with a UDP port in or out is a source of the root, and a task of a
// realm that New makes with its word starts with the source. A form beside the
// two is refused by Bind, with a rule that names them, and by New.
func TestAUDPPortOfPastaIsASourceOfTheRoot(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	const source = "pasta:-u,47842,-4,-U,53,-u,53"
	giveRoot(t, root, `"networks":{"quic":"`+source+`"}`)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`,"networks":{"quic":"quic"}}`)
	spawnIn(t, root, `{"realm":"top","image":"img","network":"quic"}`)
	if got := fr.started()[0].Network; got != source {
		t.Fatalf("the Runner started the network %q, want %q", got, source)
	}
	for _, s := range []string{"pasta:-u", "pasta:-u,0", "pasta:-u,65536", "pasta:-u,1-2", "pasta:-u,127.0.0.1/5", "pasta:-u,5:6", "pasta:-t,5", "pasta:--udp-ports,5"} {
		a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"networks":{"x":"`+s+`"}}`)
		wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
		wantMessage(t, a, `"`+s+`" is not a network of the host: `+runner.NetworkRule)
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"low","networks":{"x":"`+s+`"}}`), http.StatusBadRequest, service.InvalidArgument)
	}
	for _, option := range []string{"-u,PORT", "-U,PORT"} {
		if !strings.Contains(runner.NetworkRule, option) {
			t.Errorf("the rule %q does not name %s", runner.NetworkRule, option)
		}
	}
}

func TestARealmHoldsAtMostSomeNetworks(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	var parts []string
	for i := range maxNetworks {
		parts = append(parts, fmt.Sprintf(`"n%c":"more"`, 'a'+i))
	}
	giveRoot(t, root, `"networks":{"more":"pasta"}`)
	newNamed(t, root, `{"name":"top","networks":{`+strings.Join(parts, ",")+`}}`)
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"top","networks":{"more":"more"}}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	wantMessage(t, a, fmt.Sprintf("a realm has at most %d networks", maxNetworks))
}

// A Bind adds a network while a task runs, and the task can give the word at
// its next Spawn. A Bind that changes a word or takes it away waits for the
// tasks.
func TestABindAddsANetworkAtAnyTimeAndChangesNoneWhileATaskRuns(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`}`)
	task := spawnIn(t, root, `{"realm":"top","image":"img"}`)
	giveRoot(t, root, `"networks":{"inet":"`+inet+`","inet2":"pasta"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","networks":{"inet":"inet"}}`)
	spawnIn(t, socketCaller(socketOf(dir, task)), `{"image":"img","network":"inet"}`)
	if got := fr.started()[1].Network; got != inet {
		t.Fatalf("the Runner started the network %q, want %q", got, inet)
	}
	for _, body := range []string{
		`{"realm":"top","networks":{"inet":"inet2"}}`,
		`{"realm":"top","exact":true,"bind":` + spawning + `,"images":{"img":"img"}}`,
	} {
		a := mustCall(t, root, "POST", realmSvc+"/Bind", body)
		wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
		if !strings.Contains(messageOf(a), "only a change that adds names, attributes, images, networks, devices or allowances, or that leads a word to the same source or a path of the island to the same text, is taken while a task runs") {
			t.Errorf("the refusal of %s is %q", body, messageOf(a))
		}
	}
	wantVolumes(t, "the networks", showNetworks(t, root, "top"), []networkEntry{{"inet", inet, "inet"}})
	callOK(t, root, taskSvc+"/Stop", `{"task":"`+task+`"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","networks":{"inet":"inet2"}}`)
	wantVolumes(t, "the networks after the task", showNetworks(t, root, "top"), []networkEntry{{"inet", "pasta", "inet2"}})
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","exact":true}`)
	if got := showNetworks(t, root, "top"); got != nil {
		t.Errorf("an exact Bind that names no network leaves %v", got)
	}
}

// A task whose network a Bind changes between the check of its word and its
// start does not start: it would run on a network that its realm no longer
// holds.
func TestATaskDoesNotStartOnANetworkThatABindTookAway(t *testing.T) {
	fr := newFakeRunner()
	var l *Linker
	var top *child
	l, _ = newTestLinker(t, fr, func(c *Config) {
		c.drawID = func() string {
			if top != nil {
				// The draw holds l.mu, as a Bind that commits does.
				top.held.store(top.held.load().bound, heldWords{images: top.held.load().images})
			}
			return newID()
		}
	})
	root := rootCaller(l)
	giveRoot(t, root, `"networks":{"inet":"`+inet+`"}`)
	id := newNamed(t, root, `{"name":"top","networks":{"inet":"inet"}}`)
	top = childOf(l, id)
	a := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"top","image":"img","network":"inet"}`)
	wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
	if n := len(fr.started()); n != 0 {
		t.Fatalf("the Runner received %d starts", n)
	}
}

// A change that leaves a realm below with a word that leads nowhere is refused,
// and a word that the realm above binds again leads the realm below to its new
// source.
func TestARealmBelowFollowsTheNetworksOfTheRealmAbove(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	giveRoot(t, root, `"networks":{"inet":"`+inet+`"}`)
	newNamed(t, root, `{"name":"a","networks":{"inet":"inet"}}`)
	newNamed(t, root, `{"name":"a/b","networks":{"out":"inet"}}`)
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","exact":true,"images":{"img":"img"}}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	if m := messageOf(a); !strings.Contains(m, "a/b") || !strings.Contains(m, "the source holds no network inet") {
		t.Errorf("the refusal is %q", m)
	}
	giveRoot(t, root, `"networks":{"inet2":"pasta"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","networks":{"inet":"inet2"}}`)
	wantVolumes(t, "the networks below", showNetworks(t, root, "a/b"), []networkEntry{{"out", "pasta", ""}})
}

// GET / of a task, Show without realm and List give the realm's networks. A
// change of the names that a realm serves keeps them.
func TestTheRootShowAndListGiveTheNetworks(t *testing.T) {
	d := newDaemonTest(t)
	giveRoot(t, d.root, `"networks":{"inet":"`+inet+`"}`)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","bind":`+spawning+`,"networks":{"inet":"inet"}}`)
	d.make("inbox", `,"serve":["inbox"]`)
	want := []networkEntry{{"inet", inet, ""}}
	inside := socketCaller(socketOf(d.dir, spawnIn(t, d.root, `{"realm":"a","image":"img"}`)))
	wantVolumes(t, "GET / of the task", readRoot(t, mustCall(t, inside, "GET", "/", "")).Networks, want)
	var out struct {
		Networks []networkEntry
		Realms   []struct{ Networks []networkEntry }
	}
	raw, _ := json.Marshal(callOK(t, inside, realmSvc+"/Show", `{}`))
	json.Unmarshal(raw, &out)
	wantVolumes(t, "Show of the task's realm", out.Networks, want)
	raw, _ = json.Marshal(callOK(t, d.root, realmSvc+"/List", `{}`))
	json.Unmarshal(raw, &out)
	wantVolumes(t, "List", out.Realms[0].Networks, want)
}

// Each task of a daemon has the network of the daemon's word, also after a
// restart of the Linker, and a word that the realm lacks makes no daemon.
func TestEachTaskOfADaemonHasItsNetwork(t *testing.T) {
	d := newDaemonTest(t)
	giveRoot(t, d.root, `"networks":{"inet":"`+inet+`"}`)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","networks":{"inet":"inet"}}`)
	a := mustCall(t, d.root, "POST", taskSvc+"/NewDaemon", `{"name":"live","realm":"a","image":"img","network":"lan"}`)
	wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
	wantMessage(t, a, "the realm holds no network lan; its networks: inet")
	d.make("live", `,"network":"inet"`)
	first := d.starts(1)[0]
	if got := d.show("live")["network"]; got != "inet" {
		t.Errorf("Show of the daemon gives the network %v", got)
	}
	d.restart()
	if got := d.show("live")["network"]; got != "inet" {
		t.Errorf("Show of the daemon after a restart gives the network %v", got)
	}
	if got := taskShown(t, d.root, "a", first)["network"]; got != "inet" {
		t.Errorf("Show of the task after a restart gives the network %v", got)
	}
	d.settle("live")
	d.end(first, runner.StateExited, nil)
	d.clk.waitWaits(t, 1)
	d.clk.advance(daemonDelayFirst)
	d.starts(2)
	for i, s := range d.fr.started() {
		if s.Network != inet {
			t.Errorf("the start %d has the network %q, want %q", i, s.Network, inet)
		}
	}
}

// A restart resolves the networks of each realm again, and holds a realm whose
// network is no source.
func TestARealmKeepsItsNetworksAcrossARestartAndABadOneIsHeld(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"networks":{"inet":"`+inet+`"}`)
	newNamed(t, root, `{"name":"top","networks":{"inet":"inet"}}`)
	newNamed(t, root, `{"name":"top/low","networks":{"out":"inet"}}`)
	bad := newNamed(t, root, `{"name":"bad","networks":{"inet":"inet"}}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	rec := readRecordMap(t, l, bad)
	rec["networks"] = map[string]any{"inet": "host"}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(recordFile(l, bad), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l, nil)
	root = rootCaller(l2)
	wantVolumes(t, "the networks", showNetworks(t, root, "top"), []networkEntry{{"inet", inet, "inet"}})
	wantVolumes(t, "the networks below", showNetworks(t, root, "top/low"), []networkEntry{{"out", inet, ""}})
	wantKept(t, fr, l2, bad)
}

// A record of a Linker from before the networks restores as it was: the
// Linker serves the realm and its task with the same answers, and writes
// neither record again.
func TestARecordFromBeforeTheNetworksRestoresUnchanged(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	realm := newNamed(t, root, `{"name":"top","bind":["sealab.task"],"env":{"A":"1"},"workdir":"/work"}`)
	task := spawnIn(t, root, `{"realm":"top","image":"img","label":"one"}`)
	before := []any{showOf(t, root, "top"), taskShown(t, root, "top", task)}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	old := map[string]string{
		realm: `{"id":"` + realm + `","parent":"root","name":"top","services":{"sealab.task":"sealab.task"},"images":{"img":"localhost/img"},"env":{"A":"1"},"workdir":"/work","memory_max":2147483648,"processes_max":512,"no_run":true}`,
		task:  "",
	}
	rec := readRecordMap(t, l, task)
	old[task] = fmt.Sprintf(`{"id":"%s","parent":"%s","label":"one","image":"localhost/img","services":null,"word":"img","inherits":true,"started_at":"%s","trace":"%s","trace_by":"%s","span":"%s"}`,
		task, realm, rec["started_at"], rec["trace"], rec["trace_by"], rec["span"])
	for id, text := range old {
		if err := os.WriteFile(recordFile(l, id), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l2 := relink(t, fr, l, nil)
	root = rootCaller(l2)
	// The record holds a full name, which is no word that New takes.
	for _, e := range before[0].(map[string]any)["images"].([]any) {
		delete(e.(map[string]any), "given")
	}
	if after := []any{showOf(t, root, "top"), taskShown(t, root, "top", task)}; !jsonEqual(before, after) {
		t.Errorf("the restore changed the answers:\n%v\n%v", before, after)
	}
	for id, text := range old {
		if got, err := os.ReadFile(recordFile(l2, id)); err != nil || string(got) != text {
			t.Errorf("the record of %s is\n%s\nwant\n%s\n%v", id, got, text, err)
		}
	}
}

// A record of a daemon from before the networks and the devices restores as it
// was too. The daemon is stopped: a start would count itself in the record.
func TestADaemonRecordFromBeforeTheNetworksRestoresUnchanged(t *testing.T) {
	d := newDaemonTest(t)
	id := d.make("live", `,"env":{"K":"v"},"workdir":"/work"`)
	d.starts(1)
	d.call("StopDaemon", "live")
	d.settle("live")
	before := d.show("live")
	if err := d.l.Close(); err != nil {
		t.Fatal(err)
	}
	rec := readRecordMap(t, d.l, id)
	old := fmt.Sprintf(`{"id":"%s","parent":"%s","name":"live","image":"localhost/img","services":null,"word":"img","args":["run"],"env":{"K":"v"},"workdir":"/work","daemon":true,"stopped":true,"starts":1,"last_state":"stopped","last_ended_at":"%s"}`,
		id, rec["parent"], rec["last_ended_at"])
	if err := os.WriteFile(recordFile(d.l, id), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	d.restart()
	d.settle("live")
	if after := d.show("live"); !jsonEqual(before, after) {
		t.Errorf("the restore changed the answer:\n%v\n%v", before, after)
	}
	if got, err := os.ReadFile(recordFile(d.l, id)); err != nil || string(got) != old {
		t.Errorf("the record is\n%s\nwant\n%s\n%v", got, old, err)
	}
	d.call("StartDaemon", "live")
	d.starts(2)
	if s := d.fr.started()[1]; s.Network != "" || s.Devices != nil {
		t.Errorf("the start has the network %q and the devices %q, want none", s.Network, s.Devices)
	}
}

// The descriptions say how many networks a realm holds, that a word is no wall
// inside the realm, that the traffic does not pass the socket, and that a
// Bind can overtake a start.
func TestTheDescriptionsSayWhatANetworkIs(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	for _, c := range []struct{ service, want string }{
		{RealmService, fmt.Sprintf("At most %d networks.", maxNetworks)},
		{RealmService, "Its traffic does not pass through the realm's socket, and no call or log of the system shows it."},
		{TaskService, "The word states what the task is for, and is no wall inside the realm: another task of the realm may give it."},
		{TaskService, "unavailable when the realm is being removed, when a Bind changes a network or a device of the call before the task starts,"},
	} {
		if a := mustCall(t, rootCaller(l), "GET", "/"+c.service, ""); !strings.Contains(string(a.body), c.want) {
			t.Errorf("the description of %s does not say %q", c.service, c.want)
		}
	}
}
