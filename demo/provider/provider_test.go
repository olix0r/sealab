package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const testKey = "sk-test-not-a-key-standin"

// call is one request of a conversation: the messages so far.
type call struct {
	session  string
	stream   bool
	messages []map[string]any
}

func (c call) body() []byte {
	data, _ := json.Marshal(map[string]any{
		"model":    "claude-test",
		"stream":   c.stream,
		"system":   []map[string]string{{"type": "text", "text": "You are a harness. You work in a sealab realm."}},
		"tools":    []map[string]string{{"name": "Bash"}, {"name": "Read"}},
		"messages": c.messages,
	})
	return data
}

func user(text string) map[string]any { return map[string]any{"role": "user", "content": text} }

func assistantToolUse(id string) map[string]any {
	return map[string]any{"role": "assistant", "content": []map[string]any{{"type": "tool_use", "id": id, "name": "Bash", "input": map[string]string{"command": "x"}}}}
}

func toolResult(id, text string) map[string]any {
	return map[string]any{"role": "user", "content": []map[string]any{{"type": "tool_result", "tool_use_id": id, "content": []map[string]string{{"type": "text", "text": text}}}}}
}

// answer is what the harness reads from one answer.
type answer struct {
	status    int
	header    http.Header
	kind      string // tool_use or text
	command   string
	text      string
	toolID    string
	stopped   bool // message_stop arrived
	stopWhy   string
	broken    bool
	errorType string
	message   string
	requestID string // the member request_id of an error
	// events are the events of a stream, in order: the type, the index of
	// a block, and the type of a block or of a delta.
	events []string
}

type standIn struct {
	srv    *httptest.Server
	record *syncBuffer
}

type syncBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}

func (b *syncBuffer) size() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Len()
}

func (b *syncBuffer) lines(t *testing.T) []map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("a record line is not JSON: %q", line)
		}
		out = append(out, m)
	}
	return out
}

func start(t *testing.T, script string) *standIn {
	t.Helper()
	s, err := Parse([]byte(script))
	if err != nil {
		t.Fatal(err)
	}
	rec := &syncBuffer{}
	srv := httptest.NewServer(New([]*Script{s}, []Key{{Value: testKey}}, rec, io.Discard))
	t.Cleanup(srv.Close)
	return &standIn{srv: srv, record: rec}
}

func (s *standIn) send(t *testing.T, c call, header map[string]string) answer {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, s.srv.URL+"/v1/messages?beta=true", bytes.NewReader(c.body()))
	req.Header.Set("Content-Type", "application/json")
	if c.session != "" {
		req.Header.Set("X-Claude-Code-Session-Id", c.session)
	}
	// A call carries the made-up key of start as an API key, unless it
	// names a credential of its own.
	if _, ok := header["X-Api-Key"]; !ok {
		if _, ok := header["Authorization"]; !ok {
			req.Header.Set("X-Api-Key", testKey)
		}
	}
	// A call carries the version that the harness sends, unless it names
	// a version of its own.
	req.Header.Set("Anthropic-Version", "2023-06-01")
	for k, v := range header {
		if v == "" {
			req.Header.Del(k)
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	a := answer{status: resp.StatusCode, header: resp.Header}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error     struct{ Type, Message string } `json:"error"`
			RequestID string                         `json:"request_id"`
		}
		json.NewDecoder(resp.Body).Decode(&e)
		a.errorType, a.message, a.requestID = e.Error.Type, e.Error.Message, e.RequestID
		return a
	}
	if !c.stream {
		var m struct {
			Content []struct {
				Type, Text, ID string
				Input          struct{ Command string }
			}
			StopReason string `json:"stop_reason"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
			a.broken = true
			return a
		}
		for _, b := range m.Content {
			a.kind = b.Type
			a.text += b.Text
			a.command = b.Input.Command
			a.toolID = b.ID
		}
		a.stopped, a.stopWhy = true, m.StopReason
		return a
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("content type %q", ct)
	}
	var partial string
	br := bufio.NewReader(resp.Body)
	var name string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			a.broken = !a.stopped
			break
		}
		line = strings.TrimSuffix(line, "\n")
		if n, ok := strings.CutPrefix(line, "event: "); ok {
			name = n
			continue
		}
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var ev struct {
			Type         string
			Index        *int `json:"index"`
			Message      map[string]any
			ContentBlock map[string]any `json:"content_block"`
			Delta        struct {
				Type        string
				Text        string
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			}
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			t.Fatalf("an event is not JSON: %q", data)
		}
		if name != ev.Type {
			t.Errorf("the event %q holds the type %q", name, ev.Type)
		}
		seen := ev.Type
		if ev.Index != nil {
			seen += " " + strconv.Itoa(*ev.Index)
		}
		switch ev.Type {
		case "message_start":
			m := ev.Message
			if m["type"] != "message" || m["role"] != "assistant" || m["stop_reason"] != nil || m["usage"] == nil {
				t.Errorf("message_start: %v", m)
			}
			if c, ok := m["content"].([]any); !ok || len(c) != 0 {
				t.Errorf("message_start holds content: %v", m["content"])
			}
		case "content_block_start":
			b := ev.ContentBlock
			a.kind, _ = b["type"].(string)
			a.toolID, _ = b["id"].(string)
			seen += " " + a.kind
			if a.kind == "tool_use" {
				if in, ok := b["input"].(map[string]any); !ok || len(in) != 0 || b["name"] != "Bash" {
					t.Errorf("content_block_start: %v", b)
				}
			} else if b["text"] != "" {
				t.Errorf("content_block_start: %v", b)
			}
		case "content_block_delta":
			seen += " " + ev.Delta.Type
			a.text += ev.Delta.Text
			partial += ev.Delta.PartialJSON
		case "message_delta":
			a.stopWhy = ev.Delta.StopReason
		case "message_stop":
			a.stopped = true
		}
		a.events = append(a.events, seen)
		name = ""
	}
	if partial != "" {
		var in struct{ Command string }
		if err := json.Unmarshal([]byte(partial), &in); err != nil {
			t.Fatalf("the tool input is not JSON: %q", partial)
		}
		a.command = in.Command
	}
	return a
}

const twoSteps = `{"steps":[{"bash":"sealab service list"},{"text":"stand-in: done"}]}`

func TestTheStandInPlaysItsScriptAsAStreamOfEvents(t *testing.T) {
	s := start(t, twoSteps)
	first := []map[string]any{user("the task")}
	a := s.send(t, call{session: "a", stream: true, messages: first}, nil)
	if a.status != 200 || a.kind != "tool_use" || a.command != "sealab service list" || a.stopWhy != "tool_use" || !a.stopped || a.toolID == "" {
		t.Fatalf("step 0: %+v", a)
	}
	// The provider's order: one message_start, then each block with its
	// start, its deltas and its stop, then message_delta and message_stop.
	if want := []string{"message_start", "content_block_start 0 tool_use", "content_block_delta 0 input_json_delta",
		"content_block_stop 0", "message_delta", "message_stop"}; !slices.Equal(a.events, want) {
		t.Errorf("the events of a tool call: %q", a.events)
	}
	second := append(first, assistantToolUse(a.toolID), toolResult(a.toolID, "the realm holds x"))
	b := s.send(t, call{session: "a", stream: true, messages: second}, nil)
	if b.kind != "text" || b.text != "stand-in: done" || b.stopWhy != "end_turn" || !b.stopped {
		t.Fatalf("step 1: %+v", b)
	}
	if want := []string{"message_start", "content_block_start 0 text", "content_block_delta 0 text_delta",
		"content_block_stop 0", "message_delta", "message_stop"}; !slices.Equal(b.events, want) {
		t.Errorf("the events of a text: %q", b.events)
	}
	// A retry of a call is the same call: the step comes from the
	// messages, and the script does not move on.
	again := s.send(t, call{session: "a", stream: true, messages: second}, nil)
	if again.text != "stand-in: done" {
		t.Errorf("a retry got %+v", again)
	}
	// A call past the end of the script ends the conversation.
	past := append(second, map[string]any{"role": "assistant", "content": "stand-in: done"}, user("more"))
	if c := s.send(t, call{session: "a", stream: true, messages: past}, nil); c.kind != "text" || !strings.HasPrefix(c.text, "stand-in") || c.stopWhy != "end_turn" {
		t.Errorf("past the end: %+v", c)
	}
	lines := s.record.lines(t)
	if len(lines) != 4 || lines[1]["last_tool_result"] != "the realm holds x" || lines[1]["step"] != 1.0 || lines[0]["conversation"] != "a" {
		t.Errorf("record: %v", lines)
	}
}

func TestACallWithoutAStreamGetsOneMessage(t *testing.T) {
	s := start(t, twoSteps)
	a := s.send(t, call{session: "a", messages: []map[string]any{user("the task")}}, nil)
	if a.kind != "tool_use" || a.command != "sealab service list" || a.stopWhy != "tool_use" {
		t.Errorf("%+v", a)
	}
}

func TestAValueOfAnEarlierResultFillsALaterStep(t *testing.T) {
	s := start(t, `{
		"values": {"child": {"step": 0, "regex": "child said: ([a-z0-9-]+)"}},
		"steps": [
			{"bash": "sealab task run --wait x -- echo"},
			{"bash": "echo {{child}}"},
			{"text": "the child said {{child}}"}
		]}`)
	m := []map[string]any{user("the task")}
	m = append(m, assistantToolUse("t0"), toolResult("t0", "p07dq4ze\nchild said: line-42\nend"))
	if a := s.send(t, call{session: "a", stream: true, messages: m}, nil); a.command != "echo line-42" {
		t.Errorf("step 1: %+v", a)
	}
	m = append(m, assistantToolUse("t1"), toolResult("t1", "something else"))
	if a := s.send(t, call{session: "a", stream: true, messages: m}, nil); a.text != "the child said line-42" {
		t.Errorf("step 2: %+v", a)
	}
	// A result that does not match says so, and a check of the text fails.
	s2 := start(t, `{"values":{"v":{"regex":"never (x)"}},"steps":[{"bash":"true"},{"text":"got {{v}}"}]}`)
	m = []map[string]any{user("t"), assistantToolUse("t0"), toolResult("t0", "no match")}
	if a := s2.send(t, call{session: "b", stream: true, messages: m}, nil); !strings.Contains(a.text, "stand-in: no value for v") {
		t.Errorf("no match: %+v", a)
	}
}

func TestAStepFailsAsTheScriptSaysAndThenPlays(t *testing.T) {
	s := start(t, `{"steps":[{"bash":"sealab service list","fail":{"as":"rate_limit","times":1}},{"text":"stand-in: done","fail":{"as":"cut","times":2}}]}`)
	first := []map[string]any{user("the task")}
	a := s.send(t, call{session: "a", stream: true, messages: first}, nil)
	if a.status != http.StatusTooManyRequests || a.errorType != "rate_limit_error" || a.header.Get("Retry-After") == "" || a.header.Get("X-Should-Retry") != "true" {
		t.Errorf("the first call: %+v", a)
	}
	// Another conversation has its own count.
	if o := s.send(t, call{session: "other", stream: true, messages: first}, nil); o.status != http.StatusTooManyRequests {
		t.Errorf("another conversation: %+v", o)
	}
	b := s.send(t, call{session: "a", stream: true, messages: first}, nil)
	if b.status != 200 || b.command != "sealab service list" {
		t.Errorf("the retry: %+v", b)
	}
	second := append(first, assistantToolUse(b.toolID), toolResult(b.toolID, "x"))
	c := s.send(t, call{session: "a", stream: true, messages: second}, nil)
	if c.status != 200 || !c.broken || c.stopped {
		t.Errorf("the cut: %+v", c)
	}
	if d := s.send(t, call{session: "a", messages: second}, nil); !d.broken {
		t.Errorf("a cut without a stream: %+v", d)
	}
	if e := s.send(t, call{session: "a", stream: true, messages: second}, nil); e.text != "stand-in: done" || !e.stopped {
		t.Errorf("after the cut: %+v", e)
	}
}

func TestTwoConversationsAtOnceDoNotMix(t *testing.T) {
	s := start(t, twoSteps)
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b", "c", "d"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			first := []map[string]any{user("task " + id)}
			for range 5 {
				if a := s.send(t, call{session: id, stream: true, messages: first}, nil); a.command != "sealab service list" {
					t.Errorf("%s: %+v", id, a)
				}
			}
			second := append(first, assistantToolUse("t"), toolResult("t", "result "+id))
			if a := s.send(t, call{session: id, stream: true, messages: second}, nil); a.text != "stand-in: done" {
				t.Errorf("%s: %+v", id, a)
			}
		}()
	}
	wg.Wait()
	for _, line := range s.record.lines(t) {
		if r, ok := line["last_tool_result"].(string); ok && r != "result "+line["conversation"].(string) {
			t.Errorf("mixed: %v", line)
		}
	}
	// Without a session header, the first message tells two conversations
	// apart.
	x := s.send(t, call{stream: true, messages: []map[string]any{user("one")}}, nil)
	y := s.send(t, call{stream: true, messages: []map[string]any{user("two")}}, nil)
	lines := s.record.lines(t)
	if x.command == "" || y.command == "" || lines[len(lines)-1]["conversation"] == lines[len(lines)-2]["conversation"] {
		t.Errorf("no header: %v", lines[len(lines)-2:])
	}
}

func TestTheRecordHoldsTheLengthOfACredentialAndNotItsValue(t *testing.T) {
	s := start(t, twoSteps)
	s.send(t, call{session: "a", stream: true, messages: []map[string]any{user("t")}}, map[string]string{
		"X-Api-Key":      testKey,
		"Authorization":  "Bearer sealab-placeholder",
		"Anthropic-Beta": "b1",
	})
	raw := s.record.String()
	if strings.Contains(raw, testKey) || strings.Contains(raw, "sealab-placeholder") {
		t.Fatalf("the record holds a credential: %s", raw)
	}
	line := s.record.lines(t)[0]
	h := line["headers"].(map[string]any)
	key := h["x-api-key"].([]any)[0].(map[string]any)
	auth := h["authorization"].([]any)[0].(map[string]any)
	if key["length"] != float64(len(testKey)) || key["expected"] != true || auth["expected"] != false || auth["length"] != float64(len("Bearer sealab-placeholder")) {
		t.Errorf("credentials: %v %v", key, auth)
	}
	if h["anthropic-beta"].([]any)[0] != "b1" {
		t.Errorf("other headers: %v", h)
	}
	if tools := line["tools"].([]any); len(tools) != 2 || tools[0] != "Bash" {
		t.Errorf("tools: %v", tools)
	}
	if !strings.Contains(line["system_end"].(string), "sealab realm") {
		t.Errorf("system: %v", line["system_end"])
	}
}

func TestTheRecordAndTheLogHoldNoCredentialWhereverItIs(t *testing.T) {
	const made = "made-up-credential-90210"
	script, _ := Parse([]byte(twoSteps))
	rec, logs := &syncBuffer{}, &syncBuffer{}
	srv := httptest.NewServer(New([]*Script{script}, []Key{{Value: testKey}}, rec, logs))
	defer srv.Close()
	s := &standIn{srv: srv, record: rec}
	// The scheme, Bearer, is no credential, and stays.
	m := []map[string]any{user("the task " + made), assistantToolUse("t0"), toolResult("t0", "Bearer is a scheme; the value is "+made+" and "+testKey)}
	c := call{session: "session-" + made, stream: true, messages: m}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/messages?beta=true&k="+made, bytes.NewReader(c.body()))
	req.Header.Set("X-Claude-Code-Session-Id", c.session)
	req.Header.Set("Authorization", "Bearer "+made)
	req.Header.Set("X-Note", "a note with "+made)
	req.Header.Set("X-Other", testKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	for what, text := range map[string]string{"record": rec.String(), "log": logs.String()} {
		if strings.Contains(text, made) || strings.Contains(text, testKey) {
			t.Errorf("the %s holds a credential: %s", what, text)
		}
	}
	line := s.record.lines(t)[0]
	if r, _ := line["last_tool_result"].(string); r != "Bearer is a scheme; the value is [credential] and [credential]" {
		t.Errorf("last_tool_result: %q", r)
	}
	if line["step"] != 1.0 {
		t.Errorf("step: %v", line["step"])
	}
	if h := line["headers"].(map[string]any); h["x-note"].([]any)[0] != "a note with [credential]" || h["x-other"].([]any)[0] != "[credential]" {
		t.Errorf("headers: %v", h)
	}
	if !strings.Contains(line["conversation"].(string), "session-[credential]") || !strings.Contains(line["uri"].(string), "k=[credential]") {
		t.Errorf("conversation %v, uri %v", line["conversation"], line["uri"])
	}
}

func TestAScriptThatFailsNeedsTheSessionHeader(t *testing.T) {
	s := start(t, `{"steps":[{"bash":"sealab service list","fail":{"as":"rate_limit"}},{"text":"stand-in: done"}]}`)
	first := []map[string]any{user("the same task")}
	a := s.send(t, call{stream: true, messages: first}, nil)
	if a.status != http.StatusBadRequest || a.errorType != "invalid_request_error" || !strings.Contains(a.message, "X-Claude-Code-Session-Id") {
		t.Errorf("a call without the header: %+v", a)
	}
	// Two conversations with the same first message and two ids each
	// fail once.
	for _, id := range []string{"one", "two"} {
		if a := s.send(t, call{session: id, stream: true, messages: first}, nil); a.status != http.StatusTooManyRequests {
			t.Errorf("%s: the first call: %+v", id, a)
		}
	}
	for _, id := range []string{"one", "two"} {
		if a := s.send(t, call{session: id, stream: true, messages: first}, nil); a.status != 200 || a.command != "sealab service list" {
			t.Errorf("%s: the retry: %+v", id, a)
		}
	}
}

// failingWriter fails each write.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

func TestARecordThatCannotBeWrittenStopsTheStandIn(t *testing.T) {
	script, _ := Parse([]byte(twoSteps))
	logs := &syncBuffer{}
	st := New([]*Script{script}, []Key{{Value: testKey}}, failingWriter{}, logs)
	stopped := make(chan error, 2)
	st.Stop = func(err error) { stopped <- err }
	srv := httptest.NewServer(st)
	defer srv.Close()
	s := &standIn{srv: srv, record: &syncBuffer{}}
	a := s.send(t, call{session: "a", stream: true, messages: []map[string]any{user("t")}}, nil)
	if a.status != http.StatusInternalServerError || !strings.Contains(a.message, "record") {
		t.Errorf("the call: %+v", a)
	}
	select {
	case err := <-stopped:
		if !strings.Contains(err.Error(), "the record cannot be written") || !strings.Contains(err.Error(), "no space left") {
			t.Errorf("the stop: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the stand-in did not stop")
	}
	// It plays no more of the script.
	if b := s.send(t, call{session: "a", stream: true, messages: []map[string]any{user("t")}}, nil); b.status == 200 {
		t.Errorf("a later call: %+v", b)
	}
}

func TestOtherPathsGetTheProvidersNotFound(t *testing.T) {
	s := start(t, twoSteps)
	resp, err := http.Get(s.srv.URL + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status %d", resp.StatusCode)
	}
}

func TestParseRefusesABadScript(t *testing.T) {
	for _, bad := range []string{
		`{"steps":[]}`,
		`{"steps":[{"bash":"x","text":"y"}]}`,
		`{"steps":[{}]}`,
		`{"steps":[{"text":"{{v}}"}]}`,
		`{"values":{"v":{"regex":"("}},"steps":[{"text":"{{v}}"}]}`,
		`{"values":{"v":{"step":1,"regex":"x"}},"steps":[{"bash":"a"},{"text":"{{v}}"}]}`,
		`{"steps":[{"text":"x","fail":{"as":"teapot"}}]}`,
		`{"steps":[{"text":"x"}],"extra":1}`,
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("Parse accepted %s", bad)
		}
	}
}

func TestHelloRunsSealabRealmShowThenAnswersOneLine(t *testing.T) {
	data, err := os.ReadFile("hello.json")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Steps) != 2 || s.Steps[0].Bash != "sealab realm show" || s.Steps[1].Text == "" ||
		strings.Contains(s.Steps[1].Text, "\n") || !strings.HasPrefix(s.Steps[1].Text, "stand-in") {
		t.Errorf("hello.json: %+v", s.Steps)
	}
}

// startWith starts a stand-in with several scripts and named keys.
func startWith(t *testing.T, keys []Key, scripts ...string) *standIn {
	t.Helper()
	var ss []*Script
	for i, text := range scripts {
		s, err := Parse([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		s.Name = "script" + strconv.Itoa(i)
		ss = append(ss, s)
	}
	rec := &syncBuffer{}
	srv := httptest.NewServer(New(ss, keys, rec, io.Discard))
	t.Cleanup(srv.Close)
	return &standIn{srv: srv, record: rec}
}

func TestEachConversationPlaysTheScriptThatMatchesItsTask(t *testing.T) {
	s := startWith(t, nil,
		`{"task":"run a child agent","steps":[{"bash":"echo parent"},{"text":"parent done"}]}`,
		`{"task":"name the instance","steps":[{"text":"child done"}]}`,
		`{"steps":[{"text":"any other task"}]}`)
	// Two conversations at once, each with its own script.
	parent := []map[string]any{user("Please run a child agent now.")}
	if a := s.send(t, call{session: "p", stream: true, messages: parent}, nil); a.command != "echo parent" {
		t.Errorf("the parent: %+v", a)
	}
	if a := s.send(t, call{session: "c", stream: true, messages: []map[string]any{user("Then name the instance.")}}, nil); a.text != "child done" {
		t.Errorf("the child: %+v", a)
	}
	parent = append(parent, assistantToolUse("t0"), toolResult("t0", "child done"))
	if a := s.send(t, call{session: "p", stream: true, messages: parent}, nil); a.text != "parent done" {
		t.Errorf("the parent's second step: %+v", a)
	}
	if a := s.send(t, call{session: "o", stream: true, messages: []map[string]any{user("something else")}}, nil); a.text != "any other task" {
		t.Errorf("a script with no task: %+v", a)
	}
	lines := s.record.lines(t)
	if got := []any{lines[0]["script"], lines[1]["script"], lines[2]["script"], lines[3]["script"]}; !slices.Equal(got, []any{"script0", "script1", "script0", "script2"}) {
		t.Errorf("the record's scripts: %v", got)
	}
	// With no script that matches, the call gets a text that says so.
	only := startWith(t, nil, `{"task":"never","steps":[{"text":"x"}]}`)
	if a := only.send(t, call{session: "x", stream: true, messages: []map[string]any{user("t")}}, nil); a.status != 200 || !strings.Contains(a.text, "stand-in: no script") {
		t.Errorf("no script: %+v", a)
	}
}

func TestAValueCanComeFromTheTask(t *testing.T) {
	s := startWith(t, nil, `{
		"values": {"label": {"task": true, "regex": "the label ([a-z-]+)"}, "id": {"step": 0, "regex": "^([a-z0-9]{8})$"}},
		"steps": [{"bash": "sealab task run --label {{label}} x"}, {"text": "child {{id}} of {{label}}"}]}`)
	m := []map[string]any{user("Start a realm with the label demo-sleeper, then stop it.")}
	if a := s.send(t, call{session: "a", stream: true, messages: m}, nil); a.command != "sealab task run --label demo-sleeper x" {
		t.Errorf("step 0: %+v", a)
	}
	m = append(m, assistantToolUse("t0"), toolResult("t0", "k3v9x2ma"))
	if a := s.send(t, call{session: "a", stream: true, messages: m}, nil); a.text != "child k3v9x2ma of demo-sleeper" {
		t.Errorf("step 1: %+v", a)
	}
	for _, bad := range []string{
		`{"values":{"v":{"task":true,"step":0,"regex":"x"}},"steps":[{"bash":"a"},{"text":"{{v}}"}]}`,
	} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("Parse accepted %s", bad)
		}
	}
}

func TestAStepThatHoldsAnswersAfterItsHold(t *testing.T) {
	s := start(t, `{"steps":[{"text":"after the hold","hold":0.6}]}`)
	began := time.Now()
	a := s.send(t, call{session: "a", stream: true, messages: []map[string]any{user("t")}}, nil)
	if took := time.Since(began); a.text != "after the hold" || took < 600*time.Millisecond {
		t.Errorf("%+v after %v", a, took)
	}
	// The record holds the call from its arrival, before the hold ends.
	s2 := start(t, `{"steps":[{"text":"x","hold":30}]}`)
	req, _ := http.NewRequest(http.MethodPost, s2.srv.URL+"/v1/messages", bytes.NewReader(call{session: "b", messages: []map[string]any{user("t")}}.body()))
	req.Header.Set("X-Api-Key", testKey)
	req.Header.Set("Anthropic-Version", "2023-06-01")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req.WithContext(ctx)); err == nil {
			resp.Body.Close()
		}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for s2.record.size() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if line := s2.record.lines(t); len(line) != 1 || line[0]["answer"] != "text" || line[0]["hold"] != 30.0 {
		t.Errorf("the record during a hold: %v", line)
	}
	cancel()
	<-done
	if _, err := Parse([]byte(`{"steps":[{"text":"x","hold":-1}]}`)); err == nil {
		t.Error("Parse accepted a hold below 0")
	}
}

func TestTheRecordNamesTheKeyThatACallCarries(t *testing.T) {
	keys := []Key{{Name: "main.key", Value: "made-up-main-1"}, {Name: "second.key", Value: "made-up-second-2"}}
	s := startWith(t, keys, twoSteps)
	for _, k := range []string{"made-up-main-1", "made-up-second-2", "sealab-placeholder"} {
		s.send(t, call{session: k, stream: true, messages: []map[string]any{user("t")}}, map[string]string{"X-Api-Key": k})
	}
	raw := s.record.String()
	if strings.Contains(raw, "made-up-main-1") || strings.Contains(raw, "made-up-second-2") {
		t.Fatalf("the record holds a key: %s", raw)
	}
	var got []string
	for _, line := range s.record.lines(t) {
		c := line["headers"].(map[string]any)["x-api-key"].([]any)[0].(map[string]any)
		got = append(got, fmt.Sprint(c["expected"], " ", c["key"]))
	}
	if want := []string{"true main.key", "true second.key", "false <nil>"}; !slices.Equal(got, want) {
		t.Errorf("the keys: %q", got)
	}
}

// The made-up credentials of TestACredentialPassesOnlyInTheFormOfItsKind.
var kindKeys = []Key{
	{Name: "main.key", Value: "made-up-main-1", Kind: KindKey},
	{Name: "second.key", Value: "made-up-second-2", Kind: KindToken},
}

func TestACredentialPassesOnlyInTheFormOfItsKind(t *testing.T) {
	const beta = "claude-code-20250219,oauth-2025-04-20"
	for _, c := range []struct {
		name   string
		header map[string]string
		status int
		// auth is the record's auth: the header, the key, its kind, the
		// beta, and whether the call passed.
		auth string
	}{
		{"an API key as x-api-key", map[string]string{"X-Api-Key": "made-up-main-1"}, 200, "x-api-key main.key key false true"},
		{"an API key as x-api-key, with the beta", map[string]string{"X-Api-Key": "made-up-main-1", "Anthropic-Beta": beta}, 200, "x-api-key main.key key true true"},
		{"a token as a bearer token with the beta", map[string]string{"Authorization": "Bearer made-up-second-2", "Anthropic-Beta": beta}, 200, "authorization second.key token true true"},
		{"a token with the beta in a second line", map[string]string{"Authorization": "Bearer made-up-second-2", "Anthropic-Beta": "a-beta, oauth-2025-04-20 "}, 200, "authorization second.key token true true"},
		{"a token without the beta", map[string]string{"Authorization": "Bearer made-up-second-2", "Anthropic-Beta": "claude-code-20250219"}, 401, "authorization second.key token false false"},
		{"a token as x-api-key", map[string]string{"X-Api-Key": "made-up-second-2", "Anthropic-Beta": beta}, 401, "x-api-key second.key token true false"},
		{"an API key as a bearer token", map[string]string{"Authorization": "Bearer made-up-main-1", "Anthropic-Beta": beta}, 401, "authorization main.key key true false"},
		{"a token without its scheme", map[string]string{"Authorization": "made-up-second-2", "Anthropic-Beta": beta}, 401, "authorization second.key token true false"},
		{"an unknown API key", map[string]string{"X-Api-Key": "sealab-placeholder-not-a-key"}, 401, "x-api-key   false false"},
		{"an unknown token", map[string]string{"Authorization": "Bearer sealab-placeholder-not-a-key", "Anthropic-Beta": beta}, 401, "authorization   true false"},
		{"no credential", map[string]string{"X-Api-Key": ""}, 401, "none   false false"},
		{"two credentials", map[string]string{"X-Api-Key": "made-up-main-1", "Authorization": "Bearer made-up-second-2", "Anthropic-Beta": beta}, 401, "several   true false"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := startWith(t, kindKeys, twoSteps)
			a := s.send(t, call{session: "a", stream: true, messages: []map[string]any{user("t")}}, c.header)
			if a.status != c.status {
				t.Errorf("status %d, want %d: %+v", a.status, c.status, a)
			}
			if c.status == 401 {
				if a.errorType != "authentication_error" || !strings.HasPrefix(a.message, "stand-in: ") {
					t.Errorf("the 401 is not in the provider's format: %+v", a)
				}
				if !strings.HasPrefix(a.header.Get("Request-Id"), "req_standin_") {
					t.Errorf("the 401 has the request id %q", a.header.Get("Request-Id"))
				}
			} else if a.command != "sealab service list" {
				t.Errorf("the call that passed does not play its step: %+v", a)
			}
			raw := s.record.String()
			if strings.Contains(raw, "made-up-main-1") || strings.Contains(raw, "made-up-second-2") || strings.Contains(raw, "sealab-placeholder") {
				t.Fatalf("the record holds a credential: %s", raw)
			}
			lines := s.record.lines(t)
			if len(lines) != 1 {
				t.Fatalf("the record has %d lines", len(lines))
			}
			au, _ := lines[0]["auth"].(map[string]any)
			str := func(k string) string { v, _ := au[k].(string); return v }
			got := fmt.Sprint(str("header"), " ", str("key"), " ", str("kind"), " ", au["beta"], " ", au["passed"])
			if got != c.auth {
				t.Errorf("the record's auth is %q, want %q", got, c.auth)
			}
			if want := map[int]string{200: "bash", 401: "unauthorized"}[c.status]; lines[0]["answer"] != want {
				t.Errorf("the record's answer is %v, want %s", lines[0]["answer"], want)
			}
		})
	}
}

func TestTheRecordNamesTheKeyOfABearerToken(t *testing.T) {
	s := startWith(t, kindKeys, twoSteps)
	s.send(t, call{session: "a", stream: true, messages: []map[string]any{user("t")}}, map[string]string{"Authorization": "Bearer made-up-second-2", "Anthropic-Beta": "oauth-2025-04-20"})
	c := s.record.lines(t)[0]["headers"].(map[string]any)["authorization"].([]any)[0].(map[string]any)
	if c["expected"] != true || c["key"] != "second.key" || c["scheme"] != "Bearer" || c["length"] != float64(len("Bearer made-up-second-2")) {
		t.Errorf("the credential of the record: %v", c)
	}
}

// TestACallWithNoVersionGetsTheProvidersRefusal: the provider refuses a call
// with no header anthropic-version, after its check of the credential, and a
// call by hand, such as one of curl, sends no such header.
func TestACallWithNoVersionGetsTheProvidersRefusal(t *testing.T) {
	m := []map[string]any{user("t")}
	s := start(t, twoSteps)
	a := s.send(t, call{session: "a", stream: true, messages: m}, map[string]string{"Anthropic-Version": ""})
	if a.status != http.StatusBadRequest || a.errorType != "invalid_request_error" || a.message != "anthropic-version: header is required" {
		t.Errorf("a call with no version: %+v", a)
	}
	if !strings.HasPrefix(a.requestID, "req_standin_") || a.header.Get("Request-Id") != a.requestID {
		t.Errorf("the request id is %q in the body and %q in the header", a.requestID, a.header.Get("Request-Id"))
	}
	lines := s.record.lines(t)
	if len(lines) != 1 || lines[0]["answer"] != "no-version" {
		t.Errorf("the record: %v", lines)
	}
	// The script did not play: the next call with the version gets step 0.
	if b := s.send(t, call{session: "a", stream: true, messages: m}, nil); b.status != 200 || b.command != "sealab service list" {
		t.Errorf("the call with the version: %+v", b)
	}
	// The credential comes first: an unknown key with no version gets 401.
	if c := s.send(t, call{session: "b", stream: true, messages: m}, map[string]string{"X-Api-Key": "sealab-placeholder-not-a-key", "Anthropic-Version": ""}); c.status != http.StatusUnauthorized {
		t.Errorf("an unknown key with no version: %+v", c)
	}
	// A stand-in that checks no credential still needs the version.
	n := startWith(t, nil, twoSteps)
	if d := n.send(t, call{session: "c", stream: true, messages: m}, map[string]string{"X-Api-Key": "", "Anthropic-Version": ""}); d.status != http.StatusBadRequest {
		t.Errorf("no key and no version: %+v", d)
	}
}

func TestAStandInWithNoKeyChecksNoCredential(t *testing.T) {
	s := startWith(t, nil, twoSteps)
	a := s.send(t, call{session: "a", stream: true, messages: []map[string]any{user("t")}}, map[string]string{"X-Api-Key": ""})
	if a.status != 200 {
		t.Errorf("a call without a credential: %+v", a)
	}
}

// TestAKeyOfTheKindAutoHasTheKindOfItsPrefix: the stand-in reads the kind of
// a key of --auto from its prefix, as the demo needs when it runs a made-up
// key of the kind auto and does not read the key itself.
func TestAKeyOfTheKindAutoHasTheKindOfItsPrefix(t *testing.T) {
	const beta = "oauth-2025-04-20"
	keys := []Key{
		{Name: "api.key", Value: "sk-ant-api03-made-up-1", Kind: KindAuto},
		{Name: "oat.key", Value: "sk-ant-oat01-made-up-2", Kind: KindAuto},
		{Name: "other.key", Value: "sk-ant-sid01-made-up-3", Kind: KindAuto},
	}
	for _, c := range []struct {
		name   string
		header map[string]string
		auth   string
	}{
		{"sk-ant-api as x-api-key", map[string]string{"X-Api-Key": "sk-ant-api03-made-up-1"}, "x-api-key api.key key true"},
		{"sk-ant-api as a bearer token", map[string]string{"Authorization": "Bearer sk-ant-api03-made-up-1", "Anthropic-Beta": beta}, "authorization api.key key false"},
		{"sk-ant-oat as a bearer token", map[string]string{"Authorization": "Bearer sk-ant-oat01-made-up-2", "Anthropic-Beta": beta}, "authorization oat.key token true"},
		{"sk-ant-oat as x-api-key", map[string]string{"X-Api-Key": "sk-ant-oat01-made-up-2"}, "x-api-key oat.key token false"},
		{"another prefix as x-api-key", map[string]string{"X-Api-Key": "sk-ant-sid01-made-up-3"}, "x-api-key other.key none false"},
		{"another prefix as a bearer token", map[string]string{"Authorization": "Bearer sk-ant-sid01-made-up-3", "Anthropic-Beta": beta}, "authorization other.key none false"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := startWith(t, keys, twoSteps)
			s.send(t, call{session: "a", stream: true, messages: []map[string]any{user("t")}}, c.header)
			lines := s.record.lines(t)
			au, _ := lines[0]["auth"].(map[string]any)
			str := func(k string) string { v, _ := au[k].(string); return v }
			if got := fmt.Sprint(str("header"), " ", str("key"), " ", str("kind"), " ", au["passed"]); got != c.auth {
				t.Errorf("the record's auth is %q, want %q", got, c.auth)
			}
			if strings.Contains(s.record.String(), "made-up-") {
				t.Errorf("the record holds a credential: %s", s.record.String())
			}
		})
	}
}

// TestKeysInTwoDirectoriesHaveTwoNames checks the layout of the inference
// service, in which each key is the file key in a directory of its own: the
// record must tell two such keys apart.
func TestKeysInTwoDirectoriesHaveTwoNames(t *testing.T) {
	var files []Key
	for i, name := range []string{"main", "second"} {
		dir := filepath.Join(t.TempDir(), name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(dir, "key")
		if err := os.WriteFile(p, []byte(fmt.Sprintf("made-up-%d\n", i)), 0o600); err != nil {
			t.Fatal(err)
		}
		files = append(files, Key{Name: p, Kind: KindKey})
	}
	keys, err := loadKeys(files)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 2 || keys[0].Name == keys[1].Name || keys[0].Name != files[0].Name || keys[0].Value != "made-up-0" {
		t.Fatalf("the keys are %+v, want two names, each the path of its file", keys)
	}
}
