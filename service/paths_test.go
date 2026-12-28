package service

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const handedLine = "sealab-call 1 /ab graph - 00-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa-bbbbbbbbbbbbbbbb-01\n"

// serveHanded serves srv with a first line, and returns its socket.
func serveHanded(t *testing.T, srv *http.Server, still time.Duration) string {
	t.Helper()
	socket := filepath.Join(shortDir(t), "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ReadFirstLine(srv, still, nil)(ln))
	t.Cleanup(func() { srv.Close() })
	return socket
}

// handedDial writes text on a new connection to socket.
func handedDial(t *testing.T, socket, text string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, text); err != nil {
		t.Fatal(err)
	}
	return conn, bufio.NewReader(conn)
}

// testdata/paths.json is the one list of the paths that the Linker's relay
// passes and refuses, each as a task writes it on a handed connection: the
// tests of the relay and of sealab.py read it too. The Linker reads no path of
// a handed connection, so the library refuses each that the relay refuses.
func TestAHandedConnectionTakesThePathsThatTheRelayTakes(t *testing.T) {
	data, err := os.ReadFile("testdata/paths.json")
	if err != nil {
		t.Fatal(err)
	}
	var paths []struct {
		Path   string
		Passes bool
	}
	if err := json.Unmarshal(data, &paths); err != nil {
		t.Fatal(err)
	}
	ok := Stream(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	srv := &http.Server{Handler: Handler(Service{Name: "graph", Endpoints: []Endpoint{
		{Name: "Who", Call: ok}, {Name: "Rest", Call: ok, TakesRest: true},
	}})}
	socket := serveHanded(t, srv, time.Minute)
	for _, c := range paths {
		_, r := handedDial(t, socket, handedLine+"POST "+c.Path+" HTTP/1.1\r\nHost: x\r\nContent-Length: 2\r\n\r\n{}")
		resp, err := http.ReadResponse(r, nil)
		if err != nil {
			t.Errorf("%q: %v", c.Path, err)
			continue
		}
		resp.Body.Close()
		refused := resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusNotFound
		if c.Passes && resp.StatusCode != http.StatusOK || !c.Passes && !refused {
			t.Errorf("%q answers %d, and passes is %t", c.Path, resp.StatusCode, c.Passes)
		}
	}
}

// A handler of its own sees no target that is no path below the line's prefix,
// and Go's server answers no "OPTIONS *" before it.
func TestAHandedConnectionTakesATargetThatIsAPath(t *testing.T) {
	srv := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	socket := serveHanded(t, srv, time.Minute)
	for _, first := range []string{"OPTIONS *", "CONNECT x:1", "GET http://x"} {
		_, r := handedDial(t, socket, handedLine+first+" HTTP/1.1\r\nHost: x\r\n\r\n")
		resp, err := http.ReadResponse(r, nil)
		if err != nil {
			t.Errorf("%s: %v", first, err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s answers %d, want 404", first, resp.StatusCode)
		}
	}
}

// A connection with no call in progress ends after idleBound, and not after the
// bound of a call that stands still.
func TestAHandedConnectionWithNoCallEnds(t *testing.T) {
	defer func(d time.Duration) { idleBound = d }(idleBound)
	idleBound = 300 * time.Millisecond
	// The program's own longer bounds do not stand.
	srv := &http.Server{ReadHeaderTimeout: time.Minute, Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	socket := serveHanded(t, srv, time.Minute)
	request := "GET / HTTP/1.1\r\nHost: x\r\n\r\n"
	for _, c := range []struct{ what, text string }{
		{"no request", handedLine},
		{"a part of a head", handedLine + "GET / HTTP/1.1\r\n"},
		{"a wait for the next request", handedLine + request},
	} {
		_, r := handedDial(t, socket, c.text)
		if c.text == handedLine+request {
			resp, err := http.ReadResponse(r, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
		}
		if _, err := io.ReadAll(r); err != nil {
			t.Errorf("%s: the connection does not end: %v", c.what, err)
		}
	}
}

// A shorter bound of the program's own stands.
func TestAHandedConnectionKeepsAShorterBoundOfItsProgram(t *testing.T) {
	srv := &http.Server{ReadHeaderTimeout: 200 * time.Millisecond, IdleTimeout: 200 * time.Millisecond,
		Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}
	socket := serveHanded(t, srv, time.Minute)
	_, r := handedDial(t, socket, handedLine)
	if _, err := io.ReadAll(r); err != nil {
		t.Errorf("a connection with no request does not end: %v", err)
	}
	_, r = handedDial(t, socket, handedLine+"GET / HTTP/1.1\r\nHost: x\r\n\r\n")
	resp, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if _, err := io.ReadAll(r); err != nil {
		t.Errorf("a wait for the next request does not end: %v", err)
	}
}

// A call in which no byte passes ends after the still bound, and a call that
// stands longer than idleBound does not.
func TestAHandedCallThatStandsStillEnds(t *testing.T) {
	defer func(d time.Duration) { idleBound = d }(idleBound)
	idleBound = 100 * time.Millisecond
	ended := make(chan time.Duration, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
		ended <- time.Since(start)
	})}
	socket := serveHanded(t, srv, 500*time.Millisecond)
	handedDial(t, socket, handedLine+"GET / HTTP/1.1\r\nHost: x\r\n\r\n")
	if d := <-ended; d < 300*time.Millisecond || d > 3*time.Second {
		t.Errorf("the call ends after %v, want the still bound of 500ms", d)
	}
}
