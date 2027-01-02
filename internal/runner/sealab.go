package runner

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/service"
)

// sealabMount is where a task has the image sealab, read-only. /run is a tmpfs
// of the task, so the task's image needs no such directory, and the mount hides
// what it has there.
const sealabMount = "/run/sealab-bin"

// ProxyName is the name under which the binary runs as the proxy.
const ProxyName = "sealab-proxy"

// podmanPath is the PATH that podman gives a container whose image sets none.
const podmanPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// FindSealabImage finds the id of SealabImage, which each later start mounts.
// The host keeps an image that a container uses, such as that of the Runner,
// through a prune.
func (r *Runner) FindSealabImage(ctx context.Context) error {
	image, err := r.inspect(ctx, r.SealabImage)
	if err == nil && !idRE.MatchString(image.ID) {
		err = errors.New("podman gave no id")
	}
	if down := (*service.Error)(nil); errors.As(err, &down) {
		return fmt.Errorf("the Runner cannot read the image %s: %s", r.SealabImage, down.Message)
	}
	if err != nil {
		return fmt.Errorf("the host does not show the image %s: build it, or take --sealab-image away: %w", r.SealabImage, err)
	}
	r.sealabID = image.ID
	return nil
}

// withSealab returns the arguments of podman for a task of image with the image
// sealab mounted. The image needs no part of sealab, and no program of the mount
// stands before its own: podman runs the entry point and the command of the
// image, and stops the task with the image's STOPSIGNAL. The run names the image
// by its id.
//
// An image whose entry point is the proxy, as one built for an earlier sealab,
// runs the proxy of the mount with the entry point's other words.
func (r *Runner) withSealab(in StartInput, image *taskImage) ([]string, error) {
	invalid := func(message string) ([]string, error) {
		return nil, service.Errorf(service.InvalidArgument, "%s", message)
	}
	// An entry point of one empty word is none, as for podman.
	entry := image.Entrypoint
	if len(entry) == 1 && entry[0] == "" {
		entry = nil
	}
	if len(entry) == 0 && len(in.Args) == 0 && len(image.Cmd) == 0 {
		return invalid("the image names no command: give one after --")
	}
	command := in.Args
	var options []string
	if len(entry) > 0 && path.Base(entry[0]) == ProxyName {
		args := in.Args
		if len(args) == 0 {
			args = image.Cmd
		}
		command = slices.Concat(entry[1:], args)
		options = []string{"--entrypoint=" + sealabMount + "/" + ProxyName}
	}
	// sandboxScript binds the image in place of this mount.
	if !in.Sandbox {
		options = append(options, "--mount=type=image,src="+r.sealabID+",dst="+sealabMount)
	}
	if isRoot(image.User) {
		user, ok := labelUser(image.Label)
		if !ok {
			return invalid("the label devcontainer.metadata of the image is malformed: set USER in a Containerfile")
		}
		if user != "" {
			options = append(options, "--user="+user)
		}
	}

	env := maps.Clone(in.Env)
	if env == nil {
		env = map[string]string{}
	}
	for _, v := range []struct{ name, dir, otherwise string }{
		{"PATH", sealabMount, podmanPath},
		{"PYTHONPATH", sealabMount + "/python", ""},
	} {
		value, ok := in.Env[v.name]
		if !ok {
			value, ok = imageEnv(image.Env, v.name)
		}
		if !ok {
			value = v.otherwise
		}
		// An empty element would be the working directory.
		if value != "" {
			value = ":" + value
		}
		env[v.name] = v.dir + value
	}
	in.Env, in.Args = env, nil
	argv, err := r.podmanArgs(in)
	if err != nil {
		return nil, err
	}
	argv = slices.Concat(argv[:slices.Index(argv, "--")], options)
	return append(append(argv, "--", image.ID), command...), nil
}

// imageEnv returns the value of name in the ENV of an image, the last one when
// it is there twice.
func imageEnv(env []string, name string) (value string, ok bool) {
	for _, e := range env {
		if v, found := strings.CutPrefix(e, name+"="); found {
			value, ok = v, true
		}
	}
	return value, ok
}

// isRoot says whether the USER of an image is root: absent, 0 or root, with or
// without a group.
func isRoot(user string) bool {
	name, _, _ := strings.Cut(user, ":")
	return name == "" || name == "0" || name == "root"
}

// labelUser returns the user that the label devcontainer.metadata of an image
// names, as the tools of dev containers choose it: the last remoteUser, else the
// last containerUser, else none. The label is an array of objects or one object.
// ok is false for any other label: to run as root then would give the task more
// than the label asks for.
func labelUser(label string) (user string, ok bool) {
	if label == "" {
		return "", true
	}
	var value any
	if json.Unmarshal([]byte(label), &value) != nil {
		return "", false
	}
	list, isList := value.([]any)
	if !isList {
		list = []any{value}
	}
	found := map[string]string{}
	for _, item := range list {
		object, isObject := item.(map[string]any)
		if !isObject {
			return "", false
		}
		for _, key := range []string{"remoteUser", "containerUser"} {
			if u, there := object[key]; there {
				name, isString := u.(string)
				if !isString {
					return "", false
				}
				found[key] = name
			}
		}
	}
	return cmp.Or(found["remoteUser"], found["containerUser"]), true
}
