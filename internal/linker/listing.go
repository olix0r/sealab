package linker

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"

	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/service"
)

// This file lists the paths of a realm that are sets: GET of one, and the
// servers of GET /.

// maxListed bounds the entries of GET /.
const maxListed = 256

// set is what a path of a realm holds directly below it.
type set struct {
	// parts are the next part of each path below, sorted.
	parts []string
	// set says that the path is a set: a bind is below it, or it leads to a
	// realm.
	set bool
}

// listLocked returns what the path of parts of the realm of h holds below
// it: the binds below it in the realm, and in each lender that the path
// leads through, and the served names and the realms of the realm that it
// leads to. A realm below with no daemon and no serving
// task at any depth holds no path, so it is no part. The caller holds l.mu.
func (l *Linker) listLocked(h *heldSet, parts []string) set {
	t := h.tree()
	found := map[string]bool{}
	out := set{}
	cur := strings.Join(parts, "/")
	// named counts the parts of cur that the binds name, as in route.
	named := 0
	for depth := len(t.ids); depth >= 0; {
		at := t.sets[depth]
		if at == nil {
			break
		}
		bound, longest := at.load().bound, ""
		if depth == len(t.ids) {
			bound = t.binds
		}
		for key := range bound {
			switch {
			case cur != "" && under(cur, key):
				if len(key) > len(longest) {
					longest = key
				}
			case under(key, cur) || cur == "":
				rest := strings.TrimPrefix(strings.TrimPrefix(key, cur), "/")
				next, _, _ := strings.Cut(rest, "/")
				found[next], out.set = true, true
			}
		}
		if longest == "" {
			// The root holds the paths of the system's with no bind.
			for _, s := range systemPaths {
				if rest, ok := strings.CutPrefix(s.key, cur+"/"); ok && at.id == RootRealm && l.root.t.lookup(s.name) != nil {
					next, _, _ := strings.Cut(rest, "/")
					found[next], out.set = true, true
				}
			}
			break
		}
		b := bound[longest]
		if len(b.Right.Parts()) == 0 {
			break
		}
		named = len(b.Right.Parts()) + max(0, named-len(b.Left.Parts()))
		cur = strings.Join(b.Right.Parts(), "/") + strings.TrimPrefix(cur, longest)
		if !b.Right.Local() {
			depth--
			continue
		}
		if !b.Own && depth > 0 {
			depth--
		}
		id := t.sets[depth].id
		x := l.realms[id]
		if id != RootRealm && x == nil {
			break
		}
		all := l.allLocked()
		if at := l.leadLocked(x, strings.Split(cur, "/"), len(b.Right.Parts()), named, false); at.set {
			last := at.realm
			out.set = true
			for _, d := range all {
				switch {
				case d.closing:
				case d.parent == last:
					names := d.serves()
					if d.isDaemon() {
						// A stopped daemon keeps its path, and one that is
						// starting has none yet.
						names = d.rec.Serve
						if l.launching[d] {
							names = nil
						}
					}
					for _, name := range names {
						found[name] = true
					}
				case d.isDaemon() && d != last || len(d.serves()) > 0:
					// Each realm on the way down to a server is a set.
					for r := d.parent; r != nil; r = r.parent {
						if r.parent == last {
							found[r.part] = true
						}
					}
				}
			}
			if last != nil {
				for _, name := range slices.Concat(last.heldServe, last.heldLocal) {
					found[name] = true
				}
			}
		}
		break
	}
	out.parts = slices.Sorted(maps.Keys(found))
	return out
}

// lister is one answer's view of the paths of a realm.
type lister struct {
	m *Realm
	l *Linker
	h *heldSet
}

func (s lister) list(key string) set {
	s.l.mu.Lock()
	defer s.l.mu.Unlock()
	// A bind that is below a server leads nowhere, and so to no set.
	if _, _, _, hidden := s.l.hiddenLocked(s.h.tree().route(key)); hidden {
		return set{}
	}
	var parts []string
	if key != "" {
		parts = strings.Split(key, "/")
	}
	return s.l.listLocked(s.h, parts)
}

// serverPaths returns the paths of GET / of the realm: each server that the
// binds keys reach, and each bind that leads to nothing, sorted, at most
// maxListed, and whether the list is cut.
func (s lister) serverPaths(keys []string) ([]string, bool) {
	held := map[string]bool{}
	for _, key := range keys {
		held[key] = true
	}
	found := map[string]bool{}
	var expand func(key string, bind bool)
	expand = func(key string, bind bool) {
		if len(found) > maxListed || found[key] {
			return
		}
		f := s.m.find(strings.Split(key, "/"))
		server := f.kind == paths.Server && len(f.below) == 0
		if !server {
			if in := s.list(key); in.set {
				for _, part := range in.parts {
					// A bind below is an entry of its own.
					if p := key + "/" + part; !held[p] {
						expand(p, false)
					}
				}
				return
			}
		}
		// A path that goes on below a server is a bind of a lender, which
		// GET of the set lists too.
		if bind || f.kind != paths.NotFound {
			found[key] = true
		}
	}
	for _, key := range keys {
		expand(key, true)
	}
	out := slices.Sorted(maps.Keys(found))
	if len(out) > maxListed {
		return out[:maxListed], true
	}
	return out, false
}

// setEntry is one entry of the answer of GET of a set.
type setEntry struct {
	Service  string         `json:"service"`
	Protocol string         `json:"protocol,omitempty"`
	Set      bool           `json:"set,omitempty"`
	Error    *service.Error `json:"error,omitempty"`
}

// serveSet answers GET of the path key, which is the set in, with one entry
// for each part directly below it.
func (m *Realm) serveSet(w http.ResponseWriter, r *http.Request, s lister, key string, in set) {
	ctx, cancel := context.WithTimeout(r.Context(), m.describeTimeout)
	defer cancel()
	var fetches sync.WaitGroup
	if !m.place(ctx) {
		writeError(w, http.StatusServiceUnavailable, service.Unavailable, "the realm is answering other requests for descriptions")
		return
	}
	defer m.free(&fetches)
	entries := []setEntry{}
	var servers []string
	var at []int
	for _, part := range in.parts {
		p := key + "/" + part
		f := m.find(strings.Split(p, "/"))
		switch {
		case f.kind == paths.Server && len(f.below) == 0:
		case s.list(p).set:
			entries = append(entries, setEntry{Service: "/" + p, Set: true})
			continue
		case f.kind == paths.NotFound:
			continue
		}
		servers, at = append(servers, p), append(at, len(entries))
		entries = append(entries, setEntry{Service: "/" + p})
	}
	for i, d := range m.describeAll(ctx, r.Context(), &fetches, servers, m.targets(servers), nil) {
		var e struct {
			Protocol string         `json:"protocol"`
			Error    *service.Error `json:"error"`
		}
		json.Unmarshal(d.entry, &e)
		entries[at[i]].Protocol, entries[at[i]].Error = e.Protocol, e.Error
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(struct {
		Entries []setEntry `json:"entries"`
	}{entries})
	w.Header().Set("Content-Type", "application/json")
	w.Write(buf.Bytes())
}
