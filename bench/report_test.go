package main

import (
	"slices"
	"strings"
	"testing"
)

// The first run of a workload that warms a cache is in the file and not in the
// median.
func TestTheWarmingRunIsMarked(t *testing.T) {
	out := []byte(`{"runs":[{"build-cold":9,"build-warm":3},{"build-cold":5,"build-warm":1}],"info":{"go":"go1.27.4"}}` + "\n")
	samples, info, err := parseRuns(out, "task", 1, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []sample{
		{Way: "task", Row: "build-cold", Run: 0, Warming: true, Value: 9},
		{Way: "task", Row: "build-warm", Run: 0, Warming: true, Value: 3},
		{Way: "task", Row: "build-cold", Run: 1, Value: 5},
		{Way: "task", Row: "build-warm", Run: 1, Value: 1},
	}
	if !slices.Equal(samples, want) || info["go"] != "go1.27.4" {
		t.Errorf("got %+v and %v", samples, info)
	}
}

// A worker that ended early gives no median of fewer runs.
func TestAnOutputThatIsShortOrNoJSONIsAnError(t *testing.T) {
	for _, out := range []string{``, `not json`, `{"runs":[{"compute":1}]}`} {
		if _, _, err := parseRuns([]byte(out), "bare", 5, true); err == nil {
			t.Errorf("%q: no error", out)
		}
	}
}

func TestTheSummaryIsTheMedianAndTheSpreadOfTheCountedRuns(t *testing.T) {
	samples := []sample{{Way: "bare", Row: "compute", Warming: true, Value: 100}}
	for _, v := range []float64{5, 1, 4, 2} {
		samples = append(samples, sample{Way: "bare", Row: "compute", Value: v})
	}
	got, ok := summarize(samples, "bare", "compute")
	if !ok || got != (summary{median: 3, min: 1, max: 5, n: 4}) {
		t.Errorf("got %+v %v", got, ok)
	}
	if _, ok := summarize(samples, "task", "compute"); ok {
		t.Error("a way with no runs has a summary")
	}
}

// Each row has a cell in each way: a value with its ratio to bare and its
// spread, or why there is none.
func TestTheTable(t *testing.T) {
	r := report{
		Skipped: map[string]string{"podman": "no podman on this host"},
		Failed:  []failure{{Way: "sandbox", Row: "compute", Why: "exit status 1"}},
		Samples: []sample{
			{Way: "bare", Row: "compute", Value: 2},
			{Way: "task", Row: "compute", Value: 3},
			{Way: "task", Row: "compute", Value: 2.5},
			{Way: "task", Row: "compute", Value: 3.5},
		},
		Notes: []string{"a note of the run"},
	}
	got := r.table()
	for _, want := range []string{
		"measure", "bare", "podman", "task+tether", "sandbox+tether",
		"2.00 s 1.00x", "3.00 s 1.50x", "2.50-3.50",
		"cannot run [1]", "[1] podman: no podman on this host",
		"failed [2]", "[2] sandbox, SHA-256 of 1 GiB: exit status 1",
		"no network", "network only", "no Linker", "not run",
		"\na note of the run\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the table lacks %q:\n%s", want, got)
		}
	}
}

// With no bare host, a cell has no ratio.
func TestACellWithNoBareRunHasNoRatio(t *testing.T) {
	r := report{Samples: []sample{{Way: "task", Row: "compute", Value: 3}}}
	if got := r.table(); !strings.Contains(got, "3.00 s") || strings.Contains(got, "3.00 s 1") {
		t.Errorf("got:\n%s", got)
	}
}

func TestWhichWaysRunWhichRows(t *testing.T) {
	for _, c := range []struct{ way, row, want string }{
		{"bare", "net-stream", ""},
		{"podman", "net-conns", ""},
		{"podman", "call-rtt", "no Linker"},
		{"task", "net-stream", "no network"},
		{"sandbox", "net-conns", "no network"},
		{"task+tether", "net-stream", ""},
		{"task+tether", "compute", "network only"},
		{"sandbox+tether", "call-open", "network only"},
		{"sandbox", "call-count", ""},
	} {
		if got := notApplicable(c.way, rowOf(c.row)); got != c.want {
			t.Errorf("%s %s: got %q, want %q", c.way, c.row, got, c.want)
		}
	}
}
