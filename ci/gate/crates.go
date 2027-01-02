package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// program is a program of a commit that the tests run, with the directory of
// its crate, the variables that give a test its path, and the flags of the
// cargo test of its crate.
type program struct {
	name, dir       string
	variables, test []string
}

// No test reads SEALAB_BRIDGE_BIN: the tests of a bridge read
// SEALAB_TEST_BRIDGE.
var programs = []program{
	{"sealab-tether", "tether", []string{"SEALAB_TEST_TETHER", "SEALAB_TETHER_BIN"}, []string{"--release"}},
	{"sealab-bridge", "bridge", []string{"SEALAB_BRIDGE_BIN", "SEALAB_TEST_BRIDGE"}, nil},
}

// The files and the directories of the builds. The build directory is in the
// volume of the runs, beside the directory of a run, and stays between runs.
const (
	fetchFile = "fetch.json"
	targetDir = "target"
)

// maxTarget is the most bytes of the build directory at the start of a build. A
// larger one goes whole. The builds and the tests of both crates from nothing
// take about 2.1 GiB.
const maxTarget = 4 << 30

// fetchLimit is the most time of one cargo fetch. A test sets a shorter one.
var fetchLimit = 10 * time.Minute

// testLimit is the most time of one cargo test of a crate, because libtest has
// no limit, and hungLimit that of the second try of a test that met testLimit. A
// test sets shorter ones.
var testLimit, hungLimit = 10 * time.Minute, 3 * time.Minute

// testLine matches the line in which libtest says how a test ended.
var testLine = regexp.MustCompile(`^test (.+?)(?: - should panic)? \.\.\. (ok|FAILED|ignored)(?:,.*)?$`)

// slowLine matches the line in which libtest says that a test runs on.
var slowLine = regexp.MustCompile(`^test (.+) has been running for over \d+ seconds$`)

// startLine and endLine match the first and the last line of a test binary.
var (
	startLine = regexp.MustCompile(`^running \d+ tests?$`)
	endLine   = regexp.MustCompile(`^test result: `)
)

// fetchTries is the most fetches of a commit that meet fetchLimit.
const fetchTries = 3

// networkFault matches the cause that cargo gives for a registry that does not
// answer: an error of curl, or a status of its server.
var networkFault = regexp.MustCompile(`(?m)^\s*\[\d+\] |, got (5\d\d|429)\b`)

// registry matches the name that cargo gives a registry that it cannot update.
var registry = regexp.MustCompile("unable to update registry `([^`]*)`")

// warned matches the warning of cargo that crates.io does not answer. A cargo
// that the limit ends can have said no error yet.
var warned = regexp.MustCompile(`(?m)^warning: spurious network error .*(\[\d+\] .*\.crates\.io\b|, got (5\d\d|429)\b)`)

// cannotFinish are what cargo and rustc say when the realm has no memory,
// process or disk left, or lacks a crate that the fetch was to bring.
var cannotFinish = []string{"(signal: 9, SIGKILL", "(os error 11)", "(os error 28)", "but --offline was specified"}

// fetched is what the fetch writes for the gate and for the suite. At most one
// of Broken, Network and Late is set, and each ends the fetch.
type fetched struct {
	// Broken says why the fetch could not tell.
	Broken string `json:"broken,omitempty"`
	// Network is what cargo said of crates.io when it does not answer.
	Network string `json:"network,omitempty"`
	// Late says that cargo met fetchLimit, and named no such outage.
	Late string `json:"late,omitempty"`
	// Failed holds what cargo said of each program whose crates the commit
	// states wrong, by the name of the program.
	Failed map[string]string `json:"failed,omitempty"`
}

// manifest is the path of the manifest of the crate in dir of the source src,
// and whether the source has one.
func manifest(src, dir string) (string, bool) {
	path := filepath.Join(src, dir, "Cargo.toml")
	_, err := os.Stat(path)
	return path, err == nil
}

// cause is what cargo said from its first error on.
func cause(stderr []byte) string {
	if text, ok := from(string(stderr), "error"); ok {
		return text
	}
	return tail(string(stderr))
}

func unfinished(said string) bool {
	return slices.ContainsFunc(cannotFinish, func(s string) bool { return strings.Contains(said, s) })
}

// noAnswer says whether said is of crates.io when it does not answer. The
// tether reaches no other registry, so a wait for one has no end.
func noAnswer(said string) bool {
	m := registry.FindStringSubmatch(said)
	return networkFault.MatchString(said) && (m == nil || m[1] == "crates-io")
}

// fetch brings the crates of the source in dir to CARGO_HOME. It runs no code of
// the commit: cargo reads .cargo/config.toml, which can name programs to run,
// from the directory in which it starts and from those above, and not from that
// of the manifest. So it starts at the root.
func fetch(ctx context.Context, dir string) fetched {
	out := fetched{Failed: map[string]string{}}
	c, err := readChoice(dir)
	if err != nil {
		return fetched{Broken: err.Error()}
	}
	for _, p := range programs {
		path, ok := manifest(filepath.Join(dir, srcDir), p.dir)
		if !ok || !c.needs(p) {
			continue
		}
		limited, cancel := context.WithTimeout(ctx, fetchLimit)
		s := &suite{ctx: limited}
		args := []string{"cargo", "fetch", "--locked", "--manifest-path", path}
		// With the crates there, cargo needs no registry.
		d, err := s.command("/", nil, append(args, "--offline")...)
		if err == nil && d.code != 0 {
			d, err = s.command("/", nil, args...)
		}
		late := limited.Err() != nil
		cancel()
		switch said := cause(d.stderr); {
		case late && (noAnswer(said) || warned.Match(d.stderr)):
			return fetched{Network: said}
		case late:
			return fetched{Late: fmt.Sprintf("cargo fetch of %s has no end in %v", p.name, fetchLimit)}
		case err != nil:
			return fetched{Broken: fmt.Sprintf("cargo fetch of %s: %v", p.name, err)}
		case d.code == 0:
		case d.code < 0 || unfinished(said):
			return fetched{Broken: fmt.Sprintf("cargo fetch of %s: exit %d: %s", p.name, d.code, said)}
		case noAnswer(said):
			return fetched{Network: said}
		default:
			out.Failed[p.name] = said
		}
	}
	return out
}

// size is the bytes of the files below dir.
func size(dir string) (n int64) {
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

// build builds each program of the source, and gives each command that follows
// the path of those that it built. It puts in s.crates the programs whose crates
// get their tests. failed holds the programs whose crates the fetch could not
// bring. An error says that a build could not tell.
func (s *suite) build(failed map[string]string) error {
	target := filepath.Join(filepath.Dir(s.dir), targetDir)
	if size(target) > maxTarget {
		if err := removeAll(target); err != nil {
			return err
		}
	}
	for _, p := range programs {
		if _, ok := manifest(s.src, p.dir); !ok || !s.choice.needs(p) {
			continue
		}
		text, ok := failed[p.name]
		if ok {
			s.section("fetch "+p.name, text)
		} else if !s.choice.builds(p) {
			s.crates = append(s.crates, p)
			continue
		} else {
			// The program of an earlier commit must not stand for one that
			// this build does not make.
			bin := filepath.Join(target, "release", p.name)
			if err := os.Remove(bin); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			d, err := s.command(filepath.Join(s.src, p.dir), []string{"CARGO_TARGET_DIR=" + target},
				"cargo", "build", "--release", "--locked", "--offline")
			if err != nil {
				return fmt.Errorf("cargo build of %s: %v", p.name, err)
			}
			s.took("build "+p.name, d.seconds)
			s.section(fmt.Sprintf("build %s: exit %d, %d s", p.name, d.code, d.seconds), string(d.out)+string(d.stderr))
			_, missing := os.Stat(bin)
			switch said := cause(d.stderr); {
			case d.code < 0 || d.code != 0 && unfinished(said):
				return fmt.Errorf("cargo build of %s: exit %d: %s", p.name, d.code, said)
			case d.code != 0:
				text = said
			case missing != nil:
				text = fmt.Sprintf("cargo build made no release/%s", p.name)
			default:
				for _, v := range p.variables {
					s.env = append(s.env, v+"="+bin)
				}
				if s.offers != nil {
					if err := s.offers.program(bin, p.name, p.variables); err != nil {
						return err
					}
				}
				if s.choice.tests(p) {
					s.crates = append(s.crates, p)
				}
				continue
			}
		}
		s.rep.Failures = append(s.rep.Failures, failure{testName: testName{"", p.name}, Text: text})
	}
	return nil
}

// crateTest is the end of a cargo test of the crate of a program.
type crateTest struct {
	program program
	done    done
	// late says that the tests met limit.
	late  bool
	limit time.Duration
	// hung are the tests that libtest named as slow and that have no result at
	// the limit. A late run with none of them fails the commit.
	hung []string
}

// cargoTest runs cargo test in the crate of p, with args after its flags, under
// limit. At the limit the whole process group ends, also the test binary.
func (s *suite) cargoTest(p program, limit time.Duration, args ...string) (crateTest, error) {
	ctx, cancel := context.WithTimeout(s.ctx, limit)
	defer cancel()
	limited := &suite{ctx: ctx, env: s.env, group: true}
	head := strings.Join(append([]string{"cargo test", p.name}, args...), " ")
	args = slices.Concat([]string{"cargo", "test"}, p.test, []string{"--locked", "--offline", "--no-fail-fast"}, args)
	d, err := limited.command(filepath.Join(s.src, p.dir), []string{"CARGO_TARGET_DIR=" + filepath.Join(filepath.Dir(s.dir), targetDir)}, args...)
	late := ctx.Err() != nil && s.ctx.Err() == nil
	if err != nil {
		return crateTest{}, fmt.Errorf("cargo test of %s: %v", p.name, err)
	}
	s.took(head, d.seconds)
	s.section(fmt.Sprintf("%s: exit %d, %d s", head, d.code, d.seconds), string(d.out)+string(d.stderr))
	return crateTest{program: p, done: d, late: late, limit: limit}, nil
}

// cargoTests runs the tests of each crate of s.crates, one after the other:
// they share the build directory, which cargo locks. After a run that met its
// limit in a test that libtest named, one more run has the tests with no result.
// It skips the others by name, which is unique in a crate.
func (s *suite) cargoTests() (all []crateTest, err error) {
	for _, p := range s.crates {
		t, err := s.cargoTest(p, testLimit)
		if err != nil {
			return nil, err
		}
		var ran []*rustTest
		if t.late {
			ran, t.hung, _ = libtest(string(t.done.out))
		}
		all = append(all, t)
		if len(t.hung) == 0 {
			continue
		}
		skip := []string{"--", "--exact"}
		for _, r := range ran {
			skip = append(skip, "--skip", r.name)
		}
		for _, name := range t.hung {
			skip = append(skip, "--skip", name)
		}
		if t, err = s.cargoTest(p, testLimit, skip...); err != nil {
			return nil, err
		}
		all = append(all, t)
	}
	return all, nil
}

// rustTest is what libtest said of one test: ok, FAILED or ignored, and the
// output of a failed one.
type rustTest struct {
	name, result string
	text         strings.Builder
}

// libtest reads the output of the test binaries of a crate: the tests with a
// result, those that it named as slow and gave none, and the number of binaries
// that ended with no last line.
func libtest(out string) (tests []*rustTest, hung []string, cut int) {
	// open is the test whose output the lines are.
	var open *rustTest
	var slow []string
	failed := func(name string) bool {
		return slices.ContainsFunc(tests, func(t *rustTest) bool { return t.name == name && t.result == "FAILED" })
	}
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	for i, line := range lines {
		// A failed test can print a line of these forms.
		if open == nil {
			if m := testLine.FindStringSubmatch(line); m != nil {
				tests = append(tests, &rustTest{name: m[1], result: m[2]})
				continue
			}
			if m := slowLine.FindStringSubmatch(line); m != nil {
				slow = append(slow, m[1])
				continue
			}
			// The output of a failed test can hold the last line of a binary that
			// the test started, which ends no other binary.
			if startLine.MatchString(line) {
				cut++
			} else if endLine.MatchString(line) && cut > 0 {
				cut--
			}
		}
		if name, ok := strings.CutPrefix(line, "---- "); ok {
			name = strings.TrimSuffix(name, " stdout ----")
			open = nil
			// Two binaries of a crate can have a test of one name.
			for _, t := range tests {
				if t.name == name && t.result == "FAILED" && t.text.Len() == 0 {
					open = t
				}
			}
			continue
		}
		// The list of the failed tests ends the output of the last one. A test
		// can print the word too.
		if line == "failures:" && i+1 < len(lines) {
			if name, ok := strings.CutPrefix(lines[i+1], "    "); ok && failed(name) {
				open = nil
			}
		}
		if open != nil {
			open.text.WriteString(line + "\n")
		}
	}
	for _, name := range slow {
		if !slices.ContainsFunc(tests, func(t *rustTest) bool { return t.name == name }) {
			hung = append(hung, name)
		}
	}
	return tests, hung, cut
}

// rustTry is a Rust test that gets a second try, under limit.
type rustTry struct {
	program program
	test    string
	limit   time.Duration
}

// judgeCrate counts what libtest said, adds the failures to the report, and
// returns the tests that get a second try.
func (s *suite) judgeCrate(t crateTest) (again []rustTry, err error) {
	name, stderr := t.program.name, string(t.done.stderr)
	said := cause(t.done.stderr)
	if !t.late && (t.done.code < 0 || t.done.code != 0 && unfinished(said)) {
		return nil, fmt.Errorf("cargo test of %s: exit %d: %s", name, t.done.code, said)
	}
	first := len(s.rep.Failures)
	fail := func(test, text string, limit time.Duration) {
		s.rep.Failed++
		s.rep.Failures = append(s.rep.Failures, failure{testName: testName{name, test}, Text: text})
		s.rep.Ran = append(s.rep.Ran, testName{name, test})
		again = append(again, rustTry{t.program, test, limit})
	}
	tests, _, cut := libtest(string(t.done.out))
	for _, r := range tests {
		switch r.result {
		case "FAILED":
			fail(r.name, tail(r.text.String()), testLimit)
			continue
		case "ok":
			s.rep.Passed++
		default:
			s.rep.NotRun++
		}
		s.rep.Ran = append(s.rep.Ran, testName{name, r.name})
	}
	for _, test := range t.hung {
		fail(test, fmt.Sprintf("it ran for over 60 seconds, and had no result when cargo test met its limit of %v", t.limit), hungLimit)
	}
	// A binary that ends with no result, as at an abort or at an exit of a test,
	// and code that does not compile have no test that failed to name. An exit can
	// have the status 0, or that of a failed test, and cargo says nothing then. The
	// limit cuts one binary, and the next ones do not start.
	if t.late {
		cut--
	}
	abort := cut > 0 || strings.Contains(stderr, "process didn't exit successfully")
	switch {
	case t.late && len(t.hung) > 0 && !abort:
		return again, nil
	case t.late:
		said = fmt.Sprintf("cargo test has no end in %v\n", t.limit) + tail(string(t.done.out))
	case !abort && (t.done.code == 0 || len(s.rep.Failures) > first):
		return again, nil
	case cut > 0:
		said = strings.TrimSpace(said+"\na test binary ended before its last line") + "\n" + tail(string(t.done.out))
	}
	s.rep.Failures = append(s.rep.Failures, failure{testName: testName{name, ""}, Text: said})
	return again, nil
}

// secondRust runs a failed Rust test once more, alone.
func (s *suite) secondRust(r rustTry) error {
	t, err := s.cargoTest(r.program, r.limit, "--", "--exact", r.test)
	if err != nil {
		return fmt.Errorf("the second try of %s %s: %v", r.program.name, r.test, err)
	}
	if t.late {
		return nil
	}
	if said := cause(t.done.stderr); t.done.code < 0 || t.done.code != 0 && unfinished(said) {
		return fmt.Errorf("the second try of %s %s has no end: exit %d: %s", r.program.name, r.test, t.done.code, said)
	}
	tests, _, _ := libtest(string(t.done.out))
	if t.done.code == 0 && slices.ContainsFunc(tests, func(x *rustTest) bool { return x.name == r.test && x.result == "ok" }) {
		s.rep.Failures[s.index(testName{r.program.name, r.test}, false)].PassedAlone = true
	}
	return nil
}
