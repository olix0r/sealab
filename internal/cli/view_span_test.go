package cli

import (
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
	"tangled.org/olix0r.net/sealab/internal/top"
)

func openedSpan(socket, split string, command ...string) []string {
	a := []string{"split", "-s", testBlock, "-b", testBlock, "--split=" + split}
	if split == "tab" {
		a = []string{"run", "-s", testBlock}
	}
	a = append(a, "--focus=false", "--json", "--label", "span "+testSpan[:8], "--env", "SEALAB_SOCKET="+socket, "--", testProgram, "view", "span")
	return append(a, command...)
}

// partsSocket serves a read service whose Trace gives each of parts in its
// turn, by the cursor, and returns its socket and the number of calls of Trace.
func partsSocket(t *testing.T, parts [][]readapi.Span) (string, func() int) {
	t.Helper()
	var mu sync.Mutex
	calls := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"about":"x","services":[{"service":"/a.server","protocol":"` + readapi.Protocol + `","server":true},{"service":"/sealab.telemetry.read","protocol":"` + readapi.Protocol + `"}]}`))
	})
	mux.HandleFunc("/sealab.telemetry.read/Trace", func(w http.ResponseWriter, r *http.Request) {
		var in readapi.TraceInput
		json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		calls++
		mu.Unlock()
		i, _ := strconv.Atoi(in.Cursor)
		out := readapi.TraceOutput{Spans: parts[i]}
		if i+1 < len(parts) {
			out.Cursor = strconv.Itoa(i + 1)
		}
		json.NewEncoder(w).Encode(out)
	})
	socket := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return socket, func() int { mu.Lock(); defer mu.Unlock(); return calls }
}

// --open runs rex with the trace and the span, and prints the id of the pane.
func TestViewSpanOpenOpensAPaneAndPrintsItsId(t *testing.T) {
	withProgram(t)
	socket, _ := traceSocket(t, "sealab.telemetry.read", someSpan())
	s := rextest.New(t, "")
	code, out, errb := inRex(socket, s, "view", "span", "--open", "right", strings.ToUpper(testTrace), strings.ToUpper(testSpan))
	if code != 0 || out != "block:00000000-0000-0000-0000-000000000001\n" || errb != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	code, out, _ = inRex(socket, s, "view", "span", "--open", "tab", "--json", testTrace, testSpan)
	if code != 0 || out != `{"pane":"block:00000000-0000-0000-0000-000000000002"}`+"\n" {
		t.Fatalf("--json: exit %d, stdout %q", code, out)
	}
	want := [][]string{openedSpan(socket, "right", testTrace, testSpan), openedSpan(socket, "tab", testTrace, testSpan)}
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// The command reads each part of the answer of Trace until it finds the span,
// and no span past the bound of the view of a trace counts.
func TestViewSpanReadsEachPartUpToTheBound(t *testing.T) {
	withProgram(t)
	other := func(n int) []readapi.Span {
		out := make([]readapi.Span, n)
		for i := range out {
			out[i] = readapi.Span{Speaker: "task", Path: "/", SpanID: strconv.Itoa(i), Name: "o"}
		}
		return out
	}
	mine := someSpan()
	s := rextest.New(t, "")
	late, calls := partsSocket(t, [][]readapi.Span{other(3), other(3), mine})
	if code, out, errb := inRex(late, s, "view", "span", "--open", "right", testTrace, testSpan); code != 0 || out == "" {
		t.Errorf("a span in the third part: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	if calls() != 3 {
		t.Errorf("Trace was called %d times, want 3", calls())
	}
	beyond, _ := partsSocket(t, [][]readapi.Span{other(top.MaxTraceSpans), mine})
	code, out, errb := inRex(beyond, s, "view", "span", "--open", "right", testTrace, testSpan)
	if code != 1 || out != "" || !strings.HasPrefix(errb, "sealab: not_found: ") {
		t.Errorf("a span past the bound: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// A span that the caller cannot read fails with not_found and the status 1,
// with --open too; with no read service it fails with unavailable. No call of
// rex follows.
func TestViewSpanOfNoSpanOrNoReadServiceOpensNothing(t *testing.T) {
	withProgram(t)
	s := rextest.New(t, "")
	empty, _ := traceSocket(t, "sealab.telemetry.read", nil)
	otherSpan, _ := traceSocket(t, "sealab.telemetry.read", []readapi.Span{{Speaker: "task", Path: "/", SpanID: "1111111111111111", Name: "s"}})
	none, _ := traceSocket(t, "", nil)
	for _, c := range []struct {
		socket, code string
		args         []string
	}{
		{empty, "not_found", []string{"view", "span", "--open", "right", testTrace, testSpan}},
		{otherSpan, "not_found", []string{"view", "span", "--open", "below", testTrace, testSpan}},
		{none, "unavailable", []string{"view", "span", "--open", "right", testTrace, testSpan}},
	} {
		code, out, errb := inRex(c.socket, s, c.args...)
		if code != 1 || out != "" || !strings.HasPrefix(errb, "sealab: "+c.code+": ") || strings.Count(errb, "\n") != 1 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", c.args, code, out, errb)
		}
	}
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
}
