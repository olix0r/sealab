package cli

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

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

// A trace of which the caller can read no span fails with not_found and the
// status 1, with --open too, and opens no pane; with no read service it fails
// with unavailable.
func TestViewTraceOfNoSpanOrNoReadServiceOpensNothing(t *testing.T) {
	withProgram(t)
	s := rextest.New(t, "")
	empty, _ := traceSocket(t, "sealab.telemetry.read", nil)
	none, _ := traceSocket(t, "", nil)
	for _, c := range []struct {
		socket, code string
		args         []string
	}{
		{empty, "not_found", []string{"view", "trace", "--open", "right", testTrace}},
		{none, "unavailable", []string{"view", "trace", "--open", "right", testTrace}},
	} {
		code, out, errb := inRex(c.socket, s, c.args...)
		if code != 1 || out != "" || !strings.HasPrefix(errb, "sealab: "+c.code+": ") || strings.Count(errb, "\n") != 1 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", c.args, code, out, errb)
		}
	}
	// Without --open the check comes before the screen: with a terminal that
	// would start, the command still fails.
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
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

// With no terminal the view fails with the code unavailable, as the views of
// a task and of a realm do.
func TestViewTraceWithNoTerminalFails(t *testing.T) {
	var out, errb bytes.Buffer
	code := Run([]string{"view", "trace", testTrace}, strings.NewReader(""), &out, &errb, at("/nonexistent/s.sock"))
	if code != 1 || !strings.HasPrefix(errb.String(), "sealab: unavailable: sealab view trace needs a terminal") || strings.Count(errb.String(), "\n") != 1 {
		t.Errorf("exit %d, stderr %q", code, errb.String())
	}
}

// The view shows the trace that TRACE names, and q ends it with 0.
func TestViewTraceShowsTheTraceAndQEndsIt(t *testing.T) {
	socket, asked := traceSocket(t, "sealab.telemetry.read", someSpan())
	sim := tcell.NewSimulationScreen("")
	if err := sim.Init(); err != nil {
		t.Fatal(err)
	}
	sim.SetSize(140, 30)
	useScreen(t, started{sim})
	pts := ptyOf(t)
	done := make(chan int, 1)
	var stderr bytes.Buffer
	go func() { done <- Run([]string{"view", "trace", testTrace}, pts, pts, &stderr, at(socket)) }()
	waitScreen(t, sim, "trace "+testTrace)
	waitScreen(t, sim, "1 span")
	if got := asked(); len(got) < 2 || got[0] != testTrace {
		t.Errorf("Trace was asked for %q", got)
	}
	sim.InjectKey(tcell.KeyRune, 'q', tcell.ModNone)
	select {
	case code := <-done:
		if code != 0 {
			t.Errorf("q ends the view with %d: %s", code, stderr.String())
		}
	case <-time.After(30 * time.Second):
		t.Fatal("q did not end the view")
	}
}
