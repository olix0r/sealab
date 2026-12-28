package linker

import (
	"cmp"
	"context"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/paths"
	sealabservice "tangled.org/olix0r.net/sealab/service"
)

const (
	// maxServeCalls bounds the open calls into one served name, and
	// maxServeCallsFrom the open calls into it from one calling realm.
	maxServeCalls     = 256
	maxServeCallsFrom = 64
)

// serveKey names a served name: the id of the realm whose daemon or task
// serves it, and the name.
type serveKey struct{ realm, name string }

// serveOpen counts the open calls into one served name.
type serveOpen struct {
	total int
	from  map[string]int
}

// serveCalls counts the open calls into each served name.
type serveCalls struct {
	mu   sync.Mutex
	open map[serveKey]*serveOpen
}

// takeServeCall counts one call from the realm caller into key, and returns
// the function that ends the count. It reports false, and counts nothing,
// above either bound.
func (l *Linker) takeServeCall(key serveKey, caller string) (release func(), ok bool) {
	c := &l.serveCalls
	c.mu.Lock()
	defer c.mu.Unlock()
	o := c.open[key]
	if o == nil {
		if c.open == nil {
			c.open = map[serveKey]*serveOpen{}
		}
		o = &serveOpen{from: map[string]int{}}
		c.open[key] = o
	}
	if o.total >= maxServeCalls || o.from[caller] >= maxServeCallsFrom {
		return nil, false
	}
	o.total++
	o.from[caller]++
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			o.total--
			if o.from[caller]--; o.from[caller] == 0 {
				delete(o.from, caller)
			}
			if o.total == 0 {
				delete(c.open, key)
			}
		})
	}, true
}

// serverCall is the handler of a call into a served name: the task that serves
// the name now, or the live task of the daemon that does, and the name as the
// server knows it. The Linker's token goes no further than this handler.
type serverCall struct {
	l *Linker
	// token is what the realm holds, which is in the path of the request that
	// the handler gets.
	token string
	// caller is the id of the calling realm, which the bound for each caller
	// counts.
	caller string
	key    serveKey
	// task is the task whose socket the call dials, or "" when a daemon has
	// no live task: the dial then fails.
	task string
	// realm is the path of the server's realm, from which the server learns
	// the path of its caller.
	realm sealabservice.RealmPath
	// facts says that the server's realm held FactsAttr when the call was
	// resolved. It is the one realm that decides: not the caller's, not a
	// realm on the way, and not the one that holds the name of the server.
	facts bool
}

// serverCall resolves token now, by names alone, and returns the handler of
// the call, or nil when nothing serves the path: the realm is gone, no part of
// the path is a served name, or the realm below or its live daemon or task that
// serves the name is absent. See leadLocked.
func (l *Linker) serverCall(token string, from *child) http.Handler {
	call, _ := l.leadToken(token, from)
	if call == nil {
		return nil
	}
	return call
}

// leadToken is serverCall with where the path of the token leads.
func (l *Linker) leadToken(token string, from *child) (*serverCall, lead) {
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
	// The bound counts the realm directly below the holder on the caller's
	// path, and the holder itself for a task of the holder: all the realms
	// below one realm share one count.
	caller := countedCaller(x, from)
	at := l.leadLocked(x, parts, spelled, named, false)
	if at.kind != paths.Server {
		return nil, at
	}
	return &serverCall{l: l, token: token, caller: caller, key: serveKey{at.realm.id, at.served}, task: l.servingTaskLocked(at.daemon), realm: at.realm.path, facts: at.realm.held.load().attrs[FactsAttr] == enabled}, at
}

// view returns the realm of ref, of the form ID:PATH, as the host reads it, and
// the parts of PATH. Its names are those of the realm with the id ID, and it
// reads them as the host: a server learns of the host's socket, and the calls
// and the descriptions count under the host's bounds. It reports false when no
// realm has the id, or PATH is no path.
func (m *Realm) view(ref string) (*Realm, []string, bool) {
	t, linked := m.t.(*realmTable)
	id, path, ok := strings.Cut(ref, ":")
	if !linked || !ok {
		return nil, nil, false
	}
	parts, ok := splitPath("/" + path)
	if !ok {
		return nil, nil, false
	}
	t.l.mu.Lock()
	defer t.l.mu.Unlock()
	x := t.l.realms[id]
	if x == nil || !x.isRealm() || x.closing {
		return nil, nil, false
	}
	return &Realm{name: m.name, path: m.path, t: m.t, held: x.held, log: m.log, describeTimeout: m.describeTimeout, describing: m.describing, clock: m.clock}, parts, true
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

// countedCallerLocked returns the id that the bound of calls counts for a call
// from the realm from into a name that the realm holder holds: the id of the
// realm directly below holder on the path of from, or holder's own id for a
// task of holder. A caller that is not below holder counts as itself. It walks
// the parent pointers of from, so that a realm that left l.realms counts as
// before.
func countedCaller(holder, from *child) string {
	if from == nil {
		return ""
	}
	for c := from; c != nil && c != holder; c = c.parent {
		if c.parent == holder {
			return c.id
		}
	}
	return from.id
}

func (s *serverCall) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	release, ok := s.l.takeServeCall(s.key, s.caller)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "unavailable", "too many calls are open into this name")
		return
	}
	defer release()
	// The server learns the served name and the path of the caller from the
	// lowest realm that holds both, and nothing else of the caller or the
	// Linker. The header holds the whole path, which the Linker set: a path that
	// does not parse goes out as none, which a server refuses, and not as the root.
	from, _ := sealabservice.ParseRealmPath(r.Header.Get(sealabservice.ScopeHeader))
	r = r.Clone(r.Context())
	r.URL.Path = "/" + s.key.name + strings.TrimPrefix(r.URL.Path, "/"+s.token)
	r.URL.RawPath = r.URL.Path
	r.Header.Set(sealabservice.ScopeHeader, from.From(s.realm).String())
	// A body and an answer on HTTP/2 overlap, and the server gets HTTP/1.1.
	// The header says so, to the server and to each Linker behind it.
	if r.ProtoMajor == 2 {
		r.Header.Set(duplexHeader, "1")
	}
	// An asking caller asks this Linker for its connection, and a server has
	// none to give it.
	r.Header.Del(attachHeader)
	(&upstream{dial: func(ctx context.Context) (net.Conn, error) {
		return host.DialBelow(ctx, s.l.dir, s.task, serveName, s.key.name+".sock")
	}, duplex: r.Header.Get(duplexHeader) != ""}).ServeHTTP(w, r)
}

// servingTaskLocked returns d's id when d is a task, and else the id of the
// live task of the daemon d, or "" when d has none. Of the tasks that the
// daemon runs itself, and not of the tasks that those tasks run, it is the task
// that the Linker accepted last, with the greater id on a tie: while an old task
// stops and a new one starts, the answer does not move back and forth, and each
// move would be one more fetch of the description. The caller holds l.mu.
func (l *Linker) servingTaskLocked(d *child) string {
	if d.isTask() {
		return d.id
	}
	live := slices.DeleteFunc(l.liveTasksLocked(d), func(c *child) bool { return c.parent != d })
	if len(live) == 0 {
		return ""
	}
	return slices.MaxFunc(live, func(a, b *child) int {
		return cmp.Or(a.rec.StartedAt.Compare(b.rec.StartedAt), strings.Compare(a.id, b.id))
	}).id
}

// servingTask returns the name that the token leads to,
// and the task that a call of it dials now, or "" when nothing serves it or
// its daemon has no live task.
func (l *Linker) servingTask(token string) (task string, key serveKey) {
	call, ok := l.serverCall(token, nil).(*serverCall)
	if !ok {
		return "", serveKey{}
	}
	return call.task, call.key
}
