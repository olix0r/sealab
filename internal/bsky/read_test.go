package bsky

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// protocolForm is the form of a reference of a protocol: an owner, which is a
// domain name, one or more parts of a name, and a version. The Linker passes
// on the protocol of a description only in this form.
var protocolForm = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+(/[a-z][a-z0-9-]*)+/v[0-9]+$`)

// appview is a stand-in for the AppView: it records each request and answers
// as its function says.
type appview struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []*http.Request
}

func newAppView(t *testing.T, h http.HandlerFunc) *appview {
	t.Helper()
	a := &appview{}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.reqs = append(a.reqs, r)
		a.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(a.srv.Close)
	return a
}

func (a *appview) calls() []*http.Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.reqs
}

// closedAddr returns an address of this host that refuses each connection. The
// test holds the port and does not listen on it. The port of a server that the
// test closed is free, and a server of another test process can take it.
func closedAddr(t *testing.T) string {
	t.Helper()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Close(fd) })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatal(err)
	}
	a, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("127.0.0.1:%d", a.(*syscall.SockaddrInet4).Port)
}

func handlerFor(t *testing.T, origin string) http.Handler {
	t.Helper()
	u, err := ParseOrigin(origin)
	if err != nil {
		t.Fatal(err)
	}
	return service.Handler(New(Config{Name: "bsky.test", Origin: u, ImageOrigin: u}))
}

func ok(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(body))
	}
}

func call(h http.Handler, endpoint, body string) *httptest.ResponseRecorder {
	return servicetest.Serve(h, "/", "POST", "/bsky.test/"+endpoint, body)
}

func code(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var e service.Error
	if err := service.Decode(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("answer %d %q is no error: %v", w.Code, w.Body.String(), err)
	}
	return e.Code
}

func TestTheDescriptionIsComplete(t *testing.T) {
	d := servicetest.Check(t, handlerFor(t, "http://127.0.0.1:1"), "bsky.test")
	if d.Protocol != ReadProtocol || !protocolForm.MatchString(d.Protocol) {
		t.Errorf("the protocol is %q, want %q", d.Protocol, ReadProtocol)
	}
	var names []string
	for _, e := range d.Endpoints {
		names = append(names, e.Name)
	}
	if strings.Join(names, " ") != "Thread Profile Follows Followers AuthorFeed Feed Posts Image Search Profiles Changes SigningKey Caller FollowRecords" {
		t.Errorf("the endpoints are %v", names)
	}
	for _, k := range d.Endpoints[len(d.Endpoints)-3 : len(d.Endpoints)-1] {
		if len(k.Examples) != 1 {
			t.Errorf("%s has %d examples", k.Name, len(k.Examples))
		}
	}
}

func TestEachEndpointSendsItsPathAndItsParameters(t *testing.T) {
	a := newAppView(t, ok(`{}`))
	h := handlerFor(t, a.srv.URL)
	for _, c := range []struct{ endpoint, body, path, query string }{
		{"Thread", `{"uri":"at://did:plc:x/app.bsky.feed.post/3k","parentHeight":2}`, "/xrpc/app.bsky.feed.getPostThread", "depth=0&parentHeight=2&uri=at%3A%2F%2Fdid%3Aplc%3Ax%2Fapp.bsky.feed.post%2F3k"},
		{"Thread", `{"uri":"at://x","depth":6}`, "/xrpc/app.bsky.feed.getPostThread", "depth=6&parentHeight=8&uri=at%3A%2F%2Fx"},
		{"Feed", `{"feed":"at://did:plc:x/app.bsky.feed.generator/town","limit":5,"cursor":"c 1"}`, "/xrpc/app.bsky.feed.getFeed", "cursor=c+1&feed=at%3A%2F%2Fdid%3Aplc%3Ax%2Fapp.bsky.feed.generator%2Ftown&limit=5"},
		{"Feed", `{"feed":"at://x"}`, "/xrpc/app.bsky.feed.getFeed", "feed=at%3A%2F%2Fx"},
		{"Profile", `{"actor":"bsky.app"}`, "/xrpc/app.bsky.actor.getProfile", "actor=bsky.app"},
		{"Follows", `{"actor":"bsky.app","limit":5,"cursor":"c 1"}`, "/xrpc/app.bsky.graph.getFollows", "actor=bsky.app&cursor=c+1&limit=5"},
		{"Followers", `{"actor":"bsky.app","limit":5,"cursor":"c 1"}`, "/xrpc/app.bsky.graph.getFollowers", "actor=bsky.app&cursor=c+1&limit=5"},
		{"Follows", `{"actor":"bsky.app"}`, "/xrpc/app.bsky.graph.getFollows", "actor=bsky.app"},
		{"AuthorFeed", `{"actor":"bsky.app","limit":5,"cursor":"c 1","filter":"posts_no_replies"}`, "/xrpc/app.bsky.feed.getAuthorFeed", "actor=bsky.app&cursor=c+1&filter=posts_no_replies&limit=5"},
		{"AuthorFeed", `{"actor":"bsky.app"}`, "/xrpc/app.bsky.feed.getAuthorFeed", "actor=bsky.app"},
	} {
		n := len(a.calls())
		if w := call(h, c.endpoint, c.body); w.Code != 200 {
			t.Fatalf("%s %s: %d %s", c.endpoint, c.body, w.Code, w.Body.String())
		}
		r := a.calls()[n]
		if r.Method != "GET" || r.URL.Path != c.path || r.URL.RawQuery != c.query {
			t.Errorf("%s %s: sent %s %s?%s, want GET %s?%s", c.endpoint, c.body, r.Method, r.URL.Path, r.URL.RawQuery, c.path, c.query)
		}
	}
}

func TestThreadSendsParentHeight8WhenAbsent(t *testing.T) {
	a := newAppView(t, ok(`{}`))
	if w := call(handlerFor(t, a.srv.URL), "Thread", `{"uri":"at://x"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	q, _ := url.ParseQuery(a.calls()[0].URL.RawQuery)
	if q.Get("parentHeight") != "8" || q.Get("depth") != "0" {
		t.Errorf("the query is %v", q)
	}
}

func TestParentHeightZeroIsAValue(t *testing.T) {
	a := newAppView(t, ok(`{}`))
	call(handlerFor(t, a.srv.URL), "Thread", `{"uri":"at://x","parentHeight":0}`)
	if q, _ := url.ParseQuery(a.calls()[0].URL.RawQuery); q.Get("parentHeight") != "0" {
		t.Errorf("the query is %v", q)
	}
}

func TestAValueOutOfItsRangeMakesNoCall(t *testing.T) {
	a := newAppView(t, ok(`{}`))
	h := handlerFor(t, a.srv.URL)
	for _, c := range []struct{ endpoint, body string }{
		{"Thread", `{"uri":"at://x","parentHeight":33}`},
		{"Thread", `{"uri":"at://x","parentHeight":-1}`},
		{"Thread", `{"uri":"at://x","depth":-1}`},
		{"Thread", `{"uri":"at://x","depth":33}`},
		{"Feed", `{"feed":"at://x","limit":0}`},
		{"Feed", `{"feed":"at://x","limit":101}`},
		{"Feed", `{}`},
		{"Follows", `{"actor":"a","limit":0}`},
		{"Followers", `{"actor":"a","limit":101}`},
		{"Follows", `{"actor":"a","limit":101}`},
		{"AuthorFeed", `{"actor":"a","limit":0}`},
		{"AuthorFeed", `{"actor":"a","limit":101}`},
		{"AuthorFeed", `{"actor":"a","filter":"everything"}`},
		{"AuthorFeed", `{"actor":"a","filter":"POSTS_WITH_MEDIA"}`},
		{"AuthorFeed", `{}`},
	} {
		w := call(h, c.endpoint, c.body)
		if w.Code != 400 || code(t, w) != service.InvalidArgument {
			t.Errorf("%s %s: %d %s", c.endpoint, c.body, w.Code, w.Body.String())
		}
	}
	if n := len(a.calls()); n != 0 {
		t.Errorf("the AppView got %d calls", n)
	}
}

func TestAuthorFeedAcceptsEachFilterAndTheLimitBounds(t *testing.T) {
	a := newAppView(t, ok(`{"feed":[],"cursor":"next"}`))
	h := handlerFor(t, a.srv.URL)
	for i, f := range []string{"posts_with_replies", "posts_no_replies", "posts_with_media", "posts_and_author_threads", "posts_with_video"} {
		w := call(h, "AuthorFeed", `{"actor":"a","filter":"`+f+`"}`)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"feed":[],"cursor":"next"}` {
			t.Fatalf("filter %s: %d %s", f, w.Code, w.Body.String())
		}
		if q, _ := url.ParseQuery(a.calls()[i].URL.RawQuery); q.Get("filter") != f {
			t.Errorf("filter %s: the query is %v", f, q)
		}
	}
	for _, l := range []string{"1", "100"} {
		if w := call(h, "AuthorFeed", `{"actor":"a","limit":`+l+`}`); w.Code != 200 {
			t.Errorf("limit %s: %d %s", l, w.Code, w.Body.String())
		}
	}
}

func TestAuthorFeedPassesOnAnErrorOfTheAppView(t *testing.T) {
	a := newAppView(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":"InvalidRequest","message":"Profile not found"}`))
	})
	if w := call(handlerFor(t, a.srv.URL), "AuthorFeed", `{"actor":"x"}`); w.Code != 404 || code(t, w) != service.NotFound || !strings.Contains(w.Body.String(), "Profile not found") {
		t.Errorf("400: %d %s", w.Code, w.Body.String())
	}
	b := newAppView(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	if w := call(handlerFor(t, b.srv.URL), "AuthorFeed", `{"actor":"x"}`); w.Code != 503 || code(t, w) != service.Unavailable {
		t.Errorf("500: %d %s", w.Code, w.Body.String())
	}
}

func TestAnAnswerOf200PassesThrough(t *testing.T) {
	a := newAppView(t, ok("{\n \"did\": \"did:plc:x\", \"n\": [1, 2.50, null], \"s\": \"é\"}"))
	w := call(handlerFor(t, a.srv.URL), "Profile", `{"actor":"x"}`)
	want := `{"did":"did:plc:x","n":[1,2.50,null],"s":"é"}`
	if w.Code != 200 || strings.TrimSpace(w.Body.String()) != want {
		t.Errorf("%d %q, want %q", w.Code, w.Body.String(), want)
	}
}

func TestStatus400IsNotFoundAndQuotesTheAppView(t *testing.T) {
	a := newAppView(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":"InvalidRequest","message":"Profile not found"}`))
	})
	w := call(handlerFor(t, a.srv.URL), "Profile", `{"actor":"x"}`)
	if w.Code != 404 || code(t, w) != service.NotFound || !strings.Contains(w.Body.String(), "InvalidRequest") || !strings.Contains(w.Body.String(), "Profile not found") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
	b := newAppView(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(400); w.Write([]byte("<html>")) })
	if w := call(handlerFor(t, b.srv.URL), "Profile", `{"actor":"x"}`); code(t, w) != service.NotFound {
		t.Errorf("a 400 without a body: %d %s", w.Code, w.Body.String())
	}
}

func TestOtherFailuresAreUnavailable(t *testing.T) {
	a := newAppView(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) })
	r := newAppView(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) })
	for name, origin := range map[string]string{"500": a.srv.URL, "redirect": r.srv.URL, "closed": "http://" + closedAddr(t)} {
		w := call(handlerFor(t, origin), "Profile", `{"actor":"x"}`)
		if w.Code != 503 || code(t, w) != service.Unavailable {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if n := len(r.calls()); n != 1 {
		t.Errorf("the redirect was followed: %d calls", n)
	}
}

func TestABadAnswerOf200IsInternal(t *testing.T) {
	big := `{"x":"` + strings.Repeat("a", maxAnswer) + `"}`
	for name, body := range map[string]string{
		"large":    big,
		"array":    `[]`,
		"text":     `hello`,
		"empty":    ``,
		"two":      `{} {}`,
		"trailing": `{} x`,
		"cut":      `{"a":`,
	} {
		a := newAppView(t, ok(body))
		w := call(handlerFor(t, a.srv.URL), "Profile", `{"actor":"x"}`)
		if w.Code != 500 || code(t, w) != service.Internal {
			t.Errorf("%s: %d %.200s", name, w.Code, w.Body.String())
		}
	}
}

func TestAnAnswerOfExactly1MiBPasses(t *testing.T) {
	pad := maxAnswer - len(`{"x":""}`)
	a := newAppView(t, ok(`{"x":"`+strings.Repeat("a", pad)+`"}`))
	if w := call(handlerFor(t, a.srv.URL), "Profile", `{"actor":"x"}`); w.Code != 200 {
		t.Errorf("%d %.200s", w.Code, w.Body.String())
	}
}

func TestParseOriginTakesASchemeAndAHostOnly(t *testing.T) {
	for _, s := range []string{DefaultOrigin, "http://127.0.0.1:8080"} {
		if _, err := ParseOrigin(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{"", "ftp://h", "https://h/path", "https://h/", "https://h?q=1", "https://u@h", "https://h#f", "h", "https://"} {
		if _, err := ParseOrigin(s); err == nil {
			t.Errorf("%q passes", s)
		}
	}
}

const (
	testDID = "did:plc:abcdefghijklmnopqrstuvwx"
	testCID = "bafkreiabcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrstu"
)

func imageBody(did, cid string) string {
	b, _ := json.Marshal(map[string]string{"did": did, "cid": cid})
	return string(b)
}

func jpeg(data []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(data)
	}
}

func TestImageSendsOneGETOfThePathAndAnswersTheBytes(t *testing.T) {
	data := []byte("\xff\xd8\xff\xe0 not really a jpeg")
	a := newAppView(t, jpeg(data))
	w := call(handlerFor(t, a.srv.URL), "Image", imageBody(testDID, testCID))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if len(a.calls()) != 1 {
		t.Fatalf("%d calls", len(a.calls()))
	}
	r := a.calls()[0]
	if want := "/img/feed_thumbnail/plain/" + testDID + "/" + testCID + "@jpeg"; r.Method != "GET" || r.URL.Path != want || r.URL.RawQuery != "" {
		t.Errorf("sent %s %s?%s, want GET %s", r.Method, r.URL.Path, r.URL.RawQuery, want)
	}
	var out struct{ Mime, Data string }
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	got, err := base64.StdEncoding.DecodeString(out.Data)
	if err != nil || out.Mime != "image/jpeg" || !bytes.Equal(got, data) {
		t.Errorf("mime %q, data %q, err %v", out.Mime, got, err)
	}
}

func TestImageWithABadMemberMakesNoCall(t *testing.T) {
	a := newAppView(t, jpeg([]byte("x")))
	h := handlerFor(t, a.srv.URL)
	for name, c := range map[string][2]string{
		"short did":   {"did:plc:abc", testCID},
		"upper did":   {"did:plc:ABCDEFGHIJKLMNOPQRSTUVWX", testCID},
		"did key":     {"did:key:abcdefghijklmnopqrstuvwx", testCID},
		"did slash":   {testDID + "/x", testCID},
		"did dots":    {"..", testCID},
		"did suffix":  {testDID + "\n", testCID},
		"short cid":   {testDID, "bafkrei"},
		"upper cid":   {testDID, "bAFKREIABCDEFGH"},
		"cid slash":   {testDID, "bafkrei/abcdefgh"},
		"cid dots":    {testDID, ".."},
		"cid prefix":  {testDID, "Qmabcdefghijklmnop"},
		"cid 257":     {testDID, "b" + strings.Repeat("a", 256)},
		"cid suffix":  {testDID, testCID + "\n"},
		"empty":       {"", ""},
		"cid digit 1": {testDID, "bafkrei1abcdefgh"},
	} {
		w := call(h, "Image", imageBody(c[0], c[1]))
		if w.Code != 400 || code(t, w) != service.InvalidArgument {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
		member := "did"
		if strings.Contains(name, "cid") {
			member = "cid"
		}
		if name != "empty" && !strings.Contains(w.Body.String(), member) {
			t.Errorf("%s: the message does not name %s: %s", name, member, w.Body.String())
		}
	}
	if n := len(a.calls()); n != 0 {
		t.Errorf("the host got %d calls", n)
	}
}

func TestImageAcceptsTheBounds(t *testing.T) {
	a := newAppView(t, jpeg([]byte("x")))
	h := handlerFor(t, a.srv.URL)
	for _, c := range [][2]string{
		{"did:web:example.com", "b" + strings.Repeat("a", 7)},
		{testDID, "b" + strings.Repeat("a", 255)},
	} {
		if w := call(h, "Image", imageBody(c[0], c[1])); w.Code != 200 {
			t.Errorf("%v: %d %s", c, w.Code, w.Body.String())
		}
	}
}

func TestImageFailures(t *testing.T) {
	status := func(n int) http.HandlerFunc { return func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(n) } }
	redirect := newAppView(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) })
	html := newAppView(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<html>"))
	})
	none := newAppView(t, func(w http.ResponseWriter, r *http.Request) { w.Header()["Content-Type"] = nil; w.Write([]byte("x")) })
	for name, c := range map[string]struct {
		origin string
		code   string
	}{
		"404":      {newAppView(t, status(404)).srv.URL, service.NotFound},
		"400":      {newAppView(t, status(400)).srv.URL, service.Unavailable},
		"500":      {newAppView(t, status(500)).srv.URL, service.Unavailable},
		"redirect": {redirect.srv.URL, service.Unavailable},
		"closed":   {"http://" + closedAddr(t), service.Unavailable},
		"html":     {html.srv.URL, service.Internal},
		"no type":  {none.srv.URL, service.Internal},
	} {
		if w := call(handlerFor(t, c.origin), "Image", imageBody(testDID, testCID)); code(t, w) != c.code {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	if n := len(redirect.calls()); n != 1 {
		t.Errorf("the redirect was followed: %d calls", n)
	}
}

func TestImageAnswerOfExactlyMaxAnswerPasses(t *testing.T) {
	// The mime pads the answer to the exact size.
	const frame = `{"mime":"","data":""}`
	n := (maxAnswer - len(frame) - len("image/")) / 4 * 3
	data := bytes.Repeat([]byte{0xAB}, n)
	enc := base64.StdEncoding.EncodedLen(n)
	pad := maxAnswer - len(frame) - len("image/") - enc
	for extra, want := range map[int]int{0: 200, 1: 500} {
		mime := "image/" + strings.Repeat("x", pad+extra)
		a := newAppView(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", mime)
			w.Write(data)
		})
		w := call(handlerFor(t, a.srv.URL), "Image", imageBody(testDID, testCID))
		if w.Code != want {
			t.Fatalf("extra %d: %d %.200s", extra, w.Code, w.Body.String())
		}
		if want != 200 {
			if code(t, w) != service.Internal {
				t.Errorf("extra %d: %.200s", extra, w.Body.String())
			}
			continue
		}
		if size := w.Body.Len() - 1; size != maxAnswer {
			t.Errorf("the answer has %d bytes, want %d", size, maxAnswer)
		}
		var out struct{ Mime, Data string }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if got, err := base64.StdEncoding.DecodeString(out.Data); err != nil || !bytes.Equal(got, data) {
			t.Errorf("the data does not decode to the image: %v", err)
		}
	}
}

func TestImageBodyAboveTheBoundIsInternal(t *testing.T) {
	a := newAppView(t, jpeg(bytes.Repeat([]byte{1}, maxAnswer/4*3+5)))
	if w := call(handlerFor(t, a.srv.URL), "Image", imageBody(testDID, testCID)); code(t, w) != service.Internal {
		t.Errorf("%d %.200s", w.Code, w.Body.String())
	}
}

func TestImageDropsTheParametersOfTheMediaType(t *testing.T) {
	a := newAppView(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "Image/JPEG; charset=x")
		w.Write([]byte("x"))
	})
	w := call(handlerFor(t, a.srv.URL), "Image", imageBody(testDID, testCID))
	if !strings.Contains(w.Body.String(), `"mime":"image/jpeg"`) {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}
