package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// suiteOf runs the suite on a module of files.
func suiteOf(t *testing.T, files map[string]string) (report, string) {
	t.Helper()
	return suiteIn(t, t.TempDir(), files)
}

// suiteIn is suiteOf in the directory dir, which can hold the choice of the run.
func suiteIn(t *testing.T, dir string, files map[string]string) (report, string) {
	t.Helper()
	files["go.mod"] = "module example.test/m\n\ngo 1.27\n"
	for name, text := range files {
		path := filepath.Join(dir, srcDir, name)
		os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rep := runSuite(t.Context(), dir, false)
	log, _ := os.ReadFile(filepath.Join(dir, logFile))
	return rep, string(log)
}

func testsOf(pkg string, names ...string) string {
	src := "package " + pkg + "\n\nimport \"testing\"\n"
	for _, n := range names {
		src += fmt.Sprintf("\nfunc %s(t *testing.T) {}\n", n)
	}
	return src
}

// The slow packages run in shards, and each test runs in exactly one.
func TestEachTestRunsInOneShard(t *testing.T) {
	names := map[string][]string{
		"linker": {"TestAbc", "TestAz", "TestLentSetsOfBindsBelowServersAnswerAsAbove", "TestTheLinkerAgreesWithTheModelOfNames", "TestZ"},
		"cli":    {"TestAbc", "TestNoGuideTextRepeatsTenWordsOfAHelp", "TestThe", "TestZ"},
		"top":    {"TestAbc", "TestTheView", "TestZ", "TestHeldByAgreesWithExplainOnRandomTrees"},
		"other":  {"TestOther"},
	}
	files := map[string]string{}
	var want []string
	for pkg, tests := range names {
		files["internal/"+pkg+"/a_test.go"] = testsOf(pkg, tests...)
		for _, n := range tests {
			want = append(want, "example.test/m/internal/"+pkg+" "+n)
		}
	}
	files["ci/gate/a_test.go"] = testsOf("gate", "TestACheck", "TestAbc", "TestZ")
	for _, n := range []string{"TestACheck", "TestAbc", "TestZ"} {
		want = append(want, "example.test/m/ci/gate "+n)
	}
	rep, log := suiteOf(t, files)
	var got []string
	for _, n := range rep.Ran {
		got = append(got, n.Package+" "+n.Test)
	}
	slices.Sort(got)
	slices.Sort(want)
	// The extra run of the test of the trees is not counted.
	if rep.Broken != "" || len(rep.Failures) != 0 || rep.NotRun != 0 || rep.Passed != len(want) || !slices.Equal(got, want) {
		t.Errorf("broken %q, failures %v, passed %d of %d, ran %v", rep.Broken, rep.Failures, rep.Passed, len(want), got)
	}
	for _, shard := range []string{"== linker-0: ", "== linker-3: ", "== linker-5: ", "== linker-6: ", "== cli-0: ", "== top-2: ", "== gate-0: ", "== gate-2: ", "== rest: ", "== trees: ", "== gofmt: ", "== vet: "} {
		if !strings.Contains(log, shard) {
			t.Errorf("no %q in the log", shard)
		}
	}
}

// The test of the trees also runs with no -race and with 60 cases.
func TestTheTreesRunWithSixtyCasesToo(t *testing.T) {
	rep, _ := suiteOf(t, map[string]string{"internal/top/a_test.go": `package top

import (
	"os"
	"testing"
)

func TestHeldByAgreesWithExplainOnRandomTrees(t *testing.T) {
	if os.Getenv("SEALAB_PROP_CASES") == "60" {
		t.Error("the case 41")
	}
}
`})
	if rep.Broken != "" || len(rep.Failures) != 1 {
		t.Fatalf("broken %q, failures %+v", rep.Broken, rep.Failures)
	}
	if f := rep.Failures[0]; f.Test != "TestHeldByAgreesWithExplainOnRandomTrees" || f.PassedAlone || !strings.Contains(f.Text, "the case 41") || !strings.Contains(f.Text, "SEALAB_PROP_CASES=60") {
		t.Errorf("the failure: %+v", f)
	}
}

// A shard that a signal ends has no end: the suite cannot tell.
func TestAShardWithNoEndIsABrokenRun(t *testing.T) {
	rep, _ := suiteOf(t, map[string]string{"a/a_test.go": `package a

import (
	"syscall"
	"testing"
)

func TestKill(t *testing.T) { syscall.Kill(syscall.Getpid(), syscall.SIGKILL) }
`})
	if !strings.Contains(rep.Broken, "rest") {
		t.Errorf("broken %q, failures %+v", rep.Broken, rep.Failures)
	}
}

// A realm that has no process left for the go command breaks the run: the
// commit is not at fault.
func TestAToolThatCannotStartIsABrokenRun(t *testing.T) {
	const said = "p.test: /go/pkg/tool/link: fork/exec /go/pkg/tool/link: resource temporarily unavailable"
	built := `{"ImportPath":"p.test","Action":"build-output","Output":"` + said + `\n"}` + "\n" +
		`{"Action":"fail","Package":"p","FailedBuild":"p.test"}` + "\n"
	var skips, lost strings.Builder
	for name, j := range map[string]*job{
		"rest":  {name: "rest", pkgs: []string{"p"}, done: done{out: []byte(built), code: 1}},
		"start": {name: "rest", pkgs: []string{"p"}, done: done{out: []byte(noStart), code: 1}},
		"vet":   {name: "vet", done: done{stderr: []byte(said + "\n"), code: 1}},
	} {
		var err error
		s := &suite{}
		if j.pkgs == nil {
			err = s.tool(j)
		} else {
			_, err = s.judge(j, &skips, &lost)
		}
		if err == nil || !strings.Contains(err.Error(), "resource temporarily unavailable") {
			t.Errorf("%s: %v, failures %+v", name, err, s.rep.Failures)
		}
	}
}

// noStart is what go test -json says of a test binary that it cannot start.
const noStart = `{"Action":"output","Package":"p","Output":"fork/exec /tmp/go-build1/b001/p.test: resource temporarily unavailable\n"}
{"Action":"output","Package":"p","Output":"FAIL\tp\t0.000s\n"}
{"Action":"fail","Package":"p"}
`

// A test that prints what the go command says of a start stays a failed test.
func TestATestThatSaysItCannotStartAProgramFails(t *testing.T) {
	const out = `{"Action":"output","Package":"p","Test":"TestX","Output":"fork/exec /x: resource temporarily unavailable\n"}
{"Action":"fail","Package":"p","Test":"TestX"}
{"Action":"output","Package":"p","Output":"FAIL\n"}
{"Action":"fail","Package":"p"}
`
	var skips, lost strings.Builder
	s := &suite{}
	again, err := s.judge(&job{name: "rest", pkgs: []string{"p"}, done: done{out: []byte(out), code: 1}}, &skips, &lost)
	if err != nil || len(again) != 1 || len(s.rep.Failures) != 1 {
		t.Errorf("%v, again %v, failures %+v", err, again, s.rep.Failures)
	}
}

// standinGo puts first on PATH a go command that runs the script, and returns a
// suite on a source with the package of the trees.
func standinGo(t *testing.T, script string) *suite {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.MkdirAll(filepath.Join(dir, "internal", "top"), 0o700); err != nil {
		t.Fatal(err)
	}
	log, err := os.Create(filepath.Join(dir, logFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { log.Close() })
	return &suite{ctx: t.Context(), dir: dir, src: dir, log: log}
}

// The build of the trees, the second try and the listing start programs too.
func TestAGoCommandThatCannotStartIsABrokenRunAtEachStep(t *testing.T) {
	const said = "p.test: /go/pkg/tool/link: fork/exec /go/pkg/tool/link: resource temporarily unavailable"
	const built = `{"ImportPath":"p.test","Action":"build-output","Output":"` + said + `\n"}` + "\n" +
		`{"Action":"fail","Package":"p","FailedBuild":"p.test"}` + "\n"
	for name, c := range map[string]struct {
		script string
		step   func(*suite) error
	}{
		"trees": {"echo '" + said + "' >&2\nexit 1\n", func(s *suite) error {
			_, err := s.trees()
			return err
		}},
		"second":       {"cat <<'END'\n" + built + "END\nexit 1\n", func(s *suite) error { return s.second(testName{"p", "TestX"}) }},
		"second start": {"cat <<'END'\n" + noStart + "END\nexit 1\n", func(s *suite) error { return s.second(testName{"p", "TestX"}) }},
		"list": {"[ $1 = list ] && { echo p m; exit 0; }\ncat <<'END'\n" + noStart + "END\nexit 1\n", func(s *suite) error {
			_, err := s.plan()
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := standinGo(t, c.script)
			s.rep.Failures = []failure{{testName: testName{"p", "TestX"}}}
			if err := c.step(s); err == nil || !strings.Contains(err.Error(), "resource temporarily unavailable") {
				t.Errorf("%v", err)
			}
		})
	}
}

// A race in an example, which passes, is a race outside a test.
func TestARaceInAPassedTestFailsThePackage(t *testing.T) {
	dir, c := t.TempDir(), choice{Covers: wholeCovers(), Lint: true}
	c.Race = true
	if err := writeJSON(dir, choiceFile, c); err != nil {
		t.Fatal(err)
	}
	rep, _ := suiteIn(t, dir, map[string]string{"a/a_test.go": `package a

import (
	"testing"
	"time"
)

var v int

func TestBad(t *testing.T) { t.Error("always") }

func Example_race() {
	go func() { v = 1 }()
	v = 2
	time.Sleep(10 * time.Millisecond)
	// Output:
}
`})
	i := slices.IndexFunc(rep.Failures, func(f failure) bool { return f.Test == "" })
	if rep.Broken != "" || i < 0 || !strings.Contains(rep.Failures[i].Text, "WARNING: DATA RACE") {
		t.Errorf("broken %q, failures %+v", rep.Broken, rep.Failures)
	}
}

// A test of go test -list with no result fails a package that says it passed.
func TestAListedTestWithNoResultFails(t *testing.T) {
	rep, _ := suiteOf(t, map[string]string{"a/a_test.go": `package a

import (
	"flag"
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	flag.Parse()
	if flag.Lookup("test.list").Value.String() == "" {
		flag.Set("test.run", "TestK")
	}
	os.Exit(m.Run())
}

func TestK(t *testing.T) {}

func TestL(t *testing.T) {}
`})
	if rep.Broken != "" || rep.NotRun != 1 || len(rep.Failures) != 1 || rep.Failures[0].Test != "TestL" || rep.Failures[0].Text != "it has no result" {
		t.Errorf("broken %q, not run %d, failures %+v", rep.Broken, rep.NotRun, rep.Failures)
	}
}

// The second try runs the failed test and no other, also not one whose name
// starts with its name.
func TestTheSecondTryRunsTheTestAlone(t *testing.T) {
	_, log := suiteOf(t, map[string]string{"a/a_test.go": `package a

import "testing"

func TestA(t *testing.T) { t.Error("always") }

func TestAB(t *testing.T) {}
`})
	_, again, ok := strings.Cut(log, "== again example.test/m/a TestA: ")
	again, _, _ = strings.Cut(again, "\n== ")
	if !ok || !strings.Contains(again, "=== RUN   TestA\n") || strings.Contains(again, "TestAB") {
		t.Errorf("the second try:\n%s", again)
	}
}

// The test of the trees has a second try too.
func TestTheTreesPassOnTheirSecondTry(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "mark")
	rep, _ := suiteOf(t, map[string]string{"internal/top/a_test.go": `package top

import (
	"os"
	"testing"
)

func TestHeldByAgreesWithExplainOnRandomTrees(t *testing.T) {
	if os.Getenv("SEALAB_PROP_CASES") != "60" {
		return
	}
	if f, err := os.OpenFile("` + mark + `", os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		f.Close()
		t.Error("the first time")
	}
}
`})
	if rep.Broken != "" || len(rep.Failures) != 1 || !rep.Failures[0].PassedAlone {
		t.Errorf("broken %q, failures %+v", rep.Broken, rep.Failures)
	}
}

// A signal that ends go list breaks the run, whatever it said of go.mod.
func TestAGoListThatASignalEndsIsABrokenRun(t *testing.T) {
	s := standinGo(t, "echo 'go: errors parsing go.mod:' >&2\nkill -9 $$\n")
	if err := s.run(); err == nil || len(s.rep.Failures) != 0 {
		t.Errorf("%v, failures %+v", err, s.rep.Failures)
	}
}

// A panic after the test of the trees leaves it no second try.
func TestAPanicAfterTheTreesHasNoSecondTry(t *testing.T) {
	mark := filepath.Join(t.TempDir(), "mark")
	rep, _ := suiteOf(t, map[string]string{"internal/top/a_test.go": `package top

import (
	"os"
	"testing"
)

var first bool

func TestMain(m *testing.M) {
	code := m.Run()
	if first {
		panic("after the tests")
	}
	os.Exit(code)
}

func TestHeldByAgreesWithExplainOnRandomTrees(t *testing.T) {
	if os.Getenv("SEALAB_PROP_CASES") != "60" {
		return
	}
	if f, err := os.OpenFile("` + mark + `", os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		f.Close()
		first = true
		t.Error("the first time")
	}
}
`})
	if rep.Broken != "" || len(rep.Failures) != 1 || rep.Failures[0].PassedAlone || rep.Failures[0].Test != "" {
		t.Errorf("broken %q, failures %+v", rep.Broken, rep.Failures)
	}
}

// The test of the trees shares the processors with the shards, so it has their
// time limit.
func TestTheTreesHaveTheTimeLimitOfTheShards(t *testing.T) {
	// The stand-in builds a test binary that prints its arguments.
	s := standinGo(t, `printf '#!/bin/sh\necho "$@"\n' > "$4"
chmod +x "$4"
`)
	d, err := s.trees()
	if err != nil || !strings.Contains(string(d.out), "-test.timeout 25m ") {
		t.Errorf("%v: %s", err, d.out)
	}
	// The shards of a run with -race are slower, and so are the trees beside them.
	s.choice.Race = true
	if d, err = s.trees(); err != nil || !strings.Contains(string(d.out), "-test.timeout "+raceTimeout+" ") {
		t.Errorf("with -race: %v: %s", err, d.out)
	}
	if args := s.goTest(); !slices.Contains(args, raceTimeout) || !slices.Contains(args, "-race") {
		t.Errorf("the shards with -race: %q", args)
	}
}

// The text of a test that a panic ends begins at the line that says so, and
// not in the middle of the dump.
func TestTheTextOfAPanicBeginsAtItsLine(t *testing.T) {
	rep, _ := suiteOf(t, map[string]string{"a/a_test.go": `package a

import "testing"

func TestBoom(t *testing.T) {
	t.Log("before")
	panic("boom")
}
`})
	i := slices.IndexFunc(rep.Failures, func(f failure) bool { return f.Test == "TestBoom" })
	if rep.Broken != "" || i < 0 || !strings.HasPrefix(rep.Failures[i].Text, "panic: boom") {
		t.Errorf("broken %q, failures %+v", rep.Broken, rep.Failures)
	}
}

// So does the text of the trees, whose binary runs with no go test.
func TestTheTextOfATimeoutOfTheTreesBeginsAtItsLine(t *testing.T) {
	for _, said := range []string{"panic: test timed out after 25m0s", "fatal error: all goroutines are asleep"} {
		// The stand-in builds a test binary that dumps much after said.
		s := standinGo(t, `[ $1 = list ] && { echo p; exit 0; }
printf '#!/bin/sh\necho "=== RUN   X"\necho "`+said+`"\nfor i in $(seq 500); do echo "goroutine $i [select]:"; done\nexit 2\n' > "$4"
chmod +x "$4"
`)
		d, err := s.trees()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.judgeTrees(d); err != nil || len(s.rep.Failures) != 1 || !strings.HasPrefix(s.rep.Failures[0].Text, treesNote+said) {
			t.Errorf("%v: %.200q", err, s.rep.Failures[0].Text)
		}
	}
}
