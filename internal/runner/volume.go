package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"tangled.org/olix0r.net/sealab/service"
)

const (
	// VolumeLabel marks a volume of podman that the Runner offers, and its
	// value is the name that the host offers it under.
	VolumeLabel = "sealab.volume"
	// RealmLabel marks a volume that a realm owns, which MakeVolume makes in
	// the realm's scope. Its value is the realm's path. Remove finds the
	// volumes of a subtree by it, also when systemd no longer holds the
	// subtree.
	RealmLabel = "sealab.realm"
)

// VolumeDir is the directory in which a task has each volume of its realm,
// each at VolumeDir/NAME.
const VolumeDir = "/vol"

// MaxParts bounds the volumes of a task that have a Part. The script of a
// start opens each part on a descriptor of sh, which numbers a descriptor
// with one digit, and so it has the descriptors 3 to 9.
const MaxParts = 7

// partRefusedStatus is the exit status of the script of a start that refuses
// a part. It is the status of the task's unit, and so of the task.
const partRefusedStatus = 3

// partsScript is the script that the unit of a task with parts runs in
// "podman unshare /bin/sh -c". Its arguments are podman's path, the count of
// parts, for each part the host's directory of it and the rest of its mount,
// and the arguments of "podman run". It opens each directory on a descriptor,
// refuses unless the descriptor is the directory that the host gave, and
// mounts the descriptor: podman gets no path of a part to resolve, so a swap
// of a directory for a link after the open changes nothing. Opening "$1/."
// follows each link of the path, so the comparison with the host's directory
// is what refuses a link: without it a link on the path wins. The last line
// has no exec: the shell must hold each descriptor until podman returns.
// "command exec" in a group, with the shell's own message sent away, keeps
// the shell alive when the open fails and the host's path out of the log.
var partsScript = strings.NewReplacer(
	"@LAST@", strconv.Itoa(2+MaxParts),
	"@MAX@", strconv.Itoa(MaxParts),
	"@STATUS@", strconv.Itoa(partRefusedStatus),
).Replace(`podman=$1; n=$2; shift 2; fd=3
while [ "$n" -gt 0 ]; do
	[ "$fd" -le @LAST@ ] || { echo "sealab: a task has at most @MAX@ parts of volumes" >&2; exit @STATUS@; }
	at=${2%%,*}; at=${at#dst=}
	eval "{ command exec $fd<\"\$1/.\"; } 2>/dev/null" || { echo "sealab: the part of the volume at $at is no directory in it" >&2; exit @STATUS@; }
	[ "$(readlink "/proc/$$/fd/$fd")" = "$1" ] || { echo "sealab: the part of the volume at $at is no directory in it" >&2; exit @STATUS@; }
	set -- "$@" "--mount=type=bind,src=/proc/$$/fd/$fd,$2"
	shift 2
	n=$((n-1)); fd=$((fd+1))
done
r=$(($# - fd + 3))
while [ "$r" -gt 0 ]; do set -- "$@" "$1"; shift; r=$((r-1)); done
"$podman" run "$@"
`)

// Volume is a volume of a task, at Path, read-only when Mode is "ro": one
// that the host offers by Name, or the volume Name that the realm Realm owns.
// With Part, the task has that directory of the volume alone at Path.
type Volume struct {
	Name  string `json:"name" jsonschema:"A name that Volumes gives, or with realm, the name of a volume that the realm owns, a service name."`
	Realm string `json:"realm,omitempty" jsonschema:"The id of a realm on the task's path. With it, name is the name of a volume that the realm owns, which MakeVolume made in the realm's scope."`
	Path  string `json:"path" jsonschema:"Where the task has the volume: /vol/NAME, and NAME is a lower-case letter, then lower-case letters, digits or -, at most 63 bytes."`
	Mode  string `json:"mode,omitempty" jsonschema:"ro for read-only, or rw, the default."`
	Part  string `json:"part,omitempty" jsonschema:"A path below the volume, of elements joined by /: each is letters, digits, . _ or -, and none is \".\" or \"..\". The task has that directory of the volume alone at path. It must be a directory in the volume, and no link. A task has at most 7 volumes with a part. When absent, the task has the whole volume."`
}

// namePart is the form of one part of a realm's name, of a task's label in
// the Linker, and of the name of a volume at VolumeDir/NAME.
var namePart = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// MaxNamePart bounds a name of the form of namePart.
const MaxNamePart = 63

// ValidNamePart reports whether s has the form of one part of a realm's name.
// The Linker checks each name, label and volume's name with it, and the
// Runner each volume's name: no character of one can change the meaning of a
// mount.
func ValidNamePart(s string) bool { return len(s) <= MaxNamePart && namePart.MatchString(s) }

// part is the form of one element of a part of a volume.
var part = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// ValidPart reports whether s has the form of a part of a volume: elements
// joined by /, each of ASCII letters, digits, ., _ or -, and none of them "."
// or "..". The Linker checks each part with it, and the Runner each Volume's Part:
// no character of one can change the meaning of a mount, and no element leads
// out of the volume.
func ValidPart(s string) bool {
	for e := range strings.SplitSeq(s, "/") {
		if !part.MatchString(e) || e == "." || e == ".." {
			return false
		}
	}
	return true
}

type volumesOutput struct {
	Volumes     []string          `json:"volumes" jsonschema:"The name of each volume that the host offers, sorted: the value of the label sealab.volume of a volume of podman. A name that two volumes give is not here. It is empty when there are none."`
	Directories map[string]string `json:"directories,omitempty" jsonschema:"The directory of the host whose files each volume has, by the volume's name, for each volume of volumes that is made of one, and for each volume of a realm that is, by the path of ids of the realm that owns it, a slash and the volume's name, as /ab12/main.keys. Absent when there is none."`
}

// podmanVolume is one volume of podman's list. Mountpoint is podman's
// directory of its files, and Options are those of its create.
type podmanVolume struct {
	Name       string
	Mountpoint string
	Labels     map[string]string
	Options    map[string]string
}

// filesDir is the host's directory of the files of a volume. given says that
// the operator gave it, and that podman did not make it.
type filesDir struct {
	path  string
	given bool
}

// files returns the directory of v's files. For a volume that is a bind of a
// directory of the host, that is the directory: the Mountpoint is empty while
// no container of podman has the volume.
func (v podmanVolume) files() filesDir {
	if dir := v.Options["device"]; v.Options["type"] == "none" && filepath.IsAbs(dir) && slices.Contains(strings.Split(v.Options["o"], ","), "bind") {
		return filesDir{dir, true}
	}
	return filesDir{path: v.Mountpoint}
}

// volumes asks podman for its volumes. It returns each volume that
// VolumeLabel marks by the name that the label gives, the path of the owner of
// each volume that a realm owns by its name in podman, and the
// directory of the files of each by its name in podman. A volume that a realm owns has RealmLabel, whose value is a path p
// below the root, and a name that starts with realmVolume(p.Last(), ""): no
// other volume counts, so a volume of the operator's with the label is not
// one that a realm owns. A name that two volumes give is neither's: the Runner cannot tell
// which one the operator meant.
//
// The Runner keeps no list: podman's is the one, so a volume that the
// operator makes or removes counts at the next call.
//
// It asks once for each label, and podman lists only the volumes that have
// it, so that the answer stays below what Ask reads whatever other volumes
// the host holds. podman takes two label filters in one ask as both, and
// not as either. A volume that has both labels is in both answers, and
// counts once. The two asks are made at the same time, and their answers are
// read in the order of the labels.
func (r *Runner) volumes(ctx context.Context) (offered, owned map[string]string, dirs map[string]filesDir, err error) {
	var all []podmanVolume
	seen := map[string]bool{}
	labels := []string{VolumeLabel, RealmLabel}
	outs, errs := make([][]byte, len(labels)), make([]error, len(labels))
	var asks sync.WaitGroup
	for i, label := range labels {
		asks.Go(func() {
			outs[i], errs[i] = r.Manager.Ask(ctx, r.names.once("volumes"), []string{r.Podman, "volume", "ls", "--format=json", "--filter=label=" + label})
		})
	}
	asks.Wait()
	for i, out := range outs {
		if err := errs[i]; err != nil {
			return nil, nil, nil, fmt.Errorf("podman's volumes cannot be listed: %w", err)
		}
		var some []podmanVolume
		if err := json.Unmarshal(out, &some); err != nil {
			return nil, nil, nil, fmt.Errorf("podman's list of volumes cannot be read: %w", err)
		}
		for _, v := range some {
			if !seen[v.Name] {
				seen[v.Name] = true
				all = append(all, v)
			}
		}
	}
	offered, owned, dirs = map[string]string{}, map[string]string{}, map[string]filesDir{}
	twice := map[string]bool{}
	for _, v := range all {
		dirs[v.Name] = v.files()
		if p, err := service.ParseRealmPath(v.Labels[RealmLabel]); err == nil && !p.IsRoot() {
			if strings.HasPrefix(v.Name, r.names.realmVolume(p.Last(), "")) {
				owned[v.Name] = p.String()
			}
		}
		if name, ok := v.Labels[VolumeLabel]; ok {
			_, seen := offered[name]
			twice[name] = twice[name] || seen
			offered[name] = v.Name
		}
	}
	maps.DeleteFunc(offered, func(name, _ string) bool { return twice[name] })
	return offered, owned, dirs, nil
}

func (r *Runner) listVolumes(ctx context.Context, _ struct{}) (volumesOutput, error) {
	offered, owned, dirs, err := r.volumes(ctx)
	if err != nil {
		return volumesOutput{}, err
	}
	out := volumesOutput{Volumes: slices.Sorted(maps.Keys(offered)), Directories: map[string]string{}}
	for name, podman := range offered {
		if d := dirs[podman]; d.given {
			out.Directories[name] = d.path
		}
	}
	for podman, path := range owned {
		if d := dirs[podman]; d.given {
			// No name of a volume holds a -, and realmVolume writes each dot as one.
			_, name, _ := strings.Cut(strings.TrimPrefix(podman, r.names.baseName()+"-rvol-"), "-")
			out.Directories[path+"/"+strings.ReplaceAll(name, "-", ".")] = d.path
		}
	}
	return out, nil
}

// makeVolumeInput is the body of MakeVolume.
type makeVolumeInput struct {
	Name      string  `json:"name" jsonschema:"The name, as RemoveVolume takes it."`
	Realm     string  `json:"realm,omitempty" jsonschema:"In the root's scope alone, and with directory alone, the path of ids of the realm that owns the volume, such as /ab12/cd34. When absent, the scope says whose the volume is."`
	Directory *string `json:"directory,omitempty" jsonschema:"In the root's scope alone, a directory of the host, whose files the volume has: an absolute path of at most 1024 bytes in its one spelling, of ASCII letters, digits, . _ - and /, and not / itself. It must be there, with no link on its path. When absent, podman makes a directory for the volume."`
}

// volumeNameInput is the body of RemoveVolume.
type volumeNameInput struct {
	Name string `json:"name" jsonschema:"In the root's scope, the name that the host offers the volume under: a service name, as the label sealab.volume holds it. In the scope of a realm, the name of a volume that the realm owns: a service name."`
}

// volumeScope reads the scope and the name of a call of MakeVolume or
// RemoveVolume. The scope is the root, whose volumes the host offers, or a
// realm, which owns its volumes.
func volumeScope(ctx context.Context, name string) (service.RealmPath, error) {
	scope, err := service.Scope(ctx)
	if err != nil {
		return scope, err
	}
	if !service.ValidServiceName(name) {
		return scope, service.Errorf(service.InvalidArgument, "%q is not a service name", name)
	}
	return scope, nil
}

// checkDirectory refuses a path that is no directory for a volume, and says
// why. podman follows a link on the path at each mount, so one there would let
// whoever can change it give a task any files of the host's user.
func (r *Runner) checkDirectory(ctx context.Context, dir string) error {
	refuse := func(format string, args ...any) error {
		return service.Errorf(service.InvalidArgument, "%q is no directory for a volume: "+format, append([]any{dir}, args...)...)
	}
	rest, ok := strings.CutPrefix(dir, "/")
	switch {
	case !ok:
		return refuse("it is not absolute")
	case rest == "":
		return refuse("it is the whole host")
	case len(dir) > MaxWorkdir:
		return refuse("it is longer than %d bytes", MaxWorkdir)
	}
	for e := range strings.SplitSeq(rest, "/") {
		switch {
		case e == "":
			return refuse("it has a double or a trailing slash")
		case e == "." || e == "..":
			return refuse("it has the element %q", e)
		case !ValidPart(e):
			return refuse("the element %q has a character other than ASCII letters, digits, \".\", \"_\" and \"-\"", e)
		}
	}
	types, err := r.typesOf(ctx, []string{dir})
	if err != nil {
		return service.Errorf(service.Internal, "podman did not answer whether %s is a directory", dir)
	}
	switch at := notDirectory(types, dir); {
	case at == "":
		return nil
	case types[at] == "":
		return refuse("%s is not there, or the user of the Runner does not reach it", at)
	default:
		return refuse("%s is a %s", at, types[at])
	}
}

// typesOf asks podman, in its user namespace, for the type of / and of each
// element of the absolute paths dirs, as stat gives it, with no link followed
// at the end of a path. A path that is not there has none. / comes first, so
// an empty answer is podman's, and an error.
func (r *Runner) typesOf(ctx context.Context, dirs []string) (map[string]string, error) {
	argv := []string{r.Podman, "unshare", "stat", "--format=%F %n", "--", "/"}
	for _, dir := range dirs {
		argv = append(argv, elements(dir)...)
	}
	out, err := r.Manager.Ask(ctx, r.names.once("directory"), argv)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("podman gave no answer")
	}
	types := map[string]string{}
	for line := range strings.Lines(string(out)) {
		if kind, path, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " /"); ok {
			types["/"+path] = kind
		}
	}
	return types, nil
}

// elements returns the path of each element of the absolute path dir, from
// the root down to dir.
func elements(dir string) []string {
	var out []string
	for i := 1; i < len(dir); i++ {
		if dir[i] == '/' {
			out = append(out, dir[:i])
		}
	}
	return append(out, dir)
}

// notDirectory returns the first element of dir that is no directory by types,
// an answer of typesOf, or "" when each is one.
func notDirectory(types map[string]string, dir string) string {
	for _, e := range elements(dir) {
		if types[e] != "directory" {
			return e
		}
	}
	return ""
}

// makeScopeVolume makes a volume of the scope: one that the host offers in the
// root's scope, one that the realm owns in a realm's. A directory of the host
// passes in the root's scope alone, which names the realm of an owned volume
// in Realm. The Linker refuses it for a task too, and
// this check does not rest on that one: a realm with a directory of its choice
// reads and writes every file of the host's user.
func (r *Runner) makeScopeVolume(ctx context.Context, in makeVolumeInput) (struct{}, error) {
	scope, err := volumeScope(ctx, in.Name)
	if err != nil {
		return struct{}{}, err
	}
	if !scope.IsRoot() {
		if in.Directory != nil || in.Realm != "" {
			return struct{}{}, service.Errorf(service.InvalidArgument, "only the host gives a volume a directory")
		}
		return struct{}{}, r.makeOwnedVolume(ctx, scope, in.Name, nil)
	}
	if in.Realm != "" {
		owner, err := service.ParseRealmPath(in.Realm)
		if err != nil || owner.IsRoot() || in.Directory == nil {
			return struct{}{}, service.Errorf(service.InvalidArgument, "%q is no path of a realm that owns a volume of a directory", in.Realm)
		}
		return struct{}{}, r.makeOwnedVolume(ctx, owner, in.Name, in.Directory)
	}
	offered, _, _, err := r.volumes(ctx)
	if err != nil {
		return struct{}{}, err
	}
	if _, ok := offered[in.Name]; ok {
		return struct{}{}, service.Errorf(service.AlreadyExists, "the host offers a volume %s already", in.Name)
	}
	name := r.names.offeredVolume(in.Name)
	argv := []string{r.Podman, "volume", "create", "--label=" + VolumeLabel + "=" + in.Name}
	opts, err := r.directoryOptions(ctx, in.Directory)
	if err != nil {
		return struct{}{}, err
	}
	argv = append(append(argv, opts...), name)
	if out, err := r.Manager.Ask(ctx, r.names.once("volume"), argv); err != nil || string(out) != name+"\n" {
		return struct{}{}, service.Errorf(service.Internal, "podman did not answer that it made the volume %s", name)
	}
	return struct{}{}, nil
}

// directoryOptions returns the options of podman volume create for a volume of
// the directory dir of the host, once dir is one. It returns none for a nil
// dir: podman gives a fresh volume to the user of the first task that mounts
// it, so the create of one takes no owner option.
func (r *Runner) directoryOptions(ctx context.Context, dir *string) ([]string, error) {
	if dir == nil {
		return nil, nil
	}
	if err := r.checkDirectory(ctx, *dir); err != nil {
		return nil, err
	}
	// The files of a directory belong to whom the host says. Without
	// --uid and --gid, podman gives an empty directory of the host to
	// the user of the first task that mounts it, also read-only. With
	// them it changes no owner, and not to root's either.
	return []string{"--uid=0", "--gid=0", "--opt=type=none", "--opt=o=bind", "--opt=device=" + *dir}, nil
}

// makeOwnedVolume makes the volume name that the realm p owns, of the
// directory dir of the host when dir is not nil. It labels the volume with the
// realm's path alone, so that Volumes never offers it.
func (r *Runner) makeOwnedVolume(ctx context.Context, p service.RealmPath, name string, dir *string) error {
	_, owned, _, err := r.volumes(ctx)
	if err != nil {
		return err
	}
	podman := r.names.realmVolume(p.Last(), name)
	if _, ok := owned[podman]; ok {
		return service.Errorf(service.AlreadyExists, "the realm owns a volume %s already", name)
	}
	opts, err := r.directoryOptions(ctx, dir)
	if err != nil {
		return err
	}
	argv := append(append([]string{r.Podman, "volume", "create", "--label=" + RealmLabel + "=" + p.String()}, opts...), podman)
	if out, err := r.Manager.Ask(ctx, r.names.once("volume"), argv); err != nil || string(out) != podman+"\n" {
		return service.Errorf(service.Internal, "podman did not answer that it made the volume %s", podman)
	}
	return nil
}

// removeScopeVolume removes a volume of the scope, as makeScopeVolume names
// it.
func (r *Runner) removeScopeVolume(ctx context.Context, in volumeNameInput) (struct{}, error) {
	scope, err := volumeScope(ctx, in.Name)
	if err != nil {
		return struct{}{}, err
	}
	if !scope.IsRoot() {
		_, owned, _, err := r.volumes(ctx)
		if err != nil {
			return struct{}{}, err
		}
		podman := r.names.realmVolume(scope.Last(), in.Name)
		if owned[podman] != scope.String() {
			return struct{}{}, service.Errorf(service.NotFound, "the realm owns no volume %s", in.Name)
		}
		return struct{}{}, r.removeVolume(ctx, podman)
	}
	offered, _, _, err := r.volumes(ctx)
	if err != nil {
		return struct{}{}, err
	}
	name, ok := offered[in.Name]
	if !ok {
		return struct{}{}, service.Errorf(service.NotFound, "the host offers no volume %s", in.Name)
	}
	return struct{}{}, r.removeVolume(ctx, name)
}

// clearVolume removes each stopped container of the Runner's names that names
// the volume of podman. podman refuses to remove a volume that a container
// names, also a stopped one, such as that of a task that failed. A running
// container stays, and so does a container of another name: the removal of the
// volume then fails as podman fails it.
func (r *Runner) clearVolume(ctx context.Context, volume string) error {
	out, err := r.Manager.Ask(ctx, r.names.once("volume"), []string{r.Podman, "ps", "--all", "--format=json", "--filter=volume=" + volume})
	if err != nil {
		return service.Errorf(service.Internal, "podman did not list the containers of the volume %s", volume)
	}
	var all []struct {
		Names []string
		State string
	}
	if err := json.Unmarshal(out, &all); err != nil {
		return service.Errorf(service.Internal, "podman did not list the containers of the volume %s", volume)
	}
	argv := []string{r.Podman, "rm", "--"}
	prefix := r.names.container("")
	for _, c := range all {
		if len(c.Names) == 1 && strings.HasPrefix(c.Names[0], prefix) && slices.Contains([]string{"created", "exited", "stopped"}, c.State) {
			argv = append(argv, c.Names[0])
		}
	}
	if len(argv) == 3 {
		return nil
	}
	if out, err := r.Manager.Ask(ctx, r.names.once("volume"), argv); err != nil || string(out) != strings.Join(argv[3:], "\n")+"\n" {
		return service.Errorf(service.Internal, "podman did not remove each of the containers %s", strings.Join(argv[3:], ", "))
	}
	return nil
}

// removeVolume removes the volume of podman that has the name, after
// clearVolume.
func (r *Runner) removeVolume(ctx context.Context, name string) error {
	if err := r.clearVolume(ctx, name); err != nil {
		return err
	}
	if out, err := r.Manager.Ask(ctx, r.names.once("volume"), []string{r.Podman, "volume", "rm", name}); err != nil || string(out) != name+"\n" {
		return service.Errorf(service.Internal, "podman did not remove the volume %s", name)
	}
	return nil
}

// checkVolumes refuses the volumes of a start in scope that have no form that a
// task takes. It asks the host nothing.
func checkVolumes(scope service.RealmPath, vols []Volume) error {
	for _, v := range vols {
		if name, ok := strings.CutPrefix(v.Path, VolumeDir+"/"); !ok || !ValidNamePart(name) || v.Name == "" || v.Realm != "" && !service.ValidServiceName(v.Name) || v.Realm != "" && !slices.Contains(scope.Parts(), v.Realm) || v.Mode != "" && v.Mode != "ro" && v.Mode != "rw" || v.Part != "" && !ValidPart(v.Part) {
			return service.Errorf(service.InvalidArgument, "the volume at %q is not at /vol/NAME, names no source of the task's, has a mode other than ro and rw, or has a part that is no path below the volume", v.Path)
		}
	}
	if countParts(vols) > MaxParts {
		return service.Errorf(service.InvalidArgument, "a task has at most %d parts of volumes", MaxParts)
	}
	return nil
}

// volumeArgs returns the options of podman that mount each whole volume of
// vols in a task below scope, for each part the host's directory of it and the
// rest of its mount, as partsScript takes them, and the host's directory of
// each volume by its path in the task. vols have passed checkVolumes. It checks
// workdir, the task's own working directory, with checkWorkdir.
//
// The asks for the directories need the list of the volumes, and no answer of
// one another, so they are made at the same time. Their answers are read in one
// order, which decides the error of a start that two of them refuse: the
// directories of the volumes, then each part, then the working directory.
//
// Each mount of a whole volume is nocopy. Without it, podman copies the image's files at the
// path into an empty volume at its first mount, also at a read-only one, and
// a task that has the volume read-only fills it for the next task. A part is
// a bind of a directory that the script opened, and a bind copies nothing of
// the image: TestAMountOfAPartLeavesTheVolumeAsItIs holds that. A part is
// checked before the start, as a working directory is, from the volume's
// directory down. The script checks it again, on the directory that it opens:
// this check gives the plain refusal, and the script's closes the swap between
// the check and the mount.
//
// A volume that podman does not hold answers unavailable: podman makes an
// empty volume of a name that it does not hold, at the run, in silence, and
// the task would write into that. The check and the run are two steps, so a
// volume that the operator removes between them is made empty all the same.
// The message names the task's path for the volume, and not the host's name:
// the task reads it. So does a volume whose directory of the host is gone, or
// has a link on its path: podman's own error at the mount would name the
// directory, and podman would follow the link. One ask covers each such volume
// of the task.
func (r *Runner) volumeArgs(ctx context.Context, scope service.RealmPath, vols []Volume, workdir string) (args, parts []string, dirs map[string]string, err error) {
	if len(vols) == 0 {
		return nil, nil, nil, nil
	}
	offered, owned, hostDirs, err := r.volumes(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	podmanNames := make([]string, len(vols))
	var gave []string
	for i, v := range vols {
		// podman's own rule on a volume's name leaves no colon and no
		// comma, so the name cannot add an option to the mount.
		name, ok := offered[v.Name]
		if v.Realm != "" {
			p := scope.Parts()
			path := "/" + strings.Join(p[:slices.Index(p, v.Realm)+1], "/")
			name = r.names.realmVolume(v.Realm, v.Name)
			ok = owned[name] == path
		}
		if !ok {
			return nil, nil, nil, service.Errorf(service.Unavailable, "the host has no volume for %s", v.Path)
		}
		podmanNames[i] = name
		if d := hostDirs[name]; d.given {
			gave = append(gave, d.path)
		}
	}
	var asks sync.WaitGroup
	var types map[string]string
	var typesErr error
	if len(gave) > 0 {
		asks.Go(func() { types, typesErr = r.typesOf(ctx, gave) })
	}
	dirs = map[string]string{}
	found, partErrs := make([]bool, len(vols)), make([]error, len(vols))
	for i, v := range vols {
		name := podmanNames[i]
		dir := hostDirs[name].path
		if v.Part == "" {
			args = append(args, "--volume="+name+":"+v.Path+":"+cmp.Or(v.Mode, "rw")+",nocopy")
			dirs[v.Path] = dir
			continue
		}
		if !filepath.IsAbs(dir) {
			partErrs[i] = service.Errorf(service.Internal, "podman did not say where the files of the volume at %s are", v.Path)
			continue
		}
		asks.Go(func() {
			found[i], partErrs[i] = r.areDirectories(ctx, v.Path, dir, v.Part)
		})
		rest := "dst=" + v.Path + ",nosuid,nodev"
		if v.Mode == "ro" {
			rest += ",ro"
		}
		parts = append(parts, dir+"/"+v.Part, rest)
		dirs[v.Path] = dir + "/" + v.Part
	}
	var workdirErr error
	asks.Go(func() { workdirErr = r.checkWorkdir(ctx, workdir, dirs) })
	asks.Wait()

	if typesErr != nil {
		return nil, nil, nil, service.Errorf(service.Internal, "podman did not answer whether the directories of the task's volumes are there")
	}
	for i, v := range vols {
		if d := hostDirs[podmanNames[i]]; d.given && notDirectory(types, d.path) != "" {
			return nil, nil, nil, service.Errorf(service.Unavailable, "the host's directory of the volume at %s is not there, has a link on its path, or is out of reach of the user of the Runner", v.Path)
		}
	}
	for i, v := range vols {
		switch {
		case partErrs[i] != nil:
			return nil, nil, nil, partErrs[i]
		case v.Part != "" && !found[i]:
			return nil, nil, nil, service.Errorf(service.InvalidArgument, "the part of the volume at %s is no directory in it", v.Path)
		}
	}
	if workdirErr != nil {
		return nil, nil, nil, workdirErr
	}
	return args, parts, dirs, nil
}

// countParts returns how many of vols have a Part.
func countParts(vols []Volume) int {
	n := 0
	for _, v := range vols {
		if v.Part != "" {
			n++
		}
	}
	return n
}

// checkWorkdir refuses a working directory in a volume of the task, at a
// path of dirs, that is not a directory in that volume. podman checks one on
// the image's root, and fails the task at its start with a message that
// names it. In a volume, podman's runtime makes a missing one, owned by root
// of the container, also in a read-only volume, and the task starts in an
// empty directory that it may not write.
//
// podman, in its user namespace, gives the type of each directory from the
// volume's directory down to the working directory, as stat gives it, with no
// link followed at the end of a path: a link in the volume that leads onto
// the host is no directory, so no answer tells of the host's files. The
// volume's own directory comes first, so an empty answer is podman's, and
// not the path's. The check and the run are two steps, as for the volumes.
// The message names the task's paths, and not the host's.
func (r *Runner) checkWorkdir(ctx context.Context, workdir string, dirs map[string]string) error {
	rest, ok := strings.CutPrefix(workdir, VolumeDir+"/")
	if !ok {
		return nil
	}
	name, rest, _ := strings.Cut(rest, "/")
	dir, ok := dirs[VolumeDir+"/"+name]
	switch {
	case !ok || rest == "":
		return nil
	case !filepath.IsAbs(dir):
		return service.Errorf(service.Internal, "podman did not say where the files of the volume at %s/%s are", VolumeDir, name)
	}
	ok, err := r.areDirectories(ctx, workdir, dir, rest)
	switch {
	case err != nil:
		return err
	case !ok:
		return service.Errorf(service.InvalidArgument, "the working directory %s is no directory in the volume at %s/%s", workdir, VolumeDir, name)
	}
	return nil
}

// areDirectories asks podman, in its user namespace, whether dir and each
// element of rest below it, joined by /, is a directory, with no link
// followed at the end of a path. what is the task's path of the ask, for the
// message when podman gives no answer.
func (r *Runner) areDirectories(ctx context.Context, what, dir, rest string) (bool, error) {
	argv := []string{r.Podman, "unshare", "stat", "--format=%F", "--", dir}
	for _, e := range strings.Split(rest, "/") {
		dir += "/" + e
		argv = append(argv, dir)
	}
	out, err := r.Manager.Ask(ctx, r.names.once("workdir"), argv)
	if err != nil || len(out) == 0 {
		return false, service.Errorf(service.Internal, "podman did not answer whether %s is a directory", what)
	}
	return string(out) == strings.Repeat("directory\n", len(argv)-5), nil
}

// removeVolumes removes each volume that a realm at or below id, in scope,
// owns. It finds them by RealmLabel, so it needs no slice of systemd.
//
// id is the scope's own realm or one below it: a Remove may have the scope of
// the realm that it removes. An id above the scope matches nothing, or a
// caller would remove every volume in its scope by naming a realm above.
func (r *Runner) removeVolumes(ctx context.Context, scope service.RealmPath, id string) error {
	_, owned, _, err := r.volumes(ctx)
	if err != nil {
		return err
	}
	argv := []string{r.Podman, "volume", "rm"}
	below := func(s string) bool {
		p, _ := service.ParseRealmPath(s)
		return scope.Contains(p) && slices.Contains(p.Parts()[max(scope.Depth()-1, 0):], id)
	}
	for _, name := range slices.Sorted(maps.Keys(owned)) {
		if below(owned[name]) {
			if err := r.clearVolume(ctx, name); err != nil {
				return err
			}
			argv = append(argv, name)
		}
	}
	if len(argv) == 3 {
		return nil
	}
	if out, err := r.Manager.Ask(ctx, r.names.once("volume"), argv); err != nil || string(out) != strings.Join(argv[3:], "\n")+"\n" {
		return service.Errorf(service.Internal, "podman did not remove each of the volumes %s", strings.Join(argv[3:], ", "))
	}
	return nil
}
