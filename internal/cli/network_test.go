package cli

import (
	"strings"
	"testing"
)

const inet = "pasta:--map-guest-addr,none,-T,22"

// A realm holds a network by a word, realm show prints it on the host and in
// the realm, and a task that gives the word has the host's network.
func TestARealmAndATaskShowTheirNetwork(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--network", "inet="+inet)
	h.must(t, "realm", "new", "team", "--image", "runs", "--bind", "sealab.task", "--bind", "sealab.realm", "--network", "inet")
	h.must(t, "realm", "bind", "--network", "db=backend")
	h.must(t, "realm", "bind", "team", "--network", "db")
	plain := h.task(t, "team")
	id := strings.TrimSpace(h.must(t, "task", "run", "--detach", "--realm", "team", "--network", "inet", "runs"))
	if s := h.runner.starts; s[0].Network != "" || s[1].Network != inet {
		t.Errorf("the starts have the networks %q and %q, want none and %q", s[0].Network, s[1].Network, inet)
	}
	table := []string{`NETWORK +SOURCE`, `db +backend`, `inet +` + inet}
	wantLines(t, "realm show", h.must(t, "realm", "show", "team"), append(table,
		`TASK +LABEL +IMAGE +NETWORK +STATE +STATUS`, id+` +- +runs +inet +running +-`, plain+` +- +runs +- +running +-`)...)
	_, own, _ := h.in(id, "realm", "show")
	wantLines(t, "realm show in the task", own, table...)
	wantLines(t, "task show", h.must(t, "task", "show", id), `network +inet`)
	if out := h.must(t, "task", "show", plain); strings.Contains(out, "network") {
		t.Errorf("task show of a task with no network prints\n%s", out)
	}
	// --network WORD is short for --network WORD=WORD below another realm.
	h.must(t, "realm", "new", "team/low", "--network", "inet")
	out := h.must(t, "realm", "show", "team/low")
	wantLines(t, "realm show below", out, `inet +`+inet)
	h.must(t, "realm", "new", "bare", "--image", "runs")
	h.task(t, "bare")
	if out := h.must(t, "realm", "show", "bare"); strings.Contains(out, "NETWORK") {
		t.Errorf("realm show of a realm with no network prints\n%s", out)
	}
}

// daemon list and daemon show name the network of each daemon.
func TestADaemonShowsItsNetwork(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--network", "inet=pasta")
	h.must(t, "realm", "new", "team", "--image", "runs", "--network", "inet")
	wantLines(t, "daemon new", h.must(t, "daemon", "new", "live", "--realm", "team", "--network", "inet", "runs"), `network +inet`)
	h.must(t, "daemon", "new", "calm", "--realm", "team", "runs")
	wantLines(t, "daemon list", h.must(t, "daemon", "list"), `DAEMON +ID +REALM +IMAGE +NETWORK +DEVICES +STATE +STARTS +LAST +CRON +SERVE`,
		`calm +[a-z0-9]{8} +team +runs +- .*`, `live +[a-z0-9]{8} +team +runs +inet .*`)
	if out := h.must(t, "daemon", "show", "calm", "--realm", "team"); strings.Contains(out, "network") {
		t.Errorf("daemon show of a daemon with no network prints\n%s", out)
	}
}

// A malformed --network is a wrong use and starts nothing, and a task takes one
// network.
func TestAMalformedNetworkIsAWrongUse(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "bind", "--network", "a=pasta", "--network", "b=pasta")
	h.must(t, "realm", "new", "team", "--image", "runs", "--network", "a", "--network", "b")
	for _, args := range [][]string{
		{"realm", "new", "x", "--network", "=pasta"},
		{"realm", "bind", "team", "--network", "c="},
		{"realm", "new", "x", "--network", "a=inet", "--network", "a=inet"},
		{"task", "run", "--detach", "--realm", "team", "--network", "a", "--network", "b", "runs"},
	} {
		if code, _, errb := h.sealab(args...); code != 2 || !strings.Contains(errb, "--network") {
			t.Errorf("%q: exit %d, %q", args, code, errb)
		}
	}
	if n := len(h.runner.starts); n != 0 {
		t.Errorf("%d tasks started", n)
	}
}

// unbroken is s with one space for each run of spaces and line ends, so that a
// test holds the words of a help and not where its lines break.
func unbroken(s string) string { return strings.Join(strings.Fields(s), " ") }

// The helps and the guide say how a realm holds a network, how a task takes
// one, and what a task without one has.
func TestTheHelpsAndTheGuideSayWhatANetworkIs(t *testing.T) {
	_, core, _ := run("skill")
	_, task, _ := run("skill", "task")
	_, realm, _ := run("skill", "realm")
	for _, c := range []struct{ name, text, want string }{
		{"the top help", topHelp(), "a task runs in a container with the network that its start names, else its realm's tethers, else no network."},
		{"realm new", realmNewHelp, "A tether is one line to one place, and not the whole connection of the host."},
		{"realm bind", realmBindHelp, "A tether is one line to one place, and not the whole connection of the host."},
		{"realm new", realmNewHelp, "--network WORD[=SOURCE]"},
		{"realm new", realmNewHelp, "Two realms on one podman network reach each other"},
		{"realm new", realmNewHelp, "sealab realm new team --network inet --device gpu"},
		{"realm new", realmNewHelp, "pasta:-u,PORT opens UDP port PORT of the host"},
		{"realm new", realmNewHelp, "pasta:-U,PORT gives the task UDP port PORT of the host's loopback"},
		{"realm show", realmShowHelp, "images, networks, "},
		{"realm show", realmShowHelp, "images, its networks, "},
		{"realm bind", realmBindHelp, "--network WORD[=SOURCE]"},
		{"realm bind", realmBindHelp, "sealab realm bind --network inet=pasta:--map-guest-addr,none"},
		{"realm bind", realmBindHelp, "For the root, SOURCE is pasta, or pasta:OPTION,OPTION"},
		{"realm bind", realmBindHelp, "-u,PORT, which opens UDP port PORT of the host to the task"},
		{"realm bind", realmBindHelp, "-U,PORT, which gives the task UDP port PORT of the host's loopback"},
		{"realm bind", realmBindHelp, "A change that adds names, images, networks"},
		{"task run", taskRunHelp, "no network unless --network names one or"},
		{"task run", taskRunHelp, "  --network WORD "},
		{"task show", taskShowHelp, "realm, image, network, "},
		{"daemon new", daemonNewHelp, "  --network WORD "},
		{"daemon list", daemonListHelp, "NETWORK is the\nword of its tasks' network"},
		{"top", topViewHelp, "NET is the word of the network"},
		{"top", topViewHelp, "or \"tether\" for one with tethers"},
		{"top", topViewHelp, "⇢ when it holds a tether and ⇄⇢ for both"},
		{"view realm", viewRealmHelp, "images, networks, tethers, devices"},
		{"the guide", core, "A task has the network that it names"},
		{"the guide", core, "volumes, images, networks, "},
		{"the task topic", task, "`--network WORD` gives a task one network of its realm"},
		{"the realm topic", realm, "`--network WORD=SOURCE`"},
		{"the skill", skillText, "a container with no network by default"},
	} {
		if !strings.Contains(unbroken(c.text), unbroken(c.want)) {
			t.Errorf("%s does not say %q", c.name, c.want)
		}
	}
}

// The help of realm bind names each option that opens a UDP port once: a list
// of the options and a second list of what some of them do would differ with
// time.
func TestTheHelpOfRealmBindNamesEachUDPOptionOnce(t *testing.T) {
	for _, option := range []string{"-u,PORT", "-U,PORT"} {
		if n := strings.Count(unbroken(realmBindHelp), option); n != 1 {
			t.Errorf("the help of realm bind names %s %d times, want once", option, n)
		}
	}
}
