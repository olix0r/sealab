package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// standinDriver stands in for the NixOS test driver and its machine: it runs
// the script of the gate with a host that runs each command on this file
// system. /inputs and /images are directories of TMPDIR, a command of the
// tester runs with no runuser and no systemd-run, and podman holds each image.
// A test binary runs with IN_MACHINE=1.
const standinDriver = `#!/usr/bin/env python3
import os, pathlib, re, shlex, shutil, subprocess, sys

root = pathlib.Path(os.environ["TMPDIR"]) / "vm"
(root / "images").mkdir(parents=True)
(root / "images" / "ubuntu.tar").touch()

def local(text):
    return re.sub(r"(?<![\w.-])/(inputs|images)\b", lambda m: str(root / m[1]), text)

def note(text):
    with open(os.environ["GATE_OUT"] + "/commands", "a") as f:
        f.write(text + "\n")

class Host:
    def start(self):
        pass

    def wait_for_unit(self, unit):
        pass

    def copy_from_host(self, source, target):
        target = pathlib.Path(local(target))
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy(source, target)

    def execute(self, command, timeout=None):
        note(command)
        command, env, cwd = local(command), dict(os.environ), None
        if command.startswith("runuser "):
            args = shlex.split(command.removesuffix(" 2>&1"))
            unit = args.index("systemd-run")
            end = args.index("--", unit)
            for i in range(unit, end):
                if args[i].startswith("--working-directory="):
                    cwd = args[i].split("=", 1)[1]
                if args[i] == "-E":
                    name, value = args[i + 1].split("=", 1)
                    if name not in ("PATH", "HOME", "USER"):
                        env[name] = value
            args = args[end + 1:]
            # A unit does not start in a directory that is not there.
            if not os.path.isdir(cwd):
                return 200, "no directory " + cwd
            if args[0] == "podman":
                return 0, ""
            env["IN_MACHINE"] = "1"
            d = subprocess.run(args, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        else:
            command = command.replace("chown -R tester", "true")
            d = subprocess.run(["sh", "-c", command], stdout=subprocess.PIPE, text=True)
        return d.returncode, d.stdout

    def succeed(self, command, timeout=None):
        status, out = self.execute(command)
        if status != 0:
            raise Exception(command + ": " + out)
        return out

script = sys.argv[sys.argv.index("--test-script") + 1]
exec(compile(open(script).read(), script, "exec"), {"host": Host()})
`

// realms is a stand-in for /sys/realm: the realm of the gate, and the realms
// below it, each by its limit of memory.
type realms map[string]uint64

func (r realms) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	var in struct{ Realm string }
	body, _ := io.ReadAll(req.Body)
	json.Unmarshal(body, &in)
	limit, ok := r[in.Realm]
	if req.URL.Path != "/Show" || !ok {
		service.WriteError(w, service.Errorf(service.NotFound, "no realm %s", in.Realm))
		return
	}
	fmt.Fprintf(w, `{"memory_max":%d}`, limit)
}

// newMachineHarness is a harness whose gate has a realm for a machine, with the
// memory for it beside the suite.
func newMachineHarness(t *testing.T, limits realms) *harness {
	t.Helper()
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 is missing")
	}
	h := newHarness(t)
	h.stop()
	if limits == nil {
		limits = realms{"": 28 << 30, "suite": 16 << 30, "machine": 8 << 30}
	}
	h.linker.Serve("/sys/realm", "h2c", limits)
	h.cfg.Machine, h.cfg.MachineImage, h.cfg.VM, h.cfg.MachineFiles = "machine", "gate-machine", t.TempDir(), t.TempDir()
	h.driver(t, standinDriver)
	h.start(t)
	return h
}

// driver puts a driver in the volume of the machine.
func (h *harness) driver(t *testing.T, script string) {
	t.Helper()
	path := filepath.Join(h.cfg.MachineFiles, "driver", "bin", "nixos-test-driver")
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
}

// inMachine is a test file of pkg with the tests, which can call skip: it skips
// the test outside the stand-in machine.
func inMachine(pkg, tests string) string {
	return "package " + pkg + `

import (
	"os"
	"strings"
	"testing"
)

var _ = strings.HasSuffix

func skip(t *testing.T) {
	if os.Getenv("IN_MACHINE") == "" {
		t.Skip("podman is missing")
	}
}
` + tests
}

// machineTasks are the spawns of the tasks of the machine.
func (h *harness) machineTasks() (all []map[string]any) {
	h.tasks.mu.Lock()
	defer h.tasks.mu.Unlock()
	for _, spawn := range h.tasks.spawns {
		if args, _ := spawn["args"].([]any); len(args) > 1 && args[1] == "machine" {
			all = append(all, spawn)
		}
	}
	return all
}

// commandsOf is what the gate ran in the stand-in machine of the last run.
func (h *harness) commandsOf(t *testing.T) string {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(h.cfg.VM, "*", "commands"))
	if len(files) != 1 {
		t.Fatalf("the directories of the machine: %q", files)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// The machine runs what the suite skipped, and each test counts one time.
func TestTheMachineRunsWhatTheSuiteSkipped(t *testing.T) {
	h := newMachineHarness(t, nil)
	id := h.commit("change", map[string]string{"m/m_test.go": inMachine("m", `
func TestNeeds(t *testing.T) { skip(t) }

func TestPasses(t *testing.T) {}

func TestSubs(t *testing.T) {
	t.Run("here", func(*testing.T) {})
	t.Run("there", skip)
}

func TestWhole(t *testing.T) {
	skip(t)
	t.Run("one", func(*testing.T) {})
	t.Run("two", func(t *testing.T) { t.Skip("no jq") })
}
`)})
	res := h.check(t, id, false)
	out, err := h.g.log(t.Context(), commitInput{Commit: id})
	if err != nil {
		t.Fatal(err)
	}
	// The 5 of main, and TestPasses, TestSubs and its 2, TestNeeds, TestWhole
	// and "one". Not run: a.TestSkip and TestWhole/two, in neither place.
	if res.Result != passed || res.Machine != machineRan || res.Passed != 12 || res.Failed != 0 || res.NotRun != 2 {
		t.Errorf("the result: %+v\n%s", res, out.Log)
	}
	_, notRun, _ := strings.Cut(out.Log, "== not run in the machine (2)\n")
	for _, want := range []string{"example.test/m/a TestSkip: ", "no podman here", "example.test/m/m TestWhole/two: ", "no jq"} {
		if !strings.Contains(notRun, want) {
			t.Errorf("no %q in:\n%s", want, out.Log)
		}
	}
	spawns := h.machineTasks()
	if len(spawns) != 1 {
		t.Fatalf("the machines: %v", spawns)
	}
	if s := spawns[0]; s["realm"] != "machine" || s["image"] != "gate-machine" || fmt.Sprint(s["devices"]) != "[kvm]" || s["env"] != nil {
		t.Errorf("the machine: %v", s)
	}
	h.tasks.mu.Lock()
	defer h.tasks.mu.Unlock()
	for _, spawn := range h.tasks.spawns {
		if spawn["realm"] != "machine" && spawn["devices"] != nil {
			t.Errorf("a task with a device: %v", spawn)
		}
	}
}

// The rule for flakes of the machine is that of the suite.
func TestATestThatFailsInTheMachine(t *testing.T) {
	h := newMachineHarness(t, nil)
	once := func(name string) string {
		return inMachine("m", fmt.Sprintf(`
func %s(t *testing.T) {
	skip(t)
	if f, err := os.OpenFile(%q, os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		f.Close()
		t.Error("the first time")
	}
}
`, name, filepath.Join(h.marks, "machine"+name)))
	}
	h.commit("main", map[string]string{"m/m_test.go": once("TestOld")})
	h.mark("machineTestOld")
	old := h.commit("change", map[string]string{"x": "x"})
	h.unmark("machineTestOld")
	res := h.check(t, old, false)
	if res.Result != passed || !slices.Equal(names(res.Flaky), []string{"example.test/m/m TestOld"}) || res.Failed != 1 {
		t.Errorf("a test of main: %+v", res)
	}
	fresh := h.commit("fresh", map[string]string{"m/m_test.go": once("TestNew")})
	res = h.check(t, fresh, false)
	if res.Result != failed || len(res.Failures) != 1 || !res.Failures[0].NewFlaky || !strings.Contains(res.Failures[0].Text, "the first time") {
		t.Errorf("a new test: %+v", res)
	}
	always := h.commit("always", map[string]string{"m/m_test.go": inMachine("m", `
func TestBad(t *testing.T) {
	skip(t)
	t.Error("always")
}
`)})
	res = h.check(t, always, false)
	if res.Result != failed || len(res.Flaky) != 0 || !slices.Equal(names(res.Failures), []string{"example.test/m/m TestBad"}) || res.Failures[0].NewFlaky {
		t.Errorf("a test that fails twice: %+v", res)
	}
}

// A panic ends the test binary in the machine too, and gives no second try.
func TestAPanicInTheMachineFailsTheCommit(t *testing.T) {
	h := newMachineHarness(t, nil)
	id := h.commit("change", map[string]string{"m/m_test.go": inMachine("m", `
func TestBoom(t *testing.T) {
	skip(t)
	panic("boom")
}

func TestNever(t *testing.T) { skip(t) }
`)})
	res := h.check(t, id, false)
	if res.Result != failed || len(res.Flaky) != 0 || !slices.Contains(names(res.Failures), "example.test/m/m TestBoom") || res.NotRun != 2 {
		t.Errorf("the result: %+v", res)
	}
	if got := h.commandsOf(t); strings.Count(got, " -p example.test/m/m ") != 1 {
		t.Errorf("the commands:\n%s", got)
	}
}

// A machine that cannot say what each test did gives no result, and never a
// pass.
func TestAMachineThatCannotTellIsABrokenRun(t *testing.T) {
	needs := inMachine("m", "\nfunc TestNeeds(t *testing.T) { skip(t) }\n\nfunc TestToo(t *testing.T) { skip(t) }\n")
	for name, c := range map[string]struct {
		driver, test, want string
	}{
		"no machine":    {want: "holds no machine"},
		"does not boot": {driver: "#!/bin/sh\nexit 1\n", want: "the driver ended: exit status 1"},
		"ends early":    {driver: "#!/bin/sh\nexit 0\n", want: "ended before its script did"},
		// The script ends, and the output lacks each line of one test.
		"no line": {driver: standinDriver + `
for f in pathlib.Path(os.environ["GATE_OUT"], "out").glob("*.json"):
    f.write_text("".join(l for l in f.read_text().splitlines(True) if "TestToo" not in l))
`, want: "no line of example.test/m/m TestToo"},
		"no output": {driver: standinDriver + `
for f in pathlib.Path(os.environ["GATE_OUT"], "out").glob("*"):
    f.unlink()
`, want: "no output"},
		"killed": {test: inMachine("m", `
func TestNeeds(t *testing.T) {
	skip(t)
	p, _ := os.FindProcess(os.Getpid())
	p.Kill()
	select {}
}
`), want: "no end"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newMachineHarness(t, nil)
			switch {
			case name == "no machine":
				os.RemoveAll(filepath.Join(h.cfg.MachineFiles, "driver"))
			case c.driver != "":
				h.driver(t, c.driver)
			}
			id := h.commit("change", map[string]string{"m/m_test.go": cmp.Or(c.test, needs)})
			_, err := h.g.check(t.Context(), checkInput{Commit: id})
			if e, ok := err.(*service.Error); !ok || e.Code != service.Unavailable || !strings.Contains(e.Message, c.want) {
				t.Errorf("Check: %v, want %q", err, c.want)
			}
			if l, _ := h.g.list(t.Context(), none{}); len(l.Results) != 0 {
				t.Errorf("List: %+v", l)
			}
		})
	}
}

// A machine that has no end at its deadline is a run that could not tell.
func TestTheMachineEndsAtTheDeadline(t *testing.T) {
	machine, run, out := t.TempDir(), t.TempDir(), t.TempDir()
	h := &harness{cfg: config{MachineFiles: machine}}
	h.driver(t, "#!/bin/sh\nsleep 60 &\nwait\n")
	began := time.Now()
	rep := runMachine(context.Background(), run, out, machine, began.Add(time.Second))
	if !strings.Contains(rep.Broken, "no end at the limit of the run") || time.Since(began) > 30*time.Second {
		t.Errorf("after %v: %q", time.Since(began), rep.Broken)
	}
}

// The machine runs beside the suite when the memory that binds the gate holds
// both, and else after it.
func TestTheMachineRunsBesideTheSuiteWhenTheMemoryHoldsBoth(t *testing.T) {
	for name, c := range map[string]struct {
		limits realms
		beside bool
	}{
		"28G":                 {realms{"": 28 << 30, "suite": 16 << 30, "machine": 8 << 30}, true},
		"20G":                 {realms{"": 20 << 30, "suite": 16 << 30, "machine": 8 << 30}, false},
		"a realm of no limit": {realms{"": 28 << 30, "suite": 16 << 30, "machine": 0}, false},
	} {
		t.Run(name, func(t *testing.T) {
			h := newMachineHarness(t, c.limits)
			release := make(chan struct{})
			h.tasks.mu.Lock()
			h.tasks.holdOf = map[string]chan struct{}{"suite": release}
			h.tasks.mu.Unlock()
			id := h.git("rev-parse", "main")
			answer := make(chan Result, 1)
			go func() { answer <- h.check(t, id, false) }()
			await(t, "suite", func() bool { return h.tasks.started() >= 1 })
			if c.beside {
				await(t, "machine beside the suite", func() bool { return len(h.machineTasks()) == 1 })
			} else {
				time.Sleep(500 * time.Millisecond)
				if n := len(h.machineTasks()); n != 0 {
					t.Errorf("%d machines beside the suite", n)
				}
			}
			close(release)
			if res := <-answer; res.Result != passed || len(h.machineTasks()) != 1 {
				t.Errorf("the result: %+v", res)
			}
		})
	}
}

// A new start of the gate joins the machine that is under way.
func TestANewStartJoinsTheMachine(t *testing.T) {
	h := newMachineHarness(t, nil)
	release := make(chan struct{})
	h.tasks.holdOf = map[string]chan struct{}{"machine": release}
	id := h.git("rev-parse", "main")
	ctx, cancel := context.WithCancel(t.Context())
	go h.g.check(ctx, checkInput{Commit: id})
	await(t, "machine", func() bool { return len(h.machineTasks()) == 1 })
	cancel()
	h.stop()
	h.start(t)
	close(release)
	if res := h.check(t, id, false); res.Result != passed || res.Machine != machineRan || h.tasks.started() != 2 {
		t.Errorf("the result: %+v, %d tasks", res, h.tasks.started())
	}
}

// A run that breaks leaves no machine behind, and the next run has its own.
func TestABrokenRunLeavesNoMachine(t *testing.T) {
	h := newMachineHarness(t, nil)
	release := make(chan struct{})
	defer close(release)
	suite := make(chan struct{})
	h.tasks.holdOf = map[string]chan struct{}{"machine": release, "suite": suite}
	h.tasks.endOf = map[string]string{"suite": "stopped"}
	id := h.git("rev-parse", "main")
	answer := make(chan error, 1)
	go func() {
		_, err := h.g.check(t.Context(), checkInput{Commit: id})
		answer <- err
	}()
	await(t, "machine", func() bool { return len(h.machineTasks()) == 1 })
	close(suite)
	if err := <-answer; err == nil {
		t.Error("a run with no suite has a result")
	}
	await(t, "stop of the machine", func() bool {
		h.tasks.mu.Lock()
		defer h.tasks.mu.Unlock()
		return slices.ContainsFunc(h.tasks.stopped, func(label string) bool { return strings.HasSuffix(label, "-machine") })
	})
}

// A machine that the gate cannot start breaks the run, and leaves no suite
// that would write beside the next run.
func TestAMachineThatDoesNotStartLeavesNoSuite(t *testing.T) {
	h := newMachineHarness(t, nil)
	suite := make(chan struct{})
	defer close(suite)
	h.tasks.holdOf = map[string]chan struct{}{"suite": suite}
	h.tasks.refused = "machine"
	id := h.git("rev-parse", "main")
	if _, err := h.g.check(t.Context(), checkInput{Commit: id}); err == nil || !strings.Contains(err.Error(), "no device kvm") {
		t.Fatalf("Check: %v", err)
	}
	await(t, "stop of the suite", func() bool {
		h.tasks.mu.Lock()
		defer h.tasks.mu.Unlock()
		return len(h.tasks.tasks) == 0 && slices.ContainsFunc(h.tasks.stopped, func(label string) bool { return !strings.HasSuffix(label, "-machine") })
	})
}

// The machine gets the programs of the commit, and builds the images that hold
// them on the images of the operator.
func TestTheMachineGetsTheProgramsAndTheImagesOfTheCommit(t *testing.T) {
	standinCargo(t)
	h := newMachineHarness(t, nil)
	id := h.commit("change", merge(crate("tether", "sealab-tether", "x"), map[string]string{
		"cmd/sealab/main.go":             "package main\n\nfunc main() {}\n",
		"images/sealab/Containerfile":    "FROM scratch\n",
		"images/sealab/sealab.py":        "",
		"images/sealab/sealab-agy-login": "",
		"images/base/Containerfile":      "FROM debian AS lower\nRUN apt-get update\nCOPY --chmod=0644 sealab.py /py/sealab.py\n\nFROM lower\nCOPY sealab /bin/sealab\n",
		"m/m_test.go": inMachine("m", `
func TestNeeds(t *testing.T) {
	skip(t)
	for name, want := range map[string]string{"SEALAB_TEST_SEALAB_IMAGE": "localhost/sealab:dev", "SEALAB_TEST_TETHER": "", "SEALAB_TETHER_BIN": ""} {
		got := os.Getenv(name)
		if want != "" && got != want {
			t.Errorf("%s=%q", name, got)
		}
		if _, err := os.Stat(got); want == "" && err != nil {
			t.Errorf("%s=%q: %v", name, got, err)
		}
	}
	// The source and the programs are those of the machine, not of the run.
	if dir, _ := os.Getwd(); !strings.HasSuffix(dir, "/vm/inputs/src/m") || !strings.Contains(os.Getenv("SEALAB_TEST_TETHER"), "/vm/inputs/bin/") {
		t.Error(dir, os.Getenv("SEALAB_TEST_TETHER"))
	}
}
`),
	}))
	res := h.check(t, id, false)
	out, _ := h.g.log(t.Context(), commitInput{Commit: id})
	if res.Result != passed {
		t.Fatalf("%+v\n%s", res, out.Log)
	}
	commands := h.commandsOf(t)
	for _, want := range []string{"localhost/sealab:dev", "--from docker.io/library/ubuntu:24.04", "localhost/sealab-base:dev"} {
		if !strings.Contains(commands, want) {
			t.Errorf("no %q in:\n%s", want, commands)
		}
	}
	bases, _ := filepath.Glob(filepath.Join(h.cfg.VM, "*", "base"))
	if len(bases) != 1 {
		t.Fatal(bases)
	}
	const base = "FROM localhost/sealab-base-lower:dev\nCOPY --chmod=0644 sealab.py /py/sealab.py\nCOPY sealab /bin/sealab\n"
	if data, err := os.ReadFile(bases[0]); string(data) != base {
		t.Errorf("the Containerfile of the base: %q, %v", data, err)
	}
}

// A program of the commit that does not start in the machine is of a machine
// that is too old, and not of the commit.
func TestAProgramThatDoesNotStartInTheMachineBreaksTheRun(t *testing.T) {
	cargo := standinCargo(t)
	script, err := os.ReadFile(filepath.Join(cargo, "cargo"))
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(cargo, "cargo"), strings.Replace(string(script), "touch $CARGO_TARGET_DIR/release/sealab-${PWD##*/}", "echo '#!/no/such/loader' >$CARGO_TARGET_DIR/release/sealab-${PWD##*/}", 1))
	h := newMachineHarness(t, nil)
	id := h.commit("change", merge(crate("tether", "sealab-tether", "x"), map[string]string{"m/m_test.go": inMachine("m", "\nfunc TestNeeds(t *testing.T) { skip(t) }\n")}))
	_, err = h.g.check(t.Context(), checkInput{Commit: id})
	out, _ := h.g.log(t.Context(), commitInput{Commit: id})
	if err == nil || !strings.Contains(out.Log, "build the machine again") {
		t.Errorf("Check: %v\n%s", err, out.Log)
	}
}

// The machine gets the source as it was before any test of the suite ran.
func TestTheSourceOfTheMachineIsThatOfTheCommit(t *testing.T) {
	// The machine runs after the suite.
	h := newMachineHarness(t, realms{"": 20 << 30, "suite": 16 << 30, "machine": 8 << 30})
	h.commit("change", map[string]string{
		"m/link_test.go": inMachine("m", `
func TestNeeds(t *testing.T) {
	if os.Getenv("IN_MACHINE") == "" {
		os.WriteFile("left", nil, 0o600)
		t.Skip("podman is missing")
	}
	if _, err := os.Stat("left"); err == nil {
		t.Error("the machine has a file that the suite left")
	}
	if to, err := os.Readlink("link"); err != nil || to != "/nowhere" {
		t.Error("the link: ", to, err)
	}
}
`)})
	h.git("checkout", "-q", "change")
	if err := os.Symlink("/nowhere", filepath.Join(h.dir, "m", "link")); err != nil {
		t.Fatal(err)
	}
	h.git("add", "-A")
	h.git("commit", "-q", "-m", "link")
	id := h.git("rev-parse", "HEAD")
	h.git("checkout", "-q", "main")
	if res := h.check(t, id, false); res.Result != passed {
		out, _ := h.g.log(t.Context(), commitInput{Commit: id})
		t.Errorf("%+v\n%s", res, out.Log)
	}
}

// A package whose tests run in shards has one test binary and a batch for each
// shard that skipped a test. The directory of the root package is ".".
func TestTheSuiteGivesEachSkippedTestToTheMachine(t *testing.T) {
	dir := t.TempDir()
	const skips = "import \"testing\"\n\nfunc TestAbc(t *testing.T) { t.Skip() }\n\nfunc TestZ(t *testing.T) { t.Skip() }\n"
	for name, text := range map[string]string{
		"go.mod":                    "module example.test/m\n\ngo 1.27\n",
		"root_test.go":              "package m\n\n" + skips,
		"internal/linker/a_test.go": "package linker\n\n" + skips,
	} {
		put(t, filepath.Join(dir, srcDir, name), text)
	}
	if rep := runSuite(t.Context(), dir, true); rep.Broken != "" {
		t.Fatal(rep.Broken)
	}
	in := filepath.Join(dir, machineDir)
	if _, err := os.Stat(filepath.Join(in, doneFile)); err != nil {
		t.Error(err)
	}
	var got []string
	binaries := map[string]string{}
	files, _ := filepath.Glob(filepath.Join(in, "batch-*.json"))
	for _, file := range files {
		var b batch
		data, _ := os.ReadFile(file)
		if err := json.Unmarshal(data, &b); err != nil {
			t.Fatal(err)
		}
		for _, p := range b.Tests {
			for _, name := range p.Names {
				got = append(got, p.Dir+" "+name)
			}
			if old, ok := binaries[p.Package]; ok && old != p.Binary {
				t.Errorf("two binaries of %s", p.Package)
			}
			binaries[p.Package] = p.Binary
			if _, err := os.Stat(filepath.Join(in, p.Binary)); err != nil {
				t.Error(err)
			}
		}
	}
	slices.Sort(got)
	want := []string{". TestAbc", ". TestZ", "internal/linker TestAbc", "internal/linker TestZ"}
	// The rest job, and the two shards of the linker.
	if !slices.Equal(got, want) || len(files) != 3 || len(binaries) != 2 {
		t.Errorf("%d batches, %v, %q", len(files), binaries, got)
	}
}

// A commit that fails before any test ends the machine at once, not at its
// deadline.
func TestACommitThatFailsEarlyHoldsNoMachine(t *testing.T) {
	h := newMachineHarness(t, nil)
	id := h.commit("change", map[string]string{"go.mod": "module example.test/m\n\nnonsense x\n"})
	res := h.check(t, id, false)
	if res.Result != failed || !slices.Equal(names(res.Failures), []string{" go.mod"}) || res.Machine != machineRan {
		t.Errorf("the result: %+v", res)
	}
}

// A test in a file that needs cgo is in the binary of the machine, in a package
// of such files alone and beside a file with no such line.
func TestATestThatNeedsCgoRunsInTheMachine(t *testing.T) {
	h := newMachineHarness(t, nil)
	const cgo = "//go:build cgo\n\n"
	id := h.commit("change", map[string]string{
		"m/m_test.go": cgo + inMachine("m", "\nfunc TestAlone(t *testing.T) { skip(t) }\n"),
		"p/p_test.go": inMachine("p", "\nfunc TestPlain(t *testing.T) { skip(t) }\n"),
		"p/c_test.go": cgo + "package p\n\nimport \"testing\"\n\nfunc TestCgo(t *testing.T) { skip(t) }\n",
	})
	res := h.check(t, id, false)
	// The 5 of main and these 3. Not run: a.TestSkip.
	if res.Result != passed || res.Passed != 8 || res.NotRun != 1 {
		out, _ := h.g.log(t.Context(), commitInput{Commit: id})
		t.Errorf("the result: %+v\n%s", res, out.Log)
	}
}

// The machine can boot before the builds of the suite end, and then it waits for
// the source.
func TestTheMachineWaitsForTheSource(t *testing.T) {
	cargo := standinCargo(t)
	script, err := os.ReadFile(filepath.Join(cargo, "cargo"))
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(cargo, "cargo"), strings.Replace(string(script), "build*) ", "build*) sleep 5; ", 1))
	h := newMachineHarness(t, nil)
	id := h.commit("change", merge(crate("tether", "sealab-tether", "x"), map[string]string{"m/m_test.go": inMachine("m", "\nfunc TestNeeds(t *testing.T) { skip(t) }\n")}))
	if res := h.check(t, id, false); res.Result != passed {
		out, _ := h.g.log(t.Context(), commitInput{Commit: id})
		t.Errorf("the result: %+v\n%s", res, out.Log)
	}
}

// A suite that ends with no source for the machine ends the machine too.
func TestTheMachineEndsWhenNoSourceComes(t *testing.T) {
	machine, run, out := t.TempDir(), t.TempDir(), t.TempDir()
	h := &harness{cfg: config{MachineFiles: machine}}
	h.driver(t, standinDriver)
	put(t, filepath.Join(run, machineDir, doneFile), "")
	if rep := runMachine(t.Context(), run, out, machine, time.Now().Add(30*time.Second)); rep.Broken != "" {
		t.Error(rep.Broken)
	}
}

// The machine waits for the end of the suite. The suite has one time limit, with
// a machine and without one, and the machine ends well after it, so that a test
// that hangs fails the commit and does not break the run.
func TestTheSuiteOfAMachineEndsBeforeIt(t *testing.T) {
	const want = 25 * time.Minute
	if machineLimit != 40*time.Minute {
		t.Errorf("the limit of the machine: %v", machineLimit)
	}
	for _, machine := range []bool{false, true} {
		dir, marks := t.TempDir(), filepath.Join(t.TempDir(), "limits")
		for name, text := range map[string]string{
			"go.mod": "module example.test/m\n\ngo 1.27\n",
			"internal/top/a_test.go": fmt.Sprintf(`package top

import (
	"flag"
	"fmt"
	"os"
	"testing"
)

func TestHeldByAgreesWithExplainOnRandomTrees(t *testing.T) {
	f, err := os.OpenFile(%q, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fmt.Fprintln(f, flag.Lookup("test.timeout").Value)
}
`, marks),
		} {
			put(t, filepath.Join(dir, srcDir, name), text)
		}
		if rep := runSuite(t.Context(), dir, machine); rep.Broken != "" || len(rep.Failures) > 0 {
			t.Fatal(rep.Broken, rep.Failures)
		}
		// The shard, and the run of the trees.
		data, _ := os.ReadFile(marks)
		if got := string(data); got != strings.Repeat(want.String()+"\n", 2) {
			t.Errorf("with machine %v: the limits %q, want %v", machine, got, want)
		}
	}
}
