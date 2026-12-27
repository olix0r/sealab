package runner

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"tangled.org/olix0r.net/sealab/service"
)

// podmanMounts are the paths that podman mounts at in a task beside those that
// the Runner names, with the flags of podmanArgs.
var podmanMounts = []string{"/dev", "/dev/shm", "/dev/pts", "/dev/mqueue", "/proc", "/sys", "/tmp", "/var/tmp", "/run", "/run/secrets", "/run/.containerenv", "/etc/hosts", "/etc/hostname", "/etc/resolv.conf"}

// checkBound bounds each ask of an image.
const checkBound = time.Minute

// inspectScript and imageScript are the scripts that checkImage runs in
// "podman unshare /bin/sh -c", with podman's path and the image as their first
// arguments.
//
// inspectScript prints the image's count of layers and its WORKDIR as JSON,
// which keeps each byte of it: the shell drops a NUL. It cuts a WORKDIR after
// 1025 characters, which is still too long for the Runner. For an image that
// the host does not have it prints "missing", and podman says so at the start.
const inspectScript = `"$1" image inspect --format '{"Layers":{{len .RootFS.Layers}},"Workdir":{{json (printf "%.1025s" .Config.WorkingDir)}}}' -- "$2" && exit
"$1" image exists "$2"
[ $? = 1 ] && printf 'missing\0'
`

// imageScript looks at each part of each path of its other arguments, which are
// clean. At the first part that is a link in the image it prints "link", that
// part and where it leads. With no link it prints "ok". Each word ends by a
// NUL, which no path holds.
//
// A link of the image is absolute in the image and not on the host, so the
// script follows none. Each part before the one that it looks at is then no
// link, so the host resolves none either.
//
// A signal ends the script by its EXIT trap, which unmounts the image. A mount
// that the script did not see succeed stays: an unmount would take away the
// mount of another check, which would then find no link.
const imageScript = `podman=$1; image=$2; shift 2
root=
trap '[ -z "$root" ] || "$podman" image unmount -- "$image" >/dev/null' EXIT
trap 'exit 1' HUP INT PIPE TERM
root=$("$podman" image mount -- "$image") || exit 1
for p; do
	at= rest=${p#/}
	while [ -n "$rest" ]; do
		at=$at/${rest%%/*}
		case $rest in */*) rest=${rest#*/} ;; *) rest= ;; esac
		if [ -L "$root$at" ]; then
			printf 'link\0%s\0' "$at"
			readlink -n -- "$root$at" || exit 1
			printf '\0'; exit 0
		fi
	done
done
printf 'ok\0'
`

// checkImage refuses a start whose image would have the runtime make a
// directory or a file on the host, in the realm directory of the task or in a
// read-only volume of it. dirs holds the host's directory of each volume of the
// task, by its path. The working directory that it checks is the task's own,
// else the image's WORKDIR, else /.
//
// The runtime makes a missing path that it mounts on, and a missing directory
// below a mount that it starts in, also where the task may not write, and it
// follows the links of the image to there. So no part of the path of a mount of
// the task, or of one of podman, may be a link in the image, and no part of the
// path of the working directory. The rule has no exception for a link that
// seems to lead nowhere harmful: the runtime makes the mounts one after
// another, so where a link leads depends on their order.
//
// The WORKDIR of the image has the form of a clean path, so the path that is
// checked is the path that podman uses. One that lies in the realm directory or
// in a read-only volume must also be a directory there. A task with a working
// directory of its own does not have the image's, and checkWorkdir checks its
// own.
//
// The caller states no --workdir for the image's WORKDIR. `podman build` writes
// no directory for a WORKDIR on the last line of a file. podman makes a missing
// one at the start when the image's config names it, and refuses when
// --workdir names it.
//
// The check and the run are two steps, and each names the image: a new image
// under the same name between them is not checked.
func (r *Runner) checkImage(ctx context.Context, in StartInput, dirs map[string]string) error {
	unanswered := service.Errorf(service.Internal, "podman did not answer what the image %s holds", in.Image)
	out, err := r.askImage(ctx, inspectScript, in.Image)
	var image struct {
		Layers  int
		Workdir string
	}
	switch {
	case err == nil && string(out) == "missing\x00":
		return nil
	case err != nil || json.Unmarshal(out, &image) != nil:
		return unanswered
	case image.Layers == 0:
		return service.Errorf(service.InvalidArgument, "the image %s has no layer, so it holds no file: give an image with a program", in.Image)
	}
	workdir := cmp.Or(in.Workdir, image.Workdir, "/")
	if in.Workdir == "" && (!cleanPath(workdir) || strings.IndexFunc(workdir, unicode.IsControl) >= 0) {
		return service.Errorf(service.InvalidArgument, "the WORKDIR of the image %s is no absolute, clean path of at most %d bytes without a control character: give --workdir", in.Image, MaxWorkdir)
	}
	kept := map[string]string{realmMount: r.realmDir(in.ID)}
	paths := []string{in.Image, realmMount, serveMount}
	for _, v := range in.Volumes {
		paths = append(paths, v.Path)
		if v.Mode == "ro" {
			kept[v.Path] = dirs[v.Path]
		}
	}
	paths = append(append(paths, podmanMounts...), workdir)
	out, err = r.askImage(ctx, imageScript, paths...)
	// Each word of the answer ends by a NUL, so the last element is empty.
	got := strings.Split(string(out), "\x00")
	switch {
	case err == nil && len(got) == 4 && got[0] == "link":
		return service.Errorf(service.InvalidArgument, "the image %s has a link at %q, which leads to %q, on the path of a mount or of the working directory of the task: no part of such a path may be a link", in.Image, got[1], got[2])
	case err != nil || string(out) != "ok\x00":
		return unanswered
	case in.Workdir != "":
		return nil
	}
	for k, dir := range kept {
		rest, below := strings.CutPrefix(workdir, k+"/")
		if !below {
			continue
		}
		if k == realmMount {
			if err := r.checkRealmDir(in.ID); err != nil {
				return err
			}
		} else if !filepath.IsAbs(dir) {
			return service.Errorf(service.Internal, "podman did not say where the files of the volume at %s are", k)
		}
		if ok, err := r.areDirectories(ctx, workdir, dir, rest); err != nil {
			return err
		} else if !ok && k == realmMount {
			return service.Errorf(service.InvalidArgument, "the WORKDIR of the image, %s, is no directory in the realm directory at %s: give --workdir", workdir, k)
		} else if !ok {
			return service.Errorf(service.InvalidArgument, "the WORKDIR of the image, %s, is no directory in %s, which is read-only: make it there, or give --workdir", workdir, k)
		}
	}
	return nil
}

// askImage runs the script of an image with args, after podman's path, in a
// unit that ends with ctx and after checkBound at most. An answer that the end
// cuts short is none.
func (r *Runner) askImage(ctx context.Context, script string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, checkBound)
	defer cancel()
	argv := append([]string{r.Podman, "unshare", "/bin/sh", "-c", script, "sh", r.Podman}, args...)
	unit := r.names.baseName() + "-image-" + strings.ToLower(rand.Text()) + serviceSuffix
	answer, err := r.Manager.Read(ctx, unit, argv)
	if err != nil {
		return nil, err
	}
	defer answer.Close()
	out, err := io.ReadAll(io.LimitReader(answer, maxAsk))
	return out, cmp.Or(err, ctx.Err())
}
