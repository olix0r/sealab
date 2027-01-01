package cli

import "slices"

// realm apply --replace removes a stated daemon that differs from the text, or
// that blocks the Bind of its realm, and makes it again. A daemon that is
// stopped is left alone. A daemon comes back by the definition that Show gave
// right before its removal when the Bind or the NewDaemon of the text is
// refused.

// takeDown follows a refused Bind in of the realm name, which has the stated
// daemons. When no other work blocks the Bind, it removes each stated daemon
// there whose task starts or runs, and each that waits and differs from the
// text, makes the same Bind again and makes the daemons again. A daemon that
// waits and agrees blocks nothing, and it keeps its ended tasks. It returns what
// changeRealm returns.
func (a *applier) takeDown(d difference, name string, daemons map[string]daemonMembers, in bindBody, refused *apiError) (ok, took bool, err error) {
	var out realmOut
	if ok, err := a.call(d, realmService, "Show", map[string]string{"realm": name}, &out); !ok {
		return false, false, err
	}
	old := slices.DeleteFunc(slices.Clone(out.Daemons), func(x daemonOut) bool {
		m, stated := daemons[x.Name]
		return !stated || x.State == "stopped" || !x.busy() && len(daemonDifferences(m, x.members())) == 0
	})
	blockers := work("", &out, old)
	for _, r := range out.Realms {
		var below realmOut
		if ok, err := a.call(d, realmService, "Show", map[string]string{"realm": r.Name}, &below); !ok {
			return false, false, err
		}
		blockers = append(blockers, work(" of realm "+r.Name, &below, nil)...)
	}
	unmakeable := slices.ContainsFunc(old, func(x daemonOut) bool { return a.unmakeable(x) != "" })
	if len(old) == 0 || len(blockers) > 0 || unmakeable {
		a.refusal(d, refused)
		for _, b := range blockers {
			a.report(d, "%s", b)
		}
		for _, x := range old {
			a.canMake(name, x)
		}
		return false, false, nil
	}
	again := false
	ok, err = a.replaceDaemons(name, old, daemons, func() (bool, error) {
		again = true
		ok, err := a.write(d, realmService, "Bind", in)
		if !ok && err == nil {
			err = a.blockers(d, name)
		}
		return ok, err
	})
	if err == nil && !again {
		// No second Bind gave its own refusal.
		a.refusal(d, refused)
	}
	return ok, true, err
}

// replaceDiffering replaces each stated daemon of the realm that differs from
// the text and is not stopped. live are the daemons that the first read gave.
func (a *applier) replaceDiffering(realm string, text, live map[string]daemonMembers) error {
	differs := func(name string, l daemonMembers) bool {
		t, stated := text[name]
		return stated && len(daemonDifferences(t, l)) > 0
	}
	if !slices.ContainsFunc(sortedNames(live), func(name string) bool { return differs(name, live[name]) }) {
		return nil
	}
	var out realmOut
	if ok, err := a.call(difference{Kind: "realm", Realm: realm}, realmService, "Show", map[string]string{"realm": realm}, &out); !ok {
		return err
	}
	var old []daemonOut
	for _, x := range out.Daemons {
		if x.State != "stopped" && differs(x.Name, x.members()) && a.canMake(realm, x) {
			old = append(old, x)
		}
	}
	_, err := a.replaceDaemons(realm, old, text, nil)
	return err
}

// canMake reports whether NewDaemon can make the daemon x again, and names x
// when it cannot.
func (a *applier) canMake(realm string, x daemonOut) bool {
	why := a.unmakeable(x)
	if why == "" {
		return true
	}
	a.report(difference{Kind: "daemon", Realm: realm, Daemon: x.Name}, "%s, and apply does not remove it", why)
	return false
}

// unmakeable says why NewDaemon cannot make the daemon x again from what Show
// gave, or "" when it can.
func (a *applier) unmakeable(x daemonOut) string {
	if x.Word == "" {
		return "Show gives no word for its image"
	}
	// A caller that cannot say that it is the host is taken for a task.
	if len(x.Secrets) > 0 {
		if host, err := a.c.onHost(); err != nil || !host {
			return "only the host can make it again with its secrets"
		}
	}
	return ""
}

// replaceDaemons removes the daemons old of the realm, makes the call change
// when it is not nil, and then makes each removed daemon again: from the text,
// or by its old definition when the change or the text is refused. It returns
// false when the change was not made.
func (a *applier) replaceDaemons(realm string, old []daemonOut, text map[string]daemonMembers, change func() (bool, error)) (bool, error) {
	thing := func(x daemonOut) difference {
		return difference{Kind: "daemon", Realm: realm, Daemon: x.Name, Status: "replaced"}
	}
	var removed []daemonOut
	ok := true
	for _, x := range old {
		var out struct {
			Done bool `json:"done"`
		}
		taken, err := a.call(thing(x), taskService, "RemoveDaemon", map[string]string{"daemon": x.Name, "realm": realm}, &out)
		if err != nil {
			return false, err
		}
		if taken {
			removed = append(removed, x)
			a.gone = append(a.gone, thing(x).thing())
		}
		// The Bind would be refused while a daemon or its task is there.
		if change != nil && (!taken || !out.Done) {
			if taken {
				a.report(thing(x), "the stop has not landed, so apply makes no Bind of the realm")
			}
			ok = false
			break
		}
	}
	if ok && change != nil {
		var err error
		if ok, err = change(); err != nil {
			return false, err
		}
	}
	for _, x := range removed {
		d := thing(x)
		made, back := false, false
		var err error
		if ok {
			if made, err = a.newDaemon(d, text[x.Name]); err != nil {
				return false, err
			}
		}
		if !made {
			if back, err = a.newDaemon(d, x.members()); err != nil {
				return false, err
			}
		}
		switch {
		case made:
			a.done = append(a.done, d)
		case back:
			a.report(d, "came back by its old definition")
		default:
			a.report(d, "is removed and not made again; the next apply makes it when the Linker takes its definition in the text")
			continue
		}
		a.gone = slices.DeleteFunc(a.gone, func(gone string) bool { return gone == d.thing() })
	}
	return ok, nil
}
