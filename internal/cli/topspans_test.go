package cli

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
	"tangled.org/olix0r.net/sealab/internal/top"
)

// The polls of the client of "sealab top" at the host's socket make no span:
// the reads of a view would fill the store that it reads. A call of another
// service of the host from the same socket makes one, in the path /.
func TestTheTopClientsPollsAtTheHostsSocketMakeNoSpan(t *testing.T) {
	h := newTestHost(t)
	var mu sync.Mutex
	var exports []string
	serveFor(t, filepath.Join(h.services, host.TelemetryWriteName, host.SocketName), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"service":"`+host.TelemetryWriteName+`","description":"A stand-in.","endpoints":[]}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		exports = append(exports, r.Header.Get("Sealab-Realm")+" "+string(body))
		mu.Unlock()
	}))
	serveFor(t, filepath.Join(h.services, host.TelemetryReadName, host.SocketName), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, `{"service":"`+host.TelemetryReadName+`","protocol":"`+readapi.Protocol+`","description":"A stand-in.","endpoints":[]}`)
			return
		}
		io.WriteString(w, `{"rows":[]}`)
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := top.ReadUsage(ctx, h.root, rex.View{Kind: rex.Usage}); err != nil {
		t.Fatalf("usage: %v", err)
	}
	if _, err := top.ReadRows(ctx, h.root, rex.View{Kind: rex.Host}, 10); err != nil {
		t.Fatalf("rows: %v", err)
	}
	// The control: a call that makes a span, sent after the polls, in order.
	h.serve(t, "a.svc", "x.example/p/v1")
	h.must(t, "service", "call", "a.svc/Ask", "text=hi")
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := len(exports)
		mu.Unlock()
		if n > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the call of a.svc made no span")
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(exports) != 1 || !strings.Contains(exports[0], "a.svc/Ask") || strings.Contains(exports[0], "sealab.telemetry.read") || strings.Contains(exports[0], "sealab.realm") || strings.Contains(exports[0], "sealab.task") {
		t.Fatalf("the telemetry service got %d exports, want the one of a.svc/Ask", len(exports))
	}
}
