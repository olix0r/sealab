package linker

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// callsRealm serves the demo realm over a boundListener whose bound of open
// calls is maxCalls. Its service answers a request for /Hold when the test
// sends on release, and any other at once; it tells arrived of each request
// for /Hold.
func callsRealm(t *testing.T, maxCalls int) (socket string, bound *boundListener, log *syncBuffer, arrived, release chan struct{}) {
	t.Helper()
	arrived, release = make(chan struct{}, 16), make(chan struct{}, 16)
	upstream := serveUnix(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/Hold") {
			arrived <- struct{}{}
			<-release
		}
		io.WriteString(w, "done")
	}))
	socket, bound, log = boundRealmWith(t, upstream, 256, stillTimeout, func(l *boundListener) { l.maxCalls = maxCalls })
	return socket, bound, log, arrived, release
}

func wantCallsRefused(t *testing.T, s *h2stream) {
	t.Helper()
	var e service.Error
	if s.status != http.StatusServiceUnavailable || json.Unmarshal(s.body.Bytes(), &e) != nil || e.Code != service.Unavailable {
		t.Fatalf("a call above the bound: %d %q, want 503 unavailable", s.status, s.body.String())
	}
	if want := "this realm's socket has 2 open calls, its bound; end one"; e.Message != want {
		t.Fatalf("the refusal says %q, want %q", e.Message, want)
	}
	if ct := s.header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type %q", ct)
	}
}

func refusedLines(log *syncBuffer) (n int, bound int) {
	for raw := range strings.SplitSeq(log.String(), "\n") {
		var l struct {
			Msg   string
			Realm string
			Bound int
		}
		if json.Unmarshal([]byte(raw), &l) == nil && l.Msg == "calls refused" {
			n++
			bound = l.Bound
		}
	}
	return n, bound
}

func TestTheCallsOfASocketAreBoundedOnAllItsHTTP2Connections(t *testing.T) {
	socket, _, log, arrived, release := callsRealm(t, 2)
	a, b := dialH2(t, socket, true), dialH2(t, socket, true)
	hold := "/" + readService + "/Hold"
	first, _ := a.open(h2req("GET", hold), true)
	second, _ := b.open(h2req("GET", hold), true)
	<-arrived
	<-arrived
	over1, _ := a.open(h2req("GET", hold), true)
	over2, _ := b.open(h2req("GET", hold), true)
	for _, c := range []struct {
		c  *h2conn
		id uint32
	}{{a, over1}, {b, over2}} {
		s := c.c.wait(c.id, 2*time.Second)
		wantCallsRefused(t, &s)
	}
	if n, bound := refusedLines(log); n != 1 || bound != 2 {
		t.Fatalf("%d lines \"calls refused\" with bound %d, want one with bound 2; log %s", n, bound, log.String())
	}
	// A call that ends leaves a place. The service ends either held call.
	release <- struct{}{}
	var s h2stream
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		id, _ := a.open(h2req("GET", "/"+readService+"/List"), true)
		if s = a.wait(id, 2*time.Second); s.status == 200 {
			break
		}
	}
	if s.status != 200 || s.body.String() != "done" {
		t.Fatalf("a call after one ended: %d %q", s.status, s.body.String())
	}
	release <- struct{}{}
	for _, c := range []struct {
		c  *h2conn
		id uint32
	}{{a, first}, {b, second}} {
		if s := c.c.wait(c.id, 2*time.Second); s.status != 200 {
			t.Fatalf("a held call: %d", s.status)
		}
	}
}

func TestTheCallsOfASocketAreBoundedOnHTTP1(t *testing.T) {
	socket, _, _, arrived, release := callsRealm(t, 2)
	hold := "/" + readService + "/Hold"
	for range 2 {
		c := dialKept(t, socket)
		io.WriteString(c, "GET "+hold+" HTTP/1.1\r\nHost: sealab\r\n\r\n")
		<-arrived
	}
	c := dialKept(t, socket)
	resp, body := c.call(t, hold)
	if resp.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "has 2 open calls") {
		t.Fatalf("a call above the bound: %d %q", resp.StatusCode, body)
	}
	release <- struct{}{}
	release <- struct{}{}
}

func TestADefaultBoundListenerBoundsTheCallsTo256(t *testing.T) {
	l := newBoundListener(nil, 1, stillTimeout, "demo", nil)
	if l.maxCalls != 256 || maxCalls != 256 {
		t.Fatalf("the bound on calls is %d", l.maxCalls)
	}
}
