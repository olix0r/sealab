package runner

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// runPartsScript runs the script of a start as the unit's command does, with
// the shell in place of "podman unshare" and the program fake in place of
// podman. It returns the exit status and the standard error.
func runPartsScript(t *testing.T, fake string, n int, rest ...string) (int, string) {
	t.Helper()
	args := append([]string{"-c", partsScript, "sh", fake, fmt.Sprint(n)}, rest...)
	cmd := exec.Command("/bin/sh", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err == nil {
			return 0, stderr.String()
		}
		if x, ok := err.(*exec.ExitError); ok {
			return x.ExitCode(), stderr.String()
		}
		t.Fatal(err)
	case <-time.After(30 * time.Second):
		cmd.Process.Kill()
		t.Fatal("the script did not end")
	}
	return -1, ""
}

// The script opens each part's directory, and refuses unless what it opened
// is the directory that the host gave. It gives podman the descriptor as the
// source of a bind mount, before the arguments of the run. A part that is no
// directory of its volume ends the script with status 3 and one line that
// names the task's path, and podman does not run. The cases beyond the first
// differ from it in what the path of the part is: a link at its end, a link
// in its middle, nothing, and an eighth part.
func TestThePartScriptMountsAnOpenedDirectoryAndRefusesAnyOtherPath(t *testing.T) {
	tmp, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	vol := filepath.Join(tmp, "vol")
	for _, d := range []string{"a/b", "other/x", "file-holder"} {
		if err := os.MkdirAll(filepath.Join(vol, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for link, target := range map[string]string{"end": "other", "a/mid": "../other"} {
		if err := os.Symlink(target, filepath.Join(vol, link)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(vol, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(tmp, "out")
	fake := filepath.Join(tmp, "fake")
	// fake writes its arguments, and the target of each descriptor that it
	// is given as a source.
	script := `#!/bin/sh
for a in "$@"; do
	echo "$a"
	case $a in
	--mount=*src=/proc/*) s=${a#*src=}; echo "-> $(readlink "${s%%,*}")" ;;
	esac
done > ` + out + "\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	rest := func(name, mode string) string { return "dst=/vol/" + name + ",nosuid,nodev" + mode }
	args := []string{"--rm", "--", "img", "true"}

	t.Run("directories", func(t *testing.T) {
		os.Remove(out)
		status, stderr := runPartsScript(t, fake, 2,
			append([]string{vol + "/a/b", rest("one", ""), vol + "/other", rest("two", ",ro")}, args...)...)
		if status != 0 || stderr != "" {
			t.Fatalf("status %d, standard error %q", status, stderr)
		}
		got, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		pid := regexp.MustCompile(`/proc/[0-9]+/fd/`)
		have := pid.ReplaceAllString(string(got), "/proc/PID/fd/")
		want := strings.Join([]string{
			"run",
			"--mount=type=bind,src=/proc/PID/fd/3,dst=/vol/one,nosuid,nodev",
			"-> " + vol + "/a/b",
			"--mount=type=bind,src=/proc/PID/fd/4,dst=/vol/two,nosuid,nodev,ro",
			"-> " + vol + "/other",
			"--rm", "--", "img", "true", "",
		}, "\n")
		if have != want {
			t.Fatalf("podman got\n%s\nwant\n%s", have, want)
		}
	})

	for _, c := range []struct{ name, dir string }{
		{"a link at the end of the path", vol + "/end"},
		{"a link in the middle of the path", vol + "/a/mid/x"},
		{"a missing directory", vol + "/missing"},
		{"a file", vol + "/file"},
	} {
		t.Run(c.name, func(t *testing.T) {
			os.Remove(out)
			status, stderr := runPartsScript(t, fake, 2, append([]string{vol + "/a/b", rest("one", ""), c.dir, rest("bad", "")}, args...)...)
			if status != partRefusedStatus {
				t.Fatalf("status %d, want %d", status, partRefusedStatus)
			}
			if want := "sealab: the part of the volume at /vol/bad is no directory in it\n"; stderr != want {
				t.Fatalf("standard error %q, want %q", stderr, want)
			}
			if _, err := os.Stat(out); err == nil {
				t.Fatal("podman ran")
			}
		})
	}

	t.Run("seven and eight parts", func(t *testing.T) {
		var seven []string
		for i := 1; i <= MaxParts; i++ {
			seven = append(seven, vol+"/other", rest(fmt.Sprint("p", i), ""))
		}
		os.Remove(out)
		if status, stderr := runPartsScript(t, fake, MaxParts, append(seven, args...)...); status != 0 || stderr != "" {
			t.Fatalf("seven parts: status %d, standard error %q", status, stderr)
		}
		os.Remove(out)
		eight := append(seven, vol+"/other", rest("p8", ""))
		status, stderr := runPartsScript(t, fake, MaxParts+1, append(eight, args...)...)
		if want := fmt.Sprintf("sealab: a task has at most %d parts of volumes\n", MaxParts); status != partRefusedStatus || stderr != want {
			t.Fatalf("eight parts: status %d, standard error %q, want %d and %q", status, stderr, partRefusedStatus, want)
		}
		if _, err := os.Stat(out); err == nil {
			t.Fatal("podman ran")
		}
	})
}
