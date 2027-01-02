package secrets

import (
	"path/filepath"
	"slices"
	"testing"
)

// synced puts a stand-in in the place of syncDir, and returns the directories
// that it got since the last call, below dir, sorted and each once.
func synced(t *testing.T, dir string) func() []string {
	t.Helper()
	was := syncDir
	t.Cleanup(func() { syncDir = was })
	var got []string
	syncDir = func(path string) error {
		rel, err := filepath.Rel(dir, path)
		got = append(got, rel)
		return err
	}
	return func() []string {
		slices.Sort(got)
		out := slices.Compact(got)
		got = nil
		return out
	}
}

// A crash loses an entry whose directory was not synced: so each directory in
// which an entry was made or removed, and which is still there, is synced.
func TestSetRemoveAndInitSyncEachDirectoryThatTheyChange(t *testing.T) {
	top := t.TempDir()
	s := New(filepath.Join(top, "secrets"))
	got := synced(t, top)
	want := func(step string, dirs ...string) {
		t.Helper()
		if have := got(); !slices.Equal(have, dirs) {
			t.Errorf("%s syncs %v, want %v", step, have, dirs)
		}
	}
	if err := s.Init(testKey, []byte("sealed")); err != nil {
		t.Fatal(err)
	}
	want("Init", ".", "secrets")
	set(t, s, "a/b/one", "v")
	want("a first value two directories deep", "secrets/values", "secrets/values/a", "secrets/values/a/b")
	set(t, s, "a/b/two", "v")
	want("a second value beside it", "secrets/values", "secrets/values/a", "secrets/values/a/b")
	remove := func(name string) {
		t.Helper()
		if err := s.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	remove("a/b/one")
	want("a removal that leaves the directory", "secrets/values/a/b")
	remove("a/b/two")
	want("a removal that empties two", "secrets/values")
}
