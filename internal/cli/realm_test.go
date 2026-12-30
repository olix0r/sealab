package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// wantLines fails the test unless out matches each pattern, a line each.
func wantLines(t *testing.T, what, out string, patterns ...string) {
	t.Helper()
	for _, p := range patterns {
		if !regexp.MustCompile("(?m)^" + p + "$").MatchString(out) {
			t.Errorf("%s lacks the line %q:\n%s", what, p, out)
		}
	}
}

// wantAbsent fails the test when out holds one of the texts.
func wantAbsent(t *testing.T, what, out string, texts ...string) {
	t.Helper()
	for _, x := range texts {
		if strings.Contains(out, x) {
			t.Errorf("%s holds %q:\n%s", what, x, out)
		}
	}
}

const realmHeader = "REALM  ID  HOLDS  RUNNING  ENDED\n"

// wantRefusal fails the test unless the command exited with code and printed
// exactly the error line on standard error, and after it the usage of the
// command when usage is not empty, and nothing on standard output.
func wantRefusal(t *testing.T, what string, code int, out, errb string, wantCode int, line, usage string) {
	t.Helper()
	want := "sealab: " + line + "\n"
	if usage != "" {
		want += "\nUsage:\n" + usage
	}
	if code != wantCode || out != "" || errb != want {
		t.Errorf("%s: exit %d, stdout %q\nstderr: %q\nwant:   %q", what, code, out, errb, want)
	}
}

func TestRealmVerbsOnTheHost(t *testing.T) {
	h := newTestHost(t)
	if out := h.must(t, "realm", "list"); out != realmHeader {
		t.Errorf("realm list of none:\n%s", out)
	}
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	stopOther := h.serve(t, "team.other", "example.org/other/v1")

	out := h.must(t, "realm", "new", "daftpunk", "--bind", "/anthropic=/team.anthropic", "--bind", "/sealab.task", "--memory", "1G", "--image", "runs")
	wantLines(t, "realm new", out,
		`realm   daftpunk`, `id      [a-z0-9]{8}`, `limits  memory 1G, processes 512, cpus -, live -`,
		`SERVICE +PROTOCOL +SOURCE`, `/anthropic +anthropic\.com/messages/v1 +/zz/team\.anthropic`, `/sys/task +sealab\.olix0r\.net/task/v1 +/sys/task`)
	wantAbsent(t, "realm new", out, "run a task in it", "LEADS TO")
	out = h.must(t, "realm", "new", "daftpunk/helper", "--bind", "/anthropic", "--processes", "128", "--image", "runs")
	wantLines(t, "realm new below", out, `realm   daftpunk/helper`, `limits  memory -, processes 128, cpus -, live -`, `/anthropic +anthropic\.com/messages/v1 +/zz/team\.anthropic`)

	out = h.must(t, "realm", "list")
	wantLines(t, "realm list", out, `REALM +ID +HOLDS +RUNNING +ENDED`,
		`daftpunk +[a-z0-9]{8} +/anthropic, /sys/task +0 +0`, `daftpunk/helper +[a-z0-9]{8} +/anthropic +0 +0`)
	wantAbsent(t, "realm list", out, "From the host", "The realms that you made")
	out = h.must(t, "realm", "list", "--realm", "daftpunk/helper")
	if strings.Contains(out, "sealab.task") || !strings.Contains(out, "daftpunk/helper") {
		t.Errorf("realm list --realm keeps another realm:\n%s", out)
	}

	out = h.must(t, "realm", "bind", "daftpunk", "--bind", "/other=/team.other")
	wantLines(t, "realm bind", out, `SERVICE +PROTOCOL +SOURCE`, `/other +example\.org/other/v1 +/zz/team\.other`, `/anthropic +anthropic\.com/messages/v1 +/zz/team\.anthropic`)

	id := h.task(t, "daftpunk", "--label", "build")
	out = h.must(t, "realm", "show", "daftpunk")
	wantLines(t, "realm show", out, `realm   daftpunk`, `limits  memory 1G, processes 512, cpus -, live -`, `/other +example\.org/other/v1 +/zz/team\.other`,
		`TASK +LABEL +IMAGE +STATE +STATUS`, id+` +build +runs +running +-`)
	// A name whose service does not answer is marked.
	stopOther()
	out = h.must(t, "realm", "show", "--realm", "daftpunk")
	wantLines(t, "realm show of a service that is down", out, `/other +does not answer +/zz/team\.other`, `/anthropic +anthropic\.com/messages/v1 +/zz/team\.anthropic`)

	h.runner.end(id, 0, "done\n")
	h.must(t, "task", "wait", id)
	h.task(t, "daftpunk/helper")
	out = h.must(t, "realm", "remove", "daftpunk")
	if out != "realm daftpunk removed\n" {
		t.Errorf("realm remove: %q", out)
	}
	wantAbsent(t, "after the removal", h.must(t, "realm", "list"), "daftpunk")
}

// A realm gets images at New and Bind, and Show lists each word with its full
// name.
func TestARealmGivesItsImagesToTheTasksThatRunByTheirWords(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "agent=localhost/sealab-agent:dev")
	out := h.must(t, "realm", "new", "dev", "--image", "agent")
	wantLines(t, "realm new", out, `IMAGE +SOURCE`, `agent +localhost/sealab-agent:dev`)
	h.must(t, "realm", "bind", "--image", "base=localhost/sealab-base:dev")
	out = h.must(t, "realm", "bind", "dev", "--image", "base")
	wantLines(t, "realm bind", out, `base +localhost/sealab-base:dev`, `agent +localhost/sealab-agent:dev`)
	out = h.must(t, "realm", "show", "dev")
	wantLines(t, "realm show", out, `IMAGE +SOURCE`, `base +localhost/sealab-base:dev`)
	var shown struct {
		Images []struct{ Image, Source, Given string }
	}
	if err := json.Unmarshal([]byte(h.must(t, "realm", "show", "dev", "--json")), &shown); err != nil || len(shown.Images) != 2 || shown.Images[0].Source != "localhost/sealab-agent:dev" || shown.Images[0].Given != "agent" || shown.Images[1].Image != "base" {
		t.Errorf("realm show --json: %+v, %v", shown, err)
	}
	if out := h.must(t, "realm", "new", "bare"); strings.Contains(out, "IMAGE") {
		t.Errorf("a realm with no image prints a table of images:\n%s", out)
	}
}

// --image WORD is short for --image WORD=WORD, and each --image adds a word.
func TestARealmTakesImagesByWordAndByRepeatedFlags(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "agent=localhost/sealab-agent:dev")
	h.must(t, "realm", "new", "dev", "--image", "agent")
	out := h.must(t, "realm", "new", "dev/sub", "--image", "agent", "--image", "tools=agent")
	wantLines(t, "realm new dev/sub", out, `agent +localhost/sealab-agent:dev`, `tools +localhost/sealab-agent:dev`)
}

// Inside a task, unnamed realm show --json gives the realm's images.
func TestRealmShowWithJSONInATaskGivesTheImages(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "agent=localhost/sealab-agent:dev")
	h.must(t, "realm", "new", "dev", "--bind", "/sys/service", "--bind", "/sealab.task", "--image", "agent", "--image", "runs")
	code, out, errb := h.in(h.task(t, "dev"), "realm", "show", "--json")
	var shown struct {
		Images []struct{ Image, Source string }
	}
	if code != 0 || json.Unmarshal([]byte(out), &shown) != nil || len(shown.Images) != 2 || shown.Images[0].Image != "agent" || shown.Images[0].Source != "localhost/sealab-agent:dev" {
		t.Fatalf("realm show --json in a task: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// With --json, each verb of realm prints what sealab.realm answered.
func TestRealmVerbsPrintTheAnswerWithJSON(t *testing.T) {
	h := newTestHost(t)
	var made struct {
		ID, Name string
		Services []struct{ Name, To string }
	}
	out := h.must(t, "realm", "new", "--json", "daftpunk", "--bind", "/sealab.task")
	if json.Unmarshal([]byte(out), &made) != nil || made.Name != "daftpunk" || len(made.Services) != 1 || made.Services[0].To != "/sys/task" {
		t.Fatalf("realm new --json: %s", out)
	}
	for _, args := range [][]string{{"realm", "list"}, {"realm", "show", "daftpunk"}, {"realm", "bind", "daftpunk", "--bind", "/sealab.realm"}, {"realm", "remove", "daftpunk"}} {
		code, out, errb := h.sealab(append(args, "--json")...)
		var v map[string]any
		if code != 0 || errb != "" || json.Unmarshal([]byte(out), &v) != nil || strings.Count(out, "\n") != 1 {
			t.Errorf("%v --json: exit %d, stdout %q, stderr %q", args, code, out, errb)
		}
	}
	if out := h.must(t, "realm", "list", "--json"); out != `{"realms":[]}`+"\n" {
		t.Errorf("realm list --json after the removal: %s", out)
	}
}

// --realm keeps some realms of the answer and each member of those that it
// keeps, the networks, the devices and tethered included.
func TestRealmListOfARealmKeepsEachMemberOfItsEntry(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--network", "inet=pasta", "--device", "gpu=nvidia.com/gpu=0", "--tether", "/providers/eq=out a=b")
	h.must(t, "realm", "new", "team", "--bind", "/sealab.task", "--network", "inet", "--device", "gpu", "--tether", "/providers")
	whole := h.must(t, "realm", "list", "--json")
	for _, want := range []string{`"networks":[{"network":"inet","source":"pasta"}]`, `"devices":[{"device":"gpu","source":"nvidia.com/gpu=0"}]`, `"tethered":true`} {
		if !strings.Contains(whole, want) {
			t.Errorf("realm list --json lacks %s:\n%s", want, whole)
		}
	}
	if out := h.must(t, "realm", "list", "--json", "--realm", "team"); out != whole {
		t.Errorf("realm list --json --realm team prints\n%swant\n%s", out, whole)
	}
}

func TestRealmVerbsInsideARealm(t *testing.T) {
	h := newTestHost(t)
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	h.must(t, "realm", "new", "daftpunk", "--bind", "/sys/service", "--bind", "/anthropic=/team.anthropic", "--bind", "/sealab.realm", "--bind", "/sealab.task", "--memory", "1G", "--image", "runs")
	id := h.task(t, "daftpunk")

	code, out, errb := h.in(id, "realm", "show")
	if code != 0 {
		t.Fatalf("realm show inside: exit %d, %s", code, errb)
	}
	wantLines(t, "realm show inside", out, `realm   daftpunk`, `task    `+id,
		`limits  memory 1G, processes 512, cpus -, live -`,
		`SERVICE +PROTOCOL`, `/anthropic +anthropic\.com/messages/v1`, `/sys/realm +sealab\.olix0r\.net/realm/v1`, `/sys/task +sealab\.olix0r\.net/task/v1`)
	wantAbsent(t, "realm show inside", out, "you are in", "which you are", "the least of yours", "how to call a name")
	if regexp.MustCompile(`PROTOCOL +SOURCE`).MatchString(out) {
		t.Errorf("realm show inside holds the SOURCE of the names:\n%s", out)
	}
	_, out, _ = h.in(id, "realm", "show", "--json")
	var own struct {
		Name, Task string
		Services   []struct{ Name, Protocol string }
	}
	if json.Unmarshal([]byte(out), &own) != nil || own.Name != "daftpunk" || own.Task != id || len(own.Services) != 4 {
		t.Errorf("realm show --json inside: %s", out)
	}
	protocols := map[string]string{}
	for _, n := range own.Services {
		protocols[n.Name] = n.Protocol
	}
	if protocols["/sys/realm"] != "sealab.olix0r.net/realm/v1" || protocols["/sys/task"] != "sealab.olix0r.net/task/v1" {
		t.Errorf("realm show --json inside: the protocols are %v", protocols)
	}

	_, out, _ = h.in(id, "realm", "list")
	if out != realmHeader {
		t.Errorf("realm list inside: %q", out)
	}
	code, out, errb = h.in(id, "realm", "new", "helper", "--bind", "/sys/service", "--bind", "/anthropic", "--bind", "/sealab.task")
	if code != 0 {
		t.Fatalf("realm new inside: exit %d, %s", code, errb)
	}
	// A realm made inside a realm belongs to it, and has no limit of its
	// own.
	wantLines(t, "realm new inside", out, `realm   helper`, `limits  memory -, processes -, cpus -, live -`, `/anthropic +anthropic\.com/messages/v1 +/anthropic`)
	wantAbsent(t, "realm new inside", out, "It belongs to", "run a task in it")
	// The maker of daftpunk sees it as daftpunk/helper.
	if out := h.must(t, "realm", "list"); !strings.Contains(out, "daftpunk/helper") {
		t.Errorf("the host does not list daftpunk/helper:\n%s", out)
	}
	_, out, _ = h.in(id, "realm", "list")
	wantLines(t, "realm list inside", out, `REALM +ID +HOLDS +RUNNING +ENDED`, `helper +[a-z0-9]{8} +/anthropic, /sys/service, /sys/task +0 +0`)
	_, out, _ = h.in(id, "realm", "show", "helper")
	wantLines(t, "realm show helper inside", out, `realm   helper`, `/anthropic +anthropic\.com/messages/v1 +/anthropic`)
	_, out, _ = h.in(id, "realm", "bind", "helper", "--bind", "/sealab.realm")
	wantLines(t, "realm bind inside", out, `SERVICE +PROTOCOL +SOURCE`, `/sys/realm +sealab\.olix0r\.net/realm/v1 +/sys/realm`)
	_, out, _ = h.in(id, "realm", "remove", "helper")
	if out != "realm helper removed\n" {
		t.Errorf("realm remove inside: %q", out)
	}
	if out := h.must(t, "realm", "list"); strings.Contains(out, "helper") {
		t.Errorf("the host lists a realm that a task removed:\n%s", out)
	}
}

// Inside a realm, realm show gives the bound that binds the caller: the least
// of its realm and of each realm above it.
func TestRealmShowInsideGivesTheLeastCPUBound(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "upper", "--bind", "/sys/service", "--bind", "/sealab.realm", "--bind", "/sealab.task", "--cpus", "1", "--image", "runs")
	h.must(t, "realm", "new", "upper/lower", "--bind", "/sys/service", "--bind", "/sealab.realm", "--bind", "/sealab.task", "--cpus", "8", "--image", "runs")
	id := h.task(t, "upper/lower")

	code, out, errb := h.in(id, "realm", "show")
	if code != 0 {
		t.Fatalf("realm show inside: exit %d, %s", code, errb)
	}
	wantLines(t, "realm show inside", out, `limits  memory [^,]+, processes [^,]+, cpus 1, live -`)
	_, out, _ = h.in(id, "realm", "show", "--json")
	if !strings.Contains(out, `"cpu_max":1000`) {
		t.Errorf("realm show --json inside lacks cpu_max 1000: %s", out)
	}
}

// The refusal that an agent inside a realm meets first: a verb that needs a
// service that the realm does not hold. It names the realm and the service,
// and nothing more.
func TestARealmThatLacksAServiceNamesIt(t *testing.T) {
	h := newTestHost(t)
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	h.must(t, "realm", "new", "bare", "--bind", "/sys/service", "--bind", "/anthropic=/team.anthropic", "--image", "runs")
	id := h.task(t, "bare")

	lacksTask := func(string) (string, string) {
		return "not_found: realm bare does not hold /sys/task", ""
	}
	lacksRealm := func(string) (string, string) {
		return "not_found: realm bare does not hold /sys/realm", ""
	}
	for _, c := range []struct {
		args []string
		want func(string) (string, string)
	}{
		{[]string{"task", "run", "runs"}, lacksTask},
		{[]string{"task", "run", "runs", "--", "true"}, lacksTask},
		{[]string{"task", "list"}, lacksTask},
		{[]string{"task", "show", "x"}, lacksTask},
		{[]string{"task", "wait", "x"}, lacksTask},
		{[]string{"task", "output", "x"}, lacksTask},
		{[]string{"task", "stop", "x"}, lacksTask},
		{[]string{"task", "remove", "x"}, lacksTask},
		{[]string{"realm", "new", "x"}, lacksRealm},
		{[]string{"realm", "list"}, lacksRealm},
		{[]string{"realm", "show", "x"}, lacksRealm},
		{[]string{"realm", "bind", "x", "--bind", "/anthropic"}, lacksRealm},
		{[]string{"realm", "remove", "x"}, lacksRealm},
	} {
		code, out, errb := h.in(id, c.args...)
		line, usage := c.want(c.args[0] + " " + c.args[1])
		wantRefusal(t, strings.Join(c.args, " "), code, out, errb, 1, line, usage)
	}
	// A realm with no /sys/service cannot say what it holds, and each service
	// that it holds describes itself.
	h.must(t, "realm", "new", "blind", "--bind", "/anthropic=/team.anthropic", "--image", "runs")
	blind := h.task(t, "blind")
	code, out, errb := h.in(blind, "service", "list")
	wantRefusal(t, "service list with no /sys/service", code, out, errb, 1,
		"not_found: the caller's realm does not hold /sys/service, which says what a realm holds", "")
	code, out, errb = h.in(blind, "task", "list")
	wantRefusal(t, "task list with no /sys/service", code, out, errb, 1, "not_found: the caller's realm does not hold /sys/task", "")
	if code, _, errb := h.in(blind, "service", "describe", "anthropic"); code != 0 {
		t.Errorf("service describe with no /sys/service: exit %d, %s", code, errb)
	}
	// Neither service of realms or tasks is needed to learn where one is and
	// what one holds.
	for _, args := range [][]string{{"realm", "show"}, {"service", "list"}, {"service", "describe", "anthropic"}} {
		if code, _, errb := h.in(id, args...); code != 0 {
			t.Errorf("%v inside a bare realm: exit %d, %s", args, code, errb)
		}
	}
	// The maker's command works, and the task reaches the name at its next
	// call.
	h.must(t, "realm", "bind", "bare", "--bind", "/sealab.task")
	// The task that asks runs itself: the list says that none runs below it.
	if code, out, errb := h.in(id, "task", "list"); code != 0 || out != taskHeader {
		t.Errorf("task list after the bind: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	// With --json the refusal is one object on standard output.
	code, out, errb = h.in(id, "realm", "list", "--json")
	var e map[string]string
	if code != 1 || errb != "" || json.Unmarshal([]byte(out), &e) != nil || len(e) != 2 || e["code"] != "not_found" || e["message"] != "realm bare does not hold /sys/realm" {
		t.Errorf("realm list --json in a bare realm: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// realmRefusals are the misuses of the verbs of realm that a maker meets.
var realmRefusals = []refusal{
	{[]string{"realm", "new"}, `invalid_argument: "sealab realm new" needs NAME`,
		"  sealab realm new [options] NAME\n"},
	{[]string{"realm", "new", "x", "anthropic=team.anthropic"}, `invalid_argument: "anthropic=team.anthropic" is no argument of "sealab realm new"; use --bind PATH=SOURCE for a service or --image WORD=SOURCE for an image`,
		"  sealab realm new [options] NAME\n"},
	{[]string{"realm", "new", "x", "agent=localhost/sealab-agent:dev"}, `invalid_argument: "agent=localhost/sealab-agent:dev" is no argument of "sealab realm new"; use --bind PATH=SOURCE for a service or --image WORD=SOURCE for an image`,
		"  sealab realm new [options] NAME\n"},
	{[]string{"realm", "new", "x", "--memory", "lots"}, `invalid_argument: --memory "lots" is not a size such as 512M or 2G`,
		"  sealab realm new [options] NAME\n"},
	{[]string{"realm", "new", "x", "--name", "y"}, `invalid_argument: "--name" is not a flag of "sealab realm new"; the name is the argument NAME`,
		"  sealab realm new [options] NAME\n"},
	{[]string{"realm", "bind", "daftpunk"}, `invalid_argument: "sealab realm bind" needs at least one option: --bind, --image, --network, --device, --tether, --volume, --env, --workdir, --sandbox, --memory, --processes, --cpus, --live or --exact`,
		"  sealab realm bind [options] [NAME]...\n"},
	{[]string{"realm", "show", "a", "--realm", "b"}, `invalid_argument: NAME is "a" and --realm is "b"; name one realm`,
		"  sealab realm show [options] [NAME]...\n"},
}

func TestRealmRefusals(t *testing.T) {
	h := newTestHost(t)
	h.serve(t, "team.anthropic", "anthropic.com/messages/v1")
	h.must(t, "realm", "new", "daftpunk", "--bind", "/anthropic=/team.anthropic")

	code, out, errb := h.sealab("realm", "new", "daftpunk")
	wantRefusal(t, "a name that exists", code, out, errb, 1,
		"already_exists: realm daftpunk already exists", "")
	code, out, errb = h.sealab("realm", "new", "other", "--bind", "/anthropic=/team.nosuch")
	wantRefusal(t, "a source that the host does not hold", code, out, errb, 1,
		"not_found: the host holds no name /team.nosuch to bind; the host holds /sys/realm, /sys/service, /sys/task, /sys/version, /sys/volume, /team.anthropic", "")
	code, out, errb = h.sealab("realm", "new", "daftpunk/helper", "--bind", "/search=/team.anthropic")
	wantRefusal(t, "a source that the realm above does not hold", code, out, errb, 1,
		"not_found: daftpunk holds no name /team.anthropic; it holds /anthropic", "")
	code, out, errb = h.sealab("realm", "new", "daftpunk/helper", "--bind", "/a=/team.one", "--bind", "/b=/team.two")
	wantRefusal(t, "two sources that the realm above does not hold", code, out, errb, 1,
		"not_found: daftpunk holds no name /team.one; it holds /anthropic", "")
	code, out, errb = h.sealab("realm", "new", "other", "--bind", "/a=/svc/api")
	wantRefusal(t, "a path, which New takes for a name of the host", code, out, errb, 1,
		"not_found: the host holds no name /svc/api to bind; the host holds /sys/realm, /sys/service, /sys/task, /sys/version, /sys/volume, /team.anthropic", "")
	code, out, errb = h.sealab("realm", "new", "daftpunk/helper", "--bind", "/a=/svc/api")
	wantRefusal(t, "a path, which New takes for a name of the realm above", code, out, errb, 1,
		"not_found: daftpunk holds no name /svc/api; it holds /anthropic", "")
	code, out, errb = h.sealab("realm", "new", "nope/helper")
	wantRefusal(t, "a realm below one that does not exist", code, out, errb, 1,
		"not_found: realm nope not found", "")
	code, out, errb = h.sealab("realm", "bind", "daftpunk", "--bind", "/x=/team.nosuch")
	wantRefusal(t, "a bind of a source that the host does not hold", code, out, errb, 1,
		"not_found: the host holds no name /team.nosuch to bind; the host holds /sys/realm, /sys/service, /sys/task, /sys/version, /sys/volume, /team.anthropic", "")
	code, out, errb = h.sealab("realm", "list", "--realm", "nosuch")
	wantRefusal(t, "list of a realm that does not exist", code, out, errb, 1, "not_found: realm nosuch not found", "")
	code, out, errb = h.sealab("realm", "show", "nosuch")
	wantRefusal(t, "show of no realm", code, out, errb, 1, "not_found: realm nosuch not found", "")
	code, out, errb = h.sealab("realm", "remove", "nosuch")
	wantRefusal(t, "remove of no realm", code, out, errb, 1, "not_found: realm nosuch not found", "")
	h.must(t, "realm", "new", "maker", "--bind", "/sys/service", "--bind", "/sealab.realm", "--bind", "/sealab.task", "--image", "runs")
	code, out, errb = h.in(h.task(t, "maker"), "realm", "new", "x", "--bind", "/a=/team.nosuch")
	wantRefusal(t, "a source that the realm of a task does not hold", code, out, errb, 1,
		"not_found: the caller holds no name /team.nosuch to bind; the caller holds /sys/realm, /sys/service, /sys/task", "")

	for _, c := range realmRefusals {
		code, out, errb := h.sealab(c.args...)
		wantRefusal(t, strings.Join(c.args, " "), code, out, errb, 2, c.line, c.usage)
	}
}

// parseSize reads K, M, G and T as powers of 1024, and refuses the rest.
func TestTheSizeOfMemory(t *testing.T) {
	for in, want := range map[string]uint64{"512M": 512 << 20, "2G": 2 << 30, "2g": 2 << 30, "1048576": 1 << 20, "1T": 1 << 40} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("%s: %d %v, want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0", "2GB", "1.5G", "-1G", "99999999999T"} {
		if got, err := parseSize(in); err == nil {
			t.Errorf("%s: %d, want a refusal", in, got)
		}
	}
	if size(2<<30) != "2G" || size(512<<20) != "512M" || size(1000) != "1000" {
		t.Errorf("size: %s %s %s", size(2<<30), size(512<<20), size(1000))
	}
}

// realm show of a realm gives the realms below it that the caller made, each
// with what it holds and its counts, and its own tasks as a tree with the
// tasks that they ran. task list --realm gives each task with its realm, also
// a task that a task ran. Together they are the picture of a tree.
// The counts come from the Linker's watch, which sees an end after the Runner
// does, so the test waits for them.
func TestRealmShowAndTaskListGiveThePictureOfATree(t *testing.T) {
	h := newTestHost(t)
	h.runner.plan["localhost/hello:dev"] = memPlan{out: "helper in a\n", exit: exitCode(0)}
	h.runner.plan["localhost/fail:dev"] = memPlan{out: "refused\n", exit: exitCode(1)}
	h.must(t, "realm", "bind", "--image", "hello=localhost/hello:dev", "--image", "fail=localhost/fail:dev")
	h.must(t, "realm", "new", "proj", "--memory", "1G", "--bind", "/sealab.task", "--image", "runs", "--image", "hello", "--image", "fail")
	h.must(t, "realm", "new", "proj/a", "--bind", "/sealab.task", "--image", "runs", "--image", "hello")
	h.must(t, "realm", "new", "proj/b", "--image", "fail")
	outer := h.task(t, "proj/a", "--label", "outer")
	code, out, errb := h.in(outer, "task", "run", "--detach", "hello")
	if code != 0 {
		t.Fatalf("the helper: %s", errb)
	}
	helper := strings.TrimSpace(out)
	if errb != "" {
		t.Errorf("task run printed %q on standard error", errb)
	}
	failed := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "proj/b", "fail"))
	h.must(t, "task", "wait", helper)

	counted := func(pattern string) bool { return regexp.MustCompile("(?m)^" + pattern + "$").MatchString(out) }
	waitUntilCLI(t, func() bool {
		out = h.must(t, "realm", "show", "proj")
		return counted(`proj/a +[a-z0-9]{8} +/sys/task +1 +1`) && counted(`proj/b +[a-z0-9]{8} +- +0 +1`)
	})
	wantLines(t, "realm show proj", out, `realm   proj`, `/sys/task +sealab\.olix0r\.net/task/v1 +/sys/task`,
		`REALM +ID +HOLDS +RUNNING +ENDED`,
		`proj/a +[a-z0-9]{8} +/sys/task +1 +1`, `proj/b +[a-z0-9]{8} +- +0 +1`,
		`TASK +LABEL +IMAGE +STATE +STATUS`)
	wantAbsent(t, "realm show proj", out, "No task runs", "The realms below it", "every task, as a tree")
	if !strings.HasSuffix(out, "\nTASK  LABEL  IMAGE  STATE  STATUS\n") {
		t.Errorf("realm show proj does not end with the header row of the tasks alone:\n%s", out)
	}
	out = h.must(t, "realm", "show", "proj/a")
	wantLines(t, "realm show proj/a", out, `TASK +LABEL +IMAGE +STATE +STATUS`,
		`tasks   1 running, 1 ended`, outer+` +outer +runs +running +-`)
	wantAbsent(t, "realm show proj/a", out, helper, "REALM  ", "The realms below it")

	out = h.must(t, "task", "list", "--realm", "proj")
	wantLines(t, "task list --realm proj", out, `TASK +LABEL +REALM +IMAGE +STATE +STATUS +TIME +LOG`,
		outer+` +outer +proj/a +runs +running +- +[0-9hms.]+ +-`, `  `+helper+` +- +proj/a +hello +exited +0 +[0-9hms.-]+ +-`,
		failed+` +- +proj/b +fail +failed +1 +[0-9hms.-]+ +-`)
}

// The table of the tasks of realm show has the word in the column IMAGE, as
// task list has.
func TestRealmShowPrintsTheWordOfEachTask(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "hello=localhost/hello:dev")
	h.must(t, "realm", "new", "dev", "--image", "hello")
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "dev", "hello"))
	out := h.must(t, "realm", "show", "dev")
	wantLines(t, "realm show", out, id+` +- +hello +running +-`)
	wantAbsent(t, "the table of tasks of realm show", out[strings.Index(out, "TASK"):], "localhost/hello:dev")
}

// realm show prints the source of a volume as its maker gave it, with the
// path of a part.
func TestRealmShowPrintsTheSourceOfAPartWithItsPath(t *testing.T) {
	h := newTestHost(t)
	h.runner.volumes = []string{"team.src"}
	h.must(t, "realm", "new", "dev", "--volume", "team.src/a:src", "--image", "runs")
	wantLines(t, "realm show dev", h.must(t, "realm", "show", "dev"), `VOLUME +PATH +MODE +SOURCE`, `src +/vol/src +rw +team\.src/a`)
}

// realm show of a realm that the caller made says which volumes the realm owns
// among its head lines, and prints no such line for a realm that owns none.
func TestRealmShowSaysWhichVolumesTheRealmOwns(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "dev", "--bind", "/sys/service", "--bind", "/sealab.realm", "--bind", "/sealab.task", "--bind", "/sealab.volume", "--image", "runs")
	if out := h.must(t, "realm", "show", "dev"); strings.Contains(out, "owns") {
		t.Errorf("realm show of a realm that owns none:\n%s", out)
	}
	id := h.task(t, "dev")
	h.in(id, "volume", "new", "zed")
	h.in(id, "volume", "new", "abe")
	wantLines(t, "realm show dev", h.must(t, "realm", "show", "dev"), `(?m)^owns    abe, zed$`)
	if out := h.must(t, "realm", "show", "dev", "--json"); !strings.Contains(out, `"owned":["abe","zed"]`) {
		t.Errorf("realm show --json: %s", out)
	}
	_, out, _ := h.in(id, "realm", "show")
	wantLines(t, "realm show in the task", out, `(?m)^owns    abe, zed$`)
	_, out, _ = h.in(id, "realm", "show", "--json")
	if !strings.Contains(out, `"owned":["abe","zed"]`) {
		t.Errorf("realm show --json in the task: %s", out)
	}
	_, out, _ = h.in(id, "service", "call", "sealab.realm/Show")
	if !strings.Contains(out, `"owned":["abe","zed"]`) {
		t.Errorf("service call sealab.realm/Show in the task: %s", out)
	}
}

// A realm that does not hold /sys/volume owns the volumes that the host made
// for it, and a task of it sees them.
func TestRealmShowInATaskSaysTheVolumesOfARealmWithoutTheVolumeService(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "dev", "--bind", "/sys/service", "--bind", "/sealab.task", "--image", "runs")
	h.must(t, "volume", "new", "notes", "--realm", "dev")
	_, out, _ := h.in(h.task(t, "dev"), "realm", "show")
	wantLines(t, "realm show in the task", out, `(?m)^owns    notes$`)
}

// realm show --json with no realm prints what Show with no realm gives,
// with no empty id; it adds only server, to an entry that a task describes.
func TestRealmShowJSONHoldsTheMembersOfShow(t *testing.T) {
	h, _ := servedHost(t)
	h.must(t, "realm", "bind", "team", "--bind", "/sealab.realm")
	h.must(t, "realm", "bind", "team/kid", "--bind", "/sealab.realm")
	kid := h.task(t, "team/kid")
	code, own, errb := h.in(kid, "realm", "show", "--json")
	if code != 0 {
		t.Fatalf("realm show --json: exit %d: %s", code, errb)
	}
	code, shown, errb := h.in(kid, "service", "call", "sealab.realm/Show", "{}")
	if code != 0 {
		t.Fatalf("sealab.realm/Show: exit %d: %s", code, errb)
	}
	k1, k2 := keys(t, own), keys(t, shown)
	if !slices.Equal(k1, k2) {
		t.Errorf("members of realm show --json: %v\nmembers of Show with no realm: %v\n%s\n%s", k1, k2, own, shown)
	}
}

// keys returns the members of a realm's object and of each of its services.
func keys(t *testing.T, s string) []string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("%v: %s", err, s)
	}
	var out []string
	for k, v := range m {
		out = append(out, k)
		if k == "services" {
			for _, e := range v.([]any) {
				for k := range e.(map[string]any) {
					if k == "server" {
						// The command adds server to each entry; Show does not give it.
						continue
					}
					out = append(out, "services."+k)
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// The script of internal/runner's test with podman reads the names of its realm
// from "sealab realm show --json". That test skips on a host with no podman, so
// the filter of the script runs here on what a task of such a realm gets.
func TestTheScriptOfTheTestWithPodmanReadsTheNamesOfItsRealm(t *testing.T) {
	source, err := os.ReadFile("../runner/linker_test.go")
	if err != nil {
		t.Fatal(err)
	}
	filter := regexp.MustCompile(`names=\$\(sealab realm show --json 2>&1 \| jq -c '([^']*)'`).FindSubmatch(source)
	if filter == nil {
		t.Fatal("the script has no line that reads the names")
	}
	jq, err := exec.LookPath("jq")
	if err != nil {
		t.Skip("no jq")
	}
	h := newTestHost(t)
	h.serve(t, "standin", "example.com/standin/v1")
	h.must(t, "realm", "new", "once", "--bind", "/sys/realm", "--bind", "/sys/task", "--bind", "/sys/service", "--bind", "/standin", "--image", "runs")
	code, shown, errb := h.in(h.task(t, "once"), "realm", "show", "--json")
	if code != 0 {
		t.Fatalf("exit %d, %s", code, errb)
	}
	cmd := exec.Command(jq, "-c", string(filter[1]))
	cmd.Stdin = strings.NewReader(shown)
	names, err := cmd.Output()
	if want := `["/standin","/sys/realm","/sys/service","/sys/task"]` + "\n"; err != nil || string(names) != want {
		t.Errorf("the filter %s gives %q, %v, want %q", filter[1], names, err, want)
	}
}
