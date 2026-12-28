package top

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
	"github.com/rivo/uniseg"

	"tangled.org/olix0r.net/sealab/internal/runner"
)

// The sections of what a realm holds, in the order of the view: the words
// that name them in the line of a section.
const (
	holdReaches   = "reaches"
	holdServes    = "serves"
	holdVolumes   = "volumes"
	holdImages    = "images"
	holdNetworks  = "networks"
	holdTethers   = "tethers"
	holdDevices   = "devices"
	holdVariables = "variables"
	holdDaemons   = "daemons"
)

// holdService, holdVolume, holdImage, holdNetwork, holdTether, holdDevice and
// holdDaemon are the members of a realm that Show of /sys/realm gives, as the view reads them.
type holdService struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	To       string `json:"to"`
	Source   string `json:"source"`
}

type holdVolume struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Mode   string `json:"mode"`
	Source string `json:"source"`
}

type holdImage struct {
	Image  string `json:"image"`
	Source string `json:"source"`
}

type holdNetwork struct {
	Network string `json:"network"`
	Source  string `json:"source"`
}

// holdTether is a tether of a realm, and of a task's Show.
type holdTether struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

type holdDevice struct {
	Device string `json:"device"`
	Source string `json:"source"`
}

type holdDaemon struct {
	Name  string   `json:"name"`
	State string   `json:"state"`
	Cron  string   `json:"cron"`
	Serve []string `json:"serve"`
	Local bool     `json:"local"`
}

// holdRow is a member of a section: its name, which the folded line lists,
// and the cells of its line when the section is open, the name first. service
// is the name of a service that Enter opens, or empty. set is the path of the
// set that Enter opens and closes below the line, or empty, and opened says
// that its members follow. depth counts the sets that the line is in. enter,
// when it is not nil, is what Enter does. loose says that the last cell widens
// no column. more, when it is not 0, says that the line stands for as many
// members that have no line. rest says that the line is a further line of the
// member above, and no member.
type holdRow struct {
	name    string
	cells   []string
	service string

	set    string
	opened bool
	depth  int
	enter  func()
	loose  bool
	more   int
	rest   bool
}

// holdSection is a section of what a realm holds. widths is the width of each
// column of its members' cells, the widest cell of the column: the columns
// stay put while the open section scrolls. unread says that no read gave the
// members yet, and open that there can be more members than rows.
type holdSection struct {
	word   string
	rows   []holdRow
	widths []int
	unread bool
	open   bool

	// total, when it is not empty, is the count of the section, and folded,
	// when it is not nil, writes the folded line after head in width cells.
	total  string
	folded func(head string, width int) string
	// wrap, when it is not nil, gives the rows for a part of width cells.
	wrap func(width int) []holdRow
	// bad says that the section holds a refusal: all of it but its word is in
	// the color of a failure.
	bad bool
}

// names are the names of the members, each once, for the folded line. The
// members of a set are none of them.
func (s holdSection) names() []string {
	var out []string
	for _, r := range s.rows {
		if r.depth == 0 && r.more == 0 && !r.rest {
			out = append(out, r.name)
		}
	}
	out = slices.Compact(out)
	if s.open {
		out = append(out, "…")
	}
	return out
}

// count is the count of the members of the section.
func (s holdSection) count() string {
	switch {
	case s.unread:
		return "…"
	case s.total != "":
		return s.total
	}
	n := 0
	for _, r := range s.rows {
		if r.depth == 0 && !r.rest {
			// A line that stands for members counts as them.
			n += max(r.more, 1)
		}
	}
	if s.open {
		return strconv.Itoa(n) + "+"
	}
	return strconv.Itoa(n)
}

// newHoldSection returns the section of the members rows. Each cell is
// measured as the line shows it, after oneLine, so that a "?" in the place of
// a character of no width keeps its column.
func newHoldSection(word string, rows []holdRow) holdSection {
	s := holdSection{word: word, rows: rows}
	for _, r := range rows {
		for i, c := range r.cells {
			c = oneLine(c)
			r.cells[i] = c
			if r.loose && i == len(r.cells)-1 {
				continue
			}
			if i == len(s.widths) {
				s.widths = append(s.widths, 0)
			}
			s.widths[i] = max(s.widths[i], uniseg.StringWidth(c))
		}
	}
	return s
}

// line is the line of the member i, each cell but the last padded to its
// column's width, with two spaces between columns.
func (s holdSection) line(i int) string {
	var b strings.Builder
	cells := s.rows[i].cells
	for j, c := range cells {
		if j > 0 {
			b.WriteString("  ")
		}
		b.WriteString(c)
		if j < len(cells)-1 {
			b.WriteString(strings.Repeat(" ", s.widths[j]-uniseg.StringWidth(c)))
		}
	}
	return b.String()
}

// holds returns the sections of what Show gave. A variable has its name and
// no value: a value can be a token, and the view never keeps it.
func (r *realmShow) holds() []holdSection {
	var services, volumes, images, networks, tethers, devices, variables, daemons []holdRow
	for _, s := range r.Services {
		services = append(services, holdRow{name: s.Name, cells: dashes(s.Name, s.Protocol, cmp.Or(s.Source, s.To)), service: s.Name})
	}
	for _, v := range r.Volumes {
		if v.Name == "" {
			// A volume that the host offers has its source alone.
			volumes = append(volumes, holdRow{name: v.Source, cells: dashes(v.Source)})
			continue
		}
		volumes = append(volumes, holdRow{name: v.Name, cells: dashes(v.Name, v.Path, v.Mode, v.Source)})
	}
	for _, i := range r.Images {
		images = append(images, holdRow{name: i.Image, cells: dashes(i.Image, i.Source)})
	}
	for _, n := range r.Networks {
		networks = append(networks, holdRow{name: n.Network, cells: dashes(n.Network, n.Source)})
	}
	tethers = tetherRows(r.Tethers)
	for _, d := range r.Devices {
		devices = append(devices, holdRow{name: d.Device, cells: dashes(d.Device, d.Source)})
	}
	for _, name := range slices.Sorted(maps.Keys(r.Env)) {
		variables = append(variables, holdRow{name: name, cells: []string{name}})
	}
	for _, d := range r.Daemons {
		daemons = append(daemons, holdRow{name: d.Name, cells: dashes(d.Name, d.State, d.Cron, servedNames(d.Serve, d.Local))})
	}
	return []holdSection{
		newHoldSection(holdReaches, services),
		newHoldSection(holdVolumes, volumes),
		newHoldSection(holdImages, images),
		newHoldSection(holdNetworks, networks),
		newHoldSection(holdTethers, tethers),
		newHoldSection(holdDevices, devices),
		newHoldSection(holdVariables, variables),
		newHoldSection(holdDaemons, daemons),
	}
}

// tetherRows are the lines of tethers: one for each rule, with the path on the
// first line of a tether alone.
func tetherRows(tethers []holdTether) []holdRow {
	var rows []holdRow
	for _, t := range tethers {
		for i, rule := range runner.Rules(t.Text) {
			if i == 0 {
				rows = append(rows, holdRow{name: t.Name, cells: dashes(t.Name, rule)})
				continue
			}
			rows = append(rows, holdRow{cells: []string{"", rule}, rest: true})
		}
	}
	return rows
}

// dashes returns the cells of a line, each as dash writes it.
func dashes(cells ...string) []string {
	for i, c := range cells {
		cells[i] = dash(c)
	}
	return cells
}

// foldedLine is the line of a folded section: its head, which sectionHeads gives,
// and the first names that fit in width cells. The names end with "…" when
// more follow.
func foldedLine(head string, names []string, width int) string {
	line := head
	if len(names) == 0 {
		return line
	}
	line += "  "
	shown := 0
	for i, n := range names {
		next := line
		if i > 0 {
			next += ", "
		}
		next += n
		room := next
		if i < len(names)-1 {
			room += ", …"
		}
		if uniseg.StringWidth(room) > width {
			break
		}
		line, shown = next, i+1
	}
	if shown < len(names) {
		if shown > 0 {
			line += ", "
		}
		line += "…"
	}
	return line
}

// sectionHeads returns the head of each section's line: its word, padded to
// the widest word, and its count, aligned right to the widest count, so that
// the counts and the names of every section start in one column.
func sectionHeads(sections []holdSection) []string {
	words, counts := 0, 0
	for _, s := range sections {
		words = max(words, uniseg.StringWidth(s.word))
		counts = max(counts, uniseg.StringWidth(s.count()))
	}
	heads := make([]string, len(sections))
	for i, s := range sections {
		pad := strings.Repeat(" ", words-uniseg.StringWidth(s.word))
		heads[i] = s.word + pad + " " + strings.Repeat(" ", counts-uniseg.StringWidth(s.count())) + s.count()
	}
	return heads
}

// holdAt is a place of the list of a realm's members: a section and one of
// its members, or the section's own line when member is -1.
type holdAt struct{ section, member int }

// holdView is the part of the upper part of a view of a realm that shows what
// the realm holds: one line for each section that shows, and the members of one
// open section, at most half of the pane's rows with it, which scroll.
type holdView struct {
	table    *fitTable
	sections []holdSection
	// hides says that a section with no member does not show.
	hides bool
	// open is the open section, or -1. scroll is the first member that the
	// open section shows, and rows the most lines that it takes with its own.
	open, scroll, rows int
	// width is the cells of a line, which the sections that wrap take.
	width int
	sel   holdAt
	// focused says that the part has the focus, and touched that a person
	// moved in it. moved, when it is not nil, runs after each move.
	focused, touched bool
	moved            func()
	// service opens the view of a service of the realm, and toggle opens or
	// closes the set of a line.
	service func(name string)
	toggle  func(path string, open bool)
}

func newHoldView(service func(string)) *holdView {
	h := &holdView{open: -1, service: service, rows: 1, sel: holdAt{0, -1}}
	h.table = &fitTable{Table: tview.NewTable().SetSelectedStyle(selectedStyle).SetSelectable(false, false)}
	h.table.SetBorder(true).SetTitle(strongTitle(" holds "))
	h.table.fit = func(int) { h.fill() }
	h.table.click = func(row int) { h.pick(row) }
	h.table.step = h.step
	// The second of two quick clicks on two lines selects its line and opens
	// nothing.
	h.table.double = func(row int) {
		if h.pick(row) {
			h.enter()
		}
	}
	return h
}

// set takes the sections that Show gave, and keeps what the person opened
// and selected as far as the sections still hold it.
func (h *holdView) set(sections []holdSection) {
	h.sections = sections
	h.wrap()
	if h.open >= 0 && h.open < len(sections) {
		h.scroll = min(h.scroll, max(len(sections[h.open].rows)-1, 0))
	}
	if h.sel.section >= len(sections) || h.sel.member >= len(h.sections[h.sel.section].rows) {
		h.sel = holdAt{min(h.sel.section, max(len(sections)-1, 0)), -1}
	}
	// No selection stays in a section that does not show.
	if places := h.places(); len(places) > 0 && h.sel.section < len(sections) && h.hidden(sections[h.sel.section]) {
		i := slices.IndexFunc(places, func(p holdAt) bool { return p.section > h.sel.section })
		if i < 0 {
			i = len(places) - 1
		}
		h.sel = places[i]
	}
	h.fill()
}

// size takes the size of the screen: an open section takes at most half of its
// height, with its own line, and a section that wraps takes its width, less
// the border of the part.
func (h *holdView) size(width, height int) {
	rows, wide := max(height/2, 2), max(width-2, 1)
	if rows == h.rows && wide == h.width {
		return
	}
	h.rows, h.width = rows, wide
	h.wrap()
	// Fewer lines leave the selection and the scroll within them.
	if h.sel.section < len(h.sections) && h.sel.member >= 0 {
		h.sel.member = min(h.sel.member, len(h.sections[h.sel.section].rows)-1)
	}
	if h.open >= 0 && h.open < len(h.sections) {
		h.scroll = max(min(h.scroll, len(h.sections[h.open].rows)-h.rows+1), 0)
	}
	h.fill()
}

// wrap writes the rows of the sections that wrap.
func (h *holdView) wrap() {
	for i, s := range h.sections {
		if s.wrap == nil || h.width == 0 {
			continue
		}
		w := newHoldSection(s.word, s.wrap(h.width))
		h.sections[i].rows, h.sections[i].widths = w.rows, w.widths
	}
}

// hidden says that the section s does not show.
func (h *holdView) hidden(s holdSection) bool { return h.hides && len(s.rows) == 0 }

// places returns the places that the selection moves over, in order.
func (h *holdView) places() []holdAt {
	var out []holdAt
	for i, s := range h.sections {
		if h.hidden(s) {
			continue
		}
		out = append(out, holdAt{i, -1})
		if i == h.open {
			for m := h.scroll; m < min(len(s.rows), h.scroll+h.rows-1); m++ {
				out = append(out, holdAt{i, m})
			}
		}
	}
	return out
}

// height is the rows that the part takes, with its border.
func (h *holdView) height() int {
	if len(h.sections) == 0 {
		return 0
	}
	// A view in which no section shows has one line, which says so.
	return max(len(h.places()), 1) + 2
}

// fill writes the lines of the table.
func (h *holdView) fill() {
	_, _, w, _ := h.table.GetInnerRect()
	h.table.Clear()
	places := h.places()
	if len(h.sections) > 0 && len(places) == 0 {
		h.table.SetCell(0, 0, tview.NewTableCell(cell("(the realm holds nothing)", max(w, 1))))
	}
	heads := sectionHeads(h.sections)
	for row, p := range places {
		s := h.sections[p.section]
		text := ""
		switch {
		case p.member >= 0:
			text = "  " + s.line(p.member)
		case p.section == h.open:
			text = heads[p.section]
		case s.folded != nil:
			text = s.folded(heads[p.section], w)
		default:
			text = foldedLine(heads[p.section], s.names(), w)
		}
		text = cell(text, max(w, 1))
		switch {
		case !s.bad:
		case p.member >= 0:
			text = paint(text)
		case len(text) > len(s.word):
			text = s.word + paint(text[len(s.word):])
		}
		h.table.SetCell(row, 0, tview.NewTableCell(text))
		if p == h.sel {
			h.table.Select(row, 0)
		}
	}
}

// pick selects the place on row of the table, when the row shows one. It says
// whether that place was the selection already.
func (h *holdView) pick(row int) (again bool) {
	places := h.places()
	if row < 0 || row >= len(places) {
		return false
	}
	again = places[row] == h.sel
	h.sel, h.touched = places[row], true
	h.fill()
	h.move()
	return again
}

// enter does what Enter does on the selection: it opens the section, opens or
// closes a set, or opens a view.
func (h *holdView) enter() {
	if h.sel.member < 0 {
		h.unfold()
		return
	}
	switch r := h.sections[h.sel.section].rows[h.sel.member]; {
	case r.set != "" && h.toggle != nil:
		h.toggle(r.set, !r.opened)
	case r.service != "" && h.service != nil:
		h.service(r.service)
	case r.enter != nil:
		r.enter()
	}
}

// setAt returns the set of the selected line, when it is one that opens.
func (h *holdView) setAt() (holdRow, bool) {
	if h.sel.member < 0 || h.toggle == nil {
		return holdRow{}, false
	}
	r := h.sections[h.sel.section].rows[h.sel.member]
	return r, r.set != ""
}

// focus says that the selection shows while the part has the focus.
func (h *holdView) focus(has bool) {
	h.focused = has
	h.table.SetSelectable(has, false)
	h.fill()
	h.move()
}

// move runs moved.
func (h *holdView) move() {
	if h.moved != nil {
		h.moved()
	}
}

// in says that the person has the selection in the section of the word.
func (h *holdView) in(word string) bool {
	return h.focused && h.sel.section < len(h.sections) && h.sections[h.sel.section].word == word
}

// order returns each place that the selection can take, the members of the
// open section included, whether or not they show.
func (h *holdView) order() []holdAt {
	var out []holdAt
	for i, s := range h.sections {
		if h.hidden(s) {
			continue
		}
		out = append(out, holdAt{i, -1})
		if i == h.open {
			for m := range s.rows {
				out = append(out, holdAt{i, m})
			}
		}
	}
	return out
}

// selectAt selects the place at index i of order, clamped, and scrolls the
// open section to keep the selection in sight.
func (h *holdView) selectAt(i int) {
	order := h.order()
	if len(order) == 0 {
		return
	}
	h.sel = order[min(max(i, 0), len(order)-1)]
	if window := h.rows - 1; h.sel.section == h.open && h.sel.member < 0 {
		h.scroll = 0
	} else if h.sel.section == h.open {
		if h.sel.member < h.scroll {
			h.scroll = h.sel.member
		}
		if h.sel.member >= h.scroll+window {
			h.scroll = h.sel.member - window + 1
		}
	}
	h.fill()
}

// step moves the selection by places of order: down when by is positive, and
// up when it is negative.
func (h *holdView) step(by int) {
	h.touched = true
	h.selectAt(slices.Index(h.order(), h.sel) + by)
	h.move()
}

// unfold opens the section of the selection, and folds the one that was
// open. A member has nothing to unfold.
func (h *holdView) unfold() {
	if h.sel.member < 0 && h.open != h.sel.section {
		h.open, h.scroll = h.sel.section, 0
		h.fill()
	}
}

// fold folds the open section of the selection, and selects its line.
func (h *holdView) fold() {
	if h.sel.section == h.open {
		h.open, h.scroll = -1, 0
	}
	h.sel.member = -1
	h.fill()
}

// key acts on a key while the part has the focus, and says whether it took
// the key.
func (h *holdView) key(ev *tcell.EventKey) bool {
	if len(h.places()) == 0 {
		// Show has not answered yet, or gave no member. The part has no line
		// to act on, and it takes its keys all the same, so the tree does not
		// get them. It leaves the tree the letters, also with Ctrl.
		return letterOf(ev) == 0 && ev.Key() != tcell.KeyRune && ev.Key() != tcell.KeyEscape && ev.Key() != tcell.KeyCtrlC
	}
	switch ev.Key() {
	case tcell.KeyDown:
		h.step(1)
	case tcell.KeyUp:
		h.step(-1)
	case tcell.KeyHome:
		h.selectAt(0)
	case tcell.KeyEnd:
		h.selectAt(len(h.order()) - 1)
	case tcell.KeyRight:
		if r, ok := h.setAt(); ok && !r.opened {
			h.toggle(r.set, true)
		}
		h.unfold()
	case tcell.KeyLeft:
		if r, ok := h.setAt(); ok && r.opened {
			h.toggle(r.set, false)
			break
		}
		h.fold()
	case tcell.KeyEnter:
		h.enter()
	default:
		return false
	}
	h.touched = true
	h.move()
	return true
}
