package cli

import (
	"os"
	"path/filepath"
	"regexp"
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
		{"realm new", realmNewHelp, "A tether is a path with a text of one or more rules"},
		{"realm bind", realmBindHelp, "A tether is a path with a text of one or more rules"},
		{"realm new", realmNewHelp, "--network WORD[=SOURCE]"},
		{"realm new", realmNewHelp, "Two realms on one podman network reach each other"},
		{"realm new", realmNewHelp, "sealab realm new team --tether /llm --device gpu"},
		{"realm new", realmNewHelp, "pasta:-u,PORT opens UDP port PORT of the host"},
		{"realm new", realmNewHelp, "pasta:-U,PORT gives the task UDP port PORT of the host's loopback"},
		{"realm show", realmShowHelp, "images, networks, "},
		{"realm show", realmShowHelp, "images, its networks, "},
		{"realm bind", realmBindHelp, "--network WORD[=SOURCE]"},
		{"realm bind", realmBindHelp, "sealab realm bind --tether /llm='out tls to api.anthropic.com:443'"},
		{"realm bind", realmBindHelp, "For the root, SOURCE is pasta, or pasta:OPTION,OPTION"},
		{"realm bind", realmBindHelp, "-u,PORT, which opens UDP port PORT of the host to the task"},
		{"realm bind", realmBindHelp, "-U,PORT, which gives the task UDP port PORT of the host's loopback"},
		{"realm bind", realmBindHelp, "A change that adds names, images, networks"},
		{"task run", taskRunHelp, "no network unless --network names one or"},
		{"task run", taskRunHelp, "  --network WORD "},
		{"task show", taskShowHelp, "realm, image, network, "},
		{"daemon new", daemonNewHelp, "  --network WORD "},
		{"daemon list", daemonListHelp, "NETWORK is the\nword of its tasks' network"},
		{"top", topViewHelp, "NET marks the network of a line: ⇄ for a network and ⇢ for tethers"},
		{"top", topViewHelp, "A blank NET of a task or a daemon means neither"},
		{"top", topViewHelp, "⇄⇢ on the line of a realm that holds both"},
		{"view realm", viewRealmHelp, "images, networks, tethers, devices"},
		{"the guide", core, "A task has the network that it names"},
		{"the guide", core, "volumes, images, networks, "},
		{"the task topic", task, "Each `--device WORD` gives a task one device of its realm."},
		{"the realm topic", realm, "`--tether PATH` lends a tether"},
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

// networkWord is a way to a network that is no tether.
var networkWord = regexp.MustCompile(`--network\b|\bpasta:|\binet\b|\blan=`)

// Tethers are the one way to a network that the examples show. A task of a
// realm is given a network by a word in one place, "Networks of the host", for
// a host without sealab-tether. A unit of the host is no task, so it takes --network.
func TestNoExampleGivesATaskANetworkByAWord(t *testing.T) {
	check := func(name, text string) {
		text = regexp.MustCompile(`\\\n\s*`).ReplaceAllString(text, " ")
		for line := range strings.Lines(text) {
			if networkWord.MatchString(line) && !strings.Contains(line, "host unit") {
				t.Errorf("%s: %s", name, strings.TrimSpace(line))
			}
		}
	}
	files, err := filepath.Glob("../../docs/reference/*.md")
	if err != nil || len(files) == 0 {
		t.Fatalf("no reference: %v", err)
	}
	for _, f := range append(files, "../../README.md", "../../bridge/try.sh") {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		if strings.HasSuffix(f, ".sh") {
			check(f, text)
			continue
		}
		var blocks strings.Builder
		var heading string
		fenced := false
		for line := range strings.Lines(text) {
			switch {
			case strings.HasPrefix(strings.TrimSpace(line), "```"):
				fenced = !fenced
			case !fenced && strings.HasPrefix(line, "## "):
				heading = strings.TrimSpace(line)
			case fenced && heading != "## Networks of the host":
				blocks.WriteString(line)
			}
		}
		check(f, blocks.String())
	}
	for _, noun := range nounOrder {
		for _, v := range nouns[noun] {
			_, examples, _ := strings.Cut(v.help, "\nExamples:\n")
			examples, _, _ = strings.Cut(examples, "\nUsage:")
			check("the help of "+v.name(), examples)
		}
	}
	check("the guide", wholeGuide())
}

// "Networks of the host" says that a network is beside the tethers.
func TestTheSectionOnNetworksSaysThatANetworkLeavesTheTethersAside(t *testing.T) {
	b, err := os.ReadFile("../../docs/reference/realms.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(b), "\n## Networks of the host\n")
	section, _, _ = strings.Cut(section, "\n## ")
	for _, s := range []string{
		"A start that names a network has that network, and leaves the realm's tethers aside.",
		"So a realm that holds a network and a tether is not closed by default",
	} {
		if !ok || !strings.Contains(section, s) {
			t.Errorf("the section does not say %q", s)
		}
	}
}
