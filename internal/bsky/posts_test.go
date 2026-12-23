package bsky

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// postsBody returns a body of Posts with n distinct uris of posts.
func postsBody(n int) string {
	var us []string
	for i := range n {
		us = append(us, fmt.Sprintf(`"at://did:plc:aaaaaaaaaaaaaaaaaaaaaaaa/app.bsky.feed.post/3kaaaaaaaaa%c%c"`, 'a'+i/5, 'a'+i%5))
	}
	return `{"uris":[` + strings.Join(us, ",") + `]}`
}

func TestPostsIsListedAndNamesItsQuery(t *testing.T) {
	d := servicetest.Check(t, handlerFor(t, "http://127.0.0.1:1"), "bsky.test")
	for _, e := range d.Endpoints {
		if e.Name == "Posts" && strings.Contains(e.Description, "app.bsky.feed.getPosts") && strings.Contains(e.Description, "absent") {
			return
		}
	}
	t.Errorf("no endpoint Posts names app.bsky.feed.getPosts and says that a missing post is absent")
}

func TestPostsSendsEachUriAsTheParameterUris(t *testing.T) {
	a := newAppView(t, ok(`{"posts":[]}`))
	h := handlerFor(t, a.srv.URL)
	u1 := "at://did:plc:aaaaaaaaaaaaaaaaaaaaaaaa/app.bsky.feed.post/3kaaaaaaaaaaa"
	u2 := "at://did:web:example.com/app.bsky.feed.post/3kbbbbbbbbbbb"
	if w := call(h, "Posts", `{"uris":["`+u2+`","`+u1+`"]}`); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"posts":[]}` {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	r := a.calls()[0]
	want := "uris=" + url.QueryEscape(u2) + "&uris=" + url.QueryEscape(u1)
	if r.Method != "GET" || r.URL.Path != "/xrpc/app.bsky.feed.getPosts" || r.URL.RawQuery != want {
		t.Errorf("sent %s %s?%s, want GET /xrpc/app.bsky.feed.getPosts?%s", r.Method, r.URL.Path, r.URL.RawQuery, want)
	}
}

func TestPostsTakesFrom1To25UrisAndMakesNoCallOtherwise(t *testing.T) {
	a := newAppView(t, ok(`{"posts":[]}`))
	h := handlerFor(t, a.srv.URL)
	for _, c := range []struct{ name, body string }{
		{"0", `{"uris":[]}`},
		{"26", postsBody(26)},
		{"absent", `{}`},
		{"a string", `{"uris":"at://x"}`},
		{"another form", `{"uris":["at://did:plc:aaaaaaaaaaaaaaaaaaaaaaaa/app.bsky.feed.like/3kaaaaaaaaaaa"]}`},
		{"a handle", `{"uris":["at://bsky.app/app.bsky.feed.post/3kaaaaaaaaaaa"]}`},
		{"not a uri", `{"uris":["x"]}`},
		{"one in 25 of another form", strings.Replace(postsBody(25), "3kaaaaaaaaabc", "XX", 1)},
	} {
		w := call(h, "Posts", c.body)
		if w.Code != 400 || code(t, w) != service.InvalidArgument {
			t.Errorf("%s: %d %.100s", c.name, w.Code, w.Body.String())
		}
	}
	if n := len(a.calls()); n != 0 {
		t.Errorf("the AppView got %d calls", n)
	}
	for _, n := range []int{1, 25} {
		if w := call(h, "Posts", postsBody(n)); w.Code != 200 {
			t.Errorf("%d uris: %d %.100s", n, w.Code, w.Body.String())
		}
	}
	if q, _ := url.ParseQuery(a.calls()[1].URL.RawQuery); len(q["uris"]) != 25 {
		t.Errorf("the query of 25 uris holds %d", len(q["uris"]))
	}
}

func TestPostsGivesTheQuerysOutputAndTheFailuresOfTheOthers(t *testing.T) {
	out := `{"posts":[{"uri":"at://did:plc:aaaaaaaaaaaaaaaaaaaaaaaa/app.bsky.feed.post/3kaaaaaaaaaaa"}]}`
	a := newAppView(t, ok(out))
	h := handlerFor(t, a.srv.URL)
	w := call(h, "Posts", postsBody(2))
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != out {
		t.Errorf("%d %q", w.Code, w.Body.String())
	}
	servicetest.Output(t, h, "bsky.test", "Posts", w.Body.Bytes())
	bad := newAppView(t, status(400))
	down := newAppView(t, status(500))
	if w := call(handlerFor(t, bad.srv.URL), "Posts", postsBody(1)); w.Code != 404 || code(t, w) != service.NotFound {
		t.Errorf("400: %d %s", w.Code, w.Body.String())
	}
	if w := call(handlerFor(t, down.srv.URL), "Posts", postsBody(1)); w.Code != 503 || code(t, w) != service.Unavailable {
		t.Errorf("500: %d %s", w.Code, w.Body.String())
	}
}
