package linker

import (
	"maps"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// wordKind is a kind of thing that a realm holds by a word: a map from each
// word to its source. The source of the root is the host's, and any other is a
// word of the realm above. A realm directly below the root can hold a source of
// the host too, in a record from before the root held words: see resolve.
type wordKind struct {
	// a, one and many name the kind in a refusal, as "an image", "image"
	// and "images". one is the flag of "sealab realm bind" too.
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
// it leads to, and its tethers, which have paths and no words. They are no names.
type heldWords struct{ images, networks, devices, tethers map[string]string }

// entriesByKey returns the entry of each pair of m, sorted by key.
func entriesByKey[E any](m map[string]string, entry func(key, value string) E) []E {
	var out []E
	for _, key := range slices.Sorted(maps.Keys(m)) {
		out = append(out, entry(key, m[key]))
	}
	return out
}

// wordSource returns the held set from which a realm directly below c takes its
// words: that of c, or that of the root for a nil c. A realm takes its names and
// its volumes through heldOf, which gives none for the root.
func (l *Linker) wordSource(c *child) *held {
	if c == nil {
		return l.root.held.load()
	}
	return c.held.load()
}

// extends reports whether w holds each word of old with the same source of the
// host, and each path of the tethers of old with the same text.
func (w heldWords) extends(old heldWords) bool {
	return subsetOf(old.images, w.images) && subsetOf(old.networks, w.networks) && subsetOf(old.devices, w.devices) && subsetOf(old.tethers, w.tethers)
}

// checkOffer checks the words of the root, each with a source of the host, and
// its tethers. The
// Linker checks the form of the source and does not ask whether the host has it:
// if it is missing when podman starts a task, the task fails and Wait reports
// its status. It puts each text of a tether in its stored form.
func (w *heldWords) checkOffer() error {
	err := imageKind.checkOffer(w.images)
	if err == nil {
		err = networkKind.checkOffer(w.networks)
	}
	if err == nil {
		err = deviceKind.checkOffer(w.devices)
	}
	if err == nil {
		w.tethers, err = checkTethers(w.tethers)
	}
	return err
}

func (k wordKind) checkOffer(in map[string]string) error {
	if len(in) > k.max {
		return service.Errorf(service.InvalidArgument, "the root has at most %d %s", k.max, k.many)
	}
	for word, from := range in {
		if err := k.checkWord(word); err != nil {
			return err
		}
		if err := k.checkSource(from); err != nil {
			return err
		}
	}
	return nil
}

func (k wordKind) checkWord(word string) error {
	if validNamePart(word) {
		return nil
	}
	return service.Errorf(service.InvalidArgument, "%q is not the word of %s: a lower-case letter, then lower-case letters, digits or \"-\", at most %d bytes", word, k.a, maxNamePart)
}

// checkSource refuses a source that is none of the host's.
func (k wordKind) checkSource(from string) error {
	if k.valid(from) {
		return nil
	}
	return service.Errorf(service.InvalidArgument, "%q is not %s", from, k.form)
}

// lend returns the words in, which New or Bind gives of a realm directly below
// the root, as the record of the realm holds them. w are the words of the root.
// The tethers stay as they are: a path needs no rootToken, as no text is one.
func (w heldWords) lend(in heldWords) (out heldWords, err error) {
	out.tethers = in.tethers
	if out.images, err = imageKind.lend(w.images, in.images); err == nil {
		out.networks, err = networkKind.lend(w.networks, in.networks)
	}
	if err == nil {
		out.devices, err = deviceKind.lend(w.devices, in.devices)
	}
	return out, err
}

// lend returns in with rootToken before each source, which is a word of root.
//
// Do not record the bare word: the name of a podman network has the form of a
// word, and a record from before the root held words has such a name as the
// source itself.
func (k wordKind) lend(root, in map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(in))
	for word, from := range in {
		if err := k.checkWord(word); err != nil {
			return nil, err
		}
		if _, ok := root[from]; ok {
			out[word] = rootToken + from
			continue
		}
		code := service.InvalidArgument
		if validNamePart(from) {
			code = service.NotFound
		}
		// "pasta" has the form of a word, and no other source that has it is
		// known to be one: a network of podman reads as a word that is missing.
		pasta := from == "pasta" && k.valid(from) && word != from
		// No command is needed first when a word leads to the source already.
		for _, held := range slices.Sorted(maps.Keys(root)) {
			if root[held] == from {
				return nil, service.Errorf(code, "%.256q is not a word of the root, and a realm directly below the root takes %s by such a word: the root holds it under the word %s, so give the source %s", from, k.a, held, held)
			}
		}
		if code == service.NotFound && !pasta {
			return nil, service.Errorf(code, "the root holds no %s %s: on the host, run `sealab realm bind --%s %s=SOURCE` first", k.one, from, k.one, from)
		}
		// The command must not change a word that the root holds.
		give, source := word, "SOURCE"
		if _, taken := root[word]; taken {
			give = "WORD"
		}
		if k.valid(from) {
			source = from
		}
		return nil, service.Errorf(code, "%.256q is not a word of the root, and a realm directly below the root takes %s by such a word: on the host, run `sealab realm bind --%s %s=%s` first, and then give the source %s", from, k.a, k.one, give, source, give)
	}
	return out, nil
}

// resolveWords checks the words of the record r of a realm, and returns each
// with the source of the host that it leads to. source is one version of the
// held set of the realm above, or of the root, and root says that it is the
// root's. A realm below another gives a word of the realm above, so it learns of
// no source that the realm above does not hold.
func resolveWords(source *held, root bool, r record) (w heldWords, err error) {
	if w.images, err = imageKind.resolve(root, source.images, r.Images); err == nil {
		w.networks, err = networkKind.resolve(root, source.networks, r.Networks)
	}
	if err == nil {
		w.devices, err = deviceKind.resolve(root, source.devices, r.Devices)
	}
	if err == nil {
		w.tethers, err = resolveTethers(source.tethers, r.Tethers, root)
	}
	return w, err
}

// resolve returns each word of in with the source of the host that the word of
// above that it gives leads to. With root, above are the words of the root: a
// source with rootToken is one of them, and any other is a source of the host,
// from a record from before the root held words. Such a source leads to itself.
func (k wordKind) resolve(root bool, above, in map[string]string) (map[string]string, error) {
	if len(in) > k.max {
		return nil, service.Errorf(service.InvalidArgument, "a realm has at most %d %s", k.max, k.many)
	}
	out := make(map[string]string, len(in))
	for word, from := range in {
		if err := k.checkWord(word); err != nil {
			return nil, err
		}
		if root {
			lent, ok := strings.CutPrefix(from, rootToken)
			if !ok {
				if err := k.checkSource(from); err != nil {
					return nil, err
				}
				out[word] = from
				continue
			}
			from = lent
		}
		switch {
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

// givenWord returns the word that the maker of a realm gave, from the source
// from that the record of the realm holds, or "" when from holds no such word.
// root says that the realm is directly below the root: see resolve.
func givenWord(root bool, from string) string {
	if !root {
		return from
	}
	if word, ok := strings.CutPrefix(from, rootToken); ok {
		return word
	}
	return ""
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
