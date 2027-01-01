package linker

import (
	"maps"
	"reflect"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// The lock of a realm that has a secret.
//
// A realm is locked when a daemon of it, in any state, or a task of it that
// has not ended has a secret, and so is each realm below it. No task holds a
// secret, so the lock holds for every task, and the host passes it. A task can
// look at a locked realm, read output, and stop and remove what is in it. It
// cannot change the realm, start a task or a daemon in it, or make a realm
// below it, and it cannot lend any realm a volume that a locked realm has:
// each of these reaches the next task that has the secret. A change of a realm
// above is refused when it reaches the locked realm.
//
// A new call that changes a realm, or that starts something in one, checks the
// lock under l.mu, in the step that makes the change.

var errLockedRealm = service.Errorf(service.PermissionDenied, "the realm is locked, because a daemon or a task there has a secret: a task can look at it, read output, and stop or remove what is in it, and the host alone can do more")

// secretRealmsLocked returns each realm that has a daemon, or a task that has
// not ended, that has a secret. The caller holds l.mu.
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
	for _, h := range l.heldServers {
		if len(h.rec.Secrets) > 0 && !h.rec.Ended {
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

// checkUnsandboxLocked refuses caller a Bind that takes the realm x out of
// the sandbox when a locked realm is below x, and gets that from x. The caller
// holds l.mu.
func (l *Linker) checkUnsandboxLocked(caller, x *child) error {
	if caller == nil {
		return nil
	}
	for r := range l.secretRealmsLocked() {
		for p := r; p != nil; p = p.parent {
			if p == x {
				return errLockedRealm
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
	var locked []runner.Volume
	for x := range l.secretRealmsLocked() {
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
	for x := range l.secretRealmsLocked() {
		if altersHeld(x, next) {
			return errLockedRealm
		}
	}
	return nil
}

// altersHeld reports whether the held sets next change what the realm x holds, or
// where one of its names leads.
func altersHeld(x *child, next map[*child]*held) bool {
	had := x.held.load()
	if h, ok := next[x]; ok && !(reflect.DeepEqual(had.bound, h.bound) && slices.Equal(had.volumes, h.volumes) &&
		maps.Equal(had.images, h.images) && maps.Equal(had.networks, h.networks) && maps.Equal(had.devices, h.devices) && maps.Equal(had.tethers, h.tethers)) {
		return true
	}
	// The sets of x and of each realm above it, with next in their place.
	changed := map[*heldSet]*held{}
	for c, h := range next {
		if c != nil {
			changed[c.held] = h
		}
	}
	var after func(s *heldSet) *heldSet
	after = func(s *heldSet) *heldSet {
		if s == nil {
			return nil
		}
		h, ok := changed[s]
		if !ok {
			h = s.load()
		}
		out := (&heldSet{}).of(s.id, after(s.up))
		out.p.Store(h)
		return out
	}
	was, is := x.held.tree(), after(x.held).tree()
	return slices.ContainsFunc(had.names, func(name string) bool {
		return was.route(name).target() != is.route(name).target()
	})
}
