package top

import (
	"context"
	"encoding/json"
	"maps"
	"math/rand/v2"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/find"
)

// words are the parts of the names of a random tree: realms, served names and
// binds share them, so that they meet.
var words = []string{"a", "b", "s"}

// randomTree makes a tree of realms with daemons, tasks and binds from r, and
// returns the realms, and the served names that it made, by the server's path. A
// call that the Linker refuses changes nothing.
func (f *realLinker) randomTree(t *testing.T, r *rand.Rand) ([]string, map[string]servedName) {
	t.Helper()
	try := func(endpoint string, in map[string]any) bool {
		body, _ := json.Marshal(in)
		return f.status(endpoint, string(body)) == 200
	}
	word := func() string { return words[r.IntN(len(words))] }
	f.call(t, "/sys/realm/Bind", `{"images":{"img":"localhost/img"}}`)
	system := map[string]string{"/sys/realm": "/sys/realm", "/sys/task": "/sys/task"}
	realms := []string{""}
	for range 7 {
		name := path.Join(realms[r.IntN(len(realms))], word())
		if try("/sys/realm/New", map[string]any{"name": name, "images": map[string]string{"img": "img"}, "bind": system}) {
			realms = append(realms, name)
		}
	}
	// served are the local paths of the served names, by the realm that has them.
	served := map[string][]string{}
	made := map[string]servedName{}
	for i := range 6 {
		realm := realms[r.IntN(len(realms))]
		name := word()
		in := map[string]any{"realm": realm, "image": "img", "serve": []string{name}, "local": r.IntN(2) == 0}
		endpoint, by := "/sys/task/Spawn", "task"
		if i%2 == 0 {
			endpoint, by = "/sys/task/NewDaemon", "daemon"
			in["name"], in["args"] = "d"+string(rune('a'+i)), []string{"run"}
		}
		if try(endpoint, in) {
			served[realm] = append(served[realm], name)
			made[path.Join("/", realm, name)] = servedName{name, by, in["local"] == true}
		}
	}
	// left are the names that a realm holds by a bind.
	left := map[string][]string{}
	bind := func(realm, from, to string) {
		if try("/sys/realm/Bind", map[string]any{"realm": realm, "bind": map[string]string{from: to}}) {
			left[realm] = append(left[realm], from)
		}
	}
	// local returns a local path of the realm, which goes down to a realm or to
	// a served name.
	local := func(realm string) string {
		var to []string
		for _, below := range realms {
			rest, ok := below, below != ""
			if realm != "" {
				rest, ok = strings.CutPrefix(below, realm+"/")
			}
			if !ok {
				continue
			}
			to = append(to, "./"+rest)
			for _, n := range served[below] {
				to = append(to, "./"+path.Join(rest, n), "./"+path.Join(rest, n))
			}
		}
		for _, n := range served[realm] {
			to = append(to, "./"+n, "./"+n)
		}
		if len(to) == 0 {
			return ""
		}
		return to[r.IntN(len(to))]
	}
	// The binds of a realm are made before those of the realms below it, which
	// take them further.
	slices.SortStableFunc(realms, func(a, b string) int { return strings.Count("/"+a, "/") - strings.Count("/"+b, "/") })
	for _, realm := range realms {
		parent := path.Dir(realm)
		if parent == "." {
			parent = ""
		}
		for range 5 {
			from := "/" + word()
			if r.IntN(3) == 0 {
				from += "/" + word()
			}
			to := ""
			switch {
			case realm == "" && r.IntN(5) == 0:
				to = "/anthropic"
			case realm == "" || r.IntN(3) == 0:
				to = local(realm)
			case len(left[parent]) == 0 || r.IntN(8) == 0:
				to = "/anthropic"
			default:
				to = left[parent][r.IntN(len(left[parent]))]
				switch above, _ := path.Split(to); {
				case r.IntN(4) == 0:
					to += "/" + word()
				case r.IntN(4) == 0 && above != "/":
					to = path.Clean(above)
				}
			}
			if to != "" {
				bind(realm, from, to)
			}
		}
	}
	return realms, made
}

// status returns the status of a call of the root.
func (f *realLinker) status(endpoint, body string) int {
	w := httptest.NewRecorder()
	f.l.Root().ServeHTTP(w, httptest.NewRequest("POST", endpoint, strings.NewReader(body)))
	return w.Code
}

// reached is where a path of a realm leads: the server, "set" or "", and what
// follows the server.
type reached struct{ server, rest string }

// oracle is what a socket's Explain says of each path of the realms: each bind,
// and each path of up to 3 words below a bind of a set.
type oracle struct {
	c      *client
	listed map[string]bool
	paths  map[[2]string]reached
	// above counts the answers that are a set from above the caller, and
	// twoParts the names of Show that are two words and lead somewhere.
	above, twoParts int
}

func (o *oracle) explain(t *testing.T, realm, p string) reached {
	t.Helper()
	in := map[string]any{"path": "/" + p}
	if realm != "" {
		in["realm"] = realm
	}
	var e explained
	if err := o.c.sys(context.Background(), find.Realm, "Explain", in, &e); err != nil {
		return reached{}
	}
	switch {
	case e.End == "set":
		return reached{server: "set"}
	case e.End == "server" && e.Daemon == "" && e.Task == "":
		return reached{"^/" + e.Name, e.Rest}
	case e.End == "server":
		return reached{path.Join("/", e.Realm, e.Name), e.Rest}
	case e.End != "above":
		return reached{}
	}
	// The path leads above the caller: the longest listed name of the caller's
	// that it starts with is its server, and with none it is a set.
	at := "/" + p
	if n := len(e.Steps); n > 1 {
		at = e.Steps[n-2].Path
	}
	for q := at; q != "/"; q = path.Dir(q) {
		if o.listed[q] {
			return reached{"^" + q, strings.TrimPrefix(strings.TrimPrefix(at, q), "/")}
		}
	}
	o.above++
	return reached{server: "set"}
}

func newOracle(t *testing.T, socket string) *oracle {
	t.Helper()
	o := &oracle{c: newClient(socket), listed: map[string]bool{}, paths: map[[2]string]reached{}}
	t.Cleanup(o.c.http.CloseIdleConnections)
	snap, err := o.c.lists(context.Background(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if snap.self != "" {
		for _, s := range snap.services {
			o.listed[find.URL(s.name)] = true
		}
	}
	names := []string{""}
	for _, r := range snap.realms {
		names = append(names, r.Name)
	}
	var tails []string
	for _, a := range append([]string{"anthropic", "realm", "task", "sys"}, words...) {
		tails = append(tails, a)
		for _, b := range append([]string{"realm", "task"}, words...) {
			tails = append(tails, a+"/"+b)
			for _, c := range words {
				tails = append(tails, a+"/"+b+"/"+c)
			}
		}
	}
	for _, realm := range names {
		in := map[string]any{}
		if realm != "" {
			in["realm"] = realm
		}
		var rs realmShow
		if err := o.c.sys(context.Background(), find.Realm, "Show", in, &rs); err != nil {
			t.Fatal(err)
		}
		for _, e := range rs.Services {
			name := strings.TrimPrefix(e.Name, "/")
			to := o.explain(t, realm, name)
			o.paths[[2]string{realm, name}] = to
			if to.server != "" && strings.Contains(name, "/") && !strings.HasPrefix(name, "sys/") {
				o.twoParts++
			}
			if to.server != "set" {
				continue
			}
			for _, tail := range tails {
				p := name + "/" + tail
				if to := o.explain(t, realm, p); to.server != "" && to.server != "set" {
					o.paths[[2]string{realm, p}] = to
				}
			}
		}
	}
	// A path that only follows a shorter one into its server is no holder.
	for k, to := range o.paths {
		for above := path.Dir(k[1]); to.rest != "" && above != "."; above = path.Dir(above) {
			if o.paths[[2]string{k[0], above}].server == to.server {
				delete(o.paths, k)
				break
			}
		}
	}
	return o
}

// compare checks "held by" of each server against the oracle, and returns the
// servers with their holders. host, when it is
// not nil, is the oracle of the host for a task of the realm base.
func (o *oracle) compare(t *testing.T, tree string, host *oracle, base string) map[string][]string {
	t.Helper()
	want := map[string][]string{}
	for k, to := range o.paths {
		if to.server != "" && to.server != "set" {
			want[to.server] = append(want[to.server], k[0]+" "+k[1])
		}
	}
	for _, server := range slices.Sorted(maps.Keys(want)) {
		s, err := o.c.readSides(context.Background(), "", func(*sides) []string { return []string{server} })
		if err != nil {
			t.Fatal(err)
		}
		if s.missing != 0 {
			t.Errorf("%s: %d realms missing", tree, s.missing)
		}
		got := map[string]bool{}
		// What the host's Explain says of the holders: one server.
		one := map[string]bool{}
		for _, h := range s.holders(server) {
			if host != nil {
				one[host.explain(t, path.Join(base, h.realm), h.path).server] = true
			}
			got[h.realm+" "+h.path] = true
			// Explain takes each holder to the server, and to the part of it
			// that the line shows.
			to := o.explain(t, h.realm, h.path)
			below := ""
			if to.rest != "" {
				below = path.Join(to.server, to.rest)
			}
			if to.server != server || h.below != below {
				t.Errorf("%s: %s is held by %q → %q: Explain gives %q and %q", tree, server, h.realm+" "+h.path, h.below, to.server, to.rest)
			}
		}
		if len(one) > 1 {
			t.Errorf("%s: the holders of %s lead to %q at the host", tree, server, slices.Sorted(maps.Keys(one)))
		}
		for _, h := range want[server] {
			if !got[h] {
				t.Errorf("%s: %s is not held by %q", tree, server, h)
			}
		}
		o.compareBounded(t, tree, server, s)
	}
	return want
}

// compareBounded reads the holders of the server again with lower bounds. Each
// read gives what the whole read gave, or says that it is not whole, and names
// no holder that the whole read lacks.
func (o *oracle) compareBounded(t *testing.T, tree, server string, whole *sides) {
	t.Helper()
	all := len(whole.asked)
	for _, bound := range []int{all / 2, all} {
		old := maxAsks
		maxAsks = bound
		s, err := o.c.readSides(context.Background(), "", func(*sides) []string { return []string{server} })
		maxAsks = old
		if err != nil {
			t.Fatal(err)
		}
		if len(s.asked) > bound {
			t.Errorf("%s: %s with the bound %d: %d asks", tree, server, bound, len(s.asked))
		}
		said := strings.HasPrefix(s.note(), "not whole: ")
		if said != (bound < all) {
			t.Errorf("%s: %s with the bound %d of %d: the note is %q", tree, server, bound, all, s.note())
		}
		got, want := s.holders(server), whole.holders(server)
		if !said && !slices.Equal(got, want) {
			t.Errorf("%s: %s with the bound %d is held by %q, want %q", tree, server, bound, got, want)
		}
		for _, h := range got {
			if !slices.Contains(want, h) {
				t.Errorf("%s: %s with the bound %d is held by %q, which the whole read lacks", tree, server, bound, h)
			}
		}
	}
}

// treeSeeds returns the seeds of the trees. SEALAB_PROP_SEED runs the one tree
// of that seed, and SEALAB_PROP_CASES the trees of the seeds from 1 to that
// number. chosen says that neither is set: the seeds are then few, for a short
// run, and together they make each kind of tree.
func treeSeeds(t *testing.T) (seeds []uint64, chosen bool) {
	t.Helper()
	if s := os.Getenv("SEALAB_PROP_SEED"); s != "" {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return []uint64{n}, false
	}
	if s := os.Getenv("SEALAB_PROP_CASES"); s != "" {
		cases, err := strconv.Atoi(s)
		if err != nil {
			t.Fatal(err)
		}
		for i := range cases {
			seeds = append(seeds, uint64(i)+1)
		}
		return seeds, false
	}
	return []uint64{169, 326}, true
}

// treeKinds are what the chosen trees must hold, each at least once, to say
// something.
var treeKinds = []string{
	"server at the host", "server at a task",
	"server of a daemon", "server of a task", "service of the host", "server from above a task",
	"local name", "name of a realm and of a service", "server with no holder",
	"set", "set from above a task", "bind below a server", "name of two words",
}

// count adds the kinds of one tree at the host's socket, whose oracle is o and
// whose servers with holders are held.
func (o *oracle) count(kinds map[string]int, held map[string][]string, realms []string, made map[string]servedName) {
	kinds["server at the host"] += len(held)
	kinds["name of two words"] += o.twoParts
	for server := range held {
		if strings.HasPrefix(server, "^") {
			kinds["service of the host"]++
		}
	}
	for server, n := range made {
		if held[server] == nil {
			kinds["server with no holder"]++
			continue
		}
		kinds["server of a "+n.by]++
		if n.local {
			kinds["local name"]++
		}
		if slices.Contains(realms, strings.TrimPrefix(server, "/")) {
			kinds["name of a realm and of a service"]++
		}
	}
	for _, to := range o.paths {
		switch {
		case to.server == "set":
			kinds["set"]++
		case to.server != "" && to.rest != "":
			kinds["bind below a server"]++
		}
	}
}

// "held by" agrees with Explain on random trees, from the host's socket and
// from the socket of a task.
func TestHeldByAgreesWithExplainOnRandomTrees(t *testing.T) {
	seeds, chosen := treeSeeds(t)
	kinds := map[string]int{}
	for _, seed := range seeds {
		// The Linker, the sockets and the clients of a tree end with it.
		t.Run("seed "+strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Cleanup(func() {
				if t.Failed() {
					t.Logf("run this tree again: SEALAB_PROP_SEED=%d go test -run 'TestHeldByAgreesWithExplainOnRandomTrees$' ./internal/top/", seed)
				}
			})
			f := newRealLinker(t)
			realms, made := f.randomTree(t, rand.New(rand.NewPCG(seed, 1)))
			tree := "tree " + strconv.FormatUint(seed, 10)
			host := newOracle(t, f.root)
			host.count(kinds, host.compare(t, tree, nil, ""), realms, made)
			// A task of the first realm below the root.
			if len(realms) > 1 {
				id := f.call(t, "/sys/task/Spawn", `{"realm":"`+realms[1]+`","image":"img"}`)["id"].(string)
				task := newOracle(t, filepath.Join(f.realm, id, "sealab.sock"))
				kinds["set from above a task"] += task.above
				held := task.compare(t, tree+" from a task", host, realms[1])
				kinds["server at a task"] += len(held)
				for server := range held {
					if strings.HasPrefix(server, "^") {
						kinds["server from above a task"]++
					}
				}
			}
		})
		if t.Failed() {
			return
		}
	}
	for _, k := range treeKinds {
		t.Logf("%4d %s", kinds[k], k)
		if chosen && kinds[k] == 0 {
			t.Errorf("the trees hold no %s", k)
		}
	}
}
