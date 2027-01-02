package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// lastResults is the most results that List gives.
const lastResults = 20

type checkInput struct {
	Commit string `json:"commit" jsonschema:"The id of a commit, full or short."`
	Again  bool   `json:"again,omitempty" jsonschema:"Runs a commit that has a result once more."`
	Full   bool   `json:"full,omitempty" jsonschema:"Asks for the whole suite. A kept result of a part does not answer such a call."`
	First  bool   `json:"first,omitempty" jsonschema:"Puts the commit ahead of the waiting calls without it. It is for the merge queue, and it ends no run."`
}

type commitInput struct {
	Commit string `json:"commit" jsonschema:"The id of a commit, full or short."`
}

type none struct{}

type logOutput struct {
	Log string `json:"log" jsonschema:"The output of the builds of sealab-tether and sealab-bridge, of gofmt, go vet and the tests, then each test that skipped with its reason; then what the machine said, and each test that it did not run with its reason; then what the Nix build and each test driver said."`
}

type running struct {
	Commit  string    `json:"commit" jsonschema:"The full id of the commit."`
	Started time.Time `json:"started,omitzero" jsonschema:"The start of the run."`
}

type summary struct {
	Commit  string `json:"commit" jsonschema:"The full id of the commit."`
	Result  string `json:"result" jsonschema:"passed or failed."`
	Passed  int    `json:"passed" jsonschema:"The tests that passed."`
	Failed  int    `json:"failed" jsonschema:"The tests that failed."`
	NotRun  int    `json:"not_run" jsonschema:"The tests that ran in neither the suite nor the machine."`
	Seconds int    `json:"seconds" jsonschema:"The time of the run, in seconds."`
}

type listOutput struct {
	Running *running  `json:"running,omitempty" jsonschema:"The run of a call of Check that is under way."`
	Waiting []string  `json:"waiting" jsonschema:"The commits that wait, in the order in which they run."`
	Results []summary `json:"results" jsonschema:"The last results, the newest first."`
	// MainRun is the run of the second lane.
	MainRun    *running    `json:"main_run,omitempty" jsonschema:"The whole run of main that the gate started itself and that is under way, beside running."`
	Tested     *testedMain `json:"tested,omitempty" jsonschema:"The newest commit of main that passed a whole run."`
	MainFailed *mainRun    `json:"main_failed,omitempty" jsonschema:"The newest whole run of main, when it failed."`
}

type flakeInfo struct {
	Package  string    `json:"package" jsonschema:"The import path of the package, sealab-tether or sealab-bridge for a Rust test of its crate, or nix:NAME for a Nix check or build."`
	Test     string    `json:"test" jsonschema:"The test."`
	Flaked   int       `json:"flaked" jsonschema:"The runs in which it failed and then passed."`
	Runs     int       `json:"runs" jsonschema:"The runs that had a result of the test, from the first flake on."`
	Last     time.Time `json:"last" jsonschema:"The last time that it flaked."`
	Commits  []string  `json:"commits" jsonschema:"The last commits on which it flaked."`
	Said     string    `json:"said" jsonschema:"What it said when it last failed."`
	NewFlaky bool      `json:"new_flaky,omitempty" jsonschema:"true when main lacked it at its last flake, so that the commit failed."`
}

type flakesOutput struct {
	Flakes []flakeInfo `json:"flakes" jsonschema:"The flaky tests, the last one that flaked first."`
}

func (g *gate) list(context.Context, none) (listOutput, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := listOutput{Waiting: []string{}, Results: []summary{}}
	if len(g.st.Main) > 0 {
		out.MainRun = &running{g.st.Main[0].Commit, g.st.Main[0].Started}
	}
	out.Tested = g.st.Tested
	if r := g.st.MainRun; r != nil && len(r.Failures) > 0 {
		out.MainFailed = r
	}
	for i, e := range g.st.Queue {
		if i == 0 {
			out.Running = &running{e.Commit, e.Started}
			continue
		}
		out.Waiting = append(out.Waiting, e.Commit)
	}
	for _, r := range slices.Backward(g.st.Results) {
		if len(out.Results) == lastResults {
			break
		}
		out.Results = append(out.Results, summary{r.Commit, r.Result, r.Passed, r.Failed, r.NotRun, r.Seconds})
	}
	return out, nil
}

func (g *gate) log(ctx context.Context, in commitInput) (out logOutput, err error) {
	if !commitID.MatchString(in.Commit) {
		return out, service.Errorf(service.InvalidArgument, "commit is not an id: 4 to 40 of 0-9 and a-f")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	var full []string
	for _, c := range g.st.Logs {
		if strings.HasPrefix(c, in.Commit) {
			full = append(full, c)
		}
	}
	if len(full) != 1 {
		return out, service.Errorf(service.NotFound, "the gate keeps %d outputs of a commit %s", len(full), in.Commit)
	}
	data, err := os.ReadFile(g.logPath(full[0]))
	if errors.Is(err, fs.ErrNotExist) {
		return out, service.Errorf(service.NotFound, "the output is gone")
	}
	return logOutput{string(data)}, err
}

func (g *gate) flakes(context.Context, none) (flakesOutput, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := flakesOutput{Flakes: []flakeInfo{}}
	for _, k := range g.st.Flakes {
		out.Flakes = append(out.Flakes, flakeInfo{k.Package, k.Test, k.Flaked, k.Runs, k.Last, slices.Clone(k.Commits), k.Said, k.NewFlaky})
	}
	return out, nil
}

// services returns the service, for service.Handler.
func (g *gate) services() []service.Service {
	const commit = "3f9c2a1b7d4e5f60718293a4b5c6d7e8f9012345"
	const result = `{"commit":"` + commit + `","result":"passed","passed":4680,"failed":1,"not_run":40,"seconds":900,"machine":"ran","failures":[],` +
		`"flaky":[{"package":"tangled.org/olix0r.net/sealab/internal/cli","test":"TestA","text":"a_test.go:5: no answer"}],` +
		`"covers":{"whole":false,"rows":["Site"],"left_out":["tangled.org/olix0r.net/sealab/internal/linker"],"host":[]}}`
	return []service.Service{{
		Name: g.cfg.Name,
		Description: "Runs on a commit the tests of sealab that its change needs, by the table of docs/reference/testing.md: the builds and the Rust tests of sealab-tether and sealab-bridge, gofmt, go vet and each Go test, or the part of these that the change needs. " +
			"A commit on main, a change that the table does not cover, and full get the whole suite, and covers of a result says what ran. " +
			"The gate itself runs the whole suite on a tip of main with no whole result, and once a day on a main that moved with -race, which no other run has. List says the newest commit of main that passed a whole run, and the newest whole run of main when it failed. " +
			"A gate with a realm for a virtual machine runs there the Go tests that the suite skipped. " +
			"A gate with the realms for Nix builds and runs the checks of the flake that the change needs. A run of main, and one that full asks for, has each of them. " +
			"Calls of Check run one at a time, first come, first served, but those with first go ahead of the others that wait. The runs of main have a lane of their own, with at most one run, and a part of a run waits for the other lane where the two cannot share it.",
		Endpoints: []service.Endpoint{
			{
				Name: "Check",
				Description: "Gives the result of a commit that is on a branch or a tag of the remote. It joins the run of the commit, or starts one, and holds the call until the result is there. " +
					"A commit with a result gets it at once, unless again is true, or full is true and the result is of a part. A failed commit is an answer. The end of the call ends no run. " +
					"While crates.io does not answer, the commit stays in the queue. A dependency from another registry fails the commit. " +
					"A Go test that failed runs once more, alone, unless a panic or a timeout ended the test binary of its package; a test of the machine runs once more in the same machine. A Rust test that failed runs once more, alone. A Nix check or build that failed runs once more, alone, but a build that met its limit of 40 minutes does not. A machine of the Nix build that does not boot or whose job does not come to its end, and a download that does not answer in 3 builds, each break the run. So does a build that had no time in the 75 minutes of all builds, unless another check or test failed and did not pass when it ran alone. A cargo test has a limit of 10 minutes; a test that libtest named as running for over 60 seconds and that has no result then fails, its second try has a limit of 3 minutes, and the other tests with no result run once more. A machine that could not run a test that the suite skipped breaks the run. When each failed test passes then, main has each, and nothing else failed, the commit passes and flaky names them. " +
					"invalid_argument: commit is not an id, or it names more than one commit. not_found: the remote has no such commit. unavailable: the gate could not tell, as when the run broke, and keeps no result.",
				Examples: []service.Example{{Input: `{"commit":"3f9c2a1b"}`, Output: result}},
				Call:     service.Typed(g.check),
			},
			{
				Name:        "List",
				Description: "Gives the run of a call that is under way, the commits that wait, in order, and the last results. main_run is the run of main that the gate started itself, tested the newest commit of main that passed a whole run, and main_failed the newest whole run of main when it failed.",
				Examples: []service.Example{{Input: `{}`, Output: `{"running":{"commit":"` + commit + `","started":"2026-12-30T10:00:00Z"},"waiting":[],"results":[],` +
					`"main_run":{"commit":"` + commit + `","started":"2026-12-30T10:01:00Z"},"tested":{"commit":"` + commit + `","at":"2026-12-30T09:00:00Z"},` +
					`"main_failed":{"commit":"` + commit + `","at":"2026-12-30T09:30:00Z","failures":[{"package":"tangled.org/olix0r.net/sealab/internal/cli","test":"TestA"}]}}`}},
				Call: service.Typed(g.list),
			},
			{
				Name:        "Log",
				Description: "Gives the output of the last run of a commit, whole up to 4 MiB: of a longer one, the middle is cut, and a line says how many bytes. invalid_argument: commit is not an id. not_found: the gate keeps no output of one commit of that id. It keeps the outputs of the last 20 runs.",
				Examples:    []service.Example{{Input: `{"commit":"3f9c2a1b"}`, Output: `{"log":"== gofmt: exit 0, 1 s\n"}`}},
				Call:        service.Typed(g.log),
			},
			{
				Name:        "Flakes",
				Description: "Gives each test that failed and then passed: how often, in how many runs, when it last did, on which commits, and what it said. The texts are of the tests of the commits.",
				Examples: []service.Example{{Input: `{}`, Output: `{"flakes":[{"package":"tangled.org/olix0r.net/sealab/internal/cli","test":"TestA","flaked":2,"runs":9,` +
					`"last":"2026-12-30T10:12:00Z","commits":["` + commit + `"],"said":"a_test.go:5: no answer"}]}`}},
				Call: service.Typed(g.flakes),
			},
		},
	}}
}
