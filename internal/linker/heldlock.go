package linker

import (
	"slices"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// The lock of a secret that no child stands for: see lock.go.

// A secretHolder is a daemon or a task that has a secret, that can run, and that
// no child stands for: one that a restore or a later check holds, one that a
// removal which a restore resumed takes, or a daemon that a removal below a
// realm that a later check holds takes.
type secretHolder struct {
	// task says that the Runner can say that it ended. A daemon has no end.
	task bool
	// realm is the nearest realm above it that has a child, and nil for the
	// root.
	realm *child
	// gap holds the records of the realms between realm and it, which have no
	// child, its own realm first. It is empty for one that is in realm.
	gap []record
	// volumes are those that the realms of gap have and own.
	volumes []runner.Volume
	// removedWith are the ids whose removal in the Runner takes it: its own,
	// and those above it by the records. The ids end at one that the Runner
	// places elsewhere: a removal above that one does not reach it. For a
	// daemon below a realm that a later check holds, they end at the one
	// directly below that realm.
	removedWith []string
}

// holdSecretLocked keeps the record r of a restore that has a secret and no
// child, unless the Runner's list, runs, says that it ended. A list can lack a
// task that runs, so one that it does not give counts. The caller holds l.mu.
func (l *Linker) holdSecretLocked(recs map[string]record, runs map[string]runner.Task, r record) {
	if len(r.Secrets) == 0 || r.IsRealm || l.realms[r.ID] != nil {
		return
	}
	if run, ok := runs[r.ID]; ok && !r.IsDaemon && runner.Ended(run.State) {
		return
	}
	h := &secretHolder{task: !r.IsDaemon, removedWith: []string{r.ID}}
	// The bounds end a way of parents that lead to one another.
	for k, ok := r, true; ok && k.Parent != RootRealm && len(h.removedWith) <= len(recs); k, ok = recs[k.Parent] {
		if run, listed := runs[k.ID]; listed && parentDiffers(k.Parent, run) {
			break
		}
		h.removedWith = append(h.removedWith, k.Parent)
	}
	above := r.Parent
	for range recs {
		if c := l.realms[above]; c != nil {
			if h.realm = c; !c.isRealm() {
				h.realm = c.inRealm()
			}
			break
		}
		k, ok := recs[above]
		if !ok {
			break
		}
		if k.IsRealm {
			h.gap = append(h.gap, k)
		}
		above = k.Parent
	}
	h.volumes = gapVolumes(h.realm, above, h.gap)
	l.secretHolders[r.ID] = h
}

// gapVolumes returns the volumes that the realms of gap have and own. A record
// names a volume by the word of the realm above, so each resolves through the
// one before it, from realm down. above is the id above the last of gap. A
// volume that the realm above does not give names none.
func gapVolumes(realm *child, above string, gap []record) []runner.Volume {
	var source *held
	var id string
	var owned []string
	switch {
	case realm != nil:
		source, id, owned = realm.held.load(), realm.id, realm.rec.Owned
	case above != RootRealm:
		// A record is missing: what is above gives nothing.
		source = &held{}
	}
	var out []runner.Volume
	for _, k := range slices.Backward(gap) {
		var has []runner.Volume
		for _, v := range k.Volumes {
			if got, err := resolveVolumesIn(source, id, owned, []volume{v}); err == nil {
				has = append(has, got...)
			}
		}
		out = append(out, has...)
		for _, name := range k.Owned {
			out = append(out, runner.Volume{Realm: k.ID, Name: name})
		}
		source, id, owned = &held{volumes: has}, k.ID, k.Owned
	}
	return out
}

// holdLiveSecretLocked keeps the daemon or the task c, which a later check
// holds and which can run, when it has a secret. The caller holds l.mu.
func (l *Linker) holdLiveSecretLocked(c *child) {
	if len(c.rec.Secrets) > 0 {
		l.secretHolders[c.id] = &secretHolder{task: c.isTask(), realm: c.inRealm(), removedWith: []string{c.id}}
	}
}

// secretTaskEndedLocked forgets the held task id when state, which the Runner
// gives, says that it ended or is removed. The caller holds l.mu.
func (l *Linker) secretTaskEndedLocked(id, state string) {
	if h := l.secretHolders[id]; h != nil && h.task && (runner.Ended(state) || state == runner.StateRemoved) {
		delete(l.secretHolders, id)
	}
}

// holdDaemonBelowLocked keeps the daemon d, which has a secret and is below
// the realm c that a later check holds, until the removal that takes it lands.
// beginClose takes d out of l.realms, and puts no daemon in l.removing. The
// caller holds l.mu.
func (l *Linker) holdDaemonBelowLocked(c, d *child) {
	h := &secretHolder{realm: d.inRealm()}
	for p := d; p != c; p = p.parent {
		h.removedWith = append(h.removedWith, p.id)
	}
	l.secretHolders[d.id] = h
}

// secretRemovedLocked forgets each held daemon and task that the removal of id,
// which landed in the Runner, took. The caller holds l.mu.
func (l *Linker) secretRemovedLocked(id string) {
	for of, h := range l.secretHolders {
		if slices.Contains(h.removedWith, id) {
			delete(l.secretHolders, of)
		}
	}
}

// heldVolumesLocked returns the volumes that the realms of each gap in
// secretHolders have and own. The caller holds l.mu.
func (l *Linker) heldVolumesLocked() []runner.Volume {
	var out []runner.Volume
	for _, h := range l.secretHolders {
		out = append(out, h.volumes...)
	}
	return out
}

// heldAboveLocked returns each realm that a later check holds and that has a
// secret in it or below it. The way of parents still leads to it from the realm
// with the secret, or from the realm of a holder in secretHolders. secretHolders
// has no gap for it, but a holder with a gap can be below it. The caller holds
// l.mu.
func (l *Linker) heldAboveLocked() map[*child]bool {
	out := map[*child]bool{}
	from := l.secretRealmsLocked()
	for _, h := range l.secretHolders {
		if h.realm != nil {
			from[h.realm] = true
		}
	}
	for x := range from {
		for p := x; p != nil; p = p.parent {
			if slices.ContainsFunc(l.heldRealms, func(r record) bool { return r.ID == p.id }) {
				out[p] = true
			}
		}
	}
	return out
}

// checkBindLocked is checkLockLocked for a Bind or an unbind of the realm x,
// which is refused too when x is above a held realm with a secret. What the
// change reaches there is not worked out: a held realm waits for the operator.
// The caller holds l.mu.
func (l *Linker) checkBindLocked(caller, x *child) error {
	if err := l.checkLockLocked(caller, x); err != nil || caller == nil {
		return err
	}
	for _, h := range l.secretHolders {
		if len(h.gap) == 0 {
			continue
		}
		for p := h.realm; p != nil; p = p.parent {
			if p == x {
				return errLockedBelow
			}
		}
	}
	for held := range l.heldAboveLocked() {
		for p := held.parent; p != nil; p = p.parent {
			if p == x {
				return errLockedBelow
			}
		}
	}
	return nil
}

var errHeldName = service.Errorf(service.PermissionDenied, "a held realm has this name, and a daemon or a task there has a secret: the host alone can make a realm of this name")

// checkHeldNameLocked refuses caller the new realm c when a held realm of the
// same parent that has a secret has its name. The host would reach c by the name
// of the realm that has the secret. The host passes. The caller holds l.mu.
func (l *Linker) checkHeldNameLocked(caller, c *child) error {
	if caller == nil {
		return nil
	}
	for _, r := range l.heldRealms {
		if r.Parent != c.parent.name() || r.Name != c.part {
			continue
		}
		is := func(k record) bool { return k.ID == r.ID }
		for _, h := range l.secretHolders {
			if slices.ContainsFunc(h.gap, is) {
				return errHeldName
			}
		}
		// A realm that a later check holds keeps its child.
		for x := range l.heldAboveLocked() {
			if x.id == r.ID {
				return errHeldName
			}
		}
	}
	return nil
}
