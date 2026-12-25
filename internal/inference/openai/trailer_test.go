package openai

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// A provider can be a program behind another Linker, which states facts in its
// trailer. The service drops the trailers of a provider: its answer states its
// own count alone, so that no token counts twice.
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
			w.Header().Set(http.TrailerPrefix+service.FactsTrailer, "gen_ai.usage.output_tokens=999")
			w.Header().Set(http.TrailerPrefix+"X-Other", "other")
		}))
		t.Cleanup(up.Close)
		resp := start(t, up.URL).call(t, context.Background(), nil, "{}")
		body, facts := trailerOf(t, resp)
		if body != c.body || facts != c.want || len(resp.Trailer) > 1 || resp.Trailer.Get("X-Other") != "" {
			t.Errorf("%s: the answer is %q with the facts %q and the trailer %v", what, body, facts, resp.Trailer)
		}
	}
}
