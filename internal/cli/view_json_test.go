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

const (
	jsonTraceA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	jsonTraceB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	jsonTraceC = "cccccccccccccccccccccccccccccccc"
)

// jsonSpan is a span of a task at /r/w1 that starts at noon and lasts a second.
func jsonSpan(id, parent, name, speaker string) readapi.Span {
	return readapi.Span{Speaker: speaker, Path: "/r/w1", SpanID: id, ParentSpanID: parent, Name: name, Start: "2026-12-14T12:00:00Z", DurationNS: 1e9}
}

// spanN is the id of the span n of the trace i, in 16 digits.
func spanN(i, n int) string { return "000000000000" + string(rune('0'+i)) + "00" + string(rune('0'+n)) }

// rowsHost stands in for the Linker's socket with the lists, a task w1 in the
// realm team, a read service whose Trace gives the spans of three traces, and
// a Follow that names them.
type rowsHost struct {
	socket string
	mu     sync.Mutex
	// failing is a trace whose Trace answers an error, and followed lists the
	// body of each call of Follow.
	failing  string
	followed []string
	// read, when set, serves the read service in place of the stand-in.
	read http.Handler
}

func newRowsHost(t *testing.T) *rowsHost {
	t.Helper()
	h := &rowsHost{}
	spans := map[string][]readapi.Span{}
	// The ids of the spans of the traces differ: a span is one by its path
	// and its id, whatever its trace.
	for i, id := range []string{jsonTraceA, jsonTraceB, jsonTraceC} {
		spans[id] = []readapi.Span{
			jsonSpan(spanN(i, 1), "", "sealab.task", "system"),
			jsonSpan(spanN(i, 2), spanN(i, 1), "session", "task"),
			jsonSpan(spanN(i, 3), spanN(i, 2), "turn", "task"),
		}
		spans[id][0].Label, spans[id][0].RealmName = "worker", "team"
	}
	reply := func(w http.ResponseWriter, v any) { json.NewEncoder(w).Encode(v) }
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"about":"x","services":[{"service":"/a.server","protocol":"` + readapi.Protocol + `","server":true},{"service":"/sealab.task","protocol":"sealab.olix0r.net/task/v1"},{"service":"/sealab.realm","protocol":"sealab.olix0r.net/realm/v1"},{"service":"/sealab.telemetry.read","protocol":"` + readapi.Protocol + `"},{"service":"/bsky.read","protocol":"bsky/v1"}]}`))
	})
	mux.HandleFunc("/sealab.realm/List", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"realms":[{"id":"r","name":"team"}]}`))
	})
	mux.HandleFunc("/sealab.realm/Show", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":"r","name":"team","services":[{"name":"bsky.read","protocol":"bsky/v1","to":"bsky.read"}]}`))
	})
	mux.HandleFunc("/sealab.task/List", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"tasks":[{"id":"w1","realm":"team","label":"worker","state":"exited","trace_id":"` + jsonTraceA + `"}]}`))
	})
	mux.HandleFunc("/sealab.task/Show", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"id":"w1","realm":"team","label":"worker","state":"exited","trace_id":"` + jsonTraceA + `"}`))
	})
	mux.HandleFunc("/sealab.telemetry.read/Trace", func(w http.ResponseWriter, r *http.Request) {
		var in readapi.TraceInput
		json.NewDecoder(r.Body).Decode(&in)
		h.mu.Lock()
		failing := h.failing
		h.mu.Unlock()
		if in.TraceID == failing {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"code":"unavailable","message":"no store"}`))
			return
		}
		reply(w, readapi.TraceOutput{Spans: spans[in.TraceID]})
	})
	mux.HandleFunc("/sealab.telemetry.read/Follow", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Path string
			Once bool
		}
		var body bytes.Buffer
		body.ReadFrom(r.Body)
		json.Unmarshal(body.Bytes(), &in)
		h.mu.Lock()
		h.followed = append(h.followed, body.String())
		h.mu.Unlock()
		w.Header().Set("Content-Type", "application/x-ndjson")
		// Each export names one trace, in the order A, B, C.
		for _, id := range []string{jsonTraceA, jsonTraceB, jsonTraceC} {
			w.Write([]byte(`{"export":{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":"` + id + `","spanId":"` + spanN(0, 2) + `"}]}]}]},"path":"` + in.Path + `","cursor":"c"}` + "\n"))
		}
		// The Linker's span of a call of the worker into bsky.read, in the
		// trace A, which names no trace of its own.
		w.Write([]byte(`{"export":{"resourceSpans":[{"resource":{"attributes":[{"key":"sealab.speaker","value":{"stringValue":"system"}}]},"scopeSpans":[{"spans":[{"traceId":"` + jsonTraceA + `","spanId":"` + spanN(0, 9) + `","name":"bsky.read/Profile","startTimeUnixNano":"1797249600000000000","endTimeUnixNano":"1797249600300000000","attributes":[{"key":"sealab.service","value":{"stringValue":"bsky.read"}},{"key":"sealab.host_service","value":{"stringValue":"bsky.read"}},{"key":"sealab.endpoint","value":{"stringValue":"Profile"}},{"key":"http.response.status_code","value":{"intValue":"200"}},{"key":"sealab.bytes_up","value":{"intValue":"512"}}]},{"traceId":"` + jsonTraceA + `","spanId":"` + spanN(0, 8) + `","name":"other/Feed","startTimeUnixNano":"1797249500000000000","endTimeUnixNano":"1797249500100000000","attributes":[{"key":"sealab.service","value":{"stringValue":"other"}},{"key":"sealab.host_service","value":{"stringValue":"bsky.read"}},{"key":"sealab.endpoint","value":{"stringValue":"Feed"}}]}]}]}]},"path":"/r/w1","cursor":"c"}` + "\n"))
	})
	h.socket = filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", h.socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.read != nil && strings.HasPrefix(r.URL.Path, "/sealab.telemetry.read/") {
			h.read.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return h
}

// run runs the command line with no terminal and no Rex.
func (h *rowsHost) run(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := Run(args, strings.NewReader(""), &out, &errb, at(h.socket))
	return code, out.String(), errb.String()
}

// Each of the four views prints one JSON object and a newline, and ends with
// 0, with no terminal and no Rex.
func TestViewJSONPrintsTheRowsOfEachViewWithNoTerminal(t *testing.T) {
	h := newRowsHost(t)
	for _, c := range []struct {
		args []string
		key  string
		rows int
	}{
		{[]string{"view", "trace", "--json", jsonTraceA}, "spans", 1},
		{[]string{"view", "trace", "--json", "--span", spanN(0, 2), jsonTraceA}, "spans", 2},
		{[]string{"view", "span", "--json", jsonTraceA, spanN(0, 3)}, "span", 0},
		{[]string{"view", "task", "--json", "--realm", "team", "worker"}, "spans", 3},
		{[]string{"view", "realm", "--json", "team"}, "spans", 3},
		{[]string{"view", "realm", "--json"}, "spans", 3},
	} {
		code, out, errb := h.run(c.args...)
		if code != 0 || errb != "" || !strings.HasSuffix(out, "}\n") || strings.Count(out, "\n") != 1 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", c.args, code, out, errb)
			continue
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal([]byte(out), &got); err != nil || len(got[c.key]) == 0 {
			t.Errorf("%v: stdout %q is no object with %q: %v", c.args, out, c.key, err)
			continue
		}
		var rows []json.RawMessage
		if c.rows > 0 && (json.Unmarshal(got[c.key], &rows) != nil || len(rows) != c.rows) {
			t.Errorf("%v: %d rows in %q, want %d", c.args, len(rows), out, c.rows)
		}
	}
	code, out, _ := h.run("view", "trace", "--json", jsonTraceA)
	want := `{"spans":[{"depth":0,"trace_id":"` + jsonTraceA + `","span_id":"` + spanN(0, 1) + `","name":"sealab.task","start":"2026-12-14T12:00:00Z","duration_ns":1000000000,"task":"w1","label":"worker","realm":"team","hidden":2}]}` + "\n"
	if code != 0 || out != want {
		t.Errorf("view trace --json: exit %d, stdout\n%q\nwant\n%q", code, out, want)
	}
	_, out, _ = h.run("view", "span", "--json", jsonTraceA, spanN(0, 3))
	want = `{"span":{"trace_id":"` + jsonTraceA + `","span_id":"` + spanN(0, 3) + `","name":"turn","start":"2026-12-14T12:00:00Z","duration_ns":1000000000,"path":"/r/w1","speaker":"task","parent_span_id":"` + spanN(0, 2) + `","attributes_gone":true}}` + "\n"
	if out != want {
		t.Errorf("view span --json: stdout\n%q\nwant\n%q", out, want)
	}
}

// --last names how many of the newest rows --json prints, and the count of the
// rows before them stands in omitted. It is a whole number above 0, and a
// misuse without the rows that it counts.
func TestViewJSONWithLastPrintsTheNewestRows(t *testing.T) {
	h := newRowsHost(t)
	for _, last := range [][]string{{"--last", "1"}, {"--last=1"}} {
		code, out, errb := h.run(append([]string{"view", "realm", "--json", "team"}, last...)...)
		var got struct {
			Spans []struct {
				TraceID string `json:"trace_id"`
			}
			Omitted int
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil || code != 0 || errb != "" || len(got.Spans) != 1 || got.Omitted != 2 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", last, code, out, errb)
		}
	}
	for _, args := range [][]string{
		{"view", "realm", "--last", "1", "team"},
		{"view", "trace", "--last", "1", jsonTraceA},
		{"view", "task", "--last", "1", "--realm", "team", "worker"},
		{"view", "realm", "--json", "--open", "right", "--last", "1", "team"},
		{"view", "realm", "--json", "--last", "0", "team"},
		{"view", "realm", "--json", "--last", "-1", "team"},
		{"view", "realm", "--json", "--last", "x", "team"},
		{"view", "realm", "--json", "--last", "", "team"},
		{"view", "span", "--json", "--last", "1", jsonTraceA, spanN(0, 3)},
	} {
		code, out, errb := h.run(args...)
		if code != 2 || !strings.Contains(out+errb, "last") || strings.Contains(out, "spans") {
			t.Errorf("%q: exit %d, stdout %q, stderr %q, want a misuse", args, code, out, errb)
		}
	}
}

// With --open, --json prints the pane as before and no rows.
func TestViewJSONWithOpenPrintsThePane(t *testing.T) {
	withProgram(t)
	h := newRowsHost(t)
	s := rextest.New(t, "")
	for _, args := range [][]string{
		{"view", "trace", "--open", "right", "--json", jsonTraceA},
		{"view", "span", "--open", "right", "--json", jsonTraceA, spanN(0, 3)},
		{"view", "task", "--open", "right", "--json", "--realm", "team", "worker"},
		{"view", "realm", "--open", "right", "--json", "team"},
	} {
		code, out, errb := inRex(h.socket, s, args...)
		if code != 0 || errb != "" || !strings.HasPrefix(out, `{"pane":"block:`) || strings.Contains(out, "spans") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errb)
		}
	}
}

// errorLine writes the error that --json prints as an object, as the line of
// standard error that the same command prints without --json.
func errorLine(out string) string {
	var e struct{ Code, Message string }
	if json.Unmarshal([]byte(out), &e) != nil || e.Code == "" {
		return "not an error: " + out
	}
	return "sealab: " + e.Code + ": " + e.Message + "\n"
}

// A refusal of the rows is the refusal of the same command with --open: the
// same code and the same message, and no row.
func TestViewJSONRefusesAsTheSameCommandWithOpenDoes(t *testing.T) {
	withProgram(t)
	s := rextest.New(t, "")
	empty, _ := traceSocket(t, "sealab.telemetry.read", nil)
	none, _ := traceSocket(t, "", nil)
	for _, c := range []struct{ socket, code string }{{empty, "not_found"}, {none, "unavailable"}} {
		for _, view := range [][]string{{"view", "trace", testTrace}, {"view", "span", testTrace, testSpan}} {
			jcode, jout, jerr := inRex(c.socket, s, append([]string{view[0], view[1], "--json"}, view[2:]...)...)
			ocode, _, oerr := inRex(c.socket, s, append([]string{view[0], view[1], "--open", "right"}, view[2:]...)...)
			if jcode != 1 || ocode != 1 || jerr != "" || errorLine(jout) != oerr || !strings.HasPrefix(oerr, "sealab: "+c.code+": ") {
				t.Errorf("%v: exit %d, stdout %q, stderr %q; with --open exit %d, stderr %q", view, jcode, jout, jerr, ocode, oerr)
			}
		}
	}
	// A span that the trace lacks.
	socket, _ := traceSocket(t, "sealab.telemetry.read", someSpan())
	code, out, errb := inRex(socket, s, "view", "trace", "--json", "--span", "1111111111111111", testTrace)
	if code != 1 || errb != "" || !strings.HasPrefix(errorLine(out), "sealab: not_found: ") || strings.Contains(out, "spans") {
		t.Errorf("a span that the trace lacks: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	code, out, errb = inRex(socket, s, "view", "span", "--json", testTrace, "1111111111111111")
	if code != 1 || errb != "" || !strings.HasPrefix(errorLine(out), "sealab: not_found: ") {
		t.Errorf("a span that the trace lacks: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
}

// view realm --json calls Follow once, with once and last 1,000, and the
// same call of the host's view too.
func TestViewRealmJSONCallsFollowOnceWithLast(t *testing.T) {
	h := newRowsHost(t)
	if code, _, errb := h.run("view", "realm", "--json", "team"); code != 0 {
		t.Fatalf("exit %d: %s", code, errb)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.followed) != 1 || !strings.Contains(h.followed[0], `"once":true`) || !strings.Contains(h.followed[0], `"last":1000`) {
		t.Errorf("Follow was called as %q", h.followed)
	}
}

// A view that prints and ends, with its rows or with the id of its pane, ends
// on a closed standard output as every command does, with 141 and no error.
func TestViewEndsWith141OnAClosedStandardOutput(t *testing.T) {
	withProgram(t)
	h := newRowsHost(t)
	rex := rextest.New(t, "").Getenv(testBlock)
	env := func(k string) (string, bool) {
		if k == "SEALAB_SOCKET" {
			return h.socket, true
		}
		return rex(k)
	}
	for _, args := range [][]string{
		{"view", "trace", "--json", jsonTraceA},
		{"view", "realm", "--open", "tab", "team"},
		{"view", "realm", "--open", "tab", "--json", "team"},
	} {
		var errb bytes.Buffer
		if code := Run(args, strings.NewReader(""), brokenWriter{}, &errb, env); code != 141 || errb.Len() != 0 {
			t.Errorf("%v: exit %d, stderr %q, want 141 and no error", args, code, errb.String())
		}
	}
}
