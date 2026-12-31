package runner

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

const testRunsc = "/usr/bin/runsc"

// sandboxRunner returns a Runner with a path for runsc and its stand-in for
// systemd. Its realms directory holds the realm directory cd34, with serve.
func sandboxRunner(t *testing.T) (*Runner, *fakeManager) {
	t.Helper()
	f := newFake()
	realms := t.TempDir()
	if err := os.MkdirAll(filepath.Join(realms, "cd34", serveDir), 0o700); err != nil {
		t.Fatal(err)
	}
	f.realms = realms
	return &Runner{PodmanSocket: f.service(t), Manager: f, Podman: "/usr/bin/podman", SealabTether: "/opt/sealab-tether", Runsc: testRunsc, Realms: realms, Output: t.TempDir()}, f
}

// startUnder starts the task cd34 of r with the members of body, and returns the
// answer and the command of its unit.
func startUnder(t *testing.T, r *Runner, f *fakeManager, members string) (service.Error, []string) {
	t.Helper()
	w := call(t, service.Handler(r.Services()...), "/"+WriteService+"/Start", `{"id":"cd34","image":"localhost/i"`+members+`}`, nil)
	var e service.Error
	if w.Code != 200 {
		json.Unmarshal(w.Body.Bytes(), &e)
	}
	return e, f.started["sealab-realm-cd34.service"].Argv
}

// A start under sandbox runs podman in the script of the sandbox, which gets
// the options of the runtime in one word: the path of runsc, ignore-cgroups
// and host-uds. A task that serves or listens has host-uds=all. A task with
// neither tethers nor a network word has network=none too, and no other task
// has a flag network=.
func TestAStartUnderSandboxGivesPodmanRunscAndItsFlags(t *testing.T) {
	const plain = "--runtime=" + testRunsc + " --runtime-flag=ignore-cgroups --runtime-flag=host-uds=open"
	const all = "--runtime=" + testRunsc + " --runtime-flag=ignore-cgroups --runtime-flag=host-uds=all"
	const none = " --runtime-flag=network=none"
	for name, c := range map[string]struct {
		members string
		script  string
		runtime string
	}{
		"plain":                {``, sandboxScript, plain + none},
		"serve":                {`,"serve":true`, sandboxScript, all + none},
		"listen":               {`,"listen":true`, sandboxListenScript, all + none},
		"tethers":              {`,"tethers":["out tls to api.example.com:443"]`, sandboxScript, plain},
		"a network":            {`,"network":"pasta"`, sandboxScript, plain},
		"listen and a network": {`,"listen":true,"network":"pasta"`, sandboxListenScript, all},
	} {
		t.Run(name, func(t *testing.T) {
			r, f := sandboxRunner(t)
			e, argv := startUnder(t, r, f, `,"sandbox":true`+c.members)
			if e.Code != "" {
				t.Fatalf("Start answered %+v", e)
			}
			head := []string{"/usr/bin/podman", "unshare", "/bin/sh", "-c", c.script, "sh", c.runtime, "", r.sandboxDir("cd34"), "/opt/sealab-tether", "/usr/bin/podman", "0", "--rm"}
			i := slices.Index(argv, "/usr/bin/podman")
			if i < 0 || len(argv) < i+len(head) || !slices.Equal(argv[i:i+len(head)], head) {
				t.Fatalf("command\n got %q\nwant from podman on %q", argv, head)
			}
			for _, a := range argv {
				if a != c.runtime && strings.Contains(a, "--runtime-flag=network=") {
					t.Errorf("the start gives runsc a second flag of the network, in %q", a)
				}
				if a != c.runtime && (strings.Contains(a, "runtime") || strings.Contains(a, "runsc")) && a != c.script {
					t.Errorf("the command names the runtime a second time, in %q", a)
				}
			}
		})
	}
}

// A start with no sandbox has the command of a Runner that has no runsc, also
// when the Runner has one.
func TestAStartWithoutSandboxIsTheSameWithAndWithoutRunsc(t *testing.T) {
	for _, members := range []string{``, `,"serve":true`, `,"tethers":["out tls to api.example.com:443"]`, `,"network":"pasta"`, `,"sandbox":false`} {
		with, f := sandboxRunner(t)
		without, g := sandboxRunner(t)
		without.Runsc = ""
		_, got := startUnder(t, with, f, members)
		_, want := startUnder(t, without, g, members)
		dir := func(a string) bool {
			return strings.Contains(a, with.Realms) || strings.Contains(a, without.Realms) || strings.Contains(a, with.Output) || strings.Contains(a, without.Output)
		}
		got, want = slices.DeleteFunc(got, dir), slices.DeleteFunc(want, dir)
		if len(got) == 0 || !slices.Equal(got, want) {
			t.Errorf("with %s the command\n got %q\nwant %q", members, got, want)
		}
		if strings.Contains(strings.Join(got, " "), "runsc") || strings.Contains(strings.Join(got, " "), "--runtime") {
			t.Errorf("with %s the command names a runtime: %q", members, got)
		}
	}
}

// Under sandbox the image sealab comes by the bind of the script, and the run
// has no image mount: runsc makes no mount of the type overlay. The script
// gets the id of the image. Without sandbox the image mount stays.
func TestAStartUnderSandboxHasNoImageMountAndGivesTheScriptTheImage(t *testing.T) {
	m := newMounted(t)
	m.r.Runsc, m.r.SealabTether = testRunsc, "/opt/sealab-tether"
	argv := m.run(t, `,"args":["true"],"sandbox":true`)
	if got := options(argv, "--mount"); len(got) != 0 {
		t.Errorf("the run under sandbox has the mounts %q, want none", got)
	}
	i := slices.Index(argv, sandboxScript)
	if i < 0 || argv[i+3] != sealabID {
		t.Fatalf("the command %q does not give the script of the sandbox the image %s", argv, sealabID)
	}
	if got := options(argv, "--entrypoint"); !slices.Equal(got, []string{"--entrypoint=/run/sealab-bin/sealab-proxy"}) {
		t.Errorf("the run under sandbox has the entry point %q", got)
	}
	plain := m.run(t, `,"args":["true"]`)
	if got, want := options(plain, "--mount"), []string{"--mount=type=image,src=" + sealabID + ",dst=/run/sealab-bin"}; !slices.Equal(got, want) {
		t.Errorf("the run without sandbox has the mounts %q, want %q", got, want)
	}
}

// A start under sandbox that names a device is refused, and makes no unit.
func TestAStartUnderSandboxRefusesADevice(t *testing.T) {
	for _, device := range []string{"/dev/kvm", "nvidia.com/gpu=0"} {
		r, f := sandboxRunner(t)
		e, _ := startUnder(t, r, f, `,"sandbox":true,"devices":["`+device+`"]`)
		if e.Code != service.InvalidArgument || !strings.Contains(e.Message, "sandbox") || !strings.Contains(e.Message, "device") {
			t.Errorf("with %s Start answered %+v, want invalid_argument that names sandbox and the device", device, e)
		}
		if len(f.order) != 0 {
			t.Errorf("units were made: %v", f.order)
		}
	}
}

// A Runner with no path for runsc refuses a start under sandbox before it
// builds a command: it asks the host nothing and makes no unit.
func TestARunnerWithNoRunscRefusesAStartUnderSandbox(t *testing.T) {
	r, f := sandboxRunner(t)
	r.Runsc = ""
	asked := 0
	f.answer = func([]string) ([]byte, error) { asked++; return []byte("yes\n"), nil }
	// The image is no name of an image: a Start that built the command would
	// answer invalid_argument for it.
	w := call(t, service.Handler(r.Services()...), "/"+WriteService+"/Start", `{"id":"cd34","image":"no image","sandbox":true}`, nil)
	var e service.Error
	json.Unmarshal(w.Body.Bytes(), &e)
	if e.Code != service.Unavailable || !strings.Contains(e.Message, "without the path of runsc") || !strings.Contains(e.Message, "docs/reference/install.md") {
		t.Errorf("Start answered %d %s, want unavailable that names runsc and the install", w.Code, w.Body)
	}
	if len(f.order) != 0 || asked != 0 || len(f.imageAsks) != 0 {
		t.Errorf("units %v, %d asks, %d asks of an image: want none", f.order, asked, len(f.imageAsks))
	}
}

// When the host cannot run the program at the path of runsc, the start fails as
// a task: its unit runs no podman, prints one line that names the path and
// ends with the status of the refusal. The Runner logs the path.
func TestAStartUnderSandboxOnAHostThatCannotRunRunscFailsAsATask(t *testing.T) {
	r, f := sandboxRunner(t)
	var logged bytes.Buffer
	r.Log = slog.New(slog.NewTextHandler(&logged, nil))
	f.answer = func(argv []string) ([]byte, error) {
		if isSeatAsk(argv) && argv[4] == testRunsc {
			return []byte("no\n"), nil
		}
		return []byte("yes\n"), nil
	}
	e, argv := startUnder(t, r, f, `,"sandbox":true`)
	if e.Code != "" {
		t.Fatalf("Start answered %+v", e)
	}
	if slices.Contains(argv, "/usr/bin/podman") || len(argv) < 2 || argv[0] != "/bin/sh" {
		t.Fatalf("the unit's command is %q, want a shell and no podman", argv)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	x, _ := err.(*exec.ExitError)
	if x == nil || x.ExitCode() != sandboxRefusedStatus || strings.Count(stderr.String(), "\n") != 1 || !strings.Contains(stderr.String(), "sealab: the host cannot run runsc at "+testRunsc) {
		t.Errorf("the command ended %v and said %q, want status %d and one line that names %s", err, stderr.String(), sandboxRefusedStatus, testRunsc)
	}
	if !strings.Contains(logged.String(), "path="+testRunsc) {
		t.Errorf("the Runner logged %q, want the path %s", logged.String(), testRunsc)
	}
}

// fakePodman writes a program that stands for podman in the script of the
// sandbox: it prints the root for "image mount", fails that when mount is
// false, and appends each of its command lines to the file calls.
func fakePodman(t *testing.T, mount bool) (program, calls string) {
	t.Helper()
	dir := t.TempDir()
	program, calls = filepath.Join(dir, "podman"), filepath.Join(dir, "calls")
	status := "0"
	if !mount {
		status = "125"
	}
	script := "#!/bin/sh\necho \"$*\" >>" + calls + "\ncase \"$1 $2\" in 'image mount') [ " + status + " = 0 ] && echo /graph/merged || echo 'Error: 0123abcd: image not known' >&2; exit " + status + " ;; esac\ncase \" $* \" in *' run '*) exit 7 ;; esac\n"
	if err := os.WriteFile(program, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return program, calls
}

// release runs the release of the unit on the directory own of a script.
func release(t *testing.T, own, podman string) {
	t.Helper()
	if out, err := exec.Command("/bin/sh", "-c", sandboxReleaseScript, "sh", own, podman, "0123abcd").CombinedOutput(); err != nil {
		t.Fatalf("the release ended %v: %s", err, out)
	}
}

// The script of the sandbox mounts the image sealab, runs podman with the
// options of the runtime before the word run and the bind of the mount first
// among the arguments of the run, and ends with the status of the run. The
// release then takes the mount away. With no image nothing is mounted.
func TestTheScriptOfTheSandboxBindsTheMountedImageForTheRelease(t *testing.T) {
	const runtime = "--runtime=/usr/bin/runsc --runtime-flag=ignore-cgroups --runtime-flag=host-uds=open"
	for image, want := range map[string]string{
		"0123abcd": "image mount -- 0123abcd\n" +
			"--conmon=/opt/sealab-tether " + runtime + " run --mount=type=bind,src=/graph/merged,dst=/run/sealab-bin,ro --rm a b\n" +
			"image unmount -- 0123abcd\n",
		"": "--conmon=/opt/sealab-tether " + runtime + " run --rm a b\n",
	} {
		podman, calls := fakePodman(t, true)
		own := t.TempDir()
		cmd := exec.Command("/bin/sh", "-c", sandboxScript, "sh", runtime, image, own, "/opt/sealab-tether", podman, "0", "--rm", "a b")
		err := cmd.Run()
		release(t, own, podman)
		got, _ := os.ReadFile(calls)
		if x, _ := err.(*exec.ExitError); x == nil || x.ExitCode() != 7 || string(got) != want {
			t.Errorf("with the image %q the script ended %v and podman got\n%s\nwant status 7 and\n%s", image, err, got, want)
		}
	}
}

// When podman does not mount the image sealab, the script runs no task: it
// ends with the status of the refusal and one line of its own, and unmounts
// nothing.
func TestTheScriptOfTheSandboxRunsNoTaskWithoutTheImage(t *testing.T) {
	podman, calls := fakePodman(t, false)
	cmd := exec.Command("/bin/sh", "-c", sandboxScript, "sh", "--runtime=/usr/bin/runsc", "0123abcd", t.TempDir(), "/opt/sealab-tether", podman, "0", "--rm")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	got, _ := os.ReadFile(calls)
	x, _ := err.(*exec.ExitError)
	if x == nil || x.ExitCode() != sandboxRefusedStatus || string(got) != "image mount -- 0123abcd\n" || stderr.String() != "Error: 0123abcd: image not known\nsealab: podman did not mount the image sealab, so no task starts under sandbox\n" {
		t.Errorf("the script ended %v, podman got %q, and it said %q", err, got, stderr.String())
	}
}

// Read/Version says sandbox when the Runner has a path for runsc.
func TestVersionSaysWhetherThereIsRunsc(t *testing.T) {
	for path, want := range map[string]bool{"": false, testRunsc: true} {
		r := &Runner{Manager: newFake(), Runsc: path}
		var out map[string]any
		callAs(t, service.Handler(r.Services()...), "/", "/"+ReadService+"/Version", `{}`, &out)
		if out["sandbox"] != want {
			t.Errorf("Version with runsc %q gives %v, want sandbox %v", path, out, want)
		}
	}
}

// The path of runsc is one word of the script of the sandbox, so it holds no
// character that a shell splits or expands.
func TestOnlyAnAbsolutePlainPathIsAPathOfRunsc(t *testing.T) {
	for _, p := range []string{"/usr/bin/runsc", "/usr/local/bin/runsc", "/nix/store/abc-gvisor-1.0+x/bin/runsc", "/home/a_b/.local/bin/runsc"} {
		if !ValidRunsc(p) {
			t.Errorf("%q is refused", p)
		}
	}
	for _, p := range []string{"", "runsc", "bin/runsc", "/usr/bin/../bin/runsc", "/usr/bin/runsc/", "/usr/my bin/runsc", "/usr/bin/runsc*", "/usr/bin/$x", "/usr/bin/runsc\n", "/usr/bin/run'sc", "/"} {
		if ValidRunsc(p) {
			t.Errorf("%q is taken", p)
		}
	}
}

// A start under sandbox with a part of a volume gives the script of the
// sandbox the count of parts and each part, as a start that is not under it
// gives them to seatPartsScript. TestAStartUnderSandboxGivesPodmanRunscAndItsFlags
// starts no task with a part, and so passes for a start that drops them.
func TestAStartUnderSandboxGivesTheScriptThePartsOfItsVolumes(t *testing.T) {
	r, f := sandboxRunner(t)
	f.asked = listed
	const src = "/host/volumes/sealab-vol-src/_data"
	f.dirs[src], f.dirs[src+"/a"] = true, true
	e, argv := startUnder(t, r, f, `,"sandbox":true,"volumes":[{"name":"team.src","path":"/vol/ro","part":"a","mode":"ro"}]`)
	if e.Code != "" {
		t.Fatalf("Start answered %+v", e)
	}
	head := []string{
		"/usr/bin/podman", "unshare", "/bin/sh", "-c", sandboxScript, "sh",
		"--runtime=" + testRunsc + " --runtime-flag=ignore-cgroups --runtime-flag=host-uds=open --runtime-flag=network=none", "", r.sandboxDir("cd34"), "/opt/sealab-tether", "/usr/bin/podman", "1",
		src + "/a", "dst=/vol/ro,nosuid,nodev,ro",
		"--rm",
	}
	i := slices.Index(argv, "/usr/bin/podman")
	if i < 0 || len(argv) < i+len(head) || !slices.Equal(argv[i:i+len(head)], head) {
		t.Fatalf("command\n got %q\nwant from podman on %q", argv, head)
	}
}

// The script of the sandbox opens each part as partsScript does, binds the
// descriptor to a directory of its own, without which runsc cannot bind the
// part, and gives the run that directory beside the bind of the image. The
// release unmounts both. A part that is no directory ends it with the
// status of that refusal, before any call of podman.
// TestTheScriptOfTheSandboxBindsTheMountedImageForTheRelease gives the script
// no part.
func TestTheScriptOfTheSandboxMountsAPartBesideTheImage(t *testing.T) {
	part, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	podman, calls := fakePodman(t, true)
	own := t.TempDir()
	fakeMounts(t, calls)
	err = exec.Command("/bin/sh", "-c", sandboxScript, "sh", "--runtime=/usr/bin/runsc", "0123abcd", own, "/opt/sealab-tether", podman, "1", part, "dst=/vol/a,ro", "--rm", "a b").Run()
	release(t, own, podman)
	got, _ := os.ReadFile(calls)
	want := regexp.MustCompile(`^mount --no-canonicalize --bind /proc/[0-9]+/fd/3 ` + own + `/3
image mount -- 0123abcd
--conmon=/opt/sealab-tether --runtime=/usr/bin/runsc run --mount=type=bind,src=/graph/merged,dst=/run/sealab-bin,ro --mount=type=bind,src=` + own + `/3,dst=/vol/a,ro --rm a b
umount -l ` + own + `/3
image unmount -- 0123abcd
$`)
	if x, _ := err.(*exec.ExitError); x == nil || x.ExitCode() != 7 || !want.Match(got) {
		t.Errorf("the script ended %v and podman got\n%s\nwant status 7 and\n%s", err, got, want)
	}

	podman, calls = fakePodman(t, true)
	err = exec.Command("/bin/sh", "-c", sandboxScript, "sh", "--runtime=/usr/bin/runsc", "0123abcd", t.TempDir(), "/opt/sealab-tether", podman, "1", filepath.Join(part, "none"), "dst=/vol/a", "--rm").Run()
	got, _ = os.ReadFile(calls)
	if x, _ := err.(*exec.ExitError); x == nil || x.ExitCode() != partRefusedStatus || len(got) != 0 {
		t.Errorf("with a part that is not there the script ended %v and podman got %q, want status %d and no call", err, got, partRefusedStatus)
	}
}

// The script of the sandbox for a task that listens gives the run of podman
// the listening socket at listenDescriptor and /dev/null as its standard
// input, beside the bind of the image.
// TestAStartUnderSandboxGivesPodmanRunscAndItsFlags compares the command with
// sandboxListenScript itself, and so holds nothing of what the script does.
func TestTheScriptOfTheSandboxOfAListeningTaskGivesPodmanTheSocket(t *testing.T) {
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen")
	podman := filepath.Join(dir, "podman")
	os.WriteFile(podman, []byte("#!/bin/sh\ncase \"$1 $2\" in 'image mount') echo /graph/merged; exit 0 ;; 'image unmount') exit 0 ;; esac\n{ cat <&9; echo /; readlink /proc/self/fd/0; echo \"$*\"; } >"+seen+"\n"), 0o755)
	stdin := filepath.Join(dir, "stdin")
	os.WriteFile(stdin, []byte("listener"), 0o600)
	runWith(t, []string{"/bin/sh", "-c", sandboxListenScript, "sh", "--runtime=/usr/bin/runsc", "0123abcd", t.TempDir(), "/conmon", podman, "0", "--rm"}, stdin, nil)
	got, _ := os.ReadFile(seen)
	if want := "listener/\n/dev/null\n--conmon=/conmon --runtime=/usr/bin/runsc run --mount=type=bind,src=/graph/merged,dst=/run/sealab-bin,ro --rm\n"; string(got) != want {
		t.Errorf("podman sees %q, want %q", got, want)
	}
}

// With no answer of the host about runsc, the Runner does not know that
// podman gets the runtime, so it starts nothing.
// TestAStartUnderSandboxOnAHostThatCannotRunRunscFailsAsATask gives the answer
// no, and so passes when any other answer counts as yes.
func TestAStartUnderSandboxDoesNotStartWithoutAnAnswerAboutRunsc(t *testing.T) {
	for name, c := range map[string]struct {
		out string
		err error
	}{
		"the ask fails":      {err: errors.New("no answer")},
		"neither yes nor no": {out: "maybe\n"},
	} {
		t.Run(name, func(t *testing.T) {
			r, f := sandboxRunner(t)
			f.answer = func(argv []string) ([]byte, error) {
				if isSeatAsk(argv) && argv[4] == testRunsc {
					return []byte(c.out), c.err
				}
				return []byte("yes\n"), nil
			}
			e, _ := startUnder(t, r, f, `,"sandbox":true`)
			if e.Code != service.Internal || !strings.Contains(e.Message, "did not say whether it can run runsc") {
				t.Errorf("Start answered %+v, want internal that names runsc", e)
			}
			if len(f.order) != 0 {
				t.Errorf("units were made: %v", f.order)
			}
		})
	}
}

// fakeMounts puts a mount and a umount on PATH that write their arguments to
// calls, beside those of fakePodman, and do nothing else.
func fakeMounts(t *testing.T, calls string) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"mount", "umount"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\necho "+name+" \"$@\" >>"+calls+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A part that the script cannot bind to its directory ends the script with the
// status of the refusal and one line that names the task's path, and podman
// gets no run. TestTheScriptOfTheSandboxMountsAPartBesideTheImage has a mount
// that succeeds.
func TestTheScriptOfTheSandboxRunsNoTaskWithAPartThatItCannotBind(t *testing.T) {
	podman, calls := fakePodman(t, true)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "mount"), []byte("#!/bin/sh\necho /host/path >&2\nexit 32\n"), 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	part, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", sandboxScript, "sh", "--runtime=/usr/bin/runsc", "0123abcd", t.TempDir(), "/opt/sealab-tether", podman, "1", part, "dst=/vol/a,ro", "--rm")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err = cmd.Run()
	got, _ := os.ReadFile(calls)
	x, _ := err.(*exec.ExitError)
	if x == nil || x.ExitCode() != sandboxRefusedStatus || len(got) != 0 || stderr.String() != "sealab: the part of the volume at /vol/a cannot be bound, so no task starts under sandbox\n" {
		t.Errorf("the script ended %v, podman got %q, and it said %q", err, got, stderr.String())
	}
}

// The unit of a task under sandbox releases the script's mounts after its
// processes end. The release unmounts what the script left, and a second
// release does nothing, so that podman's count of mounts of the image falls once. A task
// that is not under sandbox has no release.
func TestTheUnitOfATaskUnderSandboxReleasesItsMountsAfterItsEnd(t *testing.T) {
	m := newMounted(t)
	m.r.Runsc, m.r.SealabTether = testRunsc, "/opt/sealab-tether"
	m.run(t, `,"args":["true"]`)
	if cmd := m.f.started["sealab-realm-ef00.service"]; len(cmd.After) != 0 {
		t.Errorf("a task without sandbox has the release %q", cmd.After)
	}
	m.run(t, `,"args":["true"],"sandbox":true`)
	after := m.f.started["sealab-realm-ef01.service"].After
	i := slices.Index(after, "unshare")
	if i < 1 || after[i-1] != "/usr/bin/podman" || len(after) != i+8 {
		t.Fatalf("the release %q is not a script in podman unshare", after)
	}
	podman, calls := fakePodman(t, true)
	fakeMounts(t, calls)
	own := filepath.Join(t.TempDir(), "own")
	if err := os.MkdirAll(filepath.Join(own, "3"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(own, "image"), nil, 0o600)
	// after[i+1:] is /bin/sh -c SCRIPT sh DIR PODMAN IMAGE.
	argv := slices.Clone(after[i+1:])
	argv[4], argv[5], argv[6] = own, podman, "0123abcd"
	for range 2 {
		if out, err := exec.Command(argv[0], argv[1:]...).CombinedOutput(); err != nil {
			t.Fatalf("the release ended %v: %s", err, out)
		}
	}
	got, _ := os.ReadFile(calls)
	if want := "umount -l " + own + "/3\nimage unmount -- 0123abcd\n"; string(got) != want {
		t.Errorf("the release called\n%s\nwant\n%s", got, want)
	}
	if _, err := os.Stat(own); err == nil {
		t.Error("the directory of the task stays")
	}
}

// podmanThatKills writes a stand-in for podman that does what that of
// fakePodman does, and then sends signal to the process $KILL when its command
// is "image what".
func podmanThatKills(t *testing.T, what, signal string) (program, calls string) {
	t.Helper()
	podman, calls := fakePodman(t, true)
	program = filepath.Join(t.TempDir(), "podman")
	script := "#!/bin/sh\n" + podman + " \"$@\"; status=$?\n[ \"$1 $2\" != 'image " + what + "' ] || kill -" + signal + " \"${KILL:-$PPID}\"\nexit $status\n"
	if err := os.WriteFile(program, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return program, calls
}

// A release that is killed while it unmounts the image sealab has removed its
// mark, so a second release does not unmount: podman counts the mounts of an
// image, and a second unmount takes the mount of another task.
// TestTheUnitOfATaskUnderSandboxReleasesItsMountsAfterItsEnd runs two releases
// that both end.
func TestASecondReleaseAfterOneKilledInItsUnmountUnmountsNothing(t *testing.T) {
	killer, calls := podmanThatKills(t, "unmount", "9")
	own := t.TempDir()
	os.WriteFile(filepath.Join(own, "image"), nil, 0o600)
	first := exec.Command("/bin/sh", "-c", sandboxReleaseScript, "sh", own, killer, "0123abcd")
	if err := first.Run(); err == nil || first.ProcessState.Exited() {
		t.Fatalf("the release ended %v, want a kill", err)
	}
	err := exec.Command("/bin/sh", "-c", sandboxReleaseScript, "sh", own, killer, "0123abcd").Run()
	got, _ := os.ReadFile(calls)
	if want := "image unmount -- 0123abcd\n"; err != nil || string(got) != want {
		t.Errorf("the second release ended %v and podman got\n%s\nwant\n%s", err, got, want)
	}
}

// A SIGTERM that reaches the script of the start during the mount of the image
// sealab ends the script after the mark of that mount, so the release unmounts
// the image. The stand-in for podman sends the script SIGTERM in its "image
// mount". A stop of the unit is another case: it signals the unit's main
// process, which is `podman unshare` and not the script of the start. systemd
// then kills the script, so a stop between the mount and the mark leaves the
// image mounted.
func TestASIGTERMInTheMountOfTheImageLeavesTheMountToTheRelease(t *testing.T) {
	podman, calls := podmanThatKills(t, "mount", "TERM")
	own := filepath.Join(t.TempDir(), "own")
	// The shell that sets KILL becomes the script by exec.
	script := exec.Command("/bin/sh", "-c", `export KILL=$$; exec /bin/sh -c "$@"`, "sh",
		sandboxScript, "sh", "--runtime=/usr/bin/runsc", "0123abcd", own, "/opt/sealab-tether", podman, "0", "--rm")
	if err := script.Run(); script.ProcessState.ExitCode() != 1 {
		t.Fatalf("the script ended %v, want status 1 and no run", err)
	}
	release(t, own, podman)
	got, _ := os.ReadFile(calls)
	if want := "image mount -- 0123abcd\nimage unmount -- 0123abcd\n"; string(got) != want {
		t.Errorf("podman got\n%s\nwant\n%s", got, want)
	}
}

// The command After of a service is its second ExecStopPost, after Stop, and
// its failure does not fail the unit. Without a Stop it is the only one.
func TestTheServiceOfACommandRunsAfterInExecStopPost(t *testing.T) {
	stop, after := []string{"/bin/stop"}, []string{"/bin/after"}
	for _, c := range []struct {
		cmd  Command
		want [][]string
	}{
		{Command{Argv: []string{"/bin/run"}, Stop: stop, After: after}, [][]string{stop, after}},
		{Command{Argv: []string{"/bin/run"}, After: after}, [][]string{after}},
	} {
		var got [][]string
		for _, p := range serviceProps("a.slice", "d", c.cmd) {
			if p.Name != "ExecStopPostEx" {
				continue
			}
			for _, x := range p.Value.Value().([]execCommand) {
				if !slices.Contains(x.Flags, "ignore-failure") || !slices.Contains(x.Flags, "no-env-expand") {
					t.Errorf("%q has the flags %q", x.Argv, x.Flags)
				}
				got = append(got, x.Argv)
			}
		}
		if !slices.EqualFunc(got, c.want, slices.Equal[[]string]) {
			t.Errorf("ExecStopPost runs %q, want %q", got, c.want)
		}
	}
}

// The sweep removes the directory of the mounts of a task with no unit, and
// keeps that of a task with one. It removes no file below a directory of a
// mount: a mount that stays keeps the files of its volume.
func TestTheSweepRemovesTheDirectoryOfTheMountsOfNoTask(t *testing.T) {
	r, _ := sandboxRunner(t)
	for _, f := range []string{"gone/image", "gone/3/", "live/image", "full/3/file"} {
		p := filepath.Join(r.sandboxDir(""), f)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(f, "/") {
			os.WriteFile(p, nil, 0o600)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	live, _ := service.RootPath().Child("live")
	r.sweepOutputLocked([]Unit{{Name: r.names.stem(live) + serviceSuffix, Active: "active"}})
	for f, want := range map[string]bool{"gone": false, "live/image": true, "full/3/file": true} {
		if _, err := os.Stat(filepath.Join(r.sandboxDir(""), f)); (err == nil) != want {
			t.Errorf("%s is there: %v, want %v", f, err == nil, want)
		}
	}
}

// A start under sandbox with a limit on processes below the floor is refused
// and makes no unit. The floor itself passes, and so does no limit.
func TestAStartUnderSandboxRefusesAProcessLimitBelowTheFloor(t *testing.T) {
	for limit, want := range map[uint64]string{MinSandboxProcesses - 1: service.InvalidArgument, MinSandboxProcesses: "", 0: ""} {
		r, f := sandboxRunner(t)
		e, _ := startUnder(t, r, f, fmt.Sprintf(`,"sandbox":true,"processes_max":%d`, limit))
		if e.Code != want || want != "" && (!strings.Contains(e.Message, "128") || len(f.order) != 0) {
			t.Errorf("with processes_max %d Start answered %+v and made %v", limit, e, f.order)
		}
	}
}
