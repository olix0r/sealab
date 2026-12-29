package cli

import (
	"strings"
	"testing"
)

const attrsRefusal = "attributes are gone in this version; a bind is the grant to count a server's facts"

// --attr of an older sealab is refused by name on New and Bind.
func TestTheAttrFlagIsRefusedByName(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	for _, c := range []struct {
		verb, usage string
		args        []string
	}{
		{"new", usageOf(realmNewHelp), []string{"--attr", "sealab.telemetry/facts=enabled"}},
		{"bind", usageOf(realmBindHelp), []string{"--attr=sealab.telemetry/facts=enabled"}},
	} {
		code, out, errb := h.sealab(append([]string{"realm", c.verb, "a"}, c.args...)...)
		wantRefusal(t, c.verb, code, out, errb, 2,
			`invalid_argument: "`+c.args[0]+`" is not a flag of "sealab realm `+c.verb+`"; `+attrsRefusal, c.usage)
	}
}

// apply and --check refuse a text of an older sealab whose realm has the
// member attrs, also an empty one, and change nothing.
func TestApplyRefusesTheMemberAttrs(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "runs=localhost/runs:dev")
	h.must(t, "realm", "new", "blog", "--bind", "/sealab.realm", "--bind", "/sealab.task", "--image", "runs")
	socket := h.realms + "/" + h.task(t, "blog") + "/sealab.sock"
	for _, attrs := range []string{`{"sealab.telemetry/facts":"enabled"}`, `{}`} {
		text := `{"protocol":"sealab.olix0r.net/realm/v1","realms":{` +
			`"read":{"images":{"runs":"runs"}},` +
			`"search":{"attrs":` + attrs + `,"images":{"runs":"runs"}}}}`
		for _, args := range [][]string{{"--check", "-"}, {"-"}} {
			code, out, errb := applyAt(socket, text, args...)
			wantRefusal(t, strings.Join(args, " ")+" of attrs "+attrs, code, out, errb, 1,
				"invalid_argument: standard input: realms.search.attrs: "+attrsRefusal, "")
		}
	}
	for _, realm := range []string{"blog/read", "blog/search"} {
		if code, _, _ := h.sealab("realm", "show", realm); code == 0 {
			t.Errorf("a refused apply made %s", realm)
		}
	}
}

// The old name of the attribute is an ordinary name, which the host does not
// hold.
func TestTheOldNameOfTheAttributeIsNoGrant(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	code, out, errb := h.sealab("realm", "new", "a", "--bind", "/sealab.telemetry.facts")
	wantRefusal(t, "new", code, out, errb, 1,
		"not_found: the host holds no name /sealab.telemetry.facts to bind; the host holds /sys/realm, /sys/service, /sys/task, /sys/version, /sys/volume", "")
}
