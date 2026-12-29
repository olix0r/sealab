package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestFactsAddLeavesOutWhatBreaksARule(t *testing.T) {
	f := &Facts{}
	for _, c := range []struct {
		k, v string
		ok   bool
	}{
		{"a", "1", true},
		{"BAD", "1", false},
		{"sealab.x", "1", false},
		{"http.response.status_code", "200", false},
		{"b", "has space", false},
		{"b", "", false},
		{"a", "2", false},
		{"c.d", "x/y@z", true},
	} {
		if got := f.Add(c.k, c.v); got != c.ok {
			t.Errorf("Add(%q, %q) = %v", c.k, c.v, got)
		}
	}
	var nilFacts *Facts
	if nilFacts.Add("a", "1") {
		t.Error("Add on nil keeps a pair")
	}
	if want := []Fact{{"a", "1"}, {"c.d", "x/y@z"}}; !slices.Equal(f.pairs, want) {
		t.Fatalf("the list is %v; want %v", f.pairs, want)
	}
}

func TestFactsAddStopsAtTheCountAndTheSize(t *testing.T) {
	f := &Facts{}
	for i := range 16 {
		if !f.Add("k"+string(rune('a'+i)), "v") {
			t.Fatalf("pair %d is left out", i)
		}
	}
	if f.Add("z", "v") {
		t.Error("a 17th pair is kept")
	}
	f = &Facts{}
	for i := range 15 {
		if !f.Add("k"+string(rune('a'+i)), strings.Repeat("v", 128)) {
			t.Fatalf("pair %d is left out", i)
		}
	}
	// 15 pairs of 2+1+128 bytes and 14 commas: 1979. The 16th pair, with its comma, fits at 66 bytes.
	if f.Add("z", strings.Repeat("v", 67)) {
		t.Error("a list of 2049 bytes is kept")
	}
	if !f.Add("z", strings.Repeat("v", 66)) {
		t.Error("a list of 2048 bytes is left out")
	}
	if f.size != 2048 {
		t.Errorf("the size is %d", f.size)
	}
}

func TestFactsOfIsNilOutsideACall(t *testing.T) {
	if FactsOf(context.Background()) != nil {
		t.Fatal("FactsOf has a list outside a call")
	}
}

type factsOut struct {
	Word string `json:"word"`
}

func factsServer(t *testing.T, streamH http.HandlerFunc) *httptest.Server {
	s := Service{
		Name:        "test.Facts",
		Description: "States facts.",
		Endpoints: []Endpoint{
			{
				Name:        "Say",
				Description: "Returns the word, and states facts.",
				Call: Typed(func(ctx context.Context, in echoIn) (factsOut, error) {
					FactsOf(ctx).Add("gen_ai.usage.input_tokens", "12")
					FactsOf(ctx).Add("model", "x-1")
					if in.Word == "" {
						return factsOut{}, Errorf(Unavailable, "down")
					}
					return factsOut{Word: in.Word}, nil
				}),
			},
			{
				Name:        "Quiet",
				Description: "States nothing.",
				Call: Typed(func(ctx context.Context, in echoIn) (factsOut, error) {
					return factsOut{Word: in.Word}, nil
				}),
			},
			{Name: "Raw", Description: "Streams.", Call: Stream(streamH)},
		},
	}
	srv := httptest.NewServer(Handler(s))
	t.Cleanup(srv.Close)
	return srv
}

func postFacts(t *testing.T, srv *httptest.Server, path, body string) (*http.Response, string) {
	t.Helper()
	r, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(body))
	r.Header.Set(ScopeHeader, "/")
	resp, err := srv.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
}

// The facts of a call go in the server's span alone: no answer carries them,
// typed or of a stream, flushed or not. Each answer keeps its length.
func TestNoAnswerCarriesTheFacts(t *testing.T) {
	stream := func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		FactsOf(r.Context()).Add("upstream.status_code", "200")
		w.Write([]byte("part"))
		if r.URL.RawQuery == "flush" {
			http.NewResponseController(w).Flush()
		}
	}
	srv := factsServer(t, stream)
	for _, c := range []struct {
		path, body string
		status     int
		answer     string
	}{
		{"/test.Facts/Say", `{"word":"hi"}`, 200, `{"word":"hi"}` + "\n"},
		{"/test.Facts/Say", `{"word":""}`, 503, `{"code":"unavailable","message":"down"}` + "\n"},
		{"/test.Facts/Quiet", `{"word":"hi"}`, 200, `{"word":"hi"}` + "\n"},
		{"/test.Facts/Raw", "in", 200, "part"},
		{"/test.Facts/Raw?flush", "in", 200, "part"},
	} {
		resp, body := postFacts(t, srv, c.path, c.body)
		if resp.StatusCode != c.status || body != c.answer {
			t.Errorf("%s: answer %d %q", c.path, resp.StatusCode, body)
		}
		if len(resp.Trailer) != 0 {
			t.Errorf("%s: the trailer is %v", c.path, resp.Trailer)
		}
		if c.path != "/test.Facts/Raw?flush" && resp.ContentLength != int64(len(body)) {
			t.Errorf("%s: the length is %d", c.path, resp.ContentLength)
		}
	}
}

func TestValidFactKeepsTheRules(t *testing.T) {
	for _, c := range []struct {
		key, value string
		want       bool
	}{
		{"gen_ai.usage.input_tokens", "42", true},
		{"gen_ai.response.model", "claude-sonnet-5-5", true},
		{strings.Repeat("k", 64), strings.Repeat("v", 128), true},
		{"a.b_c9", "Az09._-:/@", true},
		{"http.response.status", "200", true},
		{"", "1", false},
		{"A", "1", false},
		{".a", "1", false},
		{"a.", "1", false},
		{"a..b", "1", false},
		{"a-b", "1", false},
		{strings.Repeat("k", 65), "1", false},
		{"sealab.facts_dropped", "1", false},
		{"http.response.status_code", "200", false},
		{"a", "", false},
		{"a", "x,y", false},
		{"a", "x=y", false},
		{"a", "x y", false},
		{"a", `"x"`, false},
		{"a", "é", false},
		{"a", strings.Repeat("v", 129), false},
	} {
		if got := ValidFact(c.key, c.value); got != c.want {
			t.Errorf("ValidFact(%q, %q) = %v, want %v", c.key, c.value, got, c.want)
		}
	}
}
