package top

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/runner"
)

// The sections of the facts of a task's tethers.
const (
	holdRefused = "refused"
	holdOpened  = "opened"
)

const (
	// factLines is the most lines that a read of the facts asks for.
	factLines = 1000
	// factBytes is near the most bytes that the Runner gives of the end of a
	// log, by its default limit: an answer that long can leave out older facts.
	factBytes = 1<<20 - 64<<10
	// maxFactLine is the most bytes of one line that the view reads.
	maxFactLine = 64 << 10
	// maxPlaces is the most places of one section, and maxResolved the most
	// addresses that the view holds a name of. A task chooses both.
	maxPlaces   = 256
	maxResolved = 4096
)

// tetherFact is a line of the stream tether of Output, as sealab-tether writes it
// (tether/docs/reference.md, "The facts").
type tetherFact struct {
	T         time.Time `json:"t"`
	Ev        string    `json:"ev"`
	Dir       string    `json:"dir"`
	Proto     string    `json:"proto"`
	Addr      string    `json:"addr"`
	Port      int       `json:"port"`
	Name      string    `json:"name"`
	Why       string    `json:"why"`
	Allowance string    `json:"allowance"`
	Up        int64     `json:"up"`
	Down      int64     `json:"down"`
	Count     int64     `json:"count"`
	Of        string    `json:"of"`
	Addrs     []string  `json:"addrs"`
}

// placeKey says which line of a section a fact is of. place has "in " before
// it for a fact that came in.
type placeKey struct{ place, proto string }

// place is one line of a section: what the facts of one place say.
type place struct {
	at  time.Time
	seq int
	// name is the name of an address, and why the reason of the last refusal.
	name, why, allowance string
	// refused counts the refusals, and opens and closes the connections that
	// opened and that closed.
	refused, opens, closes int64
	up, down               int64
}

// placeSet is the places of one section. gone counts the places that left for
// the bound, and left the refusals or the openings that sealab-tether left out.
type placeSet struct {
	places     map[placeKey]*place
	gone, left int64
}

// at returns the place of key with a fact at the time t, and makes room for a
// new one past maxPlaces by the oldest.
func (s *placeSet) at(key placeKey, t time.Time, seq int) *place {
	p, ok := s.places[key]
	if !ok {
		if len(s.places) >= maxPlaces {
			keys := slices.Collect(maps.Keys(s.places))
			delete(s.places, slices.MinFunc(keys, func(a, b placeKey) int { return s.newer(b, a) }))
			s.gone++
		}
		p = &place{}
		s.places[key] = p
	}
	p.at, p.seq = t, seq
	return p
}

// newer orders the places a and b, the newest first.
func (s *placeSet) newer(a, b placeKey) int {
	x, y := s.places[a], s.places[b]
	return cmp.Or(y.at.Compare(x.at), cmp.Compare(y.seq, x.seq))
}

// factState is what one read of the facts gave.
type factState struct {
	refused, opened placeSet
	// resolved holds the name of each address that a name resolved to, and ""
	// for an address of two names.
	resolved map[string]string
	// lines counts the lines, unread those that the view cannot read, and
	// first and firstBytes those from before the answer began.
	lines, unread, first, firstBytes int
}

func newFactState() *factState {
	return &factState{refused: placeSet{places: map[placeKey]*place{}}, opened: placeSet{places: map[placeKey]*place{}}, resolved: map[string]string{}}
}

// older says that the log can hold facts before those that the read gave.
func (s *factState) older() bool { return s.first >= factLines || s.firstBytes >= factBytes }

// add takes one line of the facts of a read whose answer began at the time
// began. A line of no time counts as one from before.
func (s *factState) add(line []byte, began time.Time) {
	var f tetherFact
	err := json.Unmarshal(line, &f)
	s.lines++
	if err != nil || !f.T.After(began) {
		s.first++
		s.firstBytes += len(line) + 1
	}
	if err != nil {
		s.unread++
		return
	}
	name, addr := clip(f.Name, 256), clip(f.Addr, 64)
	switch f.Ev {
	case "resolve":
		for _, a := range f.Addrs {
			a = clip(a, 64)
			if was, ok := s.resolved[a]; ok && was != name {
				s.resolved[a] = ""
			} else if ok || len(s.resolved) < maxResolved {
				s.resolved[a] = name
			}
		}
	case "left-out":
		switch f.Of {
		case "":
			s.opened.left = plus(s.opened.left, max(f.Count, 1))
		case "resolve":
			// A lookup is no opening and no refusal.
		default:
			s.unread++
		}
	case "open", "close", "refuse", "refuse-name":
		refusal := f.Ev == "refuse" || f.Ev == "refuse-name"
		if refusal && f.Why == "left-out" {
			s.refused.left = plus(s.refused.left, max(f.Count, 1))
			return
		}
		key := placeKey{proto: clip(f.Proto, 16)}
		resolved := ""
		switch {
		case name != "" && f.Port != 0:
			key.place = name + ":" + strconv.Itoa(f.Port)
		case name != "":
			key.place = name
		case f.Port != 0:
			key.place, resolved = net.JoinHostPort(addr, strconv.Itoa(f.Port)), s.resolved[addr]
		default:
			key.place, resolved = addr, s.resolved[addr]
		}
		if f.Dir == "in" {
			key.place = "in " + key.place
		}
		set := &s.opened
		if refusal {
			set = &s.refused
		}
		p := set.at(key, f.T, s.lines)
		p.name = resolved
		switch f.Ev {
		case "open":
			p.opens, p.allowance = p.opens+1, f.Allowance
		case "close":
			p.closes++
			p.up, p.down = plus(p.up, f.Up), plus(p.down, f.Down)
		default:
			p.refused, p.why = p.refused+1, clip(f.Why, 64)
		}
	default:
		s.unread++
	}
}

// facts reads the facts of the tethers of one task, until its end.
type facts struct {
	mu sync.Mutex
	// state is what the last read gave, or nil before the first answer. err is
	// why the last read failed, and lost says that the facts are gone.
	state *factState
	err   string
	lost  bool
	// changed has one element while the screen lacks a change.
	changed chan struct{}
}

func newFacts() *facts { return &facts{changed: make(chan struct{}, 1)} }

func (f *facts) change(g func()) {
	f.mu.Lock()
	g()
	f.mu.Unlock()
	select {
	case f.changed <- struct{}{}:
	default:
	}
}

// read follows the facts of the task id. A follow that is cut starts again,
// as the log of the view of an output does: the end of the facts comes again
// then, and takes the place of what the view had. After the end of the task,
// one more read gives the last facts.
func (f *facts) read(ctx context.Context, c *client, id string) {
	follow := true
	for wait := retryFirst; ; {
		began := time.Now()
		answered, err := f.copy(ctx, c, id, follow)
		switch {
		case ctx.Err() != nil:
			return
		case err == nil && follow:
			follow, wait = false, retryFirst
			continue
		case err == nil:
			return
		case isCode(err, "not_found"):
			f.change(func() { f.err, f.lost = "", true })
			return
		}
		if answered || time.Since(began) > wait {
			wait = retryFirst
		}
		// A cut of an answer is no failure to tell: the next read heals it.
		if !answered {
			f.change(func() { f.err = err.Error() })
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, retryMost)
	}
}

// copy reads Output once, and says whether an answer came, and why it ended:
// nil for an answer that is whole. The facts of the answer take the place of
// those of the last read at the first line, and at once when there is none.
func (f *facts) copy(ctx context.Context, c *client, id string, follow bool) (bool, error) {
	var resp *http.Response
	tasks, err := c.system(ctx, find.Task)
	if err == nil {
		resp, err = c.send(ctx, c.stream, http.MethodPost, find.URL(tasks, "Output"), map[string]any{"task": id, "stream": "tether", "lines": factLines, "follow": follow})
	}
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	// The Runner reads the end of the log before it answers, so a fact written
	// until now can be one of the lines of the read.
	began := time.Now()
	next, taken := newFactState(), false
	take := func() { f.state, taken = next, true }
	f.change(func() {
		f.err = ""
		if f.state == nil || f.state.lines == 0 {
			take()
		}
	})
	add := func(line []byte, long bool) {
		f.change(func() {
			if long {
				next.lines, next.unread = next.lines+1, next.unread+1
			} else {
				next.add(line, began)
			}
			take()
		})
	}
	r := bufio.NewReaderSize(resp.Body, maxFactLine)
	long := false
	for {
		line, err := r.ReadSlice('\n')
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			long = true
			continue
		case err != nil && !errors.Is(err, io.EOF):
			return true, err
		}
		// A line that a cut ended is read again, and so is not read here.
		if line = []byte(strings.TrimRight(string(line), "\r\n")); len(line) > 0 || long {
			add(line, long)
		}
		long = false
		if err != nil {
			// A task that the host lost has no facts: the view keeps those
			// that it had.
			if !taken {
				f.change(func() { f.lost = true })
			}
			return true, nil
		}
	}
}

// factSections are the sections refused and opened of a view of a task, and
// what the one line of a small pane says of the refusals, with bad when that is
// a refusal.
type factSections struct {
	refused, opened holdSection
	note            string
	bad             bool
	err             string
}

// sections writes the sections from what f has, for a task with tethers. A
// section that frozen names keeps the order of order, which sections writes,
// with each new place after the others. gone says that the task's facts went
// with its host.
func (f *facts) sections(tethers []holdTether, order map[string][]placeKey, frozen func(string) bool, gone bool) factSections {
	f.mu.Lock()
	defer f.mu.Unlock()
	state := f.state
	if state == nil {
		out := factSections{refused: holdSection{word: holdRefused, unread: true}, opened: holdSection{word: holdOpened, unread: true}, err: f.err}
		if f.err == "" && !f.lost {
			return out
		}
		state = newFactState()
	}
	missing := f.err != "" || f.lost || gone && state.lines == 0 || state.older() || state.unread > 0
	trailers := func(set *placeSet, what string) []holdRow {
		var rows []holdRow
		add := func(text string) { rows = append(rows, holdRow{cells: []string{text}, loose: true}) }
		if set.left > 0 {
			add(fmt.Sprintf("%d %s left out", set.left, what))
		}
		if set.gone > 0 {
			add(fmt.Sprintf("%d places left out", set.gone))
		}
		if state.older() {
			add("older facts not read")
		}
		if state.unread > 0 {
			add(fmt.Sprintf("%d lines not read", state.unread))
		}
		return rows
	}
	section := func(word, what string, set *placeSet, cells func(*place) []string) (holdSection, []string) {
		keys := slices.SortedFunc(maps.Keys(set.places), set.newer)
		if frozen(word) {
			var kept []placeKey
			for _, k := range order[word] {
				if _, ok := set.places[k]; ok {
					kept = append(kept, k)
				}
			}
			for _, k := range keys {
				if !slices.Contains(kept, k) {
					kept = append(kept, k)
				}
			}
			keys = kept
		}
		order[word] = keys
		widest := 0
		for _, p := range set.places {
			widest = max(widest, len(strconv.FormatInt(p.count(), 10)))
		}
		var rows []holdRow
		var places []string
		for _, k := range keys {
			p := set.places[k]
			when := "-"
			if !p.at.IsZero() {
				when = p.at.Local().Format("15:04:05")
			}
			line := []string{when, fmt.Sprintf("%*d×", widest, p.count()), strings.TrimSuffix(k.place+" "+k.proto, " ")}
			line = append(line, cells(p)...)
			if p.name != "" {
				line = append(line, p.name)
			}
			rows = append(rows, holdRow{name: k.place, cells: line})
			places = append(places, k.place)
		}
		s := newHoldSection(word, append(rows, trailers(set, what)...))
		s.total = strconv.Itoa(len(keys))
		if missing || set.gone > 0 || set.left > 0 {
			s.total += "+"
		}
		return s, places
	}
	refused, places := section(holdRefused, "refusals", &state.refused, func(p *place) []string {
		why := "no tether"
		if p.why != "no-allowance" {
			why = strings.ReplaceAll(p.why, "-", " ")
		}
		return []string{why}
	})
	refused.bad = len(places) > 0 || state.refused.left > 0
	opened, openedPlaces := section(holdOpened, "openings", &state.opened, func(p *place) []string {
		path := ""
		if i := slices.IndexFunc(tethers, func(t holdTether) bool { return slices.Contains(runner.Rules(t.Text), p.allowance) }); i >= 0 {
			path = tethers[i].Name
		}
		return []string{dash(path), "up " + bytesOf(uint64(p.up)), "down " + bytesOf(uint64(p.down))}
	})
	// A folded line names the places, and no last line.
	refused.folded = func(head string, width int) string { return foldedLine(head, places, width-1) }
	opened.folded = func(head string, width int) string { return foldedLine(head, openedPlaces, width-1) }
	out := factSections{refused: refused, opened: opened, bad: refused.bad, err: f.err}
	if refused.total != "0" {
		out.note = refused.total + " refused"
	}
	return out
}

// count is the count of the facts of a place: its refusals, or its
// connections, of which a read can have the open or the close alone.
func (p *place) count() int64 { return max(p.refused, p.opens, p.closes) }
