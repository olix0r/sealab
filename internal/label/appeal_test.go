//go:build cgo

package label

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"sealab/internal/bsky"
)

const (
	appealMethod = "tools.ozone.inbox.appealActionedSubject"
	reportMethod = "com.atproto.moderation.createReport"
	theirWords   = "these-are-my-own-words"
)

var bothMethods = []string{appealMethod, reportMethod}

// directory is a stand-in for the directory of the accounts. It holds the key
// of each account, and counts each request.
type directory struct {
	mu   sync.Mutex
	docs map[string]any
	hits []string
	// answer, when it is set, answers in the place of docs.
	answer http.HandlerFunc
	origin *url.URL
}

func newDirectory(t *testing.T) *directory {
	t.Helper()
	d := &directory{docs: map[string]any{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.hits = append(d.hits, r.Method+" "+r.RequestURI)
		doc, ok := d.docs[strings.TrimPrefix(r.URL.Path, "/")]
		answer := d.answer
		d.mu.Unlock()
		switch {
		case answer != nil:
			answer(w, r)
		case !ok:
			http.Error(w, "their-text", http.StatusNotFound)
		default:
			w.Header().Set("Content-Type", "application/did+ld+json")
			json.NewEncoder(w).Encode(doc)
		}
	}))
	t.Cleanup(srv.Close)
	var err error
	if d.origin, err = bsky.ParseOrigin(srv.URL); err != nil {
		t.Fatal(err)
	}
	return d
}

func (d *directory) set(did string, doc any) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.docs[did] = doc
}

func (d *directory) answerWith(h http.HandlerFunc) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.answer = h
}

func (d *directory) seen() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.hits)
}

func methodOf(id, typ, key string) obj {
	return obj{"id": id, "type": typ, "controller": subjectA, "publicKeyMultibase": key}
}

func docOf(did string, methods ...any) obj {
	return obj{"@context": []string{"https://www.w3.org/ns/did/v1"}, "id": did, "alsoKnownAs": []string{"at://a.example"}, "verificationMethod": methods}
}

// appealRig is a service that takes appeals, with a label of each value on
// subjectA, whose key is key, and one label on subjectB.
type appealRig struct {
	*rig
	p   *pub
	dir *directory
	key signer
}

func newAppealRig(t *testing.T, mod ...func(*Config)) *appealRig {
	t.Helper()
	d := newDirectory(t)
	r := newRig(t, append([]func(*Config){func(c *Config) { c.Directory = d.origin }}, mod...)...)
	a := &appealRig{rig: r, dir: d, key: newK256(t)}
	a.p = r.serve()
	d.set(subjectA, docOf(subjectA, methodOf(subjectA+"#atproto", "Multikey", a.key.multikey)))
	r.change("Apply", subjectA, "spam")
	r.change("Apply", subjectB, "spam")
	r.change("Apply", subjectA, "other")
	return a
}

func (a *appealRig) claims(method string) obj {
	now := a.clock.Now().Unix()
	return obj{"iss": subjectA, "aud": didLabeler, "lxm": method, "iat": now, "exp": now + 60, "jti": "0011"}
}

var jwtHeader = obj{"typ": "JWT", "alg": "ES256K"}

func (a *appealRig) token(method string) string {
	return a.key.tokenOf(with(jwtHeader, obj{"alg": a.key.alg}), a.claims(method))
}

func bodyOf(method, did string) obj {
	subject := obj{"$type": "com.atproto.admin.defs#repoRef", "did": did}
	if method == reportMethod {
		return obj{"reasonType": "com.atproto.moderation.defs#reasonAppeal", "subject": subject, "reason": theirWords}
	}
	return obj{"action": obj{"$type": appealMethod + "#labelRef", "val": "spam"}, "subject": subject, "reason": theirWords}
}

type reply struct {
	status int
	header http.Header
	text   string
	body   obj
}

func (p *pub) call(verb, method, token, body string) reply {
	p.t.Helper()
	req, err := http.NewRequest(verb, "http://label/xrpc/"+method, strings.NewReader(body))
	if err != nil {
		p.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		p.t.Error(err)
		return reply{}
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	out := reply{status: resp.StatusCode, header: resp.Header, text: string(b)}
	json.Unmarshal(b, &out.body)
	return out
}

// appeal sends the appeal of subjectA as its server does.
func (a *appealRig) appeal(method string) reply {
	a.t.Helper()
	return a.p.call("POST", method, a.token(method), jsonText(bodyOf(method, subjectA)))
}

// refused checks the form of a refusal, and that it changed nothing.
func (a *appealRig) refused(what string, got reply, status int, name string) {
	a.t.Helper()
	if got.status != status || got.body["error"] != name || got.body["message"] == "" || got.body["message"] == nil || len(got.body) != 2 {
		a.t.Errorf("%s: %d %s, want %d %s", what, got.status, got.text, status, name)
	}
	if typ := got.header.Get("Content-Type"); typ != "application/json" {
		a.t.Errorf("%s: the type of the answer is %q", what, typ)
	}
	a.unchanged(what)
}

// unchanged checks that the three labels of the rig hold and that no pair is
// excluded.
func (a *appealRig) unchanged(what string) {
	a.t.Helper()
	if n, held := a.newest(), a.list(""); n != 3 || len(held) != 3 {
		a.t.Errorf("%s: the log has %d entries, and %v hold", what, n, held)
	}
	if n := a.exclusions(); n != 0 {
		a.t.Errorf("%s: %d pairs are excluded", what, n)
	}
}

func (a *appealRig) exclusions() (n int) {
	a.t.Helper()
	if err := a.l.store.r.QueryRow("SELECT count(*) FROM excluded").Scan(&n); err != nil {
		a.t.Fatal(err)
	}
	return n
}

// approved checks that the answer is one of an appeal that holds.
func (a *appealRig) approved(what string, got reply) {
	a.t.Helper()
	if got.status != 200 {
		a.t.Fatalf("%s: %d %s", what, got.status, got.text)
	}
}

func TestAnAppealRemovesEachValueAndExcludesTheAccountWithBothMethodsAndBothCurves(t *testing.T) {
	for _, method := range bothMethods {
		for name, newKey := range map[string]func(testing.TB) signer{"secp256k1": newK256, "P-256": newP256} {
			t.Run(method+" "+name, func(t *testing.T) {
				a := newAppealRig(t)
				a.key = newKey(t)
				a.dir.set(subjectA, docOf(subjectA, methodOf(subjectA+"#atproto", "Multikey", a.key.multikey)))
				a.clock.add(time.Minute)
				a.approved("the appeal", a.appeal(method))
				if got := a.list(""); !slices.Equal(got, []string{subjectB + " spam"}) {
					t.Errorf("after the appeal %v hold", got)
				}
				ls, _ := a.p.query(url.Values{"uriPatterns": {subjectA}})
				if len(ls) != 0 {
					t.Errorf("queryLabels gives %v", ls)
				}
				if n := a.newest(); n != 5 {
					t.Errorf("the log has %d entries, want the 3 labels and 2 negations", n)
				}
				for _, v := range []string{"spam", "other"} {
					wantError(t, a.post("/", "Apply", pair(subjectA, v)), 400, "invalid_argument", "excluded", "appealed")
				}
				if !a.change("Apply", subjectB, "other") {
					t.Error("another account is excluded")
				}
				if got := a.dir.seen(); !slices.Equal(got, []string{"GET /" + subjectA}) {
					t.Errorf("the requests to the directory: %v", got)
				}
				// The exclusion survives a stop without a warning.
				a.crash()
				wantError(t, a.post("/", "Apply", pair(subjectA, "spam")), 400, "invalid_argument")
			})
		}
	}
}

func TestASecondAppealSucceedsAndWritesNothingToTheLog(t *testing.T) {
	for _, method := range bothMethods {
		a := newAppealRig(t)
		a.approved("the first", a.appeal(method))
		n, x := a.newest(), a.exclusions()
		for _, again := range bothMethods {
			a.approved("the second", a.appeal(again))
		}
		if a.newest() != n || a.exclusions() != x {
			t.Errorf("a second appeal: %d entries and %d exclusions, before %d and %d", a.newest(), a.exclusions(), n, x)
		}
		if len(a.dir.seen()) != 3 {
			t.Errorf("%d lookups for 3 appeals; no key is kept", len(a.dir.seen()))
		}
	}
}

func TestAppealsAtOnceOfOneAccountWriteEachNegationOnce(t *testing.T) {
	a := newAppealRig(t)
	var wg sync.WaitGroup
	for range maxLookups {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := a.appeal(appealMethod); got.status != 200 {
				t.Errorf("%d %s", got.status, got.text)
			}
		}()
	}
	wg.Wait()
	if n := a.newest(); n != 5 {
		t.Errorf("the log has %d entries, want 5", n)
	}
}

func TestTheAnswerHasTheMembersThatTheAppReads(t *testing.T) {
	a := newAppealRig(t)
	a.clock.add(time.Minute)
	const at = "2026-01-02T03:05:05.006Z"
	repoRef := obj{"$type": "com.atproto.admin.defs#repoRef", "did": subjectA}
	equal := func(what string, got reply, want obj) {
		t.Helper()
		var w obj
		json.Unmarshal([]byte(jsonText(want)), &w)
		if got.status != 200 || got.header.Get("Content-Type") != "application/json" || jsonText(got.body) != jsonText(w) {
			t.Errorf("%s: %d\n%s\nwant\n%s", what, got.status, got.text, jsonText(w))
		}
	}
	report := func(id int, reasonType string) obj {
		return obj{"id": id, "reasonType": reasonType, "subject": repoRef, "reportedBy": subjectA, "createdAt": at}
	}
	const r1, r2 = "com.atproto.moderation.defs#reasonAppeal", "tools.ozone.report.defs#reasonAppeal"
	// The id is the number of the last negation, and 0 when there is none.
	equal("createReport", a.appeal(reportMethod), report(5, r1))
	equal("createReport again, with the other reasonType", a.p.call("POST", reportMethod, a.token(reportMethod), jsonText(with(bodyOf(reportMethod, subjectA), obj{"reasonType": r2}))), report(0, r2))
	equal("appealActionedSubject", a.appeal(appealMethod), obj{
		"src": didLabeler, "subject": repoRef, "isRead": true, "createdAt": at, "updatedAt": at,
		"enforcement": obj{"state": "none", "labels": []string{}},
		"appeal":      obj{"state": "resolved", "outcome": "approved", "resolutionAction": "labelRemoved", "appealedAt": at, "resolvedAt": at},
	})
}

func TestTheActionDoesNotDecideWhatIsExcluded(t *testing.T) {
	for name, change := range map[string]obj{
		"absent":                    {"action": nil, "reason": nil},
		"a label that is not there": {"action": obj{"$type": appealMethod + "#labelRef", "val": "porn"}},
		"an action":                 {"action": obj{"$type": appealMethod + "#actionRef", "id": 7}},
		"a takedown":                {"action": obj{"$type": appealMethod + "#takedownRef"}, "modTool": obj{"name": "app"}},
		"of no known type":          {"action": []int{1}},
	} {
		a := newAppealRig(t)
		got := a.p.call("POST", appealMethod, a.token(appealMethod), jsonText(with(bodyOf(appealMethod, subjectA), change)))
		a.approved(name, got)
		if held := a.list(""); !slices.Equal(held, []string{subjectB + " spam"}) {
			t.Errorf("%s: %v hold", name, held)
		}
	}
}

// The bound of changes counts the negations and does not hold them back.
func TestNoBoundHoldsAnAppealBackAndItsNegationsCount(t *testing.T) {
	a := newAppealRig(t, func(c *Config) { c.MaxPerHour = 4 })
	a.approved("the appeal", a.appeal(appealMethod))
	if n := a.newest(); n != 5 {
		t.Errorf("the log has %d entries, want 5", n)
	}
	wantError(t, a.post("/", "Apply", pair(subjectC, "spam")), 503, "unavailable", "4 changes in an hour")
}

func TestTheOperatorsExcludeStaysAsItIs(t *testing.T) {
	a := newAppealRig(t)
	// An account that the operator excluded for one value holds no label, and
	// its appeal excludes the other.
	a.change("Remove", subjectA, "other")
	a.post("/", "Exclude", pair(subjectA, "spam"))
	n := a.newest()
	a.approved("the appeal of an excluded account", a.appeal(appealMethod))
	if a.newest() != n {
		t.Error("the appeal of an account with no label wrote to the log")
	}
	wantError(t, a.post("/", "Apply", pair(subjectA, "other")), 400, "invalid_argument")
	// The operator can end each exclusion, and the account can appeal again.
	for _, v := range []string{"spam", "other"} {
		if w := a.post("/", "Exclude", `{"subject":"`+subjectA+`","value":"`+v+`","undo":true}`); w.Code != 200 {
			t.Fatalf("undo: %d %s", w.Code, w.Body)
		}
		if !a.change("Apply", subjectA, v) {
			t.Errorf("Apply of %s after undo changed nothing", v)
		}
	}
	a.approved("the appeal after undo", a.appeal(appealMethod))
	if held := a.list(""); len(held) != 1 {
		t.Errorf("%v hold", held)
	}
}

// A label of a value that the operator took out of --value still holds, and
// the answer says that no label does.
func TestAnAppealAlsoRemovesALabelOfAValueThatIsNoLongerServed(t *testing.T) {
	a := newAppealRig(t)
	a.mod = append(a.mod, func(c *Config) { c.Values = []string{"spam", "fresh"} })
	a.crash()
	a.p = a.serve()
	a.approved("the appeal", a.appeal(appealMethod))
	if held := a.list(""); !slices.Equal(held, []string{subjectB + " spam"}) {
		t.Errorf("%v hold", held)
	}
	wantError(t, a.post("/", "Apply", pair(subjectA, "fresh")), 400, "invalid_argument", "excluded")
}

func TestABadTokenIsRefusedBeforeAnyLookup(t *testing.T) {
	a := newAppealRig(t)
	now := a.clock.Now().Unix()
	for _, method := range bothMethods {
		other := bothMethods[0]
		if method == other {
			other = bothMethods[1]
		}
		good := a.claims(method)
		bad := func(what, name string, header, claims obj) {
			t.Helper()
			got := a.p.call("POST", method, a.key.tokenOf(with(jwtHeader, header), with(good, claims)), jsonText(bodyOf(method, subjectA)))
			a.refused(what, got, 401, name)
			if strings.Contains(got.text, "MARK") || strings.Contains(got.text, subjectA) {
				t.Errorf("%s: the answer repeats the text of the caller: %s", what, got.text)
			}
		}
		for _, alg := range []any{nil, "none", "HS256", "ES384", "es256k", "MARK", 5, "", []string{"ES256K"}} {
			bad(fmt.Sprint("alg ", alg), "BadJwt", obj{"alg": alg}, nil)
		}
		for _, typ := range []any{"at+jwt", "refresh+jwt", "dpop+jwt", "AT+JWT", "application/at+jwt", 5} {
			bad(fmt.Sprint("typ ", typ), "BadJwtType", obj{"typ": typ}, nil)
		}
		for _, iss := range []any{nil, "", 5, "MARK", subjectA + "#atproto_labeler", subjectA + "#", subjectA + "\n", " " + subjectA, "did:plc:short", "did:key:" + a.key.multikey, strings.ToUpper(subjectA), subjectA + "/../" + subjectB, []string{subjectA}} {
			bad(fmt.Sprintf("iss %q", iss), "BadJwtIss", nil, obj{"iss": iss})
		}
		bad("iss did:web", "BadJwtIss", nil, obj{"iss": "did:web:a.example"})
		if got := a.p.call("POST", method, a.key.tokenOf(jwtHeader, with(good, obj{"iss": "did:web:a.example"})), jsonText(bodyOf(method, "did:web:a.example"))); !strings.Contains(got.text, "did:web") {
			t.Errorf("the refusal of did:web does not say so: %s", got.text)
		}
		for _, aud := range []any{nil, "", 5, "MARK", subjectB, didLabeler + "#", didLabeler + "#atproto_labeler2", didLabeler + "#bsky_appview", []string{didLabeler}} {
			bad(fmt.Sprintf("aud %v", aud), "BadJwtAudience", nil, obj{"aud": aud})
		}
		for _, lxm := range []any{nil, "", 5, "*", "MARK", other, strings.ToLower(method) + "x", "/xrpc/" + method} {
			bad(fmt.Sprintf("lxm %v", lxm), "BadJwtLexiconMethod", nil, obj{"lxm": lxm})
		}
		for _, exp := range []any{now - 1, now - 3600, 0, -1, float64(now) - 0.5} {
			bad(fmt.Sprintf("exp %v", exp), "JwtExpired", nil, obj{"exp": exp})
		}
		for _, exp := range []any{nil, "MARK", fmt.Sprint(now + 60), true, now + 3602, 1e300, []int64{now + 60}} {
			bad(fmt.Sprintf("exp %v", exp), "BadJwt", nil, obj{"exp": exp})
		}
		// The names of the members are exact: ISS is no iss.
		bad("ISS for iss", "BadJwtIss", nil, obj{"iss": nil, "ISS": subjectA})

		parts := strings.Split(a.token(method), ".")
		for what, token := range map[string]string{
			"two parts":        parts[0] + "." + parts[1],
			"four parts":       strings.Join(parts, ".") + ".",
			"one part":         "MARK",
			"dots":             "..",
			"a padded part":    parts[0] + "=." + parts[1] + "." + parts[2],
			"no base64url":     parts[0] + ".MARK!." + parts[2],
			"a sig of no form": parts[0] + "." + parts[1] + ".*",
			"a null header":    b64([]byte("null")) + "." + parts[1] + "." + parts[2],
			"null claims":      parts[0] + "." + b64([]byte("null")) + "." + parts[2],
			"a list of claims": parts[0] + "." + b64([]byte("[]")) + "." + parts[2],
			"two objects":      parts[0] + "." + b64([]byte("{}{}")) + "." + parts[2],
			"a number too big": parts[0] + "." + b64([]byte(`{"exp":1e999}`)) + "." + parts[2],
		} {
			got := a.p.call("POST", method, token, jsonText(bodyOf(method, subjectA)))
			a.refused(what, got, 401, "BadJwt")
			if strings.Contains(got.text, "MARK") {
				t.Errorf("%s: %s", what, got.text)
			}
		}
		// The header of the request.
		for what, values := range map[string][]string{
			"no header": nil, "two headers": {"Bearer " + a.token(method), "Bearer " + a.token(method)}, "another scheme": {"DPoP " + a.token(method)},
			"no token": {"Bearer "}, "the scheme alone": {"Bearer"}, "no scheme": {a.token(method)},
		} {
			req, _ := http.NewRequest("POST", "http://label/xrpc/"+method, strings.NewReader(jsonText(bodyOf(method, subjectA))))
			req.Header["Authorization"] = values
			resp, err := a.p.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 401 {
				t.Errorf("%s: status %d", what, resp.StatusCode)
			}
		}
	}
	a.unchanged("the bad headers")
	if got := a.dir.seen(); len(got) != 0 {
		t.Errorf("the bad tokens made %d lookups: %v", len(got), got)
	}
}

func TestTheFormsOfAGoodToken(t *testing.T) {
	for what, c := range map[string]struct{ header, claims obj }{
		"aud with the service":      {nil, obj{"aud": didLabeler + "#atproto_labeler"}},
		"no typ":                    {obj{"typ": nil}, nil},
		"exp of an hour":            {nil, obj{"exp": t0.Unix() + 3600}},
		"exp that is no whole":      {nil, obj{"exp": float64(t0.Unix()) + 59.5}},
		"members that nobody knows": {obj{"kid": "x"}, obj{"nonce": "x", "more": obj{"a": 1}}},
	} {
		a := newAppealRig(t)
		a.approved(what, a.p.call("POST", appealMethod, a.key.tokenOf(with(jwtHeader, c.header), with(a.claims(appealMethod), c.claims)), jsonText(bodyOf(appealMethod, subjectA))))
	}
}

func TestABodyThatIsNoSelfAppealIsRefusedBeforeAnyLookup(t *testing.T) {
	a := newAppealRig(t)
	for _, method := range bothMethods {
		good := bodyOf(method, subjectA)
		repoRef := good["subject"].(obj)
		send := func(body string) reply { return a.p.call("POST", method, a.token(method), body) }
		for what, body := range map[string]string{
			"empty": "", "null": "null", "a list": "[]", "text": `"MARK"`, "no JSON": "MARK", "two objects": jsonText(good) + "{}", "cut": jsonText(good)[:40],
		} {
			got := send(body)
			a.refused(what, got, 400, "InvalidRequest")
			if strings.Contains(got.text, "MARK") {
				t.Errorf("%s: %s", what, got.text)
			}
		}
		for what, subject := range map[string]any{
			"another account":       with(repoRef, obj{"did": subjectB}),
			"a record":              obj{"$type": "com.atproto.repo.strongRef", "uri": "at://" + subjectA + "/app.bsky.feed.post/3kaaaaaaaaaaa", "cid": "bafyreiaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
			"a record with the did": obj{"$type": "com.atproto.repo.strongRef", "did": subjectA},
			"no type":               with(repoRef, obj{"$type": nil}),
			"a type of no form":     with(repoRef, obj{"$type": 5}),
			"another type":          with(repoRef, obj{"$type": "MARK"}),
			"no did":                with(repoRef, obj{"did": nil}),
			"a did of no form":      with(repoRef, obj{"did": []string{subjectA}}),
			"a text":                subjectA,
			"a list":                []any{repoRef},
			"none":                  nil,
		} {
			got := send(jsonText(with(good, obj{"subject": subject})))
			a.refused(what, got, 400, "InvalidAppealSubject")
			if strings.Contains(got.text, "MARK") || strings.Contains(got.text, "did:plc:") {
				t.Errorf("%s: %s", what, got.text)
			}
		}
	}
	for _, typ := range []any{nil, "", 5, "MARK", "com.atproto.moderation.defs#reasonSpam", "tools.ozone.report.defs#reasonOther", "reasonAppeal", "com.atproto.moderation.defs#reasonAppeal "} {
		got := a.p.call("POST", reportMethod, a.token(reportMethod), jsonText(with(bodyOf(reportMethod, subjectA), obj{"reasonType": typ})))
		a.refused(fmt.Sprint("reasonType ", typ), got, 400, "InvalidRequest")
		if strings.Contains(got.text, "MARK") {
			t.Errorf("reasonType: %s", got.text)
		}
	}
	if got := a.dir.seen(); len(got) != 0 {
		t.Errorf("%d lookups: %v", len(got), got)
	}
}

// An account with no label and no exclusion makes the service look up nothing,
// so a stranger cannot make it ask the directory for any DID.
func TestAnAccountWithNoLabelMakesNoLookup(t *testing.T) {
	a := newAppealRig(t)
	key := newK256(t)
	a.dir.set(subjectC, docOf(subjectC, methodOf("#atproto", "Multikey", key.multikey)))
	for _, method := range bothMethods {
		got := a.p.call("POST", method, key.tokenOf(jwtHeader, with(a.claims(method), obj{"iss": subjectC})), jsonText(bodyOf(method, subjectC)))
		a.refused("no label", got, 403, "NotAppealable")
	}
	// An account whose label is gone and that nobody excluded is as one with none.
	a.change("Remove", subjectB, "spam")
	got := a.p.call("POST", appealMethod, key.tokenOf(jwtHeader, with(a.claims(appealMethod), obj{"iss": subjectB})), jsonText(bodyOf(appealMethod, subjectB)))
	if got.status != 403 || a.exclusions() != 0 {
		t.Errorf("a label that is gone: %d %s", got.status, got.text)
	}
	if hits := a.dir.seen(); len(hits) != 0 {
		t.Errorf("lookups: %v", hits)
	}
}

func TestASignatureOfAnotherKeyIsRefused(t *testing.T) {
	a := newAppealRig(t)
	k256, p256 := newK256(t), newP256(t)
	ok := func(key signer) any { return methodOf(subjectA+"#atproto", "Multikey", key.multikey) }
	good := docOf(subjectA, ok(a.key))
	for _, method := range bothMethods {
		body := jsonText(bodyOf(method, subjectA))
		send := func(what, token string, doc any) {
			t.Helper()
			a.dir.set(subjectA, doc)
			a.refused(what, a.p.call("POST", method, token, body), 401, "BadJwtSignature")
		}
		token := a.token(method)
		parts := strings.Split(token, ".")
		send("another key signs", k256.tokenOf(jwtHeader, a.claims(method)), good)
		// subjectB signs, with its own key, a token that names subjectA.
		a.dir.set(subjectB, docOf(subjectB, methodOf(subjectB+"#atproto", "Multikey", k256.multikey)))
		send("the key of another account signs", k256.tokenOf(jwtHeader, a.claims(method)), good)
		send("the claims are not those that were signed", parts[0]+"."+b64([]byte(jsonText(with(a.claims(method), obj{"jti": "other"}))))+"."+parts[2], good)
		send("the header is not the one that was signed", b64([]byte(`{"alg":"ES256K"}`))+"."+parts[1]+"."+parts[2], good)
		send("no signature", parts[0]+"."+parts[1]+".", good)
		send("zeros", parts[0]+"."+parts[1]+"."+b64(make([]byte, 64)), good)
		send("a long signature", parts[0]+"."+parts[1]+"."+b64(append(a.key.sign([]byte(parts[0]+"."+parts[1])), 0)), good)
		send("the alg of the other curve", a.key.tokenOf(obj{"alg": "ES256"}, a.claims(method)), good)
		send("the key of the other curve", token, docOf(subjectA, ok(p256)))
		send("P-256 signs and the alg says secp256k1", p256.tokenOf(jwtHeader, a.claims(method)), docOf(subjectA, ok(p256)))
		// A key that the account had before.
		send("a rotated key", token, docOf(subjectA, ok(k256)))
		for what, methods := range map[string][]any{
			"the key of labels alone":                {methodOf(subjectA+"#atproto_label", "Multikey", a.key.multikey)},
			"the key of labels beside another":       {methodOf(subjectA+"#atproto_label", "Multikey", a.key.multikey), ok(k256)},
			"the key of another document":            {methodOf(subjectB+"#atproto", "Multikey", a.key.multikey)},
			"a name with no mark":                    {methodOf("atproto", "Multikey", a.key.multikey)},
			"another type":                           {methodOf("#atproto", "EcdsaSecp256k1VerificationKey2019", a.key.multikey)},
			"no type":                                {obj{"id": "#atproto", "publicKeyMultibase": a.key.multikey}},
			"no key":                                 {obj{"id": "#atproto", "type": "Multikey"}},
			"a key of no form":                       {methodOf("#atproto", "Multikey", "zMARK")},
			"odd entries":                            {nil, 5, "x", []any{}, obj{"id": 5}},
			"no entries":                             {},
			"a good entry after one of another type": {methodOf("#atproto", "X", a.key.multikey), ok(a.key)},
			"a second entry of the same name":        {ok(k256), ok(a.key)},
		} {
			send(what, token, docOf(subjectA, methods...))
		}
		send("no list of keys", token, obj{"id": subjectA})
		send("a list of no form", token, obj{"id": subjectA, "verificationMethod": obj{"id": "#atproto"}})
	}
	// Both names of the entry serve, beside others.
	a.dir.set(subjectA, docOf(subjectA, methodOf(subjectA+"#atproto_label", "Multikey", k256.multikey), methodOf("#atproto", "Multikey", a.key.multikey)))
	a.approved("the short name", a.appeal(appealMethod))
}

func TestADirectoryThatGivesNoDocumentIsA502AndNothingChanges(t *testing.T) {
	a := newAppealRig(t, func(c *Config) { c.LookupTimeout = 300 * time.Millisecond })
	good := jsonText(docOf(subjectA, methodOf(subjectA+"#atproto", "Multikey", a.key.multikey)))
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the service followed a redirect")
		io.WriteString(w, good)
	}))
	defer elsewhere.Close()
	text := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status); io.WriteString(w, body) }
	}
	for what, h := range map[string]http.HandlerFunc{
		"404":                                text(404, `{"message":"their-text"}`),
		"410":                                text(410, good),
		"500":                                text(500, good),
		"201":                                text(201, good),
		"a redirect":                         func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, elsewhere.URL+r.URL.Path, 302) },
		"a redirect to itself":               func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/did:plc:x", 307) },
		"no JSON":                            text(200, "their-text"),
		"null":                               text(200, "null"),
		"a list":                             text(200, "["+good+"]"),
		"two documents":                      text(200, good+good),
		"the document of another account":    text(200, strings.Replace(good, `"id":"`+subjectA+`"`, `"id":"`+subjectB+`"`, 1)),
		"no id":                              text(200, strings.Replace(good, `"id":"`+subjectA+`"`, `"ID":"`+subjectA+`"`, 1)),
		"a big document":                     text(200, good[:len(good)-1]+`,"pad":"`+strings.Repeat("a", maxDocument)+`"}`),
		"a big document that is white space": text(200, good+strings.Repeat(" ", maxDocument+1-len(good))),
		"a big document that does not end": func(w http.ResponseWriter, r *http.Request) {
			for r.Context().Err() == nil {
				if _, err := io.WriteString(w, strings.Repeat(" ", 4096)); err != nil {
					return
				}
			}
		},
		"a big head": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Pad", strings.Repeat("a", 2*maxDocument))
			io.WriteString(w, good)
		},
		"no answer": func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
		"half an answer": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, good[:20])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		},
		"a connection that ends": func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) },
	} {
		a.dir.answerWith(h)
		start := time.Now()
		got := a.appeal(appealMethod)
		a.refused(what, got, 502, "UpstreamFailure")
		if strings.Contains(got.text, "their-text") || strings.Contains(got.text, "did:plc:") || strings.Contains(got.text, "127.0.0.1") {
			t.Errorf("%s: %s", what, got.text)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s took %v", what, d)
		}
	}
	// The next appeal finds each place of a lookup free.
	a.dir.answerWith(nil)
	a.approved("the appeal after the failures", a.appeal(appealMethod))
}

func TestADocumentOfTheMostBytesIsRead(t *testing.T) {
	a := newAppealRig(t)
	good := jsonText(docOf(subjectA, methodOf(subjectA+"#atproto", "Multikey", a.key.multikey)))
	a.dir.answerWith(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, good+strings.Repeat(" ", maxDocument-len(good)))
	})
	a.approved("the appeal", a.appeal(appealMethod))
}

func TestOneLookupAboveTheBoundIsA503AndMakesNoRequest(t *testing.T) {
	a := newAppealRig(t)
	release := make(chan struct{})
	doc := jsonText(docOf(subjectA, methodOf(subjectA+"#atproto", "Multikey", a.key.multikey)))
	a.dir.answerWith(func(w http.ResponseWriter, r *http.Request) { <-release; io.WriteString(w, doc) })
	done := make(chan reply, maxLookups)
	for range maxLookups {
		go func() { done <- a.appeal(appealMethod) }()
	}
	for i := 0; len(a.dir.seen()) < maxLookups; i++ {
		if i > 500 {
			t.Fatalf("%d lookups at once, want %d", len(a.dir.seen()), maxLookups)
		}
		time.Sleep(10 * time.Millisecond)
	}
	a.refused("one more", a.appeal(reportMethod), 503, "ServiceUnavailable")
	if n := len(a.dir.seen()); n != maxLookups {
		t.Errorf("%d lookups, want %d", n, maxLookups)
	}
	close(release)
	for range maxLookups {
		a.approved("an appeal inside the bound", <-done)
	}
	a.approved("an appeal after them", a.appeal(reportMethod))
}

func TestABodyIsBoundedInSize(t *testing.T) {
	a := newAppealRig(t)
	body := func(n int) string {
		b := jsonText(with(bodyOf(appealMethod, subjectA), obj{"reason": ""}))
		return strings.Replace(b, `"reason":""`, `"reason":"`+strings.Repeat("a", n-len(b))+`"`, 1)
	}
	a.refused("a byte above 32 KiB", a.p.call("POST", appealMethod, a.token(appealMethod), body(32<<10+1)), 400, "InvalidRequest")
	a.refused("1 MiB", a.p.call("POST", appealMethod, a.token(appealMethod), body(1<<20)), 400, "InvalidRequest")
	if n := len(a.dir.seen()); n != 0 {
		t.Errorf("%d lookups", n)
	}
	a.approved("32 KiB", a.p.call("POST", appealMethod, a.token(appealMethod), body(32<<10)))
}

// A client that sends its body byte by byte holds a connection no longer than
// the bound, with each method and before any other check.
func TestTheWholeRequestIsBoundedInTime(t *testing.T) {
	a := newAppealRig(t, func(c *Config) { c.BodyTimeout = 300 * time.Millisecond })
	for _, verb := range []string{"POST", "GET"} {
		c, err := net.Dial("unix", a.p.socket)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		fmt.Fprintf(c, "%s /xrpc/%s HTTP/1.1\r\nHost: label\r\nAuthorization: Bearer %s\r\nContent-Length: 1000\r\n\r\n{", verb, appealMethod, a.token(appealMethod))
		go func() {
			for {
				if _, err := c.Write([]byte(" ")); err != nil {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
		}()
		c.SetReadDeadline(time.Now().Add(10 * time.Second))
		start := time.Now()
		b, err := io.ReadAll(c)
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			t.Fatalf("%s: the service holds a connection whose body does not end: %s", verb, b)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s: the connection ended after %v", verb, d)
		}
		want := map[string]string{"POST": "400", "GET": "405"}[verb]
		if !strings.HasPrefix(string(b), "HTTP/1.1 "+want) {
			t.Errorf("%s: the answer is %q, want %s", verb, b, want)
		}
	}
	a.unchanged("a slow body")
}

// The bound on the body does not end a lookup that takes longer.
func TestALookupMayTakeLongerThanTheBodyMay(t *testing.T) {
	a := newAppealRig(t, func(c *Config) { c.BodyTimeout = 200 * time.Millisecond })
	doc := jsonText(docOf(subjectA, methodOf(subjectA+"#atproto", "Multikey", a.key.multikey)))
	a.dir.answerWith(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(700 * time.Millisecond)
		io.WriteString(w, doc)
	})
	a.approved("the appeal", a.appeal(appealMethod))
}

func TestWithoutADirectoryThePathsAreNotThereAndWithOneTheyTakePostAlone(t *testing.T) {
	a := newAppealRig(t)
	for _, method := range bothMethods {
		for _, verb := range []string{"GET", "PUT", "DELETE", "OPTIONS", "PATCH"} {
			got := a.p.call(verb, method, a.token(method), jsonText(bodyOf(method, subjectA)))
			a.refused(verb, got, 405, "MethodNotAllowed")
			if got.header.Get("Allow") != "POST" {
				t.Errorf("%s: Allow is %q", verb, got.header.Get("Allow"))
			}
		}
		if got := a.p.call("HEAD", method, "", ""); got.status != 405 {
			t.Errorf("HEAD: %d", got.status)
		}
		for _, path := range []string{method + "/", method + "x", "/" + method} {
			if got := a.p.call("POST", path, a.token(method), jsonText(bodyOf(method, subjectA))); got.status != 404 {
				t.Errorf("POST %s: %d", path, got.status)
			}
		}
		// No path of the appeals is on the socket of the calls.
		if w := httpGet(a.rig, "/xrpc/"+method); w.Code != 404 {
			t.Errorf("the first socket serves %s: %d", method, w.Code)
		}
	}
	a.mod = append(a.mod, func(c *Config) { c.Directory = nil })
	a.crash()
	a.p = a.serve()
	for _, method := range bothMethods {
		for _, verb := range []string{"GET", "POST"} {
			if got := a.p.call(verb, method, a.token(method), jsonText(bodyOf(method, subjectA))); got.status != 404 {
				t.Errorf("without a directory, %s %s: %d", verb, method, got.status)
			}
		}
	}
	a.unchanged("a service that takes no appeal")
	if got := a.dir.seen(); len(got) != 0 {
		t.Errorf("lookups: %v", got)
	}
}

// A trigger makes the second exclusion fail, so the first must not stay.
func TestAnAppealThatFailsHalfWayChangesNothing(t *testing.T) {
	a := newAppealRig(t)
	for _, table := range []string{
		"CREATE TRIGGER stop BEFORE INSERT ON excluded WHEN NEW.value = 'other' BEGIN SELECT RAISE(ABORT, 'their-text'); END",
		"CREATE TRIGGER stop BEFORE INSERT ON entry WHEN NEW.value = 'other' AND NEW.neg = 1 BEGIN SELECT RAISE(ABORT, 'their-text'); END",
	} {
		if _, err := a.l.store.w.Exec(table); err != nil {
			t.Fatal(err)
		}
		got := a.appeal(appealMethod)
		a.refused("a write that fails", got, 500, "InternalServerError")
		if strings.Contains(got.text, "their-text") {
			t.Errorf("the answer holds the text of the database: %s", got.text)
		}
		if _, err := a.l.store.w.Exec("DROP TRIGGER stop"); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(a.logs.String(), "neg=true") {
		t.Errorf("the log names a removal that did not happen: %s", a.logs)
	}
	a.approved("the appeal after it", a.appeal(appealMethod))
}

func TestAStreamSeesTheNegationsOfAnAppealAndTheirSignaturesVerify(t *testing.T) {
	a := newAppealRig(t)
	c := a.p.dial("?cursor=3")
	a.approved("the appeal", a.appeal(appealMethod))
	gone := map[string]bool{}
	for seq := uint64(4); seq <= 5; seq++ {
		f := a.p.next(c) // it checks the signature
		if f.Seq != seq || len(f.Labels) != 1 || f.Labels[0].URI != subjectA || !f.Labels[0].Neg {
			t.Fatalf("frame %+v", f)
		}
		gone[f.Labels[0].Val] = true
	}
	if !gone["spam"] || !gone["other"] {
		t.Errorf("the negations are of %v", gone)
	}
}

func TestTheLogNamesNoAccountNoTokenAndNoReasonAndOneRefusalInAMinute(t *testing.T) {
	a := newAppealRig(t)
	count := func() int { return strings.Count(a.logs.String(), `msg="appeal refused"`) }
	token := a.token(appealMethod)
	body := jsonText(bodyOf(appealMethod, subjectA))
	a.p.call("POST", appealMethod, newK256(t).tokenOf(jwtHeader, a.claims(appealMethod)), body)
	a.p.call("POST", appealMethod, "x", body)
	if count() != 1 || !strings.Contains(a.logs.String(), "reason=BadJwtSignature") {
		t.Errorf("two refusals in a minute: %s", a.logs)
	}
	a.clock.add(61 * time.Second)
	a.p.call("POST", appealMethod, "x", body)
	if count() != 2 || !strings.Contains(a.logs.String(), "reason=BadJwt\n") {
		t.Errorf("a refusal after a minute: %s", a.logs)
	}
	// The line of a bound has its own minute.
	a.l.c.MaxPerHour = 0
	a.post("/", "Apply", pair(subjectC, "spam"))
	if !strings.Contains(a.logs.String(), `msg="label refused"`) {
		t.Errorf("the refusal of an appeal holds back the line of a bound: %s", a.logs)
	}
	a.clock.add(-61 * time.Second)
	a.approved("the appeal", a.p.call("POST", appealMethod, token, body))
	logs := a.logs.String()
	for _, want := range []string{`msg=label realm="" value=spam neg=true seq=4`, `msg=label realm="" value=other neg=true seq=5`} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log lacks %q: %s", want, logs)
		}
	}
	parts := strings.Split(token, ".")
	for _, secret := range []string{"did:", "bbbbbbbb", theirWords, "Bearer", parts[0], parts[1], parts[2], a.key.multikey, "127.0.0.1", "@"} {
		if strings.Contains(logs, secret) {
			t.Errorf("the log holds %q: %s", secret, logs)
		}
	}
	// A value, a number and a word of each refusal, and no other member.
	if line := regexp.MustCompile(`(?m)msg="appeal refused".*$`).FindString(logs); line != `msg="appeal refused" reason=BadJwtSignature` {
		t.Errorf("the line of a refusal is %q", line)
	}
}
