package cli

import (
	"strings"
	"testing"
)

// apply and --check read a text of an older sealab, whose realms have the
// member attrs: they ignore it and say so in one line.
func TestApplyIgnoresTheMemberAttrsAndSaysSo(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "runs=localhost/runs:dev")
	h.must(t, "realm", "new", "blog", "--bind", "sealab.realm", "--bind", "sealab.task", "--image", "runs")
	socket := h.realms + "/" + h.task(t, "blog") + "/sealab.sock"
	// Two realms have the member, and the text gets one line.
	text := `{"protocol":"sealab.olix0r.net/realm/v1","realms":{` +
		`"search":{"attrs":{"sealab.telemetry/facts":"enabled"},"images":{"runs":"runs"}},` +
		`"write":{"attrs":{"x":"y"},"images":{"runs":"runs"}}}}`
	const line = "sealab: standard input: the member attrs of a realm is ignored: a realm has no attributes\n"
	for _, c := range []struct {
		what   string
		args   []string
		status int
	}{
		{"--check of a realm that is not there", []string{"--check", "-"}, differsStatus},
		{"apply", []string{"-"}, 0},
		{"--check after the apply", []string{"--check", "-"}, 0},
	} {
		code, out, errb := applyAt(socket, text, c.args...)
		if code != c.status || strings.Count(errb, line) != 1 || strings.Contains(out, "attr") {
			t.Errorf("%s: exit %d, want %d, output %q, errors %q", c.what, code, c.status, out, errb)
		}
	}
	plain := `{"protocol":"sealab.olix0r.net/realm/v1","realms":{"search":{"images":{"runs":"runs"}}}}`
	if _, _, errb := applyAt(socket, plain, "--check", "-"); strings.Contains(errb, "attrs") {
		t.Errorf("a text with no attrs: errors %q", errb)
	}
}
