package bsky

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

const (
	kept    = "did:plc:zzzzzzzzzzzzzzzzzzzzzzzz"
	follows = "app.bsky.graph.follow"
)

func unfollowHandler(s *Session, log *slog.Logger, unfollows int) http.Handler {
	return service.Handler(NewAccount(AccountConfig{Name: "bsky.test", Session: s, Log: log, MaxUnfollowsPerHour: unfollows}))
}

// follow adds a follow record of the account to the stand-in, under a key.
func (r *packRepo) follow(collection, key, subject string) {
	if r.records[collection] == nil {
		r.records[collection] = map[string]json.RawMessage{}
	}
	r.records[collection][key], _ = json.Marshal(followRecord{Type: collection, Subject: subject, CreatedAt: "2026-12-01T00:00:00.000Z"})
}

func (r *packRepo) subjects(collection string) []string {
	var out []string
	for _, v := range r.records[collection] {
		var f followRecord
		json.Unmarshal(v, &f)
		out = append(out, f.Subject)
	}
	return out
}

// TestUnfollowDeletesEachRecordOfTheAccountAndNoOther holds that the read
// goes through each page, that a record of another account and a record of
// another collection stay, and that the call is the same when sent again.
func TestUnfollowDeletesEachRecordOfTheAccountAndNoOther(t *testing.T) {
	p, r := packPDS(t)
	for i := range 250 {
		subject := kept
		if i%100 == 7 || i == 249 {
			subject = followed // keys sort as numbers, so these sit in all three pages
		}
		r.follow(follows, fmt.Sprintf("k%05d", i), subject)
	}
	r.follow("app.bsky.graph.block", "b0001", followed)
	var logs bytes.Buffer
	h := unfollowHandler(newTestSession(t, p, nil), slog.New(slog.NewTextHandler(&logs, nil)), 5)
	code, ans := actCall(h, "Unfollow", `{"did":"`+followed+`"}`)
	var out struct{ Removed []string }
	if err := json.Unmarshal([]byte(ans), &out); err != nil || code != 200 {
		t.Fatalf("%d %s", code, ans)
	}
	want := "at://did:plc:bot/" + follows + "/k00007 at://did:plc:bot/" + follows + "/k00107 at://did:plc:bot/" + follows + "/k00207 at://did:plc:bot/" + follows + "/k00249"
	if strings.Join(out.Removed, " ") != want {
		t.Errorf("removed %v", out.Removed)
	}
	for _, s := range r.subjects(follows) {
		if s != kept {
			t.Errorf("a follow of %s stays", s)
		}
	}
	if n := len(r.records[follows]); n != 246 || len(r.records["app.bsky.graph.block"]) != 1 {
		t.Errorf("%d follows and %d blocks stay", n, len(r.records["app.bsky.graph.block"]))
	}
	for _, w := range []string{"act=unfollow", "on=" + followed, "removed=4"} {
		if !strings.Contains(logs.String(), w) {
			t.Errorf("the log lacks %q: %s", w, logs.String())
		}
	}
	batches := len(r.batches)
	code, ans = actCall(h, "Unfollow", `{"did":"`+followed+`"}`)
	if code != 200 || strings.TrimSpace(ans) != `{"removed":[]}` || len(r.batches) != batches {
		t.Errorf("a second call: %d %s, %d batches", code, ans, len(r.batches))
	}
}

// TestUnfollowDeletesInBatchesOfTheServersBound holds that more than 200
// records of one account make more than one write.
func TestUnfollowDeletesInBatchesOfTheServersBound(t *testing.T) {
	p, r := packPDS(t)
	for i := range 450 {
		r.follow(follows, fmt.Sprintf("k%05d", i), followed)
	}
	code, ans := actCall(unfollowHandler(newTestSession(t, p, nil), nil, 1), "Unfollow", `{"did":"`+followed+`"}`)
	if code != 200 || len(r.records[follows]) != 0 || len(r.batches) != 3 || strings.Count(ans, "at://") != 450 {
		t.Errorf("%d, %d records stay, %d batches", code, len(r.records[follows]), len(r.batches))
	}
}

func TestUnfollowOfAnAccountThatIsNotFollowedIsNoError(t *testing.T) {
	p, r := packPDS(t)
	r.follow(follows, "k00001", kept)
	code, ans := actCall(unfollowHandler(newTestSession(t, p, nil), nil, 1), "Unfollow", `{"did":"`+followed+`"}`)
	if code != 200 || strings.TrimSpace(ans) != `{"removed":[]}` || len(r.batches) != 0 {
		t.Errorf("%d %s, %d batches", code, ans, len(r.batches))
	}
}

// TestUnfollowOnDelveReadsItsCollection holds that the collection is the
// network's: a follow of the other network stays.
func TestUnfollowOnDelveReadsItsCollection(t *testing.T) {
	p, r := packPDS(t)
	r.follow("town.delve.graph.follow", "k00001", followed)
	r.follow(follows, "k00002", followed)
	h := delveAccount(newTestSession(t, p, nil))
	code, ans := actCall(h, "Unfollow", `{"did":"`+followed+`"}`)
	if code != 200 || !strings.Contains(ans, "town.delve.graph.follow/k00001") || len(r.records["town.delve.graph.follow"]) != 0 || len(r.records[follows]) != 1 {
		t.Errorf("%d %s", code, ans)
	}
}

// TestUnfollowRefusesEachCallWhenTheBoundIs0 holds that the zero value sends
// nothing, and that a bad did sends nothing and counts nothing.
func TestUnfollowRefusesEachCallWhenTheBoundIs0(t *testing.T) {
	p := newPDS(t)
	if code, ans := actCall(unfollowHandler(newTestSession(t, p, nil), nil, 0), "Unfollow", `{"did":"`+followed+`"}`); code != 503 || !strings.Contains(ans, "bound of 0 unfollows") {
		t.Errorf("%d %s", code, ans)
	}
	h := unfollowHandler(newTestSession(t, p, nil), nil, 1)
	for _, did := range []string{"", "bot.example", "did:plc:short", followed + "/x", "at://" + followed, "did:key:abc"} {
		if code, ans := actCall(h, "Unfollow", `{"did":"`+did+`"}`); code != 400 || codeOf(t, ans) != "invalid_argument" {
			t.Errorf("%q: %d %s", did, code, ans)
		}
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("the service made %d requests", n)
	}
}

// TestUnfollowCountsEachCallThatMayDelete holds that a call that finds
// nothing counts too, and that a failed one does.
func TestUnfollowCountsEachCallThatMayDelete(t *testing.T) {
	p, _ := packPDS(t)
	h := unfollowHandler(newTestSession(t, p, nil), nil, 2)
	for i, want := range []int{200, 200, 503} {
		if code, ans := actCall(h, "Unfollow", `{"did":"`+followed+`"}`); code != want || want == 503 && !strings.Contains(ans, "bound of 2 unfollows") {
			t.Errorf("call %d: %d %s", i, code, ans)
		}
	}
	p, _ = packPDS(t)
	defer func(old http.HandlerFunc) { p.other = old }(p.other)
	p.other = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }
	h = unfollowHandler(newTestSession(t, p, nil), nil, 1)
	actCall(h, "Unfollow", `{"did":"`+followed+`"}`)
	if code, _ := actCall(h, "Unfollow", `{"did":"`+followed+`"}`); code != 503 {
		t.Errorf("a failed call counts for nothing: %d", code)
	}
}

func TestUnfollowErrors(t *testing.T) {
	for _, c := range []struct {
		name  string
		serve func(w http.ResponseWriter, q *http.Request, list, write http.HandlerFunc)
		code  int
		kind  string
	}{
		{"the read gets a status 500", func(w http.ResponseWriter, q *http.Request, list, write http.HandlerFunc) {
			w.WriteHeader(500)
		}, 503, "unavailable"},
		{"the read gets a status 400", func(w http.ResponseWriter, q *http.Request, list, write http.HandlerFunc) {
			w.WriteHeader(400)
		}, 503, "unavailable"},
		{"the read gets no answer", func(w http.ResponseWriter, q *http.Request, list, write http.HandlerFunc) {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		}, 503, "unavailable"},
		{"the read is not in its form", func(w http.ResponseWriter, q *http.Request, list, write http.HandlerFunc) {
			io.WriteString(w, `{"records":"x"}`)
		}, 500, "internal"},
		{"the delete gets a status 500", func(w http.ResponseWriter, q *http.Request, list, write http.HandlerFunc) {
			if strings.HasSuffix(q.URL.Path, "applyWrites") {
				w.WriteHeader(500)
				return
			}
			list(w, q)
		}, 500, "unknown"},
		{"the delete gets no answer", func(w http.ResponseWriter, q *http.Request, list, write http.HandlerFunc) {
			if strings.HasSuffix(q.URL.Path, "applyWrites") {
				conn, _, _ := w.(http.Hijacker).Hijack()
				conn.Close()
				return
			}
			list(w, q)
		}, 500, "unknown"},
		{"the delete gets a status 400", func(w http.ResponseWriter, q *http.Request, list, write http.HandlerFunc) {
			if strings.HasSuffix(q.URL.Path, "applyWrites") {
				w.WriteHeader(400)
				return
			}
			list(w, q)
		}, 400, "invalid_argument"},
	} {
		p := newPDS(t)
		p.other = func(w http.ResponseWriter, q *http.Request) {
			c.serve(w, q, func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, `{"records":[{"uri":"at://did:plc:bot/`+follows+`/k00001","cid":"c","value":{"subject":"`+followed+`"}}]}`)
			}, nil)
		}
		code, ans := actCall(unfollowHandler(newTestSession(t, p, nil), nil, 1), "Unfollow", `{"did":"`+followed+`"}`)
		if code != c.code || codeOf(t, ans) != c.kind {
			t.Errorf("%s: %d %s", c.name, code, ans)
		}
		if c.kind == "unknown" && !strings.Contains(ans, "may have deleted the records") {
			t.Errorf("%s: the message does not say deleted: %s", c.name, ans)
		}
	}
}

func TestUnfollowWithNoSignInIsUnavailable(t *testing.T) {
	p := newPDS(t)
	p.signInCode = 500
	if code, ans := actCall(unfollowHandler(newTestSession(t, p, nil), nil, 1), "Unfollow", `{"did":"`+followed+`"}`); code != 503 || codeOf(t, ans) != "unavailable" {
		t.Errorf("%d %s", code, ans)
	}
}
