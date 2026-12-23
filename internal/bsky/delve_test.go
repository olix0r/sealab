package bsky

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

const (
	townPostA = "at://did:plc:abcdefghijklmnopqrstuvwx/town.delve.feed.post/3kabcdefghijk"
	townPostB = "at://did:web:example.com/town.delve.feed.post/3kabcdefghijm"
)

func delveReader(t *testing.T, origin string) http.Handler {
	t.Helper()
	u, err := ParseOrigin(origin)
	if err != nil {
		t.Fatal(err)
	}
	return service.Handler(New(Config{Name: "bsky.test", Network: Delve, Origin: u, ImageOrigin: u}))
}

func delveAccount(s *Session) http.Handler {
	return service.Handler(NewAccount(AccountConfig{Name: "bsky.test", Network: Delve, Session: s, MaxLikesPerHour: 20, MaxRepliesPerHour: 20, MaxFollowsPerHour: 20, MaxUnfollowsPerHour: 20}))
}

func TestTheDescriptionsOfDelveNameItsEndpointsAndItsProtocols(t *testing.T) {
	for _, c := range []struct {
		h                   http.Handler
		protocol, endpoints string
	}{
		{delveReader(t, "http://127.0.0.1:1"), DelveReadProtocol, "Thread Profile Follows Followers AuthorFeed Feed Posts Image Search Profiles"},
		{delveAccount(nil), DelveAccountProtocol, "Account Notifications WaitNotifications Feed Like Reply Post Follow Unfollow"},
	} {
		d := servicetest.Check(t, c.h, "bsky.test")
		if d.Protocol != c.protocol || !host.ValidProtocol(d.Protocol) {
			t.Errorf("the protocol is %q, want %q", d.Protocol, c.protocol)
		}
		var names []string
		text := d.Description
		for _, e := range d.Endpoints {
			names = append(names, e.Name)
			text += e.Description
		}
		if strings.Join(names, " ") != c.endpoints {
			t.Errorf("the endpoints are %v, want %s", names, c.endpoints)
		}
		for _, wrong := range []string{"app.bsky.", "Bluesky", "Jetstream", "Changes", "Labeler", "directory"} {
			if strings.Contains(text, wrong) {
				t.Errorf("a description for Delvetown names %q: %s", wrong, text)
			}
		}
	}
}

func TestTheReadEndpointsOfDelveMakeItsQueries(t *testing.T) {
	var path, query, proxy string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, query, proxy = r.URL.Path, r.URL.RawQuery, r.Header.Get("atproto-proxy")
		w.Write([]byte(`{"x":1}`))
	}))
	defer srv.Close()
	h := delveReader(t, srv.URL)
	for _, c := range []struct{ endpoint, body, path string }{
		{"Thread", `{"uri":"` + townPostA + `"}`, "town.delve.feed.getPostThread"},
		{"Profile", `{"actor":"a.example"}`, "town.delve.actor.getProfile"},
		{"Follows", `{"actor":"a.example"}`, "town.delve.graph.getFollows"},
		{"Followers", `{"actor":"a.example"}`, "town.delve.graph.getFollowers"},
		{"AuthorFeed", `{"actor":"a.example"}`, "town.delve.feed.getAuthorFeed"},
		{"Feed", `{"feed":"at://did:plc:abcdefghijklmnopqrstuvwx/town.delve.feed.generator/town"}`, "town.delve.feed.getFeed"},
		{"Posts", `{"uris":["` + townPostA + `"]}`, "town.delve.feed.getPosts"},
		{"Search", `{"q":"a"}`, "town.delve.actor.searchActors"},
		{"Profiles", `{"actors":["a.example"]}`, "town.delve.actor.getProfiles"},
	} {
		if w := call(h, c.endpoint, c.body); w.Code != 200 || path != "/xrpc/"+c.path || query == "" || proxy != "" {
			t.Errorf("%s: %d %s, sent %s?%s with the proxy %q", c.endpoint, w.Code, w.Body.String(), path, query, proxy)
		}
	}
}

func TestTheImageOfDelveIsTheSmallerRendition(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write([]byte("jpeg"))
	}))
	defer srv.Close()
	w := call(delveReader(t, srv.URL), "Image", `{"did":"did:plc:abcdefghijklmnopqrstuvwx","cid":"bafkreiabc234"}`)
	if want := "/img/feed_fullsize/plain/did:plc:abcdefghijklmnopqrstuvwx/bafkreiabc234@jpeg"; w.Code != 200 || path != want {
		t.Errorf("%d %s, sent %s, want %s", w.Code, w.Body.String(), path, want)
	}
}

func TestAPostOfTheOtherNetworkIsRefusedWithNoCall(t *testing.T) {
	p := newPDS(t)
	s := newTestSession(t, p, nil)
	bluesky, _ := actHandler(s, nil, 20, 20)
	reader := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the AppView got a request") }))
	defer reader.Close()
	ref := func(u string) string { return `{"uri":"` + u + `","cid":"bafyA1"}` }
	reply := func(root, parent string) string {
		return `{"root":` + ref(root) + `,"parent":` + ref(parent) + `,"text":"hi"}`
	}
	for _, c := range []struct {
		name           string
		h              http.Handler
		endpoint, body string
		want           string
	}{
		{"delve like", delveAccount(s), "Like", ref(postA), "town.delve.feed.post"},
		{"delve reply, root", delveAccount(s), "Reply", reply(postA, townPostB), "town.delve.feed.post"},
		{"delve reply, parent", delveAccount(s), "Reply", reply(townPostA, postB), "town.delve.feed.post"},
		{"delve posts", delveReader(t, reader.URL), "Posts", `{"uris":["` + postA + `"]}`, "town.delve.feed.post"},
		{"bluesky like", bluesky, "Like", ref(townPostA), "app.bsky.feed.post"},
		{"bluesky reply", bluesky, "Reply", reply(townPostA, townPostB), "app.bsky.feed.post"},
		{"bluesky posts", handlerFor(t, reader.URL), "Posts", `{"uris":["` + townPostA + `"]}`, "app.bsky.feed.post"},
	} {
		w := call(c.h, c.endpoint, c.body)
		if w.Code != 400 || code(t, w) != service.InvalidArgument || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %s", c.name, w.Code, w.Body.String())
		}
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
}

func TestTheNotificationsOfDelveGoThroughTheAccountsServer(t *testing.T) {
	p := newPDS(t)
	var path, query, proxy string
	p.other = func(w http.ResponseWriter, r *http.Request) {
		path, query, proxy = r.URL.Path, r.URL.RawQuery, r.Header.Get("atproto-proxy")
		w.Write([]byte(`{"notifications":[]}`))
	}
	s := newTestSession(t, p, nil)
	if w := call(delveAccount(s), "Notifications", `{"limit":5}`); w.Code != 200 || path != "/xrpc/town.delve.notification.listNotifications" || query != "limit=5" || proxy != "did:web:api.delve.town#bsky_appview" {
		t.Errorf("%d %s, sent %s?%s with the proxy %q", w.Code, w.Body.String(), path, query, proxy)
	}
	if w := call(delveAccount(s), "WaitNotifications", `{"timeout_seconds":1}`); w.Code != 200 || path != "/xrpc/town.delve.notification.listNotifications" || query != "limit=50" || proxy != "did:web:api.delve.town#bsky_appview" {
		t.Errorf("the wait: %d %s, sent %s?%s with the proxy %q", w.Code, w.Body.String(), path, query, proxy)
	}
	if w := call(inboxHandler(s), "Notifications", `{}`); w.Code != 200 || proxy != "" {
		t.Errorf("Bluesky: %d, sent the proxy %q", w.Code, proxy)
	}
}

// TestTheProxyOutlivesAnExpiredToken holds that the second try of a query has
// the header too: without it, the account's server would not know the query.
func TestTheProxyOutlivesAnExpiredToken(t *testing.T) {
	p := newPDS(t)
	var proxies []string
	p.other = func(w http.ResponseWriter, r *http.Request) {
		proxies = append(proxies, r.Header.Get("atproto-proxy"))
		if len(proxies) == 1 {
			w.WriteHeader(400)
			w.Write([]byte(`{"error":"ExpiredToken","message":"Token has expired"}`))
			return
		}
		w.Write([]byte(`{"notifications":[]}`))
	}
	if w := call(delveAccount(newTestSession(t, p, nil)), "Notifications", `{}`); w.Code != 200 || len(proxies) != 2 || proxies[1] != Delve.proxy {
		t.Errorf("%d %s, the proxies are %q", w.Code, w.Body.String(), proxies)
	}
}

// TestTheActsOfDelveWriteItsRecords also holds that an act has no proxy: the
// record goes to the account's own repository.
func TestTheActsOfDelveWriteItsRecords(t *testing.T) {
	p := newPDS(t)
	var body []byte
	proxy := ""
	p.other = func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		proxy += r.Header.Get("atproto-proxy")
		w.Write([]byte(`{"uri":"at://did:plc:bot/town.delve.feed.like/3kzzzzzzzzzzz","cid":"bafyNEW"}`))
	}
	h := delveAccount(newTestSession(t, p, nil))
	for _, c := range []struct{ endpoint, body, collection string }{
		{"Like", `{"uri":"` + townPostA + `","cid":"bafyA1","key":"3kabcdefghijz"}`, "town.delve.feed.like"},
		{"Reply", `{"root":{"uri":"` + townPostA + `","cid":"bafyA1"},"parent":{"uri":"` + townPostB + `","cid":"bafyB2"},"text":"hi","key":"3kabcdefghijy"}`, "town.delve.feed.post"},
		{"Follow", `{"did":"did:plc:abcdefghijklmnopqrstuvwx","key":"3kabcdefghijx"}`, "town.delve.graph.follow"},
	} {
		w := call(h, c.endpoint, c.body)
		var sent struct {
			Collection string
			Record     struct {
				Type string `json:"$type"`
			}
		}
		if err := json.Unmarshal(body, &sent); err != nil {
			t.Fatal(err)
		}
		if w.Code != 200 || sent.Collection != c.collection || sent.Record.Type != c.collection || proxy != "" {
			t.Errorf("%s: %d %s, sent %s with the proxy %q", c.endpoint, w.Code, w.Body.String(), body, proxy)
		}
	}
}

// TestARetryOfAnActOfDelveReadsItsCollection: the read of the key names the
// collection too.
func TestARetryOfAnActOfDelveReadsItsCollection(t *testing.T) {
	p := newPDS(t)
	var collection string
	p.other = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			w.WriteHeader(400)
			w.Write([]byte(`{"error":"InvalidRequest","message":"record exists"}`))
			return
		}
		collection = r.URL.Query().Get("collection")
		w.Write([]byte(`{"uri":"at://did:plc:bot/town.delve.feed.like/3kabcdefghijz","cid":"bafyOLD","value":{"$type":"town.delve.feed.like","subject":{"uri":"` + townPostA + `","cid":"bafyA1"}}}`))
	}
	w := call(delveAccount(newTestSession(t, p, nil)), "Like", `{"uri":"`+townPostA+`","cid":"bafyA1","key":"3kabcdefghijz"}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "bafyOLD") || collection != "town.delve.feed.like" {
		t.Errorf("%d %s, read %q", w.Code, w.Body.String(), collection)
	}
}

func TestAWaitOfDelveNamesDelvetown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) }))
	defer srv.Close()
	w := call(delveReader(t, srv.URL), "Profile", `{"actor":"a.example"}`)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "Delvetown asked the service to wait") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}
