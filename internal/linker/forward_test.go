package linker

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"
)

// deadConn is a connection to a service that takes a request and whose read
// fails at once. halfClosed is closed by CloseWrite.
type deadConn struct {
	net.Conn
	halfClosed chan struct{}
}

func (c deadConn) Read([]byte) (int, error)    { return 0, io.ErrUnexpectedEOF }
func (c deadConn) Write(p []byte) (int, error) { return len(p), nil }
func (c deadConn) Close() error                { return nil }
func (c deadConn) CloseWrite() error           { close(c.halfClosed); return nil }

// The handler does not wait for a writer whose read of the body it cannot end,
// and it can return before that writer has run. The writer still ends without
// a panic, which would end the process.
func TestAWriterThatStartsAfterTheHandlerEndedEndsCleanly(t *testing.T) {
	// One processor: the writer does not run until the handler blocks.
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	conn := deadConn{halfClosed: make(chan struct{})}
	h := UpstreamDial(func(context.Context) (net.Conn, error) { return conn, nil })
	// A ResponseRecorder has no SetReadDeadline.
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/x.X/Y", strings.NewReader("body")))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status is %d, want 503", w.Code)
	}
	// The writer half-closes as its last act before it returns.
	select {
	case <-conn.halfClosed:
	case <-time.After(time.Second):
		t.Fatal("the writer did not end")
	}
}
