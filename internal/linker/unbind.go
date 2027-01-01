package linker

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/service"
)

// unbindInput names what a removal takes: each is a key alone, with no source.
type unbindInput struct {
	Bind     []string `json:"bind,omitempty" jsonschema:"The left sides of the binds to take away, as Show gives them, such as [\"/search\"]: a bind of the realm's maker or an inward name. Without realm, the inward names of the caller's realm or of the root alone."`
	Images   []string `json:"images,omitempty" jsonschema:"The words of the images to take away."`
	Networks []string `json:"networks,omitempty" jsonschema:"The words of the networks to take away."`
	Devices  []string `json:"devices,omitempty" jsonschema:"The words of the devices to take away."`
	Tethers  []string `json:"tethers,omitempty" jsonschema:"The tethers to take away, each by the left side of its bind, or without realm on the host by its path. A tether goes whole."`
}

// unboundOutput says what a removal does that the record does not show.
type unboundOutput struct {
	Daemons   []unboundDaemon `json:"daemons,omitempty" jsonschema:"Each daemon whose start names no network and whose next task has fewer tethers, or a tether with another text. Absent when there is none."`
	Uncovered []unboundPath   `json:"uncovered,omitempty" jsonschema:"Each path that a longer bind took and that a shorter bind gives now. Absent when there is none."`
}

type unboundDaemon struct {
	Daemon string `json:"daemon" jsonschema:"The daemon's name."`
	Realm  string `json:"realm" jsonschema:"The realm that it is in, as the caller writes it."`
}

type unboundPath struct {
	Name string `json:"name" jsonschema:"The path of the bind that went."`
	To   string `json:"to" jsonschema:"Where the path leads now."`
}

// taken holds the keys of an unbindInput, each once, in the form of a record.
type taken struct {
	binds                              []string
	images, networks, devices, tethers []string
}

// keys returns each key of in once, sorted, or the refusal of a key that is
// none. A bind key that holds no name is read as its path: see
// boundNames.read.
func (in unbindInput) keys(holds func(name string) bool) (taken, error) {
	once := func(list []string) []string {
		list = slices.Clone(list)
		slices.Sort(list)
		return slices.Compact(list)
	}
	out := taken{images: once(in.Images), networks: once(in.Networks), devices: once(in.Devices), tethers: once(in.Tethers)}
	for _, left := range in.Bind {
		if write, ok := paths.NameForm(left, false); ok {
			return taken{}, service.Errorf(service.InvalidArgument, "%v", errNameForm(left, write))
		}
		key := keyOf(left)
		if path := todayKey(key); path != key && !holds(key) {
			key = path
		}
		if !validKey(key) {
			return taken{}, errNoPath(left)
		}
		out.binds = append(out.binds, key)
	}
	out.binds = once(out.binds)
	for _, k := range []struct {
		kind  wordKind
		words []string
	}{{imageKind, out.images}, {networkKind, out.networks}, {deviceKind, out.devices}} {
		for _, word := range k.words {
			if err := k.kind.checkWord(word); err != nil {
				return taken{}, err
			}
		}
	}
	for _, path := range out.tethers {
		if err := checkTetherPath(path); err != nil {
			return taken{}, err
		}
	}
	if len(out.binds)+len(out.images)+len(out.networks)+len(out.devices)+len(out.tethers) == 0 {
		return taken{}, service.Errorf(service.InvalidArgument, "unbind names nothing")
	}
	return out, nil
}

// words returns, for each kind of word, the keys that the call takes away, the
// words of a realm's record, and the words that a task or a daemon names.
func (t taken) words() []takenKind {
	return []takenKind{
		{imageKind, t.images, func(r record) map[string]string { return r.Images }, func(r record) []string { return []string{r.Word} }},
		{networkKind, t.networks, func(r record) map[string]string { return r.Networks }, func(r record) []string { return []string{r.Network} }},
		{deviceKind, t.devices, func(r record) map[string]string { return r.Devices }, func(r record) []string { return r.DeviceWords }},
	}
}

type takenKind struct {
	kind  wordKind
	words []string
	of    func(record) map[string]string
	named func(record) []string
}

// without returns m with no key of keys.
func without[M ~map[string]string](m M, keys []string) M {
	out := maps.Clone(m)
	for _, k := range keys {
		delete(out, k)
	}
	return out
}

// lackKeys adds to lack one phrase for each key of keys that m does not hold.
// hint, when it is not nil, returns what the phrase says in parentheses of a
// shorter bind, or "".
func lackKeys[M ~map[string]string](lack []string, what string, m M, keys []string, hint func(key string) string) []string {
	for _, k := range keys {
		if _, ok := m[k]; ok {
			continue
		}
		s := what + " " + k
		if what == "bind" {
			s = what + " /" + k
		}
		if hint != nil {
			if said := hint(k); said != "" {
				s += " (" + said + ")"
			}
		}
		lack = append(lack, s)
	}
	return lack
}

// bindAbove is the hint of lackKeys for a bind: it names the bind of names that
// is above key. maker holds the binds that a call cannot name, those of the
// realm's maker in a call with no realm.
func bindAbove(names map[string]string, maker boundNames) func(key string) string {
	return func(key string) string {
		left, ok := prefixOf(names, key)
		if !ok {
			return ""
		}
		if _, ok := maker[left]; ok {
			return fmt.Sprintf("the bind /%s of the realm's maker is above it: unbind with the realm's name takes away all that /%s gives", left, left)
		}
		return fmt.Sprintf("the bind /%s is above it: unbind /%s takes away all that /%s gives", left, left, left)
	}
}

// tetherAbove returns the left side of the shorter bind of binds that gives a
// tether of held at path or below it. A tether that a longer bind gives there
// is not of the shorter one.
func tetherAbove(binds, held map[string]string, path string) (string, bool) {
	left, ok := prefixOf(binds, path)
	return left, ok && slices.ContainsFunc(slices.Collect(maps.Keys(held)), func(p string) bool {
		by, _ := bindOf(binds, p)
		return by == left && under(p, path)
	})
}

// tetherGiver is the hint of lackKeys for a tether: it names the bind of
// tetherAbove.
func tetherGiver(binds, held map[string]string) func(path string) string {
	return func(path string) string {
		left, ok := tetherAbove(binds, held, path)
		if !ok {
			return ""
		}
		return fmt.Sprintf("the bind %s gives it: unbind %s takes it away", left, left)
	}
}

// errServed refuses a key of bind that a daemon or a task of the realm serves.
func errServed(key string) error {
	return service.Errorf(service.InvalidArgument, "a daemon or a task of the realm serves /%s: it goes with them, and unbind takes no name that is served", key)
}

// prefixOf returns the longest left side of binds above key, but for key
// itself.
func prefixOf(binds map[string]string, key string) (string, bool) {
	best, found := "", false
	for left := range binds {
		if left != key && under(key, left) && len(left) > len(best) {
			best, found = left, true
		}
	}
	return best, found
}

func errMissing(who string, lack []string) error {
	return service.Errorf(service.NotFound, "%s holds no %s", who, strings.Join(lack, ", no "))
}

// unbind takes away what in.Unbind names from the realm in.Realm, or with no
// realm from the caller's own realm, or the root for the host. It takes all
// that the call names or nothing. It asks the Runner nothing.
func (l *Linker) unbind(ctx context.Context, caller *child, callerRealm *Realm, in bindInput) (realmOutput, error) {
	if len(in.Bind) > 0 || len(in.Images) > 0 || len(in.Networks) > 0 || len(in.Devices) > 0 || len(in.Tethers) > 0 || len(in.Volumes) > 0 || len(in.Env) > 0 || in.Workdir != "" || in.MemoryMax > 0 || in.ProcessesMax > 0 || in.CPUMax > 0 || in.LiveMax > 0 || in.Sandbox != nil || in.Exact {
		return realmOutput{}, service.Errorf(service.InvalidArgument, "unbind stands alone in its call: give it with realm and no other member")
	}
	if in.Realm == "" {
		note, err := l.unbindOwn(caller, *in.Unbind)
		if err != nil {
			return realmOutput{}, err
		}
		out, err := l.showOwn(ctx, caller, callerRealm, true)
		out.Unbound = note
		return out, err
	}
	x, err := l.realmNamed(caller, in.Realm)
	if err != nil {
		return realmOutput{}, err
	}
	b, _ := base(caller)
	l.mu.Lock()
	if x.closing {
		l.mu.Unlock()
		return realmOutput{}, noRealm(in.Realm)
	}
	note, err := l.unbindRealm(x, b, *in.Unbind)
	l.mu.Unlock()
	if err != nil {
		return realmOutput{}, err
	}
	out, err := l.describeMade(ctx, caller, callerRealm, x)
	out.Unbound = note
	return out, err
}

// unbindRealm takes what in names from the realm x. The caller holds l.mu. b
// is the base of the caller.
func (l *Linker) unbindRealm(x, b *child, in unbindInput) (*unboundOutput, error) {
	t, err := in.keys(func(name string) bool { _, ok := x.rec.Services[name]; return ok })
	if err != nil {
		return nil, err
	}
	// b is the realm of the caller, and nil for the host, which passes the
	// lock.
	if err := l.checkLockLocked(b, x); err != nil {
		return nil, err
	}
	served := l.servedWith(x, true)
	names := maps.Collect(maps.All(x.rec.Services))
	maps.Copy(names, x.rec.Own)
	for _, key := range t.binds {
		if _, ok := names[key]; !ok && slices.Contains(served, key) {
			return nil, errServed(key)
		}
	}
	lack := lackKeys(nil, "bind", names, t.binds, bindAbove(names, nil))
	for _, k := range t.words() {
		lack = lackKeys(lack, k.kind.one, k.of(x.rec), k.words, nil)
	}
	lack = lackKeys(lack, "tether", x.rec.Tethers, t.tethers, tetherGiver(x.rec.Tethers, x.held.load().tethers))
	if len(lack) > 0 {
		return nil, errMissing("the realm "+x.nameFrom(b), lack)
	}

	rec := x.rec
	rec.Services, rec.Own = without(x.rec.Services, t.binds), without(x.rec.Own, t.binds)
	if rec.Services == nil {
		rec.Services = boundNames{}
	}
	rec.Images, rec.Networks, rec.Devices = without(x.rec.Images, t.images), without(x.rec.Networks, t.networks), without(x.rec.Devices, t.devices)
	rec.Tethers = without(x.rec.Tethers, t.tethers)

	source := heldOf(x.parent)
	bound, err := realmHeldNames(x.id, rec, l.servedIn(x), source)
	if err != nil {
		return nil, service.Errorf(service.Internal, "a name of the realm cannot be resolved")
	}
	had := x.held.load()
	if len(x.held.reached(VolumePath)) == 0 || len(x.held.reached(RealmPath)) > 0 {
		if err := l.checkVolumeService(bound, x.id, x.held.up); err != nil {
			return nil, err
		}
	}
	w, err := resolveWords(l.wordSource(x.parent), x.parent == nil, rec)
	if err != nil {
		return nil, err
	}
	if err := l.checkHoldersLocked(x, b, t, had.bound, bound, had.tethers, w.tethers); err != nil {
		return nil, err
	}
	if err := l.checkHeldRealmsLocked(x, b, t, nil, had.tethers, w.tethers, nil, nil); err != nil {
		return nil, err
	}
	// A realm that is held is not among those above, and keeps its binds.
	if to, ok := l.lostBelow(x, had.bound, bound); ok {
		return nil, service.Errorf(service.InvalidArgument, "a realm below holds the name %s, which would lead nowhere", to)
	}
	for _, key := range t.binds {
		to, ok := x.rec.Own[key]
		if !ok {
			continue
		}
		switch {
		case to == "" && slices.Contains(served, key):
			return nil, service.Errorf(service.InvalidArgument, "the inward name /%s stands for a daemon or a task of the realm that serves it: remove the daemon or stop the task first", key)
		case to != "" && l.offers(x, to, true):
			return nil, service.Errorf(service.InvalidArgument, "the inward name /%s still serves: its path ./%s leads to a served name or to a realm, and unbind takes it when nothing is there", key, to)
		}
	}
	if err := l.checkBelowLocked(x.id, x.held.up, bound, had.bound); err != nil {
		return nil, err
	}
	ch := change{rec: rec, held: map[*child]*held{x: newHeldSet(bound, w, had.volumes...).load()}}
	if err := l.followBelow(x, b, &ch); err != nil {
		return nil, err
	}
	if _, err := l.checkSetsBelowLocked(x, b, ch.held[x].bound); err != nil {
		return nil, err
	}
	note, err := l.checkUsersLocked(x, b, t, had.bound, w.tethers)
	if err != nil {
		return nil, err
	}
	note.uncover(t, rec.Services, rec.Own, rec.Tethers, w.tethers)
	if err := l.checkLockedChangeLocked(b, ch.held); err != nil {
		return nil, err
	}
	if err := l.commitBind(x, ch); err != nil {
		return nil, err
	}
	l.log.Info("unbound", slog.String("realm", x.id), slog.String("name", x.part), slog.Any("unbind", in))
	return note.orNil(), nil
}

// unbindOwn takes what in names from the caller's own realm, or from the root
// for the host, as an exact Bind with no realm does: no task of the realm or of
// the host waits for an inward name, and no name of the root waits for a realm
// below.
func (l *Linker) unbindOwn(caller *child, in unbindInput) (*unboundOutput, error) {
	x, ok := base(caller)
	if !ok {
		return nil, service.Errorf(service.NotFound, "no path of the caller leads to /%s of the root, and the caller has no realm to bind", RealmPath)
	}
	if x != nil && (len(in.Images) > 0 || len(in.Networks) > 0 || len(in.Devices) > 0 || len(in.Tethers) > 0) {
		return nil, service.Errorf(service.InvalidArgument, "a removal with no realm takes only bind in a realm: images, networks, devices and tethers go from a realm that is named, or on the host from the root")
	}
	if x == nil {
		l.imagesMu.Lock()
		defer l.imagesMu.Unlock()
		defer l.keepImages(l.cascadeCtx)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case l.closed:
		return nil, errStopping
	case x != nil && x.closing:
		return nil, errClosed
	}
	if x != nil {
		if err := l.checkLockLocked(caller, x); err != nil {
			return nil, err
		}
	}
	id, rec, set, who := RootRealm, l.rootRec, l.root.held, "the root"
	var source *held
	var served []string
	var err error
	if x != nil {
		id, rec, set, source, who = x.id, x.rec, x.held, heldOf(x.parent), "the realm"
		served = l.servedIn(x)
	} else if rec, err = l.heldRoot(rec); err != nil {
		return nil, err
	}
	// A record can hold a name of before apart from its path: see
	// readServices.
	t, err := in.keys(func(name string) bool {
		_, bound := rec.Services[name]
		_, own := rec.Own[name]
		return bound || own
	})
	if err != nil {
		return nil, err
	}
	if x == nil {
		for _, key := range t.binds {
			if _, ok := l.rootBinds[key]; ok {
				return nil, service.Errorf(service.InvalidArgument, "the root holds /%s for the system, and no call takes it away", key)
			}
		}
	} else {
		starting := l.servedWith(x, true)
		for _, key := range t.binds {
			if _, ok := rec.Services[key]; ok {
				return nil, service.Errorf(service.InvalidArgument, "the realm's maker bound /%s: unbind with the realm's name takes it away", key)
			}
			if _, ok := rec.Own[key]; !ok && slices.Contains(starting, key) {
				return nil, errServed(key)
			}
		}
	}
	old := set.load()
	names := maps.Collect(maps.All(rec.Services))
	maps.Copy(names, rec.Own)
	lack := lackKeys(nil, "bind", rec.Own, t.binds, bindAbove(names, rec.Services))
	for _, k := range t.words() {
		lack = lackKeys(lack, k.kind.one, k.of(rec), k.words, nil)
	}
	lack = lackKeys(lack, "tether", rec.Tethers, t.tethers, nil)
	if len(lack) > 0 {
		return nil, errMissing(who, lack)
	}
	// As with exact, an inward name of a realm with the empty target stays.
	for _, key := range t.binds {
		if x != nil && rec.Own[key] == "" {
			return nil, service.Errorf(service.InvalidArgument, "the inward name /%s has the empty target: a call with no realm keeps it, as exact does", key)
		}
	}
	rec.Own = without(rec.Own, t.binds)

	var w heldWords
	var below map[*child]*held
	var before map[string]string
	if x == nil {
		// From the record, as planRoot does: a root whose record is held holds
		// no tether, and a held realm can take one of the record.
		before = rec.Tethers
		w = heldWords{without(rec.Images, t.images), without(rec.Networks, t.networks), without(rec.Devices, t.devices), without(rec.Tethers, t.tethers)}
		rec.Images, rec.Networks, rec.Devices, rec.Tethers = w.images, w.networks, w.devices, w.tethers
		rec.Checked = keptChecks(rec.Checked, w.images, nil)
		if l.rootHeld {
			if err := stillHeld(rec); err != nil {
				return nil, err
			}
		}
	}
	bound, err := realmHeldNames(id, rec, served, source)
	if err != nil {
		return nil, service.Errorf(service.Internal, "a name of the realm cannot be resolved")
	}
	var up *heldSet
	if x != nil {
		up = set.up
	} else {
		l.bindSystem(bound)
	}
	note := &unboundOutput{}
	if x == nil {
		if err := l.checkHoldersLocked(nil, nil, t, nil, nil, before, w.tethers); err != nil {
			return nil, err
		}
		if err := l.checkHeldRealmsLocked(nil, nil, t, nil, before, w.tethers, nil, nil); err != nil {
			return nil, err
		}
		below = map[*child]*held{nil: {heldWords: w}}
		if err := l.resolveBelow(nil, nil, below); err != nil {
			return nil, err
		}
		delete(below, nil)
	}
	if err := l.checkBelowLocked(id, up, bound, old.bound); err != nil {
		return nil, err
	}
	if x != nil {
		if err := l.checkHoldersLocked(x, x, t, old.bound, bound, nil, nil); err != nil {
			return nil, err
		}
		// A realm that is held is not served, so the message names the path alone.
		if to, ok := l.lostBelow(x, old.bound, bound); ok {
			return nil, service.Errorf(service.InvalidArgument, "a realm below holds the name %s, which would lead nowhere", to)
		}
	}
	if _, err := l.checkSetsBelowLocked(x, x, bound); err != nil {
		return nil, err
	}
	if x == nil {
		// The names of the root go all the same: see planOwn.
		if note, err = l.checkUsersLocked(nil, nil, taken{images: t.images, networks: t.networks, devices: t.devices, tethers: t.tethers}, nil, w.tethers); err != nil {
			return nil, err
		}
	}
	note.uncover(t, nil, rec.Own, nil, nil)
	if x != nil {
		next := map[*child]*held{x: newHeldSet(bound, old.heldWords, old.volumes...).load()}
		if err := l.checkLockedChangeLocked(caller, next); err != nil {
			return nil, err
		}
	}
	if err := l.commitOwn(x, rec, bound, below); err != nil {
		return nil, err
	}
	l.log.Info("unbound", slog.String("realm", id), slog.Any("unbind", in))
	return note.orNil(), nil
}

// givesTether reports whether the bind left=source of binds gives a path of
// above.
func givesTether(above, binds map[string]string, left string) bool {
	source := binds[left]
	for path := range above {
		if !under(path, source) {
			continue
		}
		if by, _ := bindOf(binds, left+strings.TrimPrefix(path, source)); by == left {
			return true
		}
	}
	return false
}

// checkHoldersLocked refuses a removal from x, or from the root for a nil x,
// that leaves a realm directly below with something that leads nowhere. It
// names each such realm, each with what to unbind there. had and bound are the
// binds of x before and after, and before and after its tethers. b is the base
// of the caller. The caller holds l.mu.
func (l *Linker) checkHoldersLocked(x, b *child, t taken, had, bound map[string]paths.Bind, before, after map[string]string) error {
	var holders []string
	for _, d := range l.realmsBelow(x) {
		if d.parent != x {
			continue
		}
		var holds []string
		for _, name := range d.rec.Services.names() {
			if to := d.rec.Services[name]; !isLocal(to) && holdsGiven(had, to) && !holdsGiven(bound, to) {
				holds = append(holds, "--bind /"+name)
			}
		}
		holds = append(holds, takes(x, d.rec, t, before, after)...)
		if len(holds) > 0 {
			holders = append(holders, d.nameFrom(b)+" "+strings.Join(holds, " "))
		}
	}
	if len(holders) == 0 {
		return nil
	}
	slices.Sort(holders)
	return service.Errorf(service.InvalidArgument, "a realm below would lose what it holds through the realm above. Run sealab realm unbind first for each of these: %s", strings.Join(holders, "; "))
}

// takes returns what the record r of a realm directly below x, or below the
// root for a nil x, takes of the words of t and of the tethers that before
// gives and after does not, each as the flag and the word of the realm.
func takes(x *child, r record, t taken, before, after map[string]string) []string {
	var holds []string
	for _, k := range t.words() {
		for _, word := range slices.Sorted(maps.Keys(k.of(r))) {
			from := k.of(r)[word]
			if x == nil {
				var lent bool
				if from, lent = strings.CutPrefix(from, rootToken); !lent {
					continue
				}
			}
			if slices.Contains(k.words, from) {
				holds = append(holds, "--"+k.kind.one+" "+word)
			}
		}
	}
	if len(t.tethers) > 0 {
		for _, left := range slices.Sorted(maps.Keys(r.Tethers)) {
			if givesTether(before, r.Tethers, left) && !givesTether(after, r.Tethers, left) {
				holds = append(holds, "--tether "+left)
			}
		}
	}
	return holds
}

// heldRealmsLocked returns the records of the held realms directly below
// owner, or below the root for a nil owner. The caller holds l.mu.
func (l *Linker) heldRealmsLocked(owner *child) []record {
	var out []record
	for _, r := range l.heldRealms {
		if r.Parent == owner.name() {
			out = append(out, r)
		}
	}
	return out
}

// heldName writes the held realm of r, directly below owner, as the base b
// writes it. A record whose name is no name gives the realm's id.
func heldName(owner, b *child, r record) string {
	name := r.Name
	if !validNamePart(name) {
		name = r.ID
	}
	if above := owner.nameFrom(b); above != "" {
		name = above + "/" + name
	}
	return name
}

// checkHeldRealmsLocked refuses a change of x, or of the root for a nil x,
// that takes away a word of t, a volume of volumes, a tether or a bind that a
// held realm directly below takes: the realm would not restore after it. It refuses too one that takes away a word of t that a held
// daemon or task at or below x names, or a tether that such a task started
// with and that its realm gives before the call with the same text. before and
// after are the tethers of x. had and next are the held sets
// of x before and after, for the binds. They are nil for an unbind, which reads
// the binds of held realms in lostBelow, and for the root, whose names go all
// the same.
// The caller holds l.mu.
func (l *Linker) checkHeldRealmsLocked(x, b *child, t taken, volumes []string, before, after map[string]string, had, next *held) error {
	var holders []string
	for _, r := range l.heldRealmsLocked(x) {
		holds := takes(x, r, t, before, after)
		for _, v := range r.Volumes {
			if source, _, _ := splitSource(v.Source); slices.Contains(volumes, source) {
				holds = append(holds, "--mount "+v.Name)
			}
		}
		if had != nil {
			holds = append(holds, takesNames(r, had, next)...)
		}
		if len(holds) > 0 {
			holders = append(holders, heldName(x, b, r)+" "+strings.Join(holds, " "))
		}
	}
	for _, s := range l.heldServers {
		// A realm that went since takes its daemons and tasks with it.
		if l.realms[s.realm.id] != s.realm || s.realm.closing {
			continue
		}
		var holds []string
		for _, word := range namedWords(&child{parent: s.realm, rec: s.rec}, x, t) {
			holds = append(holds, "--"+word)
		}
		// lostTether reads the records from the task's realm up to x. The
		// record of a daemon holds no tether.
		if len(t.tethers) > 0 && x.realmPath().Contains(s.realm.path) {
			// A change of a text does not wait for a held task, so only a path
			// that the realm gives before the call with the task's text counts.
			// A realm whose tethers do not resolve gives none.
			given, _ := tethersThrough(s.realm, x, before)
			have := maps.Clone(s.rec.Tethers)
			maps.DeleteFunc(have, func(path, text string) bool {
				now, ok := given[path]
				return !ok || now != text
			})
			if path, lost := lostTether(s.realm, x, have, after); lost {
				holds = append(holds, "--tether "+path)
			}
		}
		if len(holds) > 0 {
			holders = append(holders, heldServerName(s, b)+" "+strings.Join(holds, " "))
		}
	}
	if len(holders) == 0 {
		return nil
	}
	slices.Sort(holders)
	return service.Errorf(service.InvalidArgument, "a held realm, daemon or task below would lose what it holds through the realm above, and no unbind reaches it: %s", strings.Join(holders, "; "))
}

// heldServerName writes the held daemon or task of s as the base b writes its
// realm. A daemon whose name is no name is written by its id.
func heldServerName(s heldServer, b *child) string {
	in := " in the realm " + s.realm.nameFrom(b)
	if s.rec.IsDaemon {
		name := s.rec.Name
		if !validNamePart(name) {
			name = s.rec.ID
		}
		return "the daemon " + name + in
	}
	var label string
	if s.rec.Label != nil && *s.rec.Label != "" {
		label = " (label " + *s.rec.Label + ")"
	}
	return "the task " + s.rec.ID + label + in
}

// takesNames returns what the record r of a realm directly below takes of the
// binds that had holds and next does not, each as the flag and the name of the
// realm.
func takesNames(r record, had, next *held) []string {
	var holds []string
	for _, name := range r.Services.names() {
		to := r.Services[name]
		// As boundNames.read reads a right side.
		if _, ok := had.bound[to]; !ok {
			to = todayKey(to)
		}
		if !isLocal(to) && holdsGiven(had.bound, to) && !holdsGiven(next.bound, to) {
			holds = append(holds, "--bind /"+name)
		}
	}
	return holds
}

// lostTo returns what a change of the words old to next takes away.
func lostTo(old, next heldWords) taken {
	gone := func(old, next map[string]string) []string {
		var out []string
		for _, key := range slices.Sorted(maps.Keys(old)) {
			if _, ok := next[key]; !ok {
				out = append(out, key)
			}
		}
		return out
	}
	return taken{images: gone(old.images, next.images), networks: gone(old.networks, next.networks), devices: gone(old.devices, next.devices), tethers: gone(old.tethers, next.tethers)}
}

// wordThrough returns the word of x, or of the root for a nil x, through which
// the word of the realm r leads, or "".
func wordThrough(r, x *child, word string, of func(record) map[string]string) string {
	for p := r; p != x; p = p.parent {
		if p == nil {
			return ""
		}
		word = of(p.rec)[word]
	}
	if x == nil {
		// A source with no rootToken is one of the host's, and no word of the
		// root.
		lent, ok := strings.CutPrefix(word, rootToken)
		if !ok {
			return ""
		}
		return lent
	}
	return word
}

// namedWords returns each word that the call takes away from x and that the
// task or daemon d names, as "network inet".
func namedWords(d, x *child, t taken) []string {
	var out []string
	for _, k := range t.words() {
		for _, word := range k.named(d.rec) {
			if through := wordThrough(d.inRealm(), x, word, k.of); word != "" && slices.Contains(k.words, through) {
				out = append(out, k.kind.one+" "+through)
			}
		}
	}
	return out
}

// lostTether returns the first path of have that the realm r does not hold
// with the same text once the tethers of x, or of the root for a nil x, are
// next.
func lostTether(r, x *child, have, next map[string]string) (string, bool) {
	if len(have) == 0 {
		return "", false
	}
	after, err := tethersThrough(r, x, next)
	for _, path := range slices.Sorted(maps.Keys(have)) {
		if text, ok := after[path]; err != nil || !ok || text != have[path] {
			return path, true
		}
	}
	return "", false
}

// checkUsersLocked refuses a removal while something uses what it takes: a
// daemon in any state or a task that names a word, a task that has a tether,
// and for a bind of x what runs where the path is reached, as reachingLocked
// finds it. had holds the binds of x before the call, and next are its
// tethers after it. A start that has not read its tethers has each of its
// realm's. It returns the daemons whose next task has other tethers. The caller holds
// l.mu.
func (l *Linker) checkUsersLocked(x, b *child, t taken, had map[string]paths.Bind, next map[string]string) (*unboundOutput, error) {
	in := func(d *child) string {
		var label string
		if d.label != "" {
			label = " (label " + d.label + ")"
		}
		if d.isDaemon() {
			return "the daemon " + d.part + " in the realm " + d.inRealm().nameFrom(b)
		}
		return "the task " + d.id + label + " in the realm " + d.inRealm().nameFrom(b)
	}
	var daemons []*child
	for _, d := range l.allLocked() {
		if d.isDaemon() && !d.closing && x.realmPath().Contains(d.path) {
			daemons = append(daemons, d)
		}
	}
	slices.SortFunc(daemons, func(a, b *child) int { return strings.Compare(a.id, b.id) })
	for _, d := range append(l.liveTasksLocked(x), daemons...) {
		if words := namedWords(d, x, t); len(words) > 0 {
			fix := "stop it"
			if d.isDaemon() {
				fix = "remove it with daemon remove"
			}
			return nil, service.Errorf(service.InvalidArgument, "%s names the %s: unbind takes a word only when no task or daemon names it; %s", in(d), words[0], fix)
		}
	}
	note := &unboundOutput{}
	if len(t.tethers) > 0 {
		for _, d := range l.liveTasksLocked(x) {
			have := d.rec.Tethers
			if d.rec.Network == "" && have == nil && l.launching[d] {
				have = d.inRealm().held.load().tethers
			}
			if path, lost := lostTether(d.inRealm(), x, have, next); lost {
				return nil, service.Errorf(service.InvalidArgument, "%s runs or starts with the tether %s: unbind takes a tether only when no task has it; stop it", in(d), path)
			}
		}
		for _, d := range daemons {
			if _, lost := lostTether(d.parent, x, d.parent.held.load().tethers, next); d.rec.Network == "" && lost {
				note.Daemons = append(note.Daemons, unboundDaemon{Daemon: d.part, Realm: d.parent.nameFrom(b)})
			}
		}
		slices.SortFunc(note.Daemons, func(a, b unboundDaemon) int {
			return strings.Compare(a.Realm+"/"+a.Daemon, b.Realm+"/"+b.Daemon)
		})
	}
	if len(t.binds) > 0 && x != nil {
		if err := l.hindered(x, b, l.reachingLocked(x, had, t.binds), "no removal of a bind that it reaches"); err != nil {
			return nil, err
		}
	}
	return note, nil
}

// uncover adds to note each path of a bind that went that a shorter bind
// gives now: services and own are the binds after the call, and tethers the
// binds of tethers, with held the tethers that they give.
func (note *unboundOutput) uncover(t taken, services boundNames, own, tethers, held map[string]string) {
	names := maps.Collect(maps.All(services))
	for left, to := range own {
		if to != "" {
			names[left] = localPrefix + to
		}
	}
	for _, key := range t.binds {
		if left, ok := prefixOf(names, key); ok {
			note.Uncovered = append(note.Uncovered, unboundPath{Name: "/" + key, To: written(names[left]) + strings.TrimPrefix(key, left)})
		}
	}
	for _, path := range t.tethers {
		if left, ok := tetherAbove(tethers, held, path); ok {
			note.Uncovered = append(note.Uncovered, unboundPath{Name: path, To: tethers[left] + strings.TrimPrefix(path, left)})
		}
	}
}

// orNil returns note, or nil when it says nothing.
func (note *unboundOutput) orNil() *unboundOutput {
	if len(note.Daemons) == 0 && len(note.Uncovered) == 0 {
		return nil
	}
	return note
}
