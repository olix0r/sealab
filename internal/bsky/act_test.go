package bsky

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

const (
	postA  = "at://did:plc:abcdefghijklmnopqrstuvwx/app.bsky.feed.post/3kabcdefghijk"
	postB  = "at://did:web:example.com/app.bsky.feed.post/3kabcdefghijm"
	likeIn = `{"uri":"` + postA + `","cid":"bafyA1"}`
)

func replyIn(text string) string {
	b, _ := json.Marshal(text)
	return `{"root":{"uri":"` + postA + `","cid":"bafyA1"},"parent":{"uri":"` + postB + `","cid":"bafyB2"},"text":` + string(b) + `}`
}

func actHandler(s *Session, log *slog.Logger, likes, replies int) (http.Handler, *actor) {
	svc, a := newAccount(AccountConfig{Name: "bsky.test", Session: s, Log: log, MaxLikesPerHour: likes, MaxRepliesPerHour: replies})
	return service.Handler(svc), a
}

func actCall(h http.Handler, endpoint, body string) (int, string) {
	w := servicetest.Serve(h, "/simbot/bot", "POST", "/bsky.test/"+endpoint, body)
	return w.Code, w.Body.String()
}

func codeOf(t *testing.T, body string) string {
	t.Helper()
	var e service.Error
	if err := service.Decode([]byte(body), &e); err != nil {
		t.Fatalf("%q is no error: %v", body, err)
	}
	return e.Code
}

// lastMethod and lastQuery hold the method and the query of the last request that created saw.
var lastMethod, lastQuery string

// created makes the stand-in answer createRecord, and keeps the last body, method and query.
func created(p *pds, last *[]byte) {
	p.other = func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		*last = b
		lastMethod, lastQuery = r.Method, r.URL.RawQuery
		w.Write([]byte(`{"uri":"at://did:plc:bot/app.bsky.feed.like/3kzzzzzzzzzzz","cid":"bafyNEW","commit":{"rev":"x"},"validationStatus":"valid"}`))
	}
}

func TestTheActsAreEndpointsOfTheAccountService(t *testing.T) {
	p := newPDS(t)
	h, _ := actHandler(newTestSession(t, p, nil), nil, 1, 1)
	d := servicetest.Check(t, h, "bsky.test")
	if d.Protocol != AccountProtocol {
		t.Errorf("the protocol is %q, want %q", d.Protocol, AccountProtocol)
	}
	var names []string
	for _, e := range d.Endpoints {
		names = append(names, e.Name)
	}
	if strings.Join(names, " ") != "Account Notifications WaitNotifications Feed Like Reply Post Follow Unfollow Labeler StarterPack" {
		t.Errorf("the endpoints are %v", names)
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("the description made %d requests", n)
	}
}

func TestABadInputMakesNoRequest(t *testing.T) {
	p := newPDS(t)
	h, _ := actHandler(newTestSession(t, p, nil), nil, 100, 100)
	ref := func(uri, cid string) string { return `{"uri":"` + uri + `","cid":"` + cid + `"}` }
	reply := func(root, parent, text string) string {
		return `{"root":` + root + `,"parent":` + parent + `,"text":"` + text + `"}`
	}
	good := ref(postA, "bafy")
	cases := []struct{ name, endpoint, body string }{
		{"unknown member", "Like", `{"uri":"` + postA + `","cid":"c","x":1}`},
		{"unknown member in parent", "Reply", reply(good, `{"uri":"`+postB+`","cid":"c","x":1}`, "hi")},
		{"unknown top member", "Reply", `{"root":` + good + `,"parent":` + good + `,"text":"hi","langs":["en"]}`},
		{"scheme", "Like", ref("https://did:plc:abcdefghijklmnopqrstuvwx/app.bsky.feed.post/3kabcdefghijk", "c")},
		{"handle", "Like", ref("at://bot.example/app.bsky.feed.post/3kabcdefghijk", "c")},
		{"like collection", "Like", ref("at://did:plc:abcdefghijklmnopqrstuvwx/app.bsky.feed.like/3kabcdefghijk", "c")},
		{"extra path", "Like", ref(postA+"/x", "c")},
		{"query", "Like", ref(postA+"?a=b", "c")},
		{"fragment", "Like", ref(postA+"%23f", "c")},
		{"empty cid", "Like", ref(postA, "")},
		{"slash in cid", "Like", ref(postA, "a/b")},
		{"bad parent", "Reply", reply(good, ref("at://x", "c"), "hi")},
		{"bad root cid", "Reply", reply(ref(postA, "a b"), good, "hi")},
		{"empty text", "Reply", reply(good, good, "")},
	}
	for _, c := range cases {
		body := strings.ReplaceAll(c.body, "%23", "#")
		code, ans := actCall(h, c.endpoint, body)
		if code != 400 || codeOf(t, ans) != "invalid_argument" {
			t.Errorf("%s: %d %s", c.name, code, ans)
		}
	}
	if _, ans := actCall(h, "Reply", reply(good, ref("at://x", "c"), "hi")); !strings.Contains(ans, "parent.uri") {
		t.Errorf("the message does not name parent.uri: %s", ans)
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
}

func TestTheTextHasItsBounds(t *testing.T) {
	p := newPDS(t)
	var last []byte
	created(p, &last)
	h, _ := actHandler(newTestSession(t, p, nil), nil, 100, 100)
	if code, ans := actCall(h, "Reply", replyIn(strings.Repeat("a", 3000))); code != 200 {
		t.Errorf("3000 bytes: %d %s", code, ans)
	}
	before := len(p.requests())
	if code, ans := actCall(h, "Reply", replyIn(strings.Repeat("a", 3001))); code != 400 || codeOf(t, ans) != "invalid_argument" {
		t.Errorf("3001 bytes: %d %s", code, ans)
	}
	if code, ans := actCall(h, "Reply", "{\"root\":{\"uri\":\""+postA+"\",\"cid\":\"c\"},\"parent\":{\"uri\":\""+postA+"\",\"cid\":\"c\"},\"text\":\"a\xffb\"}"); code != 400 || !strings.Contains(ans, "not valid UTF-8") {
		t.Errorf("0xff: %d %s", code, ans)
	}
	if code, ans := actCall(h, "Reply", `{"root":{"uri":"`+postA+`","cid":"c"},"parent":{"uri":"`+postA+`","cid":"c"},"text":"a\ud800b"}`); code != 400 || !strings.Contains(ans, "U+FFFD") {
		t.Errorf("surrogate: %d %s", code, ans)
	}
	if code, _ := actCall(h, "Reply", replyIn("a�b")); code != 400 {
		t.Errorf("U+FFFD: %d", code)
	}
	if n := len(p.requests()); n != before {
		t.Errorf("a refused text made %d requests", n-before)
	}
}

func members(t *testing.T, raw json.RawMessage, want ...string) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	var got []string
	for k := range m {
		got = append(got, k)
	}
	if len(got) != len(want) {
		t.Errorf("the members are %v, want %v", got, want)
	}
	for _, k := range want {
		if _, ok := m[k]; !ok {
			t.Errorf("no member %q in %s", k, raw)
		}
	}
	return m
}

func str(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func checkCreatedAt(t *testing.T, raw json.RawMessage) {
	t.Helper()
	at, err := time.Parse(time.RFC3339, str(t, raw))
	if err != nil || time.Since(at) > time.Minute || time.Until(at) > time.Minute {
		t.Errorf("createdAt is %s: %v", raw, err)
	}
}

func TestLikeSendsOneRecordAndAnswersUriAndCid(t *testing.T) {
	p := newPDS(t)
	var last []byte
	created(p, &last)
	h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
	code, ans := actCall(h, "Like", likeIn)
	if code != 200 {
		t.Fatalf("%d %s", code, ans)
	}
	members(t, json.RawMessage(ans), "uri", "cid")
	if !strings.Contains(ans, "3kzzzzzzzzzzz") || !strings.Contains(ans, "bafyNEW") {
		t.Errorf("answer %s", ans)
	}
	reqs := p.requests()
	if got := reqs[len(reqs)-1]; !strings.HasPrefix(got, "/xrpc/com.atproto.repo.createRecord ") {
		t.Errorf("the last request is %q", got)
	}
	if lastMethod != "POST" || lastQuery != "" {
		t.Errorf("the request is %s with query %q", lastMethod, lastQuery)
	}
	top := members(t, last, "repo", "collection", "record")
	if str(t, top["repo"]) != "did:plc:bot" || str(t, top["collection"]) != "app.bsky.feed.like" {
		t.Errorf("body %s", last)
	}
	rec := members(t, top["record"], "$type", "subject", "createdAt")
	if str(t, rec["$type"]) != "app.bsky.feed.like" {
		t.Errorf("record %s", top["record"])
	}
	sub := members(t, rec["subject"], "uri", "cid")
	if str(t, sub["uri"]) != postA || str(t, sub["cid"]) != "bafyA1" {
		t.Errorf("subject %s", rec["subject"])
	}
	checkCreatedAt(t, rec["createdAt"])
}

func TestReplySendsOneRecord(t *testing.T) {
	p := newPDS(t)
	var last []byte
	created(p, &last)
	h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
	if code, ans := actCall(h, "Reply", replyIn("hello é")); code != 200 {
		t.Fatalf("%d %s", code, ans)
	}
	if lastMethod != "POST" || lastQuery != "" {
		t.Errorf("the request is %s with query %q", lastMethod, lastQuery)
	}
	top := members(t, last, "repo", "collection", "record")
	if str(t, top["collection"]) != "app.bsky.feed.post" {
		t.Errorf("body %s", last)
	}
	rec := members(t, top["record"], "$type", "text", "reply", "createdAt")
	if str(t, rec["$type"]) != "app.bsky.feed.post" || str(t, rec["text"]) != "hello é" {
		t.Errorf("record %s", top["record"])
	}
	r := members(t, rec["reply"], "root", "parent")
	root := members(t, r["root"], "uri", "cid")
	parent := members(t, r["parent"], "uri", "cid")
	if str(t, root["uri"]) != postA || str(t, root["cid"]) != "bafyA1" || str(t, parent["uri"]) != postB || str(t, parent["cid"]) != "bafyB2" {
		t.Errorf("reply %s", rec["reply"])
	}
	checkCreatedAt(t, rec["createdAt"])
}

func TestTheServersRefusalsMapToCodes(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		code   string
		in     string
	}{
		{"400", 400, `{"error":"InvalidRecord","message":"bad"}`, "invalid_argument", `InvalidRecord`},
		{"500", 500, `{}`, "unknown", "500"},
		{"no cid", 200, `{"uri":"at://x"}`, "internal", "cid"},
		{"no uri", 200, `{"cid":"c"}`, "internal", "uri"},
		{"array", 200, `[1]`, "internal", "object"},
		{"above 1 MiB", 200, `{"uri":"a","cid":"c","x":"` + strings.Repeat("a", 1<<20) + `"}`, "internal", "1 MiB"},
	}
	for _, c := range cases {
		p := newPDS(t)
		p.other = func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
			w.Write([]byte(c.body))
		}
		h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
		code, ans := actCall(h, "Like", likeIn)
		if codeOf(t, ans) != c.code || !strings.Contains(ans, c.in) {
			t.Errorf("%s: %d %s", c.name, code, ans)
		}
	}
}

func TestEachActHasItsOwnBound(t *testing.T) {
	p := newPDS(t)
	var last []byte
	created(p, &last)
	h, a := actHandler(newTestSession(t, p, nil), nil, 2, 1)
	for i := 0; i < 2; i++ {
		if code, ans := actCall(h, "Like", likeIn); code != 200 {
			t.Fatalf("like %d: %d %s", i, code, ans)
		}
	}
	n := len(p.requests())
	code, ans := actCall(h, "Like", likeIn)
	if code != 503 || codeOf(t, ans) != "unavailable" || !strings.Contains(ans, "the service's bound of 2 likes in an hour is reached") {
		t.Errorf("third like: %d %s", code, ans)
	}
	if len(p.requests()) != n {
		t.Errorf("a refused like sent a request")
	}
	if code, ans := actCall(h, "Reply", replyIn("a")); code != 200 {
		t.Errorf("reply: %d %s", code, ans)
	}
	if _, ans := actCall(h, "Reply", replyIn("a")); !strings.Contains(ans, "the service's bound of 1 reply in an hour is reached") {
		t.Errorf("second reply: %s", ans)
	}
	// An hour later, a like passes.
	a.mu.Lock()
	for i := range a.likes {
		a.likes[i] = a.likes[i].Add(-time.Hour)
	}
	a.mu.Unlock()
	if code, ans := actCall(h, "Like", likeIn); code != 200 {
		t.Errorf("like after an hour: %d %s", code, ans)
	}
}

func TestACallThatTheServerRefusesCounts(t *testing.T) {
	p := newPDS(t)
	p.other = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":"InvalidRequest","message":"no"}`))
	}
	h, _ := actHandler(newTestSession(t, p, nil), nil, 1, 1)
	if code, _ := actCall(h, "Like", likeIn); code != 400 {
		t.Fatalf("first: %d", code)
	}
	if code, ans := actCall(h, "Like", likeIn); code != 503 {
		t.Errorf("second: %d %s", code, ans)
	}
}

func TestABoundOfZeroRefusesEachCallAndSignsInNever(t *testing.T) {
	p := newPDS(t)
	h, _ := actHandler(newTestSession(t, p, nil), nil, 0, 0)
	if code, ans := actCall(h, "Like", likeIn); code != 503 || !strings.Contains(ans, "bound of 0 likes") {
		t.Errorf("%d %s", code, ans)
	}
	if code, _ := actCall(h, "Reply", replyIn("a")); code != 503 {
		t.Errorf("reply: %d", code)
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("%d requests", n)
	}
}

func TestACallThatFailsToSignInCounts(t *testing.T) {
	p := newPDS(t)
	p.signInCode = 401
	h, _ := actHandler(newTestSession(t, p, nil), nil, 1, 1)
	actCall(h, "Like", likeIn)
	n := len(p.requests())
	if code, _ := actCall(h, "Like", likeIn); code != 503 || len(p.requests()) != n {
		t.Errorf("the second like was not refused by the bound")
	}
}

func TestEachActIsLoggedWithItsRealm(t *testing.T) {
	p := newPDS(t)
	var last []byte
	created(p, &last)
	var logs bytes.Buffer
	h, _ := actHandler(newTestSession(t, p, nil), slog.New(slog.NewTextHandler(&logs, nil)), 5, 5)
	actCall(h, "Like", likeIn)
	for _, w := range []string{"msg=act", "realm=/simbot/bot", "act=like", "on=" + postA, "record=at://did:plc:bot/app.bsky.feed.like/3kzzzzzzzzzzz"} {
		if !strings.Contains(logs.String(), w) {
			t.Errorf("the log lacks %q: %s", w, logs.String())
		}
	}
	logs.Reset()
	actCall(h, "Reply", replyIn("a secret sentence"))
	actCall(h, "Reply", replyIn(""))
	for _, w := range []string{"act=reply", "on=" + postB, "error=invalid_argument"} {
		if !strings.Contains(logs.String(), w) {
			t.Errorf("the log lacks %q: %s", w, logs.String())
		}
	}
	if strings.Contains(logs.String(), "secret sentence") {
		t.Errorf("the log holds the text: %s", logs.String())
	}
	logs.Reset()
	actCall(h, "Like", `{"uri":"at://bad","cid":"c"}`)
	if strings.Contains(logs.String(), "on=") {
		t.Errorf("the log names a uri that failed: %s", logs.String())
	}
}

func TestEachActIsLoggedWithItsTraceContext(t *testing.T) {
	const trace, span = "4bf92f3577b34da6a3ce929d0e0e4736", "00f067aa0ba902b7"
	p := newPDS(t)
	var last []byte
	created(p, &last)
	var logs bytes.Buffer
	h, _ := actHandler(newTestSession(t, p, nil), slog.New(slog.NewTextHandler(&logs, nil)), 5, 5)
	send := func(traceparent string) {
		logs.Reset()
		r := servicetest.NewRequest("/simbot/bot", "POST", "/bsky.test/Like", likeIn)
		if traceparent != "" {
			r.Header.Set(service.TraceHeader, traceparent)
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	send("00-" + trace + "-" + span + "-01")
	for _, w := range []string{"msg=act", "trace_id=" + trace, "parent_span_id=" + span} {
		if !strings.Contains(logs.String(), w) {
			t.Errorf("the log lacks %q: %s", w, logs.String())
		}
	}
	for _, header := range []string{"", "00-" + trace + "-" + span} {
		send(header)
		if !strings.Contains(logs.String(), "msg=act") || strings.Contains(logs.String(), "trace_id") || strings.Contains(logs.String(), "parent_span_id") {
			t.Errorf("header %q: the log is %s", header, logs.String())
		}
	}
}

func TestNoSecretReachesALogOrAnAnswerOfAct(t *testing.T) {
	p := newPDS(t)
	var last []byte
	created(p, &last)
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s := newTestSession(t, p, log)
	h, _ := actHandler(s, log, 100, 100)
	var answers []string
	record := func(endpoint, body string) {
		_, ans := actCall(h, endpoint, body)
		answers = append(answers, ans)
	}
	record("Like", likeIn)
	record("Reply", replyIn("hi"))
	p.expire()
	p.refreshOK = false
	record("Like", likeIn)
	p.mu.Lock()
	p.other = func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":"InvalidRecord","message":"no"}`))
	}
	p.mu.Unlock()
	record("Like", likeIn)
	p.expire()
	p.mu.Lock()
	p.signInCode = 401
	p.mu.Unlock()
	record("Like", likeIn)
	s.failedAt = s.failedAt.Add(-time.Hour)
	record("Like", likeIn)
	if p.signIns != 2 || p.refreshes < 1 {
		t.Fatalf("the test did not run its life: %d sign-ins, %d refreshes", p.signIns, p.refreshes)
	}
	all := logs.String() + strings.Join(answers, "\n")
	for _, secret := range []string{testPassword, "access-s1", "refresh-s1", "access-s2", "refresh-s2"} {
		if strings.Contains(all, secret) {
			t.Errorf("the log or an answer holds %q", secret)
		}
	}
}
