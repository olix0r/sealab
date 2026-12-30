package linker

import (
	"context"
	"net"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
)

// This file holds the realm sys, which the Linker makes and owns. It is no
// realm of a record and none of the Runner's: it holds no task, and nothing
// but the Linker changes it. The Linker serves its own services there, and
// the unit of the telemetry service serves two names.
//
// The root holds sys by two binds, which no call and no record gives: see
// systemBinds. A realm lends the paths as it lends any path, so no right comes
// from the spelling of a path: whoever asks what a realm may do asks where its
// paths lead. See reached.

// SystemRealm is the name and the id of the realm sys.
const SystemRealm = "sys"

// The keys of the paths at which the root holds the services of sys. A key is
// the parts of a path joined by "/", as the key of a bind is.
const (
	// RealmPath, TaskPath and VolumePath are the keys of RealmService,
	// TaskService and VolumeService.
	RealmPath  = "sys/realm"
	TaskPath   = "sys/task"
	VolumePath = "sys/volume"
	// VersionPath is the key of the version service of the Linker.
	VersionPath = "sys/version"
	// ServicePath is the key of the service that says what a realm holds.
	ServicePath = "sys/service"
	// TelemetryWritePath and TelemetryReadPath are the keys of the two halves
	// of the telemetry service.
	TelemetryWritePath = otlp.WriteName
	TelemetryReadPath  = otlp.ReadName
)

// systemBinds are the inward binds of the root that lead to sys, each a key
// with the parts of its local right side, as record.Own holds an inward name.
// The record of the root does not hold them, and no call takes or replaces one.
var systemBinds = map[string]string{SystemRealm: SystemRealm, "telemetry": SystemRealm + "/telemetry"}

// systemPaths holds each key with the name of today of its service, and is the
// one list of them: a bind, a record and the path of a request that hold the
// name are read as the path. The version service and the service of
// /sys/service have no name of today.
var systemPaths = []struct{ key, name string }{
	{RealmPath, RealmService},
	{TaskPath, TaskService},
	{VolumePath, VolumeService},
	{VersionPath, VersionPath},
	{ServicePath, ServicePath},
	{TelemetryReadPath, host.TelemetryReadName},
	{TelemetryWritePath, host.TelemetryWriteName},
}

// systemPath reports whether key is one of systemPaths.
func systemPath(key string) bool {
	return slices.ContainsFunc(systemPaths, func(s struct{ key, name string }) bool { return s.key == key })
}

// systemWay returns the local path of the root, without its "./", that the key
// of systemPaths leads to by systemBinds.
func systemWay(key string) string {
	set, name, _ := strings.Cut(key, "/")
	return systemBinds[set] + "/" + name
}

// systemServer says how a server of sys, which is no daemon that a call made,
// is reached.
type systemServer struct {
	// dial opens a delivery to the unit that serves name, the path below sys.
	// It is nil for the Linker itself.
	dial func(ctx context.Context, name string) (net.Conn, error)
}

// makeSystem makes the realm sys. telemetry reaches the unit of the telemetry
// service, and is nil on a host with none: sys then has no name of it, and the
// root no bind to one.
func (l *Linker) makeSystem(telemetry func(ctx context.Context, name string) (net.Conn, error)) {
	sys := l.systemChild(nil, SystemRealm, nil)
	l.systemChild(sys, "linker", &systemServer{}, "realm", "service", "task", "version", "volume")
	l.rootBinds = map[string]string{SystemRealm: systemBinds[SystemRealm]}
	if telemetry != nil {
		l.rootBinds["telemetry"] = systemBinds["telemetry"]
		l.systemChild(l.systemChild(sys, "telemetry", nil), "unit", &systemServer{dial: telemetry}, "read", "write")
	}
}

// systemChild adds to sys the realm of the name id below parent, or with server
// the server that serves the names serve in the realm parent.
func (l *Linker) systemChild(parent *child, id string, server *systemServer, serve ...string) *child {
	// Each id is one, and no path of sys is too deep.
	path, _ := parent.realmPath().Child(id)
	rec := record{ID: id, Parent: parent.name(), Name: id, Serve: serve, IsRealm: server == nil, IsDaemon: server != nil}
	c := &child{id: id, path: path, parent: parent, rec: rec, part: id, system: server}
	if c.held = newHeldSet(nil, heldWords{}).of(id, l.heldSetOf(parent)); server != nil {
		c.held = parent.held
	}
	l.system = append(l.system, c)
	return c
}

// systemKey returns the key of the path at which the root holds the server to
// which the local path way of the root leads: the shortest of those that
// rootBinds gives.
func (l *Linker) systemKey(way string) string {
	key, longest := way, ""
	for left, right := range l.rootBinds {
		if under(way, right) && len(right) > len(longest) {
			key, longest = left+strings.TrimPrefix(way, right), right
		}
	}
	return key
}

// bindSystem adds to bound, the binds of the record of the root, those that
// lead to sys. The record holds no bind that meets one: see meetsSystem.
func (l *Linker) bindSystem(bound map[string]paths.Bind) {
	for left, right := range l.rootBinds {
		bound[left] = ownBind(left, right)
	}
}

// bindsSystem reports whether s took a bind of the root that no record holds.
func (l *Linker) bindsSystem(s paths.Step) bool {
	return len(s.Realm) == 0 && l.rootBinds[strings.Join(s.Bind.Left.Parts(), "/")] != ""
}

// inSystem reports whether path is that of sys or is below it.
func inSystem(path service.RealmPath) bool {
	parts := path.Parts()
	return len(parts) > 0 && parts[0] == SystemRealm
}

// namedParts returns the parts of the name of a realm that caller gives. It
// refuses for every caller, the root included, the realm sys and what is below
// it: each call that makes a realm or acts on one reads its name here. A realm
// sys below another realm is a realm like any other.
func namedParts(caller *child, name string) ([]string, error) {
	parts, err := splitName(name)
	if err == nil && caller == nil && parts[0] == SystemRealm {
		return nil, errSystemRealm
	}
	return parts, err
}

// errSystemRealm refuses each call that names the realm sys or one below it.
var errSystemRealm = service.Errorf(service.InvalidArgument, "the realm %s is the Linker's own: it takes no bind, no realm and no task, and no call changes it; /%s of the root leads to it", SystemRealm, SystemRealm)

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

// meetsSystem returns the left side of a bind of systemBinds that the key is, is
// above or is below. It asks also on a host with no telemetry service, so that
// the root has no bind of its own there when the host gets one.
func meetsSystem(key string) (string, bool) {
	for left := range systemBinds {
		if under(key, left) || under(left, key) {
			return left, true
		}
	}
	return "", false
}

// reach is what one version of the held sets from the root down to a realm
// gives of the services of sys.
type reach struct {
	// versions are the versions that were read, from the realm up.
	versions []*held
	// at holds, by the key of systemPaths, the keys of the paths of the realm
	// that lead to that service, sorted.
	at map[string][]string
}

// reached returns the keys of the paths of the realm of h that lead to the
// service of sys at the key svc, sorted. It reads where the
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
// to the service of sys at the key svc. It goes down from the root: a path of a
// realm leads there when a bind of the realm puts it on a path of the realm
// above that leads there, or on the local path of the root that does. Each path
// is then resolved, so a longer bind that takes the path elsewhere drops it.
func (t upTree) leadingTo(svc string) []string {
	way := systemWay(svc)
	leads := func(depth int, key string) bool {
		steps, _ := paths.Explain(t.root, t.ids[:depth], parsePath("/"+key))
		if len(steps) == 0 {
			return false
		}
		last := steps[len(steps)-1]
		return last.Path.Local() && fromRoot(len(last.Realm), last.Bind) && strings.Join(last.Path.Parts(), "/") == way
	}
	var at []string
	r := t.root
	for depth := 0; ; depth++ {
		var next []string
		for left, b := range r.ByLeft {
			if len(b.Right.Parts()) == 0 {
				continue
			}
			from := at
			if b.Right.Local() {
				if !fromRoot(depth, b) {
					continue
				}
				from = []string{way}
			}
			right := strings.Join(b.Right.Parts(), "/")
			for _, above := range from {
				if key := left + strings.TrimPrefix(above, right); under(above, right) && leads(depth, key) {
					next = append(next, key)
				}
			}
		}
		slices.Sort(next)
		if next = slices.Compact(next); len(next) > maxReached {
			next = next[:maxReached]
		}
		if at = next; depth == len(t.ids) {
			return at
		}
		r = r.Realms[t.ids[depth]]
	}
}

// fromRoot reports whether the local right side of b, a bind of the realm at
// depth, is a path from the root: a bind of the root, or one that the root made
// for a realm directly below it.
func fromRoot(depth int, b paths.Bind) bool { return depth == 0 || depth == 1 && !b.Own }
