package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

// The helps of the two commands that take a local path say that the path reads
// no bind.
func TestTheHelpsSayThatALocalPathReadsNoBind(t *testing.T) {
	_, newHelp, _ := run("realm", "new", "--help")
	_, bindHelp, _ := run("realm", "bind", "--help")
	for what, text := range map[string]string{"realm new": newHelp, "realm bind": bindHelp} {
		if !strings.Contains(strings.Join(strings.Fields(text), " "), "ocal path reads no bind") {
			t.Errorf("%s does not say that a local path reads no bind", what)
		}
	}
}

// realm apply gives the refusal of a local path that lands on a bind, with the
// path to give.
func TestRealmApplyRefusesALocalPathThatLandsOnABind(t *testing.T) {
	h, _ := servedHost(t)
	h.must(t, "realm", "new", "svc", "--image", "runs", "--bind", "sealab.task", "--bind", "sealab.realm")
	h.must(t, "realm", "new", "svc/team", "--image", "runs", "--bind", "sealab.task")
	h.must(t, "daemon", "new", "mail", "--realm", "svc/team", "--serve", "inbox", "runs")
	h.must(t, "realm", "bind", "svc", "--bind", "c=./team")
	text := `{"protocol":"sealab.olix0r.net/realm/v1","realms":{"top":{"bind":{"/z":"./c/inbox"},"images":{"runs":"runs"}}}}`
	code, out, errb := applyAt(filepath.Join(h.realms, h.task(t, "svc"), "sealab.sock"), text, "-")
	if want := "./c/inbox meets the bind of /c, and a local path reads no bind: give ./team/inbox"; code == 0 || !strings.Contains(errb, want) {
		t.Errorf("realm apply: exit %d, %q%q", code, out, errb)
	}
}
