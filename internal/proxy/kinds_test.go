package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode"

	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// proxyKind serves the kind name in front of rl, as Run serves it, with a free
// port for a kind of tcp: a test of the handler needs no fixed port. It
// returns a client of the address, and the network and the address. notes is
// the handler's, and a nil notes is a new one.
func proxyKind(t *testing.T, rl *realm, name string, still time.Duration, notes *Notes) (client *http.Client, network, address string) {
	t.Helper()
	k, ok := Lookup(name)
	if !ok {
		t.Fatalf("the table has no kind %s", name)
	}
	if k.Network == "tcp" {
		k.Address = "127.0.0.1:0"
	}
	if notes == nil {
		notes = NewNotes()
	}
	ln, err := k.Listen(shortDir(t), k.DefaultService)
	if err != nil {
		t.Fatal(err)
	}
	srv := serve(ln, k, k.Handle(servicetest.Listen(t, rl), k.DefaultService, notes), still)
	t.Cleanup(func() { srv.Close() })
	network, address = ln.Addr().Network(), ln.Addr().String()
	return dialing(network, address), network, address
}

// dialing is an HTTP client of the address.
func dialing(network, address string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		},
	}}
}

// readOpenAI reads an error in OpenAI's form: the object with the one member
// error, which has exactly message, type, param and code, and param is null.
func readOpenAI(t *testing.T, body []byte) (typ, code, message string) {
	t.Helper()
	var top map[string]json.RawMessage
	var e map[string]any
	if err := json.Unmarshal(body, &top); err != nil || len(top) != 1 || top["error"] == nil {
		t.Fatalf("not an error of OpenAI's form: %q", body)
	}
	if err := json.Unmarshal(top["error"], &e); err != nil || len(e) != 4 {
		t.Fatalf("not an error of OpenAI's form: %q", body)
	}
	if p, ok := e["param"]; !ok || p != nil {
		t.Errorf("param is %v (set %v), want null: %q", p, ok, body)
	}
	typ, _ = e["type"].(string)
	code, _ = e["code"].(string)
	message, _ = e["message"].(string)
	return typ, code, message
}

func readAnthropic(t *testing.T, body []byte) (typ, code, message string) {
	t.Helper()
	typ, message = anthropicErrorOf(t, body)
	return typ, "", message
}

// kindCase is what a test knows of one kind, written out and not taken from
// the table, so that a wrong entry fails.
type kindCase struct {
	name string
	// call is the path of the provider's call, and target is the path of
	// the realm's name and endpoint that it becomes.
	call, target string
	// read reads an error of the provider's form. Anthropic's has no code.
	read func(*testing.T, []byte) (typ, code, message string)
	// types is the type of the error for a status of sealab's own, and
	// notFound is the type of the proxy's own 404.
	types    map[int]string
	notFound string
	// code says that the form carries sealab's code.
	code bool
}

var kindCases = []kindCase{
	{"anthropic", "/v1/messages", "/anthropic/Messages", readAnthropic,
		map[int]string{404: "not_found_error", 503: "api_error", 403: "permission_error", 500: "api_error", 502: "api_error", 409: "api_error"}, "not_found_error", false},
	{"openai", "/v1/responses", "/openai/Responses", readOpenAI,
		map[int]string{404: "invalid_request_error", 503: "server_error", 403: "permission_error", 401: "authentication_error", 429: "rate_limit_error", 500: "server_error", 502: "server_error", 409: "invalid_request_error"}, "invalid_request_error", true},
	{"antigravity", "/v1internal:loadCodeAssist", "/antigravity/LoadCodeAssist", readGoogle,
		map[int]string{404: "NOT_FOUND", 503: "UNAVAILABLE", 403: "PERMISSION_DENIED", 401: "UNAUTHENTICATED", 429: "RESOURCE_EXHAUSTED", 500: "INTERNAL", 502: "UNAVAILABLE", 409: "ABORTED"}, "NOT_FOUND", false},
	{"tinker", "/api/v1/client/config", "/tinker/ClientConfig", readTinker,
		map[int]string{404: "", 503: "", 403: "", 401: "", 429: "", 500: "", 502: "", 409: ""}, "", false},
}

// readTinker reads an error in the form of the Tinker service's own failures:
// the object with the one member detail. It has no type and no code.
func readTinker(t *testing.T, body []byte) (typ, code, message string) {
	t.Helper()
	var e map[string]string
	if err := json.Unmarshal(body, &e); err != nil || len(e) != 1 {
		t.Fatalf("not an error of the Tinker service's form: %q", body)
	}
	return "", "", e["detail"]
}

// readGoogle reads an error in Google's form: the object with the one member
// error, which has exactly code, message and status, and the code is the HTTP
// status of the answer. It returns the status of the error as the type.
func readGoogle(t *testing.T, body []byte) (typ, code, message string) {
	t.Helper()
	var top map[string]json.RawMessage
	var e map[string]any
	if err := json.Unmarshal(body, &top); err != nil || len(top) != 1 || top["error"] == nil {
		t.Fatalf("not an error of Google's form: %q", body)
	}
	if err := json.Unmarshal(top["error"], &e); err != nil || len(e) != 3 {
		t.Fatalf("not an error of Google's form: %q", body)
	}
	if _, ok := e["code"].(float64); !ok {
		t.Errorf("code is %v, want a number: %q", e["code"], body)
	}
	typ, _ = e["status"].(string)
	message, _ = e["message"].(string)
	return typ, "", message
}

func TestTheTableHoldsTheKindOpenAI(t *testing.T) {
	k, ok := Lookup("openai")
	if !ok {
		t.Fatal("the table has no kind openai")
	}
	if k.Protocol != "openai.com/responses/v1" || !slices.Equal(k.Calls, []Call{{Path: "/v1/responses", Endpoint: "Responses"}}) || k.DefaultService != "openai" ||
		k.ServiceVar() != "SEALAB_PROXY_OPENAI_SERVICE" || k.Network != "tcp" || k.Address != "127.0.0.1:11811" ||
		k.Warmup != "" {
		t.Errorf("the kind: %+v", k)
	}
}

func TestEachKindMapsItsCallToTheCallOfItsName(t *testing.T) {
	for _, c := range kindCases {
		t.Run(c.name, func(t *testing.T) {
			rl := &realm{answer: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: one\n\n")
			}}
			client, _, _ := proxyKind(t, rl, c.name, linker.StillTimeout, nil)
			body := []byte(`{"model":"m","stream":true}`)
			req, _ := http.NewRequest(http.MethodPost, "http://localhost"+c.call+"?a=1&b=2", bytes.NewReader(body))
			req.Header.Set("Sealab-Realm", "/forged")
			req.Header.Set("Authorization", "Bearer "+placeholder)
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			answer, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK || string(answer) != "data: one\n\n" || resp.Header.Get("Content-Type") != "text/event-stream" {
				t.Errorf("the client got %d %q", resp.StatusCode, answer)
			}
			seen := rl.seen()
			if len(seen) != 1 || seen[0].method != http.MethodPost || seen[0].uri != c.target+"?a=1&b=2" {
				t.Fatalf("the realm saw %+v", seen)
			}
			if seen[0].sum != sha256.Sum256(body) || seen[0].header.Get("Sealab-Realm") != "" || seen[0].header.Get("Authorization") != "Bearer "+placeholder {
				t.Errorf("the body or the headers changed: %+v", seen[0])
			}
		})
	}
}

func TestEachKindAnswersEveryOtherRequestItselfAndSendsNothingToTheSocket(t *testing.T) {
	for _, c := range kindCases {
		t.Run(c.name, func(t *testing.T) {
			rl := &realm{}
			client, _, _ := proxyKind(t, rl, c.name, linker.StillTimeout, nil)
			other := map[string]string{"anthropic": "/v1/responses", "openai": "/v1/messages", "antigravity": "/v1/messages", "tinker": "/v1/messages"}[c.name]
			for _, r := range []struct{ method, path string }{
				{http.MethodGet, "/v1/models"},
				{http.MethodGet, c.call},
				{http.MethodPost, c.call + "/count"},
				{http.MethodPost, c.call + "/"},
				{http.MethodPost, other},
				// The second route of a model server, which no harness calls.
				{http.MethodPost, "/v1/decide"},
				{http.MethodGet, "/"},
				{http.MethodPost, "/sealab.runner.Read/List"},
				{http.MethodPost, c.target},
				{http.MethodPost, c.call + "/../../sealab.runner.Read/List"},
				{http.MethodPost, "/v1/%72esponses"},
				{http.MethodGet, "/api/hello"},
				{http.MethodHead, "/api/%68ello"},
				{http.MethodHead, "/api/hello?x=1"},
			} {
				if r.method == http.MethodPost && r.path == c.call {
					continue
				}
				resp, err := client.Do(mustRequest(r.method, "http://localhost"+r.path))
				if err != nil {
					t.Fatal(err)
				}
				body, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusNotFound {
					t.Errorf("%s %s: %d", r.method, r.path, resp.StatusCode)
					continue
				}
				if r.method != http.MethodHead {
					typ, code, message := c.read(t, body)
					if typ != c.notFound || (c.code && code != "not_found") || !strings.Contains(message, "POST "+c.call) {
						t.Errorf("%s %s: %q", r.method, r.path, body)
					}
				}
			}
			// The warm-up is the kind anthropic's alone.
			resp, err := client.Do(mustRequest(http.MethodHead, "http://localhost/api/hello"))
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if want := map[string]int{"anthropic": 200, "openai": 404, "antigravity": 404, "tinker": 404}[c.name]; resp.StatusCode != want {
				t.Errorf("HEAD /api/hello: %d, want %d", resp.StatusCode, want)
			}
			if n := len(rl.seen()); n != 0 {
				t.Errorf("the realm socket got %d requests", n)
			}
		})
	}
}

func mustRequest(method, url string) *http.Request {
	req, _ := http.NewRequest(method, url, strings.NewReader("{}"))
	return req
}

func TestEachKindGivesAnErrorOfSealabsOwnInItsForm(t *testing.T) {
	for _, c := range kindCases {
		for status, wantType := range c.types {
			code := map[int]string{404: "not_found", 503: "unavailable", 403: "permission_denied", 401: "unauthenticated", 429: "resource_exhausted", 500: "internal", 502: "bad_gateway", 409: "aborted"}[status]
			t.Run(fmt.Sprintf("%s %d", c.name, status), func(t *testing.T) {
				rl := &realm{answer: func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					fmt.Fprintf(w, `{"code":%q,"message":"the reason"}`+"\n", code)
				}}
				notes := NewNotes()
				client, _, _ := proxyKind(t, rl, c.name, linker.StillTimeout, notes)
				resp, err := client.Post("http://localhost"+c.call+"?beta=true", "application/json", strings.NewReader("{}"))
				if err != nil {
					t.Fatal(err)
				}
				answer, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				typ, gotCode, message := c.read(t, answer)
				if resp.StatusCode != status || typ != wantType || resp.Header.Get("Content-Type") != "application/json" {
					t.Errorf("the client got %d %q", resp.StatusCode, answer)
				}
				if c.code && gotCode != code {
					t.Errorf("code %q, want %q", gotCode, code)
				}
				for _, want := range []string{"sealab: ", code, "the reason", strings.TrimPrefix(c.target, "/")} {
					if !strings.Contains(message, want) {
						t.Errorf("the message %q lacks %q", message, want)
					}
				}
				if status == 404 && !strings.Contains(message, "sealab realm bind REALM --bind "+c.name+"=SOURCE") {
					t.Errorf("the message %q says no bind", message)
				}
				if lines := notes.Lines(); len(lines) != 1 || !strings.Contains(lines[0], code) {
					t.Errorf("notes %q", lines)
				}
			})
		}
	}
}

func TestAnErrorThatIsNotSealabsPassesUnchangedOnEachKind(t *testing.T) {
	long := `{"code":"x","message":"` + strings.Repeat("y", 8<<10) + `"}`
	for _, k := range kindCases {
		for _, c := range []struct {
			status      int
			contentType string
			body        string
		}{
			{http.StatusBadRequest, "application/json", `{"error":{"message":"bad","type":"invalid_request_error","param":null,"code":"bad"}}`},
			{http.StatusBadRequest, "application/json", `{"type":"error","error":{"type":"invalid_request_error","message":"bad"}}`},
			{http.StatusNotFound, "application/json", `{"code":"not_found","message":"x","more":1}`},
			{http.StatusInternalServerError, "application/json", long},
			{http.StatusNotFound, "text/plain", `{"code":"not_found","message":"x"}`},
		} {
			rl := &realm{answer: func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", c.contentType)
				w.WriteHeader(c.status)
				io.WriteString(w, c.body)
			}}
			notes := NewNotes()
			client, _, _ := proxyKind(t, rl, k.name, linker.StillTimeout, notes)
			resp, err := client.Post("http://localhost"+k.call, "application/json", strings.NewReader("{}"))
			if err != nil {
				t.Fatal(err)
			}
			answer, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != c.status || string(answer) != c.body || resp.Header.Get("Content-Type") != c.contentType {
				t.Errorf("%s %d %s: the client got %d %.80q", k.name, c.status, c.contentType, resp.StatusCode, answer)
			}
			if lines := notes.Lines(); len(lines) != 0 {
				t.Errorf("%s: notes %q", k.name, lines)
			}
		}
	}
}

func TestAConnectionAboveTheBoundGetsTheRefusalInTheKindsForm(t *testing.T) {
	for _, c := range kindCases {
		t.Run(c.name, func(t *testing.T) {
			_, network, address := proxyKind(t, &realm{}, c.name, linker.StillTimeout, nil)
			k, _ := Lookup(c.name)
			bound := k.bound()
			get := "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"
			for i := range bound {
				conn, err := net.Dial(network, address)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				if got := rawCall(t, conn, bufio.NewReader(conn), get); !strings.HasPrefix(got, "404") {
					t.Fatalf("connection %d: %s", i, got)
				}
			}
			conn, err := net.Dial(network, address)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			conn.SetDeadline(time.Now().Add(5 * time.Second))
			io.WriteString(conn, get)
			resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: "GET"})
			if err != nil {
				t.Fatalf("connection %d: %v", bound+1, err)
			}
			body, _ := io.ReadAll(resp.Body)
			typ, code, message := c.read(t, body)
			if resp.StatusCode != http.StatusServiceUnavailable || typ != c.types[503] || (c.code && code != "unavailable") ||
				!strings.Contains(message, "the proxy's address "+address+fmt.Sprintf(" has %d open connections", bound)) || strings.Contains(message, "realm's socket") || resp.Header.Get("Content-Type") != "application/json" {
				t.Errorf("connection %d: %d %s", bound+1, resp.StatusCode, body)
			}
		})
	}
}

// ownKinds is the table with an address of the test's own for each kind of
// tcp, so that no test binds the port of the real one and none fails when a
// program holds that port.
func ownKinds(t *testing.T) []Kind {
	t.Helper()
	kinds := slices.Clone(Kinds)
	for i, k := range kinds {
		if k.Network != "tcp" {
			continue
		}
		kinds[i].Address = freeAddress(t)
	}
	return kinds
}

// ownKind is the kind of that name, with an address of the test's own.
func ownKind(t *testing.T, name string) Kind {
	t.Helper()
	for _, k := range ownKinds(t) {
		if k.Name == name {
			return k
		}
	}
	t.Fatalf("the table has no kind %s", name)
	return Kind{}
}

// kindRealm holds the name of the kind with the kind's protocol.
func kindRealm(k Kind) *realm {
	return kindsRealm(map[string]string{k.Name: k.DefaultService}, k.Name)
}

// kindsRealm holds the name that names gives for each of the kinds that only
// names, each with its kind's protocol. A kind that names omits gets its
// default name.
func kindsRealm(names map[string]string, only ...string) *realm {
	rl := &realm{protocols: map[string]string{}}
	for _, k := range Kinds {
		if len(only) > 0 && !slices.Contains(only, k.Name) {
			continue
		}
		name := k.DefaultService
		if n, ok := names[k.Name]; ok {
			name = n
		}
		rl.services = append(rl.services, name)
		rl.protocols[name] = k.Protocol
	}
	return rl
}

// allRealm holds the default names of every kind.
func allRealm() *realm { return kindsRealm(nil) }

// addressOf is a client of the kind's address as Run serves it below dir.
func addressOf(k Kind, dir string) *http.Client {
	return dialing(k.Network, addressIn(k, dir))
}

// addressIn is the address of the kind below dir.
func addressIn(k Kind, dir string) string {
	if k.Network == "unix" {
		return filepath.Join(dir, k.Address)
	}
	return k.Address
}

// occupy makes the kind's address held by a program that is no proxy: a file
// at the path of a unix address, and a listener that never answers at a port.
func occupy(t *testing.T, k Kind, dir string) {
	t.Helper()
	if k.Network == "unix" {
		os.MkdirAll(dir, 0o700)
		os.WriteFile(filepath.Join(dir, k.Address), nil, 0o600)
		return
	}
	hold(t, k, dir, func(c net.Conn) { <-time.After(time.Minute) })
}

// hold makes a program that holds the kind's address below dir, and calls f for
// each connection that it accepts. f ends when the test ends, or sooner.
func hold(t *testing.T, k Kind, dir string, f func(net.Conn)) {
	t.Helper()
	if k.Network == "unix" {
		os.MkdirAll(dir, 0o700)
	}
	ln, err := net.Listen(k.Network, addressIn(k, dir))
	if err != nil {
		t.Fatalf("the test needs the address %s: %v", k.Address, err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { close(done); ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				go func() { <-done; c.Close() }()
				f(c)
			}()
		}
	}()
}

// answerWith is a holder that reads the request and sends the answer.
func answerWith(answer string) func(net.Conn) {
	return func(c net.Conn) {
		http.ReadRequest(bufio.NewReader(c))
		io.WriteString(c, answer)
	}
}

// markOf is the text by which a proxy is known, written out and not taken
// from the code: it says the kind, the name and the call.
func markOf(kind, name, call string) string {
	return "sealab-proxy serves the kind " + kind + " for the name " + name + ": POST " + call
}

// callsOf is the text of the calls in the mark: the paths of the kind's calls,
// in order and separated by ", ".
func callsOf(k Kind) string {
	var paths []string
	for _, c := range k.Calls {
		paths = append(paths, c.Path)
	}
	return strings.Join(paths, ", ")
}

func notFound(body string) string {
	return fmt.Sprintf("HTTP/1.1 404 Not Found\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(body), body)
}

// An address answers as a proxy only with the mark in its 404, for the same
// kind and the same name. Listen leaves such an address to its holder, and
// fails for any other.
func TestAnAddressIsServedOnlyByAHolderWithTheMarkOfTheSameKindAndName(t *testing.T) {
	for _, k := range Kinds {
		other := Kinds[(slices.IndexFunc(Kinds, func(o Kind) bool { return o.Name == k.Name })+1)%len(Kinds)]
		for _, c := range []struct {
			name   string
			answer string
			served bool
		}{
			{"the mark", notFound(`{"message":"` + markOf(k.Name, k.DefaultService, callsOf(k)) + ` and nothing else"}`), true},
			{"no mark", notFound(`{"message":"not found"}`), false},
			{"the mark with the status 200", strings.Replace(notFound(`{"message":"`+markOf(k.Name, k.DefaultService, callsOf(k))+`"}`), "404 Not Found", "200 OK", 1), false},
			{"the mark of another kind", notFound(`{"message":"` + markOf(other.Name, k.DefaultService, callsOf(other)) + `"}`), false},
			{"the mark of another name", notFound(`{"message":"` + markOf(k.Name, "oai2", callsOf(k)) + `"}`), false},
			{"the mark after a body above the bound", notFound(strings.Repeat("x", 2*maxSealabError) + markOf(k.Name, k.DefaultService, callsOf(k))), false},
			{"the mark in a body that does not end", "HTTP/1.1 404 Not Found\r\nContent-Length: 100000\r\n\r\n" + markOf(k.Name, k.DefaultService, callsOf(k)), false},
		} {
			t.Run(k.Name+" "+c.name, func(t *testing.T) {
				mine := ownKind(t, k.Name)
				dir := shortDir(t)
				hold(t, mine, dir, answerWith(c.answer))
				started := time.Now()
				ln, err := mine.Listen(dir, k.DefaultService)
				if ln != nil {
					ln.Close()
				}
				if got := errors.Is(err, ErrServed); got != c.served || (!c.served && err == nil) {
					t.Errorf("Listen: %v, want served %v", err, c.served)
				}
				if d := time.Since(started); d > 3*time.Second {
					t.Errorf("Listen took %v", d)
				}
			})
		}
	}
}

// The read of the answer is bounded as a whole, in time and in bytes: a
// holder that never ends its head, or sends it without limit, is not a proxy.
func TestAHolderThatSendsAHeadWithoutEndIsAFailedListenWithinTheBound(t *testing.T) {
	for _, k := range Kinds {
		for name, f := range map[string]func(net.Conn){
			"a head that stops": func(c net.Conn) {
				http.ReadRequest(bufio.NewReader(c))
				io.WriteString(c, "HTTP/1.1 404 Not Found\r\nX-A: b\r\n")
				<-time.After(time.Minute)
			},
			"a head with no limit": func(c net.Conn) {
				http.ReadRequest(bufio.NewReader(c))
				io.WriteString(c, "HTTP/1.1 404 Not Found\r\n")
				for {
					if _, err := io.WriteString(c, "X-A: "+strings.Repeat("b", 1000)+"\r\n"); err != nil {
						return
					}
				}
			},
		} {
			t.Run(k.Name+" "+name, func(t *testing.T) {
				mine := ownKind(t, k.Name)
				dir := shortDir(t)
				hold(t, mine, dir, f)
				started := time.Now()
				ln, err := mine.Listen(dir, k.DefaultService)
				if ln != nil {
					ln.Close()
				}
				if err == nil || errors.Is(err, ErrServed) {
					t.Errorf("Listen: %v", err)
				}
				if d := time.Since(started); d > 3*time.Second {
					t.Errorf("Listen took %v", d)
				}
			})
		}
	}
}

// A kind that another proxy of the container serves is left as it is, and a
// stale socket is not: the first proxy's address answers after the second
// proxy ended. It holds for the default name and for another one.
func TestASecondProxyOfTheSameNameLeavesTheAddressOfTheFirstForEachKind(t *testing.T) {
	for _, k := range Kinds {
		for _, name := range []string{k.DefaultService, "oai2"} {
			t.Run(k.Name+" "+name, func(t *testing.T) {
				rl := kindRealm(k)
				rl.services = append(rl.services, "oai2")
				rl.protocols["oai2"] = k.Protocol
				sock := servicetest.Listen(t, rl)
				first := newRun(t, sock, holdScript)
				first.c.Environ = append(first.c.Environ, k.ServiceVar()+"="+name)
				status, err := first.during(t, func() {
					second := newRun(t, sock, `: > "$DIR/ran"; exit 5`)
					second.c.Dir, second.c.kinds = first.c.Dir, first.c.kinds
					second.c.Environ = append(second.c.Environ, k.ServiceVar()+"="+name)
					if status, err := second.runBounded(t); err != nil || status != 5 || !second.ran() || second.errput() != "" {
						t.Errorf("the second proxy: status %d, %v, ran %v, stderr %q", status, err, second.ran(), second.errput())
					}
					resp, err := addressOf(first.kind(k.Name), first.c.Dir).Post("http://localhost"+k.Calls[0].Path, "application/json", strings.NewReader("{}"))
					if err != nil {
						t.Errorf("the address of the first proxy: %v", err)
						return
					}
					resp.Body.Close()
					if resp.StatusCode != http.StatusOK {
						t.Errorf("the address of the first proxy answers %d", resp.StatusCode)
					}
				})
				if err != nil || status != 3 {
					t.Fatalf("the first proxy: status %d, %v", status, err)
				}
			})
		}
	}
}

// A second proxy that chooses another name of the realm than the first proxy
// serves must not send its calls to the first one's service: its listen fails.
// The failure is an error for a required kind, one line that names the
// holder's name, and a line on stderr for a kind that nobody required.
func TestASecondProxyOfAnotherNameIsAFailedListenForEachKind(t *testing.T) {
	for _, k := range Kinds {
		for _, c := range []struct {
			name string
			// firstName and secondName are the values of the variable of the
			// first and the second proxy: "" sets none.
			firstName, secondName string
			require               bool
			// holder is the name that the first proxy serves.
			holder string
		}{
			{"the variable of the second", "", "oai2", false, k.DefaultService},
			{"--require, with the default name", "oai2", "", true, "oai2"},
			{"not required", "oai2", "", false, "oai2"},
		} {
			t.Run(k.Name+" "+c.name, func(t *testing.T) {
				rl := kindRealm(k)
				rl.services = append(rl.services, "oai2")
				rl.protocols["oai2"] = k.Protocol
				sock := servicetest.Listen(t, rl)
				first := newRun(t, sock, holdScript)
				if c.firstName != "" {
					first.c.Environ = append(first.c.Environ, k.ServiceVar()+"="+c.firstName)
				}
				status, err := first.during(t, func() {
					second := newRun(t, sock, `: > "$DIR/ran"; exit 4`)
					second.c.Dir, second.c.kinds = first.c.Dir, first.c.kinds
					if c.secondName != "" {
						second.c.Environ = append(second.c.Environ, k.ServiceVar()+"="+c.secondName)
					}
					if c.require {
						second.c.Require = []string{k.Name}
					}
					status, err := second.runBounded(t)
					want := "for the name " + c.holder
					if c.require || c.secondName != "" {
						if err == nil || status != 1 || second.ran() || strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), want) {
							t.Errorf("status %d, %v, ran %v, want a line with %q", status, err, second.ran(), want)
						}
						return
					}
					e := second.errput()
					if err != nil || status != 4 || !second.ran() || strings.Count(e, "\n") != 1 || !strings.Contains(e, "not served") || !strings.Contains(e, want) {
						t.Errorf("status %d, %v, ran %v, stderr %q, want a line with %q", status, err, second.ran(), e, want)
					}
				})
				if err != nil || status != 3 {
					t.Fatalf("the first proxy: status %d, %v", status, err)
				}
				if n := len(rl.seen()); n != 0 {
					t.Errorf("the realm saw %d calls", n)
				}
			})
		}
	}
}

// The rule of the selection holds for the listen: a kind that nobody required
// costs the command nothing. A program that is no proxy holds the address.
func TestAFailedListenIsAnErrorOnlyForARequiredKind(t *testing.T) {
	for _, k := range Kinds {
		sock := servicetest.Listen(t, kindRealm(k))
		for _, c := range []struct {
			name    string
			require bool
			env     string
		}{
			{"not required", false, ""},
			{"required", true, ""},
			{"variable", false, k.ServiceVar() + "=" + k.DefaultService},
		} {
			t.Run(k.Name+" "+c.name, func(t *testing.T) {
				r := newRun(t, sock, `: > "$DIR/ran"; exit 4`)
				occupy(t, r.kind(k.Name), r.c.Dir)
				if c.require {
					r.c.Require = []string{k.Name}
				}
				if c.env != "" {
					r.c.Environ = append(r.c.Environ, c.env)
				}
				status, err := r.runBounded(t)
				if c.require || c.env != "" {
					if err == nil || status != 1 || r.ran() || strings.Contains(err.Error(), "\n") {
						t.Errorf("status %d, %v, ran %v", status, err, r.ran())
					}
					return
				}
				e := r.errput()
				if err != nil || status != 4 || !r.ran() || strings.Count(e, "\n") != 1 || !strings.Contains(e, k.Name) || !strings.Contains(e, "not served") {
					t.Errorf("status %d, %v, ran %v, stderr %q", status, err, r.ran(), e)
				}
			})
		}
	}
}

// A holder that answers as a web server, and not as a proxy, holds the
// address of each kind: the listen fails, and the error names the address.
func TestAnAddressThatAnotherProgramAnswersIsAFailedListenForEachKind(t *testing.T) {
	for _, k := range Kinds {
		t.Run(k.Name, func(t *testing.T) {
			r := newRun(t, servicetest.Listen(t, kindRealm(k)), `: > "$DIR/ran"`)
			mine := r.kind(k.Name)
			hold(t, mine, r.c.Dir, answerWith(notFound("hello")))
			r.c.Require = []string{k.Name}
			if status, err := r.runBounded(t); err == nil || status != 1 || r.ran() || !strings.Contains(err.Error(), mine.Address) {
				t.Errorf("status %d, %v, ran %v", status, err, r.ran())
			}
		})
	}
}

// Each kind is in the table, and a realm that holds every name gets every
// address, each with its own call.
func TestARealmThatHoldsEveryNameGetsEveryAddress(t *testing.T) {
	rl := allRealm()
	r := newRun(t, servicetest.Listen(t, rl), holdScript)
	status, err := r.during(t, func() {
		for _, k := range r.c.kinds {
			resp, err := addressOf(k, r.c.Dir).Post("http://localhost"+k.Calls[0].Path, "application/json", strings.NewReader("{}"))
			if err != nil {
				t.Errorf("%s: %v", k.Name, err)
				continue
			}
			resp.Body.Close()
		}
	})
	if err != nil || status != 3 {
		t.Fatalf("status %d, %v", status, err)
	}
	var got []string
	for _, s := range rl.seen() {
		got = append(got, s.uri)
	}
	slices.Sort(got)
	if want := []string{"/anthropic/Messages", "/antigravity/LoadCodeAssist", "/openai/Responses", "/tinker/ClientConfig"}; !slices.Equal(got, want) {
		t.Errorf("the realm saw %q, want %q", got, want)
	}
	o := r.kind("openai")
	if _, err := net.Dial(o.Network, o.Address); err == nil {
		t.Errorf("the port of openai answers after the end")
	}
}

// Each kind serves the name that its own variable gives, when two variables
// give two names that are no default: no kind takes the name of the other.
func TestTwoVariablesThatGiveNamesThatAreNoDefaultAreEachServed(t *testing.T) {
	names := map[string]string{"anthropic": "alta", "openai": "alto", "antigravity": "alti", "tinker": "tinke"}
	rl := kindsRealm(names)
	r := newRun(t, servicetest.Listen(t, rl), holdScript)
	for _, k := range Kinds {
		r.c.Environ = append(r.c.Environ, k.ServiceVar()+"="+names[k.Name])
	}
	status, err := r.during(t, func() {
		for _, k := range r.c.kinds {
			resp, err := addressOf(k, r.c.Dir).Post("http://localhost"+k.Calls[0].Path, "application/json", strings.NewReader("{}"))
			if err != nil {
				t.Errorf("%s: %v", k.Name, err)
				continue
			}
			resp.Body.Close()
		}
	})
	if err != nil || status != 3 {
		t.Fatalf("status %d, %v", status, err)
	}
	var got []string
	for _, s := range rl.seen() {
		got = append(got, s.uri)
	}
	slices.Sort(got)
	if want := []string{"/alta/Messages", "/alti/LoadCodeAssist", "/alto/Responses", "/tinke/ClientConfig"}; !slices.Equal(got, want) {
		t.Errorf("the realm saw %q, want %q", got, want)
	}
}

// A required kind that fails its listen ends the run, and the kind that was
// listening before it stops: no address of it answers after Run returns.
func TestARequiredKindThatFailsItsListenClosesTheListenerOfTheKindBefore(t *testing.T) {
	r := newRun(t, servicetest.Listen(t, allRealm()), holdScript)
	r.c.Require = []string{"anthropic", "openai"}
	occupy(t, r.kind("openai"), r.c.Dir)
	status, err := r.runBounded(t)
	if err == nil || status != 1 || r.ran() {
		t.Fatalf("status %d, %v, ran %v", status, err, r.ran())
	}
	if conn, err := net.Dial("unix", filepath.Join(r.c.Dir, "anthropic.sock")); err == nil {
		conn.Close()
		t.Errorf("the address of anthropic answers after Run failed")
	}
}

// A start that fails for one kind, which nobody required, leaves the other
// kind served.
func TestAFailedStartOfOneKindLeavesTheOtherServed(t *testing.T) {
	for _, c := range []struct{ failed, served string }{{"openai", "anthropic"}, {"anthropic", "openai"}} {
		t.Run(c.failed+" fails", func(t *testing.T) {
			r := newRun(t, servicetest.Listen(t, allRealm()), holdScript)
			served := r.kind(c.served)
			occupy(t, r.kind(c.failed), r.c.Dir)
			status, err := r.during(t, func() {
				resp, err := addressOf(served, r.c.Dir).Post("http://localhost"+served.Calls[0].Path, "application/json", strings.NewReader("{}"))
				if err != nil {
					t.Errorf("%s is not served: %v", c.served, err)
					return
				}
				resp.Body.Close()
			})
			if err != nil || status != 3 {
				t.Fatalf("status %d, %v", status, err)
			}
			if e := r.errput(); strings.Count(e, "\n") != 1 || !strings.Contains(e, "the kind "+c.failed+" is not served") {
				t.Errorf("stderr %q", e)
			}
		})
	}
}

// Two --require flags hold: each kind that is named and not served ends the
// run, and the line names that kind.
func TestTwoRequiredKindsAreEachRequired(t *testing.T) {
	a, _ := Lookup("anthropic")
	o, _ := Lookup("openai")
	for _, c := range []struct {
		name  string
		realm *realm
		names string
	}{
		{"openai absent", kindRealm(a), "openai"},
		{"anthropic absent", kindRealm(o), "anthropic"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRun(t, servicetest.Listen(t, c.realm), holdScript)
			r.c.Require = []string{"anthropic", "openai"}
			status, err := r.runBounded(t)
			if err == nil || status != 1 || !strings.Contains(err.Error(), "holds no name "+c.names) || r.ran() {
				t.Errorf("status %d, %v, ran %v", status, err, r.ran())
			}
		})
	}
	both := allRealm()
	r := newRun(t, servicetest.Listen(t, both), `: > "$DIR/ran"`)
	r.c.Require = []string{"anthropic", "openai"}
	if status, err := r.runBounded(t); err != nil || status != 0 || !r.ran() {
		t.Errorf("both held: status %d, %v, ran %v", status, err, r.ran())
	}
}

// The notes of the kinds stay apart: the same code from two kinds is two
// lines, each with its own service.
func TestTheNotesOfTheKindsStayApart(t *testing.T) {
	notes := NewNotes()
	rl := &realm{answer: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"code":"not_found","message":"not found"}`+"\n")
	}}
	for _, c := range kindCases {
		client, _, _ := proxyKind(t, rl, c.name, linker.StillTimeout, notes)
		resp, err := client.Post("http://localhost"+c.call, "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	lines := notes.Lines()
	if len(lines) != len(kindCases) {
		t.Fatalf("notes %q", lines)
	}
	for i, c := range kindCases {
		if !strings.Contains(lines[i], strings.TrimPrefix(c.target, "/")) {
			t.Errorf("notes %q, want the line %d to name %s", lines, i, c.target)
		}
	}
}

// A message of a server's error reaches the client, the notes and a terminal
// with no control character.
func TestTheProxyPrintsNoControlCharacterOfAnError(t *testing.T) {
	const body = `{"code":"unavailable\u001b]0;x\u0007","message":"no \u001b[2Jpath \u009b31m"}`
	rl := &realm{answer: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, body)
	}}
	notes := NewNotes()
	client, _, _ := proxyKind(t, rl, kindCases[0].name, linker.StillTimeout, notes)
	resp, err := client.Post("http://localhost"+kindCases[0].call, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	answer, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	_, _, message := kindCases[0].read(t, answer)
	_, judged := Kind{Protocol: "x.example/y/v1"}.judge(realmHolds{Entries: []entry{{Service: "/x", Error: &struct {
		Message string `json:"message"`
	}{"down \u001b[2J"}}}}, "/x")
	for what, text := range map[string]string{"the client's error": message, "the note": strings.Join(notes.Lines(), ""), "the refusal of a kind": judged.Error()} {
		if strings.ContainsFunc(text, unicode.IsControl) || !strings.Contains(text, "?[2J") {
			t.Errorf("%s is %q", what, text)
		}
	}
}
