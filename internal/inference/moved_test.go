package inference_test

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/inference/anthropic"
	"tangled.org/olix0r.net/sealab/internal/inference/antigravity"
	"tangled.org/olix0r.net/sealab/internal/inference/jev"
	"tangled.org/olix0r.net/sealab/internal/inference/openai"
	"tangled.org/olix0r.net/sealab/internal/inference/tinker"
	"tangled.org/olix0r.net/sealab/service"
)

// unixServer serves h on a unix socket of its own, and returns the path.
func unixServer(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	path := filepath.Join(shortDir(t), "r.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return path
}

// shortDir makes a directory of mode 0700 whose path fits in the address of a
// unix socket.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "mv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// runCommand runs the command of an engine's service in front of upstream, in a
// realm whose socket is realm. It returns the path of the service's socket, and
// a stop, after which every span has gone.
func runCommand(t *testing.T, name, key, upstream, realm string, p inference.Provider) (string, func()) {
	t.Helper()
	dir := shortDir(t)
	keyFile, sock := filepath.Join(dir, "key"), filepath.Join(dir, "s.sock")
	if err := os.WriteFile(keyFile, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := inference.Command{Name: "sealab-svc-test", SpanSocket: realm, Flags: func(*flag.FlagSet) func() (inference.Provider, []any, error) {
		return func() (inference.Provider, []any, error) { return p, nil, nil }
	}}
	var stderr strings.Builder
	done := make(chan int, 1)
	go func() {
		done <- c.Run([]string{"--name", name, "--socket", sock, "--key", keyFile, "--insecure-upstream", upstream}, io.Discard, &stderr)
	}()
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		select {
		case code := <-done:
			t.Fatalf("the service ended with %d: %s", code, stderr.String())
		default:
		}
		if time.Now().After(end) {
			t.Fatal("the service does not serve")
		}
	}
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		// Run has caught the signal since before it made the socket.
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatal("the service does not stop")
		}
	}
	t.Cleanup(stop)
	return sock, stop
}

var handedTrace = service.TraceParent{TraceID: strings.Repeat("a", 32), SpanID: strings.Repeat("b", 16), Flags: "01"}

// clientAfter returns a client of sock whose connections begin with first.
func clientAfter(sock, first string) *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
			if err == nil {
				_, err = io.WriteString(c, first)
			}
			return c, err
		},
	}}
}

// request makes one request of the caller /ab/cd, and returns the status, the
// body and the trailer.
func request(t *testing.T, c *http.Client, method, path string) (int, string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, "http://x"+path, strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(service.ScopeHeader, "/ab/cd")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b), resp.Trailer
}

// facts returns the facts of a trailer by their keys.
func facts(t *testing.T, trailer http.Header) map[string]string {
	t.Helper()
	read, err := service.ReadFacts(trailer)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range read {
		got[f.Key] = f.Value
	}
	return got
}

// spanFacts returns the attributes of the one span of an export, each as its
// text.
func spanFacts(t *testing.T, export string) map[string]string {
	t.Helper()
	var e struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []struct {
					Attributes []struct {
						Key   string
						Value struct{ StringValue, IntValue string }
					}
				}
			}
		}
	}
	if err := json.Unmarshal([]byte(export), &e); err != nil || len(e.ResourceSpans) != 1 ||
		len(e.ResourceSpans[0].ScopeSpans) != 1 || len(e.ResourceSpans[0].ScopeSpans[0].Spans) != 1 {
		t.Fatalf("the export is not one span: %v: %s", err, export)
	}
	got := map[string]string{}
	for _, a := range e.ResourceSpans[0].ScopeSpans[0].Spans[0].Attributes {
		got[a.Key] = a.Value.StringValue + a.Value.IntValue
	}
	return got
}

// Usage makes its row of a call from the facts: from the trailer of a relayed
// call, and from the span of a handed one. So the two hold the same facts, for
// each engine of the services that inference.Command runs. The span of a handed
// call also states the status of the answer and the bytes of both bodies, which
// the Linker does not read.
func TestAHandedCallOfEachEngineGivesTheRowOfARelayedCall(t *testing.T) {
	const jwt = "eyJhbGciOiJub25lIn0.eyJpYXQiOjE3MDAwMDAwMDAsImV4cCI6NDEwMDAwMDAwMH0.eA"
	for name, c := range map[string]struct {
		provider      inference.Provider
		key, endpoint string
		query         string
		contentType   string
		answer        string
		want          map[string]string
		// A service that states no count moves in each realm.
		movesWithoutTelemetry bool
	}{
		"anthropic": {
			provider: anthropicProvider(t), key: "sk-ant-api03-made-up", endpoint: anthropic.EndpointName, contentType: "text/event-stream",
			answer: "event: message_start\n" + `data: {"type":"message_start","message":{"model":"claude-test","usage":{"input_tokens":20,"cache_read_input_tokens":4,"cache_creation_input_tokens":2,"output_tokens":1}}}` + "\n\n" +
				"event: message_delta\n" + `data: {"type":"message_delta","delta":{},"usage":{"output_tokens":9}}` + "\n\n",
			want: map[string]string{"gen_ai.response.model": "claude-test", "gen_ai.usage.input_tokens": "26", "gen_ai.usage.cache_read.input_tokens": "4", "gen_ai.usage.cache_write.input_tokens": "2", "gen_ai.usage.output_tokens": "9"},
		},
		"openai": {
			provider: openaiProvider(t), key: "sk-made-up", endpoint: openai.EndpointName,
			answer: `{"model":"gpt-test","usage":{"input_tokens":30,"input_tokens_details":{"cached_tokens":8},"output_tokens":5}}`,
			want:   map[string]string{"gen_ai.response.model": "gpt-test", "gen_ai.usage.input_tokens": "30", "gen_ai.usage.cache_read.input_tokens": "8", "gen_ai.usage.output_tokens": "5"},
		},
		"antigravity": {
			provider: antigravity.Provider(nil), key: `{"auth_method":"consumer","token":{"access_token":"made-up","expiry":"2099-01-01T00:00:00Z"}}`,
			endpoint: antigravity.StreamGenerateContent, query: "?alt=sse", contentType: "text/event-stream",
			answer: `data: {"response":{"modelVersion":"gemini-test","usageMetadata":{"promptTokenCount":40,"cachedContentTokenCount":10,"candidatesTokenCount":6,"thoughtsTokenCount":3}}}` + "\n\n",
			want:   map[string]string{"gen_ai.response.model": "gemini-test", "gen_ai.usage.input_tokens": "40", "gen_ai.usage.cache_read.input_tokens": "10", "gen_ai.usage.output_tokens": "9"},
		},
		"jev": {
			provider: jev.Provider(), key: "made-up", endpoint: jev.EndpointName,
			answer: `{"model":"jev-test","usage":{"input_tokens":12,"output_tokens":3}}`,
			want:   map[string]string{"gen_ai.response.model": "jev-test", "gen_ai.usage.input_tokens": "12", "gen_ai.usage.output_tokens": "3"},
		},
		"tinker": {
			provider: tinker.Provider(nil), key: "tml-made-up", endpoint: tinker.Asample,
			answer: `{"model":"m","usage":{"input_tokens":1,"output_tokens":1}}`, want: map[string]string{},
			movesWithoutTelemetry: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			standIn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				if strings.HasSuffix(r.URL.Path, "/auth/token") {
					io.WriteString(w, `{"jwt":"`+jwt+`"}`)
					return
				}
				if c.contentType != "" {
					w.Header().Set("Content-Type", c.contentType)
				}
				io.WriteString(w, c.answer)
			}))
			defer standIn.Close()
			for _, holds := range []bool{true, false} {
				exports := make(chan string, 4)
				realm := unixServer(t, func(w http.ResponseWriter, r *http.Request) {
					if !holds {
						w.WriteHeader(http.StatusNotFound)
					} else if r.Method == http.MethodPost {
						b, _ := io.ReadAll(r.Body)
						exports <- string(b)
					}
				})
				svc := "main." + name
				sock, stop := runCommand(t, svc, c.key, standIn.URL, realm, c.provider)
				relayed := clientAfter(sock, "")
				moves := holds || c.movesWithoutTelemetry
				_, description, _ := request(t, relayed, http.MethodGet, "/"+svc)
				if got := strings.Contains(description, `"first_line":1`); got != moves {
					t.Errorf("the realm holds telemetry: %v: the service says first_line: %v, want %v: %s", holds, got, moves, description)
				}
				if !holds {
					stop()
					continue
				}
				status, body, trailer := request(t, relayed, http.MethodPost, "/"+svc+"/"+c.endpoint+c.query)
				if status != 200 || body != c.answer || !maps.Equal(facts(t, trailer), c.want) {
					t.Errorf("by the relay the answer is %d %q with the facts %v, want %v", status, body, facts(t, trailer), c.want)
				}
				caller, err := service.ParseRealmPath("/ab/cd")
				if err != nil {
					t.Fatal(err)
				}
				lined := clientAfter(sock, service.Connection{Caller: caller, Service: svc, Trace: handedTrace}.Line())
				status, body, trailer = request(t, lined, http.MethodPost, "/"+c.endpoint+c.query)
				if status != 200 || body != c.answer || !maps.Equal(facts(t, trailer), c.want) {
					t.Errorf("by the handed connection the answer is %d %q with the facts %v, want %v", status, body, facts(t, trailer), c.want)
				}
				stop()
				if len(exports) != 1 {
					t.Fatalf("%d exports came, want one for the handed call and none for the relayed one", len(exports))
				}
				want := maps.Clone(c.want)
				want["http.response.status_code"] = "200"
				want["http.request.body.size"] = "2"
				want["http.response.body.size"] = strconv.Itoa(len(c.answer))
				if got := spanFacts(t, <-exports); !maps.Equal(got, want) {
					t.Errorf("the span has the attributes %v, want %v", got, want)
				}
			}
		})
	}
}

func anthropicProvider(t *testing.T) inference.Provider {
	t.Helper()
	p, err := anthropic.Provider(anthropic.KindAuto)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func openaiProvider(t *testing.T) inference.Provider {
	t.Helper()
	p, err := openai.Provider(openai.KindAuto, nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
