package cli

import (
	"fmt"
	"io"
	"os"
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
		{[]string{"realm", "new", "daftpunk", "--bind", "/x", "-h"}, realmNewHelp},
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
		{[]string{"host", "install", "--help"}, hostInstallHelp},
		{[]string{"host", "uninstall", "--help"}, hostUninstallHelp},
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

// Each verb's help gives, under Options, exactly the flags that the verb takes
// and the flags that every command takes, except --realm for the verbs of
// host, of secret and "realm apply". Its usage starts "sealab NOUN VERB" and shows no flag that the
// verb lacks.
func TestEachOptionsPartGivesExactlyTheFlagsOfItsVerb(t *testing.T) {
	for noun, verbs := range nouns {
		for _, v := range verbs {
			name := noun + " " + v.verb
			p := partsOf(t, name, v.help)
			want := []string{"help", "json"}
			if noun != "host" && noun != "secret" && name != "realm apply" {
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
	if words[1] == "proxy" {
		// The words alone name the command.
		if len(words) > 2 {
			if _, _, err := parseProxyService(words[2:]); err != nil {
				return fmt.Sprintf("it does not parse: %v", err)
			}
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
	helps := []string{topHelp(), versionHelp, proxyServiceHelp}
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

// Each command of sealab that the public install page shows, on a line of a
// block or in back quotes, parses as the command line reads it.
func TestEachCommandOfTheInstallPageParses(t *testing.T) {
	page, err := os.ReadFile("../../site/install.md")
	if err != nil {
		t.Fatal(err)
	}
	// A line of a block can end with a comment of the shell.
	line := regexp.MustCompile(`(?m)^sealab [^#\n]+`)
	quoted := regexp.MustCompile("`(sealab [^`]+)`")
	var commands []string
	// The parts at odd places are the blocks.
	for i, part := range strings.Split(string(page), "```") {
		if i%2 == 1 {
			commands = append(commands, line.FindAllString(strings.ReplaceAll(part, "\\\n", ""), -1)...)
			continue
		}
		for _, m := range quoted.FindAllStringSubmatch(part, -1) {
			commands = append(commands, m[1])
		}
	}
	if len(commands) == 0 {
		t.Fatal("the page shows no command")
	}
	for _, c := range commands {
		wantACommand(t, strings.TrimSpace(c))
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
