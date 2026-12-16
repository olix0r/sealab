package service

import "strings"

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
