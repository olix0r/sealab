package linker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

const gpu = "nvidia.com/gpu=0"

// showDevices returns the devices that Show gives of the realm ref, for c.
func showDevices(t *testing.T, c caller, ref string) []deviceEntry {
	t.Helper()
	var shown struct{ Devices []deviceEntry }
	raw, _ := json.Marshal(callOK(t, c, realmSvc+"/Show", `{"realm":"`+ref+`"}`))
	json.Unmarshal(raw, &shown)
	return shown.Devices
}

// A task that gives words gets the host's devices that they lead to, in its
// order and each once, beside its network, and Show says the words. A task that
// gives none has none, in the same realm.
func TestATaskTakesDevicesOfItsRealmByTheirWords(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"networks":{"inet":"pasta"},"devices":{"gpu":"`+gpu+`","other":"nvidia.com/gpu=1","same":"`+gpu+`"}`)
	newNamed(t, root, `{"name":"top","networks":{"inet":"inet"},"devices":{"gpu":"gpu","other":"other","same":"same"}}`)
	wantVolumes(t, "the devices", showDevices(t, root, "top"), []deviceEntry{{"gpu", gpu, "gpu"}, {"other", "nvidia.com/gpu=1", "other"}, {"same", gpu, "same"}})
	with := spawnIn(t, root, `{"realm":"top","image":"img","network":"inet","devices":["other","gpu","same"]}`)
	without := spawnIn(t, root, `{"realm":"top","image":"img"}`)
	got := fr.started()
	if want := []string{"nvidia.com/gpu=1", gpu}; !slices.Equal(got[0].Devices, want) || got[0].Network != "pasta" || got[1].Devices != nil {
		t.Fatalf("the Runner started %+v and %+v, want the devices %q and none", got[0], got[1], want)
	}
	if shown := taskShown(t, root, "top", with); fmt.Sprint(shown["devices"]) != "[other gpu same]" {
		t.Errorf("Show of the task gives %v", shown)
	}
	if shown, ok := taskShown(t, root, "top", without)["devices"]; ok {
		t.Errorf("Show of a task with no device gives %v", shown)
	}
}

// One word that the realm lacks among those that it holds starts nothing, and
// so do a source in the place of a word and a word given twice.
func TestATaskIsRefusedADeviceThatItsRealmDoesNotHold(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"devices":{"gpu":"`+gpu+`"}`)
	newNamed(t, root, `{"name":"top","devices":{"gpu":"gpu"}}`)
	for _, c := range []struct {
		devices string
		status  int
		code    string
		message string
	}{
		{`["gpu","npu"]`, http.StatusNotFound, service.NotFound, "the realm holds no device npu; its devices: gpu"},
		{`["` + gpu + `"]`, http.StatusBadRequest, service.InvalidArgument, `"` + gpu + `" is no word of the realm's devices; its devices: gpu`},
		{`["gpu","gpu"]`, http.StatusBadRequest, service.InvalidArgument, "devices gives the word gpu twice"},
	} {
		a := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"top","image":"img","devices":`+c.devices+`}`)
		wantCodeOf(t, a, c.status, c.code)
		wantMessage(t, a, c.message)
	}
	if n := len(fr.started()); n != 0 {
		t.Fatalf("the Runner received %d starts", n)
	}
}

// A realm that holds a device gives it to no realm below, unless the maker
// lends it by the word of the realm above.
func TestARealmBelowHoldsADeviceOnlyWhenItIsLent(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"devices":{"gpu":"`+gpu+`"}`)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`,"devices":{"gpu":"gpu"}}`)
	inside := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"top","image":"img"}`)))
	newBelow(t, inside, `{"name":"bare"}`)
	newBelow(t, inside, `{"name":"lent","devices":{"out":"gpu"}}`)
	wantCodeOf(t, mustCall(t, inside, "POST", taskSvc+"/Spawn", `{"realm":"bare","image":"img","devices":["gpu"]}`), http.StatusNotFound, service.NotFound)
	spawnIn(t, inside, `{"realm":"lent","image":"img","devices":["out"]}`)
	if got := fr.started()[1].Devices; !slices.Equal(got, []string{gpu}) {
		t.Fatalf("the Runner started the devices %q, want %q", got, gpu)
	}
	wantCodeOf(t, mustCall(t, inside, "POST", realmSvc+"/New", `{"name":"full","devices":{"out":"`+gpu+`"}}`), http.StatusBadRequest, service.InvalidArgument)
	a := mustCall(t, inside, "POST", realmSvc+"/New", `{"name":"lost","devices":{"out":"npu"}}`)
	wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
	wantMessage(t, a, "the source holds no device npu")
}

// The host's source passes the Runner's rule at a Bind of the root, and the
// refusal gives the rule. A path of the host other than /dev/kvm is no source.
// The root holds a bounded number.
func TestTheHostRefusesADeviceThatIsNoSource(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	var parts []string
	for i := range maxDevices {
		parts = append(parts, fmt.Sprintf(`"n%c":"%s"`, 'a'+i, gpu))
	}
	giveRoot(t, root, `"devices":{`+strings.Join(parts, ",")+`}`)
	wantMessage(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"devices":{"more":"`+gpu+`"}}`), fmt.Sprintf("the root has at most %d devices", maxDevices))
	for _, devices := range []string{`{"na":"/dev/sda"}`, `{"na":""}`} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"devices":`+devices+`}`), http.StatusBadRequest, service.InvalidArgument)
	}
	wantMessage(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"devices":{"na":"/dev/sda"}}`), `"/dev/sda" is not a device of the host: `+runner.DeviceRule)
}

// A Bind adds a device while a task runs, and the task can give the word at
// its next Spawn. A Bind that changes a word or takes it away waits for the
// tasks.
func TestABindAddsADeviceAtAnyTimeAndChangesNoneWhileATaskRuns(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"top","bind":`+spawning+`}`)
	task := spawnIn(t, root, `{"realm":"top","image":"img"}`)
	giveRoot(t, root, `"devices":{"gpu":"`+gpu+`","gpu2":"nvidia.com/gpu=1"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","devices":{"gpu":"gpu"}}`)
	spawnIn(t, socketCaller(socketOf(dir, task)), `{"image":"img","devices":["gpu"]}`)
	if got := fr.started()[1].Devices; !slices.Equal(got, []string{gpu}) {
		t.Fatalf("the Runner started the devices %q, want %q", got, gpu)
	}
	for _, body := range []string{
		`{"realm":"top","devices":{"gpu":"gpu2"}}`,
		`{"realm":"top","exact":true,"bind":` + spawning + `,"images":{"img":"img"}}`,
	} {
		a := mustCall(t, root, "POST", realmSvc+"/Bind", body)
		wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
		if !strings.Contains(messageOf(a), "only a change that adds names, attributes, images, networks, devices or tethers, or that leads a word to the same source or a path of a tether to the same text, is taken while a task runs") {
			t.Errorf("the refusal of %s is %q", body, messageOf(a))
		}
	}
	wantVolumes(t, "the devices", showDevices(t, root, "top"), []deviceEntry{{"gpu", gpu, "gpu"}})
	callOK(t, root, taskSvc+"/Stop", `{"task":"`+task+`"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","devices":{"gpu":"gpu2"}}`)
	wantVolumes(t, "the devices after the task", showDevices(t, root, "top"), []deviceEntry{{"gpu", "nvidia.com/gpu=1", "gpu2"}})
	callOK(t, root, realmSvc+"/Bind", `{"realm":"top","exact":true}`)
	if got := showDevices(t, root, "top"); got != nil {
		t.Errorf("an exact Bind that names no device leaves %v", got)
	}
}

// A task whose device a Bind changes between the check of its word and its
// start does not start: it would run with a device that its realm no longer
// holds.
func TestATaskDoesNotStartWithADeviceThatABindTookAway(t *testing.T) {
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
	giveRoot(t, root, `"devices":{"gpu":"`+gpu+`"}`)
	id := newNamed(t, root, `{"name":"top","devices":{"gpu":"gpu"}}`)
	top = childOf(l, id)
	a := mustCall(t, root, "POST", taskSvc+"/Spawn", `{"realm":"top","image":"img","devices":["gpu"]}`)
	wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
	if n := len(fr.started()); n != 0 {
		t.Fatalf("the Runner received %d starts", n)
	}
}

// A change that leaves a realm below with a word that leads nowhere is refused,
// and a word that the realm above binds again leads the realm below to its new
// source.
func TestARealmBelowFollowsTheDevicesOfTheRealmAbove(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	root := rootCaller(l)
	giveRoot(t, root, `"devices":{"gpu":"`+gpu+`"}`)
	newNamed(t, root, `{"name":"a","devices":{"gpu":"gpu"}}`)
	newNamed(t, root, `{"name":"a/b","devices":{"out":"gpu"}}`)
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"a","exact":true,"images":{"img":"img"}}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	if m := messageOf(a); !strings.Contains(m, "a/b") || !strings.Contains(m, "the source holds no device gpu") {
		t.Errorf("the refusal is %q", m)
	}
	giveRoot(t, root, `"devices":{"gpu2":"nvidia.com/gpu=1"}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","devices":{"gpu":"gpu2"}}`)
	wantVolumes(t, "the devices below", showDevices(t, root, "a/b"), []deviceEntry{{"out", "nvidia.com/gpu=1", ""}})
}

// GET / of a task, Show without realm and List give the realm's devices. A
// change of the names that a realm serves keeps them.
func TestTheRootShowAndListGiveTheDevices(t *testing.T) {
	d := newDaemonTest(t)
	giveRoot(t, d.root, `"devices":{"gpu":"`+gpu+`"}`)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","bind":`+spawning+`,"devices":{"gpu":"gpu"}}`)
	d.make("inbox", `,"serve":["inbox"]`)
	want := []deviceEntry{{"gpu", gpu, ""}}
	inside := socketCaller(socketOf(d.dir, spawnIn(t, d.root, `{"realm":"a","image":"img"}`)))
	wantVolumes(t, "GET / of the task", readRoot(t, mustCall(t, inside, "GET", "/", "")).Devices, want)
	var out struct {
		Devices []deviceEntry
		Realms  []struct{ Devices []deviceEntry }
	}
	raw, _ := json.Marshal(callOK(t, inside, realmSvc+"/Show", `{}`))
	json.Unmarshal(raw, &out)
	wantVolumes(t, "Show of the task's realm", out.Devices, want)
	raw, _ = json.Marshal(callOK(t, d.root, realmSvc+"/List", `{}`))
	json.Unmarshal(raw, &out)
	wantVolumes(t, "List", out.Realms[0].Devices, want)
}

// Each task of a daemon has the device of the daemon's word, also after a
// restart of the Linker, and a word that the realm lacks makes no daemon.
func TestEachTaskOfADaemonHasItsDevice(t *testing.T) {
	d := newDaemonTest(t)
	giveRoot(t, d.root, `"devices":{"gpu":"`+gpu+`"}`)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","devices":{"gpu":"gpu"}}`)
	a := mustCall(t, d.root, "POST", taskSvc+"/NewDaemon", `{"name":"live","realm":"a","image":"img","devices":["lan"]}`)
	wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
	wantMessage(t, a, "the realm holds no device lan; its devices: gpu")
	d.make("live", `,"devices":["gpu"]`)
	first := d.starts(1)[0]
	if got := d.show("live")["devices"]; fmt.Sprint(got) != "[gpu]" {
		t.Errorf("Show of the daemon gives the device %v", got)
	}
	d.restart()
	if got := d.show("live")["devices"]; fmt.Sprint(got) != "[gpu]" {
		t.Errorf("Show of the daemon after a restart gives the device %v", got)
	}
	if got := taskShown(t, d.root, "a", first)["devices"]; fmt.Sprint(got) != "[gpu]" {
		t.Errorf("Show of the task after a restart gives the device %v", got)
	}
	d.settle("live")
	d.end(first, runner.StateExited, nil)
	d.clk.waitWaits(t, 1)
	d.clk.advance(daemonDelayFirst)
	d.starts(2)
	for i, s := range d.fr.started() {
		if !slices.Equal(s.Devices, []string{gpu}) {
			t.Errorf("the start %d has the device %q, want %q", i, s.Devices, gpu)
		}
	}
}

// A restart resolves the devices of each realm again, and holds a realm whose
// device is no source.
func TestARealmKeepsItsDevicesAcrossARestartAndABadOneIsHeld(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"devices":{"gpu":"`+gpu+`"}`)
	newNamed(t, root, `{"name":"top","devices":{"gpu":"gpu"}}`)
	newNamed(t, root, `{"name":"top/low","devices":{"out":"gpu"}}`)
	bad := newNamed(t, root, `{"name":"bad","devices":{"gpu":"gpu"}}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	rec := readRecordMap(t, l, bad)
	rec["devices"] = map[string]any{"gpu": "/dev/sda"}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(recordFile(l, bad), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l, nil)
	root = rootCaller(l2)
	wantVolumes(t, "the devices", showDevices(t, root, "top"), []deviceEntry{{"gpu", gpu, "gpu"}})
	wantVolumes(t, "the devices below", showDevices(t, root, "top/low"), []deviceEntry{{"out", gpu, ""}})
	wantKept(t, fr, l2, bad)
}

// The descriptions say how many devices a realm holds, that no limit bounds
// what a task takes of one, and which task writes on its root.
func TestTheDescriptionsSayWhatADeviceIs(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	for _, c := range []struct{ service, want string }{
		{RealmService, fmt.Sprintf("At most %d devices.", maxDevices)},
		{RealmService, "No limit of a realm bounds the memory of a device or its time."},
		{TaskService, "A task whose only device is /dev/kvm has a read-only root too. The root of a task with another device is not read-only: what the task writes there is on the host's disk, no limit counts it, and it goes with the task."},
		{RealmService, "with the CDI name of a device of the host as its source, VENDOR/CLASS=NAME, or the path /dev/kvm, and no other path."},
	} {
		if a := mustCall(t, rootCaller(l), "GET", "/"+c.service, ""); !strings.Contains(string(a.body), c.want) {
			t.Errorf("the description of %s does not say %q", c.service, c.want)
		}
	}
}

// The root lends /dev/kvm by a word, to a realm and to a realm below it, and
// their tasks get the path. A realm gives the word, and not the path.
func TestDevKVMIsLentByAWordAlone(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"devices":{"kvm":"/dev/kvm"}`)
	newNamed(t, root, `{"name":"top","devices":{"kvm":"kvm"}}`)
	newNamed(t, root, `{"name":"top/low","devices":{"vm":"kvm"}}`)
	n := len(fr.started())
	spawnIn(t, root, `{"realm":"top","image":"img","devices":["kvm"]}`)
	spawnIn(t, root, `{"realm":"top/low","image":"img","devices":["vm"]}`)
	for _, s := range fr.started()[n:] {
		if !slices.Equal(s.Devices, []string{"/dev/kvm"}) {
			t.Errorf("a task has the devices %q", s.Devices)
		}
	}
	for _, name := range []string{"path", "top/path"} {
		a := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"`+name+`","devices":{"kvm":"/dev/kvm"}}`)
		wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
		if m := messageOf(a); !strings.Contains(m, "word of the") {
			t.Errorf("%s: the refusal is %q", name, m)
		}
	}
}

// A record of the root with a device whose source is refused is held, as the
// record of a root that holds /dev/kvm is by a Linker that takes no path: the
// root holds no word, and a realm that takes any word of the root is held too,
// also one that takes no device. A realm that takes none restores.
func TestARecordOfTheRootWithABadDeviceIsHeld(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"images":{"other":"localhost/other"},"devices":{"gpu":"`+gpu+`"}`)
	takes := newNamed(t, root, `{"name":"takes","images":{"i":"other"}}`)
	callOK(t, root, realmSvc+"/New", `{"name":"bare"}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	putRecord(t, l, rootRecordID, map[string]any{"images": map[string]string{"other": "localhost/other"}, "devices": map[string]string{"gpu": "/dev/other"}})
	l = relink(t, fr, l, nil)
	root = rootCaller(l)
	if shown := callOK(t, root, realmSvc+"/Show", `{}`); shown["images"] != nil || shown["devices"] != nil {
		t.Errorf("Show of the root gives %v", shown)
	}
	callOK(t, root, realmSvc+"/Show", `{"realm":"bare"}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"takes"}`), http.StatusNotFound, service.NotFound)
	wantKept(t, fr, l, takes)
}
