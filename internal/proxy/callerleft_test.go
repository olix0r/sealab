package proxy

import (
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// A client that leaves its call makes no note, so the note of a later failure
// of the same kind and code is kept.
func TestAClientThatLeavesMakesNoNote(t *testing.T) {
	arrived, left := make(chan struct{}), make(chan struct{})
	down := false
	rl := &realm{answer: func(w http.ResponseWriter, r *http.Request) {
		if !down {
			close(arrived)
			<-r.Context().Done()
			close(left)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"code":"unavailable","message":"the service cannot be reached"}`+"\n")
	}}
	k, ok := Lookup("anthropic")
	if !ok {
		t.Fatal("the table has no kind anthropic")
	}
	k.Address = "127.0.0.1:0"
	ln, err := k.Listen(shortDir(t), k.DefaultService)
	if err != nil {
		t.Fatal(err)
	}
	notes := NewNotes()
	h := k.Handle(servicetest.Listen(t, rl), k.DefaultService, notes)
	// returned says that the handler has made its note, or none.
	returned := make(chan struct{}, 2)
	srv := serve(ln, k, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() { returned <- struct{}{} }()
		h.ServeHTTP(w, r)
	}), linker.StillTimeout)
	t.Cleanup(func() { srv.Close() })
	wait := func(c <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(10 * time.Second):
			t.Fatal("no " + what)
		}
	}

	conn, err := net.Dial(ln.Addr().Network(), ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "POST /v1/messages HTTP/1.1\r\nHost: localhost\r\nContent-Length: 2\r\n\r\n{}"); err != nil {
		t.Fatal(err)
	}
	wait(arrived, "call at the socket")
	conn.Close()
	wait(left, "close at the socket")
	wait(returned, "return of the handler")
	if lines := notes.Lines(); len(lines) != 0 {
		t.Fatalf("a client that left makes the notes %q", lines)
	}

	down = true
	resp, err := dialing(ln.Addr().Network(), ln.Addr().String()).Post("http://localhost/v1/messages", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	wait(returned, "return of the handler")
	if lines := notes.Lines(); len(lines) != 1 || !strings.Contains(lines[0], "the service is down") {
		t.Errorf("a service that is down makes the notes %q, want one", lines)
	}
}
