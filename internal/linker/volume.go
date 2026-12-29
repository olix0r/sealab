package linker

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// maxVolumes bounds the volumes that a realm holds, and so the mounts of a task.
const maxVolumes = 16

// maxOwnedIn bounds the volumes that one realm owns. No task mounts one for it:
// each is a name in the realm's record.
const maxOwnedIn = 64

// maxOwnedVolumes bounds the volumes that realms own, on the whole host,
// counted over the records of the live realms. The Runner asks podman for the
// volumes that carry a label with one ask, and Ask reads at most 1 MiB of its
// answer, so the bound is a fact of that read and not a cap of the operator:
// the list of a host that holds this many, and the volumes that every
// realm that the host's cap allows owns, stays below a third of a read. A
// directory of the host of the greatest length for each keeps it below the read.
const maxOwnedVolumes = 512

// volume is a volume of a realm as its maker gave it, SOURCE:NAME[:MODE].
// Source is a name that the host offers for a realm below the root, or else
// the name of a volume of the realm above, or a volume that the realm above
// owns, and then VOLUME/PATH for the directory PATH of the volume alone. Each task of the realm has it at runner.VolumeDir/NAME. The record holds it so, and a
// restore resolves it again through the realm above.
type volume struct {
	Source string `json:"source"`
	Name   string `json:"name"`
	Mode   string `json:"mode"`
}

// volumeEntry is a volume in List of /sys/service and in Show.
type volumeEntry struct {
	Name   string `json:"name,omitempty" jsonschema:"The realm's name for the volume. Absent on the host."`
	Path   string `json:"path,omitempty" jsonschema:"Where each task of the realm has the volume: /vol/NAME. Absent on the host."`
	Mode   string `json:"mode,omitempty" jsonschema:"rw, or ro for read-only. Absent on the host."`
	Source string `json:"source,omitempty" jsonschema:"The source of the volume as its maker gave it: the name of a volume of the realm's source, or a volume of the host, and SOURCE/PATH for the directory PATH of it alone. On the host, a source that the host offers. Absent in an answer about the caller's realm."`
	Given  string `json:"given,omitempty" jsonschema:"What the maker of the realm gave for the volume, as SOURCE:NAME:MODE, with the mode that the maker gave and, for a part, SOURCE/PATH, in a form that New and Bind take again. Only an entry of an answer about a realm directly below the caller's realm has it, and no entry of realms."`
}

// splitSource cuts a source at its first "/" into the volume and the part,
// and says whether it has one. No name of a volume holds a "/".
func splitSource(source string) (volume, part string, ok bool) {
	return strings.Cut(source, "/")
}

// parseVolumes reads SOURCE:NAME[:MODE] of each of in. It refuses more than
// maxVolumes before it reads one, so that no check after it costs more than a
// realm's volumes do.
func parseVolumes(in []string) ([]volume, error) {
	if len(in) > maxVolumes {
		return nil, service.Errorf(service.InvalidArgument, "a realm has at most %d volumes", maxVolumes)
	}
	var out []volume
	for _, s := range in {
		parts := strings.Split(s, ":")
		if len(parts) == 2 {
			parts = append(parts, "rw")
		}
		if len(parts) != 3 || parts[0] == "" || parts[2] != "ro" && parts[2] != "rw" {
			return nil, service.Errorf(service.InvalidArgument, "the volume %q is not SOURCE:NAME or SOURCE:NAME:ro", s)
		}
		out = append(out, volume{parts[0], parts[1], parts[2]})
	}
	return out, nil
}

// resolveVolumes checks the volumes vs of a realm below source, and returns
// them as the Runner mounts them, sorted by name: each source's volume,
// read-only when either mode is. A source that the realm above does not hold
// under a name may be a volume that it owns: the realm above lends it, and no
// task of the realm above mounts it.
func (l *Linker) resolveVolumes(source *child, vs []volume) ([]runner.Volume, error) {
	if source == nil {
		return resolveVolumesIn(nil, "", nil, vs)
	}
	return resolveVolumesIn(source.held.load(), source.id, l.ownedBy(source), vs)
}

// resolveVolumesIn is resolveVolumes against one version of the source's held
// set, nil for the root, with the source's id and the names of the volumes
// that it owns. It takes no lock.
func resolveVolumesIn(source *held, sourceID string, owned []string, vs []volume) ([]runner.Volume, error) {
	var out []runner.Volume
	if len(vs) > maxVolumes {
		return nil, service.Errorf(service.InvalidArgument, "a realm has at most %d volumes", maxVolumes)
	}
	for i, v := range vs {
		if !validNamePart(v.Name) {
			return nil, service.Errorf(service.InvalidArgument, "%q is not the name of a volume: a lower-case letter, then lower-case letters, digits or \"-\", at most %d bytes", v.Name, maxNamePart)
		}
		if slices.ContainsFunc(vs[:i], func(o volume) bool { return o.Name == v.Name }) {
			return nil, service.Errorf(service.InvalidArgument, "the realm has two volumes named %s", v.Name)
		}
		name, part, hasPart := splitSource(v.Source)
		if hasPart && name != "" && !runner.ValidPart(part) {
			return nil, service.Errorf(service.InvalidArgument, "%q is not a path below a volume: elements of letters, digits, \".\", \"_\" or \"-\", joined by \"/\", none of them \".\" or \"..\", in the source of the volume %q", part, v.Name)
		}
		r := runner.Volume{Name: name, Path: volumePath(v.Name), Mode: v.Mode, Part: part}
		if source != nil {
			above := source.volumes
			i := slices.IndexFunc(above, func(a runner.Volume) bool { return a.Path == volumePath(name) })
			switch {
			case i >= 0:
				// "ro" sorts before "rw".
				r.Name, r.Realm, r.Mode = above[i].Name, above[i].Realm, min(above[i].Mode, v.Mode)
				r.Part = cmp.Or(r.Part, above[i].Part)
				if hasPart && above[i].Part != "" {
					r.Part = above[i].Part + "/" + part
				}
				if r.Part != "" && !runner.ValidPart(r.Part) {
					return nil, service.Errorf(service.InvalidArgument, "%q, the part of the volume %q, is no path below a volume", r.Part, v.Name)
				}
			case slices.Contains(owned, name):
				r.Realm = sourceID
			default:
				return nil, service.Errorf(service.NotFound, "the realm above holds and owns no volume %q, the source of the volume %q", v.Source, v.Name)
			}
		}
		out = append(out, r)
	}
	parts := 0
	for _, r := range out {
		if r.Part != "" {
			parts++
		}
	}
	if parts > runner.MaxParts {
		return nil, service.Errorf(service.InvalidArgument, "a realm has at most %d parts of volumes, and these volumes have %d", runner.MaxParts, parts)
	}
	slices.SortFunc(out, func(a, b runner.Volume) int { return cmp.Compare(a.Path, b.Path) })
	return out, nil
}

// ownedBy returns the names of the volumes that the realm x owns, sorted. The
// slice is never changed: a change puts a new one in place.
func (l *Linker) ownedBy(x *child) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return x.rec.Owned
}

// volumePath returns where a task has the volume of its realm named name.
func volumePath(name string) string { return runner.VolumeDir + "/" + name }

// checkSources refuses a volume of vs whose source a New of caller cannot
// give to a realm below source: for a realm that is directly below the root,
// a volume that the host does not offer now.
func (l *Linker) checkSources(ctx context.Context, source *child, vs []volume) error {
	if source != nil || len(vs) == 0 {
		return nil
	}
	offered, _, err := l.offered(ctx)
	if err != nil {
		return err
	}
	for _, v := range vs {
		name, _, _ := splitSource(v.Source)
		if !slices.Contains(offered, volumeEntry{Source: name}) {
			return service.Errorf(service.NotFound, "the host offers no volume %q, the source of the volume %q", v.Source, v.Name)
		}
	}
	return nil
}

// offered returns each volume that the host offers now, and by its name the
// directory of each that is made of one. The directory is apart from the
// entries, so that an answer gives it only where it means to: to the host.
// A name that is no service name, or that is the system's, is no volume.
func (l *Linker) offered(ctx context.Context) ([]volumeEntry, map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, l.callTimeout)
	defer cancel()
	names, directories, err := l.runner.Volumes(ctx)
	if err != nil {
		return nil, nil, service.Errorf(service.Unavailable, "the host's volumes cannot be listed now")
	}
	var out []volumeEntry
	for _, name := range names {
		if host.ValidName(name) && !reservedName(name) {
			out = append(out, volumeEntry{Source: name})
		}
	}
	slices.SortFunc(out, func(a, b volumeEntry) int { return cmp.Compare(a.Source, b.Source) })
	return out, directories, nil
}

// ownedKey is the key of the volume name that the realm x owns in the
// directories of offered. No name that the host offers holds a "/".
func ownedKey(x *child, name string) string { return x.realmPath().String() + "/" + name }

// volumesOf returns the volumes of c, as a task of c reads them, or, for
// the host, each volume that the host offers.
func (l *Linker) volumesOf(ctx context.Context, c *child) ([]volumeEntry, error) {
	if c == nil {
		offered, _, err := l.offered(ctx)
		return offered, err
	}
	return shownVolumes(c.inRealm(), false), nil
}

// shownVolumes returns the volumes of the realm x, and with source the source
// of each as its maker gave it. The caller of Show is its maker, and the
// source is a name of the caller's or of PARENT for PARENT/NAME. With source,
// the caller holds l.mu.
func shownVolumes(x *child, source bool) []volumeEntry {
	var out []volumeEntry
	for _, v := range x.held.load().volumes {
		e := volumeEntry{Name: strings.TrimPrefix(v.Path, runner.VolumeDir+"/"), Path: v.Path, Mode: v.Mode}
		if i := slices.IndexFunc(x.rec.Volumes, func(o volume) bool { return o.Name == e.Name }); source && i >= 0 {
			e.Source = x.rec.Volumes[i].Source
		}
		out = append(out, e)
	}
	return out
}

// volumeNewInput is the input of New.
type volumeNewInput struct {
	Name      string  `json:"name" jsonschema:"The name of the volume: a service name of at most 48 bytes that does not start with sealab in any case. With realm, or in a realm, the name of a volume that the realm owns. On the host without realm, the name that the host offers the volume under. A realm that the caller's realm makes takes the volume with this name as the source of one of its volumes."`
	Realm     string  `json:"realm,omitempty" jsonschema:"A realm that the caller made: its name as the caller writes it, such as daftpunk, or its id. The volume is one that the realm owns. When absent, the caller's own realm, and on the host the host's own volumes."`
	Directory *string `json:"directory,omitempty" jsonschema:"On the host, a directory of the host whose files the volume has: an absolute path of at most 1024 bytes in its one spelling, of ASCII letters, digits, . _ - and /, and not / itself. It must be there, with no link on its path. Only the host gives one. When absent, the volume is new and empty."`
}

// volumeListInput is the input of List.
type volumeListInput struct {
	Realm string `json:"realm,omitempty" jsonschema:"A realm that the caller made: its name as the caller writes it, such as daftpunk, or its id. List gives the volumes that the realm owns, and those of each realm below it. When absent, the caller's own realm and each realm below it, and on the host the host's own volumes and those of every realm."`
}

// volumeNameInput is the input of Show and Remove.
type volumeNameInput struct {
	Name  string `json:"name" jsonschema:"The name of the volume, as New takes it."`
	Realm string `json:"realm,omitempty" jsonschema:"A realm that the caller made: its name as the caller writes it, such as daftpunk, or its id. The volume is one that the realm owns. When absent, the caller's own realm, and on the host the host's own volumes."`
}

type volumeHolder struct {
	Realm string `json:"realm" jsonschema:"The name of a realm directly below the owner that holds the volume, from the caller's realm down, as the caller writes it. For a volume that the host offers, the owner is the host."`
	Name  string `json:"name" jsonschema:"The realm's name for the volume."`
	Mode  string `json:"mode" jsonschema:"rw, or ro for read-only, as the realm holds the volume."`
	Part  string `json:"part,omitempty" jsonschema:"The path of the directory that the realm holds, when it holds a part of the volume. Absent when it holds the whole. A realm that holds two parts has two entries."`
	Held  bool   `json:"held,omitempty" jsonschema:"true when a restart or a check holds the realm: it is served no more, and only the operator retires it. Absent otherwise."`
}

type volumeOutput struct {
	Name      string         `json:"name" jsonschema:"The name of the volume."`
	Owner     string         `json:"owner,omitempty" jsonschema:"The name of the realm that owns the volume, from the caller's realm down, as the caller writes it. Absent when the caller's realm owns it, and for a volume that the host offers."`
	Directory string         `json:"directory,omitempty" jsonschema:"The directory of the host whose files the volume has. Absent for any other volume, and only the host reads it."`
	Realms    []volumeHolder `json:"realms" jsonschema:"Each realm directly below the owner that holds the volume, a held realm included, but for one whose record does not parse or holds the intent to remove, sorted by the realm's name. It is empty when none holds it."`
}

type volumeListOutput struct {
	Volumes []volumeOutput `json:"volumes" jsonschema:"Each volume of the scope, in the order that List gives: on the host without realm, the volumes that the host offers, sorted by name, first; then the volumes that the scope's realm owns, sorted by name; then those of each realm below it that the caller made, sorted by the realm's name from the caller's realm, each realm's volumes sorted by name. It is empty when there are none."`
}

// volumeService returns VolumeService bound to the calling realm: self, or
// the host for a nil self.
func (l *Linker) volumeService(self *child) service.Service {
	return service.Service{
		Name:        VolumeService,
		Protocol:    VolumeProtocol,
		Description: "Makes, lists, shows and removes volumes. A volume is a store of files with a name, and it outlasts the tasks that use it. On the host, the volumes are the ones that the host offers, and with realm, the ones that a realm owns: a realm directly below the host takes a volume that the host offers, by its name, as the source of one of its volumes. In a realm, the volumes are the ones that the realm owns: a task of the realm makes one, and the realm owns it. The maker of a realm makes a volume that the realm owns too, with realm. No task of the realm has it. The realm lends it to a realm that it makes, as the source of one of that realm's volumes, and each task of that realm then has it at /vol/NAME. With SOURCE/PATH the realm lends the directory PATH of the volume alone. A volume goes with its owner, and a restart keeps it. The first task that mounts a fresh volume owns its files. The host can make a volume of a directory of its own, for itself or for a realm to own: its files belong to whom the host says, and its removal, or the removal of its owner, leaves them. A realm holds this service, by any path, only with /sys/realm.",
		Endpoints: []service.Endpoint{
			{
				Name:        "New",
				Description: "Makes a volume under the name and answers as Show does. With realm, the scope is that realm, a realm that the caller made, and it owns the volume. Without it, the scope is the caller's own realm, and on the host the host itself. On the host with directory, the volume has the files of that directory of the host. On the host without realm, the host offers it under the name. Otherwise the realm owns it, at most 64 volumes, and the realms of the host own at most 512 in all. The record of the realm holds the name before the volume is made. A name that stays after an error is made by a second New and cleared by Remove. Errors: invalid_argument when the name is not a service name of at most 48 bytes that does not start with sealab in any case, when the realm owns 64 volumes, when a call from a task gives a directory, and when the directory is not there or is not of the form that the member gives; not_found when the caller made no realm of that name or id; already_exists when the host offers a volume of the name, and in a realm when it holds a volume under the name or owns one; unavailable when the host's volumes cannot be listed now, when the realms of the host own 512 volumes, and when sealab is restarting; not_found when the realm is being removed; internal when the volume cannot be recorded or made.",
				Examples: []service.Example{{
					Input:  `{"name":"main.src"}`,
					Output: `{"name":"main.src","realms":[]}`,
				}, {
					Input:  `{"name":"main.keys","directory":"/srv/keys"}`,
					Output: `{"name":"main.keys","directory":"/srv/keys","realms":[]}`,
				}, {
					Input:  `{"name":"notes","realm":"dev"}`,
					Output: `{"name":"notes","owner":"dev","realms":[]}`,
				}},
				Call: service.Typed(func(ctx context.Context, in volumeNewInput) (volumeOutput, error) {
					return l.newVolume(ctx, self, in)
				}),
			},
			{
				Name:        "List",
				Description: "Lists the volumes of a scope, each with its owner and the realms directly below the owner that hold it, a held realm marked with held, but one whose record does not parse or holds the intent to remove. With realm, the scope is that realm, a realm that the caller made. Without it, the scope is the caller's own realm, and on the host the host itself. The list holds the volumes that the scope's realm owns, then those of each realm below it that the caller made, sorted by the realm's name from the caller's realm, each realm's volumes sorted by name. On the host without realm, the volumes that the host offers come first, and then those of every realm. Only the host gets the directory that a volume is made of, if there is one, and with realm the answer lacks it while the directories cannot be read. A holder is named from the caller's realm down. With realm, and in a realm, the call lists no volume of the host. Errors: not_found when the caller made no realm of that name or id; unavailable when the host's volumes cannot be listed now.",
				Examples: []service.Example{{
					Input:  `{}`,
					Output: `{"volumes":[{"name":"main.cache","realms":[]},{"name":"main.keys","directory":"/srv/keys","realms":[]},{"name":"main.src","realms":[{"realm":"dev","name":"src","mode":"rw"}]},{"name":"notes","owner":"dev","realms":[]}]}`,
				}, {
					Input:  `{"realm":"dev"}`,
					Output: `{"volumes":[{"name":"notes","owner":"dev","realms":[{"realm":"dev/review","name":"notes","mode":"ro"}]}]}`,
				}},
				Call: service.Typed(func(ctx context.Context, in volumeListInput) (volumeListOutput, error) {
					return l.listVolumes(ctx, self, in)
				}),
			},
			{
				Name:        "Show",
				Description: "Shows one volume of a scope: its owner, and each realm directly below the owner that holds it, sorted by the realm's name, with the realm's name for the volume, its mode, and the part that it holds, if it holds one, and held for a held realm, but it gives no held realm whose record does not parse or holds the intent to remove. Only the host gets the directory that the volume is made of, if there is one, and with realm the answer lacks it while the directories cannot be read. With realm, the scope is that realm, a realm that the caller made. Without it, the scope is the caller's own realm, and on the host the host itself. A holder is named from the caller's realm down. Errors: not_found when the caller made no realm of that name or id, when the host offers no volume of the name, and in a realm when the realm owns none; unavailable when the host's volumes cannot be listed now.",
				Examples: []service.Example{{
					Input:  `{"name":"main.src"}`,
					Output: `{"name":"main.src","realms":[{"realm":"dev","name":"src","mode":"rw"},{"realm":"review","name":"src","mode":"ro"}]}`,
				}, {
					Input:  `{"name":"notes","realm":"dev"}`,
					Output: `{"name":"notes","owner":"dev","realms":[{"realm":"dev/review","name":"notes","mode":"ro"}]}`,
				}},
				Call: service.Typed(func(ctx context.Context, in volumeNameInput) (volumeOutput, error) {
					return l.showVolume(ctx, self, in)
				}),
			},
			{
				Name:        "Remove",
				Description: "Removes a volume of a scope, with its files. The files of a volume that the host made of a directory of its own stay in that directory. With realm, the scope is that realm, a realm that the caller made. Without it, the scope is the caller's own realm, and on the host the host itself. A volume that a realm directly below the owner holds, whole or a part of it, stays: remove the realm first. A held realm counts too, and the message marks it (held): the operator retires it. A held realm whose record does not parse or holds the intent to remove does not count. In a realm, the realm drops the name first, and then the volume goes: a volume that cannot be removed stays with no name, and the removal of the realm removes it, or a New of the name and a Remove after it. A volume that is already gone counts as removed. Errors: invalid_argument when a realm directly below the owner holds the volume, and the message names the realms from the caller's realm down; not_found when the caller made no realm of that name or id, when the host offers no volume of the name, and in a realm when the realm owns none; unavailable when the host's volumes cannot be listed now, and when sealab is restarting; internal when the volume cannot be removed or the change cannot be recorded.",
				Examples: []service.Example{{
					Input:  `{"name":"main.cache"}`,
					Output: `{}`,
				}, {
					Input:  `{"name":"notes","realm":"dev"}`,
					Output: `{}`,
				}},
				Call: service.Typed(func(ctx context.Context, in volumeNameInput) (struct{}, error) {
					return l.removeVolume(ctx, self, in)
				}),
			},
		},
	}
}

// volumeRealm returns the realm whose volumes caller acts on: the realm that
// the task is in, or nil for the host.
func volumeRealm(caller *child) (*child, error) {
	if caller == nil {
		return nil, nil
	}
	if x := caller.inRealm(); x != nil {
		return x, nil
	}
	return nil, service.Errorf(service.NotFound, "the caller is in no realm")
}

// volumeScope returns the realm whose volumes a call acts on: the realm that
// the caller made and ref names, else the realm that the caller's task is in,
// or nil for the host with no ref.
func (l *Linker) volumeScope(caller *child, ref string) (*child, error) {
	if ref != "" {
		return l.realmNamed(caller, ref)
	}
	return volumeRealm(caller)
}

// holdersLocked returns each realm directly below owner, or below the root
// for a nil owner, that holds the volume name, a realm that is starting and a
// held realm included, sorted by the realm's name as the base b writes it. A
// removal reads the held ones too: it would leave such a realm unable to
// restore. The caller holds l.mu.
func (l *Linker) holdersLocked(owner, b *child, name string) []volumeHolder {
	out := []volumeHolder{}
	add := func(realm string, held bool, volumes []volume) {
		for _, v := range volumes {
			if source, part, _ := splitSource(v.Source); source == name {
				out = append(out, volumeHolder{Realm: realm, Name: v.Name, Mode: v.Mode, Part: part, Held: held})
			}
		}
	}
	for _, c := range l.allLocked() {
		if c.isRealm() && c.parent == owner {
			add(c.nameFrom(b), false, c.rec.Volumes)
		}
	}
	for _, r := range l.heldRealmsLocked(owner) {
		add(heldName(owner, b, r), true, r.Volumes)
	}
	slices.SortFunc(out, func(a, b volumeHolder) int { return cmp.Compare(a.Realm, b.Realm) })
	return out
}

// holders is holdersLocked of a volume of the host, for a caller that holds no
// lock.
func (l *Linker) holders(b *child, name string) []volumeHolder {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.holdersLocked(nil, b, name)
}

// holdersError is the refusal of a Remove of a volume that the realms of held
// hold.
func holdersError(held []volumeHolder, name string) error {
	var realms []string
	for _, h := range held {
		if h.Held {
			h.Realm += " (held)"
		}
		realms = append(realms, h.Realm)
	}
	return service.Errorf(service.InvalidArgument, "the realms %s hold the volume %s", strings.Join(slices.Compact(realms), ", "), name)
}

func noVolume(name string) error {
	return service.Errorf(service.NotFound, "the host offers no volume %s", name)
}

// noOwnedVolume is the answer for a name that the realm does not own. realm
// is the realm as the request gave it, empty when it gave none.
func noOwnedVolume(realm, name string) error {
	if realm != "" {
		return service.Errorf(service.NotFound, "the realm %s owns no volume %s", realm, name)
	}
	return service.Errorf(service.NotFound, "the realm owns no volume %s", name)
}

// listVolumes answers List: the volumes of the scope, and with them those of
// each realm below the scope in the caller's reach. The host with no realm
// lists the volumes that it offers first, and then those of every realm.
func (l *Linker) listVolumes(ctx context.Context, caller *child, in volumeListInput) (volumeListOutput, error) {
	x, err := l.volumeScope(caller, in.Realm)
	if err != nil {
		return volumeListOutput{}, err
	}
	b, _ := base(caller)
	out := volumeListOutput{Volumes: []volumeOutput{}}
	// The host alone reads the directory of a volume. With realm, the records
	// give the rest of the answer, so a Runner that is away takes only the
	// directories from it.
	var offered []volumeEntry
	var directories map[string]string
	if caller == nil {
		if offered, directories, err = l.offered(ctx); err != nil && x == nil {
			return volumeListOutput{}, err
		}
	}
	if x == nil {
		for _, e := range offered {
			out.Volumes = append(out.Volumes, volumeOutput{Name: e.Source, Directory: directories[e.Source], Realms: l.holders(b, e.Source)})
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return volumeListOutput{}, errStopping
	}
	var realms []*child
	for _, d := range l.realms {
		if inReach(caller, d) && d != x && x.realmPath().Contains(d.path) {
			realms = append(realms, d)
		}
	}
	slices.SortFunc(realms, func(p, q *child) int {
		return strings.Compare(p.nameFrom(b)+"\x00"+p.id, q.nameFrom(b)+"\x00"+q.id)
	})
	if x != nil {
		realms = append([]*child{x}, realms...)
	}
	for _, r := range realms {
		for _, name := range r.rec.Owned {
			out.Volumes = append(out.Volumes, volumeOutput{Name: name, Owner: r.nameFrom(b), Directory: directories[ownedKey(r, name)], Realms: l.holdersLocked(r, b, name)})
		}
	}
	return out, nil
}

func (l *Linker) showVolume(ctx context.Context, caller *child, in volumeNameInput) (volumeOutput, error) {
	x, err := l.volumeScope(caller, in.Realm)
	if err != nil {
		return volumeOutput{}, err
	}
	b, _ := base(caller)
	if x != nil {
		out, err := l.showOwned(x, b, in.Realm, in.Name)
		if err != nil || caller != nil {
			return out, err
		}
		// The host alone reads the directory of a volume. A Runner that is away
		// takes only the directory from the answer: the record gives the rest.
		_, directories, _ := l.offered(ctx)
		out.Directory = directories[ownedKey(x, in.Name)]
		return out, nil
	}
	offered, directories, err := l.offered(ctx)
	if err != nil {
		return volumeOutput{}, err
	}
	if !slices.Contains(offered, volumeEntry{Source: in.Name}) {
		return volumeOutput{}, noVolume(in.Name)
	}
	return volumeOutput{Name: in.Name, Directory: directories[in.Name], Realms: l.holders(b, in.Name)}, nil
}

// showOwned answers Show of the volume name that the realm x owns, for a
// caller whose base is b. realm is x as the request gave it.
func (l *Linker) showOwned(x, b *child, realm, name string) (volumeOutput, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return volumeOutput{}, errStopping
	}
	if !slices.Contains(x.rec.Owned, name) {
		return volumeOutput{}, noOwnedVolume(realm, name)
	}
	return volumeOutput{Name: name, Owner: x.nameFrom(b), Realms: l.holdersLocked(x, b, name)}, nil
}

// ownedCountLocked counts the volumes that the live realms own. The caller
// holds l.mu.
func (l *Linker) ownedCountLocked() int {
	n := 0
	for _, c := range l.realms {
		if c.isRealm() && !c.closing {
			n += len(c.rec.Owned)
		}
	}
	return n
}

// setOwnedLocked records owned as the names of the volumes that x owns, and
// then puts it in place. It writes a copy of the record that holds owned, and
// assigns Owned alone, after the write passed: readers that hold no lock read
// the other members of the record, which do not change. A write that fails
// leaves Owned as it was. The caller holds l.mu, and owned is a new slice.
func (l *Linker) setOwnedLocked(x *child, owned []string) error {
	if l.closed {
		return errStopping
	}
	if x.closing {
		return errRealmGoing
	}
	rec := x.rec
	rec.Owned = owned
	if err := l.writeRecord(rec); err != nil {
		l.log.Error("the volumes of a realm cannot be recorded", slog.String("realm", x.id), slog.Any("error", err))
		return errNotRecorded
	}
	x.rec.Owned = owned
	return nil
}

func (l *Linker) newVolume(ctx context.Context, caller *child, in volumeNewInput) (volumeOutput, error) {
	name := in.Name
	if !host.ValidName(name) || reservedName(name) {
		return volumeOutput{}, service.Errorf(service.InvalidArgument, "%q is not the name of a volume: one or more parts joined by \".\", each an ASCII letter, then ASCII letters, digits or \"_\", at most %d bytes in all, and no start with sealab in any case", name, host.MaxNameLength)
	}
	// A caller that chose a directory in a realm would reach each file of the
	// host's user. The Runner refuses it too, by the scope.
	if in.Directory != nil && caller != nil {
		return volumeOutput{}, service.Errorf(service.InvalidArgument, "only the host gives a volume a directory")
	}
	x, err := l.volumeScope(caller, in.Realm)
	if err != nil {
		return volumeOutput{}, err
	}
	if x != nil {
		return l.newOwned(ctx, caller, x, in.Realm, name, in.Directory)
	}
	cctx, cancel := context.WithTimeout(ctx, l.callTimeout)
	defer cancel()
	if err := l.runner.MakeVolume(cctx, service.RootPath(), name, in.Directory); err != nil {
		return volumeOutput{}, err
	}
	return l.showVolume(ctx, caller, volumeNameInput{Name: name})
}

// newOwned makes the volume name that the realm x owns. The record with the
// name comes first, and New takes no name out of a record: a Runner that fails,
// or a stop between the write and the make, leaves a name that the Runner
// lacks, which a second New makes and a Remove clears. A removal here could
// cross a realm below that took the name as a source in the meantime.
// realm is x as the request gave it. directory, when it is not nil, is the
// directory of the host that the host gives the volume.
func (l *Linker) newOwned(ctx context.Context, caller, x *child, realm, name string, directory *string) (volumeOutput, error) {
	l.mu.Lock()
	switch {
	case l.closed:
		l.mu.Unlock()
		return volumeOutput{}, errStopping
	case x.closing:
		l.mu.Unlock()
		return volumeOutput{}, errRealmGoing
	case slices.ContainsFunc(x.rec.Volumes, func(v volume) bool { return v.Name == name }):
		l.mu.Unlock()
		return volumeOutput{}, service.Errorf(service.AlreadyExists, "the realm holds a volume %s already", name)
	}
	if !slices.Contains(x.rec.Owned, name) {
		var err error
		switch {
		case len(x.rec.Owned) >= maxOwnedIn:
			err = service.Errorf(service.InvalidArgument, "a realm owns at most %d volumes", maxOwnedIn)
		case l.ownedCountLocked() >= l.maxOwned:
			err = service.Errorf(service.Unavailable, "the realms of the host own %d volumes, the most that they may", l.maxOwned)
		default:
			owned := append(slices.Clone(x.rec.Owned), name)
			slices.Sort(owned)
			err = l.setOwnedLocked(x, owned)
		}
		if err != nil {
			l.mu.Unlock()
			return volumeOutput{}, err
		}
	}
	l.mu.Unlock()
	cctx, cancel := context.WithTimeout(ctx, l.callTimeout)
	defer cancel()
	if err := l.runner.MakeVolume(cctx, x.realmPath(), name, directory); err != nil {
		return volumeOutput{}, err
	}
	b, _ := base(caller)
	out, err := l.showOwned(x, b, realm, name)
	if err == nil && directory != nil {
		out.Directory = *directory
	}
	return out, err
}

func (l *Linker) removeVolume(ctx context.Context, caller *child, in volumeNameInput) (struct{}, error) {
	x, err := l.volumeScope(caller, in.Realm)
	if err != nil {
		return struct{}{}, err
	}
	b, _ := base(caller)
	if x != nil {
		return struct{}{}, l.removeOwned(ctx, x, b, in.Realm, in.Name)
	}
	offered, _, err := l.offered(ctx)
	if err != nil {
		return struct{}{}, err
	}
	if !slices.Contains(offered, volumeEntry{Source: in.Name}) {
		return struct{}{}, noVolume(in.Name)
	}
	l.mu.Lock()
	held := l.holdersLocked(nil, b, in.Name)
	l.mu.Unlock()
	if len(held) > 0 {
		return struct{}{}, holdersError(held, in.Name)
	}
	cctx, cancel := context.WithTimeout(ctx, l.callTimeout)
	defer cancel()
	return struct{}{}, l.runner.RemoveVolume(cctx, service.RootPath(), in.Name)
}

// removeOwned removes the volume name that the realm x owns; realm is x as
// the request gave it. The record without the name comes first, in the one
// locked section that checks the holders, and then the Runner removes the
// volume: a realm below that takes the name afterwards finds it gone from
// the record, so no realm takes a volume that podman is removing. The cost is
// a Runner that fails: the volume stays in podman with no name in the record.
// The removal of the owner removes it, and a New of the name records the name
// and gets already_exists from the Runner, and then a Remove removes it. Do
// not put the name back after such an error: a realm may hold the name again
// by then. A volume that the Runner lacks counts as removed.
func (l *Linker) removeOwned(ctx context.Context, x, b *child, realm, name string) error {
	l.mu.Lock()
	var held []volumeHolder
	var err error
	switch i := slices.Index(x.rec.Owned, name); {
	case l.closed:
		err = errStopping
	case i < 0:
		err = noOwnedVolume(realm, name)
	case x.closing:
		err = errRealmGoing
	default:
		if held = l.holdersLocked(x, b, name); len(held) == 0 {
			err = l.setOwnedLocked(x, slices.Delete(slices.Clone(x.rec.Owned), i, i+1))
		}
	}
	l.mu.Unlock()
	if err != nil {
		return err
	}
	if len(held) > 0 {
		return holdersError(held, name)
	}
	cctx, cancel := context.WithTimeout(ctx, l.callTimeout)
	defer cancel()
	if err := l.runner.RemoveVolume(cctx, x.realmPath(), name); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}
