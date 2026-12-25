package proxy

import (
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// The Linker gives the caller of a call its facts in a trailer. The proxy gives
// its harness none, on the address of a kind and on that of OTLP, over HTTP/1.1
// and HTTP/2.
func TestTheHarnessGetsNoFacts(t *testing.T) {
	rl := &realm{answer: func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, "{}")
		w.(http.Flusher).Flush()
		w.Header().Set(http.TrailerPrefix+service.FactsTrailer, "gen_ai.usage.output_tokens=42")
	}}
	socket := servicetest.Listen(t, rl)
	k, ok := Lookup("anthropic")
	if !ok {
		t.Fatal("the table has no kind anthropic")
	}
	for what, c := range map[string]struct {
		h    http.Handler
		path string
	}{
		"a kind": {k.Handle(socket, k.DefaultService, NewNotes()), "/v1/messages"},
		"OTLP":   {otlpHandler(socket, "telemetry"), "/v1/traces"},
	} {
		address := filepath.Join(shortDir(t), "a.sock")
		ln, err := net.Listen("unix", address)
		if err != nil {
			t.Fatal(err)
		}
		srv := linker.NewServer(c.h, nil)
		go srv.Serve(ln)
		t.Cleanup(func() { srv.Close() })
		p := new(http.Protocols)
		p.SetUnencryptedHTTP2(true)
		h2 := dialing("unix", address)
		h2.Transport.(*http.Transport).Protocols = p
		for proto, client := range map[string]*http.Client{"HTTP/1.1": dialing("unix", address), "HTTP/2.0": h2} {
			resp, err := client.Post("http://localhost"+c.path, "application/json", strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || string(body) != "{}" || resp.Proto != proto {
				t.Errorf("%s, %s: the answer is %s %d %q, %v", what, proto, resp.Proto, resp.StatusCode, body, err)
			}
			if len(resp.Trailer) != 0 {
				t.Errorf("%s, %s: the harness gets the trailer %v", what, proto, resp.Trailer)
			}
		}
	}
}
