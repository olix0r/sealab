package cli

import (
	"strings"
	"testing"
)

// realm bind REALM of a path that leads nowhere gives the Linker's answer, which
// names the missing part: the path is read in REALM, not in the realm above it.
func TestRealmBindOfAPathNamesTheMissingPart(t *testing.T) {
	h, _ := servedHost(t)
	h.must(t, "realm", "new", "svc", "--image", "runs", "--bind", "/sealab.task", "--bind", "/sealab.realm")
	h.must(t, "realm", "new", "svc/bsky", "--image", "runs", "--bind", "/sealab.task", "--bind", "/sealab.realm")
	h.must(t, "realm", "new", "svc/bsky/read", "--image", "runs", "--bind", "/sealab.task")
	h.must(t, "daemon", "new", "api", "--realm", "svc/bsky/read", "--serve", "api", "runs")
	for source, says := range map[string]string{
		"bsky/gone/api":     "the realm bsky has no realm gone below it",
		"bsky/read/missing": "the realm bsky/read holds no served name missing",
		"gone/api":          "the realm has no realm gone below it",
	} {
		code, out, errb := h.sealab("realm", "bind", "svc", "--bind", "/x=./"+source)
		if code != 1 || !strings.Contains(errb, "not_found") || !strings.Contains(errb, says) {
			t.Errorf("realm bind svc --bind /x=./%s: exit %d, %q%q, want %q", source, code, out, errb, says)
		}
	}
}
