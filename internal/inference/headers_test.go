package inference_test

import (
	"context"
	"flag"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

// runCommand runs the command of an engine's service in front of upstream. It
// returns the path of the service's socket. The service stops at the end of the
// test.
func runCommand(t *testing.T, name, key, upstream string, p inference.Provider) string {
	t.Helper()
	dir := shortDir(t)
	keyFile, sock := filepath.Join(dir, "key"), filepath.Join(dir, "s.sock")
	if err := os.WriteFile(keyFile, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := inference.Command{Name: "sealab-svc-test", Flags: func(*flag.FlagSet) func() (inference.Provider, []any, error) {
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
	t.Cleanup(func() {
		// Run has caught the signal since before it made the socket.
		if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatal("the service does not stop")
		}
	})
	return sock
}

// clientOf returns a client of sock.
func clientOf(sock string) *http.Client {
	return &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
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

// An engine's service states its count in the trailer Sealab-Facts, and the
// Linker reads it there. So the service says no first_line, and it reads no
// line before a request.
func TestAnEnginesServiceTakesACallWithHeadersAndStatesItsCountByTheTrailer(t *testing.T) {
	const jwt = "eyJhbGciOiJub25lIn0.eyJpYXQiOjE3MDAwMDAwMDAsImV4cCI6NDEwMDAwMDAwMH0.eA"
	for name, c := range map[string]struct {
		provider      inference.Provider
		key, endpoint string
		query         string
		contentType   string
		answer        string
		want          map[string]string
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
			svc := "main." + name
			sock := runCommand(t, svc, c.key, standIn.URL, c.provider)
			client := clientOf(sock)
			if status, description, _ := request(t, client, http.MethodGet, "/"+svc); status != 200 || strings.Contains(description, "first_line") {
				t.Errorf("the description is %d %s, want one with no first_line", status, description)
			}
			status, body, trailer := request(t, client, http.MethodPost, "/"+svc+"/"+c.endpoint+c.query)
			if status != 200 || body != c.answer || !maps.Equal(facts(t, trailer), c.want) {
				t.Errorf("the answer is %d %q with the facts %v, want %v", status, body, facts(t, trailer), c.want)
			}
			// The line is all that goes out, so that the answer cannot be lost
			// to a write that the service no longer reads.
			conn, err := net.Dial("unix", sock)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			io.WriteString(conn, "sealab-call 1 /ab/cd "+svc+" - 00-"+strings.Repeat("a", 32)+"-"+strings.Repeat("b", 16)+"-01\n")
			answer, err := io.ReadAll(conn)
			if err != nil || !strings.HasPrefix(string(answer), "HTTP/1.1 400 ") {
				t.Errorf("a connection that begins with a first line gets %q, %v, want 400", answer, err)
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
