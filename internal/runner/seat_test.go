package runner

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// seatCommand is the command of the unit of the detached task ab12 of r, whose
// output directory is out, with no tethers.
func seatCommand(r *Runner, out string) Command {
	pid := filepath.Join(out, "ab12.pid")
	return Command{
		Argv: []string{
			"/bin/sh", "-c", `SEALAB_TETHER_NOTIFY="$NOTIFY_SOCKET" exec "$@"`, "sh",
			"/usr/bin/podman", "--conmon", "/opt/sealab-tether", "run", "--rm",
			"--cgroups=split", "--detach", "--sdnotify=ignore", "--conmon-pidfile=" + pid, "--replace",
			"--network=none", "--pull=never", "--log-driver=passthrough",
			"--read-only", "--read-only-tmpfs=true", "--image-volume=ignore",
			"--no-healthcheck",
			"--systemd=false", "--passwd=false",
			"--cap-drop=all", "--security-opt=no-new-privileges",
			"--security-opt=seccomp=" + filepath.Join(out, "seccomp.json"),
			"--label=io.containers.capabilities=",
			"--name=sealab-task-ab12",
			"--volume=" + r.Realms + "/ab12:/run/sealab:ro",
			"--", "localhost/i",
		},
		Stop: []string{
			"/usr/bin/podman", "rm", "--force", "--ignore", "--volumes", "--time=10",
			"--", "sealab-task-ab12",
		},
		Env: []string{
			"SEALAB_TETHER_STDOUT=" + filepath.Join(out, "ab12"), "SEALAB_TETHER_STDOUT_KEEP=1048576",
			"SEALAB_TETHER_STDERR=" + filepath.Join(out, "ab12.log"), "SEALAB_TETHER_STDERR_KEEP=16777216",
		},
	}
}

// wantAppend fails unless f is the file at path, open for appending.
func wantAppend(t *testing.T, f *os.File, path string) {
	t.Helper()
	if f == nil {
		t.Errorf("the unit has no file for its standard error, want %s", path)
		return
	}
	to, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", f.Fd()))
	flags, ferr := unix.FcntlInt(f.Fd(), unix.F_GETFL, 0)
	if err != nil || ferr != nil || to != path || flags&unix.O_APPEND == 0 || flags&unix.O_ACCMODE != unix.O_WRONLY {
		t.Errorf("the unit's standard error is %s with flags %#o (%v, %v), want %s for appending", to, flags, err, ferr, path)
	}
}

func wantEmptyFiles(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil || info.Size() != 0 || info.Mode().Perm() != 0o600 {
			t.Errorf("the file %s is %+v (%v), want empty with mode 0600", p, info, err)
		}
	}
}

// A detached task with no tethers has one unit: podman, with sealab-tether in
// the place of its monitor. The Runner makes the files of both streams and the
// mark <id>.run first. The unit's standard error is the file of the task's
// standard error.
func TestADetachedTaskWithNoTethersIsOneUnitWithTheTetherAsMonitor(t *testing.T) {
	r, h, f, out := runRunner(t, 0, "ab12")
	f.keepStderr = true
	startDetached(t, h, "ab12")
	unit := "sealab-realm-ab12.service"
	if want := []string{"sealab.slice", "sealab-realm.slice", "sealab-realm-ab12.slice", unit}; !slices.Equal(f.order, want) {
		t.Fatalf("made %q, want %q", f.order, want)
	}
	wantAppend(t, f.stderrs[unit], filepath.Join(out, "ab12.log"))
	got, want := f.started[unit], seatCommand(r, out)
	got.Stderr = nil
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("command\n got %+v\nwant %+v", got, want)
	}
	wantEmptyFiles(t, filepath.Join(out, "ab12"), filepath.Join(out, "ab12.log"), filepath.Join(out, "ab12.run"))
}

// A detached task with tethers has one unit too. The unit has the variables of
// the network and the bound on open files, and the Runner makes the file of the
// network and the file of the facts first.
func TestADetachedTaskWithTethersIsOneUnit(t *testing.T) {
	r, h, f, out := runRunner(t, 0, "ab12")
	call(t, h, "/"+WriteService+"/Start", `{"id":"ab12","image":"localhost/i","tethers":["out tls to api.example.com:443","in tcp 8080 from host"],"tether_for":"svc/git"}`, &struct{}{})
	unit := "sealab-realm-ab12.service"
	if want := []string{"sealab.slice", "sealab-realm.slice", "sealab-realm-ab12.slice", unit}; !slices.Equal(f.order, want) {
		t.Fatalf("made %q, want %q", f.order, want)
	}
	got := f.started[unit]
	got.Stderr = nil
	at := filepath.Join(out, tethersDir, "ab12")
	want := seatCommand(r, out)
	i := slices.Index(want.Argv, "--network=none")
	want.Argv[i] = "--network=ns:" + at
	i = slices.Index(want.Argv, "--name=sealab-task-ab12")
	want.Argv = slices.Insert(want.Argv, i+1, tetherOptions()...)
	want.Env = append(want.Env,
		"SEALAB_TETHER_ALLOW=out tls to api.example.com:443; in tcp 8080 from host",
		"SEALAB_TETHER_AT="+at,
		"SEALAB_TETHER_FACTS="+filepath.Join(out, "ab12.facts"), "SEALAB_TETHER_FACTS_KEEP=16777216",
		"SEALAB_TETHER_FOR=svc/git",
	)
	want.Files = 524288
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("command\n got %+v\nwant %+v", got, want)
	}
	wantEmptyFiles(t, at, filepath.Join(out, "ab12.facts"), filepath.Join(out, "ab12.log"), filepath.Join(out, "ab12.run"))
}

// podman takes its own monitor, with no word, for a program that is not there.
// So the Runner asks the host before each start, and makes nothing of a task
// whose program it cannot run.
func TestADetachedTaskDoesNotStartWithoutAProgramOfTheSeat(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain")
	if err := os.WriteFile(plain, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		program string
		tethers string
	}{
		"not there":             {program: filepath.Join(dir, "sealab-tether")},
		"not there, tethers":    {program: filepath.Join(dir, "sealab-tether"), tethers: `,"tethers":["out x"]`},
		"a directory":           {program: dir},
		"a file that cannot be": {program: plain},
	} {
		t.Run(name, func(t *testing.T) {
			h, f := sealabTetherRunner(t, c.program)
			r, _, _, out := runRunner(t, 0, "ab12")
			r.SealabTether, r.Manager = c.program, f
			h = service.Handler(r.Services()...)
			w := call(t, h, "/"+WriteService+"/Start", `{"id":"ab12","image":"localhost/i"`+c.tethers+`}`, nil)
			wantError(t, w, service.Unavailable, "no sealab-tether that it can run")
			if len(f.order) != 0 {
				t.Errorf("made %q", f.order)
			}
			if left, err := os.ReadDir(out); err != nil || slices.ContainsFunc(left, func(e os.DirEntry) bool { return strings.HasPrefix(e.Name(), "ab12") }) {
				t.Errorf("the output directory holds %v, %v", left, err)
			}
		})
	}
}

// With no answer of the host, the Runner does not know that podman gets the
// program of the seat, so it starts nothing.
func TestADetachedTaskDoesNotStartWithoutAnAnswerAboutTheProgramOfTheSeat(t *testing.T) {
	for name, c := range map[string]struct {
		out string
		err error
	}{
		"the ask fails":      {err: errors.New("no answer")},
		"neither yes nor no": {out: "maybe\n"},
	} {
		t.Run(name, func(t *testing.T) {
			_, h, f, out := runRunner(t, 0, "ab12")
			f.answer = func([]string) ([]byte, error) { return []byte(c.out), c.err }
			w := call(t, h, "/"+WriteService+"/Start", `{"id":"ab12","image":"localhost/i"}`, nil)
			wantError(t, w, service.Internal, "did not say whether it can run sealab-tether")
			if len(f.order) != 0 {
				t.Errorf("made %q", f.order)
			}
			if left, err := filepath.Glob(filepath.Join(out, "ab12*")); err != nil || len(left) != 0 {
				t.Errorf("the output directory holds %q, %v", left, err)
			}
		})
	}
}

// The files of a task with tethers go with it: at its removal, and in the sweep.
// The file of the network goes also when the program never made a network of it.
func TestTheFilesOfATaskWithTethersGoWithIt(t *testing.T) {
	r, h, f, out := runRunner(t, 0, "ab12", "cd34")
	for _, id := range []string{"ab12", "cd34"} {
		call(t, h, "/"+WriteService+"/Start", `{"id":"`+id+`","image":"localhost/i","tethers":["out x"]}`, &struct{}{})
	}
	left := func(id string) []string {
		var names []string
		for _, pattern := range []string{filepath.Join(out, id+"*"), filepath.Join(out, tethersDir, id+"*")} {
			got, err := filepath.Glob(pattern)
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, got...)
		}
		return names
	}
	f.units["sealab-realm-ab12.service"] = Unit{Name: "sealab-realm-ab12.service", Description: "sealab task", Active: "failed", ExitCode: code(3)}
	call(t, h, "/"+WriteService+"/Remove", `{"id":"ab12"}`, &struct{}{})
	if got := left("ab12"); len(got) != 0 {
		t.Errorf("after the Remove: %q", got)
	}
	// The result, the log, the facts, the mark and the file of the network.
	if got := left("cd34"); len(got) != 5 {
		t.Errorf("the files of the task that stays: %q, want 5", got)
	}
	delete(f.units, "sealab-realm-cd34.service")
	delete(f.units, "sealab-realm-cd34.slice")
	if _, err := r.sweepOutputLocked(nil); err != nil {
		t.Fatal(err)
	}
	if got := left("cd34"); len(got) != 0 {
		t.Errorf("after the sweep: %q", got)
	}
}

// Output of the stream tether reads the file of the facts that the program
// writes.
func TestOutputOfTheFactsOfATaskOfOneUnit(t *testing.T) {
	r, _, _, out := logRunner(t, 0)
	r.SealabTether = "/opt/sealab-tether"
	if err := os.Mkdir(filepath.Join(r.Realms, "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	h := service.Handler(r.Services()...)
	call(t, h, "/"+WriteService+"/Start", `{"id":"b","image":"localhost/i","tethers":["out x"]}`, &struct{}{})
	sock := servicetest.Listen(t, h)
	appendLog(t, out, "b.facts", "ready\n{\"a\":1}\n")
	if got := answerOf(t, sock, `{"id":"b","stream":"tether"}`); got != "{\"a\":1}\n" {
		t.Errorf("Output gives %q", got)
	}
}

// The unit of a detached task, as it goes to systemd: a process of the unit
// reports the main process and that the unit is ready.
func TestTheUnitOfADetachedTaskWithTethersAsSystemdGetsIt(t *testing.T) {
	bus, r := tetherStart(t)
	if w := startWithTethers(t, r, tetherInput); w.Code != http.StatusOK {
		t.Fatalf("Start answered %d %s", w.Code, w.Body)
	}
	task := bus.callOf(t, "sealab-realm-ab12.service")
	for name, want := range map[string]any{
		"Type": "notify", "NotifyAccess": "all", "PIDFile": nil,
		"KillMode": "mixed", "Delegate": true, "TimeoutStopUSec": uint64(stopStepTimeout / time.Microsecond),
		"LimitNOFILE": uint64(524288), "LimitNOFILESoft": uint64(524288),
		"Wants": nil, "After": nil, "StandardOutputFileDescriptor": nil, "StandardError": nil,
	} {
		if got := prop(task.props, name); !reflect.DeepEqual(got, want) {
			t.Errorf("the unit's %s is %#v, want %#v", name, got, want)
		}
	}
	log := filepath.Join(r.Output, "ab12.log")
	if got := fileOf(t, task.props, "StandardErrorFileDescriptor"); got != log {
		t.Errorf("the unit's standard error is %s, want %s", got, log)
	}
	// The test of the descriptor's flags: the bus gets a copy, which shares
	// the flags of the file.
	fd := prop(task.props, "StandardErrorFileDescriptor").(dbus.UnixFD)
	if flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0); err != nil || flags&unix.O_APPEND == 0 {
		t.Errorf("the unit's standard error has the flags %#o (%v), want O_APPEND", flags, err)
	}
	env, _ := prop(task.props, "Environment").([]string)
	if !slices.Contains(env, "SEALAB_TETHER_AT="+r.tetherPath("ab12")) {
		t.Errorf("the unit's Environment is %q", env)
	}
	argv, flags := execOf(t, task.props, "ExecStartEx")
	// systemd expands no "$" of the line: a task's command may hold one.
	if !slices.Equal(flags, []string{"no-env-expand"}) {
		t.Errorf("the unit's command has the flags %q", flags)
	}
	// The first word of the line is the shell that gives sealab-tether the
	// notify socket.
	argv = argv[4:]
	// The task has a part of a volume, so a shell runs podman run inside
	// podman unshare, and that podman run has the monitor too.
	if i := slices.Index(argv, "-c"); i < 0 || argv[1] != "unshare" || !strings.Contains(argv[i+1], `"$podman" --conmon="$conmon" run "$@"`) || argv[i+3] != "/opt/sealab-tether" || argv[i+4] != "/usr/bin/podman" {
		t.Errorf("the unit runs %q", argv)
	}
	bus.mu.Lock()
	defer bus.mu.Unlock()
	var services []string
	for _, c := range bus.calls {
		if strings.HasSuffix(c.unit, serviceSuffix) {
			services = append(services, c.unit)
		}
	}
	if len(task.aux) != 0 || !slices.Equal(services, []string{"sealab-realm-ab12.service"}) {
		t.Errorf("the services are %q with %d auxiliary units", services, len(task.aux))
	}
}

// The script of the parts of volumes runs podman run with the monitor, before
// the word run, and passes each argument.
func TestTheSeatScriptOfTheVolumePartsRunsPodmanWithTheMonitor(t *testing.T) {
	out, err := exec.Command("/bin/sh", "-c", seatPartsScript, "sh", "/opt/sealab-tether", "/bin/echo", "0", "--rm", "a b").Output()
	if want := "--conmon=/opt/sealab-tether run --rm a b\n"; err != nil || string(out) != want {
		t.Errorf("podman gets %q (%v), want %q", out, err, want)
	}
}

// podman gives its monitor no NOTIFY_SOCKET, so the unit's line gives
// sealab-tether the socket that systemd gave the unit's first process, under
// the name SEALAB_TETHER_NOTIFY. The line passes each word of the task's
// command as it is, and the PATH.
func TestTheLineOfADetachedTaskGivesTheTetherTheNotifySocket(t *testing.T) {
	_, h, f, _ := runRunner(t, 0, "ab12")
	call(t, h, "/"+WriteService+"/Start", `{"id":"ab12","image":"localhost/i","args":["echo","$HOME","${X}","a b"]}`, &struct{}{})
	argv := slices.Clone(f.started["sealab-realm-ab12.service"].Argv)
	i := slices.Index(argv, "/usr/bin/podman")
	if i < 0 {
		t.Fatalf("the line has no podman: %q", argv)
	}
	// A stand-in for podman says what it gets.
	podman := filepath.Join(t.TempDir(), "podman")
	if err := os.WriteFile(podman, []byte("#!/bin/sh\necho \"$SEALAB_TETHER_NOTIFY $PATH\"\nfor w; do echo \"$w\"; done\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	argv[i] = podman
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = []string{"NOTIFY_SOCKET=@a/notify", "PATH=/usr/bin:/bin", "HOME=/h", "X=x"}
	out, err := cmd.Output()
	got := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if err != nil || got[0] != "@a/notify /usr/bin:/bin" {
		t.Fatalf("podman gets %q (%v)", out, err)
	}
	if want := []string{"--", "localhost/i", "echo", "$HOME", "${X}", "a b"}; len(got) < len(want) || !slices.Equal(got[len(got)-len(want):], want) {
		t.Errorf("podman's line ends with %q, want %q", got, want)
	}
}

// The unit of a task with tethers runs "sealab-tether up", which finds its
// programs on the user manager's PATH, so the unit sets none.
func TestTheUnitOfATaskWithTethersSetsNoPath(t *testing.T) {
	bus, r := tetherStart(t)
	if w := startWithTethers(t, r, tetherInput); w.Code != http.StatusOK {
		t.Fatalf("Start answered %d %s", w.Code, w.Body)
	}
	env, _ := prop(bus.callOf(t, "sealab-realm-ab12.service").props, "Environment").([]string)
	if i := slices.IndexFunc(env, func(v string) bool { return strings.HasPrefix(v, "PATH=") }); i >= 0 {
		t.Errorf("the unit has %q", env[i])
	}
}

// A task that starts with a caller is an attached task. Its unit is that of any
// task, with tethers or with none, and the variable SEALAB_TETHER_CALLER with
// the caller's path. No other unit starts.
func TestAnAttachedTaskIsTheUnitOfTheSeatWithItsCaller(t *testing.T) {
	const caller = "/run/user/1000/sealab/linker/callers/ab12"
	for name, tethers := range map[string]string{"no tethers": ``, "tethers": `,"tethers":["out x"]`} {
		t.Run(name, func(t *testing.T) {
			_, h, f, out := runRunner(t, 0, "ab12")
			call(t, h, "/"+WriteService+"/Start", `{"id":"ab12","image":"localhost/i","caller":"`+caller+`"`+tethers+`}`, &struct{}{})
			unit := "sealab-realm-ab12.service"
			if want := []string{"sealab.slice", "sealab-realm.slice", "sealab-realm-ab12.slice", unit}; !slices.Equal(f.order, want) {
				t.Fatalf("made %q, want %q", f.order, want)
			}
			got := f.started[unit]
			if i := slices.Index(got.Env, "SEALAB_TETHER_CALLER="+caller); i < 0 || got.Argv[5] != "--conmon" {
				t.Errorf("the unit is %+v, want the seat's with the caller", got)
			}
			if !slices.Contains(got.Env, "SEALAB_TETHER_STDOUT="+filepath.Join(out, "ab12")) {
				t.Errorf("the unit's variables are %q, want the files of any task", got.Env)
			}
		})
	}
}

// The caller's path is one of a unix socket, which the Runner gives to the
// unit as it is.
func TestStartRefusesACallerThatIsNoPathOfASocket(t *testing.T) {
	for _, caller := range []string{"callers/ab12", "/run/../ab12", "/" + strings.Repeat("a", 107)} {
		_, h, f, _ := runRunner(t, 0, "ab12")
		w := call(t, h, "/"+WriteService+"/Start", `{"id":"ab12","image":"localhost/i","caller":"`+caller+`"}`, nil)
		wantError(t, w, service.InvalidArgument, "is no path of a caller's socket")
		if len(f.order) != 0 {
			t.Errorf("%q: made %q", caller, f.order)
		}
	}
}

// A Runner with no output directory has no file for a task's streams, so it
// starts no task.
func TestStartWithNoOutputDirectoryStartsNothing(t *testing.T) {
	r, _, f, _ := runRunner(t, 0, "ab12")
	r.Output, r.outOnce, r.out = "", sync.Once{}, nil
	w := call(t, service.Handler(r.Services()...), "/"+WriteService+"/Start", `{"id":"ab12","image":"localhost/i"}`, nil)
	wantError(t, w, service.Internal, "output directory")
	if len(f.order) != 0 {
		t.Errorf("made %q", f.order)
	}
}

// The variables of an attached task's unit alone are ones of Attached, by
// which "sealab host install" finds the tasks that a restart of the Linker
// would end. systemctl shows them on one line, with a space between them.
func TestAttachedTellsAnAttachedTaskFromADetachedOne(t *testing.T) {
	_, h, f, _ := runRunner(t, 0, "ab12", "cd34")
	call(t, h, "/"+WriteService+"/Start", `{"id":"ab12","image":"localhost/i"}`, &struct{}{})
	call(t, h, "/"+WriteService+"/Start", `{"id":"cd34","image":"localhost/i","caller":"/run/user/1000/sealab/linker/callers/cd34"}`, &struct{}{})
	for unit, want := range map[string]bool{"sealab-realm-ab12.service": false, "sealab-realm-cd34.service": true} {
		env := strings.Join(f.started[unit].Env, " ")
		if got := Attached(env); got != want {
			t.Errorf("%s: Attached is %v for %q", unit, got, env)
		}
	}
}

// A task whose start names the sockets of its calls has their paths in the
// variables of its unit, and no path of a directory: the tether makes no
// socket.
func TestATaskWithCallsIsTheUnitOfTheSeatWithItsSocketsOfTheLinker(t *testing.T) {
	const control = "/run/user/1000/sealab/linker/calls/ab12.sock"
	const linker = "/run/user/1000/sealab/linker/calls/ab12"
	_, h, f, _ := runRunner(t, 0, "ab12")
	call(t, h, "/"+WriteService+"/Start", `{"id":"ab12","image":"localhost/i","calls":"`+control+`","calls_linker":"`+linker+`"}`, &struct{}{})
	env := f.started["sealab-realm-ab12.service"].Env
	for _, want := range []string{"SEALAB_TETHER_CALLS=" + control, "SEALAB_TETHER_LINKER=" + linker} {
		if !slices.Contains(env, want) {
			t.Errorf("the unit's variables are %q, want %q among them", env, want)
		}
	}
	if joined := strings.Join(env, " "); strings.Contains(joined, "SEALAB_TETHER_CALL_DIR") {
		t.Errorf("the unit's variables name a directory of sockets: %q", env)
	}
}

// Each path of a task's calls is one of a unix socket, and a start names both
// or neither.
func TestStartRefusesCallsWithNoSocketPath(t *testing.T) {
	const good = "/run/calls/ab12"
	for body, want := range map[string]string{
		`"calls":"calls/ab12.sock","calls_linker":"` + good + `"`: "is no path of a control socket",
		`"calls":"` + good + `","calls_linker":"calls/ab12"`:      "is no path of the Linker's socket",
		`"calls":"` + good + `"`:                                  "calls and calls_linker",
		`"calls_linker":"` + good + `"`:                           "calls and calls_linker",
	} {
		_, h, f, _ := runRunner(t, 0, "ab12")
		w := call(t, h, "/"+WriteService+"/Start", `{"id":"ab12","image":"localhost/i",`+body+`}`, nil)
		wantError(t, w, service.InvalidArgument, want)
		if len(f.order) != 0 {
			t.Errorf("%s: made %q", body, f.order)
		}
	}
}
