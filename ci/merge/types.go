package main

// Failure is a test that failed, or a fault of a run outside a test, as the
// gate gives it.
type Failure struct {
	Package  string `json:"package" jsonschema:"The import path of the package, as the gate gives it."`
	Test     string `json:"test" jsonschema:"The test, as the gate gives it."`
	Text     string `json:"text" jsonschema:"What it said."`
	NewFlaky bool   `json:"new_flaky,omitempty" jsonschema:"true for a test that main lacks, which failed and then passed."`
}

// Answer is what became of a branch.
type Answer struct {
	Branch   string    `json:"branch" jsonschema:"The branch that the caller named."`
	Commit   string    `json:"commit" jsonschema:"The full id of the commit of the branch."`
	Result   string    `json:"result" jsonschema:"merged, failed, conflict, needs_host or dropped."`
	Main     string    `json:"main" jsonschema:"The tip of main as the answer leaves it: for merged, the commit that landed, or the tip that already held the branch."`
	Waited   int       `json:"waited" jsonschema:"The time in the line, in seconds."`
	Seconds  int       `json:"seconds" jsonschema:"The time of the try, in seconds."`
	Failures []Failure `json:"failures,omitempty" jsonschema:"For failed, the failures of the gate."`
	Files    []string  `json:"files,omitempty" jsonschema:"For conflict, the files that git cannot join; absent when git names none. For needs_host, the files that the queue leaves to a check on a host."`
	Flaky    []string  `json:"flaky,omitempty" jsonschema:"The tests with which the gate passed although they failed once, each as its package and its name."`
}

// The values of Answer.Result.
const (
	merged    = "merged"
	failed    = "failed"
	conflict  = "conflict"
	needsHost = "needs_host"
	dropped   = "dropped"
)
