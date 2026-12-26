package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"tangled.org/olix0r.net/sealab/service"
)

// These tests drive the real systemd user manager. Each test makes its units
// under names of its own, from hostNames, and touches only what it made.
// hostNames says how a test's names stay its own, and how the test leaves
// nothing of them on the host.

func testManager(t *testing.T) *Systemd {
	t.Helper()
	for _, p := range []string{"/usr/bin/sleep", "/usr/bin/false", "/usr/bin/systemd-notify"} {
		if _, err := os.Stat(p); err != nil {
			t.Skipf("%s is missing", p)
		}
	}
	m, err := NewSystemd()
	if err != nil {
		t.Skipf("no session bus: %v", err)
	}
	t.Cleanup(func() { m.Close() })
	return m
}

// notifying returns a command that reports ready and then runs argv in the
// same process. Start makes units that are activating until a report.
func notifying(argv ...string) Command {
	return Command{Argv: append([]string{"/usr/bin/systemd-notify", "--ready", "--exec", ";", "--"}, argv...)}
}

func testContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// randomNames returns names that no other test and no other run has: the
// base is "sealabtest" and 12 random hex digits. The base has no dash, so its
// top slice is directly below the user manager's root, and no installed
// Runner's pattern matches a name of it.
func randomNames(t *testing.T) names {
	t.Helper()
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return names{base: "sealabtest" + hex.EncodeToString(raw)}
}

// hostNames returns fresh names for one test on the host, and arranges the
// stop of their two top slices, each by its exact name, at the end of the
// test, also when it fails. A stop of a slice ends every unit below it, so
// the host keeps no unit and no slice of the test. The cleanups that the test
// registers later, for what it makes below the top slices, run before this
// one. The cleanup of each task removes its container by its exact name: a
// stop of a slice removes no container whose stop command failed.
func hostNames(t *testing.T, m *Systemd) names {
	t.Helper()
	n := randomNames(t)
	stopTopsAtEnd(t, m, n)
	return n
}

// stopTopsAtEnd arranges the stop of the two top slices of n, as hostNames
// does, for a caller that registers a cleanup between the making of n and
// this one.
func stopTopsAtEnd(t *testing.T, m *Systemd, n names) {
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		for _, stem := range []string{n.realmPrefix(), n.baseName()} {
			if err := m.Stop(ctx, stem); err != nil && !errors.Is(err, ErrNoUnit) {
				t.Errorf("cleanup of %s%s: %v", stem, sliceSuffix, err)
			}
		}
	})
}

// rootStem returns the stem, in n, of the realm whose path is ids from the
// root down.
func rootStem(t *testing.T, n names, ids ...string) string {
	t.Helper()
	p := service.RootPath()
	for _, id := range ids {
		var err error
		if p, err = p.Child(id); err != nil {
			t.Fatal(err)
		}
	}
	return n.stem(p)
}

// newTestUnit makes a fresh slice under fresh names and returns the name of a
// unit in it, and arranges the removal of both. The unit is not started.
func newTestUnit(t *testing.T, m *Systemd) string {
	t.Helper()
	return newTestUnitIn(t, m, hostNames(t, m))
}

// newTestUnitIn is newTestUnit under the names n, which hostNames made. Each
// unit has an id of its own, so that several share n.
func newTestUnitIn(t *testing.T, m *Systemd, n names) string {
	t.Helper()
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	stem := rootStem(t, n, "test"+hex.EncodeToString(raw))
	ctx := testContext(t)
	if err := (&Runner{Manager: m, names: n}).ensureTop(ctx); err != nil {
		t.Fatal(err)
	}
	if err := m.StartSlice(ctx, stem+sliceSuffix, Slice{Description: "sealab test"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if err := m.Stop(ctx, stem); err != nil && !errors.Is(err, ErrNoUnit) {
			t.Errorf("cleanup of %s: %v", stem, err)
		}
	})
	return stem + serviceSuffix
}

func stemOf(unit string) string  { return strings.TrimSuffix(unit, serviceSuffix) }
func sliceOf(unit string) string { return stemOf(unit) + sliceSuffix }

// start starts the unit in its test slice.
func start(ctx context.Context, m *Systemd, unit string, cmd Command) error {
	return m.Start(ctx, unit, sliceOf(unit), "sealab test", cmd)
}

// find returns the unit of exactly this name, if the manager lists it.
func find(t *testing.T, ctx context.Context, m *Systemd, name string) (Unit, bool) {
	t.Helper()
	units, err := m.List(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range units {
		if u.Name == name {
			return u, true
		}
	}
	return Unit{}, false
}

// gone fails the test when any unit of the slice of name is loaded.
func gone(t *testing.T, ctx context.Context, m *Systemd, name string) {
	t.Helper()
	units, err := m.List(ctx, sliceOf(name), name, stemOf(name)+"-*")
	if err != nil {
		t.Fatal(err)
	}
	if len(units) != 0 {
		t.Fatalf("units remain after Stop: %+v", units)
	}
}

// waitFor polls until the unit has the state, or fails the test.
func waitFor(t *testing.T, ctx context.Context, m *Systemd, name, state string) Unit {
	t.Helper()
	for {
		if u, ok := find(t, ctx, m, name); ok && u.Active == state {
			return u
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s never became %s", name, state)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func TestSystemdStartedUnitIsListedActive(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	if err := start(ctx, m, name, notifying("/usr/bin/sleep", "30")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, m, name, "active")
}

func TestSystemdStartOfAnExistingNameIsErrExists(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	if err := start(ctx, m, name, notifying("/usr/bin/sleep", "30")); err != nil {
		t.Fatal(err)
	}
	if err := start(ctx, m, name, notifying("/usr/bin/sleep", "30")); !errors.Is(err, ErrExists) {
		t.Fatalf("second start: %v, want ErrExists", err)
	}
}

func TestSystemdStopRemovesARunningUnit(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	if err := start(ctx, m, name, notifying("/usr/bin/sleep", "30")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, m, name, "active")
	if err := m.Stop(ctx, stemOf(name)); err != nil {
		t.Fatal(err)
	}
	gone(t, ctx, m, name)
}

func TestSystemdFailedUnitStaysListedWithItsExitCodeUntilStop(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	if err := start(ctx, m, name, Command{Argv: []string{"/usr/bin/false"}}); err != nil {
		t.Fatal(err)
	}
	u := waitFor(t, ctx, m, name, "failed")
	if u.ExitCode == nil || *u.ExitCode != 1 {
		t.Fatalf("exit code %v, want 1", u.ExitCode)
	}
	time.Sleep(300 * time.Millisecond)
	if _, ok := find(t, ctx, m, name); !ok {
		t.Fatal("failed unit vanished before Stop")
	}
	if err := m.Stop(ctx, stemOf(name)); err != nil {
		t.Fatal(err)
	}
	gone(t, ctx, m, name)
}

// A unit whose main process a signal ended has no exit status.
func TestSystemdUnitKilledByASignalIsFailedWithNoExitCode(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	if err := start(ctx, m, name, notifying("/usr/bin/sleep", "30")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, m, name, "active")
	if err := m.call(ctx, "KillUnit", name, "all", int32(syscall.SIGKILL)).Err; err != nil {
		t.Fatal(err)
	}
	if u := waitFor(t, ctx, m, name, "failed"); u.ExitCode != nil {
		t.Fatalf("exit code %d, want none", *u.ExitCode)
	}
}

// systemd runs the Stop command as ExecStop and again as ExecStopPost.
func TestSystemdRunsTheStopCommandOnStopAndOnceMoreAfterTheEnd(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh is missing")
	}
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	file := filepath.Join(t.TempDir(), "stops")
	cmd := notifying("/usr/bin/sleep", "30")
	cmd.Stop = []string{"/bin/sh", "-c", `echo x >>"$0"`, file}
	if err := start(ctx, m, name, cmd); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, m, name, "active")
	if err := m.Stop(ctx, stemOf(name)); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "x\nx\n" {
		t.Fatalf("the Stop command wrote %q, want two lines", b)
	}
}

// When Command.Error is empty, both streams go to Command.Output: the unit
// appends both streams of every command to the output file, in the order of
// the writes: the stop commands too, unless they run under
// systemd-cat, which sends what they print to the journal.
func TestSystemdAppendsBothStreamsOfEveryCommandToTheOutputFile(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh is missing")
	}
	cat, err := exec.LookPath("systemd-cat")
	if err != nil {
		t.Skip("systemd-cat is missing")
	}
	run := "o1\ne1\no2\xff\x00e2"
	for _, c := range []struct {
		stop []string
		want string
	}{
		{[]string{"/bin/sh", "-c", "echo stop; echo stop-err >&2"}, run + "stop\nstop-err\nstop\nstop-err\n"},
		{[]string{cat, "--identifier=sealab-test", "--", "/bin/sh", "-c", "echo stop; echo stop-err >&2"}, run},
	} {
		m, ctx := testManager(t), testContext(t)
		name := newTestUnit(t, m)
		out := filepath.Join(t.TempDir(), "out")
		if err := os.WriteFile(out, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := notifying("/bin/sh", "-c", `printf 'o1\n'; printf 'e1\n' >&2; printf 'o2\377\000'; printf e2 >&2; exec /usr/bin/sleep 30`)
		cmd.Stop, cmd.Output = c.stop, out
		if err := start(ctx, m, name, cmd); err != nil {
			t.Fatal(err)
		}
		waitFor(t, ctx, m, name, "active")
		if err := m.Stop(ctx, stemOf(name)); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != c.want {
			t.Errorf("stop %q: the file holds %q, want %q", c.stop, b, c.want)
		}
		if info, _ := os.Stat(out); info.Mode().Perm() != 0o600 {
			t.Errorf("the file has mode %v", info.Mode())
		}
	}
}

// A task owns its output file: crun gives a container's standard streams to
// the container's user. So a task can set any mode on the file. The unit's
// stop commands still write to it, and a clean exit stays clean, because
// systemd hands every command of the unit the descriptor that Start opened
// and never opens the path again.
func TestSystemdHandsEveryCommandTheOutputThatStartOpened(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh is missing")
	}
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	out := filepath.Join(t.TempDir(), "out")
	if err := os.WriteFile(out, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := notifying("/bin/sh", "-c", `chmod 0 /proc/self/fd/1 && echo run`)
	cmd.Stop, cmd.Output = []string{"/bin/sh", "-c", "echo stop"}, out
	if err := start(ctx, m, name, cmd); err != nil {
		t.Fatal(err)
	}
	// systemd unloads a unit that ends cleanly, and keeps a failed one.
	for {
		u, ok := find(t, ctx, m, name)
		if !ok {
			break
		}
		if u.Active == "failed" {
			t.Fatalf("the unit failed after the task made its output mode 0: %+v", u)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s never ended", name)
		case <-time.After(50 * time.Millisecond):
		}
	}
	if info, err := os.Stat(out); err != nil || info.Mode().Perm() != 0 {
		t.Fatalf("the task did not make its output mode 0: %v, %v", info, err)
	}
	if err := os.Chmod(out, 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if want := "run\nstop\nstop\n"; string(b) != want {
		t.Fatalf("the file holds %q, want %q", b, want)
	}
}

// Each of the six steps of a stop must be able to time out before Stop
// gives up, and the Stop command must be able to wait stopGrace.
func TestSystemdTimeoutsNest(t *testing.T) {
	if stopStepTimeout <= stopGrace {
		t.Errorf("stopStepTimeout %v is not longer than stopGrace %v", stopStepTimeout, stopGrace)
	}
	if 6*stopStepTimeout >= stopTimeout {
		t.Errorf("six steps of %v do not fit in stopTimeout %v", stopStepTimeout, stopTimeout)
	}
}

func TestSystemdStopOfAnUnknownSliceIsErrNoUnit(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	if err := m.Stop(ctx, stemOf(name)+"-nosuch"); !errors.Is(err, ErrNoUnit) {
		t.Fatalf("Stop: %v, want ErrNoUnit", err)
	}
}

// A stop that systemd never got wraps ErrNotStopped, and the unit runs on.
func TestSystemdStopThatSystemdNeverGotIsErrNotStopped(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	if err := start(ctx, m, name, notifying("/bin/sleep", "300")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, m, name, "active")
	gone, cancel := context.WithCancel(ctx)
	cancel()
	if err := m.Stop(gone, stemOf(name)); !errors.Is(err, ErrNotStopped) {
		t.Fatalf("Stop: %v, want ErrNotStopped", err)
	}
	if u, ok := find(t, ctx, m, name); !ok || u.Active != "active" {
		t.Fatalf("the unit after a stop that systemd never got: %+v, %v", u, ok)
	}
}

// podman run exits with status 143 when systemd stops it with SIGTERM, and
// systemd records that exit as a failure.
func TestSystemdStopRemovesAUnitThatFailsBecauseOfTheStop(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh is missing")
	}
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	script := `trap "exit 143" TERM; /usr/bin/sleep 30 & wait`
	if err := start(ctx, m, name, notifying("/bin/sh", "-c", script)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, m, name, "active")
	time.Sleep(200 * time.Millisecond) // let the shell install its trap
	if err := m.Stop(ctx, stemOf(name)); err != nil {
		t.Fatal(err)
	}
	gone(t, ctx, m, name)
}

// A Stop that has asked systemd to stop the unit finishes whoever still
// listens: the unit ends, and then it is forgotten, even when the caller's
// context is over before the unit ends.
func TestSystemdStopFinishesAfterTheCallerGivesUp(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh is missing")
	}
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	// The process ignores SIGTERM, ends with a failure status after 2 s,
	// and so leaves a failed unit that only a reset removes.
	script := `trap "" TERM; /usr/bin/sleep 2; exit 3`
	if err := start(ctx, m, name, notifying("/bin/sh", "-c", script)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, m, name, "active")
	time.Sleep(200 * time.Millisecond) // let the shell install its trap

	callerCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- m.Stop(callerCtx, stemOf(name)) }()
	// The caller gives up once systemd has taken the stop. A fixed wait is
	// too short when other tests load systemd: the caller then gives up
	// before the stop, and Stop rightly answers ErrNotStopped.
	for {
		if u, ok := find(t, ctx, m, name); ok && (u.Job == "stop" || u.Active == "deactivating") {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("systemd never took the stop")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Stop: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Stop did not return")
	}
	time.Sleep(time.Second)
	gone(t, ctx, m, name)
}

// systemd expands $VAR, ${VAR}, %t and $$ in the arguments of a command
// unless the command asks for no expansion. Every argument must arrive as
// given, in the main command and in both Stop commands.
func TestSystemdPassesEveryArgumentByteForByte(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh is missing")
	}
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	dir := t.TempDir()
	mainOut, stopOut := filepath.Join(dir, "main"), filepath.Join(dir, "stop")
	args := []string{
		"lit:${XDG_RUNTIME_DIR}", "$HOME", "${NO_SUCH_VARIABLE}", "%t", "%%", "$$", "$NO_SUCH_VARIABLE x",
	}
	script := func(out, then string) string {
		return `printf '%s\n' "$@" >>` + out + `; ` + then + ` # ${XDG_RUNTIME_DIR} %t $$`
	}
	cmd := notifying(append([]string{"/bin/sh", "-c", script(mainOut, "exec sleep 30"), "sh"}, args...)...)
	cmd.Stop = append([]string{"/bin/sh", "-c", script(stopOut, "true"), "sh"}, args...)
	if err := start(ctx, m, name, cmd); err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(mainOut); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("the main command never ran")
		case <-time.After(20 * time.Millisecond):
		}
	}
	if err := m.Stop(ctx, stemOf(name)); err != nil && !errors.Is(err, ErrNoUnit) {
		t.Fatal(err)
	}
	want := strings.Join(args, "\n") + "\n"
	for _, out := range []string{mainOut, stopOut} {
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(string(b), want) {
			t.Errorf("%s: got %q, want %q", filepath.Base(out), b, want)
		}
	}
}

// A slice takes its limits when it is made, and a limit on memory forbids
// swap with it.
func TestSystemdASliceHasTheLimitsItWasMadeWith(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	n := hostNames(t, m)
	name := newTestUnitIn(t, m, n)
	inner := stemOf(name) + "-inner"
	if err := m.StartSlice(ctx, inner+sliceSuffix, Slice{Description: "sealab test inner", MemoryMax: 256 << 20, TasksMax: 77}); err != nil {
		t.Fatal(err)
	}
	if err := m.StartSlice(ctx, inner+sliceSuffix, Slice{}); !errors.Is(err, ErrExists) {
		t.Fatalf("a second StartSlice: %v, want ErrExists", err)
	}
	units, err := m.List(ctx, inner+sliceSuffix)
	if err != nil || len(units) != 1 || units[0].Description != "sealab test inner" {
		t.Fatalf("the slice is listed as %+v, %v", units, err)
	}
	if got, err := m.SliceLimits(ctx, inner+sliceSuffix); err != nil || got != (Slice{MemoryMax: 256 << 20, TasksMax: 77}) {
		t.Fatalf("SliceLimits of the slice: %+v, %v", got, err)
	}
	bare := stemOf(name) + "-bare"
	if err := m.StartSlice(ctx, bare+sliceSuffix, Slice{Description: "sealab test bare"}); err != nil {
		t.Fatal(err)
	}
	if got, err := m.SliceLimits(ctx, bare+sliceSuffix); err != nil || got != (Slice{}) {
		t.Fatalf("SliceLimits of a slice with no limit: %+v, %v", got, err)
	}
	if _, err := m.SliceLimits(ctx, stemOf(name)+"-none"+sliceSuffix); !errors.Is(err, ErrNoUnit) {
		t.Fatalf("SliceLimits of no slice: %v, want ErrNoUnit", err)
	}
	// StartSlice returns once systemd has queued the slice's start, and the
	// slice's cgroup exists once the slice is active.
	waitFor(t, ctx, m, inner+sliceSuffix, "active")
	dir := filepath.Join(userManagerCgroup(t), n.top(), n.realmsSlice(), sliceOf(name), inner+sliceSuffix)
	for file, want := range map[string]string{"memory.max": "268435456", "memory.swap.max": "0", "pids.max": "77"} {
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(b)); got != want {
			t.Errorf("%s is %s, want %s", file, got, want)
		}
	}
}

// A slice with a CPUMax has that bound as its cpu.max, and SliceLimits reads
// it back in thousandths of one core.
func TestSystemdASliceHasTheCPUMaxItWasMadeWith(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	n := hostNames(t, m)
	name := newTestUnitIn(t, m, n)
	inner := stemOf(name) + "-cpu"
	if err := m.StartSlice(ctx, inner+sliceSuffix, Slice{Description: "sealab test cpu", CPUMax: 250}); err != nil {
		t.Fatal(err)
	}
	if got, err := m.SliceLimits(ctx, inner+sliceSuffix); err != nil || got != (Slice{CPUMax: 250}) {
		t.Fatalf("SliceLimits of the slice: %+v, %v", got, err)
	}
	waitFor(t, ctx, m, inner+sliceSuffix, "active")
	dir := filepath.Join(userManagerCgroup(t), n.top(), n.realmsSlice(), sliceOf(name), inner+sliceSuffix)
	b, err := os.ReadFile(filepath.Join(dir, "cpu.max"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Fields(string(b)), []string{"25000", "100000"}; !slices.Equal(got, want) {
		t.Errorf("cpu.max is %q, want %q", got, want)
	}
}

// SetSliceLimits changes the limits of a slice that exists, and a limit of 0
// clears one: SliceLimits reads infinity as 0.
func TestSystemdSetSliceLimitsChangesAndClearsLimits(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	n := hostNames(t, m)
	name := newTestUnitIn(t, m, n)
	inner := stemOf(name) + "-set"
	if err := m.StartSlice(ctx, inner+sliceSuffix, Slice{Description: "sealab test set", MemoryMax: 256 << 20, TasksMax: 77, CPUMax: 250}); err != nil {
		t.Fatal(err)
	}
	want := Slice{MemoryMax: 512 << 20, TasksMax: 99, CPUMax: 1500}
	if err := m.SetSliceLimits(ctx, inner+sliceSuffix, want); err != nil {
		t.Fatal(err)
	}
	if got, err := m.SliceLimits(ctx, inner+sliceSuffix); err != nil || got != want {
		t.Fatalf("SliceLimits after the change: %+v, %v, want %+v", got, err, want)
	}
	want = Slice{MemoryMax: 512 << 20}
	if err := m.SetSliceLimits(ctx, inner+sliceSuffix, want); err != nil {
		t.Fatal(err)
	}
	if got, err := m.SliceLimits(ctx, inner+sliceSuffix); err != nil || got != want {
		t.Fatalf("SliceLimits after the clear: %+v, %v, want %+v", got, err, want)
	}
	if err := m.SetSliceLimits(ctx, stemOf(name)+"-none"+sliceSuffix, want); !errors.Is(err, ErrNoUnit) {
		t.Fatalf("SetSliceLimits of no slice: %v, want ErrNoUnit", err)
	}
	// systemd keeps the properties of a name that it does not know in a
	// directory of the name: SetSliceLimits leaves none.
	none := stemOf(name) + "-none" + sliceSuffix
	dir := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "systemd", "user.control", none+".d")
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the directory of the unloaded slice exists after SetSliceLimits: %v", err)
	}
}

// One Stop of a slice ends the units at every depth below it at once, and
// leaves none of them loaded, also those that the stop made fail.
func TestSystemdStopOfASliceEndsEveryUnitBelowItAtOnce(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh is missing")
	}
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	// Each process ends 2 s after SIGTERM, with a failure status.
	script := `trap "sleep 2; exit 3" TERM; /usr/bin/sleep 30 & wait; wait`
	units := []string{name}
	st := stemOf(name)
	for _, sub := range []string{"-a", "-a-b"} {
		if err := m.StartSlice(ctx, st+sub+sliceSuffix, Slice{Description: "sealab test"}); err != nil {
			t.Fatal(err)
		}
		units = append(units, st+sub+serviceSuffix)
	}
	for _, u := range units {
		if err := start(ctx, m, u, notifying("/bin/sh", "-c", script)); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range units {
		waitFor(t, ctx, m, u, "active")
	}
	time.Sleep(200 * time.Millisecond) // let the shells install their traps
	t0 := time.Now()
	if err := m.Stop(ctx, st); err != nil {
		t.Fatal(err)
	}
	took := time.Since(t0)
	t.Logf("Stop of three units at three depths took %v", took)
	if took > 5*time.Second {
		t.Errorf("Stop took %v; the units did not stop at once", took)
	}
	gone(t, ctx, m, name)
}

// StopServices ends the services at every depth below a slice at once, and
// leaves every slice active and every service that fails loaded, with its
// status: a task that a stop ended stays readable.
func TestSystemdStopServicesEndsEveryServiceBelowAndKeepsTheSlices(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh is missing")
	}
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	// Each process ends 2 s after SIGTERM, with a failure status.
	script := `trap "sleep 2; exit 3" TERM; /usr/bin/sleep 30 & wait; wait`
	units := []string{name}
	st := stemOf(name)
	for _, sub := range []string{"-a", "-a-b"} {
		if err := m.StartSlice(ctx, st+sub+sliceSuffix, Slice{Description: "sealab test"}); err != nil {
			t.Fatal(err)
		}
		units = append(units, st+sub+serviceSuffix)
	}
	for _, u := range units {
		if err := start(ctx, m, u, notifying("/bin/sh", "-c", script)); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range units {
		waitFor(t, ctx, m, u, "active")
	}
	time.Sleep(200 * time.Millisecond) // let the shells install their traps
	t0 := time.Now()
	if err := m.StopServices(ctx, st); err != nil {
		t.Fatal(err)
	}
	took := time.Since(t0)
	t.Logf("StopServices of three units at three depths took %v", took)
	if took > 5*time.Second {
		t.Errorf("StopServices took %v; the units did not stop at once", took)
	}
	for _, u := range units {
		got, ok := find(t, ctx, m, u)
		if !ok || got.Active != "failed" || got.ExitCode == nil || *got.ExitCode != 3 {
			t.Errorf("%s after StopServices: %+v (listed: %v), want failed with status 3", u, got, ok)
		}
		if sl, ok := find(t, ctx, m, sliceOf(u)); !ok || sl.Active != "active" {
			t.Errorf("the slice of %s after StopServices: %+v (listed: %v), want active", u, sl, ok)
		}
	}
	if err := m.Stop(ctx, st); err != nil {
		t.Fatal(err)
	}
	gone(t, ctx, m, name)
}

func TestSystemdStopServicesOfAnUnknownSliceIsErrNoUnit(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	if err := m.StopServices(ctx, stemOf(name)+"-nosuch"); !errors.Is(err, ErrNoUnit) {
		t.Fatalf("StopServices: %v, want ErrNoUnit", err)
	}
}

// A StopServices whose context ends before the end of a service returns an
// error that is not ErrNotStopped, and the stop that systemd took goes on.
func TestSystemdStopServicesThatEndsBeforeTheServiceLeavesTheStopToGoOn(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh is missing")
	}
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	if err := start(ctx, m, name, notifying("/bin/sh", "-c", `trap "sleep 3; exit 3" TERM; /usr/bin/sleep 30 & wait; wait`)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, ctx, m, name, "active")
	time.Sleep(200 * time.Millisecond) // let the shell install its trap
	short, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	err := m.StopServices(short, stemOf(name))
	if err == nil || errors.Is(err, ErrNotStopped) || errors.Is(err, ErrNoUnit) {
		t.Fatalf("StopServices: %v, want the error of a stop that goes on", err)
	}
	waitFor(t, ctx, m, name, "failed")
}

// collect reads the changes of unit from ch until stop reports true for one,
// and returns them in order.
func collect(t *testing.T, ctx context.Context, ch <-chan Change, unit string, stop func(Change) bool) []Change {
	t.Helper()
	var got []Change
	for {
		select {
		case c, ok := <-ch:
			if !ok {
				t.Fatalf("the subscription ended; changes of %s so far: %+v", unit, got)
			}
			if c.Unit != unit {
				continue
			}
			got = append(got, c)
			if stop(c) {
				return got
			}
		case <-ctx.Done():
			t.Fatalf("no end of %s; changes so far: %+v", unit, got)
		}
	}
}

// The status of the main process comes in a signal before the unit's new
// state, and a clean exit is unloaded soon after: the status must be taken
// from the signal.
func TestSystemdWatchGivesTheStatusOfAnEndBeforeTheUnitIsUnloaded(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/usr/bin/sh"); err != nil {
		t.Skip("/usr/bin/sh is missing")
	}
	m, ctx := testManager(t), testContext(t)
	n := hostNames(t, m)
	sub, err := m.Watch(ctx, n.owns)
	if err != nil {
		t.Fatal(err)
	}
	ch := sub.Changes
	for _, c := range []struct {
		status int32
		end    string
	}{{3, "failed"}, {0, "inactive"}} {
		name := newTestUnitIn(t, m, n)
		if err := start(ctx, m, name, notifying("/usr/bin/sh", "-c", fmt.Sprintf("sleep 0.3; exit %d", c.status))); err != nil {
			t.Fatal(err)
		}
		// A new unit reports inactive once before its start job runs.
		started := false
		got := collect(t, ctx, ch, name, func(x Change) bool {
			started = started || x.Active == "active"
			return started && x.Active == c.end
		})
		var active, status bool
		for _, x := range got {
			active = active || x.Active == "active"
			if x.ExecCode != 0 {
				status = x.ExecCode == cldExited && x.ExecStatus == c.status
			}
		}
		if !active || !status {
			t.Fatalf("exit %d: changes %+v; want active, then the status before %s", c.status, got, c.end)
		}
		if c.end == "inactive" {
			collect(t, ctx, ch, name, func(x Change) bool { return x.Removed })
		}
	}
}

func TestSystemdWatchEndsWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	m := testManager(t)
	ctx, cancel := context.WithCancel(context.Background())
	sub, err := m.Watch(ctx, randomNames(t).owns)
	if err != nil {
		t.Fatal(err)
	}
	ch := sub.Changes
	cancel()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("the channel did not close")
		}
	}
}

func TestUnitNameOfReadsTheEscapesOfAnObjectPath(t *testing.T) {
	for path, want := range map[string]string{
		"/org/freedesktop/systemd1/unit/sealab_2drealm_2dk3v9x2ma_2dp07dq4ze_2eservice": "sealab-realm-k3v9x2ma-p07dq4ze.service",
		"/org/freedesktop/systemd1/unit/_31x_2eslice":                                   "1x.slice",
	} {
		if got, ok := unitNameOf(dbus.ObjectPath(path)); !ok || got != want {
			t.Errorf("%s: %q %v, want %q", path, got, ok, want)
		}
	}
	for _, path := range []string{"/org/freedesktop/systemd1/unit/", "/org/freedesktop/systemd1/unit/a_2", "/org/freedesktop/systemd1/job/1"} {
		if got, ok := unitNameOf(dbus.ObjectPath(path)); ok {
			t.Errorf("%s: %q, want no name", path, got)
		}
	}
}

func TestChangeOfReadsSystemdsSignalReloading(t *testing.T) {
	for _, b := range []bool{true, false} {
		c, ok := changeOf(&dbus.Signal{Name: systemdManager + ".Reloading", Body: []any{b}}, names{}.owns)
		if !ok || c.Unit != "" || c.Reloading == nil || *c.Reloading != b {
			t.Errorf("Reloading %v: %+v, %v", b, c, ok)
		}
	}
	if _, ok := changeOf(&dbus.Signal{Name: systemdManager + ".Reloading"}, names{}.owns); ok {
		t.Error("a signal Reloading with no body is a change")
	}
}

// A change of a unit of other names is no change of this Runner's: the
// installed Runner does not watch the units of a test, nor a test those of
// the installed Runner.
func TestChangeOfDropsTheUnitsOfOtherNames(t *testing.T) {
	removed := func(unit string) *dbus.Signal {
		return &dbus.Signal{Name: systemdManager + ".UnitRemoved", Body: []any{unit, dbus.ObjectPath(unitPathPrefix + "x")}}
	}
	other := names{base: "sealabother"}
	for _, c := range []struct {
		n    names
		unit string
		want bool
	}{
		{names{}, "sealab-realm-a.service", true},
		{names{}, "sealabother-realm-a.service", false},
		{names{}, "sealab-runner.service", false},
		{other, "sealabother-realm-a.slice", true},
		{other, "sealab-realm-a.slice", false},
	} {
		if got, ok := changeOf(removed(c.unit), c.n.owns); ok != c.want || ok && (got.Unit != c.unit || !got.Removed) {
			t.Errorf("the removal of %s under the base %q: %+v, %v, want %v", c.unit, c.n.baseName(), got, ok, c.want)
		}
	}
}

// Sync puts its mark into the changes of a subscription to systemd, after
// what systemd sent before it.
func TestSystemdSyncPutsItsMarkIntoTheChanges(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	sub, err := m.Watch(ctx, randomNames(t).owns)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := sub.Sync(ctx); err != nil {
			t.Fatal(err)
		}
		for synced := false; !synced; {
			select {
			case c, ok := <-sub.Changes:
				if !ok {
					t.Fatal("the subscription ended before the mark")
				}
				synced = c.Synced
			case <-ctx.Done():
				t.Fatal("no mark")
			}
		}
	}
}

// readUnit returns a name for a unit that Read starts, under the names of the
// test. No slice holds it, and CollectMode unloads it after its end.
func readUnit(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 6)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return randomNames(t).baseName() + "-read-" + hex.EncodeToString(raw) + serviceSuffix
}

// Read gives each byte that a command writes, and EOF once systemd has
// unloaded the unit.
func TestSystemdReadGivesTheBytesOfACommandThatEndsAndThenEOF(t *testing.T) {
	t.Parallel()
	m, ctx := testManager(t), testContext(t)
	if _, err := os.Stat("/usr/bin/echo"); err != nil {
		t.Skip("/usr/bin/echo is missing")
	}
	unit := readUnit(t)
	r, err := m.Read(ctx, unit, []string{"/usr/bin/echo", "one", "two"})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got, err := io.ReadAll(r)
	if err != nil || string(got) != "one two\n" {
		t.Fatalf("Read gave %q and %v, want %q and EOF", got, err, "one two\n")
	}
}

// A command that does not end is stopped when ctx ends, and the reader then
// gives EOF, while the caller reads.
func TestSystemdReadOfACommandThatDoesNotEndGivesEOFAfterTheStop(t *testing.T) {
	t.Parallel()
	m := testManager(t)
	ctx, cancel := context.WithCancel(testContext(t))
	defer cancel()
	unit := readUnit(t)
	r, err := m.Read(ctx, unit, []string{"/usr/bin/sleep", "300"})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, ok := find(t, ctx, m, unit); !ok {
		t.Fatalf("%s is not loaded after Read", unit)
	}
	done := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(r)
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("the reader ended before ctx did: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the reader ended with %v, want EOF", err)
		}
	case <-time.After(stopStepTimeout):
		t.Fatal("the reader did not end after the stop")
	}
	gctx, gcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer gcancel()
	for {
		if _, ok := find(t, gctx, m, unit); !ok {
			break
		}
		select {
		case <-gctx.Done():
			t.Fatalf("%s is still loaded after EOF", unit)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// The environment of the network's unit reaches its process byte for byte:
// systemd reads no specifier, variable, quote or escape in it.
func TestSystemdGivesTheNetworkUnitItsEnvironmentAsItIs(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh is missing")
	}
	m, ctx := testManager(t), testContext(t)
	name := newTestUnit(t, m)
	file := filepath.Join(t.TempDir(), "environ")
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close()
	want := `SEALAB_TETHER_FOR=a "b" 'c' \d \n 100% %% %h $e ${f} ;`
	cmd := notifying("/usr/bin/sleep", "30")
	cmd.Tethers = &TetherUnit{
		Name:     stemOf(name) + "-network" + serviceSuffix,
		Argv:     notifying("/bin/sh", "-c", `cat /proc/$$/environ >"$0.new" && mv "$0.new" "$0" && exec sleep 30`, file).Argv,
		StopPost: []string{"/bin/sh", "-c", "true"},
		Env:      []string{want},
		Stdout:   null,
		Stderr:   null,
	}
	if err := start(ctx, m, name, cmd); err != nil {
		t.Fatal(err)
	}
	for {
		b, err := os.ReadFile(file)
		if err == nil {
			if !slices.Contains(strings.Split(string(b), "\x00"), want) {
				t.Errorf("the environment %q lacks %q", b, want)
			}
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the network unit wrote nothing: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
	}
}
