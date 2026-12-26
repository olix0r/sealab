package service

import (
	"regexp"
	"strings"
)

// ValidServiceName reports whether s is a service name, as
// docs/realm-contract.md, "Names", defines it: one or more parts joined by
// dots.
func ValidServiceName(s string) bool {
	for part := range strings.SplitSeq(s, ".") {
		if !ValidNamePart(part) {
			return false
		}
	}
	return true
}

// ValidNamePart reports whether s is one part of a name: an ASCII letter, and
// then ASCII letters, digits and underscores. An endpoint name is one part.
func ValidNamePart(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if letter || i > 0 && (c >= '0' && c <= '9' || c == '_') {
			continue
		}
		return false
	}
	return true
}

// label is the form of a label.
var label = regexp.MustCompile(`^[a-z]([a-z0-9-]*[a-z0-9])?$`)

// maxLabel is the most bytes of a label.
const maxLabel = 63

// ValidLabel reports whether s is a label: a lower-case letter, then
// lower-case letters, digits or -, with a letter or a digit last, of at most 63
// bytes.
func ValidLabel(s string) bool {
	return len(s) <= maxLabel && label.MatchString(s)
}

// ServedNameForm says which names ValidServedName takes, for a refusal.
const ServedNameForm = "a served name is a label, which is a lower-case letter, then lower-case letters, digits or -, with a letter or a digit last, of at most 63 bytes, or a name of the earlier form, which is parts joined by dots, each a letter and then letters, digits and underscores"

// ValidServedName reports whether s can be a name that a daemon or a task
// serves: a label, or a service name, which is the earlier form. A label has at
// most 63 bytes. A service name has no bound of its own here, and the one who
// serves it bounds the path of its socket.
func ValidServedName(s string) bool {
	return ValidLabel(s) || ValidServiceName(s)
}
