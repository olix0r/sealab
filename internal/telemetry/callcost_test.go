//go:build cgo

package telemetry

// The benchmark of docs/notes/call-cost.md for the telemetry service: what one
// export of the span of one call costs it.

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// BenchmarkCallSpanIntake is one export of the span of one call after another,
// as the sender of a server posts them, and "batch-100" is one export of 100
// such spans. "null" is the export of one span to a handler that only reads it,
// so "intake" less "null" is what the telemetry service adds. "cpu-ns/op"
// counts the client too. The service keeps in TMPDIR, whose
// disk sets the time.
func BenchmarkCallSpanIntake(b *testing.B) {
	null := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body) })
	b.Run("null", func(b *testing.B) { exportSpans(b, null, 1) })
	intake := func(b *testing.B, spans int) {
		s, err := New(Config{Dir: b.TempDir(), Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { s.Close() })
		exportSpans(b, service.Handler(s.Services()...), spans)
	}
	b.Run("intake", func(b *testing.B) { intake(b, 1) })
	b.Run("batch-100", func(b *testing.B) { intake(b, 100) })
}

// exportSpans measures exports of spans spans each to h.
func exportSpans(b *testing.B, h http.Handler, spans int) {
	dir, err := os.MkdirTemp("", "cc")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- service.ServeAt(ctx, socket, service.NewServer(h), svcName) }()
	b.Cleanup(func() { cancel(); <-done })
	c := servicetest.H2Client(servicetest.Delivered(b, socket, servicetest.Delivery{Caller: "/a", Name: svcName}))
	export := func() {
		now := time.Now().UnixNano()
		all := make([]string, spans)
		for i := range all {
			all[i] = fmt.Sprintf(`{"traceId":%q,"spanId":%q,"parentSpanId":%q,"name":"Echo","kind":2,"startTimeUnixNano":"%d","endTimeUnixNano":"%d","attributes":[{"key":"http.response.status_code","value":{"intValue":"200"}},{"key":"http.request.body.size","value":{"intValue":"2"}},{"key":"http.response.body.size","value":{"intValue":"2"}}],"links":[{"traceId":%[1]q,"spanId":%[3]q,"attributes":[{"key":%[6]q,"value":{"boolValue":true}}]}]}`,
				service.NewTraceID(), service.NewSpanID(), service.NewSpanID(), now, now+1000, service.ConnectionLinkAttr)
		}
		body := `{"resourceSpans":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"bench"}}]},"scopeSpans":[{"scope":{"name":"sealab.service"},"spans":[` + strings.Join(all, ",") + `]}]}]}`
		resp, err := c.Post("http://sealab/Traces", "application/json", strings.NewReader(body))
		if err != nil {
			b.Fatal(err)
		}
		defer resp.Body.Close()
		if _, err := io.Copy(io.Discard, resp.Body); err != nil || resp.StatusCode != http.StatusOK {
			b.Fatal(resp.Status, err)
		}
	}
	cpu := func() time.Duration {
		var u syscall.Rusage
		if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
			b.Fatal(err)
		}
		return time.Duration(u.Utime.Nano() + u.Stime.Nano())
	}
	export()
	before := cpu()
	for b.Loop() {
		export()
	}
	b.ReportMetric(float64(cpu()-before)/float64(b.N), "cpu-ns/op")
}
