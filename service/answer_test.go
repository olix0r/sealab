package service_test

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// A caller that reads nothing of an answer that Handler states itself holds the
// call for the bound of the write and no longer: of a description, of a refusal
// of Admit, and of an error. An error can be above what HTTP/2 buffers.
func TestAnAnswerOfHandlerThatNobodyReadsEnds(t *testing.T) {
	var released atomic.Int32
	admit := func(context.Context) (func(), error) { return func() { released.Add(1) }, nil }
	fails := service.Typed(func(context.Context, struct{}) (struct{}, error) {
		return struct{}{}, service.Errorf(service.Internal, "%s", strings.Repeat("x", 8<<10))
	})
	handler := service.Handler(service.Service{Name: "messages", Description: "d", Endpoints: []service.Endpoint{
		{Name: "Refused", Description: "d", Call: fails, Admit: func(context.Context) (func(), error) {
			return nil, service.Errorf(service.Unavailable, "full")
		}},
		{Name: "Fails", Description: "d", Call: fails, Admit: admit},
		{Name: "Bounded", Description: "d", Call: fails, Admit: admit, IOTimeout: 300 * time.Millisecond},
	}})
	for _, c := range []struct {
		name, method, path string
		// answer is the bound of an endpoint that states none.
		answer   time.Duration
		releases int32
	}{
		{"a description", "GET", "/", 300 * time.Millisecond, 0},
		{"a refusal of Admit", "POST", "/Refused", 300 * time.Millisecond, 0},
		{"an error", "POST", "/Fails", 300 * time.Millisecond, 1},
		{"an error of an endpoint with IOTimeout", "POST", "/Bounded", time.Hour, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Cleanup(service.SetAnswerTimeout(c.answer))
			released.Store(0)
			socket, _ := serveConnect(t, handler)
			conn := servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages"})
			protocols := new(http.Protocols)
			protocols.SetUnencryptedHTTP2(true)
			client := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
				Protocols:   protocols,
				HTTP2:       &http.HTTP2Config{MaxReceiveBufferPerStream: 1},
				DialContext: func(context.Context, string, string) (net.Conn, error) { return conn, nil },
			}}
			req, _ := http.NewRequest(c.method, "http://sealab"+c.path, nil)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			time.Sleep(time.Second)
			if got := released.Load(); got != c.releases {
				t.Errorf("%d calls gave their place back, want %d", got, c.releases)
			}
			if b, err := io.ReadAll(resp.Body); err == nil {
				t.Errorf("the answer of %d bytes still waited for its reader", len(b))
			}
		})
	}
}

// Over HTTP/1.1, net/http reads what is left of a body before it writes the
// head of an answer. A body that stalls keeps neither the answer from its
// caller nor the call its place.
func TestACallWhoseBodyStallsOverHTTP1IsAnswered(t *testing.T) {
	var released atomic.Int32
	admit := func(context.Context) (func(), error) { return func() { released.Add(1) }, nil }
	refuse := func(context.Context) (func(), error) { return nil, service.Errorf(service.Unavailable, "full") }
	call := service.Typed(func(context.Context, struct{}) (struct{}, error) { return struct{}{}, nil })
	handler := service.Handler(service.Service{Name: "messages", Description: "d", Endpoints: []service.Endpoint{
		{Name: "Reads", Description: "d", Call: call, Admit: admit, IOTimeout: 300 * time.Millisecond},
		{Name: "Refused", Description: "d", Call: call, Admit: refuse},
		{Name: "Bounded", Description: "d", Call: call, Admit: refuse, IOTimeout: 300 * time.Millisecond},
		{Name: "Moves", Description: "d", Call: service.Stream(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusFound)
		}))},
	}})
	for _, c := range []struct {
		name, method, path string
		// answer is the bound of an endpoint that states none.
		answer   time.Duration
		status   int
		releases int32
	}{
		{"a body that the call reads", "POST", "/Reads", time.Hour, 400, 1},
		{"a refusal of Admit", "POST", "/Refused", 300 * time.Millisecond, 503, 0},
		{"a refusal of an endpoint with IOTimeout", "POST", "/Bounded", time.Hour, 503, 0},
		{"a path of no endpoint", "POST", "/Nothing", 300 * time.Millisecond, 404, 0},
		{"a call with another method", "PUT", "/Reads", 300 * time.Millisecond, 400, 0},
		{"a description", "GET", "/", 300 * time.Millisecond, 200, 0},
		{"a description with another method", "POST", "/", 300 * time.Millisecond, 400, 0},
		{"a status that no service sends", "POST", "/Moves", 300 * time.Millisecond, 500, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Cleanup(service.SetAnswerTimeout(c.answer))
			released.Store(0)
			socket, _ := serveConnect(t, handler)
			conn := servicetest.Delivered(t, socket, servicetest.Delivery{Caller: "/a", Name: "messages"})
			t.Cleanup(func() { conn.Close() })
			// One byte of the 20 that the head states.
			if _, err := io.WriteString(conn, c.method+" "+c.path+" HTTP/1.1\r\nHost: sealab\r\nContent-Length: 20\r\n\r\n{"); err != nil {
				t.Fatal(err)
			}
			conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				t.Fatalf("no answer: %v", err)
			}
			defer resp.Body.Close()
			if _, err := io.ReadAll(resp.Body); err != nil || resp.StatusCode != c.status {
				t.Errorf("the answer is %d, %v, want %d", resp.StatusCode, err, c.status)
			}
			for end := time.Now().Add(5 * time.Second); released.Load() != c.releases; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatalf("%d calls gave their place back, want %d", released.Load(), c.releases)
				}
			}
		})
	}
}
