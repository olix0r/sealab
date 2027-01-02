package linker

import (
	"maps"
	"reflect"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// The lock of a realm that has a secret.
//
// A realm is locked when a daemon of it, in any state, has a secret, or a task
// of it that has one: until the Runner says that the task ended, or that a stop
// or a removal of it landed. Each realm below it is locked too. No task holds a
// secret, so the lock holds for every task, and the host passes it. A task can
// look at a locked realm, read output, and stop and remove what is in it. It
// cannot change the realm, start a task or a daemon in it, or make a realm
// below it, and it cannot lend any realm a volume that a locked realm has:
// each of these reaches the next task that has the secret. A change of a realm
// above is refused when it reaches the locked realm.
//
// What a change of a bind above a held realm reaches is not worked out, and
// each such change is refused: see heldlock.go.
//
// A new call that changes a realm, or that starts something in one, checks the
// lock under l.mu, in the step that makes the change.

var errLockedRealm = service.Errorf(service.PermissionDenied, "the realm is locked, because a daemon or a task there has a secret: a task can look at it, read output, and stop or remove what is in it, and the host alone can do more")

// errLockedBelow refuses a change of a realm that is not locked itself.
var errLockedBelow = service.Errorf(service.PermissionDenied, "the change reaches a realm below that is locked, because a daemon or a task there has a secret: the host alone can make this change")

// secretRealmsLocked returns each realm with a child that has a daemon, or a
// task that can run, that has a secret. The caller holds l.mu.
func (l *Linker) secretRealmsLocked() map[*child]bool {
	out := map[*child]bool{}
	add := func(c *child) {
		if len(c.rec.Secrets) > 0 && !(c.isTask() && c.ended && !c.stopPending) {
			out[c.inRealm()] = true
		}
	}
	for _, c := range l.realms {
		add(c)
	}
	for c := range l.launching {
		add(c)
	}
	for c := range l.removing {
		add(c)
	}
	for _, h := range l.secretHolders {
		if len(h.gap) == 0 && h.realm != nil {
			out[h.realm] = true
		}
	}
	return out
}

// checkLockLocked refuses caller a change of the realm x, or a start in it,
// when x is locked. The host passes: a nil caller. The caller holds l.mu.
func (l *Linker) checkLockLocked(caller, x *child) error {
	if caller == nil {
		return nil
	}
	locked := l.secretRealmsLocked()
	for p := x; p != nil; p = p.parent {
		if locked[p] {
			return errLockedRealm
		}
	}
	return nil
}

// checkSandboxLocked refuses caller a Bind of the realm x that takes a locked
// realm below x out of the sandbox, or puts it under it. on says which the Bind
// does. The caller holds l.mu.
func (l *Linker) checkSandboxLocked(caller, x *child, on bool) error {
	if caller == nil {
		return nil
	}
	for r := range l.secretRealmsLocked() {
		// A realm that is under the sandbox stays so.
		if on && underSandbox(r) {
			continue
		}
		for p := r; p != nil; p = p.parent {
			if p == x {
				return errLockedBelow
			}
		}
	}
	return nil
}

// checkImagesLocked refuses caller a Bind of the realm x, after which x holds
// the words images, when a word of a locked realm then starts another image.
// Two words of the root can have one name and two images, and the held sets,
// which hold names, do not tell them apart. The caller holds l.mu.
func (l *Linker) checkImagesLocked(caller, x *child, images map[string]string) error {
	if caller == nil {
		return nil
	}
	for r := range l.secretRealmsLocked() {
		for word := range r.rec.Images {
			was, is := imageKey(r, word, nil, nil), imageKey(r, word, x, images)
			if l.rootRec.Checked[was].ID != l.rootRec.Checked[is].ID {
				return errLockedBelow
			}
		}
	}
	return nil
}

// checkLoanLocked refuses caller a realm that gets the volumes next, and had
// old, when one of the new ones is, holds or is in a volume that a locked
// realm has. The caller holds l.mu.
func (l *Linker) checkLoanLocked(caller *child, old, next []runner.Volume) error {
	if caller == nil {
		return nil
	}
	locked := l.heldVolumesLocked()
	realms := l.secretRealmsLocked()
	maps.Copy(realms, l.heldAboveLocked())
	for x := range realms {
		locked = append(locked, x.held.load().volumes...)
		for _, name := range x.rec.Owned {
			locked = append(locked, runner.Volume{Realm: x.id, Name: name})
		}
	}
	for _, v := range next {
		had := slices.ContainsFunc(old, func(o runner.Volume) bool {
			return o.Realm == v.Realm && o.Name == v.Name && o.Part == v.Part && (o.Mode == v.Mode || v.Mode == "ro")
		})
		if !had && slices.ContainsFunc(locked, func(o runner.Volume) bool { return sharesFiles(o, v) }) {
			// The message names the volume alone: the realm that has it
			// can be out of the caller's reach.
			return service.Errorf(service.PermissionDenied, "the volume %s is locked: a realm with a secret has it, and no task lends it, or a part of it or around it", v.Name)
		}
	}
	return nil
}

// sharesFiles reports whether a and b give a file in common: they are of one
// volume, and one part holds the other.
func sharesFiles(a, b runner.Volume) bool {
	within := func(p, q string) bool { return q == "" || p == q || strings.HasPrefix(p, q+"/") }
	return a.Realm == b.Realm && a.Name == b.Name && (within(a.Part, b.Part) || within(b.Part, a.Part))
}

// checkLockedChangeLocked refuses caller a change of held sets, next, when it
// reaches a locked realm, or lends a volume of one. The caller holds l.mu.
func (l *Linker) checkLockedChangeLocked(caller *child, next map[*child]*held) error {
	if caller == nil {
		return nil
	}
	for c, h := range next {
		if c == nil {
			continue
		}
		if err := l.checkLoanLocked(caller, c.held.load().volumes, h.volumes); err != nil {
			return err
		}
	}
	changed := map[*heldSet]*held{}
	for c, h := range next {
		if c != nil {
			changed[c.held] = h
		}
	}
	p := &proposal{l: l, changed: changed}
	if p.alters(l.secretRealmsLocked()) {
		return errLockedBelow
	}
	return nil
}

// proposal reads what a change that is not stored does to the paths of a
// realm. changed holds the new version of each held set that the change makes.
type proposal struct {
	l       *Linker
	changed map[*heldSet]*held
	// sets, firsts, hidden and changes keep what set, moved, hides and
	// changesAbove have found: many realms walk up through the same ones.
	sets    map[*heldSet]*heldSet
	firsts  map[*heldSet]map[string]bool
	hidden  map[takenBind]bool
	changes map[*heldSet]bool
}

// takenBind is the bind with the left side left in the realm of set.
type takenBind struct {
	set  *heldSet
	left string
}

// set returns the held set of the realm of s after the change.
func (p *proposal) set(s *heldSet) *heldSet {
	if s == nil {
		return nil
	}
	if next, ok := p.sets[s]; ok {
		return next
	}
	up := p.set(s.up)
	next := s
	if h, ok := p.changed[s]; ok || up != s.up {
		if !ok {
			h = s.load()
		}
		next = (&heldSet{}).of(s.id, up)
		next.p.Store(h)
	}
	if p.sets == nil {
		p.sets = map[*heldSet]*heldSet{}
	}
	p.sets[s] = next
	return next
}

// moved returns the first part of each path of the realm of s whose way the
// change can alter: of the left side of each bind that it alters there, and of
// each bind there that leads up to such a path of the realm above. A path that
// starts with another part leads where it led. It reads the binds alone, so it
// is cheap beside the question of where a path leads.
func (p *proposal) moved(s *heldSet) map[string]bool {
	if s == nil {
		return nil
	}
	if out, ok := p.firsts[s]; ok {
		return out
	}
	above, out := p.moved(s.up), map[string]bool{}
	add := func(left string) {
		first, _, _ := strings.Cut(left, "/")
		out[first] = true
	}
	was := s.load().bound
	if h, ok := p.changed[s]; ok {
		for left, b := range was {
			if is, ok := h.bound[left]; !ok || !reflect.DeepEqual(b, is) {
				add(left)
			}
		}
		for left := range h.bound {
			if _, ok := was[left]; !ok {
				add(left)
			}
		}
	}
	for left, b := range was {
		if right := b.Right.Parts(); len(right) > 0 && !b.Right.Local() && !b.Own && above[right[0]] {
			add(left)
		}
	}
	if p.firsts == nil {
		p.firsts = map[*heldSet]map[string]bool{}
	}
	p.firsts[s] = out
	return out
}

// hides reports whether the change puts the bind of left, in the realm of s,
// below a server. A bind that is unavailable before the change does not count.
// The caller holds l.mu.
func (p *proposal) hides(s *heldSet, left string) bool {
	// A left side of one part is below no path. A path above it that leads
	// where it led is a server only when it was one.
	first, _, below := strings.Cut(left, "/")
	if !below || !p.moved(s)[first] {
		return false
	}
	key := takenBind{s, left}
	out, ok := p.hidden[key]
	if !ok {
		out = p.l.makesServerAboveLocked(s, p.set(s), left)
		if p.hidden == nil {
			p.hidden = map[takenBind]bool{}
		}
		p.hidden[key] = out
	}
	return out
}

// alters reports whether the change alters what a realm of realms holds, or
// where one of its names, or a path below one, leads: to another end, or to
// none, because a bind on the way is then below a server. The caller holds
// l.mu.
func (p *proposal) alters(realms map[*child]bool) bool {
	// One walk goes up from all of them. It reads the held sets, and not
	// l.realms, which can lack a realm that is locked.
	var from []*heldSet
	for x := range realms {
		had := x.held.load()
		if h, ok := p.changed[x.held]; ok && !(reflect.DeepEqual(had.bound, h.bound) && slices.Equal(had.volumes, h.volumes) &&
			maps.Equal(had.images, h.images) && maps.Equal(had.networks, h.networks) && maps.Equal(had.devices, h.devices) && maps.Equal(had.tethers, h.tethers)) {
			return true
		}
		from = append(from, x.held)
	}
	return p.takes(from, func(s *heldSet, left string, was, is paths.Bind) bool {
		return !reflect.DeepEqual(was, is) || p.hides(s, left)
	})
}

// changesAbove reports whether the change alters a bind of the realm of s, or of
// a realm above it.
func (p *proposal) changesAbove(s *heldSet) bool {
	if s == nil {
		return false
	}
	out, ok := p.changes[s]
	if !ok {
		h, changed := p.changed[s]
		out = changed && !reflect.DeepEqual(s.load().bound, h.bound) || p.changesAbove(s.up)
		if p.changes == nil {
			p.changes = map[*heldSet]bool{}
		}
		p.changes[s] = out
	}
	return out
}

// takes calls f for each bind that a path of a realm of from takes on the way
// up, as far as the highest realm whose binds change, until f returns true, and
// reports whether it did. was is the bind before the change, and is the one
// after it; one of them is zero for a bind that the change adds or removes.
//
// A path that the change cannot alter takes no bind that changes, and hides
// none of the binds that it takes. The walk leaves out each name and left side
// that moved does not list: in a large tree that is most of them.
//
// It walks up from all of from at once, the deepest realm first, and keeps at
// each realm one set: the paths that arrive there from the names of the realms
// of from at or below it. The set grows with the binds on the way, and a list
// of the paths would grow with their product: many paths arrive as one path
// above. So each realm is read once, however many realms of from are below it.
func (p *proposal) takes(from []*heldSet, f func(s *heldSet, left string, was, is paths.Bind) bool) bool {
	// named holds the realms of from whose paths can take a bind that
	// changes, and level the realms on their way up, by their depth.
	named, seen := map[*heldSet]bool{}, map[*heldSet]bool{}
	var level [][]*heldSet
	for _, x := range from {
		named[x] = p.changesAbove(x)
		for s := x; !seen[s] && p.changesAbove(s); s = s.up {
			seen[s] = true
			depth := 0
			for u := s.up; u != nil; u = u.up {
				depth++
			}
			for len(level) <= depth {
				level = append(level, nil)
			}
			level[depth] = append(level[depth], s)
		}
	}
	arrived := map[*heldSet]*pathSet{}
	at := func(s *heldSet) *pathSet {
		if arrived[s] == nil {
			arrived[s] = &pathSet{}
		}
		return arrived[s]
	}
	for _, sets := range slices.Backward(level) {
		for _, s := range sets {
			arrive := at(s)
			delete(arrived, s)
			moved := p.moved(s)
			alterable := func(path string) bool {
				first, _, _ := strings.Cut(path, "/")
				return moved[first]
			}
			if named[s] {
				for _, name := range s.load().names {
					if alterable(name) {
						arrive.at(strings.Split(name, "/")).add(&pathSet{in: true})
					}
				}
			}
			was := s.load().bound
			is := was
			if h, ok := p.changed[s]; ok {
				is = h.bound
			}
			// A bind with no right side is no bind.
			var lefts []string
			for left, b := range was {
				if len(b.Right.Parts()) > 0 && alterable(left) {
					lefts = append(lefts, left)
				}
			}
			for left, b := range is {
				if len(b.Right.Parts()) > 0 && len(was[left].Right.Parts()) == 0 {
					lefts = append(lefts, left)
				}
			}
			for left, set := range arrive.cut(lefts) {
				if set.empty() {
					continue
				}
				if f(s, left, was[left], is[left]) {
					return true
				}
				// A local right side ends the way up, and so does a given
				// one of a bind that the realm made for itself.
				if b := was[left]; len(b.Right.Parts()) > 0 && !b.Right.Local() && !b.Own && p.changesAbove(s.up) {
					at(s.up).at(b.Right.Parts()).add(set)
				}
			}
		}
	}
	return false
}

// pathSet is a set of paths, as a tree of their parts. in says that the set
// has the path of the node, and each path below it that no node below names.
type pathSet struct {
	in    bool
	below map[string]*pathSet
}

// child returns the node of part below s. A new node changes nothing in the
// set.
func (s *pathSet) child(part string) *pathSet {
	c := s.below[part]
	if c == nil {
		if s.below == nil {
			s.below = map[string]*pathSet{}
		}
		c = &pathSet{in: s.in}
		s.below[part] = c
	}
	return c
}

// at returns the node of the path parts below s.
func (s *pathSet) at(parts []string) *pathSet {
	for _, part := range parts {
		s = s.child(part)
	}
	return s
}

// add adds the paths of o to s. s can take the nodes of o, so the caller does
// not use o again.
func (s *pathSet) add(o *pathSet) {
	// A set with no node is a whole subtree or nothing. The union of a
	// whole subtree and any set is the whole subtree, and needs no walk of
	// the other: many realms add one to a node with many parts below.
	if s.in && len(s.below) == 0 {
		return
	}
	if o.in && len(o.below) == 0 || !s.in && len(s.below) == 0 {
		*s = *o
		return
	}
	for part, theirs := range o.below {
		s.child(part).add(theirs)
	}
	if !o.in {
		return
	}
	// o has the whole of each part that it does not name, so the union has it
	// too, and s.in says that. A node that keeps such a part walks it again at
	// each add.
	for part := range s.below {
		if o.below[part] == nil {
			delete(s.below, part)
		}
	}
	s.in = true
}

// cut takes out of s the paths that the left sides of lefts take, and returns
// those that each of them takes, as a set of what follows the left side. It
// changes lefts, and it reads the nodes of the left sides alone.
func (s *pathSet) cut(lefts []string) map[string]*pathSet {
	// A longer left side takes its paths from a shorter one.
	slices.SortFunc(lefts, func(a, b string) int { return len(b) - len(a) })
	took := make(map[string]*pathSet, len(lefts))
	for _, left := range lefts {
		parts := strings.Split(left, "/")
		above, last := s.at(parts[:len(parts)-1]), parts[len(parts)-1]
		took[left] = above.child(last)
		above.below[last] = &pathSet{}
	}
	return took
}

// empty reports whether s has no path.
func (s *pathSet) empty() bool {
	if s.in {
		return false
	}
	for _, c := range s.below {
		if !c.empty() {
			return false
		}
	}
	return true
}
