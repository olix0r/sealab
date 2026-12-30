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
	dir := t.TempDir()
	files["go.mod"] = "module example.test/m\n\ngo 1.27\n"
	for name, text := range files {
		path := filepath.Join(dir, srcDir, name)
		os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	rep := runSuite(t.Context(), dir)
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
	for _, shard := range []string{"== linker-0: ", "== linker-3: ", "== linker-5: ", "== linker-6: ", "== cli-0: ", "== top-2: ", "== rest: ", "== trees: ", "== gofmt: ", "== vet: "} {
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
		"rest": {name: "rest", pkgs: []string{"p"}, done: done{out: []byte(built), code: 1}},
		"vet":  {name: "vet", done: done{stderr: []byte(said + "\n"), code: 1}},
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
