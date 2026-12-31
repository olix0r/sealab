package main

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
)

// wayNames are the columns of the table. The ratios are to the first.
var wayNames = []string{"bare", "podman", "task", "task+tether", "sandbox", "sandbox+tether"}

// What a row needs decides the ways that run it.
const (
	plain = iota
	network
	calls
)

type row struct {
	key, title, unit string
	needs            int
}

var rows = []row{
	{"start-time", "start of a task that runs true", "ms", plain},
	{"start-memory", "idle memory of its unit", "MiB", plain},
	{"compute", "SHA-256 of 1 GiB", "s", plain},
	{"syscalls", "10^6 read and write pairs", "s", plain},
	{"processes", "200 forks and execs", "s", plain},
	{"files-volume", "files on a volume", "s", plain},
	{"files-tmp", "files on /tmp", "s", plain},
	{"build-cold", "go build, cold cache", "s", plain},
	{"build-warm", "go build, warm cache", "s", plain},
	{"net-stream", "one stream of 512 MiB", "s", network},
	{"net-conns", "a short connection", "ms", network},
	{"call-rtt", "a call: round trip", "us", calls},
	{"call-count", "calls in 10 s", "calls", calls},
	{"call-open", "open a connection", "us", calls},
}

func rowOf(key string) row {
	return rows[slices.IndexFunc(rows, func(r row) bool { return r.key == key })]
}

// notApplicable says why the way does not measure the row, or "".
func notApplicable(way string, r row) string {
	switch {
	case strings.HasSuffix(way, "+tether") && r.needs != network:
		return "network only"
	case (way == "task" || way == "sandbox") && r.needs == network:
		return "no network"
	case way == "podman" && r.needs == calls:
		return "no Linker"
	}
	return ""
}

// sample is one value of one run. A warming run is in the file and not in the
// table.
type sample struct {
	Way     string  `json:"way"`
	Row     string  `json:"row"`
	Run     int     `json:"run"`
	Warming bool    `json:"warming,omitempty"`
	Value   float64 `json:"value"`
}

// output is what a worker prints: the values of each run by row, the warming
// run first, and facts about the way.
type output struct {
	Runs []map[string]float64 `json:"runs"`
	Info map[string]string    `json:"info,omitempty"`
}

func parseRuns(out []byte, way string, runs int, warming bool) ([]sample, map[string]string, error) {
	var o output
	if err := json.Unmarshal(out, &o); err != nil {
		return nil, nil, fmt.Errorf("the worker printed no result: %w", err)
	}
	first := 1
	if warming {
		first = 0
	}
	if want := runs + 1 - first; len(o.Runs) != want {
		return nil, nil, fmt.Errorf("the worker printed %d runs, not %d", len(o.Runs), want)
	}
	var samples []sample
	for i, values := range o.Runs {
		keys := make([]string, 0, len(values))
		for k := range values {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			n := first + i
			samples = append(samples, sample{Way: way, Row: k, Run: n, Warming: n == 0, Value: values[k]})
		}
	}
	return samples, o.Info, nil
}

type summary struct {
	median, min, max float64
	n                int
}

func summarize(samples []sample, way, key string) (summary, bool) {
	var v []float64
	for _, s := range samples {
		if s.Way == way && s.Row == key && !s.Warming {
			v = append(v, s.Value)
		}
	}
	if len(v) == 0 {
		return summary{}, false
	}
	slices.Sort(v)
	n := len(v)
	return summary{median: (v[(n-1)/2] + v[n/2]) / 2, min: v[0], max: v[n-1], n: n}, true
}

type failure struct {
	Way string `json:"way"`
	Row string `json:"row"`
	Why string `json:"why"`
}

type report struct {
	Started string `json:"started"`
	Quick   bool   `json:"quick"`
	CPUs    []int  `json:"cpus"`
	// Tree is the id of git of the tree that the files rows and the build rows
	// use.
	Tree string            `json:"tree"`
	Host map[string]string `json:"host"`
	// Skipped holds why a way cannot run at all.
	Skipped map[string]string `json:"skipped"`
	Failed  []failure         `json:"failed"`
	Notes   []string          `json:"notes"`
	Samples []sample          `json:"samples"`
}

// number prints v with three digits, and with each digit of a large one.
func number(v float64) string {
	digits := 2
	if v != 0 {
		digits = min(max(2-int(math.Floor(math.Log10(math.Abs(v)))), 0), 3)
	}
	if v == math.Trunc(v) && math.Abs(v) >= 100 {
		digits = 0
	}
	return strconv.FormatFloat(v, 'f', digits, 64)
}

// table is the text of the report: a line for each row with the median and its
// ratio to bare, and below it a line with the spread of the runs.
func (r report) table() string {
	var notes []string
	note := func(text string) string {
		i := slices.Index(notes, text)
		if i < 0 {
			i = len(notes)
			notes = append(notes, text)
		}
		return fmt.Sprintf("[%d]", i+1)
	}
	var b strings.Builder
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintf(w, "measure\t%s\n", strings.Join(wayNames, "\t"))
	for _, row := range rows {
		top, bottom := []string{row.title}, []string{""}
		bare, hasBare := summarize(r.Samples, wayNames[0], row.key)
		for _, way := range wayNames {
			cell, spread := "not run", ""
			failed := slices.IndexFunc(r.Failed, func(f failure) bool { return f.Way == way && f.Row == row.key })
			s, ok := summarize(r.Samples, way, row.key)
			switch {
			case notApplicable(way, row) != "":
				cell = notApplicable(way, row)
			case r.Skipped[way] != "":
				cell = "cannot run " + note(way+": "+r.Skipped[way])
			case failed >= 0:
				cell = "failed " + note(way+", "+row.title+": "+r.Failed[failed].Why)
			case ok:
				cell = number(s.median) + " " + row.unit
				if hasBare && bare.median != 0 {
					cell += fmt.Sprintf(" %.2fx", s.median/bare.median)
				}
				if s.n > 1 {
					spread = number(s.min) + "-" + number(s.max)
				}
			}
			top, bottom = append(top, cell), append(bottom, spread)
		}
		fmt.Fprintf(w, "%s\n", strings.Join(top, "\t"))
		if strings.Join(bottom, "") != "" {
			fmt.Fprintf(w, "%s\n", strings.Join(bottom, "\t"))
		}
	}
	w.Flush()
	text := b.String()
	for i, n := range notes {
		text += fmt.Sprintf("[%d] %s\n", i+1, n)
	}
	for _, n := range r.Notes {
		text += n + "\n"
	}
	return text
}
