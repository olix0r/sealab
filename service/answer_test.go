package service_test

import (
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
