package linker

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Each call that takes binds refuses a side that is a name, on either side and
// in a list, and gives the path to write.
func TestTheLinkerRefusesABindWithANameAndGivesThePath(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	const fits = "the body does not fit the input: "
	for _, c := range []struct{ path, body, before, name, write string }{
		{realmSvc + "/Bind", `{"realm":"a","bind":{"other":"/test.B"}}`, fits, "other", "/other"},
		{realmSvc + "/Bind", `{"realm":"a","bind":{"/other":"test.B"}}`, fits, "test.B", "/test.B"},
		{realmSvc + "/Bind", `{"bind":{"/other":"a/inbox"}}`, fits, "a/inbox", "./a/inbox"},
		{realmSvc + "/Bind", `{"realm":"a","bind":["test.B"]}`, fits, "test.B", "/test.B"},
		{realmSvc + "/New", `{"name":"c","bind":["test.B"]}`, fits, "test.B", "/test.B"},
		{realmSvc + "/Bind", `{"realm":"a","unbind":{"bind":["test.B"]}}`, "", "test.B", "/test.B"},
	} {
		a := mustCall(t, root, "POST", c.path, c.body)
		want := fmt.Sprintf(`"message":%q`, c.before+fmt.Sprintf("bind gives %q, which is a name: write the path %s", c.name, c.write))
		if a.status != http.StatusBadRequest || !strings.Contains(string(a.body), `"code":"invalid_argument"`) || !strings.Contains(string(a.body), want) {
			t.Errorf("%s %s: %d %s, want %s", c.path, c.body, a.status, a.body, want)
		}
	}
}

// New and Bind refuse a right side that is neither a path nor a name: one that
// is "./", and one with no "/". The lookup takes a right side as a path, so it
// must not get one of these.
func TestTheLinkerRefusesARightSideThatIsNoPath(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	for _, side := range []string{"1x", "./", ""} {
		for _, c := range []struct{ path, body string }{
			{realmSvc + "/New", `{"name":"c","bind":{"/x":%q}}`},
			{realmSvc + "/Bind", `{"realm":"a","bind":{"/x":%q}}`},
			{realmSvc + "/Bind", `{"bind":{"/x":%q}}`},
			// A list gives each entry as the right side too.
			{realmSvc + "/New", `{"name":"c","bind":[%q]}`},
			{realmSvc + "/Bind", `{"realm":"a","bind":[%q]}`},
			{realmSvc + "/Bind", `{"bind":[%q]}`},
		} {
			body := fmt.Sprintf(c.body, side)
			a := mustCall(t, root, "POST", c.path, body)
			want := fmt.Sprintf("the body does not fit the input: bind gives %q, which is not a path: /PART", side)
			if m := messageOf(a); a.status != http.StatusBadRequest || !strings.Contains(string(a.body), `"code":"invalid_argument"`) || !strings.HasPrefix(m, want) {
				t.Errorf("%s %s: %d %s, want %s", c.path, body, a.status, a.body, want)
			}
		}
	}
}

// The refusal of a Bind with no realm writes each side as a path, and a left
// side that is no path as the caller gave it.
func TestARootBindWritesTheRefusedBindAsPaths(t *testing.T) {
	root := rootCaller(newServeFixture(t).l)
	for body, want := range map[string]string{
		`{"bind":{"/z":"/team.posts"}}`: "bind gives /z=/team.posts, and a Bind with no realm takes /PATH=./REALM/.../NAME2, ",
		`{"bind":{"/1x":"/test.B"}}`:    "bind gives /1x=/test.B, and ",
		`{"bind":{"/z":"/1x"}}`:         "bind gives /z=/1x, and ",
	} {
		a := mustCall(t, root, "POST", realmSvc+"/Bind", body)
		if m := messageOf(a); a.status != http.StatusBadRequest || !strings.HasPrefix(m, want) {
			t.Errorf("%s: %d %s, want %s", body, a.status, a.body, want)
		}
	}
}
