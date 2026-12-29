// Package paths holds the rule that resolves a path in a tree of realms. The
// tree is plain data, and the package does no input or output.
//
// A realm has given paths, such as /model, which its binds make, and local
// paths, such as ./guard/budget, which lead down by the names of the realms
// below it to a daemon, and read no bind. A path is split at "/" alone, and a dot has no
// meaning.
package paths

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// Path is a given path or a local path, of one part or more. The zero value is
// no path.
type Path struct {
	local bool
	parts []string
}

// A part takes each name of a realm, of a daemon and of a service, so it may
// hold a dot, and has no greatest length.
var part = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]*$`)

// NameForm returns the path to write for side, a side of a bind that a client
// gives as a name, such as a or r/s, which is no path: /a, and on the right
// ./r/s for a name with a "/". It reports false for any other side.
func NameForm(side string, right bool) (string, bool) {
	if strings.HasPrefix(side, "/") || strings.HasPrefix(side, "./") {
		return "", false
	}
	write := "/" + side
	if _, err := Parse(write); err != nil {
		return "", false
	}
	if right && strings.Contains(side, "/") {
		write = "./" + side
	}
	return write, true
}

// Parse reads /PART/... as a given path and ./PART/... as a local one.
func Parse(s string) (Path, error) {
	rest, local := strings.CutPrefix(s, "./")
	ok := local
	if !local {
		rest, ok = strings.CutPrefix(s, "/")
	}
	parts := strings.Split(rest, "/")
	if !ok || slices.ContainsFunc(parts, func(p string) bool { return !part.MatchString(p) }) {
		return Path{}, fmt.Errorf("%q is no path: /PART or ./PART, with more parts after a \"/\", each a letter, then letters, digits, \".\", \"_\" or \"-\"", s)
	}
	return Path{local: local, parts: parts}, nil
}

func (p Path) String() string {
	if p.local {
		return "./" + strings.Join(p.parts, "/")
	}
	return "/" + strings.Join(p.parts, "/")
}

// Parts returns the parts of p. The caller does not change them.
func (p Path) Parts() []string { return p.parts }

// Local reports whether p is a local path.
func (p Path) Local() bool { return p.local }

// under reports whether the parts of p start with those of prefix.
func under(parts, prefix []string) bool {
	return len(parts) >= len(prefix) && slices.Equal(parts[:len(prefix)], prefix)
}
