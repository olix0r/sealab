package cli

import (
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

const (
	testTrace = "0af7651916cd43dd8448eb211c80319c"
	testSpan  = "b7ad6b7169203331"
)

// traceSocket serves a host with a read service that holds the spans, or
// with none when read is empty, and returns its socket and the trace ids that
// Trace was asked for.
func traceSocket(t *testing.T, read string, spans []readapi.Span) (string, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var asked []string
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		services := `{"service":"/sealab.task","protocol":"sealab.olix0r.net/task/v1"},{"service":"/a.other","protocol":"` + readapi.Protocol + `","error":{"code":"unavailable","message":"down"}}` + `,{"service":"/a.server","protocol":"` + readapi.Protocol + `","server":true}`
		if read != "" {
			services += `,{"service":"/` + read + `","protocol":"` + readapi.Protocol + `"}`
		}
		w.Write([]byte(`{"about":"x","services":[` + services + `]}`))
	})
	mux.HandleFunc("/"+read+"/Trace", func(w http.ResponseWriter, r *http.Request) {
		var in readapi.TraceInput
		json.NewDecoder(r.Body).Decode(&in)
		mu.Lock()
		asked = append(asked, in.TraceID)
		mu.Unlock()
		json.NewEncoder(w).Encode(readapi.TraceOutput{Spans: spans})
	})
	socket := filepath.Join(t.TempDir(), "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return socket, func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), asked...) }
}

func someSpan() []readapi.Span {
	return []readapi.Span{{Speaker: "task", Path: "/", SpanID: testSpan, Name: "s"}}
}

func openedTrace(socket, split string, command ...string) []string {
	a := []string{"split", "-s", testBlock, "-b", testBlock, "--split=" + split}
	if split == "tab" {
		a = []string{"run", "-s", testBlock}
	}
	a = append(a, "--focus=false", "--json", "--label", "trace 0af76519", "--env", "SEALAB_SOCKET="+socket, "--", testProgram, "view", "trace")
	return append(a, command...)
}

// --open runs rex with the trace, and with --span when there is one, and
// prints the id of the pane.
func TestViewTraceOpenOpensAPaneAndPrintsItsId(t *testing.T) {
	withProgram(t)
	socket, _ := traceSocket(t, "sealab.telemetry.read", someSpan())
	s := rextest.New(t, "")
	code, out, errb := inRex(socket, s, "view", "trace", "--open", "right", strings.ToUpper(testTrace))
	if code != 0 || out != "block:00000000-0000-0000-0000-000000000001\n" || errb != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
	code, out, _ = inRex(socket, s, "view", "trace", "--open", "tab", "--json", "--span", testSpan, testTrace)
	if code != 0 || out != `{"pane":"block:00000000-0000-0000-0000-000000000002"}`+"\n" {
		t.Fatalf("--json: exit %d, stdout %q", code, out)
	}
	want := [][]string{openedTrace(socket, "right", testTrace), openedTrace(socket, "tab", testTrace, "--span", testSpan)}
	if got := s.Calls(); !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// TRACE is 32 hexadecimal digits, not all zeros; SPAN is 16; any other text
// is a misuse, and nothing reaches the socket or rex.
func TestViewTraceMisuse(t *testing.T) {
	socket, asked := traceSocket(t, "sealab.telemetry.read", someSpan())
	s := rextest.New(t, "")
	for _, c := range []struct{ args, want string }{
		{"view trace", `needs TRACE`},
		{"view trace " + testTrace + " " + testTrace, `takes one TRACE`},
		{"view trace --x", `--x`},
		{"view trace " + testTrace[:31], `TRACE is 32 hexadecimal digits`},
		{"view trace " + strings.Repeat("0", 32), `TRACE is 32 hexadecimal digits`},
		{"view trace " + strings.Repeat("g", 32), `TRACE is 32 hexadecimal digits`},
		{"view trace --span " + testSpan[:15] + " " + testTrace, `--span takes 16 hexadecimal digits`},
		{"view trace --span " + strings.Repeat("0", 16) + " " + testTrace, `--span takes 16 hexadecimal digits`},
		{"view trace --open left " + testTrace, `--open takes right, below or tab`},
		{"view trace --realm x " + testTrace, `takes no --realm`},
	} {
		code, out, errb := inRex(socket, s, strings.Fields(c.args)...)
		if code != 2 || !strings.Contains(out+errb, c.want) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", c.args, code, out, errb)
		}
	}
	if n := len(s.Calls()) + len(asked()); n != 0 {
		t.Errorf("a misuse reached the socket or rex %d times", n)
	}
}
