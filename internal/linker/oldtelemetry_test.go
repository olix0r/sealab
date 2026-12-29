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

// oldTelemetryWarning starts the warning of a telemetry service that counts no
// call on a connection.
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

// With calls on, the Linker warns once of a read service with no endpoint
// Calls.
func TestTheLinkerWarnsOfATelemetryServiceWithNoCalls(t *testing.T) {
	for _, test := range []struct {
		name      string
		calls     bool
		endpoints []string
		asked     int32
		warnings  int
	}{
		{"older", true, []string{"Usage", "Trace"}, 1, 1},
		{"of this version", true, []string{"Usage", "Calls"}, 1, 0},
		{"calls off", false, []string{"Usage"}, 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			var asked atomic.Int32
			log := &syncBuffer{}
			l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) {
				c.Calls = test.calls
				c.Log = slog.New(slog.NewJSONHandler(log, nil))
				c.Services.(*fakeHost).put(host.TelemetryReadName, readDescribing(&asked, test.endpoints...))
				c.retryFirst, c.retryMax = time.Millisecond, time.Millisecond
			})
			if test.calls {
				waitFor(t, func() bool { return asked.Load() > 0 })
			}
			// Time for a Linker that asks again, or that asks with calls off.
			time.Sleep(50 * time.Millisecond)
			l.Close()
			if n := asked.Load(); n != test.asked {
				t.Errorf("the Linker asked %d times, want %d", n, test.asked)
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
		c.Calls = true
		c.Log = slog.New(slog.NewJSONHandler(log, nil))
		table = c.Services.(*fakeHost)
		c.retryFirst, c.retryMax = time.Millisecond, time.Millisecond
	})
	time.Sleep(20 * time.Millisecond)
	table.put(host.TelemetryReadName, readDescribing(&asked, "Usage"))
	waitFor(t, func() bool { return strings.Contains(log.String(), oldTelemetryWarning) })
	l.Close()
}
