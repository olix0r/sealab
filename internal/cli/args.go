package cli

import (
	"strings"
)

// The rules of the grammar: a flag
// for each option, a position for the thing acted on, and "--" before a
// program's own arguments. The parser of every command takes --json and
// --help, and each takes --realm except the verbs of host and of secret,
// "realm apply" and "version".

// kind is how a flag takes its value.
type kind int

const (
	boolFlag  kind = iota // --detach
	valueFlag             // --memory 2G or --memory=2G, once
	multiFlag             // --bind a --bind b=c, any number of times
)

// command is one verb of a noun, as the parser knows it.
type command struct {
	noun, verb string
	flags      map[string]kind
	// hints are clauses that say what to write for a flag that the command
	// does not have.
	hints map[string]string
}

func (c *command) name() string {
	if c.verb == "" {
		return c.noun
	}
	return c.noun + " " + c.verb
}

// args is a command line, parsed.
type args struct {
	json  bool
	realm string
	help  bool
	vals  map[string]string
	multi map[string][]string
	bools map[string]bool
	// pos are the arguments that are no flag, in order, before "--".
	pos []string
	// rest are the arguments after the first "--", and dashDash says that
	// there was one.
	rest     []string
	dashDash bool
}

// common are the flags of every command.
var common = map[string]kind{"json": boolFlag, "realm": valueFlag, "help": boolFlag, "h": boolFlag}

// short maps the letter of a short option to its long name.
var short = map[string]string{"r": "realm", "f": "follow", "d": "detach", "l": "label", "i": "stdin"}

// parse reads the arguments of a command. A flag may come before or after
// the arguments. "-NAME" is read as "--NAME", and a lone "-" is an argument.
// A help flag anywhere before "--" asks for help, and parse stops there, so
// that "--help" works whatever else is wrong. Every other error is a misuse.
func (c *command) parse(argv []string) (*args, error) {
	a := &args{vals: map[string]string{}, multi: map[string][]string{}, bools: map[string]bool{}}
	for _, s := range argv {
		if s == "--" {
			break
		}
		if s == "-h" || s == "--help" || s == "-help" {
			a.help = true
			return a, nil
		}
	}
	for i := 0; i < len(argv); i++ {
		s := argv[i]
		if s == "--" {
			a.rest, a.dashDash = argv[i+1:], true
			break
		}
		if !strings.HasPrefix(s, "-") || s == "-" {
			a.pos = append(a.pos, s)
			continue
		}
		name, value, hasValue := strings.Cut(strings.TrimLeft(s, "-"), "=")
		if long, ok := short[name]; ok {
			name = long
		}
		k, ok := c.flags[name]
		if !ok {
			if _, hinted := c.hints[name]; hinted {
				return nil, c.unknownFlag(s, name)
			}
			k, ok = common[name]
		}
		if !ok {
			return nil, c.unknownFlag(s, name)
		}
		if k == boolFlag {
			if hasValue {
				return nil, usagef("--%s takes no value", name)
			}
			switch name {
			case "json":
				a.json = true
			default:
				a.bools[name] = true
			}
			continue
		}
		if !hasValue {
			if i+1 >= len(argv) || argv[i+1] == "--" {
				return nil, usagef("--%s needs a value", name)
			}
			i++
			value = argv[i]
		}
		switch {
		case name == "realm":
			if a.realm != "" && a.realm != value {
				return nil, usagef("--realm is given twice, as %q and %q", a.realm, value)
			}
			if value == "" {
				return nil, usagef("--realm needs a realm's name")
			}
			a.realm = value
		case k == multiFlag:
			a.multi[name] = append(a.multi[name], value)
		default:
			if _, dup := a.vals[name]; dup {
				return nil, usagef("--%s is given twice", name)
			}
			a.vals[name] = value
		}
	}
	return a, nil
}

// unknownFlag is the refusal of a flag that the command does not have.
func (c *command) unknownFlag(arg, name string) error {
	// An argument of "secret set" can be a value that a caller gives by
	// mistake, such as a PEM key, which starts with "-".
	if c.noun == "secret" && c.verb == "set" {
		return usagef("\"sealab %s\" got a flag that it does not have", c.name())
	}
	if h, ok := c.hints[name]; ok {
		return usagef("%q is not a flag of \"sealab %s\"; %s", arg, c.name(), h)
	}
	return usagef("%q is not a flag of \"sealab %s\"", arg, c.name())
}

// noRest refuses arguments after "--" for a command that runs no program.
func (c *command) noRest(a *args) error {
	if a.dashDash {
		return usagef("\"sealab %s\" takes no arguments after --", c.name())
	}
	return nil
}

// noArgs refuses each argument. more follows the refusal.
func (c *command) noArgs(a *args, more string) error {
	if err := c.noRest(a); err != nil {
		return err
	}
	if len(a.pos) > 0 {
		return usagef("\"sealab %s\" takes no argument%s", c.name(), more)
	}
	return nil
}

// oneArg refuses any arguments but one, which the usage calls what.
func (c *command) oneArg(a *args, what string) error {
	if err := c.noRest(a); err != nil {
		return err
	}
	switch len(a.pos) {
	case 0:
		return usagef("\"sealab %s\" needs %s", c.name(), what)
	case 1:
		return nil
	}
	return usagef("\"sealab %s\" takes one %s, and %q is a second", c.name(), what, a.pos[1])
}

func (a *args) body(name, value string) map[string]string {
	body := a.ofRealm()
	body[name] = value
	return body
}

// ofRealm returns the member realm when --realm is given.
func (a *args) ofRealm() map[string]string {
	if a.realm == "" {
		return map[string]string{}
	}
	return map[string]string{"realm": a.realm}
}
