package main

import (
	"archive/tar"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// The suite skips the tests that need what its realm lacks, such as podman and
// systemd. A third task of a run, "gate machine", runs them in one virtual
// machine. The suite puts in machineDir of the directory of the run what the
// machine needs: the programs of the commit, one test binary for each package
// with a skip, and a batch for each job that skipped a test. The tests of the
// machine are thus those that skipped, whatever their reason.
const (
	machineDir = "machine"
	// sourceFile is the source of the commit, as it was before any test ran.
	sourceFile = "src.tar"
	// doneFile says that the suite puts no further batch.
	doneFile = "done"
	// finishedFile says that the script of the driver came to its end.
	finishedFile = "finished"
)

func batchFile(n int) string { return fmt.Sprintf("batch-%d.json", n) }

// machineLimit is the most time from the start of the suite to the end of the
// machine. The machine waits for the end of the suite, so the limit is well
// above timeout: a test that hangs in the suite then fails the commit.
const machineLimit = 40 * time.Minute

// headroom is the memory that the gate and the fetch need beside the suite and
// the machine.
const headroom = 2 << 30

// machineScript is the script of the NixOS test driver. It is of the gate, and
// not of the commit: a commit does not choose how its tests are judged.
//
//go:embed machine.py
var machineScript []byte

// batch is the tests that the machine runs for one job of the suite.
type batch struct {
	// Env holds the variables of the programs, each a path below machineDir.
	Env   map[string]string `json:"env"`
	Tests []packageTests    `json:"tests"`
}

// packageTests is the tests of one package that skipped.
type packageTests struct {
	Package string `json:"package"`
	// Dir is the directory of the package in the source, and Binary its test
	// binary below machineDir.
	Dir    string `json:"dir"`
	Binary string `json:"binary"`
	// Run is the pattern of -test.run, and Names are the tests and subtests
	// that skipped.
	Run   string   `json:"run"`
	Names []string `json:"names"`
}

// offers is what the suite holds of what it gave the machine.
type offers struct {
	// mu holds the jobs one after another.
	mu sync.Mutex
	// dir is machineDir of the run.
	dir string
	// env holds the variables of the programs that the builds made.
	env      map[string]string
	binaries map[string]string
	batches  int
	err      error
}

func newOffers(run string) (*offers, error) {
	o := &offers{dir: filepath.Join(run, machineDir), env: map[string]string{}, binaries: map[string]string{}}
	return o, os.MkdirAll(filepath.Join(o.dir, "bin"), 0o700)
}

// source keeps the source of the directory src for the machine. A link stays a
// link. The machine waits for the file, so it takes its name when it is whole.
func (o *offers) source(src string) error {
	path := filepath.Join(o.dir, sourceFile)
	f, err := os.Create(path + ".new")
	if err != nil {
		return err
	}
	w := tar.NewWriter(f)
	if err := cmp.Or(w.AddFS(os.DirFS(src)), w.Close(), f.Close()); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// program copies the program at from to the machine, under name, and gives it
// to each variable.
func (o *offers) program(from, name string, variables []string) error {
	for _, v := range variables {
		o.env[v] = "bin/" + name
	}
	return copyFile(from, filepath.Join(o.dir, "bin", name))
}

// sealab builds the program sealab of the source, for the images of the
// machine.
func (s *suite) sealab() error {
	if _, err := os.Stat(filepath.Join(s.src, "cmd", "sealab")); err != nil {
		return nil
	}
	d, err := s.command(s.src, []string{"CGO_ENABLED=0"}, "go", "build", "-o", filepath.Join(s.offers.dir, "bin", "sealab"), "./cmd/sealab")
	if err != nil {
		return fmt.Errorf("go build of sealab: %v", err)
	}
	said := string(d.out) + string(d.stderr)
	s.section(fmt.Sprintf("build sealab: exit %d, %d s", d.code, d.seconds), said)
	if err := starved(said); err != nil && d.code != 0 {
		return err
	}
	switch {
	case d.code < 0:
		return errors.New("go build of sealab has no end: a signal ended it")
	case d.code != 0:
		s.rep.Failures = append(s.rep.Failures, failure{testName: testName{"", "sealab"}, Text: tail(said)})
	}
	return nil
}

// offer gives the machine the tests of the job j that skipped. An error stays
// in s.offers, and breaks the run.
func (s *suite) offer(j *job) {
	o := s.offers
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return
	}
	p := parse(j.done.out)
	b := batch{Env: o.env}
	for _, name := range j.pkgs {
		pkg := p.pkgs[name]
		if pkg == nil {
			continue
		}
		var skipped, top []string
		for _, t := range slices.Sorted(mapKeys(pkg.tests)) {
			if pkg.tests[t].result != "skip" {
				continue
			}
			skipped = append(skipped, t)
			first, _, _ := strings.Cut(t, "/")
			if q := regexp.QuoteMeta(first); !slices.Contains(top, q) {
				top = append(top, q)
			}
		}
		if len(skipped) == 0 {
			continue
		}
		dir := strings.TrimPrefix(strings.TrimPrefix(name, s.module), "/")
		bin := o.binaries[name]
		if bin == "" {
			bin = "bin/" + strconv.Itoa(len(o.binaries)) + ".test"
			// Some tests are in files that need cgo. The binary names the C
			// library by its path in the store, which the machine holds. It has
			// no race detector.
			d, err := s.command(s.src, []string{"CGO_ENABLED=1"}, "go", "test", "-c", "-o", filepath.Join(o.dir, bin), name)
			if err == nil && d.code != 0 {
				err = errors.New(tail(string(d.out) + string(d.stderr)))
			}
			if err != nil {
				o.err = fmt.Errorf("the test binary of %s for the machine does not build: %v", name, err)
				return
			}
			o.binaries[name] = bin
		}
		b.Tests = append(b.Tests, packageTests{Package: name, Dir: cmp.Or(dir, "."), Binary: bin, Run: "^(" + strings.Join(top, "|") + ")$", Names: skipped})
	}
	if len(b.Tests) == 0 {
		return
	}
	o.batches++
	o.err = writeJSON(o.dir, batchFile(o.batches), b)
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o700)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return cmp.Or(err, out.Close())
}

// runMachine runs the tests of the run in the directory run in the machine of
// the volume machine, writes in out, and returns the report.
func runMachine(ctx context.Context, run, out, machine string, deadline time.Time) (rep report) {
	rep = report{Ran: []testName{}, Failures: []failure{}}
	log, err := os.Create(filepath.Join(out, logFile))
	if err != nil {
		rep.Broken = err.Error()
		return rep
	}
	defer log.Close()
	began := time.Now()
	defer func() { rep.Parts = []Part{{"machine", int(time.Since(began).Seconds())}} }()
	if err := drive(ctx, log, run, out, machine, deadline); err != nil {
		rep.Broken = "the machine: " + err.Error()
	} else if err := tally(&rep, log, filepath.Join(run, machineDir), out); err != nil {
		rep.Broken = "the machine: " + err.Error()
	}
	if rep.Broken != "" {
		fmt.Fprintf(log, "== broken\n%s\n", rep.Broken)
	}
	return rep
}

// drive boots the machine with the driver, which runs the tests.
func drive(ctx context.Context, log io.Writer, run, out, machine string, deadline time.Time) error {
	driver := filepath.Join(machine, "driver", "bin", "nixos-test-driver")
	if _, err := os.Stat(driver); err != nil {
		return fmt.Errorf("the volume at %s holds no machine: build it and fill it as docs/reference/building.md, \"The gate\", says: %v", machine, err)
	}
	script := filepath.Join(out, "machine.py")
	tmp := filepath.Join(out, "tmp")
	if err := cmp.Or(os.WriteFile(script, machineScript, 0o600), os.MkdirAll(tmp, 0o700)); err != nil {
		return err
	}
	limited, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	cmd := exec.CommandContext(limited, driver, "--test-script", script)
	cmd.Dir = out
	// The disk of the machine grows to some GiB, and /tmp is memory.
	cmd.Env = append(os.Environ(), "GATE_IN="+run, "GATE_OUT="+out, "TMPDIR="+tmp, "XDG_RUNTIME_DIR="+tmp)
	said := io.MultiWriter(os.Stderr, log)
	cmd.Stdout, cmd.Stderr = said, said
	// qemu is a child of the driver.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	switch {
	case limited.Err() != nil && ctx.Err() == nil:
		return fmt.Errorf("it has no end at the limit of the run, %v after the start of the suite", machineLimit)
	case err != nil:
		return fmt.Errorf("the driver ended: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, finishedFile)); err != nil {
		return errors.New("the driver ended before its script did")
	}
	return nil
}

// tally counts what the machine said of each test of each batch. A test that
// the machine gives no line is an error, unless what ended its test says why.
func tally(rep *report, log io.Writer, in, out string) error {
	inRoot, err := os.OpenRoot(in)
	if err != nil {
		return err
	}
	defer inRoot.Close()
	outRoot, err := os.OpenRoot(out)
	if err != nil {
		return err
	}
	defer outRoot.Close()
	var notRun strings.Builder
	n := 1
	for ; ; n++ {
		var b batch
		if err := readJSON(inRoot, batchFile(n), &b); errors.Is(err, fs.ErrNotExist) {
			break
		} else if err != nil {
			return err
		}
		for i, t := range b.Tests {
			if err := tallyRun(rep, log, &notRun, outRoot, fmt.Sprintf("out/%d-%d", n, i), t); err != nil {
				return err
			}
		}
	}
	rep.NoBatch = n == 1
	if _, err := inRoot.Stat(doneFile); err != nil {
		return errors.New("the suite did not finish its batches")
	}
	fmt.Fprintf(log, "== not run in the machine (%d)\n%s", strings.Count(notRun.String(), "\n"), notRun.String())
	return nil
}

// binaryRun reads the output and the exit status of one run of the test binary
// of pkg, in the files name. A run that says neither how it ended nor why is an
// error: its end is of the machine, as when its memory ran out.
func binaryRun(out *os.Root, name, pkg string) (*parsed, *pkgRun, int, error) {
	said, err := readBounded(out, name+".json", 32<<20)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("it gave no output of %s: %v", pkg, err)
	}
	status, err := readBounded(out, name+".status", 64)
	if err != nil {
		return nil, nil, 0, fmt.Errorf("it gave no status of %s: %v", pkg, err)
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(status)))
	if err != nil {
		return nil, nil, 0, fmt.Errorf("the status of %s is %q", pkg, status)
	}
	p := parse(said)
	run := p.pkgs[pkg]
	if run == nil {
		return nil, nil, 0, fmt.Errorf("the tests of %s have no end: exit %d: %s", pkg, code, tail(p.text.String()))
	}
	// test2json gives no end to a package whose binary ended with no last line.
	if _, panicked := from(run.all.String(), "panic: ", "fatal error: "); !run.ended() && !panicked {
		return nil, nil, 0, fmt.Errorf("the tests of %s have no end: exit %d: %s", pkg, code, tail(run.all.String()))
	}
	if run.end == "" && code != 0 {
		run.end = "fail"
	}
	if run.end == "" || code != 0 && run.end != "fail" {
		return nil, nil, 0, fmt.Errorf("the tests of %s ended with %d, and did not fail: %s", pkg, code, tail(run.all.String()))
	}
	return p, run, code, nil
}

func tallyRun(rep *report, log, notRun io.Writer, out *os.Root, name string, t packageTests) error {
	p, pkg, code, err := binaryRun(out, name, t.Package)
	if err != nil {
		return err
	}
	fmt.Fprintf(log, "== %s: exit %d\n%s", t.Package, code, p.text.String())
	// Only the tests that skipped in the suite, and their subtests, are not
	// counted yet.
	wanted := func(test string) bool { return slices.Contains(t.Names, test) }
	uncounted := func(test string) bool {
		for ; test != "."; test = path.Dir(test) {
			if wanted(test) {
				return true
			}
		}
		return false
	}
	var failedTests []string
	for _, test := range slices.Sorted(mapKeys(pkg.tests)) {
		run, top := pkg.tests[test], !strings.Contains(test, "/")
		switch run.result {
		case "pass":
			if uncounted(test) {
				rep.Passed++
			}
		case "fail":
			rep.Failed++
			if top {
				failedTests = append(failedTests, test)
				rep.Failures = append(rep.Failures, failure{testName: testName{t.Package, test}, Text: pkg.text(test)})
			}
		case "skip":
			if uncounted(test) {
				if !wanted(test) {
					rep.NotRun++
				}
				fmt.Fprintf(notRun, "%s %s: %s\n", t.Package, test, reason(run.out.String()))
			}
		}
		if wanted(test) && (run.result == "pass" || run.result == "fail") {
			rep.Covered++
		}
		if top && run.result != "" {
			rep.Ran = append(rep.Ran, testName{t.Package, test})
		}
	}
	fault := false
	if pkg.end == "fail" {
		text, killed := p.outside(pkg, len(failedTests) > 0)
		if killed {
			return fmt.Errorf("a signal ended the tests of %s", t.Package)
		}
		if fault = text != ""; fault {
			rep.Failures = append(rep.Failures, failure{testName: testName{t.Package, ""}, Text: text})
		}
	}
	for _, test := range t.Names {
		if run := pkg.tests[test]; run != nil && run.result != "" {
			continue
		}
		why := ""
		for above := path.Dir(test); above != "." && why == ""; above = path.Dir(above) {
			if run := pkg.tests[above]; run != nil && (run.result == "skip" || run.result == "fail") {
				why = fmt.Sprintf("%s ended first: %s", above, reason(run.out.String()))
			}
		}
		if why == "" && !fault {
			return fmt.Errorf("it gave no line of %s %s", t.Package, test)
		}
		fmt.Fprintf(notRun, "%s %s: %s\n", t.Package, test, cmp.Or(why, "its test binary ended"))
	}
	// A failed test ran once more, alone. A panic or a timeout gives no second
	// try.
	if !pkg.ended() {
		return nil
	}
	for _, test := range failedTests {
		p, again, code, err := binaryRun(out, name+".again."+test, t.Package)
		if err != nil {
			return err
		}
		fmt.Fprintf(log, "== again %s %s: exit %d\n%s", t.Package, test, code, p.text.String())
		if run := again.tests[test]; code == 0 && again.end == "pass" && run != nil && run.result == "pass" {
			i := slices.IndexFunc(rep.Failures, func(f failure) bool { return f.testName == testName{t.Package, test} })
			rep.Failures[i].PassedAlone = true
		}
	}
	return nil
}

// merge adds the report of the machine to that of the suite. A test that the
// machine ran is no longer not run.
func (r *report) merge(m report) {
	r.Passed += m.Passed
	r.Failed += m.Failed
	r.NotRun += m.NotRun - m.Covered
	r.Ran = append(r.Ran, m.Ran...)
	r.NoBatch = m.NoBatch
	r.Parts = append(r.Parts, m.Parts...)
	r.Failures = append(r.Failures, m.Failures...)
}

// realmShow is what the gate reads of /sys/realm/Show.
type realmShow struct {
	MemoryMax uint64 `json:"memory_max"`
}

func (c *taskClient) show(ctx context.Context, realm string) (realmShow, error) {
	var out realmShow
	in := map[string]string{}
	if realm != "" {
		in["realm"] = realm
	}
	err := c.callAt(ctx, "/sys/realm/Show", in, &out)
	return out, err
}

// hasMachine says whether the gate has the realm of the machine.
func (g *lane) hasMachine(ctx context.Context) (bool, error) {
	_, err := g.tasks.show(ctx, g.cfg.Machine)
	if isCode(err, service.NotFound) {
		return false, nil
	}
	return err == nil, err
}

// fits says whether the memory that binds the gate holds a task of each of the
// realms at once. The Nix part runs one task at a time, so the realm of its
// build stands for the larger of its two. A realm with no limit of its own
// gives no figure.
func (g *lane) fits(ctx context.Context, realms ...string) (bool, error) {
	limit := func(realm string) (uint64, error) {
		r, err := g.tasks.show(ctx, realm)
		return r.MemoryMax, err
	}
	own, err := limit("")
	if err != nil || own == 0 {
		return err == nil, err
	}
	sum := uint64(headroom)
	for _, realm := range realms {
		held, err := limit(realm)
		if err == nil && realm == g.cfg.Nix {
			var drivers uint64
			if drivers, err = limit(g.cfg.Check); drivers > 0 && held > 0 {
				held = max(held, drivers)
			}
		}
		if err != nil || held == 0 {
			return false, err
		}
		sum += held
	}
	return sum <= own, nil
}

func (e entry) machineLabel() string { return e.label() + "-machine" }

// machineOut is the directory of the machine of the run of e.
func (g *lane) machineOut(e *entry) string { return filepath.Join(g.cfg.VM, e.ID) }

// startMachine starts the task of the machine of e, or joins the one that
// there is.
func (g *lane) startMachine(ctx context.Context, e *entry, dir string) error {
	_, err := g.machines.state(ctx, e.machineLabel())
	if !isCode(err, service.NotFound) {
		return err
	}
	// A machine that waited for the other lane keeps its whole time.
	began := time.Now()
	if _, err := g.take(ctx, e.machineLabel(), g.cfg.Machine, true); err != nil {
		return err
	}
	if waited := time.Since(began).Truncate(time.Second); waited > 0 {
		e.Deadline = e.Deadline.Add(waited)
		if err := g.setHead(*e); err != nil {
			return err
		}
	}
	// Nothing of an earlier run must stand for what this one does not write.
	// The directory of the other lane is not of this one.
	if g.own {
		if err := realDir(g.cfg.VM); err != nil {
			return err
		}
	}
	if err := emptyDir(g.cfg.VM, mainDir); err != nil {
		return err
	}
	out := g.machineOut(e)
	if err := os.MkdirAll(out, 0o700); err != nil {
		return err
	}
	return g.machines.spawn(ctx, e.machineLabel(), "/", nil,
		filepath.Join(dir, binaryFile), "machine", dir, out, g.cfg.MachineFiles, e.Deadline.Format(time.RFC3339))
}

// joinMachine waits for the machine of e, and adds its report to rep. It
// returns the log of the machine.
func (g *lane) joinMachine(ctx context.Context, e *entry, dir string, rep *report) ([]byte, error) {
	if err := g.startMachine(ctx, e, dir); err != nil {
		return nil, err
	}
	state, err := g.machines.wait(ctx, e.machineLabel())
	if err != nil {
		return nil, err
	}
	g.release(e.machineLabel())
	// A test can write the volume of the machine, so the gate follows no link
	// out of it.
	root, err := os.OpenRoot(g.cfg.VM)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	log, _ := readBounded(root, filepath.Join(e.ID, logFile), maxLog)
	if state != "exited" {
		said := g.machines.said(ctx, e.machineLabel())
		return append(log, "== the task "+state+"\n"+said...), fmt.Errorf("the task of the machine %s: %s", state, tail(said))
	}
	var m report
	data, err := readBounded(root, filepath.Join(e.ID, reportFile), 32<<20)
	if err == nil {
		err = json.Unmarshal(data, &m)
	}
	if err != nil {
		return log, fmt.Errorf("the report of the machine: %v", err)
	}
	if m.Broken != "" {
		return log, errors.New(m.Broken)
	}
	rep.merge(m)
	return log, nil
}
