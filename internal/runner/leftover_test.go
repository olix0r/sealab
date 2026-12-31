package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A test makes volumes of podman only under names that start with the base of
// its names, and removeVolumesAtEnd removes them at the end of the test. A run
// that is killed, as by -timeout, runs no cleanup. The base says which process
// made it, so TestMain of a later run removes what that run left, once the
// process has ended.

// testBasePattern matches a base that testRun.base gives. Its groups are the
// three numbers of the testRun.
const testBasePattern = `sealabtest([0-9]+)p([0-9]+)t([0-9]+)x[0-9a-f]{12}`

// testVolume matches the name of a volume of a test: its groups are the base,
// and the groups of testBasePattern.
var testVolume = regexp.MustCompile(`^(` + testBasePattern + `)-r?vol-`)

// testRun is the process of a run of the tests: the namespace of its process
// number, the number, and the time of its start, which tells it from a later
// process of the same number.
type testRun struct{ pidns, pid, start uint64 }

// thisRun returns the testRun of this process.
func thisRun() (testRun, error) {
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return testRun{}, err
	}
	r := testRun{pid: uint64(os.Getpid())}
	if _, err := fmt.Sscanf(ns, "pid:[%d]", &r.pidns); err != nil {
		return testRun{}, fmt.Errorf("the namespace %q: %w", ns, err)
	}
	r.start, err = processStart(r.pid)
	return r, err
}

// processStart returns the time of the start of the process pid: field 22 of
// its stat, counted after the name, which can hold spaces.
func processStart(pid uint64) (uint64, error) {
	b, err := os.ReadFile("/proc/" + strconv.FormatUint(pid, 10) + "/stat")
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(b[strings.LastIndexByte(string(b), ')')+1:]))
	if len(f) < 20 {
		return 0, fmt.Errorf("the stat of %d is short", pid)
	}
	return strconv.ParseUint(f[19], 10, 64)
}

// base returns the base of names of the run r, with random digits of its own.
func (r testRun) base(random string) string {
	return fmt.Sprintf("sealabtest%dp%dt%dx%s", r.pidns, r.pid, r.start, random)
}

// ended reports whether the process of r is known to have ended, as seen by
// me. It is not known for a process of another namespace of process numbers,
// whose number says nothing here.
func (r testRun) ended(me testRun) bool {
	if r.pidns != me.pidns {
		return false
	}
	start, err := processStart(r.pid)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	return start != r.start
}

// podmanLines runs podman with args and returns the lines of its output.
func podmanLines(ctx context.Context, podman string, args ...string) ([]string, error) {
	out, err := exec.CommandContext(ctx, podman, args...).Output()
	if err != nil {
		if ee := (*exec.ExitError)(nil); errors.As(err, &ee) {
			err = fmt.Errorf("%w: %s", err, ee.Stderr)
		}
		return nil, fmt.Errorf("podman %q: %w", args, err)
	}
	return slices.DeleteFunc(strings.Split(string(out), "\n"), func(l string) bool { return l == "" }), nil
}

func listVolumes(ctx context.Context, podman string) ([]string, error) {
	return podmanLines(ctx, podman, "volume", "ls", "--format={{.Name}}")
}

// removeVolumesAtEnd arranges the removal of each volume of the names n at the
// end of the test, also when it fails. A caller registers it before anything
// makes a volume of n, and before the cleanups that stop what uses one.
func removeVolumesAtEnd(t *testing.T, podman string, n names) {
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		volumes, err := listVolumes(ctx, podman)
		if err != nil {
			t.Errorf("cleanup: %v", err)
		}
		for _, v := range volumes {
			if !strings.HasPrefix(v, n.baseName()+"-") {
				continue
			}
			if _, err := podmanLines(ctx, podman, "volume", "rm", "--force", "--", v); err != nil {
				t.Errorf("cleanup of the volume %s: %v", v, err)
			}
		}
	})
}

// createVolume makes the volume of podman that has the name, with opts. The
// name is one of names that removeVolumesAtEnd has.
func createVolume(t *testing.T, podman, name string, opts ...string) {
	t.Helper()
	args := append(append([]string{"volume", "create"}, opts...), name)
	if out, err := exec.Command(podman, args...).CombinedOutput(); err != nil {
		t.Fatalf("podman volume create %s: %v: %s", name, err, out)
	}
}

// removeVolumesOfEndedRuns removes each volume of a run of the tests that has
// ended, after the run's stopped containers that name it. A volume that
// another container names stays, as podman refuses to remove it.
func removeVolumesOfEndedRuns(podman string) error {
	me, err := thisRun()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	volumes, err := listVolumes(ctx, podman)
	if err != nil {
		return err
	}
	var errs []error
	for _, v := range volumes {
		m := testVolume.FindStringSubmatch(v)
		if m == nil {
			continue
		}
		var r testRun
		if _, err := fmt.Sscan(strings.Join(m[2:], " "), &r.pidns, &r.pid, &r.start); err != nil || !r.ended(me) {
			continue
		}
		containers, err := podmanLines(ctx, podman, "ps", "--all", "--filter", "volume="+v, "--format", "{{.Names}} {{.State}}")
		errs = append(errs, err)
		for _, c := range containers {
			name, state, _ := strings.Cut(c, " ")
			if strings.HasPrefix(name, m[1]+"-task-") && slices.Contains([]string{"created", "exited", "stopped"}, state) {
				_, err := podmanLines(ctx, podman, "rm", "--", name)
				errs = append(errs, err)
			}
		}
		_, err = podmanLines(ctx, podman, "volume", "rm", "--", v)
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
