package openai

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// The keys that the trailer may hold: the vocabulary of a model call that the
// service states.
var vocabulary = map[string]bool{
	"gen_ai.response.model":                 true,
	"gen_ai.usage.input_tokens":             true,
	"gen_ai.usage.cache_read.input_tokens":  true,
	"gen_ai.usage.cache_write.input_tokens": true,
	"gen_ai.usage.output_tokens":            true,
}

const plainAnswer = `{"id":"resp_1","model":"gpt-test","output":[{"type":"message","content":[{"text":"hello"}]}],` +
	`"usage":{"input_tokens":50,"output_tokens":6,"total_tokens":56,"input_tokens_details":{"cached_tokens":8,"cache_write_tokens":3}}}`

const streamAnswer = `data: {"type":"response.created","response":{"model":"early","usage":null}}` + "\n\n" +
	`data: {"type":"response.output_text.delta","delta":"hi"}` + "\n\n" +
	`data: {"type":"response.completed","response":{"model":"gpt-test","usage":{"input_tokens":50,"output_tokens":6,"input_tokens_details":{"cached_tokens":8,"cache_write_tokens":3}}}}` + "\n\n"

const wantFacts = "gen_ai.response.model=gpt-test,gen_ai.usage.input_tokens=50,gen_ai.usage.cache_read.input_tokens=8,gen_ai.usage.cache_write.input_tokens=3,gen_ai.usage.output_tokens=6"

// answerWith makes a stand-in that answers with body of the media type ct.
func answerWith(t *testing.T, status int, ct, body string, header ...string) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		for i := 0; i+1 < len(header); i += 2 {
			w.Header().Set(header[i], header[i+1])
		}
		w.Header().Set("Content-Type", ct)
		if w.Header().Get("Content-Encoding") == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// trailerOf reads the answer to its end and returns the body and the facts of
// the trailer, as a string.
func trailerOf(t *testing.T, resp *http.Response) (string, string) {
	t.Helper()
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatalf("the body: %v", err)
	}
	facts, err := service.ReadFacts(resp.Trailer)
	if err != nil {
		t.Fatalf("the trailer: %v", err)
	}
	var parts []string
	for _, f := range facts {
		if !vocabulary[f.Key] {
			t.Errorf("the trailer holds the key %q", f.Key)
		}
		parts = append(parts, f.Key+"="+f.Value)
	}
	return string(b), strings.Join(parts, ",")
}

func TestAPlainAnswerStatesItsCountInTheTrailerAndOnTheLine(t *testing.T) {
	srv := answerWith(t, 200, "application/json", plainAnswer)
	in := start(t, srv.URL)
	resp := in.call(t, context.Background(), codexHeaders(), "{}")
	if resp.ContentLength != -1 || resp.Header.Get("Content-Length") != "" {
		t.Errorf("the answer has a length: %d %q", resp.ContentLength, resp.Header.Get("Content-Length"))
	}
	body, facts := trailerOf(t, resp)
	if body != plainAnswer || facts != wantFacts {
		t.Errorf("the body is %q and the facts %q", body, facts)
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	for _, want := range strings.Split(wantFacts, ",") {
		if !strings.Contains(in.log.String(), want) {
			t.Errorf("the line lacks %q: %s", want, in.log)
		}
	}
}

func TestAStreamIsReadAtResponseCompletedOnly(t *testing.T) {
	srv := answerWith(t, 200, "text/event-stream", streamAnswer)
	in := start(t, srv.URL)
	resp := in.call(t, context.Background(), codexHeaders(), `{"stream":true}`)
	body, facts := trailerOf(t, resp)
	if body != streamAnswer || facts != wantFacts {
		t.Errorf("the body is %q and the facts %q", body, facts)
	}
}

func TestAStreamWithoutResponseCompletedStatesNoCount(t *testing.T) {
	cut := strings.SplitAfter(streamAnswer, "\n\n")[0]
	srv := answerWith(t, 200, "text/event-stream", cut)
	in := start(t, srv.URL)
	resp := in.call(t, context.Background(), codexHeaders(), `{"stream":true}`)
	body, facts := trailerOf(t, resp)
	if body != cut || facts != "" || len(resp.Trailer) != 0 {
		t.Errorf("the body is %q, the facts %q and the trailer %v", body, facts, resp.Trailer)
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if !strings.Contains(in.log.String(), "no_count=") {
		t.Errorf("the line lacks no_count: %s", in.log)
	}
}

func TestARefusalKeepsItsLengthAndStatesNoCount(t *testing.T) {
	const refusal = `{"error":{"type":"rate_limit_exceeded"},"usage":{"input_tokens":1}}`
	srv := answerWith(t, 429, "application/json", refusal)
	in := start(t, srv.URL)
	resp := in.call(t, context.Background(), codexHeaders(), "{}")
	if resp.ContentLength != int64(len(refusal)) {
		t.Errorf("the length is %d, want %d", resp.ContentLength, len(refusal))
	}
	body, facts := trailerOf(t, resp)
	if body != refusal || facts != "" || len(resp.Trailer) != 0 {
		t.Errorf("the answer is %q with the facts %q and the trailer %v", body, facts, resp.Trailer)
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if !strings.Contains(in.log.String(), `no_count="the status of the answer is not 2xx"`) {
		t.Errorf("the line lacks its cause: %s", in.log)
	}
}

func TestACallerReachesTheProviderWithIdentity(t *testing.T) {
	for name, accept := range map[string]string{"gzip": "zstd,gzip", "none": ""} {
		t.Run(name, func(t *testing.T) {
			var got []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				got = r.Header.Values("Accept-Encoding")
				io.WriteString(w, plainAnswer)
			}))
			t.Cleanup(srv.Close)
			in := start(t, srv.URL)
			h := codexHeaders()
			if accept == "" {
				h.Del("Accept-Encoding")
			}
			resp := in.call(t, context.Background(), h, "{}")
			if _, facts := trailerOf(t, resp); facts != wantFacts {
				t.Errorf("the facts are %q", facts)
			}
			if len(got) != 1 || got[0] != "identity" {
				t.Errorf("the provider got Accept-Encoding %q, want identity", got)
			}
		})
	}
}

func TestACompressedAnswerPassesAsItIsAndStatesNoCount(t *testing.T) {
	var zipped bytes.Buffer
	zw := gzip.NewWriter(&zipped)
	io.WriteString(zw, plainAnswer)
	zw.Close()
	srv := answerWith(t, 200, "application/json", zipped.String(), "Content-Encoding", "gzip")
	in := start(t, srv.URL)
	resp := in.call(t, context.Background(), codexHeaders(), "{}")
	body, facts := trailerOf(t, resp)
	if body != zipped.String() || facts != "" || len(resp.Trailer) != 0 {
		t.Errorf("the answer is %q with the facts %q and the trailer %v", body, facts, resp.Trailer)
	}
	waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
	if !strings.Contains(in.log.String(), `no_count="the answer is compressed"`) {
		t.Errorf("the line lacks its cause: %s", in.log)
	}
}

func TestAModelNameThatTheFactsRefuseIsOnNeitherTrailerNorLine(t *testing.T) {
	body := `{"model":"bad model, with=secret text","usage":{"input_tokens":3,"output_tokens":4}}`
	srv := answerWith(t, 200, "application/json", body)
	in := start(t, srv.URL)
	resp := in.call(t, context.Background(), codexHeaders(), "{}")
	_, facts := trailerOf(t, resp)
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
