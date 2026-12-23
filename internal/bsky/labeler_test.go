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

const oldLabeler = `{"$type":"app.bsky.labeler.service","createdAt":"2025-01-02T03:04:05.000Z","reasonTypes":["com.atproto.moderation.defs#reasonSpam"],"subjectTypes":["account"],"labels":{"values":["a<b&c"],"x":[1,` + "\n" + ` 2]},"policies":{"labelValues":["old"]}}`

const labelerIn = `{"policies":{"labelValues":["spam","scam"],"labelValueDefinitions":[` +
	`{"identifier":"spam","severity":"alert","blurs":"content","defaultSetting":"hide","adultOnly":false,"locales":[{"lang":"en","name":"Spam","description":"Spam."}]}]}}`

// labelerPDS makes the stand-in hold the record old, or none when old is empty,
// and keeps the last getRecord query and putRecord body.
func labelerPDS(p *pds, old string, query *string, put *[]byte) {
	p.other = func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/xrpc/com.atproto.repo.getRecord":
			*query = r.URL.RawQuery
			if old == "" {
				w.WriteHeader(400)
				w.Write([]byte(`{"error":"RecordNotFound","message":"Could not locate record"}`))
				return
			}
			w.Write([]byte(`{"uri":"at://did:plc:bot/app.bsky.labeler.service/self","cid":"bafyOLD","value":` + old + `}`))
		case "/xrpc/com.atproto.repo.putRecord":
			*put, _ = io.ReadAll(r.Body)
			w.Write([]byte(`{"uri":"at://did:plc:bot/app.bsky.labeler.service/self","cid":"bafyNEW","commit":{"rev":"x"}}`))
		default:
			w.WriteHeader(404)
		}
	}
}

func labelerHandlerOf(t *testing.T, p *pds, log *slog.Logger, bound int) http.Handler {
	svc, _ := newAccount(AccountConfig{Name: "bsky.test", Session: newTestSession(t, p, nil), Log: log, MaxLabelerPerHour: bound})
	return service.Handler(svc)
}

func TestLabelerKeepsTheOtherMembersAndSwapsTheOldCid(t *testing.T) {
	p := newPDS(t)
	var query string
	var put []byte
	labelerPDS(p, oldLabeler, &query, &put)
	h := labelerHandlerOf(t, p, nil, 4)
	code, ans := actCall(h, "Labeler", labelerIn)
	if code != 200 || !strings.Contains(ans, `"cid":"bafyNEW"`) || !strings.Contains(ans, `"uri":"at://did:plc:bot/app.bsky.labeler.service/self"`) || strings.Contains(ans, "commit") {
		t.Fatalf("%d %s", code, ans)
	}
	for _, w := range []string{"repo=did%3Aplc%3Abot", "collection=app.bsky.labeler.service", "rkey=self"} {
		if !strings.Contains(query, w) {
			t.Errorf("the query %q lacks %q", query, w)
		}
	}
	var in map[string]json.RawMessage
	if err := json.Unmarshal(put, &in); err != nil {
		t.Fatalf("%s: %v", put, err)
	}
	members(t, in["record"], "$type", "createdAt", "reasonTypes", "subjectTypes", "labels", "policies")
	if str(t, in["repo"]) != "did:plc:bot" || str(t, in["collection"]) != "app.bsky.labeler.service" || str(t, in["rkey"]) != "self" || str(t, in["swapRecord"]) != "bafyOLD" {
		t.Errorf("the request is %s", put)
	}
	rec := members(t, in["record"], "$type", "createdAt", "reasonTypes", "subjectTypes", "labels", "policies")
	for k, want := range map[string]string{
		"createdAt":    `"2025-01-02T03:04:05.000Z"`,
		"reasonTypes":  `["com.atproto.moderation.defs#reasonSpam"]`,
		"subjectTypes": `["account"]`,
		"labels":       `{"values":["a<b&c"],"x":[1,` + "\n" + ` 2]}`,
	} {
		if string(rec[k]) != want {
			t.Errorf("%s is %s, want %s", k, rec[k], want)
		}
	}
	var want bytes.Buffer
	json.Compact(&want, []byte(`{"labelValues":["spam","scam"],"labelValueDefinitions":[{"identifier":"spam","severity":"alert","blurs":"content","defaultSetting":"hide","adultOnly":false,"locales":[{"lang":"en","name":"Spam","description":"Spam."}]}]}`))
	if string(rec["policies"]) != want.String() {
		t.Errorf("policies is %s", rec["policies"])
	}
}

func TestLabelerMakesANewRecordWhenNoneExists(t *testing.T) {
	p := newPDS(t)
	var query string
	var put []byte
	labelerPDS(p, "", &query, &put)
	h := labelerHandlerOf(t, p, nil, 4)
	if code, ans := actCall(h, "Labeler", labelerIn); code != 200 {
		t.Fatalf("%d %s", code, ans)
	}
	var in map[string]json.RawMessage
	json.Unmarshal(put, &in)
	if _, ok := in["swapRecord"]; ok {
		t.Errorf("a new record has swapRecord: %s", put)
	}
	rec := members(t, in["record"], "$type", "createdAt", "policies")
	checkCreatedAt(t, rec["createdAt"])
	if str(t, rec["$type"]) != "app.bsky.labeler.service" {
		t.Errorf("the type is %s", rec["$type"])
	}
}

func TestLabelerMapsTheServersRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		get, put int
		want     string
		body     string // the answer to a getRecord of status 200; empty means a good one
		noPut    bool
	}{
		"get 500":        {500, 200, "unavailable", "", false},
		"get 400":        {400, 200, "invalid_argument", "", false},
		"put 400":        {200, 400, "invalid_argument", "", false},
		"put 409":        {200, 409, "unavailable", "", false},
		"put 200?":       {200, 200, "internal", "", false},
		"get no cid":     {200, 200, "internal", `{"value":{}}`, true},
		"get null":       {200, 200, "internal", `{"cid":"bafyOLD","value":null}`, true},
		"get not object": {200, 200, "internal", `{"cid":"bafyOLD","value":"x"}`, true},
		"get not JSON":   {200, 200, "internal", `not json`, true},
	} {
		p := newPDS(t)
		puts := 0
		p.other = func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "getRecord") {
				if c.get != 200 {
					w.WriteHeader(c.get)
					w.Write([]byte(`{"error":"InvalidRequest","message":"no"}`))
					return
				}
				if c.body != "" {
					w.Write([]byte(c.body))
					return
				}
				w.Write([]byte(`{"cid":"bafyOLD","value":{}}`))
				return
			}
			puts++
			if c.put != 200 {
				w.WriteHeader(c.put)
			}
			w.Write([]byte(`{"error":"InvalidSwap"}`))
		}
		code, ans := actCall(labelerHandlerOf(t, p, nil, 4), "Labeler", labelerIn)
		if code == 200 || codeOf(t, ans) != c.want {
			t.Errorf("%s: %d %s", name, code, ans)
		}
		if c.noPut && puts != 0 {
			t.Errorf("%s: sent %d putRecord", name, puts)
		}
	}
}

func TestLabelerRefusesABadBodyAndSendsNothing(t *testing.T) {
	def := func(f func(d map[string]any)) string {
		d := map[string]any{"identifier": "spam", "severity": "alert", "blurs": "content", "defaultSetting": "hide", "adultOnly": false,
			"locales": []any{map[string]any{"lang": "en", "name": "Spam", "description": "d"}}}
		f(d)
		return mustJSON(map[string]any{"policies": map[string]any{"labelValues": []any{"spam", "scam"}, "labelValueDefinitions": []any{d}}})
	}
	loc := func(f func(l map[string]any)) string {
		return def(func(d map[string]any) { l := d["locales"].([]any)[0].(map[string]any); f(l) })
	}
	vals := func(v ...any) string {
		return mustJSON(map[string]any{"policies": map[string]any{"labelValues": v, "labelValueDefinitions": []any{}}})
	}
	cases := map[string]string{
		"unknown top":             `{"policies":{"labelValues":[],"labelValueDefinitions":[]},"x":1}`,
		"unknown in policies":     `{"policies":{"labelValues":[],"labelValueDefinitions":[],"x":1}}`,
		"unknown in definition":   def(func(d map[string]any) { d["x"] = 1 }),
		"unknown in locale":       loc(func(l map[string]any) { l["x"] = 1 }),
		"bad value form":          vals("Spam"),
		"value with bang":         vals("!hide"),
		"value twice":             vals("spam", "spam"),
		"bad identifier form":     def(func(d map[string]any) { d["identifier"] = "Spam" }),
		"identifier not declared": def(func(d map[string]any) { d["identifier"] = "other" }),
		"identifier twice": mustJSON(map[string]any{"policies": map[string]any{"labelValues": []any{"spam"}, "labelValueDefinitions": []any{
			map[string]any{"identifier": "spam", "severity": "none", "blurs": "none", "defaultSetting": "warn", "adultOnly": false, "locales": []any{map[string]any{"lang": "en", "name": "a", "description": ""}}},
			map[string]any{"identifier": "spam", "severity": "none", "blurs": "none", "defaultSetting": "warn", "adultOnly": false, "locales": []any{map[string]any{"lang": "en", "name": "a", "description": ""}}}}}}),
		"severity":         def(func(d map[string]any) { d["severity"] = "high" }),
		"blurs":            def(func(d map[string]any) { d["blurs"] = "all" }),
		"default setting":  def(func(d map[string]any) { d["defaultSetting"] = "" }),
		"no locales":       def(func(d map[string]any) { d["locales"] = []any{} }),
		"empty lang":       loc(func(l map[string]any) { l["lang"] = "" }),
		"long name":        loc(func(l map[string]any) { l["name"] = strings.Repeat("n", 65) }),
		"long description": loc(func(l map[string]any) { l["description"] = strings.Repeat("d", 10001) }),
	}
	p := newPDS(t)
	h := labelerHandlerOf(t, p, nil, 100)
	for name, body := range cases {
		if code, ans := actCall(h, "Labeler", body); code != 400 || codeOf(t, ans) != "invalid_argument" {
			t.Errorf("%s: %d %s", name, code, ans)
		}
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("the server got %d requests", n)
	}
	// The limits themselves pass the checks.
	var query string
	var put []byte
	labelerPDS(p, "", &query, &put)
	ok := loc(func(l map[string]any) {
		l["name"] = strings.Repeat("n", 64)
		l["description"] = strings.Repeat("d", 10000)
	})
	if code, ans := actCall(h, "Labeler", ok); code != 200 {
		t.Errorf("the limits: %d %s", code, ans)
	}
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func TestLabelerHasItsOwnBound(t *testing.T) {
	p := newPDS(t)
	var query string
	var put []byte
	labelerPDS(p, oldLabeler, &query, &put)
	h := labelerHandlerOf(t, p, nil, 1)
	if code, ans := actCall(h, "Labeler", labelerIn); code != 200 {
		t.Fatalf("%d %s", code, ans)
	}
	n := len(p.requests())
	code, ans := actCall(h, "Labeler", labelerIn)
	if code != 503 || codeOf(t, ans) != "unavailable" || !strings.Contains(ans, "the service's bound of 1 labeler write in an hour is reached") || len(p.requests()) != n {
		t.Errorf("second: %d %s", code, ans)
	}
	if code, _ := actCall(labelerHandlerOf(t, p, nil, 0), "Labeler", labelerIn); code != 503 {
		t.Errorf("a bound of 0: %d", code)
	}
}

func TestLabelerIsLoggedWithTheCountOfValuesAndNoText(t *testing.T) {
	p := newPDS(t)
	var query string
	var put []byte
	labelerPDS(p, oldLabeler, &query, &put)
	var logs bytes.Buffer
	h := labelerHandlerOf(t, p, slog.New(slog.NewTextHandler(&logs, nil)), 4)
	actCall(h, "Labeler", labelerIn)
	for _, w := range []string{"msg=act", "act=labeler", "values=2", "record=at://did:plc:bot/app.bsky.labeler.service/self"} {
		if !strings.Contains(logs.String(), w) {
			t.Errorf("the log lacks %q: %s", w, logs.String())
		}
	}
	if strings.Contains(logs.String(), "Spam") {
		t.Errorf("the log holds text: %s", logs.String())
	}
}
