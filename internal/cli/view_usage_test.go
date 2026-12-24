package cli

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// usageStub stands in for the Linker's socket with the lists of a realm team
// that holds a task worker, and a read service whose Usage gives two paths and
// two models for each window.
type usageStub struct {
	socket string
	mu     sync.Mutex
	inputs []readapi.UsageInput
	// fail makes Usage answer an error.
	fail bool
}

func newUsageStub(t *testing.T) *usageStub {
	t.Helper()
	h := &usageStub{}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"about":"x","services":[{"service":"/a.server","protocol":"` + readapi.Protocol + `","server":true},{"service":"/sealab.task","protocol":"sealab.olix0r.net/task/v1"},{"service":"/sealab.realm","protocol":"sealab.olix0r.net/realm/v1"},{"service":"/sealab.telemetry.read","protocol":"` + readapi.Protocol + `"}]}`))
	})
	mux.HandleFunc("/sealab.realm/List", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"realms":[{"id":"r","name":"team"}]}`))
	})
	mux.HandleFunc("/sealab.realm/Show", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Realm string }
		json.NewDecoder(r.Body).Decode(&in)
		if in.Realm != "team" && in.Realm != "r" {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"code":"not_found","message":"no realm"}`))
			return
		}
		w.Write([]byte(`{"id":"r","name":"team"}`))
	})
	mux.HandleFunc("/sealab.task/List", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tasks":[{"id":"w1","realm":"team","label":"worker","state":"exited"}]}`))
	})
	mux.HandleFunc("/sealab.task/Show", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Task string }
		json.NewDecoder(r.Body).Decode(&in)
		if in.Task != "worker" && in.Task != "w1" {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"code":"not_found","message":"no task"}`))
			return
		}
		w.Write([]byte(`{"id":"w1","realm":"team","label":"worker","state":"exited"}`))
	})
	mux.HandleFunc("/sealab.telemetry.read/Usage", func(w http.ResponseWriter, r *http.Request) {
		var in readapi.UsageInput
		json.NewDecoder(r.Body).Decode(&in)
		h.mu.Lock()
		h.inputs = append(h.inputs, in)
		fail := h.fail
		h.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"code":"unavailable","message":"no store"}`))
			return
		}
		json.NewEncoder(w).Encode(readapi.UsageOutput{RowsAfter: "2026-12-14T09:00:00Z", Rows: []readapi.UsageRow{
			{Path: "/w1", Model: "small", Calls: 1, InputTokens: 5, OutputTokens: 7, CacheReadTokens: 1, CacheWriteTokens: 2, First: "2026-12-14T09:00:00Z"},
			{Path: "/w1", Model: "big", Calls: 2, InputTokens: 10, OutputTokens: 30, CacheReadTokens: 100, CacheWriteTokens: 4, UncountedCalls: 1, First: "2026-12-14T10:00:00Z"},
			{Path: "/w2", Model: "big", Calls: 3, InputTokens: 1, OutputTokens: 20, First: "2026-12-14T11:00:00Z"},
		}})
	})
	h.socket = filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", h.socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return h
}

func (h *usageStub) run(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := Run(args, strings.NewReader(""), &out, &errb, at(h.socket))
	return code, out.String(), errb.String()
}

// --json prints one object with the rows summed over the paths and the bars,
// with no terminal, for the host, a realm and a task.
func TestViewUsageJSONPrintsTheRowsAndTheBars(t *testing.T) {
	h := newUsageStub(t)
	for _, c := range []struct {
		args []string
		path string
		bars int
	}{
		{[]string{"view", "usage", "--json"}, "/", 24},
		{[]string{"view", "usage", "--json", "team"}, "/r", 24},
		{[]string{"view", "usage", "--json", "--window", "1h", "r"}, "/r", 12},
		{[]string{"view", "usage", "--json", "--realm", "team"}, "/r", 24},
		{[]string{"view", "usage", "--json", "--task", "worker", "--realm", "team"}, "/r/w1", 24},
	} {
		code, out, errb := h.run(c.args...)
		if code != 0 || errb != "" || strings.Count(out, "\n") != 1 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", c.args, code, out, errb)
			continue
		}
		var raw map[string]map[string]json.RawMessage
		if err := json.Unmarshal([]byte(out), &raw); err != nil || len(raw) != 1 || raw["usage"] == nil {
			t.Errorf("%v: stdout %q is no object with usage: %v", c.args, out, err)
			continue
		}
		var rows, bars []json.RawMessage
		json.Unmarshal(raw["usage"]["rows"], &rows)
		json.Unmarshal(raw["usage"]["bars"], &bars)
		if string(raw["usage"]["path"]) != `"`+c.path+`"` || len(bars) != c.bars || len(rows) != 2 {
			t.Errorf("%v: %s", c.args, out)
		}
		if raw["usage"]["since"] == nil || raw["usage"]["until"] == nil || string(raw["usage"]["rows_after"]) != `"2026-12-14T09:00:00Z"` {
			t.Errorf("%v: since, until or rows_after is wrong: %s", c.args, out)
		}
	}
	// The window all has no since, and a bar for each day since the first call.
	_, out, _ := h.run("view", "usage", "--json", "--window", "all", "--task", "w1")
	if strings.Contains(out, `"since"`) || !strings.Contains(out, `"bars":[{"start":"2026-12-14T00:00:00Z"`) {
		t.Errorf("all: %s", out)
	}
	want := `"rows":[{"model":"big","calls":5,"uncounted_calls":1,"input_tokens":11,"output_tokens":50,"cache_read_tokens":100,"cache_write_tokens":4},{"model":"small","calls":1,"uncounted_calls":0,"input_tokens":5,"output_tokens":7,"cache_read_tokens":1,"cache_write_tokens":2}]`
	if !strings.Contains(out, want) {
		t.Errorf("the rows are not the sums over the paths:\n%s\nwant %s", out, want)
	}
}

// A realm or a task that does not exist is refused as the other views refuse
// it, and a read that fails fails the command with its code and prints no
// part.
func TestViewUsageRefusesWhatDoesNotExistAndAFailedRead(t *testing.T) {
	h := newUsageStub(t)
	for _, c := range []struct{ show, usage []string }{
		{[]string{"realm", "show", "--json", "nothere"}, []string{"view", "usage", "--json", "nothere"}},
		{[]string{"task", "show", "--json", "--realm", "team", "nothere"}, []string{"view", "usage", "--json", "--task", "nothere", "--realm", "team"}},
	} {
		wcode, wout, werrb := h.run(c.show...)
		code, out, errb := h.run(c.usage...)
		if code == 0 || code != wcode || errb != werrb || out != wout {
			t.Errorf("%v: exit %d, %q, %q; %v: exit %d, %q, %q", c.usage, code, out, errb, c.show, wcode, wout, werrb)
		}
	}
	h.mu.Lock()
	h.fail = true
	h.mu.Unlock()
	code, out, errb := h.run("view", "usage", "--json")
	if code != 1 || errb != "" || !strings.HasPrefix(out, `{"code":"unavailable"`) || strings.Contains(out, `"usage"`) {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// A misuse is refused before any read.
func TestViewUsageMisuse(t *testing.T) {
	h := newUsageStub(t)
	for args, want := range map[string]string{
		"view usage --window 2h":         "--window takes 1h, 24h or all",
		"view usage --window":            "--window needs a value",
		"view usage --task w1 team":      "--task takes no REALM",
		"view usage --task":              "--task needs a value",
		"view usage --json --last 2":     "--last",
		"view usage --open left":         "--open takes right, below or tab",
		"view usage --near " + testBlock: "--near needs --open",
		"view usage team r":              "takes one NAME",
	} {
		code, out, errb := h.run(strings.Fields(args)...)
		if code != 2 || !strings.Contains(out+errb, want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q, want %q", args, code, out, errb, want)
		}
	}
	h.mu.Lock()
	n := len(h.inputs)
	h.mu.Unlock()
	if n != 0 {
		t.Errorf("a misuse read Usage %d times", n)
	}
	code, out, errb := h.run("view", "usage")
	if code != 1 || out != "" || !strings.HasPrefix(errb, "sealab: unavailable: sealab view usage needs a terminal") {
		t.Errorf("no terminal: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// --open runs rex with the ids alone: the host, the id of a realm for a name
// or an id, and the id of a task for its label; it prints the pane.
func TestViewUsageOpenOpensAPaneForTheIds(t *testing.T) {
	withProgram(t)
	h := newUsageStub(t)
	s := rextest.New(t, "")
	for _, c := range []struct {
		args    []string
		label   string
		command []string
	}{
		{[]string{}, "usage host", []string{"view", "usage"}},
		{[]string{"team"}, "usage r", []string{"view", "usage", "r"}},
		{[]string{"--task", "worker", "--realm", "team"}, "usage w1", []string{"view", "usage", "--task", "w1"}},
		{[]string{"--window", "1h", "r"}, "usage r", []string{"view", "usage", "--window", "1h", "r"}},
	} {
		code, out, errb := inRex(h.socket, s, append([]string{"view", "usage", "--open", "right"}, c.args...)...)
		if code != 0 || !strings.HasPrefix(out, "block:") || errb != "" {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", c.args, code, out, errb)
		}
		calls := s.Calls()
		if got, want := calls[len(calls)-1], openedView(h.socket, c.label, c.command...); strings.Join(got, "\x00") != strings.Join(want, "\x00") {
			t.Errorf("%v: rex got\n%q\nwant\n%q", c.args, got, want)
		}
	}
	n := len(s.Calls())
	code, _, _ := inRex(h.socket, s, "view", "usage", "--open", "right", "nothere")
	if code == 0 || len(s.Calls()) != n {
		t.Errorf("a realm that does not exist opened a pane: exit %d", code)
	}
	code, out, _ := inRex(h.socket, s, "view", "usage", "--open", "tab", "--json")
	if code != 0 || !strings.HasPrefix(out, `{"pane":"block:`) {
		t.Errorf("--json with --open: exit %d, stdout %q", code, out)
	}
}
