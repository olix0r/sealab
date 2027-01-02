package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

// maxText is the most bytes of the text of one failure. The end of a text says
// why.
const maxText = 4 << 10

// The slow packages run in shards at the same time. A shard takes the tests
// whose names start with its pattern and that no shard before it took, and the
// last takes the rest, so that each test runs in one shard.
const model = "TestTheLinkerAgreesWithTheModel"

var shards = []struct {
	pkg      string
	patterns []string
}{
	{"internal/linker", []string{"TestLentSetsOfBindsBelowServersAnswerAsAbove", model + "OnEverySmallSequence", model + "OfTheTree", model + "(OnRandomSequences|OfNames)", "TestA[A-D]", "TestA"}},
	{"internal/cli", []string{"TestNoGuideTextRepeatsTenWordsOfAHelp", "TestA", "TestThe"}},
	{"internal/top", []string{"TestA", "TestThe"}},
	{"ci/gate", []string{"TestAC", "TestA"}},
}

// timeout is the time limit of each run of tests, and raceTimeout that in a run
// of the suite with -race. The dearest tests of the Linker take over 20 minutes of a
// processor with -race, and all shards share the few processors of the realm.
const (
	timeout     = "25m"
	raceTimeout = "75m"
)

// The test of the trees also runs with no -race and with 60 cases, in each run
// that has its package whole.
const (
	treesPkg  = "internal/top"
	treesTest = "TestHeldByAgreesWithExplainOnRandomTrees"
	treesNote = "With SEALAB_PROP_CASES=60 and no -race:\n"
)

var listed = regexp.MustCompile(`^(Test|Example|Fuzz)\S*$`)

// timeout is the time limit of each run of tests of s.
func (s *suite) timeout() string {
	if s.choice.Race {
		return raceTimeout
	}
	return timeout
}

// goTest is the start of each run of tests.
func (s *suite) goTest(more ...string) []string {
	args := []string{"go", "test"}
	if s.choice.Race {
		args = append(args, "-race")
	}
	return slices.Concat(args, []string{"-count=1", "-v", "-json", "-timeout", s.timeout()}, more)
}

// event is a line of go test -json.
type event struct{ Action, Package, ImportPath, Test, Output, FailedBuild string }

// pkgRun is what one go test said of one package.
type pkgRun struct {
	// end is the action that ended the package, or "" when none did.
	end, failedBuild string
	// own is the output that no test has, and all is each line.
	own, all strings.Builder
	// tests holds each test and subtest, by name.
	tests map[string]*testRun
}

type testRun struct {
	// result is pass, fail or skip, or "" when the test has none.
	result string
	out    strings.Builder
}

// parsed is the output of one go test.
type parsed struct {
	pkgs map[string]*pkgRun
	// builds holds the output of each build that failed, by import path.
	builds map[string]string
	text   strings.Builder
}

func parse(out []byte) *parsed {
	p := &parsed{pkgs: map[string]*pkgRun{}, builds: map[string]string{}}
	for line := range bytes.Lines(out) {
		var e event
		if json.Unmarshal(line, &e) != nil {
			p.text.Write(line)
			continue
		}
		p.text.WriteString(e.Output)
		if e.Package == "" {
			p.builds[e.ImportPath] += e.Output
			continue
		}
		pkg := p.pkgs[e.Package]
		if pkg == nil {
			pkg = &pkgRun{tests: map[string]*testRun{}}
			p.pkgs[e.Package] = pkg
		}
		pkg.all.WriteString(e.Output)
		ends := e.Action == "pass" || e.Action == "fail" || e.Action == "skip"
		if e.Test == "" {
			pkg.own.WriteString(e.Output)
			if ends {
				pkg.end, pkg.failedBuild = e.Action, e.FailedBuild
			}
			continue
		}
		t := pkg.tests[e.Test]
		if t == nil {
			t = &testRun{}
			pkg.tests[e.Test] = t
		}
		t.out.WriteString(e.Output)
		if ends {
			t.result = e.Action
		}
	}
	return p
}

// said is all that the test name and its subtests printed, without the lines that
// only frame them.
func (p *pkgRun) said(name string) string {
	var b strings.Builder
	for _, sub := range slices.Sorted(mapKeys(p.tests)) {
		if sub != name && !strings.HasPrefix(sub, name+"/") {
			continue
		}
		for line := range strings.Lines(p.tests[sub].out.String()) {
			if !strings.HasPrefix(line, "=== ") {
				b.WriteString(line)
			}
		}
	}
	return b.String()
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func tail(text string) string {
	if len(text) <= maxText {
		return text
	}
	return "…" + strings.ToValidUTF8(text[len(text)-maxText:], "")
}

// from is text from its first line that starts with one of the prefixes.
func from(text string, prefixes ...string) (string, bool) {
	at := 0
	for line := range strings.Lines(text) {
		for _, p := range prefixes {
			if strings.HasPrefix(line, p) {
				rest := text[at:]
				if len(rest) > maxText {
					rest = strings.ToValidUTF8(rest[:maxText], "") + "…"
				}
				return rest, true
			}
		}
		at += len(line)
	}
	return "", false
}

func hasLine(text string, lines ...string) bool {
	for line := range strings.Lines(text) {
		if slices.Contains(lines, strings.TrimSuffix(line, "\n")) {
			return true
		}
	}
	return false
}

// lateFault gives the start of the report of a panic or a fatal error that a
// test binary printed after its last PASS or FAIL line, as in a TestMain after
// m.Run.
func lateFault(out string) (string, bool) {
	last, at := -1, 0
	for line := range strings.Lines(out) {
		if at += len(line); line == "PASS\n" || line == "FAIL\n" {
			last = at
		}
	}
	if last < 0 {
		return "", false
	}
	return from(out[last:], "panic: ", "fatal error: ")
}

// ended says whether the test binary printed its last line, with no panic and
// no fatal error after it.
func (p *pkgRun) ended() bool {
	_, late := lateFault(p.own.String())
	return !late && hasLine(p.own.String(), "PASS", "FAIL")
}

// text is the text of the failed test name: the end of what it said, or, when
// the binary ended in it, from the line that says why.
func (p *pkgRun) text(name string) string {
	said := p.said(name)
	if !p.ended() {
		if text, ok := from(said, "panic: ", "fatal error: "); ok {
			return text
		}
	}
	return tail(said)
}

// outside is the fault of a failed package that no second try of a test can
// clear: a build that failed, a binary that ended before its last line, as at
// a panic or a timeout, a panic or a fatal error after that line, a race that
// no failed test has, or a failure that no test has. The report of a race can
// be in the output of a test that passed, as of an example. broken says that the kernel ended the binary.
func (p *parsed) outside(pkg *pkgRun, failedTests bool) (text string, broken bool) {
	late, isLate := lateFault(pkg.own.String())
	switch {
	case pkg.failedBuild != "":
		return tail(p.builds[pkg.failedBuild] + pkg.own.String()), false
	case isLate:
		return late, false
	case !pkg.ended():
		if hasLine(pkg.all.String(), "signal: killed") {
			return "", true
		}
		if text, ok := from(pkg.all.String(), "panic: ", "fatal error: "); ok {
			return text, false
		}
		return tail(pkg.all.String()), false
	}
	if text, ok := from(pkg.own.String(), "WARNING: DATA RACE"); ok {
		return text, false
	}
	for _, name := range slices.Sorted(mapKeys(pkg.tests)) {
		if run := pkg.tests[name]; run.result != "fail" {
			if text, ok := from(run.out.String(), "WARNING: DATA RACE"); ok {
				return text, false
			}
		}
	}
	if !failedTests {
		return tail(pkg.own.String()), false
	}
	return "", false
}

// starved gives the line in which the go command says that it could not start
// one of its programs for lack of processes, or nil.
func starved(out string) error {
	for line := range strings.Lines(out) {
		if strings.Contains(line, "fork/exec ") && strings.Contains(line, ": resource temporarily unavailable") {
			return errors.New(strings.TrimSpace(line))
		}
	}
	return nil
}

// starved gives the error of a package whose build or whose test binary the go
// command could not start. Such a run says nothing of the commit. A binary that
// did not start has no test, so a test that prints such a line stays a failed
// test.
func (p *parsed) starved(pkg *pkgRun) error {
	if err := starved(p.builds[pkg.failedBuild]); err != nil || len(pkg.tests) > 0 {
		return err
	}
	for line := range strings.Lines(pkg.own.String()) {
		if err := starved(line); err != nil && strings.HasPrefix(line, "fork/exec ") {
			return err
		}
	}
	return nil
}

// done is the end of one command.
type done struct {
	out, stderr []byte
	// code is the exit status, or -1 when a signal ended the command.
	code    int
	seconds int
}

type suite struct {
	ctx      context.Context
	dir, src string
	rep      report
	// env is added to the environment of each command that follows the builds.
	env []string
	// module is the path of the module of the source.
	module string
	// offers is what the suite gives the machine, or nil when the gate has
	// none.
	offers *offers
	// choice is what the run runs.
	choice choice
	// crates are the programs whose crates get their Rust tests.
	crates []program
	// group says that the end of ctx ends the whole process group of a command.
	group bool

	mu  sync.Mutex
	log *os.File
}

// command runs args in dir. An error says that args did not run.
func (s *suite) command(dir string, env []string, args ...string) (done, error) {
	cmd := exec.CommandContext(s.ctx, args[0], args[1:]...)
	cmd.Dir, cmd.Env = dir, slices.Concat(os.Environ(), s.env, env)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	// A process that a test leaves behind must not hold the run.
	cmd.WaitDelay = time.Minute
	if s.group {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	}
	began := time.Now()
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) && !errors.Is(err, exec.ErrWaitDelay) {
		return done{}, err
	}
	return done{out.Bytes(), stderr.Bytes(), cmd.ProcessState.ExitCode(), int(time.Since(began).Seconds())}, nil
}

// section puts one part in the log.
func (s *suite) section(head, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(s.log, "== %s\n%s", head, text)
	if text != "" && !strings.HasSuffix(text, "\n") {
		io.WriteString(s.log, "\n")
	}
}

// job is one command of the suite.
type job struct {
	name, dir string
	args      []string
	// env is added to the environment.
	env []string
	// pkgs are the packages of a go test, and want the tests of each that the
	// job must run.
	pkgs []string
	want map[string][]string

	done done
	err  error
}

// runSuite runs the suite on the source in dir, writes the log there, and
// returns the report. With machine it gives the machine the tests that skip.
func runSuite(ctx context.Context, dir string, machine bool) report {
	s := &suite{ctx: ctx, dir: dir, src: filepath.Join(dir, srcDir), rep: report{Ran: []testName{}, Failures: []failure{}}}
	log, err := os.Create(filepath.Join(dir, logFile))
	if err != nil {
		s.rep.Broken = err.Error()
		return s.rep
	}
	defer log.Close()
	s.log = log
	if s.choice, err = readChoice(dir); err != nil {
		s.rep.Broken = err.Error()
		return s.rep
	}
	if machine {
		if s.offers, err = newOffers(dir); err != nil {
			s.rep.Broken = err.Error()
			return s.rep
		}
	}
	err = s.run()
	if s.offers != nil {
		// The machine waits for this, also after a commit that failed early.
		err = cmp.Or(err, s.offers.err, replace(filepath.Join(s.offers.dir, doneFile), nil))
	}
	if err != nil {
		s.rep.Broken = err.Error()
		s.section("broken", s.rep.Broken)
	}
	return s.rep
}

// plan lists the packages and their tests, and returns the jobs, or none when
// the report already says why the commit fails.
func (s *suite) plan() ([]*job, error) {
	d, err := s.command(s.src, nil, "go", "list", "-e", "-f", "{{.ImportPath}} {{with .Module}}{{.Path}}{{end}}", "./...")
	// A go.mod that does not parse is the fault of the commit, and leaves
	// nothing to run.
	if said := string(d.stderr); err == nil && d.code > 0 && strings.Contains(said, "errors parsing go.mod") {
		s.section("go.mod", said)
		s.rep.Failures = append(s.rep.Failures, failure{testName: testName{"", "go.mod"}, Text: tail(said)})
		return nil, nil
	}
	if err != nil || d.code != 0 {
		return nil, fmt.Errorf("go list: exit %d: %v %s", d.code, err, tail(string(d.stderr)))
	}
	var pkgs []string
	module := ""
	for line := range strings.Lines(string(d.out)) {
		f := strings.Fields(line)
		pkgs = append(pkgs, f[0])
		if len(f) > 1 {
			module = f[1]
		}
	}
	if len(pkgs) == 0 {
		return nil, errors.New("go list gives no package")
	}
	listing := []string{"./..."}
	if s.choice.Run != nil {
		pkgs = slices.DeleteFunc(pkgs, func(name string) bool {
			_, ok := s.choice.Run[name]
			return !ok
		})
		listing = pkgs
	}
	d, err = s.command(s.src, nil, s.goTest(append([]string{"-list", "."}, listing...)...)...)
	if err != nil {
		return nil, err
	}
	list := parse(d.out)
	tests := map[string][]string{}
	for _, name := range pkgs {
		p := list.pkgs[name]
		if p == nil || p.end == "" {
			return nil, fmt.Errorf("go test -list gives no end for %s: exit %d: %s", name, d.code, tail(string(d.stderr)))
		}
		if err := list.starved(p); err != nil {
			return nil, fmt.Errorf("go test -list for %s: %w", name, err)
		}
		for line := range strings.Lines(p.own.String()) {
			if line = strings.TrimSuffix(line, "\n"); listed.MatchString(line) {
				tests[name] = append(tests[name], line)
			}
		}
	}

	s.module = module
	var jobs []*job
	if s.choice.Lint {
		jobs = []*job{
			{name: "gofmt", dir: s.src, args: []string{"gofmt", "-l", "."}},
			{name: "vet", dir: s.src, args: []string{"go", "vet", "./..."}},
		}
	}
	var slow []*job
	rest := &job{name: "rest", dir: s.src, args: s.goTest(), want: tests}
	// one is a job of the tests mine of the package name.
	one := func(job_, name string, mine []string) {
		slow = append(slow, &job{name: job_, dir: s.src,
			args: s.goTest("-run", "^("+strings.Join(mine, "|")+")$", name), pkgs: []string{name}, want: map[string][]string{name: mine}})
	}
	for _, name := range pkgs {
		// A package whose patterns name none of its tests runs whole.
		if patterns := s.choice.Run[name]; patterns != nil && list.pkgs[name].end != "fail" {
			re := regexp.MustCompile(strings.Join(patterns, "|"))
			if mine := slices.DeleteFunc(slices.Clone(tests[name]), func(t string) bool { return !re.MatchString(t) }); len(mine) > 0 {
				one("only-"+path.Base(name), name, mine)
				continue
			}
		}
		i := slices.IndexFunc(shards, func(sh struct {
			pkg      string
			patterns []string
		}) bool {
			return name == module+"/"+sh.pkg
		})
		// A package whose tests cannot be listed runs whole, and says why.
		if i < 0 || list.pkgs[name].end == "fail" {
			rest.pkgs = append(rest.pkgs, name)
			continue
		}
		left := tests[name]
		for n, pattern := range append(slices.Clone(shards[i].patterns), ".") {
			re := regexp.MustCompile("^(?:" + pattern + ")")
			var mine, others []string
			for _, t := range left {
				if re.MatchString(t) {
					mine = append(mine, t)
				} else {
					others = append(others, t)
				}
			}
			left = others
			if len(mine) > 0 {
				one(fmt.Sprintf("%s-%d", filepath.Base(shards[i].pkg), n), name, mine)
			}
		}
	}
	if len(rest.pkgs) > 0 {
		rest.args = append(rest.args, rest.pkgs...)
		jobs = append(jobs, rest)
	}
	return append(jobs, slow...), nil
}

func (s *suite) run() error {
	// A directory with no file of the fetch has no crates that it missed.
	var crates fetched
	if data, err := os.ReadFile(filepath.Join(s.dir, fetchFile)); err == nil {
		if err := json.Unmarshal(data, &crates); err != nil {
			return fmt.Errorf("the file %s does not parse: %v", fetchFile, err)
		}
	}
	if err := s.build(crates.Failed); err != nil {
		return err
	}
	if s.offers != nil {
		if err := s.offers.source(s.src); err != nil {
			return fmt.Errorf("the source for the machine: %v", err)
		}
		if err := s.sealab(); err != nil {
			return err
		}
	}
	jobs, err := s.plan()
	if err != nil || jobs == nil {
		return err
	}
	var all sync.WaitGroup
	var rust []crateTest
	var rustErr error
	all.Go(func() { rust, rustErr = s.cargoTests() })
	for _, j := range jobs {
		all.Go(func() {
			if j.done, j.err = s.command(j.dir, j.env, j.args...); j.err == nil {
				s.logJob(j.name, j.done, j.pkgs != nil)
				if s.offers != nil && j.pkgs != nil {
					s.offer(j)
				}
			}
		})
	}
	var trees done
	var treesErr error
	if patterns, ok := s.choice.Run[s.module+"/"+treesPkg]; s.choice.Run == nil || ok && patterns == nil {
		all.Go(func() { trees, treesErr = s.trees() })
	}
	all.Wait()

	var skips, lost strings.Builder
	var again []testName
	for _, j := range jobs {
		if j.err != nil {
			return fmt.Errorf("shard %s: %v", j.name, j.err)
		}
		if j.done.code < 0 {
			return fmt.Errorf("shard %s has no end: a signal ended it", j.name)
		}
		if j.pkgs == nil {
			if err := s.tool(j); err != nil {
				return err
			}
			continue
		}
		failedOnes, err := s.judge(j, &skips, &lost)
		if err != nil {
			return err
		}
		again = append(again, failedOnes...)
	}
	if treesErr != nil {
		return fmt.Errorf("shard trees: %v", treesErr)
	}
	treesFailed, err := s.judgeTrees(trees)
	if err != nil {
		return err
	}
	if rustErr != nil {
		return rustErr
	}
	var rustAgain []rustTry
	for _, t := range rust {
		failedOnes, err := s.judgeCrate(t)
		if err != nil {
			return err
		}
		rustAgain = append(rustAgain, failedOnes...)
	}

	for _, t := range again {
		if err := s.second(t); err != nil {
			return err
		}
	}
	for _, t := range rustAgain {
		if err := s.secondRust(t); err != nil {
			return err
		}
	}
	if treesFailed {
		d, err := s.trees()
		if err != nil || d.code < 0 {
			return fmt.Errorf("the second try of the trees has no end: %v", err)
		}
		if d.code == 0 {
			s.rep.Failures[s.index(testName{"", treesTest}, true)].PassedAlone = true
		}
	}
	head := "skipped (%d)"
	if s.offers != nil {
		head = "skipped in the suite (%d), and given to the machine"
	}
	s.section(fmt.Sprintf(head, strings.Count(skips.String(), "\n")), skips.String())
	if lost.Len() > 0 {
		s.section("no result", lost.String())
	}
	return nil
}

// took notes the time of a part of the run.
func (s *suite) took(name string, seconds int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rep.Parts = append(s.rep.Parts, Part{name, seconds})
}

func (s *suite) logJob(name string, d done, isTest bool) {
	text := string(d.out)
	if isTest {
		p := parse(d.out)
		text = p.text.String()
	}
	s.took(name, d.seconds)
	s.section(fmt.Sprintf("%s: exit %d, %d s", name, d.code, d.seconds), text+string(d.stderr))
}

// tool judges gofmt or go vet.
func (s *suite) tool(j *job) error {
	out := string(j.done.out) + string(j.done.stderr)
	if err := starved(out); err != nil && j.done.code != 0 {
		return fmt.Errorf("shard %s: %w", j.name, err)
	}
	if j.done.code != 0 || j.name == "gofmt" && strings.TrimSpace(out) != "" {
		s.rep.Failures = append(s.rep.Failures, failure{testName: testName{"", j.name}, Text: tail(out)})
	}
	return nil
}

// judge counts what a go test said, adds its failures to the report, and
// returns the tests that get a second try.
func (s *suite) judge(j *job, skips, lost *strings.Builder) (again []testName, err error) {
	p := parse(j.done.out)
	anyFailed := false
	for _, name := range j.pkgs {
		pkg := p.pkgs[name]
		if pkg == nil || pkg.end == "" {
			return nil, fmt.Errorf("shard %s has no end for %s: exit %d: %s", j.name, name, j.done.code, tail(string(j.done.stderr)))
		}
		if err := p.starved(pkg); err != nil {
			return nil, fmt.Errorf("shard %s: %w", j.name, err)
		}
		var failedTests []testName
		for _, t := range slices.Sorted(mapKeys(pkg.tests)) {
			run, top := pkg.tests[t], !strings.Contains(t, "/")
			switch run.result {
			case "pass":
				s.rep.Passed++
			case "fail":
				s.rep.Failed++
				if top {
					failedTests = append(failedTests, testName{name, t})
					s.rep.Failures = append(s.rep.Failures, failure{testName: testName{name, t}, Text: pkg.text(t)})
				}
			case "skip":
				s.rep.NotRun++
				fmt.Fprintf(skips, "%s %s: %s\n", name, t, reason(run.out.String()))
			}
			if top && run.result != "" {
				s.rep.Ran = append(s.rep.Ran, testName{name, t})
			}
		}
		fault := false
		if pkg.end == "fail" {
			anyFailed = true
			text, broken := p.outside(pkg, len(failedTests) > 0)
			if broken {
				return nil, fmt.Errorf("shard %s has no end for %s: a signal ended its tests", j.name, name)
			}
			if fault = text != ""; fault {
				s.rep.Failures = append(s.rep.Failures, failure{testName: testName{name, ""}, Text: text})
			}
		}
		// A panic or a timeout ends the binary, and no test of the package
		// gets a second try.
		if pkg.ended() {
			again = append(again, failedTests...)
		}
		for _, t := range j.want[name] {
			if run := pkg.tests[t]; run != nil && run.result != "" {
				continue
			}
			s.rep.NotRun++
			fmt.Fprintf(lost, "%s %s\n", name, t)
			if !fault {
				s.rep.Failures = append(s.rep.Failures, failure{testName: testName{name, t}, Text: "it has no result"})
			}
		}
	}
	if j.done.code != 0 && !anyFailed {
		return nil, fmt.Errorf("shard %s: exit %d with no package that failed: %s", j.name, j.done.code, tail(string(j.done.stderr)))
	}
	return again, nil
}

// reason is what a skipped test said: its lines that do not frame it.
func reason(out string) string {
	var said []string
	for line := range strings.Lines(out) {
		if line = strings.TrimSpace(line); !strings.HasPrefix(line, "=== ") && !strings.HasPrefix(line, "--- ") {
			said = append(said, line)
		}
	}
	return strings.Join(said, " ")
}

func (s *suite) index(t testName, trees bool) int {
	return slices.IndexFunc(s.rep.Failures, func(f failure) bool {
		if trees {
			return f.Test == t.Test && strings.HasPrefix(f.Text, treesNote)
		}
		return f.testName == t && !strings.HasPrefix(f.Text, treesNote)
	})
}

// second runs a failed test once more, alone.
func (s *suite) second(t testName) error {
	d, err := s.command(s.src, nil, s.goTest("-run", "^"+regexp.QuoteMeta(t.Test)+"$", t.Package)...)
	if err != nil || d.code < 0 {
		return fmt.Errorf("the second try of %s %s has no end: %v", t.Package, t.Test, err)
	}
	s.logJob("again "+t.Package+" "+t.Test, d, true)
	p := parse(d.out)
	pkg := p.pkgs[t.Package]
	if pkg == nil || pkg.end == "" {
		return fmt.Errorf("the second try of %s %s has no end: exit %d", t.Package, t.Test, d.code)
	}
	if err := p.starved(pkg); err != nil {
		return fmt.Errorf("the second try of %s %s: %w", t.Package, t.Test, err)
	}
	if run := pkg.tests[t.Test]; d.code == 0 && pkg.end == "pass" && run != nil && run.result == "pass" {
		s.rep.Failures[s.index(t, false)].PassedAlone = true
	}
	return nil
}

// trees builds the tests of the package of the trees with no -race, and runs
// the test of the trees with 60 cases. A tree with no such package has
// nothing to run.
func (s *suite) trees() (done, error) {
	dir := filepath.Join(s.src, filepath.FromSlash(treesPkg))
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return done{}, nil
	}
	tmp, err := os.MkdirTemp("", "trees")
	if err != nil {
		return done{}, err
	}
	defer os.RemoveAll(tmp)
	bin := filepath.Join(tmp, "trees.test")
	d, err := s.command(s.src, nil, "go", "test", "-c", "-o", bin, "./"+treesPkg)
	if err == nil && d.code != 0 {
		err = starved(string(d.out) + string(d.stderr))
	}
	if err == nil && d.code == 0 {
		if _, missing := os.Stat(bin); missing != nil {
			// The package has no test file.
			return d, nil
		}
		d, err = s.command(dir, []string{"SEALAB_PROP_CASES=60"}, bin, "-test.v", "-test.timeout", s.timeout(), "-test.run", treesTest+"$")
	}
	if err == nil {
		s.logJob("trees", d, false)
	}
	return d, err
}

// judgeTrees adds a failure of the trees to the report, and says whether it
// gets a second try.
func (s *suite) judgeTrees(d done) (again bool, err error) {
	switch out := string(d.out) + string(d.stderr); {
	case d.code == 0:
		return false, nil
	case d.code < 0:
		return false, errors.New("shard trees has no end: a signal ended it")
	default:
		_, race := from(out, "WARNING: DATA RACE")
		_, failedTest := from(out, "--- FAIL: "+treesTest)
		_, late := lateFault(out)
		again = failedTest && !race && !late && hasLine(out, "FAIL")
		text := tail(out)
		if said, ok := from(out, "panic: ", "fatal error: "); ok && (late || !hasLine(out, "PASS", "FAIL")) {
			text = said
		}
		f := failure{testName: testName{"", treesTest}, Text: treesNote + text}
		if !again {
			f.Test = ""
		}
		d, err := s.command(s.src, nil, "go", "list", "-e", "./"+treesPkg)
		if err != nil {
			return false, err
		}
		f.Package = strings.TrimSpace(string(d.out))
		s.rep.Failures = append(s.rep.Failures, f)
		return again, nil
	}
}
