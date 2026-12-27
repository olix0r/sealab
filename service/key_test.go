package service

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// testKey is made up. No test reads a real credential.
const testKey = "sk-test-not-a-key"

// keyFile writes content to a new file of the given mode, in a new directory
// of mode 0700, and returns its path. t.TempDir gives mode 0755, which
// ReadKey refuses for the directory of a key.
func keyFile(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "main")
	if err := os.Mkdir(p, 0o700); err != nil {
		t.Fatal(err)
	}
	p = filepath.Join(p, "key")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	return p
}

// keyIn writes a key file into a new directory of the given mode, and
// returns the file's path.
func keyIn(t *testing.T, dirMode os.FileMode) string {
	t.Helper()
	p := keyFile(t, testKey+"\n", 0o600)
	dir := filepath.Dir(p)
	if err := os.Chmod(dir, dirMode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	return p
}

// TestTheKeyRestsInADirectoryOfItsOwn checks the directory of the key file:
// a replacement renames a new file into it, so whoever can write in it, or
// list it, comes near the key.
func TestTheKeyRestsInADirectoryOfItsOwn(t *testing.T) {
	for _, mode := range []os.FileMode{0o700, 0o500} {
		if _, err := ReadKey(keyIn(t, mode)); err != nil {
			t.Errorf("a directory of mode %04o: %v", mode, err)
		}
	}
	for _, c := range []struct {
		mode os.FileMode
		want string
	}{
		{0o755, "0755"},
		{0o750, "0750"},
		{0o711, "0711"},
		{0o701, "0701"},
		{0o770, "0770"},
		{os.ModeSticky | 0o700, "1700"},
		{os.ModeSetgid | 0o700, "2700"},
	} {
		_, err := ReadKey(keyIn(t, c.mode))
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "directory") {
			t.Errorf("a directory of mode %04o: the error is %v, want one that names the directory and the mode %s", c.mode, err, c.want)
		}
	}
}

func TestTheKeysDirectoryIsNoLink(t *testing.T) {
	p := keyIn(t, 0o700)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Dir(p), link); err != nil {
		t.Fatal(err)
	}
	_, err := ReadKey(filepath.Join(link, "key"))
	if err == nil || !strings.Contains(err.Error(), "directory") {
		t.Fatalf("a key file in a linked directory: the error is %v, want a refusal that names the directory", err)
	}
}

func TestTheKeyFileIsNoLink(t *testing.T) {
	p := keyIn(t, 0o700)
	other := filepath.Join(filepath.Dir(p), "other")
	if err := os.Rename(p, other); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other", p); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadKey(p); err == nil || !strings.Contains(err.Error(), "the key file") {
		t.Fatalf("a key file that is a link: the error is %v, want a refusal", err)
	}
}

// TestARenameIntoTheDirectoryReachesTheNextRead is the replacement by a
// rename (docs/reference/inference.md, "The key file"): a new file in the same directory, renamed onto the key file.
// A file that is open keeps the old key, so a call in flight finishes with
// the key that it read.
func TestARenameIntoTheDirectoryReachesTheNextRead(t *testing.T) {
	p := keyIn(t, 0o700)
	held, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	tmp := filepath.Join(filepath.Dir(p), "new")
	if err := os.WriteFile(tmp, []byte("sk-test-not-a-key-B\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, p); err != nil {
		t.Fatal(err)
	}
	key, err := ReadKey(p)
	if err != nil || string(key) != "sk-test-not-a-key-B" {
		t.Fatalf("the read after the rename: %q, %v", key, err)
	}
	old := make([]byte, 64)
	n, _ := held.Read(old)
	if strings.TrimSpace(string(old[:n])) != testKey {
		t.Fatal("the file that was open before the rename does not hold the old key")
	}
}

func TestTheServiceRefusesAKeyFileOfAnotherMode(t *testing.T) {
	for _, mode := range []os.FileMode{0o700, 0o500, 0o640, 0o604, 0o600 | os.ModeSetuid, 0o600 | os.ModeSticky} {
		p := keyFile(t, testKey, mode)
		_, err := ReadKey(p)
		if err == nil || strings.Contains(err.Error(), testKey) {
			t.Errorf("mode %v: the error is %v", mode, err)
		}
	}
	for _, mode := range []os.FileMode{0o600, 0o400} {
		if _, err := ReadKey(keyFile(t, testKey, mode)); err != nil {
			t.Errorf("mode %v: %v", mode, err)
		}
	}
}

func TestTheServiceFollowsNoLinkToTheKeyFile(t *testing.T) {
	good := keyFile(t, testKey, 0o600)
	link := good + ".link"
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadKey(link); err == nil {
		t.Fatal("a link to the key file serves")
	}
}

func TestTheServiceDoesNotWaitOnAFIFO(t *testing.T) {
	p := keyFile(t, "", 0o600)
	os.Remove(p)
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skip("no FIFO here:", err)
	}
	done := make(chan error, 1)
	go func() { _, err := ReadKey(p); done <- err }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a FIFO serves as the key file")
		}
	case <-time.After(3 * time.Second):
		// A writer ends the open that waits, so that the test ends.
		if f, err := os.OpenFile(p, os.O_WRONLY, 0); err == nil {
			f.Close()
		}
		t.Fatal("the check of a FIFO waits for a writer")
	}
}

// A caller that reads a file that is no key gives the limit of its own file.
// ReadKeyFile returns each byte of it, and ParseKey takes a key alone.
func TestReadKeyFileReadsAFileUpToTheCallersLimit(t *testing.T) {
	content := "{\n" + strings.Repeat("x", MaxKey) + "\n}\n"
	p := keyFile(t, content, 0o600)
	if data, err := ReadKeyFile(p, len(content)); err != nil || string(data) != content {
		t.Fatalf("a file of the limit: %d bytes, %v", len(data), err)
	}
	if _, err := ReadKeyFile(p, len(content)-1); err == nil || !strings.Contains(err.Error(), "is larger than") {
		t.Fatalf("a file above the limit: the error is %v", err)
	}
	if _, err := ReadKey(p); err == nil || !strings.Contains(err.Error(), "is larger than 4096 bytes") {
		t.Fatalf("a key above MaxKey: the error is %v", err)
	}
}

// ParseKey refuses what a header cannot carry, and no error holds the key.
func TestParseKeyTakesOneKeyThatAHeaderCanCarry(t *testing.T) {
	if key, err := ParseKey([]byte(" " + testKey + "\n")); err != nil || string(key) != testKey {
		t.Fatalf("a key with white space around it: %q, %v", key, err)
	}
	for _, c := range []struct{ data, want string }{
		{"", "is empty"},
		{" \n", "is empty"},
		{testKey + "\n" + testKey, "cannot carry"},
		{testKey + "\x7f", "cannot carry"},
		{strings.Repeat("x", MaxKey+1), "is larger than 4096 bytes"},
	} {
		_, err := ParseKey([]byte(c.data))
		if err == nil || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), testKey) {
			t.Errorf("ParseKey of %d bytes: the error is %v, want %q", len(c.data), err, c.want)
		}
	}
}
