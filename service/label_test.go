package service

import (
	"strings"
	"testing"
)

// A served name is a label or a service name.
func TestValidServedName(t *testing.T) {
	long := "a" + strings.Repeat("-", 61) + "b"
	for _, name := range []string{"apple-press", "a-b-c", "v1", "a", long, "Echo", "a_b", "web.api", strings.Repeat("x", 84)} {
		if !ValidServedName(name) {
			t.Errorf("%q is refused", name)
		}
	}
	for _, name := range []string{"", "a-" + strings.Repeat("b", 62), "a-", "-a", "1a", "A-b", "a-B", "a_b-c", "a.b-c", "a b", "a/b", "a\n", "é-a"} {
		if ValidServedName(name) {
			t.Errorf("%q is taken", name)
		}
	}
}

// A label is a served name of no dot and no underscore.
func TestValidLabel(t *testing.T) {
	for _, s := range []string{"a", "a-b-1", "a" + strings.Repeat("b", 62)} {
		if !ValidLabel(s) {
			t.Errorf("%q is refused", s)
		}
	}
	for _, s := range []string{"", "a" + strings.Repeat("b", 63), "a-", "1a", "A", "a.b", "a_b", "Echo"} {
		if ValidLabel(s) {
			t.Errorf("%q is taken", s)
		}
	}
}
