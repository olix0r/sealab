//go:build cgo

package runner_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/telemetry"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/top"
	"tangled.org/olix0r.net/sealab/service"
)

// The variables that turn the test of the whole path on. A session of the
// harness needs a model, and the test holds none, so it runs only when its
// caller names all three:
//
//   - telemetryImage: the image of the agents, whose proxy is of this tree,
//     so that it serves the address of OTLP.
//   - upstreamSocket: the socket of a realm that holds an inference service of
//     the protocol anthropic.com/messages/v1. Behind the service is a real
//     model, which costs, or the stand-in demo/provider with its script
//     ping.json.
//   - upstreamService: the path of that service in the realm, with its first "/".
const (
	telemetryImage  = "SEALAB_TEST_TELEMETRY_IMAGE"
	upstreamSocket  = "SEALAB_TEST_UPSTREAM_SOCKET"
	upstreamService = "SEALAB_TEST_UPSTREAM_SERVICE"
)

// The names of telemetry.
const (
	intake = otlp.WriteName
	reader = otlp.ReadName
)

// relayName is the name that relay serves.
const relayName = "relay"

// relayedModel is the model that relay states of each call.
const relayedModel = "relayed"

// serveTelemetry serves both names of telemetry for svc at one socket, and
// returns the socket.
func serveTelemetry(t *testing.T, svc *telemetry.Service) (socket string) {
	t.Helper()
	socket = filepath.Join(shortDir(t), "telemetry.sock")
	serve(t, "telemetry", func(ctx context.Context) error {
		return service.ServeAt(ctx, socket, service.NewServer(service.Handler(append(svc.Services(), svc.ReadServices()...)...)), intake, reader)
	}, socket)
	return socket
}

// relay serves the name relayName of the root by passing each call on to the
// service at upstream of the Linker at socket. So this test's Linker holds an
// inference service, and no key is in this test.
//
// The name is one of a daemon in the realm relayName, whose task runs args in
// the image that the root's word names, and binds no socket. The relay binds it
// from this process in the task's directory below realms.
//
// A server in a realm sends a span of each call with what the call cost, by its
// task's socket, and so does the relay, with one output token of relayedModel.
func relay(t *testing.T, root *client, realms, word, socket, upstream string, args ...string) {
	t.Helper()
	far := &http.Client{Transport: connectclient.New(socket, "")}
	forward := connectclient.Forward(far.Transport)
	var own *client
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			// The far realm names the service by its own path.
			var d map[string]any
			resp, err := far.Get("http://sealab" + upstream)
			if err == nil {
				err = json.NewDecoder(resp.Body).Decode(&d)
				resp.Body.Close()
			}
			if err != nil {
				service.WriteError(w, service.Errorf(service.Unavailable, "%v", err))
				return
			}
			d["service"] = relayName
			json.NewEncoder(w).Encode(d)
			return
		}
		began := time.Now()
		out := r.Clone(r.Context())
		out.URL.Path, out.URL.RawPath = upstream+strings.TrimPrefix(r.URL.Path, "/"+relayName), ""
		// The Linker there states its own caller and its own trace.
		for _, h := range []string{service.ScopeHeader, service.TraceHeader, service.TraceStateHeader} {
			out.Header.Del(h)
		}
		forward.ServeHTTP(w, out)
		c, ok := service.ConnectionOf(r.Context())
		if !ok {
			t.Error("a call of the relay came on no connection")
			return
		}
		span := fmt.Sprintf(`{"resourceSpans":[{"scopeSpans":[{"spans":[{"traceId":%[1]q,"spanId":%[2]q,"parentSpanId":%[3]q,"name":"Messages","startTimeUnixNano":"%[4]d","endTimeUnixNano":"%[5]d","attributes":[{"key":"gen_ai.response.model","value":{"stringValue":%[6]q}},{"key":"gen_ai.usage.output_tokens","value":{"stringValue":"1"}}],"links":[{"traceId":%[1]q,"spanId":%[3]q,"attributes":[{"key":%[7]q,"value":{"boolValue":true}}]}]}]}]}]}`,
			c.Trace.TraceID, service.NewSpanID(), c.Trace.SpanID, began.UnixNano(), time.Now().UnixNano(), relayedModel, service.ConnectionLinkAttr)
		if status, answer := own.post(t, "the span of the relay", "/"+intake+"/Traces", span); status != http.StatusOK {
			t.Errorf("the span of the relay is answered %d %s", status, answer)
		}
	})
	root.call(t, "New of the relay's realm", "/sealab.realm/New", fmt.Sprintf(`{"name":%q,"images":{"run":%q},"bind":["/%s"]}`, relayName, word, intake), &struct{}{})
	in, err := json.Marshal(map[string]any{"name": "relay", "realm": relayName, "image": "run", "args": args, "serve": []string{relayName}})
	if err != nil {
		t.Fatal(err)
	}
	var daemon struct{ Task string }
	root.call(t, "NewDaemon of the relay", "/sealab.task/NewDaemon", string(in), &daemon)
	for end := time.Now().Add(time.Minute); daemon.Task == ""; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the daemon of the relay has no task after a minute")
		}
		root.call(t, "Show of the relay", "/sealab.task/ShowDaemon", fmt.Sprintf(`{"daemon":"relay","realm":%q}`, relayName), &daemon)
	}
	root.waitState(t, "the task of the relay", daemon.Task, "running")
	own = newClient(filepath.Join(realms, daemon.Task, "sealab.sock"))
	served := filepath.Join(realms, daemon.Task, "serve", relayName+".sock")
	serve(t, "the relay", func(ctx context.Context) error {
		return service.ServeAt(ctx, served, &http.Server{Handler: handler}, relayName)
	}, served)
	// The Linker dials the socket of a task only with the mode 0666, and ServeAt
	// gives it 0600 after it makes the socket.
	for info, err := os.Stat(served); err != nil || info.Mode().Perm() != 0o600; info, err = os.Stat(served) {
		time.Sleep(time.Millisecond)
	}
	if err := os.Chmod(served, 0o666); err != nil {
		t.Fatal(err)
	}
	root.call(t, "Bind of the relay", "/sealab.realm/Bind", fmt.Sprintf(`{"bind":{"/%[1]s":"./%[1]s/%[1]s"}}`, relayName), &struct{}{})
}

// A session of Claude Code in a task sends its telemetry to the address of
// OTLP that the proxy serves, through the realm's socket and the Linker, to
// the telemetry service, at the path that the realm binds. The
// service keeps each export with the task's path. The Linker sends its own
// spans there too, and the relay a span of each model call, whose facts Usage
// sums for the task by the Linker's record of the connection. The root reads the model calls of the task's path with Usage
// (after the Linker's queue of spans has sent them), the exports with
// Follow, and the spans with Trace. The session's spans are in the trace of
// the call that started the task, below the span of the task's life.
//
// The Linker and the Runner are this test's own, under names of the test, and
// the telemetry service keeps in a directory of the test. The test's
// inference service passes each call on to the service that the caller
// names. The view then shows the task's line from the test's Linker.
func TestAHarnessSendsTelemetryThroughTheProxyAndTheLinker(t *testing.T) {
	image, upSocket, upName := os.Getenv(telemetryImage), os.Getenv(upstreamSocket), os.Getenv(upstreamService)
	if image == "" || upSocket == "" || upName == "" {
		t.Skipf("the test needs a model: it needs %s, %s and %s", telemetryImage, upstreamSocket, upstreamService)
	}
	// The test host skips a test whose image is missing. Whoever set the
	// three variables asked for this test, so a name that is no image of
	// this host is a failure: a skip would hide a name with a typing error.
	if podman, err := exec.LookPath("podman"); err == nil {
		if err := exec.Command(podman, "image", "exists", image).Run(); err != nil {
			t.Fatalf("%s names the image %s, which this host does not hold", telemetryImage, image)
		}
	}
	realms := shortDir(t)
	sockets := shortDir(t)
	runnerSocket := filepath.Join(sockets, "runner.sock")
	rootSocket := filepath.Join(sockets, "root.sock")
	var logs syncBuffer
	runner.NewTestHost(t, image, runnerSocket, realms, t.TempDir(), &logs)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the log of the Linker, of the Runner and of the telemetry service:\n%s", logs.String())
		}
	})
	log := slog.New(slog.NewTextHandler(&logs, nil))
	keep := t.TempDir()
	svc, err := telemetry.New(telemetry.Config{Dir: keep, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	l, err := linker.New(linker.Config{
		Telemetry: serveTelemetry(t, svc),
		Read:      linker.Upstream(runnerSocket),
		Runner:    linker.NewRunnerClient(runnerSocket, log),
		RealmDir:  realms,
		SocketDir: sockets,
		StateDir:  filepath.Join(t.TempDir(), "state"),
		Log:       log,
	})
	if err != nil {
		t.Fatal(err)
	}
	serve(t, "the root realm", func(ctx context.Context) error {
		return service.ServeUnixWith(ctx, rootSocket, linker.NewServer(l.Root(), nil), l.Listener)
	}, rootSocket)
	t.Cleanup(func() { l.Close() })
	root := newClient(rootSocket)

	// The realm sends, and does not read: it holds the intake alone.
	env := map[string]string{
		"CLAUDE_CODE_ENABLE_TELEMETRY":         "1",
		"CLAUDE_CODE_ENHANCED_TELEMETRY_BETA":  "1",
		"OTEL_TRACES_EXPORTER":                 "otlp",
		"OTEL_METRICS_EXPORTER":                "otlp",
		"OTEL_LOGS_EXPORTER":                   "otlp",
		"OTEL_EXPORTER_OTLP_PROTOCOL":          "http/json",
		"OTEL_LOGS_EXPORT_INTERVAL":            "1000",
		"OTEL_METRIC_EXPORT_INTERVAL":          "1000",
		"OTEL_TRACES_EXPORT_INTERVAL":          "1000",
		"CLAUDE_CODE_OTEL_SHUTDOWN_TIMEOUT_MS": "5000",
	}
	body, err := json.Marshal(map[string]any{
		"name":   "path",
		"bind":   map[string]string{"/model/anthropic": "/" + relayName, "/" + intake: "/" + intake},
		"images": map[string]string{"agent": "agent"},
		"env":    env,
	})
	if err != nil {
		t.Fatal(err)
	}
	var made struct {
		ID string `json:"id"`
	}
	root.call(t, "Bind of the root", "/sealab.realm/Bind", fmt.Sprintf(`{"images":{"agent":%q}}`, image), &struct{}{})
	relay(t, root, realms, "agent", upSocket, upName, "sleep", "infinity")
	root.call(t, "New of the realm", "/sealab.realm/New", string(body), &made)
	var task struct {
		ID string `json:"id"`
	}
	root.call(t, "Spawn of the task", "/sealab.task/Spawn", `{"realm":"path","image":"agent","label":"asker","args":["claude","demo: say pong"]}`, &task)
	end := root.waitEnd(t, "Wait of the task", task.ID)
	output := root.raw(t, "Output of the task", "/sealab.task/Output", fmt.Sprintf(`{"task":%q}`, task.ID))
	if end.State != "exited" {
		t.Fatalf("the task ended as %+v, with the output %q", end, output)
	}
	t.Logf("the task answered %q", strings.TrimSpace(output))

	// The root reads the model calls of the task's path.
	want := "/" + made.ID + "/" + task.ID
	// The Linker sends its spans from a queue, so Usage can be empty at first.
	var usage telemetry.UsageOutput
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		root.call(t, "Usage", "/"+reader+"/Usage", `{}`, &usage)
		if len(usage.Rows) > 0 || time.Now().After(deadline) {
			break
		}
	}
	if len(usage.Rows) == 0 {
		t.Fatalf("Usage gives no row: the service counted no model call of the session")
	}
	for _, r := range usage.Rows {
		t.Logf("Usage: %s %s: %d calls, %d input, %d output, %d cache read, %d cache write", r.Path, r.Model, r.Calls, r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheWriteTokens)
		if r.Path != want {
			t.Errorf("Usage has a row of the path %s, want the task's path %s alone", r.Path, want)
		}
		if r.Calls < 1 || r.OutputTokens < 1 {
			t.Errorf("the row of %s has %d calls and %d output tokens, want some of each", r.Model, r.Calls, r.OutputTokens)
		}
	}

	// Follow gives the exports of the speaker task, each from the task's path,
	// of three signals. An export of the speaker system, which is the
	// Linker's, is at the task's path, at the root or at the relay's.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", "http://sealab/"+reader+"/Follow", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := newClient(rootSocket).http.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	signals := map[string]int{}
	traces := map[string]bool{}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(nil, 4<<20)
	for sc.Scan() {
		var line struct {
			Path, Signal string
			Cursor       string
			Export       json.RawMessage
		}
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatalf("a line of Follow is %s: %v", sc.Bytes(), err)
		}
		if line.Export == nil {
			continue
		}
		attr := func(key, value string) bool {
			return strings.Contains(string(line.Export), `{"key":"`+key+`","value":{"stringValue":"`+value+`"}}`)
		}
		speaker := "task"
		if attr("sealab.speaker", "system") {
			speaker = "system"
		}
		if line.Path != want && speaker != "system" {
			t.Errorf("Follow gives an export of the speaker %s of the path %s, want %s", speaker, line.Path, want)
		}
		if !attr("sealab.path", line.Path) {
			t.Errorf("an export of %s does not state its line's path %s on its resource", line.Signal, line.Path)
		}
		if speaker != "task" {
			continue
		}
		signals[line.Signal]++
		if line.Signal == "traces" {
			var export struct {
				ResourceSpans []struct {
					ScopeSpans []struct {
						Spans []struct{ TraceID string }
					}
				}
			}
			json.Unmarshal(line.Export, &export)
			for _, rs := range export.ResourceSpans {
				for _, ss := range rs.ScopeSpans {
					for _, s := range ss.Spans {
						traces[s.TraceID] = true
					}
				}
			}
		}
		if signals["logs"] > 0 && signals["traces"] > 0 && signals["metrics"] > 0 && int64(len(line.Cursor)) > 0 && line.Cursor == usage.Cursor {
			break
		}
	}
	t.Logf("Follow: the exports by signal are %v", signals)
	for _, sig := range []string{"logs", "traces", "metrics"} {
		if signals[sig] == 0 {
			t.Errorf("Follow gives no export of %s", sig)
		}
	}

	// The session's spans are in the trace of the call that started the task:
	// the Linker gave the task that trace, and its line of the call names it.
	var spawn, spawnSpan string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "endpoint=Spawn") && strings.Contains(line, " trace_id=") && strings.Contains(line, " span_id=") {
			spawn, _, _ = strings.Cut(line[strings.Index(line, " trace_id=")+len(" trace_id="):], " ")
			spawnSpan, _, _ = strings.Cut(line[strings.Index(line, " span_id=")+len(" span_id="):], " ")
		}
	}
	if spawn == "" {
		t.Errorf("the Linker's log has no line of the call of Spawn with a trace")
	} else if !traces[spawn] {
		t.Errorf("the session's spans are in the traces %v, want the trace %s of the call that started the task", traces, spawn)
	} else {
		t.Logf("the session's spans are in the trace %s of the call of Spawn", spawn)
		// Trace gives those spans by the id of the Linker's line.
		var trace telemetry.TraceOutput
		root.call(t, "Trace", "/"+reader+"/Trace", fmt.Sprintf(`{"trace_id":%q}`, spawn), &trace)
		if len(trace.Spans) == 0 {
			t.Errorf("Trace of %s gives no span", spawn)
		}
		// The trace holds the Linker's span of Spawn, at the root's path, and
		// the span of the task's life, which is below it at the task's path.
		// The top span of the session, the first span of the speaker task, is
		// below the span of the life. Each span of the speaker task is at the
		// task's path, and each of the speaker system at that path or at the
		// root.
		var spawnFound, life bool
		var lifeSpan string
		var first *telemetry.Span
		for i, sp := range trace.Spans {
			t.Logf("Trace: %s %s %s, parent %q, %s, %.3f s", sp.Speaker, sp.Path, sp.Name, sp.ParentSpanID, sp.Start, float64(sp.DurationNS)/1e9)
			switch sp.Speaker {
			case "system":
				if sp.Path != want && sp.Path != "/" {
					t.Errorf("Trace gives a span of the speaker system at the path %s, want %s or /", sp.Path, want)
				}
				if sp.Path == "/" && sp.SpanID == spawnSpan {
					spawnFound = true
				}
				if sp.Path == want && sp.Name == otlp.TaskSpanName && sp.ParentSpanID == spawnSpan {
					life, lifeSpan = true, sp.SpanID
				}
			case "task":
				if sp.Path != want {
					t.Errorf("Trace gives a span of the speaker task at the path %s, want %s", sp.Path, want)
				}
				if first == nil {
					first = &trace.Spans[i]
				}
			}
		}
		if !spawnFound {
			t.Errorf("Trace has no span of the speaker system at / with the id %s of the call of Spawn", spawnSpan)
		}
		if !life {
			t.Errorf("Trace has no span of the speaker system at %s named %s below the span %s of the call of Spawn", want, otlp.TaskSpanName, spawnSpan)
		}
		switch {
		case first == nil:
			t.Errorf("Trace has no span of the speaker task")
		case life && first.ParentSpanID != lifeSpan:
			t.Errorf("the first span of the session has the parent %q, want the span %s of the task's life", first.ParentSpanID, lifeSpan)
		}
	}

	// The view, at the test's Linker, has the task's line below its realm,
	// with the sums of Usage.
	var sum telemetry.UsageRow
	for _, r := range usage.Rows {
		sum.Calls += r.Calls
		sum.OutputTokens += r.OutputTokens
	}
	sim := tcell.NewSimulationScreen("")
	if err := sim.Init(); err != nil {
		t.Fatal(err)
	}
	sim.SetSize(140, 30)
	viewCtx, endView := context.WithCancel(context.Background())
	viewDone := make(chan error, 1)
	go func() { viewDone <- top.Run(viewCtx, rootSocket, sim) }()
	// The view hides the tasks that ended: e shows them.
	sim.InjectKey(tcell.KeyRune, 'e', tcell.ModNone)
	var screen []string
	// The words of the line: the id, the label, the state, CPU, TIME, MEM,
	// CALLS, IN, OUT and MODEL.
	var line []string
	for deadline := time.Now().Add(20 * time.Second); line == nil && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		screen = screenText(sim)
		for _, l := range screen {
			if f := strings.Fields(strings.Trim(l, "║│ ")); len(f) >= 10 && f[0] == task.ID && f[2] == "exited" {
				line = f
			}
		}
	}
	endView()
	if err := <-viewDone; err != nil {
		t.Errorf("the view ends with %v", err)
	}
	t.Logf("the view:\n%s", strings.Join(screen, "\n"))
	switch {
	case line == nil:
		t.Errorf("the view has no line of the task %s that exited", task.ID)
	case line[1] != "asker" || line[6] != fmt.Sprint(sum.Calls) || (sum.OutputTokens < 10000 && line[8] != fmt.Sprint(sum.OutputTokens)):
		t.Errorf("the task's line of the view is %q, want the label asker, %d calls and %d output tokens", line, sum.Calls, sum.OutputTokens)
	}

	var removed struct {
		Done bool `json:"done"`
	}
	root.call(t, "Remove of the realm", "/sealab.realm/Remove", `{"realm":"path"}`, &removed)
}

// screenText returns the lines of the screen, read under its lock.
func screenText(sim tcell.SimulationScreen) []string {
	cells, w, h := sim.GetContents()
	lock := sim.(sync.Locker)
	lock.Lock()
	defer lock.Unlock()
	lines := make([]string, h)
	for y := range h {
		var b strings.Builder
		for x := range w {
			if r := cells[y*w+x].Runes; len(r) > 0 {
				b.WriteString(string(r))
			} else {
				b.WriteByte(' ')
			}
		}
		lines[y] = b.String()
	}
	return lines
}
