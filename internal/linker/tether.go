package linker

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// A realm holds tethers, each a path with its leading "/" and a text of one or
// more rules. A held set maps each path to the stored form of its text. A
// record and a call of a realm below the root map each path that the maker gave
// to a path of the realm above. The record of the root maps each path to its
// stored form, and a call of it to the text as the caller wrote it. The Linker
// does not judge the language of a rule: a Bind of the root has the Runner
// check the rules of each text that it adds or changes (checkNew).

// maxRules bounds the rules of the tethers of a realm, and maxRuleText the
// bytes of one rule.
const (
	maxRules    = runner.MaxRules
	maxRuleText = runner.MaxRuleText
)

// tetherEntry is a tether in GET / and in Show.
type tetherEntry struct {
	Name  string `json:"name" jsonschema:"The realm's path for the tether, such as /llm."`
	Text  string `json:"text" jsonschema:"The rules of the tether, as the root states them, with \"; \" between two."`
	Given string `json:"given,omitempty" jsonschema:"The bind of the maker of the realm that gives the path, whole, such as /llm=/providers, in a form that New and Bind take again. Entries that one bind gives have the same one. Only an entry of an answer about a realm directly below the caller's realm has it."`
}

// shownTethers returns the entries of tethers, sorted by path.
func shownTethers(tethers map[string]string) []tetherEntry {
	var out []tetherEntry
	for _, path := range slices.Sorted(maps.Keys(tethers)) {
		out = append(out, tetherEntry{Name: path, Text: tethers[path]})
	}
	return out
}

// isTetherPath reports whether s is a path with a leading "/".
func isTetherPath(s string) bool {
	rest, ok := strings.CutPrefix(s, "/")
	return ok && validKey(rest)
}

func checkTetherPath(path string) error {
	if isTetherPath(path) {
		return nil
	}
	return service.Errorf(service.InvalidArgument, "%.256q is no path of a tether: a \"/\", then parts joined by \"/\", each a letter, then letters, digits, \".\", \"_\" or \"-\"", path)
}

// spaces is the white space that is free before and after a rule.
const spaces = " \t\r\n"

// storedTether returns the stored form of text, the text of the tether of the
// root at path: its rules in the order given, each once.
func storedTether(path, text string) (string, error) {
	refuse := func(text, why string) error {
		return service.Errorf(service.InvalidArgument, "the source of %s, %.256q, %s", path, text, why)
	}
	parts := strings.Split(text, ";")
	for i, part := range parts {
		parts[i] = strings.Trim(part, spaces)
	}
	if !slices.ContainsFunc(parts, func(part string) bool { return part != "" }) {
		return "", refuse(text, "holds no rule")
	}
	// One ";" can stand after the last rule.
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	var rules []string
	seen := map[string]bool{}
	for i, rule := range parts {
		why := ""
		switch {
		case rule == "":
			return "", refuse(text, "holds an empty rule: one \";\" stands between two rules")
		case i == 0 && strings.HasPrefix(rule, "/"):
			why = "is a path: the root takes the text of a tether, such as `out tls to api.example.com:443`"
		case strings.ContainsAny(rule, "\r\n"):
			why = "holds a line end with no \";\" before it: a semicolon goes between two rules"
		default:
			why = runner.RuleFault(rule)
		}
		if why != "" {
			return "", refuse(rule, why)
		}
		if !seen[rule] {
			seen[rule] = true
			rules = append(rules, rule)
		}
	}
	return runner.JoinRules(rules), nil
}

// checkTethers checks the tethers of the root, and returns them with each text
// in its stored form. It returns nil for none.
func checkTethers(in map[string]string) (map[string]string, error) {
	tooMany := service.Errorf(service.InvalidArgument, "the root holds at most %d rules of tethers", maxRules)
	// Each tether has a rule.
	if len(in) > maxRules {
		return nil, tooMany
	}
	var out map[string]string
	rules := 0
	paths := slices.Sorted(maps.Keys(in))
	for _, path := range paths {
		if err := checkTetherPath(path); err != nil {
			return nil, err
		}
		text, err := storedTether(path, in[path])
		if err != nil {
			return nil, err
		}
		if rules += len(runner.Rules(text)); rules > maxRules {
			return nil, tooMany
		}
		if out == nil {
			out = map[string]string{}
		}
		out[path] = text
	}
	for _, path := range paths {
		for _, other := range paths {
			if other != path && under(other, path) {
				return nil, service.Errorf(service.InvalidArgument, "the root holds %s and %s below it: a tether of the root has no other below it", path, other)
			}
		}
	}
	return out, nil
}

// newTethers returns the paths of tethers whose text old does not hold at
// that path, sorted.
func newTethers(old, tethers map[string]string) []string {
	var out []string
	for _, path := range slices.Sorted(maps.Keys(tethers)) {
		if text, ok := old[path]; !ok || text != tethers[path] {
			out = append(out, path)
		}
	}
	return out
}

// checkNew asks the Runner whether each rule of the tethers that a Bind of the
// root adds or changes is a rule, and returns the tethers in their stored form
// and the paths that it asked about. It asks the rules of one path in each
// call, so that a refusal names its path, and the Runner names the rule. A Bind
// that adds and changes nothing asks nothing, so it passes on a host with no
// sealab-tether. The caller holds no lock of the Linker: the Runner starts a unit.
func (l *Linker) checkNew(ctx context.Context, tethers map[string]string) (map[string]string, []string, error) {
	// The bounds of the Linker come first: they need no Runner, and they
	// bound the calls.
	tethers, err := checkTethers(tethers)
	if err != nil {
		return nil, nil, err
	}
	paths := newTethers(l.root.held.load().tethers, tethers)
	for _, path := range paths {
		callCtx, cancel := context.WithTimeout(ctx, l.callTimeout)
		err := l.runner.CheckTethers(callCtx, runner.Rules(tethers[path]))
		cancel()
		var e *service.Error
		if errors.As(err, &e) && e.Code == service.InvalidArgument {
			return nil, nil, service.Errorf(service.InvalidArgument, "the source of %s: %s", path, e.Message)
		}
		if err != nil {
			return nil, nil, err
		}
	}
	return tethers, paths, nil
}

// bindOf returns the left side of binds that takes path: the longest one at or
// above it.
func bindOf(binds map[string]string, path string) (string, bool) {
	for p := path; p != ""; p = p[:strings.LastIndexByte(p, '/')] {
		if _, ok := binds[p]; ok {
			return p, true
		}
	}
	return "", false
}

// resolveTethers returns the tethers of a realm with the binds binds, from
// above, the tethers of the realm above, or of the root, which root says. A bind
// LEFT=SOURCE gives each path of above that is SOURCE or is below it, with LEFT
// in place of SOURCE, but for a path that a longer left side takes.
func resolveTethers(above, binds map[string]string, root bool) (map[string]string, error) {
	lefts := slices.Sorted(maps.Keys(binds))
	for _, left := range lefts {
		if err := checkTetherPath(left); err != nil {
			return nil, err
		}
		if source := binds[left]; !isTetherPath(source) {
			var host string
			if root {
				host = ". On the host, run `sealab realm bind --tether NAME='out tls to HOST:443'` first, and then give the source NAME"
			}
			return nil, service.Errorf(service.InvalidArgument, "%.256q is no path: a realm takes a path of the realm above%s", source, host)
		}
	}
	paths := slices.Sorted(maps.Keys(above))
	out, rules := map[string]string{}, 0
	for _, left := range lefts {
		source, gave := binds[left], false
		for _, path := range paths {
			if !under(path, source) {
				continue
			}
			at := left + strings.TrimPrefix(path, source)
			if by, _ := bindOf(binds, at); by != left {
				continue
			}
			// The bound is of the rules that the paths hold, and not of the
			// binds: binds of one prefix multiply the paths at each level.
			if rules += len(runner.Rules(above[path])); rules > maxRules {
				return nil, service.Errorf(service.InvalidArgument, "a realm holds at most %d rules of tethers", maxRules)
			}
			out[at], gave = above[path], true
		}
		if !gave {
			return nil, service.Errorf(service.NotFound, "the bind %.256s=%.256s gives no path: the realm above holds no tether at %.256s or below it, or a longer bind takes each one", left, source, source)
		}
	}
	return out, nil
}

// tethersThrough returns the tethers that the realm r holds when at are those of
// x, a realm at or above r, or of the root for a nil x. It reads the records
// from r up and not the held sets: see holdsChanged.
func tethersThrough(r, x *child, at map[string]string) (map[string]string, error) {
	if r == x {
		return at, nil
	}
	// A realm with no bind holds nothing, whatever is wrong above it.
	if len(r.rec.Tethers) == 0 {
		return nil, nil
	}
	above, err := tethersThrough(r.parent, x, at)
	if err != nil {
		return nil, err
	}
	return resolveTethers(above, r.rec.Tethers, r.parent == nil)
}
