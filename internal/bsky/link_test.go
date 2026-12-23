package bsky

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// linkedIn is the body of a Post with links and, when it is not empty, a pack.
func linkedIn(text string, links []string, pack string) string {
	m := map[string]any{"text": text}
	if links != nil {
		m["links"] = links
	}
	if pack != "" {
		m["pack"] = pack
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// sentPost decodes the record of the last createRecord of a stand-in server.
func sentPost(t *testing.T, r *repo) (rec struct {
	Text   string
	Facets []struct {
		Index    struct{ ByteStart, ByteEnd int }
		Features []map[string]string
	}
	Embed map[string]any
}) {
	t.Helper()
	var in struct{ Record json.RawMessage }
	if len(r.bodies) == 0 || json.Unmarshal(r.bodies[len(r.bodies)-1], &in) != nil || json.Unmarshal(in.Record, &rec) != nil {
		t.Fatalf("no record in %q", r.bodies)
	}
	return rec
}

// TestALinkOfAPostIsAFacetAtItsBytes holds that the offsets count bytes of the
// UTF-8 text and not characters.
func TestALinkOfAPostIsAFacetAtItsBytes(t *testing.T) {
	const a, b = "https://a.example/x?y=1&z=2", "https://b.example"
	for _, text := range []string{a + " and " + b, "é🐎“" + b + "” …" + a + "é", b + "\n" + a} {
		p, r := keyedPDS(t)
		h := postHandler(newTestSession(t, p, nil), Bluesky, nil, 5)
		if code, ans := actCall(h, "Post", linkedIn(text, []string{a, b}, "")); code != 200 {
			t.Fatalf("%q: %d %s", text, code, ans)
		}
		rec, at := sentPost(t, r), -1
		if rec.Text != text || len(rec.Facets) != 2 || rec.Embed != nil {
			t.Fatalf("%q: %+v", text, rec)
		}
		for _, f := range rec.Facets {
			uri := f.Features[0]["uri"]
			if f.Index.ByteStart <= at || text[f.Index.ByteStart:f.Index.ByteEnd] != uri || f.Features[0]["$type"] != "app.bsky.richtext.facet#link" || len(f.Features) != 1 {
				t.Errorf("%q: %+v", text, f)
			}
			at = f.Index.ByteStart
		}
	}
}

func TestAPostWithNoLinkAndNoPackKeepsItsRecord(t *testing.T) {
	p, r := keyedPDS(t)
	h := postHandler(newTestSession(t, p, nil), Bluesky, nil, 5)
	if code, ans := actCall(h, "Post", postIn("see https://a.example")); code != 200 {
		t.Fatalf("%d %s", code, ans)
	}
	if b := string(r.bodies[0]); strings.Contains(b, "facets") || strings.Contains(b, "embed") {
		t.Error(b)
	}
}

func TestABadLinkMakesNoRequestAndCountsNothing(t *testing.T) {
	const a = "https://a.example"
	p, _ := keyedPDS(t)
	h := postHandler(newTestSession(t, p, nil), Bluesky, nil, 1)
	for name, body := range map[string]string{
		"absent":    linkedIn("hi", []string{a}, ""),
		"twice":     linkedIn(a+" "+a, []string{a}, ""),
		"repeated":  linkedIn(a, []string{a, a}, ""),
		"overlap":   linkedIn("https://b.example/?u=https://c.example", []string{"https://b.example/?u=https://c.example", "https://c.example"}, ""),
		"http":      linkedIn("http://a.example", []string{"http://a.example"}, ""),
		"script":    linkedIn("javascript:alert(1)", []string{"javascript:alert(1)"}, ""),
		"no host":   linkedIn("https:///x", []string{"https:///x"}, ""),
		"user":      linkedIn("https://u@a.example", []string{"https://u@a.example"}, ""),
		"space":     linkedIn("https://a.example b", []string{"https://a.example b"}, ""),
		"non-ASCII": linkedIn("https://é.example", []string{"https://é.example"}, ""),
		"empty":     linkedIn("hi", []string{""}, ""),
		"a bad key": linkedIn("hi", nil, "self"),
	} {
		if code, ans := actCall(h, "Post", body); code != 400 || codeOf(t, ans) != "invalid_argument" {
			t.Errorf("%s: %d %s", name, code, ans)
		}
	}
	d := postHandler(newTestSession(t, p, nil), Delve, nil, 1)
	for _, body := range []string{linkedIn(a, []string{a}, ""), linkedIn("hi", nil, keyB)} {
		if code, ans := actCall(d, "Post", body); code != 400 || codeOf(t, ans) != "invalid_argument" {
			t.Errorf("Delvetown: %d %s", code, ans)
		}
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("%d requests", n)
	}
	if code, ans := actCall(h, "Post", postIn("hi")); code != 200 {
		t.Errorf("%d %s", code, ans)
	}
}

// TestAPostEmbedsAStarterPackOfTheAccount also holds that the same call again
// finds its post when the pack changed in between and has another cid.
func TestAPostEmbedsAStarterPackOfTheAccount(t *testing.T) {
	p, r := keyedPDS(t)
	r.records[packCollection+"/"+keyB] = json.RawMessage(`{"name":"The pack"}`)
	h := postHandler(newTestSession(t, p, nil), Bluesky, nil, 5)
	body := withKey(linkedIn("look", nil, keyB), `"`+keyA+`"`)
	if code, ans := actCall(h, "Post", body); code != 200 {
		t.Fatalf("%d %s", code, ans)
	}
	rec := sentPost(t, r)
	ref, _ := rec.Embed["record"].(map[string]any)
	if rec.Embed["$type"] != "app.bsky.embed.record" || ref["uri"] != "at://did:plc:bot/app.bsky.graph.starterpack/"+keyB || ref["cid"] == "" || len(ref) != 2 {
		t.Errorf("%+v", rec.Embed)
	}
	post := string(r.records["app.bsky.feed.post/"+keyA])
	r.records["app.bsky.feed.post/"+keyA] = json.RawMessage(strings.Replace(post, ref["cid"].(string), "bafyolder", 1))
	if code, ans := actCall(h, "Post", body); code != 200 || !strings.Contains(ans, keyA) {
		t.Errorf("again: %d %s", code, ans)
	}
	for _, other := range []string{postIn("look"), linkedIn("look", nil, keyA)} {
		r.records[packCollection+"/"+keyA] = json.RawMessage(`{"name":"Another"}`)
		if code, ans := actCall(h, "Post", withKey(other, `"`+keyA+`"`)); code != 409 {
			t.Errorf("%s: %d %s", other, code, ans)
		}
	}
}

func TestAKeyTellsAPostWithALinkFromOneWithout(t *testing.T) {
	const a = "https://a.example"
	for _, c := range [][2]string{{linkedIn(a, []string{a}, ""), postIn(a)}, {postIn(a), linkedIn(a, []string{a}, "")}} {
		p, _ := keyedPDS(t)
		h := postHandler(newTestSession(t, p, nil), Bluesky, nil, 5)
		for i, want := range []int{200, 200, 409} {
			body := c[i/2]
			if code, ans := actCall(h, "Post", withKey(body, `"`+keyA+`"`)); code != want {
				t.Errorf("%s, call %d: %d %s", body, i, code, ans)
			}
		}
	}
}

// TestAPackThatCannotBeReadMakesNoPost holds that a failed read of the pack is
// never unknown, because no post was sent.
func TestAPackThatCannotBeReadMakesNoPost(t *testing.T) {
	for name, c := range map[string]struct {
		read func(w http.ResponseWriter, q *http.Request)
		code string
	}{
		"no pack": {func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":"RecordNotFound","message":"x"}`)
		}, service.NotFound},
		"a server error": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(502) }, service.Unavailable},
		"a lost answer": {func(w http.ResponseWriter, _ *http.Request) {
			conn, _, _ := w.(http.Hijacker).Hijack()
			conn.Close()
		}, service.Unavailable},
	} {
		p, r := keyedPDS(t)
		r.read = c.read
		h := postHandler(newTestSession(t, p, nil), Bluesky, nil, 5)
		if code, ans := actCall(h, "Post", linkedIn("look", nil, keyB)); code == 200 || codeOf(t, ans) != c.code {
			t.Errorf("%s: %d %s", name, code, ans)
		}
		if len(r.bodies) != 0 {
			t.Errorf("%s: %d posts", name, len(r.bodies))
		}
	}
}
