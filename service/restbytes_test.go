package service_test

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// Rest gives the bytes of the request line, which the Linker writes as the
// caller sent them: Go's EscapedPath would write "%" in some of them.
func TestHandlerGivesARestWithItsBytes(t *testing.T) {
	s := httptest.NewServer(service.Handler(service.Service{Name: "graph", Endpoints: []service.Endpoint{
		{Name: "Raw", Call: service.Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, service.Rest(r.Context()))
		})), TakesRest: true},
		{Name: "None", Call: service.Stream(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))},
	}}))
	defer s.Close()
	post := func(target string) (int, string) {
		conn, err := net.Dial("tcp", s.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		io.WriteString(conn, "POST "+target+" HTTP/1.1\r\nHost: sealab\r\n"+service.ScopeHeader+": /\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, strings.TrimSpace(string(body))
	}
	for _, rest := range []string{"100", "0123456789abcdef", "1/é|{}\\^`\"<>/\u00a0\u00c5"} {
		if code, got := post("/graph/Raw/" + rest); code != 200 || got != rest {
			t.Errorf("POST %q: %d %q", rest, code, got)
		}
		if code, _ := post("/graph/None/" + rest); code != 404 {
			t.Errorf("POST /graph/None/%q: %d, want 404", rest, code)
		}
	}
}
