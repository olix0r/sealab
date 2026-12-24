package cli

import (
	"strings"
	"testing"
)

// The help texts and the guide state an inward name as a path.
func TestTheHelpsAndTheGuideStateAnInwardNameAsAPath(t *testing.T) {
	_, realm, _ := run("skill", "realm")
	_, team, _ := run("skill", "team")
	for _, c := range []struct{ where, text, says string }{
		{"realm bind", realmBindHelp, "SOURCE is REALM/.../NAME2, a path down to a realm that serves NAME2."},
		{"realm bind", realmBindHelp, "A local path reads no bind."},
		{"realm bind", realmBindHelp, "With NAME, the path starts below NAME."},
		{"realm bind", realmBindHelp, "sealab realm bind --bind bot=svc/bot/inbox"},
		{"realm show", realmShowHelp, "./REALM/.../NAME for an inward name"},
		{"view service", viewServiceHelp, "REALM/.../NAME behind it"},
		{"the realm topic", realm, "that were bound inward from below."},
		{"the realm topic", realm, "`sealab realm bind --bind SERVICE=REALM/.../SERVED`, each REALM directly below the one before."},
		{"the realm topic", realm, "`--bind SERVICE=REALM/.../SERVED`, which adds"},
		{"the team topic", team, "a task binds SERVED of a realm below: `sealab realm bind --bind SERVICE=REALM/.../SERVED`."},
	} {
		if !strings.Contains(strings.Join(strings.Fields(c.text), " "), c.says) {
			t.Errorf("%s does not say %q", c.where, c.says)
		}
	}
}

// realm bind REALM of a path that leads nowhere gives the Linker's answer, which
// names the missing part: the path is read in REALM, not in the realm above it.
func TestRealmBindOfAPathNamesTheMissingPart(t *testing.T) {
	h, _ := servedHost(t)
	h.must(t, "realm", "new", "svc", "--image", "runs", "--bind", "sealab.task", "--bind", "sealab.realm")
	h.must(t, "realm", "new", "svc/bsky", "--image", "runs", "--bind", "sealab.task", "--bind", "sealab.realm")
	h.must(t, "realm", "new", "svc/bsky/read", "--image", "runs", "--bind", "sealab.task")
	h.must(t, "daemon", "new", "api", "--realm", "svc/bsky/read", "--serve", "api", "runs")
	for source, says := range map[string]string{
		"bsky/gone/api":     "the realm bsky has no realm gone below it",
		"bsky/read/missing": "the realm bsky/read holds no served name missing",
		"gone/api":          "the realm has no realm gone below it",
	} {
		code, out, errb := h.sealab("realm", "bind", "svc", "--bind", "x="+source)
		if code != 1 || !strings.Contains(errb, "not_found") || !strings.Contains(errb, says) {
			t.Errorf("realm bind svc --bind x=%s: exit %d, %q%q, want %q", source, code, out, errb, says)
		}
	}
}

// The help of view service says for which names the view shows no call.
func TestTheHelpOfViewServiceNamesTheServicesWithNoSpans(t *testing.T) {
	const says = "Calls of sealab.realm, sealab.volume or sealab.telemetry.write make no span, so their views show none."
	if !strings.Contains(strings.Join(strings.Fields(viewServiceHelp), " "), says) {
		t.Errorf("the help of view service does not say %q", says)
	}
}
