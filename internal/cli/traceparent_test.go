package cli

import (
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/service"
)

// tracesOf runs the command line with env beside the socket, and returns the
// values of the trace header of each request and of each ask that the socket
// got, by path. An ask has the path "ask PATH".
func tracesOf(t *testing.T, env map[string]string, args ...string) map[string][]string {
	t.Helper()
	var mu sync.Mutex
	got := map[string][]string{}
	l := standIn(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		mu.Lock()
		got[r.URL.Path] = append([]string{}, r.Header.Values(service.TraceHeader)...)
		mu.Unlock()
		switch r.URL.Path {
		case "/":
			io.WriteString(w, answerRoot)
		case "/demo.Echo":
			io.WriteString(w, echoDescription())
		case "/demo.Echo/Say":
			io.WriteString(w, `{"said":"hi hi"}`+"\n")
		case "/demo.Echo/Ping":
			io.WriteString(w, "{}\n")
		case "/sealab.task/Output":
			io.WriteString(w, "out\n")
		default:
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"id":"t0000001"}`)
		}
	}))
	l.Frames("/sealab.task/Run", "t0000001", func(_ string, in io.Reader, out io.Writer) {
		inputOf(in)
		service.WriteFrame(out, service.FrameStatus, []byte(`{"state":"exited","exit_code":0}`))
	})
	all := map[string]string{"SEALAB_SOCKET": l.Socket}
	for k, v := range env {
		all[k] = v
	}
	var out, errb syncBuffer
	Run(args, strings.NewReader(""), &out, &errb, lookup(all))
	mu.Lock()
	defer mu.Unlock()
	for _, a := range l.Asks() {
		got["ask "+a.Path] = append([]string{}, a.Header.Values(service.TraceHeader)...)
	}
	if len(got) == 0 {
		t.Fatalf("%v made no request: %s", args, errb.String())
	}
	return got
}

// The CLI is a client of the wire: the trace context that its environment
// names goes out as the header of each call, on each of the three ways in
// which a command sends a request: a call with a whole answer, a call whose
// answer streams (an endpoint with no schemas, and a task's output), and the
// call of Run.
func TestEachCallCarriesTheTraceContextOfTheEnvironment(t *testing.T) {
	const tp = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	for _, c := range []struct {
		args []string
		path string
	}{
		{[]string{"service", "call", "demo.Echo/Say", "text=hi"}, "/demo.Echo/Say"},
		{[]string{"service", "call", "demo.Echo/Say", `{"text":"hi"}`}, "/demo.Echo/Say"},
		{[]string{"task", "run", "--realm", "daftpunk", "runs"}, "ask /sealab.task/Run"},
		{[]string{"task", "run", "--detach", "--realm", "daftpunk", "runs"}, "/sealab.task/Spawn"},
		{[]string{"service", "call", "demo.Echo/Ping"}, "/demo.Echo/Ping"},
		{[]string{"task", "output", "t0000001"}, "/sealab.task/Output"},
	} {
		args := c.args
		got := tracesOf(t, map[string]string{service.TraceEnv: tp}, args...)
		if _, ok := got[c.path]; !ok {
			t.Errorf("%v made the requests %v, want one of %s", args, got, c.path)
		}
		for path, values := range got {
			if len(values) != 1 || values[0] != tp {
				t.Errorf("%v: the request of %s has the trace header %q, want %q alone", args, path, values, tp)
			}
		}
	}
}

// A command with no trace context in its environment sends none, and the
// Linker then chooses the trace. A value that is no trace context of version
// 00 is not sent on: the Linker would take a call with it as a call with none,
// so the header would say nothing.
func TestACallCarriesNoTraceContextThatTheEnvironmentDoesNotName(t *testing.T) {
	for _, env := range []map[string]string{
		nil,
		{service.TraceEnv: ""},
		{service.TraceEnv: "00-0AF7651916CD43DD8448EB211C80319C-b7ad6b7169203331-01"},
		{service.TraceEnv: "00-00000000000000000000000000000000-b7ad6b7169203331-01"},
		{service.TraceEnv: "01-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"},
		{service.TraceEnv: "0af7651916cd43dd8448eb211c80319c"},
	} {
		for _, args := range [][]string{
			{"service", "call", "demo.Echo/Say", "text=hi"},
			{"task", "run", "--realm", "daftpunk", "runs"},
		} {
			for path, values := range tracesOf(t, env, args...) {
				if len(values) != 0 {
					t.Errorf("%v with %q: the request of %s has the trace header %q, want none", args, env, path, values)
				}
			}
		}
	}
}

// top is a command with no verb, and finds its REALM with a call of its own,
// which carries the trace context too.
func TestTopCarriesTheTraceContextWithTheCallThatFindsItsRealm(t *testing.T) {
	withProgram(t)
	const tp = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	env := map[string]string{service.TraceEnv: tp, "REX_BLOCK": testBlock, "PATH": rextest.New(t, "").Dir}
	got := tracesOf(t, env, "top", "--open", "tab", "team")
	if _, ok := got["/sealab.realm/Show"]; !ok {
		t.Errorf("top made the requests %v, want one of /sealab.realm/Show", got)
	}
	for path, values := range got {
		if len(values) != 1 || values[0] != tp {
			t.Errorf("the request of %s has the trace header %q, want %q alone", path, values, tp)
		}
	}
}
