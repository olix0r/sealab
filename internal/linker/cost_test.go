package linker

import (
	"fmt"
	"net/http"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

// These tests make large trees of realms, and check what one change of the
// realm at the top costs: how long it holds l.mu, and what the call allocates,
// with the answer. The trees need a cap of 511 live realms and tasks, more than
// the default. The trees take minutes to build, and the answers of most of them
// are larger than mostBytes, so all but one test run only when costTrees is
// set:
//
//	SEALAB_COST_TREES=1 go test -run 'TestTheCostOfAChangeAbove' -timeout 2h -v ./internal/linker/
//
// Run them alone: another load changes the times.

// costTrees is the variable that runs the tests of this file.
const costTrees = "SEALAB_COST_TREES"

func skipCostTrees(t *testing.T) {
	t.Helper()
	if os.Getenv(costTrees) == "" {
		t.Skipf("set %s to run the trees: they take an hour", costTrees)
	}
}

// The most that one change may cost.
const (
	mostHold  = time.Second
	mostBytes = 1000 << 20
	// mostWait is the most that a test waits for the answer to a change.
	mostWait = time.Minute
)

// costSide is the count of bytes after the first "/" of a long side.
const costSide = 256

// binds is the binds of a realm, in order.
type binds [][2]string

func (b binds) String() string {
	out := make([]string, len(b))
	for i, v := range b {
		out[i] = fmt.Sprintf("%q:%q", v[0], v[1])
	}
	return "{" + strings.Join(out, ",") + "}"
}

// longSide is a side of a bind below /s of 32 parts and costSide bytes after the
// first "/".
func longSide(i int) string {
	head := "s/" + strings.Repeat("ppppppp/", 30) + "k"
	return fmt.Sprintf("/%s%0*d", head, costSide-len(head), i)
}

const (
	// costDepth is the length of the chain of a tree.
	costDepth = 13
	// costLeaves is the count of the realms below the chain.
	costLeaves = 239
)

// costTree is a Linker with a tree of realms: x with top; below it a chain of
// depth realms, the realm at depth d with mid(d); and below the last of them
// leaves realms, each with leaf(n). The daemon s serves, and the root binds it
// at /sv.
type costTree struct {
	top    binds
	depth  int
	mid    func(d int) binds
	leaves int
	leaf   func(n int) binds
}

func (tree *costTree) build(t *testing.T) *daemonTest {
	t.Helper()
	opts := []func(*Config){func(c *Config) { c.MaxRealms = 511 }}
	d := newDaemonTest(t, opts...)
	d.make("s", `,"serve":["s"]`)
	callOK(t, d.root, "/sys/realm/Bind", `{"bind":{"/sv":"./a/s"}}`)
	name := "x"
	newNamed(t, d.root, `{"name":"x","bind":`+tree.top.String()+`}`)
	for i := 1; i <= tree.depth; i++ {
		name += "/d"
		newNamed(t, d.root, `{"name":"`+name+`","bind":`+tree.mid(i).String()+`}`)
	}
	for n := range tree.leaves {
		newNamed(t, d.root, fmt.Sprintf(`{"name":"%s/w%d","bind":%s}`, name, n, tree.leaf(n).String()))
	}
	return d
}

// costs makes the Bind of body, which must answer 200, and fails the test when
// it holds l.mu longer than mostHold or allocates more than mostBytes.
func costs(t *testing.T, l *Linker, c caller, body string) {
	t.Helper()
	costsWithin(t, l, c, body, mostBytes)
}

// costsWithin is costs with the most bytes that the call allocates. It returns
// the bytes that the call allocated.
func costsWithin(t *testing.T, l *Linker, c caller, body string, bytes uint64) uint64 {
	t.Helper()
	made, _ := costsAnswer(t, l, c, body, http.StatusOK, bytes)
	return made
}

// costsAnswer is costsWithin for a Bind that must answer status. It returns the
// answer too.
func costsAnswer(t *testing.T, l *Linker, c caller, body string, status int, bytes uint64) (uint64, answer) {
	t.Helper()
	most := mostHold
	if raceDetector {
		most *= 10
	}
	stop, worst := make(chan struct{}), make(chan time.Duration)
	go func() {
		var out time.Duration
		for {
			select {
			case <-stop:
				worst <- out
				return
			default:
			}
			start := time.Now()
			l.mu.Lock()
			l.mu.Unlock()
			out = max(out, time.Since(start))
			time.Sleep(100 * time.Microsecond)
		}
	}()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	answered := make(chan answer, 1)
	go func() {
		a, err := c("POST", "/sys/realm/Bind", body)
		if err != nil {
			a = answer{body: []byte(err.Error())}
		}
		answered <- a
	}()
	var got answer
	select {
	case a := <-answered:
		got = a
		if a.status != status {
			t.Fatalf("%.60s: answer %d %s", body, a.status, a.body)
		}
		t.Logf("%.60s: the answer is %d bytes", body, len(a.body))
	case <-time.After(mostWait):
		t.Fatalf("%.60s: no answer in %v", body, mostWait)
	}
	took := time.Since(start)
	runtime.ReadMemStats(&after)
	close(stop)
	held := <-worst
	made := after.TotalAlloc - before.TotalAlloc
	t.Logf("%.60s: l.mu %v, call %v, %d MB", body, held.Round(time.Millisecond), took.Round(time.Millisecond), made>>20)
	if held > most {
		t.Errorf("%.60s held l.mu for %v, want at most %v", body, held, most)
	}
	if made > bytes {
		t.Errorf("%.60s allocated %d MB, want at most %d", body, made>>20, bytes>>20)
	}
	return made, got
}

// each is the tree whose realms of the chain, and whose leaves, all have b.
func each(top, b binds) *costTree {
	return &costTree{top: top, depth: costDepth, mid: func(int) binds { return b }, leaves: costLeaves, leaf: func(int) binds { return b }}
}

// Many names of one server, each as long as a side can be.
func treeLongNames() *costTree {
	var top, all binds
	for i := range 127 {
		top = append(top, [2]string{longSide(i), "/sys/realm"})
		all = append(all, [2]string{longSide(i), longSide(i)})
	}
	return each(top, all)
}

// Sets, each with a bind 31 parts below it.
func treeDeepBinds() *costTree {
	var top, all binds
	for i := range 42 {
		k, m := fmt.Sprintf("/k%d", i), fmt.Sprintf("/m%d", i)
		top = append(top, [2]string{k + "/one", "/sys/task"}, [2]string{m, "/sys/realm"})
		all = append(all, [2]string{k, k}, [2]string{k + strings.Repeat("/p", 31), m}, [2]string{m, m})
	}
	return each(top, all)
}

// Each leaf has long left sides of its own below a server.
func treeOwnDeepBinds() *costTree {
	top, mid := binds{{"/q", "/sv"}}, binds{{"/q", "/q"}}
	for i := range 63 {
		k := fmt.Sprintf("/k%d", i)
		top = append(top, [2]string{k + "/one", "/sys/task"})
		mid = append(mid, [2]string{k, k}, [2]string{k + strings.Repeat("/p", 31), fmt.Sprintf("/q/z%d", i)})
	}
	return &costTree{top: top, depth: costDepth, mid: func(int) binds { return mid }, leaves: costLeaves, leaf: func(n int) binds {
		out := binds{{"/q", "/q"}}
		for i := range 63 {
			k := fmt.Sprintf("/k%d", i)
			out = append(out, [2]string{k, k}, [2]string{fmt.Sprintf("%s/n%d%s", k, n, strings.Repeat("/p", 30)), fmt.Sprintf("/q/z%d", i)})
		}
		return out
	}}
}

// Each realm of the chain puts the paths below a bind 30 parts further down.
func treeGrowingPaths() *costTree {
	var top, mid, leaf binds
	for i := range 63 {
		s, b := fmt.Sprintf("/s/k%03d", i), fmt.Sprintf("/b%d", i)
		top = append(top, [2]string{s, "/sys/realm"}, [2]string{b, "/sv"})
		mid = append(mid, [2]string{b, b + strings.Repeat("/ppppppp", 30)})
		leaf = append(leaf, [2]string{fmt.Sprintf("/y/k%03d", i), b + "/z"}, [2]string{b, b})
	}
	mid, leaf = append(mid, [2]string{"/s", "/s"}), append(leaf, [2]string{"/y", "/s"})
	return &costTree{top: top, depth: costDepth, mid: func(int) binds { return mid }, leaves: costLeaves, leaf: func(int) binds { return leaf }}
}

// Each leaf has long right sides of its own below a set that the chain renames.
func treeRenamedSets() *costTree {
	deep := strings.Repeat("/ppppppp", 29)
	name := func(d int) string { return []string{"/g", "/h"}[d%2] }
	return &costTree{top: binds{{"/g/one", "/sys/realm"}, {"/s", "/sv"}}, depth: costDepth, mid: func(d int) binds {
		return binds{{name(d), name(d - 1)}, {"/s", "/s"}, {name(d) + deep + "/x", "/s"}}
	}, leaves: costLeaves, leaf: func(n int) binds {
		var out binds
		for i := range 128 {
			out = append(out, [2]string{fmt.Sprintf("/l%d", i), fmt.Sprintf("%s%s/z%d_%d", name(costDepth), deep, n, i)})
		}
		return out
	}}
}

// Trees as above that hold the volume service, so that the check of the volume
// service runs over their paths.
func treeVolumeLongNames() *costTree {
	var top, all binds
	for i := range 127 {
		to := "/sys/volume"
		if i%2 == 1 {
			to = "/sys/realm"
		}
		top = append(top, [2]string{longSide(i), to})
		all = append(all, [2]string{longSide(i), longSide(i)})
	}
	return each(top, all)
}

func treeVolumeDeepBinds() *costTree {
	var top, all binds
	for i := range 42 {
		k, m := fmt.Sprintf("/k%d", i), fmt.Sprintf("/m%d", i)
		top = append(top, [2]string{k + "/one", "/sys/volume"}, [2]string{m, "/sys/realm"})
		all = append(all, [2]string{k, k}, [2]string{k + strings.Repeat("/p", 31), m}, [2]string{m, m})
	}
	return each(top, all)
}

// Each leaf holds the volume service at one path of 63, the last: a longer
// bind of the leaf takes each path before it.
func treeVolumeTaken() *costTree {
	var top binds
	leaf := binds{{"/set", "/set"}, {"/r", "/r"}, {"/none", "/none"}}
	for i := range 63 {
		k := fmt.Sprintf("/set/k%02d", i)
		top = append(top, [2]string{k, "/sys/volume"})
		if i < 62 {
			leaf = append(leaf, [2]string{k, "/none"})
		}
	}
	top = append(top, [2]string{"/r", "/sys/realm"}, [2]string{"/none", "/sv"})
	mid := binds{{"/set", "/set"}, {"/r", "/r"}, {"/none", "/none"}}
	return &costTree{top: top, depth: costDepth, mid: func(int) binds { return mid }, leaves: costLeaves, leaf: func(int) binds { return leaf }}
}

// Each realm has two names of one set of the realm above, so the paths double
// at each level.
func treeTwoNames() *costTree {
	return &costTree{top: binds{{"/set/p", "/sys"}}, depth: costDepth, mid: func(d int) binds {
		to := "/set"
		if d == 1 {
			to = "/set/p"
		}
		return binds{{"/set/a", to}, {"/set/b", to}}
	}, leaves: costLeaves, leaf: func(int) binds { return binds{{"/set/a", "/set"}, {"/set/b", "/set"}} }}
}

// x has 126 aliases of sys below /q, and below it a chain whose first realm
// binds three long paths to /q. In each leaf a longer bind takes most paths of
// a shorter one and puts them where no server is: below /J, which each realm of
// the chain binds to side(d).
func treeTakenPaths(leaves int, source string, side func(d int) string, more ...string) *costTree {
	var top binds
	for i := range 126 {
		top = append(top, [2]string{fmt.Sprintf("/q/k%03d", i), "/sys"})
	}
	top = append(top, [2]string{"/J", source})
	var leaf binds
	for i := range 4 * 29 {
		left := fmt.Sprintf("/x%d", i/29) + strings.Repeat("/p", i%29)
		to := "/s"
		if i%29 == 28 {
			to = "/J"
		}
		leaf = append(leaf, [2]string{left, to})
	}
	return &costTree{top: top, depth: 12, mid: func(d int) binds {
		out := binds{{"/s", "/s"}}
		if d == 1 {
			long := "/s" + strings.Repeat("/p", 28)
			out = binds{{long + "/a", "/q"}, {long + "/b", "/q"}, {long + "/c", "/q"}}
		}
		out = append(out, [2]string{"/J", side(d)})
		for _, left := range more {
			out = append(out, [2]string{left, "/J"})
		}
		return out
	}, leaves: leaves, leaf: func(int) binds { return leaf }}
}

func TestTheCostOfAChangeAboveALargeTree(t *testing.T) {
	skipCostTrees(t)
	var more []string
	for i := range 10 {
		more = append(more, fmt.Sprintf("/z%d", i))
	}
	for _, c := range []struct {
		name string
		tree func() *costTree
	}{
		{"long names of a server", treeLongNames},
		{"a bind deep below each set", treeDeepBinds},
		{"a bind of its own deep below each set", treeOwnDeepBinds},
		{"paths that grow up the chain", treeGrowingPaths},
		{"right sides below a set that the chain renames", treeRenamedSets},
		{"two names of one set at each level", treeTwoNames},
		{"volume at long names", treeVolumeLongNames},
		{"volume below deep binds", treeVolumeDeepBinds},
		{"volume at taken paths", treeVolumeTaken},
		{"taken paths", func() *costTree {
			return treeTakenPaths(8, "/sys/task", func(int) string { return "/J" })
		}},
		{"taken paths that grow", func() *costTree {
			return treeTakenPaths(20, "/sv", func(int) string { return "/J" + strings.Repeat("/ppppppp", 30) }, more...)
		}},
		{"taken paths of many parts that grow", func() *costTree {
			return treeTakenPaths(20, "/sv", func(d int) string {
				if d < 8 {
					return "/J"
				}
				return "/J" + strings.Repeat("/p", 30)
			}, more...)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := c.tree().build(t)
			for _, body := range []string{
				`{"realm":"x","env":{"A":"b"}}`,
				`{"realm":"x","bind":{"/added":"/sys"}}`,
				`{"realm":"x","unbind":{"bind":["/added"]}}`,
			} {
				costs(t, d.l, d.root, body)
			}
		})
	}
}

// taskTree is a tree of realms that a task of the realm top makes: x, below it a
// chain of 12 realms, and below the last of them leaves. It returns the Linker
// and the task.
func taskTree(t *testing.T, top string, x binds, mid func(d int) binds, leaves int, leaf func(n int) binds) (*Linker, caller) {
	t.Helper()
	d := newDaemonTest(t, func(c *Config) { c.MaxRealms = 511 })
	newWords(t, d.root, `{"name":"top","bind":`+top+`}`, "img")
	socket := socketOf(d.dir, spawnIn(t, d.root, `{"realm":"top","image":"img"}`))
	task := socketCallerWithin(socket, 2*mostWait)
	newNamed(t, task, `{"name":"e"}`)
	newNamed(t, task, `{"name":"x","bind":`+x.String()+`}`)
	name := "x"
	for i := 1; i <= 12; i++ {
		name += "/d"
		newNamed(t, task, `{"name":"`+name+`","bind":`+mid(i).String()+`}`)
	}
	for n := range leaves {
		newNamed(t, task, fmt.Sprintf(`{"name":"%s/w%d","bind":%s}`, name, n, leaf(n).String()))
	}
	return d.l, task
}

// deepParts is n parts of a side.
func deepParts(n int) string { return strings.Repeat("/ppppppp", n) }

// Each leaf has right sides of its own below a set that each realm of the chain
// makes longer.
func treeOwnSidesBelowASet(t *testing.T) (*Linker, caller) {
	long := deepParts(30)
	return taskTree(t, `["/sys/realm","/sys/task"]`, binds{{"/g", "./e"}},
		func(int) binds { return binds{{"/g", "/g" + long}} }, costLeaves, func(n int) binds {
			var out binds
			for i := range 128 {
				out = append(out, [2]string{fmt.Sprintf("/l%d", i), fmt.Sprintf("/g%s/z%d_%d", long, n, i)})
			}
			return out
		})
}

// Taken paths and long names in one tree.
func treeTakenAndLongNames(t *testing.T) (*Linker, caller) {
	long := func(i int) string { return fmt.Sprintf("/s/k%03d%s", i, deepParts(30)) }
	var x, mid, first, leaf binds
	for i := range 29 {
		x = append(x, [2]string{fmt.Sprintf("/q/k%03d", i), "/sys"})
	}
	x = append(x, [2]string{"/J", "./e"}, [2]string{"/s", "/sys"})
	mid = binds{{"/J", "/J"}, {"/s", "/s"}}
	leaf = binds{{"/y", "/q"}, {"/y/ppppppp", "/J" + deepParts(4)}, {"/s", "/s"}}
	for i := range 95 {
		x = append(x, [2]string{long(i), "/sys/realm"})
		mid = append(mid, [2]string{long(i), long(i)})
		leaf = append(leaf, [2]string{long(i), long(i)})
	}
	first = mid[:len(mid):len(mid)]
	for i := range 9 {
		first = append(first, [2]string{fmt.Sprintf("/q%s/a%d", deepParts(24), i), "/q"})
	}
	mid = append(mid, [2]string{"/q", "/q"})
	return taskTree(t, `["/sys"]`, x, func(d int) binds {
		if d == 1 {
			return first
		}
		return mid
	}, 109, func(int) binds { return leaf })
}

func TestTheCostOfAChangeAboveALargeTreeOfATask(t *testing.T) {
	skipCostTrees(t)
	for _, c := range []struct {
		name  string
		tree  func(*testing.T) (*Linker, caller)
		added string
	}{
		{"own right sides below a set", treeOwnSidesBelowASet, "/sys/realm"},
		{"taken paths and long names", treeTakenAndLongNames, "/sys"},
	} {
		t.Run(c.name, func(t *testing.T) {
			l, task := c.tree(t)
			for _, body := range []string{
				`{"realm":"x","env":{"A":"b"}}`,
				`{"realm":"x","bind":{"/added":"` + c.added + `"}}`,
				`{"realm":"x","unbind":{"bind":["/added"]}}`,
			} {
				costs(t, l, task, body)
			}
		})
	}
}

// A change reads no more of the realms below than their binds, so this tree
// costs little. It runs in each run of the suite: a check that resolves the
// paths of each realm below holds l.mu for seconds and allocates GBs in it.
func TestAChangeAboveALargeTreeCostsLittle(t *testing.T) {
	d := treeVolumeTaken().build(t)
	costs(t, d.l, d.root, `{"realm":"x","env":{"A":"b"}}`)
}

// A realm with a secret is below a chain of realms, each with as many names as a
// realm holds, and a task above them changes the top of the chain. Beside it
// are the leaves of the tree.
func TestTheCostOfAChangeAboveALargeTreeWithASecret(t *testing.T) {
	skipCostTrees(t)
	f := &lockFixture{daemonTest: newDaemonTest(t, keyFile(t, storeKey), func(c *Config) { c.MaxRealms = 511 })}
	initStore(t, f.root)
	newWords(t, f.root, `{"name":"top","bind":["/sys/realm","/sys/task","/sys/volume"]}`, "img")
	f.socket = socketOf(f.dir, spawnIn(t, f.root, `{"realm":"top","image":"img"}`))
	f.task = socketCaller(f.socket)
	var top, all binds
	for i := range 126 {
		top = append(top, [2]string{longSide(i), "/sys/realm"})
		all = append(all, [2]string{longSide(i), longSide(i)})
	}
	name := "x"
	callOK(t, f.task, "/sys/realm/New", `{"name":"x","images":{"img":"img"},"bind":`+top.String()+`}`)
	// The tree is below the realm of the task, so its chain is two shorter than
	// that of the others, to leave room for a daemon: the greatest depth is 16.
	for range costDepth - 2 {
		name += "/d"
		callOK(t, f.task, "/sys/realm/New", `{"name":"`+name+`","images":{"img":"img"},"bind":`+all.String()+`}`)
	}
	for n := range costLeaves {
		callOK(t, f.task, "/sys/realm/New", fmt.Sprintf(`{"name":"%s/w%d","bind":%s}`, name, n, all.String()))
	}
	callOK(t, f.task, "/sys/realm/New", `{"name":"`+name+`/git","images":{"img":"img"},"bind":`+all.String()+`}`)
	f.lockBelow(t, "top/"+name+"/git", daemonStopped)
	for _, body := range []string{
		`{"realm":"x","env":{"A":"b"}}`,
		`{"realm":"x","bind":{"/added":"/sys"}}`,
		`{"realm":"x","unbind":{"bind":["/added"]}}`,
	} {
		costs(t, f.l, f.task, body)
	}
}

// Each of many realms below the chain is locked, and a task above them changes
// the binds of the top of the chain, so the lock walks up from them all. The realms
// have binds below sets, and the lock asks of each whether the change puts it
// below a server. In the last tree a locked realm takes the longer binds of the
// chain alone, and the change moves the paths above them, so the lock asks of
// each prefix where it leads.
func TestTheCostOfAChangeAboveManyLockedRealms(t *testing.T) {
	skipCostTrees(t)
	deep := strings.Repeat("/p", 31)
	var top, mid, shorter, unshorter binds
	for i := range 42 {
		k, m := fmt.Sprintf("/k%d", i), fmt.Sprintf("/m%d", i)
		top = append(top, [2]string{k + "/one", "/sys/task"}, [2]string{m, "/sys/realm"})
		mid = append(mid, [2]string{k, k}, [2]string{k + deep, m}, [2]string{m, m})
		shorter, unshorter = append(shorter, [2]string{k, "/sys"}), append(unshorter, [2]string{"/y" + k[1:], k + deep})
	}
	own := func(leaf int) binds {
		var out binds
		for i := range 42 {
			k, m := fmt.Sprintf("/k%d", i), fmt.Sprintf("/m%d", i)
			out = append(out, [2]string{k, k}, [2]string{fmt.Sprintf("%s/n%d%s", k, leaf, strings.Repeat("/p", 30)), m}, [2]string{m, m})
		}
		return out
	}
	var keys []string
	for _, v := range shorter {
		keys = append(keys, fmt.Sprintf("%q", v[0]))
	}
	usual := []string{
		`{"realm":"x","env":{"A":"b"}}`,
		`{"realm":"x","bind":{"/added":"/sys"}}`,
		`{"realm":"x","unbind":{"bind":["/added"]}}`,
	}
	for _, c := range []struct {
		name  string
		leaf  func(n int) binds
		calls []string
	}{
		{"the binds of the chain", func(int) binds { return mid }, usual},
		{"binds of its own", own, usual},
		{"paths that move above the binds of the chain", func(int) binds { return unshorter }, []string{
			`{"realm":"x","bind":` + shorter.String() + `}`,
			`{"realm":"x","unbind":{"bind":[` + strings.Join(keys, ",") + `]}}`,
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &lockFixture{daemonTest: newDaemonTest(t, keyFile(t, storeKey), func(c *Config) { c.MaxRealms = 511 })}
			initStore(t, f.root)
			newWords(t, f.root, `{"name":"top","bind":["/sys/realm","/sys/task","/sys/volume"]}`, "img")
			f.socket = socketOf(f.dir, spawnIn(t, f.root, `{"realm":"top","image":"img"}`))
			f.task = socketCallerWithin(f.socket, 2*mostWait)
			name := "x"
			callOK(t, f.task, "/sys/realm/New", `{"name":"x","images":{"img":"img"},"bind":`+top.String()+`}`)
			for range costDepth - 2 {
				name += "/d"
				callOK(t, f.task, "/sys/realm/New", `{"name":"`+name+`","images":{"img":"img"},"bind":`+mid.String()+`}`)
			}
			for n := range costLeaves {
				realm := fmt.Sprintf("%s/w%d", name, n)
				callOK(t, f.task, "/sys/realm/New", `{"name":"`+realm+`","images":{"img":"img"},"bind":`+c.leaf(n).String()+`}`)
				f.lockBelow(t, "top/"+realm, daemonStopped)
			}
			for _, body := range c.calls {
				costs(t, f.l, f.task, body)
			}
		})
	}
}

// A task runs in each of many realms below the chain, and no path of it reaches
// the binds that a task above them adds and takes away. The task check asks of
// each whether the change puts a bind on its way below a server. In the second
// tree a task's realm takes the longer binds of the chain alone, and the change
// moves the paths above them, so the check asks of each where it leads.
func TestTheCostOfAChangeAboveManyRunningTasks(t *testing.T) {
	skipCostTrees(t)
	deep := strings.Repeat("/p", 31)
	var top, mid, shorter, unshorter binds
	for i := range 42 {
		k, m := fmt.Sprintf("/k%d", i), fmt.Sprintf("/m%d", i)
		top = append(top, [2]string{k + "/one", "/sys/task"}, [2]string{m, "/sys/realm"})
		mid = append(mid, [2]string{k, k}, [2]string{k + deep, m}, [2]string{m, m})
		shorter, unshorter = append(shorter, [2]string{k, "/sys"}), append(unshorter, [2]string{"/y" + k[1:], k + deep})
	}
	top = append(top, [2]string{"/z/one", "/sys/task"})
	var keys []string
	for _, v := range shorter {
		keys = append(keys, fmt.Sprintf("%q", v[0]))
	}
	for _, c := range []struct {
		name  string
		leaf  binds
		calls []string
	}{
		{"a bind that no path reaches", mid, []string{
			`{"realm":"x","bind":{"/z":"/sys"}}`,
			`{"realm":"x","unbind":{"bind":["/z"]}}`,
		}},
		{"paths that move above the binds of the chain", unshorter, []string{
			`{"realm":"x","bind":` + shorter.String() + `}`,
			`{"realm":"x","unbind":{"bind":[` + strings.Join(keys, ",") + `]}}`,
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newDaemonTest(t, func(c *Config) { c.MaxRealms = 511 })
			newWords(t, d.root, `{"name":"top","bind":["/sys/realm","/sys/task"]}`, "img")
			task := socketCallerWithin(socketOf(d.dir, spawnIn(t, d.root, `{"realm":"top","image":"img"}`)), 2*mostWait)
			name := "x"
			newNamed(t, task, `{"name":"x","images":{"img":"img"},"bind":`+top.String()+`}`)
			for range costDepth - 2 {
				name += "/d"
				newNamed(t, task, `{"name":"`+name+`","images":{"img":"img"},"bind":`+mid.String()+`}`)
			}
			for n := range costLeaves {
				realm := fmt.Sprintf("%s/w%d", name, n)
				newNamed(t, task, `{"name":"`+realm+`","images":{"img":"img"},"bind":`+c.leaf.String()+`}`)
				spawnIn(t, d.root, `{"realm":"top/`+realm+`","image":"img"}`)
			}
			for _, body := range c.calls {
				costs(t, d.l, task, body)
			}
		})
	}
}

// x and each realm below it hold long left sides that share their first part
// with a bind that a task above adds below a bind of x, and a task runs in each
// realm below. No path of theirs takes the added bind, so the task check asks of
// each long left side whether the change puts its bind below a server.
func TestTheCostOfAChangeAboveLongLeftSidesOfRunningTasks(t *testing.T) {
	skipCostTrees(t)
	var top, all binds
	for i := range 125 {
		top = append(top, [2]string{longSide(i), "/sys/realm"})
		all = append(all, [2]string{longSide(i), longSide(i)})
	}
	top = append(top, [2]string{"/s/z", "/sys"})
	d := newDaemonTest(t, func(c *Config) { c.MaxRealms = 511 })
	newWords(t, d.root, `{"name":"top","bind":["/sys/realm","/sys/task"]}`, "img")
	task := socketCallerWithin(socketOf(d.dir, spawnIn(t, d.root, `{"realm":"top","image":"img"}`)), 2*mostWait)
	newNamed(t, task, `{"name":"x","images":{"img":"img"},"bind":`+top.String()+`}`)
	name := "x"
	add := func(realm string) {
		newNamed(t, task, `{"name":"`+realm+`","images":{"img":"img"},"bind":`+all.String()+`}`)
		spawnIn(t, d.root, `{"realm":"top/`+realm+`","image":"img"}`)
	}
	for range costDepth - 2 {
		name += "/d"
		add(name)
	}
	for n := range costLeaves - (costDepth - 2) {
		add(fmt.Sprintf("%s/w%d", name, n))
	}
	costs(t, d.l, task, `{"realm":"x","bind":{"/s/z/new":"/sys"}}`)
	costs(t, d.l, task, `{"realm":"x","unbind":{"bind":["/s/z/new"]}}`)
}
