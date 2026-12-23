package top

import (
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"slices"
	"strings"
)

// The form of the mark follows the work: each set of running tasks has a form
// of its own, where the chamber rests in place of the pulsar. A form is found
// by a search that is bounded, for it runs where the screen is drawn: the
// names of the work and a salt make a seed, the seed plays by the rules of
// the Game of Life, and the first salt whose play ends in a good form wins.
// The same names always find the same form.

const (
	// formPlays is the generations that the search plays for each salt at
	// the most. A cycle of the longest good period that starts as late as is
	// good ends at generation formPlays, so the play reaches it.
	formPlays = formBloomMax + formPeriodMax

	// A form is good when its play settles after formBloomMin to formBloomMax
	// generations into a cycle of at most formPeriodMax generations, and the
	// form has formCells cells or more. The pulsar has 48 cells.
	formBloomMin, formBloomMax = 8, 60
	formPeriodMax              = 15
	formCells                  = 28

	// An orbit is a cell of the chamber's first octant, and each seed is made
	// of orbitsOf orbits for each name. The orbits stay 7 cells from the
	// centre at the most, so the seed stands clear of the edge of the
	// chamber, which is 8 cells from the centre.
	orbitReach = 7
	orbitsOf   = 3
)

// formTries is the salts that the search tries at the most. It is a variable
// so that a test can have a search that finds none. About 1 work in 100 finds
// no form, and its form is the pulsar.
var formTries = 128

// orbits lists the cells of the first octant: each stands for the 8 cells
// that its mirrorings give.
var orbits = func() (o [][2]int) {
	for a := 0; a <= orbitReach; a++ {
		for b := 0; b <= a; b++ {
			o = append(o, [2]int{a, b})
		}
	}
	return o
}()

// population returns the count of the live cells of g.
func population(g grid) (n int) {
	for y := range g {
		for x := range g[y] {
			if g[y][x] {
				n++
			}
		}
	}
	return n
}

// clearOfEdge says that no cell of g is on the edge of the chamber: the
// square of 17 by 17 cells that stands around its centre. A generation that
// keeps clear of it plays as it would play with no edge, so it keeps its
// symmetry, which the chamber's clipped last row and column would break.
func clearOfEdge(g grid) bool {
	for i := range 2*orbitReach + 3 {
		if g[lifeY-8][lifeX-8+i] || g[lifeY+8][lifeX-8+i] || g[lifeY-8+i][lifeX-8] || g[lifeY-8+i][lifeX+8] {
			return false
		}
	}
	return true
}

// seedOf returns the pulsar disturbed by the orbits that the names and the
// salt choose. Each name chooses its own orbits, so a name that joins or
// leaves the work changes the seed.
func seedOf(names []string, salt int) grid {
	g := pulsar
	for _, name := range names {
		h := fnv.New64a()
		fmt.Fprintf(h, "%d %s", salt, name)
		r := rand.New(rand.NewPCG(h.Sum64(), 1))
		for range orbitsOf {
			flip := reflect8([][2]int{orbits[r.IntN(len(orbits))]})
			for y := range g {
				for x := range g[y] {
					g[y][x] = g[y][x] != flip[y][x]
				}
			}
		}
	}
	return g
}

// goodForm plays seed, and returns the form where its play settles when that
// form is good. The play ends at the first generation that repeats one
// before it, and that generation is the form.
func goodForm(seed grid) (form grid, ok bool) {
	seen := map[grid]int{}
	g := seed
	for i := 0; i <= formPlays; i++ {
		if !clearOfEdge(g) {
			return grid{}, false
		}
		if at, again := seen[g]; again {
			return g, i-at <= formPeriodMax && at >= formBloomMin && at <= formBloomMax && population(g) >= formCells
		}
		seen[g] = i
		g = bloom(g)
	}
	return grid{}, false
}

// pick returns the seed and the form of the work: the first salt that gives a
// good form. With no work, or when no salt does, the form is the pulsar, and
// the seed is the pulsar too.
func pick(names []string) (seed, form grid) {
	for salt := 0; salt < formTries && len(names) > 0; salt++ {
		s := seedOf(names, salt)
		if f, ok := goodForm(s); ok {
			return s, f
		}
	}
	return pulsar, pulsar
}

// shape sets the work of the mark: the names of the running tasks and daemons. The same
// work changes nothing. The first work that the mark sees sets the form with
// no bloom; each later change starts a bloom that settles to the new form.
func (l *logo) shape(names []string) {
	names = slices.Sorted(slices.Values(names))
	if l.shaped && slices.Equal(names, l.names) {
		return
	}
	first := !l.shaped
	l.shaped, l.names = true, names
	l.wantSeed, l.want = pick(names)
	switch {
	case first:
		l.form, l.live, l.pic = l.want, l.want, nil
	case l.phase == rests:
		l.phase, l.at, l.rest = blooms, 0, 0
		l.signal()
		l.kick()
	}
}

// work names each running task and daemon of the tree by the names of the
// realms and of the tasks and daemons above it and by its label, with a count after the first of two
// that have one name. No id is in a name: the same work has the same names on
// another day. A task that the filter or a fold hides still counts, and a
// removed realm has none.
func (v *view) work() []string {
	if v.gone {
		return nil
	}
	var above, out []string
	count := map[string]int{}
	for _, l := range v.all {
		if l.kind != realmLine && l.kind != taskLine && l.kind != daemonLine {
			continue
		}
		name := l.name
		if l.kind != realmLine {
			name = "task " + l.label
		}
		above = append(above[:min(l.depth, len(above))], name)
		if l.works() {
			at := strings.Join(above, "/")
			if count[at]++; count[at] > 1 {
				at = fmt.Sprintf("%s#%d", at, count[at])
			}
			out = append(out, at)
		}
	}
	return out
}
