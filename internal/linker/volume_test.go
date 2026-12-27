package linker

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

func volumeRunner(names ...string) *fakeRunner {
	fr := newFakeRunner()
	fr.volumes = names
	return fr
}

// volumesOfRoot returns the member volumes of GET / of c.
func volumesOfRoot(t *testing.T, c caller) []volumeEntry {
	t.Helper()
	return readRoot(t, mustCall(t, c, "GET", "/", "")).Volumes
}

// showVolumes returns the volumes that Show gives of the realm ref, for c.
func showVolumes(t *testing.T, c caller, ref string) []volumeEntry {
	t.Helper()
	var shown struct{ Volumes []volumeEntry }
	raw, _ := json.Marshal(callOK(t, c, realmSvc+"/Show", `{"realm":"`+ref+`"}`))
	json.Unmarshal(raw, &shown)
	return shown.Volumes
}

func wantVolumes[V any](t *testing.T, what string, got, want []V) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s:\n got %+v\nwant %+v", what, got, want)
	}
}

// A realm has volumes: each task of it has each volume
// at /vol/NAME, read-write or read-only. A task reads its realm's
// volumes in GET /, apart from its services, each with its name and where it
// is, and its maker reads them in Show, each with its source.
func TestEachTaskOfARealmHasEachVolumeAtVolName(t *testing.T) {
	fr := volumeRunner("team.src", "team.cache")
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	dev := newNamed(t, root, `{"name":"dev","bind":["`+serviceA+`"],"volumes":["team.src:src","team.cache:gocache:ro"]}`)
	id := spawnIn(t, root, `{"realm":"dev","image":"img"}`)
	wantVolumes(t, "the task's volumes", fr.started()[0].Volumes, []runner.Volume{
		{Name: "team.cache", Path: "/vol/gocache", Mode: "ro"},
		{Name: "team.src", Path: "/vol/src", Mode: "rw"},
	})
	task := socketCaller(socketOf(dir, id))
	if got := heldNames(t, task); !slices.Equal(got, []string{serviceA}) {
		t.Fatalf("the task holds the names %v, and a volume is no name", got)
	}
	wantVolumes(t, "GET / of the task", volumesOfRoot(t, task), []volumeEntry{
		{Name: "gocache", Path: "/vol/gocache", Mode: "ro"},
		{Name: "src", Path: "/vol/src", Mode: "rw"},
	})
	wantVolumes(t, "Show of dev", showVolumes(t, root, "dev"), []volumeEntry{
		{Name: "gocache", Path: "/vol/gocache", Mode: "ro", Source: "team.cache", Given: "team.cache:gocache:ro"},
		{Name: "src", Path: "/vol/src", Mode: "rw", Source: "team.src", Given: "team.src:src:rw"},
	})
	if rec := readRecordMap(t, l, dev); !reflect.DeepEqual(rec["volumes"], []any{
		map[string]any{"source": "team.src", "name": "src", "mode": "rw"},
		map[string]any{"source": "team.cache", "name": "gocache", "mode": "ro"},
	}) {
		t.Fatalf("the record holds the volumes %v", rec["volumes"])
	}
}

// A realm below gets a volume by the name that the realm above has it by,
// and never more than the realm above has: a read-only volume stays
// read-only. Its source is no name that the realm above does not have, and
// no path. Show gives each source as the maker gave it.
func TestARealmBelowGetsAVolumeByItsNameAbove(t *testing.T) {
	fr := volumeRunner("team.src", "team.cache")
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","bind":["sealab.realm","sealab.task"],"volumes":["team.src:work","team.cache:gocache:ro"]}`)
	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"dev","image":"img"}`)))
	newBelow(t, task, `{"name":"build","volumes":["work:src:ro","gocache:cache"]}`)
	spawnIn(t, task, `{"realm":"build","image":"img"}`)
	starts := fr.started()
	wantVolumes(t, "the volumes of a task of the realm below", starts[len(starts)-1].Volumes, []runner.Volume{
		{Name: "team.cache", Path: "/vol/cache", Mode: "ro"},
		{Name: "team.src", Path: "/vol/src", Mode: "ro"},
	})
	wantVolumes(t, "Show", showVolumes(t, task, "build"), []volumeEntry{
		{Name: "cache", Path: "/vol/cache", Mode: "ro", Source: "gocache", Given: "gocache:cache:rw"},
		{Name: "src", Path: "/vol/src", Mode: "ro", Source: "work", Given: "work:src:ro"},
	})
	for _, v := range []string{"nope:x", "/vol/work:x", "/work:x", "team.src:x"} {
		wantCodeOf(t, mustCall(t, task, "POST", realmSvc+"/New", `{"name":"other","volumes":["`+v+`"]}`), http.StatusNotFound, service.NotFound)
	}
}

// A volume is SOURCE:NAME or SOURCE:NAME:MODE. NAME has the form of one part
// of a realm's name, and no two volumes of a realm have one name. A source that
// the host does not offer is not_found.
func TestAVolumeIsCheckedAtNew(t *testing.T) {
	fr := volumeRunner("team.src", "team.cache", "sealab.other")
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	for _, vs := range []string{
		`"team.src"`, `"team.src:/work"`, `"team.src:/vol/work"`, `"team.src:a/b"`, `"team.src:Work"`, `"team.src:9work"`, `"team.src:-w"`,
		`"team.src:w.x"`, `"team.src:w_x"`, `"team.src:` + strings.Repeat("w", 64) + `"`, `"team.src:work:rx"`, `":work"`, `"team.src:a:ro:x"`, `"team.src:"`,
		`"team.src:work","team.cache:work"`, `"team.src:work","team.cache:work:ro"`,
	} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"dev","volumes":[`+vs+`]}`), http.StatusBadRequest, service.InvalidArgument)
	}
	a := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"dev","volumes":["team.src:work","team.cache:work"]}`)
	if says := "the realm has two volumes named work"; !strings.Contains(string(a.body), says) {
		t.Errorf("two volumes of one name answered %s, want the message %q", a.body, says)
	}
	newNamed(t, root, `{"name":"rw","volumes":["team.src:work:rw"]}`)
	wantVolumes(t, "Show of a volume given :rw", showVolumes(t, root, "rw"), []volumeEntry{
		{Name: "work", Path: "/vol/work", Mode: "rw", Source: "team.src", Given: "team.src:work:rw"},
	})
	newNamed(t, root, `{"name":"long","volumes":["team.src:`+strings.Repeat("w", 63)+`"]}`)
	for _, vs := range []string{`"team.gone:work"`, `"sealab.other:work"`, `"sealab.task:work"`} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"dev","volumes":[`+vs+`]}`), http.StatusNotFound, service.NotFound)
	}
}

// A Bind sets the volumes that it gives, and takes none away. A Bind whose
// volume the host does not offer is not_found, and adds nothing, also no name
// that its body gives beside it.
func TestABindSetsAVolumeAndARefusedBindAddsNothing(t *testing.T) {
	fr := volumeRunner("team.src", "team.cache")
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","volumes":["team.src:src"]}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"dev","bind":["`+serviceA+`"],"volumes":["team.gone:cache"]}`), http.StatusNotFound, service.NotFound)
	if got := namesIn(callOK(t, root, realmSvc+"/Show", `{"realm":"dev"}`), "services", "name"); len(got) != 0 {
		t.Fatalf("dev holds %v after the refusals", got)
	}
	callOK(t, root, realmSvc+"/Bind", `{"realm":"dev","bind":["`+serviceA+`"],"volumes":["team.cache:cache"]}`)
	spawnIn(t, root, `{"realm":"dev","image":"img"}`)
	wantVolumes(t, "the task's volumes", fr.started()[0].Volumes, []runner.Volume{{Name: "team.cache", Path: "/vol/cache", Mode: "rw"}, {Name: "team.src", Path: "/vol/src", Mode: "rw"}})
	if m := fr.made(); len(m) != 1 {
		t.Fatalf("the Runner made %+v, want dev alone, once", m)
	}
}

// The word sealab.volume is no source of a volume. A New with it, from the
// host or from a task, gets the answer for a source that the realm above does
// not give, and the Runner makes nothing. The task passes down a volume that
// its realm holds, read-write or read-only.
func TestSealabVolumeIsNoSourceOfAVolume(t *testing.T) {
	fr := volumeRunner("team.src")
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","bind":["sealab.realm","sealab.task"],"volumes":["team.src:work"]}`)
	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"dev","image":"img"}`)))
	newBelow(t, task, `{"name":"rw","volumes":["work:work"]}`)
	newBelow(t, task, `{"name":"ro","volumes":["work:notes:ro"]}`)
	made := len(fr.made())
	const (
		hostOffers = `the host offers no volume "sealab.volume", the source of the volume "x"`
		realmAbove = `the realm above holds and owns no volume "sealab.volume", the source of the volume "x"`
	)
	for _, c := range []struct {
		from    caller
		body    string
		message string
	}{
		{root, `{"name":"top","volumes":["sealab.volume:x"]}`, hostOffers},
		{root, `{"name":"dev/sub","volumes":["sealab.volume:x:ro"]}`, realmAbove},
		{task, `{"name":"sub","volumes":["sealab.volume:x"]}`, realmAbove},
		{task, `{"name":"sub","volumes":["work:work","sealab.volume:x:ro"]}`, realmAbove},
		{task, `{"name":"rw/sub","volumes":["sealab.volume:x"]}`, realmAbove},
	} {
		a := mustCall(t, c.from, "POST", realmSvc+"/New", c.body)
		wantCodeOf(t, a, http.StatusNotFound, service.NotFound)
		wantMessage(t, a, c.message)
	}
	if m := fr.made(); len(m) != made {
		t.Fatalf("the Runner made %+v for a refused New", m[made:])
	}
	spawnIn(t, task, `{"realm":"ro","image":"img"}`)
	starts := fr.started()
	wantVolumes(t, "the volumes of a task of ro", starts[len(starts)-1].Volumes, []runner.Volume{{Name: "team.src", Path: "/vol/notes", Mode: "ro"}})
}

// A realm keeps its volumes across a restart of the Linker, also while a
// volume is gone from the host: the Linker still names it to the Runner,
// which refuses the start.
func TestARealmKeepsItsVolumesAcrossARestart(t *testing.T) {
	fr := volumeRunner("team.src")
	l, _ := newTestLinker(t, fr, nil)
	dev := newNamed(t, rootCaller(l), `{"name":"dev","volumes":["team.src:src:ro"]}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	fr.forget(dev)
	fr.mu.Lock()
	fr.volumes = nil
	fr.mu.Unlock()
	l2 := relink(t, fr, l, nil)
	if m := fr.made(); len(m) != 2 {
		t.Fatalf("the Runner made %+v, want dev again", m)
	}
	spawnIn(t, rootCaller(l2), `{"realm":"dev","image":"img"}`)
	wantVolumes(t, "the task's volumes after the restart", fr.started()[0].Volumes, []runner.Volume{
		{Name: "team.src", Path: "/vol/src", Mode: "ro"},
	})
}

// A record holds each volume by its name. A record of a volume by a path,
// which holds no name, does not restore: the realm is held, with what is
// below it, its record stays, and the journal says why.
func TestARecordOfAVolumeByAPathIsHeld(t *testing.T) {
	fr := volumeRunner("team.src")
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	dev := newNamed(t, root, `{"name":"dev","volumes":["team.src:src"]}`)
	task := spawnIn(t, root, `{"realm":"dev","image":"img"}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	rec := readRecordMap(t, l, dev)
	rec["volumes"] = []any{map[string]any{"source": "team.src", "path": "/work", "mode": "rw"}}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(recordFile(l, dev), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l, nil)
	wantKept(t, fr, l2, dev, task)
}

// The host's GET / lists the volumes that the host offers, apart from its
// services. A name that is no service name, or that is the system's, is not
// offered.
func TestTheHostListsTheVolumesThatItOffers(t *testing.T) {
	l, _ := newTestLinker(t, volumeRunner("team.src", "sealab.x", "not a name"), nil)
	root := rootCaller(l)
	wantVolumes(t, "GET / of the host", volumesOfRoot(t, root), []volumeEntry{
		{Source: "team.src"},
	})
	if got := heldNames(t, root); slices.Contains(got, "team.src") {
		t.Fatalf("the host holds the names %v, and a volume is no name", got)
	}
}

// A removal whose realm the Runner no longer holds, as after a reboot, or
// after a Remove that stopped the slice and then did not remove a volume,
// still asks the Runner to Remove the realm: that Remove removes the volumes
// that realms at it and below it own, by their label. The record with the
// intent stays until the Remove lands.
func TestARemovalOfARealmWhoseSliceIsGoneRemovesItsVolumes(t *testing.T) {
	fr := volumeRunner()
	l1, dir := newTestLinker(t, fr, quickRetries)
	root := rootCaller(l1)
	top := newNamed(t, root, `{"name":"top"}`)
	fr.mu.Lock()
	fr.notDone = true
	fr.mu.Unlock()
	if out := callOK(t, root, realmSvc+"/Remove", `{"realm":"top"}`); out["done"] != false {
		t.Fatalf("the Remove answered %v", out)
	}
	l1.Close()

	reboot(t, fr, dir)
	removes := 0
	fr.mu.Lock()
	fr.notDone = false
	fr.onRemove = func(id string) error {
		if id != top {
			return nil
		}
		removes++
		if _, err := os.Stat(recordFile(l1, top)); err != nil {
			t.Errorf("at Remove %d of %s, the record is gone: %v", removes, top, err)
		}
		if removes == 1 {
			return service.Errorf(service.Internal, "podman did not remove each of the volumes")
		}
		return nil
	}
	fr.mu.Unlock()
	l2 := relink(t, fr, l1, quickRetries)
	waitFor(t, func() bool { return len(entries(t, l2.state)) == 0 })
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if removes != 2 {
		t.Fatalf("the Runner was asked %d times to Remove %s, want 2: one that failed and one that landed", removes, top)
	}
}

// A New that a crash cuts short, after its record and before its answer, is
// no realm: the next start removes its record and, in the Runner, what the
// Make made of it. So no task finds a realm that the Runner never made.
func TestANewThatACrashCutShortIsNoRealm(t *testing.T) {
	for _, made := range []bool{false, true} {
		fr := volumeRunner()
		l1, dir := newTestLinker(t, fr, quickRetries)
		var rec []byte
		fr.mu.Lock()
		fr.onMake = func(in runner.MakeInput) {
			fr.mu.Lock()
			defer fr.mu.Unlock()
			rec, _ = os.ReadFile(recordFile(l1, in.ID))
		}
		fr.mu.Unlock()
		dev := newNamed(t, rootCaller(l1), `{"name":"dev"}`)
		fr.mu.Lock()
		fr.onMake = nil
		fr.mu.Unlock()
		l1.Close()
		// The crash leaves the record as the Make found it, and the realm
		// in the Runner when the Make landed.
		if !made {
			reboot(t, fr, dir)
		}
		if err := os.WriteFile(recordFile(l1, dev), rec, 0o600); err != nil {
			t.Fatal(err)
		}
		l2 := relink(t, fr, l1, quickRetries)
		if ids := realmIDs(t, rootCaller(l2)); len(ids) != 0 {
			t.Fatalf("made %v: the root lists %v", made, ids)
		}
		waitFor(t, func() bool { return len(entries(t, l2.state)) == 0 })
		if !slices.Contains(fr.callLog(), "Remove / "+dev) {
			t.Fatalf("made %v: the Runner was not asked to Remove %s: %q", made, dev, fr.callLog())
		}
	}
}

// A request is bounded before anything else is done with its volumes: a New
// with more volumes than a realm may have is invalid_argument, before the
// check of each source.
func TestAVolumeListOverTheBoundIsRefusedFirst(t *testing.T) {
	l, _ := newTestLinker(t, volumeRunner("team.src"), nil)
	var vs []string
	for i := range maxVolumes {
		vs = append(vs, fmt.Sprintf(`"team.src:v%d"`, i))
	}
	vs = append(vs, `"team.gone:gone"`)
	list := strings.Join(vs, ",")
	wantCodeOf(t, mustCall(t, rootCaller(l), "POST", realmSvc+"/New", `{"name":"big","volumes":[`+list+`]}`), http.StatusBadRequest, service.InvalidArgument)
}

const volumeSvc = "/" + VolumeService

type volumeAnswer struct {
	Name      string `json:"name"`
	Owner     string `json:"owner"`
	Directory string `json:"directory"`
	Realms    []struct {
		Realm string `json:"realm"`
		Name  string `json:"name"`
		Mode  string `json:"mode"`
		Part  string `json:"part"`
	} `json:"realms"`
}

func volumeOf(t *testing.T, c caller, endpoint, body string) volumeAnswer {
	t.Helper()
	var out volumeAnswer
	raw, _ := json.Marshal(callOK(t, c, volumeSvc+"/"+endpoint, body))
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// The host's GET / lists the volume service at /sys/volume with its protocol.
// A realm binds it under any path, and only with the realm service: a New or a
// Bind that gives it alone, under any path, is refused.
func TestTheHostListsTheVolumeServiceWithItsProtocolAndARealmBindsItWithTheRealmService(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	var proto string
	if err := json.Unmarshal(readRoot(t, mustCall(t, root, "GET", "/", "")).entry(t, sysVolume)["protocol"], &proto); err != nil || proto != VolumeProtocol {
		t.Fatalf("the protocol is %q, %v", proto, err)
	}
	for _, bind := range []string{`["sealab.volume"]`, `["sealab.task","sealab.volume"]`, `{"vol":"sealab.volume"}`, `{"vol":"sealab.volume","sealab.realm":"test.A"}`} {
		wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"a","bind":`+bind+`}`), 400, "invalid_argument")
	}
	if m := fr.made(); len(m) != 0 {
		t.Fatalf("the Runner made %+v for a refused New", m)
	}
	newI(t, root, `{"name":"a","bind":{"vol":"sealab.volume","realms":"sealab.realm"}}`)
	newI(t, root, `{"name":"b"}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"b","bind":["sealab.volume"]}`), 400, "invalid_argument")
	callOK(t, root, realmSvc+"/Bind", `{"realm":"b","bind":["sealab.volume","sealab.realm"]}`)
	newI(t, root, `{"name":"c","bind":["sealab.realm"]}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"c","bind":["sealab.volume"]}`)
	if got := namesIn(callOK(t, root, realmSvc+"/Show", `{"realm":"c"}`), "services", "name"); !slices.Equal(got, []string{sysRealm, sysVolume}) {
		t.Fatalf("c holds %v", got)
	}
}

// A record that holds the volume service and no realm service restores: an
// earlier Linker can leave a realm so, and the realm keeps its record.
func TestARecordWithTheVolumeServiceAndNoRealmServiceRestores(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	dev := newNamed(t, root, `{"name":"dev","bind":["sealab.realm","sealab.volume"]}`)
	task := spawnIn(t, root, `{"realm":"dev","image":"img"}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	rec := readRecordMap(t, l, dev)
	rec["services"] = map[string]any{"sealab.volume": "sealab.volume"}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(recordFile(l, dev), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l, nil)
	wantOpen(t, dir, task)
	if got := namesIn(callOK(t, rootCaller(l2), realmSvc+"/Show", `{"realm":"dev"}`), "services", "name"); !slices.Equal(got, []string{sysVolume}) {
		t.Fatalf("dev holds %v", got)
	}
}

// ownerRealm makes the realm dev, which holds the services of the
// system, with the volumes of the JSON member volumes when it is not empty,
// and a task in it. It returns the realm's id and the task as a caller.
func ownerRealm(t *testing.T, l *Linker, dir, volumes string) (string, caller) {
	t.Helper()
	body := `{"name":"dev","bind":["sealab.realm","sealab.task","sealab.volume"]`
	if volumes != "" {
		body += `,"volumes":` + volumes
	}
	root := rootCaller(l)
	dev := newNamed(t, root, body+`}`)
	return dev, socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"dev","image":"img"}`)))
}

type ownedList struct{ Volumes []volumeAnswer }

func listOf(t *testing.T, c caller) []volumeAnswer {
	t.Helper()
	var out ownedList
	raw, _ := json.Marshal(callOK(t, c, volumeSvc+"/List", `{}`))
	json.Unmarshal(raw, &out)
	return out.Volumes
}

func volumeNames(vs []volumeAnswer) []string {
	out := []string{}
	for _, v := range vs {
		out = append(out, v.Name)
	}
	return out
}

// A task of a realm makes a volume that the realm owns, with New: the Runner
// makes it in the realm's scope, the record holds its name, and the answer is
// Show's. List and Show give the volumes of the caller's realm, sorted by
// name, and ask the Runner nothing: the host's volumes are not the realm's.
func TestATaskMakesAVolumeThatItsRealmOwns(t *testing.T) {
	fr := volumeRunner("host.src")
	l, dir := newTestLinker(t, fr, nil)
	dev, task := ownerRealm(t, l, dir, "")
	if got := volumeOf(t, task, "New", `{"name":"main.src"}`); got.Name != "main.src" || got.Realms == nil || len(got.Realms) != 0 {
		t.Fatalf("New gave %+v", got)
	}
	volumeOf(t, task, "New", `{"name":"notes"}`)
	if got := fr.ownedIn("/" + dev); !slices.Equal(got, []string{"main.src", "notes"}) {
		t.Fatalf("the Runner holds %v in the scope of the realm", got)
	}
	if !slices.Contains(fr.callLog(), "MakeVolume /"+dev+" main.src") {
		t.Fatalf("the Runner was called %q", fr.callLog())
	}
	if got := fr.volumes; !slices.Equal(got, []string{"host.src"}) {
		t.Fatalf("the host's volumes are %v", got)
	}
	if rec := readRecordMap(t, l, dev); !reflect.DeepEqual(rec["owned"], []any{"main.src", "notes"}) {
		t.Fatalf("the record holds the volumes %v", rec["owned"])
	}
	before := len(fr.callLog())
	if got := volumeNames(listOf(t, task)); !slices.Equal(got, []string{"main.src", "notes"}) {
		t.Fatalf("List gives %v", got)
	}
	if got := volumeOf(t, task, "Show", `{"name":"notes"}`); got.Name != "notes" || got.Realms == nil {
		t.Fatalf("Show gave %+v", got)
	}
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/Show", `{"name":"host.src"}`), 404, "not_found")
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/Remove", `{"name":"host.src"}`), 404, "not_found")
	a := mustCall(t, task, "POST", volumeSvc+"/Show", `{"name":"nothing"}`)
	if strings.Contains(string(a.body), "the host") {
		t.Fatalf("the answer for a realm names the host: %s", a.body)
	}
	if got := fr.callLog(); len(got) != before {
		t.Fatalf("a read or a refusal called the Runner: %q", got[before:])
	}
	for _, bad := range []string{"", "a-b", "Sealab", "sealab.x", "9a", strings.Repeat("a", 49)} {
		wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/New", `{"name":"`+bad+`"}`), 400, "invalid_argument")
	}
}

// A realm that holds a volume under a name cannot own one of that name. A
// name that the realm owns already goes to the Runner, which answers
// already_exists. A realm owns at most maxOwnedIn volumes.
func TestANewOfAHeldNameAnOwnedNameAndAVolumeAboveTheBound(t *testing.T) {
	fr := volumeRunner("team.src")
	l, dir := newTestLinker(t, fr, nil)
	dev, task := ownerRealm(t, l, dir, `["team.src:src"]`)
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/New", `{"name":"src"}`), 409, "already_exists")
	if got := fr.ownedIn("/" + dev); len(got) != 0 {
		t.Fatalf("the Runner made %v", got)
	}
	for i := range maxOwnedIn {
		volumeOf(t, task, "New", fmt.Sprintf(`{"name":"v%d"}`, i))
	}
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/New", `{"name":"over"}`), 400, "invalid_argument")
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/New", `{"name":"v3"}`), 409, "already_exists")
	if got := len(fr.ownedIn("/" + dev)); got != maxOwnedIn {
		t.Fatalf("the Runner holds %d volumes", got)
	}
	if rec := readRecordMap(t, l, dev); len(rec["owned"].([]any)) != maxOwnedIn {
		t.Fatalf("the record holds %v", rec["owned"])
	}
}

// The host bounds the volumes that realms own, counted over the live realms:
// a New past the bound answers unavailable, the record and the Runner stay as
// they were, and the removal of a realm frees what it owned.
func TestTheHostBoundsTheVolumesThatRealmsOwn(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) { c.maxOwned = 3 })
	root := rootCaller(l)
	_, a := ownerRealm(t, l, dir, "")
	volumeOf(t, a, "New", `{"name":"one"}`)
	volumeOf(t, a, "New", `{"name":"two"}`)
	other := newNamed(t, root, `{"name":"other","bind":["sealab.realm","sealab.task","sealab.volume"]}`)
	b := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"other","image":"img"}`)))
	volumeOf(t, b, "New", `{"name":"one"}`)
	a1 := mustCall(t, a, "POST", volumeSvc+"/New", `{"name":"three"}`)
	wantCodeOf(t, a1, 503, "unavailable")
	wantCodeOf(t, mustCall(t, b, "POST", volumeSvc+"/New", `{"name":"three"}`), 503, "unavailable")
	if got := fr.ownedIn("/" + other); !slices.Equal(got, []string{"one"}) {
		t.Fatalf("the Runner holds %v", got)
	}
	// A name that is owned already is not new: it adds nothing to the count.
	wantCodeOf(t, mustCall(t, b, "POST", volumeSvc+"/New", `{"name":"one"}`), 409, "already_exists")
	callOK(t, root, realmSvc+"/Remove", `{"realm":"dev"}`)
	volumeOf(t, b, "New", `{"name":"three"}`)
}

// A volume that the realm owns is lent to a realm that it makes, as the
// source of a volume of New. The realm below has it at its path, by the
// owner's id and the volume's name, with the mode that it asks for. No task of
// the owner mounts it. A realm below that realm gets it by the same pair.
func TestAVolumeThatARealmOwnsIsLentBelowAndToNoTaskOfTheOwner(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	dev, task := ownerRealm(t, l, dir, "")
	volumeOf(t, task, "New", `{"name":"main.src"}`)
	newBelow(t, task, `{"name":"sub","bind":["sealab.realm","sealab.task"],"volumes":["main.src:work","main.src:notes:ro"]}`)
	wantCodeOf(t, mustCall(t, task, "POST", realmSvc+"/New", `{"name":"bad","volumes":["nothing:work"]}`), 404, "not_found")
	sub := socketCaller(socketOf(dir, spawnIn(t, task, `{"realm":"sub","image":"img"}`)))
	starts := fr.started()
	wantVolumes(t, "the volumes of a task of sub", starts[len(starts)-1].Volumes, []runner.Volume{
		{Realm: dev, Name: "main.src", Path: "/vol/notes", Mode: "ro"},
		{Realm: dev, Name: "main.src", Path: "/vol/work", Mode: "rw"},
	})
	newBelow(t, sub, `{"name":"deep","volumes":["work:src:ro"]}`)
	spawnIn(t, sub, `{"realm":"deep","image":"img"}`)
	starts = fr.started()
	wantVolumes(t, "the volumes of a task of deep", starts[len(starts)-1].Volumes, []runner.Volume{
		{Realm: dev, Name: "main.src", Path: "/vol/src", Mode: "ro"},
	})
	// The first task of dev, which spawnIn started, has none of its realm's.
	if v := starts[0].Volumes; len(v) != 0 {
		t.Fatalf("a task of the owner has the volumes %+v", v)
	}
	spawnIn(t, task, `{"image":"img"}`)
	starts = fr.started()
	if v := starts[len(starts)-1].Volumes; len(v) != 0 {
		t.Fatalf("a task of the owner has the volumes %+v", v)
	}
	if got := readRoot(t, mustCall(t, task, "GET", "/", "")).Volumes; len(got) != 0 {
		t.Fatalf("GET / of a task of the owner gives the volumes %+v", got)
	}
}

// Remove of a volume that a realm below holds answers invalid_argument and
// names the realms, and the Runner is not called. When none holds it, Remove
// writes the record without the name and then asks the Runner. A volume that
// the Runner no longer holds counts as removed. A name that the realm does not
// own is not_found.
func TestRemoveOfAnOwnedVolumeIsRefusedWhileARealmHoldsIt(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	dev, task := ownerRealm(t, l, dir, "")
	volumeOf(t, task, "New", `{"name":"src"}`)
	volumeOf(t, task, "New", `{"name":"gone"}`)
	newBelow(t, task, `{"name":"b-realm","volumes":["src:work"]}`)
	newBelow(t, task, `{"name":"a-realm","volumes":["src:work:ro"]}`)
	got := volumeOf(t, task, "Show", `{"name":"src"}`)
	if len(got.Realms) != 2 || got.Realms[0].Realm != "a-realm" || got.Realms[0].Mode != "ro" || got.Realms[1].Realm != "b-realm" {
		t.Fatalf("Show gave %+v", got)
	}
	a := mustCall(t, task, "POST", volumeSvc+"/Remove", `{"name":"src"}`)
	wantCodeOf(t, a, 400, "invalid_argument")
	wantMessage(t, a, "the realms a-realm, b-realm hold the volume src")
	for _, c := range fr.callLog() {
		if strings.HasPrefix(c, "RemoveVolume") {
			t.Fatalf("the Linker called the Runner: %q", c)
		}
	}
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/Remove", `{"name":"nothing"}`), 404, "not_found")
	callOK(t, task, realmSvc+"/Remove", `{"realm":"a-realm"}`)
	callOK(t, task, realmSvc+"/Remove", `{"realm":"b-realm"}`)
	callOK(t, task, volumeSvc+"/Remove", `{"name":"src"}`)
	if got := fr.ownedIn("/" + dev); !slices.Equal(got, []string{"gone"}) {
		t.Fatalf("the Runner holds %v", got)
	}
	if rec := readRecordMap(t, l, dev); !reflect.DeepEqual(rec["owned"], []any{"gone"}) {
		t.Fatalf("the record holds %v", rec["owned"])
	}
	// The Runner lost the volume, as after a manual removal.
	fr.mu.Lock()
	fr.owned["/"+dev] = nil
	fr.mu.Unlock()
	callOK(t, task, volumeSvc+"/Remove", `{"name":"gone"}`)
	if rec := readRecordMap(t, l, dev); rec["owned"] != nil {
		t.Fatalf("the record holds %v", rec["owned"])
	}
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/Remove", `{"name":"gone"}`), 404, "not_found")
}

// The record comes first at New, and New takes no name out of it. A Runner
// that fails leaves the name in the record, in List, with no removal asked of
// the Runner; a second New of the name calls the Runner again and passes. A
// New of a name whose volume the Runner holds answers already_exists. A Remove
// of a name whose volume the Runner never made clears it.
func TestARunnerErrorAtNewKeepsTheNameUntilASecondNewOrARemove(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	dev, task := ownerRealm(t, l, dir, "")
	fr.mu.Lock()
	fr.makeVolumeErr = service.Errorf(service.Internal, "podman did not answer")
	fr.mu.Unlock()
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/New", `{"name":"src"}`), 500, "internal")
	if got := volumeNames(listOf(t, task)); !slices.Equal(got, []string{"src"}) {
		t.Fatalf("List gives %v", got)
	}
	for _, c := range fr.callLog() {
		if strings.HasPrefix(c, "RemoveVolume") {
			t.Fatalf("the Linker called the Runner: %q", c)
		}
	}
	fr.mu.Lock()
	fr.makeVolumeErr = nil
	fr.mu.Unlock()
	volumeOf(t, task, "New", `{"name":"src"}`)
	if got := fr.ownedIn("/" + dev); !slices.Equal(got, []string{"src"}) {
		t.Fatalf("the Runner holds %v", got)
	}
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/New", `{"name":"src"}`), 409, "already_exists")
	if rec := readRecordMap(t, l, dev); !reflect.DeepEqual(rec["owned"], []any{"src"}) {
		t.Fatalf("the record holds %v", rec["owned"])
	}
	fr.mu.Lock()
	fr.makeVolumeErr = service.Errorf(service.Internal, "podman did not answer")
	fr.mu.Unlock()
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/New", `{"name":"other"}`), 500, "internal")
	callOK(t, task, volumeSvc+"/Remove", `{"name":"other"}`)
	if rec := readRecordMap(t, l, dev); !reflect.DeepEqual(rec["owned"], []any{"src"}) {
		t.Fatalf("the record holds %v", rec["owned"])
	}
}

// A record that cannot be written leaves the names as they were: New answers
// internal and calls no Runner, and Remove answers internal, calls no Runner,
// and leaves the name in the record and the volume in the Runner.
func TestARecordThatCannotBeWrittenLeavesTheOwnedNames(t *testing.T) {
	fr := newFakeRunner()
	var fail atomic.Bool
	l, dir := newTestLinker(t, fr, func(c *Config) {
		c.storeFault = func(op, _ string) error {
			if fail.Load() && op == "write" {
				return errors.New("the disk is full")
			}
			return nil
		}
	})
	dev, task := ownerRealm(t, l, dir, "")
	volumeOf(t, task, "New", `{"name":"src"}`)
	fail.Store(true)
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/New", `{"name":"more"}`), 500, "internal")
	if got := volumeNames(listOf(t, task)); !slices.Equal(got, []string{"src"}) {
		t.Fatalf("List gives %v", got)
	}
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/Remove", `{"name":"src"}`), 500, "internal")
	if got := volumeNames(listOf(t, task)); !slices.Equal(got, []string{"src"}) {
		t.Fatalf("List gives %v", got)
	}
	// The record comes first, so a record that fails leaves the volume.
	if got := fr.ownedIn("/" + dev); !slices.Equal(got, []string{"src"}) {
		t.Fatalf("the Runner holds %v", got)
	}
	for _, c := range fr.callLog() {
		if strings.HasPrefix(c, "RemoveVolume") || strings.HasPrefix(c, "MakeVolume") && strings.HasSuffix(c, " more") {
			t.Fatalf("the Linker called the Runner: %q", c)
		}
	}
}

// A realm keeps the volumes that it owns across a restart, and lends them
// again to a realm below: the restore asks the Runner nothing of them.
func TestARealmKeepsItsOwnedAndLentVolumesAcrossARestart(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	dev, task := ownerRealm(t, l, dir, "")
	volumeOf(t, task, "New", `{"name":"src"}`)
	newBelow(t, task, `{"name":"sub","volumes":["src:work"]}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	fr.mu.Lock()
	fr.calls = nil
	fr.mu.Unlock()
	l2 := relink(t, fr, l, nil)
	for _, c := range fr.callLog() {
		if strings.Contains(c, "Volume") {
			t.Fatalf("the restore called the Runner: %q", c)
		}
	}
	root := rootCaller(l2)
	if out := callOK(t, root, realmSvc+"/Show", `{"realm":"dev"}`); !reflect.DeepEqual(out["owned"], []any{"src"}) {
		t.Fatalf("Show gives %v", out["owned"])
	}
	spawnIn(t, root, `{"realm":"dev/sub","image":"img"}`)
	starts := fr.started()
	wantVolumes(t, "the volumes of a task of sub", starts[len(starts)-1].Volumes, []runner.Volume{{Realm: dev, Name: "src", Path: "/vol/work", Mode: "rw"}})
}

// Show of a realm that the caller made gives the names of the volumes that the
// realm owns, sorted, and no member when it owns none.
func TestShowOfARealmGivesTheVolumesThatItOwns(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	_, task := ownerRealm(t, l, dir, "")
	if out := callOK(t, root, realmSvc+"/Show", `{"realm":"dev"}`); out["owned"] != nil {
		t.Fatalf("Show gives %v", out["owned"])
	}
	volumeOf(t, task, "New", `{"name":"zed"}`)
	volumeOf(t, task, "New", `{"name":"abe"}`)
	if out := callOK(t, root, realmSvc+"/Show", `{"realm":"dev"}`); !reflect.DeepEqual(out["owned"], []any{"abe", "zed"}) {
		t.Fatalf("Show gives %v", out["owned"])
	}
}

// New makes a volume that a realm then takes with realm new --volume. Show
// and List give the realms directly below the root that hold it, with their
// names for it and their modes, and not a realm below another.
func TestNewMakesAVolumeAndShowAndListGiveTheRealmsThatHoldIt(t *testing.T) {
	fr := volumeRunner("other")
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	if got := volumeOf(t, root, "New", `{"name":"src"}`); got.Name != "src" || got.Realms == nil || len(got.Realms) != 0 {
		t.Fatalf("New gave %+v", got)
	}
	wantCodeOf(t, mustCall(t, root, "POST", volumeSvc+"/New", `{"name":"src"}`), 409, "already_exists")
	newNamed(t, root, `{"name":"dev","volumes":["src:work:ro"]}`)
	newBelow(t, root, `{"name":"dev/sub","volumes":["work:src"]}`)
	got := volumeOf(t, root, "Show", `{"name":"src"}`)
	if len(got.Realms) != 1 || got.Realms[0].Realm != "dev" || got.Realms[0].Name != "work" || got.Realms[0].Mode != "ro" {
		t.Fatalf("Show gave %+v", got)
	}
	var list struct{ Volumes []volumeAnswer }
	raw, _ := json.Marshal(callOK(t, root, volumeSvc+"/List", `{}`))
	json.Unmarshal(raw, &list)
	if len(list.Volumes) != 2 || list.Volumes[0].Name != "other" || list.Volumes[0].Realms == nil || list.Volumes[1].Name != "src" || len(list.Volumes[1].Realms) != 1 {
		t.Fatalf("List gave %+v", list)
	}
	wantCodeOf(t, mustCall(t, root, "POST", volumeSvc+"/Show", `{"name":"none"}`), 404, "not_found")
	wantMessage(t, mustCall(t, root, "POST", volumeSvc+"/Show", `{"name":"none"}`), "the host offers no volume none")
}

// Remove is refused while a realm holds the volume, and the Runner is not
// called. It passes after the removal of that realm.
func TestRemoveIsRefusedWhileARealmHoldsTheVolume(t *testing.T) {
	fr := volumeRunner("src")
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"b-realm","volumes":["src:src"]}`)
	newNamed(t, root, `{"name":"a-realm","volumes":["src:src"]}`)
	a := mustCall(t, root, "POST", volumeSvc+"/Remove", `{"name":"src"}`)
	wantCodeOf(t, a, 400, "invalid_argument")
	wantMessage(t, a, "the realms a-realm, b-realm hold the volume src")
	for _, c := range fr.callLog() {
		if strings.HasPrefix(c, "RemoveVolume") {
			t.Fatalf("the Linker called the Runner: %q", c)
		}
	}
	callOK(t, root, realmSvc+"/Remove", `{"realm":"a-realm"}`)
	callOK(t, root, realmSvc+"/Remove", `{"realm":"b-realm"}`)
	callOK(t, root, volumeSvc+"/Remove", `{"name":"src"}`)
	if len(fr.volumes) != 0 {
		t.Fatalf("the host offers %v", fr.volumes)
	}
	wantCodeOf(t, mustCall(t, root, "POST", volumeSvc+"/Remove", `{"name":"src"}`), 404, "not_found")
}

// Remove of a name that the host does not offer answers not_found before it
// looks at the realms and before it calls the Runner. The name sealab.volume
// is such a name.
func TestRemoveOfANameTheHostDoesNotOfferIsNotFoundAndCallsNoRunner(t *testing.T) {
	fr := volumeRunner("src")
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	for _, name := range []string{"sealab.volume", "a-b"} {
		wantCodeOf(t, mustCall(t, root, "POST", volumeSvc+"/Remove", `{"name":"`+name+`"}`), 404, "not_found")
	}
	for _, c := range fr.callLog() {
		if strings.HasPrefix(c, "RemoveVolume") {
			t.Fatalf("the Linker called the Runner: %q", c)
		}
	}
}

// A name that the host could not offer is refused at New, with no call of the
// Runner.
func TestNewOfABadNameCallsNoRunner(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	for _, bad := range []string{"", "a-b", "Sealab", "sealab.x", "9a", strings.Repeat("a", 49)} {
		a := mustCall(t, root, "POST", volumeSvc+"/New", `{"name":"`+bad+`"}`)
		wantCodeOf(t, a, 400, "invalid_argument")
	}
	wantMessage(t, mustCall(t, root, "POST", volumeSvc+"/New", `{"name":"a-b"}`), `"a-b" is not the name of a volume: one or more parts joined by ".", each an ASCII letter, then ASCII letters, digits or "_", at most 48 bytes in all, and no start with sealab in any case`)
	for _, c := range fr.callLog() {
		if strings.HasPrefix(c, "MakeVolume") {
			t.Fatalf("the Linker called the Runner: %q", c)
		}
	}
}

// tree makes the realm dev, which holds the services of the system, and
// below it the realms aa and sub, each of which holds them too, and below sub
// the realm leaf, which holds the volume src of dev under the name x. The task
// of dev makes src, a task of aa makes m, and a task of sub makes notes. It
// returns the callers: the host, and the tasks of dev, aa and sub.
func tree(t *testing.T, fr *fakeRunner, l *Linker, dir string) (host, dev, aa, sub caller) {
	t.Helper()
	host = rootCaller(l)
	_, dev = ownerRealm(t, l, dir, "")
	all := `"bind":["sealab.realm","sealab.task","sealab.volume"]`
	volumeOf(t, dev, "New", `{"name":"src"}`)
	newBelow(t, dev, `{"name":"sub",`+all+`}`)
	newBelow(t, dev, `{"name":"aa",`+all+`}`)
	aa = socketCaller(socketOf(dir, spawnIn(t, dev, `{"realm":"aa","image":"img"}`)))
	sub = socketCaller(socketOf(dir, spawnIn(t, dev, `{"realm":"sub","image":"img"}`)))
	volumeOf(t, aa, "New", `{"name":"m"}`)
	volumeOf(t, sub, "New", `{"name":"notes"}`)
	return host, dev, aa, sub
}

type volumeRows []struct {
	Name   string
	Owner  string
	Realms []string
}

// volumesListed returns the volumes that List gives with the member realm, or none
// when realm is "", as name, owner and the names of the holders.
func volumesListed(t *testing.T, c caller, realm string) volumeRows {
	t.Helper()
	body := `{}`
	if realm != "" {
		body = `{"realm":"` + realm + `"}`
	}
	var out struct {
		Volumes []struct {
			Name   string
			Owner  string
			Realms []struct{ Realm string }
		}
	}
	raw, _ := json.Marshal(callOK(t, c, volumeSvc+"/List", body))
	json.Unmarshal(raw, &out)
	got := volumeRows{}
	for _, v := range out.Volumes {
		e := struct {
			Name   string
			Owner  string
			Realms []string
		}{Name: v.Name, Owner: v.Owner}
		for _, r := range v.Realms {
			e.Realms = append(e.Realms, r.Realm)
		}
		got = append(got, e)
	}
	return got
}

// List gives the volumes of its scope and of each realm below it in the
// caller's reach, with the owner of each named from the caller's realm: first
// the volumes of the scope's own realm, then each realm below, sorted by its
// name. The host's volumes come first for the host, with no realm. The Runner is
// asked for the directories of the host's calls alone, and not in a task.
func TestListGivesTheVolumesOfTheScopeAndOfEachRealmBelowWithTheirOwners(t *testing.T) {
	fr := volumeRunner("host.src")
	l, dir := newTestLinker(t, fr, nil)
	host, dev, _, sub := tree(t, fr, l, dir)
	newBelow(t, sub, `{"name":"leaf","volumes":["notes:x"]}`)
	asked := fr.volumesAsked
	wantVolumes(t, "List of the host", volumesListed(t, host, ""), volumeRows{
		{Name: "host.src"},
		{Name: "src", Owner: "dev"},
		{Name: "m", Owner: "dev/aa"},
		{Name: "notes", Owner: "dev/sub", Realms: []string{"dev/sub/leaf"}},
	})
	wantVolumes(t, "List of the host with realm dev", volumesListed(t, host, "dev"), volumeRows{
		{Name: "src", Owner: "dev"},
		{Name: "m", Owner: "dev/aa"},
		{Name: "notes", Owner: "dev/sub", Realms: []string{"dev/sub/leaf"}},
	})
	wantVolumes(t, "List of the host with realm dev/sub", volumesListed(t, host, "dev/sub"), volumeRows{
		{Name: "notes", Owner: "dev/sub", Realms: []string{"dev/sub/leaf"}},
	})
	if fr.volumesAsked != asked+3 {
		t.Fatalf("the Runner was asked for the host's volumes %d times, want once for each list of the host", fr.volumesAsked-asked)
	}
	wantVolumes(t, "List of a task of dev", volumesListed(t, dev, ""), volumeRows{
		{Name: "src"},
		{Name: "m", Owner: "aa"},
		{Name: "notes", Owner: "sub", Realms: []string{"sub/leaf"}},
	})
	wantVolumes(t, "List of a task of dev with realm sub", volumesListed(t, dev, "sub"), volumeRows{
		{Name: "notes", Owner: "sub", Realms: []string{"sub/leaf"}},
	})
	wantVolumes(t, "List of a task of sub", volumesListed(t, sub, ""), volumeRows{
		{Name: "notes", Realms: []string{"leaf"}},
	})
	if fr.volumesAsked != asked+3 {
		t.Fatalf("a list in a task asked the Runner for the host's volumes")
	}
	wantCodeOf(t, mustCall(t, sub, "POST", volumeSvc+"/List", `{"realm":"aa"}`), 404, "not_found")
	wantCodeOf(t, mustCall(t, dev, "POST", volumeSvc+"/List", `{"realm":"dev"}`), 404, "not_found")
	wantCodeOf(t, mustCall(t, host, "POST", volumeSvc+"/List", `{"realm":"nothing"}`), 404, "not_found")
}

// Show and Remove take the realm that the caller made: the volume is the
// realm's, the answer names its owner, and a holder is named from the
// caller's realm down.
func TestShowAndRemoveTakeARealmThatTheCallerMade(t *testing.T) {
	fr := volumeRunner("host.src")
	l, dir := newTestLinker(t, fr, nil)
	host, dev, _, sub := tree(t, fr, l, dir)
	leaf := newBelow(t, sub, `{"name":"leaf","volumes":["notes:x"]}`)
	got := volumeOf(t, host, "Show", `{"name":"notes","realm":"dev/sub"}`)
	if got.Name != "notes" || got.Owner != "dev/sub" || len(got.Realms) != 1 || got.Realms[0].Realm != "dev/sub/leaf" {
		t.Fatalf("Show of the host gave %+v", got)
	}
	got = volumeOf(t, dev, "Show", `{"name":"notes","realm":"sub"}`)
	if got.Owner != "sub" || len(got.Realms) != 1 || got.Realms[0].Realm != "sub/leaf" {
		t.Fatalf("Show of a task of dev gave %+v", got)
	}
	if got := volumeOf(t, dev, "Show", `{"name":"src"}`); got.Owner != "" {
		t.Fatalf("Show of the caller's own volume gave the owner %q", got.Owner)
	}
	if got := volumeOf(t, host, "Show", `{"name":"host.src"}`); got.Owner != "" {
		t.Fatalf("Show of the host's volume gave the owner %q", got.Owner)
	}
	wantCodeOf(t, mustCall(t, host, "POST", volumeSvc+"/Show", `{"name":"notes"}`), 404, "not_found")
	wantCodeOf(t, mustCall(t, dev, "POST", volumeSvc+"/Show", `{"name":"notes"}`), 404, "not_found")
	wantCodeOf(t, mustCall(t, dev, "POST", volumeSvc+"/Show", `{"name":"notes","realm":"nothing"}`), 404, "not_found")
	a := mustCall(t, dev, "POST", volumeSvc+"/Remove", `{"name":"notes","realm":"sub"}`)
	wantCodeOf(t, a, 400, "invalid_argument")
	wantMessage(t, a, "the realms sub/leaf hold the volume notes")
	callOK(t, host, realmSvc+"/Remove", `{"realm":"`+leaf+`"}`)
	callOK(t, dev, volumeSvc+"/Remove", `{"name":"notes","realm":"sub"}`)
	if got := fr.ownedIn("/" + realmIDOf(t, l, "dev/sub")); len(got) != 0 {
		t.Fatalf("the Runner holds %v in the scope of dev/sub", got)
	}
	callOK(t, host, volumeSvc+"/Remove", `{"name":"m","realm":"dev/aa"}`)
	wantVolumes(t, "List of the host", volumesListed(t, host, ""), volumeRows{{Name: "host.src"}, {Name: "src", Owner: "dev"}})
}

// New takes the realm that the caller made: the realm owns the volume, the
// answer names its owner from the caller's realm down, and List gives it. A
// realm that the caller did not make is not_found, and the Runner makes
// nothing.
func TestNewTakesARealmThatTheCallerMade(t *testing.T) {
	fr := volumeRunner()
	l, dir := newTestLinker(t, fr, nil)
	host, dev, aa, sub := tree(t, fr, l, dir)
	devID, subID := realmIDOf(t, l, "dev"), realmIDOf(t, l, "dev/sub")
	if got := volumeOf(t, host, "New", `{"name":"scratch","realm":"dev"}`); got.Name != "scratch" || got.Owner != "dev" || len(got.Realms) != 0 {
		t.Fatalf("New of the host with realm gave %+v", got)
	}
	if got := volumeOf(t, dev, "New", `{"name":"deep","realm":"sub"}`); got.Name != "deep" || got.Owner != "sub" {
		t.Fatalf("New of a task of dev with realm gave %+v", got)
	}
	if got := slices.Sorted(slices.Values(fr.ownedIn("/" + devID))); !slices.Equal(got, []string{"scratch", "src"}) {
		t.Fatalf("the Runner holds %v in the scope of dev", got)
	}
	if got := slices.Sorted(slices.Values(fr.ownedIn("/" + devID + "/" + subID))); !slices.Equal(got, []string{"deep", "notes"}) {
		t.Fatalf("the Runner holds %v in the scope of dev/sub", got)
	}
	wantVolumes(t, "List of the host with realm dev", volumesListed(t, host, "dev"), volumeRows{
		{Name: "scratch", Owner: "dev"},
		{Name: "src", Owner: "dev"},
		{Name: "m", Owner: "dev/aa"},
		{Name: "deep", Owner: "dev/sub"},
		{Name: "notes", Owner: "dev/sub"},
	})
	for _, c := range []struct {
		from caller
		body string
	}{
		{host, `{"name":"more","realm":"nothing"}`},
		{dev, `{"name":"more","realm":"dev"}`},
		{sub, `{"name":"more","realm":"aa"}`},
		{aa, `{"name":"more","realm":"sub"}`},
	} {
		wantCodeOf(t, mustCall(t, c.from, "POST", volumeSvc+"/New", c.body), 404, "not_found")
	}
	if got := slices.Sorted(slices.Values(fr.ownedIn("/" + devID))); !slices.Equal(got, []string{"scratch", "src"}) {
		t.Fatalf("the Runner holds %v in the scope of dev after the refusals", got)
	}
}

// TestNewMakesAVolumeForARealmThatHoldsNoVolumeService holds that the host
// makes a volume for a realm that does not bind sealab.volume, and lends it
// to a realm below.
func TestNewMakesAVolumeForARealmThatHoldsNoVolumeService(t *testing.T) {
	fr := volumeRunner()
	l, _ := newTestLinker(t, fr, nil)
	host := rootCaller(l)
	newNamed(t, host, `{"name":"ecto","bind":["sealab.realm","sealab.task"]}`)
	if got := volumeOf(t, host, "New", `{"name":"scratch","realm":"ecto"}`); got.Name != "scratch" || got.Owner != "ecto" {
		t.Fatalf("New with realm ecto gave %+v", got)
	}
	newBelow(t, host, `{"name":"ecto/kid","volumes":["scratch:scratch"]}`)
	wantVolumes(t, "List of the host with realm ecto", volumesListed(t, host, "ecto"), volumeRows{
		{Name: "scratch", Owner: "ecto", Realms: []string{"ecto/kid"}},
	})
}

// realmIDOf returns the id of the realm that the host names.
func realmIDOf(t *testing.T, l *Linker, name string) string {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	if c := l.byNameLocked(nil, strings.Split(name, "/")); c != nil {
		return c.id
	}
	t.Fatalf("no realm %s", name)
	return ""
}

// A source SOURCE/PATH has the Runner mount the directory PATH of the volume
// alone: from the host, from a volume that the realm above holds whole, and
// from one that it owns. Show gives the source with its path.
func TestAPartOfAVolumeReachesTheRunnerFromTheHostAHeldVolumeAndAnOwnedOne(t *testing.T) {
	fr := volumeRunner("team.src")
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	dev := newNamed(t, root, `{"name":"dev","bind":["sealab.realm","sealab.task","sealab.volume"],"volumes":["team.src/ws/a:work","team.src:whole"]}`)
	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"dev","image":"img"}`)))
	volumeOf(t, task, "New", `{"name":"notes"}`)
	newBelow(t, task, `{"name":"held","volumes":["whole/x.y:src","work:nest"]}`)
	newBelow(t, task, `{"name":"owned","volumes":["notes/n:src"]}`)
	wantVolumes(t, "Show of dev", showVolumes(t, root, "dev"), []volumeEntry{
		{Name: "whole", Path: "/vol/whole", Mode: "rw", Source: "team.src", Given: "team.src:whole:rw"},
		{Name: "work", Path: "/vol/work", Mode: "rw", Source: "team.src/ws/a", Given: "team.src/ws/a:work:rw"},
	})
	wantVolumes(t, "the task's volumes of dev", fr.started()[0].Volumes, []runner.Volume{
		{Name: "team.src", Path: "/vol/whole", Mode: "rw"},
		{Name: "team.src", Path: "/vol/work", Mode: "rw", Part: "ws/a"},
	})
	spawnIn(t, task, `{"realm":"held","image":"img"}`)
	starts := fr.started()
	wantVolumes(t, "the volumes of held", starts[len(starts)-1].Volumes, []runner.Volume{
		{Name: "team.src", Path: "/vol/nest", Mode: "rw", Part: "ws/a"},
		{Name: "team.src", Path: "/vol/src", Mode: "rw", Part: "x.y"},
	})
	spawnIn(t, task, `{"realm":"owned","image":"img"}`)
	starts = fr.started()
	wantVolumes(t, "the volumes of owned", starts[len(starts)-1].Volumes, []runner.Volume{
		{Realm: dev, Name: "notes", Path: "/vol/src", Mode: "rw", Part: "n"},
	})
	wantVolumes(t, "Show of held", showVolumes(t, task, "held"), []volumeEntry{
		{Name: "nest", Path: "/vol/nest", Mode: "rw", Source: "work", Given: "work:nest:rw"},
		{Name: "src", Path: "/vol/src", Mode: "rw", Source: "whole/x.y", Given: "whole/x.y:src:rw"},
	})
}

// A realm that holds a part lends it on as it holds it, or lends SOURCE/PATH
// of it: a realm below gets the part, or the part with PATH below it, and ro
// narrows the mode. Show gives the source as its maker gave it.
func TestAPartOfAPartIsComposedBelowThePartThatTheRealmHolds(t *testing.T) {
	fr := volumeRunner("team.src")
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","bind":["sealab.realm","sealab.task"],"volumes":["team.src/ws:work"]}`)
	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"dev","image":"img"}`)))
	newBelow(t, task, `{"name":"build","volumes":["work:src:ro"]}`)
	newBelow(t, task, `{"name":"deeper","volumes":["work/a:src"]}`)
	newBelow(t, task, `{"name":"narrow","volumes":["work/a/b:src:ro"]}`)
	for _, c := range []struct {
		realm string
		want  runner.Volume
	}{
		{"build", runner.Volume{Name: "team.src", Path: "/vol/src", Mode: "ro", Part: "ws"}},
		{"deeper", runner.Volume{Name: "team.src", Path: "/vol/src", Mode: "rw", Part: "ws/a"}},
		{"narrow", runner.Volume{Name: "team.src", Path: "/vol/src", Mode: "ro", Part: "ws/a/b"}},
	} {
		spawnIn(t, task, `{"realm":"`+c.realm+`","image":"img"}`)
		starts := fr.started()
		wantVolumes(t, "the volumes of "+c.realm, starts[len(starts)-1].Volumes, []runner.Volume{c.want})
	}
	wantVolumes(t, "Show of deeper", showVolumes(t, task, "deeper"), []volumeEntry{
		{Name: "src", Path: "/vol/src", Mode: "rw", Source: "work/a", Given: "work/a:src:rw"},
	})
	// A part of a part is still a path of the form of runner.ValidPart.
	wantCodeOf(t, mustCall(t, task, "POST", realmSvc+"/New", `{"name":"bad","volumes":["work/a/..:src"]}`), http.StatusBadRequest, service.InvalidArgument)
}

// A realm holds at most runner.MaxParts parts, and a volume that it holds whole
// is no part. A part that is lent on whole counts, and so does a part of a
// volume that the realm above owns.
func TestARealmHoldsAtMostMaxPartsAndAWholeVolumeIsNoPart(t *testing.T) {
	fr := volumeRunner("team.src")
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	var parts []string
	for i := 1; i <= runner.MaxParts; i++ {
		parts = append(parts, fmt.Sprintf(`"team.src/p%[1]d:p%[1]d"`, i))
	}
	list := strings.Join(parts, ",")
	newNamed(t, root, `{"name":"many","volumes":[`+list+`,"team.src:whole"]}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"toomany","volumes":[`+list+`,"team.src/p8:p8"]}`), http.StatusBadRequest, service.InvalidArgument)
	newNamed(t, root, `{"name":"dev","bind":["sealab.realm","sealab.task","sealab.volume"],"volumes":[`+list+`]}`)
	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"dev","image":"img"}`)))
	volumeOf(t, task, "New", `{"name":"notes"}`)
	var lent []string
	for i := 1; i <= runner.MaxParts; i++ {
		lent = append(lent, fmt.Sprintf(`"p%[1]d:p%[1]d"`, i))
	}
	newBelow(t, task, `{"name":"kid","volumes":[`+strings.Join(lent, ",")+`]}`)
	wantCodeOf(t, mustCall(t, task, "POST", realmSvc+"/New", `{"name":"toomany","volumes":[`+strings.Join(lent, ",")+`,"notes/n:n"]}`), http.StatusBadRequest, service.InvalidArgument)
}

// A record with more than runner.MaxParts parts holds its realm, as a record
// with a bad part does.
func TestARecordWithMoreThanMaxPartsHoldsItsRealm(t *testing.T) {
	fr := volumeRunner("team.src")
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	var vols []any
	for i := 1; i <= runner.MaxParts; i++ {
		vols = append(vols, map[string]any{"source": fmt.Sprintf("team.src/p%d", i), "name": fmt.Sprintf("p%d", i), "mode": "rw"})
	}
	many := newNamed(t, root, `{"name":"many","volumes":["team.src/p1:p1","team.src/p2:p2","team.src/p3:p3","team.src/p4:p4","team.src/p5:p5","team.src/p6:p6","team.src/p7:p7"]}`)
	task := spawnIn(t, root, `{"realm":"many","image":"img"}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	rec := readRecordMap(t, l, many)
	rec["volumes"] = append(vols, map[string]any{"source": "team.src/p8", "name": "p8", "mode": "rw"})
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(recordFile(l, many), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	fr.forget(many)
	l2 := relink(t, fr, l, nil)
	wantKept(t, fr, l2, many, task)
}

// A part is a path of the form of runner.ValidPart, also at the host: any
// other is invalid_argument. A source with nothing before its first slash is
// no volume, and stays not_found.
func TestABadPartIsInvalidArgumentAndASourceWithNoVolumeIsNotFound(t *testing.T) {
	fr := volumeRunner("team.src")
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","bind":["sealab.realm","sealab.task"],"volumes":["team.src:work"]}`)
	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"dev","image":"img"}`)))
	for _, p := range []string{"", "/a", "a/", "a//b", ".", "..", "a/../b", "a,b", "a:b", "a b"} {
		for _, c := range []struct {
			c      caller
			source string
		}{{root, "team.src/"}, {task, "work/"}} {
			body := `{"name":"bad","volumes":["` + c.source + p + `:src"]}`
			wantCodeOf(t, mustCall(t, c.c, "POST", realmSvc+"/New", body), http.StatusBadRequest, service.InvalidArgument)
		}
	}
	for _, v := range []string{"/vol/work", "/work", "nope/a"} {
		wantCodeOf(t, mustCall(t, task, "POST", realmSvc+"/New", `{"name":"other","volumes":["`+v+`:x"]}`), http.StatusNotFound, service.NotFound)
	}
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/New", `{"name":"other","volumes":["team.gone/a:x"]}`), http.StatusNotFound, service.NotFound)
}

// Show and List give each holder with the part that it holds, and a realm
// that holds two parts of a volume has two entries. Remove refuses while a
// realm holds a part, of a volume that the host offers and of one that a
// realm owns.
func TestAVolumeShowsThePartOfEachHolderAndRemoveIsRefusedWhileAPartIsHeld(t *testing.T) {
	fr := volumeRunner("src")
	l, dir := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","bind":["sealab.realm","sealab.task","sealab.volume"],"volumes":["src/a:one","src/b:two:ro","src:whole"]}`)
	got := volumeOf(t, root, "Show", `{"name":"src"}`)
	var held []string
	for _, h := range got.Realms {
		held = append(held, h.Realm+" "+h.Name+" "+h.Mode+" "+h.Part)
	}
	if want := []string{"dev one rw a", "dev two ro b", "dev whole rw "}; !slices.Equal(held, want) {
		t.Fatalf("Show gave %q, want %q", held, want)
	}
	a := mustCall(t, root, "POST", volumeSvc+"/Remove", `{"name":"src"}`)
	wantCodeOf(t, a, 400, "invalid_argument")
	wantMessage(t, a, "the realms dev hold the volume src")
	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"dev","image":"img"}`)))
	volumeOf(t, task, "New", `{"name":"notes"}`)
	newBelow(t, task, `{"name":"sub","volumes":["notes/n:src"]}`)
	got = volumeOf(t, task, "Show", `{"name":"notes"}`)
	if len(got.Realms) != 1 || got.Realms[0].Part != "n" {
		t.Fatalf("Show of an owned volume gave %+v", got)
	}
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/Remove", `{"name":"notes"}`), 400, "invalid_argument")
}

// A record with a part restores with it, and a record with a bad part holds
// its realm.
func TestARealmKeepsItsPartAcrossARestartAndARecordWithABadPartIsHeld(t *testing.T) {
	fr := volumeRunner("team.src")
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	dev := newNamed(t, root, `{"name":"dev","volumes":["team.src/ws:src:ro"]}`)
	bad := newNamed(t, root, `{"name":"bad","volumes":["team.src/ws:src"]}`)
	task := spawnIn(t, root, `{"realm":"bad","image":"img"}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	rec := readRecordMap(t, l, bad)
	rec["volumes"] = []any{map[string]any{"source": "team.src/..", "name": "src", "mode": "rw"}}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(recordFile(l, bad), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	fr.forget(dev)
	fr.forget(bad)
	l2 := relink(t, fr, l, nil)
	spawnIn(t, rootCaller(l2), `{"realm":"dev","image":"img"}`)
	starts := fr.started()
	wantVolumes(t, "the task's volumes after the restart", starts[len(starts)-1].Volumes, []runner.Volume{
		{Name: "team.src", Path: "/vol/src", Mode: "ro", Part: "ws"},
	})
	wantKept(t, fr, l2, bad, task)
}

// A Remove of an owned volume refuses while a realm below is in the Runner's
// Make with the volume: the realm is a holder before its New answers.
func TestRemoveOfAnOwnedVolumeSeesARealmThatIsStarting(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	_, task := ownerRealm(t, l, dir, "")
	volumeOf(t, task, "New", `{"name":"src"}`)
	inMake := make(chan struct{})
	release := make(chan struct{})
	fr.mu.Lock()
	fr.onMake = func(in runner.MakeInput) {
		if in.Label != nil && *in.Label == "sub" {
			close(inMake)
			<-release
		}
	}
	fr.mu.Unlock()
	done := make(chan answer)
	go func() {
		a, _ := task("POST", realmSvc+"/New", `{"name":"sub","images":{"img":"img"},"volumes":["src:work"]}`)
		done <- a
	}()
	<-inMake
	shown := volumeOf(t, task, "Show", `{"name":"src"}`)
	if len(shown.Realms) != 1 || shown.Realms[0].Realm != "sub" || shown.Realms[0].Name != "work" {
		t.Fatalf("Show named %+v, want sub with the volume work", shown.Realms)
	}
	a := mustCall(t, task, "POST", volumeSvc+"/Remove", `{"name":"src"}`)
	wantCodeOf(t, a, 400, "invalid_argument")
	wantMessage(t, a, "the realms sub hold the volume src")
	for _, c := range fr.callLog() {
		if strings.HasPrefix(c, "RemoveVolume") {
			t.Fatalf("the Linker called the Runner: %q", c)
		}
	}
	close(release)
	if a := <-done; a.status != 200 {
		t.Fatalf("New answered %d %s", a.status, a.body)
	}
}

// While podman removes a volume, the name is out of the record: a New of a
// realm below and a Bind of one that exists cannot take it.
func TestNoRealmTakesAVolumeWhilePodmanRemovesIt(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	_, task := ownerRealm(t, l, dir, "")
	volumeOf(t, task, "New", `{"name":"src"}`)
	newBelow(t, task, `{"name":"other","bind":["sealab.task"]}`)
	inRemove := make(chan struct{})
	release := make(chan struct{})
	fr.mu.Lock()
	fr.onRemoveVolume = func(string) {
		close(inRemove)
		<-release
	}
	fr.mu.Unlock()
	done := make(chan answer)
	go func() {
		a, _ := task("POST", volumeSvc+"/Remove", `{"name":"src"}`)
		done <- a
	}()
	<-inRemove
	wantCodeOf(t, mustCall(t, task, "POST", realmSvc+"/New", `{"name":"sub","images":{"img":"img"},"volumes":["src:work"]}`), 404, "not_found")
	wantCodeOf(t, mustCall(t, task, "POST", realmSvc+"/Bind", `{"realm":"other","bind":["sealab.task"],"volumes":["src:work"]}`), 404, "not_found")
	close(release)
	if a := <-done; a.status != 200 {
		t.Fatalf("Remove answered %d %s", a.status, a.body)
	}
}

// A Runner that fails at Remove leaves the volume with no name in the record.
// A New of the name gets already_exists, and a Remove after it clears both.
func TestARunnerThatFailsAtRemoveLeavesTheVolumeWithNoName(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	dev, task := ownerRealm(t, l, dir, "")
	volumeOf(t, task, "New", `{"name":"src"}`)
	fr.mu.Lock()
	fr.removeVolumeErr = service.Errorf(service.Internal, "podman fails")
	fr.mu.Unlock()
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/Remove", `{"name":"src"}`), 500, "internal")
	if got := volumeNames(listOf(t, task)); len(got) != 0 {
		t.Fatalf("List gives %v", got)
	}
	if rec := readRecordMap(t, l, dev); rec["owned"] != nil {
		t.Fatalf("the record holds %v", rec["owned"])
	}
	if got := fr.ownedIn("/" + dev); !slices.Equal(got, []string{"src"}) {
		t.Fatalf("the Runner holds %v", got)
	}
	fr.mu.Lock()
	fr.removeVolumeErr = nil
	fr.mu.Unlock()
	wantCodeOf(t, mustCall(t, task, "POST", volumeSvc+"/New", `{"name":"src"}`), 409, "already_exists")
	callOK(t, task, volumeSvc+"/Remove", `{"name":"src"}`)
	if got := fr.ownedIn("/" + dev); len(got) != 0 {
		t.Fatalf("the Runner holds %v", got)
	}
	if got := volumeNames(listOf(t, task)); len(got) != 0 {
		t.Fatalf("List gives %v", got)
	}
}

// While the Runner cannot list the volumes, the host's List and Show with realm
// answer from the records, with no directory.
func TestTheHostReadsTheVolumesOfARealmWhileTheRunnerIsAway(t *testing.T) {
	fr := volumeRunner()
	l, dir := newTestLinker(t, fr, nil)
	host, _, _, _ := tree(t, fr, l, dir)
	fr.mu.Lock()
	fr.volumesErr = service.Errorf(service.Unavailable, "away")
	fr.mu.Unlock()
	if got := volumesListed(t, host, "dev"); len(got) == 0 {
		t.Error("List with realm gives no volume")
	}
	callOK(t, host, volumeSvc+"/Show", `{"realm":"dev","name":"src"}`)
	wantCodeOf(t, mustCall(t, host, "POST", volumeSvc+"/List", `{}`), http.StatusServiceUnavailable, "unavailable")
}

// A realm that holds the volume service and no realm service already refuses
// no change of itself or of the realm above it for that.
func TestARealmBelowThatHoldsTheVolumeServiceAloneRefusesNoChangeAbove(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"dev","bind":["sealab.realm","sealab.volume"]}`)
	low := newNamed(t, root, `{"name":"dev/low","bind":["sealab.realm","sealab.volume"]}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	rec := readRecordMap(t, l, low)
	rec["services"] = map[string]any{"sealab.volume": "sealab.volume"}
	raw, _ := json.Marshal(rec)
	if err := os.WriteFile(recordFile(l, low), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l, nil)
	if got := namesIn(callOK(t, rootCaller(l2), realmSvc+"/Show", `{"realm":"dev/low"}`), "services", "name"); !slices.Equal(got, []string{sysVolume}) {
		t.Fatalf("dev/low holds %v", got)
	}
	for _, body := range []string{
		`{"realm":"dev","bind":["` + serviceA + `"]}`,
		`{"realm":"dev","env":{"A":"1"}}`,
		`{"realm":"dev/low","bind":["` + serviceA + `"]}`,
		`{"realm":"dev/low","unbind":{"bind":["/` + serviceA + `"]}}`,
		`{"realm":"dev","unbind":{"bind":["/` + serviceA + `"]}}`,
	} {
		callOK(t, rootCaller(l2), realmSvc+"/Bind", body)
	}
}
