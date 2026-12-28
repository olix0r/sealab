package host

import (
	"os"
	"path/filepath"
	"testing"
)

// The programs of the host are in /usr/bin when it holds a podman that runs,
// else in the directory of NixOS when that one does, and else in /usr/bin.
func TestProgramDirIsTheOneThatHoldsPodman(t *testing.T) {
	const usr, sw = "/usr/bin", "/run/current-system/sw/bin"
	for _, c := range []struct {
		name  string
		files map[string]os.FileMode
		want  string
	}{
		{"neither", nil, usr},
		{"/usr/bin", map[string]os.FileMode{usr: 0o755}, usr},
		{"NixOS", map[string]os.FileMode{sw: 0o755}, sw},
		{"both", map[string]os.FileMode{usr: 0o755, sw: 0o755}, usr},
		{"a file that does not run", map[string]os.FileMode{usr: 0o644, sw: 0o755}, sw},
	} {
		root := t.TempDir()
		for dir, mode := range c.files {
			if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, dir, "podman"), nil, mode); err != nil {
				t.Fatal(err)
			}
		}
		if got := ProgramDir(root); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}
