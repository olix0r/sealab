package top

// This file reads the two sides of a realm and who holds a server: what
// Show of each realm holds, and where Explain takes each path of it.
//
// A server is where Explain ends: a path of realms from the caller's "/" to a
// served name, or with "^" first a name that the caller holds from above, such
// as a service of the host.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/internal/find"
)

// holdersEvery is the least time between two reads of the sides: a Show of a
// realm can ask its servers for their descriptions.
var holdersEvery = 30 * time.Second

// maxAsks is the most paths that one read of the sides asks Explain of. The
// paths below the sets grow with a power of the depth of a tree whose realms
// bind several names to one set, and nothing else bounds them.
var maxAsks = 4096

const (
	// maxSideReads is the most reads of the sides that run at once.
	maxSideReads = 4
	// maxMembers is the most members of a set that a view shows.
	maxMembers = 256
)

// servedName is a name that a daemon or a task of a realm serves. by says
// which.
type servedName struct {
	name, by string
	local    bool
}

// holder is a realm that has a path to a server. realm is empty for the
// caller's own realm. below is the place that the path leads to when that is
// only a part of the server, and else empty.
type holder struct{ realm, id, path, below string }

// ask is a path of a realm, with no "/" first.
type ask struct{ realm, path string }

// reach is where Explain takes a path: server is a server, "set" or "", and
// rest is what follows the server in the path.
type reach struct{ server, rest string }

// setReach is the server of the reach of a set.
const setReach = "set"

// sides is one read of what each realm of the caller's lists holds.
type sides struct {
	snap  *snapshot
	shows map[string]*realmShow
	ids   map[string]string
	// asked are the paths that Explain was asked of, in the order of the asks,
	// and reached is where each leads.
	asked   []ask
	reached map[ask]reach
	// bound is the most paths that the read asks, and cut says that it left a
	// path unasked: the read is not whole.
	bound int
	cut   bool
	// judge asks Explain of each path that no ask has.
	judge func(...ask)
	// names are the names that the realm of the read serves, and described
	// what the descriptions say of those with no protocol in Show, by the
	// caller's path.
	names     []servedName
	described map[string]described
	// removed are the realms that a read answers not_found for.
	removed map[string]bool
	// missing counts the realms that a read failed for.
	missing int
}

// readSides reads the lists, Show of the caller's realm and of each realm
// below it, and for the realm with the id of, when it is not empty, Show of its
// running tasks and the descriptions of its served names. It asks Explain of
// each name that a Show gives, and then of the paths below the sets that can
// lead to the servers of those names and to the servers that want returns,
// when want is not nil. It asks at most maxAsks paths, in that order.
func (c *client) readSides(ctx context.Context, of string, want func(*sides) []string) (*sides, error) {
	snap, err := c.lists(ctx, time.Now())
	if err != nil {
		return nil, err
	}
	s := &sides{snap: snap, shows: map[string]*realmShow{}, ids: map[string]string{}, reached: map[ask]reach{}, bound: maxAsks, described: map[string]described{}, removed: map[string]bool{}}
	var mu sync.Mutex
	failed := map[string]bool{}
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxSideReads)
	read := func(f func()) {
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			f()
		}()
	}
	// fails notes a read of the realm that failed. A realm or a task that is
	// gone is no failure.
	fails := func(realm string, err error) {
		if !isCode(err, "not_found") {
			mu.Lock()
			defer mu.Unlock()
			failed[realm] = true
		}
	}
	show := func(name string, in map[string]any) {
		read(func() {
			var rs realmShow
			if err := c.sys(ctx, find.Realm, "Show", in, &rs); err != nil {
				fails(name, err)
				if isCode(err, "not_found") {
					mu.Lock()
					defer mu.Unlock()
					s.removed[name] = true
				}
				return
			}
			mu.Lock()
			defer mu.Unlock()
			s.shows[name] = &rs
		})
	}
	show("", map[string]any{})
	name := ""
	for _, r := range snap.realms {
		s.ids[r.Name] = r.ID
		if r.ID == of {
			name = r.Name
		}
		show(r.Name, map[string]any{"realm": r.ID})
	}
	var tasks []servedName
	for _, t := range snap.tasks {
		switch {
		case t.daemon && t.of.State != "stopped":
			for _, n := range t.of.Serve {
				if name != "" && t.Realm == name {
					s.names = append(s.names, servedName{n, "daemon " + t.of.Name, t.of.Local})
				}
			}
		case !t.daemon && name != "" && t.Realm == name && t.State == "running" && t.Below == "":
			// The list gives no served name of a task: Show does.
			read(func() {
				var shown taskShow
				if err := c.sys(ctx, find.Task, "Show", map[string]any{"task": t.ID}, &shown); err != nil {
					fails(name, err)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				for _, n := range shown.Serve {
					tasks = append(tasks, servedName{n, "task " + t.ID, shown.Local})
				}
			})
		}
	}
	wg.Wait()
	s.names = append(s.names, tasks...)
	slices.SortStableFunc(s.names, func(a, b servedName) int { return cmp.Compare(a.name, b.name) })
	s.names = slices.CompactFunc(s.names, func(a, b servedName) bool { return a.name == b.name })
	// At a task's socket, the names that the list gives tell a server from above
	// from a set from above.
	listed := map[string]bool{}
	if snap.self != "" {
		for _, svc := range snap.services {
			listed[find.URL(svc.name)] = true
		}
	}
	s.judge = func(asks ...ask) {
		for _, a := range asks {
			// The entry stands until the answer: a path with none leads to
			// nothing.
			mu.Lock()
			_, ok := s.reached[a]
			full := !ok && len(s.asked) >= s.bound
			if !ok && !full {
				s.reached[a] = reach{}
			}
			mu.Unlock()
			if full {
				s.cut = true
				break
			}
			if ok {
				continue
			}
			s.asked = append(s.asked, a)
			read(func() {
				in := map[string]any{"path": "/" + a.path}
				if a.realm != "" {
					in["realm"] = a.realm
				}
				var out explained
				err := c.sys(ctx, find.Realm, "Explain", in, &out)
				if err != nil {
					fails(a.realm, err)
				}
				mu.Lock()
				defer mu.Unlock()
				switch {
				case isCode(err, "not_found"):
					s.removed[a.realm] = true
				case err == nil:
					s.reached[a] = out.reach(a.path, listed)
				}
			})
		}
		wg.Wait()
	}
	var entries []ask
	for _, realm := range slices.Sorted(maps.Keys(s.shows)) {
		for _, e := range s.shows[realm].Services {
			entries = append(entries, ask{realm, strings.TrimPrefix(e.Name, "/")})
		}
	}
	s.judge(entries...)
	var servers []string
	for _, n := range s.names {
		servers = append(servers, path.Join("/", name, n.name))
	}
	if want != nil {
		servers = append(servers, want(s)...)
	}
	s.openSets(entries, servers)
	s.missing = len(failed)
	for _, n := range s.names {
		if s.protocolIn(name, n.name) != "" {
			continue
		}
		if p := s.pathTo(path.Join("/", name, n.name)); p != "" {
			read(func() {
				d := c.describe(ctx, p)
				mu.Lock()
				defer mu.Unlock()
				s.described[p] = d
			})
		}
	}
	wg.Wait()
	return s, ctx.Err()
}

// openSets asks Explain of the paths below the entries that are sets. A set
// leads to a server by the last parts of the server's own path, or of a path
// that already leads to it, so it asks those, until an answer gives no new one.
func (s *sides) openSets(entries []ask, servers []string) {
	for {
		tails := map[string]bool{}
		add := func(p string) {
			parts := strings.Split(strings.TrimLeft(p, "^/"), "/")
			for i := range parts {
				tails[strings.Join(parts[i:], "/")] = true
			}
		}
		for _, server := range servers {
			add(server)
			for _, h := range s.holders(server) {
				add(h.path)
			}
		}
		var asks []ask
		for _, e := range entries {
			if s.reached[e].server != setReach {
				continue
			}
			for _, tail := range slices.Sorted(maps.Keys(tails)) {
				a := ask{e.realm, e.path + "/" + tail}
				if _, ok := s.reached[a]; !ok {
					asks = append(asks, a)
				}
			}
		}
		if len(asks) == 0 {
			return
		}
		s.judge(asks...)
		if s.cut {
			return
		}
	}
}

// explained is what Explain says of a path, as the view reads it.
type explained struct {
	End    string `json:"end"`
	Realm  string `json:"realm"`
	Daemon string `json:"daemon"`
	Task   string `json:"task"`
	Name   string `json:"name"`
	Rest   string `json:"rest"`
	Steps  []struct {
		Path string `json:"path"`
	} `json:"steps"`
}

// reach returns where Explain takes the path p. For a path that leads above the
// caller, Explain names no server: the server is the longest name that the
// caller lists and that the path starts with, and with none the path is a set.
func (e explained) reach(p string, listed map[string]bool) reach {
	switch {
	case e.End == "set":
		return reach{server: setReach}
	case e.End == "server" && e.Daemon == "" && e.Task == "":
		return reach{"^" + path.Join("/", e.Name), e.Rest}
	case e.End == "server":
		return reach{path.Join("/", e.Realm, e.Name), e.Rest}
	case e.End != "above":
		return reach{}
	}
	// The last step is the caller's bind: the path before it is the caller's.
	at := "/" + p
	if n := len(e.Steps); n > 1 {
		at = e.Steps[n-2].Path
	}
	for q := at; q != "/" && q != "."; q = path.Dir(q) {
		if listed[q] {
			return reach{"^" + q, strings.TrimPrefix(at[len(q):], "/")}
		}
	}
	return reach{server: setReach}
}

// entry returns the entry of Show of the realm for name.
func (s *sides) entry(realm, name string) (holdService, bool) {
	if rs := s.shows[realm]; rs != nil {
		for _, e := range rs.Services {
			if find.URL(e.Name) == find.URL(name) {
				return e, true
			}
		}
	}
	return holdService{}, false
}

// serverOf returns the server of the name of the realm, when an answer of
// Explain names one.
func (s *sides) serverOf(realm, name string) (string, bool) {
	server := s.reached[ask{realm, name}].server
	return server, server != "" && server != setReach
}

// holders returns the paths of the realms that lead to the server, the
// caller's realm first.
func (s *sides) holders(server string) []holder {
	var out []holder
next:
	for _, a := range s.asked {
		to := s.reached[a]
		if to.server != server {
			continue
		}
		h := holder{realm: a.realm, id: s.ids[a.realm], path: a.path}
		if to.rest != "" {
			// A path that only follows a shorter one into the server is no
			// holder.
			for above := path.Dir(a.path); above != "."; above = path.Dir(above) {
				to, asked := s.reached[ask{a.realm, above}]
				// In a read that is not whole, a path that the read did not ask
				// can be that shorter one.
				if to.server == server || !asked && s.cut && s.mayAsk(a.realm, above) {
					continue next
				}
			}
			h.below = path.Join(server, to.rest)
		}
		out = append(out, h)
	}
	slices.SortStableFunc(out, func(a, b holder) int { return cmp.Compare(a.realm, b.realm) })
	return out
}

// mayAsk reports whether a whole read can ask the path of the realm: a name of
// Show, or a path below one that is a set or that this read did not ask.
func (s *sides) mayAsk(realm, p string) bool {
	for q := p; q != "."; q = path.Dir(q) {
		if _, ok := s.entry(realm, q); !ok {
			continue
		}
		if to, asked := s.reached[ask{realm, q}]; q == p || !asked || to.server == setReach {
			return true
		}
	}
	return false
}

// pathTo returns a path of the caller's own that leads to the server, or "".
func (s *sides) pathTo(server string) string {
	for _, h := range s.holders(server) {
		if h.realm == "" && h.below == "" {
			return h.path
		}
	}
	return ""
}

// protocolIn is the protocol that Show of the realm gives for name, or "".
func (s *sides) protocolIn(realm, name string) string {
	e, _ := s.entry(realm, name)
	return e.Protocol
}

// realmLabel is the name of a realm as a holder: "/" for the caller's own.
func realmLabel(name string) string { return "/" + name }

// heldBy lists the realms of the holders, each once. cut says that there can
// be more.
func heldBy(holders []holder, cut bool) string {
	var names []string
	for _, h := range holders {
		n := h.realm
		if n == "" {
			n = realmLabel("")
		}
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	if cut {
		names = append(names, "…")
	}
	return "held by " + dash(strings.Join(names, ", "))
}

// note says what the list of the holders lacks, or "".
func (s *sides) note() string {
	var parts []string
	count := func(n int) string {
		if n == 1 {
			return "1 realm"
		}
		return fmt.Sprintf("%d realms", n)
	}
	// A list that is not whole says so first, and then the counts come: a
	// narrow pane cuts the end of the line.
	if s.cut {
		parts = append(parts, fmt.Sprintf("not whole: over %d paths", s.bound))
	}
	if s.missing > 0 {
		parts = append(parts, count(s.missing)+" missing")
	}
	if s.snap.self != "" {
		parts = append(parts, "of your realms alone")
	}
	return strings.Join(parts, "; ")
}

// member is an entry of a set that a server answers with. path is empty when
// the entry is not directly below the set.
type member struct {
	name, path, protocol, why string
	set                       bool
}

// described is what GET of a path says: the protocol of a description, or the
// members of a set, or why there is neither.
type described struct {
	protocol, why string
	set           bool
	members       []member
	// more counts the members that members leaves out.
	more      int
	endpoints []string
}

// describe reads GET of the path.
func (c *client) describe(ctx context.Context, name string) described {
	var d struct {
		Protocol  string `json:"protocol"`
		Endpoints []struct {
			Name string `json:"name"`
		} `json:"endpoints"`
		Entries []struct {
			Service  string `json:"service"`
			Protocol string `json:"protocol"`
			Set      bool   `json:"set"`
			Error    *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"entries"`
	}
	var raw json.RawMessage
	err := c.call(ctx, "GET", find.URL(name), nil, &raw)
	if err == nil {
		err = json.Unmarshal(raw, &d)
	}
	if err != nil {
		var e *callError
		if errors.As(err, &e) {
			return described{why: e.code + ": " + e.text}
		}
		return described{why: err.Error()}
	}
	out := described{protocol: d.Protocol, set: d.Entries != nil && d.Endpoints == nil}
	for _, e := range d.Endpoints {
		out.endpoints = append(out.endpoints, e.Name)
	}
	if !out.set {
		return out
	}
	out.more = max(len(d.Entries)-maxMembers, 0)
	above := find.URL(name) + "/"
	for _, e := range d.Entries[:min(len(d.Entries), maxMembers)] {
		m := member{name: e.Service[strings.LastIndex(e.Service, "/")+1:], protocol: e.Protocol, set: e.Set}
		if rest, ok := strings.CutPrefix(e.Service, above); ok && rest == m.name {
			m.path = e.Service
		}
		if e.Error != nil {
			m.why = e.Error.Code + ": " + e.Error.Message
		}
		out.members = append(out.members, m)
	}
	return out
}
