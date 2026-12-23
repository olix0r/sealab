package bsky

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"maps"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	k256ecdsa "github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

const (
	callerAud = "did:web:api.example"
	callerLXM = "com.example.getThing"
)

// accountKey is the signing key of an account, as its server holds it.
type accountKey struct {
	alg, multikey string
	// sign returns r and s of a signature over the SHA-256 of msg.
	sign func(msg []byte) (r, s *big.Int)
}

func multikeyText(codec []byte, point []byte) string {
	const alphabet = "123456789ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz"
	n, m := new(big.Int).SetBytes(append(slices.Clone(codec), point...)), new(big.Int)
	var out []byte
	for n.Sign() > 0 {
		n.DivMod(n, big.NewInt(58), m)
		out = append(out, alphabet[m.Int64()])
	}
	slices.Reverse(out)
	return "z" + string(out)
}

func k256Key(t *testing.T) accountKey {
	t.Helper()
	key, err := secp256k1.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	return accountKey{"ES256K", multikeyText([]byte{0xe7, 0x01}, key.PubKey().SerializeCompressed()), func(msg []byte) (*big.Int, *big.Int) {
		sum := sha256.Sum256(msg)
		sig := k256ecdsa.Sign(key, sum[:])
		r, s := sig.R(), sig.S()
		rb, sb := r.Bytes(), s.Bytes()
		return new(big.Int).SetBytes(rb[:]), new(big.Int).SetBytes(sb[:])
	}}
}

func p256Key(t *testing.T) accountKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return accountKey{"ES256", multikeyText([]byte{0x80, 0x24}, elliptic.MarshalCompressed(elliptic.P256(), key.X, key.Y)), func(msg []byte) (*big.Int, *big.Int) {
		sum := sha256.Sum256(msg)
		r, s, err := ecdsa.Sign(rand.Reader, key, sum[:])
		if err != nil {
			panic(err)
		}
		return r, s
	}}
}

func b64url(v any) string {
	b, ok := v.([]byte)
	if !ok {
		var err error
		if b, err = json.Marshal(v); err != nil {
			panic(err)
		}
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func signatureOf(r, s *big.Int) []byte {
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return sig
}

// changed returns a copy of m with the members of change. A nil takes one away.
func changed(m, change member) member {
	out := maps.Clone(m)
	for k, v := range change {
		if out[k] = v; v == nil {
			delete(out, k)
		}
	}
	return out
}

// token signs a token of keyDID that fits a call at now, with the changes to
// its header and to its claims.
func (k accountKey) token(now time.Time, header, claims member) string {
	signed := b64url(changed(member{"typ": "JWT", "alg": k.alg}, header)) + "." +
		b64url(changed(member{"iss": keyDID, "aud": callerAud, "lxm": callerLXM, "exp": now.Unix() + 60, "jti": "0011"}, claims))
	return signed + "." + b64url(signatureOf(k.sign([]byte(signed))))
}

func callerBody(token, aud, lxm string) string {
	b, err := json.Marshal(member{"token": token, "aud": aud, "lxm": lxm})
	if err != nil {
		panic(err)
	}
	return string(b)
}

func callerIn(token string) string { return callerBody(token, callerAud, callerLXM) }

// callerRig is a read service with a directory that holds the key of keyDID.
type callerRig struct {
	h     http.Handler
	d     *appview
	clock *fakeClock
	key   accountKey
}

func newCallerRig(t *testing.T, key accountKey, directory http.HandlerFunc, mod ...func(*Config)) callerRig {
	t.Helper()
	if directory == nil {
		directory = ok(documentOf(keyDID, methodOf("#atproto", "Multikey", key.multikey)))
	}
	r := callerRig{d: newAppView(t, directory), clock: newClock(), key: key}
	r.h = keyService(t, r.d, nil, append([]func(*Config){func(c *Config) { c.Clock = r.clock.Now }}, mod...)...)
	return r
}

func (r callerRig) token(header, claims member) string {
	return r.key.token(r.clock.Now(), header, claims)
}

// refused checks that the call is refused for the check name, and that the
// error holds no text of the token or of the directory.
func refused(t *testing.T, what string, h http.Handler, body, name string) {
	t.Helper()
	w := call(h, "Caller", body)
	var e service.Error
	if err := service.Decode(w.Body.Bytes(), &e); err != nil {
		t.Errorf("%s: %d %s", what, w.Code, w.Body)
		return
	}
	if w.Code != 400 || e.Code != service.InvalidArgument || !strings.HasPrefix(e.Message, name+": ") {
		t.Errorf("%s: %d %s, want %s", what, w.Code, w.Body, name)
	}
	for _, bad := range []string{"MARK", "did:plc:a", "did:plc:b", callerAud, callerLXM, "eyJ"} {
		if strings.Contains(w.Body.String(), bad) {
			t.Errorf("%s: the error holds %q: %s", what, bad, w.Body)
		}
	}
}

func TestCallerNamesTheAccountThatSignedOnBothCurves(t *testing.T) {
	t.Parallel()
	for _, key := range []accountKey{k256Key(t), p256Key(t)} {
		r := newCallerRig(t, key, nil)
		for what, token := range map[string]string{
			"the bare aud":              r.token(nil, nil),
			"aud with a fragment":       r.token(nil, member{"aud": callerAud + "#api_example"}),
			"aud with another fragment": r.token(nil, member{"aud": callerAud + "#x"}),
			"no typ":                    r.token(member{"typ": nil}, nil),
			"exp of an hour":            r.token(nil, member{"exp": r.clock.Now().Unix() + 3600}),
			"members that nobody knows": r.token(member{"kid": "x"}, member{"more": member{"a": 1}}),
			"a token with no jti":       r.token(nil, member{"jti": nil}),
			"a jti that is no text":     r.token(nil, member{"jti": 5}),
		} {
			w := call(r.h, "Caller", callerIn(token))
			if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"did":"`+keyDID+`"}` {
				t.Errorf("%s, %s: %d %s", key.alg, what, w.Code, w.Body)
				continue
			}
			wantFacts(t, what, w, "upstream.status_code=200")
			servicetest.Output(t, r.h, "bsky.test", "Caller", w.Body.Bytes())
		}
		for _, q := range r.d.calls() {
			if q.Method != "GET" || q.RequestURI != "/"+keyDID {
				t.Errorf("the request is %s %s", q.Method, q.RequestURI)
			}
		}
	}
}

// A high s is valid, so one token has two signatures.
func TestCallerTakesAHighS(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		key accountKey
		n   *big.Int
	}{{k256Key(t), secp256k1.S256().N}, {p256Key(t), elliptic.P256().Params().N}} {
		r := newCallerRig(t, c.key, nil)
		parts := strings.Split(r.token(nil, nil), ".")
		sig, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil {
			t.Fatal(err)
		}
		rr, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
		for _, v := range []*big.Int{s, new(big.Int).Sub(c.n, s)} {
			w := call(r.h, "Caller", callerIn(parts[0]+"."+parts[1]+"."+b64url(signatureOf(rr, v))))
			if w.Code != 200 {
				t.Errorf("%s: %d %s", c.key.alg, w.Code, w.Body)
			}
		}
	}
}

// The check ignores a line break in the third part, so one token has many texts.
func TestCallerIgnoresALineBreakInTheThirdPart(t *testing.T) {
	t.Parallel()
	r := newCallerRig(t, k256Key(t), nil)
	good := r.token(nil, nil)
	third := strings.LastIndex(good, ".") + 1
	for _, token := range []string{good + "\n", good[:third+4] + "\r\n\n" + good[third+4:]} {
		if w := call(r.h, "Caller", callerIn(token)); w.Code != 200 {
			t.Errorf("%q: %d %s", token[third:], w.Code, w.Body)
		}
	}
}

// Each of these fails a check that needs no key, so none makes a request.
func TestCallerRefusesABadTokenWithNoRequest(t *testing.T) {
	t.Parallel()
	r := newCallerRig(t, k256Key(t), nil)
	now := r.clock.Now().Unix()
	bad := func(what, name string, header, claims member) {
		t.Helper()
		refused(t, what, r.h, callerIn(r.token(header, claims)), name)
	}
	for _, alg := range []any{nil, "none", "HS256", "ES384", "es256k", 5} {
		bad("alg", "BadJwt", member{"alg": alg}, nil)
	}
	for _, typ := range []any{"at+jwt", "refresh+jwt", "dpop+jwt", "application/AT+JWT", 5} {
		bad("typ", "BadJwtType", member{"typ": typ}, nil)
	}
	for _, iss := range []any{nil, "", 5, "MARK", "did:web:a.example", keyDID + "#atproto", keyDID + "#", "did:plc:short", strings.ToUpper(keyDID)} {
		bad("iss", "BadJwtIss", nil, member{"iss": iss})
	}
	for _, aud := range []any{nil, "", 5, "MARK", "did:web:b.example", callerAud + "#", callerAud + "x", "did:web:api", []string{callerAud}} {
		bad("aud", "BadJwtAudience", nil, member{"aud": aud})
	}
	for _, lxm := range []any{nil, "", 5, "*", "MARK", callerLXM + "x", strings.ToLower(callerLXM), "/xrpc/" + callerLXM} {
		bad("lxm", "BadJwtLexiconMethod", nil, member{"lxm": lxm})
	}
	for _, exp := range []any{now - 1, 0, -1} {
		bad("exp", "JwtExpired", nil, member{"exp": exp})
	}
	for _, exp := range []any{nil, "MARK", true, now + 3601, 1e300} {
		bad("exp", "BadJwt", nil, member{"exp": exp})
	}
	good := r.token(nil, nil)
	parts := strings.Split(good, ".")
	for what, token := range map[string]string{
		"empty":            "",
		"with Bearer":      "Bearer " + good,
		"two parts":        parts[0] + "." + parts[1],
		"four parts":       good + ".",
		"a padded part":    parts[0] + "=." + parts[1] + "." + parts[2],
		"no base64url":     parts[0] + ".MARK!." + parts[2],
		"a null header":    b64url([]byte("null")) + "." + parts[1] + "." + parts[2],
		"a list of claims": parts[0] + "." + b64url([]byte("[]")) + "." + parts[2],
		"two objects":      parts[0] + "." + b64url([]byte("{}{}")) + "." + parts[2],
	} {
		refused(t, what, r.h, callerIn(token), "BadJwt")
	}
	if n := len(r.d.calls()); n != 0 {
		t.Errorf("%d requests to the directory", n)
	}
}

func TestCallerRefusesASignatureThatIsNotTheAccounts(t *testing.T) {
	t.Parallel()
	k256, p256 := k256Key(t), p256Key(t)
	r := newCallerRig(t, k256, nil)
	good := r.token(nil, nil)
	parts := strings.Split(good, ".")
	other := strings.Split(r.token(nil, member{"jti": "other"}), ".")
	now := r.clock.Now()
	for what, token := range map[string]string{
		"another key signs":            k256Key(t).token(now, nil, nil),
		"the claims are not as signed": parts[0] + "." + other[1] + "." + parts[2],
		"the header is not as signed":  b64url(member{"alg": "ES256K"}) + "." + parts[1] + "." + parts[2],
		"no signature":                 parts[0] + "." + parts[1] + ".",
		"a long signature":             good + "AA",
		"the alg of the other curve":   k256.token(now, member{"alg": "ES256"}, nil),
		"the key of the other curve":   p256.token(now, nil, nil),
	} {
		refused(t, what, r.h, callerIn(token), "BadJwtSignature")
	}
}

// An account that the directory does not find, or that has no key of the form,
// reads as a bad signature.
func TestCallerOfAnAccountWithNoKeyIsABadSignature(t *testing.T) {
	t.Parallel()
	key := k256Key(t)
	// x = 5 is on neither curve.
	off := append([]byte{2}, big.NewInt(5).FillBytes(make([]byte, 32))...)
	for what, h := range map[string]http.HandlerFunc{
		"no such account": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"message":"MARK"}`, http.StatusNotFound)
		},
		"the key of labels alone": ok(documentOf(keyDID, methodOf("#atproto_label", "Multikey", key.multikey))),
		"another type":            ok(documentOf(keyDID, methodOf("#atproto", "X", key.multikey))),
		"a key of no form":        ok(documentOf(keyDID, methodOf("#atproto", "Multikey", "MARK"))),
		"a key of another kind":   ok(documentOf(keyDID, methodOf("#atproto", "Multikey", multikeyText([]byte{0xed, 0x01}, make([]byte, 32))))),
		"a key off the curve":     ok(documentOf(keyDID, methodOf("#atproto", "Multikey", multikeyText([]byte{0xe7, 0x01}, off)))),
	} {
		r := newCallerRig(t, key, h)
		refused(t, what, r.h, callerIn(r.token(nil, nil)), "BadJwtSignature")
	}
}

// A body that is wrong is a fault of the program that calls, so its message
// starts with no name of a check.
func TestCallerOfAnotherInputMakesNoRequest(t *testing.T) {
	t.Parallel()
	r := newCallerRig(t, k256Key(t), nil)
	token := r.token(nil, nil)
	// A token with no lxm must not fit a call with no lxm.
	noLXM, noAud := r.token(nil, member{"lxm": nil}), r.token(nil, member{"aud": nil})
	for _, in := range []string{
		`{}`, `{"token":"MARK"}`, `{"token":5,"aud":"` + callerAud + `","lxm":"` + callerLXM + `"}`,
		`{"token":"x","aud":"` + callerAud + `","lxm":"` + callerLXM + `","more":1}`,
		callerBody(token, "", callerLXM), callerBody(noAud, "", callerLXM), callerBody(token, "api.example", callerLXM),
		callerBody(token, callerAud+"#api_example", callerLXM),
		callerBody(token, callerAud, ""), callerBody(noLXM, callerAud, ""), callerBody(token, callerAud, "getThing"),
		callerBody(token, callerAud, "com.example.get thing"), callerBody(token, callerAud, "com.example."+strings.Repeat("a", 64)),
	} {
		w := call(r.h, "Caller", in)
		if w.Code != 400 || code(t, w) != service.InvalidArgument {
			t.Errorf("%s: %d %s", in, w.Code, w.Body)
		}
		if s := w.Body.String(); strings.Contains(s, "Jwt") || strings.Contains(s, "eyJ") {
			t.Errorf("%s: %s", in, s)
		}
		wantFacts(t, in, w)
	}
	// The did:plc form of aud passes, as the did:web one does.
	if w := call(r.h, "Caller", callerBody(r.token(nil, member{"aud": otherDID}), otherDID, callerLXM)); w.Code != 200 {
		t.Errorf("aud did:plc: %s", w.Body)
	}
	if n := len(r.d.calls()); n != 1 {
		t.Errorf("%d requests to the directory, want 1", n)
	}
}

func TestCallerOfADirectoryThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	key := k256Key(t)
	good := documentOf(keyDID, methodOf("#atproto", "Multikey", key.multikey))
	text := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status); w.Write([]byte(body)) }
	}
	for what, c := range map[string]struct {
		h    http.HandlerFunc
		code string
	}{
		"500":         {text(500, "MARK"), service.Unavailable},
		"a redirect":  {func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/MARK", 302) }, service.Unavailable},
		"slow":        {func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, service.Unavailable},
		"no JSON":     {ok("MARK"), service.Internal},
		"another's":   {ok(documentOf(otherDID)), service.Internal},
		"above 64KiB": {ok(good + strings.Repeat(" ", 64<<10)), service.Internal},
	} {
		r := newCallerRig(t, key, c.h, func(c *Config) { c.directoryTimeout = 300 * time.Millisecond })
		w := call(r.h, "Caller", callerIn(r.token(nil, nil)))
		if got := code(t, w); got != c.code {
			t.Errorf("%s: %s, want %s", what, w.Body, c.code)
		}
		for _, bad := range []string{"MARK", "did:plc:", "eyJ", "Jwt"} {
			if strings.Contains(w.Body.String(), bad) {
				t.Errorf("%s: the error holds %q: %s", what, bad, w.Body)
			}
		}
	}
}

// The wait that the directory asks for holds Caller, SigningKey and
// FollowRecords of a did:plc alike, in every realm.
func TestCallerWaitsWithSigningKey(t *testing.T) {
	t.Parallel()
	r := newCallerRig(t, k256Key(t), func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	for i, endpoint := range []string{"Caller", "Caller", "SigningKey"} {
		in := keyIn
		if endpoint == "Caller" {
			in = callerIn(r.token(nil, nil))
		}
		if w := call(r.h, endpoint, in); code(t, w) != service.Unavailable {
			t.Errorf("call %d: %s", i, w.Body)
		}
	}
	if w := servicetest.Serve(r.h, "/a", "POST", "/bsky.test/FollowRecords", keyIn); code(t, w) != service.Unavailable {
		t.Errorf("FollowRecords of another realm: %s", w.Body)
	}
	if n := len(r.d.calls()); n != 1 {
		t.Errorf("%d requests in a wait, want 1", n)
	}
}

func TestCallerTakesFourLookupsAtOnce(t *testing.T) {
	t.Parallel()
	key := k256Key(t)
	held, release := make(chan struct{}, 8), make(chan struct{})
	document := documentOf(keyDID, methodOf("#atproto", "Multikey", key.multikey))
	r := newCallerRig(t, key, func(w http.ResponseWriter, _ *http.Request) {
		held <- struct{}{}
		<-release
		w.Write([]byte(document))
	})
	in := callerIn(r.token(nil, nil))
	done := make(chan int)
	// Each of the four is of a realm of its own: the bound is for all.
	for _, scope := range []string{"/", "/a", "/b", "/c"} {
		go func() { done <- servicetest.Serve(r.h, scope, "POST", "/bsky.test/Caller", in).Code }()
	}
	for range 4 {
		select {
		case <-held:
		case <-time.After(5 * time.Second):
			t.Fatal("4 lookups did not begin")
		}
	}
	w := servicetest.Serve(r.h, "/d", "POST", "/bsky.test/Caller", in)
	if code(t, w) != service.Unavailable {
		t.Errorf("a fifth lookup: %s", w.Body)
	}
	wantFacts(t, "a fifth lookup", w, "error.type=bound")
	// A token that needs no lookup does not need a place.
	refused(t, "a bad token with no place", r.h, callerIn("x"), "BadJwt")
	if n := len(r.d.calls()); n != 4 {
		t.Errorf("%d requests, want 4", n)
	}
	// SigningKey takes none of the places.
	signing := make(chan int)
	go func() { signing <- call(r.h, "SigningKey", keyIn).Code }()
	select {
	case <-held:
	case <-time.After(5 * time.Second):
		t.Error("SigningKey did not reach the directory")
	}
	close(release)
	for range 4 {
		if c := <-done; c != 200 {
			t.Errorf("status %d", c)
		}
	}
	<-signing
	// The places are free again.
	if w := call(r.h, "Caller", in); w.Code != 200 {
		t.Errorf("after the four: %s", w.Body)
	}
}

// The service remembers no token and keeps no key.
func TestCallerTakesATokenAgainUntilItsExp(t *testing.T) {
	t.Parallel()
	r := newCallerRig(t, k256Key(t), nil)
	in := callerIn(r.token(nil, nil))
	for range 2 {
		if w := call(r.h, "Caller", in); w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	if n := len(r.d.calls()); n != 2 {
		t.Errorf("%d requests for 2 calls", n)
	}
	r.clock.add(61 * time.Second)
	refused(t, "after exp", r.h, in, "JwtExpired")
}

func TestDelvetownHasNoCaller(t *testing.T) {
	t.Parallel()
	h := delveReader(t, "http://127.0.0.1:1")
	if w := call(h, "Caller", callerIn("x")); w.Code != 404 {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	d := servicetest.Check(t, h, "bsky.test")
	if strings.Contains(d.Description, "Caller") || slices.ContainsFunc(d.Endpoints, func(e servicetest.Endpoint) bool { return e.Name == "Caller" }) {
		t.Errorf("the description names Caller: %s", d.Description)
	}
}
