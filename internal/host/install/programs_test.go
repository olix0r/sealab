package install

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const swBin = "/run/current-system/sw/bin"

// nixos moves the programs of f's host to where NixOS has them.
func (f *fake) nixos() {
	f.t.Helper()
	for _, p := range []string{"podman", "systemd-cat", "mkdir", "rm", "timeout"} {
		os.Remove(filepath.Join(f.h.Root, "usr/bin", p))
		put(f.t, filepath.Join(f.h.Root, swBin, p), "", 0o755)
	}
}

// On a host with its programs in the directory of NixOS, each unit names them
// there, and the Runner gets the two that it runs.
func TestTheUnitsNameTheProgramsWhereNixOSHasThem(t *testing.T) {
	f := newFake(t)
	f.nixos()
	f.must(Options{})
	for _, name := range []string{"sealab-runner", "sealab-linker", telemetryName} {
		text := f.read(name)
		if !strings.Contains(text, "\nExecStartPre="+swBin+"/mkdir ") || strings.Contains(text, "/usr/bin/") {
			t.Errorf("%s:\n%s", name, text)
		}
	}
	// The step that decrypts the key of the store names three more.
	step := "rm -f \"$$1\"; test ! -e \"$$0\" || exec " + swBin + "/timeout 20 " + swBin + "/systemd-creds decrypt "
	if linker := f.read("sealab-linker"); !strings.Contains(linker, "ExecStartPre=-/bin/sh -c '"+swBin+"/"+step) {
		t.Errorf("the Linker's unit:\n%s", linker)
	}
	want := "\nExec=runner --podman " + swBin + "/podman --systemd-cat " + swBin + "/systemd-cat "
	if runner := f.read("sealab-runner"); !strings.Contains(runner, want) {
		t.Errorf("the Runner's unit lacks %q:\n%s", want, runner)
	}
}

// The install checks each program that a unit names, but systemd-creds, which
// the secrets alone need.
func TestTheInstallNeedsEachProgramThatAUnitNames(t *testing.T) {
	named := regexp.MustCompile(`/usr/bin/([a-z0-9-]+)`)
	f := newFake(t)
	programs := map[string]bool{}
	for _, text := range []string{f.h.LinkerUnit, f.h.RunnerUnit, f.h.TelemetryUnit} {
		for _, m := range named.FindAllStringSubmatch(text, -1) {
			programs[m[1]] = true
		}
	}
	if !programs["systemd-creds"] {
		t.Fatalf("no unit names systemd-creds: %v", programs)
	}
	delete(programs, "systemd-creds")
	// A host that lacks systemd-creds installs, as the fake does.
	f.must(Options{})
	for program := range programs {
		t.Run(program, func(t *testing.T) {
			f := newFake(t)
			os.Remove(filepath.Join(f.h.Root, "usr/bin", program))
			got := f.refused(Options{})
			if len(got) != 1 || !strings.Contains(got[0], "/usr/bin/"+program) {
				t.Errorf("%q", got)
			}
		})
	}
}

// Each program is checked in the one directory that holds podman.
func TestAProgramIsCheckedInTheDirectoryOfPodman(t *testing.T) {
	f := newFake(t)
	f.nixos()
	put(t, filepath.Join(f.h.Root, "usr/bin/mkdir"), "", 0o755)
	os.Remove(filepath.Join(f.h.Root, swBin, "mkdir"))
	got := f.refused(Options{})
	if len(got) != 1 || !strings.Contains(got[0], swBin+"/mkdir") {
		t.Errorf("%q", got)
	}
}

// A host with no podman learns how to get it, also one of NixOS.
func TestAHostWithNoPodmanLearnsHowToGetIt(t *testing.T) {
	f := newFake(t)
	os.Remove(filepath.Join(f.h.Root, "usr/bin/podman"))
	got := f.refused(Options{})
	if !slices.ContainsFunc(got, func(p string) bool {
		return strings.Contains(p, "install podman with the packages of your distribution") && strings.Contains(p, "on NixOS set virtualisation.podman.enable = true")
	}) {
		t.Errorf("%q", got)
	}
}

// With its programs in /usr/bin, a host has the units of units/ with its images
// and its sealab-tether, and no byte else: another text would restart them at
// an update.
func TestAHostOfUsrBinHasTheUnitsAsTheyAre(t *testing.T) {
	f := newFake(t)
	put(t, filepath.Join(f.h.Root, swBin, "podman"), "", 0o755)
	f.must(Options{})
	ref := "localhost/sealab@" + sealabDigest
	tether := filepath.Join(filepath.Dir(f.h.Exe), "sealab-tether")
	image := []string{"Image=localhost/sealab:dev\n", "Image=" + ref + "\n"}
	for name, want := range map[string]string{
		"sealab-linker": strings.NewReplacer(image...).Replace(f.h.LinkerUnit),
		"sealab-runner": strings.NewReplacer(append(image, " --sealab-tether %h/.cargo/bin/sealab-tether\n", " --sealab-tether "+tether+" --sealab-image "+ref+"\n")...).Replace(f.h.RunnerUnit),
		telemetryName:   strings.Replace(f.h.TelemetryUnit, "Image=localhost/sealab-svc-telemetry:dev\n", "Image=localhost/sealab-svc-telemetry@"+telemetryDigest+"\n", 1),
	} {
		if got := f.read(name); got != firstLine+sum(want)+"\n"+want {
			t.Errorf("%s:\n%s\nwant after the first line:\n%s", name, got, want)
		}
	}
}
