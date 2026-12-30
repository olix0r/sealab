package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/host"
)

// The host of the command holds the path by which the user ran it, from
// os.Args[0] as a shell finds it, and the store of Nix.
func TestTheHostHoldsThePathByWhichTheUserRanSealab(t *testing.T) {
	env := hostAt(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(exe, filepath.Join(dir, "sealab")); err != nil {
		t.Fatal(err)
	}
	args := os.Args[0]
	t.Cleanup(func() { os.Args[0] = args })
	t.Setenv("PATH", dir)
	t.Chdir(dir)
	for _, call := range []string{"sealab", "./sealab", filepath.Join(dir, "sealab")} {
		os.Args[0] = call
		h, err := theHost(env, nil)
		if err != nil {
			t.Fatal(err)
		}
		if h.Called != filepath.Join(dir, "sealab") || h.Store != "/nix/store" {
			t.Errorf("%q: Called %q, Store %q", call, h.Called, h.Store)
		}
	}
}

// The help says how the unit names sealab-tether, and what the command does for
// a path of the store of Nix.
func TestTheHelpOfHostInstallSaysHowTheUnitNamesSealabTether(t *testing.T) {
	help := strings.Join(strings.Fields(hostInstallHelp), " ")
	for _, s := range []string{
		"The Runner's unit names sealab-tether in the directory through which you ran sealab, when the program there is the one beside this binary, and else beside this binary.",
		"The command refuses a path below /nix/store, which a garbage collection removes: add sealab to a Nix profile first.",
	} {
		if !strings.Contains(help, s) {
			t.Errorf("the help lacks %q:\n%s", s, hostInstallHelp)
		}
	}
}

// Both helps name each unit file that an install writes or removes.
func TestTheHelpsOfTheInstallNameEachUnitFile(t *testing.T) {
	files, err := filepath.Glob("../../units/*.container")
	if err != nil || len(files) == 0 {
		t.Fatalf("the unit files are %q, %v", files, err)
	}
	for _, file := range append(files, "sealab-svc-"+host.TelemetryWriteName+".container") {
		for name, help := range map[string]string{"install": hostInstallHelp, "uninstall": hostUninstallHelp} {
			if !strings.Contains(help, filepath.Base(file)) {
				t.Errorf("the help of host %s lacks %s", name, filepath.Base(file))
			}
		}
	}
}
