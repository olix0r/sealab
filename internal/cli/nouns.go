package cli

import (
	"context"
	"fmt"
	"io"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/find"
)

// verb is a command of a noun.
type verb struct {
	command
	help string
	run  func(c *client, a *args) error
}

// nouns are the nouns, each with its verbs in the order of the help.
var nouns = map[string][]*verb{}

// nounOrder is the order of the nouns in the help.
var nounOrder = []string{"realm", "task", "daemon", "volume", "secret", "service", "host", "view"}

func init() {
	nouns["realm"] = realmVerbs()
	nouns["task"] = taskVerbs()
	nouns["daemon"] = daemonVerbs()
	nouns["volume"] = volumeVerbs()
	nouns["secret"] = secretVerbs()
	nouns["service"] = serviceVerbs()
	nouns["host"] = installVerbs()
	nouns["view"] = viewVerbs()
}

// nounHelp is the help of a noun alone: its line, one line for each verb, the
// common options that a verb of the noun lists, and a pointer to the help of a
// verb. The text of an option names the verbs that do not take it.
func nounHelp(noun string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nUsage:\n  sealab %s VERB [options] [ARGUMENT]...\n\nCommands:\n", nounLines[noun], noun)
	for _, v := range nouns[noun] {
		fmt.Fprintf(&b, "  %-10s%s\n", v.verb, firstLine(v.help))
	}
	b.WriteString("\nOptions:\n")
	for _, o := range commonOptions {
		if slices.ContainsFunc(nouns[noun], func(v *verb) bool { return slices.Contains(optionsOf(v.help), o.option) }) {
			b.WriteString(optionRow(o.option, o.text))
		}
	}
	fmt.Fprintf(&b, "\nEach verb has its own options: sealab %s VERB --help\n", noun)
	b.WriteString("\n" + guideLine + "\n")
	return b.String()
}

// optionsOf is the option of each row of the Options part of a verb's help, as
// the row writes it before its description. A line that starts with more than
// two spaces continues the row above it.
func optionsOf(help string) []string {
	_, part, _ := strings.Cut(help, "\nOptions:\n")
	part, _, _ = strings.Cut(part, "\n\n")
	var options []string
	for _, line := range strings.Split(part, "\n") {
		if strings.HasPrefix(line, "   ") {
			continue
		}
		option, _, _ := strings.Cut(strings.TrimPrefix(line, "  "), "  ")
		options = append(options, option)
	}
	return options
}

// usageOf is the lines of the Usage part of a help, each with its newline.
func usageOf(help string) string {
	_, part, _ := strings.Cut(help, "\nUsage:\n")
	part, _, _ = strings.Cut(part, "\n\n")
	return part + "\n"
}

func findVerb(noun, name string) *verb {
	for _, v := range nouns[noun] {
		if v.verb == name {
			return v
		}
	}
	return nil
}

func verbNames(noun string) string {
	var names []string
	for _, v := range nouns[noun] {
		names = append(names, v.verb)
	}
	return strings.Join(names, ", ")
}

// nounOf names the noun that a word that is no noun belongs to, when the
// word is a verb or a plural. A verb of no one noun has the empty name.
var nounOf = map[string]string{
	"new": "", "bind": "realm", "unbind": "realm", "apply": "realm",
	"list": "", "ls": "", "show": "", "remove": "",
	"output": "task", "stop": "task", "ps": "task",
	"describe": "service", "call": "service",
	"unit":   "host",
	"realms": "realm", "tasks": "task", "daemons": "daemon", "volumes": "volume", "services": "service",
}

// verbOf names the verb for a word that a person may try in its place.
var verbOf = map[string]map[string]string{
	"realm":   {"make": "new", "create": "new", "add": "new", "init": "new", "ls": "list", "get": "show", "describe": "show", "delete": "remove", "rm": "remove"},
	"task":    {"start": "run", "exec": "run", "ls": "list", "ps": "list", "get": "show", "status": "show", "describe": "show", "logs": "output", "log": "output", "kill": "stop", "delete": "remove", "rm": "remove"},
	"daemon":  {"make": "new", "create": "new", "add": "new", "ls": "list", "get": "show", "describe": "show", "delete": "remove", "rm": "remove", "kill": "stop"},
	"volume":  {"make": "new", "create": "new", "add": "new", "ls": "list", "get": "show", "describe": "show", "delete": "remove", "rm": "remove"},
	"service": {"ls": "list", "show": "describe", "get": "describe", "invoke": "call"},
	"host":    {"service": "unit"},
}

// help prints the help that "sealab help [NOUN [VERB]]" names.
func help(rest []string, stdout, stderr io.Writer) int {
	switch {
	case len(rest) == 0:
		fmt.Fprint(stdout, topHelp())
		return 0
	case len(rest) == 1 && rest[0] == "top":
		fmt.Fprint(stdout, topViewHelp)
		return 0
	case len(rest) == 1 && rest[0] == "proxy":
		fmt.Fprint(stdout, proxyServiceHelp)
		return 0
	case len(rest) == 1 && rest[0] == "version":
		fmt.Fprint(stdout, versionHelp)
		return 0
	case len(rest) == 1 && nouns[rest[0]] != nil:
		fmt.Fprint(stdout, nounHelp(rest[0]))
		return 0
	case len(rest) == 2 && findVerb(rest[0], rest[1]) != nil:
		fmt.Fprint(stdout, findVerb(rest[0], rest[1]).help)
		return 0
	}
	return report(usagef("there is no help for %q", strings.Join(rest, " ")), false, usageOf(topHelp()), stdout, stderr)
}

// runNoun runs the verb of a noun.
func runNoun(noun string, rest []string, stdin io.Reader, stdout, stderr io.Writer, getenv Getenv) int {
	asJSON := slices.Contains(beforeDashDash(rest), "--json")
	if _, ok := nouns[noun]; !ok {
		return report(notANoun(noun), asJSON, usageOf(topHelp()), stdout, stderr)
	}
	if len(rest) == 0 || isHelp(rest[0]) {
		fmt.Fprint(stdout, nounHelp(noun))
		return 0
	}
	name := rest[0]
	v := findVerb(noun, name)
	if v == nil {
		if strings.HasPrefix(name, "-") {
			if slices.ContainsFunc(beforeDashDash(rest), isHelp) {
				fmt.Fprint(stdout, nounHelp(noun))
				return 0
			}
			return report(usagef("%s needs a verb before its flags; its verbs are %s", noun, verbNames(noun)), asJSON, usageOf(nounHelp(noun)), stdout, stderr)
		}
		if to, ok := verbOf[noun][name]; ok {
			return report(usagef("\"sealab %s %s\" is no command; the verb is %q", noun, name, to), asJSON, usageOf(nounHelp(noun)), stdout, stderr)
		}
		return report(usagef("%s has no verb %q; its verbs are %s", noun, name, verbNames(noun)), asJSON, usageOf(nounHelp(noun)), stdout, stderr)
	}
	a, err := v.parse(rest[1:])
	if err != nil {
		return report(err, asJSON, usageOf(v.help), stdout, stderr)
	}
	if a.help {
		fmt.Fprint(stdout, v.help)
		return 0
	}
	// A write to a closed standard output fails with EPIPE, and the command
	// says so with its status. Go's default for a broken pipe on standard
	// output is to die of SIGPIPE.
	signal.Ignore(syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	c := &client{ctx: find.With(withTraceParent(ctx, getenv)), cmd: &v.command, json: a.json, stdin: stdin, stdout: stdout, stderr: stderr, getenv: getenv}
	defer connectclient.CloseAll(c.ctx)
	return report(v.run(c, a), a.json, usageOf(v.help), stdout, stderr)
}

func isHelp(s string) bool { return s == "-h" || s == "--help" || s == "-help" }

func beforeDashDash(args []string) []string {
	if i := slices.Index(args, "--"); i >= 0 {
		return args[:i]
	}
	return args
}

// notANoun is the refusal of a first word that is no noun.
func notANoun(word string) error {
	if noun, ok := nounOf[word]; ok {
		if noun == "" {
			return usagef("%q is no noun", word)
		}
		return usagef("%q is no noun; the noun is %s", word, noun)
	}
	if strings.HasPrefix(word, "-") {
		return usagef("%q comes before a noun", word)
	}
	return usagef("%q is no noun; the nouns are %s", word, strings.Join(nounOrder, ", "))
}
