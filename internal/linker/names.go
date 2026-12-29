package linker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"tangled.org/olix0r.net/sealab/internal/paths"
	"tangled.org/olix0r.net/sealab/service"
)

// boundNames are the binds that a maker gives a realm: each maps a path of
// the realm, its left side, to a path of the maker with everything below it.
// Bind adds binds and binds a held left side to another right side; a realm
// below follows, or the Bind is refused.
//
// A key is the parts of the left side joined by "/", so a name of one part is
// its own key. A value is the right side: the parts of a given path joined the
// same way, or a local path with its "./".
//
// In JSON it is an object from the left side to the right, such as
// {"/model/anthropic":"/team.anthropic","/bsky":"./svc/bsky"}, or a list of
// paths, which binds each under itself. A client gives each side as a path. A
// list that names a left side twice is refused, because a left side of the
// realm appears once. It encodes as an object of paths.
type boundNames map[string]string

var errNamesForm = errors.New("bind is a list of paths or an object of paths")

const (
	// maxNames bounds the binds of a realm: the names that the maker bound,
	// the inward names and the names that the realm's daemons and tasks serve
	// count together.
	//
	// The bound is on the binds and not on the services that they reach. Each
	// answer that lists them fetches one description for each service that
	// they reach, and holds every description until the client reads it.
	maxNames = 128
	// maxPathParts bounds the parts of one side of a bind. The check of a
	// longer bind below a server resolves each path above its left side, so
	// the bound is on the work that one bind costs.
	maxPathParts = 32
)

// localPrefix starts a local path.
const localPrefix = "./"

// noKey starts the key of a left side that is no path, so that it is no key
// of any other left side and check refuses it.
const noKey = "//"

// isLocal reports whether the right side to is a local path.
func isLocal(to string) bool { return strings.HasPrefix(to, localPrefix) }

// validKey reports whether key is the parts of a path joined by "/".
func validKey(key string) bool {
	p, err := paths.Parse("/" + key)
	return err == nil && len(p.Parts()) <= maxPathParts
}

// noPath reports whether the value of a bind holds a "/" and is no path. A value
// with no "/" is a name or the empty target, which a record can hold: see
// recordNames. boundNames.UnmarshalJSON refuses each value with no "/" from a
// client, because the lookup of a held name panics on some that are no name.
func noPath(to string) bool {
	return strings.Contains(to, "/") && !validKey(strings.TrimPrefix(to, localPrefix))
}

// keyOf returns the key of the left side as a client or a record writes it. A
// name of today stays the name: boundNames.read reads it as its path.
func keyOf(left string) string {
	if rest, ok := strings.CutPrefix(left, "/"); ok && validKey(rest) {
		return rest
	}
	// A left side with no "/" first is a name, the form of a record.
	if strings.Contains(left, "/") || !validService(left) {
		return noKey + left
	}
	return left
}

// sideOf returns the value of the right side as a client or a record writes
// it. One that is no path keeps a form that noPath refuses.
func sideOf(right string) string {
	if rest, ok := strings.CutPrefix(right, "/"); ok {
		if validKey(rest) {
			return rest
		}
		return right
	}
	if !isLocal(right) && strings.Contains(right, "/") {
		return localPrefix + right
	}
	return right
}

// read returns b with each name of today read as its path: see systemPaths.
// A body and a record give b as UnmarshalJSON reads it, and each is read here
// before any check.
//
// The name is no path of its own, but in a realm that holds a bind of that
// very name: there it is a path as any other. So a left side stays the name
// where holds says that the realm of b holds it, and a right side stays the
// name where lends says so of the realm that lends. Only a record from before
// gives a realm such a bind: see record.readServices.
//
// Two left sides that are read as one are refused.
func (b boundNames) read(holds, lends func(name string) bool) (boundNames, error) {
	today := false
	for left, to := range b {
		today = today || todayKey(left) != left || todayKey(to) != to
	}
	if !today {
		return b, nil
	}
	out := make(boundNames, len(b))
	for _, left := range b.names() {
		key, to := left, b[left]
		if path := todayKey(left); path != left && !holds(left) {
			key = path
		}
		if path := todayKey(to); path != to && !lends(to) {
			to = path
		}
		if _, twice := out[key]; twice {
			return nil, service.Errorf(service.InvalidArgument, "bind gives /%s twice: a name of before is read as that path", key)
		}
		out[key] = to
	}
	return out, nil
}

// noName says that a realm holds no name of today as a path of its own. A
// realm that a New makes holds none, and a local right side is no name.
func noName(string) bool { return false }

// readServices returns the binds of the record of a realm with each name of
// today read as its path, where lends reports whether the realm above holds a
// bind of that very name. served holds the names that the realm's daemons and
// tasks serve.
//
// A record from before can hold a name of today beside its path, a path below
// it or a path above it: the two were apart, and each led to its own service.
// A left side of that kind stays the name, so each leads where it led, and a
// realm below that binds either reaches what it reached. Do not read both as
// the path: the realm would lose one of the two, or its record would not
// restore. A name and its path with one right side are one bind, of the path.
func (r record) readServices(served []string, lends func(name string) bool) (boundNames, error) {
	side := func(to string) string {
		if path := todayKey(to); !lends(to) {
			return path
		}
		return to
	}
	b, apart := maps.Clone(r.Services), []string{}
	for _, s := range systemPaths {
		to, ok := b[s.name]
		// A name that is its own key is no name of today: there is one bind.
		if !ok || s.name == s.key {
			continue
		}
		if same, both := b[s.key]; both && side(same) == side(to) {
			delete(b, s.name)
			continue
		}
		lefts := slices.Concat(slices.Collect(maps.Keys(r.Own)), served)
		for left := range b {
			if left != s.name {
				lefts = append(lefts, left)
			}
		}
		if _, meets := meeting(lefts, s.key); meets {
			apart = append(apart, s.name)
		}
	}
	return b.read(func(name string) bool { return slices.Contains(apart, name) }, lends)
}

// written returns the value to as a client writes a path: a given path with
// its "/", and a local path as it is.
func written(to string) string {
	if to == "" || isLocal(to) {
		return to
	}
	return "/" + to
}

// MarshalJSON writes each bind as two paths.
func (b boundNames) MarshalJSON() ([]byte, error) {
	var out map[string]string
	if b != nil {
		out = make(map[string]string, len(b))
		for key, to := range b {
			out["/"+key] = written(to)
		}
	}
	return json.Marshal(out)
}

// ownNames are the binds that a record holds as the realm's own: each a key,
// with the parts of its local right side joined by "/", or with the empty
// value for a name of the realm's daemons and tasks. In JSON it is an object from path
// to local path.
type ownNames map[string]string

// MarshalJSON writes each bind as two paths.
func (o ownNames) MarshalJSON() ([]byte, error) {
	out := make(map[string]string, len(o))
	for key, to := range o {
		if to != "" {
			to = localPrefix + to
		}
		out["/"+key] = to
	}
	return json.Marshal(out)
}

// UnmarshalJSON reads what MarshalJSON writes, and the form NAME to
// REALM/.../NAME2 of a record from before. A name of today is read as its
// path.
func (o *ownNames) UnmarshalJSON(data []byte) error {
	var m map[string]string
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	out := ownNames{}
	for key, to := range m {
		// A value with no "./" is REALM/.../NAME2, of a record from
		// before, so one of one part is no target: "!" is in no part.
		if to != "" && !isLocal(to) && !strings.Contains(to, "/") {
			to = "!" + to
		}
		out[todayKey(keyOf(key))] = strings.TrimPrefix(to, localPrefix)
	}
	*o = out
	return nil
}

// checkCount refuses more than maxNames names, b and others together: others
// is the number of the realm's inward names and served names. It reads the
// number of names alone, so its answer says nothing of what the maker holds,
// and it runs before any check that reads each name.
func (b boundNames) checkCount(others int) error {
	if n := len(b) + others; n > maxNames {
		return service.Errorf(service.InvalidArgument, "bind gives %d names, and a realm holds at most %d", n, maxNames)
	}
	return nil
}

// UnmarshalJSON reads the binds that a client gives: an object of paths or a
// list of paths. A side that is a name is refused with the path to write, and a
// right side that is "./" or holds no "/" is refused as no path.
func (b *boundNames) UnmarshalJSON(data []byte) error {
	return b.unmarshal(data, func(side string, right bool) error {
		if write, ok := paths.NameForm(side, right); ok {
			return errNameForm(side, write)
		}
		// No code of its own: the refusal of the body gives one.
		if right && (side == localPrefix || !strings.Contains(side, "/")) {
			return errors.New(noPathText(side))
		}
		return nil
	})
}

// errNameForm refuses a side of a bind that a client gives as a name.
func errNameForm(side, write string) error {
	return fmt.Errorf("bind gives %q, which is a name: write the path %s", side, write)
}

// recordNames are the boundNames of a record, which can hold the name form: a
// side as a name, such as anthropic for /anthropic, and a right side
// REALM/.../NAME for ./REALM/.../NAME. Do not read a record as a client's
// input: a realm with such a record would not restore.
type recordNames boundNames

// UnmarshalJSON reads what boundNames reads, and the name form.
func (n *recordNames) UnmarshalJSON(data []byte) error {
	return (*boundNames)(n).unmarshal(data, func(string, bool) error { return nil })
}

// unmarshal reads an object of paths or a list of paths, and each side that
// check accepts. It reads null as no bind, as encoding/json does for a map:
// the record of a task holds it, and the schema refuses it in a body.
func (b *boundNames) unmarshal(data []byte, check func(side string, right bool) error) error {
	data = bytes.TrimSpace(data)
	var given map[string]string
	switch {
	case bytes.Equal(data, []byte("null")):
		*b = boundNames{}
		return nil
	case len(data) > 0 && data[0] == '[':
		var names []string
		if err := json.Unmarshal(data, &names); err != nil {
			return errNamesForm
		}
		out := make(boundNames, len(names))
		for _, name := range names {
			if err := check(name, false); err != nil {
				return err
			}
			if err := check(name, true); err != nil {
				return err
			}
			key := keyOf(name)
			if _, twice := out[key]; twice {
				return fmt.Errorf("services names %q twice", name)
			}
			to := sideOf(name)
			// A list binds a path under itself, so one that is no left side
			// is no right side either.
			if isLocal(to) {
				key = noKey + name
			}
			out[key] = to
		}
		*b = out
		return nil
	case len(data) > 0 && data[0] == '{':
		if err := json.Unmarshal(data, &given); err != nil {
			return errNamesForm
		}
		out := make(boundNames, len(given))
		for _, left := range slices.Sorted(maps.Keys(given)) {
			right := given[left]
			if err := check(left, false); err != nil {
				return err
			}
			if err := check(right, true); err != nil {
				return err
			}
			key := keyOf(left)
			if _, twice := out[key]; twice {
				return fmt.Errorf("services names %q twice", left)
			}
			out[key] = sideOf(right)
		}
		*b = out
		return nil
	}
	return errNamesForm
}

// JSONSchema allows what UnmarshalJSON takes in a body: a list of strings
// with no repeat, or an object of strings.
func (boundNames) JSONSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Types:                []string{"array", "object"},
		Items:                &jsonschema.Schema{Type: "string"},
		UniqueItems:          true,
		AdditionalProperties: &jsonschema.Schema{Type: "string"},
	}
}

// names returns the names of the new realm, sorted.
func (b boundNames) names() []string { return slices.Sorted(maps.Keys(b)) }

// logValue is the names as the log shows them: each name, and after it "="
// and the maker's name when the two differ, sorted. A name bound under itself
// shows alone, as the list form gives it.
func (b boundNames) logValue() []string {
	out := make([]string, 0, len(b))
	for _, name := range b.names() {
		if to := b[name]; to != name {
			name += "=" + to
		}
		out = append(out, name)
	}
	return out
}

// check refuses more than maxNames binds, and a side that is no path. The
// check reads nothing but b, so its answer says nothing of what the maker
// holds.
//
// New, Bind and a restore each run it, so a realm whose record holds more
// binds does not restore.
func (b boundNames) check() error {
	if err := b.checkCount(0); err != nil {
		return err
	}
	for _, name := range b.names() {
		to := b[name]
		switch {
		case !validKey(name):
			return errNoPath(strings.TrimPrefix(name, noKey))
		case noPath(to):
			return errNoPath(to)
		}
	}
	return nil
}

// errNoPath refuses a side of a bind that is no path.
func errNoPath(side string) error {
	return service.Errorf(service.InvalidArgument, "%s", noPathText(side))
}

// noPathText is what the refusal of a side that is no path says.
func noPathText(side string) string {
	return fmt.Sprintf("bind gives %q, which is not a path: /PART, or ./PART on the right, with more parts after a \"/\", each a letter, then letters, digits, \".\", \"_\" or \"-\", at most %d parts", side, maxPathParts)
}

// split returns the binds of b that the maker of the realm lends, and the
// inward names, whose local right side is a path from the realm itself. had
// holds the binds that the maker gave before: a local right side of one of
// those left sides is a path from the maker, as it was.
func (b boundNames) split(had boundNames) (lent, inward boundNames) {
	lent, inward = boundNames{}, boundNames{}
	for name, to := range b {
		if isLocal(to) && !isLocal(had[name]) {
			inward[name] = to
		} else {
			lent[name] = to
		}
	}
	return lent, inward
}

// checkInward refuses a bind of b that has no local right side, or a left side
// that is no path. what says which Bind takes that form. Each value of b is a
// right side as a client gave it.
func (b boundNames) checkInward(what string) error {
	for _, name := range b.names() {
		target, local := strings.CutPrefix(b[name], localPrefix)
		if _, _, ok := splitTarget(target); !ok || !local {
			// Each side as a path, and one that is no path as the client gave it.
			left, right := "/"+name, b[name]
			if !validKey(name) {
				left = strings.TrimPrefix(name, noKey)
			}
			if !strings.HasPrefix(right, "/") {
				right = written(right)
			}
			return service.Errorf(service.InvalidArgument, "bind gives %s=%s, and %s takes /PATH=./REALM/.../NAME2, a path of at most %d parts", left, right, what, maxPathParts)
		}
		if !validKey(name) {
			return errNoPath(strings.TrimPrefix(name, noKey))
		}
	}
	return nil
}

// targets returns b with the parts of each local right side, as ownNames holds
// them.
func (b boundNames) targets() boundNames {
	out := make(boundNames, len(b))
	for name, to := range b {
		out[name] = strings.TrimPrefix(to, localPrefix)
	}
	return out
}

// systemName reports whether name is one of the services that the Linker
// serves itself.
func systemName(name string) bool {
	return name == RealmService || name == TaskService || name == VolumeService || name == VersionPath || name == ServicePath
}

// checkVolumeService refuses the binds bound of the realm id below up when
// they lead to VolumeService and none leads to RealmService: a realm owns its
// volumes, and lends them to the realms that it makes. It reads where the
// binds lead, by any path. A New and a change of the realm or of a realm above
// run it, and a restore does not: a record from an earlier Linker can hold the
// one and not the other, and that realm keeps its record.
func (l *Linker) checkVolumeService(bound map[string]paths.Bind, id string, up *heldSet) error {
	h := l.proposedSet(bound, id, up)
	if at := h.reached(VolumePath); len(at) > 0 && len(h.reached(RealmPath)) == 0 {
		return service.Errorf(service.InvalidArgument, "a realm that holds the volume service, here at /%s, holds the realm service too: bind /%s of the root also", at[0], RealmPath)
	}
	return nil
}

// token is what a held name leads to when the realm id holds the name as an
// inward name or as a name that its daemons or tasks serve. It is the Linker's own
// word and no name of the host: the host has no service of this name, and the
// token never leaves the Linker. realmTable.lookup resolves it at each call to
// a server, or to nothing, which answers unavailable.
func token(id, name string) string { return "@" + id + ":" + name }

// rootToken is the start of the token of each name that the root binds inward.
var rootToken = token(RootRealm, "")

// isToken reports whether target is a token.
func isToken(target string) bool { return strings.HasPrefix(target, "@") }

// serveNames returns the names that the daemons and tasks among the records
// serve and that their realm binds, sorted. A local name is bound by none. One
// that is being removed serves none, and neither does a task that ended.
func serveNames(records []record) []string {
	var out []string
	for _, r := range records {
		if !r.IsRealm && !r.Closing && !r.Ended && !r.Local {
			out = append(out, r.Serve...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// realmHeldNames returns the names that the realm id holds, each with its
// bind: the names that its maker bound, which source must hold, where source
// is nil when it is the root and for the root itself; and each inward name of
// rec and each name in served, which is what the realm's daemons and tasks
// serve.
// Every held set of a realm is built here, so that no change of the realm
// loses an inward or a served name.
func realmHeldNames(id string, rec record, served []string, source *held) (map[string]paths.Bind, error) {
	if err := rec.Services.checkCount(ownedCount(rec.Own, served)); err != nil {
		return nil, err
	}
	bound, err := lentIn(source, rec.Services)
	if err != nil {
		return nil, err
	}
	for name, target := range rec.Own {
		if _, _, ok := splitTarget(target); !ok {
			return nil, fmt.Errorf("the realm holds the inward name %q with the target %q, which is neither empty nor a path of at most %d parts", name, target, maxPathParts)
		}
		if target != "" && slices.Contains(served, name) {
			return nil, fmt.Errorf("the realm holds the name %s twice", name)
		}
	}
	for _, name := range slices.Compact(slices.Sorted(slices.Values(append(slices.Collect(maps.Keys(rec.Own)), served...)))) {
		if !validKey(name) {
			return nil, fmt.Errorf("the realm holds %q as an inward or a served name, which is not a service name for a realm to own", name)
		}
		if _, twice := bound[name]; twice {
			return nil, fmt.Errorf("the realm holds the name %s twice", name)
		}
		bound[name] = ownBind(name, rec.Own[name])
	}
	return bound, nil
}

// ownedCount returns the number of names that a realm holds apart from the
// names that its maker bound: its inward names and the names that its daemons
// and tasks serve. An inward name with the empty target and the served name that
// it stands for are one name.
func ownedCount(own map[string]string, served []string) int {
	n := len(own)
	for _, name := range served {
		if _, ok := own[name]; !ok {
			n++
		}
	}
	return n
}

// splitTarget returns the parts before the last and the last part of the target
// of an inward name, which has the form of a path: REALM/.../NAME, the names of
// realms, each directly below the one before, and then a served name or the
// name of a realm, which is a set; a target that goes on below a served name
// has the parts below it after NAME. The form alone does not tell where the
// served name is. The empty target says that no daemon and no task serves the
// name now, and has no parts; it is a form of its own, so ok is true for it.
func splitTarget(target string) (realms []string, name string, ok bool) {
	if target == "" {
		return nil, "", true
	}
	parts := strings.Split(target, "/")
	realms, name = parts[:len(parts)-1], parts[len(parts)-1]
	return realms, name, validKey(target)
}

// meeting returns a key of keys that is name, is above it or is below it.
func meeting(keys []string, name string) (string, bool) {
	i := slices.IndexFunc(keys, func(key string) bool { return under(name, key) || under(key, name) })
	if i < 0 {
		return "", false
	}
	return keys[i], true
}

// errMeets refuses a bind of name that is above or below the bind of other,
// where one of the two is the realm's own.
func errMeets(name, other string) error {
	return service.Errorf(service.AlreadyExists, "the bind of /%s meets the bind of /%s, and one of them is the realm's own", name, other)
}

// under reports whether the path key is the path above or is below it.
func under(key, above string) bool {
	rest, ok := strings.CutPrefix(key, above)
	return ok && (rest == "" || rest[0] == '/')
}

// holdsGiven reports whether the binds of bound hold the given path key: by a
// bind of the path, of a path above it, or of a path below it.
func holdsGiven(bound map[string]paths.Bind, key string) bool {
	if _, ok := bound[key]; ok {
		return true
	}
	for left := range bound {
		if under(left, key) || under(key, left) {
			return true
		}
	}
	return false
}

// lentIn returns the bind of each entry of b, the binds of the maker. Each
// given right side must be a path that the source, the source's held set,
// holds. The source is nil when it is the root: the names of the host are not
// checked here, as a service of the host comes and goes.
func lentIn(source *held, b boundNames) (map[string]paths.Bind, error) {
	out := make(map[string]paths.Bind, len(b))
	for name, to := range b {
		if source != nil && !isLocal(to) && !holdsGiven(source.bound, to) {
			return nil, errNotHeldBySource(name, to)
		}
		out[name] = lentBind(name, to)
	}
	return out, nil
}
