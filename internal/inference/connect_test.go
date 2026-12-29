package inference

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// With SEALAB_CONNECT=1, Serve takes deliveries of connect/v1.
func TestServeTakesDeliveries(t *testing.T) {
	t.Setenv("SEALAB_CONNECT", "1")
	s, err := New(Config{Name: "main.test", KeyFile: keyFile(t, testKey, 0o600), Provider: testProvider(), Upstream: origin, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	dir, err := os.MkdirTemp("", "i")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "s.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, slog.New(slog.DiscardHandler), s, "main.test", socket) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	h2 := servicetest.H2Client(servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "main.test"}))
	resp, err := h2.Get("http://sealab/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(b), `"service":"main.test"`) {
		t.Errorf("GET /: %d %s", resp.StatusCode, b)
	}
}
