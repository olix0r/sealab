package sealab

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The source of the Nix build holds each file that the top package embeds, or
// that build fails.
func TestTheNixSourceHoldsEachFileThatTheBinaryEmbeds(t *testing.T) {
	nix, err := os.ReadFile("nix/packages.nix")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"changes.go", "units.go"} {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(nix), "../"+file+"\n") {
			t.Errorf("nix/packages.nix lacks %s", file)
		}
		for _, m := range regexp.MustCompile(`(?m)^\s*//go:embed (\S+)$`).FindAllStringSubmatch(string(src), -1) {
			if !strings.Contains(string(nix), "../"+m[1]+"\n") {
				t.Errorf("nix/packages.nix lacks %s", m[1])
			}
		}
	}
}
