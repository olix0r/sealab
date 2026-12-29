package linker

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"
	"time"
)

// answerOf writes raw to a new connection and reads the first answer, which
// must come within a second. It returns the answer and the reader, so that a
// test reads on from the same connection.
func answerOf(t *testing.T, socket, raw string) (rawAnswer, net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(time.Second))
	if _, err := io.WriteString(conn, raw); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: "POST"})
	if err != nil {
		t.Fatalf("no answer within a second: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	// ReadResponse takes a Connection: close out of the header.
	if resp.Close {
		resp.Header.Set("Connection", "close")
	}
	return rawAnswer{resp.StatusCode, resp.Header, string(body)}, conn, br
}

// A Linker's own answer to a body that has not ended goes out at once, and the
// connection closes after it.
func TestAnAnswerDoesNotWaitForTheRestOfTheBody(t *testing.T) {
	head := "PUT /" + readService + "/Start HTTP/1.1\r\nHost: sealab\r\n"
	for _, c := range []struct{ name, raw string }{
		{"short body", head + "Content-Length: 100\r\n\r\n0123456789"},
		{"chunked body", head + "Transfer-Encoding: chunked\r\n\r\na\r\n0123456789\r\n"},
		{"body that has not begun", head + "Content-Length: 100\r\n\r\n"},
		{"expect 100-continue", head + "Expect: 100-continue\r\nContent-Length: 100\r\n\r\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			socket, _ := realmOver(t, http.NotFoundHandler())
			a, conn, br := answerOf(t, socket, c.raw)
			wantRawCode(t, a, http.StatusBadRequest, "invalid_argument")
			if a.header.Get("Connection") != "close" {
				t.Fatalf("Connection is %q, want close", a.header.Get("Connection"))
			}
			conn.SetDeadline(time.Now().Add(time.Second))
			if _, err := br.ReadByte(); err != io.EOF {
				t.Fatalf("the connection is not closed: %v", err)
			}
		})
	}
}

// A request whose body came whole keeps its connection.
func TestAnAnswerToAWholeBodyKeepsTheConnection(t *testing.T) {
	socket, _ := realmOver(t, http.NotFoundHandler())
	req := "PUT /" + readService + "/Start HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}"
	a, conn, br := answerOf(t, socket, req)
	wantRawCode(t, a, http.StatusBadRequest, "invalid_argument")
	if a.header.Get("Connection") == "close" {
		t.Fatal("the answer closes the connection")
	}
	conn.SetDeadline(time.Now().Add(time.Second))
	io.WriteString(conn, req)
	resp, err := http.ReadResponse(br, &http.Request{Method: "POST"})
	if err != nil {
		t.Fatalf("the second request on the connection got no answer: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("second answer %d", resp.StatusCode)
	}
}

// A handler that asserts http.Flusher on its writer and a handler that reads
// the body after its answer began both work on HTTP/1.1.
func TestAHandlerKeepsItsFlusherAndItsLateRead(t *testing.T) {
	socket := serveRealm(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
			t.Error(err)
		}
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		n, _ := io.Copy(io.Discard, r.Body)
		io.WriteString(w, strconv.FormatInt(n, 10))
	}))
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(2 * time.Second))
	io.WriteString(conn, "POST / HTTP/1.1\r\nHost: sealab\r\nContent-Length: 10\r\n\r\n01234")
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: "POST"})
	if err != nil {
		t.Fatalf("no head: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	io.WriteString(conn, "56789")
	if body, _ := io.ReadAll(resp.Body); string(body) != "10" {
		t.Fatalf("the handler read %q bytes of the body after its answer began, want 10", body)
	}
}
