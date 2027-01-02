package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// frontReplace is front for an apply with --replace, which may remove a daemon.
func frontReplace(t *testing.T, h *testHost, id string) *writing {
	t.Helper()
	w := front(t, h, id, "")
	w.replaces = true
	return w
}

// wantReplace is wantApply with --replace.
func (w *writing) wantReplace(t *testing.T, what, text string, code int, want string, said ...string) string {
	t.Helper()
	got, out, errb := w.apply(text, "--replace")
	if got != code || out != want {
		t.Fatalf("%s: exit %d, want %d, stderr:\n%s\nstdout:\n%s\nwant:\n%s", what, got, code, errb, out, want)
	}
	if len(said) == 0 && errb != "" {
		t.Errorf("%s: stderr:\n%s", what, errb)
	}
	for _, s := range said {
		if !strings.Contains(errb, s) {
			t.Errorf("%s: stderr lacks %q:\n%s", what, s, errb)
		}
	}
	if strings.Contains(out+errb, "secret") {
		t.Errorf("%s: a line shows a value of a variable:\n%s%s", what, out, errb)
	}
	return errb
}

// kinds returns the endpoint of each call that writes, and forgets every call.
func (w *writing) kinds() []string {
	var out []string
	for _, c := range w.writes() {
		path, _, _ := strings.Cut(c, " ")
		out = append(out, path[strings.LastIndex(path, "/")+1:])
	}
	return out
}

// daemonShown returns the daemon of the realm as the host reads it.
func daemonShown(t *testing.T, h *testHost, realm, name string) daemonOut {
	t.Helper()
	var d daemonOut
	if err := json.Unmarshal([]byte(h.must(t, "daemon", "show", "--json", name, "--realm", realm)), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// one is a text with one realm r, which has the members and the daemons.
func oneRealm(members, daemons string) string {
	return `{` + protocolOf + `,"realms":{"r":{` + members + `,"daemons":{` + daemons + `}}}}`
}

const (
	rMembers = `"images":{"base":"base","runs":"runs"},"env":{"A":"text-secret"}`
	rDaemon  = `"d":{"image":"runs","args":["a"],"env":{"T":"daemon-secret"},"workdir":"/srv","serve":["x"]}`
)

// made applies text to a new blog realm, and returns the host, the task and a
// socket for applies with --replace that has no call yet. Each daemon with no
// schedule then has had a task: one with none yet blocks no Bind, so an apply
// leaves it.
func made(t *testing.T, text string) (*testHost, string, *writing) {
	t.Helper()
	h, id := emptyBlog(t)
	w := frontReplace(t, h, id)
	if code, _, errb := w.apply(text); code != 0 {
		t.Fatal(errb)
	}
	var started func(realm string) bool
	started = func(realm string) bool {
		var r realmOut
		if err := json.Unmarshal([]byte(h.must(t, "realm", "show", "--json", realm)), &r); err != nil {
			t.Fatal(err)
		}
		return !slices.ContainsFunc(r.Daemons, func(d daemonOut) bool { return d.Cron == "" && d.Starts == 0 }) &&
			!slices.ContainsFunc(r.Realms, func(below realmEntry) bool { return !started(below.Name) })
	}
	for deadline := time.Now().Add(10 * time.Second); !started("blog"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a daemon of the text never started")
		}
	}
	w.writes()
	return h, id, w
}

// A realm that needs a Bind and another definition is taken down once. A task
// that a task of a stated daemon ran ends with it, and blocks nothing.
func TestReplaceTakesABlockedRealmDownOnce(t *testing.T) {
	t.Parallel()
	const members = `"bind":["/sys/task"],"images":{"base":"base","runs":"runs"},"env":{"A":"text-secret"}`
	text := oneRealm(members, `"d":{"image":"base","args":["a"]},"e":{"image":"base"}`)
	h, _, w := made(t, text)
	h.eventually(t, `task .*`, "daemon", "show", "d", "--realm", "blog/r")
	task := daemonShown(t, h, "blog/r", "d").Task
	if code, _, errb := h.in(task, "task", "run", "--detach", "base"); code != 0 {
		t.Fatal(errb)
	}
	// The env goes, so the Bind is exact.
	next := oneRealm(`"bind":["/sys/task"],"images":{"base":"base","runs":"runs"}`, `"d":{"image":"base","args":["b"]},"e":{"image":"base"}`)
	w.wantReplace(t, "a blocked change", next, 0, "realm r: changed\ndaemon r/d: replaced\ndaemon r/e: replaced\n")
	want := []string{"Bind", "RemoveDaemon", "RemoveDaemon", "Bind", "NewDaemon", "NewDaemon"}
	if got := w.kinds(); !slices.Equal(got, want) {
		t.Errorf("apply wrote %v, want %v", got, want)
	}
	w.wantReplace(t, "the second apply", next, 0, "")
	if got := w.kinds(); len(got) != 0 {
		t.Errorf("the second apply wrote: %v", got)
	}
}

// A daemon that differs is replaced with no Bind, and work in and below its
// realm does not hinder that. A daemon that agrees stays.
func TestReplaceOfADaemonAloneIsNotHinderedByOtherWork(t *testing.T) {
	t.Parallel()
	h, id, w := made(t, oneRealm(rMembers, rDaemon+`,"e":{"image":"base"}`))
	h.must(t, "task", "run", "--detach", "--realm", "blog/r", "base")
	h.must(t, "realm", "new", "blog/r/low", "--image", "base")
	h.must(t, "daemon", "new", "l", "--realm", "blog/r/low", "base")
	if code, _, errb := h.in(id, "daemon", "new", "byhand", "--realm", "r", "base"); code != 0 {
		t.Fatal(errb)
	}
	next := oneRealm(rMembers, strings.Replace(rDaemon, `["a"]`, `["b"]`, 1)+`,"e":{"image":"base"}`)
	w.wantReplace(t, "another argument", next, 3, "daemon r/d: replaced\ndaemon r/byhand: not stated\n")
	if got, want := w.kinds(), []string{"RemoveDaemon", "NewDaemon"}; !slices.Equal(got, want) {
		t.Errorf("apply wrote %v, want %v", got, want)
	}
	if d := daemonShown(t, h, "blog/r", "d"); !slices.Equal(d.Args, []string{"b"}) {
		t.Errorf("the daemon has the args %v", d.Args)
	}
}

// Work that no stated daemon started blocks a realm: apply names it, removes
// nothing there, and goes on with the rest.
func TestReplaceRemovesNothingWhereOtherWorkBlocks(t *testing.T) {
	t.Parallel()
	text := func(env string) string {
		var realms []string
		for _, r := range []string{"hand", "unstated", "lowdaemon", "lowtask", "free"} {
			realms = append(realms, `"`+r+`":{"images":{"base":"base"},"env":{"A":"`+env+`"},"daemons":{"d":{"image":"base"}}}`)
		}
		return `{` + protocolOf + `,"realms":{` + strings.Join(realms, ",") + `}}`
	}
	h, _, w := made(t, text("1"))
	hand := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "blog/hand", "--label", "hold", "base"))
	h.must(t, "daemon", "new", "other", "--realm", "blog/unstated", "base")
	h.must(t, "realm", "new", "blog/lowdaemon/low", "--image", "base")
	h.must(t, "daemon", "new", "d", "--realm", "blog/lowdaemon/low", "base")
	h.must(t, "realm", "new", "blog/lowtask/low", "--image", "base")
	low := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "blog/lowtask/low", "base"))
	h.eventually(t, `task .*`, "daemon", "show", "other", "--realm", "blog/unstated")
	h.eventually(t, `task .*`, "daemon", "show", "d", "--realm", "blog/lowdaemon/low")
	errb := w.wantReplace(t, "blocked realms", text("2"), 3, `realm free: changed
daemon free/d: replaced
env hand A: differs
env lowdaemon A: differs
env lowtask A: differs
env unstated A: differs
daemon unstated/other: not stated
`,
		"sealab: realm hand: the task "+hand+" (label hold) runs\n",
		"sealab: realm unstated: the daemon other is not stopped\n",
		"sealab: realm lowdaemon: the daemon d of realm lowdaemon/low is not stopped\n",
		"sealab: realm lowtask: the task "+low+" of realm lowtask/low runs\n")
	if strings.Contains(errb, "realm hand: the daemon d ") {
		t.Errorf("stderr names a daemon that blocks nothing:\n%s", errb)
	}
	for _, c := range w.writes() {
		if strings.HasPrefix(c, removeCall) && !strings.Contains(c, `"realm":"free"`) {
			t.Errorf("apply removed a daemon of a blocked realm: %s", c)
		}
	}
}

// A daemon stopped by hand is not removed, made or started.
func TestReplaceLeavesAStoppedDaemon(t *testing.T) {
	t.Parallel()
	text := func(env, arg string) string {
		return oneRealm(`"images":{"base":"base"},"env":{"A":"`+env+`"}`, `"d":{"image":"base","args":["`+arg+`"]},"e":{"image":"base"}`)
	}
	h, _, w := made(t, text("1", "a"))
	h.must(t, "daemon", "stop", "d", "--realm", "blog/r")
	errb := w.wantReplace(t, "another env and argument", text("2", "b"), 3, "realm r: changed\ndaemon r/e: replaced\nargs r/d: differs: text [\"b\"], realm [\"a\"]\n",
		"sealab: daemon r/d: is stopped; apply neither starts nor replaces it\n")
	if strings.Contains(errb, "does not change a daemon") {
		t.Errorf("stderr is that of plain apply:\n%s", errb)
	}
	// With no Bind to make, the other daemon is replaced on its own.
	next := strings.Replace(text("2", "b"), `"e":{"image":"base"}`, `"e":{"image":"base","args":["c"]}`, 1)
	w.wantReplace(t, "another argument of each", next, 3, "daemon r/e: replaced\nargs r/d: differs: text [\"b\"], realm [\"a\"]\n",
		"sealab: daemon r/d: is stopped; apply neither starts nor replaces it\n")
	for _, c := range w.writes() {
		if strings.Contains(c, `"d"`) {
			t.Errorf("apply wrote about the stopped daemon: %s", c)
		}
	}
}

// A second Bind that the Linker refuses brings each removed daemon back by the
// definition that it had right before the removal.
func TestReplaceBringsADaemonBackAfterARefusedBind(t *testing.T) {
	t.Parallel()
	h, id, w := made(t, oneRealm(rMembers, rDaemon))
	// Another replaces the daemon after apply read the whole inside.
	w.between("r", func() {
		for _, args := range [][]string{
			{"daemon", "remove", "d", "--realm", "r"},
			{"daemon", "new", "d", "--realm", "r", "--env", "T=hand-secret", "--serve", "x", "runs", "--", "hand"},
		} {
			if code, _, errb := h.in(id, args...); code != 0 {
				t.Error(errb)
			}
		}
	})
	errb := w.wantReplace(t, "a wrong limit", oneRealm(rMembers+`,"processes_max":1`, rDaemon), 3,
		"processes_max r: missing: text 1, realm -\nargs r/d: differs: text [\"a\"], realm [\"hand\"]\nenv r/d T: differs\nworkdir r/d: missing: text \"/srv\", realm -\n",
		"sealab: realm r: invalid_argument: ",
		"sealab: daemon r/d: came back by its old definition\n")
	if strings.Count(errb, "sealab: realm r: invalid_argument: ") != 1 {
		t.Errorf("stderr has the refusal more than once:\n%s", errb)
	}
	if d := daemonShown(t, h, "blog/r", "d"); !slices.Equal(d.Args, []string{"hand"}) || d.Env["T"] != "hand-secret" || !slices.Equal(d.Serve, []string{"x"}) || d.Word != "runs" {
		t.Errorf("the daemon came back as %+v", d)
	}
}

// A refused NewDaemon brings the daemon back as it was, and the realm that the
// Bind changed stays changed.
func TestReplaceBringsADaemonBackAfterARefusedNewDaemon(t *testing.T) {
	t.Parallel()
	h, _, w := made(t, oneRealm(rMembers, rDaemon))
	before := daemonShown(t, h, "blog/r", "d")
	next := oneRealm(`"images":{"base":"base","runs":"runs"},"env":{"A":"2"}`, strings.Replace(rDaemon, `"runs"`, `"nope"`, 1))
	w.wantReplace(t, "a word that the realm lacks", next, 3, "realm r: changed\nimage r/d: differs: text \"nope\", realm \"runs\"\n",
		"sealab: daemon r/d: not_found: ", "sealab: daemon r/d: came back by its old definition\n")
	// The daemon that came back differs from the text, and apply does not
	// remove it a second time.
	if got, want := w.kinds(), []string{"Bind", "RemoveDaemon", "Bind", "NewDaemon", "NewDaemon"}; !slices.Equal(got, want) {
		t.Errorf("apply wrote %v, want %v", got, want)
	}
	after := daemonShown(t, h, "blog/r", "d")
	// What NewDaemon takes, and no figure of a run.
	if x, y := said(before.members()), said(after.members()); x != y {
		t.Errorf("the daemon was\n%s\nand is\n%s", x, y)
	}
}

// When the daemon cannot be made again, apply says that it is gone, and the
// next apply of a right text makes it.
func TestReplaceSaysWhichDaemonIsGone(t *testing.T) {
	t.Parallel()
	_, _, w := made(t, oneRealm(rMembers, rDaemon))
	// The Bind takes away the word of the old definition.
	bad := oneRealm(`"images":{"base":"base"}`, strings.Replace(rDaemon, `"runs"`, `"nope"`, 1))
	w.wantReplace(t, "no way back", bad, 3, "realm r: changed\ndaemon r/d: missing\n",
		"sealab: daemon r/d: not_found: ",
		"sealab: daemon r/d: is removed and not made again; the next apply makes it when the Linker takes its definition in the text\n")
	w.wantReplace(t, "the same text again", bad, 3, "daemon r/d: missing\n", "sealab: daemon r/d: not_found: ")
	w.wantReplace(t, "the next apply", oneRealm(`"images":{"base":"base"}`, strings.Replace(rDaemon, `"runs"`, `"base"`, 1)), 0, "daemon r/d: made\n")
}

// In a realm that lacks /sys/task, apply with --replace changes nothing when
// it may have to replace a daemon: one that differs, or one in a realm that
// needs a Bind. It asks for nothing for a daemon that is stopped or that agrees
// in a realm that agrees.
func TestReplaceChecksForTaskServiceBeforeItWrites(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--image", "base=localhost/base:dev")
	h.must(t, "realm", "new", "blog", "--bind", "/sys/service", "--bind", "/sys/realm", "--image", "base", "--image", "runs")
	h.must(t, "realm", "new", "blog/r", "--image", "base")
	h.must(t, "daemon", "new", "d", "--realm", "blog/r", "base")
	w := frontReplace(t, h, h.task(t, "blog"))
	const agrees, differs = `"d":{"image":"base"}`, `"d":{"image":"base","args":["b"]}`
	const images = `"images":{"base":"base"}`
	const lacks = "sealab: not_found: apply changed nothing, because the realm lacks what the text needs: realms.r.daemons.d: /sys/task, to replace the daemon\n"
	w.writes()
	w.wantReplace(t, "a realm that agrees", oneRealm(images, agrees), 0, "")
	for what, text := range map[string]string{
		"a daemon that differs": oneRealm(images, differs),
		"a realm that differs":  oneRealm(images+`,"env":{"A":"1"}`, agrees),
	} {
		w.wantReplace(t, what, text, 1, "", lacks)
		if got := w.kinds(); len(got) != 0 {
			t.Errorf("%s: apply wrote %v", what, got)
		}
	}
	h.must(t, "daemon", "stop", "d", "--realm", "blog/r")
	w.wantReplace(t, "a stopped daemon", oneRealm(images, differs), 3, "args r/d: missing: text [\"b\"], realm -\n", "is stopped")
}

// Apply removes no daemon for which Show gives no word of its image, because it
// could not make it again.
func TestReplaceRemovesNoDaemonThatItCannotMakeAgain(t *testing.T) {
	t.Parallel()
	_, _, w := made(t, oneRealm(rMembers, rDaemon+`,"e":{"image":"base"}`))
	w.edit = func(answer map[string]any) {
		daemons, _ := answer["daemons"].([]any)
		for _, d := range daemons {
			if d := d.(map[string]any); d["name"] == "d" {
				delete(d, "word")
			}
		}
	}
	const said = "sealab: daemon r/d: Show gives no word for its image, and apply does not remove it\n"
	w.wantReplace(t, "a blocked change", oneRealm(`"images":{"base":"base","runs":"runs"}`, rDaemon+`,"e":{"image":"base"}`), 3, "env r A: not stated\nimage r/d: differs: text \"runs\", realm -\n",
		"sealab: realm r: invalid_argument: ", said)
	if got, want := w.kinds(), []string{"Bind"}; !slices.Equal(got, want) {
		t.Errorf("apply wrote %v, want %v", got, want)
	}
	w.wantReplace(t, "a daemon that differs", oneRealm(rMembers, rDaemon+`,"e":{"image":"runs"}`), 3, "daemon r/e: replaced\nimage r/d: differs: text \"runs\", realm -\n", said)
}

// A removal whose stop has not landed leaves no Bind to make. The daemon comes
// back as it was, and with no Bind to make it comes from the text.
func TestReplaceMakesNoBindWhileAStopHasNotLanded(t *testing.T) {
	t.Parallel()
	const two = rDaemon + `,"e":{"image":"base"}`
	h, _, w := made(t, oneRealm(rMembers, two))
	h.runner.mu.Lock()
	h.runner.removeErr = errors.New("no")
	h.runner.mu.Unlock()
	w.wantReplace(t, "a blocked change", oneRealm(rMembers+`,"workdir":"/srv"`, two), 3, "workdir r: missing: text \"/srv\", realm -\n",
		"sealab: daemon r/d: the stop has not landed, so apply makes no Bind of the realm\n",
		"sealab: daemon r/d: came back by its old definition\n")
	if got, want := w.kinds(), []string{"Bind", "RemoveDaemon", "NewDaemon"}; !slices.Equal(got, want) {
		t.Errorf("apply wrote %v, want %v", got, want)
	}
	w.wantReplace(t, "another argument", oneRealm(rMembers, strings.Replace(two, `["a"]`, `["b"]`, 1)), 0, "daemon r/d: replaced\n")
}

// A call that is refused for another reason than work removes no daemon.
func TestReplaceRemovesNothingForARefusalThatIsNoWork(t *testing.T) {
	t.Parallel()
	_, _, w := made(t, oneRealm(rMembers, rDaemon))
	// The daemon serves the name x, so no maker binds it.
	w.wantReplace(t, "a name that the daemon serves", oneRealm(rMembers+`,"bind":{"/x":"/posts.read"}`, rDaemon), 3,
		"bind r /x: missing: text \"/posts.read\", realm -\n", "sealab: realm r: already_exists: ")
	if got, want := w.kinds(), []string{"Bind"}; !slices.Equal(got, want) {
		t.Errorf("apply wrote %v, want %v", got, want)
	}
}

// Plain apply cannot finish a text in which a realm takes a name that only its
// own new daemon makes. Two applies with --replace finish it.
func TestReplaceFinishesInTwoRunsWhatPlainApplyCannot(t *testing.T) {
	t.Parallel()
	h, _, w := made(t, oneRealm(`"bind":{"/find":"/posts.read"},"images":{"base":"base"}`, ``))
	text := `{` + protocolOf + `,"bind":{"/api":"./r/own"},"realms":{"r":{"bind":{"/find":"/api"},"images":{"base":"base"},"daemons":{"d":{"image":"base","serve":["own"]}}}}}`
	for range 2 {
		if code, _, errb := w.apply(text); code != 3 {
			t.Fatalf("plain apply: exit %d, stderr:\n%s", code, errb)
		}
	}
	w.writes()
	// The daemon blocks the last Bind once it has a task: the Bind waits for
	// that.
	w.mu.Lock()
	w.before = func(call string) {
		if !strings.HasPrefix(call, "/sys/realm/Bind ") {
			return
		}
		for range 500 {
			code, out, _ := h.sealab("daemon", "show", "d", "--realm", "blog/r")
			if code != 0 || strings.Contains(out, "\ntask ") {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	w.mu.Unlock()
	w.wantReplace(t, "the first run", text, 3, "daemon r/d: made\ninward /api: made\nbind r /find: differs: text \"/api\", realm \"/posts.read\"\n",
		"sealab: realm r: invalid_argument: ", "sealab: realm r: the daemon d is not stopped\n")
	if got := w.kinds(); slices.Contains(got, "RemoveDaemon") {
		t.Errorf("the first run removed a daemon that it made: %v", got)
	}
	w.wantReplace(t, "the second run", text, 0, "realm r: changed\ndaemon r/d: replaced\n")
	w.wantReplace(t, "the third run", text, 0, "")
}

// A daemon with a schedule keeps it, and the replacement starts no task.
func TestReplaceKeepsAScheduleAndStartsNothing(t *testing.T) {
	t.Parallel()
	text := func(arg string) string {
		return oneRealm(`"images":{"base":"base"}`, `"d":{"image":"base","args":["`+arg+`"],"cron":"0 0 1 1 *"}`)
	}
	h, _, w := made(t, text("a"))
	before := daemonShown(t, h, "blog/r", "d")
	w.wantReplace(t, "another argument", text("b"), 0, "daemon r/d: replaced\n")
	after := daemonShown(t, h, "blog/r", "d")
	if after.Cron != before.Cron || !after.NextAt.Equal(before.NextAt) || after.Starts != 0 || after.State != "waiting" {
		t.Errorf("the daemon was %+v, and is %+v", before, after)
	}
}

// A daemon that waits blocks no Bind, so apply leaves it where the Bind stays
// refused. One whose task runs is removed, and comes back with its schedule and
// starts no task.
func TestReplaceBringsAScheduleBackAfterARefusedBind(t *testing.T) {
	t.Parallel()
	const images, daemon = `"images":{"base":"base"}`, `"d":{"image":"base","cron":"0 0 1 1 *"}`
	for _, runs := range []bool{false, true} {
		h, _, w := made(t, oneRealm(images, daemon))
		before := daemonShown(t, h, "blog/r", "d")
		if runs {
			h.must(t, "daemon", "stop", "d", "--realm", "blog/r")
			h.must(t, "daemon", "start", "d", "--now", "--realm", "blog/r")
			h.eventually(t, `task .*`, "daemon", "show", "d", "--realm", "blog/r")
		}
		said, want := []string{"sealab: realm r: invalid_argument: "}, []string{"Bind"}
		if runs {
			said = append(said, "sealab: daemon r/d: came back by its old definition\n")
			want = []string{"Bind", "RemoveDaemon", "Bind", "NewDaemon"}
		}
		w.wantReplace(t, "a wrong limit", oneRealm(images+`,"processes_max":1`, daemon), 3, "processes_max r: missing: text 1, realm -\n", said...)
		if got := w.kinds(); !slices.Equal(got, want) {
			t.Errorf("runs %v: apply wrote %v, want %v", runs, got, want)
		}
		// A daemon that is to start with no wait shows the present time as its
		// next one, so next_at also tells of a start that is yet to come.
		after := daemonShown(t, h, "blog/r", "d")
		if (after.ID == before.ID) == runs || after.Cron != "0 0 1 1 *" || !after.NextAt.Equal(before.NextAt) || after.Starts != 0 || after.State != "waiting" {
			t.Errorf("runs %v: the daemon was %+v, and is %+v", runs, before, after)
		}
		var r realmOut
		if err := json.Unmarshal([]byte(h.must(t, "realm", "show", "--json", "blog/r")), &r); err != nil {
			t.Fatal(err)
		}
		if len(r.Tasks) != 0 {
			t.Errorf("runs %v: the realm has the tasks %+v", runs, r.Tasks)
		}
	}
}

// A daemon that waits and differs is replaced with the daemons that apply takes
// down for a Bind.
func TestReplaceReplacesAWaitingDaemonThatDiffersInATakenDownRealm(t *testing.T) {
	t.Parallel()
	text := func(env, arg string) string {
		return oneRealm(`"images":{"base":"base"},"env":{"A":"`+env+`"}`, `"d":{"image":"base"},"e":{"image":"base","args":["`+arg+`"],"cron":"0 0 1 1 *"}`)
	}
	h, _, w := made(t, text("1", "a"))
	h.eventually(t, `task .*`, "daemon", "show", "d", "--realm", "blog/r")
	w.wantReplace(t, "another env and argument", text("2", "b"), 0, "realm r: changed\ndaemon r/d: replaced\ndaemon r/e: replaced\n")
}

// The names that the daemon serves, the inward names that lead to them and the
// realms that hold them are the same after, and a call in between answers
// unavailable.
func TestReplaceKeepsEachNameOfTheDaemon(t *testing.T) {
	t.Parallel()
	text := func(env string) string {
		return `{` + protocolOf + `,"bind":{"/find":"./r/x"},"realms":{"r":{"images":{"base":"base"},"env":{"A":"` + env + `"},"daemons":{"d":{"image":"base","serve":["x","y"]}}},"s":{"bind":["/find"]}}}`
	}
	h, id, w := made(t, text("1"))
	h.must(t, "realm", "new", "blog/r/low", "--bind", "/x")
	names := func() string {
		return said([]any{sourcesOf(t, h, "blog/r"), sourcesOf(t, h, "blog/r/low"), sourcesOf(t, h, "blog/s"), sourcesOf(t, h, "blog")})
	}
	before := names()
	between := ""
	w.before = func(call string) {
		if strings.HasPrefix(call, "/sys/task/NewDaemon ") {
			_, _, between = h.in(id, "service", "call", "find/Get", "{}")
		}
	}
	w.wantReplace(t, "another env", text("2"), 0, "realm r: changed\ndaemon r/d: replaced\n")
	if after := names(); after != before {
		t.Errorf("the names were\n%s\nand are\n%s", before, after)
	}
	if !strings.Contains(between, "unavailable") {
		t.Errorf("a call in between: %q", between)
	}
}

func TestReplaceWithJSONNamesEachReplacedDaemon(t *testing.T) {
	t.Parallel()
	_, _, w := made(t, oneRealm(rMembers, rDaemon))
	code, out, errb := w.apply(oneRealm(`"images":{"base":"base","runs":"runs"}`, rDaemon), "--replace", "--json")
	want := `{"changes":[{"kind":"realm","realm":"r","status":"changed"},{"kind":"daemon","realm":"r","daemon":"d","status":"replaced"}],"differences":[]}` + "\n"
	if code != 0 || out != want || errb != "" {
		t.Errorf("apply --replace --json: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// An end of the connection in the middle names each daemon that is removed and
// not made again, and the next apply makes it.
func TestReplaceThatEndsNamesTheDaemonsThatAreGone(t *testing.T) {
	t.Parallel()
	const two = rDaemon + `,"e":{"image":"base"}`
	for _, c := range []struct{ name, call, want string }{
		{"the second Bind", "/sys/realm/Bind ", "daemon r/d: made\ndaemon r/e: made\n"},
		{"the NewDaemon", "/sys/task/NewDaemon ", "daemon r/d: made\ndaemon r/e: made\n"},
	} {
		_, _, w := made(t, oneRealm(rMembers, two))
		next := oneRealm(rMembers+`,"workdir":"/srv"`, two)
		binds := 0
		w.before = func(call string) {
			if strings.HasPrefix(call, "/sys/realm/Bind ") {
				binds++
			}
			if strings.HasPrefix(call, c.call) && (c.call != "/sys/realm/Bind " || binds == 2) {
				panic(http.ErrAbortHandler)
			}
		}
		errb := w.wantReplace(t, c.name, next, 1, "", "sealab: unavailable: apply ended: ",
			"Removed and not made again: daemon r/d, daemon r/e; the next apply makes each that is missing when the Linker takes its definition in the text.")
		if strings.Count(errb, "\n") != 1 {
			t.Errorf("%s: stderr:\n%s", c.name, errb)
		}
		w.mu.Lock()
		w.before = nil
		w.mu.Unlock()
		want := c.want
		if c.name == "the second Bind" {
			want = "realm r: changed\n" + want
		}
		w.wantReplace(t, c.name+": the next apply", next, 0, want)
	}
}

// A RemoveDaemon that the Linker refuses leaves its daemon as it was. A daemon
// that apply removed before it comes back when a Bind was to follow, and else is
// made from the text.
func TestReplaceLosesNothingWhenARemovalIsRefused(t *testing.T) {
	t.Parallel()
	const two = rDaemon + `,"e":{"image":"base"}`
	const refusal = "sealab: daemon r/e: internal: the Linker cannot record the change\n"
	differ := strings.Replace(rDaemon, `["a"]`, `["b"]`, 1) + `,"e":{"image":"base","args":["b"]}`
	for _, c := range []struct {
		name, text, want string
		said, wrote      []string
		args             []string
	}{
		{"a blocked change", oneRealm(rMembers+`,"workdir":"/srv"`, two), "workdir r: missing: text \"/srv\", realm -\n",
			[]string{refusal, "sealab: daemon r/d: came back by its old definition\n", "sealab: realm r: invalid_argument: "},
			[]string{"Bind", "RemoveDaemon", "RemoveDaemon", "NewDaemon"}, []string{"a"}},
		{"other arguments", oneRealm(rMembers, differ), "daemon r/d: replaced\nargs r/e: missing: text [\"b\"], realm -\n",
			[]string{refusal}, []string{"RemoveDaemon", "RemoveDaemon", "NewDaemon"}, []string{"b"}},
	} {
		h, _, w := made(t, oneRealm(rMembers, two))
		d, e := daemonShown(t, h, "blog/r", "d"), daemonShown(t, h, "blog/r", "e")
		// The Linker refuses a removal that it cannot record: its state
		// directory is away for the one call.
		state := filepath.Join(filepath.Dir(h.realms), "state")
		away := false
		w.before = func(call string) {
			from, to := state, state+".away"
			if away {
				from, to = to, from
			} else if !strings.HasPrefix(call, removeCall) || !strings.Contains(call, `"daemon":"e"`) {
				return
			}
			if err := os.Rename(from, to); err != nil {
				t.Error(err)
			}
			away = !away
		}
		errb := w.wantReplace(t, c.name, c.text, 3, c.want, c.said...)
		if strings.Contains(errb, "is removed") || strings.Contains(errb, "daemon r/e: came back") {
			t.Errorf("%s: stderr says that a daemon is gone or came back:\n%s", c.name, errb)
		}
		if got := w.kinds(); !slices.Equal(got, c.wrote) {
			t.Errorf("%s: apply wrote %v, want %v", c.name, got, c.wrote)
		}
		if now := daemonShown(t, h, "blog/r", "e"); now.ID != e.ID || now.State == "stopped" {
			t.Errorf("%s: the daemon e was %+v, and is %+v", c.name, e, now)
		}
		want := d.members()
		want.Args = c.args
		now := daemonShown(t, h, "blog/r", "d")
		if x, y := said(want), said(now.members()); x != y {
			t.Errorf("%s: the daemon d is\n%s\nwant\n%s", c.name, y, x)
		}
	}
}

// A connection that ends at RemoveDaemon leaves open whether the daemon is
// removed. The message says so of that daemon, names as removed only one whose
// removal was answered, and the next apply finishes in both cases.
func TestReplaceThatEndsAtARemovalSaysWhatItKnows(t *testing.T) {
	t.Parallel()
	const two = rDaemon + `,"e":{"image":"base"}`
	const goneD = " Removed and not made again: daemon r/d; the next apply makes each that is missing when the Linker takes its definition in the text."
	for _, c := range []struct {
		daemon  string
		removed bool
		gone    string
		next    string
	}{
		{"d", false, "", "realm r: changed\ndaemon r/d: replaced\ndaemon r/e: replaced\n"},
		{"d", true, "", "realm r: changed\ndaemon r/e: replaced\ndaemon r/d: made\n"},
		{"e", false, goneD, "realm r: changed\ndaemon r/e: replaced\ndaemon r/d: made\n"},
		{"e", true, goneD, "realm r: changed\ndaemon r/d: made\ndaemon r/e: made\n"},
	} {
		what := fmt.Sprintf("the removal of %s, made: %v", c.daemon, c.removed)
		h, id, w := made(t, oneRealm(rMembers, two))
		next := oneRealm(rMembers+`,"workdir":"/srv"`, two)
		w.before = func(call string) {
			if !strings.HasPrefix(call, removeCall) || !strings.Contains(call, `"daemon":"`+c.daemon+`"`) {
				return
			}
			if c.removed {
				if code, _, errb := h.in(id, "daemon", "remove", c.daemon, "--realm", "r"); code != 0 {
					t.Error(errb)
				}
			}
			panic(http.ErrAbortHandler)
		}
		errb := w.wantReplace(t, what, next, 1, "",
			"sealab: unavailable: apply ended: the call for daemon r/"+c.daemon+" got no answer, and may have been made. Made before it: nothing."+c.gone)
		if c.gone == "" && strings.Contains(errb, "Removed") {
			t.Errorf("%s: stderr names a daemon as removed:\n%s", what, errb)
		}
		w.mu.Lock()
		w.before = nil
		w.mu.Unlock()
		w.wantReplace(t, what+": the next apply", next, 0, c.next)
	}
}

func TestReplaceIsAMisuseWithPrintAndCheck(t *testing.T) {
	t.Parallel()
	h, id := emptyBlog(t)
	w := front(t, h, id, "")
	for _, args := range [][]string{{"--replace", "--print"}, {"--replace", "--check", "-"}, {"--replace"}} {
		code, out, errb := applyAt(w.socket, blogText, args...)
		if code != 2 || out != "" || !strings.HasPrefix(errb, "sealab: invalid_argument: \"sealab realm apply\" ") {
			t.Errorf("apply %v: exit %d, stdout %q, stderr:\n%s", args, code, out, errb)
		}
	}
	if got := w.all(); len(got) != 0 {
		t.Errorf("apply made calls: %v", got)
	}
}
