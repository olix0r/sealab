package cli

import (
	"strings"
	"testing"
)

// On the host, list and describe with --realm read a set that a realm holds
// from the realm above, and say of a path that they cannot read only what is
// true.
func TestServiceWithRealmOnTheHostReadsASetThatIsHeldFromAbove(t *testing.T) {
	h, _ := servedHost(t)
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	h.must(t, "realm", "new", "p", "--bind", "/m/a=/team.anthropic", "--bind", "/m/s=./team/inbox", "--image", "runs")
	h.must(t, "realm", "new", "p/d", "--bind", "/m", "--image", "runs=runs")
	wantLines(t, "service list", h.must(t, "service", "list", "--realm", "p/d"), `/m +a set +-`)
	wantLines(t, "describe the set", h.must(t, "service", "describe", "--realm", "p/d", "/m"), `/m`, ` +/m/a +.*`, ` +/m/s +x\.example/inbox/v1`)
	wantLines(t, "describe a server below it", h.must(t, "service", "describe", "--realm", "p/d", "/m/s"), `.*A server of the tests\.`)
	wantLines(t, "describe an endpoint below it", h.must(t, "service", "describe", "--realm", "p/d", "/m/s/Say"), `.*Says it\.`)
	for _, args := range [][]string{
		{"service", "describe", "--realm", "p/d", "/m/a"},
		{"service", "call", "--realm", "p/d", "/m/a/Messages", "{}"},
	} {
		code, out, errb := h.sealab(args...)
		if code == 0 || !strings.Contains(errb, "/m/a of the realm p/d leads to a service of the host that --realm does not read") {
			t.Errorf("%v: exit %d, %q%q", args, code, out, errb)
		}
	}
	code, out, errb := h.sealab("service", "describe", "--realm", "p/d", "/m/none")
	if code == 0 || !strings.Contains(errb, "the realm p/d holds no name /m/none") {
		t.Errorf("describe of no path: exit %d, %q%q", code, out, errb)
	}
}

// realm apply --print keeps a bind whose two sides are one, and --check agrees.
func TestRealmApplyPrintKeepsABindWhoseSidesAreOne(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "o", "--bind", "/sealab.realm", "--bind", "/sealab.task", "--image", "runs")
	h.must(t, "realm", "new", "o/r", "--image", "runs=runs")
	h.must(t, "daemon", "new", "q", "--realm", "o/r", "--serve", "q", "runs", "--", "serve")
	id := h.task(t, "o")
	if code, out, errb := h.in(id, "realm", "bind", "--bind", "/svc=./r"); code != 0 {
		t.Fatalf("realm bind: exit %d, %q%q", code, out, errb)
	}
	if code, out, errb := h.in(id, "realm", "bind", "--bind", "/r=./r"); code != 0 {
		t.Fatalf("realm bind: exit %d, %q%q", code, out, errb)
	}
	code, out, errb := h.in(id, "realm", "apply", "--print")
	if code != 0 || errb != "" || !strings.Contains(out, `"/r": "./r"`) {
		t.Fatalf("--print: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	if code, checked, errb := h.inWith(out, id, "realm", "apply", "--check", "-"); code != 0 || checked != "" {
		t.Errorf("--check of the printed text: exit %d, %q%q", code, checked, errb)
	}
}
