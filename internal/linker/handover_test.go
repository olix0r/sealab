package linker

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// A Linker removes at its start the directories beside the root's socket that an
// earlier version made for its sockets and records.
func TestAStartRemovesTheDirectoriesOfAnEarlierVersion(t *testing.T) {
	sockets := shortDir(t)
	f := &serveFixture{fr: newFakeRunner(), log: &lockedBuffer{}}
	f.more = func(c *Config) { c.SocketDir = sockets }
	f.l, f.dir = newTestLinker(t, f.fr, f.config)
	for _, name := range []string{"calls", "callers"} {
		old := filepath.Join(sockets, name)
		if err := os.MkdirAll(old, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(old, "0123.conns"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.restart(t, nil)
	for _, name := range []string{"calls", "callers"} {
		if _, err := os.Lstat(filepath.Join(sockets, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("after the start, the directory %s: %v", name, err)
		}
	}
}
