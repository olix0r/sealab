package cli

import (
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// eventually runs the command until its standard output has the line, and
// returns that output. A daemon starts its first task after the call of New.
func (h *testHost) eventually(t *testing.T, line string, args ...string) string {
	t.Helper()
	re := regexp.MustCompile("(?m)^" + line + "$")
	var out string
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		out = h.must(t, args...)
		if re.MatchString(out) {
			return out
		}
	}
	t.Fatalf("sealab %s never printed the line %q; the last output was\n%s", quoteArgs(args), line, out)
	return ""
}

func TestDaemonVerbsOnTheHost(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "team", "--image", "runs")

	out := h.must(t, "daemon", "new", "live", "--realm", "team", "--env", "K=v", "--workdir", "/tmp", "runs", "--", "sh", "-c", "serve it")
	wantLines(t, "daemon new", out, `daemon  live`, `id      [a-z0-9]{8}`, `realm   team`, `image   runs=localhost/runs:dev`,
		`command sh -c 'serve it'`, `workdir /tmp`, `env     K=v`, `state   .*`, `starts  [01]`)
	id := regexp.MustCompile(`id      ([a-z0-9]{8})`).FindStringSubmatch(out)[1]

	out = h.eventually(t, `state   running`, "daemon", "show", "live", "--realm", "team")
	wantLines(t, "daemon show", out, `task    [a-z0-9]{8}`, `starts  1`)
	task := regexp.MustCompile(`task    ([a-z0-9]{8})`).FindStringSubmatch(out)[1]
	out = h.must(t, "daemon", "list")
	wantLines(t, "daemon list", out, `DAEMON +ID +REALM +IMAGE +NETWORK +DEVICES +STATE +STARTS +LAST +CRON +SERVE`, `live +`+id+` +team +runs +- +- +running +1 +- +- +-`)
	out = h.must(t, "daemon", "list", "--realm", "team")
	wantLines(t, "daemon list --realm", out, `live +`+id+` +team +runs +- +- +running +1 +- +- +-`)

	// A task of the daemon is a task: show names the daemon.
	out = h.must(t, "task", "show", task)
	wantLines(t, "task show", out, `task    `+task, `daemon  live`, `state   running`)

	// The tree of task list, and realm show, draw the daemon above its task.
	out = h.must(t, "task", "list", "--realm", "team")
	wantLines(t, "task list", out, `TASK +LABEL +REALM +IMAGE +STATE +STATUS +TIME +LOG`,
		id+` +live +team +runs +running +- +- +1 start, running.*`, `  `+task+` +- +team +runs +running +- +.*`)
	out = h.must(t, "realm", "show", "team")
	wantLines(t, "realm show", out, `TASK +LABEL +IMAGE +STATE +STATUS`, id+` +live +runs +running +-`, `  `+task+` +- +runs +running +-`)

	// A stop ends the task, and keeps the daemon as a row.
	if out = h.must(t, "daemon", "stop", "live", "--realm", "team"); out != "daemon live stopped\n" {
		t.Fatalf("daemon stop printed %q", out)
	}
	if out = h.must(t, "daemon", "stop", "live", "--realm", "team"); out != "daemon live stopped\n" {
		t.Fatalf("a second daemon stop printed %q", out)
	}
	out = h.must(t, "realm", "show", "team")
	wantLines(t, "realm show after the stop", out, id+` +live +runs +stopped +-`)
	wantAbsent(t, "realm show after the stop", out, task)
	out = h.must(t, "daemon", "show", "live", "--realm", "team")
	wantLines(t, "daemon show after the stop", out, `state   stopped`, `last    stopped( [0-9]+)? at [0-9T:Z-]+`)

	h.must(t, "daemon", "start", "live", "--realm", "team")
	h.eventually(t, `starts  2`, "daemon", "show", "live", "--realm", "team")
	if out = h.must(t, "daemon", "remove", "live", "--realm", "team"); out != "daemon live removed\n" {
		t.Fatalf("daemon remove printed %q", out)
	}
	if out = h.must(t, "daemon", "list"); out != "DAEMON  ID  REALM  IMAGE  NETWORK  DEVICES  STATE  STARTS  LAST  CRON  SERVE\n" {
		t.Fatalf("daemon list after the removal:\n%s", out)
	}
	if out = h.must(t, "task", "list"); strings.Contains(out, task) {
		t.Fatalf("the task of a removed daemon stays:\n%s", out)
	}
}

// A daemon is starting while its task starts, and a wait for it to run ends.
func TestTheDaemonVerbsSayStartingWhileTheTaskStarts(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "team", "--image", "runs")
	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	t.Cleanup(release)
	h.runner.mu.Lock()
	h.runner.hold = hold
	h.runner.mu.Unlock()
	h.must(t, "daemon", "new", "live", "--realm", "team", "runs")

	out := h.eventually(t, `state   starting`, "daemon", "show", "live", "--realm", "team")
	wantLines(t, "daemon show", out, `task    [a-z0-9]{8}`, `starts  0`)
	out = h.must(t, "daemon", "list")
	wantLines(t, "daemon list", out, `live +[a-z0-9]{8} +team +runs +- +- +starting +0 +- +- +-`)
	if out = h.must(t, "daemon", "start", "live", "--realm", "team"); out != "daemon live starting\n" {
		t.Errorf("daemon start printed %q", out)
	}
	release()
	h.eventually(t, `state   running`, "daemon", "show", "live", "--realm", "team")
}

func TestADaemonWithCronWaitsAndShowsItsExpression(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "team", "--image", "runs")
	expr := "0 3 1 * *"
	out := h.must(t, "daemon", "new", "refresh", "--realm", "team", "--cron", expr, "runs", "--", "python3", "-m", "app.refresh")
	wantLines(t, "daemon new --cron", out, `cron    0 3 1 \* \*  \(UTC\)`, `state   waiting until [0-9T:Z-]+`, `starts  0`)
	out = h.must(t, "daemon", "show", "refresh", "--realm", "team")
	wantLines(t, "daemon show", out, `cron    0 3 1 \* \*  \(UTC\)`, `state   waiting until [0-9T:Z-]+`, `starts  0`)
	out = h.must(t, "daemon", "list")
	wantLines(t, "daemon list", out, `DAEMON +ID +REALM +IMAGE +NETWORK +DEVICES +STATE +STARTS +LAST +CRON +SERVE`, `refresh +[a-z0-9]{8} +team +runs +- +- +waiting until [0-9T:Z-]+ +0 +- +0 3 1 \* \* +-`)
	out = h.must(t, "daemon", "list", "--json")
	if !strings.Contains(out, `"cron":"0 3 1 * *"`) || !strings.Contains(out, `"next_at":"`) {
		t.Fatalf("daemon list --json:\n%s", out)
	}
	code, _, errb := h.sealab("daemon", "new", "bad", "--realm", "team", "--cron", "0 3 * *", "runs")
	if code == 0 || !strings.Contains(errb, "invalid_argument") || !strings.Contains(errb, "five fields") {
		t.Errorf("daemon new with a bad expression: exit %d, %q", code, errb)
	}
}

// The help of daemon new says which path a server receives.
func TestTheHelpOfDaemonNewSaysWhichCallerAServerReceives(t *testing.T) {
	_, out, _ := run("daemon", "new", "--help")
	help := strings.Join(strings.Fields(out), " ")
	if want := "carries in Sealab-Realm the path of its caller, by ids, from the lowest realm that holds the caller and the daemon."; !strings.Contains(help, want) {
		t.Errorf("the help does not say %q", want)
	}
}

func TestADaemonThatServesShowsItsNames(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "team", "--image", "runs")
	out := h.must(t, "daemon", "new", "inbox", "--realm", "team", "--serve", "inbox", "--serve", "admin", "runs", "--", "python3", "-m", "app.inbox")
	wantLines(t, "daemon new --serve", out, `serve   inbox, admin`)
	out = h.must(t, "daemon", "show", "inbox", "--realm", "team")
	wantLines(t, "daemon show", out, `serve   inbox, admin`)
	out = h.must(t, "daemon", "show", "inbox", "--realm", "team", "--json")
	if !strings.Contains(out, `"serve":["inbox","admin"]`) {
		t.Errorf("daemon show --json:\n%s", out)
	}
	out = h.must(t, "realm", "show", "team")
	wantLines(t, "realm show", out, `/inbox +.*`, `/admin +.*`)
	code, _, errb := h.sealab("daemon", "new", "both", "--realm", "team", "--serve", "x", "--cron", "0 3 * * *", "runs")
	if code != 2 || !strings.Contains(errb, `takes --serve or --cron, not both`) {
		t.Errorf("daemon new with --serve and --cron: exit %d, %q", code, errb)
	}
	out = h.must(t, "daemon", "new", "plain", "--realm", "team", "runs")
	wantAbsent(t, "daemon new without --serve", out, "serve")
}

func TestADaemonVerbNeedsItsNameItsImageAndItsRealm(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "team", "--image", "runs")
	for _, c := range []struct {
		args []string
		line string
	}{
		{[]string{"daemon", "new", "--realm", "team"}, `"sealab daemon new" needs NAME and IMAGE`},
		{[]string{"daemon", "new", "live", "--realm", "team"}, `"sealab daemon new" needs IMAGE after NAME`},
		{[]string{"daemon", "new", "live", "runs"}, `"sealab daemon new" needs --realm: a daemon is in a realm`},
		{[]string{"daemon", "new", "live", "runs", "extra", "--realm", "team"}, `"extra" comes after IMAGE; the task's own arguments go after --`},
		{[]string{"daemon", "show", "--realm", "team"}, `"sealab daemon show" needs NAME`},
		{[]string{"daemon", "show", "live"}, `"sealab daemon show" needs --realm: a daemon is in a realm`},
		{[]string{"daemon", "stop", "a", "b", "--realm", "team"}, `"sealab daemon stop" takes one NAME, and "b" is a second`},
	} {
		code, out, errb := h.sealab(c.args...)
		if code != 2 || out != "" || !strings.HasPrefix(errb, "sealab: invalid_argument: "+c.line+"\n") {
			t.Errorf("sealab %s: exit %d, stdout %q, stderr %q, want the line %q", quoteArgs(c.args), code, out, errb, c.line)
		}
	}
	code, _, errb := h.sealab("daemon", "show", "nosuch", "--realm", "team")
	if code == 0 || !strings.Contains(errb, "daemon nosuch not found in realm team") {
		t.Errorf("show of a daemon that is none: exit %d, %q", code, errb)
	}
}

func TestTheHelpOfDaemonOpensWithItsLine(t *testing.T) {
	code, out, _ := run("daemon", "--help")
	if code != 0 || !strings.HasPrefix(out, "A daemon is a standing order to run a task.\n") {
		t.Errorf("the help of daemon: exit %d\n%s", code, out)
	}
	code, out, _ = run("help", "daemon")
	if code != 0 || !strings.HasPrefix(out, "A daemon is a standing order to run a task.\n") {
		t.Errorf("sealab help daemon: exit %d\n%s", code, out)
	}
}

// A daemon that is stopped has not ended: only a task has.
func TestADaemonHasNotEnded(t *testing.T) {
	for _, state := range []string{"running", "waiting", "stopped"} {
		if (&taskOut{State: state, isDaemon: true}).ended() {
			t.Errorf("a daemon in the state %q has ended", state)
		}
	}
	for _, state := range []string{"exited", "failed", "stopped"} {
		if !(&taskOut{State: state}).ended() {
			t.Errorf("a task in the state %q has not ended", state)
		}
	}
}

// A task's verb that gets the name or the id of a daemon says that it is one,
// and names its last task when it has one.
func TestATaskVerbOfADaemonSaysThatItIsOne(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "team", "--image", "runs")
	h.must(t, "daemon", "new", "bot", "--realm", "team", "runs")
	out := h.eventually(t, `state +running`, "daemon", "show", "bot", "--realm", "team")
	_, rest, _ := strings.Cut(out, "\ntask ")
	first := strings.Fields(rest)[0]
	h.runner.end(first, 1, "")
	var last string
	h.eventually(t, `starts +2`, "daemon", "show", "bot", "--realm", "team")
	out = h.eventually(t, `state +running`, "daemon", "show", "bot", "--realm", "team")
	_, rest, _ = strings.Cut(out, "\ntask ")
	last = strings.Fields(rest)[0]
	out = h.must(t, "daemon", "show", "bot", "--realm", "team", "--json")
	_, rest, _ = strings.Cut(out, `"id":"`)
	id, _, _ := strings.Cut(rest, `"`)
	h.must(t, "daemon", "new", "nightly", "--realm", "team", "--cron", "0 3 1 1 *", "runs")

	for _, verb := range []string{"show", "wait", "output"} {
		for ref, why := range map[string]string{
			"bot":     "bot is a daemon, and its last task is " + last,
			id:        id + " is a daemon, and its last task is " + last,
			"nightly": "nightly is a daemon, and it has no task",
		} {
			code, _, errb := h.sealab("task", verb, "--realm", "team", ref)
			want := "sealab: not_found: task " + ref + " not found in realm team: " + why + "\n"
			if code != 1 || !strings.Contains(errb, want) {
				t.Errorf("task %s %s: exit %d, stderr %q, want %q", verb, ref, code, errb, want)
			}
		}
	}
}
