package linker

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
)

// The lock as a property. Each case makes a small random tree with a locked
// realm whose daemon is stopped, and a task above it makes random calls. After
// each call that answers 200, every path below each name that the locked realm
// holds ends where it did, and the realm has the volumes, images, environment,
// networks, devices, tethers and sandbox that it had. A path that leads to no
// server because a bind of it is below one is no longer where it was, and a word
// starts the image of an id: two words of the root have one name and two ids.

// lockSuffixes are all the paths of up to three parts that a probe puts below
// a held name. The parts are those that the random binds use.
var lockSuffixes = func() []string {
	out := []string{""}
	for range 3 {
		for _, s := range slices.Clone(out) {
			for _, part := range []string{"a", "sub", "x"} {
				if !slices.Contains(out, s+"/"+part) {
					out = append(out, s+"/"+part)
				}
			}
		}
	}
	return out
}()

// lockedView is what the property holds of the locked realm x: one line for
// each thing.
func (f *lockFixture) lockedView(realm string) []string {
	f.l.mu.Lock()
	defer f.l.mu.Unlock()
	x := f.l.allLocked()
	i := slices.IndexFunc(x, func(c *child) bool { return c.isRealm() && c.nameFrom(nil) == realm })
	c := x[i]
	h := c.held.load()
	tree := c.held.tree()
	var out []string
	for _, name := range h.names {
		for _, s := range lockSuffixes {
			way := tree.route(name + s)
			_, _, _, hidden := f.l.hiddenLocked(way)
			out = append(out, fmt.Sprintf("/%s%s ends at %q, below a server: %t", name, s, way.target(), hidden))
		}
	}
	for _, word := range slices.Sorted(maps.Keys(c.rec.Images)) {
		out = append(out, fmt.Sprintf("the word %s starts %s", word, f.l.rootRec.Checked[imageKey(c, word, nil, nil)].ID))
	}
	return append(out,
		fmt.Sprint("volumes ", h.volumes),
		fmt.Sprint("images ", h.images),
		fmt.Sprint("environment ", c.rec.Env),
		fmt.Sprint("networks ", h.networks),
		fmt.Sprint("devices ", h.devices),
		fmt.Sprint("tethers ", h.tethers),
		fmt.Sprint("sandbox ", underSandbox(c)))
}

// heldAbove are the tethers, networks and devices that top takes from the root.
const heldAbove = `"tethers":{"/t":"/t","/o":"/o"},"networks":{"net":"lan","other":"wan"},"devices":{"card":"card","other":"aux"}`

// heldBelow are those that up and up/mid take from the realm above each.
const heldBelow = `"tethers":{"/t":"/t","/o":"/o"},"networks":{"net":"net","other":"other"},"devices":{"card":"card","other":"other"}`

// lockCase makes the tree of one case and returns the calls that the task
// above makes in it.
func lockCase(t *testing.T, f *lockFixture, r *rand.Rand) []lockCall {
	t.Helper()
	pick := func(of ...string) string { return of[r.IntN(len(of))] }
	// binds writes a bind object from pairs of a left and a right side.
	binds := func(pairs map[string]string) string {
		var out []string
		for _, left := range slices.Sorted(maps.Keys(pairs)) {
			out = append(out, fmt.Sprintf("%q:%q", left, pairs[left]))
		}
		return "{" + strings.Join(out, ",") + "}"
	}
	mk := func(body string) {
		t.Helper()
		callOK(t, f.task, "/sys/realm/New", body)
	}
	giveRoot(t, f.root, `"tethers":{"/t":"out t","/o":"out o"},"networks":{"lan":"`+inet+`","wan":"pasta"},"devices":{"card":"`+gpu+`","aux":"nvidia.com/gpu=1"}`)
	const dev = "localhost/dev:dev"
	giveRoot(t, f.root, `"images":{"a":"`+dev+`","same":"`+dev+`"}`)
	f.fr.tag(dev, movedID)
	giveRoot(t, f.root, `"images":{"b":"`+dev+`"}`)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"top","images":{"a":"a","b":"b","same":"same"},`+heldAbove+`}`)
	// A server below /in, which keeps its path while its daemon is stopped.
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"top/good","images":{"img":"img"}}`)
	callOK(t, f.root, taskSvc+"/NewDaemon", `{"name":"srv","realm":"top/good","image":"img","serve":["x"]}`)
	callOK(t, f.root, taskSvc+"/StopDaemon", `{"daemon":"srv","realm":"top/good"}`)
	mk(`{"name":"good/sub"}`)
	mk(`{"name":"good/a"}`)
	callOK(t, f.task, "/sys/realm/Bind", `{"bind":{"/in":"./good","/out":"./evil"}}`)
	up := map[string]string{"/in": "/in", "/out": "/out", "/n": pick("./good", "/in")}
	if r.IntN(2) == 0 {
		up[pick("/n/a", "/n/sub")] = pick("./evil", "/out")
	}
	mk(`{"name":"up",` + heldBelow + `,"images":{"img":"a","other":"evil","b":"b","same":"same"},"volumes":["data:data"],"bind":` + binds(up) + `}`)
	mid := map[string]string{"/in": "/in", "/out": "/out", "/n": "/n"}
	longer := ""
	if r.IntN(2) == 0 {
		longer = pick("/n/a", "/n/sub")
		mid[longer] = pick("/in", "/out")
	}
	mk(`{"name":"up/mid",` + heldBelow + `,"images":{"img":"img","other":"other","b":"b","same":"same"},"volumes":["data/sub:data"],"bind":` + binds(mid) + `}`)
	git := map[string]string{"/n": "/n"}
	if r.IntN(3) == 0 {
		git["/k"] = pick("/n/a", "/n/sub", "/in")
	}
	// A realm that takes the longer bind alone takes nothing of the bind above
	// it, which a change can make lead to a server.
	if longer != "" && r.IntN(2) == 0 {
		git = map[string]string{"/k": longer}
	}
	mk(`{"name":"up/mid/git","tethers":{"/t":"/t"},"networks":{"net":"net"},"devices":{"card":"card"},"images":{"img":"img"},"volumes":["data:data"],"bind":` + binds(git) + `}`)
	named := `{"daemon":"server","realm":"top/up/mid/git"}`
	callOK(t, f.root, taskSvc+"/NewDaemon", `{"name":"server","realm":"top/up/mid/git","image":"img","secrets":["k=sealab/git/main"]}`)
	callOK(t, f.root, taskSvc+"/StopDaemon", named)

	realm := func() string { return pick("up", "up/mid") }
	path := func() string { return pick("/n", "/n/a", "/n/sub", "/n/a/x", "/in", "/in/a", "/out") }
	source := func() string {
		return pick("/in", "/out", "/in/a", "/in/x", "/out/x", "/n", "/n/sub", "./good", "./good/x", "./evil")
	}
	calls := make([]lockCall, 16)
	for i := range calls {
		c := lockCall{path: "/sys/realm/Bind"}
		switch r.IntN(14) {
		case 0, 1, 2:
			c.body = fmt.Sprintf(`{"realm":%q,"bind":{%q:%q}}`, realm(), path(), source())
		case 3, 4:
			c.body = fmt.Sprintf(`{"realm":%q,"unbind":{"bind":[%q]}}`, realm(), path())
		case 5:
			// The caller's own inward names.
			c.body = pick(`{"unbind":{"bind":["/in"]}}`, `{"bind":{"/in":"./evil"},"exact":true}`, `{"bind":{"/in":"./good","/out":"./evil"},"exact":true}`, `{"bind":{"/spare":"./evil"}}`)
		case 6:
			c.body = fmt.Sprintf(`{"realm":%q,"images":{%q:%q}}`, realm(), pick("img", "other", "new"), pick("img", "other", "b", "same"))
		case 7:
			c.body = fmt.Sprintf(`{"realm":%q,"volumes":[%q],"env":{"A":%q}}`, realm(), pick("data:data", "data/sub:data", "data/other:data", "data:data:ro"), pick("b", "c"))
		case 8:
			c.body = fmt.Sprintf(`{"realm":%q,"sandbox":%s}`, realm(), pick("true", "false"))
		case 9:
			c.path = "/sys/realm/New"
			c.body = fmt.Sprintf(`{"name":%q,"images":{"img":"img"},"volumes":[%q]}`, pick("up/new", "up/mid/new", "up/mid/git/new", "new"), pick("data:d", "data/sub:d"))
		case 10:
			c.body = fmt.Sprintf(`{"realm":%q,%s}`, realm(), pick(`"tethers":{"/t/x":"/o"}`, `"tethers":{"/t":"/o"}`, `"tethers":{"/q":"/o"}`, `"unbind":{"tethers":["/t"]}`, `"unbind":{"tethers":["/o"]}`))
		case 11:
			c.body = fmt.Sprintf(`{"realm":%q,%s}`, realm(), pick(`"networks":{"net":"other"}`, `"networks":{"new":"net"}`, `"unbind":{"networks":["net"]}`, `"unbind":{"networks":["other"]}`))
		case 12:
			c.body = fmt.Sprintf(`{"realm":%q,%s}`, realm(), pick(`"devices":{"card":"other"}`, `"devices":{"new":"card"}`, `"unbind":{"devices":["card"]}`, `"unbind":{"devices":["other"]}`))
		case 13:
			// The bind above makes a path lead to the server.
			c.body = fmt.Sprintf(`{"realm":%q,"bind":{"/n":%q}}`, realm(), pick("/in/x", "./good/x"))
		}
		calls[i] = c
	}
	return calls
}

func TestTheLockHoldsEveryPathOfALockedRealm(t *testing.T) {
	const seed, cases = 1, 150
	answered := 0
	for n := range cases {
		ok := t.Run(fmt.Sprint(n), func(t *testing.T) {
			f := newTreeFixture(t)
			f.fr.mu.Lock()
			f.fr.version = runnerAnswers(runner.VersionOutput{Sandbox: true}, nil)
			f.fr.mu.Unlock()
			calls := lockCase(t, f, rand.New(rand.NewPCG(seed, uint64(n))))
			want := f.lockedView("top/up/mid/git")
			var made []string
			for _, c := range calls {
				if mustCall(t, f.task, "POST", c.path, c.body).status != 200 {
					continue
				}
				answered++
				made = append(made, c.path+" "+c.body)
				got := f.lockedView("top/up/mid/git")
				for i, line := range want {
					if got[i] != line {
						t.Fatalf("seed %d, case %d: after the calls\n%s\nthe locked realm has %s, and had %s", seed, n, strings.Join(made, "\n"), got[i], line)
					}
				}
			}
		})
		if !ok {
			break
		}
	}
	if !t.Failed() && answered < cases {
		t.Fatalf("seed %d: %d calls in %d cases answered 200, which tries little", seed, answered, cases)
	}
	t.Logf("seed %d: %d cases, %d calls answered 200", seed, cases, answered)
}
