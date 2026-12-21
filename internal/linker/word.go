package linker

import (
	"maps"
	"slices"
	"strings"

	"sealab/internal/runner"
	"sealab/internal/service"
)

// wordKind is a kind of thing that a realm holds by a word: a map from each
// word to its source. The source of a realm directly below the root is the
// host's, and any other is a word of the realm above.
type wordKind struct {
	// a, one and many name the kind in a refusal, as "an image", "image"
	// and "images".
	a, one, many string
	// max bounds the words of a realm.
	max int
	// valid reports whether a source is one of the host's, and form says
	// what such a source is.
	valid func(string) bool
	form  string
}

var (
	imageKind = wordKind{a: "an image", one: "image", many: "images", max: maxImages, valid: runner.ValidImage,
		form: "the full name of an image: host[:port]/path[:tag][@sha256:digest], whose host is localhost or has a dot"}
	networkKind = wordKind{a: "a network", one: "network", many: "networks", max: maxNetworks, valid: runner.ValidNetwork,
		form: "a network of the host: " + runner.NetworkRule}
	deviceKind = wordKind{a: "a device", one: "device", many: "devices", max: maxDevices, valid: runner.ValidDevice,
		form: "a device of the host: " + runner.DeviceRule}
)

// heldWords are what a realm holds by words, each word with the host's source that
// it leads to. They are no names.
type heldWords struct{ images, networks, devices map[string]string }

// resolveWords checks the words of the record r of a realm below source, each
// with the source that its maker gave, and returns each with the source of the
// host that it leads to. A realm below another gives a word of the realm above,
// so it learns of no source that the realm above does not hold. The Linker
// checks the form of the host's source and does not ask whether the host has
// it: if it is missing when podman starts a task, the task fails and Wait
// reports its status.
func resolveWords(source *child, r record) (heldWords, error) {
	return resolveWordsIn(heldOf(source), r)
}

// resolveWordsIn is resolveWords against one version of the source's held set,
// nil for the root.
func resolveWordsIn(source *held, r record) (w heldWords, err error) {
	var above heldWords
	if source != nil {
		above = source.heldWords
	}
	if w.images, err = imageKind.resolve(source == nil, above.images, r.Images); err == nil {
		w.networks, err = networkKind.resolve(source == nil, above.networks, r.Networks)
	}
	if err == nil {
		w.devices, err = deviceKind.resolve(source == nil, above.devices, r.Devices)
	}
	return w, err
}

// resolve returns each word of in with the source of the host that it leads to:
// its own source for a realm directly below the root, and else what the word of
// above that it gives leads to.
func (k wordKind) resolve(root bool, above, in map[string]string) (map[string]string, error) {
	if len(in) > k.max {
		return nil, service.Errorf(service.InvalidArgument, "a realm has at most %d %s", k.max, k.many)
	}
	out := make(map[string]string, len(in))
	for word, from := range in {
		if !validNamePart(word) {
			return nil, service.Errorf(service.InvalidArgument, "%q is not the word of %s: a lower-case letter, then lower-case letters, digits or \"-\", at most %d bytes", word, k.a, maxNamePart)
		}
		switch {
		case root && !k.valid(from):
			return nil, service.Errorf(service.InvalidArgument, "%q is not %s", from, k.form)
		case root:
			out[word] = from
		case !validNamePart(from):
			return nil, service.Errorf(service.InvalidArgument, "%q is not a word of the realm above: a realm below takes %s by the word of the realm above", from, k.a)
		default:
			full, ok := above[from]
			if !ok {
				return nil, service.Errorf(service.NotFound, "the source holds no %s %s", k.one, from)
			}
			out[word] = full
		}
	}
	return out, nil
}

// lead returns the source of the host that the word of a task or a daemon leads
// to in held, the words of its realm, or the refusal, which lists them.
func (k wordKind) lead(held map[string]string, word string) (string, error) {
	if full, ok := held[word]; ok {
		return full, nil
	}
	list := "none"
	if len(held) > 0 {
		list = strings.Join(slices.Sorted(maps.Keys(held)), ", ")
	}
	if !validNamePart(word) {
		return "", service.Errorf(service.InvalidArgument, "%.256q is no word of the realm's %s; its %s: %s", word, k.many, k.many, list)
	}
	return "", service.Errorf(service.NotFound, "the realm holds no %s %s; its %s: %s", k.one, word, k.many, list)
}

// use returns the network and the devices of the host that the words of a task
// or a daemon lead to: no network for no word, and each device once, in the
// order of the words.
func (w heldWords) use(network string, devices []string) (string, []string, error) {
	var net string
	var err error
	if network != "" {
		if net, err = networkKind.lead(w.networks, network); err != nil {
			return "", nil, err
		}
	}
	var out []string
	for i, word := range devices {
		if slices.Contains(devices[:i], word) {
			return "", nil, service.Errorf(service.InvalidArgument, "devices gives the word %s twice", word)
		}
		source, err := deviceKind.lead(w.devices, word)
		if err != nil {
			return "", nil, err
		}
		if !slices.Contains(out, source) {
			out = append(out, source)
		}
	}
	return net, out, nil
}
