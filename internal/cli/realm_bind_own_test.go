package cli

import (
	"regexp"
	"strings"
	"testing"
)

// realm bind with no realm named binds the caller's own realm: a name for a
// name that a daemon of a realm below serves.
func TestRealmBindWithNoRealmBindsTheCallersOwnRealm(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "daftpunk", "--bind", "sealab.realm", "--bind", "sealab.task", "--image", "runs=localhost/runs:dev")
	h.must(t, "realm", "new", "daftpunk/nest", "--image", "runs=runs")
	h.must(t, "daemon", "new", "inbox", "--realm", "daftpunk/nest", "--serve", "inbox", "runs", "--", "serve")
	id := h.task(t, "daftpunk")

	code, out, errb := h.in(id, "realm", "bind", "--bind", "bot=nest/inbox")
	if code != 0 {
		t.Fatalf("realm bind with no realm: exit %d, %s", code, errb)
	}
	wantLines(t, "realm bind with no realm", out, `bot +.*`)
	wantLines(t, "realm show", h.must(t, "realm", "show", "daftpunk"), `bot +.*`)

	code, _, errb = h.in(id, "realm", "bind", "--bind", "more=nest/missing")
	if code == 0 || !strings.Contains(errb, "not_found") || !strings.Contains(errb, "holds no served name missing") {
		t.Errorf("realm bind of a name that nothing serves: exit %d, %q", code, errb)
	}
	code, _, errb = h.in(id, "realm", "bind", "--bind", "more=nowhere/inbox")
	if code == 0 || !strings.Contains(errb, "no realm nowhere below it") {
		t.Errorf("realm bind of a realm that is not below: exit %d, %q", code, errb)
	}
	code, _, errb = h.sealab("realm", "bind", "--bind", "bot=nest/inbox")
	if code == 0 || !strings.Contains(errb, "not_found") || !strings.Contains(errb, "the host has no realm nest below it") {
		t.Errorf("realm bind on the host of a realm that is not directly below the root: exit %d, %q", code, errb)
	}
}

// realm bind with no realm prints the caller's own realm as realm show
// does: a task line, and no column SOURCE.
func TestRealmBindWithNoRealmPrintsTheCallersOwnRealm(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "daftpunk", "--bind", "sealab.realm", "--bind", "sealab.task", "--image", "runs=localhost/runs:dev")
	h.must(t, "realm", "new", "daftpunk/nest", "--image", "runs=runs")
	h.must(t, "daemon", "new", "inbox", "--realm", "daftpunk/nest", "--serve", "inbox", "runs", "--", "serve")
	id := h.task(t, "daftpunk")
	code, out, errb := h.in(id, "realm", "bind", "--bind", "bot=nest/inbox")
	if code != 0 {
		t.Fatalf("realm bind: exit %d: %s", code, errb)
	}
	_, show, _ := h.in(id, "realm", "show")
	if regexp.MustCompile(`SERVICE +PROTOCOL +SOURCE`).MatchString(out) || !strings.Contains(out, "task    "+id) {
		t.Errorf("realm bind with no realm:\n%s\nrealm show with no realm:\n%s", out, show)
	}
}

// On the host, realm bind with no realm binds a name for the root, and prints
// its source. The commands of service take the name as any name of the host, and
// with --realm the name of a realm that leads to it.
func TestRealmBindOnTheHostGivesTheRootAName(t *testing.T) {
	h, _ := servedHost(t)
	wantLines(t, "realm bind on the host", h.must(t, "realm", "bind", "--bind", "bot=team/inbox"),
		`SERVICE +PROTOCOL +SOURCE`, `bot +x.example/inbox/v1 +team/inbox`, `sealab.task +sealab.olix0r.net/task/v1 +-`)
	h.must(t, "realm", "new", "x", "--bind", "mail=bot", "--image", "runs=localhost/runs:dev")
	wantLines(t, "realm show", h.must(t, "realm", "show", "x"), `mail +x.example/inbox/v1 +team/inbox`)
	for _, c := range []struct {
		name  string
		realm []string
	}{{"bot", nil}, {"mail", []string{"--realm", "x"}}} {
		run := func(args ...string) string {
			return h.must(t, append(append([]string{"service"}, args...), c.realm...)...)
		}
		wantLines(t, "service list", run("list"), c.name+` +x.example/inbox/v1 +Say`)
		wantLines(t, "service describe", run("describe", c.name), c.name, `protocol x.example/inbox/v1`)
		if out := run("call", c.name+"/Say", "{}"); !strings.Contains(out, `"said"`) {
			t.Errorf("service call %s: %s", c.name, out)
		}
	}
	// The root did not bind inbox: the host describes it with --realm alone.
	h.must(t, "service", "describe", "inbox", "--realm", "team")
	if code, _, errb := h.sealab("service", "call", "inbox/Say", "{}"); code == 0 || !strings.Contains(errb, "the host holds no service inbox") {
		t.Errorf("service call of a name that the root did not bind: exit %d, %q", code, errb)
	}
	wantAbsent(t, "realm bind --exact on the host", h.must(t, "realm", "bind", "--exact"), "bot")
}
