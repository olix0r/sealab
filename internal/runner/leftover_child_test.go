package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// These tests need no podman: a script stands in for it. Each runs the test
// binary again for TestTheChildOfTheLeftoverTests alone, so that a run of the
// tests fails or is killed while its volumes are there.

// leftoverChild says what the child does: "fail", "kill", or "next", a run
// that makes nothing.
const leftoverChild = "SEALAB_TEST_LEFTOVER"

// standInVolumes is a stand-in for podman that holds volumes, and the
// containers that name them.
type standInVolumes struct{ bin, dir string }

func newStandInVolumes(t *testing.T) standInVolumes {
	t.Helper()
	s := standInVolumes{bin: t.TempDir(), dir: t.TempDir()}
	for _, d := range []string{"volumes", "holders"} {
		if err := os.Mkdir(filepath.Join(s.dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	script := `#!/bin/sh
store='` + s.dir + `'
case "$1 $2" in
"volume create") for name; do :; done; : >"$store/volumes/$name" ;;
"volume ls") ls "$store/volumes" ;;
"volume rm")
	for name; do :; done
	[ -e "$store/volumes/$name" ] || exit 1
	[ "$3" != --force ] && [ -s "$store/holders/$name" ] && exit 2
	rm -f "$store/volumes/$name" "$store/holders/$name" ;;
"ps --all") for a; do case $a in volume=*) cat "$store/holders/${a#volume=}" 2>/dev/null ;; esac; done ;;
"rm --") sed -i "/^$3 /d" "$store"/holders/* ;;
*) exit 125 ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(s.bin, "podman"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return s
}

// hold records a container of the name, in the state, that names the volume.
func (s standInVolumes) hold(t *testing.T, volume, container, state string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, "holders", volume), []byte(container+" "+state+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (s standInVolumes) volumes(t *testing.T) []string {
	t.Helper()
	es, err := os.ReadDir(filepath.Join(s.dir, "volumes"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// run runs the child, which does what, and returns its output and its end.
func (s standInVolumes) run(t *testing.T, what string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTheChildOfTheLeftoverTests$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), leftoverChild+"="+what, "PATH="+s.bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestTheChildOfTheLeftoverTests(t *testing.T) {
	what := os.Getenv(leftoverChild)
	if what == "" {
		t.Skipf("%s is not set: the leftover tests run this one", leftoverChild)
	}
	if what == "next" {
		return
	}
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Fatal(err)
	}
	n := randomNames(t)
	removeVolumesAtEnd(t, podman, n)
	// One as a test makes it, and two as a Runner of the names does.
	createVolume(t, podman, n.offeredVolume("test"))
	createVolume(t, podman, n.offeredVolume("team.keys"))
	createVolume(t, podman, n.realmVolume("ab12", "data"))
	if what == "kill" {
		syscall.Kill(os.Getpid(), syscall.SIGKILL)
		select {}
	}
	t.Fatal("the child fails, as it is told to")
}

func TestATestThatFailsLeavesNoVolume(t *testing.T) {
	s := newStandInVolumes(t)
	// A volume of a run that lives: this one.
	live := randomNames(t).offeredVolume("live")
	createVolume(t, filepath.Join(s.bin, "podman"), live)
	out, err := s.run(t, "fail")
	if err == nil || !strings.Contains(out, "as it is told to") {
		t.Fatalf("the child ended %v: %s", err, out)
	}
	if got := s.volumes(t); !slices.Equal(got, []string{live}) {
		t.Fatalf("after the failed test the volumes are %q, want %q alone", got, live)
	}
}

func TestTheNextRunRemovesTheVolumesOfAKilledRun(t *testing.T) {
	s := newStandInVolumes(t)
	podman := filepath.Join(s.bin, "podman")
	me, err := thisRun()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := s.run(t, "kill"); err == nil || !strings.Contains(err.Error(), "killed") {
		t.Fatalf("the child ended %v, want killed: %s", err, out)
	}
	left := s.volumes(t)
	if len(left) != 3 {
		t.Fatalf("the killed run left %q, want three volumes", left)
	}
	// A stopped container of the killed run holds no volume in use.
	base, _, _ := strings.Cut(left[0], "-")
	s.hold(t, left[0], base+"-task-ab12", "exited")

	// A process that has the number of an ended one is not that run.
	reused := testRun{me.pidns, me.pid, me.start + 1}.base("0123456789ab") + "-vol-x"
	createVolume(t, podman, reused)

	// What stays: a volume of a run that lives, of a run in another
	// namespace of process numbers, of names from which no run shows, of
	// another Runner, and one that a running container holds.
	held := testRun{me.pidns, me.pid, me.start + 2}.base("0123456789ab")
	stay := []string{
		randomNames(t).offeredVolume("live"),
		testRun{me.pidns + 1, me.pid, me.start + 1}.base("0123456789ab") + "-vol-x",
		"sealabtest0123456789ab-vol-x",
		"sealab-vol-test0123456789ab",
		held + "-rvol-ab12-data",
	}
	for _, v := range stay {
		createVolume(t, podman, v)
	}
	s.hold(t, held+"-rvol-ab12-data", held+"-task-ab12", "running")

	if out, err := s.run(t, "next"); err != nil {
		t.Fatalf("the next run ended %v: %s", err, out)
	}
	slices.Sort(stay)
	if got := s.volumes(t); !slices.Equal(got, stay) {
		t.Fatalf("after the next run the volumes are\n%q, want\n%q", got, stay)
	}
}
