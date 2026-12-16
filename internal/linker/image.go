package linker

import (
	"maps"
	"slices"

	"sealab/internal/runner"
	"sealab/internal/service"
)

// maxImages bounds the images of a realm.
const maxImages = 16

// imageEntry is an image in GET / and in Show.
type imageEntry struct {
	Image  string `json:"image" jsonschema:"The realm's word for the image: a lower-case letter, then lower-case letters, digits or -. A task of the realm gives it to Run or Spawn."`
	Source string `json:"source" jsonschema:"The full name that the word leads to, through each realm above."`
}

// resolveImages checks the images in of a realm below source, a word for each
// source as its maker gave it, and returns each word with the full name that
// it leads to. The root's realms give a full name. A realm below gives a word
// of the realm above, so a realm learns of no image that its source does not
// hold. The Linker checks the form of a full name and does not ask the host
// whether it holds the image: if the image is missing when podman starts a
// task, the task fails and Wait reports its status.
func resolveImages(source *child, in map[string]string) (map[string]string, error) {
	return resolveImagesIn(heldOf(source), in)
}

// resolveImagesIn is resolveImages against one version of the source's held
// set, nil for the root.
func resolveImagesIn(source *held, in map[string]string) (map[string]string, error) {
	if len(in) > maxImages {
		return nil, service.Errorf(service.InvalidArgument, "a realm has at most %d images", maxImages)
	}
	out := make(map[string]string, len(in))
	for word, from := range in {
		if !validNamePart(word) {
			return nil, service.Errorf(service.InvalidArgument, "%q is not the word of an image: a lower-case letter, then lower-case letters, digits or \"-\", at most %d bytes", word, maxNamePart)
		}
		switch {
		case source == nil && !runner.ValidImage(from):
			return nil, service.Errorf(service.InvalidArgument, "%q is not the full name of an image: host[:port]/path[:tag][@sha256:digest], whose host is localhost or has a dot", from)
		case source == nil:
			out[word] = from
		case !validNamePart(from):
			return nil, service.Errorf(service.InvalidArgument, "%q is not a word of the realm above: a realm below takes an image by the word of the realm above", from)
		default:
			full, ok := source.images[from]
			if !ok {
				return nil, service.Errorf(service.NotFound, "the source holds no image %s", from)
			}
			out[word] = full
		}
	}
	return out, nil
}

// shownImages returns the images of h, sorted by word.
func shownImages(h *held) []imageEntry {
	var out []imageEntry
	for _, word := range slices.Sorted(maps.Keys(h.images)) {
		out = append(out, imageEntry{Image: word, Source: h.images[word]})
	}
	return out
}
