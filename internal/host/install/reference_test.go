package install

import (
	"os"
	"strings"
	"testing"
)

// The reference of sealab-tether states the lines of "--version" that an install
// asks for.
func TestTheReferenceOfTheTetherStatesTheLinesOfItsVersion(t *testing.T) {
	text, err := os.ReadFile("../../../tether/docs/reference.md")
	if err != nil {
		t.Fatal(err)
	}
	_, after, found := strings.Cut(string(text), "`sealab-tether --version` prints three lines, ")
	line, _, _ := strings.Cut(after, "\n")
	want := "`" + monitorLine + "` and `" + handedLine + "`."
	if !found || !strings.HasSuffix(line, want) {
		t.Errorf("the reference states the lines %q, and an install asks for %s", line, want)
	}
}
