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
	sealabservice "tangled.org/olix0r.net/sealab/service"
)

const (
	// maxServeCalls bounds the open calls into one served name, and
	// maxServeCallsFrom the open calls into it from one calling realm.
	maxServeCalls     = 256
	maxServeCallsFrom = 64
)

// serveKey names a served name: the id of the realm whose daemon serves it,
// and the name.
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

// serverCall is the handler of a call into a served name: the daemon that
// serves the name now, and the name as the server knows it. The Linker's token
// goes no further than this handler.
type serverCall struct {
	l *Linker
	// token is what the realm holds, which is in the path of the request that
	// the handler gets.
	token string
	// caller is the id of the calling realm, which the bound for each caller
	// counts.
	caller string
	key    serveKey
	daemon string
	// realm is the path of the daemon's realm, from which the server learns
	// the path of its caller.
	realm sealabservice.RealmPath
	// facts says that the daemon's realm held FactsAttr when the call was
	// resolved. It is the one realm that decides: not the caller's, not a
	// realm on the way, and not the one that holds the name of the server.
	facts bool
}

// serverCall resolves token now, by names alone, and returns the handler of
// the call, or nil when nothing serves the name: the realm is gone, the name
// is no served name and no inward name, the realm below or its live daemon
// that serves the name is absent, or the target of an inward name is empty.
// An inward name is a path to a name that a realm below serves or holds inward,
// so the walk goes down at least one realm at each inward name, and ends.
func (l *Linker) serverCall(token string, from *child) http.Handler {
	id, name, ok := strings.Cut(strings.TrimPrefix(token, "@"), ":")
	if !ok {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	// The root is no child: x is nil for it.
	x, own := l.realms[id], l.rootRec.Own
	if id != RootRealm {
		if x == nil || !x.isRealm() || x.closing {
			return nil
		}
		own = x.rec.Own
	}
	// The bound counts the realm directly below the holder on the caller's
	// path, and the holder itself for a task of the holder: all the realms
	// below one realm share one count.
	caller := countedCaller(x, from)
	for own[name] != "" {
		realms, next, ok := splitTarget(own[name])
		if !ok {
			return nil
		}
		below, found := l.walkLocked(x, realms)
		if found < len(realms) {
			return nil
		}
		x, name, own = below, next, below.rec.Own
	}
	daemon := l.servingLocked(x, name)
	if daemon == nil {
		return nil
	}
	return &serverCall{l: l, token: token, caller: caller, key: serveKey{x.id, name}, daemon: daemon.id, realm: x.path, facts: x.held.load().attrs[FactsAttr] == enabled}
}

// servedToken returns the token of the server that the name of the realm leads
// to, for ref of the form REALM:NAME, where REALM is a realm's id and NAME a
// name that the realm holds. It reports false when the realm does not hold the
// name, or the name leads to a service of the host.
func (t *realmTable) servedToken(ref string) (string, bool) {
	id, name, ok := strings.Cut(ref, ":")
	if !ok || !validService(name) {
		return "", false
	}
	l := t.l
	l.mu.Lock()
	defer l.mu.Unlock()
	x := l.realms[id]
	if x == nil || !x.isRealm() || x.closing {
		return "", false
	}
	names, _, _, servers := l.leadsTo(x, nil)
	i := slices.Index(names, name)
	if i < 0 || servers[i] == "" {
		return "", false
	}
	return servers[i], true
}

// walkLocked goes down from the realm x, or from the root for a nil x, one
// realm that is not being removed for each name in realms. It returns the last
// realm that it reaches and the number of names that it took, which is
// len(realms) when each realm is there. The caller holds l.mu.
func (l *Linker) walkLocked(x *child, realms []string) (*child, int) {
	all := l.allLocked()
	for i, part := range realms {
		below := slices.IndexFunc(all, func(d *child) bool {
			return d.isRealm() && d.parent == x && !d.closing && d.part == part
		})
		if below < 0 {
			return x, i
		}
		x = all[below]
	}
	return x, len(realms)
}

// servingLocked returns the live daemon of the realm x that serves name, the
// one of least id when two do, or nil. The caller holds l.mu.
func (l *Linker) servingLocked(x *child, name string) *child {
	var daemon *child
	for _, d := range l.allLocked() {
		if d.isDaemon() && d.parent == x && !d.closing && !d.rec.Stopped && slices.Contains(d.rec.Serve, name) && (daemon == nil || d.id < daemon.id) {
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
	r.URL.RawPath = ""
	r.Header.Set(sealabservice.ScopeHeader, from.From(s.realm).String())
	UpstreamDial(func(ctx context.Context) (net.Conn, error) {
		return host.DialBelow(ctx, s.l.dir, s.daemon, serveName, s.key.name+".sock")
	}).ServeHTTP(w, r)
}

// servingTask returns the name that the token leads to at the end of its chain,
// and the id of the live task of the daemon that serves it now, or "" when no daemon serves it or the daemon has no live
// task. Of the tasks that the daemon runs itself, and not of the tasks that
// those tasks run, it is the task that the Linker accepted last, with the
// greater id on a tie: while an old task stops and a new one starts, the answer
// does not move back and forth, and each move would be one more fetch of the
// description.
func (l *Linker) servingTask(token string) (task string, key serveKey) {
	call, ok := l.serverCall(token, nil).(*serverCall)
	if !ok {
		return "", serveKey{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	d := l.realms[call.daemon]
	if d == nil {
		return "", call.key
	}
	live := slices.DeleteFunc(l.liveTasksLocked(d), func(c *child) bool { return c.parent != d })
	if len(live) > 0 {
		return slices.MaxFunc(live, func(a, b *child) int {
			return cmp.Or(a.rec.StartedAt.Compare(b.rec.StartedAt), strings.Compare(a.id, b.id))
		}).id, call.key
	}
	return "", call.key
}
