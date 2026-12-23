package bsky

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

const (
	keyDID   = "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"
	otherDID = "did:plc:bbbbbbbbbbbbbbbbbbbbbbbb"
	// Two public keys of the fixtures of atproto.
	multikeyA = "zQ3shqwJEJyMBsBXCWyCBpUBMqxcon9oHB7mCvx4sSpMdLJwc"
	multikeyB = "zDnaembgSGUhZULN2Caob4HLJPaxBh92N7rtH21TErzqf8HQo"

	keyIn = `{"did":"` + keyDID + `"}`
)

type member = map[string]any

func methodOf(id, typ, key string) member {
	return member{"id": id, "type": typ, "controller": keyDID, "publicKeyMultibase": key}
}

func documentOf(did string, methods ...any) string {
	b, err := json.Marshal(member{"@context": []string{"https://www.w3.org/ns/did/v1"}, "id": did, "alsoKnownAs": []string{"at://a.example"}, "verificationMethod": methods})
	if err != nil {
		panic(err)
	}
	return string(b)
}

// keyService serves the read service with the stand-in d for the directory of
// the accounts and a for the AppView.
func keyService(t *testing.T, d, a *appview, mod ...func(*Config)) http.Handler {
	t.Helper()
	c := Config{Name: "bsky.test"}
	for _, s := range []struct {
		to  **appview
		set func(string)
	}{
		{&d, func(o string) { c.DirectoryOrigin, _ = ParseOrigin(o) }},
		{&a, func(o string) { c.Origin, _ = ParseOrigin(o); c.ImageOrigin = c.Origin }},
	} {
		if *s.to == nil {
			s.set("http://127.0.0.1:1")
		} else {
			s.set((*s.to).srv.URL)
		}
	}
	for _, m := range mod {
		m(&c)
	}
	return service.Handler(New(c))
}

func TestSigningKeyGivesTheKeyOfTheFirstEntryOfTheAccount(t *testing.T) {
	full, short := methodOf(keyDID+"#atproto", "Multikey", multikeyA), methodOf("#atproto", "Multikey", multikeyA)
	for what, doc := range map[string]string{
		"the full name":                    documentOf(keyDID, full),
		"the short name":                   documentOf(keyDID, short),
		"after the key of labels":          documentOf(keyDID, methodOf(keyDID+"#atproto_label", "Multikey", multikeyB), full),
		"before a second of the same name": documentOf(keyDID, full, methodOf("#atproto", "Multikey", multikeyB)),
		"after odd entries":                documentOf(keyDID, nil, 5, "x", []any{}, member{"id": 5}, full),
		"of the most bytes":                documentOf(keyDID, full) + strings.Repeat(" ", 64<<10-len(documentOf(keyDID, full))),
	} {
		d := newAppView(t, ok(doc))
		h := keyService(t, d, nil)
		// The service keeps no key, so each call asks the directory.
		for range 2 {
			w := call(h, "SigningKey", keyIn)
			if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"key":"`+multikeyA+`"}` {
				t.Errorf("%s: %d %s", what, w.Code, w.Body)
			}
			wantFacts(t, what, w, "upstream.status_code=200")
			servicetest.Output(t, h, "bsky.test", "SigningKey", w.Body.Bytes())
		}
		reqs := d.calls()
		if len(reqs) != 2 {
			t.Fatalf("%s: %d requests for 2 calls", what, len(reqs))
		}
		for _, r := range reqs {
			if r.Method != "GET" || r.RequestURI != "/"+keyDID || r.Header.Get("Accept") != "application/did+ld+json,application/json" {
				t.Errorf("%s: the request is %s %s %v", what, r.Method, r.RequestURI, r.Header)
			}
		}
	}
}

func TestSigningKeyOfAnotherInputMakesNoRequest(t *testing.T) {
	d := newAppView(t, ok(documentOf(keyDID, methodOf("#atproto", "Multikey", multikeyA))))
	h := keyService(t, d, nil)
	for _, in := range []string{
		`{}`, `{"did":""}`, `{"did":"a.example"}`, `{"did":"did:web:a.example"}`, `{"did":"did:key:` + multikeyA + `"}`, `{"did":"did:plc:short"}`,
		`{"did":"` + strings.ToUpper(keyDID) + `"}`, `{"did":"` + keyDID + `#atproto"}`, `{"did":"` + keyDID + `\n"}`, `{"did":"` + keyDID + `/log"}`,
		`{"did":"` + keyDID + `/../` + otherDID + `"}`, `{"did":"` + keyDID + `?x"}`, `{"did":5}`, `{"did":"` + keyDID + `","more":1}`,
	} {
		w := call(h, "SigningKey", in)
		if w.Code != 400 || code(t, w) != service.InvalidArgument {
			t.Errorf("%s: %d %s", in, w.Code, w.Body)
		}
		wantFacts(t, in, w)
	}
	if n := len(d.calls()); n != 0 {
		t.Errorf("%d requests", n)
	}
}

// An account that the directory does not have and an account with no key that
// signs are both not_found, and the message tells them apart.
func TestSigningKeyOfAnAccountWithNoUsableKeyIsNotFound(t *testing.T) {
	var absent string
	for what, h := range map[string]http.HandlerFunc{
		"no such account": func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, `{"message":"their-text"}`, http.StatusNotFound)
		},
		"the key of labels alone":      ok(documentOf(keyDID, methodOf(keyDID+"#atproto_label", "Multikey", multikeyA))),
		"the key of another document":  ok(documentOf(keyDID, methodOf(otherDID+"#atproto", "Multikey", multikeyA))),
		"a name with no mark":          ok(documentOf(keyDID, methodOf("atproto", "Multikey", multikeyA))),
		"another type":                 ok(documentOf(keyDID, methodOf("#atproto", "EcdsaSecp256k1VerificationKey2019", multikeyA))),
		"a good entry after a bad one": ok(documentOf(keyDID, methodOf("#atproto", "X", multikeyA), methodOf("#atproto", "Multikey", multikeyA))),
		"no type":                      ok(documentOf(keyDID, member{"id": "#atproto", "publicKeyMultibase": multikeyA})),
		"no key":                       ok(documentOf(keyDID, member{"id": "#atproto", "type": "Multikey"})),
		"a key of no form":             ok(documentOf(keyDID, methodOf("#atproto", "Multikey", "their-text"))),
		"a key that is a number":       ok(documentOf(keyDID, member{"id": "#atproto", "type": "Multikey", "publicKeyMultibase": 5})),
		"a long key":                   ok(documentOf(keyDID, methodOf("#atproto", "Multikey", "z"+strings.Repeat("a", 5000)))),
		"no entries":                   ok(documentOf(keyDID)),
		"no list":                      ok(`{"id":"` + keyDID + `"}`),
		"a list of no form":            ok(`{"id":"` + keyDID + `","verificationMethod":{"id":"#atproto"}}`),
	} {
		w := call(keyService(t, newAppView(t, h), nil), "SigningKey", keyIn)
		if w.Code != 404 || code(t, w) != service.NotFound || strings.Contains(w.Body.String(), "their-text") {
			t.Errorf("%s: %d %s", what, w.Code, w.Body)
			continue
		}
		if what == "no such account" {
			absent = w.Body.String()
			wantFacts(t, what, w, "upstream.status_code=404")
		} else {
			wantFacts(t, what, w, "upstream.status_code=200")
			if !strings.Contains(w.Body.String(), "signing key") {
				t.Errorf("%s: %s", what, w.Body)
			}
		}
	}
	if absent == "" || strings.Contains(absent, "signing key") {
		t.Errorf("an account that is not there: %s", absent)
	}
}

func TestSigningKeyTellsADirectoryThatDoesNotAnswerFromOneWithAnAnswerOfNoForm(t *testing.T) {
	good := documentOf(keyDID, methodOf(keyDID+"#atproto", "Multikey", multikeyA))
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("the service followed a redirect")
		io.WriteString(w, good)
	}))
	defer elsewhere.Close()
	text := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status); io.WriteString(w, body) }
	}
	for what, c := range map[string]struct {
		h     http.HandlerFunc
		code  string
		facts []string
	}{
		"410":                  {text(410, good), service.Unavailable, []string{"upstream.status_code=410", "error.type=upstream"}},
		"500":                  {text(500, good), service.Unavailable, []string{"upstream.status_code=500", "error.type=upstream"}},
		"201":                  {text(201, good), service.Unavailable, []string{"upstream.status_code=201", "error.type=upstream"}},
		"400":                  {text(400, `{"error":"their-text"}`), service.Unavailable, []string{"upstream.status_code=400", "error.type=upstream"}},
		"a redirect":           {func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, elsewhere.URL+r.URL.Path, 302) }, service.Unavailable, []string{"upstream.status_code=302", "error.type=upstream"}},
		"a redirect to itself": {func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/did:plc:x", 307) }, service.Unavailable, []string{"upstream.status_code=307", "error.type=upstream"}},
		"a big head": {func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Pad", strings.Repeat("a", 128<<10))
			io.WriteString(w, good)
		}, service.Unavailable, []string{"error.type=upstream"}},
		"no answer": {func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, service.Unavailable, []string{"error.type=upstream"}},
		"half an answer": {func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, good[:20])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}, service.Unavailable, []string{"upstream.status_code=200", "error.type=upstream"}},
		"a connection that ends": {func(w http.ResponseWriter, r *http.Request) { panic(http.ErrAbortHandler) }, service.Unavailable, []string{"error.type=upstream"}},

		"no JSON":                            {ok("their-text"), service.Internal, []string{"upstream.status_code=200"}},
		"null":                               {ok("null"), service.Internal, []string{"upstream.status_code=200"}},
		"a list":                             {ok("[" + good + "]"), service.Internal, []string{"upstream.status_code=200"}},
		"two documents":                      {ok(good + good), service.Internal, []string{"upstream.status_code=200"}},
		"the document of another account":    {ok(strings.Replace(good, `"id":"`+keyDID+`"`, `"id":"`+otherDID+`"`, 1)), service.Internal, []string{"upstream.status_code=200"}},
		"no id":                              {ok(strings.Replace(good, `"id":"`+keyDID+`"`, `"ID":"`+keyDID+`"`, 1)), service.Internal, []string{"upstream.status_code=200"}},
		"a big document":                     {ok(good[:len(good)-1] + `,"pad":"` + strings.Repeat("a", 64<<10) + `"}`), service.Internal, []string{"upstream.status_code=200"}},
		"a big document that is white space": {ok(good + strings.Repeat(" ", 64<<10+1-len(good))), service.Internal, []string{"upstream.status_code=200"}},
		"a big document that does not end": {func(w http.ResponseWriter, r *http.Request) {
			for r.Context().Err() == nil {
				if _, err := io.WriteString(w, strings.Repeat(" ", 4096)); err != nil {
					return
				}
			}
		}, service.Internal, []string{"upstream.status_code=200"}},
	} {
		h := keyService(t, newAppView(t, c.h), nil, func(c *Config) { c.directoryTimeout = 300 * time.Millisecond })
		start := time.Now()
		w := call(h, "SigningKey", keyIn)
		if got := code(t, w); got != c.code {
			t.Errorf("%s: %s %s, want %s", what, got, w.Body, c.code)
		}
		for _, bad := range []string{"their-text", "did:plc:", "127.0.0.1", "http"} {
			if strings.Contains(w.Body.String(), bad) {
				t.Errorf("%s: the error holds %q: %s", what, bad, w.Body)
			}
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%s took %v", what, d)
		}
		wantFacts(t, what, w, c.facts...)
	}
	// Nobody listens.
	h := keyService(t, nil, nil, func(c *Config) { c.DirectoryOrigin, _ = ParseOrigin("http://" + closedAddr(t)) })
	w := call(h, "SigningKey", keyIn)
	if code(t, w) != service.Unavailable {
		t.Errorf("a refused connection: %s", w.Body)
	}
	wantFacts(t, "a refused connection", w, "error.type=upstream")
}

func TestTheDirectoryIsAFixedHostWithNoProxy(t *testing.T) {
	if DefaultDirectoryOrigin != "https://plc.directory" {
		t.Errorf("the directory is %q", DefaultDirectoryOrigin)
	}
	c := newDirectoryClient(0)
	if c.Timeout != 10*time.Second {
		t.Errorf("the bound of a request is %v", c.Timeout)
	}
	if c.Transport.(*http.Transport).Proxy != nil {
		t.Error("the client takes a proxy from the environment")
	}
}

// The directory is a server of its own, so its wait holds no call to the
// AppView, and the other way round.
func TestTheDirectoryHasAWaitOfItsOwn(t *testing.T) {
	slow := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	}
	clock, log := newClock(), &lockedBuffer{}
	d, a := newAppView(t, slow), newAppView(t, ok(`{}`))
	h := keyService(t, d, a, func(c *Config) { c.Clock, c.Log = clock.Now, slog.New(slog.NewTextHandler(log, nil)) })
	for i, want := range [][]string{{"upstream.status_code=429", "error.type=upstream"}, {"error.type=upstream"}} {
		w := call(h, "SigningKey", keyIn)
		if code(t, w) != service.Unavailable || !strings.Contains(w.Body.String(), "30 seconds") {
			t.Errorf("call %d: %s", i, w.Body)
		}
		wantFacts(t, "a wait", w, want...)
	}
	if n := len(d.calls()); n != 1 {
		t.Errorf("%d requests to the directory in a wait, want 1", n)
	}
	if w := call(h, "Profile", `{"actor":"bsky.app"}`); w.Code != 200 {
		t.Errorf("the wait of the directory holds the AppView: %s", w.Body)
	}
	if strings.Count(log.String(), "seconds=30") != 1 || strings.Contains(log.String(), "did:") {
		t.Errorf("the log: %s", log)
	}
	clock.add(31 * time.Second)
	call(h, "SigningKey", keyIn)
	if n := len(d.calls()); n != 2 {
		t.Errorf("%d requests after the wait, want 2", n)
	}

	d, a = newAppView(t, ok(documentOf(keyDID, methodOf("#atproto", "Multikey", multikeyA)))), newAppView(t, slow)
	h = keyService(t, d, a)
	call(h, "Profile", `{"actor":"bsky.app"}`)
	if w := call(h, "SigningKey", keyIn); w.Code != 200 {
		t.Errorf("the wait of the AppView holds the directory: %s", w.Body)
	}
}

func TestDelvetownHasNoSigningKey(t *testing.T) {
	h := delveReader(t, "http://127.0.0.1:1")
	if w := call(h, "SigningKey", keyIn); w.Code != 404 {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	d := servicetest.Check(t, h, "bsky.test")
	if strings.Contains(d.Description, "SigningKey") || slices.ContainsFunc(d.Endpoints, func(e servicetest.Endpoint) bool { return e.Name == "SigningKey" }) {
		t.Errorf("the description names SigningKey: %s", d.Description)
	}
}

// FuzzNoDocumentPanics gives the reader of a document odd input.
func FuzzNoDocumentPanics(f *testing.F) {
	f.Add([]byte(documentOf(keyDID, methodOf("#atproto", "Multikey", multikeyA))))
	f.Add([]byte(`null`))
	f.Add([]byte(`{"id":"` + keyDID + `","verificationMethod":[null,[],{"id":3}]}`))
	f.Fuzz(func(t *testing.T, doc []byte) {
		key, err := signingKeyOf(doc, keyDID)
		if (err == nil) != signingKeyForm.MatchString(key) {
			t.Fatalf("the key %q with the error %v", key, err)
		}
	})
}
