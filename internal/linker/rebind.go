package linker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// change is what a Bind makes of a realm: its new record, and the held set of
// the realm and of each realm below it.
type change struct {
	rec record
	// held is the new held set of the realm and of each realm below it.
	held map[*child]*held
	// adds says that the change only adds names, images, networks,
	// devices and tethers that the realm does not hold, or leads a bind to the
	// same end, a word that it holds to the same source of the host, or a path
	// of a tether to the same text, by another way, or changes live_max. Such a
	// change waits for no task, but for an added name above or below another.
	// Any other change waits for the tasks: see hindered.
	adds bool
	// same says that the change is no change: the call leaves the record as
	// it is.
	same bool
	// added holds the names that the change adds, for the log.
	added boundNames
	// limits says that a limit of the record changes.
	limits bool
}

// limitInput returns the limits of the record of x, as the Runner takes them.
func limitInput(x *child, rec record) runner.LimitInput {
	return runner.LimitInput{ID: x.id, MemoryMax: rec.MemoryMax, ProcessesMax: rec.ProcessesMax, CPUMax: rec.CPUMax}
}

// setLimits sets the limits of rec on the slice of x.
func (l *Linker) setLimits(ctx context.Context, x *child, rec record) error {
	ctx, cancel := context.WithTimeout(ctx, l.callTimeout)
	defer cancel()
	return l.runner.Limit(ctx, x.parent.realmPath(), limitInput(x, rec))
}

// setLimitsBack sets the limits that x holds now on its slice again, after a
// Bind that did not take, and ends the hold of x.limiting. The caller has
// unlocked, and x.limiting stays set while the Runner works, so that no other
// Bind of x changes a limit meanwhile. It takes the context of the Linker: the
// client that went away must not leave the slice as the Bind set it. When it
// fails, the slice keeps the limits of the Bind and the record the old ones,
// and the log says so.
func (l *Linker) setLimitsBack(ctx context.Context, x *child) {
	l.mu.Lock()
	rec := x.rec
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		x.limiting = false
		l.mu.Unlock()
	}()
	if err := l.setLimits(context.WithoutCancel(ctx), x, rec); err != nil {
		l.log.Error("a Bind did not take, and its limits cannot be set back: the slice of the realm and its record differ", slog.String("realm", x.id), slog.Any("error", err))
	}
}

// bind sets what a Bind gives of a realm that caller made. See Bind.
//
// The slice's limits come first and the record second. A Bind whose limit
// changes unlocks while the Runner works, and so it plans the change a second
// time under the lock, from the record as it is then: a task that started
// meanwhile, or another Bind, refuses or changes the plan, and the limits of
// the record go back on the slice. x.limiting holds other Binds that change a
// limit of the realm back from the first unlock to the end of the work: the
// slice then keeps the limits of the Bind whose record wins.
func (l *Linker) bind(ctx context.Context, caller *child, callerRealm *Realm, in bindInput) (realmOutput, error) {
	if in.Unbind != nil {
		return l.unbind(ctx, caller, callerRealm, in)
	}
	if in.Realm == "" {
		if err := l.bindOwn(ctx, caller, in); err != nil {
			return realmOutput{}, err
		}
		return l.showOwn(ctx, caller, callerRealm, true)
	}
	if len(in.Bind) == 0 && len(in.Images) == 0 && len(in.Networks) == 0 && len(in.Devices) == 0 && len(in.Tethers) == 0 && len(in.Volumes) == 0 && len(in.Env) == 0 && in.Workdir == "" &&
		in.MemoryMax == 0 && in.ProcessesMax == 0 && in.CPUMax == 0 && in.LiveMax == 0 && in.Sandbox == nil && !in.Exact {
		return realmOutput{}, service.Errorf(service.InvalidArgument, "bind gives no name, image, network, device, tether, volume, variable, working directory, limit or sandbox, and no exact")
	}
	if in.Sandbox != nil && *in.Sandbox {
		if err := l.checkSandbox(ctx); err != nil {
			return realmOutput{}, err
		}
	}
	if err := in.Bind.checkCount(0); err != nil {
		return realmOutput{}, err
	}
	x, err := l.realmNamed(caller, in.Realm)
	if err != nil {
		return realmOutput{}, err
	}
	if in.Bind, err = in.Bind.read(x.held.has, l.heldSetOf(x.parent).has); err != nil {
		return realmOutput{}, err
	}
	if err := checkEnv("a realm", in.Env); err != nil {
		return realmOutput{}, err
	}
	if err := checkWorkdir(in.Workdir); err != nil {
		return realmOutput{}, err
	}
	l.mu.Lock()
	had := maps.Clone(x.rec.Services)
	l.mu.Unlock()
	lent, inward := in.Bind.split(had)
	for name, s := range lent {
		// check refuses a side that is no path. A bind that the call gives
		// as the realm holds it is checked already.
		if had[name] == s {
			continue
		}
		if belowSystem(l.heldSetOf(x.parent), s) {
			return realmOutput{}, errBelowSystem(name, s)
		}
		if !noPath(s) && !l.holds(x.parent, s) {
			return realmOutput{}, l.notHeld(x.parent, s)
		}
	}
	if err := lent.check(); err != nil {
		return realmOutput{}, err
	}
	if err := inward.checkInward("a name of a realm below"); err != nil {
		return realmOutput{}, err
	}
	vols, err := parseVolumes(in.Volumes)
	if err == nil {
		err = l.checkSources(ctx, x.parent, vols)
	}
	if err != nil {
		return realmOutput{}, err
	}
	b, _ := base(caller)
	l.mu.Lock()
	if x.closing {
		l.mu.Unlock()
		return realmOutput{}, noRealm(in.Realm)
	}
	if err := l.checkLockLocked(caller, x); err != nil {
		l.mu.Unlock()
		return realmOutput{}, err
	}
	// plan is planBind with the refusals of the lock.
	plan := func() (change, error) {
		ch, err := l.planBind(x, b, in, vols)
		if err == nil {
			err = l.checkLockedChangeLocked(caller, ch.held)
		}
		if err == nil {
			err = l.checkImagesLocked(caller, x, ch.rec.Images)
		}
		// Sandbox is the one limit that a realm below has from above.
		if err == nil && x.rec.Sandbox != ch.rec.Sandbox {
			err = l.checkSandboxLocked(caller, x, ch.rec.Sandbox)
		}
		return ch, err
	}
	ch, err := plan()
	if err != nil {
		l.mu.Unlock()
		return realmOutput{}, err
	}
	if ch.limits {
		if x.limiting {
			l.mu.Unlock()
			return realmOutput{}, service.Errorf(service.Unavailable, "the realm %s changed during the call: call again", in.Realm)
		}
		x.limiting = true
		l.mu.Unlock()
		limitErr := l.setLimits(ctx, x, ch.rec)
		l.mu.Lock()
		if x.closing {
			// The removal has the slice: set nothing back, and write no record.
			x.limiting = false
			l.mu.Unlock()
			return realmOutput{}, noRealm(in.Realm)
		}
		again, err := change{}, error(nil)
		if limitErr == nil {
			// The lock too: a secret can have come since.
			if err = l.checkLockLocked(caller, x); err == nil {
				again, err = plan()
			}
		}
		if limitErr != nil || err != nil || limitInput(x, again.rec) != limitInput(x, ch.rec) {
			l.mu.Unlock()
			l.setLimitsBack(ctx, x)
			switch {
			case limitErr != nil:
				return realmOutput{}, limitErr
			case err != nil:
				return realmOutput{}, err
			}
			return realmOutput{}, service.Errorf(service.Unavailable, "the realm %s changed during the call: call again", in.Realm)
		}
		ch = again
		if err := l.commitBind(x, ch); err != nil {
			l.mu.Unlock()
			l.setLimitsBack(ctx, x)
			return realmOutput{}, err
		}
		x.limiting = false
	} else if err := l.commitBind(x, ch); err != nil {
		l.mu.Unlock()
		return realmOutput{}, err
	}
	l.mu.Unlock()
	if len(ch.added) > 0 {
		l.log.Info("names bound", slog.String("realm", x.id), slog.String("name", x.part), slog.Any("names", ch.added.logValue()))
	}
	return l.describeMade(ctx, caller, callerRealm, x)
}

// bindOwn gives the caller's own realm, or the root for the host, the inward
// names of in.Bind: each NAME=REALM/.../NAME2, a path of realms from it, the
// last of which serves NAME2 now or has a realm NAME2. With exact, the inward
// names that the call does not give go; see planOwn. For the root it takes
// images, networks and devices too, each word with a source of the host, and
// tethers: see planRoot. It takes no other member. The check of each source and
// the write of the record happen under one lock, so a removal of the realm below
// or of its daemon comes before the check or after the write. The Runner checks
// the new texts of the root's tethers before the lock (checkNew).
func (l *Linker) bindOwn(ctx context.Context, caller *child, in bindInput) error {
	x, ok := base(caller)
	if !ok {
		return service.Errorf(service.NotFound, "no path of the caller leads to /%s of the root, and the caller has no realm to bind", RealmPath)
	}
	takes, gives := "bind and exact", "name"
	words := len(in.Images) + len(in.Networks) + len(in.Devices) + len(in.Tethers)
	if x == nil {
		takes, gives = "bind, images, networks, devices, tethers and exact on the host", "name, image, network, device or tether"
	}
	for _, m := range []struct {
		name string
		set  bool
	}{
		{"images", x != nil && len(in.Images) > 0}, {"networks", x != nil && len(in.Networks) > 0}, {"devices", x != nil && len(in.Devices) > 0}, {"tethers", x != nil && len(in.Tethers) > 0}, {"volumes", len(in.Volumes) > 0}, {"env", len(in.Env) > 0},
		{"workdir", in.Workdir != ""}, {"memory_max", in.MemoryMax > 0}, {"processes_max", in.ProcessesMax > 0},
		{"cpu_max", in.CPUMax > 0}, {"live_max", in.LiveMax > 0}, {"sandbox", in.Sandbox != nil},
	} {
		if m.set {
			return service.Errorf(service.InvalidArgument, "a Bind with no realm takes only %s, and the call gives %s", takes, m.name)
		}
	}
	if len(in.Bind) == 0 && words == 0 && !in.Exact {
		return service.Errorf(service.InvalidArgument, "bind gives no %s", gives)
	}
	if err := in.Bind.checkCount(0); err != nil {
		return err
	}
	var err error
	if in.Bind, err = in.Bind.read(l.heldSetOf(x).has, noName); err != nil {
		return err
	}
	if err := in.Bind.checkInward("a Bind with no realm"); err != nil {
		return err
	}
	in.Bind = in.Bind.targets()
	var checked []string
	if x == nil {
		if in.Tethers, checked, err = l.checkNew(ctx, in.Tethers); err != nil {
			return err
		}
	}
	// Each image of the call is read again, also one whose name the word
	// holds. A word that fails the form is left to planRoot.
	var read map[string]runner.ImageConfig
	if x == nil {
		l.imagesMu.Lock()
		defer l.imagesMu.Unlock()
		defer l.keepImages(ctx)
		if imageKind.checkOffer(in.Images) == nil {
			if read, err = l.checkImages(ctx, in.Images); err != nil {
				return err
			}
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.closed:
		return errStopping
	case x != nil && x.closing:
		return errClosed
	}
	if x != nil {
		if err := l.checkLockLocked(caller, x); err != nil {
			return err
		}
	}
	id, rec, set := RootRealm, l.rootRec, l.root.held
	var source *held
	// The refusals and the count read the daemons that are starting too; the
	// held set reads only those that serve.
	var served, starting []string
	if x != nil {
		id, rec, set, source = x.id, x.rec, x.held, heldOf(x.parent)
		served, starting = l.servedIn(x), l.servedWith(x, true)
	} else if rec, err = l.heldRoot(rec); err != nil {
		return err
	}
	own, err := l.planOwn(x, rec, in, starting)
	if err != nil {
		return err
	}
	old := rec
	rec.Own = own
	// below holds the new held set of each realm that a change of the root's
	// words reaches.
	var below map[*child]*held
	if x == nil {
		// Another Bind of the root can have changed its tethers since the
		// check.
		for _, path := range newTethers(l.root.held.load().tethers, in.Tethers) {
			if !slices.Contains(checked, path) {
				return service.Errorf(service.Unavailable, "the root changed during the call: call again")
			}
		}
		if below, err = l.planRoot(&rec, in, read); err != nil {
			return err
		}
	}
	if x == nil && l.rootHeld {
		if err := stillHeld(rec); err != nil {
			return err
		}
	} else if maps.Equal(own, old.Own) && equalWords(old, rec) {
		return nil
	}
	if !maps.Equal(own, old.Own) {
		if err := rec.Services.checkCount(ownedCount(own, starting)); err != nil {
			return err
		}
	}
	bound, err := realmHeldNames(id, rec, served, source)
	if err != nil {
		return service.Errorf(service.Internal, "a name of the realm cannot be resolved")
	}
	var up *heldSet
	if x != nil {
		up = set.up
	} else {
		l.bindSystem(bound)
	}
	if err := l.checkBelowLocked(id, up, bound, set.load().bound); err != nil {
		return err
	}
	// A name of the root goes all the same: see planOwn.
	if x != nil {
		if to, ok := l.lostBelow(x, set.load().bound, bound); ok {
			return service.Errorf(service.InvalidArgument, "a realm below holds the name %s, which would lead nowhere", to)
		}
	}
	if moved, err := l.checkSetsBelowLocked(x, x, bound); err != nil {
		// A move gets the words of the Bind that takes the name away.
		if to, had := old.Own[moved]; had && to != own[moved] && l.heldBelow(x, moved) {
			return l.errHeldBelow(x, moved)
		}
		return err
	}
	part := ""
	if x != nil {
		part = x.part
		h := set.load()
		next := map[*child]*held{x: newHeldSet(bound, h.heldWords, h.volumes...).load()}
		if err := l.checkLockedChangeLocked(caller, next); err != nil {
			return err
		}
	}
	if err := l.commitOwn(x, rec, bound, below); err != nil {
		return err
	}
	if !maps.Equal(own, old.Own) {
		l.log.Info("names bound", slog.String("realm", id), slog.String("name", part), slog.Any("names", in.Bind.logValue()), slog.Bool("exact", in.Exact))
	}
	return nil
}

// heldRoot returns the record that a change of the root starts from: rec, the
// record of the root, or the record that holds the root when it parsed. The
// change then starts from what the operator wrote, and the root has its
// record again when the change leaves out each entry that fails a check: see
// stillHeld. A record that does not parse has no entry to take away, so each
// change is refused, and the operator removes the file. The caller holds l.mu.
func (l *Linker) heldRoot(rec record) (record, error) {
	switch {
	case !l.rootHeld:
		return rec, nil
	case l.rootBad == nil:
		l.log.Error("a change of the root cannot be recorded: the record of the root is held, and it does not parse")
		return rec, errNotRecorded
	}
	return *l.rootBad, nil
}

// stillHeld refuses a change of a held root after which its record rec fails
// a check of checkRoot still.
func stillHeld(rec record) error {
	if _, _, err := checkRoot(rec); err != nil {
		return errStillHeld(err)
	}
	return nil
}

// errStillHeld refuses a change of a held root that leaves an entry that fails
// a check: err is that of the check.
func errStillHeld(err error) error {
	return service.Errorf(service.InvalidArgument, "the record of the root is held, and this change does not repair it: %v; take that entry away with unbind, or with exact and what the root is to hold when unbind refuses its key, or, when a realm takes that word or tether, give it a source that passes the checks with bind", err)
}

// commitOwn writes rec, the record of the caller's own realm x, or of the root
// for a nil x, and puts in place the binds bound, and below, the new held set
// of each realm that a change of the root's words or tethers reaches. Of a
// realm, rec gives the inward names alone. The caller holds l.mu.
func (l *Linker) commitOwn(x *child, rec record, bound map[string]paths.Bind, below map[*child]*held) error {
	id, set := RootRealm, l.root.held
	if x != nil {
		id, set = x.id, x.held
	}
	if err := l.writeRecord(rec); err != nil {
		l.log.Error("a Bind cannot be recorded", slog.String("realm", id), slog.Any("error", err))
		return errNotRecorded
	}
	h := set.load()
	w := h.heldWords
	if x != nil {
		x.rec.Own = rec.Own
	} else {
		l.rootRec, w = rec, heldWords{rec.Images, rec.Networks, rec.Devices, rec.Tethers}
		l.rootHeld, l.rootBad = false, nil
	}
	set.store(bound, w, h.volumes...)
	for c, h := range below {
		c.held.p.Store(h)
	}
	return nil
}

// planOwn returns the inward names of the realm x, or of the root for a nil x,
// after the Bind in of its own names, or the refusal. rec is the record of x, and
// others are the names that x holds and that its maker did not bind: what its
// daemons and tasks serve or are starting to serve. The root has none.
//
// With exact, a name that the call gives as x holds it stays, whether or not its
// target is there now, and an inward name of a realm with the empty target stays:
// it stands for a daemon of x, and no Bind gave it. The root has no daemon, and
// only a record that holds it has such a name, which goes. A name that a realm
// directly below holds does not go, as it would lead nowhere. A name of the
// root goes all the same: an operator can give it again. The caller holds l.mu.
func (l *Linker) planOwn(x *child, rec record, in bindInput, others []string) (map[string]string, error) {
	own := map[string]string{}
	for _, name := range boundNames(rec.Own).names() {
		_, given := in.Bind[name]
		switch to := rec.Own[name]; {
		case !in.Exact || to == "" && x != nil:
			own[name] = to
		case !given && x != nil && l.heldBelow(x, name):
			return nil, l.errHeldBelow(x, name)
		}
	}
	if err := l.addInward(x, own, rec, in.Bind, others); err != nil {
		return nil, err
	}
	return own, nil
}

// errHeldBelow refuses a Bind of x that takes away name, which a realm directly
// below x holds, or a path below which it holds. The caller holds l.mu.
func (l *Linker) errHeldBelow(x *child, name string) error {
	for _, held := range slices.Sorted(slices.Values(l.rightsBelow(x))) {
		if held != name && under(held, name) {
			return service.Errorf(service.InvalidArgument, "a realm below holds /%s, and a call cannot take away the name %s above it", held, name)
		}
	}
	return service.Errorf(service.InvalidArgument, "a realm below holds the name %s, which would lead nowhere", name)
}

// addInward adds the inward names give to own, the inward names that the realm
// x, or the root for a nil x, is to hold, or returns the refusal. rec holds the
// names that the maker of x is to have bound, and the inward names of x before
// the call: one of those that give repeats is not checked again. others is that
// of planOwn. The caller holds l.mu.
func (l *Linker) addInward(x *child, own map[string]string, rec record, give boundNames, others []string) error {
	who := "the realm"
	if x == nil {
		who = "the host"
	}
	// A bind that a realm makes for itself meets no other bind of the realm: it
	// hides nothing, and its removal uncovers nothing.
	binds := slices.Concat(rec.Services.names(), slices.Sorted(maps.Keys(own)), others)
	for _, name := range give.names() {
		// A bind that is one of systemBinds, is above one or is below one would
		// take a service of sys from every realm.
		if key, meets := meetsSystem(name); meets && x == nil {
			return service.Errorf(service.AlreadyExists, "the bind of /%s meets /%s, which the root holds for the system", name, key)
		}
		met, meets := meeting(binds, name)
		if meets && met != name {
			return errMeets(name, met)
		}
		if meets {
			return service.Errorf(service.AlreadyExists, "%s holds the name %s", who, name)
		}
		binds = append(binds, name)
	}
	// noSource refuses the source to, when its realm is not there or does not
	// offer it.
	noSource := func(to string) error {
		if l.offers(x, to, false) {
			return nil
		}
		realms, last, _ := splitTarget(to)
		_, found := l.walkLocked(x, realms)
		if err := l.meetsBindLocked(x, strings.Split(to, "/")); err != nil {
			return err
		}
		holder := who
		if found < len(realms) {
			if found > 0 {
				holder = "the realm " + strings.Join(realms[:found], "/")
			}
			return service.Errorf(service.NotFound, "%s has no realm %s below it", holder, realms[found])
		}
		if found > 0 {
			holder = "the realm " + strings.Join(realms, "/")
		}
		return service.Errorf(service.NotFound, "%s holds no served name %s: only a name that a daemon or a task of the realm serves, or a realm directly below it, is a source", holder, last)
	}
	for _, name := range give.names() {
		to := give[name]
		if rec.Own[name] != to {
			if local := localPrefix + to; belowSystem(l.heldSetOf(x), local) {
				return errBelowSystem(name, local)
			}
			if err := noSource(to); err != nil {
				return err
			}
		}
		own[name] = to
	}
	return nil
}

// offers reports whether the target of an inward name of the realm x, or of the
// root for a nil x, is a source: its path leads to a served name, or below one,
// or to a realm, which is a set. A name that nothing serves now is no source. A
// stopped daemon counts, and with starting a daemon that is starting. The caller
// holds l.mu.
func (l *Linker) offers(x *child, target string, starting bool) bool {
	parts := strings.Split(target, "/")
	return l.leadLocked(x, parts, len(parts), len(parts), starting).whole()
}

// planRoot sets in rec, a copy of the record of the root, the words and the
// tethers that the Bind in of the root gives, and returns the new held set of
// each realm below, or the refusal. A change of a word or of the text of a
// tether, or its removal, waits for the tasks of each realm
// that holds what it leads to through it. A word that a realm below holds does
// not go, and nor does the last tether of a bind of a realm below. The caller
// holds l.mu.
func (l *Linker) planRoot(rec *record, in bindInput, read map[string]runner.ImageConfig) (map[*child]*held, error) {
	// Not the held set: a root whose record is held holds no word, and the
	// change starts from the record.
	old := heldWords{rec.Images, rec.Networks, rec.Devices, rec.Tethers}
	next := heldWords{in.Images, in.Networks, in.Devices, in.Tethers}
	if !in.Exact {
		next = heldWords{merged(old.images, in.Images), merged(old.networks, in.Networks), merged(old.devices, in.Devices), merged(old.tethers, in.Tethers)}
	}
	if err := next.checkOffer(); err != nil {
		if l.rootHeld {
			return nil, errStillHeld(err)
		}
		return nil, err
	}
	rec.Images, rec.Networks, rec.Devices, rec.Tethers = next.images, next.networks, next.devices, next.tethers
	// A new image under the same name changes no held set, so it waits for no
	// task.
	rec.Checked = keptChecks(rec.Checked, next.images, read)
	if err := l.checkHeldRealmsLocked(nil, nil, lostTo(old, next), nil, old.tethers, next.tethers, nil, nil); err != nil {
		return nil, err
	}
	// A word that is added changes no realm below. A tether that is added
	// below a prefix does.
	if next.extends(old) && maps.Equal(old.tethers, next.tethers) {
		return nil, nil
	}
	// The root is the nil child.
	sets := map[*child]*held{nil: {heldWords: next}}
	if err := l.resolveBelow(nil, nil, sets); err != nil {
		return nil, err
	}
	delete(sets, nil)
	if err := l.hindered(nil, nil, func(r *child) bool { return holdsChanged(r, old, next) }, "only a change that adds a word or a tether, or that changes one that the realm does not hold,"); err != nil {
		return nil, err
	}
	return sets, nil
}

// resolveBelow resolves the words and the tethers of each realm below x, or below
// the root for a nil x, again, parents first, against the held set that sets
// gives the realm above, and adds the new held sets to sets, or returns the
// refusal. It keeps the rest of each held set, and stores none. b is the base of
// the caller. The caller holds l.mu.
func (l *Linker) resolveBelow(x, b *child, sets map[*child]*held) error {
	for _, d := range l.realmsBelow(x) {
		source, ok := sets[d.parent]
		if !ok {
			continue
		}
		w, err := resolveWords(source, d.parent == nil, d.rec)
		if err != nil {
			return wouldLose(d, b, err)
		}
		h := *d.held.load()
		h.heldWords = w
		sets[d] = &h
	}
	return nil
}

// holdsChanged reports whether the realm r holds something through a word of the
// root that leads elsewhere, or nowhere, in next, or a tether of the root
// whose text changes or that goes. It reads the records from r up
// and not the new held sets, because a realm that is being removed has none, and
// its tasks may still run. No Bind above it checks such a realm, so its tethers
// may not resolve. Such tethers count as changed.
func holdsChanged(r *child, old, next heldWords) bool {
	through := func(old, next map[string]string, of func(record) map[string]string) bool {
		for _, from := range of(r.rec) {
			for p := r.parent; p != nil; p = p.parent {
				from = of(p.rec)[from]
			}
			if word, ok := strings.CutPrefix(from, rootToken); ok && old[word] != next[word] {
				return true
			}
		}
		return false
	}
	if !maps.Equal(old.tethers, next.tethers) {
		before, errBefore := tethersThrough(r, nil, old.tethers)
		after, errAfter := tethersThrough(r, nil, next.tethers)
		if errBefore != nil || errAfter != nil || !subsetOf(before, after) {
			return true
		}
	}
	return through(old.images, next.images, func(r record) map[string]string { return r.Images }) ||
		through(old.networks, next.networks, func(r record) map[string]string { return r.Networks }) ||
		through(old.devices, next.devices, func(r record) map[string]string { return r.Devices })
}

// equalWords reports whether two records hold the same words and the same paths
// of the tethers, each with the same source, and the same checks of images.
func equalWords(a, b record) bool {
	return maps.Equal(a.Images, b.Images) && maps.Equal(a.Networks, b.Networks) && maps.Equal(a.Devices, b.Devices) && maps.Equal(a.Tethers, b.Tethers) && equalChecks(a.Checked, b.Checked)
}

// commitBind writes the record of x and puts the change in place. The caller
// holds l.mu. The record comes before the held sets, under the lock, so that a
// restart after the answer restores them, and so that a removal, which writes
// its intent under the same lock, is not undone. A change that adds nothing
// writes nothing.
func (l *Linker) commitBind(x *child, ch change) error {
	if ch.same {
		return nil
	}
	if err := l.writeRecord(ch.rec); err != nil {
		l.log.Error("a Bind cannot be recorded", slog.String("realm", x.id), slog.Any("error", err))
		return errNotRecorded
	}
	// Readers of the record's other fields hold no lock: change only the
	// fields that a Bind changes.
	x.rec.Services, x.rec.Own, x.rec.Images, x.rec.Networks, x.rec.Devices, x.rec.Tethers, x.rec.Volumes, x.rec.Env, x.rec.Workdir = ch.rec.Services, ch.rec.Own, ch.rec.Images, ch.rec.Networks, ch.rec.Devices, ch.rec.Tethers, ch.rec.Volumes, ch.rec.Env, ch.rec.Workdir
	x.rec.MemoryMax, x.rec.ProcessesMax, x.rec.CPUMax, x.rec.LiveMax, x.rec.Sandbox = ch.rec.MemoryMax, ch.rec.ProcessesMax, ch.rec.CPUMax, ch.rec.LiveMax, ch.rec.Sandbox
	for c, h := range ch.held {
		c.held.p.Store(h)
	}
	return nil
}

// planBind returns the change that in makes of x, or the refusal. The caller
// holds l.mu. b is the base of the caller, which writes the names of realms in
// a refusal. The checks are those of newRealm, on the record that results.
func (l *Linker) planBind(x, b *child, in bindInput, vols []volume) (change, error) {
	rec := x.rec
	var inward boundNames
	in.Bind, inward = in.Bind.split(x.rec.Services)
	inward = inward.targets()
	// The refusals and the count read the daemons that are starting too; the
	// held set reads only those that serve.
	served, starting := l.servedIn(x), l.servedWith(x, true)
	// A name of the realm that its maker did not bind is not the maker's to
	// bind, with exact or without.
	made := slices.Concat(slices.Sorted(maps.Keys(x.rec.Own)), starting)
	for _, name := range in.Bind.names() {
		switch met, meets := meeting(made, name); {
		case slices.Contains(made, name):
			return change{}, service.Errorf(service.AlreadyExists, "the realm holds the name %s, which is not a name that its maker binds", name)
		case meets:
			return change{}, errMeets(name, met)
		}
	}
	switch {
	case in.Exact:
		rec.Own = l.keptOwn(x)
		rec.Services, rec.Volumes, rec.Env, rec.Workdir = maps.Clone(in.Bind), vols, maps.Clone(in.Env), in.Workdir
		rec.MemoryMax, rec.ProcessesMax, rec.CPUMax, rec.LiveMax = in.MemoryMax, in.ProcessesMax, in.CPUMax, in.LiveMax
		rec.Sandbox = in.Sandbox != nil && *in.Sandbox
		if rec.Services == nil {
			rec.Services = boundNames{}
		}
		// Only a realm below the root gets the default limits: see newRealm.
		if x.parent == nil {
			rec.MemoryMax = runner.MemoryLimit(rec.MemoryMax)
			rec.ProcessesMax = cmp.Or(rec.ProcessesMax, defaultProcesses)
		}
	default:
		rec.Services = merged(x.rec.Services, in.Bind)
		// Each volume of the call stays, so that resolveVolumesIn refuses two
		// of one name.
		rec.Volumes = append(slices.DeleteFunc(slices.Clone(x.rec.Volumes), func(o volume) bool {
			return slices.ContainsFunc(vols, func(v volume) bool { return v.Name == o.Name })
		}), vols...)
		rec.Env = maps.Clone(x.rec.Env)
		if len(in.Env) > 0 && rec.Env == nil {
			rec.Env = map[string]string{}
		}
		maps.Copy(rec.Env, in.Env)
		if in.Workdir != "" {
			rec.Workdir = in.Workdir
		}
		if in.MemoryMax > 0 {
			rec.MemoryMax = in.MemoryMax
		}
		if in.ProcessesMax > 0 {
			rec.ProcessesMax = in.ProcessesMax
		}
		if in.CPUMax > 0 {
			rec.CPUMax = in.CPUMax
		}
		if in.LiveMax > 0 {
			rec.LiveMax = in.LiveMax
		}
		if in.Sandbox != nil {
			rec.Sandbox = *in.Sandbox
		}
	}
	if len(inward) > 0 {
		own := map[string]string{}
		for name, to := range rec.Own {
			// An exact Bind gives the name anew. The empty target stands for a
			// daemon of x, and stays.
			if _, given := inward[name]; !given || !in.Exact || to == "" {
				own[name] = to
			}
		}
		with := record{Services: rec.Services, Own: x.rec.Own}
		if err := l.addInward(x, own, with, inward, starting); err != nil {
			return change{}, err
		}
		rec.Own = own
	}
	if err := cmp.Or(
		rec.Services.checkCount(ownedCount(rec.Own, starting)),
		checkEnv("a realm", rec.Env),
		checkWorkdir(rec.Workdir),
		rec.Services.check(),
		runner.CheckProcessesMax(rec.ProcessesMax),
		// The call's own values: a record from before the bounds that a Bind
		// leaves alone keeps its limits.
		// This runs before the Runner's check, which names a greater value.
		checkGreatest(in.MemoryMax, in.CPUMax),
		runner.CheckCPUMax(rec.CPUMax),
	); err != nil {
		return change{}, err
	}
	// A Bind that leaves both members passes: a start in the realm refuses a
	// limit that is too low for it.
	if (rec.Sandbox != x.rec.Sandbox || rec.ProcessesMax != x.rec.ProcessesMax) && (rec.Sandbox || underSandbox(x.parent)) {
		if err := checkSandboxLimit(x.parent, rec.ProcessesMax); err != nil {
			return change{}, err
		}
	}
	for _, v := range rec.Volumes {
		if slices.Contains(x.rec.Owned, v.Name) {
			return change{}, service.Errorf(service.AlreadyExists, "the realm owns a volume %s already", v.Name)
		}
	}
	source := heldOf(x.parent)
	var owned []string
	var sourceID string
	if x.parent != nil {
		owned, sourceID = x.parent.rec.Owned, x.parent.id
	}
	bound, err := realmHeldNames(x.id, rec, served, source)
	if err != nil {
		return change{}, service.Errorf(service.Internal, "a name of the realm cannot be resolved")
	}
	// A realm that is left with the one service and not the other, as by an
	// earlier Linker, takes any Bind that does not make it so.
	if len(x.held.reached(VolumePath)) == 0 || len(x.held.reached(RealmPath)) > 0 {
		if err := l.checkVolumeService(bound, x.id, x.held.up); err != nil {
			return change{}, err
		}
	}
	volumes, err := resolveVolumesIn(source, sourceID, owned, rec.Volumes)
	if err != nil {
		return change{}, err
	}
	above, words := l.wordSource(x.parent), heldWords{in.Images, in.Networks, in.Devices, in.Tethers}
	if x.parent == nil {
		if words, err = above.lend(words); err != nil {
			return change{}, err
		}
	}
	if !in.Exact {
		words = heldWords{merged(x.rec.Images, words.images), merged(x.rec.Networks, words.networks), merged(x.rec.Devices, words.devices), merged(x.rec.Tethers, words.tethers)}
	}
	rec.Images, rec.Networks, rec.Devices, rec.Tethers = words.images, words.networks, words.devices, words.tethers
	w, err := resolveWords(above, x.parent == nil, rec)
	if err != nil {
		return change{}, err
	}
	var dropped []string
	for _, v := range x.rec.Volumes {
		if !slices.ContainsFunc(rec.Volumes, func(o volume) bool { return o.Name == v.Name }) {
			dropped = append(dropped, v.Name)
		}
	}
	had, next := x.held.load(), newHeldSet(bound, w, volumes...).load()
	if err := l.checkHeldRealmsLocked(x, b, lostTo(had.heldWords, w), dropped, had.tethers, w.tethers, had, next); err != nil {
		return change{}, err
	}
	ch := change{rec: rec, held: map[*child]*held{x: next}, added: boundNames{}}
	for name, to := range rec.Services {
		if _, ok := x.rec.Services[name]; !ok {
			ch.added[name] = to
		}
	}
	for name, to := range inward {
		if x.rec.Own[name] != to {
			ch.added[name] = to
		}
	}
	ch.limits = rec.MemoryMax != x.rec.MemoryMax || rec.ProcessesMax != x.rec.ProcessesMax || rec.CPUMax != x.rec.CPUMax
	// Each word of a realm below is a word of x, so words of x that keep their
	// sources change no realm below. A tether that is added to x can
	// add one below, through a prefix: see resolveBelow.
	was := x.rec
	was.Services = l.movedLocked(x, bound, rec.Services)
	ch.adds = addsOnly(was, rec) && w.extends(x.held.load().heldWords)
	if ch.adds {
		ch.same = maps.Equal(rec.Services, x.rec.Services) && len(rec.Own) == len(x.rec.Own) && rec.LiveMax == x.rec.LiveMax && equalWords(rec, x.rec)
	}
	if !ch.same {
		if err := l.checkBelowLocked(x.id, x.held.up, bound, x.held.load().bound); err != nil {
			return change{}, err
		}
	}
	// A path that a change only adds can make a server of a set too.
	if ch.adds {
		if _, err := l.checkSetsBelowLocked(x, b, ch.held[x].bound); err != nil {
			return change{}, err
		}
		// An added bind above or below another changes where a path leads.
		had := x.held.load().bound
		if nested := nestedIn(had, rec.Services); len(nested) > 0 {
			if err := l.hindered(x, b, l.reachingLocked(x, had, nested), waitingChange); err != nil {
				return change{}, err
			}
		}
		if !maps.Equal(w.tethers, x.held.load().tethers) {
			if err := l.resolveBelow(x, b, ch.held); err != nil {
				return change{}, err
			}
		}
		return ch, nil
	}
	if err := l.hindered(x, b, func(*child) bool { return true }, waitingChange); err != nil {
		return change{}, err
	}
	if err := l.followBelow(x, b, &ch); err != nil {
		return change{}, err
	}
	if _, err := l.checkSetsBelowLocked(x, b, ch.held[x].bound); err != nil {
		return change{}, err
	}
	return ch, nil
}

// waitingChange says in the refusal of hindered which changes of a realm do
// not wait.
const waitingChange = "only a change that adds names, images, networks, devices or tethers, that leads a bind or a word to the same source or a path of a tether to the same text, or that changes live_max,"

// movedLocked returns the binds of the record of x, each with the source that
// next gives it when its path then leads to the same end. bound holds what x is
// to hold. The caller holds l.mu.
func (l *Linker) movedLocked(x *child, bound map[string]paths.Bind, next boundNames) boundNames {
	out := maps.Clone(x.rec.Services)
	proposed := l.proposedSet(bound, x.id, x.held.up)
	for name, to := range out {
		if source, ok := next[name]; ok && source != to {
			before, known := l.endLocked(x.held, name)
			if after, _ := l.endLocked(proposed, name); known && after == before {
				out[name] = source
			}
		}
	}
	return out
}

// endLocked returns where the path name of the realm of h ends: the service of
// the host, or for a local path what a call of it reaches, which is the realm,
// the served name and what follows it, or the realm of a set. That is the same
// for a local path from any realm. It returns false for a path that ends
// nowhere, and for one that has a longer bind of a realm above below it: that
// bind leads a part of its paths elsewhere. The caller holds l.mu.
func (l *Linker) endLocked(h *heldSet, name string) (string, bool) {
	r := h.tree().route(name)
	if _, _, _, hidden := l.hiddenLocked(r); hidden {
		return "", false
	}
	for _, s := range r.steps {
		if s.Path.Local() {
			break
		}
		at := strings.Join(s.Path.Parts(), "/")
		for left := range r.sets[len(s.Realm)-1].load().bound {
			if left != at && under(left, at) {
				return "", false
			}
		}
	}
	end := r.target()
	if !isToken(end) {
		return end, end != ""
	}
	id, parts, spelled, named, _ := splitToken(end)
	x := l.realms[id]
	if id != RootRealm && x == nil {
		return "", false
	}
	// The counts say where a daemon takes the path before a realm of its
	// name: the same parts can reach two servers.
	at := l.leadLocked(x, parts, spelled, named, false)
	if !at.whole() {
		return "", false
	}
	// A stopped daemon gives no realm and no served name. The rest gives both:
	// the name is the part before it.
	n := len(parts)
	if !at.set {
		n -= len(at.rest) + 1
	}
	realm, _ := l.walkLocked(x, parts[:n])
	if id = RootRealm; realm != nil {
		id = realm.id
	}
	return token(id, strings.Join(parts[n:], "/")), true
}

// nestedIn returns the left sides of next that had does not hold and that are
// above or below one that it holds.
func nestedIn(had map[string]paths.Bind, next boundNames) []string {
	keys := slices.Collect(maps.Keys(had))
	var out []string
	for _, name := range next.names() {
		if _, ok := had[name]; ok {
			continue
		}
		if _, meets := meeting(keys, name); meets {
			out = append(out, name)
		}
	}
	return out
}

// reachingLocked returns the report of whether a realm at or below x reaches a
// path of added, the left sides that a change adds to x, which holds the binds
// had. A realm below reaches one by a bind of a path at or above it, or by a
// bind of a path below it. In each realm a longer bind takes its paths from a
// shorter one. A realm that is being removed counts as one that reaches it. The
// caller holds l.mu.
func (l *Linker) reachingLocked(x *child, had map[string]paths.Bind, added []string) func(*child) bool {
	// reached holds the paths of each realm that lead to one of added.
	reached := map[*child][]string{x: added}
	spared := map[*child]bool{}
	for _, d := range l.realmsBelow(x) {
		// lender holds the binds of the realm above d, and own those of d.
		lender, own := had, d.held.load().bound
		if d.parent != x {
			lender = d.parent.held.load().bound
		}
		var out []string
		for _, key := range d.rec.Services.names() {
			to := d.rec.Services[key]
			if isLocal(to) {
				continue
			}
			for _, path := range reached[d.parent] {
				switch {
				case under(path, to):
					if at := key + strings.TrimPrefix(path, to); !takenBelow(own, key, at) {
						out = append(out, at)
					}
				case under(to, path):
					if !takenBelow(lender, path, to) {
						out = append(out, key)
					}
				}
			}
		}
		reached[d] = out
		spared[d] = len(out) == 0
	}
	return func(r *child) bool { return !spared[r] }
}

// takenBelow reports whether a bind of bound with a left side below above takes
// path.
func takenBelow(bound map[string]paths.Bind, above, path string) bool {
	for left := range bound {
		if len(left) > len(above) && under(left, above) && under(path, left) {
			return true
		}
	}
	return false
}

// merged returns a new map of old with each entry of in.
func merged(old, in map[string]string) map[string]string {
	out := make(map[string]string, len(old)+len(in))
	maps.Copy(out, old)
	maps.Copy(out, in)
	return out
}

// addsOnly reports whether next differs from old in added names,
// in words of images, networks and devices, in tethers and in the bound on live
// realms and tasks alone: it holds each name of old, with the same source, and
// the rest is the same. The bound waits for no task, because it stops nothing.
// The words compare by the source of the host that each leads to, and the
// tethers by the text of each path: see heldWords.extends. The volumes compare
// in any order.
func addsOnly(old, next record) bool {
	return subsetOf(old.Services, next.Services) && subsetOf(old.Own, next.Own) &&
		len(old.Volumes) == len(next.Volumes) && !slices.ContainsFunc(old.Volumes, func(v volume) bool { return !slices.Contains(next.Volumes, v) }) &&
		maps.Equal(old.Env, next.Env) && old.Workdir == next.Workdir &&
		old.MemoryMax == next.MemoryMax && old.ProcessesMax == next.ProcessesMax && old.CPUMax == next.CPUMax &&
		old.Sandbox == next.Sandbox
}

// subsetOf reports whether every entry of a is in b.
func subsetOf[M ~map[string]string](a, b M) bool {
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// servedIn returns the names that the daemons and tasks of the realm x serve,
// sorted: those of each daemon that is in l.realms, of each task that is there
// or is starting and has not ended, and of each that is held. A task
// serves from the accept of its start, and a start that fails takes its names
// away, but for a name that a realm directly below holds. A daemon that is
// starting serves nothing yet: a start that fails must leave no name in a held
// set, so each held set reads this. The caller holds l.mu.
func (l *Linker) servedIn(x *child) []string {
	return l.servedWith(x, false)
}

// servedWith is servedIn, and with starting it counts each daemon of x that is
// starting too. A refusal, a count, and the choice of a name to keep read that:
// a Bind must not give a second holder a name that a daemon in its start
// serves, and an exact Bind must not drop a name that the start gives back. The
// caller holds l.mu.
func (l *Linker) servedWith(x *child, starting bool) []string {
	servers := []record{{Serve: x.heldServe}}
	for _, d := range l.realms {
		if !d.isRealm() && d.parent == x && !d.closing {
			servers = append(servers, d.rec)
		}
	}
	for d := range l.launching {
		if (d.isTask() || d.isDaemon() && starting) && d.parent == x && !d.closing {
			servers = append(servers, d.rec)
		}
	}
	return serveNames(servers)
}

// takenLocked returns each name that a daemon or a task of the realm x serves
// or is starting to serve, local or not: no second one serves it. The caller
// holds l.mu.
func (l *Linker) takenLocked(x *child) []string {
	out := slices.Concat(x.heldServe, x.heldLocal)
	for _, d := range l.allLocked() {
		if !d.isRealm() && d.parent == x && !d.closing && !d.ended {
			out = append(out, d.rec.Serve...)
		}
	}
	return out
}

// rightsBelow returns the right sides of the binds of each realm directly below
// x, whether the realm is served or held. The caller holds l.mu.
func (l *Linker) rightsBelow(x *child) []string {
	out := slices.Clone(x.heldHolds)
	for _, d := range l.allLocked() {
		if d.isRealm() && d.parent == x && !d.closing {
			out = slices.AppendSeq(out, maps.Values(d.rec.Services))
		}
	}
	return out
}

// heldBelow reports whether a realm directly below x holds the name of x, or
// a path below it. The caller holds l.mu.
func (l *Linker) heldBelow(x *child, name string) bool {
	return slices.ContainsFunc(l.rightsBelow(x), func(to string) bool { return under(to, name) })
}

// lostBelow returns a path that a realm directly below x holds, and that x holds
// with the binds old and not with the binds next: the path above the last bind
// that goes. A realm with such a bind does not restore. The caller holds l.mu.
func (l *Linker) lostBelow(x *child, old, next map[string]paths.Bind) (string, bool) {
	for _, to := range slices.Sorted(slices.Values(l.rightsBelow(x))) {
		if holdsGiven(old, to) && !holdsGiven(next, to) {
			return to, true
		}
	}
	return "", false
}

// checkSetsBelowLocked refuses a change that gives x, or the root for a nil x,
// the binds next, and so leaves a bind of a realm below that leads nowhere. It
// makes a server of a set above the left side or the right side of the bind,
// which New would refuse, or, in a realm, moves or takes a bind from under the
// right side. Then took is the left side of the bind of x that the path took
// before the change. The root's names go all the same: see planOwn. A path that
// led nowhere before the change, as below a set that gained a server, refuses no
// change. A change that gives a realm below the volume service and not the realm
// service is refused too: see checkVolumeService. b is the base of the caller.
// The caller holds l.mu.
func (l *Linker) checkSetsBelowLocked(x, b *child, next map[string]paths.Bind) (took string, err error) {
	id, up := RootRealm, (*heldSet)(nil)
	if x != nil {
		id, up = x.id, x.held.up
	}
	// sets holds what x and each realm below are to hold, each with the one
	// above it.
	sets := map[*child]*heldSet{x: l.proposedSet(next, id, up)}
	for _, d := range l.realmsBelow(x) {
		source, ok := sets[d.parent]
		if !ok {
			continue
		}
		sets[d] = newHeldSet(d.held.load().bound, heldWords{}).of(d.id, source)
		// A realm that is so already refuses no change.
		if len(d.held.reached(VolumePath)) == 0 || len(d.held.reached(RealmPath)) > 0 {
			var e *service.Error
			if errors.As(l.checkVolumeService(d.held.load().bound, d.id, source), &e) {
				return "", service.Errorf(e.Code, "the realm %s below: %s", d.nameFrom(b), e.Message)
			}
		}
		for _, key := range d.held.load().names {
			if above, made := l.makesServerAboveLocked(d.held, sets[d], key); made {
				return "", wouldLose(d, b, fmt.Errorf("its bind of /%s is below /%s, which leads to a server", key, above))
			}
		}
		now := l.heldSetOf(d.parent)
		for _, name := range d.rec.Services.names() {
			to := d.rec.Services[name]
			if isLocal(to) {
				continue
			}
			if above, made := l.makesServerAboveLocked(now, source, to); made {
				return "", wouldLose(d, b, fmt.Errorf("its name /%s is bound to /%s, which is below /%s, which leads to a server", name, to, above))
			}
			if belowSystem(source, to) && !belowSystem(now, to) {
				return "", wouldLose(d, b, fmt.Errorf("its name /%s is bound to /%s, which is below a service of the system", name, to))
			}
			if x != nil && l.leadsLocked(now, to) && !l.leadsLocked(source, to) {
				if s, ok := now.tree().route(to).step(x.path.Depth()); ok {
					took = strings.Join(s.Bind.Left.Parts(), "/")
				}
				return took, wouldLose(d, b, errNotHeldBySource(name, to))
			}
		}
	}
	return "", nil
}

// makesServerAboveLocked returns a path above key that leads to a server with
// the held set next of a realm, when the change from now to next makes it: no
// path above key leads to a server with now, and key does not take a bind that
// is below one. The caller holds l.mu.
func (l *Linker) makesServerAboveLocked(now, next *heldSet, key string) (string, bool) {
	above, server := l.serverAboveLocked(next, next.load().bound, key)
	if !server {
		return "", false
	}
	if _, before := l.serverAboveLocked(now, now.load().bound, key); before {
		return "", false
	}
	_, _, _, hidden := l.hiddenLocked(now.tree().route(key))
	return above, !hidden
}

// leadsLocked reports whether the path key of the realm of h leads to a server
// or to a set. A bind that is below a server leads to neither. It asks of the path itself: a source holds each path below a set,
// and lends one that leads nowhere. The caller holds l.mu.
func (l *Linker) leadsLocked(h *heldSet, key string) bool {
	if _, _, _, hidden := l.hiddenLocked(h.tree().route(key)); hidden {
		return false
	}
	return l.serverAtLocked(h, key) || l.listLocked(h, strings.Split(key, "/")).set
}

// errNotHeldBySource is why a realm cannot hold its name, whose right side to
// its source does not hold.
func errNotHeldBySource(name, to string) error {
	return fmt.Errorf("its name /%s is bound to /%s, which its source does not hold", name, to)
}

// keptOwn returns the inward names of x that an exact Bind keeps: a name whose
// path leads to a name that its last realm serves or is starting to serve, or
// to a realm, a name with the empty target that a daemon or a task of x serves
// or is starting to serve, and a name that a realm directly below x holds.
// The caller holds l.mu.
func (l *Linker) keptOwn(x *child) map[string]string {
	var kept map[string]string
	for name, target := range x.rec.Own {
		keep := l.heldBelow(x, name)
		if target == "" {
			keep = keep || slices.Contains(l.servedWith(x, true), name)
		}
		if target != "" {
			keep = keep || l.offers(x, target, true)
		}
		if keep {
			if kept == nil {
				kept = map[string]string{}
			}
			kept[name] = target
		}
	}
	return kept
}

// hindered returns the refusal of a change of the realm x, or of the root for a
// nil x, while a task that runs or starts is in a realm at or below x that in
// takes, or nil. The refusal names one of them: the
// daemon with the least id, or the first of liveTasksLocked. b is the base of the
// caller, and taken says which change does not wait. The caller holds l.mu.
func (l *Linker) hindered(x, b *child, in func(realm *child) bool, taken string) error {
	if d := l.daemonBelow(x, in); d != nil {
		return service.Errorf(service.InvalidArgument, "the daemon %s runs in the realm %s: %s is taken while a task runs; stop the daemon with daemon stop", d.part, d.inRealm().nameFrom(b), taken)
	}
	for _, d := range l.liveTasksLocked(x) {
		if !in(d.inRealm()) {
			continue
		}
		var label string
		if d.label != "" {
			label = " (label " + d.label + ")"
		}
		return service.Errorf(service.InvalidArgument, "the task %s%s runs in the realm %s: %s is taken while a task runs", d.id, label, d.inRealm().nameFrom(b), taken)
	}
	return nil
}

// daemonBelow returns a daemon in the realm x, or in a realm below it, that is
// not stopped, has a task that runs or starts, and whose realm in takes, the one
// with the least id, or nil. A daemon that waits does not count: its next task
// starts with the realm as it is then. The caller holds l.mu.
func (l *Linker) daemonBelow(x *child, in func(realm *child) bool) *child {
	var found *child
	for _, d := range l.allLocked() {
		if d.isDaemon() && !d.closing && !d.rec.Stopped && x.realmPath().Contains(d.path) && in(d.parent) && (found == nil || d.id < found.id) && len(l.liveTasksLocked(d)) > 0 {
			found = d
		}
	}
	return found
}

// followBelow resolves each realm below x again, parents first, against the
// held set that the change gives its realm above, and adds the new held sets
// to ch. It stores none. A realm that is being made is in l.launching, not in
// l.realms, and follows as a realm that has entered does. A realm below that
// would hold a name, an image, a network, a device or a volume that leads
// nowhere, or a bind of its tethers that gives no path, refuses the
// change. The caller holds l.mu.
func (l *Linker) followBelow(x, b *child, ch *change) error {
	for _, d := range l.realmsBelow(x) {
		source, ok := ch.held[d.parent]
		if !ok {
			continue
		}
		bound, err := realmHeldNames(d.id, d.rec, l.servedIn(d), source)
		var volumes []runner.Volume
		if err == nil {
			volumes, err = resolveVolumesIn(source, d.parent.id, d.parent.rec.Owned, d.rec.Volumes)
		}
		var w heldWords
		if err == nil {
			w, err = resolveWords(source, false, d.rec)
		}
		if err != nil {
			return wouldLose(d, b, err)
		}
		ch.held[d] = newHeldSet(bound, w, volumes...).load()
	}
	return nil
}

// realmsBelow returns each realm below x, or below the root for a nil x, that is
// not being removed, parents first. The caller holds l.mu.
func (l *Linker) realmsBelow(x *child) []*child {
	var below []*child
	for _, d := range l.allLocked() {
		if d.isRealm() && d != x && !d.closing && x.realmPath().Contains(d.path) {
			below = append(below, d)
		}
	}
	slices.SortFunc(below, func(a, b *child) int {
		if da, db := a.path.Depth(), b.path.Depth(); da != db {
			return da - db
		}
		return strings.Compare(a.id, b.id)
	})
	return below
}

// wouldLose returns the refusal of a change that leaves the realm d with
// something that leads nowhere, for the reason err. b is the base of the caller.
func wouldLose(d, b *child, err error) error {
	var e *service.Error
	text := err.Error()
	if errors.As(err, &e) {
		text = e.Message
	}
	return service.Errorf(service.InvalidArgument, "the realm %s below would lose what it holds through the realm above: %s", d.nameFrom(b), text)
}
