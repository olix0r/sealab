package install

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

const (
	nextSealabDigest = "sha256:3333333333333333333333333333333333333333333333333333333333333333"
	// The variables of a task's unit, as "systemctl show" prints them.
	detached = "SEALAB_TETHER_STDOUT=/o/d2 SEALAB_TETHER_STDOUT_KEEP=4096 SEALAB_TETHER_STDERR=/o/d2.log SEALAB_TETHER_STDERR_KEEP=4096"
	attached = detached + " SEALAB_TETHER_CALLER=/run/user/1000/sealab/linker/callers/t9"
	serving  = detached + " SEALAB_TETHER_SERVE=9 SEALAB_TETHER_TASK=s8"
)

func init() { builds[nextSealabDigest] = "v0.2.0" }

// installed is a host on which v0.1.0 is installed.
func installed(t *testing.T) *fake {
	t.Helper()
	f := newFake(t)
	f.must(Options{})
	f.changes, f.steps = nil, nil
	return f
}

// next gives f the files of v0.2.0, at the same prefix, with the same image of
// the telemetry service.
func (f *fake) next() {
	f.release(strings.TrimSuffix(f.h.Exe, "/bin/sealab"), "v0.2.0", nextSealabDigest, telemetryDigest)
}

// A second run with nothing to do changes and restarts nothing. It says only
// whether the Runner's unit names runsc.
func TestASecondRunChangesNothing(t *testing.T) {
	f := installed(t)
	f.must(Options{})
	if len(f.changes) != 0 || len(f.steps) != 1 || !f.said("the PATH holds no runsc") {
		t.Fatalf("a second run: changes %q, steps %q", f.changes, f.steps)
	}
}

// Another version moves the tag, replaces the units and restarts what changed,
// and the same command goes back. Neither binds the word again: the Linker
// refuses a new source while a daemon runs with it.
func TestAnotherVersionRestartsWhatChanged(t *testing.T) {
	f := installed(t)
	first := f.h.Build.Version
	f.next()
	f.fail["bind"] = errors.New("failed_precondition: the daemon d of the realm team runs")
	f.must(Options{})
	want := func(image, digest string) []string {
		return []string{
			"podman load -i " + strings.TrimSuffix(f.h.Exe, "bin/sealab") + image,
			"podman tag localhost/sealab@" + digest + " localhost/sealab:installed",
			"systemctl --user daemon-reload",
			"systemctl --user restart " + runnerService,
			"systemctl --user restart " + linkerService,
		}
	}
	if w := want("share/sealab/v0.2.0/sealab.oci.tar", nextSealabDigest); !slices.Equal(f.changes, w) {
		t.Fatalf("the update:\n%s", strings.Join(f.changes, "\n"))
	}
	f.changes = nil
	f.release(strings.TrimSuffix(f.h.Exe, "/bin/sealab"), first, sealabDigest, telemetryDigest)
	f.must(Options{})
	// The image of the old version is still there.
	if w := want("", sealabDigest)[1:]; !slices.Equal(f.changes, w) {
		t.Fatalf("the way back:\n%s", strings.Join(f.changes, "\n"))
	}
}

// A unit that does not run is started, and a Linker of another build is
// started again, though its file is as it was.
func TestAUnitThatDoesNotRunItsFileIsStarted(t *testing.T) {
	f := installed(t)
	f.active[runnerService] = false
	f.must(Options{})
	if want := []string{"systemctl --user restart " + runnerService}; !slices.Equal(f.changes, want) {
		t.Errorf("a stopped Runner: %q", f.changes)
	}

	f = installed(t)
	f.runs = build("v0.0.9")
	f.must(Options{})
	if !slices.Contains(f.changes, "systemctl --user restart "+linkerService) || !slices.Contains(f.changes, "systemctl --user restart "+runnerService) {
		t.Errorf("a Linker of another build: %q", f.changes)
	}

	// An install that ended between its write and its reload.
	f = installed(t)
	f.stale[linkerService] = true
	f.must(Options{})
	if want := []string{"systemctl --user daemon-reload", "systemctl --user restart " + linkerService}; !slices.Equal(f.changes, want) {
		t.Errorf("a unit that systemd did not read again: %q", f.changes)
	}
}

// An install that ended before systemd read its new units goes on.
func TestAnInstallThatEndedBeforeTheReloadGoesOn(t *testing.T) {
	f := installed(t)
	clear(f.active)
	clear(f.loaded)
	f.must(Options{})
	if len(f.changes) == 0 || f.changes[0] != "systemctl --user daemon-reload" || !f.active[linkerService] {
		t.Fatalf("%q", f.changes)
	}
}

// An update stops and removes the unit of the telemetry service of an earlier
// version before it starts the new one, because both write one store. An update
// that fails puts it back.
func TestAnUpdateTakesTheOldUnitOfTelemetryAway(t *testing.T) {
	const old = "sealab-svc-sealab.telemetry.write"
	for _, fails := range []bool{false, true} {
		f := installed(t)
		os.Remove(f.unitPath(telemetryName))
		text := "[Container]\nImage=localhost/sealab-svc-telemetry:dev\n"
		text = firstLine + sum(text) + "\n" + text
		put(t, f.unitPath(old), text, 0o644)
		f.active[old+".service"], f.loaded[old+".service"] = true, true
		f.active[telemetryService], f.loaded[telemetryService] = false, false
		f.changes = nil
		if fails {
			f.fail["systemctl --user restart "+telemetryService] = errors.New("no start")
			if err := f.install(Options{}); err == nil {
				t.Fatal("the install did not fail")
			}
			if f.read(old) != text || !f.active[old+".service"] || f.read(telemetryName) != "" {
				t.Errorf("the old unit is not back: %q", f.changes)
			}
			continue
		}
		f.must(Options{})
		want := []string{"systemctl --user stop " + old + ".service", "systemctl --user daemon-reload", "systemctl --user restart " + telemetryService}
		if !slices.Equal(f.changes, want) || f.read(old) != "" || f.read(telemetryName) == "" {
			t.Errorf("the changes %q, want %q", f.changes, want)
		}
	}
}

// --no-telemetry takes the service away from an install that has it.
func TestNoTelemetryTakesTheServiceAway(t *testing.T) {
	f := installed(t)
	f.must(Options{NoTelemetry: true})
	want := []string{"systemctl --user stop " + telemetryService, "systemctl --user daemon-reload", "systemctl --user restart " + linkerService}
	if !slices.Equal(f.changes, want) || f.read(telemetryName) != "" {
		t.Fatalf("%q", f.changes)
	}
}

// linker --check of the new version stops the command before any change.
func TestTheLinkersCheckStopsAnUpdate(t *testing.T) {
	f := installed(t)
	f.next()
	f.checked = errors.New("linker: the record abc does not restore")
	if got := f.refused(Options{}); len(got) != 1 || !strings.Contains(got[0], "the record abc does not restore") {
		t.Fatalf("%q", got)
	}
}

// A task that an earlier version ran without --detach can end with a restart, so
// the command refuses and names it, and prints nothing of its command line. An
// attached task of this version does not.
func TestAnAttachedTaskStopsAnUpdate(t *testing.T) {
	f := installed(t)
	f.realms["a1"] = "team"
	f.envs["sealab-realm-a1-t9.service"] = attached
	f.envs["sealab-realm-a1-d2.service"] = detached
	f.envs["sealab-realm-a1-s8.service"] = serving
	// Nothing restarts, so the task does not matter.
	f.must(Options{})
	f.next()
	got := f.refused(Options{})
	if len(got) != 1 || !strings.Contains(got[0], "task t9 in the realm team") || strings.Contains(got[0], "d2") || strings.Contains(got[0], "s8") {
		t.Fatalf("%q", got)
	}
	delete(f.envs, "sealab-realm-a1-t9.service")
	f.must(Options{})
}

// When the new version does not answer in time, the old units are back and
// started, and the command says so and fails.
func TestAVersionThatDoesNotAnswerIsTakenBack(t *testing.T) {
	f := installed(t)
	old := map[string]string{}
	for _, name := range []string{"sealab-runner", "sealab-linker", telemetryName} {
		old[name] = f.read(name)
	}
	f.next()
	f.deaf = nextSealabDigest
	err := f.h.Install(context.Background(), Options{})
	if err == nil || !strings.Contains(err.Error(), "did not answer with version v0.2.0") || !strings.Contains(err.Error(), "the old units are back") {
		t.Fatalf("%v", err)
	}
	for name, text := range old {
		if f.read(name) != text {
			t.Errorf("%s is not as before", name)
		}
	}
	tail := []string{"systemctl --user daemon-reload", "systemctl --user restart " + runnerService, "systemctl --user restart " + linkerService}
	if len(f.changes) < 3 || !slices.Equal(f.changes[len(f.changes)-3:], tail) || !slices.ContainsFunc(f.steps, func(s string) bool { return strings.Contains(s, "put the old units back") }) {
		t.Errorf("changes %q, steps %q", f.changes, f.steps)
	}
	if got := f.tags["localhost/sealab:installed"]; got != sealabDigest {
		t.Errorf("the tag holds %s", got)
	}
}

// A unit that does not start is taken back too, and so is a removed one. A
// first install has no old units, so it takes its own away.
func TestAFailedStartIsTakenBack(t *testing.T) {
	f := installed(t)
	f.next()
	before := f.read(telemetryName)
	f.fail["systemctl --user restart "+runnerService] = errors.New("Job for sealab-runner.service failed")
	err := f.h.Install(context.Background(), Options{NoTelemetry: true})
	if err == nil || !strings.Contains(err.Error(), "Job for sealab-runner.service failed") {
		t.Fatalf("%v", err)
	}
	if f.read(telemetryName) != before || !f.active[telemetryService] || !strings.Contains(f.read("sealab-runner"), sealabDigest) {
		t.Errorf("changes %q", f.changes)
	}
	// The old Runner does not start either, and the command says so.
	if !strings.Contains(err.Error(), "could not put all of them back") {
		t.Errorf("%v", err)
	}

	f = newFake(t)
	f.deaf = sealabDigest
	err = f.h.Install(context.Background(), Options{})
	if err == nil || f.read("sealab-linker") != "" || f.read("sealab-runner") != "" || f.read(telemetryName) != "" {
		t.Fatalf("a first install left its units: %v", err)
	}
	for _, service := range []string{linkerService, runnerService, telemetryService} {
		if f.active[service] {
			t.Errorf("%s runs", service)
		}
	}
	if _, err := os.Stat(f.unitPath("sealab-linker") + ".new"); err == nil {
		t.Error("a file is left")
	}
}

// A word sealab that leads elsewhere stays, and the command says where it
// leads.
func TestAWordThatLeadsElsewhereStays(t *testing.T) {
	f := installed(t)
	f.words["sealab"] = "localhost/mine:dev"
	f.next()
	f.must(Options{})
	if f.words["sealab"] != "localhost/mine:dev" || !slices.ContainsFunc(f.steps, func(s string) bool { return strings.Contains(s, "leads to localhost/mine:dev") }) {
		t.Errorf("the word leads to %s, steps %q", f.words["sealab"], f.steps)
	}
}

// A word that the root does not get, or that the command cannot read, keeps the
// new version: the command says what is left, and binds nothing that it did not
// see to be missing.
func TestAWordThatFailsKeepsTheUpdate(t *testing.T) {
	for _, c := range []string{"bind", "word"} {
		f := installed(t)
		delete(f.words, "sealab")
		f.next()
		f.fail[c] = errors.New("unavailable: " + c)
		err := f.h.Install(context.Background(), Options{})
		if err == nil || !strings.Contains(err.Error(), "unavailable: "+c) || !strings.Contains(err.Error(), "run this again") {
			t.Fatalf("%s: %v", c, err)
		}
		if !strings.Contains(f.read("sealab-linker"), nextSealabDigest) || f.words["sealab"] != "" {
			t.Errorf("%s: the update was taken back, or the word was bound: %q", c, f.changes)
		}
	}
}

// A tag that podman refuses stops the command before any unit changes: the word
// would lead to an image of another version.
func TestAFailedTagStopsTheUpdate(t *testing.T) {
	f := installed(t)
	before := f.read("sealab-linker")
	f.next()
	f.fail["podman tag"] = errors.New("no space left on device")
	err := f.h.Install(context.Background(), Options{})
	if err == nil || !strings.Contains(err.Error(), "no space left on device") || f.read("sealab-linker") != before {
		t.Fatalf("%v, changes %q", err, f.changes)
	}
}
