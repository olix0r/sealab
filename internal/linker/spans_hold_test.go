package linker

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/service"
)

// spanOf is a span of a call of path, for a test of the sender alone.
func spanOf(path, endpoint string) callSpan {
	return callSpan{
		path: path, trace: service.TraceParent{TraceID: clientTrace, SpanID: clientSpan, Flags: "01"},
		service: serviceA, target: serviceA, endpoint: endpoint, status: http.StatusOK, began: time.Now(),
	}
}

// droppedCounts returns the count of each line of dropped spans in log.
func droppedCounts(t *testing.T, log *syncBuffer) []int {
	t.Helper()
	var counts []int
	for raw := range strings.SplitSeq(strings.TrimSpace(log.String()), "\n") {
		var line struct {
			Msg   string `json:"msg"`
			Count int    `json:"count"`
		}
		if raw == "" {
			continue
		}
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatal(err)
		}
		if line.Msg == "spans dropped" {
			counts = append(counts, line.Count)
		}
	}
	return counts
}

// wantDropped waits until the lines of log count want dropped spans in all.
func wantDropped(t *testing.T, log *syncBuffer, want int) {
	t.Helper()
	sum := func() (n int) {
		for _, c := range droppedCounts(t, log) {
			n += c
		}
		return n
	}
	for deadline := time.Now().Add(5 * time.Second); sum() != want; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the lines count %v dropped spans, want %d in all: %s", droppedCounts(t, log), want, log.String())
		}
	}
}

// An ask of a service of the host from the host's socket makes a span in the
// path of the root, with the attributes of the span of a realm's ask. A Spawn
// from the root makes one too.
func TestAnAskOfAHostsServiceFromTheRootMakesASpan(t *testing.T) {
	got := make(chan sent, 16)
	l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services.(*fakeHost).put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
	})
	if a := mustCall(t, rootCaller(l), "POST", "/"+serviceA+"/Echo", `{}`); a.status != http.StatusOK {
		t.Fatalf("the call answers %d", a.status)
	}
	s := next(t, got)
	if s.path != "/" || s.speaker != "system" || !slices.Equal(s.names(), []string{serviceA + " connection"}) {
		t.Fatalf("the ask gives the spans %v of %q for the speaker %q, want one, of / for system", s.names(), s.path, s.speaker)
	}
	for key, want := range map[string]string{"sealab.service": serviceA, "sealab.host_service": serviceA, "http.response.status_code": "101"} {
		if got := attr(s.spans[0], key); got != want {
			t.Errorf("%s is %v, want %s", key, got, want)
		}
	}
	none(t, got)
	startTask(t, rootCaller(l), `["/`+serviceA+`"]`)
	if s := next(t, got); s.path != "/" || !slices.Equal(s.names(), []string{keyShown(TaskService) + "/Spawn"}) {
		t.Fatalf("the start of a task from the root gives the spans %v of %q, want the one of Spawn, of /", s.names(), s.path)
	}
}

// A call of a service of the Linker's own from the host's socket, which `sealab
// top` polls, makes no span of the call.
func TestACallOfTheLinkerFromTheRootMakesNoSpan(t *testing.T) {
	got := make(chan sent, 16)
	l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services.(*fakeHost).put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
	})
	for _, path := range []string{"/" + RealmService, "/" + TaskService, "/" + VolumeService, "/" + ServicePath} {
		mustCall(t, rootCaller(l), "POST", path+"/List", `{}`)
	}
	none(t, got)
}

// faultyHost is a host whose first deliveries to the telemetry service panic, each
// with one of faults.
type faultyHost struct {
	*fakeHost
	faults []any
}

func (h *faultyHost) Delivery(ctx context.Context, name string) (net.Conn, error) {
	if len(h.faults) > 0 {
		fault := h.faults[0]
		h.faults = h.faults[1:]
		panic(fault)
	}
	return h.fakeHost.Delivery(ctx, name)
}

// A panic of an export does not end the Linker. A relay that fails after
// the status panics with http.ErrAbortHandler, and a fault panics with
// another value: the spans of each are dropped and counted, the fault has a
// line, and the next export goes.
func TestAnExportThatPanicsDoesNotEndTheLinker(t *testing.T) {
	old := spanReport
	spanReport = 0
	t.Cleanup(func() { spanReport = old })
	log := &syncBuffer{}
	got := make(chan sent, 16)
	table := testTable()
	table.put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
	s := newSpanSender(&faultyHost{table, []any{http.ErrAbortHandler, "a fault of the relay"}}, slog.New(slog.NewJSONHandler(log, nil)))
	t.Cleanup(s.close)
	for n := range 2 {
		s.add(spanOf("/a", "Lost"))
		wantDropped(t, log, n+1)
	}
	s.add(spanOf("/a", "Third"))
	if s := next(t, got); !slices.Equal(s.names(), []string{serviceA + "/Third"}) {
		t.Fatalf("after two exports that panicked, the service gets %v, want the third span", s.names())
	}
	if text := log.String(); strings.Count(text, `"msg":"an export of spans panicked"`) != 1 || !strings.Contains(text, "a fault of the relay") || !strings.Contains(text, "spanSender).send") {
		t.Fatalf("the log has no one line of the fault with its value and its stack: %s", text)
	}
}

// An export states one path, so the spans of one batch go in one export for
// each path, in the order in which each path came.
func TestTheSpansOfEachPathGoInAnExportOfTheirOwn(t *testing.T) {
	got := make(chan sent, 16)
	entered, gate := make(chan struct{}, 16), make(chan struct{})
	taking := telemetryStandIn(got, http.StatusOK)
	table := testTable()
	table.put(host.TelemetryWriteName, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-gate
		taking.ServeHTTP(w, r)
	}))
	s := newSpanSender(table, slog.New(slog.DiscardHandler))
	t.Cleanup(s.close)
	// The first export waits in the service, and the next four spans wait
	// in the queue, so they are one batch.
	s.add(spanOf("/a", "First"))
	<-entered
	s.add(spanOf("/a", "One"))
	s.add(spanOf("/b", "Two"))
	s.add(spanOf("/a", "Three"))
	s.add(spanOf("/b", "Four"))
	close(gate)
	for i, want := range []struct {
		path  string
		names []string
	}{
		{"/a", []string{serviceA + "/First"}},
		{"/a", []string{serviceA + "/One", serviceA + "/Three"}},
		{"/b", []string{serviceA + "/Two", serviceA + "/Four"}},
	} {
		if e := next(t, got); e.path != want.path || !slices.Equal(e.names(), want.names) {
			t.Fatalf("export %d has the spans %v of %q, want %v of %q", i, e.names(), e.path, want.names, want.path)
		}
	}
}

// The line that counts the dropped spans comes at most once in its time,
// and the stop of the sender says the rest.
func TestTheLineOfDroppedSpansComesOnceInItsTimeAndAtTheStop(t *testing.T) {
	old := spanReport
	spanReport = time.Hour
	t.Cleanup(func() { spanReport = old })
	log := &syncBuffer{}
	got := make(chan sent, 16)
	table := testTable()
	table.put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusServiceUnavailable))
	s := newSpanSender(table, slog.New(slog.NewJSONHandler(log, nil)))
	for i := range 3 {
		s.add(spanOf("/a", fmt.Sprint("Call", i)))
		next(t, got)
	}
	s.close()
	if counts := droppedCounts(t, log); !slices.Equal(counts, []int{1, 2}) {
		t.Fatalf("the lines count %v dropped spans, want 1 at the first and 2 at the stop", counts)
	}
}

// A stop of the sender loses the spans of the export that waits and the
// spans of the queue, and it counts each of them.
func TestTheSpansThatAStopLosesAreCounted(t *testing.T) {
	old := spanReport
	spanReport = time.Hour
	t.Cleanup(func() { spanReport = old })
	log := &syncBuffer{}
	entered := make(chan struct{}, 16)
	table := testTable()
	table.put(host.TelemetryWriteName, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		<-r.Context().Done()
	}))
	s := newSpanSender(table, slog.New(slog.NewJSONHandler(log, nil)))
	s.add(spanOf("/a", "First"))
	<-entered
	for i := range 5 {
		s.add(spanOf("/a", fmt.Sprint("Call", i)))
	}
	s.close()
	sum := 0
	for _, c := range droppedCounts(t, log) {
		sum += c
	}
	if sum != 6 {
		t.Fatalf("the lines count %v dropped spans, want 6 in all", droppedCounts(t, log))
	}
}

// The ask of Run makes a span of the connection, in the path of its caller.
func TestRunMakesASpanInThePathOfItsCaller(t *testing.T) {
	got := make(chan sent, 16)
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, func(c *Config) {
		c.Services.(*fakeHost).put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
	})
	id := startTask(t, rootCaller(l), spawning)
	next(t, got)
	startRun(t, socketOf(dir, id))
	s := nextOfAny(t, got)
	for s.path == "/" {
		s = nextOfAny(t, got)
	}
	if want := "/" + realmOfTask(t, l, id) + "/" + id; s.path != want || !slices.Equal(s.names(), []string{sysTaskName + " connection"}) {
		t.Fatalf("the export has the spans %v of %q, want the one of Run, of %q", s.names(), s.path, want)
	}
}

// A directory of the telemetry service that no program serves holds no
// call: the Linker makes the spans, finds no socket, and counts them.
func TestATelemetryDirectoryThatNoProgramServesHoldsNoCall(t *testing.T) {
	old := spanReport
	spanReport = 0
	t.Cleanup(func() { spanReport = old })
	services := filepath.Join(shortDir(t), "s")
	if err := os.MkdirAll(filepath.Join(services, host.TelemetryWriteName), 0o700); err != nil {
		t.Fatal(err)
	}
	const name = "team.a"
	serveSocket(t, filepath.Join(services, name, host.SocketName), answering(name))
	d, err := host.OpenDir(services)
	if err != nil {
		t.Fatal(err)
	}
	log := &syncBuffer{}
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services = HostDir(d, nil)
		c.Log = slog.New(slog.NewJSONHandler(log, nil))
	})
	task := socketCaller(socketOf(dir, startTask(t, rootCaller(l), `["/`+name+`"]`)))
	began := time.Now()
	if a := mustCall(t, task, "POST", "/"+name+"/Echo", `{}`); a.status != http.StatusOK {
		t.Fatalf("the call answers %d %s", a.status, a.body)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Fatalf("the call took %v", took)
	}
	waitFor(t, func() bool { return len(droppedCounts(t, log)) > 0 })
}
