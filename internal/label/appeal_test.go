//go:build cgo

package label

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/service"
)

const (
	appealMethod = "tools.ozone.inbox.appealActionedSubject"
	reportMethod = "com.atproto.moderation.createReport"
	theirWords   = "these-are-my-own-words"
)

var bothMethods = []string{appealMethod, reportMethod}

// keysName is the name of the service that gives the keys.
const keysName = "bsky.read"

// keyService is a stand-in for the service that gives the key of an account,
// on a real socket below services, a directory of the host's services. It
// records each request as it came.
type keyService struct {
	t        *testing.T
	services string
	ln       net.Listener
	srv      *http.Server

	mu   sync.Mutex
	keys map[string]string
	hits []string
	// answer, when it is set, answers in the place of keys.
	answer http.HandlerFunc
}

// servicesDir makes a directory for services that is short enough for a
// socket below it to bind.
func servicesDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "lk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func newKeyService(t *testing.T) *keyService {
	t.Helper()
	k := &keyService{t: t, services: servicesDir(t), keys: map[string]string{}}
	k.start()
	return k
}

func (k *keyService) socket() string { return host.SocketPath(k.services, keysName) }

func (k *keyService) start() {
	k.t.Helper()
	if err := os.MkdirAll(filepath.Dir(k.socket()), 0o700); err != nil {
		k.t.Fatal(err)
	}
	ln, err := net.Listen("unix", k.socket())
	if err != nil {
		k.t.Fatal(err)
	}
	k.ln, k.srv = ln, &http.Server{Handler: http.HandlerFunc(k.serve)}
	go k.srv.Serve(ln)
	k.t.Cleanup(k.stop)
}

// stop removes the socket. It closes the listener itself: a server that has
// not yet begun to serve does not know its listener, and would leave it open.
func (k *keyService) stop() {
	k.ln.Close()
	k.srv.Close()
}

func (k *keyService) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var in struct{ DID string }
	json.Unmarshal(body, &in)
	k.mu.Lock()
	k.hits = append(k.hits, fmt.Sprintf("%s %s %s=%q %s", r.Method, r.RequestURI, service.ScopeHeader, r.Header.Values(service.ScopeHeader), body))
	key, ok := k.keys[in.DID]
	answer := k.answer
	k.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch {
	case answer != nil:
		answer(w, r)
	case !ok:
		service.WriteError(w, service.Errorf(service.NotFound, "their-text"))
	default:
		json.NewEncoder(w).Encode(obj{"key": key})
	}
}

func (k *keyService) set(did, key string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.keys[did] = key
}

func (k *keyService) answerWith(h http.HandlerFunc) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.answer = h
}

func (k *keyService) seen() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.Clone(k.hits)
}

// asks is the one request that a lookup of did makes.
func asks(did string) string {
	return `POST /bsky.read/SigningKey Sealab-Realm=["/"] {"did":"` + did + `"}`
}

// appealRig is a service that takes appeals, with a label of each value on
// subjectA, whose key is key, and one label on subjectB.
type appealRig struct {
	*rig
	p    *pub
	keys *keyService
	key  signer
}

func newAppealRig(t *testing.T, mod ...func(*Config)) *appealRig {
	t.Helper()
	k := newKeyService(t)
	services, err := host.DirAt(k.services)
	if err != nil {
		t.Fatal(err)
	}
	r := newRig(t, append([]func(*Config){func(c *Config) {
		c.KeyService = keysName
		c.DialKeys = func(ctx context.Context) (net.Conn, error) { return services.Dial(ctx, keysName) }
	}}, mod...)...)
	a := &appealRig{rig: r, keys: k, key: newK256(t)}
	a.p = r.serve()
	k.set(subjectA, a.key.multikey)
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
				a.keys.set(subjectA, a.key.multikey)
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
				if got := a.keys.seen(); !slices.Equal(got, []string{asks(subjectA)}) {
					t.Errorf("the requests to the service of the keys: %v", got)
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
		if len(a.keys.seen()) != 3 {
			t.Errorf("%d lookups for 3 appeals; no key is kept", len(a.keys.seen()))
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
	if got := a.keys.seen(); len(got) != 0 {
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
	if got := a.keys.seen(); len(got) != 0 {
		t.Errorf("%d lookups: %v", len(got), got)
	}
}

// An account with no label and no exclusion makes the service look up nothing,
// so a stranger cannot make it ask for the key of any DID.
func TestAnAccountWithNoLabelMakesNoLookup(t *testing.T) {
	a := newAppealRig(t)
	key := newK256(t)
	a.keys.set(subjectC, key.multikey)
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
	if hits := a.keys.seen(); len(hits) != 0 {
		t.Errorf("lookups: %v", hits)
	}
}

func TestASignatureOfAnotherKeyIsRefused(t *testing.T) {
	a := newAppealRig(t)
	k256, p256 := newK256(t), newP256(t)
	good := a.key.multikey
	for _, method := range bothMethods {
		body := jsonText(bodyOf(method, subjectA))
		send := func(what, token, key string) {
			t.Helper()
			a.keys.set(subjectA, key)
			got := a.p.call("POST", method, token, body)
			a.refused(what, got, 401, "BadJwtSignature")
			if strings.Contains(got.text, "MARK") {
				t.Errorf("%s: %s", what, got.text)
			}
		}
		token := a.token(method)
		parts := strings.Split(token, ".")
		send("another key signs", k256.tokenOf(jwtHeader, a.claims(method)), good)
		// subjectB signs, with its own key, a token that names subjectA.
		a.keys.set(subjectB, k256.multikey)
		send("the key of another account signs", k256.tokenOf(jwtHeader, a.claims(method)), good)
		send("the claims are not those that were signed", parts[0]+"."+b64([]byte(jsonText(with(a.claims(method), obj{"jti": "other"}))))+"."+parts[2], good)
		send("the header is not the one that was signed", b64([]byte(`{"alg":"ES256K"}`))+"."+parts[1]+"."+parts[2], good)
		send("no signature", parts[0]+"."+parts[1]+".", good)
		send("zeros", parts[0]+"."+parts[1]+"."+b64(make([]byte, 64)), good)
		send("a long signature", parts[0]+"."+parts[1]+"."+b64(append(a.key.sign([]byte(parts[0]+"."+parts[1])), 0)), good)
		send("the alg of the other curve", a.key.tokenOf(obj{"alg": "ES256"}, a.claims(method)), good)
		send("the key of the other curve", token, p256.multikey)
		send("P-256 signs and the alg says secp256k1", p256.tokenOf(jwtHeader, a.claims(method)), p256.multikey)
		// A key that the account had before.
		send("a rotated key", token, k256.multikey)
		// The service does not trust the form of the key that it gets.
		send("an empty key", token, "")
		send("a key of no form", token, "zMARK")
		send("a key in another base", token, "f"+good[1:])
		send("a key of another kind", token, multikeyOf(0xed, 0x01, make([]byte, 32)))
		send("a key with more", token, good+"1")
	}
	// An account that the service of the keys does not find has no key.
	a.keys.answerWith(func(w http.ResponseWriter, r *http.Request) {
		service.WriteError(w, service.Errorf(service.NotFound, "their-text"))
	})
	got := a.appeal(appealMethod)
	a.refused("not_found", got, 401, "BadJwtSignature")
	if strings.Contains(got.text, "their-text") {
		t.Errorf("not_found: %s", got.text)
	}
}

func TestAServiceOfTheKeysThatGivesNoAnswerOfItsFormIsA502AndNothingChanges(t *testing.T) {
	a := newAppealRig(t, func(c *Config) { c.LookupTimeout = 300 * time.Millisecond })
	good := `{"key":"` + a.key.multikey + `"}`
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the service followed a redirect")
		io.WriteString(w, good)
	}))
	defer elsewhere.Close()
	text := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status); io.WriteString(w, body) }
	}
	redirect := func(status int, to string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, to, status) }
	}
	for what, h := range map[string]http.HandlerFunc{
		"unavailable":                       text(503, `{"code":"unavailable","message":"their-text"}`),
		"internal":                          text(500, `{"code":"internal","message":"their-text"}`),
		"invalid_argument":                  text(400, `{"code":"invalid_argument","message":"their-text"}`),
		"500 with a key":                    text(500, good),
		"201 with a key":                    text(201, good),
		"not_found with another status":     text(500, `{"code":"not_found","message":"their-text"}`),
		"404 of another code":               text(404, `{"code":"unavailable","message":"their-text"}`),
		"404 that is no error of a service": text(404, "404 page not found"),
		"no such name or endpoint":          text(404, `{"code":"not_found","message":"not found"}`),
		"404 with a code of another name":   text(404, `{"Code":"not_found"}`),
		"404 with a key":                    text(404, good),
		"a redirect":                        redirect(302, elsewhere.URL),
		"a redirect that keeps the method":  redirect(307, elsewhere.URL),
		"a redirect to itself":              redirect(307, "/bsky.read/SigningKey"),
		"no body":                           text(200, ""),
		"no JSON":                           text(200, "their-text"),
		"null":                              text(200, "null"),
		"a list":                            text(200, "["+good+"]"),
		"two answers":                       text(200, good+good),
		"no key":                            text(200, `{}`),
		"a null key":                        text(200, `{"key":null}`),
		"a key that is a number":            text(200, `{"key":5}`),
		"a key that is a list":              text(200, `{"key":["`+a.key.multikey+`"]}`),
		"a key of another name":             text(200, `{"Key":"`+a.key.multikey+`"}`),
		"a big answer":                      text(200, good+strings.Repeat(" ", 4<<10+1-len(good))),
		"a big answer that does not end": func(w http.ResponseWriter, r *http.Request) {
			for r.Context().Err() == nil {
				if _, err := io.WriteString(w, strings.Repeat(" ", 4096)); err != nil {
					return
				}
			}
		},
		"a big head": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Pad", strings.Repeat("a", 64<<10))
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
		a.keys.answerWith(h)
		n, start := len(a.keys.seen()), time.Now()
		got := a.appeal(appealMethod)
		a.refused(what, got, 502, "UpstreamFailure")
		for _, bad := range []string{"their-text", "did:plc:", a.keys.services, keysName, "unavailable"} {
			if strings.Contains(got.text, bad) {
				t.Errorf("%s: the answer holds %q: %s", what, bad, got.text)
			}
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s took %v", what, d)
		}
		if made := len(a.keys.seen()) - n; made != 1 {
			t.Errorf("%s: %d requests, want 1", what, made)
		}
	}
	// The next appeal finds each place of a lookup free, and reads an answer
	// of the most bytes.
	a.keys.answerWith(text(200, good+strings.Repeat(" ", 4<<10-len(good))))
	a.approved("the appeal after the failures", a.appeal(appealMethod))
}

// The service of the keys can be down at the start, go and come back: each
// appeal finds it as it is then, and the labeler starts once.
func TestTheServiceOfTheKeysMayBeDownAndComeBack(t *testing.T) {
	a := newAppealRig(t)
	k := a.keys
	k.stop()
	if err := os.RemoveAll(k.services); err != nil {
		t.Fatal(err)
	}
	a.crash()
	a.p = a.serve()
	down := func(what string) {
		t.Helper()
		start := time.Now()
		a.refused(what, a.appeal(appealMethod), 502, "UpstreamFailure")
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("%s: the appeal waited %v", what, d)
		}
	}
	down("no directory of services")
	if err := os.MkdirAll(filepath.Dir(k.socket()), 0o700); err != nil {
		t.Fatal(err)
	}
	down("a service with no socket")
	k.answerWith(func(w http.ResponseWriter, r *http.Request) {
		service.WriteError(w, service.Errorf(service.Unavailable, "their-text"))
	})
	k.start()
	down("a service that is up and cannot answer")
	k.stop()
	// A program that is killed leaves its socket behind.
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: k.socket()})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	ln.Close()
	down("a socket that nobody serves")
	if err := os.Remove(k.socket()); err != nil {
		t.Fatal(err)
	}
	k.answerWith(nil)
	k.start()
	a.approved("the service is back", a.appeal(appealMethod))
}

// A program that owns the directory of the service of the keys can put
// anything at the path of its socket. The labeler then connects to nothing.
func TestWhatIsNoSocketInPlaceOfTheServiceOfTheKeysIsA502(t *testing.T) {
	a := newAppealRig(t)
	k := a.keys
	k.stop()
	dir := filepath.Dir(k.socket())
	// The decoy is a service that gives the right key, at another path.
	decoy := newKeyService(t)
	decoy.set(subjectA, a.key.multikey)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for what, put := range map[string]func(){
		"a link to a socket":            func() { must(os.Symlink(decoy.socket(), k.socket())) },
		"a link to nothing":             func() { must(os.Symlink("/nowhere", k.socket())) },
		"a file":                        func() { must(os.WriteFile(k.socket(), []byte("x"), 0o600)) },
		"a directory":                   func() { must(os.Mkdir(k.socket(), 0o700)) },
		"a FIFO":                        func() { must(syscall.Mkfifo(k.socket(), 0o600)) },
		"a link in place of its parent": func() { must(os.RemoveAll(dir)); must(os.Symlink(filepath.Dir(decoy.socket()), dir)) },
		"a file in place of its parent": func() { must(os.RemoveAll(dir)); must(os.WriteFile(dir, nil, 0o600)) },
	} {
		must(os.RemoveAll(dir))
		must(os.Mkdir(dir, 0o700))
		put()
		start := time.Now()
		a.refused(what, a.appeal(appealMethod), 502, "UpstreamFailure")
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("%s: the appeal waited %v", what, d)
		}
	}
	if got := decoy.seen(); len(got) != 0 {
		t.Errorf("the labeler followed a link: %v", got)
	}
}

// A socket that takes a connection and never reads it holds an appeal no
// longer than the bound, and 4 of them hold the appeals of others no longer.
func TestASocketThatHangsIsA502InTime(t *testing.T) {
	a := newAppealRig(t, func(c *Config) { c.LookupTimeout = 300 * time.Millisecond })
	a.keys.stop()
	ln, err := net.Listen("unix", a.keys.socket())
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	start := time.Now()
	a.refused("a socket that nobody reads", a.appeal(appealMethod), 502, "UpstreamFailure")
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("the appeal took %v", d)
	}
}

// The labeler makes its connections to the one socket: not to a service
// beside it, and not to a proxy of the environment.
func TestALookupTakesNoProxyAndReachesNoOtherService(t *testing.T) {
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	var dials atomic.Int32
	count := func(ln net.Listener) {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			dials.Add(1)
			c.Close()
		}
	}
	go count(proxy)
	for _, v := range []string{"HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "ALL_PROXY"} {
		t.Setenv(v, "http://"+proxy.Addr().String())
	}
	a := newAppealRig(t)
	for _, name := range []string{"bsky.account", "label", "bsky"} {
		path := host.SocketPath(a.keys.services, name)
		if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		ln, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
		go count(ln)
	}
	a.approved("the appeal", a.appeal(appealMethod))
	if n := dials.Load(); n != 0 {
		t.Errorf("%d connections to another service or to a proxy", n)
	}
	if tr := a.l.keys.Transport.(*http.Transport); tr.Proxy != nil || !tr.DisableKeepAlives {
		t.Error("the client takes a proxy from the environment, or keeps a connection")
	}
}

func TestOneLookupAboveTheBoundIsA503AndMakesNoRequest(t *testing.T) {
	a := newAppealRig(t)
	release := make(chan struct{})
	key := jsonText(obj{"key": a.key.multikey})
	a.keys.answerWith(func(w http.ResponseWriter, r *http.Request) { <-release; io.WriteString(w, key) })
	done := make(chan reply, maxLookups)
	for range maxLookups {
		go func() { done <- a.appeal(appealMethod) }()
	}
	for i := 0; len(a.keys.seen()) < maxLookups; i++ {
		if i > 500 {
			t.Fatalf("%d lookups at once, want %d", len(a.keys.seen()), maxLookups)
		}
		time.Sleep(10 * time.Millisecond)
	}
	a.refused("one more", a.appeal(reportMethod), 503, "ServiceUnavailable")
	if n := len(a.keys.seen()); n != maxLookups {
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
	if n := len(a.keys.seen()); n != 0 {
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
	key := jsonText(obj{"key": a.key.multikey})
	a.keys.answerWith(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(700 * time.Millisecond)
		io.WriteString(w, key)
	})
	a.approved("the appeal", a.appeal(appealMethod))
}

func TestWithoutAServiceOfTheKeysThePathsAreNotThereAndWithOneTheyTakePostAlone(t *testing.T) {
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
	a.mod = append(a.mod, func(c *Config) { c.KeyService, c.DialKeys = "", nil })
	a.crash()
	a.p = a.serve()
	for _, method := range bothMethods {
		for _, verb := range []string{"GET", "POST"} {
			if got := a.p.call(verb, method, a.token(method), jsonText(bodyOf(method, subjectA))); got.status != 404 {
				t.Errorf("without a service of the keys, %s %s: %d", verb, method, got.status)
			}
		}
	}
	a.unchanged("a service that takes no appeal")
	if got := a.keys.seen(); len(got) != 0 {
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
	for _, secret := range []string{"did:", "bbbbbbbb", theirWords, "Bearer", parts[0], parts[1], parts[2], a.key.multikey, a.keys.services, "@"} {
		if strings.Contains(logs, secret) {
			t.Errorf("the log holds %q: %s", secret, logs)
		}
	}
	// A value, a number and a word of each refusal, and no other member.
	if line := regexp.MustCompile(`(?m)msg="appeal refused".*$`).FindString(logs); line != `msg="appeal refused" reason=BadJwtSignature` {
		t.Errorf("the line of a refusal is %q", line)
	}
}
