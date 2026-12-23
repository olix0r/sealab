package bsky

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// The stand-in for an account's server has the certificate of httptest, which
// is for example.com and for *.example.com from no name of a real server.
const (
	pdsHost = "example.com"
	webDID  = "did:web:example.com"
	revA    = "3kaaaaaaaaaa2"
	revB    = "3kbbbbbbbbbb2"
)

// The encoder of the few forms that a repository needs.

func cborHead(major byte, n int) []byte {
	switch {
	case n < 24:
		return []byte{major<<5 | byte(n)}
	case n < 256:
		return []byte{major<<5 | 24, byte(n)}
	}
	return append([]byte{major<<5 | 25}, byte(n>>8), byte(n))
}

// enc encodes v. A map is a []any of keys and values, under the type pairs, so
// that a test sets the order.
type pairs []any

func enc(v any) []byte {
	switch v := v.(type) {
	case nil:
		return []byte{0xf6}
	case int:
		return cborHead(0, v)
	case string:
		return append(cborHead(3, len(v)), v...)
	case []byte:
		return append(cborHead(2, len(v)), v...)
	case link:
		return append([]byte{0xd8, 42}, enc(append([]byte{0}, v...))...)
	case []any:
		out := cborHead(4, len(v))
		for _, e := range v {
			out = append(out, enc(e)...)
		}
		return out
	case pairs:
		out := cborHead(5, len(v)/2)
		for _, e := range v {
			out = append(out, enc(e)...)
		}
		return out
	}
	panic(fmt.Sprintf("%T", v))
}

func cidOf(data []byte) link {
	sum := sha256.Sum256(data)
	return link(cidHead + string(sum[:]))
}

// testRepo holds the blocks of a repository, in the order that they came.
type testRepo struct {
	blocks map[link][]byte
	order  []link
}

func (r *testRepo) put(v any) link {
	data := enc(v)
	c := cidOf(data)
	if r.blocks == nil {
		r.blocks = map[link][]byte{}
	}
	if r.blocks[c] == nil {
		r.blocks[c] = data
		r.order = append(r.order, c)
	}
	return c
}

// tree puts the nodes of a tree with fan keys in a node, and returns the top.
// It is no tree of atproto, whose levels come from a hash of each key, but it
// has the form of one.
func (r *testRepo) tree(keys []string, recs map[string]link, fan int) link {
	if len(keys) == 0 {
		return r.put(pairs{"e", []any{}, "l", nil})
	}
	step := max(1, (len(keys)+fan)/(fan+1))
	below := func(ks []string) any {
		if len(ks) == 0 {
			return nil
		}
		return r.tree(ks, recs, fan)
	}
	if len(keys) <= fan {
		step = 0
	}
	at := step
	before := below(keys[:at])
	entries, last := []any{}, ""
	for at < len(keys) {
		k := keys[at]
		end := min(at+1+step, len(keys))
		p := 0
		for p < len(k) && p < len(last) && k[p] == last[p] {
			p++
		}
		entries = append(entries, pairs{"k", []byte(k[p:]), "p", p, "t", below(keys[at+1 : end]), "v", recs[k]})
		last, at = k, end
	}
	return r.put(pairs{"e", entries, "l", before})
}

// commit puts a whole repository of an account and returns its commit and the
// top of its tree. keys maps each key to the account that it follows or
// blocks, or, for a key of another collection, to a text.
func (r *testRepo) commit(did, rev string, keys map[string]string) (commit, root link) {
	recs, names := map[string]link{}, []string{}
	for k := range keys {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		if strings.HasPrefix(k, followStart) {
			recs[k] = r.put(pairs{"$type", followCollection, "subject", keys[k], "createdAt", "2026-01-01T00:00:00Z"})
		} else if strings.HasPrefix(k, blockStart) {
			recs[k] = r.put(pairs{"$type", blockCollection, "subject", keys[k], "createdAt", "2026-01-01T00:00:00Z"})
		} else {
			recs[k] = r.put(pairs{"$type", "app.bsky.feed.post", "text", keys[k] + " of " + k})
		}
	}
	root = r.tree(names, recs, 3)
	return r.put(pairs{"did", did, "rev", rev, "sig", []byte("not checked"), "data", root, "prev", nil, "version", 3}), root
}

func varint(n int) []byte { return binary.AppendUvarint(nil, uint64(n)) }

// car writes the file of the blocks that keep admits.
func (r *testRepo) car(root link, keep func(link) bool) []byte {
	head := enc(pairs{"roots", []any{root}, "version", 1})
	out := append(varint(len(head)), head...)
	for _, c := range r.order {
		if keep == nil || keep(c) {
			out = append(out, varint(len(c)+len(r.blocks[c]))...)
			out = append(append(out, c...), r.blocks[c]...)
		}
	}
	return out
}

func accountDoc(did, endpoint string) string {
	b, _ := json.Marshal(member{"id": did, "service": []any{member{"id": "#other", "type": "X", "serviceEndpoint": "https://other.example"}, member{"id": "#atproto_pds", "type": "AtprotoPersonalDataServer", "serviceEndpoint": endpoint}}})
	return string(b)
}

// server is the stand-in for the server of an account.
func server(t *testing.T, h http.HandlerFunc) (*appview, *http.Client) {
	t.Helper()
	a := &appview{}
	a.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.reqs = append(a.reqs, r)
		a.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(a.srv.Close)
	c := a.srv.Client()
	tr := c.Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, a.srv.Listener.Addr().String())
	}
	return a, &http.Client{Transport: tr, CheckRedirect: newHostClient().CheckRedirect, Timeout: 10 * time.Second}
}

// recordsService serves the read service with an account whose server answers
// as h says.
func recordsService(t *testing.T, h http.HandlerFunc, mod ...func(*Config)) (http.Handler, *appview) {
	t.Helper()
	pds, client := server(t, h)
	d := newAppView(t, ok(accountDoc(keyDID, "https://"+pdsHost)))
	return keyService(t, d, nil, append([]func(*Config){func(c *Config) { c.hosts = client }}, mod...)...), pds
}

func sendsFile(b []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { w.Write(b) }
}

type recordsAnswer struct {
	nodes map[string]followNode
	end   followsEnd
}

func recordsOf(t *testing.T, w *httptest.ResponseRecorder) recordsAnswer {
	t.Helper()
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("%d %v %s", w.Code, w.Header(), w.Body)
	}
	a := recordsAnswer{nodes: map[string]followNode{}}
	lines := strings.Split(strings.TrimSuffix(w.Body.String(), "\n"), "\n")
	for i, l := range lines {
		var v struct {
			followNode
			End *followsEnd `json:"end"`
		}
		if err := json.Unmarshal([]byte(l), &v); err != nil || (v.End != nil) != (i == len(lines)-1) {
			t.Fatalf("line %d is %s", i, l)
		}
		if v.End != nil {
			a.end = *v.End
		} else {
			a.nodes[v.Node] = v.followNode
		}
	}
	return a
}

// follows walks the tree as a caller does: nodes and dids are what it kept
// from the answers before, by CID, and it adds those of a. It is not for an
// answer whose rule is to call again.
func (a recordsAnswer) follows(t *testing.T, nodes map[string]followNode, dids map[string]string) map[string]string {
	t.Helper()
	for k, n := range a.nodes {
		nodes[k] = n
		for _, e := range n.Entries {
			if e.DID != nil {
				dids[e.Record] = *e.DID
			}
		}
	}
	out := map[string]string{}
	var walk func(string)
	walk = func(at string) {
		n, ok := nodes[at]
		if !ok {
			t.Fatalf("the caller lacks the node %s", at)
		}
		for _, e := range n.Entries {
			switch {
			case e.Node != "":
				walk(e.Node)
			default:
				did, ok := dids[e.Record]
				if !ok {
					t.Fatalf("the caller lacks the record of %s", e.Key)
				}
				out[followStart+e.Key] = did
			}
		}
	}
	walk(a.end.Root)
	return out
}

func followKey(n int) string { return fmt.Sprintf("%s3k%011d", followStart, n) }
func someDID(n int) string {
	return "did:plc:" + strings.Map(func(r rune) rune { return 'a' + r - '0' }, fmt.Sprintf("%024d", n))
}

// account gives the records of an account: follows, with records of other
// collections before and after them.
func account(follows int) map[string]string {
	keys := map[string]string{}
	for i := range follows {
		keys[followKey(i)] = someDID(i)
	}
	for i := range 40 {
		keys[fmt.Sprintf("app.bsky.feed.post/3k%011d", i)] = "a post"
		keys[fmt.Sprintf("app.bsky.graph.verification/3k%011d", i)] = "a post"
		keys[fmt.Sprintf("app.bsky.graph.block/3k%011d", i)] = "app.bsky.graph.follow"
	}
	return keys
}

func onlyFollows(keys map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range keys {
		if strings.HasPrefix(k, followStart) {
			out[k] = v
		}
	}
	return out
}

func same(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || v != w {
			return false
		}
	}
	return true
}

func TestFollowRecordsGivesEachFollowAndNoOtherRecord(t *testing.T) {
	for _, n := range []int{0, 1, 3, 200} {
		var r testRepo
		commit, root := r.commit(keyDID, revA, account(n))
		h, pds := recordsService(t, sendsFile(r.car(commit, nil)))
		w := call(h, "FollowRecords", keyIn)
		a := recordsOf(t, w)
		if got := a.follows(t, map[string]followNode{}, map[string]string{}); !same(got, onlyFollows(account(n))) {
			t.Errorf("%d follows: the answer gives %d", n, len(got))
		}
		if a.end != (followsEnd{commit.name(), revA, root.name()}) {
			t.Errorf("%d follows: the end is %+v", n, a.end)
		}
		for _, other := range []string{"a post", "feed.post", "graph.block", "not checked"} {
			if strings.Contains(w.Body.String(), other) {
				t.Errorf("%d follows: the answer holds %q", n, other)
			}
		}
		// The walk leaves out the parts of the tree that hold no follow.
		if n == 1 && len(a.nodes) > 5 {
			t.Errorf("the answer for 1 follow has %d nodes of %d records", len(a.nodes), 121)
		}
		wantFacts(t, "FollowRecords", w, "upstream.status_code=200")
		reqs := pds.calls()
		if len(reqs) != 1 || reqs[0].Host != pdsHost || reqs[0].URL.Path != "/xrpc/com.atproto.sync.getRepo" || reqs[0].URL.RawQuery != "did=did%3Aplc%3Aaaaaaaaaaaaaaaaaaaaaaaaa" {
			t.Errorf("the requests are %v", reqs)
		}
	}
}

// The server sends the blocks that are new since the rev alone. A caller that
// kept the nodes gets the follows of now, with no follow that went away.
func TestFollowRecordsWithSinceGivesACallerTheFollowsOfNow(t *testing.T) {
	var r testRepo
	before := account(120)
	first, _ := r.commit(keyDID, revA, before)
	old := map[link]bool{}
	for c := range r.blocks {
		old[c] = true
	}
	for what, change := range map[string]func(map[string]string){
		"one gone":                    func(k map[string]string) { delete(k, followKey(57)) },
		"one new":                     func(k map[string]string) { k[followKey(500)] = someDID(500) },
		"the record of another key":   func(k map[string]string) { k[followKey(3)] = someDID(7) },
		"another account under a key": func(k map[string]string) { k[followKey(3)] = someDID(999) },
		"many of both": func(k map[string]string) {
			for i := range 30 {
				delete(k, followKey(i*4))
				k[followKey(200+i)] = someDID(200 + i)
			}
		},
		"each one gone":  func(k map[string]string) { clear(k); k["app.bsky.feed.post/3kaaaaaaaaaa2"] = "a post" },
		"a post alone":   func(k map[string]string) { k["app.bsky.feed.post/3kzzzzzzzzzz2"] = "a post" },
		"follow of then": func(k map[string]string) { delete(k, followKey(1)); k[followKey(1)] = someDID(1) },
	} {
		now := account(120)
		change(now)
		n := testRepo{blocks: map[link][]byte{}}
		for c, b := range r.blocks {
			n.blocks[c] = b
		}
		second, _ := n.commit(keyDID, revB, now)
		file := n.car(second, func(c link) bool { return !old[c] })
		h, pds := recordsService(t, func(w http.ResponseWriter, q *http.Request) {
			if q.URL.Query().Get("since") == revA {
				w.Write(file)
				return
			}
			w.Write(r.car(first, nil))
		})
		nodes, dids := map[string]followNode{}, map[string]string{}
		a := recordsOf(t, call(h, "FollowRecords", keyIn))
		a.follows(t, nodes, dids)
		b := recordsOf(t, call(h, "FollowRecords", `{"did":"`+keyDID+`","since":"`+a.end.Rev+`"}`))
		if got := b.follows(t, nodes, dids); !same(got, onlyFollows(now)) {
			t.Errorf("%s: the caller has %d follows, want %d", what, len(got), len(onlyFollows(now)))
		}
		if b.end.Rev != revB || len(pds.calls()) != 2 {
			t.Errorf("%s: the end is %+v after %d requests", what, b.end, len(pds.calls()))
		}
	}
}

func TestFollowRecordsWithNothingNewGivesTheCommitAlone(t *testing.T) {
	var r testRepo
	commit, _ := r.commit(keyDID, revA, account(5))
	file := r.car(commit, func(link) bool { return false })
	h, _ := recordsService(t, sendsFile(file))
	a := recordsOf(t, call(h, "FollowRecords", `{"did":"`+keyDID+`","since":"`+revA+`"}`))
	if len(a.nodes) != 0 || a.end != (followsEnd{Commit: commit.name()}) {
		t.Errorf("the answer is %+v", a)
	}
	// A server may send no byte at all for it.
	empty, _ := recordsService(t, sendsFile(nil))
	w := call(empty, "FollowRecords", `{"did":"`+keyDID+`","since":"`+revA+`"}`)
	if w.Code != 200 || w.Body.String() != `{"end":{}}`+"\n" {
		t.Errorf("no byte: %d %s", w.Code, w.Body)
	}
	// With no since, the same file is a repository that lacks each node.
	if w := call(h, "FollowRecords", keyIn); w.Code != 500 || code(t, w) != service.Internal {
		t.Errorf("no since: %d %s", w.Code, w.Body)
	}
}

func TestFollowRecordsReadsADidWebAtItsHost(t *testing.T) {
	var r testRepo
	commit, _ := r.commit(webDID, revA, account(3))
	h, pds := recordsService(t, func(w http.ResponseWriter, q *http.Request) {
		if q.URL.Path == "/.well-known/did.json" {
			w.Write([]byte(accountDoc(webDID, "https://"+pdsHost+"/")))
			return
		}
		w.Write(r.car(commit, nil))
	})
	a := recordsOf(t, call(h, "FollowRecords", `{"did":"`+webDID+`"}`))
	if got := a.follows(t, map[string]followNode{}, map[string]string{}); len(got) != 3 || len(pds.calls()) != 2 {
		t.Errorf("%d follows after %d requests", len(got), len(pds.calls()))
	}
}

func TestFollowRecordsOfAnotherInputMakesNoRequest(t *testing.T) {
	h, pds := recordsService(t, sendsFile(nil))
	for _, in := range []string{
		``, `{}`, `[]`, `{"did":"a.example"}`, `{"did":"did:plc:short"}`, `{"did":"did:web:a.example/x"}`, `{"did":"did:web:a.example%3A8080"}`, `{"did":5}`,
		`{"did":"` + keyDID + `","since":"x"}`, `{"did":"` + keyDID + `","since":"3kaaaaaaaaaa2&x=1"}`, `{"did":"` + keyDID + `","since":5}`, `{"did":"` + keyDID + `","more":1}`,
		`{"did":"` + keyDID + `"` + strings.Repeat(" ", 1<<10) + `}`,
	} {
		if w := call(h, "FollowRecords", in); w.Code != 400 || code(t, w) != service.InvalidArgument {
			t.Errorf("%s: %d %s", in, w.Code, w.Body)
		}
	}
	if n := len(pds.calls()); n != 0 {
		t.Errorf("%d requests", n)
	}
}

// A stranger writes the DID document, so it must not choose an address of the
// host or of its network.
func TestFollowRecordsCallsNoServerThatTheDocumentMayNotName(t *testing.T) {
	for _, endpoint := range []string{
		"http://example.com", "https://example.com:8443", "https://example.com/x", "https://example.com?x", "https://u@example.com", "https://127.0.0.1", "https://[::1]",
		"https://[::ffff:127.0.0.1]", "https://localhost", "https://localhost.", "https://host", "ftp://example.com", "example.com", "",
	} {
		pds, client := server(t, sendsFile(nil))
		h := keyService(t, newAppView(t, ok(accountDoc(keyDID, endpoint))), nil, func(c *Config) { c.hosts = client })
		if w := call(h, "FollowRecords", keyIn); w.Code != 404 || code(t, w) != service.NotFound || len(pds.calls()) != 0 {
			t.Errorf("%q: %d %s after %d requests", endpoint, w.Code, w.Body, len(pds.calls()))
		}
	}
	for what, doc := range map[string]string{
		"no service":           `{"id":"` + keyDID + `"}`,
		"another type":         strings.Replace(accountDoc(keyDID, "https://example.com"), "AtprotoPersonalDataServer", "Y", 1),
		"the name with no #":   strings.Replace(accountDoc(keyDID, "https://example.com"), "#atproto_pds", "atproto_pds", 1),
		"an endpoint of a map": `{"id":"` + keyDID + `","service":[{"id":"#atproto_pds","type":"AtprotoPersonalDataServer","serviceEndpoint":{}}]}`,
	} {
		h := keyService(t, newAppView(t, ok(doc)), nil)
		if w := call(h, "FollowRecords", keyIn); w.Code != 404 {
			t.Errorf("%s: %d %s", what, w.Code, w.Body)
		}
	}
	h := keyService(t, newAppView(t, ok(accountDoc(otherDID, "https://example.com"))), nil)
	if w := call(h, "FollowRecords", keyIn); w.Code != 500 {
		t.Errorf("the document of another account: %d %s", w.Code, w.Body)
	}
}

func TestPublicAddress(t *testing.T) {
	for _, a := range []string{"1.1.1.1", "8.8.8.8", "99.255.255.255", "172.32.0.1", "2606:4700::1111", "2a00:1450::1", "::ffff:8.8.8.8"} {
		if !publicAddress(netip.MustParseAddr(a)) {
			t.Errorf("%s is public", a)
		}
	}
	for _, a := range []string{
		"0.0.0.0", "0.1.2.3", "10.0.0.1", "100.64.0.1", "100.127.255.255", "127.0.0.1", "127.9.9.9", "169.254.169.254", "172.16.0.1", "192.168.1.1", "192.0.0.1", "198.18.0.1", "224.0.0.1", "255.255.255.255", "240.0.0.1",
		"::", "::1", "::ffff:127.0.0.1", "::ffff:10.0.0.1", "::7f00:1", "fe80::1", "fe80::1%eth0", "fc00::1", "fd12::1", "ff02::1", "64:ff9b::7f00:1", "64:ff9b::a00:1", "2002:7f00:1::", "2001::1", "2001:db8::1",
	} {
		if publicAddress(netip.MustParseAddr(a)) {
			t.Errorf("%s is not public", a)
		}
	}
}

// The check is on the address that the client connects to, so the name of the
// server does not matter.
func TestTheClientOfTheServersConnectsToNoAddressOfThisHost(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	came := make(chan struct{}, 1)
	go func() {
		if c, err := l.Accept(); err == nil {
			c.Close()
			came <- struct{}{}
		}
	}()
	for _, u := range []string{"https://" + l.Addr().String(), "https://localhost", "https://127.0.0.1", "http://8.8.8.8:80"} {
		if _, err := newHostClient().Get(u); !errors.Is(err, errNotPublic) {
			t.Errorf("%s: %v, want errNotPublic", u, err)
		}
	}
	select {
	case <-came:
		t.Error("a connection came")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestFollowRecordsMapsTheStatusOfTheServer(t *testing.T) {
	for status, want := range map[int]string{400: service.NotFound, 404: service.NotFound, 401: service.Unavailable, 302: service.Unavailable, 500: service.Unavailable, 503: service.Unavailable} {
		h, pds := recordsService(t, func(w http.ResponseWriter, q *http.Request) {
			w.Header().Set("Location", "https://"+pdsHost+"/elsewhere")
			w.WriteHeader(status)
			w.Write([]byte(`{"error":"their-text"}`))
		})
		w := call(h, "FollowRecords", keyIn)
		if code(t, w) != want || strings.Contains(w.Body.String(), "their-text") || len(pds.calls()) != 1 {
			t.Errorf("%d: %d %s after %d requests", status, w.Code, w.Body, len(pds.calls()))
		}
	}
}

func TestFollowRecordsWaitsForOneServerAndNoOther(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var r testRepo
	commit, _ := r.commit(keyDID, revA, account(1))
	limited := true
	h, pds := recordsService(t, func(w http.ResponseWriter, q *http.Request) {
		if limited {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(429)
			return
		}
		w.Write(r.car(commit, nil))
	}, func(c *Config) { c.Clock = func() time.Time { return now } })
	for range 2 {
		if w := call(h, "FollowRecords", keyIn); w.Code != 503 || !strings.Contains(w.Body.String(), "30 seconds more") {
			t.Errorf("%d %s", w.Code, w.Body)
		}
	}
	if n := len(pds.calls()); n != 1 {
		t.Errorf("%d requests during the wait", n)
	}
	limited, now = false, now.Add(31*time.Second)
	if w := call(h, "FollowRecords", keyIn); w.Code != 200 {
		t.Errorf("after the wait: %d %s", w.Code, w.Body)
	}
	var waits hostWaits
	w := waits.of("a")
	w.extend(now, time.Minute)
	waits.keep("a", w, now)
	if waits.of("a") != w || waits.of("b").left(now) != 0 || len(waits.m) != 1 {
		t.Errorf("the waits are %v", waits.m)
	}
}

func TestFollowRecordsRefusesARepositoryThatIsNotInItsForm(t *testing.T) {
	var r testRepo
	commit, root := r.commit(keyDID, revA, account(60))
	good := r.car(commit, nil)
	without := func(gone link) []byte { return r.car(commit, func(c link) bool { return c != gone }) }
	var aNode, aFollow link
	for c, b := range r.blocks {
		if c != root && bytes.HasPrefix(b, []byte{0xa2, 0x61, 'e'}) && bytes.Contains(b, []byte("graph.follow")) {
			aNode = c
		}
		if bytes.Contains(b, []byte("$typeu"+followCollection)) {
			aFollow = c
		}
	}
	flipped := bytes.Clone(good)
	flipped[bytes.Index(good, r.blocks[aFollow])+len(r.blocks[aFollow])-1] ^= 1
	// A commit that names a tree of one node, made by hand.
	tree := func(entries ...any) []byte {
		var n testRepo
		n.put(pairs{"$type", followCollection, "subject", someDID(1)})
		top := n.put(pairs{"e", entries, "l", nil})
		return n.car(n.put(pairs{"did", keyDID, "rev", revA, "data", top}), nil)
	}
	rec := cidOf(enc(pairs{"$type", followCollection, "subject", someDID(1)}))
	entry := func(p int, k string) any { return pairs{"k", []byte(k), "p", p, "t", nil, "v", rec} }
	if h, _ := recordsService(t, sendsFile(tree(entry(0, followKey(1)), entry(len(followKey(1))-1, "2")))); call(h, "FollowRecords", keyIn).Code != 200 {
		t.Fatal("the tree by hand is not good")
	}
	var other testRepo
	otherCommit, _ := other.commit(otherDID, revA, account(1))
	for what, file := range map[string][]byte{
		"nothing":                    {},
		"text":                       []byte("<html>" + strings.Repeat("not a repository ", 10) + "</html>"),
		"a head of no map":           append(varint(1), 0x01),
		"a long length":              bytes.Repeat([]byte{0xff}, 20),
		"a length of 0":              append(bytes.Clone(good), 0),
		"a node that is not there":   without(aNode),
		"no top node":                without(root),
		"a record that is not there": without(aFollow),
		"no commit":                  without(commit),
		"a record of another CID":    flipped,
		"another account":            other.car(otherCommit, nil),
		"keys out of order":          tree(entry(0, followKey(2)), entry(0, followKey(1))),
		"a key twice":                tree(entry(0, followKey(1)), entry(len(followKey(1)), "")),
		"a prefix that is too long":  tree(entry(5, followKey(1))),
		"a key that is too long":     tree(entry(0, followStart+strings.Repeat("a", 2000))),
	} {
		h, _ := recordsService(t, sendsFile(file))
		w := call(h, "FollowRecords", keyIn)
		if w.Code != 500 || code(t, w) != service.Internal {
			t.Errorf("%s: %d %.200s", what, w.Code, w.Body)
		}
	}
}

func TestFollowRecordsOfAFileThatIsCutIsUnavailable(t *testing.T) {
	var r testRepo
	commit, _ := r.commit(keyDID, revA, account(60))
	good := r.car(commit, nil)
	h, _ := recordsService(t, func(w http.ResponseWriter, q *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprint(len(good)))
		w.Write(good[:len(good)/2])
	})
	if w := call(h, "FollowRecords", keyIn); w.Code != 503 || code(t, w) != service.Unavailable {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

func TestARepositoryHasBounds(t *testing.T) {
	if _, err := io.ReadAll(&counted{strings.NewReader("12345"), 5}); err != nil {
		t.Errorf("at the bound: %v", err)
	}
	if _, err := io.ReadAll(&counted{strings.NewReader("123456"), 5}); !errors.Is(err, errSize) {
		t.Errorf("above the bound: %v", err)
	}
	var r testRepo
	commit, _ := r.commit(keyDID, revA, nil)
	// Nodes that no tree holds count too.
	for i := 0; len(r.order) < maxKept/60_000+3; i++ {
		r.put(pairs{"e", []byte(strings.Repeat("x", 60_000) + fmt.Sprint(i)), "l", nil})
	}
	if _, err := readRepo(bytes.NewReader(r.car(commit, nil)), false); !errors.Is(err, errSize) {
		t.Errorf("the blocks that the service holds: %v", err)
	}
	// A shared prefix makes a line much longer than its node.
	var big testRepo
	rec := big.put(pairs{"$type", followCollection, "subject", someDID(1)})
	first := followStart + strings.Repeat("a", 500)
	entries := []any{pairs{"k", []byte(first + "000000"), "p", 0, "t", nil, "v", rec}}
	for i := 1; i < 4000; i++ {
		entries = append(entries, pairs{"k", fmt.Appendf(nil, "%06d", i), "p", len(first), "t", nil, "v", rec})
	}
	top := big.put(pairs{"e", entries, "l", nil})
	p, err := readRepo(bytes.NewReader(big.car(big.put(pairs{"did", keyDID, "rev", revA, "data", top}), nil)), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.answerFor(keyDID, true); !errors.Is(err, errSize) {
		t.Errorf("a line above its bound: %v", err)
	}
}

func TestFollowRecordsHasABoundOfCallsAtOnce(t *testing.T) {
	in, out := make(chan struct{}), make(chan struct{})
	h, _ := recordsService(t, func(w http.ResponseWriter, q *http.Request) { in <- struct{}{}; <-out })
	done := make(chan struct{})
	for range maxReposPerRealm {
		go func() { call(h, "FollowRecords", keyIn); done <- struct{}{} }()
		<-in
	}
	w := call(h, "FollowRecords", keyIn)
	if w.Code != 503 || !strings.Contains(w.Body.String(), "4 calls at once for the caller's realm") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	wantFacts(t, "the bound", w, "error.type=bound")
	close(out)
	for range maxReposPerRealm {
		<-done
	}
}

func TestWhatIsNotDAGCBORIsRefused(t *testing.T) {
	for what, b := range map[string][]byte{
		"nothing": {}, "a cut text": {0x65, 'a'}, "a cut length": {0x79, 1}, "a huge text": {0x7b, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
		"a huge list": {0x9b, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, "a huge map": {0xbb, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff},
		"no end": {0x9f, 0xff}, "a cut list": {0x82, 1}, "deep lists": append(bytes.Repeat([]byte{0x81}, 100), 1), "a float of 16 bits": {0xf9, 0, 0},
	} {
		if v, _, err := cborNext(b, 0); err == nil {
			t.Errorf("%s: %v", what, v)
		}
	}
	for what, b := range map[string][]byte{
		"no map": {1}, "two values": {0xa0, 1}, "a member twice": {0xa2, 0x61, 'a', 1, 0x61, 'a', 1}, "a key of no text": {0xa1, 1, 1}, "a cut map": {0xa2, 0x61, 'a', 1},
	} {
		if err := cborMembers(b, []cborMember{{name: "a"}}); err == nil {
			t.Errorf("%s is a map", what)
		}
	}
	good := enc(pairs{"a", "x", "b", []any{1, nil, pairs{"a", "y"}}, "c", cidOf(nil), "d", 300, "e", []byte("z")})
	m := []cborMember{{name: "a"}, {name: "c"}, {name: "d"}, {name: "e"}, {name: "f"}}
	if err := cborMembers(good, m); err != nil {
		t.Fatal(err)
	}
	a, ok1 := cborString(m[0].value, cborText)
	c, ok2 := cborLink(m[1].value)
	d, ok3 := cborNumber(m[2].value)
	e, ok4 := cborString(m[3].value, cborBytes)
	if !ok1 || !ok2 || !ok3 || !ok4 || string(a) != "x" || link(c) != cidOf(nil) || d != 300 || string(e) != "z" || m[4].value != nil {
		t.Errorf("the members are %v", m)
	}
}

func FuzzReadRepo(f *testing.F) {
	var r testRepo
	commit, _ := r.commit(keyDID, revA, account(5))
	f.Add(r.car(commit, nil))
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, blocks := range []bool{false, true} {
			if p, err := readRepo(bytes.NewReader(b), blocks); err == nil {
				p.answerFor(keyDID, true)
				p.answerFor(keyDID, false)
			}
		}
	})
}

func TestDelvetownHasNoFollowRecords(t *testing.T) {
	for _, e := range servicetest.Check(t, service.Handler(New(Config{Name: "bsky.test", Network: Delve})), "bsky.test").Endpoints {
		if e.Name == "FollowRecords" {
			t.Error("Delvetown has FollowRecords")
		}
	}
}
