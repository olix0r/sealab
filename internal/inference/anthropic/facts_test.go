package anthropic

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/inference/inferencetest"
)

// The keys of the facts: the vocabulary of a model call that the
// service states.
var vocabulary = map[string]bool{
	"gen_ai.response.model":                 true,
	"gen_ai.usage.input_tokens":             true,
	"gen_ai.usage.cache_read.input_tokens":  true,
	"gen_ai.usage.cache_write.input_tokens": true,
	"gen_ai.usage.output_tokens":            true,
}

const plainAnswer = `{"type":"message","model":"claude-test","content":[{"type":"text","text":"hello"}],` +
	`"usage":{"input_tokens":12,"cache_read_input_tokens":30,"cache_creation_input_tokens":null,"output_tokens":5}}`

const streamAnswer = "event: message_start\n" +
	`data: {"type":"message_start","message":{"model":"claude-test","usage":{"input_tokens":12,"cache_read_input_tokens":30,"output_tokens":1}}}` + "\n\n" +
	"event: ping\ndata: {\"type\":\"ping\"}\n\n" +
	"event: message_delta\n" +
	`data: {"type":"message_delta","delta":{},"usage":{"output_tokens":5}}` + "\n\n"

const wantFacts = "gen_ai.response.model=claude-test,gen_ai.usage.input_tokens=42,gen_ai.usage.cache_read.input_tokens=30,gen_ai.usage.output_tokens=5"

// answerWith makes a stand-in that answers with body of the media type ct.
func answerWith(t *testing.T, status int, ct, body string) *recorder {
	return newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(status)
		io.WriteString(w, body)
	})
}

// answerOf reads the answer to its end and returns the body, and the facts that
// the service states on the line of the call. The answer has no trailer.
func answerOf(t *testing.T, in *instance, resp *http.Response) (string, string) {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("the body: %v", err)
	}
	if len(resp.Trailer) != 0 {
		t.Errorf("the answer has the trailer %v", resp.Trailer)
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	facts := inferencetest.Facts(in.log.String())
	for _, f := range strings.Split(facts, ",") {
		if key, _, _ := strings.Cut(f, "="); f != "" && !vocabulary[key] {
			t.Errorf("the line states the key %q", key)
		}
	}
	return string(b), facts
}

func TestAPlainAnswerStatesItsCountOnTheLine(t *testing.T) {
	rec := answerWith(t, 200, "application/json", plainAnswer)
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
	if resp.ContentLength != -1 || resp.Header.Get("Content-Length") != "" {
		t.Errorf("the answer has a length: %d %q", resp.ContentLength, resp.Header.Get("Content-Length"))
	}
	body, facts := answerOf(t, in, resp)
	if body != plainAnswer {
		t.Errorf("the body is %q", body)
	}
	if facts != wantFacts {
		t.Errorf("the facts are %q, want %q", facts, wantFacts)
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	for _, want := range strings.Split(wantFacts, ",") {
		if !strings.Contains(in.log.String(), want) {
			t.Errorf("the line lacks %q: %s", want, in.log)
		}
	}
	if strings.Contains(in.log.String(), "no_count") {
		t.Errorf("the line has no_count: %s", in.log)
	}
}

func TestAStreamStatesItsCountOnTheLine(t *testing.T) {
	rec := answerWith(t, 200, "text/event-stream; charset=utf-8", streamAnswer)
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader(`{"stream":true}`))
	body, facts := answerOf(t, in, resp)
	if body != streamAnswer {
		t.Errorf("the body is %q", body)
	}
	if facts != wantFacts {
		t.Errorf("the facts are %q, want %q", facts, wantFacts)
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if !strings.Contains(in.log.String(), "gen_ai.usage.output_tokens=5") {
		t.Errorf("the line lacks the output: %s", in.log)
	}
}

func TestARefusalKeepsItsLengthAndStatesNoCount(t *testing.T) {
	const refusal = `{"type":"error","error":{"type":"rate_limit_error","message":"slow down"},"usage":{"input_tokens":1}}`
	rec := answerWith(t, 429, "application/json", refusal)
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
	if resp.ContentLength != int64(len(refusal)) {
		t.Errorf("the length is %d, want %d", resp.ContentLength, len(refusal))
	}
	body, facts := answerOf(t, in, resp)
	if body != refusal || facts != "" {
		t.Errorf("the answer is %q with the facts %q", body, facts)
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if !strings.Contains(in.log.String(), `no_count="the status of the answer is not 2xx"`) {
		t.Errorf("the line lacks its cause: %s", in.log)
	}
}

func TestACompressedAnswerPassesAsItIsAndStatesNoCount(t *testing.T) {
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	io.WriteString(zw, plainAnswer)
	zw.Close()
	rec := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Type", "application/json")
		w.Write(zipped.Bytes())
	})
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
	body, facts := answerOf(t, in, resp)
	if body != zipped.String() || facts != "" {
		t.Errorf("the answer is %q with the facts %q", body, facts)
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if !strings.Contains(in.log.String(), `no_count="the answer is compressed"`) {
		t.Errorf("the line lacks its cause: %s", in.log)
	}
}

func TestAnAnswerWithNoCountSaysSoOnTheLine(t *testing.T) {
	rec := answerWith(t, 200, "application/json", `{"type":"message"}`)
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
	body, facts := answerOf(t, in, resp)
	if body != `{"type":"message"}` || facts != "" {
		t.Errorf("the answer is %q with the facts %q", body, facts)
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if !strings.Contains(in.log.String(), "no_count=") || strings.Contains(in.log.String(), `"type"`) {
		t.Errorf("the line is %s", in.log)
	}
}

func TestAModelNameThatTheFactsRefuseIsNotOnTheLine(t *testing.T) {
	body := `{"model":"bad model, with=secret text","usage":{"input_tokens":3,"output_tokens":4}}`
	rec := answerWith(t, 200, "application/json", body)
	in := start(t, rec.srv.URL, keyFile(t, testKey, 0o600))
	resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
	_, facts := answerOf(t, in, resp)
	if want := "gen_ai.usage.input_tokens=3,gen_ai.usage.output_tokens=4"; facts != want {
		t.Errorf("the facts are %q, want %q", facts, want)
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if strings.Contains(in.log.String(), "secret") || strings.Contains(in.log.String(), "gen_ai.response.model") {
		t.Errorf("the line holds the refused name: %s", in.log)
	}
	if !strings.Contains(in.log.String(), "gen_ai.usage.input_tokens=3") {
		t.Errorf("the line lacks the counts: %s", in.log)
	}
}
