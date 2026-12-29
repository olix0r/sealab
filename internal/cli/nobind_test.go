package cli

import (
	"path/filepath"
	"strings"
	"testing"
)

// realm apply gives the refusal of a local path that lands on a bind, with the
// path to give.
func TestRealmApplyRefusesALocalPathThatLandsOnABind(t *testing.T) {
	h, _ := servedHost(t)
	h.must(t, "realm", "new", "svc", "--bind", "/sys/service", "--image", "runs", "--bind", "/sealab.task", "--bind", "/sealab.realm")
	h.must(t, "realm", "new", "svc/team", "--bind", "/sys/service", "--image", "runs", "--bind", "/sealab.task")
	h.must(t, "daemon", "new", "mail", "--realm", "svc/team", "--serve", "inbox", "runs")
	h.must(t, "realm", "bind", "svc", "--bind", "/c=./team")
	text := `{"protocol":"sealab.olix0r.net/realm/v1","realms":{"top":{"bind":{"/z":"./c/inbox"},"images":{"runs":"runs"}}}}`
	code, out, errb := applyAt(filepath.Join(h.realms, h.task(t, "svc"), "sealab.sock"), text, "-")
	if want := "./c/inbox meets the bind of /c, and a local path reads no bind: give ./team/inbox"; code == 0 || !strings.Contains(errb, want) {
		t.Errorf("realm apply: exit %d, %q%q", code, out, errb)
	}
}
