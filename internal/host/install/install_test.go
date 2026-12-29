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

const (
	linkerService    = "sealab-linker.service"
	runnerService    = "sealab-runner.service"
	telemetryService = "sealab-svc-sealab.telemetry.write.service"
	telemetryName    = "sealab-svc-sealab.telemetry.write"
)

// A first install turns linger on, loads the images, tags that of sealab,
// writes the units, starts them and gives the root the word sealab, in that
// order.
func TestAFirstInstallSetsTheHostUp(t *testing.T) {
	f := newFake(t)
	f.must(Options{})
	prefix := filepath.Dir(filepath.Dir(f.h.Exe))
	dir := filepath.Join(prefix, "share/sealab/v0.1.0")
	want := []string{
		"loginctl enable-linger",
		"podman load -i " + dir + "/sealab.oci.tar",
		"podman load -i " + dir + "/telemetry.oci.tar",
		"podman tag localhost/sealab@" + sealabDigest + " localhost/sealab:installed",
		"systemctl --user daemon-reload",
		"systemctl --user restart " + telemetryService,
		"systemctl --user restart " + runnerService,
		"systemctl --user restart " + linkerService,
		"bind sealab=localhost/sealab:installed",
	}
	if !slices.Equal(f.changes, want) {
		t.Fatalf("the changes:\n%s\nwant:\n%s", strings.Join(f.changes, "\n"), strings.Join(want, "\n"))
	}
	runner := f.read("sealab-runner")
	for _, line := range []string{
		"Image=localhost/sealab@" + sealabDigest + "\n",
		" --sealab-tether " + prefix + "/bin/sealab-tether --sealab-image localhost/sealab@" + sealabDigest + "\n",
	} {
		if !strings.Contains(runner, line) {
			t.Errorf("the Runner's unit lacks %q:\n%s", line, runner)
		}
	}
	for _, name := range []string{"sealab-runner", "sealab-linker", telemetryName} {
		text := f.read(name)
		first, rest, _ := strings.Cut(text, "\n")
		if first != firstLine+sum(rest) {
			t.Errorf("the first line of %s is %q", name, first)
		}
	}
	// The rest of each unit is that of units/, and of "host unit".
	linker := f.read("sealab-linker")
	_, rest, _ := strings.Cut(linker, "\n")
	if rest != strings.Replace(f.h.LinkerUnit, "Image=localhost/sealab:dev", "Image=localhost/sealab@"+sealabDigest, 1) {
		t.Errorf("the Linker's unit:\n%s", linker)
	}
	if telemetry := f.read(telemetryName); !strings.Contains(telemetry, "Image=localhost/sealab-svc-telemetry@"+telemetryDigest+"\n") ||
		!strings.Contains(telemetry, "--read-name sealab.telemetry.read\n") || strings.Contains(telemetry, "host unit printed") {
		t.Errorf("the unit of the telemetry service:\n%s", telemetry)
	}
}

// --no-telemetry leaves the service and its image out.
func TestNoTelemetryLeavesTheServiceOut(t *testing.T) {
	f := newFake(t)
	os.Remove(filepath.Join(filepath.Dir(f.h.Exe), "../share/sealab/v0.1.0/telemetry.oci.tar"))
	f.must(Options{NoTelemetry: true})
	if !f.active[linkerService] || f.read(telemetryName) != "" || f.active[telemetryService] || f.images["localhost/sealab-svc-telemetry@"+telemetryDigest] {
		t.Fatalf("want the Linker and no telemetry service: %q", f.changes)
	}
}

// --images names the directory of the archives.
func TestImagesNamesTheDirectory(t *testing.T) {
	f := newFake(t)
	dir := t.TempDir()
	archive(t, filepath.Join(dir, "sealab.oci.tar"), sealabDigest)
	archive(t, filepath.Join(dir, "telemetry.oci.tar"), telemetryDigest)
	f.must(Options{Images: dir})
	if !slices.Contains(f.changes, "podman load -i "+dir+"/sealab.oci.tar") {
		t.Fatalf("%q", f.changes)
	}
}

// A dry run says each step and changes nothing.
func TestADryRunChangesNothing(t *testing.T) {
	f := newFake(t)
	f.must(Options{DryRun: true})
	if len(f.changes) != 0 || f.read("sealab-linker") != "" {
		t.Fatalf("a dry run changed the host: %q", f.changes)
	}
	said := f.steps
	f.steps = nil
	f.must(Options{})
	if len(said) == 0 || !slices.Equal(said, f.steps) {
		t.Fatalf("a dry run says\n%q\nand a run\n%q", said, f.steps)
	}
}

// Every check that fails is reported at once, each with what is missing.
func TestEveryFailedCheckIsReportedAtOnce(t *testing.T) {
	f := newFake(t)
	root := f.h.Root
	put(t, filepath.Join(root, "proc/sys/kernel/osrelease"), "6.11.9\n", 0o644)
	for _, p := range []string{"usr/bin/podman", "usr/bin/systemd-cat", "usr/bin/mkdir", "bin/sh", "usr/lib/systemd/user-generators/podman-user-generator"} {
		os.Remove(filepath.Join(root, p))
	}
	put(t, filepath.Join(root, "etc/subuid"), "other:1:1\n", 0o644)
	os.Remove(filepath.Join(root, "etc/subgid"))
	os.Remove(filepath.Join(filepath.Dir(f.h.Exe), "sealab-tether"))
	os.Remove(filepath.Join(filepath.Dir(f.h.Exe), "../share/sealab/v0.1.0/sealab.oci.tar"))
	got := f.refused(Options{})
	for _, want := range []string{"6.12", "/usr/bin/podman", "/usr/bin/systemd-cat", "/usr/bin/mkdir", "/bin/sh", "Quadlet", "/etc/subuid", "/etc/subgid", "sealab-tether", "sealab.oci.tar"} {
		if !slices.ContainsFunc(got, func(p string) bool { return strings.Contains(p, want) }) {
			t.Errorf("no problem names %s: %q", want, got)
		}
	}
}

// The program at the path of sealab-tether is the monitor of each task. One
// that answers as conmon alone does, as a sealab-tether that carries no
// attached task does, or as one that takes no delivery does,
// stops the install.
func TestAProgramThatIsNotThisMonitorStopsTheInstall(t *testing.T) {
	for name, version := range map[string]string{
		"conmon":             "conmon version 2.1.13\ncommit: 0123abc\n",
		"an older tether":    "conmon version 2.1.13\n",
		"some other program": "",
		// The tether of v0.1.0-rc.3.
		"a tether that takes no connection": "conmon version 2.1.13\ncaller: SEALAB_TETHER_CALLER\n",
		// The tether of v0.1.0-rc.4.
		"a tether of v0.1.0-rc.4":         "conmon version 2.1.13\ncaller: SEALAB_TETHER_CALLER\ncalls: 1\n",
		"a tether that takes no delivery": "conmon version 2.1.13\ncaller: SEALAB_TETHER_CALLER\nhanded: SEALAB_TETHER_LINKER\n",
	} {
		f := newFake(t)
		f.tether = version
		tether := filepath.Join(filepath.Dir(f.h.Exe), "sealab-tether")
		if got := f.refused(Options{}); len(got) != 1 || !strings.Contains(got[0], tether+" --version") {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// Each check alone stops the install, also a dry run.
func TestEachCheckStopsTheInstall(t *testing.T) {
	for name, c := range map[string]struct {
		break_ func(*fake)
		want   string
	}{
		"the Nix module":       {func(f *fake) { f.nix = true }, "sealab-apply.service"},
		"no user manager":      {func(f *fake) { f.fail["systemctl --user show"] = errors.New("Failed to connect to bus") }, "Failed to connect to bus"},
		"a tether that cannot": {func(f *fake) { f.fail["sealab-tether --version"] = errors.New("exec format error") }, "exec format error"},
		"no version":           {func(f *fake) { f.h.Build.Version = "" }, "--images"},
		"an archive that is none": {func(f *fake) {
			put(f.t, filepath.Join(filepath.Dir(f.h.Exe), "../share/sealab/v0.1.0/sealab.oci.tar"), "no tar", 0o644)
		}, "sealab.oci.tar"},
		"a path that a unit cannot hold": {func(f *fake) {
			f.release(filepath.Join(f.t.TempDir(), "a b"), "v0.1.0", sealabDigest, telemetryDigest)
		}, "a b"},
		"a unit of another place": {func(f *fake) { f.source[linkerService] = "/etc/containers/systemd/users/sealab-linker.container" }, "/etc/containers/systemd/users/sealab-linker.container"},
	} {
		for _, dry := range []bool{true, false} {
			f := newFake(t)
			c.break_(f)
			got := f.refused(Options{DryRun: dry})
			if len(got) != 1 || !strings.Contains(got[0], c.want) {
				t.Errorf("%s: want one problem with %q, got %q", name, c.want, got)
			}
		}
	}
}

// A unit file of one of the names that the command did not write, or that
// changed since, stops it, which shows the difference and no value of a
// variable.
func TestAUnitFileThatIsNotAsWrittenStopsTheInstall(t *testing.T) {
	f := newFake(t)
	put(t, f.unitPath("sealab-linker"), f.h.LinkerUnit+"Environment=TOKEN=hunter2\n", 0o644)
	got := strings.Join(f.refused(Options{}), "\n")
	for _, want := range []string{f.unitPath("sealab-linker"), "\n+Image=localhost/sealab@" + sealabDigest, "\n-Image=localhost/sealab:dev", "\n-Environment=TOKEN="} {
		if !strings.Contains(got, want) {
			t.Errorf("the refusal lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "hunter2") {
		t.Errorf("the refusal prints a value:\n%s", got)
	}

	f = newFake(t)
	f.must(Options{})
	changed := f.read("sealab-runner") + "MemoryMax=1G\n"
	put(t, f.unitPath("sealab-runner"), changed, 0o644)
	got = strings.Join(f.refused(Options{}), "\n")
	if !strings.Contains(got, f.unitPath("sealab-runner")) || !strings.Contains(got, "\n-MemoryMax=1G") {
		t.Errorf("a changed unit:\n%s", got)
	}
	if f.read("sealab-runner") != changed {
		t.Error("the unit changed")
	}

	// A link, as home-manager places a file, is not a file of the command.
	f = newFake(t)
	os.MkdirAll(filepath.Dir(f.unitPath("sealab-linker")), 0o755)
	if err := os.Symlink("/nowhere", f.unitPath("sealab-linker")); err != nil {
		t.Fatal(err)
	}
	if got := f.refused(Options{}); len(got) != 1 || !strings.Contains(got[0], "not a regular file") {
		t.Errorf("a link: %q", got)
	}
}

// systemd and Quadlet ignore space around "=" and join a line that ends with
// "\" to the next one. The difference hides a value in each of these forms.
func TestTheDifferenceHidesAValueInEachForm(t *testing.T) {
	for _, lines := range []string{
		"Environment = A=hunter2",
		"Environment =A=hunter2",
		"PodmanArgs = --env=A=hunter2",
		"Environment=A=1 \\\n  B=hunter2",
		"Environment=A=1 \\\n  B=2 \\\n  C=hunter2",
		"PodmanArgs=--init \\\n  --env=A=hunter2",
		"Environment=A=1 \\\n# a comment\n  B=hunter2",
		"Environment= \\\n  A=hunter2",
		"Environment \\\n  = A=hunter2",
	} {
		f := newFake(t)
		put(t, f.unitPath("sealab-linker"), f.h.LinkerUnit+lines+"\nMemoryMax=1G\n", 0o644)
		got := strings.Join(f.refused(Options{}), "\n")
		if strings.Contains(got, "hunter2") {
			t.Errorf("%q: the refusal prints a value:\n%s", lines, got)
		}
		// The line after the directive is not hidden.
		if !strings.Contains(got, "\n-MemoryMax=1G") {
			t.Errorf("%q: the refusal lacks the line after:\n%s", lines, got)
		}
	}
}

// The install ends with an error when the Linker does not answer with the
// version of the command.
func TestAnInstallWaitsForTheLinker(t *testing.T) {
	f := newFake(t)
	f.deaf = sealabDigest
	err := f.h.Install(context.Background(), Options{})
	if err == nil || !strings.Contains(err.Error(), "v0.1.0") || !strings.Contains(err.Error(), "journalctl") {
		t.Fatalf("%v", err)
	}
}

// A user who may not turn linger on gets the command that root runs, before
// any change to the host.
func TestARefusedLingerStopsTheInstall(t *testing.T) {
	f := newFake(t)
	f.fail["loginctl enable-linger"] = errors.New("Access denied")
	err := f.install(Options{})
	if err == nil || !strings.Contains(err.Error(), "Access denied") || !strings.Contains(err.Error(), `"sudo loginctl enable-linger me"`) {
		t.Fatalf("%v", err)
	}
	if len(f.changes) != 0 || f.read("sealab-linker") != "" {
		t.Errorf("changes %q", f.changes)
	}
}

// A load that fails, or after which podman lacks the image, stops the command
// before any unit file changes. It is the last load, so that no later step
// needs the image and stops the command in its place.
func TestALoadThatLeavesNoImageStopsTheInstall(t *testing.T) {
	for name, c := range map[string]struct {
		break_ func(f *fake, archive string)
		want   string
	}{
		"a failed load": {func(f *fake, archive string) {
			f.fail["podman load -i "+archive] = errors.New("no space left on device")
		}, "no space left on device"},
		"a lost image": {func(f *fake, archive string) { f.lost = filepath.Base(archive) }, "does not hold localhost/sealab-svc-telemetry@" + telemetryDigest},
	} {
		f := newFake(t)
		c.break_(f, filepath.Join(filepath.Dir(f.h.Exe), "../share/sealab/v0.1.0/telemetry.oci.tar"))
		err := f.install(Options{})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		for _, unit := range []string{"sealab-linker", "sealab-runner", telemetryName} {
			if f.read(unit) != "" {
				t.Errorf("%s: %s is written", name, unit)
			}
		}
	}
}
