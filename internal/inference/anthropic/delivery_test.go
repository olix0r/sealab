package anthropic

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// delivered serves the service as its program does, and returns a client of it
// by deliveries of the caller caller.
func delivered(t *testing.T, in *instance, caller string) *http.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "lk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "l.sock")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	old := inference.ServeNamed
	t.Cleanup(func() { inference.ServeNamed = old })
	inference.ServeNamed = func(ctx context.Context, name string, srv *http.Server) error {
		return service.ServeAt(ctx, sock, srv, name)
	}
	go func() {
		done <- inference.Serve(ctx, slog.New(slog.DiscardHandler), in.svc, "main.anthropic")
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	client := servicetest.Client(t, sock, servicetest.Delivery{Caller: caller, Name: "main.anthropic"})
	client.Transport.(*http.Transport).DisableCompression = true
	return client
}

// slowReader gives its bytes in parts, with a pause before each part.
type slowReader struct {
	data  []byte
	part  int
	pause time.Duration
}

func (s *slowReader) Read(p []byte) (int, error) {
	if len(s.data) == 0 {
		return 0, io.EOF
	}
	time.Sleep(s.pause)
	n := copy(p[:min(len(p), s.part)], s.data)
	s.data = s.data[n:]
	return n, nil
}

func TestABodyOfKnownLengthThatArrivesInPartsPassesTheServiceUnchanged(t *testing.T) {
	var got [sha256.Size]byte
	var n int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := sha256.New()
		n, _ = io.Copy(h, r.Body)
		copy(got[:], h.Sum(nil))
		io.WriteString(w, "{}")
	}))
	defer srv.Close()
	in := start(t, srv.URL, keyFile(t, testKey, 0o600))
	client := delivered(t, in, "/")
	body := make([]byte, 4<<20)
	for i := range body {
		body[i] = byte(i * 7 % 251)
	}
	req, _ := http.NewRequest("POST", "http://sealab/Messages", &slowReader{data: body, part: 200 << 10, pause: 5 * time.Millisecond})
	req.ContentLength = int64(len(body))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || n != int64(len(body)) || got != sha256.Sum256(body) {
		t.Fatalf("status %d; the stand-in got %d bytes of %d, the same bytes: %v", resp.StatusCode, n, len(body), got == sha256.Sum256(body))
	}
}

func TestEventsOfADeliveredCallPassAsTheProviderSendsThem(t *testing.T) {
	next := make(chan struct{})
	rec := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for range 3 {
			io.WriteString(w, "event: ping\ndata: {}\n\n")
			w.(http.Flusher).Flush()
			<-next
		}
	})
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	client := delivered(t, in, "/ab")
	req, _ := http.NewRequest("POST", "http://sealab/Messages?beta=true", strings.NewReader(`{"stream":true}`))
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	for i := range 3 {
		var event bytes.Buffer
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("event %d: %v", i, err)
			}
			event.WriteString(line)
			if line == "\n" {
				break
			}
		}
		next <- struct{}{}
	}
	if got := rec.only(t).uri; got != "/v1/messages?beta=true" {
		t.Fatalf("the stand-in got %s", got)
	}
}
