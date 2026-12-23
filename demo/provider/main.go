// Command provider is a stand-in for the model provider, for the demo and for
// the checks of the proxy when no real key is at hand. It is a tool
// of the demo and not of the product: nothing in the sealab binary depends on
// it, and every answer and line that it gives says "stand-in", in its message
// or in its request id.
//
// It serves POST /v1/messages in the provider's format and plays a script:
// each call of a conversation gets the next step, a Bash command for the
// harness to run or a final text. With several scripts, each conversation
// plays the first script whose task matches its own. It records each call to
// a file of JSON lines, with the value of every credential header replaced by
// its length, by whether it equals an expected key, and by the name of that
// key. No string of the record or of its log holds a credential: see
// StandIn.scrubber.
//
// Each made-up key has a kind, as the provider's credentials do: an API key
// (--key) passes only as x-api-key, and an OAuth token (--token) passes only
// as Authorization: Bearer, with the beta of an OAuth token in
// anthropic-beta. A key of --auto has the kind of its prefix: sk-ant-api an
// API key, sk-ant-oat a token, and any other prefix passes in no form. Any
// other call gets the provider's 401: see StandIn.check. A call that passes
// the check and has no header anthropic-version gets the provider's 400: see
// noVersion.
//
//	provider --listen ADDR --script FILE... --record FILE [--key FILE...] [--token FILE...] [--auto FILE...]
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
)

func main() {
	listen := flag.String("listen", "", "the address to listen on, such as 192.0.2.10:18080; a container reaches the host's network address and not its loopback")
	var scriptFiles []string
	var keyFiles []Key
	flag.Func("script", "a script, a JSON file of steps; give it once for each script", func(v string) error {
		scriptFiles = append(scriptFiles, v)
		return nil
	})
	recordFile := flag.String("record", "", "the file that each call appends one JSON line to")
	flag.Func("key", "a file that holds a made-up API key, which passes only as x-api-key; give it once for each key; no real key", func(v string) error {
		keyFiles = append(keyFiles, Key{Name: v, Kind: KindKey})
		return nil
	})
	flag.Func("token", "a file that holds a made-up OAuth token, which passes only as Authorization: Bearer with the beta "+tokenBeta+"; give it once for each token; no real token", func(v string) error {
		keyFiles = append(keyFiles, Key{Name: v, Kind: KindToken})
		return nil
	})
	flag.Func("auto", "a file that holds a made-up credential of the kind of its prefix: sk-ant-api an API key, sk-ant-oat a token, and another prefix passes in no form; give it once for each; no real credential", func(v string) error {
		keyFiles = append(keyFiles, Key{Name: v, Kind: KindAuto})
		return nil
	})
	flag.Parse()
	if *listen == "" || len(scriptFiles) == 0 || *recordFile == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "usage: provider --listen ADDR --script FILE... --record FILE [--key FILE...] [--token FILE...] [--auto FILE...]")
		os.Exit(2)
	}
	var scripts []*Script
	for _, f := range scriptFiles {
		data, err := os.ReadFile(f)
		if err != nil {
			log.Fatalf("stand-in: %v", err)
		}
		script, err := Parse(data)
		if err != nil {
			log.Fatalf("stand-in: %s: %v", f, err)
		}
		script.Name = filepath.Base(f)
		scripts = append(scripts, script)
	}
	keys, err := loadKeys(keyFiles)
	if err != nil {
		log.Fatalf("stand-in: the key file: %v", err)
	}
	record, err := os.OpenFile(*recordFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		log.Fatalf("stand-in: %v", err)
	}
	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("stand-in: %v", err)
	}
	var known []string
	for _, k := range keys {
		by := ""
		if k.Kind == KindAuto {
			by = " by its prefix"
			k.Kind = kindByPrefix(k.Value)
		}
		known = append(known, k.Name+" as "+map[string]string{KindKey: "an API key", KindToken: "a token", KindNone: "neither an API key nor a token"}[k.Kind]+by)
	}
	if len(known) == 0 {
		known = []string{"no key, and checks no credential"}
	}
	fmt.Fprintf(os.Stderr, "stand-in of the provider, not the provider: plays %s on %s, knows %s, and records each call to %s\n", strings.Join(scriptFiles, ", "), ln.Addr(), strings.Join(known, ", "), *recordFile)
	st := New(scripts, keys, record, os.Stderr)
	st.Stop = func(err error) {
		fmt.Fprintf(os.Stderr, "stand-in: %v; it stops, because a call that it cannot record is no evidence\n", err)
		os.Exit(1)
	}
	srv := &http.Server{Handler: st, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.Serve(ln))
}

// StandIn serves the scripts.
type StandIn struct {
	scripts []*Script
	keys    []Key
	log     io.Writer

	// Stop is called once, with the error, when a line of the record
	// cannot be written. The stand-in then answers every call with an
	// error, and plays no more of its script.
	Stop func(error)

	mu     sync.Mutex
	record io.Writer
	// failed counts the failed calls of each step of each conversation.
	failed map[string]int
	calls  atomic.Int64
	// broken says that a line of the record could not be written.
	broken atomic.Bool
}

// loadKeys reads each key file that files names, and names each key by the
// path of its file. The base name alone does not serve: an instance's key is
// the file key in a directory of its own, so two keys share the base name.
func loadKeys(files []Key) ([]Key, error) {
	var keys []Key
	for _, f := range files {
		k, err := os.ReadFile(f.Name)
		if err != nil {
			return nil, err
		}
		keys = append(keys, Key{Name: f.Name, Value: strings.TrimSpace(string(k)), Kind: f.Kind})
	}
	return keys, nil
}

// Key is a made-up key that a call may carry. Name names it in the record,
// and Kind says in which form it passes.
type Key struct {
	Name  string
	Value string
	// Kind is KindKey, KindToken or KindAuto. Empty means KindKey. New
	// replaces KindAuto with the kind of the value's prefix.
	Kind string
}

// The kinds of a key.
const (
	KindKey   = "key"
	KindToken = "token"
	// KindAuto is the kind of the value's prefix: see kindByPrefix.
	KindAuto = "auto"
	// KindNone is the kind of a value of KindAuto with another prefix. It
	// passes in no form.
	KindNone = "none"
)

// kindByPrefix returns the kind of a made-up credential by its prefix. The
// stand-in holds the prefixes apart from the inference service's, so that a
// test of the service does not pass by a shared mistake.
func kindByPrefix(v string) string {
	switch {
	case strings.HasPrefix(v, "sk-ant-api"):
		return KindKey
	case strings.HasPrefix(v, "sk-ant-oat"):
		return KindToken
	}
	return KindNone
}

// tokenBeta is the value of anthropic-beta that the stand-in requires with an
// OAuth token. Claude Code 2.1.330 sends it with every OAuth token that it
// holds. The stand-in holds it apart from the inference service's, so that a
// test of the service does not pass by a shared mistake.
const tokenBeta = "oauth-2025-04-20"

// New makes a stand-in that plays scripts, compares each credential with
// keys, and writes one line for each call to record and to log.
func New(scripts []*Script, keys []Key, record, log io.Writer) *StandIn {
	var ks []Key
	for _, k := range keys {
		switch k.Kind {
		case "":
			k.Kind = KindKey
		case KindAuto:
			k.Kind = kindByPrefix(k.Value)
		}
		if k.Value != "" {
			ks = append(ks, k)
		}
	}
	return &StandIn{scripts: scripts, keys: ks, record: record, log: log, failed: map[string]int{}, Stop: func(error) {}}
}

// scriptFor returns the first script that plays a conversation with this
// task, or nil.
func (s *StandIn) scriptFor(task string) *Script {
	for _, sc := range s.scripts {
		if sc.plays(task) {
			return sc
		}
	}
	return nil
}

// sessionHeader is the header by which the harness names its conversation.
const sessionHeader = "X-Claude-Code-Session-Id"

// maxBody bounds a body. A harness's body is about 50 KB at its first turn.
const maxBody = 64 << 20

// Record is the line of one call.
type Record struct {
	Time           string           `json:"time"`
	Call           int64            `json:"call"`
	Conversation   string           `json:"conversation"`
	Script         string           `json:"script"`
	Step           int              `json:"step"`
	Hold           float64          `json:"hold,omitempty"`
	Answer         string           `json:"answer"`
	Stream         bool             `json:"stream"`
	URI            string           `json:"uri"`
	Model          string           `json:"model"`
	Headers        map[string][]any `json:"headers"`
	Tools          []string         `json:"tools"`
	SystemEnd      string           `json:"system_end"`
	LastToolResult *string          `json:"last_tool_result,omitempty"`
	LastToolError  bool             `json:"last_tool_error,omitempty"`
	// Auth says how the call carried its credential. It is absent when
	// the stand-in knows no key.
	Auth *Auth `json:"auth,omitempty"`
}

// Auth is the check of a call's credential, without its value.
type Auth struct {
	// Header is the header that carried the credential: "x-api-key",
	// "authorization", "none", or "several" for more than one.
	Header string `json:"header"`
	// Key names the known key that the credential is, and Kind its kind:
	// KindKey, KindToken, or KindNone for a key of --auto with another
	// prefix. Both are empty for a credential that the stand-in does not
	// know.
	Key  string `json:"key,omitempty"`
	Kind string `json:"kind,omitempty"`
	// Beta says that anthropic-beta holds the beta of an OAuth token.
	Beta bool `json:"beta"`
	// Passed says that the call passed the check.
	Passed bool `json:"passed"`
	// Message is the message of the 401, for a call that did not pass.
	Message string `json:"message,omitempty"`
}

// Credential stands for the value of a credential header in a record.
type Credential struct {
	Length   int  `json:"length"`
	Expected bool `json:"expected"`
	// Key names the expected key that the value equals, alone or after
	// the scheme.
	Key string `json:"key,omitempty"`
	// Scheme is the word before the value, such as Bearer, when the rest
	// is an expected key.
	Scheme string `json:"scheme,omitempty"`
}

func (s *StandIn) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.broken.Load() {
		apiError(w, http.StatusInternalServerError, "api_error", "stand-in: the record cannot be written, and the stand-in has stopped")
		return
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
		apiError(w, http.StatusNotFound, "not_found_error", "stand-in: only POST /v1/messages is served")
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil || len(body) > maxBody {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "stand-in: the body cannot be read")
		return
	}
	var c conversation
	if err := json.Unmarshal(body, &c); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "stand-in: the body is not JSON")
		return
	}
	conv := conversationOf(r, &c)
	step := c.step()
	results, lastErr := c.results()
	scrub := s.scrubber(r.Header)
	rec := Record{
		Time:         time.Now().UTC().Format(time.RFC3339Nano),
		Call:         s.calls.Add(1),
		Conversation: scrub(conv),
		Step:         step,
		Stream:       c.Stream,
		URI:          scrub(r.URL.RequestURI()),
		Model:        scrub(c.Model),
		Headers:      s.headers(r.Header, scrub),
		SystemEnd:    tail(scrub(c.systemText()), 1500),
	}
	for _, t := range c.Tools {
		rec.Tools = append(rec.Tools, scrub(t.Name))
	}
	task := c.task()
	script := s.scriptFor(task)
	if script != nil {
		rec.Script = script.Name
	}
	if len(results) > 0 {
		last := tail(scrub(results[len(results)-1]), 64<<10)
		rec.LastToolResult, rec.LastToolError = &last, lastErr
	}
	if len(s.keys) > 0 {
		rec.Auth = s.check(r.Header)
		if !rec.Auth.Passed {
			rec.Answer = "unauthorized"
			if s.write(rec) {
				w.Header().Set("Request-Id", fmt.Sprintf("req_standin_unauthorized_%d", rec.Call))
				apiError(w, http.StatusUnauthorized, "authentication_error", "stand-in: "+rec.Auth.Message)
			} else {
				apiError(w, http.StatusInternalServerError, "api_error", "stand-in: the record cannot be written, and the stand-in has stopped")
			}
			return
		}
	}
	// The provider answers this 400 to a call with a valid credential and
	// no version. What it answers to a call with neither is not known, and
	// the stand-in checks the credential first. A call by hand, such as one
	// of curl or of sealab service call, sends no version.
	if r.Header.Get("Anthropic-Version") == "" {
		rec.Answer = "no-version"
		if s.write(rec) {
			id := fmt.Sprintf("req_standin_no_version_%d", rec.Call)
			w.Header().Set("Request-Id", id)
			noVersion(w, id)
		} else {
			apiError(w, http.StatusInternalServerError, "api_error", "stand-in: the record cannot be written, and the stand-in has stopped")
		}
		return
	}
	// A script with a step that fails counts the failures of each
	// conversation, and two agents of one task have the same first message:
	// only the harness's session id keeps their counts apart.
	if script != nil && script.fails() && r.Header.Get(sessionHeader) == "" {
		rec.Answer = "refused"
		if s.write(rec) {
			apiError(w, http.StatusBadRequest, "invalid_request_error",
				"stand-in: this script has a step that fails, and counts the failures of each conversation by the header "+sessionHeader+", which this call lacks")
		}
		return
	}
	answer := s.answer(script, conv, step)
	rec.Answer = answer
	if answer == "bash" || answer == "text" {
		rec.Hold = script.Steps[step].Hold
	}
	if !s.write(rec) {
		apiError(w, http.StatusInternalServerError, "api_error", "stand-in: the record cannot be written, and the stand-in has stopped")
		return
	}
	if rec.Hold > 0 {
		t := time.NewTimer(time.Duration(rec.Hold * float64(time.Second)))
		defer t.Stop()
		select {
		case <-t.C:
		case <-r.Context().Done():
			return
		}
	}

	id := fmt.Sprintf("%s_%d", short(conv), step)
	w.Header().Set("Request-Id", "req_standin_"+id)
	switch answer {
	case "rate_limit":
		w.Header().Set("Retry-After", "1")
		w.Header().Set("X-Should-Retry", "true")
		apiError(w, http.StatusTooManyRequests, "rate_limit_error", "stand-in: rate limited, as the script says")
		return
	case "overloaded":
		w.Header().Set("X-Should-Retry", "true")
		apiError(w, 529, "overloaded_error", "stand-in: overloaded, as the script says")
		return
	}
	var blocks []map[string]any
	stop := "end_turn"
	switch {
	case script == nil:
		blocks = []map[string]any{{"type": "text", "text": "stand-in: no script plays this task"}}
	case step >= len(script.Steps):
		blocks = []map[string]any{{"type": "text", "text": fmt.Sprintf("stand-in: the script %s has no step %d", script.Name, step)}}
	case script.Steps[step].Bash != "":
		st := script.Steps[step]
		desc := st.Description
		if desc == "" {
			desc = "stand-in: step " + strconv.Itoa(step)
		}
		blocks = []map[string]any{{"type": "tool_use", "id": "toolu_standin_" + id, "name": "Bash",
			"input": map[string]string{"command": script.fill(st.Bash, task, results), "description": desc}}}
		stop = "tool_use"
	default:
		blocks = []map[string]any{{"type": "text", "text": script.fill(script.Steps[step].Text, task, results)}}
	}
	msg := map[string]any{
		"id": "msg_standin_" + id, "type": "message", "role": "assistant", "model": c.Model,
		"content": blocks, "stop_reason": stop, "stop_sequence": nil,
		"usage": map[string]int{"input_tokens": len(body) / 4, "output_tokens": 16},
	}
	if c.Stream {
		stream(w, msg, blocks, stop, answer == "cut")
		return
	}
	data, _ := json.Marshal(msg)
	w.Header().Set("Content-Type", "application/json")
	if answer == "cut" {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data[:len(data)/2])
		http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}
	w.Write(data)
}

// answer decides what a call gets: a failure of the step's while it has
// failed fewer times than the script says in this conversation, else the
// step, "end" past the script, or "no-script" when no script plays the task.
func (s *StandIn) answer(script *Script, conv string, step int) string {
	if script == nil {
		return "no-script"
	}
	if step >= len(script.Steps) {
		return "end"
	}
	st := script.Steps[step]
	if f := st.Fail; f != nil {
		s.mu.Lock()
		k := conv + "\x00" + strconv.Itoa(step)
		n := s.failed[k]
		if n < f.Times {
			s.failed[k] = n + 1
		}
		s.mu.Unlock()
		if n < f.Times {
			return f.As
		}
	}
	if st.Bash != "" {
		return "bash"
	}
	return "text"
}

// check decides whether a call's credential passes, as the provider does: an
// API key only as x-api-key, and an OAuth token only as Authorization:
// Bearer with tokenBeta in anthropic-beta. A call with no credential, with
// more than one, or with one that the stand-in does not know does not pass.
// The messages are the stand-in's own: no message of the provider's is
// copied here as a fact.
func (s *StandIn) check(h http.Header) *Auth {
	a := &Auth{}
	for _, line := range h.Values("Anthropic-Beta") {
		for _, v := range strings.Split(line, ",") {
			if strings.TrimSpace(v) == tokenBeta {
				a.Beta = true
			}
		}
	}
	keys, auths := h.Values("X-Api-Key"), h.Values("Authorization")
	switch {
	case len(keys)+len(auths) == 0:
		a.Header, a.Message = "none", "the call carries no credential: x-api-key or Authorization is required"
		return a
	case len(keys)+len(auths) > 1:
		a.Header, a.Message = "several", "the call carries more than one credential"
		return a
	}
	var value, scheme string
	if len(keys) == 1 {
		a.Header, value = "x-api-key", keys[0]
	} else {
		a.Header = "authorization"
		value = auths[0]
		if sch, rest, ok := strings.Cut(value, " "); ok {
			scheme, value = sch, strings.TrimSpace(rest)
		}
	}
	k := s.known(value)
	if k == nil {
		a.Message = "invalid " + map[string]string{"x-api-key": "x-api-key", "authorization": "bearer token"}[a.Header]
		return a
	}
	a.Key, a.Kind = k.Name, k.Kind
	switch {
	case k.Kind == KindKey && a.Header == "x-api-key":
		a.Passed = true
	case k.Kind == KindToken && a.Header == "authorization" && strings.EqualFold(scheme, "Bearer") && a.Beta:
		a.Passed = true
	case k.Kind == KindToken && a.Header == "authorization" && strings.EqualFold(scheme, "Bearer"):
		a.Message = "an OAuth token needs the beta " + tokenBeta + " in anthropic-beta"
	case k.Kind == KindToken:
		a.Message = "an OAuth token passes only as Authorization: Bearer, and this call carries it in " + a.Header
	case k.Kind == KindNone:
		a.Message = "the stand-in knows this credential by its prefix as neither an API key nor a token, and takes it in no form"
	default:
		a.Message = "an API key passes only as x-api-key, and this call carries it in " + a.Header
	}
	return a
}

// known returns the known key whose value is v, or nil.
func (s *StandIn) known(v string) *Key {
	for i := range s.keys {
		if s.keys[i].Value == v {
			return &s.keys[i]
		}
	}
	return nil
}

// conversationOf names the conversation of a call. The harness sends one
// session id for all calls of one agent; without it, the first message stands
// for the conversation, so that two tasks are two conversations. Two agents of
// one task are then one conversation, which is why a script with a step that
// fails needs the session id. The step
// itself comes from the call's own messages, so two conversations share no
// state but the count of failed calls, which is kept apart by this name.
func conversationOf(r *http.Request, c *conversation) string {
	if id := r.Header.Get(sessionHeader); id != "" {
		return id
	}
	sum := sha256.Sum256(c.firstMessage())
	return "first-message-" + hex.EncodeToString(sum[:6])
}

func short(conv string) string {
	sum := sha256.Sum256([]byte(conv))
	return hex.EncodeToString(sum[:4])
}

// scrubber returns a function that replaces every credential in a string
// with "[credential]": each key of --key, and the value of every header of the
// call that can carry a credential, by the inference service's own rule,
// whole and each of its words. A client can put a credential anywhere, in the
// query, in an ordinary header, in its session id or in a tool result, so
// every string of the record and of the log passes through it, and not only
// the credential headers.
func (s *StandIn) scrubber(h http.Header) func(string) string {
	var secrets []string
	for _, k := range s.keys {
		secrets = append(secrets, k.Value)
	}
	for name, values := range h {
		if !inference.IsCredential(name) {
			continue
		}
		for _, v := range values {
			secrets = append(secrets, v, strings.TrimSpace(v))
			// "Bearer KEY" holds KEY, which a client can repeat alone.
			// The scheme is no credential, and stays.
			words := strings.Fields(v)
			if len(words) > 1 && isScheme(words[0]) {
				words = words[1:]
			}
			secrets = append(secrets, words...)
		}
	}
	// The longest first, so that a value is replaced whole and not one of
	// its parts first.
	slices.SortFunc(secrets, func(a, b string) int { return len(b) - len(a) })
	var pairs []string
	for _, x := range slices.Compact(secrets) {
		if x != "" {
			pairs = append(pairs, x, "[credential]")
		}
	}
	if len(pairs) == 0 {
		return func(x string) string { return x }
	}
	return strings.NewReplacer(pairs...).Replace
}

// isScheme reports whether word is the name of an authentication scheme,
// such as Bearer or Basic: letters alone.
func isScheme(word string) bool {
	for _, r := range word {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return false
		}
	}
	return true
}

// headers returns the headers of a call for the record: the value of each
// credential header, by the inference service's own rule, is its length,
// whether it equals an expected key, and that key's name, and every other
// name and value passes through scrub.
func (s *StandIn) headers(h http.Header, scrub func(string) string) map[string][]any {
	out := map[string][]any{}
	for name, values := range h {
		lower := scrub(strings.ToLower(name))
		for _, v := range values {
			if inference.IsCredential(name) {
				c := Credential{Length: len(v)}
				if k := s.known(v); k != nil {
					c.Expected, c.Key = true, k.Name
				} else if sch, rest, ok := strings.Cut(v, " "); ok && isScheme(sch) {
					if k := s.known(strings.TrimSpace(rest)); k != nil {
						c.Expected, c.Key, c.Scheme = true, k.Name, sch
					}
				}
				out[lower] = append(out[lower], c)
			} else {
				out[lower] = append(out[lower], scrub(v))
			}
		}
	}
	return out
}

// write appends the line of a call to the record, and writes it to the log.
// It reports whether the record holds the line. When it does not, the
// stand-in stops: Stop is called once, and every later call fails.
func (s *StandIn) write(rec Record) bool {
	data, _ := json.Marshal(rec)
	s.mu.Lock()
	_, err := s.record.Write(append(data, '\n'))
	s.mu.Unlock()
	if err != nil {
		if !s.broken.Swap(true) {
			s.Stop(fmt.Errorf("the record cannot be written: %w", err))
		}
		return false
	}
	fmt.Fprintf(s.log, "stand-in: call %d conversation=%s script=%s step=%d answer=%s stream=%t hold=%v\n", rec.Call, rec.Conversation, rec.Script, rec.Step, rec.Answer, rec.Stream, rec.Hold)
	return true
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

func apiError(w http.ResponseWriter, status int, kind, message string) {
	data, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]string{"type": kind, "message": message}})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(data)
}

// noVersion writes the provider's answer to a call with no header
// anthropic-version: its status and its body, word for word, with the
// stand-in's own request id. This one message is the provider's and not the
// stand-in's, because a client that reads it must meet what the provider
// sends.
func noVersion(w http.ResponseWriter, requestID string) {
	data, _ := json.Marshal(map[string]any{
		"type":       "error",
		"error":      map[string]string{"type": "invalid_request_error", "message": "anthropic-version: header is required"},
		"request_id": requestID,
	})
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	w.Write(data)
}

// stream writes msg as the provider's server-sent events. A cut answer
// stops after the first part of the first block, and the connection breaks
// with no message_stop.
func stream(w http.ResponseWriter, msg map[string]any, blocks []map[string]any, stop string, cut bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flush := func() { http.NewResponseController(w).Flush() }
	event := func(name string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
		flush()
	}
	start := map[string]any{}
	for k, v := range msg {
		start[k] = v
	}
	start["content"], start["stop_reason"] = []any{}, nil
	start["usage"] = map[string]int{"input_tokens": msg["usage"].(map[string]int)["input_tokens"], "output_tokens": 1}
	event("message_start", map[string]any{"type": "message_start", "message": start})
	for i, b := range blocks {
		var first map[string]any
		var delta map[string]any
		if b["type"] == "tool_use" {
			first = map[string]any{"type": "tool_use", "id": b["id"], "name": b["name"], "input": map[string]any{}}
			in, _ := json.Marshal(b["input"])
			delta = map[string]any{"type": "input_json_delta", "partial_json": string(in)}
		} else {
			first = map[string]any{"type": "text", "text": ""}
			delta = map[string]any{"type": "text_delta", "text": b["text"]}
		}
		event("content_block_start", map[string]any{"type": "content_block_start", "index": i, "content_block": first})
		if cut {
			if d, ok := delta["text"].(string); ok {
				delta["text"] = d[:len(d)/2]
			} else {
				p := delta["partial_json"].(string)
				delta["partial_json"] = p[:len(p)/2]
			}
			event("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": delta})
			panic(http.ErrAbortHandler)
		}
		event("content_block_delta", map[string]any{"type": "content_block_delta", "index": i, "delta": delta})
		event("content_block_stop", map[string]any{"type": "content_block_stop", "index": i})
	}
	event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]int{"output_tokens": 16}})
	event("message_stop", map[string]any{"type": "message_stop"})
}
