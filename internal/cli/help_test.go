package cli

import (
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Each way to ask for help prints the help of that part, on standard output,
// and exits 0.
func TestEachWayToAskForHelpPrintsItsText(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, topHelp()},
		{[]string{"help"}, topHelp()},
		{[]string{"--help"}, topHelp()},
		{[]string{"-h"}, topHelp()},
		{[]string{"realm"}, nounHelp("realm")},
		{[]string{"realm", "--help"}, nounHelp("realm")},
		{[]string{"help", "task"}, nounHelp("task")},
		{[]string{"realm", "new", "--help"}, realmNewHelp},
		{[]string{"realm", "new", "daftpunk", "--bind", "x", "-h"}, realmNewHelp},
		{[]string{"realm", "list", "--help"}, realmListHelp},
		{[]string{"realm", "show", "--help"}, realmShowHelp},
		{[]string{"help", "realm", "show"}, realmShowHelp},
		{[]string{"realm", "bind", "--help"}, realmBindHelp},
		{[]string{"realm", "remove", "--help"}, realmRemoveHelp},
		{[]string{"realm", "apply", "--help"}, realmApplyHelp},
		{[]string{"task"}, nounHelp("task")},
		{[]string{"task", "--help"}, nounHelp("task")},
		{[]string{"task", "run", "--help"}, taskRunHelp},
		{[]string{"task", "list", "--help"}, taskListHelp},
		{[]string{"task", "show", "--help"}, taskShowHelp},
		{[]string{"task", "wait", "--help"}, taskWaitHelp},
		{[]string{"task", "output", "--help"}, taskOutputHelp},
		{[]string{"task", "stop", "--help"}, taskStopHelp},
		{[]string{"task", "remove", "--help"}, taskRemoveHelp},
		{[]string{"service"}, nounHelp("service")},
		{[]string{"service", "--help"}, nounHelp("service")},
		{[]string{"service", "list", "--help"}, serviceListHelp},
		{[]string{"service", "describe", "--help"}, serviceDescribeHelp},
		{[]string{"service", "call", "--help"}, serviceCallHelp},
		{[]string{"host"}, nounHelp("host")},
		{[]string{"host", "--help"}, nounHelp("host")},
		{[]string{"host", "unit", "--help"}, hostUnitHelp},
		{[]string{"help", "task", "run"}, taskRunHelp},
	} {
		code, out, errb := run(c.args...)
		if code != 0 || out != c.want || errb != "" {
			t.Errorf("%q: exit %d, stderr %q, stdout:\n%s\nwant:\n%s", c.args, code, errb, out, c.want)
		}
	}
}

// helpParts are the parts of the help of a verb, as the text writes them.
type helpParts struct {
	line, description, examples, usage, options, last string
}

// partsOf splits the help of a verb at its headings. It fails t when a
// heading is missing or out of order.
func partsOf(t *testing.T, name, help string) helpParts {
	t.Helper()
	var p helpParts
	rest := help
	for _, step := range []struct {
		sep string
		to  *string
	}{{"\n\n", &p.line}, {"\n\nExamples:\n", &p.description}, {"\n\nUsage:\n", &p.examples}, {"\n\nOptions:\n", &p.usage}, {"\n\n", &p.options}} {
		var ok bool
		if *step.to, rest, ok = strings.Cut(rest, step.sep); !ok {
			t.Errorf("the help of %s lacks %q after %q", name, step.sep, *step.to)
			return p
		}
	}
	p.last = rest
	return p
}

// Each verb's help has its parts in order: one line, a description of at most
// two paragraphs and fifteen lines, examples, a usage, options, and the line that
// names the guide.
func TestEachVerbHelpHasItsParts(t *testing.T) {
	for noun, verbs := range nouns {
		for _, v := range verbs {
			name := noun + " " + v.verb
			p := partsOf(t, name, v.help)
			if p.line == "" || strings.Contains(p.line, "\n") || !strings.HasSuffix(p.line, ".") {
				t.Errorf("the help of %s does not start with one line that ends in a period: %q", name, p.line)
			}
			if n, gaps := strings.Count(p.description, "\n")+1-strings.Count(p.description, "\n\n"), strings.Count(p.description, "\n\n"); p.description == "" || n > 15 || gaps > 1 || strings.Contains(p.description, "\n\n\n") {
				t.Errorf("the description of %s has %d lines of text and %d empty lines, and it has from 1 to 15 and at most 1:\n%s", name, n, gaps, p.description)
			}
			if examples := strings.Split(p.examples, "\n"); len(examples) == 0 || !slices.ContainsFunc(examples, func(l string) bool { return strings.HasPrefix(l, "  sealab "+name) }) {
				t.Errorf("the help of %s has no example of the command:\n%s", name, p.examples)
			}
			if p.last != guideLine+"\n" {
				t.Errorf("the help of %s ends with %q, and it ends with %q", name, p.last, guideLine)
			}
		}
	}
}

// Each verb's help gives, under Options, exactly the flags that the verb takes
// and the flags that every command takes, except --realm for "host unit" and
// "realm apply". Its usage starts "sealab NOUN VERB" and shows no flag that the
// verb lacks.
func TestEachOptionsPartGivesExactlyTheFlagsOfItsVerb(t *testing.T) {
	for noun, verbs := range nouns {
		for _, v := range verbs {
			name := noun + " " + v.verb
			p := partsOf(t, name, v.help)
			want := []string{"help", "json"}
			if name != "host unit" && name != "realm apply" {
				want = append(want, "realm")
			}
			for f := range v.flags {
				want = append(want, f)
			}
			slices.Sort(want)
			var got []string
			for _, o := range optionsOf(v.help) {
				m := flagName.FindStringSubmatch(o)
				if m == nil {
					t.Errorf("sealab %s: the option %q names no flag", name, o)
					continue
				}
				got = append(got, m[1])
				letter := ""
				for l, long := range short {
					if long == m[1] {
						letter = "-" + l + ", "
					}
				}
				if m[1] != "help" && !strings.HasPrefix(o, letter+"--"+m[1]) {
					t.Errorf("sealab %s: the option %q does not start %q", name, o, letter+"--"+m[1])
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("sealab %s: the options give the flags %v, and the verb takes %v", name, got, want)
			}
			if !strings.HasPrefix(p.usage, "  sealab "+name+" ") || strings.Contains(p.usage, "\n") {
				t.Errorf("sealab %s: the usage is not one line that starts with the command:\n%s", name, p.usage)
			}
			var shown []string
			for _, m := range flagName.FindAllStringSubmatch(p.usage, -1) {
				shown = append(shown, m[1])
			}
			for _, f := range shown {
				if _, ok := v.flags[f]; !ok {
					t.Errorf("sealab %s: the usage shows --%s, which the verb lacks", name, f)
				}
			}
		}
	}
}

// The top help gives, after NOUN VERB, the first line of each verb's help, and
// the help of a noun gives it after VERB.
func TestTheTopHelpAndTheNounHelpGiveEachVerbsLine(t *testing.T) {
	top := topHelp()
	for noun, verbs := range nouns {
		nounText := nounHelp(noun)
		for _, v := range verbs {
			line := firstLine(v.help)
			if !regexp.MustCompile(`(?m)^  ` + noun + ` ` + v.verb + `\s+` + regexp.QuoteMeta(line) + `$`).MatchString(top) {
				t.Errorf("the top help lacks %q after %s %s:\n%s", line, noun, v.verb, top)
			}
			if !regexp.MustCompile(`(?m)^  ` + v.verb + `\s+` + regexp.QuoteMeta(line) + `$`).MatchString(nounText) {
				t.Errorf("the help of %s lacks %q after %s:\n%s", noun, line, v.verb, nounText)
			}
		}
	}
}

var flagName = regexp.MustCompile(`--([a-z][a-z-]*)`)

// shellWords splits a command line as sh does for words in single or double
// quotes, with no expansion.
func shellWords(t *testing.T, line string) []string {
	t.Helper()
	var words []string
	var w strings.Builder
	inWord := false
	var quote rune
	for _, r := range line {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			w.WriteRune(r)
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t':
			if inWord {
				words = append(words, w.String())
				w.Reset()
				inWord = false
			}
		default:
			w.WriteRune(r)
			inWord = true
		}
	}
	if quote != 0 {
		t.Fatalf("an open quote in %q", line)
	}
	if inWord {
		words = append(words, w.String())
	}
	return words
}

// wantACommand fails t unless line is a command of the command line that it
// accepts as written. See commandFault.
func wantACommand(t *testing.T, line string) {
	t.Helper()
	if why := commandFault(t, line); why != "" {
		t.Errorf("%q: %s", line, why)
	}
}

// commandFault says why line is no command of the command line that it
// accepts as written, or "" when it is one: a noun and a verb that exist, with
// flags and arguments that the verb's parser takes, or a way to ask for help.
func commandFault(t *testing.T, line string) string {
	t.Helper()
	words := shellWords(t, line)
	// A pipe and a redirection are the shell's, and end the command.
	if i := slices.IndexFunc(words, func(w string) bool { return w == "|" || w == "<" || w == ">" }); i >= 0 {
		words = words[:i]
	}
	if len(words) < 2 || words[0] != "sealab" {
		return "it is not a sealab command"
	}
	if words[1] == "help" || strings.HasPrefix(words[1], "-") || words[1] == "skill" {
		if words[1] == "skill" {
			// skill refuses a verb that it lacks before it gives its help.
			words = append(words, "--help")
		}
		if code, out, errb := run(words[1:]...); code != 0 || out == "" {
			return fmt.Sprintf("exit %d, %q", code, errb)
		}
		return ""
	}
	if words[1] == "linker" {
		if _, err := parseLinker(words[2:], io.Discard, io.Discard); err != nil {
			return fmt.Sprintf("it does not parse: %v", err)
		}
		return ""
	}
	if words[1] == "version" {
		if a, err := versionCommand.parse(words[2:]); err != nil || a.help {
			return fmt.Sprintf("it does not parse: %v", err)
		}
		return ""
	}
	if words[1] == "top" {
		if a, err := topCommand.parse(words[2:]); err != nil || a.help {
			return fmt.Sprintf("it does not parse: %v", err)
		}
		return ""
	}
	if len(words) < 3 {
		return "it names no verb"
	}
	v := findVerb(words[1], words[2])
	if v == nil {
		return "it names no noun and verb of the command line"
	}
	a, err := v.parse(words[3:])
	if err != nil || a.help {
		return fmt.Sprintf("it does not parse: %v", err)
	}
	return ""
}

// "task answer" is no verb: the command gets the refusal that any missing verb gets.
func TestTaskAnswerIsNoVerb(t *testing.T) {
	code, out, errb := runAt(filepath.Join(t.TempDir(), "none.sock"), "task", "answer", "x")
	want := fmt.Sprintf("task has no verb %q; its verbs are %s", "answer", verbNames("task"))
	if code != 2 || out != "" || !strings.Contains(errb, want) {
		t.Errorf("task answer x: exit %d, stdout %q, stderr %q, want %q", code, out, errb, want)
	}
}

// The top help lists the verbs of task that the command line has, and no help
// text says that a task has an answer.
func TestTheHelpHoldsNoAnswerOfATask(t *testing.T) {
	top := topHelp()
	for _, v := range nouns["task"] {
		if !strings.Contains(top, "  task "+v.verb+" ") {
			t.Errorf("the top help does not list task %s:\n%s", v.verb, top)
		}
	}
	helps := map[string]string{"top": top, "task": nounHelp("task")}
	for _, noun := range []string{"realm", "task", "service", "host"} {
		for _, v := range nouns[noun] {
			helps[noun+" "+v.verb] = v.help
		}
	}
	for name, h := range helps {
		for _, bad := range []string{"task answer", "its answer", "own answer", "the answer"} {
			if strings.Contains(strings.Join(strings.Fields(h), " "), bad) {
				t.Errorf("the help of %s says %q", name, bad)
			}
		}
	}
}

// helpCommands are the patterns of a command that a help text shows outside
// its usage lines: in double quotes, on a line of its own, or after a colon at
// the end of a line.
var helpCommands = []*regexp.Regexp{
	regexp.MustCompile(`"(sealab [^"]+)"`),
	regexp.MustCompile(`(?m)^\s+(sealab .+)$`),
	regexp.MustCompile(`(?m): (sealab .+)$`),
}

// withoutUsage is a help without its Usage part, whose lines show a command in
// the form of a pattern, with [options] and NOUN.
func withoutUsage(help string) string {
	before, rest, ok := strings.Cut(help, "Usage:\n")
	if !ok {
		return help
	}
	_, after, _ := strings.Cut(rest, "\n\n")
	return before + after
}

// withoutNounPointer is a help without the line that points from a noun to the
// help of its verbs: it shows a pattern, with VERB.
func withoutNounPointer(help string) string {
	return regexp.MustCompile(`(?m)^Each verb has its own options: sealab .*\n`).ReplaceAllString(help, "")
}

// Each command that a help text shows parses as the command line reads it.
func TestEachCommandThatTheHelpShowsParses(t *testing.T) {
	helps := []string{topHelp(), versionHelp}
	for _, noun := range nounOrder {
		helps = append(helps, nounHelp(noun))
		for _, v := range nouns[noun] {
			helps = append(helps, v.help)
		}
	}
	found := 0
	for _, h := range helps {
		for _, re := range helpCommands {
			for _, m := range re.FindAllStringSubmatch(withoutNounPointer(withoutUsage(h)), -1) {
				found++
				wantACommand(t, m[1])
			}
		}
	}
	if found == 0 {
		t.Fatal("the help shows no command")
	}
}

// The top help does not say that every command takes --realm: "host unit"
// names no realm, and refuses the flag.
func TestTheTopHelpNamesTheCommandsThatRefuseRealm(t *testing.T) {
	top := topHelp()
	if !regexp.MustCompile(`(?m)^  -r, --realm NAME +the verbs of realm but apply, of task, daemon,\n +volume and service, and view task, view realm,\n +view output, view service, view usage and top\n +accept it$`).MatchString(top) {
		t.Errorf("the top help does not name the commands that take --realm:\n%s", top)
	}
	if code, _, errb := run("host", "unit", "x", "--image", "i", "--realm", "daftpunk"); code != 2 || !strings.Contains(errb, "--realm") {
		t.Errorf("host unit --realm: exit %d, %s", code, errb)
	}
}

// "realm show --help" says what the form without NAME gives, and in a task
// the command prints each of those and nothing of the rest.
func TestRealmHelpSaysWhatShowWithoutNamePrints(t *testing.T) {
	m := regexp.MustCompile(`with neither NAME nor --realm: ([^.]*)\.`).FindStringSubmatch(strings.Join(strings.Fields(realmShowHelp), " "))
	if m == nil {
		t.Fatalf("realm show --help does not say what show without NAME gives:\n%s", realmShowHelp)
	}
	h := newTestHost(t)
	h.runner.volumes = []string{"team.src"}
	h.must(t, "realm", "bind", "--image", "agent=localhost/sealab-agent:dev", "--tether", "/llm=out tls to api.anthropic.com:443")
	h.must(t, "realm", "new", "dev", "--tether", "/llm", "--volume", "team.src:src", "--workdir", "/vol/src", "--env", "K=V", "--attr", factsAttr, "--bind", "sealab.task", "--image", "agent", "--image", "runs")
	h.must(t, "volume", "new", "notes", "--realm", "dev")
	code, show, errb := h.in(h.task(t, "dev"), "realm", "show")
	if code != 0 {
		t.Fatalf("realm show in a task: exit %d, %s", code, errb)
	}
	for item, label := range map[string]string{
		"its name":                 `(?m)^realm `,
		"the caller's task":        `(?m)^task `,
		"its limits":               `(?m)^limits `,
		"its services":             `(?m)^SERVICE +PROTOCOL`,
		"its images":               `(?m)^IMAGE +SOURCE`,
		"its tethers":              `(?m)^TETHER +TEXT`,
		"its volumes":              `(?m)^VOLUME `,
		"the volumes that it owns": `(?m)^owns `,
		"its working directory":    `(?m)^workdir `,
		"its environment":          `(?m)^VARIABLE +VALUE`,
		"its tasks":                `(?m)^TASK `,
		"its attributes":           `(?m)^attrs `,
	} {
		says := regexp.MustCompile(`\b` + item + `\b`).MatchString(m[1])
		prints := regexp.MustCompile(label).MatchString(show)
		if says != prints {
			t.Errorf("realm show --help says %q, which has %s: %v; and in a task show prints it: %v\n%s", m[1], item, says, prints, show)
		}
	}
}

// The help of "task run" and "task output" says that each stream goes to its
// own, and that a cut result is said and exits 1.
func TestTheTaskHelpSaysEachStreamAndTheCut(t *testing.T) {
	for _, c := range []struct{ help, want string }{
		{taskRunHelp, "its output and log come to standard output and standard error as the task writes them"},
		{taskRunHelp, "When the task did not exit 0, its end line comes last on standard error."},
		{taskRunHelp, "--json goes with --detach alone."},
		{taskRunHelp, "ARG... is what the image runs: in sealab's images, a program and its arguments, such as a harness and its task."},
		{taskRunHelp, "sealab task run agent -- agy 'Fix the test'"},
		{taskShowHelp, "and byte counts for standard output. It prints the image"},
		{taskOutputHelp, "prints the task's standard output to standard output, and the end of its standard error, the last lines from the host's journal, to standard error"},
		{taskOutputHelp, `reports the cut on standard error and exits 1, with or without --follow or --json.`},
		{taskOutputHelp, "copies new lines of the log as they arrive and copies standard output up to its limit, then waits for the task to end."},
		{taskOutputHelp, "It prints no byte of standard output that the Runner dropped before it began."},
		{taskOutputHelp, "if the final Show fails, write the JSON error on standard output after any bytes already copied"},
	} {
		if !strings.Contains(strings.Join(strings.Fields(c.help), " "), c.want) {
			t.Errorf("the help lacks %q:\n%s", c.want, c.help)
		}
	}
}

// The help of a noun gives its own line, a usage, and under Options the rows
// of commonOptions that its verbs give, with the text of the top help. Then it
// points to the help of a verb, and ends with the line of the guide.
func TestTheNounHelpGivesItsLineItsUsageAndEachOptionWithItsVerbs(t *testing.T) {
	want := map[string][]string{
		"realm":   {"--json", "-r, --realm NAME", "-h, --help"},
		"task":    {"--json", "-r, --realm NAME", "-h, --help"},
		"daemon":  {"--json", "-r, --realm NAME", "-h, --help"},
		"service": {"--json", "-r, --realm NAME", "-h, --help"},
		"host":    {"--json", "-h, --help"},
		"volume":  {"--json", "-r, --realm NAME", "-h, --help"},
		"view":    {"--json", "-r, --realm NAME", "-h, --help"},
	}
	for _, noun := range nounOrder {
		help := nounHelp(noun)
		if firstLine(help) != nounLines[noun] || nounLines[noun] == "" {
			t.Errorf("the help of %s starts with %q, and its line is %q", noun, firstLine(help), nounLines[noun])
		}
		if !strings.Contains(help, "\nUsage:\n  sealab "+noun+" VERB [options] [ARGUMENT]...\n") {
			t.Errorf("the help of %s has no usage line:\n%s", noun, help)
		}
		_, part, _ := strings.Cut(help, "\nOptions:\n")
		part, tail, _ := strings.Cut(part, "\n\n")
		var got []string
		for _, line := range strings.Split(part, "\n") {
			if !strings.HasPrefix(line, "   ") {
				got = append(got, strings.TrimSpace(line[:20]))
			}
		}
		if !slices.Equal(got, want[noun]) {
			t.Errorf("the help of %s gives the options %q, and it gives %q:\n%s", noun, got, want[noun], help)
		}
		for _, o := range commonOptions {
			first := fmt.Sprintf("  %-18s%s\n", o.option, strings.Split(o.text, "\n")[0])
			if slices.Contains(want[noun], o.option) && !strings.Contains(part+"\n", first) {
				t.Errorf("the help of %s lacks the row %q:\n%s", noun, first, help)
			}
		}
		if tail != "Each verb has its own options: sealab "+noun+" VERB --help\n\n"+guideLine+"\n" {
			t.Errorf("the help of %s ends with %q", noun, tail)
		}
	}
}

// A row of Options that goes on to a second line gives its option once.
func TestOptionsOfSkipsTheLinesThatContinueARow(t *testing.T) {
	help := "Line.\n\nOptions:\n  --volume SOURCE:NAME  the volume of each task,\n                        and its mode\n  --json  print it\n  -h, --help  print this help\n\nThe guide.\n"
	if got, want := optionsOf(help), []string{"--volume SOURCE:NAME", "--json", "-h, --help"}; !slices.Equal(got, want) {
		t.Errorf("optionsOf gives %q, want %q", got, want)
	}
}

// The top help gives its usage, the three skill rows and its common options.
func TestTheTopHelpGivesItsUsageItsSkillLinesAndItsOptions(t *testing.T) {
	top := topHelp()
	for _, want := range []string{
		"\nUsage:\n  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n\nCommands:\n",
		"\n  skill             ",
		"\n  skill upgrade     ",
		"\n  skill changes     ",
		"\n  skill setup       ",
		"\n  skill remove      ",
		"\n  --json            ",
		"\n  -r, --realm NAME  ",
		"\n  -h, --help        ",
	} {
		if !strings.Contains(top, want) {
			t.Errorf("the top help lacks %q:\n%s", want, top)
		}
	}
	if !strings.HasSuffix(top, "\n"+guideLine+"\n") {
		t.Errorf("the top help does not end with the line of the guide:\n%s", top)
	}
}

// No line of any help is longer than 80 columns.
func TestNoLineOfAnyHelpIsLongerThan80Columns(t *testing.T) {
	helps := map[string]string{"top": topHelp(), "skill": skillHelp, "version": versionHelp}
	for _, noun := range nounOrder {
		helps[noun] = nounHelp(noun)
		for _, v := range nouns[noun] {
			helps[noun+" "+v.verb] = v.help
		}
	}
	for name, h := range helps {
		for _, line := range strings.Split(h, "\n") {
			if n := columns(line); n > 80 {
				t.Errorf("the help of %s has a line of %d columns: %q", name, n, line)
			}
		}
	}
}

// columns is the width of a line in a terminal with tab stops every eight
// columns.
func columns(line string) int {
	n := 0
	for _, r := range line {
		if r == '\t' {
			n += 8 - n%8
		} else {
			n++
		}
	}
	return n
}

func TestColumnsCountsATabToTheNextStop(t *testing.T) {
	if got := columns("ab\tc"); got != 9 {
		t.Errorf("columns gives %d, want 9", got)
	}
}

// helpsOf is each help that the tests hold to the rules of a help.
func helpsOf() map[string]string {
	helps := map[string]string{"top": topHelp(), "version": versionHelp}
	for _, noun := range nounOrder {
		helps[noun] = nounHelp(noun)
		for _, v := range nouns[noun] {
			helps[noun+" "+v.verb] = v.help
		}
	}
	return helps
}

// Each line that continues an option row starts under the text of the row.
func TestEachContinuedRowStartsUnderItsText(t *testing.T) {
	for name, h := range helpsOf() {
		_, part, _ := strings.Cut(h, "\nOptions:\n")
		part, _, _ = strings.Cut(part, "\n\n")
		col := -1
		for _, line := range strings.Split(part, "\n") {
			if !strings.HasPrefix(line, "   ") {
				option, rest, _ := strings.Cut(strings.TrimPrefix(line, "  "), "  ")
				col = 2 + len(option) + 2 + len(rest) - len(strings.TrimLeft(rest, " "))
				continue
			}
			if got := len(line) - len(strings.TrimLeft(line, " ")); got != col {
				t.Errorf("the help of %s continues a row at column %d, and the text starts at %d: %q", name, got, col, line)
			}
		}
	}
}

// The top help and each noun help give each shared row whole.
func TestTheSharedRowsAreWhole(t *testing.T) {
	for name, h := range helpsOf() {
		if name != "top" && nouns[name] == nil {
			continue
		}
		for _, o := range commonOptions {
			if strings.Contains(h, "\n  "+o.option+" ") && !strings.Contains(h, "\n"+optionRow(o.option, o.text)) {
				t.Errorf("the help of %s gives the row of %s with other text:\n%s", name, o.option, h)
			}
		}
	}
}

// A noun lists a shared option when a verb of it lists the option, and else
// not.
func TestTheNounHelpListsAnOptionThatAVerbGives(t *testing.T) {
	rows := func(options ...string) string {
		s := "Line.\n\nOptions:\n"
		for _, o := range options {
			s += "  " + o + "  text\n"
		}
		return s + "\nThe guide.\n"
	}
	nouns["probe"] = []*verb{{help: rows("--json")}, {help: rows("-r, --realm NAME", "--json")}}
	nounLines["probe"] = "Probe."
	defer delete(nouns, "probe")
	defer delete(nounLines, "probe")
	help := nounHelp("probe")
	if !strings.Contains(help, "\n  -r, --realm NAME ") || strings.Contains(help, "-h, --help") {
		t.Errorf("the noun lacks an option that a verb gives, or lists one that none gives:\n%s", help)
	}
}

// No help speaks to the caller as "you": it says "the caller".
func TestTheHelpNeverSaysYou(t *testing.T) {
	second := regexp.MustCompile(`(?i)\byou(r|rs)?\b`)
	for name, h := range helpsOf() {
		for _, m := range second.FindAllString(h, -1) {
			t.Errorf("the help of %s says %q", name, m)
		}
	}
}

// The helps of the three listing verbs say which realms they reach, in the
// words of "realm list".
func TestTheHelpOfTheListVerbsSaysWhichRealmsTheyReach(t *testing.T) {
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	for _, c := range []struct{ help, says string }{
		{realmListHelp, "Inside a realm, they are the realms below the caller's realm, whichever of its tasks made them."},
		{realmBindHelp, `The realm is one that "sealab realm list" lists.`},
		{taskListHelp, `the tasks in the realms that "sealab realm list" lists, and the tasks below them.`},
	} {
		if !strings.Contains(flat(c.help), c.says) {
			t.Errorf("the help lacks %q:\n%s", c.says, c.help)
		}
	}
}

// The help of a verb gives what the command does and prints, and the guide
// gives the rules of the system.
func TestTheHelpLeavesTheRulesOfTheSystemToTheGuide(t *testing.T) {
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	for name, h := range helpsOf() {
		for _, rule := range []string{
			"1 MiB", "An interrupt ends", "its log", "use the volume's name",
			"in its parent", "unique among the realms", "1 to 63 bytes", "its own, if it has one",
		} {
			if strings.Contains(flat(h), rule) {
				t.Errorf("the help of %s states a rule of the system, %q", name, rule)
			}
		}
	}
	for _, rule := range []string{
		"A realm name is unique among the realms directly below the same parent.",
		"Each part is 1 to 63 lower-case ASCII letters, digits or hyphens, and starts with a letter.",
		"With no arguments, IMAGE uses its default command, if any.",
	} {
		if !strings.Contains(wholeGuide(), rule) {
			t.Errorf("the guide lacks %q", rule)
		}
	}
	v := findVerb("realm", "new")
	for _, want := range []string{"--volume SOURCE[/PATH]:NAME[:ro]", "each task of the realm has the volume SOURCE at /vol/NAME, read-only with :ro", "the directory PATH of the volume alone is at /vol/NAME"} {
		if !strings.Contains(flat(v.help), want) {
			t.Errorf("the row of --volume lacks %q", want)
		}
	}
	if want := "the part that each holds, or -"; !strings.Contains(flat(findVerb("volume", "show").help), want) {
		t.Errorf("volume show help lacks %q", want)
	}
	if want := "holds the volume or a part of it"; !strings.Contains(flat(findVerb("volume", "remove").help), want) {
		t.Errorf("volume remove help lacks %q", want)
	}
}

// A verb help that says what a realm given twice means says that the values
// must match exactly.
func TestEachVerbHelpThatNamesTheRealmGivenTwiceSaysTheValuesMustMatch(t *testing.T) {
	for name, h := range helpsOf() {
		flat := strings.Join(strings.Fields(h), " ")
		if strings.Contains(flat, "both") && strings.Contains(flat, "--realm") &&
			!strings.Contains(flat, "when both are given, their values must match exactly") {
			t.Errorf("the help of %s speaks of both realms and lacks the rule:\n%s", name, h)
		}
	}
}

// task run takes a word of the realm's images and no full name, realm new says
// that a task of the realm runs only its images, and task list and task show
// say what they print for the image.
func TestTheHelpSaysThatTaskRunTakesAWordAndWhatListAndShowPrint(t *testing.T) {
	run := strings.Join(strings.Fields(taskRunHelp), " ")
	if !strings.Contains(run, `IMAGE, a word of the target realm's images, in a container`) || strings.Contains(run, "full name") {
		t.Errorf("task run --help does not take a word alone:\n%s", taskRunHelp)
	}
	for _, example := range []string{"sealab task run --detach --label helper agent -- claude 'Fix the test'", "sealab task run base -- sh -c 'echo hello'", "sealab task run --realm dev base -- tar c -C /vol/src . > src.tar", "sealab task run -i --realm dev base -- tar x -C /vol/src < src.tar"} {
		if !strings.Contains(taskRunHelp, example) {
			t.Errorf("task run --help lacks the example %q:\n%s", example, taskRunHelp)
		}
	}
	for _, c := range []struct{ what, help, says string }{
		{"task list", taskListHelp, "The IMAGE column shows the task's image word, or the full name when its record has no word."},
		{"task list", taskListHelp, "A dash is an empty cell. The lines of at most 64 rows are read, running rows first, and standard error names the rest."},
		{"task list", taskListHelp, "--follow runs until no task runs."},
		{"realm remove", realmRemoveHelp, "The daemons of the realm go too."},
		{"task show", taskShowHelp, "It prints the image as WORD=FULL NAME when the record holds a word and as the full name alone otherwise."},
	} {
		if !strings.Contains(strings.Join(strings.Fields(c.help), " "), c.says) {
			t.Errorf("%s --help does not say %q:\n%s", c.what, c.says, c.help)
		}
	}
	if !strings.Contains(strings.Join(strings.Fields(realmNewHelp), " "), "A task of the realm runs only the realm's images, each by its word.") {
		t.Errorf("realm new --help does not say what a task of the realm runs:\n%s", realmNewHelp)
	}
}

// The description of task run says what goes where without --detach: the input
// to the task with -i alone, and the task's output and log to the command's
// standard output and standard error.
func TestTheHelpOfTaskRunNamesTheInputTheOutputTheLogAndTheStatusWithoutDetach(t *testing.T) {
	help := strings.Join(strings.Fields(taskRunHelp), " ")
	for _, want := range []string{
		"Without --detach, the task ends with the command:",
		"The command reads its standard input, and sends it to the task, with -i alone; -i gives no terminal.",
		"output and log come to standard output and standard error",
		"the command exits with the task's status",
		"An interrupt of the command ends the task.",
		"With --detach, the task outlives the command and has no input, and the command prints its id",
	} {
		if !strings.Contains(help, want) {
			t.Errorf("the help of task run lacks %q: %s", want, help)
		}
	}
}

// The helps of the views of a realm and of a service say what the views show
// of the two sides of a realm and of who holds a server.
func TestTheHelpOfTheViewsSaysTheTwoSidesAndWhoHolds(t *testing.T) {
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	for _, c := range []struct{ help, says string }{
		{viewRealmHelp, "what the realm reaches, what it serves, its volumes"},
		{viewRealmHelp, "the names that its daemons and tasks serve, each with who holds it"},
		{viewRealmHelp, "Enter on a set opens it"},
		{viewTaskHelp, "The part detail has the command that the task started with"},
		{viewTaskHelp, "It shows no variable of the start"},
		{viewTaskHelp, "what was refused and what was opened"},
		{viewTaskHelp, "Tab moves between the part and the spans"},
		{viewServiceHelp, "the endpoints of its description, or the members of a set"},
		{viewServiceHelp, "each realm that has a path to its server"},
		{viewServiceHelp, "Enter on a realm opens its view"},
	} {
		if !strings.Contains(flat(c.help), c.says) {
			t.Errorf("the help lacks %q:\n%s", c.says, c.help)
		}
	}
}

// The help of "view service" says what the view shows: the source, the set, who
// holds the server, and the keys that reach them.
func TestTheViewServiceHelpSaysTheSourceAndTheHolders(t *testing.T) {
	const want = "It shows the service's name, protocol and source (the daemon or the task that serves the name, or for a name that leads inward the ./REALM/.../NAME behind it), the endpoints of its description, or the members of a set, and each realm that has a path to its server. Tab moves between these and the calls, and Enter on a realm opens its view, but at a task's socket not on /, the task's own realm."
	if !strings.Contains(strings.Join(strings.Fields(viewServiceHelp), " "), want) {
		t.Errorf("the help lacks %q:\n%s", want, viewServiceHelp)
	}
}
