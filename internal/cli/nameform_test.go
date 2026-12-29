package cli

import (
	"strings"
	"testing"
)

// A side of a bind that a client gives as a name is refused with the path to
// write, by each call that takes a bind.
func TestABindWithANameIsRefusedWithThePathToWrite(t *testing.T) {
	h := newTestHost(t)
	t.Cleanup(h.serve(t, "team.posts", "example.org/posts/v1"))
	h.must(t, "realm", "new", "team", "--bind", "/sys/realm", "--bind", "/posts=/team.posts", "--image", "runs")
	h.must(t, "realm", "new", "team/kid", "--image", "runs")
	h.must(t, "daemon", "new", "inbox", "--realm", "team/kid", "--serve", "inbox", "runs")
	for _, c := range []struct {
		args        []string
		name, write string
	}{
		{[]string{"realm", "new", "work", "--bind", "team.posts"}, "team.posts", "/team.posts"},
		{[]string{"realm", "new", "work", "--bind", "posts=/team.posts"}, "posts", "/posts"},
		{[]string{"realm", "new", "work", "--bind", "/posts=team.posts"}, "team.posts", "/team.posts"},
		{[]string{"realm", "new", "work", "--bind", "/bot=team/kid/inbox"}, "team/kid/inbox", "./team/kid/inbox"},
		{[]string{"realm", "new", "work", "--bind", "sealab.task"}, "sealab.task", "/sealab.task"},
		{[]string{"realm", "bind", "team", "--bind", "bot=./kid/inbox"}, "bot", "/bot"},
		{[]string{"realm", "bind", "team", "--bind", "/bot=kid/inbox"}, "kid/inbox", "./kid/inbox"},
		{[]string{"realm", "bind", "--bind", "bot=./team/kid/inbox"}, "bot", "/bot"},
		{[]string{"realm", "bind", "--bind", "/bot=team/kid/inbox"}, "team/kid/inbox", "./team/kid/inbox"},
		{[]string{"realm", "unbind", "team", "--bind", "posts"}, "posts", "/posts"},
	} {
		code, _, errb := h.sealab(c.args...)
		want := "bind gives \"" + c.name + "\", which is a name: write the path " + c.write
		if code == 0 || !strings.Contains(errb, "invalid_argument: ") || !strings.Contains(errb, want) {
			t.Errorf("%q: exit %d: %q, want %q", c.args, code, errb, want)
		}
	}
}

// The text of apply turns into the paths that apply sends in the command, so
// the command refuses a name of a bind itself.
func TestApplyRefusesABindWithAName(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "dev", "--bind", "/sys/realm", "--bind", "/sys/task", "--image", "runs")
	socket := socketOf(h, h.task(t, "dev"))
	for _, c := range []struct{ text, want string }{
		{`"bind":{"bot":"./a/inbox"}`, `bind.bot: "bot" is a name: write the path /bot`},
		{`"bind":{"/bot":"a/inbox"}`, `bind["/bot"]: "a/inbox" is a name: write the path ./a/inbox`},
		{`"realms":{"a":{"bind":["sys"]}}`, `realms.a.bind.sys: "sys" is a name: write the path /sys`},
		{`"realms":{"a":{"bind":{"/x":"sys"}}}`, `realms.a.bind["/x"]: "sys" is a name: write the path /sys`},
	} {
		code, out, errb := applyAt(socket, `{`+protocolOf+`,`+c.text+`}`, "-")
		if code == 0 || out != "" || !strings.Contains(errb, c.want) {
			t.Errorf("apply %s: exit %d, stdout %q, stderr %q, want %q", c.text, code, out, errb, c.want)
		}
	}
}
