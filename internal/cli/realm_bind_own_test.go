package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// realm bind with no realm named binds the caller's own realm: a name for a
// name that a daemon of a realm below serves.
func TestRealmBindWithNoRealmBindsTheCallersOwnRealm(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "daftpunk", "--bind", "sealab.realm", "--bind", "sealab.task", "--image", "runs")
	h.must(t, "realm", "new", "daftpunk/nest", "--image", "runs=runs")
	h.must(t, "daemon", "new", "inbox", "--realm", "daftpunk/nest", "--serve", "inbox", "runs", "--", "serve")
	id := h.task(t, "daftpunk")

	code, out, errb := h.in(id, "realm", "bind", "--bind", "bot=nest/inbox")
	if code != 0 {
		t.Fatalf("realm bind with no realm: exit %d, %s", code, errb)
	}
	wantLines(t, "realm bind with no realm", out, `/bot +.*`)
	wantLines(t, "realm show", h.must(t, "realm", "show", "daftpunk"), `/bot +.*`)

	code, _, errb = h.in(id, "realm", "bind", "--bind", "more=nest/missing")
	if code == 0 || !strings.Contains(errb, "not_found") || !strings.Contains(errb, "holds no served name missing") {
		t.Errorf("realm bind of a name that nothing serves: exit %d, %q", code, errb)
	}
	code, _, errb = h.in(id, "realm", "bind", "--bind", "more=nowhere/inbox")
	if code == 0 || !strings.Contains(errb, "no realm nowhere below it") {
		t.Errorf("realm bind of a realm that is not below: exit %d, %q", code, errb)
	}
	code, _, errb = h.sealab("realm", "bind", "--bind", "bot=nest/inbox")
	if code == 0 || !strings.Contains(errb, "not_found") || !strings.Contains(errb, "the host has no realm nest below it") {
		t.Errorf("realm bind on the host of a realm that is not directly below the root: exit %d, %q", code, errb)
	}
}

// realm bind with no realm prints the caller's own realm as realm show
// does: a task line, and no column SOURCE.
func TestRealmBindWithNoRealmPrintsTheCallersOwnRealm(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "daftpunk", "--bind", "sealab.realm", "--bind", "sealab.task", "--image", "runs")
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

// The host brings a name up from two realms down: realm bind with a realm takes
// REALM/NAME2. A path reads no bind, so a bind through the name of the realm
// between is refused with the path to give, and the root takes that path.
func TestRealmBindBringsANameUpThroughTheRealmBetween(t *testing.T) {
	h, _ := servedHost(t)
	h.must(t, "realm", "new", "svc", "--image", "runs", "--bind", "sealab.task")
	h.must(t, "realm", "new", "svc/team", "--image", "runs", "--bind", "sealab.task")
	h.must(t, "daemon", "new", "mail", "--realm", "svc/team", "--serve", "inbox", "runs")
	wantLines(t, "realm bind svc", h.must(t, "realm", "bind", "svc", "--bind", "up=team/inbox"), `/up +.* +\./team/inbox`)
	code, _, errb := h.sealab("realm", "bind", "--bind", "top=svc/up")
	if want := "./svc/up meets the bind of /up of the realm svc, and a local path reads no bind: give ./svc/team/inbox"; code == 0 || !strings.Contains(errb, want) {
		t.Errorf("realm bind of the root through svc: exit %d, %q", code, errb)
	}
	wantLines(t, "realm bind of the root", h.must(t, "realm", "bind", "--bind", "top=./svc/team/inbox"), `/top +.* +\./svc/team/inbox`)
}

// On the host, realm bind with no realm binds a name for the root, and prints
// its source. The commands of service take the name as any name of the host, and
// with --realm the name of a realm that leads to it.
func TestRealmBindOnTheHostGivesTheRootAName(t *testing.T) {
	h, _ := servedHost(t)
	wantLines(t, "realm bind on the host", h.must(t, "realm", "bind", "--bind", "bot=team/inbox"),
		`SERVICE +PROTOCOL +SOURCE`, `/bot +x.example/inbox/v1 +\./team/inbox`, `/sys/task +sealab.olix0r.net/task/v1 +-`)
	h.must(t, "realm", "new", "x", "--bind", "mail=bot", "--image", "runs")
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
// binds has the source REALM/NAME, and a name of the host has none.
func TestRealmShowOnTheHostPrintsTheRoot(t *testing.T) {
	h, _ := servedHost(t)
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	h.runner.volumes = []string{"team.src"}
	h.must(t, "realm", "bind", "--bind", "bot=team/inbox", "--network", "inet=pasta", "--device", "gpu=nvidia.com/gpu=0")
	out := h.must(t, "realm", "show")
	wantLines(t, "realm show on the host", out, `realm   the root`,
		`SERVICE +PROTOCOL +SOURCE`, `/bot +x.example/inbox/v1 +\./team/inbox`, `/team.anthropic +anthropic.com/messages/v1 +-`,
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
	h.must(t, "realm", "bind", "--bind", "bot=team/inbox")
	h.must(t, "realm", "remove", "team")
	wantLines(t, "realm show on the host", h.must(t, "realm", "show"), `/bot +does not answer +\./team/inbox`)
}

// The helps and the guide say what the root holds, how the host gives it, and what --exact
// takes from it.
func TestTheHelpsAndTheGuideSayWhatTheRootHolds(t *testing.T) {
	_, realm, _ := run("skill", "realm")
	for _, c := range []struct{ name, text, want string }{
		{"realm new", realmNewHelp, `is a word of the realm above. For a top-level realm it is a word of the root, which "sealab realm bind" with no NAME gives on the host.`},
		{"realm new", realmNewHelp, "sealab realm new team --image agent --image tools=base"},
		{"realm bind", realmBindHelp, "So is one that leads a word to the same thing of the host."},
		{"realm bind", realmBindHelp, "sealab realm bind --image base=localhost/sealab-base:dev"},
		{"realm bind", realmBindHelp, "For the root, SOURCE is the full name of an image"},
		{"realm bind", realmBindHelp, "In a task it takes only --bind and --exact, and --exact takes only such names away."},
		{"realm bind", realmBindHelp, "A change of a word is refused while a task runs, or a daemon is not stopped, in a realm that holds it."},
		{"realm bind", realmBindHelp, "So --exact with only --bind takes each word too, and is refused while a realm holds one."},
		{"realm show", realmShowHelp, "On the host: the root, with its words and their sources, its names, its attributes and the volumes that the host offers."},
		{"the realm topic", realm, "A top-level realm takes the root's: on the host, `sealab realm bind --image WORD=FULL_NAME` gives one."},
	} {
		if !strings.Contains(unbroken(c.text), unbroken(c.want)) {
			t.Errorf("%s does not say %q", c.name, c.want)
		}
	}
}

// realmExample is a command that makes or changes a realm with a name, on one
// line of a text whose continued lines are joined.
var realmExample = regexp.MustCompile(`sealab realm (?:new|bind) .*`)

// hostSource is an image, a network or a device whose source has not the form
// of a word.
var hostSource = regexp.MustCompile(`--(?:image|network|device) "?[a-z0-9-]+=(?:[^ "]*[/:=$]|pasta\b)`)

// Each example of the documents and of the demos that names a realm gives it
// words, and only one that names none, which gives the root its words, has a
// source of the host.
func TestNoExampleGivesARealmASourceOfTheHost(t *testing.T) {
	files, err := filepath.Glob("../../docs/reference/*.md")
	if err != nil || len(files) == 0 {
		t.Fatalf("no reference: %v", err)
	}
	files = append(files, "../../README.md", "../../docs/realm-contract.md", "../../docs/team/README.md", "../../demo/demo.sh", "../../demo/ectoslavia.sh")
	given := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		text := regexp.MustCompile(`\\+\n\s*`).ReplaceAllString(string(b), " ")
		for _, line := range realmExample.FindAllString(text, -1) {
			// The text of a refusal, and prose that quotes a refused command.
			if !hostSource.MatchString(line) || strings.Contains(line, "is refused") {
				continue
			}
			if !strings.HasPrefix(line, "sealab realm bind --") {
				t.Errorf("%s gives a realm a source of the host: %s", f, line)
				continue
			}
			given++
		}
	}
	if given == 0 {
		t.Error("no example gives the root a word")
	}
}

// modelByName is a bind of a harness's service at a path that is not the path
// of its kind.
var modelByName = regexp.MustCompile(`(?:--bind |\bbind\.)/?(?:anthropic|openai|antigravity)\b.*`)

// Each example of the documents and of the helps that gives a realm a model
// binds it at /model/KIND, where the proxy of a harness looks first.
func TestEachExampleBindsAModelAtThePathOfItsKind(t *testing.T) {
	files, err := filepath.Glob("../../docs/reference/*.md")
	if err != nil || len(files) == 0 {
		t.Fatalf("no reference: %v", err)
	}
	texts := map[string]string{}
	for _, f := range append(files, "../../README.md", "../../docs/realm-contract.md", "../../docs/team/README.md") {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		texts[f] = string(b)
	}
	for _, noun := range nounOrder {
		for _, v := range nouns[noun] {
			texts["the help of "+v.name()] = v.help
		}
	}
	for name, text := range texts {
		for _, line := range modelByName.FindAllString(text, -1) {
			t.Errorf("%s binds a model by a name of its own: %s", name, line)
		}
	}
}
