package cli

import (
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
)

// teamWithUser makes the realm team, which can make realms, with the realm
// svc in it, and returns the host and the id of a task in team.
func teamWithUser(t *testing.T) (*testHost, string) {
	t.Helper()
	h := newTestHost(t)
	h.must(t, "realm", "new", "team", "--bind", "sealab.realm", "--bind", "sealab.task", "--image", "runs")
	h.must(t, "realm", "new", "team/svc", "--bind", "sealab.task", "--image", "runs")
	return h, h.task(t, "team")
}

// userText states the realm user with the binds bind.
func userText(bind string) string {
	return `{` + protocolOf + `,"realms":{"user":{"bind":{"/sealab.realm":"/sealab.realm","/sealab.task":"/sealab.task",` + bind + `},"images":{"runs":"runs"}}}}`
}

// A Bind reads a local path from the realm that it changes, and a text reads it
// from the maker. apply sends no such Bind.
func TestApplyBindsNoLocalPathOfTheMakerToARealmThatExists(t *testing.T) {
	for _, below := range []bool{false, true} {
		h, id := teamWithUser(t)
		h.must(t, "daemon", "new", "read", "--realm", "team/svc", "--serve", "read", "runs")
		h.must(t, "realm", "new", "team/user", "--bind", "sealab.realm", "--bind", "sealab.task", "--image", "runs")
		if below {
			h.must(t, "realm", "new", "team/user/svc", "--bind", "sealab.task", "--image", "runs")
			h.must(t, "daemon", "new", "read", "--realm", "team/user/svc", "--serve", "read", "runs")
		}
		text := userText(`"/bsky":"./svc/read"`)
		code, out, errb := h.inWith(text, id, "realm", "apply", "-")
		// The text does not state the realm svc, so a difference is left.
		if code != 3 || strings.Contains(out, "changed") || !strings.Contains(errb, "apply gives /bsky=./svc/read only to a realm that it makes") {
			t.Errorf("below %v: apply: exit %d, stdout %q, stderr %q", below, code, out, errb)
		}
		if show := h.must(t, "realm", "show", "team/user"); strings.Contains(show, "/bsky") {
			t.Errorf("below %v: user holds /bsky:\n%s", below, show)
		}
		if below {
			continue
		}
		h.must(t, "realm", "remove", "team/user")
		code, out, errb = h.inWith(text, id, "realm", "apply", "-")
		if code != 3 || !strings.Contains(out, "realm user: made") || errb != "" {
			t.Errorf("apply without user: exit %d, stdout %q, stderr %q", code, out, errb)
		}
	}
}

// apply takes a path below a set that the realm holds or that the text makes,
// as realm new does.
func TestApplyTakesAPathBelowASet(t *testing.T) {
	const text = `"/r":"/bsky/read"`
	for _, x := range []struct {
		what string
		// bound says that team binds /bsky before the apply.
		bound bool
		text  string
	}{
		{"the text makes the set", false, `{` + protocolOf + `,"bind":{"/bsky":"./svc"},` + userText(text)[len(`{`+protocolOf+`,`):]},
		{"the realm holds the set with no daemon", true, userText(text)},
	} {
		h, id := teamWithUser(t)
		if x.bound {
			if code, out, errb := h.in(id, "realm", "bind", "--bind", "/bsky=./svc"); code != 0 {
				t.Fatalf("realm bind: exit %d, %q%q", code, out, errb)
			}
		}
		code, out, errb := h.inWith(x.text, id, "realm", "apply", "-")
		if code != 3 || errb != "" {
			t.Errorf("%s: apply: exit %d, stdout %q, stderr %q", x.what, code, out, errb)
		}
		if show := h.must(t, "realm", "show", "team/user"); !strings.Contains(show, "/team/svc/read") {
			t.Errorf("%s: user lacks /r=/bsky/read:\n%s", x.what, show)
		}
	}
}

// A path below a server is no path of a set, and apply still changes nothing.
func TestApplyLacksAPathBelowAServer(t *testing.T) {
	h := newTestHost(t)
	h.serve(t, "team.posts", "example.org/posts/v1")
	h.must(t, "realm", "new", "team", "--bind", "sealab.realm", "--bind", "sealab.task", "--bind", "/posts=team.posts", "--image", "runs")
	code, out, errb := h.inWith(userText(`"/r":"/posts/x"`), h.task(t, "team"), "realm", "apply", "-")
	if code != 1 || out != "" || !strings.Contains(errb, "apply changed nothing") || !strings.Contains(errb, "the name /posts/x") {
		t.Errorf("apply: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// A refusal of realm new names a source that the realm does not hold, and none
// below a set that it holds.
func TestARefusalNamesNoSourceBelowASet(t *testing.T) {
	h, id := teamWithUser(t)
	h.must(t, "daemon", "new", "read", "--realm", "team/svc", "--serve", "read", "runs")
	if code, out, errb := h.in(id, "realm", "bind", "--bind", "/bsky=./svc"); code != 0 {
		t.Fatalf("realm bind: exit %d, %q%q", code, out, errb)
	}
	h.must(t, "realm", "new", "team/user", "--bind", "sealab.realm", "--bind", "sealab.task", "--bind", "/bsky", "--image", "runs")
	for what, run := range map[string]func() (int, string, string){
		"team/user holds no name /nosuch;": func() (int, string, string) {
			return h.sealab("realm", "new", "team/user/x", "--bind", "/a=/bsky/read", "--bind", "/b=/nosuch")
		},
		"the caller holds no name /nosuch to bind;": func() (int, string, string) {
			return h.in(id, "realm", "new", "y", "--bind", "/a=/bsky/other", "--bind", "/b=/nosuch")
		},
	} {
		if code, out, errb := run(); code != 1 || !strings.Contains(errb, what) {
			t.Errorf("exit %d, %q%q, want %q", code, out, errb, what)
		}
	}
}

// view service takes each path that realm show and service list print.
func TestViewServiceTakesAPath(t *testing.T) {
	withProgram(t)
	h := newTestHost(t)
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	h.must(t, "realm", "new", "user", "--bind", "/model/a=/team.anthropic", "--bind", "team.anthropic", "--image", "runs")
	id := h.realmID(t, "user")
	s := rextest.New(t, "")
	var want [][]string
	for _, name := range []string{"/model/a", "model/a", "/team.anthropic"} {
		code, out, errb := inRex(h.root, s, "view", "service", "--open", "right", name, "--realm", "user")
		if code != 0 {
			t.Errorf("view service %s: exit %d, %q%q", name, code, out, errb)
		}
		// The spans of the Linker name a path with no "/" first.
		bare := strings.TrimPrefix(name, "/")
		want = append(want, openedView(h.root, "service "+bare, "view", "service", bare, "--realm", id))
	}
	if got := s.Calls(); len(got) != len(want) || strings.Join(got[0], " ") != strings.Join(want[0], " ") {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
	if code, out, errb := inRex(h.root, s, "view", "service", "--open", "right", "/a b", "--realm", "user"); code != 2 {
		t.Errorf("view service of no path: exit %d, %q%q", code, out, errb)
	}
}

// service describe of a set prints what is directly below it.
func TestServiceDescribeOfASetPrintsItsEntries(t *testing.T) {
	h := newTestHost(t)
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	h.must(t, "realm", "new", "user", "--bind", "/bsky/a=/team.anthropic", "--bind", "/bsky/more/b=/team.anthropic", "--image", "runs")
	code, out, errb := h.in(h.task(t, "user"), "service", "describe", "/bsky")
	if code != 0 || errb != "" {
		t.Fatalf("exit %d, %q%q", code, out, errb)
	}
	wantLines(t, "service describe", out, `/bsky`, ` +/bsky/a +anthropic\.com/messages/v1`, ` +/bsky/more +a set`)
	if strings.Contains(out, "ENDPOINT") {
		t.Errorf("a set has no endpoint:\n%s", out)
	}
}

// On the host, list and describe with --realm show a set as a set, and read a
// path below it.
func TestServiceWithRealmOnTheHostReadsASet(t *testing.T) {
	h, _ := servedHost(t)
	h.must(t, "realm", "new", "d", "--bind", "/set=./team", "--bind", "/m/a=./team/inbox", "--image", "runs")
	wantLines(t, "service list", h.must(t, "service", "list", "--realm", "d"), `/set +a set +-`, `/m/a +x\.example/inbox/v1 +Say`)
	wantLines(t, "describe a set", h.must(t, "service", "describe", "--realm", "d", "/set"),
		`/set`, ` +/set/inbox +x\.example/inbox/v1`, `For one of them: sealab service describe --realm d PATH`)
	wantLines(t, "describe a set of binds", h.must(t, "service", "describe", "--realm", "d", "/m"), `/m`, ` +/m/a +x\.example/inbox/v1`)
	wantLines(t, "describe below a set", h.must(t, "service", "describe", "--realm", "d", "/set/inbox"), `.*A server of the tests\.`)
	wantLines(t, "describe an endpoint below a set", h.must(t, "service", "describe", "--realm", "d", "/set/inbox/Say"), `.*Says it\.`)
	code, out, errb := h.sealab("service", "call", "--realm", "d", "/set/inbox/Say", "{}")
	if code == 0 || !strings.Contains(errb, "leads to no service of the host") {
		t.Errorf("service call: exit %d, %q%q", code, out, errb)
	}
	code, out, errb = h.sealab("service", "describe", "--realm", "d", "/none")
	if code == 0 || !strings.Contains(errb, "the realm d holds no name /none") {
		t.Errorf("describe of no path: exit %d, %q%q", code, out, errb)
	}
}

// A refusal of a bind names the source that the holder may not hold, when the
// source lies below a name that it does hold.
func TestARefusalNamesASourceBelowAServer(t *testing.T) {
	h := newTestHost(t)
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	h.must(t, "realm", "new", "team", "--bind", "team.anthropic", "--image", "runs")
	for _, args := range [][]string{
		{"realm", "new", "e", "--bind", "/x=/team.anthropic/x"},
		{"realm", "new", "team/e", "--bind", "/x=/team.anthropic/x"},
		{"realm", "bind", "team", "--bind", "/x=/team.anthropic/x"},
	} {
		code, out, errb := h.sealab(args...)
		if code != 1 || !strings.Contains(errb, "the source holds no such name to bind: /team.anthropic/x") {
			t.Errorf("%v: exit %d, %q%q", args, code, out, errb)
		}
	}
}

// The helps and the description of Bind name a set as a source.
func TestTheHelpsAndBindNameASetAsASource(t *testing.T) {
	h := newTestHost(t)
	bind := h.must(t, "service", "describe", "sealab.realm/Bind")
	for _, c := range []struct{ where, text, says string }{
		{"realm new", realmNewHelp, "./REALM/.../NAME down to a served name or a set"},
		{"realm bind", realmBindHelp, "NAME2 may be a set."},
		{"Bind", bind, "has no realm NAME2 below it."},
		{"the errors of Bind", bind, "for a local path that lands on a bind"},
	} {
		if !strings.Contains(strings.Join(strings.Fields(c.text), " "), c.says) {
			t.Errorf("%s does not say %q", c.where, c.says)
		}
	}
}
