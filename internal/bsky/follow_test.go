package bsky

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

const followed = "did:plc:abcdefghijklmnopqrstuvwx"

func followHandler(s *Session, log *slog.Logger, follows int) http.Handler {
	return service.Handler(NewAccount(AccountConfig{Name: "bsky.test", Session: s, Log: log, MaxLikesPerHour: 5, MaxRepliesPerHour: 5, MaxPostsPerHour: 5, MaxFollowsPerHour: follows}))
}

func TestFollowSendsOneRecordWithTheAccount(t *testing.T) {
	p, r := keyedPDS(t)
	var logs bytes.Buffer
	h := followHandler(newTestSession(t, p, nil), slog.New(slog.NewTextHandler(&logs, nil)), 5)
	code, ans := actCall(h, "Follow", withKey(`{"did":"`+followed+`"}`, `"`+keyA+`"`))
	const uri = "at://did:plc:bot/app.bsky.graph.follow/" + keyA
	if code != 200 || !strings.Contains(ans, uri) {
		t.Fatalf("%d %s", code, ans)
	}
	top := members(t, r.bodies[0], "repo", "collection", "rkey", "record")
	record := members(t, top["record"], "$type", "subject", "createdAt")
	if str(t, top["collection"]) != "app.bsky.graph.follow" || str(t, record["$type"]) != "app.bsky.graph.follow" || str(t, record["subject"]) != followed {
		t.Errorf("body %s", r.bodies[0])
	}
	for _, w := range []string{"act=follow", "on=" + followed, "record=" + uri} {
		if !strings.Contains(logs.String(), w) {
			t.Errorf("the log lacks %q: %s", w, logs.String())
		}
	}
}

// TestASecondTryOfAFollowIsTheSameFollow holds that the key makes a retry
// safe, and that a key of another account's follow is no success.
func TestASecondTryOfAFollowIsTheSameFollow(t *testing.T) {
	p, r := keyedPDS(t)
	h := followHandler(newTestSession(t, p, nil), nil, 5)
	body := withKey(`{"did":"`+followed+`"}`, `"`+keyA+`"`)
	_, first := actCall(h, "Follow", body)
	code, second := actCall(h, "Follow", body)
	if code != 200 || first != second || len(r.records) != 1 {
		t.Errorf("%d %s after %s, with %d records", code, second, first, len(r.records))
	}
	other := withKey(`{"did":"did:plc:zzzzzzzzzzzzzzzzzzzzzzzz"}`, `"`+keyA+`"`)
	if code, ans := actCall(h, "Follow", other); code == 200 || codeOf(t, ans) != "already_exists" {
		t.Errorf("another account: %d %s", code, ans)
	}
}

// TestAServiceFollowsNobodyUnlessTheOperatorSaysSo holds that the zero value
// of the bound, which is also the default of the flag, sends nothing.
func TestAServiceFollowsNobodyUnlessTheOperatorSaysSo(t *testing.T) {
	p := newPDS(t)
	h := followHandler(newTestSession(t, p, nil), nil, 0)
	if code, ans := actCall(h, "Follow", `{"did":"`+followed+`"}`); code != 503 || !strings.Contains(ans, "bound of 0 follows") {
		t.Errorf("%d %s", code, ans)
	}
	h = followHandler(newTestSession(t, p, nil), nil, 5)
	for _, did := range []string{"", "bot.example", "did:plc:short", followed + "/x", "at://" + followed, "did:key:abc"} {
		if code, ans := actCall(h, "Follow", `{"did":"`+did+`"}`); code != 400 || codeOf(t, ans) != "invalid_argument" {
			t.Errorf("%q: %d %s", did, code, ans)
		}
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("the service made %d requests", n)
	}
}
