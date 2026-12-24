package linker

import (
	"context"
	"errors"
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
	// adds says that the change only adds names, attributes, images, networks
	// and devices that the realm does not hold, or leads a word that it holds to
	// the same source of the host by another way. Any other change waits for the tasks:
	// see hindered.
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
	if in.Realm == "" {
		if err := l.bindOwn(caller, in); err != nil {
			return realmOutput{}, err
		}
		return l.showOwn(ctx, caller, callerRealm, true)
	}
	if len(in.Bind) == 0 && len(in.Attrs) == 0 && len(in.Images) == 0 && len(in.Networks) == 0 && len(in.Devices) == 0 && len(in.Volumes) == 0 && len(in.Env) == 0 && in.Workdir == "" &&
		in.MemoryMax == 0 && in.ProcessesMax == 0 && in.CPUMax == 0 && !in.Exact {
		return realmOutput{}, service.Errorf(service.InvalidArgument, "bind gives no name, attribute, image, network, device, volume, variable, working directory or limit, and no exact")
	}
	if err := in.Bind.checkCount(0); err != nil {
		return realmOutput{}, err
	}
	x, err := l.realmNamed(caller, in.Realm)
	if err != nil {
		return realmOutput{}, err
	}
	if err := checkEnv(in.Env); err != nil {
		return realmOutput{}, err
	}
	if err := checkWorkdir(in.Workdir); err != nil {
		return realmOutput{}, err
	}
	lent, inward := in.Bind.split()
	for _, s := range lent {
		if !l.holds(x.parent, s) {
			return realmOutput{}, errNotHeld
		}
	}
	in.Bind, in.Attrs = TakeOldName(in.Bind, in.Attrs)
	lent, _ = TakeOldName(lent, nil)
	if err := CheckAttrs(in.Attrs); err != nil {
		return realmOutput{}, err
	}
	if !lendsAttrs(heldOf(x.parent), in.Attrs) {
		return realmOutput{}, errAttrNotHeld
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
	ch, err := l.planBind(x, b, in, vols)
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
			again, err = l.planBind(x, b, in, vols)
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
// last of which serves NAME2 now or holds it inward. With exact, the inward names that the
// call does not give go; see planOwn. For the root it takes images, networks and
// devices too, each word with a source of the host: see planRoot. It takes no
// other member. The check of
// each source and the write of the record happen under one lock, so a removal of
// the realm below or of its daemon comes before the check or after the write.
func (l *Linker) bindOwn(caller *child, in bindInput) error {
	x, ok := base(caller)
	if !ok {
		return service.Errorf(service.NotFound, "the caller holds no %s, and has no realm to bind", RealmService)
	}
	takes, gives := "bind and exact", "name"
	words := len(in.Images) + len(in.Networks) + len(in.Devices)
	if x == nil {
		takes, gives = "bind, images, networks, devices and exact on the host", "name, image, network or device"
	}
	for _, m := range []struct {
		name string
		set  bool
	}{
		{"images", x != nil && len(in.Images) > 0}, {"networks", x != nil && len(in.Networks) > 0}, {"devices", x != nil && len(in.Devices) > 0}, {"volumes", len(in.Volumes) > 0}, {"env", len(in.Env) > 0},
		{"attrs", len(in.Attrs) > 0}, {"workdir", in.Workdir != ""}, {"memory_max", in.MemoryMax > 0}, {"processes_max", in.ProcessesMax > 0},
		{"cpu_max", in.CPUMax > 0},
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
	if err := in.Bind.checkInward("a Bind with no realm"); err != nil {
		return err
	}
	// The root holds the names of the host too. The answer lists them, so a
	// Bind that cannot list them is refused before it changes anything.
	var hosts []string
	if x == nil {
		var err error
		if hosts, err = l.hostNames(); err != nil {
			return service.Errorf(service.Unavailable, "%s", err.Error())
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
	id, rec, set := RootRealm, l.rootRec, l.root.held
	var source *held
	// The refusals and the count read the daemons that are starting too; the
	// held set reads only those that serve.
	var served, starting []string
	if x != nil {
		id, rec, set, source = x.id, x.rec, x.held, heldOf(x.parent)
		served, starting = l.servedIn(x), l.servedWith(x, true)
	} else if l.rootHeld {
		l.log.Error("a Bind of the root cannot be recorded: the record of the root is held")
		return errNotRecorded
	}
	others := append(hosts, starting...)
	own, err := l.planOwn(x, rec, in, others)
	if err != nil {
		return err
	}
	old := rec
	rec.Own = own
	// below holds the new held set of each realm that a change of the root's
	// words reaches.
	var below map[*child]*held
	if x == nil {
		if below, err = l.planRoot(&rec, in); err != nil {
			return err
		}
	}
	if maps.Equal(own, old.Own) && equalWords(old, rec) {
		return nil
	}
	if !maps.Equal(own, old.Own) {
		if err := rec.Services.checkCount(ownedCount(own, others)); err != nil {
			return err
		}
	}
	bound, err := realmHeldNames(id, rec, served, source)
	if err != nil {
		return service.Errorf(service.Internal, "a name of the realm cannot be resolved")
	}
	if err := l.writeRecord(rec); err != nil {
		l.log.Error("a Bind cannot be recorded", slog.String("realm", id), slog.Any("error", err))
		return errNotRecorded
	}
	part := ""
	h := set.load()
	w := h.heldWords
	if x != nil {
		x.rec.Own, part = own, x.part
	} else {
		l.rootRec, w = rec, heldWords{rec.Images, rec.Networks, rec.Devices}
		maps.DeleteFunc(l.hidden, func(name string, _ bool) bool { _, ok := own[name]; return !ok })
	}
	set.store(bound, w, h.volumes...)
	for c, h := range below {
		c.held.p.Store(h)
	}
	if !maps.Equal(own, old.Own) {
		l.log.Info("names bound", slog.String("realm", id), slog.String("name", part), slog.Any("names", in.Bind.logValue()), slog.Bool("exact", in.Exact))
	}
	return nil
}

// planOwn returns the inward names of the realm x, or of the root for a nil x,
// after the Bind in of its own names, or the refusal. rec is the record of x, and
// others are the names that x holds and that its maker did not bind: what its
// daemons and tasks serve or are starting to serve, or for the root the names of the host.
//
// With exact, a name that the call gives as x holds it stays, whether or not its
// target is there now, and an inward name with the empty target stays:
// it stands for a daemon of x, and no Bind gave it. A name that a realm
// directly below holds does not go, as it would lead nowhere. A name of the
// root goes all the same: the realm below holds a name of the host then, which
// may have no service. The caller holds l.mu.
func (l *Linker) planOwn(x *child, rec record, in bindInput, others []string) (map[string]string, error) {
	own := map[string]string{}
	for _, name := range boundNames(rec.Own).names() {
		_, given := in.Bind[name]
		switch to := rec.Own[name]; {
		case !in.Exact || to == "":
			own[name] = to
		case !given && x != nil && l.heldBelow(x, name):
			return nil, service.Errorf(service.InvalidArgument, "a realm below holds the name %s, which would lead nowhere", name)
		}
	}
	if err := l.addInward(x, own, rec, in.Bind, others); err != nil {
		return nil, err
	}
	return own, nil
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
	for _, name := range give.names() {
		_, bound := rec.Services[name]
		_, inward := own[name]
		// A name of the root can be a name of the host too: see noteHidden.
		_, had := rec.Own[name]
		if bound || inward || !had && slices.Contains(others, name) {
			return service.Errorf(service.AlreadyExists, "%s holds the name %s", who, name)
		}
	}
	for _, name := range give.names() {
		to := give[name]
		if rec.Own[name] != to {
			realms, last, _ := splitTarget(to)
			below, found := l.walkLocked(x, realms)
			switch {
			case found < len(realms):
				holder := who
				if found > 0 {
					holder = "the realm " + strings.Join(realms[:found], "/")
				}
				return service.Errorf(service.NotFound, "%s has no realm %s below it", holder, realms[found])
			case !l.offers(below, to, false):
				return service.Errorf(service.NotFound, "the realm %s holds no served name %s: only a name that a daemon or a task of the realm serves, or that the realm has from a realm below it, is a source", strings.Join(realms, "/"), last)
			}
		}
		own[name] = to
	}
	return nil
}

// offers reports whether the target REALM/.../NAME of an inward name, whose
// last realm is x, is a source: x serves NAME or holds it inward. A name that
// nothing serves now is no source. A stopped daemon counts, and with starting
// a daemon that is starting. The caller holds l.mu.
func (l *Linker) offers(x *child, target string, starting bool) bool {
	b := ownBind("source", target)
	return l.resolve(downTree(b, offered(l.servedWith(x, starting), x.rec.Own)), nil, b.Left).Kind == paths.Server
}

// planRoot sets in rec, a copy of the record of the root, the words that the Bind
// in of the root gives, and returns the new held set of each realm below, or
// the refusal. A change of a word, or its removal, waits for the daemons and the
// tasks of each realm that holds what the word leads to through it, and a word
// that a realm below holds does not go. The caller holds l.mu.
func (l *Linker) planRoot(rec *record, in bindInput) (map[*child]*held, error) {
	old := l.root.held.load().heldWords
	next := heldWords{in.Images, in.Networks, in.Devices}
	if !in.Exact {
		next = heldWords{merged(old.images, in.Images), merged(old.networks, in.Networks), merged(old.devices, in.Devices)}
	}
	if err := next.checkOffer(); err != nil {
		return nil, err
	}
	rec.Images, rec.Networks, rec.Devices = next.images, next.networks, next.devices
	if next.extends(old) {
		return nil, nil
	}
	// The root is the nil child.
	sets := map[*child]*held{nil: {heldWords: next}}
	for _, d := range l.realmsBelow(nil) {
		source, ok := sets[d.parent]
		if !ok {
			continue
		}
		w, err := resolveWords(source, d.parent == nil, d.rec)
		if err != nil {
			return nil, wouldLose(d, nil, err)
		}
		h := *d.held.load()
		h.heldWords = w
		sets[d] = &h
	}
	delete(sets, nil)
	if err := l.hindered(nil, nil, func(r *child) bool { return holdsChanged(r, old, next) }, "only a change that adds a word, or that changes one that the realm does not hold,"); err != nil {
		return nil, err
	}
	return sets, nil
}

// holdsChanged reports whether the realm r holds something through a word of the
// root that leads elsewhere, or nowhere, in next. It reads the records from r up
// and not the new held sets, because a realm that is being removed has none, and
// its tasks may still run.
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
	return through(old.images, next.images, func(r record) map[string]string { return r.Images }) ||
		through(old.networks, next.networks, func(r record) map[string]string { return r.Networks }) ||
		through(old.devices, next.devices, func(r record) map[string]string { return r.Devices })
}

// equalWords reports whether two records hold the same words with the same
// sources.
func equalWords(a, b record) bool {
	return maps.Equal(a.Images, b.Images) && maps.Equal(a.Networks, b.Networks) && maps.Equal(a.Devices, b.Devices)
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
	x.rec.Services, x.rec.Attrs, x.rec.Own, x.rec.Images, x.rec.Networks, x.rec.Devices, x.rec.Volumes, x.rec.Env, x.rec.Workdir = ch.rec.Services, ch.rec.Attrs, ch.rec.Own, ch.rec.Images, ch.rec.Networks, ch.rec.Devices, ch.rec.Volumes, ch.rec.Env, ch.rec.Workdir
	x.rec.MemoryMax, x.rec.ProcessesMax, x.rec.CPUMax = ch.rec.MemoryMax, ch.rec.ProcessesMax, ch.rec.CPUMax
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
	in.Bind, inward = in.Bind.split()
	// The refusals and the count read the daemons that are starting too; the
	// held set reads only those that serve.
	served, starting := l.servedIn(x), l.servedWith(x, true)
	// A name of the realm that its maker did not bind is not the maker's to
	// bind, with exact or without.
	for name := range in.Bind {
		if _, own := x.rec.Own[name]; own || slices.Contains(starting, name) {
			return change{}, service.Errorf(service.AlreadyExists, "the realm holds the name %s, which is not a name that its maker binds", name)
		}
	}
	switch {
	case in.Exact:
		rec.Own = l.keptOwn(x)
		rec.Services, rec.Volumes, rec.Env, rec.Workdir = maps.Clone(in.Bind), vols, maps.Clone(in.Env), in.Workdir
		rec.Attrs = maps.Clone(in.Attrs)
		rec.MemoryMax, rec.ProcessesMax, rec.CPUMax = in.MemoryMax, in.ProcessesMax, in.CPUMax
		if rec.Services == nil {
			rec.Services = boundNames{}
		}
		// Only a realm below the root gets the default limits: see newRealm.
		if x.parent == nil {
			rec.MemoryMax = runner.MemoryLimit(rec.MemoryMax)
			if rec.ProcessesMax == 0 {
				rec.ProcessesMax = defaultProcesses
			}
		}
	default:
		rec.Services = maps.Clone(x.rec.Services)
		if rec.Services == nil {
			rec.Services = boundNames{}
		}
		maps.Copy(rec.Services, in.Bind)
		rec.Attrs = merged(x.rec.Attrs, in.Attrs)
		rec.Volumes = slices.Clone(x.rec.Volumes)
		for _, v := range vols {
			if i := slices.IndexFunc(rec.Volumes, func(o volume) bool { return o.Name == v.Name }); i >= 0 {
				rec.Volumes[i] = v
			} else {
				rec.Volumes = append(rec.Volumes, v)
			}
		}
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
	err := rec.Services.checkCount(ownedCount(rec.Own, starting))
	if err == nil {
		err = checkEnv(rec.Env)
	}
	if err == nil {
		err = checkWorkdir(rec.Workdir)
	}
	if err == nil {
		err = rec.Services.check()
	}
	if err == nil {
		err = rec.Services.checkVolumeService()
	}
	if err == nil {
		err = runner.CheckProcessesMax(rec.ProcessesMax)
	}
	if err == nil {
		// The call's own values: a record from before the bounds that a Bind
		// leaves alone keeps its limits.
		// This runs before the Runner's check, which names a greater value.
		err = checkGreatest(in.MemoryMax, in.CPUMax)
	}
	if err == nil {
		err = runner.CheckCPUMax(rec.CPUMax)
	}
	if err != nil {
		return change{}, err
	}
	for _, v := range rec.Volumes {
		if slices.Contains(x.rec.Owned, v.Name) {
			return change{}, service.Errorf(service.AlreadyExists, "the realm owns a volume %s already", v.Name)
		}
	}
	source := heldOf(x.parent)
	// The maker may have lost an attribute since bind checked those of the call.
	if !lendsAttrs(source, rec.Attrs) {
		return change{}, errAttrNotHeld
	}
	var owned []string
	var sourceID string
	if x.parent != nil {
		owned, sourceID = x.parent.rec.Owned, x.parent.id
	}
	bound, err := realmHeldNames(x.id, rec, served, source)
	if err != nil {
		return change{}, service.Errorf(service.Internal, "a name of the realm cannot be resolved")
	}
	volumes, err := resolveVolumesIn(source, sourceID, owned, rec.Volumes)
	if err != nil {
		return change{}, err
	}
	above, words := l.wordSource(x.parent), heldWords{in.Images, in.Networks, in.Devices}
	if x.parent == nil {
		if words, err = above.lend(words); err != nil {
			return change{}, err
		}
	}
	if !in.Exact {
		words = heldWords{merged(x.rec.Images, words.images), merged(x.rec.Networks, words.networks), merged(x.rec.Devices, words.devices)}
	}
	rec.Images, rec.Networks, rec.Devices = words.images, words.networks, words.devices
	w, err := resolveWords(above, x.parent == nil, rec)
	if err != nil {
		return change{}, err
	}
	ch := change{rec: rec, held: map[*child]*held{x: newHeldSet(bound, w, volumes...).withAttrs(rec.Attrs).load()}, added: boundNames{}}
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
	// sources change no realm below.
	ch.adds = addsOnly(x.rec, rec) && w.extends(x.held.load().heldWords)
	if ch.adds {
		ch.same = len(rec.Services) == len(x.rec.Services) && len(rec.Attrs) == len(x.rec.Attrs) && len(rec.Own) == len(x.rec.Own) && equalWords(rec, x.rec)
		return ch, nil
	}
	if err := l.hindered(x, b, func(*child) bool { return true }, "only a change that adds names, attributes, images, networks or devices, or that leads a word to the same source,"); err != nil {
		return change{}, err
	}
	if err := l.followBelow(x, b, &ch); err != nil {
		return change{}, err
	}
	return ch, nil
}

// merged returns a new map of old with each entry of in.
func merged(old, in map[string]string) map[string]string {
	out := make(map[string]string, len(old)+len(in))
	maps.Copy(out, old)
	maps.Copy(out, in)
	return out
}

// addsOnly reports whether next differs from old in added names and attributes
// and in words of images, networks and devices alone: it holds each name of old, with the same
// source, and the rest is the same. The words compare by the source of the host
// that each leads to: see heldWords.extends. The volumes compare in any order.
func addsOnly(old, next record) bool {
	return subsetOf(old.Services, next.Services) && subsetOf(old.Attrs, next.Attrs) && subsetOf(old.Own, next.Own) &&
		len(old.Volumes) == len(next.Volumes) && !slices.ContainsFunc(old.Volumes, func(v volume) bool { return !slices.Contains(next.Volumes, v) }) &&
		maps.Equal(old.Env, next.Env) && old.Workdir == next.Workdir &&
		old.MemoryMax == next.MemoryMax && old.ProcessesMax == next.ProcessesMax && old.CPUMax == next.CPUMax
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
// or is starting and has not ended, and of each that a restore held. A task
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

// heldBelow reports whether a realm directly below x holds the name of x,
// whether the realm is served or a restore held it. The caller holds l.mu.
func (l *Linker) heldBelow(x *child, name string) bool {
	if slices.Contains(x.heldHolds, name) {
		return true
	}
	for _, d := range l.allLocked() {
		if d.isRealm() && d.parent == x && !d.closing && slices.Contains(slices.Collect(maps.Values(d.rec.Services)), name) {
			return true
		}
	}
	return false
}

// keptOwn returns the inward names of x that an exact Bind keeps: a name whose
// path leads to a name that its last realm serves, is starting to serve or
// holds inward, a name
// with the empty target that a daemon or a task of x serves or is starting to serve, and
// a name that a realm directly below x holds.
// The caller holds l.mu.
func (l *Linker) keptOwn(x *child) map[string]string {
	var kept map[string]string
	for name, target := range x.rec.Own {
		realms, _, _ := splitTarget(target)
		keep := l.heldBelow(x, name)
		if target == "" {
			keep = keep || slices.Contains(l.servedWith(x, true), name)
		}
		if target != "" {
			below, found := l.walkLocked(x, realms)
			keep = keep || found == len(realms) && l.offers(below, target, true)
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
// nil x, while a daemon that is not stopped, or a task that runs or starts, is in
// a realm at or below x that in takes, or nil. The refusal names one of them: the
// daemon with the least id, or the first of liveTasksLocked. b is the base of the
// caller, and taken says which change does not wait. The caller holds l.mu.
func (l *Linker) hindered(x, b *child, in func(realm *child) bool, taken string) error {
	if d := l.daemonBelow(x, in); d != nil {
		return service.Errorf(service.InvalidArgument, "the daemon %s runs in the realm %s: %s is taken while a daemon is not stopped; stop it with daemon stop", d.part, d.inRealm().nameFrom(b), taken)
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
// not stopped and whose realm in takes, the one with the least id, or nil. The
// caller holds l.mu.
func (l *Linker) daemonBelow(x *child, in func(realm *child) bool) *child {
	var found *child
	for _, d := range l.allLocked() {
		if d.isDaemon() && !d.closing && !d.rec.Stopped && x.realmPath().Contains(d.path) && in(d.parent) && (found == nil || d.id < found.id) {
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
// nowhere, or an attribute that the realm above it does not hold, refuses the
// change. The caller holds l.mu.
func (l *Linker) followBelow(x, b *child, ch *change) error {
	for _, d := range l.realmsBelow(x) {
		source, ok := ch.held[d.parent]
		if !ok {
			continue
		}
		bound, err := realmHeldNames(d.id, d.rec, l.servedIn(d), source)
		if err == nil && !lendsAttrs(source, d.rec.Attrs) {
			err = errAttrNotHeld
		}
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
		ch.held[d] = newHeldSet(bound, w, volumes...).withAttrs(d.rec.Attrs).load()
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
