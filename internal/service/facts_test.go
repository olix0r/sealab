package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// fullList returns a list of 16 pairs that has n bytes, with values of at
// most 128 bytes, for n from 63 to 2288.
func fullList(n int) string {
	p := make([]string, 16)
	extra := n - (16*4 + 15)
	for i := range p {
		pad := min(extra, 127)
		extra -= pad
		p[i] = "k" + string(rune('a'+i)) + "=v" + strings.Repeat("v", pad)
	}
	return strings.Join(p, ",")
}

func TestReadFactsRefusesEachBrokenRule(t *testing.T) {
	pairs := func(n int) string {
		var p []string
		for i := range n {
			p = append(p, "k"+strconv.Itoa(i)+"=v")
		}
		return strings.Join(p, ",")
	}
	for name, v := range map[string]string{
		"empty":            "",
		"no equals":        "a",
		"empty pair":       "a=b,",
		"empty key":        "=b",
		"empty value":      "a=",
		"key upper case":   "A=b",
		"key leading dot":  ".a=b",
		"key trailing dot": "a.=b",
		"key double dot":   "a..b=c",
		"key dash":         "a-b=c",
		"key 65 bytes":     strings.Repeat("k", 65) + "=v",
		"sealab key":       "sealab.facts_dropped=1",
		"status key":       "http.response.status_code=200",
		"value 129 bytes":  "a=" + strings.Repeat("v", 129),
		"value quote":      `a="b"`,
		"value equals":     "a=b=c",
		"value non-ASCII":  "a=é",
		"space":            "a=b, c=d",
		"key twice":        "a=b,a=c",
		"17 pairs":         pairs(17),
		"2049 bytes":       fullList(2049),
	} {
		_, err := ReadFacts(http.Header{FactsTrailer: {v}})
		if err == nil {
			t.Errorf("%s: %q is read", name, v)
		}
	}
	if _, err := ReadFacts(http.Header{FactsTrailer: {"a=b", "c=d"}}); err == nil {
		t.Error("two values are read")
	}
}

func TestReadFactsReadsTheBounds(t *testing.T) {
	if f, err := ReadFacts(http.Header{}); f != nil || err != nil {
		t.Fatalf("no trailer: %v, %v", f, err)
	}
	var p []string
	for i := range 16 {
		p = append(p, "k"+strconv.Itoa(i)+"=v")
	}
	for name, v := range map[string]string{
		"key 64 bytes":   strings.Repeat("k", 64) + "=v",
		"value 128":      "a=" + strings.Repeat("v", 128),
		"16 pairs":       strings.Join(p, ","),
		"all characters": "a.b_c9=Az09._-:/@",
		"one dot":        "http.response.status=200",
	} {
		if _, err := ReadFacts(http.Header{FactsTrailer: {v}}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	v := fullList(2048)
	if _, err := ReadFacts(http.Header{FactsTrailer: {v}}); err != nil {
		t.Errorf("2048 bytes: %v", err)
	}
	if _, err := ReadFacts(http.Header{FactsTrailer: {fullList(2049)}}); err == nil {
		t.Error("2049 bytes are read")
	}
}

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
	got, err := ReadFacts(http.Header{FactsTrailer: {f.encode()}})
	if want := []Fact{{"a", "1"}, {"c.d", "x/y@z"}}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("read %v, %v; want %v", got, err, want)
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
	if len(f.encode()) != 2048 || f.size != 2048 {
		t.Errorf("the list has %d bytes, size %d", len(f.encode()), f.size)
	}
	if _, err := ReadFacts(http.Header{FactsTrailer: {f.encode()}}); err != nil {
		t.Error(err)
	}
}

func TestFactsOfIsNilOutsideACall(t *testing.T) {
	if FactsOf(context.Background()) != nil {
		t.Fatal("FactsOf has a list outside a call")
	}
}

func TestAddAllStatesTheFactsOfSharedWorkInEachCall(t *testing.T) {
	work := WithFacts(context.Background())
	FactsOf(work).Add("a", "1")
	FactsOf(work).Add("b", "2")
	for range 2 {
		f := &Facts{}
		f.Add("a", "0")
		f.AddAll(FactsOf(work))
		f.AddAll(nil)
		if got := f.encode(); got != "a=0,b=2" {
			t.Errorf("the facts are %q", got)
		}
	}
	(*Facts)(nil).AddAll(FactsOf(work))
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
			{Name: "Duplex", Description: "Streams.", Call: Duplex(streamH)},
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

func wantFacts(t *testing.T, resp *http.Response, want []Fact) {
	t.Helper()
	got, err := ReadFacts(resp.Trailer)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("trailer %v: facts %v, %v; want %v", resp.Trailer, got, err, want)
	}
}

func TestATypedAnswerCarriesTheFacts(t *testing.T) {
	srv := factsServer(t, nil)
	resp, body := postFacts(t, srv, "/test.Facts/Say", `{"word":"hi"}`)
	if resp.StatusCode != 200 || body != `{"word":"hi"}`+"\n" {
		t.Fatalf("answer %d %q", resp.StatusCode, body)
	}
	wantFacts(t, resp, []Fact{{"gen_ai.usage.input_tokens", "12"}, {"model", "x-1"}})
}

func TestATypedErrorCarriesTheFacts(t *testing.T) {
	srv := factsServer(t, nil)
	resp, body := postFacts(t, srv, "/test.Facts/Say", `{"word":""}`)
	if resp.StatusCode != 503 || !strings.Contains(body, `"unavailable"`) {
		t.Fatalf("answer %d %q", resp.StatusCode, body)
	}
	wantFacts(t, resp, []Fact{{"gen_ai.usage.input_tokens", "12"}, {"model", "x-1"}})
}

func TestAStreamCarriesTheFacts(t *testing.T) {
	for name, flush := range map[string]bool{"flushed": true, "never flushed": false} {
		for _, path := range []string{"/test.Facts/Raw", "/test.Facts/Duplex"} {
			srv := factsServer(t, func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				FactsOf(r.Context()).Add("upstream.status_code", "200")
				w.Write([]byte("part"))
				if flush {
					http.NewResponseController(w).Flush()
				}
			})
			resp, body := postFacts(t, srv, path, "in")
			if resp.StatusCode != 200 || body != "part" {
				t.Fatalf("%s %s: answer %d %q", name, path, resp.StatusCode, body)
			}
			wantFacts(t, resp, []Fact{{"upstream.status_code", "200"}})
		}
	}
}

func TestAnAnswerWithNoFactKeepsItsHeaders(t *testing.T) {
	srv := factsServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Write([]byte("part"))
	})
	resp, body := postFacts(t, srv, "/test.Facts/Quiet", `{"word":"hi"}`)
	if body != `{"word":"hi"}`+"\n" || resp.ContentLength != int64(len(body)) || len(resp.Trailer) != 0 || len(resp.TransferEncoding) != 0 {
		t.Fatalf("typed: length %d, trailer %v, encoding %v", resp.ContentLength, resp.Trailer, resp.TransferEncoding)
	}
	resp, body = postFacts(t, srv, "/test.Facts/Raw", "in")
	if body != "part" || resp.ContentLength != 4 || len(resp.Trailer) != 0 || len(resp.TransferEncoding) != 0 {
		t.Fatalf("stream: length %d, trailer %v, encoding %v", resp.ContentLength, resp.Trailer, resp.TransferEncoding)
	}
}

func TestValidFactTakesThePairsThatReadFactsTakes(t *testing.T) {
	for _, c := range []struct {
		key, value string
		want       bool
	}{
		{"gen_ai.usage.input_tokens", "42", true},
		{"gen_ai.response.model", "claude-sonnet-5-5", true},
		{"", "1", false},
		{"A", "1", false},
		{"sealab.facts_dropped", "1", false},
		{"http.response.status_code", "200", false},
		{"a", "", false},
		{"a", "x,y", false},
		{"a", "x=y", false},
		{"a", strings.Repeat("v", 129), false},
	} {
		if got := ValidFact(c.key, c.value); got != c.want {
			t.Errorf("ValidFact(%q, %q) = %v, want %v", c.key, c.value, got, c.want)
		}
	}
}
