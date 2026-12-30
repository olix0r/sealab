package linker

import (
	"cmp"
	"context"
	"net"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/paths"
)

// serveKey names a served name: the id of the realm whose daemon or task
// serves it, and the name.
type serveKey struct{ realm, name string }

// leadToken resolves token now, by names alone, and returns the server that it
// leads to, or nil when nothing serves the path: the realm is gone, no part of
// the path is a served name, or the realm below or its live daemon or task that
// serves the name is absent. See leadLocked. The token goes no further.
func (l *Linker) leadToken(token string) (*destination, lead) {
	id, parts, spelled, named, ok := splitToken(token)
	if !ok {
		return nil, lead{kind: paths.Unavailable}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	// The root is no child: x is nil for it.
	x := l.realms[id]
	if id != RootRealm && (x == nil || !x.isRealm() || x.closing) {
		return nil, lead{kind: paths.Unavailable}
	}
	at := l.leadLocked(x, parts, spelled, named, false)
	if at.kind != paths.Server {
		return nil, at
	}
	to := &destination{name: at.served, realm: at.realm.realmPath(), key: serveKey{at.realm.id, at.served}}
	to.path = to.realm
	if s := at.daemon.system; s != nil {
		to.name = strings.Join(append(at.realm.path.Parts()[1:], at.served), "/")
		to.host = l.systemKey(at.realm.fullName() + "/" + at.served)
		if to.system = s.dial == nil; !to.system {
			to.dial = func(ctx context.Context) (net.Conn, error) { return s.dial(ctx, to.name) }
		}
	} else if task := l.servingTaskLocked(at.daemon); task != nil {
		to.task, to.path = task.id, task.path
		to.dial = func(ctx context.Context) (net.Conn, error) {
			return host.DialPacketBelow(ctx, l.dir, to.task, serveName, to.name+".sock")
		}
	}
	return to, at
}

// view returns the realm with the id id as the host reads it. Its names are those
// of that realm, and it reads them as the host: a server learns of the host's
// socket, and the descriptions count under the host's bounds. It returns nil when
// no realm has the id.
func (m *Realm) view(id string) *Realm {
	l := m.t.l
	l.mu.Lock()
	defer l.mu.Unlock()
	x := l.realms[id]
	if x == nil || !x.isRealm() || x.closing {
		return nil
	}
	return &Realm{name: m.name, path: m.path, t: m.t, held: x.held, log: m.log, describeTimeout: m.describeTimeout, describing: m.describing, clock: m.clock}
}

// walkLocked goes down from the realm x, or from the root for a nil x, one
// realm that is not being removed for each name in realms. It returns the last
// realm that it reaches and the number of names that it took, which is
// len(realms) when each realm is there. The caller holds l.mu.
func (l *Linker) walkLocked(x *child, realms []string) (*child, int) {
	all := l.allLocked()
	for i, part := range realms {
		d := below(all, x, part)
		if d == nil {
			return x, i
		}
		x = d
	}
	return x, len(realms)
}

// serves returns the names that c serves now: those of a daemon that is not
// stopped or of a task that has not ended, and none for one that is being
// removed. The caller holds l.mu.
func (c *child) serves() []string {
	if c.isRealm() || c.closing || c.ended || c.rec.Stopped {
		return nil
	}
	return c.rec.Serve
}

// servingLocked returns the daemon or the task of the realm x that serves name
// now, the one of least id when two do, or nil. The caller holds l.mu.
func (l *Linker) servingLocked(x *child, name string) *child {
	var daemon *child
	for _, d := range l.allLocked() {
		if d.parent == x && slices.Contains(d.serves(), name) && (daemon == nil || d.id < daemon.id) {
			daemon = d
		}
	}
	return daemon
}

// servingTaskLocked returns d when d is a task, and else the live task of the
// daemon d, or nil when d has none. Of the tasks that the
// daemon runs itself, and not of the tasks that those tasks run, it is the task
// that the Linker accepted last, with the greater id on a tie: while an old task
// stops and a new one starts, the answer does not move back and forth, and each
// move would be one more fetch of the description. The caller holds l.mu.
func (l *Linker) servingTaskLocked(d *child) *child {
	if d.isTask() {
		return d
	}
	live := slices.DeleteFunc(l.liveTasksLocked(d), func(c *child) bool { return c.parent != d })
	if len(live) == 0 {
		return nil
	}
	return slices.MaxFunc(live, func(a, b *child) int {
		return cmp.Or(a.rec.StartedAt.Compare(b.rec.StartedAt), strings.Compare(a.id, b.id))
	})
}
