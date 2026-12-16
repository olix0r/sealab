package top

import (
	"slices"
	"time"

	"sealab/internal/telemetry/otlp"
	"sealab/internal/telemetry/readapi"
)

// spanKey names a span of a trace: a sender chooses the ids of its spans, so
// a span is one by its trace, its path, its speaker and its id together.
type spanKey struct{ trace, path, speaker, id string }

// tspan is a span of the tree of a trace.
type tspan struct {
	key      spanKey
	parentID string
	name     string
	start    time.Time
	dur      time.Duration
	open     bool
	err      bool
	traceBy  string
	label    string
	// realmName is the last part of the name of the task's realm that Trace
	// gives for the span of a task's life.
	realmName string
	facts     map[string]string
	links     []readapi.Link
	// extra counts the spans below this one that the tree does not hold, and
	// extraErr says that one of them is an error: a folded trace of a list
	// keeps its first span alone, with the count of the rest.
	extra    int
	extraErr bool
	// order is the place of the span in the answer of Trace.
	order int
	// parent is nil for a span at the left edge.
	parent *tspan
	kids   []*tspan
}

// tree is the spans of a trace, each below its parent.
type tree struct {
	spans []*tspan
	roots []*tspan
	byKey map[spanKey]*tspan
	// lives holds the span of a task's life by the path of the task.
	lives map[string]*tspan
	// hides, when it is not nil, says of a span that its line is left out
	// and its children stand in its place, as for a call that started one
	// task.
	hides func(*tspan) bool
}

// tline is a line of the tree on the screen.
type tline struct {
	s *tspan
	// depth is the place of the line on the screen, and up the index of the
	// line above it on the screen, or -1.
	depth, up int
	// hidden counts the spans that the fold of the line hides, and
	// hiddenErr says that one of them is an error.
	hidden    int
	hiddenErr bool
}

// tracePart is the spans of one trace.
type tracePart struct {
	id    string
	spans []readapi.Span
}

// buildForest makes one tree of the spans of several traces, each with its own
// roots. Nothing here trusts an id: a sender chooses them. A span's parent is
// the span of its parent's id in its own trace and path, and else the first
// span of that id in another path of its trace. Spans that name each other in
// a ring are cut at the span that came first. A span whose parent the trace
// does not hold stands below the life of its own task, when the trace holds
// it, and else at the left edge.
func buildForest(parts []tracePart) *tree {
	t := &tree{byKey: map[spanKey]*tspan{}, lives: map[string]*tspan{}}
	for _, p := range parts {
		t.add(p)
	}
	for _, s := range t.spans {
		if s.isLife() && t.lives[s.key.path] == nil {
			t.lives[s.key.path] = s
		}
	}
	return t.link()
}

// add takes the spans of a trace.
func (t *tree) add(p tracePart) {
	for _, r := range p.spans {
		k := spanKey{p.id, r.Path, r.Speaker, r.SpanID}
		start, _ := time.Parse(time.RFC3339Nano, r.Start)
		s := &tspan{key: k, parentID: r.ParentSpanID, name: r.Name, start: start, dur: time.Duration(r.DurationNS),
			open: r.Open, err: r.Error, traceBy: r.TraceBy, label: r.Label, realmName: r.RealmName, facts: r.Facts, links: r.Links, order: len(t.spans)}
		// A span that came twice is one, with its end when it has one.
		if old, ok := t.byKey[k]; ok {
			if old.open && !s.open {
				s.order = old.order
				t.spans[old.order] = s
				t.byKey[k] = s
			}
			continue
		}
		t.byKey[k] = s
		t.spans = append(t.spans, s)
	}
}

// link gives each span its parent and its children.
func (t *tree) link() *tree {
	// A span has its parent and its task in its own trace: the ids of two
	// traces can be equal.
	type inTrace struct{ trace, name string }
	byID := map[inTrace][]*tspan{}
	for _, s := range t.spans {
		k := inTrace{s.key.trace, s.key.id}
		byID[k] = append(byID[k], s)
	}
	for _, s := range t.spans {
		s.parent = parentOf(s, byID[inTrace{s.key.trace, s.parentID}])
	}
	cutRings(t.spans)
	// The life of a task is at the task's path.
	lives := map[inTrace]*tspan{}
	for _, s := range t.spans {
		k := inTrace{s.key.trace, s.key.path}
		if _, ok := lives[k]; !ok && s.isLife() {
			lives[k] = s
		}
	}
	for _, s := range t.spans {
		life := lives[inTrace{s.key.trace, s.key.path}]
		if s.parent != nil || life == nil || life == s || isAbove(s, life) {
			continue
		}
		s.parent = life
	}
	for _, s := range t.spans {
		if s.parent == nil {
			t.roots = append(t.roots, s)
		} else {
			s.parent.kids = append(s.parent.kids, s)
		}
	}
	byStart := func(a, b *tspan) int {
		if c := a.start.Compare(b.start); c != 0 {
			return c
		}
		return a.order - b.order
	}
	slices.SortFunc(t.roots, byStart)
	for _, s := range t.spans {
		slices.SortFunc(s.kids, byStart)
	}
	return t
}

// collapsed says that the span is a call that started one task and has
// nothing else to say: a call of Run or of Spawn, with no error, above one
// span, which is a task's life. Its line is the task's.
func (s *tspan) collapsed() bool {
	return s.key.speaker == "system" && (s.name == "sealab.task/Run" || s.name == "sealab.task/Spawn") &&
		!s.err && len(s.kids) == 1 && s.kids[0].isLife()
}

// skipped says that the line of the span is left out: its children stand in
// its place.
func (t *tree) skipped(s *tspan) bool { return s.collapsed() || t.hides != nil && t.hides(s) }

// through returns the span that stands on the line of s: the task of a call
// that has none of its own.
func (s *tspan) through() *tspan {
	for s.collapsed() {
		s = s.kids[0]
	}
	return s
}

// parentOf chooses the parent of s among the spans of its parent's id: one
// in its own path, the span of its own speaker first, and else the first.
func parentOf(s *tspan, cands []*tspan) *tspan {
	var inPath *tspan
	for _, c := range cands {
		if c.key.path != s.key.path {
			continue
		}
		if c.key.speaker == s.key.speaker {
			return c
		}
		if inPath == nil {
			inPath = c
		}
	}
	switch {
	case inPath != nil:
		return inPath
	case len(cands) > 0:
		return cands[0]
	}
	return nil
}

// cutRings gives each ring of parents a span at the left edge: the one that
// came first. It follows each chain once, with no recursion.
func cutRings(spans []*tspan) {
	state := map[*tspan]int{}
	for _, s := range spans {
		var chain []*tspan
		for c := s; c != nil && state[c] == 0; c = c.parent {
			state[c] = 1
			chain = append(chain, c)
		}
		if len(chain) == 0 {
			continue
		}
		if c := chain[len(chain)-1].parent; c != nil && state[c] == 1 {
			// The ring is the part of the chain from c on.
			first := c
			for r := c.parent; r != c; r = r.parent {
				if r.order < first.order {
					first = r
				}
			}
			first.parent = nil
		}
		for _, c := range chain {
			state[c] = 2
		}
	}
}

// isAbove says that a is s or a span that s is below.
func isAbove(a, s *tspan) bool {
	for ; s != nil; s = s.parent {
		if s == a {
			return true
		}
	}
	return false
}

// lines returns the lines of the tree on the screen. A span that is not
// unfolded is folded: a fold never hides a task, so below a folded line stand
// the nearest spans of a task's life, each folded in its turn unless the
// person unfolded it. An unfolded line has its own children, each folded.
func (t *tree) lines(unfolded map[spanKey]bool) []tline {
	type item struct {
		s         *tspan
		depth, up int
	}
	var out []tline
	var todo []item
	for i := len(t.roots) - 1; i >= 0; i-- {
		todo = append(todo, item{t.roots[i], 0, -1})
	}
	for len(todo) > 0 {
		it := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if t.skipped(it.s) {
			for i := len(it.s.kids) - 1; i >= 0; i-- {
				todo = append(todo, item{it.s.kids[i], it.depth, it.up})
			}
			continue
		}
		l := tline{s: it.s, depth: it.depth, up: it.up}
		below := it.s.kids
		if !unfolded[it.s.key] {
			below, l.hidden, l.hiddenErr = t.foldOf(it.s)
			l.hidden += it.s.extra
			l.hiddenErr = l.hiddenErr || it.s.extraErr
		}
		out = append(out, l)
		for i := len(below) - 1; i >= 0; i-- {
			todo = append(todo, item{below[i], it.depth + 1, len(out) - 1})
		}
	}
	return out
}

// opening returns the lines of a view that starts with the lines given: a
// view of one line unfolds it, and the only line below it, and so on, until a
// line has more than one line below it or nothing. It sets unfold, and calls
// unfolded, when it is not nil, for each line that it unfolds.
func (t *tree) opening(lines []tline, unfold map[spanKey]bool, unfolded func(*tspan)) []tline {
	if len(lines) != 1 {
		return lines
	}
	for cur := lines[0]; cur.hidden > 0; {
		unfold[cur.s.key] = true
		if unfolded != nil {
			unfolded(cur.s)
		}
		lines = t.lines(unfold)
		var below []tline
		for i, l := range lines {
			if l.s == cur.s {
				for _, k := range lines[i+1:] {
					if k.up == i {
						below = append(below, k)
					}
				}
			}
		}
		if len(below) != 1 {
			break
		}
		cur = below[0]
	}
	return lines
}

// foldOf returns what the fold of s leaves on the screen: the nearest spans
// of a task's life below it, in order, and the count of the spans that it
// hides and whether one of them is an error. The spans below a life are the
// life's to hide. A span whose line is left out counts for nothing, and its
// children stand in its place.
func (t *tree) foldOf(s *tspan) (lives []*tspan, hidden int, hiddenErr bool) {
	todo := slices.Clone(s.kids)
	slices.Reverse(todo)
	for len(todo) > 0 {
		c := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if !t.skipped(c) {
			if c.isLife() {
				lives = append(lives, c)
				continue
			}
			hidden++
			hiddenErr = hiddenErr || c.err
		}
		for i := len(c.kids) - 1; i >= 0; i-- {
			todo = append(todo, c.kids[i])
		}
	}
	return lives, hidden, hiddenErr
}

// isLife says that the span is the span of a task's life.
func (s *tspan) isLife() bool {
	return s.name == otlp.TaskSpanName && s.key.speaker == "system"
}
