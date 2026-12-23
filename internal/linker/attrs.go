package linker

import (
	"maps"
	"slices"
	"strings"

	"tangled.org/olix0r.net/sealab/service"
)

// An attribute is a grant that no task calls: a key, the dotted name of its
// owner, a "/" and one word, with a value. The Linker reads attributes, and no
// service does. A maker lends one by its key, and only one that its own realm
// holds with the same value. The root holds each attribute that the Linker
// knows. No bind of a service name lends one, and no realm sets one on itself.

const (
	// FactsAttr lets the daemons of a realm state facts of a call, such as a
	// count of tokens, in the trailer of their answers.
	FactsAttr = "sealab.telemetry/facts"
	// OldFactsName is a service name that stands for FactsAttr with the value
	// enabled, in a body, a record and a text that bind it under itself. It
	// is no name of a realm.
	OldFactsName = "sealab.telemetry.facts"
	enabled      = "enabled"
)

// knownAttrs is each attribute that the Linker knows, with its one value.
var knownAttrs = map[string]string{FactsAttr: enabled}

// errAttrNotHeld is the one answer for an attribute that the maker does not
// hold.
var errAttrNotHeld = service.Errorf(service.NotFound, "the source holds no such attribute to lend")

// TakeOldName returns copies of bind and attrs with OldFactsName, bound under
// itself, as the attribute that it stands for. A value that attrs gives for
// the attribute stays, so that a value that the Linker does not know is
// refused and not replaced.
func TakeOldName[B ~map[string]string](bind B, attrs map[string]string) (B, map[string]string) {
	if bind[OldFactsName] != OldFactsName {
		return bind, attrs
	}
	bind, out := maps.Clone(bind), map[string]string{FactsAttr: enabled}
	delete(bind, OldFactsName)
	maps.Copy(out, attrs)
	return bind, out
}

// checkAttrs refuses a key that is no key of an attribute, and a key or a value
// that the Linker does not know. It reads attrs alone, so its answer says
// nothing of what the maker holds.
func checkAttrs(attrs map[string]string) error {
	for _, key := range slices.Sorted(maps.Keys(attrs)) {
		owner, word, ok := strings.Cut(key, "/")
		value, known := knownAttrs[key]
		switch {
		case !ok || !validService(owner) || !validPart(word):
			return service.Errorf(service.InvalidArgument, "attrs gives %q, which is not the key of an attribute: the dotted name of its owner, a \"/\" and one word", key)
		case !known:
			return service.Errorf(service.InvalidArgument, "attrs gives %q, which is no attribute that the system knows", key)
		case attrs[key] != value:
			return service.Errorf(service.InvalidArgument, "attrs gives %s=%q, and its one value is %s", key, attrs[key], value)
		}
	}
	return nil
}

// lendsAttrs reports whether source, the held set of the realm of the maker,
// holds each attribute of attrs with the same value. A nil source is the root,
// which holds each attribute that the Linker knows.
func lendsAttrs(source *held, attrs map[string]string) bool {
	holds := knownAttrs
	if source != nil {
		holds = source.attrs
	}
	return subsetOf(attrs, holds)
}
