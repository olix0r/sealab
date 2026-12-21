package service

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestARealmPathHasOneSpelling(t *testing.T) {
	for _, s := range []string{"/", "/a", "/k3v9x2ma/p07dq4ze", "/" + strings.Repeat("z", 32), "/0/1/2"} {
		p, err := ParseRealmPath(s)
		if err != nil {
			t.Errorf("%q: %v", s, err)
			continue
		}
		if p.String() != s {
			t.Errorf("%q reads back as %q", s, p.String())
		}
	}
	for _, s := range []string{
		"", "a", "//", "/a/", "/a//b", "a/b", "/A", "/a-b", "/a.b", "/a_b", "/./a", "/a/..",
		"/" + strings.Repeat("z", 33), "/%61", " /a", "/a ", "/a\n", "/ä",
	} {
		if p, err := ParseRealmPath(s); err == nil {
			t.Errorf("%q is accepted as %q", s, p.String())
		}
	}
}

func TestARealmPathSaysItsPartsDepthLastIDAndParent(t *testing.T) {
	root := RootPath()
	if !root.IsRoot() || root.Depth() != 0 || root.Last() != "" || len(root.Parts()) != 0 {
		t.Fatalf("the root: root %v, depth %d, last %q, parts %v", root.IsRoot(), root.Depth(), root.Last(), root.Parts())
	}
	if _, ok := root.Parent(); ok {
		t.Fatal("the root has a parent")
	}
	p := mustPath(t, "/ab/cd/ef")
	if p.IsRoot() || p.Depth() != 3 || p.Last() != "ef" || !slices.Equal(p.Parts(), []string{"ab", "cd", "ef"}) {
		t.Fatalf("%s: depth %d, last %q, parts %v", p, p.Depth(), p.Last(), p.Parts())
	}
	parent, ok := p.Parent()
	if !ok || parent != mustPath(t, "/ab/cd") {
		t.Fatalf("the parent of %s is %s, %v", p, parent, ok)
	}
	top, _ := mustPath(t, "/ab").Parent()
	if top != root {
		t.Fatalf("the parent of /ab is %s", top)
	}
}

func TestAChildPathTakesOnlyAnID(t *testing.T) {
	c, err := RootPath().Child("ab")
	if err != nil || c.String() != "/ab" {
		t.Fatalf("the child ab of / is %q, %v", c, err)
	}
	c, err = c.Child("x9")
	if err != nil || c.String() != "/ab/x9" {
		t.Fatalf("the child x9 of /ab is %q, %v", c, err)
	}
	for _, id := range []string{"", "a/b", "A", "a-b", strings.Repeat("a", 33)} {
		if _, err := c.Child(id); err == nil {
			t.Errorf("Child(%q) is accepted", id)
		}
	}
}

// A prefix of the spelling is not a prefix of the path: /ab does not contain
// /abc.
func TestContainsComparesPartByPart(t *testing.T) {
	for _, c := range []struct {
		outer, inner string
		want         bool
	}{
		{"/", "/", true},
		{"/", "/a/b", true},
		{"/a", "/a", true},
		{"/a", "/a/b", true},
		{"/a", "/a/b/c", true},
		{"/a/b", "/a", false},
		{"/a", "/", false},
		{"/ab", "/abc", false},
		{"/ab", "/abc/d", false},
		{"/a", "/b/a", false},
		{"/a/b", "/a/bc", false},
	} {
		if got := mustPath(t, c.outer).Contains(mustPath(t, c.inner)); got != c.want {
			t.Errorf("%s contains %s: %v, want %v", c.outer, c.inner, got, c.want)
		}
	}
}

// A path from another begins below the lowest realm that holds both, wherever
// in the tree that realm is, and compares whole ids.
func TestAPathFromAnotherNamesNothingAboveTheRealmThatHoldsBoth(t *testing.T) {
	for _, c := range []struct{ caller, from, want string }{
		{"/a/t", "/a", "/t"},
		{"/a/b/c/t", "/a/b", "/c/t"},
		{"/a/t", "/a/b/c", "/t"},
		{"/a/d/t", "/a/b", "/d/t"},
		{"/a/x/y/t", "/a/b/c/d", "/x/y/t"},
		{"/a/b/t", "/c", "/a/b/t"},
		{"/ab/t", "/a", "/ab/t"},
		{"/a/b/t", "/c/b", "/a/b/t"},
		{"/a/b", "/a/b", "/"},
		{"/a", "/a/b", "/"},
		{"/a/b", "/", "/a/b"},
		{"/", "/a", "/"},
	} {
		if got := mustPath(t, c.caller).From(mustPath(t, c.from)).String(); got != c.want {
			t.Errorf("%s from %s is %s, want %s", c.caller, c.from, got, c.want)
		}
	}
}

func TestTheZeroRealmPathIsNoPath(t *testing.T) {
	var zero RealmPath
	if !zero.From(RootPath()).IsZero() || !RootPath().From(zero).IsZero() {
		t.Fatal("a path from the zero path, or the zero path from another, is a path")
	}
	if zero.IsRoot() || zero == RootPath() || zero.String() != "" {
		t.Fatalf("the zero path reads as %q, root %v", zero.String(), zero.IsRoot())
	}
	if zero.Contains(RootPath()) || RootPath().Contains(zero) {
		t.Fatal("the zero path contains or is contained")
	}
	if _, err := zero.Child("a"); err == nil {
		t.Fatal("the zero path has a child")
	}
}

func mustPath(t *testing.T, s string) RealmPath {
	t.Helper()
	p, err := ParseRealmPath(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// scopeService answers each call with the scope that the endpoint read.
func scopeService() Service {
	return Service{
		Name:        "test.Scope",
		Description: "Says the scope.",
		Endpoints: []Endpoint{{
			Name:        "Say",
			Description: "Returns the scope.",
			Call: Typed(func(ctx context.Context, _ struct{}) (echoOut, error) {
				p, err := Scope(ctx)
				if err != nil {
					return echoOut{}, err
				}
				return echoOut{Word: p.String()}, nil
			}),
		}},
	}
}

func requestWith(method, path string, values ...string) *http.Request {
	r := httptest.NewRequest(method, "http://sealab"+path, strings.NewReader(""))
	for _, v := range values {
		r.Header.Add(ScopeHeader, v)
	}
	return r
}

func TestAnEndpointReadsTheScopeOfItsCall(t *testing.T) {
	h := Handler(scopeService())
	for _, scope := range []string{"/", "/ab", "/ab/cd"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, requestWith("POST", "/test.Scope/Say", scope))
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"word":"`+scope+`"}` {
			t.Errorf("scope %s: answer %d %s", scope, w.Code, w.Body.String())
		}
	}
}

// A missing header never means the root, and no request of any kind is
// served without exactly one valid header.
func TestEveryRequestWithoutExactlyOneRealmPathIsInvalid(t *testing.T) {
	h := Handler(scopeService())
	for name, values := range map[string][]string{
		"no header":      nil,
		"two headers":    {"/", "/"},
		"two values":     {"/a", "/b"},
		"empty":          {""},
		"not a path":     {"a"},
		"a list":         {"/a, /b"},
		"trailing slash": {"/a/"},
		"upper case":     {"/A"},
	} {
		for _, req := range []struct{ method, path string }{
			{"POST", "/test.Scope/Say"},
			{"GET", "/test.Scope"},
			{"POST", "/no.Such/Call"},
		} {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, requestWith(req.method, req.path, values...))
			wantError(t, w, http.StatusBadRequest, InvalidArgument)
			if !strings.Contains(w.Body.String(), ScopeHeader) {
				t.Errorf("%s, %s %s: the message %s does not name the header", name, req.method, req.path, w.Body.String())
			}
		}
	}
}

// A server joins the header lines whose names differ only in letter case, so
// a second line in another case is a second value, and the call is refused.
func TestAHeaderInAnotherCaseCountsAsTheSameHeader(t *testing.T) {
	srv := httptest.NewServer(Handler(scopeService()))
	defer srv.Close()
	for raw, want := range map[string]string{
		"Sealab-Realm: /a\r\nsealab-realm: /\r\n": "400 Bad Request",
		"SEALAB-REALM: /a\r\n":                    "200 OK",
	} {
		conn, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(conn, "POST /test.Scope/Say HTTP/1.1\r\nHost: sealab\r\n"+raw+"Content-Length: 0\r\nConnection: close\r\n\r\n")
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		conn.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.Status != want {
			t.Errorf("%q: status %s, want %s", raw, resp.Status, want)
		}
	}
}

func TestScopeOutsideACallIsAnError(t *testing.T) {
	if _, err := Scope(context.Background()); err == nil {
		t.Fatal("Scope of a context without a call gave no error")
	}
}
