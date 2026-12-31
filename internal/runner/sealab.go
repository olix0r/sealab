package runner

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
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
	ctx, cancel := context.WithTimeout(ctx, checkBound)
	defer cancel()
	unit := r.names.baseName() + "-image-" + strings.ToLower(rand.Text()) + serviceSuffix
	out, err := r.Manager.Ask(ctx, unit, []string{r.Podman, "image", "inspect", "--format={{.Id}}", "--", r.SealabImage})
	id := strings.TrimSpace(string(out))
	if err == nil && !idRE.MatchString(id) {
		err = fmt.Errorf("podman gave no id")
	}
	if err != nil {
		return fmt.Errorf("the host does not show the image %s: build it, or take --sealab-image away: %w", r.SealabImage, err)
	}
	r.sealabID = id
	return nil
}

// withSealab returns the arguments of podman for a task of image with the image
// sealab mounted. The image needs no part of sealab: the proxy of the mount is
// the entry point, and starts what the image would have started. It runs the
// image by its id.
func (r *Runner) withSealab(in StartInput, image *taskImage) ([]string, error) {
	invalid := func(message string) ([]string, error) {
		return nil, service.Errorf(service.InvalidArgument, "%s", message)
	}
	// An entry point of one empty word is none, as for podman.
	entry := image.Entrypoint
	if len(entry) == 1 && entry[0] == "" {
		entry = nil
	}
	args := in.Args
	if len(args) == 0 {
		args = image.Cmd
	}
	if len(entry) == 0 && len(args) == 0 {
		return invalid("the image names no command: give one after --")
	}
	var command []string
	if image.StopSignal != "" {
		command = []string{"--stop-signal", image.StopSignal}
	}
	// An entry point that is a proxy keeps its other words.
	if len(entry) > 0 && path.Base(entry[0]) == ProxyName {
		command = append(command, entry[1:]...)
	} else {
		command = append(append(command, "--"), entry...)
	}
	command = append(command, args...)

	options := []string{
		"--entrypoint=" + sealabMount + "/" + ProxyName,
		"--mount=type=image,src=" + r.sealabID + ",dst=" + sealabMount,
		// The proxy gets TERM, and sends the command the image's own signal.
		"--stop-signal=SIGTERM",
	}
	if in.Sandbox {
		// sandboxScript binds the image in place of this mount.
		options = slices.Delete(options, 1, 2)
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
