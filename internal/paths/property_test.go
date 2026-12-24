package paths

import (
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
)

const trees = 300

var (
	// The parts of the paths of a generated tree: of binds, of realms below
	// and of daemons, so that a path through a set finds them.
	bindParts   = []string{"m", "n"}
	realmParts  = []string{"a", "b"}
	daemonParts = []string{"d", "e"}
	allParts    = slices.Concat(bindParts, realmParts, daemonParts)
)

// extend returns prefix and each path below it by at most n more parts.
func extend(prefix []string, n int) [][]string {
	out := [][]string{prefix}
	if n > 0 {
		for _, p := range allParts {
			out = append(out, extend(append(slices.Clip(prefix), p), n-1)...)
		}
	}
	return out
}

// givenPaths is every given path of one to three parts.
var givenPaths = func() (out []Path) {
	for _, parts := range extend(nil, 3)[1:] {
		out = append(out, Path{parts: parts})
	}
	return out
}()

// realmsOf returns the name of each realm of the tree, each after the realm
// above it.
func realmsOf(r *Realm, at []string) [][]string {
	out := [][]string{at}
	for _, name := range slices.Sorted(maps.Keys(r.Realms)) {
		out = append(out, realmsOf(r.Realms[name], append(slices.Clip(at), name))...)
	}
	return out
}

func at(root *Realm, name []string) *Realm {
	for _, part := range name {
		root = root.Realms[part]
	}
	return root
}

func clone(r *Realm) *Realm {
	out := &Realm{Binds: slices.Clone(r.Binds), Daemons: slices.Clone(r.Daemons), Realms: map[string]*Realm{}}
	for name, below := range r.Realms {
		out.Realms[name] = clone(below)
	}
	return out
}

func pick(rng *rand.Rand, from []string) string { return from[rng.IntN(len(from))] }

func shape(rng *rand.Rand, depth int) *Realm {
	r := &Realm{Realms: map[string]*Realm{}}
	for _, name := range daemonParts {
		if rng.IntN(2) == 0 {
			r.Daemons = append(r.Daemons, Daemon{Name: name, Stopped: rng.IntN(4) == 0})
		}
	}
	for _, name := range realmParts {
		if depth > 0 && rng.IntN(3) > 0 {
			r.Realms[name] = shape(rng, depth-1)
		}
	}
	return r
}

// someBind returns a bind of the realm name, which may pass the check or not.
func someBind(rng *rand.Rand, root *Realm, name []string) Bind {
	b := Bind{Own: rng.IntN(4) == 0}
	for range 1 + rng.IntN(5)/3 {
		b.Left.parts = append(b.Left.parts, pick(rng, bindParts))
	}
	lender := name
	if !b.Own && len(name) > 0 {
		lender = name[:len(name)-1]
	}
	above := at(root, lender)
	if !b.Own && len(name) > 0 && len(above.Binds) > 0 && rng.IntN(3) > 0 {
		b.Right.parts = slices.Clone(above.Binds[rng.IntN(len(above.Binds))].Left.parts)
		if rng.IntN(3) == 0 {
			b.Right.parts = append(b.Right.parts, pick(rng, allParts))
		}
		return b
	}
	b.Right.local = true
	for r := above; r != nil && (len(b.Right.parts) == 0 || rng.IntN(3) > 0); {
		next := slices.Sorted(maps.Keys(r.Realms))
		for _, d := range r.Daemons {
			next = append(next, d.Name)
		}
		if len(next) == 0 || rng.IntN(10) == 0 {
			next = allParts
		}
		part := pick(rng, next)
		b.Right.parts = append(b.Right.parts, part)
		r = r.Realms[part]
	}
	return b
}

// generate returns a tree of at most four levels whose every realm passes the
// check.
func generate(t *testing.T, seed uint64) *Realm {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, 1))
	root := shape(rng, 3)
	for _, name := range realmsOf(root, nil) {
		r := at(root, name)
		for range 8 {
			r.Binds = append(r.Binds, someBind(rng, root, name))
			if Check(root, name) != nil {
				r.Binds = r.Binds[:len(r.Binds)-1]
			}
		}
		if err := Check(root, name); err != nil {
			t.Fatalf("seed %d: the generator made a realm that the check refuses: %v", seed, err)
		}
	}
	return root
}

// some fails a property that saw nothing to hold.
func some(t *testing.T, n int, what string) {
	t.Helper()
	if n < trees/10 {
		t.Errorf("the generator made %d cases of %s, too few to say anything", n, what)
	}
}

// Resolve ends in at most one step for the realm and each realm above it, each
// step one realm above the last.
func TestResolveEndsWithinTheDepth(t *testing.T) {
	deep := 0
	for seed := range uint64(trees) {
		root := generate(t, seed)
		for _, name := range realmsOf(root, nil) {
			for _, p := range givenPaths {
				steps, _ := Explain(root, name, p)
				if len(steps) > len(name)+1 {
					t.Fatalf("seed %d: %v %s: %d steps", seed, name, p, len(steps))
				}
				for i := 1; i < len(steps); i++ {
					if len(steps[i].Realm) >= len(steps[i-1].Realm) && len(steps[i-1].Realm) > 0 {
						t.Fatalf("seed %d: %v %s: step %d does not go up", seed, name, p, i)
					}
				}
				if len(steps) > 2 {
					deep++
				}
			}
		}
	}
	some(t, deep, "three steps")
}

func TestARealmReachesNoMoreThanItsLender(t *testing.T) {
	lent := 0
	for seed := range uint64(trees) {
		root := generate(t, seed)
		for _, name := range realmsOf(root, nil) {
			if len(name) == 0 {
				continue
			}
			lender := name[:len(name)-1]
			reach := map[string]bool{}
			for _, b := range at(root, lender).Binds {
				for _, parts := range extend(b.Left.parts, 3) {
					a := Resolve(root, lender, Path{parts: parts})
					if a.Kind == Server {
						a.Rest = nil
						reach[show(a)] = true
					}
				}
			}
			for _, p := range givenPaths {
				a := Resolve(root, name, p)
				if a.Kind != Server || len(a.Realm) >= len(lender) && slices.Equal(a.Realm[:len(lender)], lender) {
					continue
				}
				lent++
				a.Rest = nil
				if !reach[show(a)] {
					t.Fatalf("seed %d: %v reaches %s at %s, and its lender does not", seed, name, show(a), p)
				}
			}
		}
	}
	some(t, lent, "a server that is not below the lender")
}

type call struct {
	realm, path string
}

func answers(root *Realm) map[call]string {
	out := map[call]string{}
	for _, name := range realmsOf(root, nil) {
		for _, p := range givenPaths {
			out[call{strings.Join(name, "/"), p.String()}] = show(Resolve(root, name, p))
		}
	}
	return out
}

// Each daemon in turn stops and then goes, and each path keeps its answer or
// loses it.
func TestAStoppedOrRemovedDaemonGivesNoPathAnotherServer(t *testing.T) {
	lost := 0
	for seed := range uint64(trees) {
		rng := rand.New(rand.NewPCG(seed, 2))
		root := generate(t, seed)
		was := answers(root)
		names := realmsOf(root, nil)
		rng.Shuffle(len(names), func(i, j int) { names[i], names[j] = names[j], names[i] })
		for _, name := range names {
			r := at(root, name)
			for len(r.Daemons) > 0 {
				if !r.Daemons[0].Stopped {
					r.Daemons[0].Stopped = true
				} else {
					r.Daemons = r.Daemons[1:]
				}
				now := answers(root)
				for c, a := range now {
					if a == was[c] {
						continue
					}
					lost++
					if a != "unavailable" && a != "not_found" {
						t.Fatalf("seed %d: %v: %s becomes %s", seed, c, was[c], a)
					}
				}
				was = now
			}
		}
	}
	some(t, lost, "a lost answer")
}

func TestARemovedOwnBindChangesNoOtherPath(t *testing.T) {
	removed := 0
	for seed := range uint64(trees) {
		root := generate(t, seed)
		for _, name := range realmsOf(root, nil) {
			for i, b := range at(root, name).Binds {
				if !b.Own {
					continue
				}
				without := clone(root)
				r := at(without, name)
				r.Binds = slices.Delete(r.Binds, i, i+1)
				for _, p := range givenPaths {
					was := show(Resolve(root, name, p))
					if len(p.parts) >= len(b.Left.parts) && slices.Equal(p.parts[:len(b.Left.parts)], b.Left.parts) {
						if was != "not_found" {
							removed++
						}
						continue
					}
					if now := show(Resolve(without, name, p)); now != was {
						t.Fatalf("seed %d: %v: without %s=%s, %s goes from %s to %s", seed, name, b.Left, b.Right, p, was, now)
					}
				}
			}
		}
	}
	some(t, removed, "an own bind that answered")
}

// A path that ends at a realm below the lender is a set. A daemon that is added
// there is reached below the path, with every bind as it was.
func TestASetGivesWhatIsBelowItsSourceNow(t *testing.T) {
	added := 0
	for seed := range uint64(trees) {
		root := generate(t, seed)
		for _, name := range realmsOf(root, nil) {
			for _, p := range givenPaths {
				steps, a := Explain(root, name, p)
				if a.Kind != NotFound || len(steps) == 0 || !steps[len(steps)-1].Path.local {
					continue
				}
				last := steps[len(steps)-1]
				source := last.Realm
				if !last.Bind.Own && len(source) > 0 {
					source = source[:len(source)-1]
				}
				source = slices.Clone(source)
				r := at(root, source)
				for _, part := range last.Path.parts {
					if r = r.Realms[part]; r == nil {
						break
					}
					source = append(source, part)
				}
				if r == nil {
					continue
				}
				added++
				grown := clone(root)
				g := at(grown, source)
				g.Daemons = append(g.Daemons, Daemon{Name: "new"})
				want := show(Answer{Kind: Server, Realm: source, Daemon: "new"})
				if got := show(Resolve(grown, name, Path{parts: append(slices.Clone(p.parts), "new")})); got != want {
					t.Fatalf("seed %d: %v %s/new = %s, want %s", seed, name, p, got, want)
				}
			}
		}
	}
	some(t, added, "a set")
}

// A realm with ByLeft resolves as the realm with the same binds in Binds, and
// Follow gives the steps of Explain until its step says to stop.
func TestByLeftAndFollowResolveAsExplain(t *testing.T) {
	indexed, long := 0, 0
	for seed := range uint64(trees) {
		root, other := generate(t, seed), generate(t, seed)
		for _, name := range realmsOf(other, nil) {
			r := at(other, name)
			if len(r.Binds) == 0 || slices.ContainsFunc(r.Binds, func(b Bind) bool { return len(b.Left.parts) != 1 }) {
				continue
			}
			r.ByLeft = map[string]Bind{}
			for _, b := range r.Binds {
				r.ByLeft[b.Left.parts[0]] = b
			}
			r.Binds = nil
			indexed++
		}
		for _, name := range realmsOf(root, nil) {
			for _, p := range givenPaths {
				steps, want := Explain(root, name, p)
				got, a := Explain(other, name, p)
				if !reflect.DeepEqual(got, steps) || !reflect.DeepEqual(a, want) {
					t.Fatalf("seed %d: %v %s: %v and %s by ByLeft, %v and %s by Binds", seed, name, p, got, show(a), steps, show(want))
				}
				var all, first []Step
				l, ok := NewLine(root, name)
				if !ok {
					t.Fatalf("seed %d: no line of %v", seed, name)
				}
				l.Follow(p, func(s Step) bool { all = append(all, s); return true })
				l.Follow(p, func(s Step) bool { first = append(first, s); return false })
				if !slices.EqualFunc(all, steps, func(a, b Step) bool { return reflect.DeepEqual(a, b) }) || len(first) != min(1, len(steps)) {
					t.Fatalf("seed %d: %v %s: Follow gives %v and %v, Explain %v", seed, name, p, all, first, steps)
				}
				if len(steps) > 1 {
					long++
				}
			}
		}
	}
	some(t, indexed, "a realm with an index")
	some(t, long, "two steps")
}
