package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// listedDirs is what podman volume ls --format=json prints for volumes made
// of directories of the host, as podman 5.7 prints it, and for one of
// podman's own: the Mountpoint of each is podman's.
const listedDirs = `[
  {"Name": "sealab-vol-keys", "Driver": "local", "Mountpoint": "/host/volumes/sealab-vol-keys/_data", "Labels": {"sealab.volume": "team.keys"}, "Options": {"device": "/srv/keys", "o": "bind", "type": "none"}},
  {"Name": "sealab-vol-models", "Driver": "local", "Mountpoint": "/host/volumes/sealab-vol-models/_data", "Labels": {"sealab.volume": "team.models"}, "Options": {"device": "/srv/models", "o": "bind,uid=0,gid=0", "type": "none"}},
  {"Name": "sealab-vol-mem", "Driver": "local", "Mountpoint": "/host/volumes/sealab-vol-mem/_data", "Labels": {"sealab.volume": "team.mem"}, "Options": {"device": "tmpfs", "type": "tmpfs"}},
  {"Name": "sealab-vol-src", "Driver": "local", "Mountpoint": "/host/volumes/sealab-vol-src/_data", "Labels": {"sealab.volume": "team.src"}},
  {"Name": "sealab-rvol-cd34-main-keys", "Driver": "local", "Mountpoint": "", "Labels": {"sealab.realm": "/ab12/cd34"}, "Options": {"device": "/srv/own", "o": "bind", "type": "none"}},
  {"Name": "sealab-rvol-cd34-memory", "Driver": "local", "Mountpoint": "/host/volumes/x/_data", "Labels": {"sealab.realm": "/ab12/cd34"}}
]`

const makeVolume, startTask = "/sealab.runner.Write/MakeVolume", "/sealab.runner.Write/Start"

// asksOf returns the asks of f whose words after podman's path start with
// words.
func asksOf(f *fakeManager, words ...string) [][]string {
	var out [][]string
	for _, a := range f.asks {
		if len(a) > len(words) && slices.Equal(a[1:1+len(words)], words) {
			out = append(out, a)
		}
	}
	return out
}

// MakeVolume with a directory makes a volume of podman of that directory,
// with the label of any volume that the host offers, once each element of the
// path is a directory. Without --uid=0 and --gid=0, podman gives an empty
// directory of the host to the user of the first task that mounts it.
func TestMakeVolumeOfADirectoryMakesAVolumeOfItsFiles(t *testing.T) {
	h, f, _ := newRunner(t)
	f.dirs = map[string]bool{"/": true, "/srv": true, "/srv/a.b_c-D9": true}
	call(t, h, makeVolume, `{"name":"team.keys","directory":"/srv/a.b_c-D9"}`, &struct{}{})
	want := [][]string{
		{"/usr/bin/podman", "volume", "ls", "--format=json", "--filter=label=sealab.volume"},
		{"/usr/bin/podman", "volume", "ls", "--format=json", "--filter=label=sealab.realm"},
		{"/usr/bin/podman", "unshare", "stat", "--format=%F %n", "--", "/", "/srv", "/srv/a.b_c-D9"},
		{"/usr/bin/podman", "volume", "create", "--label=sealab.volume=team.keys", "--uid=0", "--gid=0", "--opt=type=none", "--opt=o=bind", "--opt=device=/srv/a.b_c-D9", "sealab-vol-team-keys"},
	}
	if !reflect.DeepEqual(listsInOrder(f.asks), want) {
		t.Fatalf("the Runner asked\n %q\nwant %q", f.asks, want)
	}
}

// In the root's scope, MakeVolume with a realm makes a volume of a directory
// that the realm owns: it has the label of an owned volume alone, so that the
// host does not offer it. In a realm's scope, a realm is refused, and so is one
// that is no path of a realm or the root.
func TestMakeVolumeOfADirectoryForARealmMakesAnOwnedVolume(t *testing.T) {
	h, f, _ := newRunner(t)
	f.dirs = map[string]bool{"/": true, "/srv": true}
	call(t, h, makeVolume, `{"name":"team.keys","realm":"/ab12/cd34","directory":"/srv"}`, &struct{}{})
	want := [][]string{{"/usr/bin/podman", "volume", "create", "--label=sealab.realm=/ab12/cd34", "--uid=0", "--gid=0", "--opt=type=none", "--opt=o=bind", "--opt=device=/srv", "sealab-rvol-cd34-team-keys"}}
	if got := asksOf(f, "volume", "create"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the Runner asked\n %q\nwant %q", got, want)
	}
	f.asks = nil
	wantCode(t, call(t, h, makeVolume, `{"name":"k","realm":"/ab12","directory":"/gone"}`, nil), service.InvalidArgument)
	for _, realm := range []string{"/", "ab12", "/../x"} {
		wantCode(t, call(t, h, makeVolume, `{"name":"k","realm":"`+realm+`","directory":"/srv"}`, nil), service.InvalidArgument)
	}
	for _, body := range []string{`{"name":"k","realm":"/ab12"}`, `{"name":"k","realm":"/ab12/cd34","directory":"/srv"}`} {
		wantCode(t, callAs(t, h, "/ab12", makeVolume, body, nil), service.InvalidArgument)
	}
	if got := asksOf(f, "volume", "create"); got != nil {
		t.Fatalf("the Runner asked %q", got)
	}
}

// Only the root's scope takes a directory: a caller in the scope of a realm
// at any depth makes nothing, whatever the Linker let through, and podman is
// asked nothing. The path is one that the root's scope takes.
func TestMakeVolumeOfADirectoryInTheScopeOfARealmIsRefused(t *testing.T) {
	h, f, _ := newRunner(t)
	f.dirs = map[string]bool{"/": true, "/srv": true}
	for _, scope := range []string{"/ab12", "/ab12/cd34"} {
		for _, dir := range []string{"/srv", ""} {
			w := callAs(t, h, scope, makeVolume, `{"name":"keys","directory":"`+dir+`"}`, nil)
			wantCode(t, w, service.InvalidArgument)
			if !strings.Contains(w.Body.String(), "only the host") {
				t.Errorf("the refusal %s does not say who gives a directory", w.Body)
			}
		}
	}
	if len(f.asks) != 0 {
		t.Fatalf("the Runner asked %q", f.asks)
	}
	// RemoveVolume takes no directory.
	wantCode(t, call(t, h, "/sealab.runner.Write/RemoveVolume", `{"name":"keys","directory":"/srv"}`, nil), service.InvalidArgument)
}

// A directory is an absolute path in its one spelling, of characters that
// change the meaning of no option, and it is there with no link on its path.
// Each refusal says what is wrong, and nothing is made. A path of a wrong form
// asks podman nothing.
func TestMakeVolumeRefusesAPathThatIsNoDirectoryAndSaysWhy(t *testing.T) {
	h, f, _ := newRunner(t)
	f.dirs = map[string]bool{"/": true, "/srv": true, "/srv/link/x": true}
	f.links = map[string]bool{"/srv/link": true, "/srv/end": true}
	for _, c := range []struct {
		dir, says string
		asks      bool
	}{
		{"", "not absolute", false},
		{"srv", "not absolute", false},
		{"/", "whole host", false},
		{"/srv/", "double or a trailing slash", false},
		{"//srv", "double or a trailing slash", false},
		{"/srv//x", "double or a trailing slash", false},
		{"/srv/.", `the element \".\"`, false},
		{"/srv/../srv", `the element \"..\"`, false},
		{"/srv/a,b", `the element \"a,b\"`, false},
		{"/srv/a:b", `the element \"a:b\"`, false},
		{"/srv/a=b", `the element \"a=b\"`, false},
		{"/srv/a b", `the element \"a b\"`, false},
		{"/srv/é", `the element \"é\"`, false},
		{`/srv/a\nb`, "the element", false},
		{"/" + strings.Repeat("a", MaxWorkdir), "1024 bytes", false},
		{"/gone/x", "/gone is not there", true},
		{"/srv/gone", "/srv/gone is not there", true},
		{"/srv/end", "/srv/end is a symbolic link", true},
		{"/srv/link/x", "/srv/link is a symbolic link", true},
	} {
		f.asks = nil
		w := call(t, h, makeVolume, `{"name":"team.keys","directory":"`+c.dir+`"}`, nil)
		wantCode(t, w, service.InvalidArgument)
		if !strings.Contains(w.Body.String(), c.says) {
			t.Errorf("the refusal of %q is %s, and does not say %q", c.dir, w.Body, c.says)
		}
		if asked := len(asksOf(f, "unshare")) > 0; asked != c.asks {
			t.Errorf("for %q the Runner asked %q", c.dir, f.asks)
		}
		if made := asksOf(f, "volume", "create"); made != nil {
			t.Errorf("for %q the Runner asked %q", c.dir, made)
		}
	}
	// No answer of podman is no fault of the path.
	f.dirs, f.links = map[string]bool{}, map[string]bool{}
	wantCode(t, call(t, h, makeVolume, `{"name":"team.keys","directory":"/srv"}`, nil), service.Internal)
}

// Volumes gives the directory of each volume that is made of one, one that a
// realm owns included, and not podman's own directory of any. It lists no
// volume that a realm owns.
func TestVolumesGivesTheDirectoryOfAVolumeOfTheHosts(t *testing.T) {
	h, f, _ := newRunner(t)
	f.asked = listedDirs
	var out struct {
		Volumes     []string
		Directories map[string]string
	}
	call(t, h, "/sealab.runner.Read/Volumes", `{}`, &out)
	if want := []string{"team.keys", "team.mem", "team.models", "team.src"}; !slices.Equal(out.Volumes, want) {
		t.Fatalf("Volumes gives %q, want %q", out.Volumes, want)
	}
	if want := map[string]string{"team.keys": "/srv/keys", "team.models": "/srv/models", "/ab12/cd34/main.keys": "/srv/own"}; !reflect.DeepEqual(out.Directories, want) {
		t.Fatalf("Volumes gives the directories %q, want %q", out.Directories, want)
	}
}

// startOf is a Start of the task ef56 with the volumes of the JSON list vols
// and the working directory workdir.
func startOf(workdir, vols string) string {
	return `{"id":"ef56","image":"localhost/client:dev","workdir":"` + workdir + `","volumes":[` + vols + `]}`
}

// A start asks podman once whether the directories of its volumes are there,
// whatever their count, and mounts a whole one as any other volume. A start
// with no such volume asks nothing more.
func TestAStartAsksOnceForTheDirectoriesOfItsVolumes(t *testing.T) {
	for _, c := range []struct {
		vols string
		want [][]string
	}{
		{`{"name":"team.src","path":"/vol/src"},{"name":"team.mem","path":"/vol/mem"}`, nil},
		{`{"name":"team.keys","path":"/vol/keys","mode":"ro"},{"name":"team.src","path":"/vol/src"},{"name":"team.models","path":"/vol/models"}`,
			[][]string{{"/usr/bin/podman", "unshare", "stat", "--format=%F %n", "--", "/", "/srv", "/srv/keys", "/srv", "/srv/models"}}},
	} {
		h, f, _ := newRunner(t, "ef56")
		f.asked = listedDirs
		f.dirs = map[string]bool{"/": true, "/srv": true, "/srv/keys": true, "/srv/models": true}
		call(t, h, startTask, startOf("", c.vols), &struct{}{})
		if got := asksOf(f, "unshare"); !reflect.DeepEqual(got, c.want) {
			t.Errorf("the Runner asked %q, want %q", got, c.want)
		}
		if argv := f.started["sealab-realm-ef56.service"].Argv; c.want != nil && !slices.Contains(argv, "--volume=sealab-vol-keys:/vol/keys:ro,nocopy") {
			t.Errorf("command %q", argv)
		}
	}
}

// A start whose volume lost its directory, or has a link on the path of it,
// which podman would follow, answers unavailable and starts no task, also for
// a part and for a working directory. The answer names the task's path of that
// volume and both causes, and nothing of the host.
func TestAStartOfAVolumeWhoseDirectoryIsGoneAnswersUnavailable(t *testing.T) {
	models := `{"name":"team.models","path":"/vol/models"},`
	for name, c := range map[string]struct{ body string }{
		"whole":               {startOf("", models+`{"name":"team.keys","path":"/vol/k"}`)},
		"a part":              {startOf("", models+`{"name":"team.keys","path":"/vol/k","part":"a"}`)},
		"a working directory": {startOf("/vol/k/a", models+`{"name":"team.keys","path":"/vol/k"}`)},
	} {
		for _, link := range []string{"", "/srv/keys"} {
			h, f, _ := newRunner(t, "ef56")
			f.asked = listedDirs
			f.dirs = map[string]bool{"/": true, "/srv": true, "/srv/models": true, "/srv/keys/a": true}
			f.links = map[string]bool{link: true}
			w := call(t, h, startTask, c.body, nil)
			wantCode(t, w, service.Unavailable)
			if b := w.Body.String(); !strings.Contains(b, "the host's directory of the volume at /vol/k is not there, has a link on its path, or is out of reach of the user of the Runner") || strings.Contains(b, "/vol/models") || strings.Contains(b, "srv") || strings.Contains(b, "team") || strings.Contains(b, "sealab-vol") {
				t.Errorf("%s: the refusal %s does not name the task's path alone, with both causes", name, b)
			}
			if len(f.started) != 0 {
				t.Errorf("%s: the Runner started %v", name, f.started)
			}
		}
	}
	// No answer of podman is no answer, and names nothing of the host.
	h, f, _ := newRunner(t, "ef56")
	f.asked = listedDirs
	w := call(t, h, startTask, startOf("", `{"name":"team.keys","path":"/vol/k"}`), nil)
	wantCode(t, w, service.Internal)
	if strings.Contains(w.Body.String(), "srv") || len(f.started) != 0 {
		t.Errorf("the answer is %s, and the Runner started %v", w.Body, f.started)
	}
}

// A part of a volume of a directory, and a working directory in one, are below
// that directory: podman's own directory of the volume is empty while nothing
// mounts it. A part with a link on its path is refused as in any volume.
func TestAPartAndAWorkingDirectoryAreBelowTheDirectoryOfTheVolume(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	f.asked = listedDirs
	f.dirs = map[string]bool{"/": true, "/srv": true, "/srv/keys": true, "/srv/keys/a": true, "/srv/keys/a/w": true, "/srv/keys/link/x": true}
	f.links = map[string]bool{"/srv/keys/link": true}
	part := `{"name":"team.keys","path":"/vol/k","part":"a","mode":"ro"}`
	call(t, h, startTask, startOf("/vol/k/w", part+`,{"name":"team.keys","path":"/vol/whole"}`), &struct{}{})
	want := []string{"1", "/srv/keys/a", "dst=/vol/k,nosuid,nodev,ro"}
	if argv := f.started["sealab-realm-ef56.service"].Argv; len(argv) < 15 || !slices.Equal(argv[12:15], want) {
		t.Fatalf("command %q, want the part %q", argv, want)
	}
	workdir := []string{"/srv/keys/a", "/srv/keys/a/w"}
	if !slices.ContainsFunc(f.asks, func(argv []string) bool { return len(argv) > 5 && slices.Equal(argv[5:], workdir) }) {
		t.Fatalf("the Runner asked %q, none of them for the working directory", f.asks)
	}

	h, f2, _ := newRunner(t, "ef56")
	f2.asked, f2.dirs, f2.links = f.asked, f.dirs, f.links
	call(t, h, startTask, startOf("/vol/whole/a", `{"name":"team.keys","path":"/vol/whole"}`), &struct{}{})
	h, f3, _ := newRunner(t, "ef56")
	f3.asked, f3.dirs, f3.links = f.asked, f.dirs, f.links
	w := call(t, h, startTask, startOf("", `{"name":"team.keys","path":"/vol/k","part":"link/x"}`), nil)
	wantCode(t, w, service.InvalidArgument)
	if strings.Contains(w.Body.String(), "srv") || len(f3.started) != 0 {
		t.Errorf("the answer is %s, and the Runner started %v", w.Body, f3.started)
	}
}

// With real podman: a realm owns a volume of a directory of the host. A task of
// the realm mounts it by its source, and the removal of the owner removes the
// volume and leaves every file.
func TestAnOwnedVolumeOfADirectoryLeavesItsFilesAtItsRemoval(t *testing.T) {
	if !unshared(t) {
		return
	}
	e := testPodman(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	owner, id := e.newRun(t), e.newRun(t)
	call(t, e.h, "/"+WriteService+"/Make", `{"id":"`+owner+`"}`, &struct{}{})
	call(t, e.h, makeVolume, `{"name":"keys","realm":"/`+owner+`","directory":"`+dir+`"}`, &struct{}{})
	remove := func(out any) {
		callAs(t, e.h, "/"+owner, "/"+WriteService+"/RemoveVolume", `{"name":"keys"}`, out)
	}
	t.Cleanup(func() { remove(nil) })
	cursor := e.cursor(t)
	e.startIn(t, "/"+owner, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", "cat /vol/k/f; echo new > /vol/k/new"},
		Volumes: []Volume{{Name: "keys", Realm: owner, Path: "/vol/k"}}})
	ev, _ := e.waitEnd(t, cursor, id)
	if out := string(e.outputOf(t, id)); ev.ExitCode == nil || *ev.ExitCode != 0 || out != "kept\n" {
		t.Fatalf("the task ended %+v and read %q", ev, out)
	}
	e.stop(t, owner)
	if exec.Command(e.podman, "volume", "exists", "sealab-rvol-"+owner+"-keys").Run() == nil {
		t.Fatal("podman has the volume after the removal")
	}
	for f, want := range map[string]string{"f": "kept\n", "new": "new\n"} {
		if b, err := os.ReadFile(filepath.Join(dir, f)); err != nil || string(b) != want {
			t.Fatalf("after the removal %s holds %q, %v", f, b, err)
		}
	}
}

// With real podman: MakeVolume offers a directory of the host. A task reads
// its files, whole and as a part, a write lands in the directory, a first
// mount by another user leaves an empty directory with its owner, and
// RemoveVolume leaves every file. A directory that is gone starts no task.
func TestAVolumeOfADirectoryHasItsFilesAndItsRemovalLeavesThem(t *testing.T) {
	if !unshared(t) {
		return
	}
	e := testPodman(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"full/ws", "empty"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"full/f", "full/ws/f"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte(f+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	offer := func(sub string) string {
		label := "sealabtest" + strings.ToLower(filepath.Base(e.newRun(t)))
		call(t, e.h, makeVolume, `{"name":"`+label+`","directory":"`+filepath.Join(dir, sub)+`"}`, &struct{}{})
		t.Cleanup(func() { call(t, e.h, "/sealab.runner.Write/RemoveVolume", `{"name":"`+label+`"}`, nil) })
		return label
	}
	full := offer("full")
	ev, out := e.runForOutput(t, StartInput{Image: testImage, Args: []string{"sh", "-c", "cat /vol/k/f /vol/p/f; echo new > /vol/k/new; ! touch /vol/p/x"},
		Volumes: []Volume{{Name: full, Path: "/vol/k"}, {Name: full, Path: "/vol/p", Part: "ws", Mode: "ro"}}})
	if ev.ExitCode == nil || *ev.ExitCode != 0 || out != "full/f\nfull/ws/f\n" {
		t.Fatalf("the task ended %+v and read %q", ev, out)
	}
	if exec.Command(e.podman, "image", "exists", nonRootImage).Run() == nil {
		empty := offer("empty")
		ev, _ := e.runForOutput(t, StartInput{Image: nonRootImage, Args: []string{"true"}, Volumes: []Volume{{Name: empty, Path: "/vol/k", Mode: "ro"}}})
		if ev.ExitCode == nil || *ev.ExitCode != 0 {
			t.Fatalf("the task that mounts the empty directory ended %+v", ev)
		}
		if err := os.WriteFile(filepath.Join(dir, "empty/mine"), nil, 0o644); err != nil {
			t.Fatalf("the first mount changed the owner of the directory: %v", err)
		}
	}
	call(t, e.h, "/sealab.runner.Write/RemoveVolume", `{"name":"`+full+`"}`, &struct{}{})
	for f, want := range map[string]string{"full/f": "full/f\n", "full/new": "new\n"} {
		if b, err := os.ReadFile(filepath.Join(dir, f)); err != nil || string(b) != want {
			t.Fatalf("after the removal %s holds %q, %v", f, b, err)
		}
	}
	gone := offer("full")
	if err := os.Rename(filepath.Join(dir, "full"), filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	wantCode(t, call(t, e.h, startTask, `{"id":"`+e.newRun(t)+`","image":"`+testImage+`","volumes":[{"name":"`+gone+`","path":"/vol/k"}]}`, nil), service.Unavailable)
}
