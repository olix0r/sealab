package bsky

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

func postIn(text string) string {
	b, _ := json.Marshal(text)
	return `{"text":` + string(b) + `}`
}

func postHandler(s *Session, n Network, log *slog.Logger, posts int) http.Handler {
	return service.Handler(NewAccount(AccountConfig{Name: "bsky.test", Network: n, Session: s, Log: log, MaxLikesPerHour: 5, MaxRepliesPerHour: 5, MaxPostsPerHour: posts}))
}

func TestPostSendsOneRecordWithNoReply(t *testing.T) {
	for _, n := range []Network{Bluesky, Delve} {
		p, r := keyedPDS(t)
		var logs bytes.Buffer
		h := postHandler(newTestSession(t, p, nil), n, slog.New(slog.NewTextHandler(&logs, nil)), 5)
		code, ans := actCall(h, "Post", withKey(postIn("a secret sentence"), `"`+keyA+`"`))
		collection := n.id("feed.post")
		if code != 200 || !strings.Contains(ans, "at://did:plc:bot/"+collection+"/"+keyA) {
			t.Fatalf("%s: %d %s", n.name, code, ans)
		}
		top := members(t, r.bodies[0], "repo", "collection", "rkey", "record")
		record := members(t, top["record"], "$type", "text", "createdAt")
		if str(t, top["collection"]) != collection || str(t, record["$type"]) != collection || str(t, record["text"]) != "a secret sentence" {
			t.Errorf("%s: body %s", n.name, r.bodies[0])
		}
		for _, w := range []string{"msg=act", "realm=/simbot/bot", "act=post", "record=at://did:plc:bot/" + collection + "/" + keyA} {
			if !strings.Contains(logs.String(), w) {
				t.Errorf("%s: the log lacks %q: %s", n.name, w, logs.String())
			}
		}
		if strings.Contains(logs.String(), "secret sentence") || strings.Contains(logs.String(), "on=") {
			t.Errorf("%s: the log is %s", n.name, logs.String())
		}
	}
}

// TestAServiceStartsNoThreadUnlessTheOperatorSaysSo holds that the zero value
// of the bound, which is also the default of the flag, sends nothing.
func TestAServiceStartsNoThreadUnlessTheOperatorSaysSo(t *testing.T) {
	for _, n := range []Network{Bluesky, Delve} {
		p := newPDS(t)
		h := service.Handler(NewAccount(AccountConfig{Name: "bsky.test", Network: n, Session: newTestSession(t, p, nil), MaxLikesPerHour: 5, MaxRepliesPerHour: 5}))
		code, ans := actCall(h, "Post", postIn("hi"))
		if code != 503 || codeOf(t, ans) != "unavailable" || !strings.Contains(ans, "bound of 0 posts") {
			t.Errorf("%s: %d %s", n.name, code, ans)
		}
		if got := len(p.requests()); got != 0 {
			t.Errorf("%s: %d requests", n.name, got)
		}
	}
}

func TestPostHasItsOwnBound(t *testing.T) {
	p, r := keyedPDS(t)
	h := postHandler(newTestSession(t, p, nil), Bluesky, nil, 1)
	for _, c := range []struct {
		endpoint, body string
		code           int
	}{
		{"Reply", withKey(replyIn("a"), `"3kreplyreplya"`), 200},
		{"Post", withKey(postIn("a"), `"`+keyA+`"`), 200},
		{"Post", withKey(postIn("b"), `"`+keyB+`"`), 503},
		{"Reply", withKey(replyIn("b"), `"3kreplyreplyb"`), 200},
	} {
		if code, ans := actCall(h, c.endpoint, c.body); code != c.code {
			t.Errorf("%s %s: %d %s", c.endpoint, c.body, code, ans)
		}
	}
	if len(r.records) != 3 {
		t.Errorf("%d records", len(r.records))
	}
}

func TestARetryOfAPostGivesTheFirstRecord(t *testing.T) {
	p, r := keyedPDS(t)
	h := postHandler(newTestSession(t, p, nil), Bluesky, nil, 5)
	body := withKey(postIn("hi"), `"`+keyA+`"`)
	r.lose = true
	if code, ans := actCall(h, "Post", body); code != 500 || codeOf(t, ans) != "unknown" {
		t.Fatalf("lost: %d %s", code, ans)
	}
	if code, ans := actCall(h, "Post", body); code != 200 || !strings.Contains(ans, keyA) {
		t.Errorf("retry: %d %s", code, ans)
	}
	if len(r.records) != 1 {
		t.Errorf("%d records", len(r.records))
	}
}

// TestAKeyOfAPostThatNamesAnotherRecordIsAlreadyExists also holds that a post
// and a reply with the same text are two acts.
func TestAKeyOfAPostThatNamesAnotherRecordIsAlreadyExists(t *testing.T) {
	for _, c := range []struct{ name, endpoint, first, second, then string }{
		{"another text", "Post", postIn("one"), "Post", postIn("two")},
		{"a reply", "Reply", replyIn("one"), "Post", postIn("one")},
		{"a post", "Post", postIn("one"), "Reply", replyIn("one")},
	} {
		p, r := keyedPDS(t)
		h := postHandler(newTestSession(t, p, nil), Bluesky, nil, 5)
		if code, ans := actCall(h, c.endpoint, withKey(c.first, `"`+keyA+`"`)); code != 200 {
			t.Fatalf("%s first: %d %s", c.name, code, ans)
		}
		code, ans := actCall(h, c.second, withKey(c.then, `"`+keyA+`"`))
		if code != 409 || codeOf(t, ans) != "already_exists" || len(r.records) != 1 {
			t.Errorf("%s: %d %s, %d records", c.name, code, ans, len(r.records))
		}
	}
}

func TestABadPostMakesNoRequestAndCountsNothing(t *testing.T) {
	p, _ := keyedPDS(t)
	h := postHandler(newTestSession(t, p, nil), Bluesky, nil, 1)
	for _, body := range []string{`{}`, postIn(""), postIn(strings.Repeat("a", maxText+1)), withKey(postIn("hi"), `"self"`),
		`{"text":"hi","reply":{}}`, `{"text":"hi","embed":{}}`, `{"text":"hi","uri":"` + postA + `"}`} {
		if code, ans := actCall(h, "Post", body); code != 400 || codeOf(t, ans) != "invalid_argument" {
			t.Errorf("%.60s: %d %s", body, code, ans)
		}
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("%d requests", n)
	}
	if code, ans := actCall(h, "Post", postIn("hi")); code != 200 {
		t.Errorf("%d %s", code, ans)
	}
}

func TestTheFeedIsReadAsTheAccount(t *testing.T) {
	const feed = "at://did:plc:abcdefghijklmnopqrstuvwx/app.bsky.feed.generator/for-you"
	for _, n := range []Network{Bluesky, Delve} {
		p := newPDS(t)
		var path, auth, proxy string
		var query map[string][]string
		p.other = func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			path, query, auth, proxy = r.Method+" "+r.URL.Path, r.URL.Query(), r.Header.Get("Authorization"), r.Header.Get("atproto-proxy")
			w.Write([]byte(`{"feed":[],"cursor":"next","n":2.50}`))
		}
		h := postHandler(newTestSession(t, p, nil), n, nil, 0)
		w := call(h, "Feed", `{"feed":"`+feed+`","limit":5,"cursor":"c 1"}`)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"feed":[],"cursor":"next","n":2.50}` {
			t.Fatalf("%s: %d %s", n.name, w.Code, w.Body.String())
		}
		if path != "GET /xrpc/"+n.id("feed.getFeed") || query["feed"][0] != feed || query["limit"][0] != "5" || query["cursor"][0] != "c 1" || !strings.HasPrefix(auth, "Bearer ") || proxy != n.proxy {
			t.Errorf("%s: sent %s %v with the proxy %q", n.name, path, query, proxy)
		}
	}
}

func TestTheFeedOfAnAccountMapsTheFailures(t *testing.T) {
	p := newPDS(t)
	status := 400
	p.other = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		w.Write([]byte(`{"error":"UnknownFeed","message":"no such feed"}`))
	}
	h := inboxHandler(newTestSession(t, p, nil))
	if w := call(h, "Feed", `{"feed":"at://x","limit":101}`); w.Code != 400 || code(t, w) != service.InvalidArgument || len(p.requests()) != 0 {
		t.Errorf("the limit: %d %s, %d requests", w.Code, w.Body.String(), len(p.requests()))
	}
	if w := call(h, "Feed", `{"feed":"at://x"}`); code(t, w) != service.NotFound || !strings.Contains(w.Body.String(), "UnknownFeed") {
		t.Errorf("400: %s", w.Body.String())
	}
	status = 502
	if w := call(h, "Feed", `{"feed":"at://x"}`); code(t, w) != service.Unavailable {
		t.Errorf("502: %s", w.Body.String())
	}
	if w := call(inboxHandler(nil), "Feed", `{"feed":"at://x"}`); code(t, w) != service.Unavailable {
		t.Errorf("no session: %s", w.Body.String())
	}
}
