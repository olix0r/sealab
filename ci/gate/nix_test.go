package main

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// standinQemu stands in for qemu and its machine: it unpacks the input disk,
// runs the job of the gate with a `nix` of the test, and writes the output
// disk. A file no-boot in the directory of the marks makes a machine that
// does not boot.
const standinQemu = `#!/bin/bash
set -eu
for a in "$@"; do
	case $a in
	file=*in.tar*) in=${a#file=}; in=${in%%,*} ;;
	file=*out.raw*) out=${a#file=}; out=${out%%,*} ;;
	file=*kept.qcow2*) disk=${a#file=}; disk=${disk%%,*} ;;
	esac
done
[ -e "$MARKS/no-boot" ] && exit 1
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/job" "$work/root/nix/store"
tar -xf "$in" -C "$work/job"
echo run >> "$disk"
mkdir -p "$work/root/nix/store/bash/bin"; : > "$work/root/nix/store/bash/bin/bash"
GATE_SH=/nix/store/bash/bin/bash GATE_JOB=$work/job GATE_OUT_DEV=$out GATE_ROOT=$work/root GATE_STATE=$MARKS/state bash "$work/job/job.sh"
`

// standinNix stands in for nix in the machine. The file fail-NAME in the
// directory of the marks makes the build of NAME fail: "always" always, and
// else once, and "then-hang" once and makes the next one hang. The file
// hang-NAME makes it hang, and "deaf" in it ignores SIGTERM. The file net makes each build fail as with no download. The
// build of a driver gives a driver that runs the file run-NAME of the marks.
const standinNix = `#!/bin/bash
set -eu
case $1 in
build) ;;
*) exit 0 ;;
esac
for a in "$@"; do
	case $a in
	path:*\#*) attr=${a#*\#} ;;
	--out-link) link=next ;;
	*) [ "${link-}" = next ] && link=$a || : ;;
	esac
done
name=${attr#checks.x86_64-linux.}
name=${name%.driver}
echo "$name" >> "$MARKS/built"
if [ -e "$MARKS/hang-$name" ]; then
	if grep -q deaf "$MARKS/hang-$name"; then trap '' TERM; fi
	exec sleep 60
fi
[ -e "$MARKS/net" ] && { [ "$(cat "$MARKS/net")" != later ] || [ "$(grep -cx "$name" "$MARKS/built")" -gt 1 ]; } && { echo "error: unable to download 'https://cache.nixos.org/x': Could not resolve host (6)" >&2; exit 1; }
if [ -e "$MARKS/net" ] && grep -q later "$MARKS/net"; then
	echo "error: the build of $name broke" >&2
	exit 1
fi
if [ -e "$MARKS/fail-$name" ]; then
	if grep -q then-hang "$MARKS/fail-$name"; then : > "$MARKS/hang-$name"; fi
	grep -q always "$MARKS/fail-$name" || rm "$MARKS/fail-$name"
	echo "error: the build of $name broke" >&2
	exit 1
fi
store=$GATE_ROOT/nix/store/$name-driver
mkdir -p "$store/bin"
printf '#!/bin/sh\nexec sh "%s/run-%s" "$@"\n' "$MARKS" "$name" > "$store/bin/nixos-test-driver"
chmod 555 "$store/bin/nixos-test-driver"
ln -s /nix/store/elsewhere "$store/link"
ln -sfn /nix/store/$name-driver "$link"
echo /nix/store/$name-driver
`

// nixHarness is a harness whose gate has the realms of the Nix checks, and
// stand-ins for qemu and the machine.
func nixHarness(t *testing.T, limits realms) (*harness, string) {
	t.Helper()
	old := nixPause
	nixPause = time.Millisecond
	t.Cleanup(func() { nixPause = old })
	h := newHarness(t)
	h.stop()
	if limits == nil {
		limits = realms{"": 28 << 30, "suite": 16 << 30, "nix": 16 << 30, "check": 12 << 30}
	}
	h.linker.Serve("/sys/realm", "h2c", limits)
	marks, tools, bin := t.TempDir(), t.TempDir(), t.TempDir()
	put(t, filepath.Join(tools, "qemu", "bin", "qemu-system-x86_64"), standinQemu)
	put(t, filepath.Join(tools, "qemu", "bin", "qemu-img"), "#!/bin/sh\nfor a; do last=$a; done\n: > \"$last\"\n")
	put(t, filepath.Join(bin, "nix"), standinNix)
	put(t, filepath.Join(bin, "nix-store"), "#!/bin/sh\nshift\nfor p; do echo \"$p\"; done\n")
	put(t, filepath.Join(bin, "nix-collect-garbage"), "#!/bin/sh\necho nix-collect-garbage \"$@\" >> \"$MARKS/built\"\n[ ! -e \"$MARKS/frees\" ] || echo 10 > \"$MARKS/used\"\n")
	put(t, filepath.Join(bin, "fstrim"), "#!/bin/sh\n")
	// The files used and inodes of the marks are what the machine says of its
	// store: the used bytes, and the used inodes in percent.
	put(t, filepath.Join(bin, "df"), `#!/bin/sh
case "$*" in
*ipcent*) echo IUse%; cat "$MARKS/inodes" 2>/dev/null || echo ' 1%' ;;
*) echo Used; cat "$MARKS/used" 2>/dev/null || echo 100 ;;
esac
`)
	for _, f := range []string{filepath.Join(tools, "qemu", "bin", "qemu-system-x86_64"), filepath.Join(tools, "qemu", "bin", "qemu-img"), filepath.Join(bin, "nix"), filepath.Join(bin, "nix-store"), filepath.Join(bin, "nix-collect-garbage"), filepath.Join(bin, "fstrim"), filepath.Join(bin, "df")} {
		if err := os.Chmod(f, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range nixNames {
		if c.driver {
			put(t, filepath.Join(marks, "run-"+c.name), "echo the driver of "+c.name+" ran\n")
		}
	}
	t.Setenv("MARKS", marks)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	disk := t.TempDir()
	put(t, filepath.Join(disk, "clean.qcow2"), "clean")
	h.cfg.Machine, h.cfg.VM = "machine", t.TempDir()
	h.cfg.Nix, h.cfg.Check, h.cfg.NixImage = "nix", "check", "nix"
	h.cfg.Job, h.cfg.Closure, h.cfg.NixOut, h.cfg.Disk, h.cfg.Tools = t.TempDir(), t.TempDir(), t.TempDir(), disk, tools
	// The realm of the drivers has the volume of the closure at its own path.
	h.cfg.CheckClosure = filepath.Join(t.TempDir(), "nix")
	if err := os.Symlink(h.cfg.Closure, h.cfg.CheckClosure); err != nil {
		t.Fatal(err)
	}
	h.start(t)
	return h, marks
}

// withFlake is the files of a change of the Nix files, on a main that has a
// flake.
func withFlake(h *harness) {
	files := tableModule()
	files["flake.nix"] = flakeOf(allChecks...)
	h.commit("main", files)
}

// spawned are the words of the command of each task in realm.
func (h *harness) spawned(realm string) (all []string) {
	h.tasks.mu.Lock()
	defer h.tasks.mu.Unlock()
	for _, spawn := range h.tasks.spawns {
		if spawn["realm"] == realm {
			all = append(all, spawn["label"].(string))
		}
	}
	return all
}

func count(marks, line string) int {
	data, _ := os.ReadFile(filepath.Join(marks, "built"))
	n := 0
	for l := range strings.Lines(string(data)) {
		if strings.TrimSuffix(l, "\n") == line {
			n++
		}
	}
	return n
}

var allChecks = []string{"nix:attrs-refused", "nix:dev-image", "nix:fragments", "nix:nixos", "nix:profile", "nix:runsc",
	"nix:sealab-tether-debug", "nix:sealab-tether-host", "nix:sealab-tether-two-machines", "nix:switch", "nix:tethers", "nix:work-env"}

// flakeOf is a flake.nix that defines the checks, each given as nix:NAME.
func flakeOf(checks ...string) string {
	text := "{\n"
	for _, c := range checks {
		text += "  checks.x86_64-linux." + strings.TrimPrefix(c, "nix:") + " = 1;\n"
	}
	return text + "}\n"
}

// A gate that is newer than a commit asks it for no check that it lacks.
func TestAWholeRunAsksForNoCheckThatTheCommitLacks(t *testing.T) {
	h, marks := nixHarness(t, nil)
	files := tableModule()
	files["flake.nix"] = flakeOf("nix:switch", "nix:sealab-tether-host")
	id := h.commit("main", files)
	res := h.check(t, id, false)
	if want := []string{"nix:sealab-tether-host", "nix:switch"}; res.Result != passed || !slices.Equal(res.Covers.Nix, want) {
		t.Errorf("%+v %+v", res, res.Covers)
	}
	if !slices.Contains(res.Covers.LeftOut, "nix:sealab-tether-debug") || count(marks, "sealab-tether-debug") != 0 {
		t.Errorf("left out: %q", res.Covers.LeftOut)
	}
}

func TestAWholeRunHasEachNixCheck(t *testing.T) {
	h, marks := nixHarness(t, nil)
	withFlake(h)
	id := h.git("rev-parse", "main")
	res := h.check(t, id, false)
	out, _ := h.g.log(t.Context(), commitInput{Commit: id})
	if res.Result != passed || !slices.Equal(res.Covers.Nix, allChecks) || len(res.Covers.Host) != 0 {
		t.Fatalf("%+v %+v\n%s", res, res.Covers, out.Log)
	}
	for _, name := range allChecks {
		if count(marks, strings.TrimPrefix(name, "nix:")) != 1 {
			t.Errorf("%s was not built once\n%s", name, out.Log)
		}
	}
	// Five of them have a driver to run.
	if got := h.spawned("check"); len(got) != 5 || !strings.Contains(out.Log, "the driver of tethers ran") {
		t.Errorf("the checks: %q\n%s", got, out.Log)
	}
	if got := h.spawned("nix"); len(got) != 1 {
		t.Errorf("the builds: %q", got)
	}
	h.tasks.mu.Lock()
	defer h.tasks.mu.Unlock()
	for _, spawn := range h.tasks.spawns {
		if r := spawn["realm"]; r == "nix" || r == "check" {
			if spawn["image"] != "nix" || !slices.Equal(spawn["devices"].([]any), []any{"kvm"}) || spawn["network"] != nil {
				t.Errorf("the task: %v", spawn)
			}
		}
	}
}

// A change that runs everything has the Nix checks only when they build or read
// a file of it. A call with full has them in each case.
func TestAWholeRunHasTheNixChecksOnlyForWhatTheyRead(t *testing.T) {
	h, _ := nixHarness(t, nil)
	files := tableModule()
	files["flake.nix"] = flakeOf(allChecks...)
	files["images/x/Containerfile"], files["images/agent/Containerfile"], files["ci/gate/gate.go"] = "FROM x\n", "FROM x\n", lib("gate")
	files["d/d.go"], files["cmd/p/p_test.go"] = lib("d")+"\n// y\n", oneTest("main", "TestOfP", "d")
	files["cmd/p/main.go"] = "package main\n\nimport _ \"example.test/m/b\"\n\nfunc main() {}\n"
	h.commit("main", files)
	for _, c := range []struct {
		name  string
		files map[string]string
		gone  []string
		nix   bool
	}{
		{name: "the gate alone", files: map[string]string{"ci/gate/gate.go": lib("gate") + "\n// x\n"}},
		{name: "an image alone", files: map[string]string{"images/x/Containerfile": "FROM y\n"}},
		{name: "code that no program holds", files: map[string]string{"images/x/Containerfile": "FROM y\n", "c/c.go": lib("c") + "\n// x\n"}},
		{name: "a test of code that a program holds", files: map[string]string{"images/x/Containerfile": "FROM y\n", "a/x_test.go": oneTest("a", "TestA")}},
		{name: "a test of a program", files: map[string]string{"images/x/Containerfile": "FROM y\n", "cmd/p/x_test.go": oneTest("main", "TestP")}, nix: true},
		{name: "a package that only the tests of a program hold", files: map[string]string{"images/x/Containerfile": "FROM y\n", "d/d.go": lib("d")}, nix: true},
		{name: "a recipe", files: map[string]string{"images/x/Containerfile": "FROM y\n", "nix/x.nix": "{}\n"}, nix: true},
		{name: "an image that a recipe reads", files: map[string]string{"images/agent/Containerfile": "FROM y\n"}, nix: true},
		{name: "code that a program holds through another package", files: map[string]string{"images/x/Containerfile": "FROM y\n", "a/a.go": lib("a") + "\n// x\n"}, nix: true},
		{name: "a file that such code can embed", files: map[string]string{"b/sub/page.html": "x\n"}, nix: true},
		{name: "a file of such code that is gone", files: map[string]string{"images/x/Containerfile": "FROM y\n"}, gone: []string{"a/extra.go"}, nix: true},
	} {
		res := h.check(t, h.change(t, c.files, c.gone...), false)
		want, left := 0, len(allChecks)
		if c.nix {
			want, left = len(allChecks), 0
		}
		skipped := 0
		for _, word := range res.Covers.LeftOut {
			if strings.HasPrefix(word, "nix:") {
				skipped++
			}
		}
		if !res.Covers.Whole || len(res.Covers.Nix) != want || skipped != left || (res.Covers.NoNix == "") != c.nix {
			t.Errorf("%s: %+v", c.name, res.Covers)
		}
	}
	id := h.change(t, map[string]string{"images/x/Containerfile": "FROM z\n"})
	h.check(t, id, false)
	res, err := h.g.check(t.Context(), checkInput{Commit: id, Full: true})
	if err != nil || !slices.Equal(res.Covers.Nix, allChecks) || res.Covers.NoNix != "" {
		t.Errorf("full: %+v, %v", res.Covers, err)
	}
}

// Each file that a recipe of the repository names beside the Go code is in
// nixPaths, or a new one would have no Nix check.
func TestTheNixPathsNameWhatTheRecipesRead(t *testing.T) {
	recipes, _ := filepath.Glob("../../nix/*.nix")
	if len(recipes) == 0 {
		t.Fatal("no recipe")
	}
	recipes = append(recipes, "../../flake.nix")
	// The directories of the Go code, its files at the root, and CHANGES.md.
	code := []string{"cmd", "internal", "service", "changes.go", "units.go", "CHANGES.md"}
	name := regexp.MustCompile(`\.\./([A-Za-z][\w./-]*)`)
	// flake.nix is at the root, so its paths start there.
	atRoot := regexp.MustCompile(`\./([A-Za-z][\w./-]*)`)
	for _, recipe := range recipes {
		text, err := os.ReadFile(recipe)
		if err != nil {
			t.Fatal(err)
		}
		paths := name
		if filepath.Base(recipe) == "flake.nix" {
			paths = atRoot
		}
		for _, m := range paths.FindAllStringSubmatch(string(text), -1) {
			file := m[1]
			if !slices.Contains(code, file) && !slices.ContainsFunc(nixPaths, func(p string) bool { return matches(p, file) || p == file+"/" }) {
				t.Errorf("%s names %s, which is not in nixPaths", recipe, file)
			}
		}
	}
}

// Two test drivers run at one time, and no third beside them.
func TestTwoTestDriversRunAtOneTime(t *testing.T) {
	h, marks := nixHarness(t, nil)
	withFlake(h)
	// Each driver notes how many run with it. The first waits for a second.
	for _, c := range nixNames {
		if !c.driver {
			continue
		}
		wait := ""
		if c.name == "nixos" {
			wait = "i=0; while [ $(ls \"$MARKS/live\" | wc -l) -lt 2 ] && [ $i -lt 300 ]; do i=$((i+1)); sleep 0.1; done\n"
		}
		put(t, filepath.Join(marks, "run-"+c.name), "mkdir -p \"$MARKS/live\"; : > \"$MARKS/live/"+c.name+"\"\n"+wait+
			"ls \"$MARKS/live\" | wc -l >> \"$MARKS/count\"; sleep 0.3; rm \"$MARKS/live/"+c.name+"\"\n")
	}
	res := h.check(t, h.git("rev-parse", "main"), false)
	data, _ := os.ReadFile(filepath.Join(marks, "count"))
	counts := strings.Fields(string(data))
	if res.Result != passed || len(counts) != 5 || !slices.Contains(counts, "2") || slices.Max(counts) != "2" {
		t.Errorf("%s, drivers at one time: %q", res.Result, counts)
	}
}

func TestAChangeThatNeedsNoNixStartsNothingOfIt(t *testing.T) {
	h, _ := nixHarness(t, nil)
	withFlake(h)
	res := h.check(t, h.change(t, map[string]string{"docs/note.md": "x"}), false)
	if res.Result != passed || res.Covers.Whole || len(res.Covers.Nix) != 0 || len(h.spawned("nix"))+len(h.spawned("check")) != 0 {
		t.Errorf("%+v %+v", res, res.Covers)
	}
	if !slices.Contains(res.Covers.LeftOut, "nix:tethers") {
		t.Errorf("left out: %v", res.Covers.LeftOut)
	}
}

func TestARowRunsTheNixChecksThatItNames(t *testing.T) {
	h, marks := nixHarness(t, nil)
	withFlake(h)
	id := h.change(t, map[string]string{"tether/x": "x"})
	res := h.check(t, id, false)
	want := []string{"nix:sealab-tether", "nix:tethers"}
	if res.Result != passed || !slices.Equal(res.Covers.Nix, want) || count(marks, "sealab-tether") != 1 || count(marks, "profile") != 0 {
		t.Errorf("%+v %+v", res, res.Covers)
	}
	if got := h.spawned("check"); len(got) != 1 || !strings.HasSuffix(got[0], "-check-tethers") {
		t.Errorf("the checks: %q", got)
	}
}

func TestAFailedNixBuildOrCheckFailsTheCommit(t *testing.T) {
	h, marks := nixHarness(t, nil)
	withFlake(h)
	// A check of main fails once, and a build of main always.
	put(t, filepath.Join(marks, "run-tethers"), "[ -e \"$MARKS/second\" ] && exit 0; touch \"$MARKS/second\"; echo the first time of tethers; exit 1\n")
	res := h.check(t, h.change(t, map[string]string{"tether/a": "1"}), false)
	if res.Result != passed || !slices.Equal(names(res.Flaky), []string{"nix:tethers "}) {
		t.Errorf("a flake: %+v", res)
	}
	if got := h.spawned("check"); len(got) != 2 || !strings.Contains(got[1], "-again-") {
		t.Errorf("the checks: %q", got)
	}
	put(t, filepath.Join(marks, "fail-tethers"), "always")
	res = h.check(t, h.change(t, map[string]string{"tether/b": "1"}), false)
	if res.Result != failed || !slices.Equal(names(res.Failures), []string{"nix:tethers "}) || !strings.Contains(res.Failures[0].Text, "the build of tethers broke") || res.Failures[0].NewFlaky {
		t.Errorf("a build that fails twice: %+v", res)
	}
	// A driver that fails twice fails the commit.
	os.Remove(filepath.Join(marks, "fail-tethers"))
	put(t, filepath.Join(marks, "run-tethers"), "echo tethers broke for good; exit 1\n")
	res = h.check(t, h.change(t, map[string]string{"tether/d": "1"}), false)
	if res.Result != failed || !slices.Equal(names(res.Failures), []string{"nix:tethers "}) || !strings.Contains(res.Failures[0].Text, "tethers broke for good") || len(res.Flaky) != 0 {
		t.Errorf("a driver that fails twice: %+v", res)
	}
	put(t, filepath.Join(marks, "run-tethers"), "exit 0\n")
	// A check that main lacks, which fails once, is a new flake.
	put(t, filepath.Join(marks, "fail-sealab-tether"), "once")
	res = h.check(t, h.change(t, map[string]string{"tether/c": "1"}), false)
	if res.Result != failed || len(res.Failures) != 1 || !res.Failures[0].NewFlaky || res.Failures[0].Package != "nix:sealab-tether" {
		t.Errorf("a new flake: %+v", res)
	}
}

func TestADownloadOrABootThatDoesNotAnswerGivesNoResult(t *testing.T) {
	for name, c := range map[string]struct{ mark, text, want string }{
		"no download": {"net", "", "in 3 tries: error: unable to download"},
		// The build fails, and its second try finds no download.
		"no download at the second try": {"net", "later", "unable to download"},
		"no boot":                       {"no-boot", "", "did not boot"},
	} {
		t.Run(name, func(t *testing.T) {
			h, marks := nixHarness(t, nil)
			withFlake(h)
			put(t, filepath.Join(marks, c.mark), c.text)
			want := c.want
			_, err := h.g.check(t.Context(), checkInput{Commit: h.change(t, map[string]string{"tether/a": "1"})})
			if e, ok := err.(*service.Error); !ok || e.Code != service.Unavailable || !strings.Contains(e.Message, want) {
				t.Errorf("Check: %v, want %q", err, want)
			}
			if l, _ := h.g.list(t.Context(), none{}); len(l.Results) != 0 {
				t.Errorf("List: %+v", l)
			}
		})
	}
}

// The build runs beside what the memory of the gate holds.
func TestTheBuildWaitsForTheMemory(t *testing.T) {
	for name, c := range map[string]struct {
		own, nix uint64
		beside   bool
	}{
		"28G": {28 << 30, 16 << 30, false},
		"64G": {64 << 30, 16 << 30, true},
		// The build fits beside the suite, and a driver does not.
		"a driver larger than the build": {28 << 30, 8 << 30, false},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := nixHarness(t, realms{"": c.own, "suite": 16 << 30, "nix": c.nix, "check": 12 << 30})
			withFlake(h)
			release := make(chan struct{})
			h.tasks.mu.Lock()
			h.tasks.holdOf = map[string]chan struct{}{"suite": release}
			h.tasks.mu.Unlock()
			id := h.git("rev-parse", "main")
			answer := make(chan Result, 1)
			go func() {
				defer close(answer)
				answer <- h.check(t, id, false)
			}()
			await(t, "suite", func() bool { return h.tasks.started() >= 1 })
			if c.beside {
				await(t, "build beside the suite", func() bool { return len(h.spawned("nix")) == 1 })
			} else {
				time.Sleep(500 * time.Millisecond)
				if n := len(h.spawned("nix")); n != 0 {
					t.Errorf("%d builds beside the suite", n)
				}
			}
			close(release)
			if res := <-answer; res.Result != passed || len(h.spawned("nix")) != 1 {
				t.Errorf("the result: %+v", res)
			}
		})
	}
}

// The build gets the source of the commit from the gate, and not from the
// volume of the runs, which a test can write.
func TestTheBuildGetsTheSourceFromTheGate(t *testing.T) {
	h, _ := nixHarness(t, nil)
	withFlake(h)
	id := h.commit("change", map[string]string{
		"nix/x.nix":       "of the commit",
		"a/write_test.go": "package a\n\nimport (\"os\"; \"testing\")\n\nfunc TestWrites(t *testing.T) { os.WriteFile(\"../nix/x.nix\", []byte(\"of a test\"), 0o600) }\n",
	})
	res := h.check(t, id, false)
	data, err := os.ReadFile(filepath.Join(h.cfg.Job, "src.tar"))
	if res.Result != passed || err != nil {
		t.Fatal(res, err)
	}
	for r := tar.NewReader(bytes.NewReader(data)); ; {
		hdr, err := r.Next()
		if err != nil {
			t.Fatal("no nix/x.nix in the source: ", err)
		}
		if hdr.Name == "nix/x.nix" {
			var b bytes.Buffer
			b.ReadFrom(r)
			if b.String() != "of the commit" {
				t.Errorf("the source: %q", b.String())
			}
			return
		}
	}
}

// A gate that lacks a realm of the Nix checks leaves them for the host, and
// says so.
func TestAGateWithNoNixRealmLeavesTheChecksForTheHost(t *testing.T) {
	for name, c := range map[string]realms{
		"neither":  {"": 28 << 30, "suite": 16 << 30},
		"no nix":   {"": 28 << 30, "suite": 16 << 30, "check": 12 << 30},
		"no check": {"": 28 << 30, "suite": 16 << 30, "nix": 16 << 30},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := nixHarness(t, c)
			withFlake(h)
			res := h.check(t, h.change(t, map[string]string{"tether/a": "1"}), false)
			if res.Result != passed || len(res.Covers.Nix) != 0 || !slices.Contains(res.Covers.Host, "`nix:tethers`: the gate has no realm for it") || len(h.spawned("nix")) != 0 {
				t.Errorf("%+v %+v", res, res.Covers)
			}
		})
	}
}

// The store disk starts from the clean one when it is over its bound, or when
// the run before did not end it.
func TestTheStoreDiskStartsAgain(t *testing.T) {
	defer func(old int64) { diskBound = old }(diskBound)
	diskBound = 1 << 20
	tools := t.TempDir()
	put(t, filepath.Join(tools, "qemu", "bin", "qemu-img"), "#!/bin/sh\nfor a; do last=$a; done\necho new > \"$last\"\n")
	os.Chmod(filepath.Join(tools, "qemu", "bin", "qemu-img"), 0o700)
	for name, c := range map[string]struct {
		size  int
		dirty bool
		want  string
	}{"kept": {10, false, "old"}, "over": {2 << 20, false, "new"}, "stopped": {10, true, "new"}} {
		t.Run(name, func(t *testing.T) {
			disk := t.TempDir()
			put(t, filepath.Join(disk, "clean.qcow2"), "clean")
			put(t, filepath.Join(disk, "kept.qcow2"), "old"+strings.Repeat("x", c.size))
			if c.dirty {
				put(t, filepath.Join(disk, dirtyFile), "")
			}
			kept, err := storeDisk(t.Context(), tools, disk)
			if err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(kept)
			if !strings.HasPrefix(string(data), c.want) {
				t.Errorf("the disk starts with %.3q, want %q", data, c.want)
			}
			if _, err := os.Stat(filepath.Join(disk, dirtyFile)); err != nil {
				t.Error("no mark of a run that is under way: ", err)
			}
		})
	}
}

// The machine writes the tar of its output, and it writes nothing outside the
// closure, whatever the tar says.
func TestTheClosureStaysInItsDirectory(t *testing.T) {
	out := t.TempDir()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	add := func(h *tar.Header, data string) {
		h.Size, h.Mode = int64(len(data)), 0o644
		w.WriteHeader(h)
		w.Write([]byte(data))
	}
	add(&tar.Header{Name: "gate/a.status", Typeflag: tar.TypeReg}, "0")
	add(&tar.Header{Name: "nix/store/p/f", Typeflag: tar.TypeReg}, "f")
	add(&tar.Header{Name: "nix/store/p/out", Typeflag: tar.TypeSymlink, Linkname: out}, "")
	add(&tar.Header{Name: "nix/store/p/out/escaped", Typeflag: tar.TypeReg}, "x")
	add(&tar.Header{Name: "nix/store/../../escaped", Typeflag: tar.TypeReg}, "x")
	w.Close()
	closure := t.TempDir()
	files, err := unpack(&buf, closure)
	if err == nil {
		t.Error("an entry outside the closure gave no error")
	}
	if _, err := os.Stat(filepath.Join(out, "escaped")); err == nil {
		t.Error("the link led outside")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(closure), "escaped")); err == nil {
		t.Error("the path led outside")
	}
	if files["a.status"] != "0" {
		t.Error("the files of the gate: ", files)
	}
}

// A machine of a driver sees the modes of the store, and each of its processes
// enters a directory of it.
func TestEachDirectoryOfTheClosureIsOpenToAll(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0o022))
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	w.WriteHeader(&tar.Header{Name: "nix/store/p/", Typeflag: tar.TypeDir, Mode: 0o555})
	w.WriteHeader(&tar.Header{Name: "nix/store/p/bin/f", Typeflag: tar.TypeReg, Mode: 0o555})
	w.Close()
	closure := t.TempDir()
	if _, err := unpack(&buf, closure); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"store", "store/p", "store/p/bin"} {
		info, err := os.Stat(filepath.Join(closure, dir))
		if err != nil || info.Mode().Perm() != 0o755 {
			t.Errorf("%s: %v %v", dir, info.Mode(), err)
		}
	}
}

// A driver has the closure at the path of the volume in its own realm.
func TestACheckHasTheClosureAtThePathOfItsRealm(t *testing.T) {
	h, _ := nixHarness(t, nil)
	withFlake(h)
	var mu sync.Mutex
	var got []string
	h.tasks.after = func(args []string) {
		if args[0] == "check" {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, args[1])
		}
	}
	h.check(t, h.change(t, map[string]string{"tether/a": "1"}), false)
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(got, []string{h.cfg.CheckClosure}) {
		t.Errorf("the closure of the checks: %q, want %q", got, h.cfg.CheckClosure)
	}
}

// A driver can write the report of its task. The gate takes from it only
// whether the check failed, and one text.
func TestAForgedReportOfACheckGetsOneSecondTry(t *testing.T) {
	h, _ := nixHarness(t, nil)
	withFlake(h)
	forged := report{}
	for range 20 {
		forged.Failures = append(forged.Failures, failure{testName: testName{"nix:other", "x"}, Text: strings.Repeat("y", 3*maxText)})
	}
	h.tasks.after = func(args []string) {
		if args[0] == "check" {
			writeJSON(args[2], reportFile, forged)
		}
	}
	res := h.check(t, h.change(t, map[string]string{"tether/a": "1"}), false)
	if got := h.spawned("check"); len(got) != 2 {
		t.Errorf("the checks: %d", len(got))
	}
	if !slices.Equal(names(res.Failures), []string{"nix:tethers "}) || len(res.Failures[0].Text) > maxText+len("…") {
		t.Errorf("the failures: %q", names(res.Failures))
	}
}

// A download that does not answer gives no result, and a build that reaches
// for the network in the sandbox fails.
func TestWhichLogOfABuildSaysThatADownloadDidNotAnswer(t *testing.T) {
	const mirror = "\nerror: cannot download source.tar.gz from any mirror"
	const proxy = `sealab-go-modules> go: golang.org/x/net@v0.1.0: Get "https://proxy.golang.org/golang.org/x/net/@v/v0.1.0.mod": `
	for log, network := range map[string]bool{
		proxy + "dial tcp: lookup proxy.golang.org: no such host":                             true,
		proxy + "dial tcp 1.2.3.4:443: i/o timeout":                                           true,
		"go: x@v1: reading https://proxy.golang.org/x/@v/v1.mod: 502 Bad Gateway":             true,
		"go: x@v1: reading https://proxy.golang.org/x/@v/v1.mod: 404 Not Found":               false,
		"error: unable to download 'https://x': Transferred a partial file (18)":              true,
		"source> curl: (18) transfer closed" + mirror:                                         true,
		"source> curl: (6) Could not resolve host: x" + mirror:                                true,
		"source> curl: (22) The requested URL returned error: 503" + mirror:                   true,
		"source> curl: (22) The requested URL returned error: 404" + mirror:                   false,
		"sealab-tether> curl: (6) Could not resolve host: example.com":                        false,
		`a_test.go:9: Get "https://example.com/": dial tcp: lookup example.com: no such host`: false,
	} {
		rep := report{}
		said := map[string]string{"a.1.status": "1", "a.1.log": log, "a.2.status": "1", "a.2.log": log}
		if err := judgeBuild(io.Discard, &rep, said, t.TempDir(), []nixName{{name: "a"}}); err != nil {
			t.Fatal(err)
		}
		if (rep.Network != "") != network || (len(rep.Failures) != 0) == network {
			t.Errorf("%q: network %q, %d failures", log, rep.Network, len(rep.Failures))
		}
	}
}

// A build that meets its limit fails its name, with no second try, also when it
// ignores SIGTERM.
func TestABuildWithNoEndFailsItsName(t *testing.T) {
	for name, mark := range map[string]string{"ends at SIGTERM": "", "ignores SIGTERM": "deaf"} {
		t.Run(name, func(t *testing.T) {
			h, marks := nixHarness(t, nil)
			withFlake(h)
			t.Setenv("GATE_TRY", "1")
			t.Setenv("GATE_GRACE", "1")
			put(t, filepath.Join(marks, "hang-sealab-tether"), mark)
			began := time.Now()
			res := h.check(t, h.change(t, map[string]string{"tether/a": "1"}), false)
			if res.Result != failed || !slices.Equal(names(res.Failures), []string{"nix:sealab-tether "}) || !strings.Contains(res.Failures[0].Text, "no end at its limit of 40 minutes") {
				t.Errorf("the result: %+v", res)
			}
			if took := time.Since(began); took > 30*time.Second {
				t.Errorf("the build ends after %v", took)
			}
			if n := count(marks, "sealab-tether"); n != 1 {
				t.Errorf("%d builds of sealab-tether", n)
			}
		})
	}
}

// failingTest is a Go test that main lacks and that fails each time.
const failingTest = "package a\n\nimport \"testing\"\n\nfunc TestFails(t *testing.T) { t.Fatal(\"no\") }\n"

// The builds of a run have one limit together, so the job of the machine comes
// to its end. A build whose last try this limit cut did not fail, and the run
// has no result unless a check or a test failed and did not pass alone.
func TestTheBuildsOfARunHaveOneLimitTogether(t *testing.T) {
	for name, c := range map[string]struct {
		marks map[string]string
		// files is the change, and nil for a whole run of main.
		files map[string]string
		// failures are those of the result, and nil for a run with no result.
		failures []string
	}{
		"no build failed": {map[string]string{"hang-tethers": ""}, map[string]string{"tether/a": "1"}, nil},
		"a build failed": {map[string]string{"hang-tethers": "", "fail-sealab-tether": "always"},
			map[string]string{"tether/a": "1"}, []string{"nix:sealab-tether "}},
		"a build failed and then passed": {map[string]string{"hang-tethers": "", "fail-sealab-tether": "once"},
			map[string]string{"tether/a": "1"}, nil},
		"the second try had no time": {map[string]string{"fail-sealab-tether": "then-hang"}, map[string]string{"tether/a": "1"}, nil},
		"a check failed":             {map[string]string{"hang-tethers": "", "run-nixos": "exit 1\n"}, nil, []string{"nix:nixos "}},
		"a Go test failed": {map[string]string{"hang-tethers": ""}, map[string]string{"tether/a": "1", "a/fail_test.go": failingTest},
			[]string{"example.test/m/a TestFails"}},
	} {
		t.Run(name, func(t *testing.T) {
			h, marks := nixHarness(t, nil)
			withFlake(h)
			t.Setenv("GATE_BUDGET", "4")
			for file, text := range c.marks {
				put(t, filepath.Join(marks, file), text)
			}
			id := h.git("rev-parse", "main")
			if c.files != nil {
				id = h.change(t, c.files)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			res, err := h.g.check(ctx, checkInput{Commit: id})
			if c.failures != nil {
				if err != nil || res.Result != failed || !slices.Equal(names(res.Failures), c.failures) {
					t.Errorf("the result: %+v %v", res, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "no time for the build of ") {
				t.Errorf("Check: %+v %v", res, err)
			}
			if got := h.spawned("check"); slices.ContainsFunc(got, func(l string) bool { return strings.HasSuffix(l, "-tethers") }) {
				t.Errorf("a check with no build: %q", got)
			}
			// The job came to its end, so the store stays.
			if _, err := os.Stat(filepath.Join(h.cfg.Disk, dirtyFile)); err == nil {
				t.Error("the disk starts again")
			}
		})
	}
}

// The Nix part adds its failures to those of the suite, and takes none away.
func TestAFailureOfTheSuiteStaysBesideTheNixPart(t *testing.T) {
	for name, c := range map[string]struct {
		driver string
		want   []string
	}{
		"the checks pass": {"exit 0\n", []string{"example.test/m/a TestFails"}},
		"a check fails":   {"exit 1\n", []string{"example.test/m/a TestFails", "nix:tethers "}},
	} {
		t.Run(name, func(t *testing.T) {
			h, marks := nixHarness(t, nil)
			withFlake(h)
			put(t, filepath.Join(marks, "run-tethers"), c.driver)
			res := h.check(t, h.change(t, map[string]string{"tether/a": "1", "a/fail_test.go": failingTest}), false)
			if res.Result != failed || !slices.Equal(names(res.Failures), c.want) {
				t.Errorf("the result: %+v", res)
			}
		})
	}
}

// A check whose task cannot say whether it passed gives no result.
func TestACheckThatBreaksGivesNoResult(t *testing.T) {
	for name, c := range map[string]struct {
		end, want string
	}{"stopped": {"stopped", "its task stopped"}, "a broken report": {"", "no device"}} {
		t.Run(name, func(t *testing.T) {
			h, _ := nixHarness(t, nil)
			withFlake(h)
			h.tasks.endOf = map[string]string{"check": c.end}
			h.tasks.after = func(args []string) {
				if args[0] == "check" {
					writeJSON(args[2], reportFile, report{Broken: "no device"})
				}
			}
			_, err := h.g.check(t.Context(), checkInput{Commit: h.change(t, map[string]string{"tether/a": "1"})})
			if e, ok := err.(*service.Error); !ok || e.Code != service.Unavailable || !strings.Contains(e.Message, c.want) {
				t.Errorf("Check: %v, want %q", err, c.want)
			}
			if l, _ := h.g.list(t.Context(), none{}); len(l.Results) != 0 {
				t.Errorf("List: %+v", l)
			}
		})
	}
}

// A driver can write each file of the volume of the outputs. A gate that starts
// again during a driver takes the report of the build from a volume that no
// driver writes.
func TestANewStartDoesNotReadAReportThatADriverCanWrite(t *testing.T) {
	h, marks := nixHarness(t, nil)
	withFlake(h)
	put(t, filepath.Join(marks, "run-tethers"), "exit 1\n")
	release := make(chan struct{})
	h.tasks.holdOf = map[string]chan struct{}{"check": release}
	id := h.change(t, map[string]string{"tether/a": "1"})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go h.g.check(ctx, checkInput{Commit: id})
	await(t, "check", func() bool { return len(h.spawned("check")) == 1 })
	h.stop()
	builds, err := filepath.Glob(filepath.Join(h.cfg.NixOut, "*", buildDir))
	if err != nil || len(builds) != 1 {
		t.Fatal("the output of the build: ", builds, err)
	}
	if err := writeJSON(builds[0], reportFile, report{}); err != nil {
		t.Fatal(err)
	}
	h.start(t)
	close(release)
	if res := h.check(t, id, false); res.Result != failed || !slices.Equal(names(res.Failures), []string{"nix:tethers "}) {
		t.Errorf("the result: %+v", res)
	}
}

// A disk whose machine came to its end stays for the next run.
func TestTheStoreDiskStaysAfterAGoodBuild(t *testing.T) {
	h, _ := nixHarness(t, nil)
	withFlake(h)
	h.check(t, h.change(t, map[string]string{"tether/a": "1"}), false)
	h.check(t, h.change(t, map[string]string{"tether/b": "1"}), false)
	data, err := os.ReadFile(filepath.Join(h.cfg.Disk, keptDisk))
	if err != nil || string(data) != "run\nrun\n" {
		t.Errorf("the kept disk: %q %v", data, err)
	}
}

// boot gives an error for a machine that does not boot, that has no end, or
// whose job does not say that it is done.
func TestAMachineOfTheBuildThatDoesNotComeToItsEnd(t *testing.T) {
	defer func(old time.Duration) { bootLimit = old }(bootLimit)
	for name, c := range map[string]struct {
		script      string
		boot, limit time.Duration
		want        string
	}{
		"no boot in time": {"sleep 20", time.Second, time.Minute, "did not boot"},
		"no end":          {"echo GATE-UP; sleep 20", time.Minute, time.Second, "no end at its limit"},
		"no word of end":  {"echo GATE-UP", time.Minute, time.Minute, "did not come to its end"},
	} {
		t.Run(name, func(t *testing.T) {
			bootLimit = c.boot
			tools := t.TempDir()
			qemu := filepath.Join(tools, "qemu", "bin", "qemu-system-x86_64")
			put(t, qemu, "#!/bin/sh\n"+c.script+"\n")
			os.Chmod(qemu, 0o700)
			began := time.Now()
			_, err := boot(t.Context(), io.Discard, tools, "disk", "in", "out", began.Add(c.limit))
			if err == nil || !strings.Contains(err.Error(), c.want) || time.Since(began) > 10*time.Second {
				t.Errorf("after %v: %v, want %q", time.Since(began), err, c.want)
			}
		})
	}
}

// A driver that has no end at its limit fails its check.
func TestADriverWithNoEndFailsItsCheck(t *testing.T) {
	closure, out := t.TempDir(), t.TempDir()
	put(t, filepath.Join(closure, "store", "d", "bin", "nixos-test-driver"), "#!/bin/sh\nyes | head -c 20000\nsleep 60 &\nwait\n")
	os.Chmod(filepath.Join(closure, "store", "d", "bin", "nixos-test-driver"), 0o700)
	os.MkdirAll(filepath.Join(closure, "drivers"), 0o700)
	os.Symlink("/nix/store/d", filepath.Join(closure, "drivers", "tethers"))
	began := time.Now()
	rep := runCheck(context.Background(), closure, out, "tethers", began.Add(time.Second))
	if rep.Broken != "" || len(rep.Failures) != 1 || !strings.Contains(rep.Failures[0].Text, "no end at its limit") || len(rep.Failures[0].Text) > maxText || time.Since(began) > 30*time.Second {
		t.Errorf("after %v: %+v", time.Since(began), rep)
	}
	// The task writes why, also when it makes the directory of its output.
	none := filepath.Join(out, "nixos")
	status := run([]string{"check", closure, none, "nixos", deadline(time.Minute)})
	data, err := os.ReadFile(filepath.Join(none, reportFile))
	if status != 0 || err != nil || !strings.Contains(string(data), `"broken":"the check nixos: `) {
		t.Errorf("a check with no driver: status %d, %s, %v", status, data, err)
	}
}

// With the memory of the CI realm, the build does not fit beside the suite,
// and runs beside the machine.
func TestTheBuildRunsBesideTheMachine(t *testing.T) {
	h, _ := nixHarness(t, realms{"": 28 << 30, "suite": 16 << 30, "machine": 8 << 30, "nix": 16 << 30, "check": 12 << 30})
	withFlake(h)
	h.stop()
	h.cfg.MachineFiles = t.TempDir()
	h.driver(t, standinDriver)
	release := make(chan struct{})
	h.tasks.holdOf = map[string]chan struct{}{"machine": release}
	h.start(t)
	id := h.git("rev-parse", "main")
	answer := make(chan Result, 1)
	go func() {
		defer close(answer)
		answer <- h.check(t, id, false)
	}()
	await(t, "build beside the machine", func() bool { return len(h.spawned("nix")) == 1 })
	close(release)
	if res := <-answer; res.Result != passed || res.Machine != machineRan && res.Machine != noSkip {
		t.Errorf("the result: %+v", res)
	}
}

// At the end of a build, a store above its size loses its garbage.
func TestTheStoreLosesItsGarbageAboveItsSize(t *testing.T) {
	for size, want := range map[string]bool{"1": true, "999999999999999": false} {
		t.Run(size, func(t *testing.T) {
			h, marks := nixHarness(t, nil)
			withFlake(h)
			t.Setenv("GATE_GC", size)
			h.check(t, h.git("rev-parse", "main"), false)
			data, _ := os.ReadFile(filepath.Join(marks, "built"))
			if got := strings.Contains(string(data), "nix-collect-garbage --max-freed "); got != want {
				t.Errorf("garbage collected: %v\n%s", got, data)
			}
		})
	}
}

// A store that is still full after the collection of garbage, in bytes or in
// inodes, starts again from the clean disk at the next build.
func TestAStoreThatStaysFullStartsAgain(t *testing.T) {
	for name, c := range map[string]struct {
		marks map[string]string
		want  string
	}{
		"below its size":            {map[string]string{"used": "10"}, "run\nrun\n"},
		"the collection frees it":   {map[string]string{"used": "5000", "frees": ""}, "run\nrun\n"},
		"over its size still":       {map[string]string{"used": "5000"}, "run\n"},
		"few inodes free":           {map[string]string{"used": "10", "inodes": " 95%"}, "run\n"},
		"a tenth of inodes is free": {map[string]string{"used": "10", "inodes": " 90%"}, "run\nrun\n"},
	} {
		t.Run(name, func(t *testing.T) {
			h, marks := nixHarness(t, nil)
			withFlake(h)
			t.Setenv("GATE_GC", "1000")
			for file, text := range c.marks {
				put(t, filepath.Join(marks, file), text+"\n")
			}
			h.check(t, h.change(t, map[string]string{"tether/a": "1"}), false)
			// The first build ran on the disk that the second may keep.
			if res := h.check(t, h.change(t, map[string]string{"tether/b": "1"}), false); res.Result != passed {
				t.Errorf("the result: %+v", res)
			}
			data, err := os.ReadFile(filepath.Join(h.cfg.Disk, keptDisk))
			if err != nil || string(data) != c.want {
				t.Errorf("the kept disk: %q %v, want %q", data, err, c.want)
			}
		})
	}
}

// An out-link keeps what it names from the collection of garbage. Those of the
// last build go before the next one builds.
func TestTheOutLinksOfTheLastBuildGo(t *testing.T) {
	h, marks := nixHarness(t, nil)
	withFlake(h)
	roots := filepath.Join(marks, "state", "roots")
	h.check(t, h.change(t, map[string]string{"tether/a": "1"}), false)
	if _, err := os.Lstat(filepath.Join(roots, "sealab-tether")); err != nil {
		t.Fatal("no out-link of the build: ", err)
	}
	// Nix names the link of an output other than out NAME-OUTPUT.
	put(t, filepath.Join(roots, "switch-man"), "")
	// A whole run builds no sealab-tether.
	h.check(t, h.git("rev-parse", "main"), false)
	for _, name := range []string{"sealab-tether", "switch-man"} {
		if _, err := os.Lstat(filepath.Join(roots, name)); err == nil {
			t.Errorf("the out-link %s stays", name)
		}
	}
	if _, err := os.Lstat(filepath.Join(roots, "switch")); err != nil {
		t.Error("no out-link of the last build: ", err)
	}
}

// hostileTree leaves in dir what a test can leave to keep a tree: a path above
// the limit of the kernel, directories with no right to write or to read, and
// links to outside.
func hostileTree(outside string) string {
	return `
set -e
n=$(printf 'x%.0s' $(seq 200))
here=$PWD
mkdir deep && cd deep
for i in $(seq 30); do mkdir $n && cd $n; done
: > f && ln -s '` + outside + `' link && chmod 500 .
cd "$here"
mkdir -p closed/in && : > closed/in/f && chmod 000 closed/in closed
ln -s '` + outside + `' out-link
mkdir 0 1 && : > 0/f && : > 2
`
}

// kept fails the test when the directory outside lost its file or its mode.
func kept(t *testing.T, outside string) {
	t.Helper()
	info, err := os.Stat(outside)
	if err != nil || info.Mode().Perm() != 0o500 {
		t.Errorf("the directory outside: %v %v", info, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "f")); err != nil {
		t.Error("the file outside: ", err)
	}
}

// outsideDir is a directory with a file and no right to write.
func outsideDir(t *testing.T) string {
	dir := filepath.Join(t.TempDir(), "outside")
	put(t, filepath.Join(dir, "f"), "f")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	return dir
}

func TestRemoveAllRemovesEachTreeAndFollowsNoLink(t *testing.T) {
	outside := outsideDir(t)
	volume := t.TempDir()
	tree := filepath.Join(volume, "tree")
	os.Mkdir(tree, 0o700)
	cmd := exec.Command("bash", "-c", hostileTree(outside)+"chmod 500 .. && chmod 000 .")
	cmd.Dir = tree
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if err := removeAll(tree); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(tree); !errors.Is(err, fs.ErrNotExist) {
		t.Error("the tree stays: ", err)
	}
	kept(t, outside)
	// A test can take each right of a volume, which the gate then empties.
	put(t, filepath.Join(volume, "x", "f"), "f")
	if err := os.Chmod(volume, 0); err != nil {
		t.Fatal(err)
	}
	if err := emptyDir(volume); err != nil {
		t.Fatal(err)
	}
	// A link in place of the tree goes, and not what it names.
	if err := os.Symlink(outside, tree); err != nil {
		t.Fatal(err)
	}
	if err := removeAll(tree); err != nil {
		t.Fatal(err)
	}
	kept(t, outside)
}

// A driver of a commit cannot keep the next run from a result.
func TestADriverLeavesNoTreeThatBreaksTheNextRun(t *testing.T) {
	outside := outsideDir(t)
	h, marks := nixHarness(t, nil)
	withFlake(h)
	// The driver runs in a directory of the volume of the outputs.
	put(t, filepath.Join(marks, "run-tethers"), "exec bash -c '"+strings.ReplaceAll(hostileTree(outside), "'", `'\''`)+"chmod 500 ../..'\n")
	if res := h.check(t, h.change(t, map[string]string{"tether/a": "1"}), false); res.Result != passed {
		t.Fatalf("the result: %+v", res)
	}
	put(t, filepath.Join(marks, "run-tethers"), "exit 0\n")
	if res := h.check(t, h.change(t, map[string]string{"tether/b": "1"}), false); res.Result != passed {
		t.Errorf("the result of the next run: %+v", res)
	}
	kept(t, outside)
}

func TestANixWordOfNoCheckDoesNotParse(t *testing.T) {
	text := strings.Replace(table, "`nix:tethers`", "`nix:tether`", 1)
	if _, err := parseTable(text); err == nil || !strings.Contains(err.Error(), "no Nix check or build") {
		t.Errorf("parseTable: %v", err)
	}
}

// A new start of the gate joins the build that is under way.
func TestANewStartJoinsTheNixBuild(t *testing.T) {
	h, marks := nixHarness(t, nil)
	withFlake(h)
	release := make(chan struct{})
	h.tasks.holdOf = map[string]chan struct{}{"build": release}
	id := h.git("rev-parse", "main")
	ctx, cancel := context.WithCancel(t.Context())
	go h.g.check(ctx, checkInput{Commit: id})
	await(t, "build", func() bool { return len(h.spawned("nix")) == 1 })
	cancel()
	h.stop()
	h.start(t)
	close(release)
	if res := h.check(t, id, false); res.Result != passed || len(h.spawned("nix")) != 1 || count(marks, "switch") != 1 {
		t.Errorf("the result: %+v, builds %q", res, h.spawned("nix"))
	}
}

// A run that breaks leaves no build under way.
func TestABrokenRunLeavesNoNixBuild(t *testing.T) {
	h, _ := nixHarness(t, realms{"": 64 << 30, "suite": 16 << 30, "nix": 16 << 30, "check": 12 << 30})
	withFlake(h)
	release, suite := make(chan struct{}), make(chan struct{})
	defer close(release)
	h.tasks.holdOf = map[string]chan struct{}{"build": release, "suite": suite}
	h.tasks.endOf = map[string]string{"suite": "stopped"}
	answer := make(chan error, 1)
	go func() {
		_, err := h.g.check(t.Context(), checkInput{Commit: h.git("rev-parse", "main")})
		answer <- err
	}()
	await(t, "build", func() bool { return len(h.spawned("nix")) == 1 })
	close(suite)
	if err := <-answer; err == nil {
		t.Error("a run with no suite has a result")
	}
	await(t, "stop of the build", func() bool {
		h.tasks.mu.Lock()
		defer h.tasks.mu.Unlock()
		return slices.ContainsFunc(h.tasks.stopped, func(label string) bool { return strings.HasSuffix(label, "-build") })
	})
}
