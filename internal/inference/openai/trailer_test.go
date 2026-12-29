package openai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The service drops the trailers of a provider, and states the count that it
// reads in the answer alone.
func TestTheTrailersOfAProviderAreDropped(t *testing.T) {
	for what, c := range map[string]struct{ body, want string }{
		"an answer with a count": {plainAnswer, wantFacts},
		"an answer with none":    {`{"id":"resp_1"}`, ""},
	} {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, c.body)
			w.(http.Flusher).Flush()
			w.Header().Set(http.TrailerPrefix+"X-Other", "other")
		}))
		t.Cleanup(up.Close)
		in := start(t, up.URL)
		resp := in.call(t, context.Background(), nil, "{}")
		body, facts := answerOf(t, in, resp)
		if body != c.body || facts != c.want {
			t.Errorf("%s: the answer is %q with the facts %q", what, body, facts)
		}
	}
}
