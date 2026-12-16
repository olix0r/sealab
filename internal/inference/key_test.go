package inference

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// keyIn writes a key file named key into a new directory of the given mode,
// and returns the file's path.
func keyIn(t *testing.T, dirMode os.FileMode) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "main")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "key")
	if err := os.WriteFile(p, []byte(testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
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

// TestNewRefusesAKeyInADirectoryThatOthersCanRead checks the start: a
// service with a key that it would refuse at each call does not start.
func TestNewRefusesAKeyInADirectoryThatOthersCanRead(t *testing.T) {
	_, err := New(Config{Name: "main.anthropic", KeyFile: keyIn(t, 0o755), Provider: testProvider(), Upstream: origin})
	if err == nil || !strings.Contains(err.Error(), "0755") || strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "main") {
		t.Fatalf("the error is %v, want one that names the mode and neither the key nor the path", err)
	}
}

// TestARenameIntoTheDirectoryReachesTheNextRead is the replacement of
// place-key.sh: a new file in the same directory, renamed onto the key file.
// A file that is open keeps the old key, so a call in flight finishes with
// the key that it read.
func TestARenameIntoTheDirectoryReachesTheNextRead(t *testing.T) {
	p := keyIn(t, 0o700)
	held, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	tmp := filepath.Join(filepath.Dir(p), ".place-key.x")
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
