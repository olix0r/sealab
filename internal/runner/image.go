package runner

import (
	"context"
	"crypto/rand"
	"path/filepath"
	"strings"

	"tangled.org/olix0r.net/sealab/service"
)

// podmanMounts are the paths that podman mounts at in a task beside those that
// the Runner names.
var podmanMounts = []string{"/dev", "/dev/shm", "/dev/pts", "/dev/mqueue", "/proc", "/sys", "/tmp", "/var/tmp", "/run", "/run/secrets", "/run/.containerenv", "/etc/hosts", "/etc/hostname", "/etc/resolv.conf", "/etc/passwd", "/etc/group"}

// imageScript is the script that checkImage runs in
// "podman unshare /bin/sh -c". Its arguments are podman's path, the image, the
// task's own working directory or an empty word, and the paths of the mounts in
// a task. It looks at each part of each path, and at last of the working
// directory, the image's WORKDIR when the task has none of its own. At the
// first part that is a link in the image it prints "link", that part and where
// it leads. With no link it prints "ok" and the working directory in its clean
// form, empty when there is none or it is /. For an image that the host does
// not have it prints "missing", and podman says so at the start. Each word ends
// by a NUL, which no path holds.
//
// A link of the image is absolute in the image and not on the host, so the
// script follows none. Each part before the one that it looks at is then no
// link, so the host resolves none either.
const imageScript = `podman=$1; image=$2; own=$3; shift 3
wd=$("$podman" image inspect --format '{{.Config.WorkingDir}}' -- "$image" && echo .) || {
	"$podman" image exists "$image"
	[ $? = 1 ] || exit 1
	printf 'missing\0'; exit 0
}
# $(...) takes every newline at the end: the mark keeps those of the WORKDIR.
wd=${wd%?.}
root=$("$podman" image mount -- "$image") || exit 1
trap '"$podman" image unmount -- "$image" >/dev/null' EXIT
for p in "$@" "${own:-$wd}"; do
	at= rest=$p
	while [ -n "$rest" ]; do
		e=${rest%%/*}
		case $rest in */*) rest=${rest#*/} ;; *) rest= ;; esac
		case $e in
		''|.) continue ;;
		..) at=${at%/*}; continue ;;
		esac
		at=$at/$e
		if [ -L "$root$at" ]; then
			printf 'link\0%s\0' "$at"
			readlink -n -- "$root$at" || exit 1
			printf '\0'; exit 0
		fi
	done
done
printf 'ok\0%s\0' "$at"
`

// checkImage refuses a start whose image would have the runtime make a
// directory or a file on the host, in the realm directory of the task or in a
// read-only volume of it. dirs holds the host's directory of each volume of the
// task, by its path.
//
// The runtime makes a missing path that it mounts on, and a missing WORKDIR,
// also where the task may not write, and it follows the links of the image to
// there. So no part of the path of a mount of the task, or of one of podman, may
// be a link in the image, and no part of the path of the working directory. The
// rule has no exception for a link that seems to lead nowhere harmful: the
// runtime makes the mounts one after another, so where a link leads depends on
// their order.
//
// The WORKDIR of the image that lies in the realm directory or in a read-only
// volume must also be a directory there. A task with a working directory of its
// own does not have the image's, and checkWorkdir checks its own.
//
// The check and the run are two steps, and each names the image: a new image
// under the same name between them is not checked.
func (r *Runner) checkImage(ctx context.Context, in StartInput, dirs map[string]string) error {
	kept := map[string]string{realmMount: r.realmDir(in.ID)}
	argv := []string{r.Podman, "unshare", "/bin/sh", "-c", imageScript, "sh", r.Podman, in.Image, in.Workdir, realmMount, serveMount}
	for _, v := range in.Volumes {
		argv = append(argv, v.Path)
		if v.Mode == "ro" {
			kept[v.Path] = dirs[v.Path]
		}
	}
	argv = append(argv, podmanMounts...)
	unit := r.names.baseName() + "-image-" + strings.ToLower(rand.Text()) + serviceSuffix
	out, err := r.Manager.Ask(ctx, unit, argv)
	// Each word of the answer ends by a NUL, so the last element is empty.
	got := strings.Split(string(out), "\x00")
	switch {
	case err == nil && string(out) == "missing\x00":
		return nil
	case err == nil && len(got) == 4 && got[0] == "link":
		return service.Errorf(service.InvalidArgument, "the image %s has a link at %q, which leads to %q, on the path of a mount or of the working directory of the task: no part of such a path may be a link", in.Image, got[1], got[2])
	case err != nil || len(got) != 3 || got[0] != "ok":
		return service.Errorf(service.Internal, "podman did not answer what the image %s holds", in.Image)
	case in.Workdir != "":
		return nil
	}
	for k, dir := range kept {
		rest, below := strings.CutPrefix(got[1], k+"/")
		if !below {
			continue
		}
		if !filepath.IsAbs(dir) {
			return service.Errorf(service.Internal, "podman did not say where the files of the volume at %s are", k)
		}
		if ok, err := r.areDirectories(ctx, got[1], dir, rest); err != nil {
			return err
		} else if !ok {
			return service.Errorf(service.InvalidArgument, "the WORKDIR of the image, %s, is no directory in %s, which is read-only: make it there, or give the task a working directory", got[1], k)
		}
	}
	return nil
}
