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
	for x := range l.secretRealmsLocked() {
		if altersHeld(x, changed) {
			return errLockedBelow
		}
	}
	return nil
}

// altersHeld reports whether the held sets changed alter what the realm x
// holds, or where one of its names, or a path below one, leads.
//
// It walks up from x, and keeps the set of paths that arrive at each realm from
// the names of x. A change of a bind there alters x only when such a path takes
// that bind. The set grows with the binds on the way, and a list of the paths
// of x would grow with their product: many paths of x arrive as one path above.
func altersHeld(x *child, changed map[*heldSet]*held) bool {
	had := x.held.load()
	if h, ok := changed[x.held]; ok && !(reflect.DeepEqual(had.bound, h.bound) && slices.Equal(had.volumes, h.volumes) &&
		maps.Equal(had.images, h.images) && maps.Equal(had.networks, h.networks) && maps.Equal(had.devices, h.devices) && maps.Equal(had.tethers, h.tethers)) {
		return true
	}
	// top is the highest realm above x whose binds change.
	var top *heldSet
	for s := x.held.up; s != nil; s = s.up {
		if h, ok := changed[s]; ok && !reflect.DeepEqual(s.load().bound, h.bound) {
			top = s
		}
	}
	if top == nil {
		return false
	}
	arrive := &pathSet{}
	for _, name := range had.names {
		arrive.at(strings.Split(name, "/")).add(&pathSet{in: true})
	}
	for s := x.held; ; s = s.up {
		was := s.load().bound
		is := was
		if h, ok := changed[s]; ok {
			is = h.bound
		}
		// A bind with no right side is no bind.
		lefts := map[string]bool{}
		for _, bound := range []map[string]paths.Bind{was, is} {
			for left, b := range bound {
				if len(b.Right.Parts()) > 0 {
					lefts[left] = true
					arrive.at(strings.Split(left, "/"))
				}
			}
		}
		took := map[string]*pathSet{}
		arrive.split("", lefts, took)
		for left, set := range took {
			if !reflect.DeepEqual(was[left], is[left]) && !set.empty() {
				return true
			}
		}
		if s == top {
			return false
		}
		arrive = &pathSet{}
		for left, set := range took {
			// A local right side ends the way up, and so does a given one of
			// a bind that the realm made for itself.
			if b := was[left]; len(b.Right.Parts()) > 0 && !b.Right.Local() && !b.Own {
				arrive.at(b.Right.Parts()).add(set)
			}
		}
	}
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

// add adds the paths of o to s.
func (s *pathSet) add(o *pathSet) {
	for part, theirs := range o.below {
		s.child(part).add(theirs)
	}
	if !o.in {
		return
	}
	for part, c := range s.below {
		if o.below[part] == nil {
			c.add(&pathSet{in: true})
		}
	}
	s.in = true
}

// split returns the paths of s, the node of the path at, that no left side of
// lefts below at takes. took gets the paths that each of those takes, each as a
// set of what follows the left side. Every left side is a node of s.
func (s *pathSet) split(at string, lefts map[string]bool, took map[string]*pathSet) *pathSet {
	rest := &pathSet{in: s.in}
	for part, c := range s.below {
		path := strings.TrimPrefix(at+"/"+part, "/")
		kept := c.split(path, lefts, took)
		if lefts[path] {
			took[path], kept = kept, &pathSet{}
		}
		if rest.below == nil {
			rest.below = map[string]*pathSet{}
		}
		rest.below[part] = kept
	}
	return rest
}

// empty reports whether s has no path.
func (s *pathSet) empty() bool {
	for _, c := range s.below {
		if !c.empty() {
			return false
		}
	}
	return !s.in
}
