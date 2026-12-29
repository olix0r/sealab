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
