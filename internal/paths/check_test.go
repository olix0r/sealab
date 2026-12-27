package paths

import (
	"fmt"
	"slices"
	"strings"
)

// Check refuses the realm whose names from the root are realm when its binds
// or the names of its daemons break a rule. It reads the realms above as they
// are, and does not check them. It takes the binds to check from Binds, and
// resolves the paths above them through ByLeft when it is not nil.
func Check(root *Realm, realm []string) error {
	chain, ok := line(root, realm)
	if !ok {
		return fmt.Errorf("the tree has no realm %q", strings.Join(realm, "/"))
	}
	r := chain[len(realm)]
	for i, d := range r.Daemons {
		if r.Realms[d.Name] != nil {
			return fmt.Errorf("the daemon %s has the name of a realm directly below", d.Name)
		}
		if slices.ContainsFunc(r.Daemons[:i], func(o Daemon) bool { return o.Name == d.Name }) {
			return fmt.Errorf("two daemons have the name %s", d.Name)
		}
	}
	for i, b := range r.Binds {
		switch {
		case b.Left.local || len(b.Left.parts) == 0:
			return fmt.Errorf("the left side %s of a bind is no given path", b.Left)
		case len(b.Right.parts) == 0:
			return fmt.Errorf("the bind of %s has no right side", b.Left)
		case b.Own && !b.Right.local:
			return fmt.Errorf("the bind of %s that the realm made for itself needs a local right side", b.Left)
		case len(realm) == 0 && !b.Right.local:
			return fmt.Errorf("the bind of %s of the root needs a local right side", b.Left)
		}
		for _, o := range r.Binds[:i] {
			if slices.Equal(b.Left.parts, o.Left.parts) {
				return fmt.Errorf("two binds have the left side %s", b.Left)
			}
			if (b.Own || o.Own) && (under(b.Left.parts, o.Left.parts) || under(o.Left.parts, b.Left.parts)) {
				return fmt.Errorf("the bind of %s meets the bind of %s, and one of them is the realm's own", b.Left, o.Left)
			}
		}
		// Only a set takes a longer left side below it. A server at a shorter
		// path takes this path as its rest, and would get it at the removal of
		// the bind.
		if above, ok := serverAbove(Line{realm: realm, chain: chain}, b.Left); ok {
			return fmt.Errorf("the bind of %s is below %s, which leads to a server", b.Left, above)
		}
	}
	return nil
}
