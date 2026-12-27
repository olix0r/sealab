package cli

import (
	"encoding/json"
	"strings"
	"testing"
)

// refusal is a command that the command line refuses, with the line and the
// usage that it prints.
type refusal struct {
	args        []string
	line, usage string
}

// wordRefusals are the refusals of a word that is no noun, no verb or in the
// wrong place.
var wordRefusals = []refusal{
	{[]string{"list"}, `invalid_argument: "list" is no noun`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
	{[]string{"stop", "abc"}, `invalid_argument: "stop" is no noun; the noun is task`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
	{[]string{"new", "daftpunk"}, `invalid_argument: "new" is no noun`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
	{[]string{"bind"}, `invalid_argument: "bind" is no noun; the noun is realm`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
	{[]string{"output"}, `invalid_argument: "output" is no noun; the noun is task`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
	{[]string{"ps"}, `invalid_argument: "ps" is no noun; the noun is task`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
	{[]string{"describe"}, `invalid_argument: "describe" is no noun; the noun is service`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
	{[]string{"call"}, `invalid_argument: "call" is no noun; the noun is service`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
	{[]string{"unit"}, `invalid_argument: "unit" is no noun; the noun is host`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
	{[]string{"realms"}, `invalid_argument: "realms" is no noun; the noun is realm`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
	{[]string{"tasks"}, `invalid_argument: "tasks" is no noun; the noun is task`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
	{[]string{"services"}, `invalid_argument: "services" is no noun; the noun is service`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
	{[]string{"inference", "--name", "x"}, `invalid_argument: "inference" is no noun; the nouns are realm, task, daemon, volume, service, host, view`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
	{[]string{"--json", "realm", "list"}, `invalid_argument: "--json" comes before a noun`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
	{[]string{"task", "start", "x"}, `invalid_argument: "sealab task start" is no command; the verb is "run"`, "  sealab task VERB [options] [ARGUMENT]...\n"},
	{[]string{"task", "logs", "x"}, `invalid_argument: "sealab task logs" is no command; the verb is "output"`, "  sealab task VERB [options] [ARGUMENT]...\n"},
	{[]string{"volume", "make", "x"}, `invalid_argument: "sealab volume make" is no command; the verb is "new"`, "  sealab volume VERB [options] [ARGUMENT]...\n"},
	{[]string{"realm", "make", "x"}, `invalid_argument: "sealab realm make" is no command; the verb is "new"`, "  sealab realm VERB [options] [ARGUMENT]...\n"},
	{[]string{"realm", "frob"}, `invalid_argument: realm has no verb "frob"; its verbs are new, list, show, explain, bind, unbind, remove, apply`, "  sealab realm VERB [options] [ARGUMENT]...\n"},
	{[]string{"task", "--realm", "x", "list"}, `invalid_argument: task needs a verb before its flags; its verbs are run, list, show, wait, output, stop, remove`, "  sealab task VERB [options] [ARGUMENT]...\n"},
	{[]string{"help", "nosuch"}, `invalid_argument: there is no help for "nosuch"`, "  sealab NOUN VERB [options] [ARGUMENT]...\n  sealab help [NOUN [VERB]]\n"},
}

// A word that is no noun, no verb or in the wrong place is refused with one
// line that names the mistake and the right form, and calls no socket.
func TestAWordThatIsNoCommandIsRefused(t *testing.T) {
	r := fakeRealm(t)
	for _, c := range wordRefusals {
		code, out, errb := runAt(r.sock, c.args...)
		wantRefusal(t, strings.Join(c.args, " "), code, out, errb, 2, c.line, c.usage)
	}
	if len(r.reqs) != 0 {
		t.Errorf("a refused command called the socket: %v", r.paths())
	}
}

// With --json, a misuse is one JSON object on standard output, and standard
// error is empty.
func TestAMisuseWithJSONIsOneObjectOnStandardOutput(t *testing.T) {
	for _, args := range [][]string{{"run", "--json"}, {"task", "run", "--json"}, {"realm", "frob", "--json"}, {"realm", "new", "--json", "--nope"}} {
		code, out, errb := run(args...)
		var e map[string]string
		if code != 2 || errb != "" || json.Unmarshal([]byte(out), &e) != nil || len(e) != 2 || e["code"] != "invalid_argument" || e["message"] == "" || strings.Count(out, "\n") != 1 {
			t.Errorf("%v: exit %d, stdout %q, stderr %q", args, code, out, errb)
		}
	}
}

// The parser of every verb takes --json and --realm, and none takes them twice as two
// realms. "host unit" and "realm apply" take no --realm.
func TestEveryVerbTakesJSONAndRealm(t *testing.T) {
	for noun, verbs := range nouns {
		for _, v := range verbs {
			if noun == "host" && v.verb == "unit" || noun == "realm" && v.verb == "apply" {
				continue
			}
			for _, argv := range [][]string{{"--json", "--realm", "x", "--realm=x"}, {"--json", "-r", "x", "-r=x"}} {
				a, err := v.parse(argv)
				if err != nil || !a.json || a.realm != "x" {
					t.Errorf("%s %s %q: %v %+v", noun, v.verb, argv, err, a)
				}
			}
			if _, err := v.parse([]string{"--realm", "x", "--realm", "y"}); err == nil {
				t.Errorf("%s %s takes two realms", noun, v.verb)
			}
		}
	}
}

// -r, -f, -d and -l are the long options --realm, --follow, --detach and
// --label, wherever the long form goes. Letters do not combine.
func TestAShortOptionIsItsLongOption(t *testing.T) {
	for _, c := range []struct {
		noun, verb string
		argv       []string
		bools      []string
		vals       map[string]string
		realm      string
	}{
		{"task", "run", []string{"-d", "-l", "helper", "base"}, []string{"detach"}, map[string]string{"label": "helper"}, ""},
		{"task", "run", []string{"base", "-d"}, []string{"detach"}, nil, ""},
		{"task", "list", []string{"-f"}, []string{"follow"}, nil, ""},
		{"task", "output", []string{"-f", "x"}, []string{"follow"}, nil, ""},
		{"task", "show", []string{"x", "-r", "team"}, nil, nil, "team"},
	} {
		a, err := findVerb(c.noun, c.verb).parse(c.argv)
		if err != nil {
			t.Errorf("%s %s %q: %v", c.noun, c.verb, c.argv, err)
			continue
		}
		for _, b := range c.bools {
			if !a.bools[b] {
				t.Errorf("%s %s %q: --%s is not set", c.noun, c.verb, c.argv, b)
			}
		}
		for k, v := range c.vals {
			if a.vals[k] != v {
				t.Errorf("%s %s %q: --%s is %q, want %q", c.noun, c.verb, c.argv, k, a.vals[k], v)
			}
		}
		if a.realm != c.realm {
			t.Errorf("%s %s %q: realm is %q, want %q", c.noun, c.verb, c.argv, a.realm, c.realm)
		}
	}
	for _, c := range []struct {
		noun, verb, flag string
		argv             []string
	}{
		{"task", "output", "-fr", []string{"-fr", "x"}},
		{"task", "show", "-f", []string{"-f", "x"}},
	} {
		_, err := findVerb(c.noun, c.verb).parse(c.argv)
		if err == nil || !strings.Contains(err.Error(), `"`+c.flag+`" is not a flag of`) {
			t.Errorf("%s %s %q: %v", c.noun, c.verb, c.argv, err)
		}
	}
}

// The system's own commands stay, each with a help of its own.
func TestTheSystemsOwnCommandsStay(t *testing.T) {
	for _, cmd := range []string{"runner", "linker"} {
		code, out, _ := run(cmd, "--help")
		if code != 0 || out == "" {
			t.Errorf("sealab %s --help: exit %d", cmd, code)
		}
	}
}

// A misuse that calls no socket names its fault in one clause, and the usage
// that follows is the usage of the command that failed.
func TestAMisuseNamesItsHelp(t *testing.T) {
	for _, c := range []struct {
		args        []string
		line, usage string
	}{
		{[]string{"realm", "bind"}, `invalid_argument: "sealab realm bind" needs at least one option: --bind, --attr, --image, --network, --device, --tether, --volume, --env, --workdir, --memory, --processes, --cpus, --live or --exact`, "  sealab realm bind [options] [NAME]...\n"},
		{[]string{"realm", "new"}, `invalid_argument: "sealab realm new" needs NAME`, "  sealab realm new [options] NAME\n"},
		{[]string{"realm", "new", "a", "b"}, `invalid_argument: "sealab realm new" takes one NAME, and "b" is a second`, "  sealab realm new [options] NAME\n"},
		{[]string{"realm", "new", "a", "--processes", "x"}, `invalid_argument: --processes "x" is not a whole number above 0`, "  sealab realm new [options] NAME\n"},
		{[]string{"realm", "new", "a", "--bind", "a=b", "--bind", "a=c"}, `invalid_argument: --bind gives the name a twice`, "  sealab realm new [options] NAME\n"},
		{[]string{"realm", "new", "a", "--image", "a=b", "--image", "a"}, `invalid_argument: --image gives the word a twice`, "  sealab realm new [options] NAME\n"},
		{[]string{"realm", "bind", "a", "--image", "=b"}, `invalid_argument: --image "=b" is not WORD or WORD=SOURCE`, "  sealab realm bind [options] [NAME]...\n"},
		{[]string{"realm", "new", "a", "--memory", "x"}, `invalid_argument: --memory "x" is not a size such as 512M or 2G`, "  sealab realm new [options] NAME\n"},
		{[]string{"task", "show"}, `invalid_argument: "sealab task show" needs TASK`, "  sealab task show [options] TASK\n"},
		{[]string{"task", "show", "a", "b"}, `invalid_argument: "sealab task show" takes one TASK, and "b" is a second`, "  sealab task show [options] TASK\n"},
		{[]string{"task", "run", "--env", "X", "i"}, `invalid_argument: --env "X" is not KEY=VALUE`, "  sealab task run [options] IMAGE [-- ARG...]\n"},
		{[]string{"task", "run", "--image", "i"}, `invalid_argument: "--image" is not a flag of "sealab task run"; IMAGE is an argument`, "  sealab task run [options] IMAGE [-- ARG...]\n"},
		{[]string{"host", "unit"}, `invalid_argument: "sealab host unit" takes one NAME`, "  sealab host unit [options] NAME --image IMAGE [-- ARG...]\n"},
		{[]string{"host", "unit", "--realm", "x", "a"}, `invalid_argument: "--realm" is not a flag of "sealab host unit"; a unit runs a service of the host, outside every realm`, "  sealab host unit [options] NAME --image IMAGE [-- ARG...]\n"},
		{[]string{"host", "unit", "-r", "x", "a"}, `invalid_argument: "-r" is not a flag of "sealab host unit"; a unit runs a service of the host, outside every realm`, "  sealab host unit [options] NAME --image IMAGE [-- ARG...]\n"},
		{[]string{"service", "describe"}, `invalid_argument: "sealab service describe" takes one SERVICE or SERVICE/ENDPOINT`, "  sealab service describe [options] SERVICE[/ENDPOINT]\n"},
		{[]string{"service", "call", "a/b", "@"}, `invalid_argument: @FILE needs a path`, "  sealab service call [options] SERVICE/ENDPOINT [KEY=VALUE]... | BODY\n"},
		{[]string{"service", "call", "a/b", "{}", "k=v"}, `invalid_argument: a body ('{...}', @FILE or -) stands alone; give the body or only KEY=VALUE pairs`, "  sealab service call [options] SERVICE/ENDPOINT [KEY=VALUE]... | BODY\n"},
		{[]string{"realm", "list", "x"}, `invalid_argument: "sealab realm list" takes no argument`, "  sealab realm list [options]\n"},
		{[]string{"service", "list", "x"}, `invalid_argument: "sealab service list" takes no argument`, "  sealab service list [options]\n"},
		{[]string{"realm", "ls", "x"}, `invalid_argument: "sealab realm ls" is no command; the verb is "list"`, "  sealab realm VERB [options] [ARGUMENT]...\n"},
	} {
		code, out, errb := run(c.args...)
		wantRefusal(t, strings.Join(c.args, " "), code, out, errb, 2, c.line, c.usage)
	}
}

// Only a misuse prints a usage: a task's own status of 2 and a failed call
// print none.
func TestOnlyAMisusePrintsTheUsage(t *testing.T) {
	var out, errb strings.Builder
	for _, err := range []error{&exitError{code: 2}, failf("not_found", "x"), &cliError{code: "canceled", msg: "x", exit: 130}} {
		out.Reset()
		errb.Reset()
		report(err, false, "  sealab x\n", &out, &errb)
		if strings.Contains(errb.String(), "Usage:") || out.String() != "" {
			t.Errorf("%v: stdout %q, stderr %q", err, out.String(), errb.String())
		}
	}
	errb.Reset()
	if report(usagef("bad"), false, "  sealab x\n", &out, &errb); errb.String() != "sealab: invalid_argument: bad\n\nUsage:\n  sealab x\n" {
		t.Errorf("a misuse: stderr %q", errb.String())
	}
}
