package cli

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// realm apply FILE writes: it makes the calls that bring the inside of the
// caller's realm to a text, once each, in a fixed order: the missing owned
// volumes, the stated realms, the missing daemons, the inward names, and the
// names of those that stated realms take. It holds no rule on what passes live
// and what a running task blocks: it makes the call, and the Linker says. The
// comparison of the text with the live inside after the calls is the verdict.
//
// No call removes a realm, a daemon, a volume or an inward name with a target,
// or stops, starts or replaces a task or a daemon.

// applier is one apply.
type applier struct {
	c *client
	// done are the changes made so far. The status of each is "made" or
	// "changed".
	done []difference
}

// report writes on standard error what concerns the thing of d.
func (a *applier) report(d difference, format string, args ...any) {
	fmt.Fprintf(a.c.stderr, "sealab: %s: %s\n", d.thing(), oneLine(fmt.Sprintf(format, args...)))
}

// call makes one call about the thing of d. It reports a refusal of the Linker
// and returns false, and the apply goes on. An error is a call with no answer,
// which ends the apply.
func (a *applier) call(d difference, svc, endpoint string, in, out any) (bool, error) {
	_, err := a.c.call(svc, endpoint, in, out)
	var refused *apiError
	switch {
	case errors.As(err, &refused):
		a.report(d, "%s: %s", refused.Code, refused.Message)
		return false, nil
	case err != nil:
		at := "the call for " + d.thing() + " got no answer"
		if endpoint != "Show" {
			at += ", and may have been made"
		}
		return false, a.ended(at, err)
	}
	return true, nil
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
	return failf(code, "apply ended: %s. Made before it: %s. %s", at, made, msg)
}

// lacked returns each thing that the calls of an apply of text need and the
// caller's realm lacks, with its place in the text: a source that the realm
// does not hold and the text does not make, and a service of the system.
func lacked(here *rootInfo, text, live *realmText) []string {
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
	// The text makes its inward names and its volumes.
	names := append(here.names(), sortedNames(text.Bind)...)
	volumes = append(append(volumes, here.Realm.Owned...), text.Volumes...)

	var out []string
	for i, v := range text.Volumes {
		if !slices.Contains(live.Volumes, v) && !here.holds(volumeService) {
			out = append(out, fmt.Sprintf("%s: %s, to make the volume %s", at1("volumes", i), volumeService, v))
		}
	}
	for _, realm := range sortedNames(text.Realms) {
		r, place := text.Realms[realm], below("realms", realm)
		for _, k := range []struct {
			member, one string
			sources     map[string]string
			held        map[string]bool
		}{
			{"bind", "name", r.Bind, set(names)},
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
		held := set(volumes)
		for i, v := range r.Volumes {
			source, _, _ := strings.Cut(v, ":")
			if source, _, _ = strings.Cut(source, "/"); !held[source] {
				out = append(out, fmt.Sprintf("%s: the volume %s", at1(below(place, "volumes"), i), source))
			}
		}
		for _, name := range sortedNames(r.Daemons) {
			if _, ok := live.Realms[realm].Daemons[name]; !ok && !here.holds(taskService) {
				out = append(out, fmt.Sprintf("%s: %s, to make the daemon", below(below(place, "daemons"), name), taskService))
			}
		}
	}
	return out
}

// lendable returns the members of a stated realm that apply can give it now. A
// bound source that the caller does not hold yet is an inward name that a later
// call makes: the realm keeps what it has under that name, which live gives.
func lendable(m members, held []string, live map[string]string) members {
	bind := map[string]string{}
	for name, source := range m.Bind {
		if !slices.Contains(held, source) {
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
func waits(text map[string]string, held []string, live map[string]string) (string, string, bool) {
	for _, name := range sortedNames(text) {
		if _, ok := live[name]; ok && !slices.Contains(held, text[name]) {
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
// exact only when a member goes. held are the names that the caller holds.
func (a *applier) changeRealm(name string, text, live members, held []string) (bool, error) {
	want := lendable(text, held, live.Bind)
	found := memberDifferences(want, live)
	if len(found) == 0 {
		return true, nil
	}
	d := difference{Kind: "realm", Realm: name, Status: "changed"}
	in := bindBody{Realm: name, members: want}
	if goes(found) {
		// The read right before the call: an exact Bind drops what it does
		// not give.
		var now realmOut
		if ok, err := a.call(d, realmService, "Show", map[string]string{"realm": name}, &now); !ok {
			return false, err
		}
		live = stated(&now).members
		want = lendable(text, held, live.Bind)
		in.members = want
		if found = memberDifferences(want, live); len(found) == 0 {
			return true, nil
		}
		if in.Exact = goes(found); in.Exact {
			// An exact Bind keeps each inward name that it gives as the realm
			// holds it. A name with the empty target has no path to give.
			in.Bind = map[string]string{}
			for _, s := range now.Services {
				if s.Given == "" && strings.Contains(s.Source, "/") && !strings.HasPrefix(s.Source, "/") {
					in.Bind[s.Name] = s.Source
				}
			}
			maps.Copy(in.Bind, want.Bind)
		}
	}
	ok, err := a.write(d, realmService, "Bind", in)
	if !ok && err == nil {
		err = a.blockers(d, name)
	}
	return ok, err
}

// blockers names each daemon that is not stopped and each task that runs in the
// realm name, after a change of it that was refused: the Linker names one.
func (a *applier) blockers(d difference, name string) error {
	var out realmOut
	if ok, err := a.call(d, realmService, "Show", map[string]string{"realm": name}, &out); !ok {
		return err
	}
	for _, daemon := range out.Daemons {
		if daemon.State != "stopped" {
			a.report(d, "the daemon %s is not stopped", daemon.Name)
		}
	}
	for _, t := range out.Tasks {
		if t.ended() {
			continue
		}
		label := ""
		if t.Label != "" {
			label = " (label " + t.Label + ")"
		}
		a.report(d, "the task %s%s runs", t.ID, label)
	}
	return nil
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
func (a *applier) writeText(here *rootInfo, text, live *realmText) error {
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
		var ok bool
		var err error
		if exists {
			ok, err = a.changeRealm(name, text.Realms[name].members, l.members, here.names())
		} else {
			ok, err = a.write(difference{Kind: "realm", Realm: name, Status: "made"}, realmService, "New", struct {
				Name string `json:"name"`
				members
			}{name, lendable(text.Realms[name].members, here.names(), nil)})
			absent[name] = !ok
		}
		if err != nil {
			return err
		}
		refused[name] = !ok
	}

	for _, realm := range sortedNames(text.Realms) {
		daemons := text.Realms[realm].Daemons
		changes, source, waiting := waits(text.Realms[realm].Bind, here.names(), live.Realms[realm].Bind)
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
			// A daemon would block the last Bind of this apply.
			if waiting {
				a.report(difference{Kind: "realm", Realm: realm}, "apply makes no new daemon there, because it would block the change of the name %s to the source %s", changes, source)
				break
			}
			if _, err := a.write(difference{Kind: "daemon", Realm: realm, Daemon: name, Status: "made"}, taskService, "NewDaemon", struct {
				Name  string `json:"name"`
				Realm string `json:"realm"`
				daemonMembers
			}{name, realm, daemons[name]}); err != nil {
				return err
			}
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
	for _, realm := range sortedNames(text.Realms) {
		add := map[string]string{}
		for name, source := range text.Realms[realm].Bind {
			if made[source] {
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

// reportDaemons names on standard error each stated daemon that apply leaves as
// it is: one that differs, one that is stopped, and one that waits after a
// failed run. daemons holds what Show gave.
func (a *applier) reportDaemons(text, live *realmText, daemons map[string]map[string]daemonOut) {
	for _, realm := range sortedNames(text.Realms) {
		for _, name := range sortedNames(text.Realms[realm].Daemons) {
			l, ok := live.Realms[realm].Daemons[name]
			if !ok {
				continue
			}
			d := difference{Kind: "daemon", Realm: realm, Daemon: name}
			if len(daemonDifferences(text.Realms[realm].Daemons[name], l)) > 0 {
				a.report(d, "differs from the text, and apply does not change a daemon; remove it first: sealab daemon remove %s --realm %s", name, realm)
			}
			switch now := daemons[realm][name]; {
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
func (c *client) applyText(text *realmText) error {
	here, err := c.here()
	if err != nil {
		return err
	}
	live, _, _, err := c.liveInside()
	if err != nil {
		return err
	}
	if missing := lacked(here, text, live); len(missing) > 0 {
		return failf("not_found", "apply changed nothing, because the realm lacks what the text needs: %s", strings.Join(missing, "; "))
	}
	a := &applier{c: c, done: []difference{}}
	if err := a.writeText(here, text, live); err != nil {
		return err
	}
	after, daemons, _, err := c.liveInside()
	if err != nil {
		return a.ended("the realm cannot be read again", err)
	}
	a.reportDaemons(text, after, daemons)
	return c.printDifferences(a.done, differences(text, after))
}
