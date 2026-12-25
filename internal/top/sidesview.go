package top

// This file is the part of a view that shows the two sides of a realm and who
// holds a server: the read of them, and the lines of a set.

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"
)

// sidesView is what a view keeps of the reads of the sides. run reads off the
// application's goroutine. sides, err, opened and members are read and written
// on it alone.
type sidesView struct {
	ctx context.Context
	c   *client
	// queue runs f on the application's goroutine and draws.
	queue func(f func())
	// of is the id of the realm whose served names the view shows, or empty.
	of string
	// home is the id of the realm that the view is of or in, or empty for the
	// root and the host. Its removal ends the reads.
	home string
	// reading ends the reads of the sides, by stop. A set still opens after it.
	reading context.Context
	stop    context.CancelFunc
	// wants, when it is not nil, names the servers that the view shows the
	// holders of, but for those of the names that of serves.
	wants func(*sides) []string
	// reads, when it is not nil, names the path that one read of the sides
	// reads the description of too, or "".
	reads func(*sides) string
	// changed writes the view after a change.
	changed func()

	sides *sides
	err   string
	// opened are the paths of the sets that the person opened, and members
	// what GET of each set says.
	opened  map[string]bool
	members map[string]*described
}

func newSidesView(ctx context.Context, c *client, queue func(func()), of string) *sidesView {
	reading, stop := context.WithCancel(ctx)
	return &sidesView{ctx: ctx, reading: reading, stop: stop, c: c, queue: queue, of: of, home: of, opened: map[string]bool{}, members: map[string]*described{}}
}

// run reads the sides now and then each holdersEvery, until the context ends,
// stop ends the reads, or a read finds that the realm home is removed. The view
// keeps the sides of the read before.
func (v *sidesView) run(every time.Duration) {
	for {
		s, err := v.c.readSides(v.reading, v.of, v.wants)
		if err == nil && v.reads != nil {
			if p := v.reads(s); p != "" {
				s.described[p] = v.c.describe(v.reading, p)
			}
		}
		if v.reading.Err() != nil || err == nil && s.gone(v.home) {
			return
		}
		v.queue(func() { v.take(s, err) })
		select {
		case <-v.reading.Done():
			return
		case <-time.After(every):
		}
	}
}

// take shows a read. A read that failed keeps what the view showed.
func (v *sidesView) take(s *sides, err error) {
	if err != nil {
		v.err = "the last read failed: " + err.Error()
	} else {
		v.sides, v.err = s, ""
		for p, d := range s.described {
			v.members[p] = &d
		}
	}
	v.changed()
}

// note says what the list of the holders lacks, or "".
func (v *sidesView) note() string {
	if v.sides == nil {
		return v.err
	}
	note := v.sides.note()
	if v.err != "" {
		note = strings.TrimPrefix(note+"; "+v.err, "; ")
	}
	return note
}

// toggle opens or closes the set at the path. It reads the set when a person
// opens it and no read gave it.
func (v *sidesView) toggle(p string, open bool) {
	if !open {
		delete(v.opened, p)
		// A set that a read of the sides gave stays: the next opening shows it.
		if v.sides == nil || v.sides.described[p].members == nil {
			delete(v.members, p)
		}
		v.changed()
		return
	}
	v.opened[p] = true
	if v.members[p] == nil {
		go func() {
			d := v.c.describe(v.ctx, p)
			if v.ctx.Err() == nil {
				v.queue(func() {
					if v.opened[p] {
						v.members[p] = &d
						v.changed()
					}
				})
			}
		}()
	}
	v.changed()
}

// memberRows are the lines of the members of the set at p, depth sets down,
// with gap empty columns between the name and the protocol.
func (v *sidesView) memberRows(p string, depth, gap int) []holdRow {
	row := func(name, protocol string) holdRow {
		cells := append([]string{strings.Repeat("  ", depth) + name}, make([]string, gap)...)
		return holdRow{name: name, cells: append(cells, protocol), depth: depth}
	}
	d := v.members[p]
	switch {
	case d == nil:
		return []holdRow{row("…", "")}
	case d.why != "":
		r := row("-", bound(d.why, 200))
		r.loose = true
		return []holdRow{r}
	}
	var out []holdRow
	for _, m := range d.members {
		protocol := dash(bound(m.protocol, 128))
		switch {
		case m.why != "":
			protocol = bound(m.why, 200)
		case m.set:
			protocol = "a set"
		}
		r := row(bound(m.name, 64), protocol)
		r.loose = m.why != ""
		if m.set && m.path != "" && m.why == "" {
			r.set, r.opened = m.path, v.opened[m.path]
		}
		out = append(out, r)
		if r.opened {
			out = append(out, v.memberRows(m.path, depth+1, gap)...)
		}
	}
	if d.more > 0 {
		members := "members"
		if d.more == 1 {
			members = "member"
		}
		text := fmt.Sprintf("%s%d %s left out", strings.Repeat("  ", depth), d.more, members)
		out = append(out, holdRow{cells: []string{text}, depth: depth, more: d.more, loose: true})
	}
	return out
}

// stopped is the reason that a view gives in a read that is not whole, in the
// place of one that rests on a path that the read did not find.
const stopped = "the read stopped at its bound"

// serves is the section of the names that the realm with the id of the view
// serves.
func (v *sidesView) serves() holdSection {
	if v.sides == nil {
		return holdSection{word: holdServes, unread: true}
	}
	s := v.sides
	realm := s.name(v.of)
	var rows []holdRow
	for _, n := range s.names {
		server := path.Join("/", realm, n.name)
		protocol, why, set := s.protocolIn(realm, n.name), "", ""
		if protocol == "" {
			switch p := s.pathTo(server); {
			case p != "":
				d := s.described[p]
				protocol, why = d.protocol, d.why
				if d.set {
					protocol, set = "a set", p
				}
			case s.cut:
				why = stopped
			case n.local:
				why = "the host reads a local name only through a path that leads to it"
			default:
				why = "no path of this socket leads to it, and Show gives no protocol"
			}
		}
		cells := dashes("./"+n.name, n.by, bound(protocol, 128), heldBy(s.holders(server), s.cut))
		if why != "" {
			cells = append(cells, bound(why, 200))
		}
		r := holdRow{name: "./" + n.name, cells: cells, set: set, opened: v.opened[set]}
		rows = append(rows, r)
		if r.opened {
			rows = append(rows, v.memberRows(set, 1, 1)...)
		}
	}
	return newHoldSection(holdServes, rows)
}

// gone says that the realm with the id is removed. No id is no realm to lose.
func (s *sides) gone(id string) bool {
	name := s.name(id)
	return id != "" && (name == "" || s.removed[name])
}

// name returns the name of the realm with the id, and "" for the caller's own
// realm.
func (s *sides) name(id string) string {
	for _, r := range s.snap.realms {
		if r.ID == id {
			return r.Name
		}
	}
	return ""
}
