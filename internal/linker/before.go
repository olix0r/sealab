package linker

// This file holds the names from before: five names that an earlier Linker read
// as paths of the system. A record from before can hold one, and the start
// writes such a record in paths. A record that this Linker writes says so
// (record.Paths), and each name in it is a name like any other: do not read one
// as a path anywhere else.

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"tangled.org/olix0r.net/sealab/internal/host"
)

// namesBefore holds each name from before with the key of its path.
var namesBefore = []struct{ name, key string }{
	{"sealab.realm", RealmPath},
	{"sealab.task", TaskPath},
	{"sealab.volume", VolumePath},
	{host.TelemetryWriteName, TelemetryWritePath},
	{host.TelemetryReadName, TelemetryReadPath},
}

// pathBefore returns the key of the path of key when key is a name from before,
// and key itself otherwise.
func pathBefore(key string) string {
	for _, n := range namesBefore {
		if n.name == key {
			return n.key
		}
	}
	return key
}

// holdsBefore reports whether a side of a bind of r, or an inward name, is a
// name from before.
func (r record) holdsBefore() bool {
	is := func(key string) bool { return pathBefore(key) != key }
	for left, to := range r.Services {
		if is(left) || is(to) {
			return true
		}
	}
	return slices.ContainsFunc(slices.Collect(maps.Keys(r.Own)), is)
}

// servicesInPaths returns the binds of the record of a realm from before with
// each name from before read as its path, where lends reports whether the realm
// above holds a bind of that very name. served holds the names that the realm's
// daemons and tasks serve.
//
// A record from before can hold a name from before beside its path, a path
// below it or a path above it: the two were apart, and each led to its own
// service. A left side of that kind stays the name, so each leads where it led,
// and a realm below that binds either reaches what it reached. Do not read both
// as the path: the realm would lose one of the two, or its record would not
// restore. A name and its path with one right side are one bind, of the path.
func (r record) servicesInPaths(served []string, lends func(name string) bool) boundNames {
	side := func(to string) string {
		if lends(to) {
			return to
		}
		return pathBefore(to)
	}
	b, apart := maps.Clone(r.Services), []string{}
	for _, n := range namesBefore {
		to, ok := b[n.name]
		if !ok {
			continue
		}
		if same, both := b[n.key]; both && side(same) == side(to) {
			delete(b, n.name)
			continue
		}
		lefts := slices.Concat(slices.Collect(maps.Keys(r.Own)), served)
		for left := range b {
			if left != n.name {
				lefts = append(lefts, left)
			}
		}
		if _, meets := meeting(lefts, n.key); meets {
			apart = append(apart, n.name)
		}
	}
	if b == nil {
		return nil
	}
	out := make(boundNames, len(b))
	for left, to := range b {
		if !slices.Contains(apart, left) {
			left = pathBefore(left)
		}
		out[left] = side(to)
	}
	return out
}

// ownInPaths returns o with each name from before read as its path, but where o
// holds that path too.
func (o ownNames) ownInPaths() ownNames {
	out := maps.Clone(o)
	for name, to := range o {
		if path := pathBefore(name); path != name {
			if _, held := o[path]; !held {
				delete(out, name)
				out[path] = to
			}
		}
	}
	return out
}

// rewriteBefore writes in paths each record of recs from before that holds a
// name from before, and puts it in recs. It writes also the record of a realm
// that does not restore. A record is read after that of the realm above it,
// whose binds say whether a right side is a name that the realm above holds.
// The root is restored before it runs.
//
// A write that fails fails the start: a realm must not restore with a name that
// this Linker reads as another service than the Linker before it did.
func (l *Linker) rewriteBefore(recs map[string]record) error {
	below := map[string][]record{}
	for _, id := range slices.Sorted(maps.Keys(recs)) {
		below[recs[id].Parent] = append(below[recs[id].Parent], recs[id])
	}
	var walk func(parent string, lends func(string) bool) error
	walk = func(parent string, lends func(string) bool) error {
		for _, r := range below[parent] {
			served := serveNames(below[r.ID])
			if !r.Paths && r.holdsBefore() {
				r.Services, r.Own, r.Paths = r.servicesInPaths(served, lends), r.Own.ownInPaths(), true
				if err := l.writeRecord(r); err != nil {
					return fmt.Errorf("the record %s holds a name from before and cannot be written in paths, and every record stays: %w", r.ID, err)
				}
				recs[r.ID] = r
				l.log.Info("a record from before is written in paths", slog.String("realm", r.ID), slog.Any("names", r.Services.logValue()))
			}
			if err := walk(r.ID, func(name string) bool {
				_, bound := r.Services[name]
				_, own := r.Own[name]
				return bound || own || slices.Contains(served, name)
			}); err != nil {
				return err
			}
		}
		return nil
	}
	// The root, and each parent that has no record: what is below one is held.
	for _, parent := range slices.Sorted(maps.Keys(below)) {
		if _, ok := recs[parent]; ok {
			continue
		}
		lends := func(string) bool { return false }
		if parent == RootRealm {
			lends = l.root.held.has
		}
		if err := walk(parent, lends); err != nil {
			return err
		}
	}
	return nil
}
