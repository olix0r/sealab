package cli

import (
	"strings"
	"testing"
)

const factsAttr = "sealab.telemetry/facts=enabled"

// --attr lends an attribute, and Show and its text give it.
func TestTheAttrFlag(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "runs=localhost/runs:dev")
	const line = `attrs +sealab\.telemetry/facts=enabled`
	wantLines(t, "realm show of the root", h.must(t, "realm", "show"), line)
	wantLines(t, "realm new", h.must(t, "realm", "new", "a", "--attr", factsAttr, "--bind", "sealab.realm", "--bind", "sealab.task", "--image", "runs"), line)
	wantLines(t, "realm show", h.must(t, "realm", "show", "a"), line)
	h.must(t, "realm", "new", "b", "--image", "runs")
	wantAbsent(t, "a realm with no attribute", h.must(t, "realm", "show", "b"), "attrs")
	wantLines(t, "realm bind", h.must(t, "realm", "bind", "b", "--attr", factsAttr), line)
	wantAbsent(t, "an exact realm bind", h.must(t, "realm", "bind", "b", "--exact", "--image", "runs"), "attrs")
	// The old name stays valid.
	wantLines(t, "the old name", h.must(t, "realm", "bind", "b", "--bind", "sealab.telemetry.facts"), line)

	// In a task, with and without --json.
	id := h.task(t, "a")
	code, out, errb := h.in(id, "realm", "show")
	if code != 0 {
		t.Fatalf("realm show in a task: exit %d, %q", code, errb)
	}
	wantLines(t, "realm show in a task", out, line)
	if code, out, errb = h.in(id, "realm", "show", "--json"); code != 0 || !strings.Contains(out, `"attrs":{"sealab.telemetry/facts":"enabled"}`) {
		t.Errorf("realm show --json in a task: exit %d, %q, %q", code, out, errb)
	}
	// A realm that holds the attribute holds the old name, so a refusal of a
	// New names the other source alone.
	code, out, errb = h.in(id, "realm", "new", "c", "--bind", "sealab.telemetry.facts", "--bind", "nosuch")
	wantRefusal(t, "the old name beside a name that is not there", code, out, errb, 1,
		"not_found: the caller holds no name nosuch to bind; the caller holds /sealab.realm, /sealab.task", "")
	code, out, errb = h.sealab("realm", "new", "d", "--bind", "sealab.telemetry.facts", "--bind", "nosuch")
	wantRefusal(t, "the same on the host", code, out, errb, 1,
		"not_found: the host holds no name nosuch to bind; the host holds /sealab.realm, /sealab.task, /sealab.volume", "")

	for _, c := range []struct{ value, message string }{
		{"sealab.telemetry/facts", `--attr "sealab.telemetry/facts" is not KEY=VALUE`},
		{"=enabled", `--attr "=enabled" is not KEY=VALUE`},
	} {
		code, out, errb := h.sealab("realm", "new", "e", "--attr", c.value)
		wantRefusal(t, c.value, code, out, errb, 2, "invalid_argument: "+c.message, usageOf(realmNewHelp))
	}
	code, out, errb = h.sealab("realm", "new", "e", "--attr", factsAttr, "--attr", factsAttr)
	wantRefusal(t, "a key twice", code, out, errb, 2, "invalid_argument: --attr gives the key sealab.telemetry/facts twice", usageOf(realmNewHelp))
}

// attrsHost makes the realm blog, which holds the attribute, with a task and a
// stated realm search.
func attrsHost(t *testing.T) (*testHost, string) {
	t.Helper()
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "runs=localhost/runs:dev")
	h.must(t, "realm", "new", "blog", "--bind", "sealab.realm", "--bind", "sealab.task", "--attr", factsAttr, "--image", "runs")
	id := h.task(t, "blog")
	if code, _, errb := h.in(id, "realm", "new", "search", "--attr", factsAttr); code != 0 {
		t.Fatalf("realm new: exit %d, %q", code, errb)
	}
	return h, id
}

// A text gives attrs, and one that binds the old name states the attribute.
func TestApplyOfAttributes(t *testing.T) {
	t.Parallel()
	h, id := attrsHost(t)
	socket := h.realms + "/" + id + "/sealab.sock"
	code, printed, errb := applyAt(socket, "", "--print")
	if code != 0 || !strings.Contains(printed, `"attrs": {`) || strings.Contains(printed, "sealab.telemetry.facts") {
		t.Fatalf("apply --print: exit %d, %q\n%s", code, errb, printed)
	}
	text := func(members string) string {
		return `{"protocol":"sealab.olix0r.net/realm/v1","realms":{"search":{` + members + `}}}`
	}
	for _, members := range []string{
		`"attrs":{"sealab.telemetry/facts":"enabled"}`,
		`"bind":["sealab.telemetry.facts"]`,
		`"bind":{"sealab.telemetry.facts":"sealab.telemetry.facts"}`,
	} {
		if code, out, errb := applyAt(socket, text(members), "--check", "-"); code != 0 || out != "" {
			t.Errorf("--check of %s: exit %d, %q, %q", members, code, out, errb)
		}
	}
	if code, out, _ := applyAt(socket, text(""), "--check", "-"); code != differsStatus || !strings.Contains(out, "attr search sealab.telemetry/facts: not stated") {
		t.Errorf("--check of a text without it: exit %d, %q", code, out)
	}
	// Apply takes the attribute away, and gives it by the old name.
	apply := func(members string) string {
		var out, errb strings.Builder
		if code := Run([]string{"realm", "apply", "-"}, strings.NewReader(text(members)), &out, &errb, at(socket)); code != 0 {
			t.Fatalf("apply of %q: exit %d, %q, %q", members, code, out.String(), errb.String())
		}
		return out.String()
	}
	apply("")
	wantAbsent(t, "after an apply without it", h.must(t, "realm", "show", "blog/search"), "attrs")
	apply(`"bind":["sealab.telemetry.facts"]`)
	wantLines(t, "after an apply with the old name", h.must(t, "realm", "show", "blog/search"), `attrs +sealab\.telemetry/facts=enabled`)
	if out := apply(`"bind":["sealab.telemetry.facts"]`); out != "" {
		t.Errorf("a second apply reports %q", out)
	}
}

// A text that needs an attribute that the realm lacks changes nothing.
func TestApplyNeedsTheAttributesThatItLends(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "runs=localhost/runs:dev")
	h.must(t, "realm", "new", "dev", "--bind", "sealab.realm", "--bind", "sealab.task", "--image", "runs")
	id := h.task(t, "dev")
	var out, errb strings.Builder
	text := `{"protocol":"sealab.olix0r.net/realm/v1","realms":{"a":{"attrs":{"sealab.telemetry/facts":"enabled"}}}}`
	code := Run([]string{"realm", "apply", "-"}, strings.NewReader(text), &out, &errb, at(h.realms+"/"+id+"/sealab.sock"))
	wantRefusal(t, "apply", code, out.String(), errb.String(), 1,
		`not_found: apply changed nothing, because the realm lacks what the text needs: realms.a.attrs["sealab.telemetry/facts"]: the attribute sealab.telemetry/facts=enabled`, "")
}

// A key or a value that the Linker does not know is a wrong argument, as for New
// and Bind, and not an attribute that the realm lacks.
func TestApplyRefusesAnAttributeThatTheLinkerDoesNotKnow(t *testing.T) {
	t.Parallel()
	h, id := attrsHost(t)
	socket := h.realms + "/" + id + "/sealab.sock"
	for _, c := range []struct{ attr, message string }{
		{`"sealab.telemetry/nosuch":"enabled"`, `attrs gives "sealab.telemetry/nosuch", which is no attribute that the system knows`},
		{`"sealab.telemetry/facts":"disabled"`, `attrs gives sealab.telemetry/facts="disabled", and its one value is enabled`},
		{`"facts":"enabled"`, `attrs gives "facts", which is not the key of an attribute: the dotted name of its owner, a "/" and one word`},
	} {
		text := `{"protocol":"sealab.olix0r.net/realm/v1","realms":{"search":{"attrs":{` + c.attr + `}}}}`
		code, out, errb := applyAt(socket, text, "-")
		wantRefusal(t, c.attr, code, out, errb, 1, "invalid_argument: apply changed nothing: realms.search: "+c.message, "")
	}
}
