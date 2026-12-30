package linker

import (
	"fmt"
	"iter"
	"slices"
	"strings"
)

// The model of the Linker's tree. It holds what the contract
// (docs/realm-contract.md) and the descriptions of sealab.realm and
// sealab.task say, and nothing of how the Linker keeps it: a few plain maps,
// no ids, no prose, no files, no Runner. A realm is keyed by its path of names
// from the host, such as a/b. The model draws a handle for each realm and each
// task, in order of making, and the driver maps the Linker's ids to them.
// The model is no part of the program.

const (
	codeInvalid  = "invalid_argument"
	codeNotFound = "not_found"
	codeExists   = "already_exists"

	stateRunning = "running"
	stateExited  = "exited"
	stateStopped = "stopped"
)

type mRealm struct {
	handle  string
	key     string
	up      *mRealm           // the realm that it is directly below; nil for a top realm
	names   map[string]string // each name with the name of the source that it leads to
	images  map[string]string // each word with its full name
	given   map[string]string // each word with its source as its maker wrote it
	volumes map[string]string // each volume's name with its source as its maker wrote it
	gone    bool
}

type mTask struct {
	handle string
	label  string
	realm  *mRealm
	above  *mTask // the task that ran it with no realm named; nil when a realm was named
	image  string
	word   string
	state  string
	gone   bool
}

type model struct {
	realms  []*mRealm
	tasks   []*mTask
	volumes []string // the volumes that the host offers
}

func newModel(volumes ...string) *model { return &model{volumes: volumes} }

// The views are what the driver compares: the part of an answer that the
// model holds. Every slice is sorted, and nil when empty.

type tview struct {
	ID, Label, Realm, Image, Word, State, Below string
}

type lentry struct {
	ID, Name       string
	Names          []string // "name>to"
	Running, Ended int
}

type rview struct {
	ID, Name, Task string
	Names          []string // "name>to"
	Images         []string // "word>full name"
	Volumes        []string // "name>source"
	Tasks          []tview
	Realms         []lentry
}

type rootview struct {
	Name, Task string
	Services   []string
	Images     []string
	Volumes    []string
}

type removal struct {
	Stopped, Removed, Realms int
}

// realmRef names a realm as a caller does: by id, with obj the realm that the
// id names (nil for an id that names none), or by the text of a name.
type realmRef struct {
	byID bool
	obj  *mRealm
	text string
}

// taskRef names a task by id or by label.
type taskRef struct {
	byID  bool
	obj   *mTask
	label string
}

func (m *model) holds(c *mTask, name string) bool {
	if c == nil {
		return slices.Contains(rootHolds, name)
	}
	_, ok := c.realm.names[name]
	return ok
}

func realmOf(c *mTask) *mRealm {
	if c == nil {
		return nil
	}
	return c.realm
}

// below reports whether r is strictly below p; every realm is below the host.
func (r *mRealm) below(p *mRealm) bool {
	if p == nil {
		return true
	}
	return strings.HasPrefix(r.key, p.key+"/")
}

// under reports whether t is below c by the tasks that ran it with no realm
// named.
func (t *mTask) under(c *mTask) bool {
	for x := t.above; x != nil; x = x.above {
		if x == c {
			return true
		}
	}
	return false
}

// callable reports whether the task has a socket.
func (t *mTask) callable() bool { return !t.gone && t.state == stateRunning }

func (m *model) live() (rs []*mRealm) {
	for _, r := range m.realms {
		if !r.gone {
			rs = append(rs, r)
		}
	}
	return rs
}

func (m *model) byKey(key string) *mRealm {
	for _, r := range m.live() {
		if r.key == key {
			return r
		}
	}
	return nil
}

// rel is the name by which c writes r.
func rel(c *mTask, r *mRealm) string {
	if c == nil {
		return r.key
	}
	return strings.TrimPrefix(r.key, c.realm.key+"/")
}

// findRealm resolves ref as c's call does: a realm that c made, or nothing.
func (m *model) findRealm(c *mTask, ref realmRef) *mRealm {
	if c != nil && !m.holds(c, RealmService) {
		return nil
	}
	if ref.byID {
		if r := ref.obj; r != nil && !r.gone && r.below(realmOf(c)) {
			return r
		}
		return nil
	}
	key := ref.text
	if c != nil {
		key = c.realm.key + "/" + key
	}
	return m.byKey(key)
}

// sees reports whether x is in the scope of c's reads of sealab.task. A task
// reads itself: the contract names no such read, and the Linker allows it
// ("The caller and its scope").
func (m *model) sees(c *mTask, x *mTask) bool {
	if x.gone {
		return false
	}
	if c == nil || x == c || x.under(c) {
		return true
	}
	return m.holds(c, RealmService) && x.realm.below(c.realm)
}

// lead is the name that r's name n leads to in the realm stop, which is above
// r; for stop nil, the service of the system.
func (r *mRealm) lead(n string, stop *mRealm) string {
	for cur := r; cur != stop; cur = cur.up {
		n = cur.names[n]
	}
	return n
}

// sourceHolds reports whether the realm src, or the host for nil, holds name.
func (m *model) sourceHolds(src *mRealm, name string) bool {
	if src == nil {
		return slices.Contains(rootHolds, name)
	}
	_, ok := src.names[name]
	return ok
}

// modelRoot holds the words of the root, each with its full name.
var modelRoot = map[string]string{"img": "localhost/img", "tool": "localhost/tool"}

// checkImages gives the full name of each word of in below the realm src, or
// below the root for nil, or the code of the first source that fails. The word
// of each image and its source have the form of a word. A source of the wrong
// form is invalid before any source is looked up.
func checkImages(src *mRealm, in map[string]string) (map[string]string, string) {
	out := map[string]string{}
	for _, w := range slices.Sorted(mapsKeys(in)) {
		if !isWord(w) || !isWord(in[w]) {
			return nil, codeInvalid
		}
	}
	above := modelRoot
	if src != nil {
		above = src.images
	}
	for w, s := range in {
		f, ok := above[s]
		if !ok {
			return nil, codeNotFound
		}
		out[w] = f
	}
	return out, ""
}

func mapsKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// splitVolume reads SOURCE:NAME.
func splitVolume(v string) (src, name string) {
	src, name, _ = strings.Cut(v, ":")
	return src, name
}

// newRealm is sealab.realm/New. The contract gives no order among the refusals
// of a call that breaks several rules ("A realm's name", "A realm's services"):
// the model follows the Linker's, which is the parent, the names, the volumes,
// the images and last the name's own.
func (m *model) newRealm(c *mTask, name string, bind, images map[string]string, volumes []string) (*mRealm, string) {
	if !m.holds(c, RealmService) {
		return nil, codeNotFound
	}
	src := realmOf(c)
	key := name
	if c != nil {
		key = c.realm.key + "/" + name
	}
	if i := strings.LastIndex(name, "/"); i >= 0 {
		src = m.findRealm(c, realmRef{text: name[:i]})
		if src == nil {
			return nil, codeNotFound
		}
	}
	for _, r := range bind {
		if !m.sourceHolds(src, r) {
			return nil, codeNotFound
		}
	}
	vols := map[string]string{}
	for _, v := range volumes {
		s, n := splitVolume(v)
		if src == nil && !slices.Contains(m.volumes, s) {
			return nil, codeNotFound
		}
		if src != nil {
			if _, ok := src.volumes[s]; !ok {
				return nil, codeNotFound
			}
		}
		vols[n] = s
	}
	full, code := checkImages(src, images)
	if code != "" {
		return nil, code
	}
	if m.byKey(key) != nil {
		return nil, codeExists
	}
	r := &mRealm{handle: fmt.Sprintf("R%d", len(m.realms)), key: key, up: src,
		names: cloneMap(bind), images: full, given: cloneMap(images), volumes: vols}
	m.realms = append(m.realms, r)
	return r, ""
}

func cloneMap(in map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		out[k] = v
	}
	return out
}

// bind is sealab.realm/Bind. It changes nothing when it refuses. The contract
// gives no order among the refusals of a call that breaks several rules
// ("A realm's services"): the model follows the Linker's, which is an empty call,
// the realm, the names, a name that is bound already, and then the images.
func (m *model) bind(c *mTask, ref realmRef, bind, images map[string]string) (*mRealm, string) {
	if !m.holds(c, RealmService) {
		return nil, codeNotFound
	}
	if len(bind) == 0 && len(images) == 0 {
		return nil, codeInvalid
	}
	r := m.findRealm(c, ref)
	if r == nil {
		return nil, codeNotFound
	}
	for _, s := range bind {
		if !m.sourceHolds(r.up, s) {
			return nil, codeNotFound
		}
	}
	// A word that the realm holds is bound to its new source when it
	// differs, and a new word is added: both are resolved.
	fresh := map[string]string{}
	for w, s := range images {
		fresh[w] = s
	}
	full, code := checkImages(r.up, fresh)
	if code != "" {
		return nil, code
	}
	// A name bound to another name, or a word that leads to another full
	// name, is a change: it waits for every task of the realm and of each realm below it, and each realm
	// below must still resolve. A call that only adds is taken at any time.
	changes := false
	for l, s := range bind {
		if old, ok := r.names[l]; ok && old != s {
			changes = true
		}
	}
	for w, s := range images {
		if g, ok := r.given[w]; ok && g != s && r.images[w] != full[w] {
			changes = true
		}
	}
	if changes {
		set := m.subtree(r)
		for _, t := range m.tasks {
			if !t.gone && t.state == stateRunning && slices.Contains(set, t.realm) {
				return nil, codeInvalid
			}
		}
		for _, d := range set[1:] {
			for _, g := range d.given {
				// A word is added or bound again and never taken, so a
				// word of the realm above is still there.
				if _, ok := d.up.images[g]; !ok {
					return nil, codeInvalid
				}
			}
		}
	}
	for l, s := range bind {
		r.names[l] = s
	}
	for w, f := range full {
		r.images[w] = f
		r.given[w] = fresh[w]
	}
	// A realm below leads to what the realm above leads to now. The set is
	// in order of making, so each realm comes after the realm above it.
	for _, d := range m.subtree(r)[1:] {
		for w, g := range d.given {
			d.images[w] = d.up.images[g]
		}
	}
	return r, ""
}

// subtree returns r and every live realm below it.
func (m *model) subtree(r *mRealm) []*mRealm {
	var out []*mRealm
	for _, x := range m.live() {
		if x == r || x.below(r) {
			out = append(out, x)
		}
	}
	return out
}

// removeRealm is sealab.realm/Remove.
func (m *model) removeRealm(c *mTask, ref realmRef) (removal, string) {
	if !m.holds(c, RealmService) {
		return removal{}, codeNotFound
	}
	r := m.findRealm(c, ref)
	if r == nil {
		return removal{}, codeNotFound
	}
	var out removal
	set := m.subtree(r)
	for _, t := range m.tasks {
		if t.gone || !slices.Contains(set, t.realm) {
			continue
		}
		if t.state == stateRunning {
			out.Stopped++
		} else {
			out.Removed++
		}
		t.gone = true
	}
	for _, x := range set {
		x.gone = true
	}
	out.Realms = len(set)
	return out, ""
}

// isWord reports whether s has the form of an image word ("A realm's images"): a
// lower-case letter, then lower-case letters, digits or "-", at most 63 bytes.
func isWord(s string) bool {
	if s == "" || len(s) > 63 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, b := range []byte(s[1:]) {
		if !(b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || b == '-') {
			return false
		}
	}
	return true
}

// isFullName reports whether s is a full image name ("A realm's images"):
// host[:port]/path[:tag][@sha256:digest]. The host is localhost or has a dot,
// and is made of lower-case letters, digits, "." and "-", which begin and end
// with a letter or a digit. The port is digits. The path is one or more parts
// that follow a "/": each is runs of lower-case letters and digits, joined by
// ".", "_", "__" or a run of "-". The tag has at most 128 bytes: a letter of
// either case, a digit or "_", then those and "." and "-". The digest is 64 lower-case
// hexadecimal digits. Nothing else is a full name, so a name with a transport
// prefix, such as dir:5/x, is none.
func isFullName(s string) bool {
	if i := strings.Index(s, "@"); i >= 0 {
		digest, ok := strings.CutPrefix(s[i+1:], "sha256:")
		if !ok || len(digest) != 64 || !allOf(digest, isHex) {
			return false
		}
		s = s[:i]
	}
	head, rest, ok := strings.Cut(s, "/")
	if !ok {
		return false
	}
	host, port, hasPort := strings.Cut(head, ":")
	if hasPort && (port == "" || !allOf(port, isDigit)) {
		return false
	}
	if host == "" || !allOf(host, func(b byte) bool { return isLower(b) || isDigit(b) || b == '.' || b == '-' }) ||
		!isAlnum(host[0]) || !isAlnum(host[len(host)-1]) ||
		host != "localhost" && !strings.Contains(host, ".") {
		return false
	}
	if i := strings.LastIndex(rest, ":"); i >= 0 {
		tag := rest[i+1:]
		if tag == "" || len(tag) > 128 || !isTagByte(tag[0], false) || !allOf(tag, func(b byte) bool { return isTagByte(b, true) }) {
			return false
		}
		rest = rest[:i]
	}
	for _, part := range strings.Split(rest, "/") {
		if !isPathPart(part) {
			return false
		}
	}
	return true
}

// isPathPart reports whether s is a part of the path of a full image name.
func isPathPart(s string) bool {
	for i := 0; ; {
		start := i
		for i < len(s) && isAlnum(s[i]) {
			i++
		}
		if i == start {
			return false
		}
		if i == len(s) {
			return true
		}
		switch {
		case s[i] == '.':
			i++
		case strings.HasPrefix(s[i:], "__"):
			i += 2
		case s[i] == '_':
			i++
		case s[i] == '-':
			for i < len(s) && s[i] == '-' {
				i++
			}
		default:
			return false
		}
	}
}

func allOf(s string, ok func(byte) bool) bool {
	for _, b := range []byte(s) {
		if !ok(b) {
			return false
		}
	}
	return true
}

func isLower(b byte) bool { return b >= 'a' && b <= 'z' }
func isDigit(b byte) bool { return b >= '0' && b <= '9' }
func isAlnum(b byte) bool { return isLower(b) || isDigit(b) }

// isTagByte reports whether b can be in a tag: a letter of either case, a
// digit or "_", and, after the first byte, "." and "-".
func isTagByte(b byte, later bool) bool {
	return isAlnum(b) || b >= 'A' && b <= 'Z' || b == '_' || later && (b == '.' || b == '-')
}
func isHex(b byte) bool { return isDigit(b) || b >= 'a' && b <= 'f' }

// spawn is sealab.task/Spawn, with realm nil when no realm is named. The image is
// a word of the realm that the task runs in ("A realm's images"): a value that is no
// word gets invalid_argument, and a word that the realm lacks gets not_found,
// so a realm with no image runs no task. The contract gives no order among
// the refusals ("Where a task runs", "A task's label"): the model follows the
// Linker's, which is the empty image, the realm, the image and the label.
func (m *model) spawn(c *mTask, realm *realmRef, label, word string) (*mTask, string) {
	if !m.holds(c, TaskService) {
		return nil, codeNotFound
	}
	if word == "" {
		return nil, codeInvalid
	}
	var r *mRealm
	var above *mTask
	if realm != nil {
		if r = m.findRealm(c, *realm); r == nil {
			return nil, codeNotFound
		}
	} else {
		if c == nil {
			return nil, codeInvalid
		}
		r, above = c.realm, c
	}
	image, ok := r.images[word]
	if !ok {
		if !isWord(word) {
			return nil, codeInvalid
		}
		return nil, codeNotFound
	}
	if label != "" {
		for _, x := range m.tasks {
			if !x.gone && x.label == label && x.above == above && (above != nil || x.realm == r) {
				return nil, codeExists
			}
		}
	}
	t := &mTask{handle: fmt.Sprintf("T%d", len(m.tasks)), label: label, realm: r, above: above, image: image, word: word, state: stateRunning}
	m.tasks = append(m.tasks, t)
	return t, ""
}

// end is the end of t by itself, with status 0: the tasks that it ran with no
// realm named end with it.
func (m *model) end(t *mTask) {
	t.state = stateExited
	for _, x := range m.tasks {
		if !x.gone && x.state == stateRunning && x.under(t) {
			x.state = stateStopped
		}
	}
}

// mayStop reports whether x is a task that c stops and removes: a task that c
// ran with no realm named, or a task that was run in a realm that c made,
// whoever ran it. A task that a task below c ran with no realm named is that
// task's to stop ("Stop and Remove").
func (m *model) mayStop(c *mTask, x *mTask) bool {
	if x.gone {
		return false
	}
	if c != nil && x.above == c {
		return true
	}
	return x.above == nil && m.holds(c, RealmService) && x.realm.below(realmOf(c))
}

// findTask resolves a task as c's call does, for a read or, with own, for a
// stop or a removal.
func (m *model) findTask(c *mTask, ref taskRef, realm *realmRef, own bool) (*mTask, string) {
	if !m.holds(c, TaskService) {
		return nil, codeNotFound
	}
	var r *mRealm
	if realm != nil {
		if r = m.findRealm(c, *realm); r == nil {
			return nil, codeNotFound
		}
	}
	if !ref.byID {
		for _, x := range m.tasks {
			if x.gone || x.label != ref.label {
				continue
			}
			if realm != nil && x.above == nil && x.realm == r || realm == nil && c != nil && x.above == c {
				return x, ""
			}
		}
		return nil, codeNotFound
	}
	x := ref.obj
	if x == nil || !m.sees(c, x) || own && !m.mayStop(c, x) || realm != nil && (x.above != nil || x.realm != r) {
		return nil, codeNotFound
	}
	return x, ""
}

// removeTask is sealab.task/Remove: the task and the tasks that it ran with no
// realm named.
func (m *model) removeTask(c *mTask, ref taskRef, realm *realmRef) string {
	x, code := m.findTask(c, ref, realm, true)
	if code != "" {
		return code
	}
	if x.state == stateRunning {
		return codeInvalid
	}
	for _, y := range m.tasks {
		if y == x || y.under(x) {
			y.gone = true
		}
	}
	return ""
}

func (m *model) taskView(c *mTask, x *mTask, in []*mTask) tview {
	v := tview{ID: x.handle, Label: x.label, Image: x.image, Word: x.word, State: x.state}
	if x.realm != realmOf(c) {
		v.Realm = rel(c, x.realm)
	}
	if x.above != nil && slices.Contains(in, x.above) {
		v.Below = x.above.handle
	}
	return v
}

func (m *model) taskViews(c *mTask, in []*mTask) []tview {
	var out []tview
	for _, x := range in {
		out = append(out, m.taskView(c, x, in))
	}
	slices.SortFunc(out, func(a, b tview) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// listTasks is sealab.task/List. A task is not in its own list, though it reads
// itself with Show; the contract names neither ("The caller and its scope").
func (m *model) listTasks(c *mTask, realm *realmRef) ([]tview, string) {
	if !m.holds(c, TaskService) {
		return nil, codeNotFound
	}
	var r *mRealm
	if realm != nil {
		if r = m.findRealm(c, *realm); r == nil {
			return nil, codeNotFound
		}
	}
	var in []*mTask
	for _, x := range m.tasks {
		if x == c || !m.sees(c, x) || r != nil && x.realm != r && !x.realm.below(r) {
			continue
		}
		in = append(in, x)
	}
	return m.taskViews(c, in), ""
}

// showTask is sealab.task/Show.
func (m *model) showTask(c *mTask, ref taskRef, realm *realmRef) (tview, string) {
	x, code := m.findTask(c, ref, realm, false)
	if code != "" {
		return tview{}, code
	}
	return m.taskView(c, x, nil), ""
}

func sortedPairs(in map[string]string) []string {
	var out []string
	for _, k := range slices.Sorted(mapsKeys(in)) {
		out = append(out, k+">"+in[k])
	}
	slices.Sort(out)
	return out
}

func (m *model) entry(c *mTask, r *mRealm) lentry {
	e := lentry{ID: r.handle, Name: rel(c, r)}
	to := map[string]string{}
	for n := range r.names {
		to[keyShown(n)] = keyShown(r.lead(n, realmOf(c)))
	}
	e.Names = sortedPairs(to)
	for _, t := range m.tasks {
		switch {
		case t.gone || t.realm != r:
		case t.state == stateRunning:
			e.Running++
		default:
			e.Ended++
		}
	}
	return e
}

// listRealms is sealab.realm/List.
func (m *model) listRealms(c *mTask) ([]lentry, string) {
	if !m.holds(c, RealmService) {
		return nil, codeNotFound
	}
	var out []lentry
	for _, r := range m.live() {
		if r.below(realmOf(c)) {
			out = append(out, m.entry(c, r))
		}
	}
	slices.SortFunc(out, func(a, b lentry) int { return strings.Compare(a.Name, b.Name) })
	return out, ""
}

// showRealm is sealab.realm/Show of a realm that c made.
func (m *model) showRealm(c *mTask, ref realmRef) (rview, string) {
	if !m.holds(c, RealmService) {
		return rview{}, codeNotFound
	}
	r := m.findRealm(c, ref)
	if r == nil {
		return rview{}, codeNotFound
	}
	e := m.entry(c, r)
	v := rview{ID: r.handle, Name: e.Name, Names: e.Names, Images: sortedPairs(r.images), Volumes: sortedPairs(r.volumes)}
	var in []*mTask
	for _, t := range m.tasks {
		if !t.gone && t.realm == r {
			in = append(in, t)
		}
	}
	v.Tasks = m.taskViews(c, in)
	for _, x := range m.live() {
		if x.below(r) {
			v.Realms = append(v.Realms, m.entry(c, x))
		}
	}
	slices.SortFunc(v.Realms, func(a, b lentry) int { return strings.Compare(a.Name, b.Name) })
	return v, ""
}

// showSelf is sealab.realm/Show with no realm, which only a task calls.
func (m *model) showSelf(c *mTask) (rview, string) {
	if !m.holds(c, RealmService) {
		return rview{}, codeNotFound
	}
	v := rview{Name: c.realm.key, Task: c.handle, Images: sortedPairs(c.realm.images)}
	for n := range c.realm.names {
		v.Names = append(v.Names, keyShown(n)+">")
	}
	slices.Sort(v.Names)
	for _, n := range slices.Sorted(mapsKeys(c.realm.volumes)) {
		v.Volumes = append(v.Volumes, n+">")
	}
	return v, ""
}

// root is GET /.
func (m *model) root(c *mTask) rootview {
	if c == nil {
		v := rootview{Services: shownSorted(slices.Values(rootHolds)), Images: sortedPairs(modelRoot)}
		for _, s := range m.volumes {
			v.Volumes = append(v.Volumes, "source "+s)
		}
		slices.Sort(v.Volumes)
		return v
	}
	v := rootview{Name: c.realm.key, Task: c.handle, Services: shownSorted(mapsKeys(c.realm.names)), Images: sortedPairs(c.realm.images)}
	for _, n := range slices.Sorted(mapsKeys(c.realm.volumes)) {
		v.Volumes = append(v.Volumes, n+" /vol/"+n+" rw")
	}
	return v
}

// shownSorted gives each name as an answer shows it, in order.
func shownSorted(names iter.Seq[string]) []string {
	var out []string
	for n := range names {
		out = append(out, keyShown(n))
	}
	slices.Sort(out)
	return out
}
