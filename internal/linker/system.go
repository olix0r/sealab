package linker

import (
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/paths"
)

// This file holds the paths that the root holds with no bind and no record:
// the Linker's own services below /sys, and the two halves of the telemetry
// service of the host below /telemetry. Each is a key, the parts of a path
// joined by "/", as the key of a bind is.
//
// A realm lends them as it lends any path, so no right comes from the
// spelling of a path: whoever asks what a realm may do asks where its paths
// lead. See reached.

const (
	// RealmPath, TaskPath and VolumePath are the keys of the paths at which the
	// root holds RealmService, TaskService and VolumeService.
	RealmPath  = "sys/realm"
	TaskPath   = "sys/task"
	VolumePath = "sys/volume"
	// VersionPath is the key of the path at which the root holds the version
	// service of the Linker.
	VersionPath = "sys/version"
	// ServicePath is the key of the path at which the root holds the service
	// that says what a realm holds.
	ServicePath = "sys/service"
	// TelemetryWritePath and TelemetryReadPath are the keys of the paths at
	// which the root holds the services of the host
	// host.TelemetryWriteName and host.TelemetryReadName, when the host has
	// them.
	TelemetryWritePath = "telemetry/write"
	TelemetryReadPath  = "telemetry/read"
)

// systemPaths holds each key with the name of the table that serves it, and
// is the one list of them. The name is the name of today too: a bind, a
// record and the path of a request that hold it are read as the path. The
// version service and the service of /sys/service have no name of today: the
// table knows each by its key, which holds a "/" and so is no service name.
var systemPaths = []struct{ key, name string }{
	{RealmPath, RealmService},
	{TaskPath, TaskService},
	{VolumePath, VolumeService},
	{VersionPath, VersionPath},
	{ServicePath, ServicePath},
	{TelemetryReadPath, host.TelemetryReadName},
	{TelemetryWritePath, host.TelemetryWriteName},
}

// ofSystem reports whether name is the table's name of a service of
// systemPaths, as outside gives it. A test of name against todayKey misses the
// version service, whose table name is its key.
func ofSystem(name string) bool {
	return slices.ContainsFunc(systemPaths, func(s struct{ key, name string }) bool { return s.name == name })
}

// todayKey returns the key of the path that key is read as when it is a name
// of today, and key itself otherwise.
func todayKey(key string) string {
	for _, s := range systemPaths {
		if s.name == key {
			return s.key
		}
	}
	return key
}

// todayParts returns the parts of key, a key of systemPaths, and then rest.
func todayParts(key string, rest []string) []string {
	i := strings.IndexByte(key, '/')
	return append(append(make([]string, 0, 2+len(rest)), key[:i], key[i+1:]), rest...)
}

// PathOfToday returns the path that name is read as when it is a name of
// today, with or without "/" first, and name itself otherwise.
func PathOfToday(name string) string {
	if key := todayKey(strings.TrimPrefix(name, "/")); key != strings.TrimPrefix(name, "/") {
		return "/" + key
	}
	return name
}

// systemSet reports whether part is the first part of a key of systemPaths.
// The root has a set of that name, and a service of the host of that name is
// no service of the root.
func systemSet(part string) bool {
	return slices.ContainsFunc(systemPaths, func(s struct{ key, name string }) bool {
		return strings.HasPrefix(s.key, part+"/")
	})
}

// meetsSystem returns a key of systemPaths that the key is, is above or is
// below.
func meetsSystem(key string) (string, bool) {
	for _, s := range systemPaths {
		if under(key, s.key) || under(s.key, key) {
			return s.key, true
		}
	}
	return "", false
}

// outside returns what the path of parts leads to at the root, where no bind
// takes it: the name of the table that serves it, and how many of the parts
// name the server. It gives no part for a path of a set of the system's that
// is no key of systemPaths. Whether the table has the name now is the table's
// to say.
func outside(parts []string) (name string, used int) {
	if !systemSet(parts[0]) {
		return parts[0], 1
	}
	if len(parts) > 1 {
		for _, s := range systemPaths {
			if s.key == parts[0]+"/"+parts[1] {
				return s.name, 2
			}
		}
	}
	return "", 0
}

// reach is what one version of the held sets from the root down to a realm
// gives of the system's services.
type reach struct {
	// versions are the versions that were read, from the realm up.
	versions []*held
	// at holds, by the key of systemPaths, the keys of the paths of the realm
	// that lead to that service, sorted.
	at map[string][]string
}

// reached returns the keys of the paths of the realm of h that lead to the
// service that the root holds at the key svc, sorted. It reads where the
// realm's binds lead, and no spelling: a realm holds the service under any
// path that its maker gave, and a path of the realm that is spelled as a path
// of the system's can lead to another server.
//
// It keeps the answer for the versions of the held sets that it read, so a
// caller that asks at each call pays for one walk at each change of a bind.
// Do not keep an answer beyond a version: a Bind of a realm above changes
// where the paths of this realm lead.
func (h *heldSet) reached(svc string) []string {
	if r := h.reach.Load(); r != nil && r.stands(h) {
		return r.at[svc]
	}
	// The versions are read before the tree is built, so the tree is of these
	// versions or of later ones, and the answer is kept only when these still
	// stand after it: the tree was then of these. Do not build the tree
	// first: a Bind between the two would put the answer of the version
	// before under the version after, which still stands.
	r := &reach{at: map[string][]string{}}
	r.versions = h.versions()
	t := h.tree()
	for _, s := range systemPaths {
		r.at[s.key] = t.leadingTo(s.key)
	}
	if r.stands(h) {
		h.reach.Store(r)
	}
	return r.at[svc]
}

// versions returns the current version of h and of each held set above it.
func (h *heldSet) versions() []*held {
	var out []*held
	for s := h; s != nil; s = s.up {
		out = append(out, s.load())
	}
	return out
}

// stands reports whether each version that r read is the current one.
func (r *reach) stands(h *heldSet) bool {
	i := 0
	for s := h; s != nil; s, i = s.up, i+1 {
		if i >= len(r.versions) || s.load() != r.versions[i] {
			return false
		}
	}
	return i == len(r.versions)
}

// maxReached bounds the paths of one realm that leadingTo keeps for one
// service. A realm above that holds more aliases of one service than this
// lends the first of them alone.
const maxReached = maxListed

// leadingTo returns the keys of the paths of the realm of the tree that lead
// to the server that the root holds at the key svc, with no bind. It goes
// down from the root: a path of a realm leads there when a bind of the realm
// puts it on a path of the realm above that leads there. Each path is then
// resolved, so a longer bind that takes the path elsewhere drops it.
func (t upTree) leadingTo(svc string) []string {
	want := strings.Split(svc, "/")
	leads := func(depth int, key string) bool {
		a := paths.Resolve(t.root, t.ids[:depth], parsePath("/"+key))
		return a.Kind == paths.Outside && slices.Equal(a.Rest, want)
	}
	if !leads(0, svc) {
		return nil
	}
	at, r := []string{svc}, t.root
	for depth, id := range t.ids {
		r = r.Realms[id]
		var next []string
		for left, b := range r.ByLeft {
			if b.Own || b.Right.Local() || len(b.Right.Parts()) == 0 {
				continue
			}
			right := strings.Join(b.Right.Parts(), "/")
			for _, above := range at {
				if key := left + strings.TrimPrefix(above, right); under(above, right) && leads(depth+1, key) {
					next = append(next, key)
				}
			}
		}
		slices.Sort(next)
		if next = slices.Compact(next); len(next) > maxReached {
			next = next[:maxReached]
		}
		at = next
	}
	return at
}
