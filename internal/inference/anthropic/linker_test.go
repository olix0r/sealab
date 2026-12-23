package anthropic

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// throughLinker serves linker.Upstream of the service on a unix socket, as
// the Linker forwards a call, and returns a client of that socket.
func throughLinker(t *testing.T, in *instance) *http.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "lk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "l.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: linker.Upstream(in.socket)}}
	srv.Start()
	t.Cleanup(srv.Close)
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
		DisableCompression: true,
	}}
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

func TestABodyOfKnownLengthThatArrivesInPartsPassesTheLinkerAndTheServiceUnchanged(t *testing.T) {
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
	client := throughLinker(t, in)
	body := make([]byte, 4<<20)
	for i := range body {
		body[i] = byte(i * 7 % 251)
	}
	req, _ := http.NewRequest("POST", "http://sealab/main.anthropic/Messages", &slowReader{data: body, part: 200 << 10, pause: 5 * time.Millisecond})
	req.ContentLength = int64(len(body))
	req.Header.Set(service.ScopeHeader, "/")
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

func TestEventsPassTheLinkerAsTheProviderSendsThem(t *testing.T) {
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
	client := throughLinker(t, in)
	req, _ := http.NewRequest("POST", "http://sealab/main.anthropic/Messages?beta=true", strings.NewReader(`{"stream":true}`))
	req.Header.Set(service.ScopeHeader, "/ab")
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
