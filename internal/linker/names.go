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

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// boundNames are names that a realm holds: each name of the realm, bound to a
// name that its source holds. The source of a realm is the realm that it is
// directly below, or the host for a realm below the root. Bind adds names and
// binds a held name to another name; a realm below follows, or the Bind is refused.
//
// In JSON it is an object from the first name to the second, such as
// {"anthropic":"team.anthropic"}, or a list of names, which binds each name under
// itself. A list that names a name twice is refused, because a name of the
// realm appears once; an object cannot name one twice, and service.Decode
// refuses a body that repeats a member. It encodes as an object.
type boundNames map[string]string

var errNamesForm = errors.New("bind is a list of names or an object of names")

// maxNames bounds the names of a realm: the host.MaxEntries services that a
// listing of the host's directory reads, and the Linker's own four names. A realm
// can therefore hold every service of the host's directory, under one name
// each, and its GET / costs no more than the host's own.
//
// The bound is on the names and not on the services that they reach. Each
// answer that lists names fetches one description for each service that the
// names reach, and holds every description until the client reads it.
// Without the bound, a maker could bind any number of new names to one name
// of its own, in a body of 1 MiB, and every answer that lists them would grow
// with them. A Bind counts the names that the realm holds with the new ones.
// The names that the maker bound, the inward names and the names that the
// realm's daemons serve count together.
const maxNames = host.MaxEntries + 4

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

// UnmarshalJSON reads an object of names or a list of names. It reads null as
// no name, as encoding/json does for a map: the record of a task holds it,
// and the schema refuses it in a body.
func (b *boundNames) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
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
			if _, twice := out[name]; twice {
				return fmt.Errorf("services names %q twice", name)
			}
			out[name] = name
		}
		*b = out
		return nil
	case len(data) > 0 && data[0] == '{':
		var m map[string]string
		if err := json.Unmarshal(data, &m); err != nil {
			return errNamesForm
		}
		*b = boundNames(m)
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

// spawns reports whether the names hold a service of the system: a realm
// that holds RealmService makes realms, and one that holds TaskService runs
// tasks, and either acts one level below the caller. See checkRealmDepth.
func (b boundNames) spawns() bool {
	_, realms := b[RealmService]
	_, tasks := b[TaskService]
	return realms || tasks
}

// check refuses more than maxNames names, a name of the realm that is not a
// service name, and a name of the system's that is bound under another name.
// The system's names are the Linker's to give: RealmService, TaskService,
// VolumeService, FactsService, host.TelemetryWriteName and host.TelemetryReadName
// are bound only under their own names, and no other name that starts with
// "sealab", in any case, is bound at all. The check reads nothing but b, so its
// answer says nothing of what the maker holds.
//
// New, Bind and a restore each run it, so a realm whose record holds more
// names, or a name of the system's that this Linker does not give, does not
// restore.
func (b boundNames) check() error {
	if err := b.checkCount(0); err != nil {
		return err
	}
	for _, name := range b.names() {
		to := b[name]
		switch {
		case !validService(name):
			return service.Errorf(service.InvalidArgument, "bind gives %q, which is not a service name: one or more parts joined by dots, each a letter and then letters, digits and underscores", name)
		case reservedName(name) || reservedName(to):
			if name != to || !bindsItself(name) {
				return service.Errorf(service.InvalidArgument, "bind gives %s=%s; among names starting with sealab in any case, bind only %s, %s, %s, %s, %s and %s, each under its own name", name, to, RealmService, TaskService, VolumeService, host.TelemetryWriteName, host.TelemetryReadName, FactsService)
			}
		}
	}
	return nil
}

// split returns the names of b that lead to a name of the realm above, and the
// inward names, whose source holds a "/", as no service name does.
func (b boundNames) split() (lent, inward boundNames) {
	lent, inward = boundNames{}, boundNames{}
	for name, to := range b {
		if strings.Contains(to, "/") {
			inward[name] = to
		} else {
			lent[name] = to
		}
	}
	return lent, inward
}

// checkInward refuses a name of b that is not NAME=REALM/.../NAME2, with a NAME
// for a realm to own. what says which Bind takes that form.
func (b boundNames) checkInward(what string) error {
	for _, name := range b.names() {
		to := b[name]
		if _, _, ok := splitTarget(to); !ok || to == "" {
			return service.Errorf(service.InvalidArgument, "bind gives %s=%s, and %s takes NAME=REALM/.../NAME2, with at most %d realms", name, to, what, maxPathRealms)
		}
		switch {
		case !validService(name):
			return service.Errorf(service.InvalidArgument, "bind gives %q, which is not a service name: one or more parts joined by dots, each a letter and then letters, digits and underscores", name)
		case reservedName(name):
			return service.Errorf(service.InvalidArgument, "bind gives %q, which is not a service name for a realm to own", name)
		}
	}
	return nil
}

// bindsItself reports whether name is a name of the system's that a realm
// binds, under its own name alone: a service of the Linker's own, or the
// telemetry service or its read half, which a program of the host serves.
func bindsItself(name string) bool {
	return systemName(name) || name == host.TelemetryWriteName || name == host.TelemetryReadName
}

// systemName reports whether name is one of the four services that the
// Linker serves itself.
func systemName(name string) bool {
	return name == RealmService || name == TaskService || name == VolumeService || name == FactsService
}

// checkVolumeService refuses a set of names that holds VolumeService and not
// RealmService: a realm owns its volumes, and lends them to the realms that it
// makes.
func (b boundNames) checkVolumeService() error {
	_, volumes := b[VolumeService]
	if _, realms := b[RealmService]; volumes && !realms {
		return service.Errorf(service.InvalidArgument, "a realm that holds %s holds %s too", VolumeService, RealmService)
	}
	return nil
}

// token is what a held name leads to when the realm id holds the name as an
// inward name or as a name that its daemons serve. It is the Linker's own
// word and no name of the host: the host has no service of this name, and the
// token never leaves the Linker. realmTable.lookup resolves it at each call to
// a server, or to nothing, which answers unavailable.
func token(id, name string) string { return "@" + id + ":" + name }

// rootToken is the start of the token of each name that the root binds inward.
var rootToken = token(RootRealm, "")

// isToken reports whether target is a token.
func isToken(target string) bool { return strings.HasPrefix(target, "@") }

// hostName returns the name of the host in target, a target of a held name: the
// name of a service of the host, or the name that the root binds. It is empty
// for the token of any other name.
func hostName(target string) string {
	if name, ok := strings.CutPrefix(target, rootToken); ok {
		return name
	}
	if isToken(target) {
		return ""
	}
	return target
}

// serveNames returns the names that the daemons among the records serve,
// sorted. A daemon that is being removed serves none.
func serveNames(records []record) []string {
	var out []string
	for _, r := range records {
		if r.IsDaemon && !r.Closing {
			out = append(out, r.Serve...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// realmHeldNames returns the names that the realm id holds, each with what it
// reaches: the names that its maker bound, resolved through source, which is
// nil when the source is the root and for the root itself; and a token for each
// inward name of rec and each name in served, which is what the realm's daemons
// serve. A realm below that its maker lends such a name holds the same token,
// through source.
// Every held set of a realm is built here, so that no change of the realm
// loses an inward or a served name.
func realmHeldNames(id string, rec record, served []string, source *held) (map[string]string, error) {
	if err := rec.Services.checkCount(ownedCount(rec.Own, served)); err != nil {
		return nil, err
	}
	bound, err := resolveIn(source, rec.Services)
	if err != nil {
		return nil, err
	}
	for name, target := range rec.Own {
		if _, _, ok := splitTarget(target); !ok {
			return nil, fmt.Errorf("the realm holds the inward name %q with the target %q, which is neither empty nor REALM/.../NAME of at most %d realms", name, target, maxPathRealms)
		}
		if target != "" && slices.Contains(served, name) {
			return nil, fmt.Errorf("the realm holds the name %s twice", name)
		}
	}
	for _, name := range slices.Compact(slices.Sorted(slices.Values(append(slices.Collect(maps.Keys(rec.Own)), served...)))) {
		if !validService(name) || reservedName(name) {
			return nil, fmt.Errorf("the realm holds %q as an inward or a served name, which is not a service name for a realm to own", name)
		}
		if _, twice := bound[name]; twice {
			return nil, fmt.Errorf("the realm holds the name %s twice", name)
		}
		bound[name] = token(id, name)
	}
	if err := checkSystemNames(id, bound); err != nil {
		return nil, err
	}
	return bound, nil
}

// ownedCount returns the number of names that a realm holds apart from the
// names that its maker bound: its inward names and the names that its daemons
// serve. An inward name with the empty target and the served name that it
// stands for are one name.
func ownedCount(own map[string]string, served []string) int {
	n := len(own)
	for _, name := range served {
		if _, ok := own[name]; !ok {
			n++
		}
	}
	return n
}

// maxPathRealms bounds the realms of the target of an inward name: the realms
// that can lie one below another. The tasks of a realm are one level below it,
// so no realm is at the greatest depth.
const maxPathRealms = runner.MaxDepth - 1

// splitTarget returns the realms and the name of the target of an inward name:
// REALM/.../NAME, with one to maxPathRealms realm names, each the name of a
// realm directly below the one before, and then a service name. The empty
// target says that no daemon serves the name now, and has no parts; it is a
// form of its own, so ok is true for it.
func splitTarget(target string) (realms []string, name string, ok bool) {
	if target == "" {
		return nil, "", true
	}
	parts := strings.Split(target, "/")
	realms, name = parts[:len(parts)-1], parts[len(parts)-1]
	ok = len(realms) > 0 && len(realms) <= maxPathRealms && validService(name) &&
		!slices.ContainsFunc(realms, func(r string) bool { return !validNamePart(r) })
	return realms, name, ok
}

// resolveIn returns, for each name of b, the name of the host's table that it
// reaches through source, which is the source's held set, nil for the root.
// For a realm whose source is the root, the source's name is the host's own,
// and Linker.leadsFromRoot says at each call whether the root binds it.
// For any other source, it is what that name reaches in the source: so a name
// is resolved once, when its realm is made, a Bind sets it, or a start of the
// Linker restores it, and a call costs one lookup. A Bind resolves again each
// realm below. Each source name must be a name that the source holds.
func resolveIn(source *held, b boundNames) (map[string]string, error) {
	out := make(map[string]string, len(b))
	var bound map[string]string
	if source != nil {
		bound = source.bound
	}
	for name, to := range b {
		if source == nil {
			out[name] = to
			continue
		}
		target, ok := bound[to]
		if !ok {
			return nil, fmt.Errorf("its name %s is bound to %s, which its source does not hold", name, to)
		}
		out[name] = target
	}
	return out, nil
}
