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

// TestNewRefusesAKeyInADirectoryThatOthersCanRead checks the start: a
// service with a key that it would refuse at each call does not start.
func TestNewRefusesAKeyInADirectoryThatOthersCanRead(t *testing.T) {
	_, err := New(Config{Name: "main.anthropic", KeyFile: keyIn(t, 0o755), Provider: testProvider(), Upstream: origin})
	if err == nil || !strings.Contains(err.Error(), "0755") || strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "main") {
		t.Fatalf("the error is %v, want one that names the mode and neither the key nor the path", err)
	}
}
