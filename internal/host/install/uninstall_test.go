package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func (f *fake) uninstall(dry bool) ([]string, error) { return f.h.Uninstall(context.Background(), dry) }

// uninstall stops and removes the three units alone, and says what stays.
func TestUninstallRemovesItsUnitsAlone(t *testing.T) {
	f := installed(t)
	other := f.unitPath("sealab-svc-anthropic")
	put(t, other, "[Unit]\n", 0o644)
	left, err := f.uninstall(false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"systemctl --user stop " + linkerService,
		"systemctl --user stop " + runnerService,
		"systemctl --user stop " + telemetryService,
		"systemctl --user daemon-reload",
	}
	if !slices.Equal(f.changes, want) {
		t.Errorf("changes:\n%s", strings.Join(f.changes, "\n"))
	}
	for _, name := range []string{"sealab-linker", "sealab-runner", telemetryName} {
		if f.read(name) != "" {
			t.Errorf("%s is there", name)
		}
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("the unit of another service: %v", err)
	}
	all := strings.Join(left, "\n")
	for _, want := range []string{
		filepath.Join(f.h.StateHome, "sealab/state"), filepath.Join(f.h.StateHome, "sealab/output"), filepath.Join(f.h.StateHome, "sealab/services"),
		filepath.Join(f.h.ConfigHome, "sealab/secrets"), "podman volume ls --filter label=sealab.realm", "podman images",
		f.h.Exe, filepath.Join(filepath.Dir(f.h.Exe), "sealab-tether"), "linger",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("what is left lacks %q:\n%s", want, all)
		}
	}
	// A second run finds nothing.
	f.changes = nil
	if _, err := f.uninstall(false); err != nil || len(f.changes) != 0 {
		t.Errorf("a second run: %v, %q", err, f.changes)
	}
}

func TestADryUninstallChangesNothing(t *testing.T) {
	f := installed(t)
	if _, err := f.uninstall(true); err != nil || len(f.changes) != 0 || f.read("sealab-linker") == "" {
		t.Fatalf("%v, %q", err, f.changes)
	}
	said := f.steps
	if len(said) == 0 {
		t.Fatal("no step")
	}
	f.steps = nil
	if _, err := f.uninstall(false); err != nil || !slices.Equal(said, f.steps) {
		t.Fatalf("%v: a dry run says %q, a run %q", err, said, f.steps)
	}
}

// Each refusal of uninstall stands before any change: a task that runs, which
// it names with its realm, a unit file that is not as written, and the module
// of Nix.
func TestUninstallRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		break_ func(*fake)
		want   []string
	}{
		"a detached task":                       {func(f *fake) { f.realms["a1"] = "team"; f.envs["sealab-realm-a1-d2.service"] = detached }, []string{`the task d2 in the realm team runs, and an uninstall leaves it with no Runner: wait for it, or stop it with "sealab task stop d2". When a daemon runs it, stop the daemon with "sealab daemon stop NAME --realm team"`}},
		"a realm that the Linker does not name": {func(f *fake) { f.envs["sealab-realm-a1-b2-c3.service"] = detached }, []string{"task c3 in the realm b2"}},
		"a changed unit":                        {func(f *fake) { put(f.t, f.unitPath("sealab-runner"), f.read("sealab-runner")+"MemoryMax=1G\n", 0o644) }, []string{"\n-MemoryMax=1G"}},
		"a unit by hand":                        {func(f *fake) { put(f.t, f.unitPath("sealab-linker"), f.h.LinkerUnit, 0o644) }, []string{"did not write it", "\n+" + firstLine}},
		"the Nix module":                        {func(f *fake) { f.nix = true }, []string{"sealab-apply.service"}},
		"no user manager":                       {func(f *fake) { f.fail["systemctl --user show"] = errors.New("no bus") }, []string{"no bus"}},
	} {
		for _, dry := range []bool{true, false} {
			f := installed(t)
			c.break_(f)
			_, err := f.uninstall(dry)
			var r *Refusal
			if !errors.As(err, &r) || len(f.changes) != 0 {
				t.Fatalf("%s: %v, changes %q", name, err, f.changes)
			}
			got := strings.Join(r.Problems, "\n")
			for _, want := range c.want {
				if !strings.Contains(got, want) {
					t.Errorf("%s: the refusal lacks %q:\n%s", name, want, got)
				}
			}
		}
	}
}

// The key of the store of secrets is in the runtime directory in clear text. The
// uninstall removes it after the Linker stopped.
func TestUninstallRemovesTheKeyOfTheStore(t *testing.T) {
	f := installed(t)
	key := filepath.Join(f.h.RuntimeDir, "sealab", "key", "store")
	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	put(t, key, "made-up-key", 0o600)
	if _, err := f.uninstall(true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(key); err != nil {
		t.Errorf("a dry run: %v", err)
	}
	f.steps = nil
	if _, err := f.uninstall(false); err != nil {
		t.Fatal(err)
	}
	stop, remove := slices.Index(f.steps, "systemctl --user stop "+linkerService), slices.Index(f.steps, "remove "+key)
	if _, err := os.Lstat(key); err == nil || stop < 0 || remove < stop {
		t.Errorf("the key: %v, the steps %q", err, f.steps)
	}
}
