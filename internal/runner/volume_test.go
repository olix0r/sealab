package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// listed is what podman volume ls --format=json prints, as podman 5 prints
// it: three volumes that the operator marks, one of them with the label of a
// realm too, two that give one name, volumes of the form of a realm's, and
// that no realm owns, one of another Runner's, and one that is no one's.
const listed = `[
  {"Name": "sealab-vol-src", "Driver": "local", "Mountpoint": "/host/volumes/sealab-vol-src/_data", "Labels": {"sealab.volume": "team.src"}},
  {"Name": "sealab-vol-cache", "Driver": "local", "Labels": {"sealab.volume": "team.cache", "other": "x"}},
  {"Name": "sealab-vol-both", "Labels": {"sealab.volume": "team.both", "sealab.realm": "/qq"}},
  {"Name": "twice-a", "Labels": {"sealab.volume": "twice"}},
  {"Name": "twice-b", "Labels": {"sealab.volume": "twice"}},
  {"Name": "sealab-volume-ab12", "Mountpoint": "/host/volumes/sealab-volume-ab12/_data", "Labels": {"sealab.realm": "/ab12"}},
  {"Name": "sealab-volume-cd34", "Labels": {"sealab.realm": "/ab12/cd34"}},
  {"Name": "sealab-rvol-ab12-memory", "Labels": {"sealab.realm": "/ab12"}},
  {"Name": "other-volume-ab12", "Labels": {"sealab.realm": "/ab12"}},
  {"Name": "plain", "Labels": {}}
]`

// The Runner asks podman for its volumes, and offers each that the label
// marks under the name of the label. A name that two volumes give is
// neither's, and a volume that a realm owns is not offered. A volume that has both
// labels is one volume, though podman lists it for each.
func TestVolumesGivesEachNameThatOneMarkedVolumeGives(t *testing.T) {
	h, f, _ := newRunner(t)
	f.asked = listed
	var out volumesOutput
	call(t, h, "/sealab.runner.Read/Volumes", `{}`, &out)
	if want := []string{"team.both", "team.cache", "team.src"}; !slices.Equal(out.Volumes, want) {
		t.Fatalf("Volumes gives %q, want %q", out.Volumes, want)
	}
	want := [][]string{
		{"/usr/bin/podman", "volume", "ls", "--format=json", "--filter=label=sealab.volume"},
		{"/usr/bin/podman", "volume", "ls", "--format=json", "--filter=label=sealab.realm"},
	}
	if !reflect.DeepEqual(f.asks, want) {
		t.Fatalf("the Runner asked %q, want %q", f.asks, want)
	}
}

// Start mounts each volume at its path below /vol, read-write or read-only,
// by the volume's own name in podman: one that the operator offers by the
// label's name, and one that a realm owns by the realm's id and the name.
// Each mount is nocopy. A
// name of MaxNamePart bytes, which the Linker gives, is a name.
func TestStartMountsEachVolumeAtItsPath(t *testing.T) {
	h, f, realms := newRunner(t, "cd34", "ef56")
	f.asked = listed
	call(t, h, "/sealab.runner.Write/Make", `{"id":"ab12"}`, &struct{}{})
	long := "/vol/" + strings.Repeat("a", MaxNamePart)
	callAs(t, h, "/ab12", "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","args":["true"],"volumes":[
		{"name":"team.src","path":"/vol/src"},
		{"name":"team.cache","path":"/vol/gocache","mode":"ro"},
		{"realm":"ab12","name":"memory","path":"/vol/memory","mode":"rw"},
		{"name":"team.src","path":"`+long+`","mode":"ro"}]}`, &struct{}{})
	got := f.started["sealab-realm-ab12-ef56.service"].Argv
	want := []string{
		"--volume=" + realms + "/ef56:/run/sealab:ro",
		"--volume=sealab-vol-src:/vol/src:rw,nocopy",
		"--volume=sealab-vol-cache:/vol/gocache:ro,nocopy",
		"--volume=sealab-rvol-ab12-memory:/vol/memory:rw,nocopy",
		"--volume=sealab-vol-src:" + long + ":ro,nocopy",
		"--", "localhost/client:dev", "true",
	}
	if !reflect.DeepEqual(got[len(got)-len(want):], want) {
		t.Fatalf("command\n got %q\nwant the end %q", got, want)
	}
}

// A volume that podman does not hold is not made: podman would make an empty
// one of that name at the run. Start answers unavailable, names the task's
// path for it, and starts nothing.
func TestStartOfAVolumeThatIsGoneAnswersUnavailableAndNamesItsPath(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	f.asked = listed
	call(t, h, "/sealab.runner.Write/Make", `{"id":"cd99"}`, &struct{}{})
	for _, v := range []string{`"name":"team.gone"`, `"name":"twice"`, `"realm":"cd99","name":"memory"`} {
		w := callAs(t, h, "/cd99", "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","volumes":[{"name":"team.src","path":"/vol/src"},{`+v+`,"path":"/vol/notes"}]}`, nil)
		wantCode(t, w, service.Unavailable)
		if !strings.Contains(w.Body.String(), "/vol/notes") || strings.Contains(w.Body.String(), "team.gone") {
			t.Fatalf("the refusal %s does not name the task's path alone", w.Body)
		}
	}
	if len(f.started) != 0 {
		t.Fatalf("the Runner started %v", f.started)
	}
}

// A path is /vol/NAME, and NAME has the form of one part of a realm's name,
// with its bound, as the Linker gives it. A volume has a name, and a volume
// that a realm owns is of a realm on the task's path.
func TestStartRefusesAVolumeThatIsNoVolume(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	f.asked = listed
	call(t, h, "/sealab.runner.Write/Make", `{"id":"ab12"}`, &struct{}{})
	var refused []string
	for _, p := range []string{"", "work", "/", "/work", "/tmp/go-build", "/vol", "/vol/", "/vol/src/", "/vol//src", "/vol/src/x", "/vol/../x", "/vol/.",
		"/vol/a:b", "/vol/a,b", "/vol/a b", "/vol/Src", "/vol/9a", "/vol/-a", "/vol/a_b", "/vol/a.b", "//vol/src", "/run/sealab",
		"/vol/" + strings.Repeat("a", 64)} {
		refused = append(refused, `{"name":"team.src","path":"`+p+`"}`)
	}
	refused = append(refused,
		`{"name":"team.src","path":"/vol/src","mode":"rx"}`,
		`{"path":"/vol/src"}`,
		`{"realm":"ab12","path":"/vol/src"}`,
		`{"name":"a-b","realm":"ab12","path":"/vol/src"}`,
		`{"realm":"zz","path":"/vol/src"}`)
	for _, v := range refused {
		w := callAs(t, h, "/ab12", "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","volumes":[`+v+`]}`, nil)
		if w.Code != 400 {
			t.Errorf("a Start with the volume %s answers %d %s", v, w.Code, w.Body)
		}
	}
	if len(f.started) != 0 {
		t.Fatalf("the Runner started %v", f.started)
	}
}

// Make has no member for a volume: a body with `volume` is refused before the
// Runner makes a realm or asks podman anything.
func TestMakeRefusesAVolumeMember(t *testing.T) {
	h, f, _ := newRunner(t)
	wantCode(t, call(t, h, "/sealab.runner.Write/Make", `{"id":"ab12","volume":true}`, nil), service.InvalidArgument)
	if len(f.order) != 0 || len(f.asks) != 0 {
		t.Fatalf("the Runner made %v and asked %q", f.order, f.asks)
	}
}

// A Remove whose scope is the realm that it removes, as when a task removes a
// realm that its realm made, removes the volumes that the realm owns and those
// of each realm below it, with the slice and without it. A Remove of an id
// above the scope removes nothing.
func TestARemoveInTheScopeOfItsRealmRemovesTheVolumesThatItOwns(t *testing.T) {
	h, f, _ := newRunner(t)
	f.asked = listedOwned
	call(t, h, "/sealab.runner.Write/Make", `{"id":"ab12"}`, &struct{}{})
	callAs(t, h, "/ab12", "/sealab.runner.Write/Make", `{"id":"cd34"}`, &struct{}{})
	callAs(t, h, "/ab12/cd34", "/sealab.runner.Write/Remove", `{"id":"cd34"}`, &struct{}{})
	if !slices.Equal(f.stops, []string{"sealab-realm-ab12-cd34"}) {
		t.Fatalf("stops %v", f.stops)
	}
	rm := []string{"/usr/bin/podman", "volume", "rm", "sealab-rvol-cd34-deep"}
	if last := f.asks[len(f.asks)-1]; !slices.Equal(last, rm) {
		t.Fatalf("the Runner asked %q last, want %q", last, rm)
	}
	f.asks = nil
	wantCode(t, callAs(t, h, "/ab12/cd34", "/sealab.runner.Write/Remove", `{"id":"cd34"}`, nil), service.NotFound)
	if last := f.asks[len(f.asks)-1]; !slices.Equal(last, rm) {
		t.Fatalf("for a realm that systemd lost, the Runner asked %q last, want %q", last, rm)
	}
	f.asks = nil
	wantCode(t, callAs(t, h, "/ab12/cd34", "/sealab.runner.Write/Remove", `{"id":"ab12"}`, nil), service.NotFound)
	for _, ask := range f.asks {
		if ask[2] == "rm" {
			t.Fatalf("a Remove of the realm above the scope asked %q", ask)
		}
	}
}

// Ask runs a command in a transient unit and returns its standard output
// whole, once the command has ended, and not its standard error.
func TestSystemdAskReturnsTheStandardOutputOfTheCommand(t *testing.T) {
	m := testManager(t)
	ctx := testContext(t)
	unit := randomNames(t).baseName() + "-ask.service"
	out, err := m.Ask(ctx, unit, []string{"/bin/sh", "-c", "echo one; echo Ask: this line is standard error, and not in the answer >&2; sleep 0.2; echo three"})
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "one\nthree\n" {
		t.Fatalf("Ask returned %q", out)
	}
	if _, ok := find(t, ctx, m, unit); ok {
		t.Fatalf("the unit %s is still loaded", unit)
	}
}

// A volume of podman outlives its tasks: a second task reads what the first
// wrote, and a task that has it read-only cannot write. A volume that is
// gone stops the next Start, and podman makes no empty volume in its place.
func TestAVolumeOfPodmanOutlivesItsTasksAndIsNotMadeAgain(t *testing.T) {
	e := testPodman(t)
	raw := make([]byte, 6)
	rand.Read(raw)
	volume := "sealab-vol-test" + hex.EncodeToString(raw)
	label := "sealabtest" + hex.EncodeToString(raw)
	if out, err := exec.Command(e.podman, "volume", "create", "--label=sealab.volume="+label, volume).CombinedOutput(); err != nil {
		t.Fatalf("podman volume create: %v: %s", err, out)
	}
	t.Cleanup(func() { exec.Command(e.podman, "volume", "rm", "--force", volume).Run() })

	cursor := e.cursor(t)
	a := e.newRun(t)
	e.start(t, StartInput{ID: a, Image: testImage, Args: []string{"sh", "-c", "echo kept > /vol/notes/note"}, Volumes: []Volume{{Name: label, Path: "/vol/notes"}}})
	if ev, _ := e.waitEnd(t, cursor, a); ev.ExitCode == nil || *ev.ExitCode != 0 {
		t.Fatalf("the writer ended %+v", ev)
	}
	e.stop(t, a)
	mount := e.podmanOut(t, "volume", "inspect", "--format={{.Mountpoint}}", volume)
	if b, err := os.ReadFile(filepath.Join(mount, "note")); err != nil || string(b) != "kept\n" {
		t.Fatalf("the volume holds %q, %v", b, err)
	}
	cursor = e.cursor(t)
	r := e.newRun(t)
	e.start(t, StartInput{ID: r, Image: testImage, Args: []string{"sh", "-c", "cat /vol/notes/note && ! touch /vol/notes/x"}, Volumes: []Volume{{Name: label, Path: "/vol/notes", Mode: "ro"}}})
	if ev, _ := e.waitEnd(t, cursor, r); ev.ExitCode == nil || *ev.ExitCode != 0 {
		t.Fatalf("the reader ended %+v", ev)
	}
	e.stop(t, r)

	if out, err := exec.Command(e.podman, "volume", "rm", volume).CombinedOutput(); err != nil {
		t.Fatalf("podman volume rm: %v: %s", err, out)
	}
	b := e.newRun(t)
	in, _ := json.Marshal(StartInput{ID: b, Image: testImage, Args: []string{"true"}, Volumes: []Volume{{Name: label, Path: "/vol/notes"}}})
	wantCode(t, call(t, e.h, "/"+WriteService+"/Start", string(in), nil), service.Unavailable)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if exec.CommandContext(ctx, e.podman, "volume", "exists", volume).Run() == nil {
		t.Fatalf("podman made the volume %s again", volume)
	}
}

// A task that has a volume read-only leaves it empty, so that it fills no
// volume for the next task, also when its image holds files at the volume's
// path. A fresh volume belongs to the task's user, who writes in it.
func TestAMountLeavesAnEmptyVolumeEmpty(t *testing.T) {
	if !unshared(t) {
		return
	}
	e := testPodman(t)
	if err := exec.Command(e.podman, "image", "exists", nonRootImage).Run(); err != nil {
		t.Skipf("the image %s is missing", nonRootImage)
	}
	// filled is testImage with a file at /vol/apt, which podman would copy
	// into an empty volume that a task of it mounts there.
	raw := make([]byte, 6)
	rand.Read(raw)
	filled := "localhost/sealab-test-filled-" + hex.EncodeToString(raw)
	context := t.TempDir()
	if err := os.WriteFile(filepath.Join(context, "Containerfile"), []byte("FROM "+testImage+"\nCOPY sources.list /vol/apt/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(context, "sources.list"), []byte("# a file of the image\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(e.podman, "build", "--pull=never", "--quiet", "-t", filled, context).CombinedOutput(); err != nil {
		t.Fatalf("podman build: %v: %s", err, out)
	}
	t.Cleanup(func() { exec.Command(e.podman, "image", "rm", "--force", filled).Run() })
	for _, c := range []struct {
		image, path, mode, cmd string
	}{
		{filled, "/vol/apt", "ro", "ls /vol/apt"},
		{nonRootImage, "/vol/memory", "rw", "touch /vol/memory/note"},
	} {
		raw := make([]byte, 6)
		rand.Read(raw)
		volume := "sealab-vol-test" + hex.EncodeToString(raw)
		label := "sealabtest" + hex.EncodeToString(raw)
		if out, err := exec.Command(e.podman, "volume", "create", "--label=sealab.volume="+label, volume).CombinedOutput(); err != nil {
			t.Fatalf("podman volume create: %v: %s", err, out)
		}
		t.Cleanup(func() { exec.Command(e.podman, "volume", "rm", "--force", volume).Run() })
		cursor := e.cursor(t)
		id := e.newRun(t)
		e.start(t, StartInput{ID: id, Image: c.image, Args: []string{"sh", "-c", c.cmd}, Volumes: []Volume{{Name: label, Path: c.path, Mode: c.mode}}})
		if ev, _ := e.waitEnd(t, cursor, id); ev.ExitCode == nil || *ev.ExitCode != 0 {
			t.Fatalf("a task of %s with the volume at %s:%s ended %+v", c.image, c.path, c.mode, ev)
		}
		e.stop(t, id)
		mount := e.podmanOut(t, "volume", "inspect", "--format={{.Mountpoint}}", volume)
		es, err := os.ReadDir(mount)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, f := range es {
			names = append(names, f.Name())
		}
		if want := map[string][]string{"ro": nil, "rw": {"note"}}[c.mode]; !slices.Equal(names, want) {
			t.Fatalf("after a task of %s with the volume at %s:%s, the volume holds %q, want %q", c.image, c.path, c.mode, names, want)
		}
	}
}

// A task's mount never fills a volume, also when it has a part. The volume
// holds one empty directory, which the task has at a path where its image
// holds a file: read-only, it leaves the directory empty and the volume as it
// was; read-write, the directory holds the task's write and nothing else.
func TestAMountOfAPartLeavesTheVolumeAsItIs(t *testing.T) {
	if !unshared(t) {
		return
	}
	e := testPodman(t)
	raw := make([]byte, 6)
	rand.Read(raw)
	filled := "localhost/sealab-test-filled-" + hex.EncodeToString(raw)
	context := t.TempDir()
	if err := os.WriteFile(filepath.Join(context, "Containerfile"), []byte("FROM "+testImage+"\nCOPY sources.list /vol/apt/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(context, "sources.list"), []byte("# a file of the image\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(e.podman, "build", "--pull=never", "--quiet", "-t", filled, context).CombinedOutput(); err != nil {
		t.Fatalf("podman build: %v: %s", err, out)
	}
	t.Cleanup(func() { exec.Command(e.podman, "image", "rm", "--force", filled).Run() })
	volume := "sealab-vol-test" + hex.EncodeToString(raw)
	label := "sealabtest" + hex.EncodeToString(raw)
	if out, err := exec.Command(e.podman, "volume", "create", "--label=sealab.volume="+label, volume).CombinedOutput(); err != nil {
		t.Fatalf("podman volume create: %v: %s", err, out)
	}
	t.Cleanup(func() { exec.Command(e.podman, "volume", "rm", "--force", volume).Run() })
	mount := e.podmanOut(t, "volume", "inspect", "--format={{.Mountpoint}}", volume)
	if err := os.Mkdir(filepath.Join(mount, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	names := func(dir string) []string {
		t.Helper()
		es, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, f := range es {
			out = append(out, f.Name())
		}
		return out
	}
	for _, c := range []struct {
		mode, cmd string
		want      []string
	}{
		{"ro", "ls /vol/apt", nil},
		{"rw", "touch /vol/apt/note", []string{"note"}},
	} {
		cursor := e.cursor(t)
		id := e.newRun(t)
		e.start(t, StartInput{ID: id, Image: filled, Args: []string{"sh", "-c", c.cmd}, Volumes: []Volume{{Name: label, Path: "/vol/apt", Part: "d", Mode: c.mode}}})
		if ev, _ := e.waitEnd(t, cursor, id); ev.ExitCode == nil || *ev.ExitCode != 0 {
			t.Fatalf("a task with the part d at /vol/apt:%s ended %+v", c.mode, ev)
		}
		e.stop(t, id)
		if got := names(mount); !slices.Equal(got, []string{"d"}) {
			t.Fatalf("after the %s mount the volume holds %q, want d alone", c.mode, got)
		}
		if got := names(filepath.Join(mount, "d")); !slices.Equal(got, c.want) {
			t.Fatalf("after the %s mount the directory holds %q, want %q", c.mode, got, c.want)
		}
	}
}

// partVolume makes a volume of podman that the host offers under a label of
// its own, and returns the label and the host's directory of its files. The
// volume goes at the end of the test.
func partVolume(t *testing.T, e *podmanEnv) (label, dir string) {
	t.Helper()
	raw := make([]byte, 6)
	rand.Read(raw)
	volume := "sealab-vol-test" + hex.EncodeToString(raw)
	label = "sealabtest" + hex.EncodeToString(raw)
	if out, err := exec.Command(e.podman, "volume", "create", "--label=sealab.volume="+label, volume).CombinedOutput(); err != nil {
		t.Fatalf("podman volume create: %v: %s", err, out)
	}
	t.Cleanup(func() { exec.Command(e.podman, "volume", "rm", "--force", volume).Run() })
	return label, e.podmanOut(t, "volume", "inspect", "--format={{.Mountpoint}}", volume)
}

// runForOutput starts a task with in, waits for its end, and returns its end
// and its standard output.
func (e *podmanEnv) runForOutput(t *testing.T, in StartInput) (Event, string) {
	t.Helper()
	in.ProcessesMax = MinProcesses
	cursor := e.cursor(t)
	in.ID = e.newRun(t)
	e.start(t, in)
	ev, _ := e.waitEnd(t, cursor, in.ID)
	out := string(e.outputOf(t, in.ID))
	e.stop(t, in.ID)
	return ev, out
}

// A realm that holds a part of a part gives the Runner the composed path, two
// levels below the volume's directory, and its task has that directory alone.
func TestATaskOfAPartTwoLevelsDownHasThatDirectoryAlone(t *testing.T) {
	if !unshared(t) {
		return
	}
	e := testPodman(t)
	label, dir := partVolume(t, e)
	for _, f := range []string{"a/b/mine", "a/other", "c/secret"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ev, out := e.runForOutput(t, StartInput{Image: testImage, Args: []string{"ls", "/vol/p"}, Volumes: []Volume{{Name: label, Path: "/vol/p", Part: "a/b"}}})
	if ev.ExitCode == nil || *ev.ExitCode != 0 || out != "mine\n" {
		t.Fatalf("the task ended %+v and listed %q, want mine alone", ev, out)
	}
}

// A holder of the whole volume that swaps a directory for a link to another,
// while tasks start with that directory as a part, never puts a task on the
// other directory. A start ends in one of three ways: the Runner's check
// refuses it, the script refuses it and the task fails with status 3, or the
// task runs on the directory. This is the one test of an order of events: the
// claim is that the swap does not win.
func TestASwapOfAPartsDirectoryForALinkNeverPutsATaskOnTheOtherDirectory(t *testing.T) {
	if !unshared(t) {
		return
	}
	e := testPodman(t)
	label, dir := partVolume(t, e)
	for _, f := range []string{"a/x/mine", "a/y/theirs"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("y", filepath.Join(dir, "a/l")); err != nil {
		t.Fatal(err)
	}
	swapper := e.newRun(t)
	e.start(t, StartInput{ID: swapper, Image: testImage, ProcessesMax: MinProcesses,
		Args:    []string{"sh", "-c", "cd /vol/w/a && while :; do mv -T x xd; mv -T l x; mv -T x l; mv -T xd x; done"},
		Volumes: []Volume{{Name: label, Path: "/vol/w"}}})
	e.waitState(t, swapper, "running", 30*time.Second)
	t.Cleanup(func() { e.stop(t, swapper) })

	var checked, scripted, ran int
	deadline := time.Now().Add(10 * time.Second)
	for starts := 0; starts < 30 && time.Now().Before(deadline); starts++ {
		id := e.newRun(t)
		cursor := e.cursor(t)
		body, _ := json.Marshal(StartInput{ID: id, Image: testImage, ProcessesMax: MinProcesses, Args: []string{"ls", "/vol/p"},
			Volumes: []Volume{{Name: label, Path: "/vol/p", Part: "a/x"}}})
		if w := call(t, e.h, "/"+WriteService+"/Start", string(body), nil); w.Code != http.StatusOK {
			wantCode(t, w, service.InvalidArgument)
			checked++
			continue
		}
		ev, _ := e.waitEnd(t, cursor, id)
		out := string(e.outputOf(t, id))
		e.stop(t, id)
		switch {
		case strings.Contains(out, "theirs"):
			t.Fatalf("a task of the part a/x listed %q: the swap won", out)
		case ev.ExitCode != nil && *ev.ExitCode == partRefusedStatus && ev.State == "failed":
			scripted++
		case ev.ExitCode != nil && *ev.ExitCode == 0 && out == "mine\n":
			ran++
		default:
			t.Fatalf("a task of the part a/x ended %+v and listed %q", ev, out)
		}
	}
	t.Logf("the check refused %d starts, the script refused %d, and %d ran", checked, scripted, ran)
}

// A working directory in a part is the directory of the part's own tree.
func TestAWorkingDirectoryInAPartIsThatDirectory(t *testing.T) {
	if !unshared(t) {
		return
	}
	e := testPodman(t)
	label, dir := partVolume(t, e)
	if err := os.MkdirAll(filepath.Join(dir, "d/w"), 0o755); err != nil {
		t.Fatal(err)
	}
	ev, out := e.runForOutput(t, StartInput{Image: testImage, Args: []string{"pwd"}, Workdir: "/vol/p/w", Volumes: []Volume{{Name: label, Path: "/vol/p", Part: "d"}}})
	if ev.ExitCode == nil || *ev.ExitCode != 0 || out != "/vol/p/w\n" {
		t.Fatalf("the task ended %+v and printed %q, want /vol/p/w", ev, out)
	}
}

// A StartForeground with a part gives the task the body after the first line
// as its input: cat echoes it.
func TestAForegroundTaskWithAPartEchoesItsInput(t *testing.T) {
	if !unshared(t) {
		return
	}
	e := testPodman(t)
	label, dir := partVolume(t, e)
	if err := os.Mkdir(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The cleanup waits for a handler that the server's close cut off.
	var handlers sync.WaitGroup
	t.Cleanup(handlers.Wait)
	sock := servicetest.Listen(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		handlers.Add(1)
		defer handlers.Done()
		e.h.ServeHTTP(w, req)
	}))
	id := e.newRun(t)
	first, _ := json.Marshal(StartInput{ID: id, Image: testImage, ProcessesMax: MinProcesses, Args: []string{"cat"},
		Volumes: []Volume{{Name: label, Path: "/vol/p", Part: "d"}}})
	resp := servicetest.Post(t, sock, "/", startForegroundPath, strings.NewReader(string(first)+"\nhello\n"))
	defer resp.Body.Close()
	var got strings.Builder
	for {
		kind, payload, err := service.ReadFrame(resp.Body)
		if err != nil {
			t.Fatalf("the answer broke: %v, after %q", err, got.String())
		}
		if kind == service.FrameOutput {
			if len(payload) == 0 {
				break
			}
			got.Write(payload)
		}
	}
	if got.String() != "hello\n" {
		t.Fatalf("the task echoed %q, want hello", got.String())
	}
	e.stop(t, id)
}

// MakeVolume makes a volume that the host offers, in the root's scope alone:
// it lists podman's volumes, then creates one with the label of the name and
// the podman name sealab-vol-NAME, each dot written as a dash. A name that the
// host offers answers already_exists, a name that is no service name answers
// invalid_argument; none asks podman to create. An answer other than the podman name answers internal.
func TestMakeVolumeMakesAVolumeThatTheHostOffers(t *testing.T) {
	h, f, _ := newRunner(t)
	f.asked = listed
	var out struct{}
	call(t, h, "/sealab.runner.Write/MakeVolume", `{"name":"main.src"}`, &out)
	want := [][]string{
		{"/usr/bin/podman", "volume", "ls", "--format=json", "--filter=label=sealab.volume"},
		{"/usr/bin/podman", "volume", "ls", "--format=json", "--filter=label=sealab.realm"},
		{"/usr/bin/podman", "volume", "create", "--label=sealab.volume=main.src", "sealab-vol-main-src"},
	}
	if !reflect.DeepEqual(f.asks, want) {
		t.Fatalf("the Runner asked\n %q\nwant %q", f.asks, want)
	}
	f.asks = nil
	for _, c := range []struct{ scope, body, code string }{
		{"", `{"name":"team.src"}`, service.AlreadyExists},
		{"", `{"name":"9a"}`, service.InvalidArgument},
		{"", `{"name":""}`, service.InvalidArgument},
		{"", `{"name":"a-b"}`, service.InvalidArgument},
	} {
		if c.scope == "" {
			wantCode(t, call(t, h, "/sealab.runner.Write/MakeVolume", c.body, nil), c.code)
		} else {
			wantCode(t, callAs(t, h, c.scope, "/sealab.runner.Write/MakeVolume", c.body, nil), c.code)
		}
	}
	for _, a := range f.asks {
		if a[2] == "create" {
			t.Fatalf("the Runner asked %q", a)
		}
	}
	f.refuse = "create"
	wantCode(t, call(t, h, "/sealab.runner.Write/MakeVolume", `{"name":"main.other"}`, nil), service.Internal)
}

// RemoveVolume removes the volume of podman that the host offers under the
// name, by the name that podman gives it, whoever made it. A name that the
// host does not offer answers not_found.
func TestRemoveVolumeRemovesTheVolumeThatTheHostOffers(t *testing.T) {
	h, f, _ := newRunner(t)
	f.asked = listed
	call(t, h, "/sealab.runner.Write/RemoveVolume", `{"name":"team.src"}`, &struct{}{})
	if last := f.asks[len(f.asks)-1]; !slices.Equal(last, []string{"/usr/bin/podman", "volume", "rm", "sealab-vol-src"}) {
		t.Fatalf("the Runner asked %q last", last)
	}
	for _, name := range []string{"twice", "nothing"} {
		wantCode(t, call(t, h, "/sealab.runner.Write/RemoveVolume", `{"name":"`+name+`"}`, nil), service.NotFound)
	}
	f.asks = nil
	wantCode(t, call(t, h, "/sealab.runner.Write/RemoveVolume", `{"name":"a-b"}`, nil), service.InvalidArgument)
	if len(f.asks) != 0 {
		t.Fatalf("the Runner asked %q", f.asks)
	}
	f.refuse = "rm"
	wantCode(t, call(t, h, "/sealab.runner.Write/RemoveVolume", `{"name":"team.src"}`, nil), service.Internal)
}

// listedOwned is podman's list with volumes that realms own: two of /ab12,
// one of /ab12/cd34 and one of /zz, one whose name does not start with its
// owner's stem, one with the form of an earlier Linker's own volume of a
// realm, and one that also has the label of an offered volume.
const listedOwned = `[
  {"Name": "sealab-rvol-ab12-main-src", "Labels": {"sealab.realm": "/ab12"}},
  {"Name": "sealab-rvol-ab12-notes", "Labels": {"sealab.realm": "/ab12"}},
  {"Name": "sealab-rvol-cd34-deep", "Labels": {"sealab.realm": "/ab12/cd34"}},
  {"Name": "sealab-rvol-zz-keep", "Labels": {"sealab.realm": "/zz"}},
  {"Name": "sealab-rvol-xx-stray", "Labels": {"sealab.realm": "/ab12"}},
  {"Name": "sealab-volume-ab12", "Labels": {"sealab.realm": "/ab12"}},
  {"Name": "sealab-vol-src", "Labels": {"sealab.volume": "team.src"}}
]`

// MakeVolume in a realm's scope makes a volume that the realm owns: it lists
// podman's volumes, then creates one with the label of the realm's path alone
// and the podman name sealab-rvol-ID-NAME. A volume that the realm owns
// answers already_exists, and a name that is no service name answers
// invalid_argument.
func TestMakeVolumeInARealmMakesAVolumeThatTheRealmOwns(t *testing.T) {
	h, f, _ := newRunner(t)
	callAs(t, h, "/ab12", "/sealab.runner.Write/MakeVolume", `{"name":"main.src"}`, &struct{}{})
	want := [][]string{
		{"/usr/bin/podman", "volume", "ls", "--format=json", "--filter=label=sealab.volume"},
		{"/usr/bin/podman", "volume", "ls", "--format=json", "--filter=label=sealab.realm"},
		{"/usr/bin/podman", "volume", "create", "--label=sealab.realm=/ab12", "sealab-rvol-ab12-main-src"},
	}
	if !reflect.DeepEqual(f.asks, want) {
		t.Fatalf("the Runner asked\n %q\nwant %q", f.asks, want)
	}
	f.asks = nil
	f.asked = listedOwned
	wantCode(t, callAs(t, h, "/ab12", "/sealab.runner.Write/MakeVolume", `{"name":"main.src"}`, nil), service.AlreadyExists)
	wantCode(t, callAs(t, h, "/ab12", "/sealab.runner.Write/MakeVolume", `{"name":"a-b"}`, nil), service.InvalidArgument)
	// The volume of /ab12/cd34 is not /ab12's, and /zz's is not /ab12/cd34's.
	callAs(t, h, "/ab12/cd34", "/sealab.runner.Write/MakeVolume", `{"name":"keep"}`, &struct{}{})
	for _, a := range f.asks {
		if a[2] == "create" && a[len(a)-1] != "sealab-rvol-cd34-keep" {
			t.Fatalf("the Runner asked %q", a)
		}
	}
	f.refuse = "create"
	wantCode(t, callAs(t, h, "/ab12", "/sealab.runner.Write/MakeVolume", `{"name":"other"}`, nil), service.Internal)
}

// RemoveVolume in a realm's scope removes a volume that the realm owns, and
// answers not_found for any other: one that the host offers, one of another
// realm, and one whose podman name does not start with the realm's stem.
func TestRemoveVolumeInARealmRemovesAVolumeThatTheRealmOwns(t *testing.T) {
	h, f, _ := newRunner(t)
	f.asked = listedOwned
	callAs(t, h, "/ab12", "/sealab.runner.Write/RemoveVolume", `{"name":"main.src"}`, &struct{}{})
	if last := f.asks[len(f.asks)-1]; !slices.Equal(last, []string{"/usr/bin/podman", "volume", "rm", "sealab-rvol-ab12-main-src"}) {
		t.Fatalf("the Runner asked %q last", last)
	}
	for _, name := range []string{"keep", "deep", "stray", "team.src", "nothing"} {
		wantCode(t, callAs(t, h, "/ab12", "/sealab.runner.Write/RemoveVolume", `{"name":"`+name+`"}`, nil), service.NotFound)
	}
	f.refuse = "rm"
	wantCode(t, callAs(t, h, "/ab12", "/sealab.runner.Write/RemoveVolume", `{"name":"notes"}`, nil), service.Internal)
}

// Volumes does not give a volume that a realm owns.
func TestVolumesDoesNotGiveAVolumeThatARealmOwns(t *testing.T) {
	h, f, _ := newRunner(t)
	f.asked = listedOwned
	var out volumesOutput
	call(t, h, "/sealab.runner.Read/Volumes", `{}`, &out)
	if want := []string{"team.src"}; !slices.Equal(out.Volumes, want) {
		t.Fatalf("Volumes gives %q, want %q", out.Volumes, want)
	}
}

// A volume that Realm and Name name together is the volume Name that the
// realm Realm owns. Start mounts it by its podman name, and answers
// unavailable when the realm does not own it now, also when another realm
// owns one of that name.
func TestStartMountsAVolumeThatARealmOwns(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	f.asked = listedOwned
	call(t, h, "/sealab.runner.Write/Make", `{"id":"ab12"}`, &struct{}{})
	callAs(t, h, "/ab12", "/sealab.runner.Write/Make", `{"id":"cd34"}`, &struct{}{})
	callAs(t, h, "/ab12/cd34", "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","volumes":[
		{"realm":"ab12","name":"main.src","path":"/vol/src","mode":"ro"},{"realm":"cd34","name":"deep","path":"/vol/deep"}]}`, &struct{}{})
	got := f.started["sealab-realm-ab12-cd34-ef56.service"].Argv
	want := []string{"--volume=sealab-rvol-ab12-main-src:/vol/src:ro,nocopy", "--volume=sealab-rvol-cd34-deep:/vol/deep:rw,nocopy"}
	if !slices.Contains(got, want[0]) || !slices.Contains(got, want[1]) {
		t.Fatalf("command %q lacks %q", got, want)
	}
	for _, v := range []string{`"realm":"ab12","name":"gone"`, `"realm":"ab12","name":"keep"`, `"realm":"cd34","name":"notes"`, `"realm":"ab12","name":"stray"`} {
		w := callAs(t, h, "/ab12/cd34", "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","volumes":[{`+v+`,"path":"/vol/x"}]}`, nil)
		wantCode(t, w, service.Unavailable)
	}
}

// A Remove of a realm removes the volumes that it owns and those of each
// realm below it, and leaves those of any other realm.
func TestRemoveRemovesTheVolumesThatEachRealmBelowOwns(t *testing.T) {
	h, f, _ := newRunner(t)
	f.asked = listedOwned
	call(t, h, "/sealab.runner.Write/Make", `{"id":"ab12"}`, &struct{}{})
	callAs(t, h, "/ab12", "/sealab.runner.Write/Make", `{"id":"cd34"}`, &struct{}{})
	call(t, h, "/sealab.runner.Write/Remove", `{"id":"ab12"}`, &struct{}{})
	rm := []string{"/usr/bin/podman", "volume", "rm", "sealab-rvol-ab12-main-src", "sealab-rvol-ab12-notes", "sealab-rvol-cd34-deep"}
	if last := f.asks[len(f.asks)-1]; !slices.Equal(last, rm) {
		t.Fatalf("the Runner asked %q last, want %q", last, rm)
	}
	f.asks = nil
	wantCode(t, call(t, h, "/sealab.runner.Write/Remove", `{"id":"ab12"}`, nil), service.NotFound)
	if last := f.asks[len(f.asks)-1]; !slices.Equal(last, rm) {
		t.Fatalf("for a realm that systemd lost, the Runner asked %q last, want %q", last, rm)
	}
	f.refuse = "rm"
	wantCode(t, call(t, h, "/sealab.runner.Write/Remove", `{"id":"ab12"}`, nil), service.Internal)
}

// A task with a part starts through podman unshare and the script that opens
// each part's directory: the command gives the script podman's path, the
// count of parts, the host's directory of each part with the rest of its
// mount, read-only with ro, and then the arguments of the run. A whole volume
// beside the parts keeps its --volume form with nocopy, and no mount names a
// path of a part for podman to resolve.
func TestStartMountsAPartOfAVolumeAsAnOpenedDirectory(t *testing.T) {
	h, f, realms := newRunner(t, "ef56")
	f.asked = listed
	src := "/host/volumes/sealab-vol-src/_data"
	f.dirs[src] = true
	f.dirs[src+"/a"] = true
	f.dirs[src+"/a/b.c"] = true
	call(t, h, "/sealab.runner.Write/Make", `{"id":"ab12"}`, &struct{}{})
	callAs(t, h, "/ab12", "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","args":["true"],"volumes":[
		{"name":"team.src","path":"/vol/rw","part":"a"},
		{"name":"team.src","path":"/vol/ro","part":"a/b.c","mode":"ro"},
		{"name":"team.src","path":"/vol/whole","mode":"ro"}]}`, &struct{}{})
	got := f.started["sealab-realm-ab12-ef56.service"].Argv
	head := []string{
		"/usr/bin/podman", "unshare", "/bin/sh", "-c", partsScript, "sh", "/usr/bin/podman", "2",
		src + "/a", "dst=/vol/rw,nosuid,nodev",
		src + "/a/b.c", "dst=/vol/ro,nosuid,nodev,ro",
		"--rm",
	}
	if len(got) < len(head) || !reflect.DeepEqual(got[:len(head)], head) {
		t.Fatalf("command\n got %q\nwant the start %q", got, head)
	}
	want := []string{
		"--volume=" + realms + "/ef56:/run/sealab:ro",
		"--volume=sealab-vol-src:/vol/whole:ro,nocopy",
		"--", "localhost/client:dev", "true",
	}
	if !reflect.DeepEqual(got[len(got)-len(want):], want) {
		t.Fatalf("command\n got %q\nwant the end %q", got, want)
	}
	for _, a := range got[len(head):] {
		if strings.HasPrefix(a, "--mount") || strings.Contains(a, "subpath") {
			t.Fatalf("command %q holds the argument %q", got, a)
		}
	}
}

// A task has at most MaxParts parts. A Start with more is refused before the
// Runner asks podman anything, and one with MaxParts parts beside a whole
// volume starts: a whole volume is no part.
func TestStartRefusesMoreThanMaxPartsAndStartsMaxParts(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	f.asked = listed
	src := "/host/volumes/sealab-vol-src/_data"
	f.dirs[src] = true
	f.dirs[src+"/a"] = true
	call(t, h, "/sealab.runner.Write/Make", `{"id":"ab12"}`, &struct{}{})
	var vols []Volume
	for i := 1; i <= MaxParts+1; i++ {
		vols = append(vols, Volume{Name: "team.src", Path: fmt.Sprintf("/vol/p%d", i), Part: "a"})
	}
	in, _ := json.Marshal(StartInput{ID: "ef56", Image: "localhost/client:dev", Volumes: vols})
	f.asks = nil
	wantCode(t, callAs(t, h, "/ab12", "/sealab.runner.Write/Start", string(in), nil), service.InvalidArgument)
	if len(f.asks) != 0 || len(f.started) != 0 {
		t.Fatalf("the Runner asked %q and started %v", f.asks, f.started)
	}
	whole := Volume{Name: "team.src", Path: "/vol/whole"}
	in, _ = json.Marshal(StartInput{ID: "ef56", Image: "localhost/client:dev", Volumes: append(vols[:MaxParts:MaxParts], whole)})
	callAs(t, h, "/ab12", "/sealab.runner.Write/Start", string(in), &struct{}{})
	if got := f.started["sealab-realm-ab12-ef56.service"].Argv; got[7] != strconv.Itoa(MaxParts) {
		t.Fatalf("command %q", got)
	}
}

// A part is a path of elements of ASCII letters, digits, ., _ and -, none of
// them "." or "..". Start refuses any other and starts nothing.
func TestStartRefusesAPartThatIsNoPath(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	f.asked = listed
	call(t, h, "/sealab.runner.Write/Make", `{"id":"ab12"}`, &struct{}{})
	// Directories that exist in the volume, so that only the form refuses.
	src := "/host/volumes/sealab-vol-src/_data"
	for _, d := range []string{"", "/a", "/a,b", "/a:b", "/a b", "/a=b", "/é", "/a/b"} {
		f.dirs[src+d] = true
	}
	for _, p := range []string{"/", "/a", "a/", "a//b", ".", "..", "a/../b", "a/./b", "a,b", "a:b", "a b", "a=b", "é"} {
		in, _ := json.Marshal(StartInput{ID: "ef56", Image: "localhost/client:dev", Volumes: []Volume{{Name: "team.src", Path: "/vol/src", Part: p}}})
		wantCode(t, callAs(t, h, "/ab12", "/sealab.runner.Write/Start", string(in), nil), service.InvalidArgument)
	}
	if len(f.started) != 0 {
		t.Fatalf("the Runner started %v", f.started)
	}
	for _, p := range []string{"a", "a/b", "A.b_c-d/.e/..f/g.."} {
		if !ValidPart(p) {
			t.Errorf("%q is a part", p)
		}
	}
}

// A part is a directory in its volume before the start, as a working
// directory is. One that is missing, names a file, or has a link on its path
// answers invalid_argument with the task's path of the volume, and nothing of
// the host. Nothing starts.
func TestStartChecksThatAPartIsADirectoryInItsVolume(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	f.asked = listed
	call(t, h, "/sealab.runner.Write/Make", `{"id":"ab12"}`, &struct{}{})
	src := "/host/volumes/sealab-vol-src/_data"
	f.dirs[src] = true
	f.dirs[src+"/a"] = true
	f.dirs[src+"/link/x"] = true
	for _, p := range []string{"gone", "a/gone", "a/file", "link/x"} {
		f.asks = nil
		in, _ := json.Marshal(StartInput{ID: "ef56", Image: "localhost/client:dev", Volumes: []Volume{{Name: "team.src", Path: "/vol/src", Part: p}}})
		w := callAs(t, h, "/ab12", "/sealab.runner.Write/Start", string(in), nil)
		wantCode(t, w, service.InvalidArgument)
		if body := w.Body.String(); !strings.Contains(body, "/vol/src") || strings.Contains(body, "/host") || strings.Contains(body, "sealab-vol") || strings.Contains(body, "team.src") {
			t.Errorf("the refusal %s does not name the task's path alone", body)
		}
	}
	if len(f.started) != 0 {
		t.Fatalf("the Runner started %v", f.started)
	}
	// A volume whose directory podman does not give is internal.
	in, _ := json.Marshal(StartInput{ID: "ef56", Image: "localhost/client:dev", Volumes: []Volume{{Name: "team.cache", Path: "/vol/src", Part: "a"}}})
	wantCode(t, callAs(t, h, "/ab12", "/sealab.runner.Write/Start", string(in), nil), service.Internal)
	if len(f.started) != 0 {
		t.Fatalf("the Runner started %v", f.started)
	}
}

// A working directory in a part is checked from the part's directory down:
// the volume's directory is not asked for.
func TestStartChecksAWorkingDirectoryFromTheDirectoryOfItsPart(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	f.asked = listed
	call(t, h, "/sealab.runner.Write/Make", `{"id":"ab12"}`, &struct{}{})
	src := "/host/volumes/sealab-vol-src/_data"
	f.dirs[src] = true
	f.dirs[src+"/a"] = true
	f.dirs[src+"/a/b"] = true
	f.dirs[src+"/a/b/w"] = true
	vols := `"volumes":[{"name":"team.src","path":"/vol/src","part":"a/b"}]`
	f.asks = nil
	callAs(t, h, "/ab12", "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","workdir":"/vol/src/w",`+vols+`}`, &struct{}{})
	var stats [][]string
	for _, a := range f.asks {
		if a[1] == "unshare" {
			stats = append(stats, a)
		}
	}
	want := [][]string{
		{"/usr/bin/podman", "unshare", "stat", "--format=%F", "--", src, src + "/a", src + "/a/b"},
		{"/usr/bin/podman", "unshare", "stat", "--format=%F", "--", src + "/a/b", src + "/a/b/w"},
	}
	if !reflect.DeepEqual(stats, want) {
		t.Fatalf("the Runner asked %q, want %q", stats, want)
	}
	w := callAs(t, h, "/ab12", "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","workdir":"/vol/src/gone",`+vols+`}`, nil)
	wantCode(t, w, service.InvalidArgument)
}

// podman refuses to remove a volume that a container names, also a stopped
// one. Before it removes a volume, the Runner removes the stopped containers
// of its own names that name the volume, and no other container.
func TestRemoveVolumeRemovesTheStoppedContainersOfItsNamesThatNameTheVolume(t *testing.T) {
	h, f, _ := newRunner(t)
	f.asked = listed
	f.containers = `[
  {"Names": ["sealab-task-x"], "State": "exited"},
  {"Names": ["sealab-task-y"], "State": "created"},
  {"Names": ["sealab-task-z"], "State": "running"},
  {"Names": ["other-task-x"], "State": "exited"},
  {"Names": ["mine"], "State": "exited"}
]`
	call(t, h, "/sealab.runner.Write/RemoveVolume", `{"name":"team.src"}`, &struct{}{})
	var rm [][]string
	for _, ask := range f.asks {
		if ask[1] == "rm" {
			rm = append(rm, ask)
		}
	}
	want := [][]string{{"/usr/bin/podman", "rm", "--", "sealab-task-x", "sealab-task-y"}}
	if !reflect.DeepEqual(rm, want) {
		t.Fatalf("the Runner removed the containers %q, want %q", rm, want)
	}
	if last, want := f.asks[len(f.asks)-1], []string{"/usr/bin/podman", "volume", "rm", "sealab-vol-src"}; !slices.Equal(last, want) {
		t.Fatalf("the Runner asked %q last, want %q", last, want)
	}
}

// A running container still blocks the removal of its volume: the Runner does
// not remove it, and the removal fails as podman fails it.
func TestRemoveVolumeLeavesARunningContainerAndFails(t *testing.T) {
	h, f, _ := newRunner(t)
	f.asked = listed
	f.refuse = "rm"
	f.containers = `[{"Names": ["sealab-task-z"], "State": "running"}]`
	wantCode(t, call(t, h, "/sealab.runner.Write/RemoveVolume", `{"name":"team.src"}`, nil), service.Internal)
	for _, ask := range f.asks {
		if ask[1] == "rm" {
			t.Fatalf("the Runner asked %q", ask)
		}
	}
}

// A Remove of a realm clears the stopped containers that name each volume that
// the realm owns, before it removes them.
func TestARemoveClearsTheStoppedContainersThatNameTheVolumesOfTheRealm(t *testing.T) {
	h, f, _ := newRunner(t)
	f.asked = listedOwned
	f.containers = `[{"Names": ["sealab-task-x"], "State": "exited"}]`
	call(t, h, "/sealab.runner.Write/Make", `{"id":"ab12"}`, &struct{}{})
	callAs(t, h, "/ab12", "/sealab.runner.Write/Make", `{"id":"cd34"}`, &struct{}{})
	callAs(t, h, "/ab12/cd34", "/sealab.runner.Write/Remove", `{"id":"cd34"}`, &struct{}{})
	var kinds []string
	for _, ask := range f.asks {
		if ask[1] == "rm" || ask[1] == "volume" && ask[2] == "rm" {
			kinds = append(kinds, ask[1])
		}
	}
	if !slices.Equal(kinds, []string{"rm", "volume"}) {
		t.Fatalf("the Runner removed %v, want the container, then the volume", f.asks)
	}
}
