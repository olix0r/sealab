package tinker

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/inference/inferencetest"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// testKey is made up. No test reads a real credential.
const testKey = "tml-test-not-a-key"

// start is the time of the fake clock.
var start = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

// jwtOf makes a JWT of the provider's form, which no one signs.
func jwtOf(sub string, iat, exp time.Time) string {
	enc := base64.RawURLEncoding.EncodeToString
	p, _ := json.Marshal(map[string]any{"sub": sub, "iat": iat.Unix(), "exp": exp.Unix()})
	return enc([]byte(`{"alg":"none"}`)) + "." + enc(p) + "." + enc([]byte("x"))
}

type seen struct {
	method, uri string
	header      http.Header
	body        []byte
}

// provider is a stand-in of Tinker. It answers auth/token with a JWT of
// the life of life, numbered by the count of its calls, and every other call by
// handle, which defaults to 200 and {}. A call that carries the JWT in reject
// gets 401 invalid_token.
type provider struct {
	mu        sync.Mutex
	calls     []seen
	tokens    int
	life      time.Duration
	reject    string
	tokenS    int    // when not zero, the status of auth/token
	tokenBody string // when not empty, the body of auth/token with a status of 2xx
	handle    func(w http.ResponseWriter, r *http.Request)
	log       slog.Handler // when not nil, the service's log
}

func (p *provider) paths() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, c := range p.calls {
		out = append(out, c.method+" "+c.uri)
	}
	return out
}

func (p *provider) last() seen {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[len(p.calls)-1]
}

// clock is a clock that a test moves.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type instance struct {
	keyFile string
	h       http.Handler
	p       *provider
	clock   *clock
}

func startService(t *testing.T, p *provider) *instance {
	t.Helper()
	if p.life == 0 {
		p.life = time.Hour
	}
	clk := &clock{t: start}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.calls = append(p.calls, seen{r.Method, r.RequestURI, r.Header.Clone(), b})
		p.mu.Unlock()
		if r.URL.Path == Base+"auth/token" {
			if p.tokenS != 0 && p.tokenS < 300 {
				w.WriteHeader(p.tokenS)
				p.mu.Lock()
				p.tokens++
				n := p.tokens
				p.mu.Unlock()
				if p.tokenBody != "" {
					io.WriteString(w, p.tokenBody)
				} else {
					fmt.Fprintf(w, `{"jwt":%q}`, jwtOf(fmt.Sprint("real", n), clk.now(), clk.now().Add(p.life)))
				}
				return
			}
			if p.tokenS != 0 {
				w.Header().Set("Retry-After", "9")
				w.Header().Set("Set-Cookie", "a=b")
				w.WriteHeader(p.tokenS)
				io.WriteString(w, `{"error":"no"}`)
				return
			}
			p.mu.Lock()
			p.tokens++
			n := p.tokens
			p.mu.Unlock()
			fmt.Fprintf(w, `{"jwt":%q}`, jwtOf(fmt.Sprint("real", n), clk.now(), clk.now().Add(p.life)))
			return
		}
		p.mu.Lock()
		reject := p.reject
		p.mu.Unlock()
		if reject != "" && r.Header.Get("X-API-Key") == reject {
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			w.WriteHeader(401)
			return
		}
		if p.handle != nil {
			p.handle(w, r)
			return
		}
		io.WriteString(w, "{}")
	}))
	t.Cleanup(srv.Close)
	dir, err := os.MkdirTemp(t.TempDir(), "key")
	if err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "main.key")
	if err := os.WriteFile(key, []byte(testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var lh slog.Handler = slog.DiscardHandler
	if p.log != nil {
		lh = p.log
	}
	s, err := inference.New(inference.Config{Name: "main.tinker", KeyFile: key, Provider: Provider(clk.now), Upstream: srv.URL, Log: slog.New(lh)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return &instance{keyFile: key, h: service.Handler(s.Services()...), p: p, clock: clk}
}

func (in *instance) call(endpoint, query string, body []byte, header http.Header) *httptest.ResponseRecorder {
	r := servicetest.NewRequest("/ab/cd", "POST", "/main.tinker/"+endpoint+query, "")
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	for k, v := range header {
		r.Header[k] = v
	}
	w := httptest.NewRecorder()
	in.h.ServeHTTP(w, r)
	return w
}

func TestEachCallReachesItsPathWithItsMethod(t *testing.T) {
	want := map[string]string{
		ClientConfig: "POST client/config", ClientDynamicConfig: "POST client/dynamic_config", CreateSession: "POST create_session",
		SessionHeartbeat: "POST session_heartbeat", Telemetry: "POST telemetry", CreateModel: "POST create_model",
		LoadWeights: "POST load_weights", ForwardBackward: "POST forward_backward", OptimStep: "POST optim_step",
		SaveWeights: "POST save_weights", SaveWeightsForSampler: "POST save_weights_for_sampler",
		CreateSamplingSession: "POST create_sampling_session", JoinSamplingSession: "POST join_sampling_session",
		Asample: "POST asample", RetrieveFuture: "POST retrieve_future", RetrieveFutures: "POST retrieve_futures",
		CancelFuture: "POST cancel_future", GetServerCapabilities: "GET get_server_capabilities",
		GetInfo: "POST get_info",
	}
	for name, w := range want {
		in := startService(t, &provider{})
		resp := in.call(name, "", []byte(`{"a":1}`), nil)
		method, path, _ := strings.Cut(w, " ")
		got := in.p.last()
		if resp.Code != 200 || got.method != method || got.uri != Base+path || string(got.body) != `{"a":1}` {
			t.Errorf("%s: answer %d, the provider got %s %s %q; want %s %s", name, resp.Code, got.method, got.uri, got.body, method, Base+path)
		}
	}
	in := startService(t, &provider{})
	resp := in.call(Samplers, "?id=sampler:abc-1.2_x", nil, nil)
	if got := in.p.last(); resp.Code != 200 || got.method != "GET" || got.uri != Base+"samplers/sampler:abc-1.2_x" {
		t.Errorf("Samplers: answer %d, the provider got %s %s", resp.Code, got.method, got.uri)
	}
}

func TestTheServiceHasTheseEndpointsAndNoOther(t *testing.T) {
	in := startService(t, &provider{})
	d := servicetest.Check(t, in.h, "main.tinker")
	if len(d.Endpoints) != 21 || d.Protocol != Protocol {
		t.Fatalf("the service has %d endpoints and protocol %q", len(d.Endpoints), d.Protocol)
	}
	for _, e := range []string{"Billing", "Admin", "Checkpoints", "Sessions", "Weights", "Checkpoint", "ListSessions"} {
		if w := in.call(e, "", []byte("{}"), nil); w.Code < 400 {
			t.Errorf("%s: answer %d", e, w.Code)
		}
	}
	if got := in.p.paths(); len(got) != 0 {
		t.Errorf("the provider got %v", got)
	}
}

func TestAnIdThatTheCheckRefusesReachesNoPath(t *testing.T) {
	for _, q := range []string{"", "?id=../admin", "?id=..", "?id=a/b", "?id=a%2Fb", "?id=a%3Fb", "?id=a&id=b", "?id=a&x=1", "?id=" + strings.Repeat("a", 257)} {
		in := startService(t, &provider{})
		if w := in.call(Samplers, q, nil, nil); w.Code != 400 || len(in.p.paths()) != 0 {
			t.Errorf("%q: answer %d, the provider got %v", q, w.Code, in.p.paths())
		}
	}
}

// claims reads the payload of the JWT that body holds, as the SDK does.
func claims(t *testing.T, body string) (iat, exp int64) {
	t.Helper()
	var a struct{ JWT string }
	if err := json.Unmarshal([]byte(body), &a); err != nil {
		t.Fatalf("the answer is %q", body)
	}
	parts := strings.Split(a.JWT, ".")
	if len(parts) != 3 {
		t.Fatalf("the JWT %q has %d parts", a.JWT, len(parts))
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var p struct{ Iat, Exp int64 }
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	return p.Iat, p.Exp
}

func TestAuthTokenAnswersWithNoCallToTheProvider(t *testing.T) {
	in := startService(t, &provider{})
	w := in.call(AuthToken, "", []byte("{}"), http.Header{"X-Api-Key": {testKey}})
	iat, exp := claims(t, w.Body.String())
	if w.Code != 200 || iat != start.Unix() || exp != start.Add(time.Hour).Unix() || len(in.p.paths()) != 0 {
		t.Fatalf("answer %d %s, iat %d exp %d, the provider got %v", w.Code, w.Body.String(), iat, exp, in.p.paths())
	}
	if strings.Contains(w.Body.String(), testKey) {
		t.Error("the answer holds the key")
	}
}

func TestTheProviderGetsTheServicesJWTAndNoCredentialOfTheCaller(t *testing.T) {
	in := startService(t, &provider{})
	h := http.Header{"X-Api-Key": {"client-jwt"}, "X-Api-Key-2": {"x"}, "Authorization": {"Bearer client"}, "Cookie": {"c=1"}}
	if w := in.call(CreateModel, "", []byte("{}"), h); w.Code != 200 {
		t.Fatalf("answer %d", w.Code)
	}
	calls := in.p.calls
	if len(calls) != 2 || calls[0].uri != Base+"auth/token" || calls[0].header.Get("X-API-Key") != testKey || string(calls[0].body) != "{}" {
		t.Fatalf("the provider got %v; want auth/token with the key first", in.p.paths())
	}
	_, exp := claims(t, fmt.Sprintf(`{"jwt":%q}`, calls[1].header.Get("X-API-Key")))
	got := calls[1].header
	if v := got.Values("X-API-Key"); len(v) != 1 || !strings.HasPrefix(v[0], "eyJ") || exp != start.Add(time.Hour).Unix() || got.Get("X-API-Key") == "client-jwt" {
		t.Errorf("the call carries X-API-Key %q", v)
	}
	for _, name := range []string{"Authorization", "Cookie", "X-Api-Key-2", service.ScopeHeader} {
		if v := got.Values(name); len(v) != 0 {
			t.Errorf("the provider got %s %q", name, v)
		}
	}
	for _, c := range calls[1:] {
		if bytes.Contains([]byte(fmt.Sprint(c.header)), []byte(testKey)) {
			t.Error("a call to the provider other than auth/token and client/config carries the key")
		}
	}
}

// The SDK calls client/config with its key, before it asks for a JWT, and the
// provider refuses a JWT there with 401.
func TestClientConfigCarriesTheKeyAndGetsNoJWT(t *testing.T) {
	in := startService(t, &provider{})
	h := http.Header{"X-Api-Key": {"tml-placeholder-of-the-task"}}
	if w := in.call(ClientConfig, "", []byte(`{"sdk_version":"0.43.0"}`), h); w.Code != 200 {
		t.Fatalf("answer %d", w.Code)
	}
	calls := in.p.calls
	if len(calls) != 1 || calls[0].uri != Base+"client/config" {
		t.Fatalf("the provider got %v; want client/config alone", in.p.paths())
	}
	if v := calls[0].header.Values("X-API-Key"); len(v) != 1 || v[0] != testKey {
		t.Errorf("client/config carries X-API-Key %d times, and not the key of the file", len(v))
	}
}

func TestTheJWTIsRenewedAtHalfOfItsLifeAndKeptBefore(t *testing.T) {
	in := startService(t, &provider{})
	in.call(CreateModel, "", nil, nil)
	in.clock.add(29 * time.Minute)
	in.call(CreateModel, "", nil, nil)
	if in.p.tokens != 1 {
		t.Fatalf("%d JWTs after 29 minutes of 60, want 1", in.p.tokens)
	}
	first := in.p.last().header.Get("X-API-Key")
	in.clock.add(2 * time.Minute)
	in.call(CreateModel, "", nil, nil)
	if in.p.tokens != 2 || in.p.last().header.Get("X-API-Key") == first {
		t.Fatalf("%d JWTs after 31 minutes of 60, want 2 and a new JWT on the call", in.p.tokens)
	}
}

func TestAShortJWTIsRenewedWhenSixtySecondsRemain(t *testing.T) {
	in := startService(t, &provider{life: 100 * time.Second})
	in.call(CreateModel, "", nil, nil)
	in.clock.add(45 * time.Second)
	in.call(CreateModel, "", nil, nil)
	if in.p.tokens != 2 {
		t.Fatalf("%d JWTs with 55 s of 100 s left, want 2: below half of its life, but 60 s or less remain", in.p.tokens)
	}
}

func TestA401InvalidTokenGetsANewJWTAndTheCallGoesOnceMore(t *testing.T) {
	p := &provider{}
	in := startService(t, p)
	in.call(CreateModel, "", nil, nil)
	p.reject = p.last().header.Get("X-API-Key")
	w := in.call(OptimStep, "", []byte("body-bytes"), nil)
	if w.Code != 200 || p.tokens != 2 {
		t.Fatalf("answer %d after %d JWTs; want 200 and 2", w.Code, p.tokens)
	}
	got := append(p.calls[len(p.calls)-3:len(p.calls)-2], p.calls[len(p.calls)-1])
	if got[0].uri != Base+"optim_step" || got[1].uri != Base+"optim_step" || got[0].header.Get("X-API-Key") == got[1].header.Get("X-API-Key") ||
		string(got[0].body) != "body-bytes" || string(got[1].body) != "body-bytes" {
		t.Errorf("the last two calls are %+v", got)
	}
}

func TestA401ThatIsNotInvalidTokenPassesAndIsNotSentAgain(t *testing.T) {
	p := &provider{handle: func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
		w.WriteHeader(401)
	}}
	in := startService(t, p)
	w := in.call(CreateModel, "", nil, nil)
	if w.Code != 401 || len(p.paths()) != 2 {
		t.Fatalf("answer %d after %v", w.Code, p.paths())
	}
}

func TestWhenAuthTokenFailsTheCallGetsTheProvidersAnswer(t *testing.T) {
	p := &provider{tokenS: 403}
	in := startService(t, p)
	w := in.call(CreateModel, "", []byte("{}"), nil)
	if w.Code != 403 || w.Body.String() != `{"error":"no"}` || w.Header().Get("Retry-After") != "9" || w.Header().Get("Set-Cookie") != "" || len(p.paths()) != 1 {
		t.Fatalf("answer %d %q %v after %v", w.Code, w.Body.String(), w.Header(), p.paths())
	}
}

func TestAProtobufBodyAndAZstdAnswerPassUnchanged(t *testing.T) {
	blob := make([]byte, 5000)
	for i := range blob {
		blob[i] = byte(i * 7)
	}
	blob = append(blob, 0x28, 0xb5, 0x2f, 0xfd, 0xff, 0xfe)
	p := &provider{handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-protobuf")
		w.Header().Set("Content-Encoding", "zstd")
		w.Write(blob)
	}}
	in := startService(t, p)
	h := http.Header{"Content-Type": {"application/x-protobuf"}, "Content-Encoding": {"zstd"}}
	w := in.call(ForwardBackward, "", blob, h)
	got := p.last()
	if !bytes.Equal(got.body, blob) || got.header.Get("Content-Type") != "application/x-protobuf" || got.header.Get("Content-Encoding") != "zstd" {
		t.Errorf("the provider got %d bytes, %v", len(got.body), got.header)
	}
	if !bytes.Equal(w.Body.Bytes(), blob) || w.Header().Get("Content-Encoding") != "zstd" || w.Header().Get("Content-Type") != "application/x-protobuf" {
		t.Errorf("the caller got %d bytes, %v", w.Body.Len(), w.Header())
	}
}

func TestTheServiceCountsNoTokens(t *testing.T) {
	var log bytes.Buffer
	in := startService(t, &provider{log: slog.NewTextHandler(&log, nil)})
	w := in.call(CreateModel, "", nil, nil)
	if got := inferencetest.Facts(log.String()); got != "" || !strings.Contains(log.String(), "no_count=") || len(w.Result().Trailer) != 0 {
		t.Errorf("the facts are %q with the trailer %v: %s", got, w.Result().Trailer, log.String())
	}
}

func TestTheDescriptionsHoldNoKey(t *testing.T) {
	p := Provider(nil)
	text := p.Description
	for _, e := range p.Endpoints {
		text += e.Description
	}
	if strings.Contains(text, "tml-") {
		t.Error("a description holds a key prefix")
	}
}

func TestAnyAuthTokenSuccessGivesTheCallerNoJWT(t *testing.T) {
	p := &provider{tokenS: 201}
	in := startService(t, p)
	w := in.call(CreateModel, "", []byte("{}"), nil)
	got := p.last()
	if w.Code != 200 || got.uri != Base+"create_model" || !strings.HasPrefix(got.header.Get("X-API-Key"), "e") || strings.Contains(w.Body.String(), "jwt") {
		t.Fatalf("answer %d %q after %v", w.Code, w.Body.String(), p.paths())
	}
}

func TestAnAuthTokenSuccessWithNoJWTGets502(t *testing.T) {
	for _, body := range []string{`{"jwt":"secret.value.here"}`, `{"x":1}`} {
		p := &provider{tokenS: 204, tokenBody: body}
		in := startService(t, p)
		w := in.call(CreateModel, "", []byte("{}"), nil)
		if w.Code != 502 || strings.Contains(w.Body.String(), "secret") || len(p.paths()) != 1 {
			t.Errorf("%s: answer %d %q after %v", body, w.Code, w.Body.String(), p.paths())
		}
	}
}

func TestAnAuthTokenRedirectGets502(t *testing.T) {
	p := &provider{tokenS: 302}
	w := startService(t, p).call(CreateModel, "", []byte("{}"), nil)
	if w.Code != 502 || len(p.paths()) != 1 {
		t.Fatalf("answer %d after %v", w.Code, p.paths())
	}
}

func TestAJWTWithNoIatOrNoExpGets502(t *testing.T) {
	enc := base64.RawURLEncoding.EncodeToString
	for _, claims := range []string{`{"exp":9999999999}`, `{"iat":1}`} {
		jwt := enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(claims)) + "." + enc([]byte("x"))
		p := &provider{tokenS: 200, tokenBody: fmt.Sprintf(`{"jwt":%q}`, jwt)}
		w := startService(t, p).call(CreateModel, "", []byte("{}"), nil)
		if w.Code != 502 || len(p.paths()) != 1 {
			t.Errorf("%s: answer %d after %v", claims, w.Code, p.paths())
		}
	}
}

func TestAnotherKeyInTheFileGetsANewJWT(t *testing.T) {
	p := &provider{}
	in := startService(t, p)
	in.call(CreateModel, "", nil, nil)
	in.call(CreateModel, "", nil, nil)
	if p.tokens != 1 {
		t.Fatalf("%d JWTs for one key, want 1", p.tokens)
	}
	if err := os.WriteFile(in.keyFile, []byte("tml-another\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	in.call(CreateModel, "", nil, nil)
	if p.tokens != 2 {
		t.Fatalf("%d JWTs after the key changed, want 2", p.tokens)
	}
}

func TestARejectedJWTIsDroppedWhenTheCallCannotGoAgain(t *testing.T) {
	p := &provider{}
	in := startService(t, p)
	in.call(CreateModel, "", nil, nil)
	p.reject = p.last().header.Get("X-API-Key")
	big := make([]byte, 9<<20)
	if w := in.call(ForwardBackward, "", big, nil); w.Code != 401 {
		t.Fatalf("first answer %d, want 401", w.Code)
	}
	if w := in.call(ForwardBackward, "", big, nil); w.Code != 200 {
		t.Fatalf("second answer %d with %d JWTs, want 200", w.Code, p.tokens)
	}
}

// The exchanger holds its lock while it asks the provider for a JWT, so a
// request for a JWT that hangs must end within the exchanger's bound, and not
// hold every call of the service for the time of an answer.
func TestARequestForAJWTThatHangsEndsWithinItsBound(t *testing.T) {
	x := &exchanger{now: time.Now, timeout: 50 * time.Millisecond}
	hang := func(req *http.Request) (*inference.Reply, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	start := time.Now()
	refused := x.exchange(context.Background(), hang, CreateModel, http.Header{}, []byte("tml-test-not-a-key"), nil)
	if refused == nil || refused.Status != http.StatusBadGateway {
		t.Fatalf("the refusal is %+v, want 502", refused)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the request for a JWT took %v", d)
	}
}

// The service sends the provider its JWT, and not the key: a provider that
// answers with a part of the JWT in its request id must not put it in the
// record.
func TestARequestIdThatHoldsPartOfTheJWTIsLeftOutOfTheRecord(t *testing.T) {
	var buf bytes.Buffer
	var jwt string
	p := &provider{
		log: slog.NewTextHandler(&buf, nil),
		handle: func(w http.ResponseWriter, r *http.Request) {
			jwt = r.Header.Get("X-API-Key")
			w.Header().Set("X-Request-Id", jwt[20:36])
			io.WriteString(w, "{}")
		},
	}
	in := startService(t, p)
	if w := in.call(CreateModel, "", []byte("{}"), nil); w.Code != 200 {
		t.Fatalf("answer %d", w.Code)
	}
	got := buf.String()
	if !strings.Contains(got, `request_id=?`) {
		t.Errorf("the record lacks request_id=?: %s", got)
	}
	if jwt == "" || strings.Contains(got, jwt[20:36]) {
		t.Errorf("the record holds a run of the JWT: %s", got)
	}
}
