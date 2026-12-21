package linker

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"sealab/internal/runner"
	"sealab/internal/service"
)

// change is what a Bind makes of a realm: its new record, and the held set of
// the realm and of each realm below it.
type change struct {
	rec record
	// held is the new held set of the realm and of each realm below it.
	held map[*child]*held
	// adds says that the change only adds names, images, networks and devices that the realm
	// does not hold. Any other change waits for the tasks: see taskBelow.
	adds bool
	// same says that the change is no change: the call adds nothing that
	// the realm does not hold.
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
	if len(in.Bind) == 0 && len(in.Images) == 0 && len(in.Networks) == 0 && len(in.Devices) == 0 && len(in.Volumes) == 0 && len(in.Env) == 0 && in.Workdir == "" &&
		in.MemoryMax == 0 && in.ProcessesMax == 0 && in.CPUMax == 0 && !in.Exact {
		return realmOutput{}, service.Errorf(service.InvalidArgument, "bind gives no name, image, network, device, volume, variable, working directory or limit, and no exact")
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
	for _, s := range in.Bind {
		if !l.holds(x.parent, s) {
			return realmOutput{}, errNotHeld
		}
	}
	if err := in.Bind.check(); err != nil {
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
// names of in.Bind: each NAME=REALM/NAME2, where REALM is a realm directly below
// and a daemon of it serves NAME2 now. With exact, the inward names that the
// call does not give go; see planOwn. It takes no other member. The check of
// each source and the write of the record happen under one lock, so a removal of
// the realm below or of its daemon comes before the check or after the write.
func (l *Linker) bindOwn(caller *child, in bindInput) error {
	x, ok := base(caller)
	if !ok {
		return service.Errorf(service.NotFound, "the caller holds no %s, and has no realm to bind", RealmService)
	}
	for _, m := range []struct {
		name string
		set  bool
	}{
		{"images", len(in.Images) > 0}, {"networks", len(in.Networks) > 0}, {"devices", len(in.Devices) > 0}, {"volumes", len(in.Volumes) > 0}, {"env", len(in.Env) > 0},
		{"workdir", in.Workdir != ""}, {"memory_max", in.MemoryMax > 0}, {"processes_max", in.ProcessesMax > 0},
		{"cpu_max", in.CPUMax > 0},
	} {
		if m.set {
			return service.Errorf(service.InvalidArgument, "a Bind with no realm takes only bind and exact, and the call gives %s", m.name)
		}
	}
	if len(in.Bind) == 0 && !in.Exact {
		return service.Errorf(service.InvalidArgument, "bind gives no name")
	}
	if err := in.Bind.checkCount(0); err != nil {
		return err
	}
	for name, to := range in.Bind {
		if _, ok := splitTarget(to); !ok || to == "" {
			return service.Errorf(service.InvalidArgument, "bind gives %s=%s, and a Bind with no realm takes NAME=REALM/NAME2", name, to)
		}
		if !validService(name) || reservedName(name) {
			return service.Errorf(service.InvalidArgument, "bind gives %q, which is not a service name for a realm to own", name)
		}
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
	if maps.Equal(own, rec.Own) {
		return nil
	}
	rec.Own = own
	if err := rec.Services.checkCount(ownedCount(own, others)); err != nil {
		return err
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
	if x != nil {
		x.rec.Own, part = own, x.part
	} else {
		l.rootRec.Own = own
		maps.DeleteFunc(l.hidden, func(name string, _ bool) bool { _, ok := own[name]; return !ok })
	}
	h := set.load()
	set.store(bound, h.heldWords, h.volumes...)
	l.log.Info("names bound", slog.String("realm", id), slog.String("name", part), slog.Any("names", in.Bind.logValue()), slog.Bool("exact", in.Exact))
	return nil
}

// planOwn returns the inward names of the realm x, or of the root for a nil x,
// after the Bind in of its own names, or the refusal. rec is the record of x, and
// others are the names that x holds and that its maker did not bind: what its
// daemons serve or are starting to serve, or for the root the names of the host.
//
// With exact, a name that the call gives as x holds it stays, whether or not a
// daemon serves its target now, and an inward name with the empty target stays:
// it stands for a daemon of x, and no Bind gave it. A name that a realm
// directly below holds does not go, as it would lead nowhere. A name of the
// root goes all the same: the realm below holds a name of the host then, which
// may have no service. The caller holds l.mu.
func (l *Linker) planOwn(x *child, rec record, in bindInput, others []string) (map[string]string, error) {
	who := "the realm"
	if x == nil {
		who = "the host"
	}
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
	for _, name := range in.Bind.names() {
		_, bound := rec.Services[name]
		_, inward := own[name]
		// A name of the root can be a name of the host too: see noteHidden.
		_, had := rec.Own[name]
		if bound || inward || !had && slices.Contains(others, name) {
			return nil, service.Errorf(service.AlreadyExists, "%s holds the name %s", who, name)
		}
	}
	for _, name := range in.Bind.names() {
		to := in.Bind[name]
		parts, _ := splitTarget(to)
		var below *child
		for _, d := range l.allLocked() {
			if d.isRealm() && d.parent == x && !d.closing && d.part == parts[0] {
				below = d
			}
		}
		switch {
		case rec.Own[name] == to:
		case below == nil:
			return nil, service.Errorf(service.NotFound, "%s has no realm %s below it", who, parts[0])
		case !slices.Contains(l.servedIn(below), parts[1]):
			return nil, service.Errorf(service.NotFound, "the realm %s holds no served name %s: only a name that a daemon of the realm serves is a source", parts[0], parts[1])
		}
		own[name] = to
	}
	return own, nil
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
	x.rec.Services, x.rec.Own, x.rec.Images, x.rec.Networks, x.rec.Devices, x.rec.Volumes, x.rec.Env, x.rec.Workdir = ch.rec.Services, ch.rec.Own, ch.rec.Images, ch.rec.Networks, ch.rec.Devices, ch.rec.Volumes, ch.rec.Env, ch.rec.Workdir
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
		rec.Services, rec.Images, rec.Networks, rec.Devices, rec.Volumes, rec.Env, rec.Workdir = maps.Clone(in.Bind), maps.Clone(in.Images), maps.Clone(in.Networks), maps.Clone(in.Devices), vols, maps.Clone(in.Env), in.Workdir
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
		rec.Images = merged(x.rec.Images, in.Images)
		rec.Networks = merged(x.rec.Networks, in.Networks)
		rec.Devices = merged(x.rec.Devices, in.Devices)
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
		if d := l.daemonIn(x); d != nil {
			err = checkDaemonDepth(x.path.Depth(), rec.Services.spawns(), d.part)
		} else {
			err = checkRealmDepth(x.path.Depth(), rec.Services.spawns())
		}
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
	w, err := resolveWordsIn(source, rec)
	if err != nil {
		return change{}, err
	}
	ch := change{rec: rec, held: map[*child]*held{x: newHeldSet(bound, w, volumes...).load()}, added: boundNames{}}
	for name, to := range rec.Services {
		if _, ok := x.rec.Services[name]; !ok {
			ch.added[name] = to
		}
	}
	ch.limits = rec.MemoryMax != x.rec.MemoryMax || rec.ProcessesMax != x.rec.ProcessesMax || rec.CPUMax != x.rec.CPUMax
	ch.adds = addsOnly(x.rec, rec)
	if ch.adds {
		ch.same = len(rec.Services) == len(x.rec.Services) && len(rec.Images) == len(x.rec.Images) && len(rec.Networks) == len(x.rec.Networks) && len(rec.Devices) == len(x.rec.Devices)
		return ch, nil
	}
	if d := l.daemonBelow(x); d != nil {
		return change{}, service.Errorf(service.InvalidArgument, "the daemon %s runs in the realm %s: only a change that adds names, images, networks or devices is taken while a daemon is not stopped; stop it with daemon stop", d.part, d.inRealm().nameFrom(b))
	}
	if d := l.taskBelow(x); d != nil {
		var label string
		if d.label != "" {
			label = " (label " + d.label + ")"
		}
		return change{}, service.Errorf(service.InvalidArgument, "the task %s%s runs in the realm %s: only a change that adds names, images, networks or devices is taken while a task runs", d.id, label, d.inRealm().nameFrom(b))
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

// addsOnly reports whether next differs from old in added names and added
// words of images, networks and devices alone: it holds each name and each word
// of old, with the same source, and the rest is the same. The volumes compare
// in any order.
func addsOnly(old, next record) bool {
	return subsetOf(old.Services, next.Services) && subsetOf(old.Own, next.Own) && subsetOf(old.Images, next.Images) && subsetOf(old.Networks, next.Networks) && subsetOf(old.Devices, next.Devices) &&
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

// servedIn returns the names that the daemons of the realm x serve, sorted:
// those of each daemon that is in l.realms, and those of each daemon that a
// restore held. A daemon that is starting serves nothing yet: a start that
// fails must leave no name in a held set, so each held set reads this. The
// caller holds l.mu.
func (l *Linker) servedIn(x *child) []string {
	return l.servedWith(x, false)
}

// servedWith is servedIn, and with starting it counts each daemon of x that is
// starting too. A refusal, a count, and the choice of a name to keep read that:
// a Bind must not give a second holder a name that a daemon in its start
// serves, and an exact Bind must not drop a name that the start gives back. The
// caller holds l.mu.
func (l *Linker) servedWith(x *child, starting bool) []string {
	daemons := []record{{IsDaemon: true, Serve: x.heldServe}}
	for _, d := range l.realms {
		if d.isDaemon() && d.parent == x && !d.closing {
			daemons = append(daemons, d.rec)
		}
	}
	if starting {
		for d := range l.launching {
			if d.isDaemon() && d.parent == x && !d.closing {
				daemons = append(daemons, d.rec)
			}
		}
	}
	return serveNames(daemons)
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
// target a daemon of the realm below serves or is starting to serve, a name
// with the empty target that a daemon of x serves or is starting to serve, and
// a name that a realm directly below x holds.
// The caller holds l.mu.
func (l *Linker) keptOwn(x *child) map[string]string {
	var kept map[string]string
	for name, target := range x.rec.Own {
		parts, _ := splitTarget(target)
		keep := l.heldBelow(x, name)
		if target == "" {
			keep = keep || slices.Contains(l.servedWith(x, true), name)
		}
		for _, d := range l.allLocked() {
			keep = keep || target != "" && d.isRealm() && d.parent == x && !d.closing && d.part == parts[0] && slices.Contains(l.servedWith(d, true), parts[1])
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

// taskBelow returns a task that runs or starts in the realm x or a realm below
// it, or nil: the first of liveTasksLocked. The caller holds l.mu.
func (l *Linker) taskBelow(x *child) *child {
	if tasks := l.liveTasksLocked(x); len(tasks) > 0 {
		return tasks[0]
	}
	return nil
}

// daemonIn returns a daemon of the realm x that is not closing, or nil. Its
// tasks are one level deeper than the tasks of x. The caller holds l.mu.
func (l *Linker) daemonIn(x *child) *child {
	for _, d := range l.allLocked() {
		if d.isDaemon() && d.parent == x && !d.closing {
			return d
		}
	}
	return nil
}

// daemonBelow returns a daemon in the realm x or in a realm below it that is
// not stopped, the one with the least id, or nil. The caller holds l.mu.
func (l *Linker) daemonBelow(x *child) *child {
	var found *child
	for _, d := range l.allLocked() {
		if d.isDaemon() && !d.closing && !d.rec.Stopped && x.path.Contains(d.path) && (found == nil || d.id < found.id) {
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
// nowhere refuses the change. The caller holds l.mu.
func (l *Linker) followBelow(x, b *child, ch *change) error {
	var below []*child
	for _, d := range l.allLocked() {
		if d.isRealm() && d != x && !d.closing && x.path.Contains(d.path) {
			below = append(below, d)
		}
	}
	slices.SortFunc(below, func(a, b *child) int {
		if da, db := a.path.Depth(), b.path.Depth(); da != db {
			return da - db
		}
		return strings.Compare(a.id, b.id)
	})
	for _, d := range below {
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
			w, err = resolveWordsIn(source, d.rec)
		}
		if err != nil {
			var e *service.Error
			text := err.Error()
			if errors.As(err, &e) {
				text = e.Message
			}
			return service.Errorf(service.InvalidArgument, "the realm %s below would lose what it holds through the realm above: %s", d.nameFrom(b), text)
		}
		ch.held[d] = newHeldSet(bound, w, volumes...).load()
	}
	return nil
}
