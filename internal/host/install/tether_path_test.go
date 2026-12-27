package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// link makes the link dir/name to target.
func link(t *testing.T, target, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

// profile runs the fake's sealab through links in a directory of their own, as
// a profile gives them, and returns that directory.
func (f *fake) profile() string {
	f.t.Helper()
	dir := filepath.Join(f.t.TempDir(), "profile", "bin")
	for _, name := range []string{"sealab", "sealab-tether"} {
		link(f.t, filepath.Join(filepath.Dir(f.h.Exe), name), dir, name)
	}
	f.h.Called = filepath.Join(dir, "sealab")
	return dir
}

// The Runner's unit names sealab-tether by the directory through which the user
// ran sealab, when the program there is the one beside the binary, and else
// beside the binary.
func TestTheUnitNamesSealabTetherByTheDirectoryOfTheCall(t *testing.T) {
	for name, c := range map[string]struct {
		// call sets the path of the call, and returns the directory that the
		// unit is to name, or "" for that of the binary.
		call func(*fake) string
	}{
		"links to both programs": {(*fake).profile},
		"a link to a directory": {func(f *fake) string {
			dir := f.t.TempDir()
			link(f.t, filepath.Dir(f.h.Exe), dir, "bin")
			f.h.Called = filepath.Join(dir, "bin", "sealab")
			return filepath.Join(dir, "bin")
		}},
		"a link to sealab alone": {func(f *fake) string {
			dir := f.t.TempDir()
			link(f.t, f.h.Exe, dir, "sealab")
			f.h.Called = filepath.Join(dir, "sealab")
			return ""
		}},
		"another sealab-tether there": {func(f *fake) string {
			dir := f.t.TempDir()
			link(f.t, f.h.Exe, dir, "sealab")
			put(f.t, filepath.Join(dir, "sealab-tether"), "", 0o755)
			f.h.Called = filepath.Join(dir, "sealab")
			return ""
		}},
		"no path of the call": {func(f *fake) string { return "" }},
	} {
		f := newFake(t)
		beside := filepath.Dir(f.h.Exe)
		dir := c.call(f)
		if dir == "" {
			dir = beside
		}
		f.must(Options{})
		if want := " --sealab-tether " + dir + "/sealab-tether "; !strings.Contains(f.read("sealab-runner"), want) {
			t.Errorf("%s: the Runner's unit lacks %q:\n%s", name, want, f.read("sealab-runner"))
		}
	}
}

// A path below the store of Nix goes at a garbage collection after an update,
// so an install that would name one is refused, and one through a profile is
// not.
func TestAnInstallThatWouldNameAPathOfTheStoreIsRefused(t *testing.T) {
	f := newFake(t)
	// The store holds the release, as that of "nix run" does.
	f.h.Store = filepath.Dir(filepath.Dir(f.h.Exe))
	f.h.Called = f.h.Exe
	for _, dry := range []bool{true, false} {
		got := f.refused(Options{DryRun: dry})
		if len(got) != 1 || !strings.Contains(got[0], filepath.Dir(f.h.Exe)+"/sealab-tether") || !strings.Contains(got[0], "add sealab to a profile first") {
			t.Fatalf("dry run %v: %q", dry, got)
		}
	}
	// A directory whose name starts as that of the store is not below it.
	f.h.Store = filepath.Dir(f.h.Exe)[:len(filepath.Dir(f.h.Exe))-1]
	f.must(Options{DryRun: true})

	f.h.Store = filepath.Dir(filepath.Dir(f.h.Exe))
	dir := f.profile()
	f.must(Options{})
	if !strings.Contains(f.read("sealab-runner"), " --sealab-tether "+dir+"/sealab-tether ") {
		t.Errorf("the Runner's unit:\n%s", f.read("sealab-runner"))
	}
}

// The difference that an uninstall shows is to the text that an install
// writes, so it names sealab-tether as an install does.
func TestTheDifferenceOfAnUninstallNamesSealabTetherAsAnInstallDoes(t *testing.T) {
	f := newFake(t)
	f.profile()
	f.must(Options{})
	put(t, f.unitPath("sealab-runner"), f.read("sealab-runner")+"MemoryMax=1G\n", 0o644)
	_, err := f.h.Uninstall(t.Context(), true)
	if err == nil || !strings.Contains(err.Error(), "-MemoryMax=1G") || strings.Contains(err.Error(), "--sealab-tether") {
		t.Errorf("%v", err)
	}
}
