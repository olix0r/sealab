package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// TestEachBoundOfTheCommandReachesItsAct runs the command before a stand-in
// server with another bound for each act, and calls each act until it is
// refused. So no flag is lost on its way, and none bounds another act.
func TestEachBoundOfTheCommandReachesItsAct(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if strings.HasSuffix(r.URL.Path, "createSession") {
			io.WriteString(w, `{"accessJwt":"a","refreshJwt":"r","did":"did:plc:bot","handle":"bot.example"}`)
			return
		}
		io.WriteString(w, `{"uri":"at://did:plc:bot/app.bsky.feed.post/3kzzzzzzzzzzz","cid":"bafyNEW"}`)
	}))
	defer srv.Close()
	sock := filepath.Join(t.TempDir(), "s")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- serve(ctx, []string{"--name", "bsky.account", "--mode", "account", "--account", "bot.example", "--key", goodKey(t), "--socket", sock, "--insecure-upstream", srv.URL,
			"--max-likes-per-hour", "1", "--max-replies-per-hour", "2", "--max-posts-per-hour", "3", "--max-follows-per-hour", "4", "--max-unfollows-per-hour", "5"}, io.Discard, io.Discard)
	}()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	}()
	for i := 0; i < 500; i++ {
		// The path is there before the server listens on it.
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	const ref = `{"uri":"at://did:plc:abcdefghijklmnopqrstuvwx/app.bsky.feed.post/3kabcdefghijk","cid":"bafyA1"}`
	for _, c := range []struct {
		endpoint, body string
		bound          int
	}{
		{"Like", ref, 1},
		{"Reply", `{"root":` + ref + `,"parent":` + ref + `,"text":"hi"}`, 2},
		{"Post", `{"text":"hi"}`, 3},
		{"Follow", `{"did":"did:plc:abcdefghijklmnopqrstuvwx"}`, 4},
		{"Unfollow", `{"did":"did:plc:abcdefghijklmnopqrstuvwx"}`, 5},
	} {
		for n := 1; n <= c.bound+1; n++ {
			req, _ := http.NewRequest("POST", "http://s/bsky.account/"+c.endpoint, strings.NewReader(c.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(service.ScopeHeader, "/simbot/bot")
			r, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, _ := io.ReadAll(r.Body)
			r.Body.Close()
			var e struct{ Message string }
			json.Unmarshal(b, &e)
			if n <= c.bound && r.StatusCode != 200 || n > c.bound && (r.StatusCode != 503 || !strings.Contains(e.Message, fmt.Sprintf("bound of %d ", c.bound))) {
				t.Errorf("%s, call %d: %d %s", c.endpoint, n, r.StatusCode, b)
			}
		}
	}
}
