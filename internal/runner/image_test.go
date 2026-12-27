package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// The script of an image walks the paths that it gets, part by part in the
// image. It ends at the first part that is a link. It unmounts the image at its
// end.
func TestTheImageScriptRefusesEachLinkOnAPath(t *testing.T) {
	run, calls := scriptRunner(t, imageRoot(t, map[string]string{"/var/run": "../run", "/a/b/back": "../../var", "/newline": "a\n"}))
	for _, c := range []struct {
		paths []string
		want  string
	}{
		{[]string{"/srv/x/y", "/"}, "ok\x00"},
		{[]string{"/srv", "/a/b/back/run"}, "link\x00/a/b/back\x00../../var\x00"},
		{[]string{"/newline"}, "link\x00/newline\x00a\n\x00"},
		{[]string{"/var/run"}, "link\x00/var/run\x00../run\x00"},
	} {
		out, err := run(imageScript, nil, c.paths...)
		if err != nil || out != c.want {
			t.Errorf("with the paths %q the script printed %q, %v, want %q", c.paths, out, err, c.want)
		}
		asked, _ := os.ReadFile(calls)
		if want := "image mount -- localhost/i:1\nimage unmount -- localhost/i:1\n"; string(asked) != want {
			t.Errorf("the script asked podman\n%s", asked)
		}
	}
}

// A signal that ends the check unmounts the image, and a mount that failed is
// not unmounted: that would take away the mount of another check.
func TestTheImageScriptUnmountsAtASignal(t *testing.T) {
	run, calls := scriptRunner(t, imageRoot(t, nil))
	for _, sig := range []string{"HUP", "INT", "PIPE", "TERM"} {
		out, _ := run(imageScript, []string{"MOUNT_SIGNAL=" + sig}, "/srv")
		asked, _ := os.ReadFile(calls)
		if out != "" || !strings.HasSuffix(string(asked), "image unmount -- localhost/i:1\n") {
			t.Errorf("at SIG%s the script printed %q and asked podman\n%s", sig, out, asked)
		}
	}
	out, err := run(imageScript, []string{"MOUNT_FAILS=1"}, "/srv")
	if asked, _ := os.ReadFile(calls); err == nil || strings.Contains(string(asked), "unmount") {
		t.Errorf("a mount that failed: %q, %v, and the script asked podman\n%s", out, err, asked)
	}
}

// The script of the inspect gives what podman prints of the image, "missing"
// for an image that the host does not have, and nothing for one that podman
// holds and does not show.
func TestTheInspectScriptTellsAMissingImage(t *testing.T) {
	run, _ := scriptRunner(t, t.TempDir())
	for _, c := range []struct {
		env  []string
		want string
	}{
		{[]string{"INSPECT={}"}, "{}\n"},
		{[]string{"INSPECT_FAILS=1", "EXISTS=1"}, "missing\x00"},
		{[]string{"INSPECT_FAILS=1", "EXISTS=0"}, ""},
	} {
		if out, _ := run(inspectScript, c.env); out != c.want {
			t.Errorf("with %q the script printed %q, want %q", c.env, out, c.want)
		}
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
	for link, target := range links {
		at := filepath.Join(root, link)
		if err := errors.Join(os.MkdirAll(filepath.Dir(at), 0o755), os.Symlink(target, at)); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// scriptRunner returns a run of a script of an image with a stand-in of
// podman, whose image has the files of root, and the file that holds what the
// script asked the stand-in. The arguments of a run are those after the image.
func scriptRunner(t *testing.T, root string) (run func(script string, env []string, args ...string) (string, error), calls string) {
	t.Helper()
	tmp := t.TempDir()
	fake := filepath.Join(tmp, "podman")
	calls = filepath.Join(tmp, "calls")
	podman := `#!/bin/sh
echo "$*" >>` + calls + `
case "$1 $2" in
"image inspect") [ -z "$INSPECT_FAILS" ] || exit 125; printf '%s\n' "$INSPECT" ;;
"image mount")
	[ -z "$MOUNT_FAILS" ] || exit 125
	[ -z "$MOUNT_SIGNAL" ] || kill -s "$MOUNT_SIGNAL" $PPID
	echo ` + root + ` ;;
"image exists") exit "$EXISTS" ;;
esac
`
	if err := os.WriteFile(fake, []byte(podman), 0o755); err != nil {
		t.Fatal(err)
	}
	return func(script string, env []string, args ...string) (string, error) {
		t.Helper()
		os.Remove(calls)
		cmd := exec.Command("/bin/sh", append([]string{"-c", script, "sh", fake, "localhost/i:1"}, args...)...)
		cmd.Env = append(os.Environ(), env...)
		cmd.WaitDelay = 10 * time.Second
		out, err := cmd.Output()
		return string(out), err
	}, calls
}

// inspected is what the stand-in of podman prints of an image of one layer with
// the WORKDIR workdir.
func inspected(workdir string) string {
	w, _ := json.Marshal(workdir)
	return `{"Layers":1,"Workdir":` + string(w) + `}`
}

// startImage starts a task with the working directory own, of an image with the
// WORKDIR workdir and the links links. The answer to each ask of the image is
// that of the script itself. The volumes of the task are at /vol/NAME, for
// each NAME of ro, read-only, and of rw.
func startImage(t *testing.T, workdir, own string, links map[string]string, ro, rw []string) (*httptest.ResponseRecorder, *fakeManager) {
	t.Helper()
	h, f, _ := newRunner(t, "ef56")
	run, _ := scriptRunner(t, imageRoot(t, links))
	f.imageAnswer = func(argv []string) ([]byte, error) {
		// The arguments after podman's path and the image.
		// An environment holds no NUL, so the stand-in gets the JSON of it.
		out, err := run(argv[4], []string{"INSPECT=" + inspected(workdir)}, argv[8:]...)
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
	const src = "/host/volumes/sealab-vol-team-src/_data"
	f.dirs[src], f.dirs[src+"/ws"], f.links[src+"/link"] = true, true, true
	w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","workdir":"`+own+`","volumes":[`+strings.Join(vols, ",")+`]}`, nil)
	return w, f
}

// A link on the path of a mount or of the working directory is refused,
// wherever it leads, also below the path of a volume.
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
	for _, p := range append([]string{"/run/sealab", "/run/sealab/serve", "/vol", "/vol/src", "/vol/cache", "/var", "/etc"}, podmanMounts...) {
		cases = append(cases, test{name: "at " + p, links: links{p: "/srv"}, ro: []string{"src"}, rw: []string{"cache"}, link: p, to: "/srv"})
	}
	for _, n := range [][2]string{{"a", "z"}, {"z", "a"}} {
		x, y := "/vol/"+n[0], "/vol/"+n[1]
		cases = append(cases,
			test{name: x + " through a link below " + y, links: links{x: y + "/l", y + "/l": "/srv"}, ro: n[1:], rw: n[:1], link: x, to: y + "/l"},
			test{name: "a WORKDIR behind a link that " + x + " covers", links: links{x + "/w": y}, ro: n[:], workdir: x + "/w", link: x + "/w", to: y})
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

// The WORKDIR of an image that lies in a read-only volume or in the realm
// directory is a directory there before the start, as a task's own working
// directory in a volume is. A task with a working directory of its own does
// not have the image's, and one in a volume that the task writes may be
// missing.
func TestStartChecksTheWorkingDirectoryOfTheImage(t *testing.T) {
	// An ordinary image has links, and none on the path of a mount or of its
	// working directory.
	links := map[string]string{"/bin": "usr/bin", "/var/run": "../run", "/etc/mtab": "/proc/self/mounts", "/etc/passwd": "/nix/store/passwd", "/etc/group": "/nix/store/group"}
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
			w, f := startImage(t, c.workdir, c.own, links, []string{"src"}, []string{"gocache"})
			if c.starts {
				if w.Code != 200 {
					t.Fatalf("Start answered %d %s", w.Code, w.Body)
				}
				// The Runner states the task's own working directory to podman,
				// and never the image's: podman makes a missing WORKDIR only
				// when the image alone names it.
				var got, want []string
				for _, a := range f.started["sealab-realm-ef56.service"].Argv {
					if strings.HasPrefix(a, "--workdir") {
						got = append(got, a)
					}
				}
				if c.own != "" {
					want = []string{"--workdir=" + c.own}
				}
				if !slices.Equal(got, want) {
					t.Errorf("the command states %q, want %q", got, want)
				}
				return
			}
			wantCode(t, w, service.InvalidArgument)
			var e struct{ Message string }
			json.Unmarshal(w.Body.Bytes(), &e)
			if body := w.Body.String(); !strings.Contains(e.Message, c.workdir) || strings.Contains(body, "/host/") || strings.Contains(body, f.realms) {
				t.Errorf("the refusal %s does not name the task's paths alone", body)
			}
			if len(f.started) != 0 {
				t.Errorf("the Runner started %v", f.started)
			}
		})
	}
}

// The WORKDIR of an image is an absolute, clean path of at most MaxWorkdir bytes
// with no control character, else the task gives its own. No path of another
// form reaches the check of the links.
func TestStartRefusesAnImagesWorkingDirectoryOfAnotherForm(t *testing.T) {
	long := "/" + strings.Repeat("a", MaxWorkdir-1)
	for name, workdir := range map[string]string{
		"relative": "srv", "a slash at the end": "/srv/", "two slashes": "/a//b", "a dot": "/a/./b",
		"two dots": "/vol/src/missing/../made", "a NUL": "/vol/src/x\x00/../../srv", "a newline": "/srv/\n",
		"a delete": "/srv/\x7f", "too long": long + "a",
	} {
		t.Run(name, func(t *testing.T) {
			w, f := startImage(t, workdir, "", nil, []string{"src"}, nil)
			wantCode(t, w, service.InvalidArgument)
			if body := w.Body.String(); !strings.Contains(body, "--workdir") {
				t.Errorf("the refusal %s does not say to give --workdir", body)
			}
			if len(f.imageAsks) != 1 || len(f.started) != 0 {
				t.Errorf("the Runner asked %q and started %v", f.imageAsks, f.started)
			}
			if w, _ := startImage(t, workdir, "/srv", nil, []string{"src"}, nil); w.Code != 200 {
				t.Errorf("with the task's own, Start answered %d %s", w.Code, w.Body)
			}
		})
	}
	if w, _ := startImage(t, long, "", nil, nil, nil); w.Code != 200 {
		t.Errorf("with a WORKDIR of %d bytes, Start answered %d %s", len(long), w.Code, w.Body)
	}
}

// An image of no layer holds no file, and podman mounts none: the start gets a
// refusal that says so.
func TestStartRefusesAnImageOfNoLayer(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	f.imageAnswer = func([]string) ([]byte, error) { return []byte(`{"Layers":0,"Workdir":""}`), nil }
	w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev"}`, nil)
	wantCode(t, w, service.InvalidArgument)
	if body := w.Body.String(); !strings.Contains(body, "no layer") || len(f.imageAsks) != 1 || len(f.started) != 0 {
		t.Errorf("the refusal %s, the asks %q, the units %v", body, f.imageAsks, f.started)
	}
}

// A start with no realm directory, of an image whose WORKDIR lies there, gets
// invalid_argument. The message of a WORKDIR that the realm directory lacks does
// not say to make it there: no user can.
func TestStartNamesTheRealmDirectoryForAWorkingDirectoryBelowIt(t *testing.T) {
	w, f := startImage(t, "/run/sealab/x", "", nil, nil, nil)
	wantCode(t, w, service.InvalidArgument)
	if body := w.Body.String(); strings.Contains(body, "make it") || strings.Contains(body, "read-only") {
		t.Errorf("the refusal %s", body)
	}
	delete(f.dirs, filepath.Join(f.realms, "ef56"))
	if err := os.RemoveAll(filepath.Join(f.realms, "ef56")); err != nil {
		t.Fatal(err)
	}
	h, f2, _ := newRunner(t)
	f2.imageAnswer = func(argv []string) ([]byte, error) {
		if argv[4] == inspectScript {
			return []byte(inspected("/run/sealab/x")), nil
		}
		return []byte("ok\x00"), nil
	}
	w = call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev"}`, nil)
	wantCode(t, w, service.InvalidArgument)
}

// Each ask of an image runs in a unit that ends with its context, which has a
// bound in time and ends with the call. An ask that the end cuts short is no
// answer, also with all its output.
func TestAnAskOfAnImageEndsWithItsContext(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	var asks []context.Context
	f.imageContext = func(ctx context.Context) { asks = append(asks, ctx) }
	call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev"}`, &struct{}{})
	if len(asks) != 2 {
		t.Fatalf("%d asks read the image", len(asks))
	}
	for _, ctx := range asks {
		if d, ok := ctx.Deadline(); !ok || time.Until(d) > checkBound || ctx.Err() == nil {
			t.Errorf("the context of an ask: the deadline %v, %t, the end %v", d, ok, ctx.Err())
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := &Runner{Manager: f, Podman: "/usr/bin/podman", Output: t.TempDir()}
	if out, err := r.askImage(ctx, inspectScript, "localhost/client:dev"); err == nil {
		t.Errorf("an ask with an ended context answered %q", out)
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
		{"a failure with an answer", "ok\x00", errors.New("unit failed")},
		{"a short answer", "ok", nil},
		{"a short link", "link\x00/tmp\x00", nil},
		{"another answer", "\x00\x00", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, f, _ := newRunner(t, "ef56")
			f.asked = listed
			// The inspect answers, and then the check of the links does not.
			f.imageAnswer = func(argv []string) ([]byte, error) {
				if argv[4] == inspectScript {
					return []byte(inspected("")), nil
				}
				return []byte(c.out), c.err
			}
			w := call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev"}`, nil)
			wantCode(t, w, service.Internal)
			if len(f.started) != 0 {
				t.Errorf("the Runner started %v", f.started)
			}
		})
	}
}

// The asks of an image name the image, and each path of a mount of the task,
// with those that podman makes itself, and the working directory. No health
// check of the image runs.
func TestStartAsksOfTheImageAndRunsNoHealthCheck(t *testing.T) {
	h, f, _ := newRunner(t, "ef56")
	f.asked = listed
	call(t, h, "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","workdir":"/srv","volumes":[{"name":"team.src","path":"/vol/src"}]}`, &struct{}{})
	script := func(script string, args ...string) []string {
		return append([]string{"/usr/bin/podman", "unshare", "/bin/sh", "-c", script, "sh", "/usr/bin/podman", "localhost/client:dev"}, args...)
	}
	want := [][]string{script(inspectScript), script(imageScript, "/run/sealab", "/run/sealab/serve", "/vol/src",
		"/dev", "/dev/shm", "/dev/pts", "/dev/mqueue", "/proc", "/sys", "/tmp", "/var/tmp", "/run", "/run/secrets", "/run/.containerenv",
		"/etc/hosts", "/etc/hostname", "/etc/resolv.conf", "/srv")}
	if !reflect.DeepEqual(f.imageAsks, want) {
		t.Errorf("the Runner asked %q, want %q", f.imageAsks, want)
	}
	argv := f.started["sealab-realm-ef56.service"].Argv
	for _, o := range []string{"--no-healthcheck", "--systemd=false", "--passwd=false"} {
		if at := slices.Index(argv, o); at < 0 || at > slices.Index(argv, "--") {
			t.Errorf("command %q has no %s before the image", argv, o)
		}
	}
}

// The unit of a Read whose context has a deadline ends at it, also when the
// Runner is gone by then. A Read with no deadline has no bound.
func TestReadBoundsItsUnitByTheDeadline(t *testing.T) {
	bus, m := newWireBus(t)
	bounded, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for i, ctx := range []context.Context{bounded, context.Background()} {
		rc, err := m.Read(ctx, "sealab-x.service", []string{"/bin/true"})
		if err != nil {
			t.Fatal(err)
		}
		rc.Close()
		bus.mu.Lock()
		got, _ := prop(bus.calls[i].props, "RuntimeMaxUSec").(uint64)
		bus.mu.Unlock()
		if i == 0 && (got == 0 || got > uint64(time.Minute.Microseconds())) || i == 1 && got != 0 {
			t.Errorf("the call %d has the bound %d", i, got)
		}
	}
}
