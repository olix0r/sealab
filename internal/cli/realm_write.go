package cli

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/service"
)

// realm apply FILE writes: it makes the calls that bring the inside of the
// caller's realm to a text, in a fixed order: the missing owned volumes, the
// stated realms, the missing daemons, the inward names, and the names of those
// that stated realms take. It holds no rule on what passes live and what a
// running task blocks: it makes the call, and the Linker says. Only after a
// refusal does --replace read what work runs. The comparison of the text with
// the live inside after the calls is the verdict.
//
// No call removes a realm, a volume or an inward name with a target, or stops
// or starts a task or a daemon by itself. Without --replace no call removes or
// replaces a daemon: realm_replace.go.

// applier is one apply.
type applier struct {
	c *client
	// replace says that apply removes a stated daemon that differs or blocks,
	// and makes it again.
	replace bool
	// done are the changes made so far. The status of each is "made",
	// "changed" or "replaced".
	done []difference
	// gone are the daemons that apply removed and has not made again.
	gone []string
}

// report writes on standard error what concerns the thing of d.
func (a *applier) report(d difference, format string, args ...any) {
	fmt.Fprintf(a.c.stderr, "sealab: %s: %s\n", d.thing(), oneLine(fmt.Sprintf(format, args...)))
}

// refusal reports the refusal of a call about the thing of d.
func (a *applier) refusal(d difference, refused *apiError) {
	a.report(d, "%s: %s", refused.Code, refused.Message)
}

// call makes one call about the thing of d. It reports a refusal of the Linker
// and returns false, and the apply goes on. An error is a call with no answer,
// which ends the apply.
func (a *applier) call(d difference, svc, endpoint string, in, out any) (bool, error) {
	refused, err := a.try(d, svc, endpoint, in, out)
	if refused != nil {
		a.refusal(d, refused)
	}
	return refused == nil && err == nil, err
}

// try is call, but it returns the refusal and does not report it.
func (a *applier) try(d difference, svc, endpoint string, in, out any) (*apiError, error) {
	_, err := a.c.call(svc, endpoint, in, out)
	var refused *apiError
	switch {
	case errors.As(err, &refused):
		return refused, nil
	case err != nil:
		at := "the call for " + d.thing() + " got no answer"
		if endpoint != "Show" {
			at += ", and may have been made"
		}
		return nil, a.ended(at, err)
	}
	return nil, nil
}

// write is call for a call that writes, and notes the change d that it made.
func (a *applier) write(d difference, svc, endpoint string, in any) (bool, error) {
	ok, err := a.call(d, svc, endpoint, in, nil)
	if ok {
		a.done = append(a.done, d)
	}
	return ok, err
}

// ended is the error of an apply that stops at err.
func (a *applier) ended(at string, err error) error {
	code, msg := "unavailable", err.Error()
	var ce *cliError
	if errors.As(err, &ce) {
		code, msg = ce.code, ce.msg
	}
	things := make([]string, len(a.done))
	for i, d := range a.done {
		things[i] = d.thing()
	}
	made := "nothing"
	if len(things) > 0 {
		made = strings.Join(things, ", ")
	}
	if len(a.gone) > 0 {
		made += ". Removed and not made again: " + strings.Join(a.gone, ", ") + "; the next apply makes each that is missing when the Linker takes its definition in the text"
	}
	return failf(code, "apply ended: %s. Made before it: %s. %s", at, made, msg)
}

// lacked returns each thing that the calls of an apply of text need and the
// caller's realm lacks, with its place in the text: a source that the realm
// does not hold and the text does not make, and a service of the system. With
// replace, apply may replace a stated daemon that is not stopped, when it
// differs or its realm needs a Bind. daemons holds what Show gave.
func (c *client) lacked(held reach, here *rootInfo, text, live *realmText, daemons map[string]map[string]daemonOut, replace bool) []string {
	set := func(list []string) map[string]bool {
		out := map[string]bool{}
		for _, name := range list {
			out[name] = true
		}
		return out
	}
	var images, networks, devices, volumes []string
	for _, i := range here.Images {
		images = append(images, i.Image)
	}
	for _, n := range here.Networks {
		networks = append(networks, n.Network)
	}
	for _, d := range here.Devices {
		devices = append(devices, d.Device)
	}
	for _, v := range here.Volumes {
		volumes = append(volumes, v.Name)
	}
	// The text makes its inward names and its volumes. The Linker says what
	// is below an inward name that the text makes.
	made := sortedNames(text.Bind)
	names := append(slices.Clone(held), made...)
	volumes = append(append(volumes, here.Realm.Owned...), text.Volumes...)

	var out []string
	for i, v := range text.Volumes {
		if !slices.Contains(live.Volumes, v) && !c.holds(here, volumeService) {
			out = append(out, fmt.Sprintf("%s: %s, to make the volume %s", at1("volumes", i), find.Path(volumeService), v))
		}
	}
	for _, realm := range sortedNames(text.Realms) {
		r, place := text.Realms[realm], below("realms", realm)
		// A local path is for the Linker to find.
		for _, name := range sortedNames(r.Bind) {
			if source := r.Bind[name]; !isLocal(source) && !names.holds(source) {
				out = append(out, fmt.Sprintf("%s: the name %s", below(below(place, "bind"), name), source))
			}
		}
		for _, k := range []struct {
			member, one string
			sources     map[string]string
			held        map[string]bool
		}{
			{"images", "image", r.Images, set(images)},
			{"networks", "network", r.Networks, set(networks)},
			{"devices", "device", r.Devices, set(devices)},
		} {
			for _, name := range sortedNames(k.sources) {
				if source := k.sources[name]; !k.held[source] {
					out = append(out, fmt.Sprintf("%s: the %s %s", below(below(place, k.member), name), k.one, source))
				}
			}
		}
		// A source of a tether is held at or above a path of a tether of the
		// caller, and not below one: see the Linker's resolveTethers.
		for _, name := range sortedNames(r.Tethers) {
			source := r.Tethers[name]
			if !slices.ContainsFunc(here.Tethers, func(i tetherOut) bool { return i.Name == source || strings.HasPrefix(i.Name, source+"/") }) {
				out = append(out, fmt.Sprintf("%s: the tether %s", below(below(place, "tethers"), name), source))
			}
		}
		for _, key := range sortedNames(r.Attrs) {
			// The root has no text, so here is a realm.
			if value := r.Attrs[key]; here.Realm.Attrs[key] != value {
				out = append(out, fmt.Sprintf("%s: the attribute %s=%s", below(below(place, "attrs"), key), key, value))
			}
		}
		volumeSet := set(volumes)
		for i, v := range r.Volumes {
			source, _, _ := strings.Cut(v, ":")
			if source, _, _ = strings.Cut(source, "/"); !volumeSet[source] {
				out = append(out, fmt.Sprintf("%s: the volume %s", at1(below(place, "volumes"), i), source))
			}
		}
		if c.holds(here, taskService) {
			continue
		}
		now, exists := live.Realms[realm]
		bind := exists && len(memberDifferences(lendable(r.members, held, now.Bind), now.members)) > 0
		for _, name := range sortedNames(r.Daemons) {
			l, ok := now.Daemons[name]
			var to string
			switch {
			case !ok:
				to = "make"
			case replace && daemons[realm][name].State != "stopped" && (bind || len(daemonDifferences(r.Daemons[name], l)) > 0):
				to = "replace"
			default:
				continue
			}
			out = append(out, fmt.Sprintf("%s: %s, to %s the daemon", below(below(place, "daemons"), name), find.Path(taskService), to))
		}
	}
	return out
}

// lendable returns the members of a stated realm that apply can give it now. A
// bound source that the caller does not hold yet is an inward name that a later
// call makes: the realm keeps what it has under that name, which live gives.
func lendable(m members, held reach, live map[string]string) members {
	bind := map[string]string{}
	for name, source := range m.Bind {
		if !isLocal(source) && !held.holds(source) {
			var ok bool
			if source, ok = live[name]; !ok {
				continue
			}
		}
		bind[name] = source
	}
	m.Bind = bind
	return m
}

// waits returns the first name of a stated realm that keeps another source
// until the last call changes it, with the source of the text: the caller does
// not hold that source yet, and it holds each source that the realm has.
func waits(text map[string]string, held reach, live map[string]string) (string, string, bool) {
	for _, name := range sortedNames(text) {
		if _, ok := live[name]; ok && !isLocal(text[name]) && !held.holds(text[name]) {
			return name, text[name], true
		}
	}
	return "", "", false
}

// memberDifferences returns the differences of the members of a stated realm,
// and of no daemon.
func memberDifferences(t, l members) []difference {
	return realmDifferences(statedRealm{members: t}, statedRealm{members: l})
}

// goes reports whether the realm has a member that the text omits.
func goes(found []difference) bool {
	return slices.ContainsFunc(found, func(d difference) bool { return d.Status == statusUnstated })
}

type bindBody struct {
	Realm string `json:"realm,omitempty"`
	members
	Exact bool `json:"exact,omitempty"`
}

// changeRealm brings the members of the realm name, which has live, to what
// of text is lendable, and returns false when the Linker refuses. It sends
// exact only when a member goes. held is what the caller can lend.
// With replace it can take the daemons of the realm down for the Bind, and
// took then says that it did.
func (a *applier) changeRealm(name string, r statedRealm, live members, held reach) (ok, took bool, err error) {
	text := r.members
	want := lendable(text, held, live.Bind)
	found := memberDifferences(want, live)
	if len(found) == 0 {
		return true, false, nil
	}
	d := difference{Kind: "realm", Realm: name, Status: "changed"}
	in := bindBody{Realm: name, members: want}
	if goes(found) {
		// The read right before the call: an exact Bind drops what it does
		// not give.
		var now realmOut
		if ok, err := a.call(d, realmService, "Show", map[string]string{"realm": name}, &now); !ok {
			return false, false, err
		}
		live = stated(&now).members
		want = lendable(text, held, live.Bind)
		in.members = want
		if found = memberDifferences(want, live); len(found) == 0 {
			return true, false, nil
		}
		if in.Exact = goes(found); in.Exact {
			// An exact Bind keeps each inward name that it gives as the realm
			// holds it. A name with the empty target has no path to give.
			in.Bind = map[string]string{}
			for _, s := range now.Services {
				if s.Given == "" && isLocal(s.Source) {
					in.Bind[s.Name] = s.Source
				}
			}
			maps.Copy(in.Bind, want.Bind)
		}
	}
	// A Bind reads a local path from the realm that it changes, and the path
	// of a text is the maker's. Only a path that the realm holds from its
	// maker stays the maker's.
	for _, path := range sortedNames(want.Bind) {
		if to := want.Bind[path]; isLocal(to) && !isLocal(live.Bind[path]) {
			a.report(d, "apply gives %s=%s only to a realm that it makes: a Bind reads a local path from the realm that it changes; remove the realm, and apply the text again", path, to)
			return false, false, nil
		}
	}
	refused, err := a.try(d, realmService, "Bind", in, nil)
	switch {
	case err != nil:
		return false, false, err
	case refused == nil:
		a.done = append(a.done, d)
		return true, false, nil
	// Running work is refused as invalid_argument, and so are other faults,
	// such as a wrong limit: the code alone does not tell them apart.
	case a.replace && refused.Code == "invalid_argument":
		return a.takeDown(d, name, r.Daemons, in, refused)
	}
	a.refusal(d, refused)
	return false, false, a.blockers(d, name)
}

// blockers names each daemon whose task starts or runs and each task that runs
// in the realm name, after a change of it that was refused: the Linker names one.
func (a *applier) blockers(d difference, name string) error {
	var out realmOut
	if ok, err := a.call(d, realmService, "Show", map[string]string{"realm": name}, &out); !ok {
		return err
	}
	for _, b := range work("", &out, nil) {
		a.report(d, "%s", b)
	}
	return nil
}

// work names each daemon of out whose task starts or runs and each task of out
// that runs. It passes over the daemons of ends and what they started. where follows
// each name, for another realm than that of the line.
func work(where string, out *realmOut, ends []daemonOut) []string {
	var named []string
	ending := func(name string) bool {
		return slices.ContainsFunc(ends, func(e daemonOut) bool { return e.Name == name })
	}
	for _, daemon := range out.Daemons {
		if daemon.busy() && !ending(daemon.Name) {
			named = append(named, fmt.Sprintf("the daemon %s%s is not stopped", daemon.Name, where))
		}
	}
	// A task comes before the tasks that it ran, which end with it.
	with := map[string]bool{}
	for _, t := range out.Tasks {
		if ending(t.Daemon) || with[t.Below] {
			with[t.ID] = true
			continue
		}
		if t.ended() {
			continue
		}
		label := ""
		if t.Label != "" {
			label = " (label " + t.Label + ")"
		}
		named = append(named, fmt.Sprintf("the task %s%s%s runs", t.ID, label, where))
	}
	return named
}

// changeOwn gives the inward name of the caller's realm the path to, and
// reports whether it made a name that the realm did not have.
func (a *applier) changeOwn(name, to string, held bool) (bool, error) {
	d := difference{Kind: "inward", Name: name, Status: "made"}
	in := bindBody{members: members{Bind: map[string]string{name: to}}}
	if held {
		// Only an exact Bind gives a name another path, and it drops each name
		// that it does not give: read right before the call.
		var now realmOut
		if ok, err := a.call(d, realmService, "Show", struct{}{}, &now); !ok {
			return false, err
		}
		inward, _ := inwardNames(&now)
		if path, still := inward[name]; still {
			if path == to {
				return false, nil
			}
			inward[name] = to
			d.Status, in.Bind, in.Exact = "changed", inward, true
		}
	}
	ok, err := a.write(d, realmService, "Bind", in)
	return ok && d.Status == "made", err
}

// writeText makes the calls of an apply of text to the live inside. The
// caller's realm holds what lacked asks for.
func (a *applier) writeText(held reach, text, live *realmText) error {
	for _, name := range text.Volumes {
		if slices.Contains(live.Volumes, name) {
			continue
		}
		if _, err := a.write(difference{Kind: "volume", Name: name, Status: "made"}, volumeService, "New", map[string]string{"name": name}); err != nil {
			return err
		}
	}

	// refused are the realms whose New or Bind the Linker refused, and absent
	// those of them that are not there.
	refused, absent := map[string]bool{}, map[string]bool{}
	for _, name := range sortedNames(text.Realms) {
		l, exists := live.Realms[name]
		var ok, took bool
		var err error
		if exists {
			ok, took, err = a.changeRealm(name, text.Realms[name], l.members, held)
		} else {
			ok, err = a.write(difference{Kind: "realm", Realm: name, Status: "made"}, realmService, "New", struct {
				Name string `json:"name"`
				members
			}{name, lendable(text.Realms[name].members, held, nil)})
			absent[name] = !ok
		}
		if err != nil {
			return err
		}
		refused[name] = !ok
		if a.replace && exists && ok && !took {
			if err := a.replaceDiffering(name, text.Realms[name].Daemons, l.Daemons); err != nil {
				return err
			}
		}
	}

	for _, realm := range sortedNames(text.Realms) {
		daemons := text.Realms[realm].Daemons
		changes, source, waiting := waits(text.Realms[realm].Bind, held, live.Realms[realm].Bind)
		left := false
		for _, name := range sortedNames(daemons) {
			if _, ok := live.Realms[realm].Daemons[name]; ok {
				continue
			}
			if absent[realm] {
				a.report(difference{Kind: "realm", Realm: realm}, "apply makes no daemon there, because the realm was not made")
				break
			}
			// A daemon would block the next apply of the change.
			if refused[realm] {
				a.report(difference{Kind: "realm", Realm: realm}, "apply makes no new daemon there, because the change of the realm was refused")
				break
			}
			// A daemon with no schedule would block the last Bind of this
			// apply. With replace, the next apply takes it down for that Bind,
			// and the source may need it.
			if waiting && !a.replace && daemons[name].Cron == "" {
				left = true
				continue
			}
			d := difference{Kind: "daemon", Realm: realm, Daemon: name, Status: "made"}
			made, err := a.newDaemon(d, daemons[name])
			if err != nil {
				return err
			}
			if made {
				a.done = append(a.done, d)
			}
		}
		if left {
			a.report(difference{Kind: "realm", Realm: realm}, "apply makes no new daemon there, because it would block the change of the name %s to the source %s", changes, source)
		}
	}

	// Each new inward name has its own call: one path that leads nowhere
	// refuses a whole Bind.
	made := map[string]bool{}
	for _, name := range sortedNames(text.Bind) {
		to := text.Bind[name]
		old, held := live.Bind[name]
		if held && old == to {
			continue
		}
		ok, err := a.changeOwn(name, to, held)
		if err != nil {
			return err
		}
		made[name] = ok
	}

	// A realm gets the names that the calls above made. This adds names, which
	// passes while tasks run.
	var madeNames []string
	for name, ok := range made {
		if ok {
			madeNames = append(madeNames, name)
		}
	}
	// The Linker says what is below a name that the calls made.
	now := reach(madeNames)
	for _, realm := range sortedNames(text.Realms) {
		add := map[string]string{}
		for name, source := range text.Realms[realm].Bind {
			if !isLocal(source) && now.holds(source) {
				add[name] = source
			}
		}
		if len(add) == 0 || absent[realm] {
			continue
		}
		d := difference{Kind: "realm", Realm: realm}
		ok, err := a.call(d, realmService, "Bind", bindBody{Realm: realm, members: members{Bind: add}}, nil)
		if err != nil {
			return err
		}
		if !ok {
			if err := a.blockers(d, realm); err != nil {
				return err
			}
			continue
		}
		for _, name := range sortedNames(add) {
			status := "made"
			if _, had := live.Realms[realm].Bind[name]; had {
				status = "changed"
			}
			a.done = append(a.done, difference{Kind: "bind", Realm: realm, Name: name, Status: status})
		}
	}
	return nil
}

// newDaemon makes the daemon of d with the members m.
func (a *applier) newDaemon(d difference, m daemonMembers) (bool, error) {
	return a.call(d, taskService, "NewDaemon", struct {
		Name  string `json:"name"`
		Realm string `json:"realm"`
		daemonMembers
	}{d.Daemon, d.Realm, m}, nil)
}

// reportDaemons names on standard error each stated daemon that apply leaves as
// it is: without replace one that differs, and then one that is stopped, and
// one that waits after a failed run. daemons holds what Show gave.
func (a *applier) reportDaemons(text, live *realmText, daemons map[string]map[string]daemonOut) {
	for _, realm := range sortedNames(text.Realms) {
		for _, name := range sortedNames(text.Realms[realm].Daemons) {
			l, ok := live.Realms[realm].Daemons[name]
			if !ok {
				continue
			}
			d := difference{Kind: "daemon", Realm: realm, Daemon: name}
			now := daemons[realm][name]
			if !a.replace && len(daemonDifferences(text.Realms[realm].Daemons[name], l)) > 0 {
				// --replace leaves a stopped daemon as it is.
				if now.State == "stopped" {
					a.report(d, "differs from the text, and apply does not change a daemon")
				} else {
					a.report(d, "differs from the text, and apply without --replace does not change a daemon; \"sealab realm apply --replace\" replaces it")
				}
			}
			switch {
			case now.State == "stopped":
				a.report(d, "is stopped; apply neither starts nor replaces it")
			case now.State == "waiting" && now.LastState == "failed":
				a.report(d, "waits after a failed run")
			}
		}
	}
}

// applyText brings the inside of the caller's realm to text, and prints the
// changes and then each difference that is left.
func (c *client) applyText(file string, text *realmText, replace bool) error {
	// This comes before lacked, to which an attribute that the Linker does not
	// know is one that the realm does not hold.
	for _, realm := range sortedNames(text.Realms) {
		var refused *service.Error
		if errors.As(linker.CheckAttrs(text.Realms[realm].Attrs), &refused) {
			return failf(refused.Code, "apply changed nothing: %s: %s", below("realms", realm), refused.Message)
		}
	}
	here, err := c.here()
	if err != nil {
		return err
	}
	live, daemons, _, names, err := c.liveInside()
	if err != nil {
		return err
	}
	if err := text.settle(live, names); err != nil {
		return failf("invalid_argument", "%s: %v", textName(file), err)
	}
	var sources []string
	for _, r := range text.Realms {
		sources = slices.AppendSeq(sources, maps.Values(r.Bind))
	}
	held, err := c.reachOf(here, sources)
	if err != nil {
		return err
	}
	if missing := c.lacked(held, here, text, live, daemons, replace); len(missing) > 0 {
		return failf("not_found", "apply changed nothing, because the realm lacks what the text needs: %s", strings.Join(missing, "; "))
	}
	a := &applier{c: c, replace: replace, done: []difference{}}
	if err := a.writeText(held, text, live); err != nil {
		return err
	}
	after, daemons, _, names, err := c.liveInside()
	if err != nil {
		return a.ended("the realm cannot be read again", err)
	}
	if err := text.settle(after, names); err != nil {
		return a.ended("the text cannot be compared", failf("invalid_argument", "%s: %v", textName(file), err))
	}
	a.reportDaemons(text, after, daemons)
	return c.printDifferences(a.done, differences(text, after))
}
