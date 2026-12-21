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
	if code == 0 || !strings.Contains(errb, "invalid_argument") || !strings.Contains(errb, "realm is required") {
		t.Errorf("realm bind with no realm on the host: exit %d, %q", code, errb)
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
