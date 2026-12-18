package bsky

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const keyA, keyB = "3kaaaaaaaaaaa", "3kbbbbbbbbbbb"

// repo is a stand-in for the account's repository: createRecord keeps a
// record under its rkey and refuses a second one with status 400, and
// getRecord reads one. lose makes the next createRecord keep its record and
// close the connection with no answer.
type repo struct {
	mu      sync.Mutex
	records map[string]json.RawMessage // by collection/rkey
	bodies  [][]byte                   // the body of each createRecord
	lose    bool
	reads   int
	read    http.HandlerFunc // answers getRecord instead of the repo, when set
}

func keyedPDS(t *testing.T) (*pds, *repo) {
	p := newPDS(t)
	r := &repo{records: map[string]json.RawMessage{}}
	p.other = func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		switch req.URL.Path {
		case "/xrpc/com.atproto.repo.createRecord":
			b, _ := io.ReadAll(req.Body)
			r.bodies = append(r.bodies, b)
			var in struct {
				Collection, RKey string
				Record           json.RawMessage
			}
			json.Unmarshal(b, &in)
			if in.RKey == "" {
				in.RKey = "3kgeneratedxx"
			}
			id := in.Collection + "/" + in.RKey
			if _, ok := r.records[id]; ok {
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"InvalidRequest","message":"Record already exists"}`))
				return
			}
			r.records[id] = in.Record
			if r.lose {
				r.lose = false
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
				return
			}
			w.Write([]byte(`{"uri":"at://did:plc:bot/` + id + `","cid":"bafy` + in.RKey + `"}`))
		case "/xrpc/com.atproto.repo.getRecord":
			r.reads++
			if r.read != nil {
				r.read(w, req)
				return
			}
			q := req.URL.Query()
			id := q.Get("collection") + "/" + q.Get("rkey")
			v, ok := r.records[id]
			if !ok || q.Get("repo") != "did:plc:bot" {
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"RecordNotFound","message":"no"}`))
				return
			}
			w.Write([]byte(`{"uri":"at://did:plc:bot/` + id + `","cid":"bafy` + q.Get("rkey") + `","value":` + string(v) + `}`))
		}
	}
	return p, r
}

func withKey(body, key string) string {
	return strings.TrimSuffix(body, "}") + `,"key":` + key + `}`
}

func TestAKeyIsSentAsTheRkey(t *testing.T) {
	for _, c := range []struct{ endpoint, body, collection string }{
		{"Like", likeIn, "app.bsky.feed.like"},
		{"Reply", replyIn("hi"), "app.bsky.feed.post"},
	} {
		p, r := keyedPDS(t)
		h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
		code, ans := actCall(h, c.endpoint, withKey(c.body, `"`+keyA+`"`))
		if code != 200 || !strings.Contains(ans, c.collection+"/"+keyA) {
			t.Fatalf("%s: %d %s", c.endpoint, code, ans)
		}
		top := members(t, r.bodies[0], "repo", "collection", "rkey", "record")
		if str(t, top["rkey"]) != keyA {
			t.Errorf("%s: body %s", c.endpoint, r.bodies[0])
		}
	}
}

func TestACallWithoutAKeySendsNoRkeyAndReadsNoRecord(t *testing.T) {
	p, r := keyedPDS(t)
	p.other = func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.reads++
		r.mu.Unlock()
		w.WriteHeader(400)
		w.Write([]byte(`{"error":"InvalidRecord","message":"bad"}`))
	}
	h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
	code, ans := actCall(h, "Like", likeIn)
	if code != 400 || codeOf(t, ans) != "invalid_argument" || r.reads != 1 {
		t.Errorf("%d %s, %d requests", code, ans, r.reads)
	}
	for _, q := range p.requests() {
		if strings.Contains(q, "getRecord") {
			t.Errorf("a call without a key read a record")
		}
	}
	rp, rr := keyedPDS(t)
	h, _ = actHandler(newTestSession(t, rp, nil), nil, 5, 5)
	actCall(h, "Like", likeIn)
	if strings.Contains(string(rr.bodies[0]), "rkey") {
		t.Errorf("body %s", rr.bodies[0])
	}
}

func TestARetryAfterALostAnswerGivesTheFirstRecord(t *testing.T) {
	for _, c := range []struct{ endpoint, body, id string }{
		{"Like", likeIn, "app.bsky.feed.like/" + keyA},
		{"Reply", replyIn("hi"), "app.bsky.feed.post/" + keyA},
	} {
		p, r := keyedPDS(t)
		var logs bytes.Buffer
		h, _ := actHandler(newTestSession(t, p, nil), slog.New(slog.NewTextHandler(&logs, nil)), 5, 5)
		body := withKey(c.body, `"`+keyA+`"`)
		r.lose = true
		if code, ans := actCall(h, c.endpoint, body); code != 500 || codeOf(t, ans) != "unknown" {
			t.Fatalf("%s lost: %d %s", c.endpoint, code, ans)
		}
		time.Sleep(2 * time.Millisecond) // createdAt differs
		code, ans := actCall(h, c.endpoint, body)
		if code != 200 || !strings.Contains(ans, "at://did:plc:bot/"+c.id) || !strings.Contains(ans, "bafy"+keyA) {
			t.Fatalf("%s retry: %d %s", c.endpoint, code, ans)
		}
		if len(r.records) != 1 {
			t.Errorf("%s: %d records", c.endpoint, len(r.records))
		}
		if !strings.Contains(logs.String(), "existing=true") || strings.Contains(strings.Split(logs.String(), "\n")[0], "existing") {
			t.Errorf("%s: the log is %s", c.endpoint, logs.String())
		}
	}
}

func TestAKeyThatNamesAnotherRecordIsAlreadyExists(t *testing.T) {
	for _, c := range []struct{ name, endpoint, first, second string }{
		{"like", "Like", likeIn, `{"uri":"` + postB + `","cid":"bafyB2"}`},
		{"like cid", "Like", likeIn, `{"uri":"` + postA + `","cid":"bafyOTHER"}`},
		{"reply text", "Reply", replyIn("one"), replyIn("two")},
		{"reply parent", "Reply", replyIn("one"), strings.Replace(replyIn("one"), postB, postA, 1)},
		{"reply root", "Reply", replyIn("one"), strings.Replace(replyIn("one"), `"root":{"uri":"`+postA, `"root":{"uri":"`+postB, 1)},
	} {
		p, r := keyedPDS(t)
		h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
		if code, ans := actCall(h, c.endpoint, withKey(c.first, `"`+keyA+`"`)); code != 200 {
			t.Fatalf("%s first: %d %s", c.name, code, ans)
		}
		code, ans := actCall(h, c.endpoint, withKey(c.second, `"`+keyA+`"`))
		if code != 409 || codeOf(t, ans) != "already_exists" || !strings.Contains(ans, "another record") {
			t.Errorf("%s: %d %s", c.name, code, ans)
		}
		if len(r.records) != 1 {
			t.Errorf("%s: %d records", c.name, len(r.records))
		}
	}
}

func TestAKeyThatNamesNoRecordGivesTheRefusalOfCreateRecord(t *testing.T) {
	p, _ := keyedPDS(t)
	p.other = func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Path, "getRecord") {
			w.WriteHeader(400)
			w.Write([]byte(`{"error":"RecordNotFound","message":"no"}`))
			return
		}
		w.WriteHeader(400)
		w.Write([]byte(`{"error":"InvalidRecord","message":"bad"}`))
	}
	h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
	code, ans := actCall(h, "Like", withKey(likeIn, `"`+keyA+`"`))
	if code != 400 || codeOf(t, ans) != "invalid_argument" || !strings.Contains(ans, "InvalidRecord") {
		t.Errorf("%d %s", code, ans)
	}
}

func TestAFailedReadOfTheKeyIsUnavailableAndTheCallMayBeSentAgain(t *testing.T) {
	for name, read := range map[string]http.HandlerFunc{
		"500": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) },
		"no answer": func(w http.ResponseWriter, r *http.Request) {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		},
	} {
		p, r := keyedPDS(t)
		r.records["app.bsky.feed.like/"+keyA] = json.RawMessage(`{}`)
		r.read = read
		h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
		code, ans := actCall(h, "Like", withKey(likeIn, `"`+keyA+`"`))
		if code != 503 || codeOf(t, ans) != "unavailable" {
			t.Errorf("%s: %d %s", name, code, ans)
		}
	}
}

func TestABadKeyIsInvalidArgumentAndSendsNothing(t *testing.T) {
	p, _ := keyedPDS(t)
	h, _ := actHandler(newTestSession(t, p, nil), nil, 1, 1)
	for _, k := range []string{`""`, `"3kaaaaaaaaaa"`, `"3kaaaaaaaaaaaa"`, `"3KAAAAAAAAAAA"`, `"3k1aaaaaaaaaa"`, `"self"`, `7`} {
		for _, c := range []struct{ endpoint, body string }{{"Like", likeIn}, {"Reply", replyIn("hi")}} {
			code, ans := actCall(h, c.endpoint, withKey(c.body, k))
			if code != 400 || codeOf(t, ans) != "invalid_argument" {
				t.Errorf("%s %s: %d %s", c.endpoint, k, code, ans)
			}
		}
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("%d requests", n)
	}
	// The bound of 1 is still whole: a bad key counts nothing.
	if code, ans := actCall(h, "Like", withKey(likeIn, `"`+keyA+`"`)); code != 200 {
		t.Errorf("%d %s", code, ans)
	}
}

func TestEachPathOfMayHaveBeenSentIsUnknownAndEachPathOfNothingSentIsUnavailable(t *testing.T) {
	hijack := func(w http.ResponseWriter, r *http.Request) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		conn.Close()
	}
	cut := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.Write([]byte("x"))
	}
	status := func(n int) http.HandlerFunc { return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(n) } }
	for _, c := range []struct {
		name  string
		other http.HandlerFunc
		code  string
	}{
		{"no answer", hijack, "unknown"},
		{"cut short", cut, "unknown"},
		{"500", status(500), "unknown"},
		{"404", status(404), "unknown"},
		{"429", status(429), "unknown"},
	} {
		for _, e := range []struct{ endpoint, body string }{{"Like", likeIn}, {"Reply", replyIn("hi")}} {
			p := newPDS(t)
			p.other = c.other
			h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
			_, ans := actCall(h, e.endpoint, e.body)
			if codeOf(t, ans) != c.code {
				t.Errorf("%s %s: %s", e.endpoint, c.name, ans)
			}
		}
	}
	for _, e := range []struct{ endpoint, body string }{{"Like", likeIn}, {"Reply", replyIn("hi")}} {
		// A refused connection: nothing was sent.
		u, _ := ParseOrigin("http://127.0.0.1:1")
		s := NewSession(SessionConfig{Origin: u, Account: "bot.example", KeyFile: keyFileOf(t, testPassword+"\n"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
		h, _ := actHandler(s, nil, 5, 5)
		if code, ans := actCall(h, e.endpoint, e.body); code != 503 || codeOf(t, ans) != "unavailable" {
			t.Errorf("%s refused: %d %s", e.endpoint, code, ans)
		}
		// No sign-in, and the bound.
		p := newPDS(t)
		p.signInCode = 401
		h, _ = actHandler(newTestSession(t, p, nil), nil, 5, 5)
		if code, ans := actCall(h, e.endpoint, e.body); code != 503 || codeOf(t, ans) != "unavailable" {
			t.Errorf("%s no sign-in: %d %s", e.endpoint, code, ans)
		}
		h, _ = actHandler(newTestSession(t, newPDS(t), nil), nil, 0, 0)
		if code, ans := actCall(h, e.endpoint, e.body); code != 503 || codeOf(t, ans) != "unavailable" {
			t.Errorf("%s bound: %d %s", e.endpoint, code, ans)
		}
	}
}

func TestATimeOutAfterTheRequestWentOutIsSentAndARefusedConnectionIsNot(t *testing.T) {
	p := newPDS(t)
	s := newTestSession(t, p, nil)
	if _, _, err := s.Call(context.Background(), http.MethodGet, "x.y", url.Values{}, nil); err != nil {
		t.Fatal(err)
	}
	p.other = func(w http.ResponseWriter, r *http.Request) { time.Sleep(300 * time.Millisecond) }
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, _, err := s.Call(ctx, http.MethodPost, "x.y", nil, []byte(`{}`))
	var sent sentError
	if !errors.As(err, &sent) || !isUnavailable(err) {
		t.Errorf("a time-out after the request: %v", err)
	}
	u, _ := ParseOrigin("http://127.0.0.1:1")
	refused := NewSession(SessionConfig{Origin: u, Account: "bot.example", KeyFile: keyFileOf(t, testPassword+"\n"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	refused.access = "t"
	_, _, err = refused.Call(context.Background(), http.MethodPost, "x.y", nil, []byte(`{}`))
	if errors.As(err, &sent) || !isUnavailable(err) {
		t.Errorf("a refused connection: %v", err)
	}
}

func TestAnAnswerOfTheReadOfTheKeyWithoutAMemberIsInternal(t *testing.T) {
	for name, body := range map[string]string{
		"no uri":   `{"cid":"bafy","value":{}}`,
		"no cid":   `{"uri":"at://x","value":{}}`,
		"no value": `{"uri":"at://x","cid":"bafy"}`,
	} {
		p, r := keyedPDS(t)
		r.records["app.bsky.feed.like/"+keyA] = json.RawMessage(`{}`)
		r.read = func(w http.ResponseWriter, req *http.Request) { w.Write([]byte(body)) }
		h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
		code, ans := actCall(h, "Like", withKey(likeIn, `"`+keyA+`"`))
		if code != 500 || codeOf(t, ans) != "internal" {
			t.Errorf("%s: %d %s", name, code, ans)
		}
	}
}

func TestACallThatReadsTheKeyStatesTheStatusOfCreateRecord(t *testing.T) {
	t.Run("same act", func(t *testing.T) {
		p, _ := keyedPDS(t)
		h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
		accountServe(h, "Like", withKey(likeIn, `"`+keyA+`"`))
		wantFacts(t, "same", accountServe(h, "Like", withKey(likeIn, `"`+keyA+`"`)), "upstream.status_code=400")
	})
	t.Run("another act", func(t *testing.T) {
		p, _ := keyedPDS(t)
		h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
		accountServe(h, "Like", withKey(likeIn, `"`+keyA+`"`))
		other := `{"uri":"` + postB + `","cid":"bafyB2"}`
		wantFacts(t, "other", accountServe(h, "Like", withKey(other, `"`+keyA+`"`)), "upstream.status_code=400")
	})
	t.Run("read fails", func(t *testing.T) {
		p, r := keyedPDS(t)
		r.records["app.bsky.feed.like/"+keyA] = json.RawMessage(`{}`)
		r.read = func(w http.ResponseWriter, req *http.Request) { w.WriteHeader(500) }
		h, _ := actHandler(newTestSession(t, p, nil), nil, 5, 5)
		wantFacts(t, "fails", accountServe(h, "Like", withKey(likeIn, `"`+keyA+`"`)), "upstream.status_code=400", "error.type=upstream")
	})
}
