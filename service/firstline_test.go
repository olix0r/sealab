package service

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// One socket takes both forms, by the first word of a connection. With a first
// line, the caller, the service and the trace come from the line, and a header
// that says who called means nothing. With none, the request passes as it is. A
// connection with a line ends when it stands still.
func TestOneSocketTakesAFirstLineAndARelayedCall(t *testing.T) {
	socket := filepath.Join(shortDir(t), "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, lined := ConnectionOf(r.Context())
		io.WriteString(w, strings.Join([]string{r.URL.Path, r.Header.Get(ScopeHeader), r.Header.Get(TraceHeader), map[bool]string{true: "line", false: "relay"}[lined]}, " "))
		if state := r.Header.Get(TraceStateHeader); state != "" {
			io.WriteString(w, " "+state)
		}
	})}
	go srv.Serve(ReadFirstLine(srv, 300*time.Millisecond, nil)(ln))
	t.Cleanup(func() { srv.Close() })

	const (
		linked = "00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01"
		own    = "00-cccccccccccccccccccccccccccccccc-dddddddddddddddd-01"
		line   = "sealab-call 1 /ab/cd model - " + linked + "\n"
	)
	// send writes text on a new connection, and returns the body of the
	// answer with the connection.
	send := func(text string) (string, net.Conn, *bufio.Reader) {
		t.Helper()
		conn, err := net.Dial("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		io.WriteString(conn, text)
		r := bufio.NewReader(conn)
		resp, err := http.ReadResponse(r, nil)
		if err != nil {
			return "no answer", conn, r
		}
		body, _ := io.ReadAll(resp.Body)
		return string(body), conn, r
	}
	get := func(path string, headers ...string) string {
		return "GET " + path + " HTTP/1.1\r\nHost: x\r\n" + strings.Join(append(headers, ""), "\r\n") + "\r\n"
	}
	forged := ScopeHeader + ": /forged"

	got, conn, r := send(line + get("/Messages", forged))
	if want := "/model/Messages /ab/cd " + linked + " line"; got != want {
		t.Errorf("a call with a line reads %q, want %q", got, want)
	}
	if got, _, _ := send(line + get("/Messages", TraceHeader+": "+own)); got != "/model/Messages /ab/cd "+own+" line" {
		t.Errorf("a call with a line and a trace of its own reads %q", got)
	}
	// A state with no trace of the client's own belongs to no trace.
	if got, _, _ := send(line + get("/Messages", TraceStateHeader+": v=client")); got != "/model/Messages /ab/cd "+linked+" line" {
		t.Errorf("a call with a state and no trace reads %q", got)
	}
	if got, _, _ := send(line + get("/Messages", TraceHeader+": "+own, TraceStateHeader+": v=client")); got != "/model/Messages /ab/cd "+own+" line v=client" {
		t.Errorf("a call with a trace and its state reads %q", got)
	}
	if got, _, _ := send(get("/model/Messages", ScopeHeader+": /ef")); got != "/model/Messages /ef  relay" {
		t.Errorf("a relayed call reads %q", got)
	}
	if got, _, _ := send("sealab-call 2 x\n" + get("/Messages")); got != "400 Bad Request" {
		t.Errorf("a line of another version is answered %q", got)
	}
	if _, err := r.ReadByte(); err != io.EOF {
		t.Errorf("the connection that stands still on %v reads %v, want its end", conn.LocalAddr(), err)
	}
}

// A connection with a line on which bytes move stays, however long its call
// takes.
func TestAConnectionThatMovesOutlivesTheStillBound(t *testing.T) {
	const still = 500 * time.Millisecond
	socket := filepath.Join(shortDir(t), "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for range 10 {
			io.WriteString(w, ".")
			http.NewResponseController(w).Flush()
			time.Sleep(still / 5)
		}
	})}
	go srv.Serve(ReadFirstLine(srv, still, nil)(ln))
	t.Cleanup(func() { srv.Close() })
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(10 * time.Second))
	io.WriteString(conn, "sealab-call 1 /ab model - 00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01\nGET / HTTP/1.1\r\nHost: x\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	if body, err := io.ReadAll(resp.Body); err != nil || string(body) != ".........." {
		t.Errorf("the answer is %q, %v, want each of its 10 parts", body, err)
	}
}
