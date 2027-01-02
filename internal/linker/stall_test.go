package linker

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/service"
)

// These tests hold what the checks of a Bind cost in trees that they can walk
// too much, each small enough to run with the suite.

// manySetNames gives four names of the set /set, each bound to to.
func manySetNames(to string) binds {
	var out binds
	for i := range 4 {
		out = append(out, [2]string{fmt.Sprintf("/set/k%d", i), to})
	}
	return out
}

// Each realm of a chain has four names of one set of the realm above, so the
// paths to a bind that x gets grow four times at each realm. A check that lists
// them holds l.mu for seconds and allocates GBs in it. The task beside the
// chain reaches nothing that changes, so the change is taken.
func TestAChangeAboveManyPathsOfRunningTasksCostsLittle(t *testing.T) {
	d := newDaemonTest(t, func(c *Config) { c.MaxRealms = 511 })
	newNamed(t, d.root, `{"name":"x","bind":{"/set/p":"/sys","/q":"/sys"}}`)
	newNamed(t, d.root, `{"name":"x/e","bind":{"/q":"/q"}}`)
	spawnIn(t, d.root, `{"realm":"x/e","image":"img"}`)
	name, to := "x", "/set/p"
	for range 12 {
		name += "/d"
		newNamed(t, d.root, `{"name":"`+name+`","bind":`+manySetNames(to).String()+`}`)
		to = "/set"
	}
	const add, remove = `{"realm":"x","bind":{"/set/p/new":"/sys"}}`, `{"realm":"x","unbind":{"bind":["/set/p/new"]}}`
	costs(t, d.l, d.root, add)
	costs(t, d.l, d.root, remove)
	spawnIn(t, d.root, `{"realm":"`+name+`","image":"img"}`)
	wantCodeOf(t, mustCall(t, d.root, "POST", "/sys/realm/Bind", add), http.StatusBadRequest, service.InvalidArgument)
}

// A realm does not reach a bind that x adds or takes away when a longer bind of
// a realm between takes its path first, here the bind of x that was there
// before. Its task does not hold the change. The task of a realm whose path
// takes the bind does.
func TestALongerBindFarAboveTakesThePathOfATask(t *testing.T) {
	d := newDaemonTest(t)
	newNamed(t, d.root, `{"name":"x","bind":{"/a/deep":"/sys"}}`)
	newNamed(t, d.root, `{"name":"x/p","bind":{"/k":"/a"}}`)
	newNamed(t, d.root, `{"name":"x/p/q","bind":{"/m":"/k/deep"}}`)
	spawnIn(t, d.root, `{"realm":"x/p/q","image":"img"}`)
	const add, remove = `{"realm":"x","bind":{"/a":"/sys"}}`, `{"realm":"x","unbind":{"bind":["/a"]}}`
	callOK(t, d.root, "/sys/realm/Bind", add)
	callOK(t, d.root, "/sys/realm/Bind", remove)
	spawnIn(t, d.root, `{"realm":"x/p","image":"img"}`)
	a := mustCall(t, d.root, "POST", "/sys/realm/Bind", add)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	if !strings.Contains(messageOf(a), " runs in the realm x/p: ") {
		t.Errorf("the refusal is %s, want one that names the task of x/p", a.body)
	}
}

// Each locked realm below a chain takes paths that each realm of the chain puts
// further down. A check that walks up once from each locked realm holds l.mu
// for seconds and allocates GBs. The change alters nothing that a locked realm
// reaches, so it is taken. The answer of a Bind allocates much in this tree, so
// the bound is on what a change that walks allocates beyond one that does not.
func TestAChangeAboveManyLockedRealmsCostsLittle(t *testing.T) {
	const depth, locked, most = 11, 60, 100 << 20
	tree := treeGrowingPaths()
	f := &lockFixture{daemonTest: newDaemonTest(t, keyFile(t, storeKey), func(c *Config) { c.MaxRealms = 511 })}
	initStore(t, f.root)
	f.make("s", `,"serve":["s"]`)
	callOK(t, f.root, "/sys/realm/Bind", `{"bind":{"/sv":"./a/s"}}`)
	newWords(t, f.root, `{"name":"top","bind":["/sys/realm","/sys/task","/sv"]}`, "img")
	task := socketCallerWithin(socketOf(f.dir, spawnIn(t, f.root, `{"realm":"top","image":"img"}`)), mostWait)
	name := "x"
	newNamed(t, task, `{"name":"x","images":{"img":"img"},"bind":`+tree.top.String()+`}`)
	for i := range depth {
		name += "/d"
		newNamed(t, task, `{"name":"`+name+`","images":{"img":"img"},"bind":`+tree.mid(i+1).String()+`}`)
	}
	for n := range locked {
		realm := fmt.Sprintf("%s/w%d", name, n)
		newNamed(t, task, `{"name":"`+realm+`","images":{"img":"img"},"bind":`+tree.leaf(n).String()+`}`)
		f.lockBelow(t, "top/"+realm, daemonStopped)
	}
	bound := costsWithin(t, f.l, task, `{"realm":"x","env":{"A":"b"}}`, mostBytes) + most
	costsWithin(t, f.l, task, `{"realm":"x","bind":{"/added":"/sys"}}`, bound)
	costsWithin(t, f.l, task, `{"realm":"x","unbind":{"bind":["/added"]}}`, bound)
}

// A whole subtree that arrives at a node covers each part below it, so the node
// keeps none, in either order. Many realms add to one node: a node that keeps
// its parts is walked again at each add, and the time grows with their square.
func TestAWholeSubtreeLeavesNoPartBelow(t *testing.T) {
	parts := func() *pathSet {
		s := &pathSet{}
		s.at([]string{"a", "b"}).add(&pathSet{in: true})
		return s
	}
	whole := func() *pathSet { return &pathSet{in: true} }
	s, o := parts(), parts()
	s.add(whole())
	w := whole()
	w.add(o)
	for _, got := range []*pathSet{s, w} {
		if !got.in || len(got.below) != 0 {
			t.Errorf("the union with a whole subtree is %+v, want the subtree with no part below", got)
		}
	}
}

// Each realm of a chain has many names of one set, and holds the volume service
// and the realm service at as many paths as the Linker keeps. A check that
// follows each path from the root holds l.mu for seconds and allocates GBs.
func TestAChangeDeepBelowManyNamesOfTheVolumeServiceCostsLittle(t *testing.T) {
	d := newDaemonTest(t)
	newNamed(t, d.root, `{"name":"x","bind":{"/set/v":"/sys/volume","/set/r":"/sys/realm"}}`)
	var names binds
	for i := range 64 {
		names = append(names, [2]string{fmt.Sprintf("/set/k%02d", i), "/set"})
	}
	name := "x"
	for range 8 {
		name += "/d"
		newNamed(t, d.root, `{"name":"`+name+`","bind":`+names.String()+`}`)
	}
	costs(t, d.l, d.root, `{"realm":"`+name+`","bind":{"/added":"/set"}}`)
	costs(t, d.l, d.root, `{"realm":"`+name+`","unbind":{"bind":["/added"]}}`)
}

// A set with the whole of a subtree but for a hole of its own arrives at a node
// that has another. The union has each part, so the node keeps no part of the
// sets before: what an add walks does not grow with their count.
func TestASubtreeWithAHoleLeavesNoPartOfTheSetsBefore(t *testing.T) {
	kept := func(sets int) int {
		s := &pathSet{}
		for i := range sets {
			s.add(&pathSet{in: true, below: map[string]*pathSet{fmt.Sprintf("k%d", i): {}}})
		}
		return len(s.below)
	}
	if few, many := kept(10), kept(10000); many > few {
		t.Errorf("the node keeps %d parts after 10000 sets and %d after 10, want no more", many, few)
	}
}

// Each leaf below a chain runs a task, or a daemon, and one of them reaches the
// bind that x adds or takes away: the one with the greatest id, so a refusal
// asks of it last. A check that walks once for each realm until one reaches
// allocates GBs in a tree that is larger still. The bound on the refused removal
// is on what it allocates beyond the removal that is taken while no realm
// reaches. No name or bind below /a leads to the bind that the add makes, and a
// walk that still follows them allocates hundreds of MBs, as the taken add
// does: the bound on the refused add is fixed. Once the leaf with the least id
// reaches too, the refusal names that one.
func TestARefusalBelowManyRealmsThatReachNothingCostsLittle(t *testing.T) {
	const depth, leaves, most, mostAdd = 6, 60, 100 << 20, 30 << 20
	var mid binds
	long := deepParts(29)
	for i := range 124 {
		mid = append(mid, [2]string{fmt.Sprintf("/a%d%s", i, long), fmt.Sprintf("/g/b%d%s", i, long)})
	}
	mid = append(mid, [2]string{"/g", "/g"})
	chain := append(mid[:len(mid):len(mid)], [2]string{"/z", "/z"})
	const add, remove = `{"realm":"x","bind":{"/z/new":"/sys"}}`, `{"realm":"x","unbind":{"bind":["/z/two"]}}`
	for _, what := range []string{"task", "daemon"} {
		t.Run(what, func(t *testing.T) {
			d := newDaemonTest(t, func(c *Config) { c.MaxRealms = 511 })
			newNamed(t, d.root, `{"name":"e"}`)
			newNamed(t, d.root, `{"name":"x","bind":{"/g":"./e","/z":"/sys","/z/two":"/sys"}}`)
			name := "x"
			for range depth {
				name += "/d"
				newNamed(t, d.root, `{"name":"`+name+`","bind":`+chain.String()+`}`)
			}
			var least, last, first, reaching string
			for n := range leaves {
				realm := fmt.Sprintf("%s/w%d", name, n)
				newNamed(t, d.root, `{"name":"`+realm+`","bind":`+mid.String()+`}`)
				var id string
				if what == "task" {
					id = spawnIn(t, d.root, `{"realm":"`+realm+`","image":"img"}`)
				} else {
					id = callOK(t, d.root, taskSvc+"/NewDaemon", `{"name":"n","realm":"`+realm+`","image":"img","args":["run"]}`)["id"].(string)
					d.starts(n + 1)
				}
				if least == "" || id < least {
					least, first = id, realm
				}
				if id > last {
					last, reaching = id, realm
				}
			}
			costs(t, d.l, d.root, add)
			callOK(t, d.root, "/sys/realm/Bind", `{"realm":"x","unbind":{"bind":["/z/new"]}}`)
			removed := costsWithin(t, d.l, d.root, remove, mostBytes)
			callOK(t, d.root, "/sys/realm/Bind", `{"realm":"x","bind":{"/z/two":"/sys"}}`)
			callOK(t, d.root, "/sys/realm/Bind", `{"realm":"`+reaching+`","bind":{"/r":"/z"}}`)
			for body, bound := range map[string]uint64{add: mostAdd, remove: removed + most} {
				_, a := costsAnswer(t, d.l, d.root, body, http.StatusBadRequest, bound)
				wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
				if !strings.Contains(messageOf(a), " runs in the realm "+reaching+": ") {
					t.Errorf("the refusal is %s, want one that names the %s of %s", a.body, what, reaching)
				}
			}
			callOK(t, d.root, "/sys/realm/Bind", `{"realm":"`+first+`","bind":{"/r":"/z"}}`)
			for _, body := range []string{add, remove} {
				a := mustCall(t, d.root, "POST", "/sys/realm/Bind", body)
				wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
				if !strings.Contains(messageOf(a), " runs in the realm "+first+": ") {
					t.Errorf("the refusal is %s, want one that names the %s of %s", a.body, what, first)
				}
			}
		})
	}
}

// A path grows at each realm below binds that put it further down, far past
// each left side of the realm. A check that looks up each prefix of such a path
// costs the square of its length, and holds l.mu for seconds.
func TestATakenPathCostsNoMoreThanTheLongestLeftSide(t *testing.T) {
	// A map of this size hashes each key that it looks up.
	r := &paths.Realm{ByLeft: map[string]paths.Bind{"a/b": {Right: parsePath("/sys")}}}
	for i := range 64 {
		r.ByLeft[fmt.Sprintf("a/b%d", i)] = paths.Bind{Right: parsePath("/sys")}
	}
	key := "a" + strings.Repeat("/p", 1<<20)
	start := time.Now()
	if takenBelow(r, "a", key, longestLeft(r)) {
		t.Error("the path is taken, want not: no left side is on it")
	}
	if took := time.Since(start); took > mostHold {
		t.Errorf("one path of %d bytes took %v, want at most %v", len(key), took, mostHold)
	}
	if !takenBelow(r, "a", "a/b63/c", longestLeft(r)) {
		t.Error("the bind of a/b63, the longest left side, does not take a/b63/c, want taken")
	}
}

// Each realm below x has many long binds below /k, and a path of each realm
// with a task takes the bind of /k that x adds. To ask of each long bind
// whether the change puts it below a server costs far more than the walk to x,
// and a check that asks before it arrives there allocates hundreds of MBs. The
// walk from one realm answers here, so a check that walks from all of them
// costs more than the bound too.
func TestARefusalOfABindAboveManyLongBindsCostsLittle(t *testing.T) {
	const depth, leaves, most = 6, 20, 10 << 20
	d := newDaemonTest(t)
	newNamed(t, d.root, `{"name":"e"}`)
	newNamed(t, d.root, `{"name":"x","bind":{"/k/one":"/sys","/m":"./e"}}`)
	mid := binds{{"/k", "/k"}, {"/m", "/m"}}
	long := deepParts(29)
	for i := range 60 {
		mid = append(mid, [2]string{fmt.Sprintf("/k/a%d%s", i, long), fmt.Sprintf("/m/b%d%s", i, long)})
	}
	name := "x"
	for range depth {
		name += "/d"
		newNamed(t, d.root, `{"name":"`+name+`","bind":`+mid.String()+`}`)
	}
	for n := range leaves {
		realm := fmt.Sprintf("%s/w%d", name, n)
		newNamed(t, d.root, `{"name":"`+realm+`","bind":`+mid.String()+`}`)
		spawnIn(t, d.root, `{"realm":"`+realm+`","image":"img"}`)
	}
	_, a := costsAnswer(t, d.l, d.root, `{"realm":"x","bind":{"/k":"/sys"}}`, http.StatusBadRequest, most)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
}
