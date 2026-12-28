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
	want := "`" + monitorLine + "` and `" + callsLine + "`."
	if !found || !strings.HasSuffix(line, want) {
		t.Errorf("the reference states the lines %q, and an install asks for %s", line, want)
	}
}

// The line of the calls that an install asks for holds the version that the
// tether of this tree speaks.
func TestAnInstallAsksForTheVersionOfTheCallsOfTheTether(t *testing.T) {
	text, err := os.ReadFile("../../../tether/src/wire.rs")
	if err != nil {
		t.Fatal(err)
	}
	_, after, found := strings.Cut(string(text), "pub const CALLS_VERSION: u32 = ")
	version, _, _ := strings.Cut(after, ";")
	if want := "calls: " + version; !found || callsLine != want {
		t.Errorf("an install asks for %q, and the tether speaks %q", callsLine, want)
	}
}
