package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os/exec"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// Start gives podman the task's working directory, in one argument before
// the image. A task with none starts in its image's own.
func TestStartGivesPodmanTheWorkingDirectory(t *testing.T) {
	h, f, _ := newRunner(t, "ab12", "cd34")
	long := "/" + strings.Repeat("a", MaxWorkdir-1)
	for id, workdir := range map[string]string{"ab12": "/work/a b:c,d=e", "cd34": long} {
		call(t, h, "/sealab.runner.Write/Start", `{"id":"`+id+`","image":"localhost/client:dev","workdir":"`+workdir+`"}`, &struct{}{})
		argv := f.started["sealab-realm-"+id+".service"].Argv
		at := slices.Index(argv, "--workdir="+workdir)
		if at < 0 || at > slices.Index(argv, "--") {
			t.Fatalf("command %q has no --workdir=%s before the image", argv, workdir)
		}
	}
	h, f, _ = newRunner(t, "ef56")
	call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev"}`, &struct{}{})
	for _, a := range f.started["sealab-realm-ef56.service"].Argv {
		if strings.HasPrefix(a, "--workdir") {
			t.Fatalf("a task with no working directory has %q", a)
		}
	}
}

// A working directory is an absolute, clean path of at most MaxWorkdir
// bytes. It is not below /tmp, /var/tmp, /run or /dev, which are empty at a
// task's start: podman's runtime would make the directory there, owned by
// root. Start refuses any other, and starts nothing.
func TestStartRefusesAWorkingDirectoryThatIsNoCleanAbsolutePath(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	for _, w := range []string{"work", "./work", "/work/", "/a//b", "/a/./b", "/a/../b", "/a/..", "/work\u0000x",
		"/tmp/ws", "/var/tmp/ws", "/run/ws", "/run/sealab", "/run/sealab/x", "/dev/shm/ws", "/dev/ws",
		"/" + strings.Repeat("a", MaxWorkdir)} {
		in, _ := json.Marshal(StartInput{ID: "ef56", Image: "localhost/client:dev", Workdir: w})
		w2 := call(t, h, "/sealab.runner.Write/Start", string(in), nil)
		if w2.Code != 400 {
			t.Errorf("a Start with the working directory %q answers %d %s", w, w2.Code, w2.Body)
		}
	}
	if len(f.started) != 0 {
		t.Fatalf("the Runner started %v", f.started)
	}
	if !strings.Contains(WorkdirRule, strconv.Itoa(MaxWorkdir)) {
		t.Errorf("the rule %q does not give MaxWorkdir, %d", WorkdirRule, MaxWorkdir)
	}
	for _, w := range []string{"/", "/tmp", "/var/tmp", "/run", "/dev", "/tmpx/a", "/devices/a"} {
		if !ValidWorkdir(w) {
			t.Errorf("%q is no working directory", w)
		}
	}
}

// A working directory in a volume of the task is a directory there before
// the start. Start asks podman, in its user namespace, for the type of each
// directory from the volume's directory down to the working directory, and
// not through a link, which would lead the check onto the host. One that is
// missing or no directory answers invalid_argument, with the task's path for
// it and for the volume, and nothing of the host; and nothing starts. The
// volume's own path is a directory, and needs no ask.
func TestStartChecksAWorkingDirectoryInAVolume(t *testing.T) {
	h, f, _ := newRunner(t, "cd34", "ef56", "gh78")
	f.asked = `[
  {"Name": "sealab-vol-src", "Mountpoint": "/host/volumes/sealab-vol-src/_data", "Labels": {"sealab.volume": "team.src"}},
  {"Name": "sealab-rvol-ab12-memory", "Mountpoint": "/host/volumes/sealab-rvol-ab12-memory/_data", "Labels": {"sealab.realm": "/ab12"}}
]`
	call(t, h, "/sealab.runner.Write/Make", `{"id":"ab12"}`, &struct{}{})
	src, own := "/host/volumes/sealab-vol-src/_data", "/host/volumes/sealab-rvol-ab12-memory/_data"
	f.dirs[src] = true
	f.dirs[src+"/ws"] = true
	f.dirs[src+"/ws/a"] = true
	f.dirs[own] = true
	f.dirs[own+"/notes"] = true
	vols := `"volumes":[{"name":"team.src","path":"/vol/src"},{"realm":"ab12","name":"memory","path":"/vol/memory","mode":"ro"}]`
	for id, workdir := range map[string]string{"cd34": "/vol/src/ws/a", "ef56": "/vol/memory/notes", "gh78": "/vol/src"} {
		f.asks = nil
		callAs(t, h, "/ab12", "/sealab.runner.Write/Start", `{"id":"`+id+`","image":"localhost/client:dev","workdir":"`+workdir+`",`+vols+`}`, &struct{}{})
		var stats [][]string
		for _, a := range f.asks {
			if a[1] == "unshare" {
				stats = append(stats, a)
			}
		}
		want := map[string][][]string{
			"cd34": {{"/usr/bin/podman", "unshare", "stat", "--format=%F", "--", src, src + "/ws", src + "/ws/a"}},
			"ef56": {{"/usr/bin/podman", "unshare", "stat", "--format=%F", "--", own, own + "/notes"}},
			"gh78": nil,
		}[id]
		if !reflect.DeepEqual(stats, want) {
			t.Errorf("for %s the Runner asked %q, want %q", workdir, stats, want)
		}
		if !slices.Contains(f.started["sealab-realm-ab12-"+id+".service"].Argv, "--workdir="+workdir) {
			t.Errorf("the task in %s did not start there", workdir)
		}
	}

	h, f, _ = newRunner(t, "ef56")
	f.asked = listed
	call(t, h, "/sealab.runner.Write/Make", `{"id":"ab12"}`, &struct{}{})
	f.dirs[src] = true
	f.dirs[src+"/ws"] = true
	f.dirs[src+"/link/a"] = true
	for _, workdir := range []string{"/vol/src/gone", "/vol/src/ws/gone", "/vol/src/link/a"} {
		w := callAs(t, h, "/ab12", "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","workdir":"`+workdir+`",`+vols+`}`, nil)
		wantCode(t, w, service.InvalidArgument)
		if body := w.Body.String(); !strings.Contains(body, workdir) || !strings.Contains(body, "/vol/src") || strings.Contains(body, "/host") || strings.Contains(body, "sealab-vol") || strings.Contains(body, "team.src") {
			t.Errorf("the refusal %s does not name the task's paths alone", body)
		}
	}
	// No answer of podman is no answer: internal, and not a refusal of the
	// path. So is a volume whose directory podman does not give: the check
	// never reads a path of the host from its root.
	f.dirs = map[string]bool{"/": true, "/ws": true}
	wantCode(t, callAs(t, h, "/ab12", "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","workdir":"/vol/gocache/ws","volumes":[{"name":"team.cache","path":"/vol/gocache"}]}`, nil), service.Internal)
	f.dirs = map[string]bool{}
	wantCode(t, callAs(t, h, "/ab12", "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","workdir":"/vol/src/ws",`+vols+`}`, nil), service.Internal)
	if len(f.started) != 0 {
		t.Fatalf("the Runner started %v", f.started)
	}
}

// With real podman: a task starts in a working directory of a volume, also
// one that is read-only. A working directory that is missing in a volume,
// read-write or read-only, starts no task and leaves the volume as it was:
// podman's runtime would make it there, owned by root, also in a read-only
// volume. One that is missing on the image's root fails the task at its
// start, as podman refuses it, and the task's output names it.
func TestATaskStartsInItsWorkingDirectoryAndNothingMakesAMissingOne(t *testing.T) {
	e := testPodman(t)
	raw := make([]byte, 6)
	rand.Read(raw)
	volume := "sealab-vol-test" + hex.EncodeToString(raw)
	label := "sealabtest" + hex.EncodeToString(raw)
	if out, err := exec.Command(e.podman, "volume", "create", "--label=sealab.volume="+label, volume).CombinedOutput(); err != nil {
		t.Fatalf("podman volume create: %v: %s", err, out)
	}
	t.Cleanup(func() { exec.Command(e.podman, "volume", "rm", "--force", volume).Run() })
	rw := []Volume{{Name: label, Path: "/vol/src"}}
	ro := []Volume{{Name: label, Path: "/vol/src", Mode: "ro"}}

	run := func(workdir string, vols []Volume, cmd string) string {
		t.Helper()
		cursor := e.cursor(t)
		id := e.newRun(t)
		e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", cmd}, Workdir: workdir, Volumes: vols})
		if ev, _ := e.waitEnd(t, cursor, id); ev.ExitCode == nil || *ev.ExitCode != 0 {
			t.Fatalf("the task in %s ended %+v", workdir, ev)
		}
		out := string(e.outputOf(t, id))
		e.stop(t, id)
		return out
	}
	run("/vol/src", rw, "mkdir -p ws/a && ln -s /etc link")
	for _, vols := range [][]Volume{rw, ro} {
		if got := run("/vol/src/ws/a", vols, "pwd"); got != "/vol/src/ws/a\n" {
			t.Fatalf("the task printed %q, want its working directory", got)
		}
	}
	mount := e.podmanOut(t, "volume", "inspect", "--format={{.Mountpoint}}", volume)
	before := listTree(t, e, mount)
	for _, c := range []struct {
		workdir string
		vols    []Volume
	}{{"/vol/src/gone", rw}, {"/vol/src/ws/gone/deeper", rw}, {"/vol/src/gone", ro}, {"/vol/src/link/ssl", rw}} {
		in, _ := json.Marshal(StartInput{ID: e.newRun(t), Image: testImage, Args: []string{"true"}, Workdir: c.workdir, Volumes: c.vols})
		w := call(t, e.h, "/"+WriteService+"/Start", string(in), nil)
		wantCode(t, w, service.InvalidArgument)
		if !strings.Contains(w.Body.String(), c.workdir) {
			t.Errorf("the refusal %s does not name %s", w.Body, c.workdir)
		}
	}
	if after := listTree(t, e, mount); !slices.Equal(before, after) {
		t.Fatalf("the volume held %q, and after the refused starts %q", before, after)
	}

	cursor := e.cursor(t)
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"true"}, Workdir: "/no/such/dir"})
	ev, _ := e.waitEnd(t, cursor, id)
	if ev.State != "failed" {
		t.Fatalf("a task in a missing directory of the root ended %+v", ev)
	}
	if out := string(e.errorUntil(t, id, func(got string) bool { return strings.Contains(got, `"/no/such/dir"`) })); !strings.Contains(out, `"/no/such/dir"`) {
		t.Fatalf("its standard error %q does not name the directory", out)
	}
	e.stop(t, id)
}

// listTree lists the paths below dir, as root of podman's user namespace
// reads them.
func listTree(t *testing.T, e *podmanEnv, dir string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, e.podman, "unshare", "find", dir, "-printf", "%P %u\n").Output()
	if err != nil {
		t.Fatalf("podman unshare find: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	slices.Sort(lines)
	return lines
}
