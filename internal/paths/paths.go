// Package paths holds the rule that resolves a path in a tree of realms. The
// tree is plain data, and the package does no input or output.
//
// A realm has given paths, such as /model, which its binds make, and local
// paths, such as ./guard/budget, which lead down by the names of the realms
// below it to a daemon. A path is split at "/" alone, and no part holds a
// dot.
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

// A part has the form of a name of a realm or a daemon.
var part = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

// Parse reads /PART/... as a given path and ./PART/... as a local one.
func Parse(s string) (Path, error) {
	rest, local := strings.CutPrefix(s, "./")
	ok := local
	if !local {
		rest, ok = strings.CutPrefix(s, "/")
	}
	parts := strings.Split(rest, "/")
	if !ok || slices.ContainsFunc(parts, func(p string) bool { return !part.MatchString(p) }) {
		return Path{}, fmt.Errorf("%q is no path: /PART or ./PART, with more parts after a \"/\", each a lower-case letter, then lower-case letters, digits or \"-\", at most 63 bytes", s)
	}
	return Path{local: local, parts: parts}, nil
}

func (p Path) String() string {
	if p.local {
		return "./" + strings.Join(p.parts, "/")
	}
	return "/" + strings.Join(p.parts, "/")
}

// Local reports whether p is a local path.
func (p Path) Local() bool { return p.local }

// under reports whether the parts of p start with those of prefix.
func under(parts, prefix []string) bool {
	return len(parts) >= len(prefix) && slices.Equal(parts[:len(prefix)], prefix)
}
