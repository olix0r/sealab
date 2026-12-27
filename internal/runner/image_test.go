package runner

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// The script of an image walks the paths that it gets, and then the working
// directory, the task's own or else the image's, part by part in the image. It
// ends at the first part that is a link. With no link it gives the working
// directory in its clean form. It unmounts the image at its end. An image that
// the host does not have gives "missing", and one that podman holds and does not
// show is a failure.
func TestTheImageScriptRefusesEachLinkOnAPath(t *testing.T) {
	run, calls := scriptRunner(t, imageRoot(t, map[string]string{"/var/run": "../run", "/a/b/back": "../../var", "/newline": "a\n"}))
	for _, c := range []struct {
		image, own, path, want string
	}{
		{"/srv/./x//y/", "", "/srv/gone", "ok\x00/srv/x/y\x00"},
		{"rel/../d", "", "/", "ok\x00/d\x00"},
		{"/", "", "/srv", "ok\x00\x00"},
		{"/srv/i", "/srv/own", "/srv", "ok\x00/srv/own\x00"},
		{"", "", "/a/b/back/run", "link\x00/a/b/back\x00../../var\x00"},
		{"", "", "/newline", "link\x00/newline\x00a\n\x00"},
		// A ".." does not take away the link before it.
		{"/var/run/../x", "", "/srv", "link\x00/var/run\x00../run\x00"},
	} {
		out, err := run([]string{"WORKDIR=" + c.image}, c.own, c.path)
		if err != nil || out != c.want {
			t.Errorf("with the WORKDIR %q, the task's %q and the path %q the script printed %q, %v, want %q", c.image, c.own, c.path, out, err, c.want)
		}
		asked, _ := os.ReadFile(calls)
		if want := "image inspect --format {{.Config.WorkingDir}} -- localhost/i:1\nimage mount -- localhost/i:1\nimage unmount -- localhost/i:1\n"; string(asked) != want {
			t.Errorf("the script asked podman\n%s", asked)
		}
	}
	if out, err := run([]string{"INSPECT_FAILS=1", "EXISTS=1"}, "", "/a"); err != nil || out != "missing\x00" {
		t.Errorf("an image that is not there: %q, %v", out, err)
	}
	if out, err := run([]string{"INSPECT_FAILS=1", "EXISTS=0"}, "", "/a"); err == nil {
		t.Errorf("an image that podman does not show: %q and no failure", out)
	}
}

// imageRoot returns a directory with the files of an image that has the
// directories of its links, and each link of links, by its path.
func imageRoot(t *testing.T, links map[string]string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "srv"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A directory that a link lies in may not be a link of a shorter path, so
	// the links are made after all directories.
	for link := range links {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(link)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range links {
		if err := os.Symlink(target, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// scriptRunner returns a run of imageScript with a stand-in of podman, whose
// image has the files of root, and the file that holds what the script asked
// the stand-in. The arguments of a run are those after the image: the task's
// working directory and the paths.
func scriptRunner(t *testing.T, root string) (run func(env []string, args ...string) (string, error), calls string) {
	t.Helper()
	tmp := t.TempDir()
	fake := filepath.Join(tmp, "podman")
	calls = filepath.Join(tmp, "calls")
	script := `#!/bin/sh
echo "$*" >>` + calls + `
case "$1 $2" in
"image inspect") [ -z "$INSPECT_FAILS" ] || exit 125; printf '%s\n' "$WORKDIR" ;;
"image mount") echo ` + root + ` ;;
"image exists") exit "$EXISTS" ;;
esac
`
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return func(env []string, args ...string) (string, error) {
		t.Helper()
		os.Remove(calls)
		cmd := exec.Command("/bin/sh", append([]string{"-c", imageScript, "sh", fake, "localhost/i:1"}, args...)...)
		cmd.Env = append(os.Environ(), env...)
		cmd.WaitDelay = 10 * time.Second
		out, err := cmd.Output()
		return string(out), err
	}, calls
}

// startImage starts a task with the working directory own, of an image with the
// WORKDIR workdir and the links links. The answer to the ask of the image is
// that of imageScript itself. The volumes of the task are at /vol/NAME, for
// each NAME of ro, read-only, and of rw.
func startImage(t *testing.T, workdir, own string, links map[string]string, ro, rw []string) (*httptest.ResponseRecorder, *fakeManager) {
	t.Helper()
	h, f, _ := newRunner(t, "ef56")
	run, _ := scriptRunner(t, imageRoot(t, links))
	f.imageAnswer = func(argv []string) ([]byte, error) {
		// The arguments after podman's path and the image.
		out, err := run([]string{"WORKDIR=" + workdir}, argv[8:]...)
		return []byte(out), err
	}
	var vols, listed []string
	for mode, names := range map[string][]string{"ro": ro, "rw": rw} {
		for _, n := range names {
			listed = append(listed, `{"Name":"sealab-vol-team-`+n+`","Mountpoint":"/host/volumes/sealab-vol-team-`+n+`/_data","Labels":{"`+VolumeLabel+`":"team.`+n+`"}}`)
			vols = append(vols, `{"name":"team.`+n+`","path":"/vol/`+n+`","mode":"`+mode+`"}`)
		}
	}
	slices.Sort(vols)
	f.asked = "[" + strings.Join(listed, ",") + "]"
	f.dirs[filepath.Join(f.realms, "ef56")] = true
	w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","workdir":"`+own+`","volumes":[`+strings.Join(vols, ",")+`]}`, nil)
	return w, f
}

// No part of the path of a mount of the task, or of one of podman, or of the
// working directory is a link in the image, wherever the link leads: the runtime
// follows it and makes what it mounts on, or the WORKDIR, also on the host. A
// chain of links is refused in each order of the volumes' names, and a link
// below the path of a volume is refused too.
func TestStartRefusesAnImageWithALinkOnAPathOfTheTask(t *testing.T) {
	type links = map[string]string
	type test struct {
		name     string
		links    links
		ro, rw   []string
		workdir  string
		own      string
		link, to string
	}
	var cases []test
	for _, p := range []string{
		"/run", "/run/sealab", "/run/sealab/serve", "/run/secrets", "/run/.containerenv", "/vol", "/vol/src", "/vol/cache",
		"/dev", "/dev/shm", "/dev/pts", "/dev/mqueue", "/proc", "/sys", "/tmp", "/var", "/var/tmp",
		"/etc", "/etc/hosts", "/etc/hostname", "/etc/resolv.conf", "/etc/passwd", "/etc/group",
	} {
		cases = append(cases, test{name: "at " + p, links: links{p: "/srv"}, ro: []string{"src"}, rw: []string{"cache"}, link: p, to: "/srv"})
	}
	for _, p := range []string{"/run", "/dev", "/var/tmp"} {
		cases = append(cases, test{name: p + " into a read-only volume", links: links{p: "/vol/src"}, ro: []string{"src"}, link: p, to: "/vol/src"})
	}
	for _, n := range [][3]string{{"a", "m", "z"}, {"z", "m", "a"}} {
		x, m, y := "/vol/"+n[0], "/vol/"+n[1], "/vol/"+n[2]
		cases = append(cases,
			test{name: x + " through a link below " + y, links: links{x: y + "/l", y + "/l": "/srv"}, ro: n[2:], rw: n[:1], link: x, to: y + "/l"},
			// The volume at y does not yet cover its link when podman
			// mounts at an earlier name.
			test{name: x + " through " + y + " into the realm directory", links: links{x: y + "/l", y + "/l": "/run/sealab/x"}, rw: []string{n[0], n[2]}, link: x, to: y + "/l"},
			test{name: m + " through " + y + " into " + x, links: links{m: y + "/l", y + "/l": x + "/made"}, ro: n[:1], rw: n[1:], link: m, to: y + "/l"},
			test{name: "a WORKDIR behind a link that " + x + " covers", links: links{x + "/w": y}, ro: []string{n[0], n[2]}, workdir: x + "/w", link: x + "/w", to: y})
	}
	cases = append(cases,
		test{name: "a WORKDIR into a volume", links: links{"/data": "/vol/src"}, ro: []string{"src"}, workdir: "/data/x", link: "/data", to: "/vol/src"},
		test{name: "a WORKDIR within the image", links: links{"/var/run": "/run"}, workdir: "/var/run", link: "/var/run", to: "/run"},
		test{name: "the task's own", links: links{"/data": "/vol/src"}, ro: []string{"src"}, own: "/data/x", link: "/data", to: "/vol/src"})
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w, f := startImage(t, c.workdir, c.own, c.links, c.ro, c.rw)
			wantCode(t, w, service.InvalidArgument)
			var e struct{ Message string }
			json.Unmarshal(w.Body.Bytes(), &e)
			if !strings.Contains(e.Message, strconv.Quote(c.link)+", which leads to "+strconv.Quote(c.to)) || strings.Contains(e.Message, "/host/") || strings.Contains(e.Message, "team") {
				t.Errorf("the refusal %q does not name the link %s to %s", e.Message, c.link, c.to)
			}
			if len(f.started) != 0 {
				t.Errorf("the Runner started %v", f.started)
			}
		})
	}
}

// An ordinary image has links, and none on the path of a mount or of its
// working directory. It starts.
func TestStartStartsAnOrdinaryImage(t *testing.T) {
	links := map[string]string{"/bin": "usr/bin", "/var/run": "../run", "/etc/mtab": "/proc/self/mounts"}
	for _, workdir := range []string{"", "/srv", "/made/by/podman", "/vol/src"} {
		w, f := startImage(t, workdir, "", links, []string{"src"}, []string{"cache"})
		if w.Code != 200 || len(f.started) != 1 {
			t.Errorf("with the WORKDIR %q Start answered %d %s", workdir, w.Code, w.Body)
		}
	}
}

// The WORKDIR of an image that lies in a read-only volume or in the realm
// directory is a directory there before the start, as a task's own working
// directory in a volume is. A task with a working directory of its own does
// not have the image's, and one in a volume that the task writes may be
// missing.
func TestStartChecksTheWorkingDirectoryOfTheImage(t *testing.T) {
	vols := `"volumes":[{"name":"team.src","path":"/vol/src","mode":"ro"},{"name":"team.cache","path":"/vol/gocache"}]`
	for _, c := range []struct {
		name, workdir, own string
		starts             bool
	}{
		{"missing in a read-only volume", "/vol/src/gone", "", false},
		{"a link in a read-only volume", "/vol/src/link", "", false},
		{"a directory of a read-only volume", "/vol/src/ws", "", true},
		{"the path of a read-only volume", "/vol/src", "", true},
		{"missing in the realm directory", "/run/sealab/x", "", false},
		{"missing in a volume that the task writes", "/vol/gocache/gone", "", true},
		{"missing on the root", "/srv/gone", "", true},
		{"replaced by the task's own", "/vol/src/gone", "/work", true},
		{"none", "", "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, f, _ := newRunner(t, "ef56")
			f.asked = listed
			f.imageWorkdir = c.workdir
			const src = "/host/volumes/sealab-vol-src/_data"
			f.dirs[src], f.dirs[src+"/ws"], f.links[src+"/link"] = true, true, true
			f.dirs[filepath.Join(f.realms, "ef56")] = true
			w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","workdir":"`+c.own+`",`+vols+`}`, nil)
			if c.starts {
				if w.Code != 200 {
					t.Fatalf("Start answered %d %s", w.Code, w.Body)
				}
				return
			}
			wantCode(t, w, service.InvalidArgument)
			if body := w.Body.String(); !strings.Contains(body, c.workdir) || strings.Contains(body, "/host/") || strings.Contains(body, f.realms) {
				t.Errorf("the refusal %s does not name the task's paths alone", body)
			}
			if len(f.started) != 0 {
				t.Errorf("the Runner started %v", f.started)
			}
		})
	}
}

// A start whose ask of the image fails, or gets an answer of another form, gets
// internal and starts no task: nothing says what the image holds.
func TestStartStartsNoTaskWhenPodmanDoesNotAnswerWhatTheImageHolds(t *testing.T) {
	for _, c := range []struct {
		name string
		out  string
		err  error
	}{
		{"a failure", "", errors.New("unit failed")},
		{"a failure with an answer", "ok\x00\x00", errors.New("unit failed")},
		{"no answer", "", nil},
		{"a short answer", "ok\x00", nil},
		{"a short link", "link\x00/tmp\x00", nil},
		{"another answer", "\x00\x00", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, f, _ := newRunner(t, "ef56")
			f.asked = listed
			f.imageAnswer = func([]string) ([]byte, error) { return []byte(c.out), c.err }
			w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev"}`, nil)
			wantCode(t, w, service.Internal)
			if len(f.started) != 0 {
				t.Errorf("the Runner started %v", f.started)
			}
		})
	}
}

// The ask of an image names the image, the task's working directory and each
// mount of the task, with those that podman makes itself. No health check of
// the image runs.
func TestStartAsksOfTheImageAndRunsNoHealthCheck(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	f.asked = listed
	call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","workdir":"/srv","volumes":[{"name":"team.src","path":"/vol/src"}]}`, &struct{}{})
	want := []string{"/usr/bin/podman", "unshare", "/bin/sh", "-c", imageScript, "sh", "/usr/bin/podman", "localhost/client:dev",
		"/srv", "/run/sealab", "/run/sealab/serve", "/vol/src",
		"/dev", "/dev/shm", "/dev/pts", "/dev/mqueue", "/proc", "/sys", "/tmp", "/var/tmp", "/run", "/run/secrets", "/run/.containerenv",
		"/etc/hosts", "/etc/hostname", "/etc/resolv.conf", "/etc/passwd", "/etc/group"}
	if len(f.imageAsks) != 1 || !slices.Equal(f.imageAsks[0], want) {
		t.Errorf("the Runner asked %q, want %q", f.imageAsks, want)
	}
	argv := f.started["sealab-realm-ef56.service"].Argv
	if at := slices.Index(argv, "--no-healthcheck"); at < 0 || at > slices.Index(argv, "--") {
		t.Errorf("command %q has no --no-healthcheck before the image", argv)
	}
}
