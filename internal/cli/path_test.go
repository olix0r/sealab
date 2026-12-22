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
		{"realm bind", realmBindHelp, "SOURCE is REALM/.../NAME2, a path down to a realm that serves NAME2 or took it so."},
		{"realm bind", realmBindHelp, "With NAME, the path starts below NAME."},
		{"realm bind", realmBindHelp, "sealab realm bind --bind bot=svc/bot/inbox"},
		{"realm show", realmShowHelp, "REALM/.../NAME for an inward name"},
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
