package anthropic

import (
	"bytes"
	"context"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
)

// Made-up credentials of each prefix. None is a real credential.
const (
	apiKeyMadeUp  = "sk-ant-api03-made-up-auto-test-not-a-key"
	tokenMadeUp   = "sk-ant-oat01-made-up-auto-test-not-a-token"
	unknownMadeUp = "sk-ant-sid01-made-up-auto-test-of-no-known-prefix"
)

// autoCall makes one call to a service of the kind kind that holds
// content, and returns what the provider received.
func autoCall(t *testing.T, kind Kind, content string) seen {
	t.Helper()
	rec := newRecorder(t, okMessage)
	in := startKind(t, rec.srv.URL, keyFile(t, content+"\n", 0o600), kind)
	resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader(`{"model":"m","max_tokens":1,"messages":[]}`))
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("the status is %d, want 200", resp.StatusCode)
	}
	return rec.only(t)
}

// form names the form in which a credential arrived at the provider:
// "x-api-key", "bearer" with the betas of a token, or what else arrived.
func form(t *testing.T, got seen, content string) string {
	t.Helper()
	keys, auths, betas := got.header.Values("X-Api-Key"), got.header.Values("Authorization"), got.header.Values("Anthropic-Beta")
	switch {
	case len(keys) == 1 && keys[0] == content && len(auths) == 0 && slices.Equal(betas, []string{"a-beta-2025"}):
		return "x-api-key"
	case len(auths) == 1 && auths[0] == "Bearer "+content && len(keys) == 0 &&
		slices.Equal(betas, []string{"a-beta-2025,oauth-2025-04-20,extended-cache-ttl-2025-04-11"}):
		return "bearer"
	}
	return "x-api-key " + strings.Join(keys, "|") + "; authorization " + strings.Join(auths, "|") + "; anthropic-beta " + strings.Join(betas, "|")
}

func TestAutoSendsAnAPIKeyAsXAPIKey(t *testing.T) {
	if f := form(t, autoCall(t, KindAuto, apiKeyMadeUp), apiKeyMadeUp); f != "x-api-key" {
		t.Errorf("a credential of the prefix sk-ant-api arrived as %s, want x-api-key", f)
	}
}

func TestAutoSendsAnOAuthTokenAsABearerToken(t *testing.T) {
	if f := form(t, autoCall(t, KindAuto, tokenMadeUp), tokenMadeUp); f != "bearer" {
		t.Errorf("a credential of the prefix sk-ant-oat arrived as %s, want bearer", f)
	}
}

// TestAutoSendsAnAPIKeyByteForByteAsTheKindKey holds the kind auto to the
// bytes of the kind key, for a credential of the prefix sk-ant-api.
func TestAutoSendsAnAPIKeyByteForByteAsTheKindKey(t *testing.T) {
	body := `{"model":"m","max_tokens":1,"messages":[]}`
	request := func(kind Kind) string {
		up := newByteStandIn(t)
		in := startKind(t, up.url, keyFile(t, apiKeyMadeUp+"\n", 0o600), kind)
		resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader(body))
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return up.only(t)
	}
	if key, auto := request(KindKey), request(KindAuto); key != auto {
		t.Errorf("the kind auto sends\n%q\nand the kind key\n%q", auto, key)
	}
}

func TestAutoRefusesAnUnknownPrefixAndLeaksNothing(t *testing.T) {
	for _, content := range []string{unknownMadeUp, "made-up-of-no-prefix-at-all", "SK-ANT-API03-made-up-in-capitals"} {
		t.Run(content[:9], func(t *testing.T) {
			rec := newRecorder(t, okMessage)
			in := startKind(t, rec.srv.URL, keyFile(t, content+"\n", 0o600), KindAuto)
			resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader(`{"model":"m","max_tokens":1,"messages":[]}`))
			var head bytes.Buffer
			resp.Header.Write(&head)
			answer, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
			rec.mu.Lock()
			calls := len(rec.got)
			rec.mu.Unlock()
			if calls != 0 {
				t.Errorf("the provider got %d calls, want none", calls)
			}
			if resp.StatusCode != 500 || resp.Header.Get("X-Should-Retry") != "false" || resp.Header.Get("Content-Type") != "application/json" {
				t.Errorf("the answer is %d, x-should-retry %q, content-type %q", resp.StatusCode, resp.Header.Get("X-Should-Retry"), resp.Header.Get("Content-Type"))
			}
			want := `{"type":"error","error":{"type":"api_error","message":"`
			if !strings.HasPrefix(string(answer), want) {
				t.Errorf("the answer is %s, want the provider's format with api_error", answer)
			}
			for _, part := range []string{"sk-ant-api", "sk-ant-oat", "--kind key", "--kind token"} {
				if !strings.Contains(string(answer), part) {
					t.Errorf("the answer does not name %q: %s", part, answer)
				}
			}
			if strings.Contains(string(answer), "member") {
				t.Errorf("the answer names a member of a file that has none: %s", answer)
			}
			line := ""
			for _, l := range strings.Split(in.log.String(), "\n") {
				if strings.Contains(l, "msg=call") {
					line = l
				}
			}
			if !strings.Contains(line, " status=500 ") || !strings.Contains(line, "prefix is neither") {
				t.Errorf("the record of the call is %q", line)
			}
			texts := map[string]string{"the log": in.log.String(), "the answer's head": head.String(), "the answer": string(answer)}
			parts := []string{content}
			if len(content) >= 10 {
				parts = append(parts, content[:10])
			}
			for i := 0; i+7 <= len(content); i++ {
				// sk-ant- is a part of both prefixes that the message names.
				if p := content[i : i+7]; p != "sk-ant-" {
					parts = append(parts, p)
				}
			}
			for where, text := range texts {
				for _, p := range parts {
					if strings.Contains(text, p) {
						t.Errorf("%s holds %q, a part of the credential: %s", where, p, text)
					}
				}
			}
		})
	}
}

// TestKindOfKnowsTwoPrefixesExactly covers what the search of the answer
// cannot: a credential that is itself a part of a prefix that the message
// names.
func TestKindOfKnowsTwoPrefixesExactly(t *testing.T) {
	for content, want := range map[string]Kind{
		"sk-ant-api":       KindKey,
		"sk-ant-api03-x":   KindKey,
		"sk-ant-oat":       KindToken,
		"sk-ant-oat01-x":   KindToken,
		"sk-ant-ap":        "",
		"sk-ant-oa":        "",
		"Sk-ant-api03-x":   "",
		"sk-ant-admin01-x": "",
		" sk-ant-api03-x":  "",
		"x-sk-ant-oat01":   "",
	} {
		got, ok := kindOf([]byte(content))
		if got != want || ok != (want != "") {
			t.Errorf("kindOf(%q) = %q, %v, want %q", content, got, ok, want)
		}
	}
}

func TestTheKindsKeyAndTokenIgnoreThePrefix(t *testing.T) {
	for _, c := range []struct {
		kind    Kind
		content string
		want    string
	}{
		{KindKey, tokenMadeUp, "x-api-key"},
		{KindKey, unknownMadeUp, "x-api-key"},
		{KindToken, apiKeyMadeUp, "bearer"},
		{KindToken, unknownMadeUp, "bearer"},
	} {
		if f := form(t, autoCall(t, c.kind, c.content), c.content); f != c.want {
			t.Errorf("the kind %s with %.10s… sent %s, want %s", c.kind, c.content, f, c.want)
		}
	}
}

// TestAutoReadsThePrefixAtEachCall replaces the file between two calls with
// a credential of the other kind.
func TestAutoReadsThePrefixAtEachCall(t *testing.T) {
	rec := newRecorder(t, okMessage)
	path := keyFile(t, apiKeyMadeUp+"\n", 0o600)
	in := startKind(t, rec.srv.URL, path, KindAuto)
	call := func() {
		resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("the status is %d", resp.StatusCode)
		}
	}
	call()
	// A rename replaces the file, as an operator's tool does.
	next := path + ".next"
	if err := os.WriteFile(next, []byte(tokenMadeUp+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
	call()
	rec.mu.Lock()
	got := append([]seen(nil), rec.got...)
	rec.mu.Unlock()
	if len(got) != 2 {
		t.Fatalf("the provider got %d calls", len(got))
	}
	if f := form(t, got[0], apiKeyMadeUp); f != "x-api-key" {
		t.Errorf("the first call sent %s, want x-api-key", f)
	}
	if f := form(t, got[1], tokenMadeUp); f != "bearer" {
		t.Errorf("the second call sent %s, want bearer", f)
	}
}

func TestParseKindTakesAuto(t *testing.T) {
	if k, err := ParseKind("auto"); err != nil || k != KindAuto {
		t.Errorf("ParseKind(auto) = %q, %v", k, err)
	}
	if _, err := ParseKind("bearer"); err == nil || !strings.Contains(err.Error(), "auto") {
		t.Errorf("the refusal of another kind does not name auto: %v", err)
	}
}

func TestTheRecordOfACallIsTheSameForAuto(t *testing.T) {
	line := func(kind Kind, content string) string {
		rec := newRecorder(t, okMessage)
		in := startKind(t, rec.srv.URL, keyFile(t, content, 0o600), kind)
		resp := in.call(t, context.Background(), clientHeaders(), strings.NewReader("{}"))
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		waitFor(t, func() bool { return strings.Contains(in.log.String(), "msg=call") })
		for _, l := range strings.Split(in.log.String(), "\n") {
			if strings.Contains(l, "msg=call") {
				var keep []string
				for _, f := range strings.Fields(l) {
					if !strings.HasPrefix(f, "time=") && !strings.HasPrefix(f, "duration=") {
						keep = append(keep, f)
					}
				}
				return strings.Join(keep, " ")
			}
		}
		return ""
	}
	key := line(KindKey, apiKeyMadeUp)
	for _, c := range []struct {
		kind    Kind
		content string
	}{{KindAuto, apiKeyMadeUp}, {KindAuto, tokenMadeUp}} {
		if got := line(c.kind, c.content); got != key {
			t.Errorf("the record of the kind %s differs:\n%s\n%s", c.kind, got, key)
		}
	}
}
