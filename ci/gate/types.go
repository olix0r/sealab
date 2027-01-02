package main

// Failure is a test that failed, or a fault of a run outside a test.
type Failure struct {
	Package  string `json:"package" jsonschema:"The import path of the package, sealab-tether or sealab-bridge for the Rust tests of its crate, or nix:NAME for a Nix check or build. Empty for gofmt, go vet, go.mod and a program that did not build."`
	Test     string `json:"test" jsonschema:"The test at the top level, or the Rust test. Empty for a fault of the package or of the crate as a whole, and gofmt, vet, go.mod, sealab-tether or sealab-bridge for those, and empty for a Nix check or build."`
	Text     string `json:"text" jsonschema:"What it said, cut to about 4 KiB: the end of it, or the start of the report, for a panic, a fatal error, a timeout or a race outside a test, or of the error of cargo. For a Rust test with no result at the limit, it says so."`
	NewFlaky bool   `json:"new_flaky,omitempty" jsonschema:"true for a test that main lacks, which failed and then passed."`
}

// Result is the result of the suite on one commit.
type Result struct {
	Commit   string    `json:"commit" jsonschema:"The full id of the commit."`
	Result   string    `json:"result" jsonschema:"passed or failed."`
	Passed   int       `json:"passed" jsonschema:"The tests and subtests that passed on the first try."`
	Failed   int       `json:"failed" jsonschema:"The tests and subtests that failed on the first try."`
	NotRun   int       `json:"not_run" jsonschema:"The tests and subtests that skipped in each place that ran them, the suite and the machine, the tests of go test -list that have no result, and the ignored Rust tests."`
	Machine  string    `json:"machine" jsonschema:"ran when the machine ran the Go tests that the suite skipped. Else it says that the machine part did not run, and why."`
	Seconds  int       `json:"seconds" jsonschema:"The time of the run, in seconds."`
	Slowest  []Part    `json:"slowest,omitempty" jsonschema:"The parts of the run that took longest, the longest first, at most 5. Parts run beside each other, so each one takes longer in a run with more of them."`
	Failures []Failure `json:"failures" jsonschema:"What makes the commit fail."`
	Flaky    []Failure `json:"flaky" jsonschema:"The tests that passed on the second try, and that main has."`
	Covers   *Covers   `json:"covers" jsonschema:"What the run covered. The counts are of the tests that it ran."`
}

// Part is a part of a run, with its time.
type Part struct {
	Name    string `json:"name" jsonschema:"A command of the suite by its name in the log, machine, nix build, or nix:NAME for a test driver."`
	Seconds int    `json:"seconds" jsonschema:"Its time, in seconds."`
}

// The values of Result.Result.
const (
	passed = "passed"
	failed = "failed"
)

// The values of Result.Machine.
const (
	machineRan = "ran"
	noMachine  = "the machine part did not run: the gate has no realm for it"
	noSkip     = "the machine part did not run: no Go test of the run skipped"
)

// The files of the directory of a run, which the gate and the suite share.
const (
	srcDir     = "src"
	logFile    = "log.txt"
	reportFile = "report.json"
	binaryFile = "gate"
)

// report is what the suite writes for the gate.
type report struct {
	// Broken says why the suite could not tell, and is empty when it could.
	Broken string `json:"broken,omitempty"`
	Passed int    `json:"passed"`
	Failed int    `json:"failed"`
	NotRun int    `json:"not_run"`
	// Covered counts, in the report of the machine, the tests that skipped in
	// the suite and that the machine ran.
	Covered int `json:"covered,omitempty"`
	// Network says, in the report of the Nix build, what download did not
	// answer.
	Network string `json:"network,omitempty"`
	// Late names, in that report, a build whose last try the limit of all
	// builds cut, or that had no time to start.
	Late string `json:"late,omitempty"`
	// NoBatch says that the machine had no test to run, and did not boot.
	NoBatch bool `json:"no_batch,omitempty"`
	// Parts are the parts of the run with their times.
	Parts []Part `json:"parts,omitempty"`
	// Ran are the tests at the top level that have a result.
	Ran []testName `json:"ran"`
	// Failures are the tests that failed and the faults outside a test.
	Failures []failure `json:"failures"`
}

type testName struct {
	Package string `json:"package"`
	Test    string `json:"test"`
}

// failure is a Failure before the gate judges it.
type failure struct {
	testName
	Text string `json:"text"`
	// PassedAlone says that the test passed on the second try.
	PassedAlone bool `json:"passed_alone,omitempty"`
}
