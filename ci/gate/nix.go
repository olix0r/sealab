package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// The Nix part of a run builds what its checks need with Nix, in a machine
// with its own sandbox, in a task of the realm cfg.Nix (build.go). Each test
// driver then runs as a task of the realm cfg.Check, which holds no tether,
// so a driver has no network.

// nixWord is before the colon of the word that runs the Nix check or build
// after it, and the start of the name of each in a result.
const nixWord = "nix"

// nixPause is the pause before the second build of a run whose download did
// not answer. Each next pause is twice as long.
var nixPause = 15 * time.Second

// nixName is a check of the flake, with whether it has a test driver, or a
// package of the flake, which the part builds alone.
type nixName struct {
	name          string
	check, driver bool
}

var nixNames = []nixName{
	{"switch", true, false},
	{"attrs-refused", true, false},
	{"fragments", true, false},
	{"runsc", true, false},
	{"work-env", true, false},
	{"dev-image", true, false},
	{"sealab-tether-debug", true, false},
	{"tethers", true, true},
	{"sealab-tether-two-machines", true, true},
	{"sealab-tether-host", true, true},
	{"nixos", true, true},
	{"profile", true, true},
	{"sealab-tether", false, false},
	{"sealab-bridge", false, false},
	{"sealab", false, false},
	{"svc-anthropic-image", false, false},
	{"svc-antigravity-image", false, false},
	{"svc-git-image", false, false},
	{"svc-items-image", false, false},
	{"svc-openai-image", false, false},
	{"svc-telemetry-image", false, false},
}

func nixNamed(name string) (nixName, bool) {
	i := slices.IndexFunc(nixNames, func(n nixName) bool { return n.name == name })
	if i < 0 {
		return nixName{}, false
	}
	return nixNames[i], true
}

// attr is the attribute of the flake that the part builds for n.
func (n nixName) attr() string {
	switch {
	case n.driver:
		return "checks.x86_64-linux." + n.name + ".driver"
	case n.check:
		return "checks.x86_64-linux." + n.name
	}
	return n.name
}

// def is the text that defines the check n in a flake.nix.
func (n nixName) def() string { return "checks.x86_64-linux." + n.name + " =" }

// setNix gives c the Nix checks and builds of the run of the source in src: a
// whole run has each check that the flake defines, or none when NoNix says why,
// and a run of a part those of its rows. A source with no flake has none. The
// gate can be newer than the commit, so a check that the flake does not define
// fails no whole run: the test of the table holds that no check of a row is gone.
func (c *choice) setNix(src string) {
	flake, err := os.ReadFile(filepath.Join(src, "flake.nix"))
	if err != nil {
		c.Nix, c.NoNix = nil, ""
		return
	}
	if c.Whole {
		c.Nix = nil
	}
	for _, n := range nixNames {
		word := nixWord + ":" + n.name
		switch {
		case c.Whole && n.check && (c.NoNix != "" || !bytes.Contains(flake, []byte(n.def()))):
			c.LeftOut = append(c.LeftOut, word)
		case c.Whole && n.check:
			c.Nix = append(c.Nix, word)
		case !c.Whole && !slices.Contains(c.Nix, word):
			c.LeftOut = append(c.LeftOut, word)
		}
	}
	slices.Sort(c.Nix)
	slices.Sort(c.LeftOut)
}

// hasNix says whether the gate has the realms of the Nix part.
func (g *lane) hasNix(ctx context.Context) (bool, error) {
	for _, realm := range []string{g.cfg.Nix, g.cfg.Check} {
		if _, err := g.tasks.show(ctx, realm); err != nil {
			if isCode(err, service.NotFound) {
				err = nil
			}
			return false, err
		}
	}
	return true, nil
}

const (
	// buildLimit is the most time of the task of the build, and checkLimit
	// that of the task of one test driver.
	buildLimit = 90 * time.Minute
	checkLimit = 25 * time.Minute
	// nixTries is the most builds of one run while a download does not
	// answer.
	nixTries = 3
	// checksAtOnce is the most test drivers at one time. The two long
	// checks, nixos and sealab-tether-host, have three machines of 4 GiB
	// together, which is what the realm holds.
	checksAtOnce = 2
	// namesFile holds the names of the part, one on each line.
	namesFile = "names"
	// buildDir is the directory of the output of the build in that of the run.
	buildDir = "build"
)

func (e entry) buildLabel() string            { return e.label() + "-build" }
func (e entry) checkLabel(name string) string { return e.label() + "-check-" + name }
func (e entry) againLabel(name string) string { return e.label() + "-again-" + name }

// nixTasks calls drop for each task that the Nix part of e can have.
func (g *lane) nixTasks(e entry, drop func(c *taskClient, label string)) {
	if e.Choice == nil || len(e.Choice.Nix) == 0 {
		return
	}
	drop(g.nixes, e.buildLabel())
	for _, word := range e.Choice.Nix {
		name := strings.TrimPrefix(word, nixWord+":")
		if n, _ := nixNamed(name); n.driver {
			drop(g.checks, e.checkLabel(name))
			drop(g.checks, e.againLabel(name))
		}
	}
}

// nixDone is the end of the Nix part of a run.
type nixDone struct {
	rep report
	log []byte
	err error
}

// nixFile holds what the Nix part of the run of e gave, once it ended. The
// other lane then takes the volumes of the part, so a new start reads no report
// there.
func (g *gate) nixFile(e entry) string { return filepath.Join(g.cfg.State, "nix-"+e.ID+".json") }

type nixEnd struct {
	Report report `json:"report"`
	Log    []byte `json:"log"`
}

// nixKept gives the end of the Nix part of the run of e, when it is kept.
func (g *gate) nixKept(e entry) (nixDone, bool) {
	var kept nixEnd
	data, err := os.ReadFile(g.nixFile(e))
	if err != nil || json.Unmarshal(data, &kept) != nil {
		return nixDone{}, false
	}
	return nixDone{rep: kept.Report, log: kept.Log}, true
}

func (g *gate) forgetNix(e entry) { os.Remove(g.nixFile(e)) }

// runNix gives the end of the Nix part of the run of e. It holds the realm of
// the build for the whole part, and gives it up when the part has its end.
func (g *lane) runNix(ctx context.Context, e entry) nixDone {
	if d, ok := g.nixKept(e); ok {
		return d
	}
	if _, err := g.take(ctx, e.buildLabel(), g.cfg.Nix, true); err != nil {
		return nixDone{err: err}
	}
	d := g.checkNix(ctx, e)
	if d.err != nil {
		return d
	}
	data, err := json.Marshal(nixEnd{d.rep, d.log})
	if err == nil {
		err = replace(g.nixFile(e), data)
	}
	if err != nil {
		d.err = fmt.Errorf("the gate cannot keep the end of the Nix part: %v", err)
		return d
	}
	g.release(e.buildLabel())
	return d
}

// checkNix builds the checks of e and runs their test drivers, checksAtOnce at a
// time. A check that failed runs once more, alone, after the first tries.
func (g *lane) checkNix(ctx context.Context, e entry) (d nixDone) {
	var names []nixName
	for _, word := range e.Choice.Nix {
		if n, ok := nixNamed(strings.TrimPrefix(word, nixWord+":")); ok {
			names = append(names, n)
		}
	}
	var built report
	began := time.Now()
	for try, pause := 1, nixPause; ; try, pause = try+1, 2*pause {
		_, err := g.nixes.state(ctx, e.buildLabel())
		if isCode(err, service.NotFound) {
			if err = g.prepareNix(ctx, e, names); err == nil {
				err = g.nixes.spawn(ctx, e.buildLabel(), "/", nil, filepath.Join(g.cfg.Job, binaryFile), "build",
					g.cfg.Job, g.cfg.Closure, g.nixOut(e, buildDir), g.cfg.Disk, g.cfg.Tools, deadline(buildLimit))
			}
		}
		if err == nil {
			built, err = g.joinTask(ctx, e, g.nixes, e.buildLabel(), buildDir, &d.log)
		}
		if err != nil {
			d.err = fmt.Errorf("the Nix build: %w", err)
			return d
		}
		if built.Network == "" {
			break
		}
		if try == nixTries {
			d.err = fmt.Errorf("the Nix build, in %d tries: %s", try, built.Network)
			return d
		}
		g.logger.Warn("the gate cannot download", slog.String("commit", e.Commit), slog.String("error", built.Network))
		if d.err = g.nixes.remove(ctx, e.buildLabel()); d.err != nil {
			return d
		}
		select {
		case <-time.After(pause):
		case <-ctx.Done():
			d.err = ctx.Err()
			return d
		}
	}
	d.rep = built
	// The gate takes the times itself: a driver of the commit can write its
	// report.
	d.rep.Parts = []Part{{"nix build", int(time.Since(began).Seconds())}}

	check := func(name, label, dir string, log *[]byte) (report, error) {
		_, err := g.checks.state(ctx, label)
		if isCode(err, service.NotFound) {
			err = g.checks.spawn(ctx, label, "/", nil, filepath.Join(g.cfg.Job, binaryFile), "check",
				g.cfg.CheckClosure, g.nixOut(e, dir), name, deadline(checkLimit))
		}
		if err != nil {
			return report{}, err
		}
		rep, err := g.joinTask(ctx, e, g.checks, label, dir, log)
		if err != nil {
			// A driver of the commit can write this text.
			err = errors.New(tail(err.Error()))
		}
		return rep, err
	}
	type tried struct {
		name string
		rep  report
		log  []byte
		took int
		err  error
	}
	var all []*tried
	var first sync.WaitGroup
	places := make(chan struct{}, checksAtOnce)
	for _, n := range names {
		word := testName{nixWord + ":" + n.name, ""}
		broke := slices.ContainsFunc(built.Failures, func(f failure) bool {
			return f.testName == word && !f.PassedAlone
		})
		// A name that the build had no time for has no driver.
		if !n.driver || broke || !slices.Contains(built.Ran, word) {
			continue
		}
		c := &tried{name: n.name}
		all = append(all, c)
		// The names start in their order.
		places <- struct{}{}
		first.Go(func() {
			defer func() { <-places }()
			began := time.Now()
			c.rep, c.err = check(c.name, e.checkLabel(c.name), c.name, &c.log)
			c.took = int(time.Since(began).Seconds())
		})
	}
	first.Wait()
	var again []failure
	for _, c := range all {
		d.log = append(d.log, c.log...)
		d.rep.Parts = append(d.rep.Parts, Part{nixWord + ":" + c.name, c.took})
		if c.err != nil {
			d.err = cmp.Or(d.err, fmt.Errorf("the check %s: %w", c.name, c.err))
		}
		// A driver of the commit can write the report, so the gate takes from
		// it only whether the check failed, and one text.
		if len(c.rep.Failures) > 0 {
			again = append(again, failure{testName: testName{nixWord + ":" + c.name, ""}, Text: tail(c.rep.Failures[0].Text)})
		}
	}
	if d.err != nil {
		return d
	}
	for _, f := range again {
		name := strings.TrimPrefix(f.Package, nixWord+":")
		rep, err := check(name, e.againLabel(name), name+".again", &d.log)
		if err != nil {
			d.err = fmt.Errorf("the second try of the check %s: %w", name, err)
			return d
		}
		f.PassedAlone = len(rep.Failures) == 0
		d.rep.Failures = append(d.rep.Failures, f)
	}
	return d
}

func deadline(limit time.Duration) string {
	return time.Now().UTC().Add(limit).Format(time.RFC3339)
}

// nixOut is the directory dir of the output of the Nix part of the run of e.
func (g *lane) nixOut(e entry, dir string) string { return filepath.Join(g.cfg.NixOut, e.ID, dir) }

// prepareNix gives the build its program, the names and the source of the
// commit, from the copy of the gate: no task of the commit writes the volume
// of these. It removes the outputs of the run before.
func (g *lane) prepareNix(ctx context.Context, e entry, names []nixName) error {
	if err := cmp.Or(emptyDir(g.cfg.Job), emptyDir(g.cfg.NixOut)); err != nil {
		return err
	}
	var lines strings.Builder
	for _, n := range names {
		fmt.Fprintln(&lines, n.name)
	}
	if err := os.WriteFile(filepath.Join(g.cfg.Job, namesFile), []byte(lines.String()), 0o600); err != nil {
		return err
	}
	if err := g.git.archive(ctx, e.Commit, filepath.Join(g.cfg.Job, sourceFile)); err != nil {
		return err
	}
	return copyProgram(filepath.Join(g.cfg.Job, binaryFile))
}

// emptyDir removes what dir holds but the names of keep, and not dir, which is
// a volume.
func emptyDir(dir string, keep ...string) error {
	openUp(dir)
	all, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, d := range all {
		if slices.Contains(keep, d.Name()) {
			continue
		}
		if err := removeAll(filepath.Join(dir, d.Name())); err != nil {
			return err
		}
	}
	return nil
}

// joinTask waits for the task, adds its output to log, and returns its report,
// from the directory dir of the output of the run. The report of the build is
// in the volume of the closure: a driver can write each file of the outputs,
// and a new start of the gate reads this report again.
func (g *lane) joinTask(ctx context.Context, e entry, c *taskClient, label, dir string, log *[]byte) (report, error) {
	var rep report
	state, err := c.wait(ctx, label)
	if err != nil {
		return rep, err
	}
	// A task of the commit can write the volume, so the gate follows no link
	// out of it.
	root, err := os.OpenRoot(g.cfg.NixOut)
	if err != nil {
		return rep, err
	}
	defer root.Close()
	out, _ := readBounded(root, filepath.Join(e.ID, dir, logFile), maxLog)
	*log = append(*log, fmt.Sprintf("== nix %s\n%s", dir, out)...)
	if state != "exited" {
		said := c.said(ctx, label)
		*log = append(*log, "== the task "+state+"\n"+said...)
		return rep, fmt.Errorf("its task %s: %s", state, tail(said))
	}
	reports, name := root, filepath.Join(e.ID, dir, reportFile)
	if dir == buildDir {
		if reports, err = os.OpenRoot(g.cfg.Closure); err != nil {
			return rep, err
		}
		defer reports.Close()
		name = reportFile
	}
	data, err := readBounded(reports, name, 32<<20)
	if err == nil {
		err = json.Unmarshal(data, &rep)
	}
	if err != nil {
		return rep, fmt.Errorf("its report: %v", err)
	}
	if rep.Broken != "" {
		return rep, errors.New(rep.Broken)
	}
	return rep, nil
}
