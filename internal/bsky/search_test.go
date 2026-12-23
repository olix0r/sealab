package bsky

import (
	"net/url"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

func TestSearchAndProfilesAreListedAndDescribed(t *testing.T) {
	d := servicetest.Check(t, handlerFor(t, "http://127.0.0.1:1"), "bsky.test")
	want := map[string]string{"Search": "app.bsky.actor.searchActors", "Profiles": "app.bsky.actor.getProfiles"}
	for _, e := range d.Endpoints {
		if q, ok := want[e.Name]; ok {
			if !strings.Contains(e.Description, q) {
				t.Errorf("the description of %s does not name %s", e.Name, q)
			}
			delete(want, e.Name)
		}
		if e.Name == "Profiles" && !strings.Contains(e.Description, "absent") {
			t.Errorf("the description of Profiles does not say that an account that the AppView does not give is absent")
		}
	}
	if len(want) != 0 {
		t.Errorf("the service lacks %v", want)
	}
}

func TestSearchAndProfilesSendTheirParameters(t *testing.T) {
	a := newAppView(t, ok(`{}`))
	h := handlerFor(t, a.srv.URL)
	for _, c := range []struct{ endpoint, body, path, query string }{
		{"Search", `{"q":"a b&c","limit":5,"cursor":"c 1"}`, "/xrpc/app.bsky.actor.searchActors", "cursor=c+1&limit=5&q=a+b%26c"},
		{"Search", `{"q":"bsky"}`, "/xrpc/app.bsky.actor.searchActors", "q=bsky"},
		{"Profiles", `{"actors":["b.example","` + didA + `","a.example"]}`, "/xrpc/app.bsky.actor.getProfiles", "actors=b.example&actors=" + url.QueryEscape(didA) + "&actors=a.example"},
	} {
		n := len(a.calls())
		if w := call(h, c.endpoint, c.body); w.Code != 200 {
			t.Fatalf("%s %s: %d %s", c.endpoint, c.body, w.Code, w.Body.String())
		}
		r := a.calls()[n]
		if r.Method != "GET" || r.URL.Path != c.path || r.URL.RawQuery != c.query {
			t.Errorf("%s %s: sent %s %s?%s, want GET %s?%s", c.endpoint, c.body, r.Method, r.URL.Path, r.URL.RawQuery, c.path, c.query)
		}
	}
}

func TestSearchAndProfilesRefuseAValueOutOfItsRangeAndMakeNoCall(t *testing.T) {
	a := newAppView(t, ok(`{}`))
	h := handlerFor(t, a.srv.URL)
	actors := func(n int) string {
		return `{"actors":[` + strings.TrimSuffix(strings.Repeat(`"a.example",`, n), ",") + `]}`
	}
	for _, c := range []struct{ endpoint, body string }{
		{"Search", `{"q":""}`},
		{"Search", `{"q":"` + strings.Repeat("a", 301) + `"}`},
		{"Search", `{"q":"` + strings.Repeat("é", 151) + `"}`},
		{"Search", `{"q":"a","limit":0}`},
		{"Search", `{"q":"a","limit":101}`},
		{"Search", `{}`},
		{"Profiles", `{"actors":[]}`},
		{"Profiles", actors(26)},
		{"Profiles", `{}`},
		{"Profiles", `{"actors":"a"}`},
		{"Profiles", `{"actors":[1]}`},
	} {
		w := call(h, c.endpoint, c.body)
		if w.Code != 400 || code(t, w) != service.InvalidArgument {
			t.Errorf("%s %.60s: %d %.100s", c.endpoint, c.body, w.Code, w.Body.String())
		}
	}
	if n := len(a.calls()); n != 0 {
		t.Errorf("the AppView got %d calls", n)
	}
	// The bounds themselves pass: 300 bytes, 100, and 25 accounts.
	for _, c := range []struct{ endpoint, body string }{
		{"Search", `{"q":"` + strings.Repeat("é", 150) + `","limit":100}`},
		{"Search", `{"q":"` + strings.Repeat("a", 300) + `","limit":1}`},
		{"Profiles", actors(25)},
		{"Profiles", actors(1)},
	} {
		if w := call(h, c.endpoint, c.body); w.Code != 200 {
			t.Errorf("%s %.60s: %d %.100s", c.endpoint, c.body, w.Code, w.Body.String())
		}
	}
	q, _ := url.ParseQuery(a.calls()[2].URL.RawQuery)
	if len(q["actors"]) != 25 {
		t.Errorf("the query of 25 accounts holds %d", len(q["actors"]))
	}
}

func TestSearchAndProfilesGiveTheQuerysOutputAndTheFailuresOfTheOthers(t *testing.T) {
	out := `{"actors":[{"did":"did:plc:aaaaaaaaaaaaaaaaaaaaaaaa","handle":"a.example"}],"cursor":"1"}`
	a := newAppView(t, ok(out))
	h := handlerFor(t, a.srv.URL)
	for _, c := range []struct{ endpoint, body string }{{"Search", `{"q":"a"}`}, {"Profiles", `{"actors":["a.example","gone.example"]}`}} {
		w := call(h, c.endpoint, c.body)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != out {
			t.Errorf("%s: %d %q", c.endpoint, w.Code, w.Body.String())
		}
		servicetest.Output(t, h, "bsky.test", c.endpoint, w.Body.Bytes())
	}
	bad := newAppView(t, status(400))
	down := newAppView(t, status(500))
	for _, c := range []struct{ endpoint, body string }{{"Search", `{"q":"a"}`}, {"Profiles", `{"actors":["a"]}`}} {
		if w := call(handlerFor(t, bad.srv.URL), c.endpoint, c.body); w.Code != 404 || code(t, w) != service.NotFound {
			t.Errorf("%s 400: %d %s", c.endpoint, w.Code, w.Body.String())
		}
		w := call(handlerFor(t, down.srv.URL), c.endpoint, c.body)
		if w.Code != 503 || code(t, w) != service.Unavailable {
			t.Errorf("%s 500: %d %s", c.endpoint, w.Code, w.Body.String())
		}
		wantFacts(t, c.endpoint, w, "upstream.status_code=500", "error.type=upstream")
	}
}
