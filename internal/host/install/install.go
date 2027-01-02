// Package install sets sealab up on a host from files that the host holds: the
// units of the Runner, the Linker and the telemetry service.
//
// It keeps no state of its own. The first line of each unit file that it writes
// says so and holds the sum of the rest, so the file alone says whether it is
// still as written.
package install

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/version"
)

// Run runs a program of the host and returns its standard output. The error
// holds what the program wrote on standard error.
type Run func(ctx context.Context, name string, args ...string) (string, error)

// Linker is what an install asks of the Linker that runs.
type Linker interface {
	// Version returns the build of the Linker.
	Version(ctx context.Context) (version.Build, error)
	// Word returns the source of the root's word for an image, or "".
	Word(ctx context.Context, word string) (string, error)
	// Bind gives the root the word for image.
	Bind(ctx context.Context, word, image string) error
	// Realms returns the name of each realm of the host by its id.
	Realms(ctx context.Context) (map[string]string, error)
}

// Host is the host that an install acts on.
type Host struct {
	// Build is that of the running binary, and Exe its real path.
	Build version.Build
	Exe   string
	// Called is the absolute path by which the user ran the binary, or empty.
	Called string
	// Store is the store of Nix, or empty for none. It is /nix/store but in a
	// test.
	Store string
	// Runsc is the absolute path of gVisor's runsc on the PATH of the user, or
	// empty for a host with none.
	Runsc string
	// ConfigHome, StateHome and RuntimeDir are those of the user.
	ConfigHome, StateHome, RuntimeDir string
	UID                               int
	User                              string
	// Root stands before each path of a file of the system that a check
	// reads. It is empty but in a test.
	Root string
	Run  Run
	// Linker asks the Linker on the socket of the host.
	Linker Linker
	// Check is "sealab linker --check" of this binary.
	Check func() error
	// RunnerUnit, LinkerUnit and TelemetryUnit are the files of units/.
	RunnerUnit, LinkerUnit, TelemetryUnit string
	// Step says one step, before it is taken, or what the command leaves as it
	// is.
	Step func(string)
	// Wait bounds the wait for the Linker, and Pause is between two asks.
	Wait, Pause time.Duration
}

// Options are those of "sealab host install".
type Options struct {
	DryRun, NoTelemetry bool
	// Images is the directory of the image archives, or empty for that
	// beside the binary.
	Images string
}

// Refusal is what the checks found. Nothing changed.
type Refusal struct {
	// Problems are one for each check that failed. A problem with a
	// difference has it in the lines below its first.
	Problems []string
}

func (r *Refusal) Error() string {
	return "the checks failed, and nothing changed: " + strings.Join(r.Problems, "; ")
}

const (
	linkerUnit    = "sealab-linker"
	runnerUnit    = "sealab-runner"
	telemetryUnit = "sealab-telemetry"
	// oldTelemetryUnit is the unit of the telemetry service of an earlier
	// version. Two units must not write one store, so an install removes it.
	oldTelemetryUnit = "sealab-svc-" + host.TelemetryWriteName

	sealabImage    = "localhost/sealab"
	telemetryImage = "localhost/sealab-svc-telemetry"
	// word is the root's word for the image of the version. It leads to the
	// tag installedImage, which each install moves: the Linker takes no new
	// source for a word while a daemon runs with it.
	word           = "sealab"
	installedImage = sealabImage + ":installed"
	// monitorLine is the line of "sealab-tether --version" that names the
	// variable of the socket of an attached task.
	monitorLine = "serve: SEALAB_TETHER_SERVE"
)

// units are the units that an install owns, in the order of their starts: the
// Linker sends its records from its start.
var units = []string{oldTelemetryUnit, telemetryUnit, runnerUnit, linkerUnit}

// plan is what an install is to do.
type plan struct {
	// images are the archives, each with its name by digest.
	images []archived
	// want is the text of each unit, and have that of its file now. A unit
	// with no text is not there.
	want, have map[string]string
	// restart holds the units to start or start again, and reload says
	// that systemd has to read its units though no file changes.
	restart map[string]bool
	reload  bool
}

type archived struct{ file, ref string }

// Install installs the version of h.Build.
func (h *Host) Install(ctx context.Context, o Options) error {
	p, problems := h.check(ctx, o)
	if len(problems) > 0 {
		return &Refusal{problems}
	}
	return h.apply(ctx, p, o.DryRun)
}

// check makes every check, and changes nothing.
func (h *Host) check(ctx context.Context, o Options) (*plan, []string) {
	p := &plan{want: map[string]string{}, have: map[string]string{}, restart: map[string]bool{}}
	var problems []string
	bad := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }

	manager := h.checkManager(ctx, bad)
	h.checkSystem(bad)
	tether := h.tether()
	h.checkTether(ctx, tether, bad)
	if h.Store != "" && strings.HasPrefix(tether, h.Store+"/") {
		bad("the Runner's unit would name %s, and a garbage collection removes such a path of the store of Nix after an update: add sealab to a profile first, with \"nix profile add github:olix0r/sealab/stable\", and run the sealab of the profile", tether)
	}

	dir := o.Images
	if dir == "" {
		if h.Build.Version == "" {
			bad("this binary holds no version, so it cannot find its images: name their directory with --images")
		} else {
			dir = filepath.Join(filepath.Dir(h.Exe), "..", "share", "sealab", h.Build.Version)
		}
	}
	refs := map[string]string{}
	wanted := []struct{ unit, file, image string }{{linkerUnit, "sealab.oci.tar", sealabImage}}
	if !o.NoTelemetry {
		wanted = append(wanted, struct{ unit, file, image string }{telemetryUnit, "telemetry.oci.tar", telemetryImage})
	}
	for _, w := range wanted {
		if dir == "" {
			break
		}
		file := filepath.Join(dir, w.file)
		digest, err := archiveDigest(file)
		if err != nil {
			bad("no image archive %s (%v): get the files of the release with install.sh, or name their directory with --images", file, err)
			continue
		}
		refs[w.unit] = w.image + "@" + digest
		p.images = append(p.images, archived{file, refs[w.unit]})
	}

	for _, unit := range units {
		have, err := h.readUnit(unit)
		var changed *changedError
		if errors.As(err, &changed) {
			have = changed.text
		} else if err != nil {
			bad("%v", err)
			continue
		}
		p.have[unit] = have
		// A unit whose image is unknown has no text to compare with.
		ref := refs[linkerUnit]
		if unit == telemetryUnit {
			ref = refs[telemetryUnit]
		}
		if ref != "" {
			text, err := h.unitText(unit, ref, tether, o.NoTelemetry)
			if err != nil {
				if unit == runnerUnit {
					bad("%v", err)
				}
				continue
			}
			p.want[unit] = text
		}
		if changed != nil {
			bad("%s: %s. Keep what you want of it elsewhere, then remove the file. The difference to the file that this command writes:\n%s", h.unitPath(unit), changed.why, diff(have, p.want[unit]))
		}
		if manager {
			h.checkSource(ctx, unit, bad)
		}
	}
	if err := h.Check(); err != nil {
		bad("the Linker of this version cannot start with what the host holds: %v", err)
	}
	if manager {
		h.checkRestarts(ctx, p, bad)
	}
	return p, problems
}

// checkRestarts fills in the units to start, and refuses a restart that ends a
// task: one that an earlier version started with "task run" without --detach
// ends with its call, and a restart of the Linker can end the call.
func (h *Host) checkRestarts(ctx context.Context, p *plan, bad func(string, ...any)) {
	for _, unit := range units {
		if p.want[unit] == "" {
			continue
		}
		state, _ := h.show(ctx, "ActiveState", unit+".service")
		load, _ := h.show(ctx, "LoadState", unit+".service")
		stale, _ := h.show(ctx, "NeedDaemonReload", unit+".service")
		changed := p.want[unit] != p.have[unit]
		if !changed && (load != "loaded" || stale == "yes") {
			p.reload = true
		}
		if changed || state != "active" || load != "loaded" || stale == "yes" {
			p.restart[unit] = true
		}
	}
	// An install can end between a new unit file and its start.
	if p.want[linkerUnit] != "" && !p.restart[linkerUnit] {
		if b, err := h.Linker.Version(ctx); err != nil || !h.runs(b) {
			p.restart[linkerUnit], p.restart[runnerUnit] = true, true
		}
	}
	if !p.restart[linkerUnit] && !p.restart[runnerUnit] {
		return
	}
	tasks, err := h.tasks(ctx)
	if err != nil {
		bad("cannot list the tasks that run: %v", err)
		return
	}
	for _, t := range tasks {
		env, err := h.show(ctx, "Environment", t.unit)
		switch {
		case err != nil:
			bad("cannot read how the %s started: %v", t, err)
		case runner.EndsWithLinker(env):
			bad("the %s runs, and \"sealab task run\" without --detach waits for it: a restart of the Linker can end it. Wait for it, or stop it with \"sealab task stop %s\"", t, t.id)
		}
	}
}

// task is a task that runs, by the unit that holds it.
type task struct{ unit, id, realm string }

func (t task) String() string { return "task " + t.id + " in the realm " + t.realm }

// tasks returns the tasks that run, by their units: the unit of the task t of
// the realm /a is sealab-realm-a-t.service. Each realm is named by its name,
// when the Linker gives it, and else by its id.
func (h *Host) tasks(ctx context.Context) ([]task, error) {
	out, err := h.systemctl(ctx, "list-units", "--type=service", "--state=activating,active,deactivating,reloading", "--plain", "--no-legend", "sealab-realm-*.service")
	if err != nil {
		return nil, err
	}
	// A Linker that does not answer names no realm.
	names, _ := h.Linker.Realms(ctx)
	var tasks []task
	for line := range strings.Lines(out) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		path, ok := strings.CutPrefix(strings.TrimSuffix(fields[0], ".service"), "sealab-realm-")
		ids := strings.Split(path, "-")
		if !ok || len(ids) < 2 {
			continue
		}
		t := task{unit: fields[0], id: ids[len(ids)-1]}
		// The nearest realm above that has a name.
		for i := len(ids) - 2; i >= 0 && t.realm == ""; i-- {
			t.realm = names[ids[i]]
		}
		if t.realm == "" {
			t.realm = ids[len(ids)-2]
		}
		tasks = append(tasks, t)
	}
	return tasks, nil
}

// checkManager reports whether the user manager answers, and refuses a host
// where the module of Nix runs sealab.
func (h *Host) checkManager(ctx context.Context, bad func(string, ...any)) bool {
	load, err := h.show(ctx, "LoadState", "sealab-apply.service")
	switch {
	case err != nil:
		bad("the user manager of systemd does not answer (%v): run this as the user of sealab, in a login session or with XDG_RUNTIME_DIR=/run/user/%d", err, h.UID)
		return false
	case load != "not-found":
		bad("the Nix module services.sealab runs sealab on this host (it has the unit sealab-apply.service): update it with your flake, or remove the module first")
	}
	return true
}

// checkSystem checks what the host needs: docs/reference/install.md, "What
// the host needs".
func (h *Host) checkSystem(bad func(string, ...any)) {
	release, err := os.ReadFile(h.Root + "/proc/sys/kernel/osrelease")
	var major, minor int
	if err == nil {
		_, err = fmt.Sscanf(string(release), "%d.%d", &major, &minor)
	}
	switch {
	case err != nil:
		bad("cannot read the version of the kernel: %v", err)
	case major < 6 || major == 6 && minor < 12:
		bad("the kernel is %d.%d, and the Runner needs Linux 6.12 or later: update the kernel", major, minor)
	}
	dir := host.ProgramDir(h.Root)
	podman := dir + "/podman"
	// Each program that a unit names, but systemd-creds: the secrets alone
	// need it.
	for _, program := range []string{podman, dir + "/systemd-cat", dir + "/mkdir", dir + "/rm", dir + "/timeout", "/bin/sh"} {
		switch {
		case host.Executable(h.Root + program):
		case program == podman:
			bad("no program %s: install podman with the packages of your distribution, and on NixOS set virtualisation.podman.enable = true", program)
		default:
			bad("no program %s: install it at that path, with the packages of your distribution", program)
		}
	}
	if !slices.ContainsFunc([]string{"/usr/lib/systemd/user-generators/podman-user-generator", "/usr/local/lib/systemd/user-generators/podman-user-generator", "/etc/systemd/user-generators/podman-user-generator"},
		func(p string) bool { return host.Executable(h.Root + p) }) {
		bad("no generator of Quadlet for a user: install podman with Quadlet")
	}
	for _, file := range []string{"/etc/subuid", "/etc/subgid"} {
		text, _ := os.ReadFile(h.Root + file)
		if !slices.ContainsFunc(strings.Split(string(text), "\n"), func(line string) bool {
			owner, _, _ := strings.Cut(line, ":")
			return owner != "" && (owner == h.User || owner == strconv.Itoa(h.UID))
		}) {
			bad("%s gives %s no range of sub-ids, which rootless podman needs: add one, as with \"sudo usermod --add-subuids 100000-165535 --add-subgids 100000-165535 %s\"", file, h.User, h.User)
		}
	}
}

// tether is the path of sealab-tether that an install names. It is in the
// directory of h.Called when the program there is the one beside the binary,
// and else beside the binary. A directory of links, such as a Nix profile,
// keeps its path through an update, and the real path of a binary may not.
func (h *Host) tether() string {
	beside := filepath.Join(filepath.Dir(h.Exe), "sealab-tether")
	if h.Called == "" {
		return beside
	}
	there := filepath.Join(filepath.Dir(h.Called), "sealab-tether")
	real, err := filepath.EvalSymlinks(there)
	if want, wantErr := filepath.EvalSymlinks(beside); err != nil || wantErr != nil || real != want {
		return beside
	}
	return there
}

// runscOption is the option of the Runner's unit that names runsc, or nothing
// for a host with no runsc that the Runner takes. The Runner then refuses each
// task under sandbox.
func (h *Host) runscOption() string {
	if !runner.ValidRunsc(h.Runsc) {
		return ""
	}
	return " --sealab-runsc " + h.Runsc
}

// sayRunsc says whether the Runner's unit names runsc. Its words hold for a
// unit that this run writes and for one that it leaves as it is.
func (h *Host) sayRunsc() {
	const see = `docs/reference/install.md, "The sandbox"`
	switch {
	case h.Runsc == "":
		h.Step("with no --sealab-runsc in the Runner's unit, sealab refuses --sandbox: the PATH holds no runsc (" + see + ")")
	case h.runscOption() == "":
		h.Step("with no --sealab-runsc in the Runner's unit, sealab refuses --sandbox: the path " + h.Runsc + " of runsc is no clean absolute path of letters, digits and . _ + - (" + see + ")")
	default:
		h.Step("with --sealab-runsc " + h.Runsc + " in the Runner's unit, a task under --sandbox runs under that runsc")
	}
}

// checkTether checks that the program at tether is a sealab-tether that the
// Runner can use as podman's monitor, and that takes a caller's connection at the
// task's socket. A conmon, and an older sealab-tether, say a version of conmon too,
// so the check asks for the line that they do not say.
func (h *Host) checkTether(ctx context.Context, tether string, bad func(string, ...any)) {
	if !host.Executable(tether) {
		bad("no program %s: the files of a release hold it beside sealab", tether)
		return
	}
	out, err := h.Run(ctx, tether, "--version")
	if err != nil {
		bad("the Runner cannot use %s: \"%s --version\" fails: %v", tether, tether, err)
		return
	}
	if !slices.Contains(strings.Split(out, "\n"), monitorLine) {
		bad("the Runner cannot use %s as the monitor of podman: \"%s --version\" lacks the line %q: take the sealab-tether of this version, which the files of a release hold beside sealab", tether, tether, monitorLine)
	}
}

// checkSource refuses a unit of a name of ours that another file states.
func (h *Host) checkSource(ctx context.Context, unit string, bad func(string, ...any)) {
	source, err := h.show(ctx, "SourcePath", unit+".service")
	if err == nil && source != "" && source != h.unitPath(unit) {
		bad("%s.service is stated by %s, which this command did not write: stop the unit and remove that file first", unit, source)
	}
}

func (h *Host) systemctl(ctx context.Context, args ...string) (string, error) {
	return h.Run(ctx, "systemctl", append([]string{"--user"}, args...)...)
}

func (h *Host) show(ctx context.Context, property, unit string) (string, error) {
	out, err := h.systemctl(ctx, "show", "--property="+property, "--value", unit)
	return strings.TrimSpace(out), err
}

// unitDir is the directory of Quadlet of the user.
func (h *Host) unitDir() string { return filepath.Join(h.ConfigHome, "containers", "systemd") }

func (h *Host) unitPath(unit string) string {
	return filepath.Join(h.unitDir(), unit+".container")
}

// servingUnits returns the file names of the operator's units of services. A
// unit sealab-svc-NAME serves a name, and that of oldTelemetryUnit is not the
// operator's.
func (h *Host) servingUnits() []string {
	// A directory that does not read holds no unit to name.
	entries, _ := os.ReadDir(h.unitDir())
	var names []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "sealab-svc-") && strings.HasSuffix(name, ".container") && name != oldTelemetryUnit+".container" {
			names = append(names, name)
		}
	}
	return names
}

// changedError is a unit file that is not as the command wrote it.
type changedError struct{ text, why string }

func (e *changedError) Error() string { return e.why }

// readUnit returns the text of the file of unit, or "" when there is none.
func (h *Host) readUnit(unit string) (string, error) {
	path := h.unitPath(unit)
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "", nil
	case err != nil:
		return "", err
	case !info.Mode().IsRegular():
		return "", fmt.Errorf("%s is not a regular file, so this command did not write it: remove it first", path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	first, rest, _ := strings.Cut(string(b), "\n")
	stated, ours := strings.CutPrefix(first, firstLine)
	switch {
	case !ours:
		return "", &changedError{string(b), "this command did not write it"}
	case stated != sumOf(rest):
		return "", &changedError{string(b), "it changed since this command wrote it"}
	}
	return string(b), nil
}

func sumOf(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

// unitText is the file of unit for the image ref, with tether as the path of
// sealab-tether, or "" for oldTelemetryUnit. The text is that of units/ with the
// values of this host, and with its programs where host.ProgramDir finds them.
// With noTelemetry, the Linker gets no socket of the telemetry service.
func (h *Host) unitText(unit, ref, tether string, noTelemetry bool) (string, error) {
	var text string
	// Each pair is a part of the text and what takes its place.
	var parts []string
	programs := host.ProgramDir(h.Root)
	switch unit {
	case linkerUnit:
		text = h.LinkerUnit
		parts = []string{"Image=" + sealabImage + ":dev\n", "Image=" + ref + "\n"}
		if noTelemetry {
			parts = append(parts, " --telemetry %t/sealab/telemetry/telemetry.sock", "")
		}
	case runnerUnit:
		if !host.SafePath(tether) {
			return "", fmt.Errorf("the path %s of sealab-tether holds a character that a unit does not carry as it is: install sealab at a path of letters, digits and . _ / @ + -", tether)
		}
		text = h.RunnerUnit
		parts = []string{"Image=" + sealabImage + ":dev\n", "Image=" + ref + "\n",
			" --sealab-tether %h/.cargo/bin/sealab-tether\n", " --sealab-tether " + tether + " --sealab-image " + ref + h.runscOption() + "\n"}
		// The Runner's own defaults are the programs of host.UsrBin.
		if programs != host.UsrBin {
			parts = append(parts, "Exec=runner ", "Exec=runner --podman "+programs+"/podman --systemd-cat "+programs+"/systemd-cat ")
		}
	case telemetryUnit:
		text = h.TelemetryUnit
		parts = []string{"Image=" + telemetryImage + ":dev\n", "Image=" + ref + "\n"}
	case oldTelemetryUnit:
		return "", nil
	}
	for i := 0; i < len(parts); i += 2 {
		if !strings.Contains(text, parts[i]) {
			return "", fmt.Errorf("the unit %s of this binary lacks %q", unit, parts[i])
		}
		text = strings.Replace(text, parts[i], parts[i+1], 1)
	}
	// The programs that a step before a start names.
	for _, program := range []string{"mkdir", "rm", "timeout", "systemd-creds"} {
		text = strings.ReplaceAll(text, host.UsrBin+"/"+program+" ", programs+"/"+program+" ")
	}
	return firstLine + sumOf(text) + "\n" + text, nil
}

// apply takes the steps of p, or only says them in a dry run. A step that
// fails after the first change to a unit puts the old units and the tag back.
func (h *Host) apply(ctx context.Context, p *plan, dry bool) error {
	step := func(say string, do func() error) error {
		h.Step(say)
		if dry {
			return nil
		}
		if err := do(); err != nil {
			return fmt.Errorf("%s: %w", say, err)
		}
		return nil
	}
	run := func(name string, args ...string) error {
		return step(name+" "+strings.Join(args, " "), func() error {
			_, err := h.Run(ctx, name, args...)
			return err
		})
	}

	// The install does not act on these units, so it says so before its first
	// change.
	if served := h.servingUnits(); len(served) > 0 {
		h.Step("leave " + strings.Join(served, ", ") + " in " + h.unitDir() + " as is: a unit of the host serves no name, so the names that such units serve answer no more. Make each such unit a daemon, as \"sealab skill changes\" says in the entry \"the Linker owns the realm `sys`\"")
	}

	if linger, _ := h.Run(ctx, "loginctl", "show-user", strconv.Itoa(h.UID), "--property=Linger", "--value"); strings.TrimSpace(linger) != "yes" {
		if err := run("loginctl", "enable-linger"); err != nil {
			return fmt.Errorf("%w: turn linger on as root, with \"sudo loginctl enable-linger %s\", and run this again", err, h.User)
		}
	}
	for _, image := range p.images {
		if _, err := h.Run(ctx, "podman", "image", "exists", image.ref); err == nil {
			continue
		}
		if err := run("podman", "load", "-i", image.file); err != nil {
			return err
		}
		if _, err := h.Run(ctx, "podman", "image", "exists", image.ref); err != nil && !dry {
			return fmt.Errorf("podman loaded %s and does not hold %s: %w", image.file, image.ref, err)
		}
	}

	// Also with no change of the unit: an operator runs the install again
	// after an install of runsc, and reads here why --sandbox is still refused.
	if p.want[runnerUnit] != "" {
		h.sayRunsc()
	}

	ref := p.images[0].ref
	// back is the id of the image that the tag held before this run moved it,
	// or "".
	var back string
	if have := h.imageID(ctx, installedImage); have == "" || have != h.imageID(ctx, ref) {
		if err := run("podman", "tag", ref, installedImage); err != nil {
			return err
		}
		back = have
	}

	// touched are the units whose files changed, and tried those that were
	// stopped or started.
	touched, tried := map[string]bool{}, map[string]bool{}
	change := func() error {
		for _, unit := range units {
			switch {
			case p.want[unit] == p.have[unit]:
				continue
			case p.want[unit] == "":
				tried[unit] = true
				if err := run("systemctl", "--user", "stop", unit+".service"); err != nil {
					return err
				}
				touched[unit] = true
				if err := step("remove "+h.unitPath(unit), func() error { return os.Remove(h.unitPath(unit)) }); err != nil {
					return err
				}
			default:
				touched[unit] = true
				if err := step("write "+h.unitPath(unit), func() error { return h.writeUnit(unit, p.want[unit]) }); err != nil {
					return err
				}
			}
		}
		if len(touched) > 0 || p.reload {
			if err := run("systemctl", "--user", "daemon-reload"); err != nil {
				return err
			}
		}
		for _, unit := range units {
			if !p.restart[unit] {
				continue
			}
			tried[unit] = true
			if err := run("systemctl", "--user", "restart", unit+".service"); err != nil {
				return fmt.Errorf("%w: \"journalctl --user -u %s\" holds the cause", err, unit)
			}
		}
		if len(p.restart) == 0 {
			return nil
		}
		return step("wait until the Linker answers with version "+h.Build.Version, func() error { return h.await(ctx) })
	}
	if err := change(); err != nil {
		return h.putBack(ctx, p, touched, tried, back, err)
	}

	// The word is bound only where it is seen to be missing: one that leads
	// elsewhere is the owner's. A dry run asks a Linker that need not run.
	source, err := h.Linker.Word(ctx, word)
	switch {
	case err != nil && !dry:
	case source == installedImage:
		return nil
	case source != "":
		h.Step("leave the root's word " + word + ", which leads to " + source + " and not to " + installedImage)
		return nil
	default:
		err = step("give the root the word "+word+" for "+installedImage, func() error { return h.Linker.Bind(ctx, word, installedImage) })
	}
	if err != nil {
		return fmt.Errorf("sealab %s runs, but the command could not give the root the word %s: %w. When the cause is gone, run this again", h.Build.Version, word, err)
	}
	return nil
}

// imageID is the id of the image of name, or "" when podman shows none.
func (h *Host) imageID(ctx context.Context, name string) string {
	id, err := h.Run(ctx, "podman", "image", "inspect", "--format", "{{.Id}}", name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(id)
}

// backWait bounds the calls that put the old units back.
const backWait = 3 * time.Minute

// putBack puts the files of p.have back after cause, and starts again each of
// them that was tried. It moves installedImage back to the image with the id
// before, unless before is "". It also runs after a signal ended ctx.
func (h *Host) putBack(ctx context.Context, p *plan, touched, tried map[string]bool, before string, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), backWait)
	defer cancel()
	old := slices.ContainsFunc(units, func(u string) bool { return p.have[u] != "" })
	if old {
		h.Step("put the old units back")
	} else {
		h.Step("take the new units away")
	}
	var failed error
	note := func(err error) { failed = errors.Join(failed, err) }
	if before != "" {
		_, err := h.Run(ctx, "podman", "tag", before, installedImage)
		note(err)
	}
	for _, unit := range units {
		if p.have[unit] == "" && tried[unit] {
			// A unit that did not load has nothing to stop.
			h.systemctl(ctx, "stop", unit+".service")
		}
		if !touched[unit] {
			continue
		}
		if p.have[unit] != "" {
			note(h.writeUnit(unit, p.have[unit]))
		} else if err := os.Remove(h.unitPath(unit)); !errors.Is(err, fs.ErrNotExist) {
			note(err)
		}
	}
	_, err := h.systemctl(ctx, "daemon-reload")
	note(err)
	for _, unit := range units {
		if p.have[unit] != "" && tried[unit] {
			_, err := h.systemctl(ctx, "restart", unit+".service")
			note(err)
		}
	}
	switch {
	case failed != nil:
		return fmt.Errorf("%w. The command could not put all of them back: %v", cause, failed)
	case old:
		return fmt.Errorf("%w. So the old units are back and started", cause)
	}
	return fmt.Errorf("%w. So the units of this command are gone again", cause)
}

// writeUnit puts text in the file of unit by a rename, so that no reader sees
// a part of it.
func (h *Host) writeUnit(unit, text string) error {
	path := h.unitPath(unit)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	// Quadlet reads no file of this name.
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(text), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// runs reports whether b is the build of this binary. A commit that one of the
// two builds lacks says nothing.
func (h *Host) runs(b version.Build) bool {
	return b.Version == h.Build.Version && (b.Commit == h.Build.Commit || b.Commit == "" || h.Build.Commit == "")
}

// await returns when the Linker answers /sys/version with the version of this
// binary.
func (h *Host) await(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, h.Wait)
	defer cancel()
	for {
		b, err := h.Linker.Version(ctx)
		if err == nil && h.runs(b) {
			return nil
		}
		if err == nil {
			err = fmt.Errorf("it answers with version %s, commit %s", b.Version, b.Commit)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the Linker did not answer with version %s within %v (%v): \"journalctl --user -u sealab-linker -u sealab-runner\" holds the cause", h.Build.Version, h.Wait, err)
		case <-time.After(h.Pause):
		}
	}
}

// archiveDigest returns the digest of the one image of the OCI archive at
// path, which "podman load" keeps.
func archiveDigest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	r := tar.NewReader(f)
	for {
		header, err := r.Next()
		if err == io.EOF {
			return "", errors.New("it is no OCI archive: it has no index.json")
		}
		if err != nil {
			return "", err
		}
		if strings.TrimPrefix(header.Name, "./") != "index.json" {
			continue
		}
		var index struct {
			Manifests []struct {
				Digest string `json:"digest"`
			} `json:"manifests"`
		}
		if err := json.NewDecoder(io.LimitReader(r, 1<<20)).Decode(&index); err != nil {
			return "", fmt.Errorf("its index.json does not parse: %w", err)
		}
		if len(index.Manifests) != 1 || !digestForm.MatchString(index.Manifests[0].Digest) {
			return "", errors.New("its index.json does not name one image")
		}
		return index.Manifests[0].Digest, nil
	}
}

var digestForm = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// diff is the lines of have and want that differ, with "-" before one of have
// and "+" before one of want. It shows no value of a variable: one can be a
// token.
func diff(have, want string) string {
	a, b := strings.Split(strings.TrimSuffix(have, "\n"), "\n"), strings.Split(strings.TrimSuffix(want, "\n"), "\n")
	if have == "" {
		a = nil
	}
	if want == "" {
		b = nil
	}
	shownA, shownB := hidden(a), hidden(b)
	// common[i][j] is the length of the longest common part of a[i:] and b[j:].
	common := make([][]int, len(a)+1)
	for i := range common {
		common[i] = make([]int, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				common[i][j] = common[i+1][j+1] + 1
			} else {
				common[i][j] = max(common[i+1][j], common[i][j+1])
			}
		}
	}
	var out []string
	for i, j := 0, 0; i < len(a) || j < len(b); {
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			i, j = i+1, j+1
		case j == len(b) || i < len(a) && common[i+1][j] >= common[i][j+1]:
			out = append(out, "-"+shownA[i])
			i++
		default:
			out = append(out, "+"+shownB[j])
			j++
		}
	}
	return strings.Join(out, "\n")
}

// variable is a line of a unit that gives a variable, up to its value. systemd
// and Quadlet ignore space around the "=" of a directive.
var variable = regexp.MustCompile(`^(\s*(?:Set)?(?:Environment|PodmanArgs)\s*=\s*(?:"?[A-Za-z_][A-Za-z0-9_]*=)?).+$`)

// hidden returns lines with the value of each variable hidden. A line that ends
// with "\" goes on in the next one, past comments, so the directive is that of
// the lines joined, and each line that goes on with a value is hidden whole.
func hidden(lines []string) []string {
	out := slices.Clone(lines)
	// joined is the directive so far, or "" between two of them.
	joined := ""
	for i, line := range lines {
		text := strings.TrimSpace(line)
		// A comment or an empty line does not end a directive here: to hide
		// too much is the safe error.
		if strings.HasPrefix(text, "#") || strings.HasPrefix(text, ";") {
			if joined != "" {
				out[i] = "…"
			}
			continue
		}
		if text == "" {
			continue
		}
		part, goesOn := strings.CutSuffix(text, `\`)
		first := joined == ""
		joined += part + " "
		switch {
		case !variable.MatchString(joined):
		case first:
			out[i] = variable.ReplaceAllString(line, "${1}…")
		default:
			out[i] = "…"
		}
		if !goesOn {
			joined = ""
		}
	}
	return out
}

const firstLine = "# sealab host install wrote this unit and keeps it. The sum of the lines below is sha256:"
