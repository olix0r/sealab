package demo

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// placeKey runs place-key.sh in a terminal that script(1) makes, types line
// into it, and returns the script's output and its exit status. The key is
// made up.
func placeKey(t *testing.T, line string, args ...string) (string, int) {
	t.Helper()
	if _, err := exec.LookPath("script"); err != nil {
		t.Skip("script(1) of util-linux makes the terminal that place-key.sh needs, and this host has none")
	}
	cmd := exec.Command("script", "-q", "-e", "-c", "sh place-key.sh "+strings.Join(args, " "), "/dev/null")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The line waits for the script to turn the echo off, so that the
	// terminal does not echo it into the output.
	go func() {
		time.Sleep(300 * time.Millisecond)
		stdin.Write([]byte(line + "\n"))
		time.Sleep(300 * time.Millisecond)
		stdin.Close()
	}()
	err = cmd.Wait()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return out.String(), code
}

func modeOf(t *testing.T, p string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode()
}

func inode(t *testing.T, p string) uint64 {
	t.Helper()
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return info.Sys().(*syscall.Stat_t).Ino
}

// TestPlaceKeyPlacesTheKeyInADirectoryOfItsOwn checks the layout that the
// unit mounts: a directory of mode 0700 that holds the file key, of mode
// 0600.
func TestPlaceKeyPlacesTheKeyInADirectoryOfItsOwn(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "main")
	out, code := placeKey(t, "made-up-key-A", filepath.Join(dir, "key"))
	if code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if strings.Contains(out, "made-up-key-A") {
		t.Fatalf("the output shows the key: %s", out)
	}
	if m := modeOf(t, dir); m != os.ModeDir|0o700 {
		t.Errorf("the directory has mode %v, want drwx------", m)
	}
	if m := modeOf(t, filepath.Join(dir, "key")); m != 0o600 {
		t.Errorf("the key file has mode %v, want -rw-------", m)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "key")); string(data) != "made-up-key-A\n" {
		t.Errorf("the key file holds %q", data)
	}
}

// TestPlaceKeyReplacesByARenameInTheDirectory checks that --replace makes a
// new file, so that a reader that holds the old file open keeps the old key.
func TestPlaceKeyReplacesByARenameInTheDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "main")
	key := filepath.Join(dir, "key")
	if out, code := placeKey(t, "made-up-key-A", key); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	before := inode(t, key)
	held, err := os.Open(key)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if out, code := placeKey(t, "made-up-key-B", key); code == 0 || !strings.Contains(out, "--replace") {
		t.Fatalf("a second place without --replace: exit %d: %s", code, out)
	}
	if out, code := placeKey(t, "made-up-key-B", "--replace", key); code != 0 {
		t.Fatalf("exit %d: %s", code, out)
	}
	if inode(t, key) == before {
		t.Error("--replace wrote into the old file, and did not rename a new one onto it")
	}
	if data, _ := os.ReadFile(key); string(data) != "made-up-key-B\n" {
		t.Errorf("after --replace, the key file holds %q", data)
	}
	old := make([]byte, 64)
	n, _ := held.Read(old)
	if string(old[:n]) != "made-up-key-A\n" {
		t.Errorf("the file that was open before --replace holds %q", old[:n])
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("the directory holds %d entries after --replace, want the key file alone", len(entries))
	}
}

func TestPlaceKeyRefusesAnotherName(t *testing.T) {
	p := filepath.Join(t.TempDir(), "main.key")
	out, code := placeKey(t, "made-up-key-A", p)
	if code == 0 || !strings.Contains(out, "/key") {
		t.Fatalf("exit %d: %s; want a refusal that names /key", code, out)
	}
	if _, err := os.Lstat(p); err == nil {
		t.Fatal("the refused place made the file")
	}
}

// TestPlaceKeyRefusesADirectoryThatOthersCanReach checks that the directory
// gives the group and others no access: the instance refuses such a
// directory.
func TestPlaceKeyRefusesADirectoryThatOthersCanReach(t *testing.T) {
	for _, mode := range []os.FileMode{0o750, 0o705, 0o711, 0o500} {
		dir := filepath.Join(t.TempDir(), "main")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		out, code := placeKey(t, "made-up-key-A", filepath.Join(dir, "key"))
		if code == 0 || !strings.Contains(out, "chmod 700") || !strings.Contains(out, "needs mode 0700") {
			t.Errorf("a directory of mode %04o: exit %d: %s; want a refusal that says chmod 700", mode, code, out)
		}
		if _, err := os.Lstat(filepath.Join(dir, "key")); err == nil {
			t.Errorf("a directory of mode %04o: the refused place made the file", mode)
		}
	}
}
