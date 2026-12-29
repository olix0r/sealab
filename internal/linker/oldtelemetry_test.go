package linker

import (
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
)

// oldTelemetryWarning starts the warning of a telemetry service that is older
// than the Linker.
const oldTelemetryWarning = "the telemetry service lacks an endpoint"

// readDescribing stands in for the read service: it answers its description, with
// the endpoints of the names, and counts the requests.
func readDescribing(asked *atomic.Int32, names ...string) http.Handler {
	var endpoints []string
	for _, name := range names {
		endpoints = append(endpoints, `{"name":"`+name+`"}`)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"service":"`+host.TelemetryReadName+`","endpoints":[`+strings.Join(endpoints, ",")+`]}`)
	})
}

// The Linker warns once of a read service with no endpoint Calls.
func TestTheLinkerWarnsOfATelemetryServiceWithNoCalls(t *testing.T) {
	for _, test := range []struct {
		name      string
		endpoints []string
		warnings  int
	}{
		{"older", []string{"Usage", "Trace"}, 1},
		{"of this version", []string{"Usage", "Calls"}, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			var asked atomic.Int32
			log := &syncBuffer{}
			l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) {
				c.Log = slog.New(slog.NewJSONHandler(log, nil))
				c.Services.(*fakeHost).put(host.TelemetryReadName, readDescribing(&asked, test.endpoints...))
				c.retryFirst, c.retryMax = time.Millisecond, time.Millisecond
			})
			waitFor(t, func() bool { return asked.Load() > 0 })
			// Time for a Linker that asks again.
			time.Sleep(50 * time.Millisecond)
			l.Close()
			if n := asked.Load(); n != 1 {
				t.Errorf("the Linker asked %d times, want 1", n)
			}
			if n := strings.Count(log.String(), oldTelemetryWarning); n != test.warnings {
				t.Errorf("%d warnings, want %d:\n%s", n, test.warnings, log.String())
			}
		})
	}
}

// A read service that comes after the Linker's start is read when it answers.
func TestTheLinkerWarnsOfATelemetryServiceThatStartsLater(t *testing.T) {
	var asked atomic.Int32
	log := &syncBuffer{}
	var table *fakeHost
	l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Log = slog.New(slog.NewJSONHandler(log, nil))
		table = c.Services.(*fakeHost)
		c.retryFirst, c.retryMax = time.Millisecond, time.Millisecond
	})
	time.Sleep(20 * time.Millisecond)
	table.put(host.TelemetryReadName, readDescribing(&asked, "Usage"))
	waitFor(t, func() bool { return strings.Contains(log.String(), oldTelemetryWarning) })
	l.Close()
}
