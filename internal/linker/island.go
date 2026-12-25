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

// An island is the set of allowances that a realm holds for the network, each
// under a path with its leading "/". In a held set it maps each path to the
// text of its allowance. In a record and in a call of a realm below the root it
// maps each path that the maker gave to a path of the realm above. In the
// record of the root and in a call of it, it maps each path to its text. The
// Linker does not judge the language of a text: a Bind of the root has the
// Runner check each text that it adds or changes (checkNew).

// maxIslandPaths bounds the paths of an island, and maxAllowance the bytes of
// the text of one allowance.
const (
	maxIslandPaths = runner.MaxAllowances
	maxAllowance   = runner.MaxAllowance
)

// islandEntry is an allowance in GET / and in Show.
type islandEntry struct {
	Name      string `json:"name" jsonschema:"The realm's path for the allowance, such as /llm."`
	Allowance string `json:"allowance" jsonschema:"The text of the allowance, as the root states it."`
	Given     string `json:"given,omitempty" jsonschema:"The bind of the maker of the realm that gives the path, whole, such as /llm=/providers, in a form that New and Bind take again. Entries that one bind gives have the same one. Only an entry of an answer about a realm directly below the caller's realm has it."`
}

// shownIsland returns the allowances of island, sorted by path.
func shownIsland(island map[string]string) []islandEntry {
	var out []islandEntry
	for _, path := range slices.Sorted(maps.Keys(island)) {
		out = append(out, islandEntry{Name: path, Allowance: island[path]})
	}
	return out
}

// isIslandPath reports whether s is a path with a leading "/".
func isIslandPath(s string) bool {
	rest, ok := strings.CutPrefix(s, "/")
	return ok && validKey(rest)
}

func checkIslandPath(path string) error {
	if isIslandPath(path) {
		return nil
	}
	return service.Errorf(service.InvalidArgument, "%.256q is no path of an island: a \"/\", then parts joined by \"/\", each a letter, then letters, digits, \".\", \"_\" or \"-\"", path)
}

// checkAllowances checks the island of the root.
func checkAllowances(in map[string]string) error {
	if len(in) > maxIslandPaths {
		return service.Errorf(service.InvalidArgument, "the root holds at most %d paths of an island", maxIslandPaths)
	}
	paths := slices.Sorted(maps.Keys(in))
	for _, path := range paths {
		if err := checkIslandPath(path); err != nil {
			return err
		}
		text := in[path]
		why := runner.AllowanceFault(text)
		if strings.HasPrefix(text, "/") {
			why = "is a path: the root takes the text of an allowance, such as `out tls to api.example.com:443`"
		}
		if why != "" {
			return service.Errorf(service.InvalidArgument, "the source of %s, %.256q, %s", path, text, why)
		}
		// Traffic from another machine to an island has no test. Drop this
		// rule once rasta's tests from a second machine have run.
		if strings.HasPrefix(text, "in ") && !strings.HasSuffix(text, " from host") {
			return service.Errorf(service.InvalidArgument, `the source of %s, %.256q: an "in" allowance takes "from host" alone for now`, path, text)
		}
	}
	for _, path := range paths {
		for _, other := range paths {
			if other != path && under(other, path) {
				return service.Errorf(service.InvalidArgument, "the root holds %s and %s below it: a path of the root's island has no path below it", path, other)
			}
		}
	}
	return nil
}

// newAllowances returns the paths of island whose text old does not hold at
// that path, sorted.
func newAllowances(old, island map[string]string) []string {
	var out []string
	for _, path := range slices.Sorted(maps.Keys(island)) {
		if text, ok := old[path]; !ok || text != island[path] {
			out = append(out, path)
		}
	}
	return out
}

// checkNew asks the Runner whether each text that the island of a Bind of the
// root adds or changes is an allowance, and returns the paths that it asked
// about. It asks one text in each call, so that a refusal names its path. A
// Bind that adds and changes nothing asks nothing, so it passes on a host with
// no rasta. The caller holds no lock of the Linker: the Runner starts a unit.
func (l *Linker) checkNew(ctx context.Context, island map[string]string) ([]string, error) {
	// The bounds of the Linker come first: they need no Runner, and they
	// bound the calls.
	if err := checkAllowances(island); err != nil {
		return nil, err
	}
	paths := newAllowances(l.root.held.load().island, island)
	asked := map[string]bool{}
	for _, path := range paths {
		text := island[path]
		if asked[text] {
			continue
		}
		asked[text] = true
		callCtx, cancel := context.WithTimeout(ctx, l.callTimeout)
		err := l.runner.CheckAllowances(callCtx, []string{text})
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

// resolveIsland returns the island of a realm with the binds binds, from above,
// the island of the realm above, or of the root, which root says. A bind
// LEFT=SOURCE gives each path of above that is SOURCE or is below it, with LEFT
// in place of SOURCE, but for a path that a longer left side takes.
func resolveIsland(above, binds map[string]string, root bool) (map[string]string, error) {
	lefts := slices.Sorted(maps.Keys(binds))
	for _, left := range lefts {
		if err := checkIslandPath(left); err != nil {
			return nil, err
		}
		if source := binds[left]; !isIslandPath(source) {
			var host string
			if root {
				host = ". On the host, run `sealab realm bind --island NAME='out tls to HOST:443'` first, and then give the source NAME"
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
			if len(out) == maxIslandPaths {
				return nil, service.Errorf(service.InvalidArgument, "a realm holds at most %d paths of an island", maxIslandPaths)
			}
			out[at], gave = above[path], true
		}
		if !gave {
			return nil, service.Errorf(service.NotFound, "the bind %.256s=%.256s gives no path: the realm above holds no allowance at %.256s or below it, or a longer bind takes each one", left, source, source)
		}
	}
	return out, nil
}

// islandThrough returns the island that the realm r holds when the root's is
// root. It reads the records from r up and not the held sets: see holdsChanged.
func islandThrough(r *child, root map[string]string) (map[string]string, error) {
	// A realm with no bind holds nothing, whatever is wrong above it.
	if len(r.rec.Island) == 0 {
		return nil, nil
	}
	above := root
	if r.parent != nil {
		var err error
		if above, err = islandThrough(r.parent, root); err != nil {
			return nil, err
		}
	}
	return resolveIsland(above, r.rec.Island, r.parent == nil)
}
