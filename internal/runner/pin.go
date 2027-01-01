package runner

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/service"
)

// ImageConfig is what one read of an image gives: CheckImage answers it, the
// record of the root keeps it, and Start takes it.
type ImageConfig struct {
	Name       string   `json:"name" jsonschema:"The full name that was read."`
	ID         string   `json:"id" jsonschema:"The id of the image, the digest of its config: 64 hexadecimal digits."`
	Layers     int      `json:"layers" jsonschema:"The count of the image's layers."`
	Workdir    string   `json:"workdir,omitempty" jsonschema:"The image's WORKDIR."`
	User       string   `json:"user,omitempty" jsonschema:"The image's USER."`
	Label      string   `json:"label,omitempty" jsonschema:"The image's label devcontainer.metadata."`
	StopSignal string   `json:"stop_signal,omitempty" jsonschema:"The image's STOPSIGNAL."`
	Env        []string `json:"env,omitempty" jsonschema:"The image's ENV, each as NAME=VALUE."`
	Entrypoint []string `json:"entrypoint,omitempty" jsonschema:"The image's ENTRYPOINT."`
	Cmd        []string `json:"cmd,omitempty" jsonschema:"The image's CMD."`
}

type checkImageInput struct {
	Image string `json:"image" jsonschema:"An image that the host holds, by its full name, as Start takes it."`
}

type keepImagesInput struct {
	IDs []string `json:"ids,omitempty" jsonschema:"The ids of the images to keep: each gets a name of the Runner's own, and each other such name goes."`
}

// maxImageConfig bounds the JSON of an ImageConfig. The record of the root
// holds one for each of its words, and Start takes one in a body that service
// bounds.
const maxImageConfig = 256 << 10

// boundImage returns the name of the Runner's own of the image of the id, which
// keeps the image through a prune and a removal of its other names.
func (n names) boundImage(id string) string { return "localhost/" + n.baseName() + "-bound:" + id }

func errImageName(name string) error {
	return service.Errorf(service.InvalidArgument, "%q is not an image name: use the full name of an image in local storage, host[:port]/path[:tag][@sha256:digest], such as localhost/client:dev", name)
}

// givenImage returns the image of a Start that brings its config. The id
// reaches podman's command line.
func givenImage(c ImageConfig) (*taskImage, error) {
	if !idRE.MatchString(c.ID) {
		return nil, service.Errorf(service.InvalidArgument, "config gives %.80q as the id of the image", c.ID)
	}
	return &taskImage{Layers: c.Layers, Workdir: c.Workdir, ID: c.ID, User: c.User, Label: c.Label, StopSignal: c.StopSignal, Env: c.Env, Entrypoint: c.Entrypoint, Cmd: c.Cmd, byID: true}, nil
}

// checkImageOf is CheckImage.
func (r *Runner) checkImageOf(ctx context.Context, in checkImageInput) (ImageConfig, error) {
	var none ImageConfig
	if !ValidImage(in.Image) {
		return none, errImageName(in.Image)
	}
	image, err := r.imageOf(ctx, in.Image, true)
	if err != nil {
		return none, err
	}
	out := ImageConfig{Name: in.Image, ID: image.ID, Layers: image.Layers, Workdir: image.Workdir, User: image.User, Label: image.Label, StopSignal: image.StopSignal, Env: image.Env, Entrypoint: image.Entrypoint, Cmd: image.Cmd}
	if b, err := json.Marshal(out); err != nil || len(b) > maxImageConfig {
		return none, service.Errorf(service.InvalidArgument, "the config of the image %s is larger than %d bytes: give an image with a smaller one", in.Image, maxImageConfig)
	}
	if err := r.nameImage(ctx, "tag", image.ID, r.names.boundImage(image.ID)); err != nil {
		return none, service.Errorf(service.Internal, "the image %s cannot be given the name that keeps it", in.Image)
	}
	return out, nil
}

// nameImage runs "podman tag" or "podman untag", by verb, of the image of id
// with name, in a unit.
func (r *Runner) nameImage(ctx context.Context, verb, id, name string) error {
	ctx, cancel := context.WithTimeout(ctx, checkBound)
	defer cancel()
	_, err := r.Manager.Ask(ctx, r.names.once(verb), []string{r.Podman, verb, id, name})
	if err != nil {
		r.log().Error("podman did not change the names of an image", slog.String("command", verb), slog.String("image", id), slog.String("name", name), slog.Any("error", err))
	}
	return err
}

// keepImages is KeepImages. It names each image of the call before it takes a
// name away, and goes on after a failure.
func (r *Runner) keepImages(ctx context.Context, in keepImagesInput) (struct{}, error) {
	for _, id := range in.IDs {
		if !idRE.MatchString(id) {
			return struct{}{}, service.Errorf(service.InvalidArgument, "%.80q is no id of an image", id)
		}
	}
	var images []struct {
		ID       string `json:"Id"`
		RepoTags []string
	}
	if err := r.queryPodman(ctx, "/images/json", nil, &images); err != nil {
		if down := (*service.Error)(nil); errors.As(err, &down) {
			return struct{}{}, down
		}
		return struct{}{}, service.Errorf(service.Internal, "podman did not list its images")
	}
	named := map[string]bool{}
	var stale [][2]string
	for _, image := range images {
		for _, name := range image.RepoTags {
			id, ours := strings.CutPrefix(name, r.names.boundImage(""))
			switch {
			case !ours:
			case id == image.ID && slices.Contains(in.IDs, id):
				named[id] = true
			default:
				stale = append(stale, [2]string{image.ID, name})
			}
		}
	}
	var failed error
	for _, id := range in.IDs {
		if !named[id] {
			failed = errors.Join(failed, r.nameImage(ctx, "tag", id, r.names.boundImage(id)))
		}
	}
	for _, s := range stale {
		failed = errors.Join(failed, r.nameImage(ctx, "untag", s[0], s[1]))
	}
	if failed != nil {
		return struct{}{}, service.Errorf(service.Internal, "podman did not change each name of the images")
	}
	return struct{}{}, nil
}
