package cli

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

// realm bind with no realm named binds the caller's own realm: a name for a
// name that a daemon of a realm below serves.
func TestRealmBindWithNoRealmBindsTheCallersOwnRealm(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "daftpunk", "--bind", "/sys/realm", "--bind", "/sys/task", "--image", "runs")
	h.must(t, "realm", "new", "daftpunk/nest", "--image", "runs=runs")
	h.must(t, "daemon", "new", "inbox", "--realm", "daftpunk/nest", "--serve", "inbox", "runs", "--", "serve")
	id := h.task(t, "daftpunk")

	code, out, errb := h.in(id, "realm", "bind", "--bind", "/bot=./nest/inbox")
	if code != 0 {
		t.Fatalf("realm bind with no realm: exit %d, %s", code, errb)
	}
	wantLines(t, "realm bind with no realm", out, `/bot +.*`)
	wantLines(t, "realm show", h.must(t, "realm", "show", "daftpunk"), `/bot +.*`)

	code, _, errb = h.in(id, "realm", "bind", "--bind", "/more=./nest/missing")
	if code == 0 || !strings.Contains(errb, "not_found") || !strings.Contains(errb, "holds no served name missing") {
		t.Errorf("realm bind of a name that nothing serves: exit %d, %q", code, errb)
	}
	code, _, errb = h.in(id, "realm", "bind", "--bind", "/more=./nowhere/inbox")
	if code == 0 || !strings.Contains(errb, "no realm nowhere below it") {
		t.Errorf("realm bind of a realm that is not below: exit %d, %q", code, errb)
	}
	code, _, errb = h.sealab("realm", "bind", "--bind", "/bot=./nest/inbox")
	if code == 0 || !strings.Contains(errb, "not_found") || !strings.Contains(errb, "the host has no realm nest below it") {
		t.Errorf("realm bind on the host of a realm that is not directly below the root: exit %d, %q", code, errb)
	}
}

// realm bind with no realm prints the caller's own realm as realm show
// does: a task line, and no column SOURCE.
func TestRealmBindWithNoRealmPrintsTheCallersOwnRealm(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "daftpunk", "--bind", "/sys/realm", "--bind", "/sys/task", "--image", "runs")
	h.must(t, "realm", "new", "daftpunk/nest", "--image", "runs=runs")
	h.must(t, "daemon", "new", "inbox", "--realm", "daftpunk/nest", "--serve", "inbox", "runs", "--", "serve")
	id := h.task(t, "daftpunk")
	code, out, errb := h.in(id, "realm", "bind", "--bind", "/bot=./nest/inbox")
	if code != 0 {
		t.Fatalf("realm bind: exit %d: %s", code, errb)
	}
	_, show, _ := h.in(id, "realm", "show")
	if regexp.MustCompile(`SERVICE +PROTOCOL +SOURCE`).MatchString(out) || !strings.Contains(out, "task    "+id) {
		t.Errorf("realm bind with no realm:\n%s\nrealm show with no realm:\n%s", out, show)
	}
}

// The host brings a name up from two realms down: realm bind with a realm takes
// REALM/NAME2. A path reads no bind, so a bind through the name of the realm
// between is refused with the path to give, and the root takes that path.
func TestRealmBindBringsANameUpThroughTheRealmBetween(t *testing.T) {
	h, _ := servedHost(t)
	h.must(t, "realm", "new", "svc", "--image", "runs", "--bind", "/sys/task")
	h.must(t, "realm", "new", "svc/team", "--image", "runs", "--bind", "/sys/task")
	h.must(t, "daemon", "new", "mail", "--realm", "svc/team", "--serve", "inbox", "runs")
	wantLines(t, "realm bind svc", h.must(t, "realm", "bind", "svc", "--bind", "/up=./team/inbox"), `/up +.* +\./team/inbox`)
	code, _, errb := h.sealab("realm", "bind", "--bind", "/top=./svc/up")
	if want := "./svc/up meets the bind of /up of the realm svc, and a local path reads no bind: give ./svc/team/inbox"; code == 0 || !strings.Contains(errb, want) {
		t.Errorf("realm bind of the root through svc: exit %d, %q", code, errb)
	}
	wantLines(t, "realm bind of the root", h.must(t, "realm", "bind", "--bind", "/top=./svc/team/inbox"), `/top +.* +\./svc/team/inbox`)
}

// On the host, realm bind with no realm binds a name for the root, and prints
// its source. The commands of service take the name as any name of the host, and
// with --realm the name of a realm that leads to it.
func TestRealmBindOnTheHostGivesTheRootAName(t *testing.T) {
	h, _ := servedHost(t)
	wantLines(t, "realm bind on the host", h.must(t, "realm", "bind", "--bind", "/bot=./team/inbox"),
		`SERVICE +PROTOCOL +SOURCE`, `/bot +x.example/inbox/v1 +\./team/inbox`, `/sys +- +\./sys`)
	h.must(t, "realm", "new", "x", "--bind", "/mail=/bot", "--image", "runs")
	wantLines(t, "realm show", h.must(t, "realm", "show", "x"), `/mail +x.example/inbox/v1 +/team/inbox`)
	for _, c := range []struct {
		name  string
		realm []string
	}{{"bot", nil}, {"mail", []string{"--realm", "x"}}} {
		run := func(args ...string) string {
			return h.must(t, append(append([]string{"service"}, args...), c.realm...)...)
		}
		wantLines(t, "service list", run("list"), `/`+c.name+` +x.example/inbox/v1 +Say`)
		wantLines(t, "service describe", run("describe", c.name), `/`+c.name, `protocol x.example/inbox/v1`)
		if out := run("call", c.name+"/Say", "{}"); !strings.Contains(out, `"said"`) {
			t.Errorf("service call %s: %s", c.name, out)
		}
	}
	// The root did not bind inbox: the host describes it with --realm alone.
	h.must(t, "service", "describe", "inbox", "--realm", "team")
	if code, _, errb := h.sealab("service", "call", "inbox/Say", "{}"); code == 0 || !strings.Contains(errb, "the host holds no service inbox") {
		t.Errorf("service call of a name that the root did not bind: exit %d, %q", code, errb)
	}
	wantAbsent(t, "realm bind --exact on the host", h.must(t, "realm", "bind", "--exact", "--image", "runs=localhost/runs:dev"), "bot")
}

// On the host, realm bind with no realm gives the root words of each kind. A
// realm directly below takes them, and --image WORD is short for WORD=WORD
// there.
func TestRealmBindOnTheHostGivesTheRootWords(t *testing.T) {
	h := newTestHost(t)
	wantLines(t, "realm bind on the host", h.must(t, "realm", "bind", "--image", "base=localhost/sealab-base:dev", "--network", "inet=pasta", "--device", "gpu=nvidia.com/gpu=0"),
		`realm   the root`, `base +localhost/sealab-base:dev`, `inet +pasta`, `gpu +nvidia.com/gpu=0`)
	wantLines(t, "realm new", h.must(t, "realm", "new", "team", "--image", "base", "--network", "out=inet", "--device", "gpu"),
		`base +localhost/sealab-base:dev`, `out +pasta`, `gpu +nvidia.com/gpu=0`)
	code, _, errb := h.sealab("realm", "new", "other", "--image", "work=localhost/work:dev")
	if want := "on the host, run `sealab realm bind --image work=localhost/work:dev` first"; code != 1 || !strings.Contains(errb, want) {
		t.Errorf("realm new with a full name: exit %d, %q, want %q", code, errb, want)
	}
	code, _, errb = h.sealab("realm", "bind", "--exact")
	if code != 1 || !strings.Contains(errb, "the realm team below would lose") {
		t.Errorf("realm bind --exact without the words that a realm holds: exit %d, %q", code, errb)
	}
}

// On the host, realm show with no realm prints the root: its words with their
// sources, its names, and the volumes that the host offers. A name that the root
// binds has the source ./REALM/NAME, and so has the set /sys.
func TestRealmShowOnTheHostPrintsTheRoot(t *testing.T) {
	h, _ := servedHost(t)
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	h.runner.volumes = []string{"team.src"}
	h.must(t, "realm", "bind", "--bind", "/bot=./team/inbox", "--network", "inet=pasta", "--device", "gpu=nvidia.com/gpu=0")
	out := h.must(t, "realm", "show")
	wantLines(t, "realm show on the host", out, `realm   the root`,
		`SERVICE +PROTOCOL +SOURCE`, `/bot +x.example/inbox/v1 +\./team/inbox`, `/team.anthropic +anthropic.com/messages/v1 +\./zz/team.anthropic`, `/sys +- +\./sys`,
		`IMAGE +SOURCE`, `runs +localhost/runs:dev`, `NETWORK +SOURCE`, `inet +pasta`, `DEVICE +SOURCE`, `gpu +nvidia.com/gpu=0`, `VOLUME`, `team.src`)
	wantAbsent(t, "realm show on the host", out, "limits", "PATH")
	var shown realmOut
	if err := json.Unmarshal([]byte(h.must(t, "realm", "show", "--json")), &shown); err != nil || len(shown.Images) != 1 || shown.Images[0] != (imageOut{Image: "runs", Source: "localhost/runs:dev"}) || len(shown.Volumes) != 1 || shown.Volumes[0].Source != "team.src" {
		t.Errorf("realm show --json on the host gives %+v, %v", shown, err)
	}
}

// On the host, realm show marks a name whose service does not answer.
func TestRealmShowOnTheHostMarksANameThatDoesNotAnswer(t *testing.T) {
	h, _ := servedHost(t)
	h.must(t, "realm", "bind", "--bind", "/bot=./team/inbox")
	h.must(t, "realm", "remove", "team")
	wantLines(t, "realm show on the host", h.must(t, "realm", "show"), `/bot +does not answer +\./team/inbox`)
}

// realm show NAME marks a broken bind that leads to no name of the caller's.
func TestRealmShowMarksABrokenBindThatLeadsToNoNameOfTheCaller(t *testing.T) {
	h, _ := servedHost(t)
	h.must(t, "realm", "new", "box")
	h.must(t, "realm", "new", "box/g")
	h.must(t, "realm", "bind", "box", "--bind", "/svc=./g")
	h.must(t, "realm", "new", "box/a", "--bind", "/git=/svc/git")
	wantLines(t, "realm show box/a", h.must(t, "realm", "show", "box/a"), `/git +does not answer +\S+`)
}

// hiddenBindHost has box/a, whose bind /s/more is below /s, which leads to a
// server since box moved /svc there.
func hiddenBindHost(t *testing.T) *testHost {
	t.Helper()
	h, _ := servedHost(t)
	h.must(t, "realm", "bind", "--bind", "/set=./team")
	h.must(t, "realm", "new", "box", "--bind", "/svc=/set", "--bind", "/dir=/set")
	h.must(t, "realm", "new", "box/a", "--bind", "/s=/svc", "--bind", "/s/more=/dir/inbox")
	h.must(t, "realm", "bind", "box", "--bind", "/svc=/set/inbox")
	return h
}

// realm show NAME marks a bind that is below a server, though the name that it
// leads to answers.
func TestRealmShowMarksABindThatIsBelowAServer(t *testing.T) {
	h := hiddenBindHost(t)
	out := h.must(t, "realm", "show", "box/a")
	wantLines(t, "realm show box/a", out, `/s/more +does not answer +\S+`, `/s +x.example/inbox/v1 +\S+`)
}

// service list --realm has no entry for a broken bind, as List of /sys/service
// in the realm has none. A stopped daemon keeps its entry.
func TestServiceListOfARealmLeavesOutABrokenBind(t *testing.T) {
	h := hiddenBindHost(t)
	out := h.must(t, "service", "list", "--realm", "box/a")
	wantLines(t, "service list --realm box/a", out, `/s +x.example/inbox/v1 +Say`)
	wantAbsent(t, "service list --realm box/a", out, "/s/more")
	wantAbsent(t, "service list --realm box/a --json", h.must(t, "service", "list", "--realm", "box/a", "--json"), "/s/more")
	h.must(t, "daemon", "stop", "inbox", "--realm", "team")
	out = h.must(t, "service", "list", "--realm", "box/a")
	wantLines(t, "service list --realm box/a with a stopped daemon", out, `/s +does not answer: .*`)
	wantAbsent(t, "service list --realm box/a with a stopped daemon", out, "/s/more")
}
