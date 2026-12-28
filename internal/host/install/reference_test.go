package install

import (
	"os"
	"strings"
	"testing"
)

// The reference of sealab-tether states the line of "--version" that an install
// asks for.
func TestTheReferenceOfTheTetherStatesTheLineOfItsVersion(t *testing.T) {
	text, err := os.ReadFile("../../../tether/docs/reference.md")
	if err != nil {
		t.Fatal(err)
	}
	_, after, found := strings.Cut(string(text), "`sealab-tether --version` prints two lines, ")
	line, _, _ := strings.Cut(after, "\n")
	if !found || !strings.HasSuffix(line, "and `"+monitorLine+"`.") {
		t.Errorf("the reference states the lines %q, and an install asks for %q", line, monitorLine)
	}
}
