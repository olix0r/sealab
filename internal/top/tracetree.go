package top

import (
	"cmp"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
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
	// folds and rows memoize what lines asks of the span: the tree is one
	// read, so they hold until the next read makes another.
	folds *foldInfo
	rows  []kidRow
}

// foldInfo is what the fold of a span leaves: the nearest spans of a task's
// life below it, the count of the spans that it hides, and whether one of them
// is an error.
type foldInfo struct {
	lives  []*tspan
	hidden int
	err    bool
}

// repeats are the spans below one parent that have one name and one outcome:
// they are one row, which Right opens into the spans.
type repeats struct {
	// key is the key of the unfold map that says the row is open.
	key     spanKey
	members []*tspan
	// total and longest are the times of the members that ended, and end is the
	// latest end among them.
	total, longest time.Duration
	end            time.Time
	open           bool
	// ended says that a member ended, so that longest is a time.
	ended bool
	// hidden counts the spans below the members, and hiddenErr says that one
	// of them is an error.
	hidden    int
	hiddenErr bool
}

// kidRow is what stands for the spans below a span: one span, or repeats.
type kidRow struct {
	s   *tspan
	rep *repeats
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
	// built counts the lines that lines made.
	built int
	// span is the time of the spans, which bounds memoizes.
	span *spanTime
}

// spanTime is the time that the spans of a tree cover: the first start, the
// last end of the spans that ended, the last start of the spans that run, and
// whether any runs. A span that runs reaches to now.
type spanTime struct {
	first, ended, lastOpen time.Time
	running                bool
}

// times returns the spanTime of the tree, which it counts once: a read makes a
// new tree.
func (t *tree) times() *spanTime {
	if t.span != nil {
		return t.span
	}
	st := &spanTime{}
	for i, s := range t.spans {
		if i == 0 || s.start.Before(st.first) {
			st.first = s.start
		}
		if s.open {
			st.running = true
			st.lastOpen = maxTime(st.lastOpen, s.start)
		} else if e := s.start.Add(s.dur); e.After(st.ended) {
			st.ended = e
		}
	}
	t.span = st
	return st
}

// bounds returns the time of the trace: from the start of its first span to
// the end of its last, and to now for an open span.
func (t *tree) bounds(now time.Time) (t0, t1 time.Time) {
	st := t.times()
	t1 = st.ended
	if st.running {
		t1 = maxTime(t1, maxTime(now, st.lastOpen))
	}
	return st.first, t1
}

// tline is a line of the tree on the screen.
type tline struct {
	s *tspan
	// depth is the place of the line on the screen, and up the index of the
	// line of its parent on the screen, or -1.
	depth, up int
	// hidden counts the spans that the fold of the line hides, and
	// hiddenErr says that one of them is an error.
	hidden    int
	hiddenErr bool
	// group is set for the closed line of repeats, whose span is the first of
	// them, and member for a line of the spans of repeats that are open.
	group, member *repeats
	// chain holds the levels of a line that is a chain, the first of them s.
	chain []*tspan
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
// nothing else to say: an ask of Run or a call of Spawn, with no error, above
// one span, which is a task's life. Its line is the task's. A store can hold the
// call of Run of an earlier Linker.
func (s *tspan) collapsed() bool {
	i := max(0, strings.LastIndexByte(s.name, '/'))
	service, endpoint := s.name[:i], s.name[i:]
	starts := s.name == otlp.ConnectionSpanName || find.Task.Is(service) && (endpoint == "/Run" || endpoint == "/Spawn")
	return s.key.speaker == "system" && starts &&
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
// Below one parent, the children of one name and one outcome are one line
// until the person opens it, and a span with one child is one line with that
// child while the chain goes on.
func (t *tree) lines(unfolded map[spanKey]bool) []tline {
	type item struct {
		row       kidRow
		member    *repeats
		depth, up int
	}
	var out []tline
	var todo []item
	push := func(rows []kidRow, depth, up int) {
		for i := len(rows) - 1; i >= 0; i-- {
			r := rows[i]
			if r.rep == nil || !unfolded[r.rep.key] {
				todo = append(todo, item{row: r, depth: depth, up: up})
				continue
			}
			for j := len(r.rep.members) - 1; j >= 0; j-- {
				todo = append(todo, item{row: kidRow{s: r.rep.members[j]}, member: r.rep, depth: depth, up: up})
			}
		}
	}
	push(t.rootRows(), 0, -1)
	for len(todo) > 0 {
		it := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		t.built++
		if r := it.row.rep; r != nil {
			out = append(out, tline{s: it.row.s, depth: it.depth, up: it.up, hidden: r.hidden, hiddenErr: r.hiddenErr, group: r})
			continue
		}
		l := tline{s: it.row.s, depth: it.depth, up: it.up, member: it.member}
		chain := t.chainFrom(l.s, unfolded)
		tail := chain[len(chain)-1]
		if len(chain) > 1 {
			l.chain = chain
			l.hidden = len(chain) - 1
			for _, c := range chain[1:] {
				l.hiddenErr = l.hiddenErr || c.err
			}
		}
		var below []kidRow
		if unfolded[tail.key] {
			below = t.kidRows(tail)
		} else {
			f := t.foldOf(tail)
			l.hidden += f.hidden + tail.extra
			l.hiddenErr = l.hiddenErr || f.err || tail.extraErr
			for _, life := range f.lives {
				below = append(below, kidRow{s: life})
			}
		}
		out = append(out, l)
		push(below, it.depth+1, len(out)-1)
	}
	return out
}

// rootRows returns the rows of the spans at the left edge: each is a row of
// its own.
func (t *tree) rootRows() []kidRow {
	var rows []kidRow
	for _, s := range t.flatten(t.roots) {
		rows = append(rows, kidRow{s: s})
	}
	return rows
}

// flatten returns the spans of list in order, with a span whose line is left
// out replaced by its children.
func (t *tree) flatten(list []*tspan) []*tspan {
	var out []*tspan
	todo := slices.Clone(list)
	slices.Reverse(todo)
	for len(todo) > 0 {
		c := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if !t.skipped(c) {
			out = append(out, c)
			continue
		}
		for i := len(c.kids) - 1; i >= 0; i-- {
			todo = append(todo, c.kids[i])
		}
	}
	return out
}

// kidRows returns the rows of the children of p, in the order of the first
// span of each. Children of one name and one outcome are one row of repeats,
// but a span of a task's life stays alone, and so does a span that has a task's
// life below it: a fold of repeats must not hide a task.
func (t *tree) kidRows(p *tspan) []kidRow {
	if p.rows != nil {
		return p.rows
	}
	type shape struct {
		name string
		err  bool
	}
	var rows []kidRow
	at := map[shape]int{}
	for _, c := range t.flatten(p.kids) {
		f := t.foldOf(c)
		if c.isLife() || len(f.lives) > 0 {
			rows = append(rows, kidRow{s: c})
			continue
		}
		k := shape{c.title(), c.err}
		i, ok := at[k]
		if !ok {
			at[k] = len(rows)
			rows = append(rows, kidRow{s: c, rep: &repeats{key: groupKey(p, c)}})
			i = len(rows) - 1
		}
		rows[i].rep.add(c, f)
	}
	for i, r := range rows {
		if r.rep != nil && len(r.rep.members) == 1 {
			rows[i].rep = nil
		}
	}
	if rows == nil {
		rows = []kidRow{}
	}
	p.rows = rows
	return rows
}

// connect returns the two parts of the line of the Linker's span of a
// connection: what was asked and reached, and of a refusal the status and the
// reason. It returns false for another span, and for one with neither, which
// keeps its name.
func (s *tspan) connect() (head, tail string, ok bool) {
	if s.name != otlp.ConnectionSpanName || s.key.speaker != "system" {
		return "", "", false
	}
	held, asked := s.facts["sealab.service"], strings.TrimPrefix(s.facts[otlp.ConnectionPathAttr], "/")
	head = "connect"
	if status := s.facts["http.response.status_code"]; status != "" && status != "101" {
		// The path as the client wrote it shows a mistake in it.
		if what := cmp.Or(asked, held); what != "" {
			head += " " + what
		}
		code, _ := strconv.Atoi(status)
		return head, status + " " + cmp.Or(s.facts[otlp.ConnectionReasonAttr], strings.ToLower(http.StatusText(code))), true
	}
	name := cmp.Or(held, asked)
	if name == "" {
		return "", "", false
	}
	head += " " + name
	if root := s.facts["sealab.host_service"]; root != "" && root != name {
		head += " → " + root
	}
	return head, "", true
}

// title is what the line of the span says in the place of its name: two spans
// are repeats only when it is one.
func (s *tspan) title() string {
	head, tail, ok := s.connect()
	switch {
	case !ok:
		return s.name
	case tail == "":
		return head
	}
	return head + ": " + tail
}

// groupKey returns the key of the unfold map for the repeats of the span c
// below p. An id is a sender's text, and a key that it forges at worst opens
// or closes repeats.
func groupKey(p, c *tspan) spanKey {
	k := p.key
	k.id += "\x00" + c.title()
	if c.err {
		k.id += "\x00error"
	}
	return k
}

// add takes the span c, whose fold is f, as a member.
func (r *repeats) add(c *tspan, f *foldInfo) {
	r.members = append(r.members, c)
	r.hidden += f.hidden + c.extra
	r.hiddenErr = r.hiddenErr || f.err || c.extraErr
	if c.open {
		r.open = true
		return
	}
	r.ended = true
	r.total += c.dur
	r.longest = max(r.longest, c.dur)
	if e := c.end(time.Time{}); e.After(r.end) {
		r.end = e
	}
}

// chainFrom returns the levels of the chain that starts at s: s alone when it is
// unfolded, is the life of a task or has more or less than one child, and else s
// and its child while that child is no life and has no line of its own to leave
// out. An unfolded span ends a chain: the person opened it.
func (t *tree) chainFrom(s *tspan, unfolded map[spanKey]bool) []*tspan {
	chain := []*tspan{s}
	if s.isLife() {
		return chain
	}
	for cur := s; !unfolded[cur.key] && cur.extra == 0 && len(cur.kids) == 1; {
		c := cur.kids[0]
		if t.skipped(c) || c.isLife() {
			break
		}
		chain = append(chain, c)
		cur = c
	}
	return chain
}

// opens returns the keys that Right sets to open the line, or none for a line
// with nothing to open.
func (t *tree) opens(l tline) []spanKey {
	switch {
	case l.group != nil:
		return []spanKey{l.group.key}
	case len(l.chain) > 1:
		var keys []spanKey
		for _, c := range l.chain[:len(l.chain)-1] {
			keys = append(keys, c.key)
		}
		return keys
	case l.hidden > 0:
		return []spanKey{l.s.key}
	}
	return nil
}

// shuts returns the keys that Left deletes to close the line, or none for a
// line that is closed. A line that was a chain opened into levels closes with
// the levels below it that are open and have one child.
func (t *tree) shuts(l tline, unfolded map[spanKey]bool) []spanKey {
	switch {
	case l.group != nil:
		return nil
	case len(l.chain) > 1:
		if tail := l.chain[len(l.chain)-1]; unfolded[tail.key] {
			return []spanKey{tail.key}
		}
	case unfolded[l.s.key]:
		keys := []spanKey{l.s.key}
		for cur := l.s; len(cur.kids) == 1 && unfolded[cur.kids[0].key] && !cur.kids[0].isLife() && !t.skipped(cur.kids[0]); {
			cur = cur.kids[0]
			keys = append(keys, cur.key)
		}
		return keys
	}
	return nil
}

// running says that the line shows a span that runs, or repeats of which one
// runs.
func (l tline) running() bool { return l.s.open || l.group != nil && l.group.open }

// holds says that the line stands for the span: it is the line's span, or one
// of the spans of its repeats or of its chain.
func (l tline) holds(k spanKey) bool {
	if l.s.key == k {
		return true
	}
	for _, c := range l.chain {
		if c.key == k {
			return true
		}
	}
	if l.group != nil {
		for _, m := range l.group.members {
			if m.key == k {
				return true
			}
		}
	}
	return false
}

// opening returns the lines of a view that starts with the lines given: a
// view of one line unfolds it, and the only line below it, and so on, until a
// line has more than one line below it or nothing. It sets unfold, and calls
// unfolded, when it is not nil, for each line that it unfolds.
func (t *tree) opening(lines []tline, unfold map[spanKey]bool, unfolded func(*tspan)) []tline {
	if len(lines) != 1 {
		return lines
	}
	for cur := lines[0]; ; {
		keys := t.opens(cur)
		if len(keys) == 0 {
			break
		}
		for _, k := range keys {
			unfold[k] = true
		}
		if unfolded != nil {
			unfolded(cur.s)
		}
		lines = t.lines(unfold)
		if cur.group != nil {
			break
		}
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

// foldOf returns what the fold of s leaves on the screen. The spans below a
// life are the life's to hide. A span whose line is left out counts for
// nothing, and its children stand in its place.
func (t *tree) foldOf(s *tspan) *foldInfo {
	if s.folds != nil {
		return s.folds
	}
	f := &foldInfo{}
	for _, c := range s.kids {
		if !t.skipped(c) {
			if c.isLife() {
				f.lives = append(f.lives, c)
				continue
			}
			f.hidden++
			f.err = f.err || c.err
		}
		g := t.foldOf(c)
		f.lives = append(f.lives, g.lives...)
		f.hidden += g.hidden
		f.err = f.err || g.err
	}
	s.folds = f
	return f
}

// isLife says that the span is the span of a task's life.
func (s *tspan) isLife() bool {
	return s.name == otlp.TaskSpanName && s.key.speaker == "system"
}
