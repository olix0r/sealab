package servicetest

import (
	"bufio"
	"io"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// withStream is good() with an endpoint in another format. Its handler reads
// the whole body, says the caller's scope, waits for next when next is not
// nil, and then echoes the body's lines, flushing each part.
func withStream(next chan struct{}) service.Service {
	s := good()
	s.Endpoints = append(s.Endpoints, service.Endpoint{
		Name:        "Lines",
		Description: "Echoes lines of text. It carries plain text, in no format of sealab's.",
		Call: service.Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			scope, err := service.Scope(r.Context())
			if err != nil {
				service.WriteError(w, err)
				return
			}
			var lines []string
			sc := bufio.NewScanner(r.Body)
			for sc.Scan() {
				lines = append(lines, sc.Text())
			}
			io.WriteString(w, scope.String()+"\n")
			http.NewResponseController(w).Flush()
			if next != nil {
				<-next
			}
			for _, l := range lines {
				io.WriteString(w, l+"\n")
				http.NewResponseController(w).Flush()
			}
		})),
	})
	return s
}

func TestCheckPassesAnEndpointWithoutSchemas(t *testing.T) {
	if errs := check(t, withStream(nil)); len(errs) != 0 {
		t.Fatalf("failures %q", errs)
	}
	d := Check(t, service.Handler(withStream(nil)), "test.Good")
	if e := d.Endpoints[1]; e.Name != "Lines" || e.InputSchema != nil || e.OutputSchema != nil || e.Examples != nil {
		t.Fatalf("the endpoint without schemas reads as %+v", e)
	}
}

func TestCheckRefusesAnEndpointWithoutSchemasOrProse(t *testing.T) {
	s := withStream(nil)
	s.Endpoints[1].Description = " "
	if errs := check(t, s); !strings.Contains(strings.Join(errs, "\n"), "no prose") {
		t.Fatalf("failures %q, want one that says \"no prose\"", errs)
	}
}

// Listen and Post call a stream endpoint over a socket, as the Linker does,
// with a body that the client sends as it goes, and the answer arrives part by
// part.
func TestPostStreamsABodyAndAnAnswer(t *testing.T) {
	next := make(chan struct{})
	socket := Listen(t, service.Handler(withStream(next)))
	pr, pw := io.Pipe()
	go func() {
		io.WriteString(pw, "one\n")
		io.WriteString(pw, "two\n")
		pw.Close()
	}()
	resp := Post(t, socket, "/ab", "/test.Good/Lines", pr)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status %d", resp.StatusCode)
	}
	br := bufio.NewReader(resp.Body)
	if line, err := br.ReadString('\n'); err != nil || line != "/ab\n" {
		t.Fatalf("the first part is %q %v, want the scope", line, err)
	}
	close(next)
	if rest, _ := io.ReadAll(br); string(rest) != "one\ntwo\n" {
		t.Fatalf("the rest is %q", rest)
	}
}
