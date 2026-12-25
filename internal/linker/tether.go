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

// A realm holds tethers, each a path with its leading "/" and a text. A held
// set maps each path to its text. A record and a call of a realm below the root
// map each path that the maker gave to a path of the realm above. The record of
// the root and a call of it map each path to its text. The Linker does not
// judge the language of a text: a Bind of the root has the Runner check each
// text that it adds or changes (checkNew).

// maxTetherPaths bounds the tethers of a realm, and maxTetherText the bytes of
// the text of one tether.
const (
	maxTetherPaths = runner.MaxTethers
	maxTetherText  = runner.MaxTetherText
)

// tetherEntry is a tether in GET / and in Show.
type tetherEntry struct {
	Name  string `json:"name" jsonschema:"The realm's path for the tether, such as /llm."`
	Text  string `json:"text" jsonschema:"The text of the tether, as the root states it."`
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

// checkTethers checks the tethers of the root.
func checkTethers(in map[string]string) error {
	if len(in) > maxTetherPaths {
		return service.Errorf(service.InvalidArgument, "the root holds at most %d tethers", maxTetherPaths)
	}
	paths := slices.Sorted(maps.Keys(in))
	for _, path := range paths {
		if err := checkTetherPath(path); err != nil {
			return err
		}
		text := in[path]
		why := runner.TetherFault(text)
		if strings.HasPrefix(text, "/") {
			why = "is a path: the root takes the text of a tether, such as `out tls to api.example.com:443`"
		}
		if why != "" {
			return service.Errorf(service.InvalidArgument, "the source of %s, %.256q, %s", path, text, why)
		}
		// Traffic from another machine to a task has no test. Drop this rule
		// once rasta's tests from a second machine have run.
		if strings.HasPrefix(text, "in ") && !strings.HasSuffix(text, " from host") {
			return service.Errorf(service.InvalidArgument, `the source of %s, %.256q: an "in" tether takes "from host" alone for now`, path, text)
		}
	}
	for _, path := range paths {
		for _, other := range paths {
			if other != path && under(other, path) {
				return service.Errorf(service.InvalidArgument, "the root holds %s and %s below it: no path of a tether of the root has a path below it", path, other)
			}
		}
	}
	return nil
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

// checkNew asks the Runner whether each text that the tethers of a Bind of the
// root add or change is a tether, and returns the paths that it asked
// about. It asks one text in each call, so that a refusal names its path. A
// Bind that adds and changes nothing asks nothing, so it passes on a host with
// no rasta. The caller holds no lock of the Linker: the Runner starts a unit.
func (l *Linker) checkNew(ctx context.Context, tethers map[string]string) ([]string, error) {
	// The bounds of the Linker come first: they need no Runner, and they
	// bound the calls.
	if err := checkTethers(tethers); err != nil {
		return nil, err
	}
	paths := newTethers(l.root.held.load().tethers, tethers)
	asked := map[string]bool{}
	for _, path := range paths {
		text := tethers[path]
		if asked[text] {
			continue
		}
		asked[text] = true
		callCtx, cancel := context.WithTimeout(ctx, l.callTimeout)
		err := l.runner.CheckTethers(callCtx, []string{text})
		cancel()
		var e *service.Error
		if errors.As(err, &e) && e.Code == service.InvalidArgument {
			return nil, service.Errorf(service.InvalidArgument, "the source of %s: %s", path, e.Message)
		}
		if err != nil {
			return nil, err
		}
	}
	return paths, nil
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
	out := map[string]string{}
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
			// The bound is of the paths, and not of the binds: binds of one
			// prefix multiply the paths at each level.
			if len(out) == maxTetherPaths {
				return nil, service.Errorf(service.InvalidArgument, "a realm holds at most %d tethers", maxTetherPaths)
			}
			out[at], gave = above[path], true
		}
		if !gave {
			return nil, service.Errorf(service.NotFound, "the bind %.256s=%.256s gives no path: the realm above holds no tether at %.256s or below it, or a longer bind takes each one", left, source, source)
		}
	}
	return out, nil
}

// tethersThrough returns the tethers that the realm r holds when root are the
// root's. It reads the records from r up and not the held sets: see holdsChanged.
func tethersThrough(r *child, root map[string]string) (map[string]string, error) {
	// A realm with no bind holds nothing, whatever is wrong above it.
	if len(r.rec.Tethers) == 0 {
		return nil, nil
	}
	above := root
	if r.parent != nil {
		var err error
		if above, err = tethersThrough(r.parent, root); err != nil {
			return nil, err
		}
	}
	return resolveTethers(above, r.rec.Tethers, r.parent == nil)
}
