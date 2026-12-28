package service

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

// The sealab-tether of an attached task reads and writes the frames of this
// package, and its reference states their kinds and their bound.
func TestTheReferenceOfTheTetherStatesTheFramesOfAnAttachedTask(t *testing.T) {
	text, err := os.ReadFile("../tether/docs/reference.md")
	if err != nil {
		t.Fatal(err)
	}
	if MaxFrame%(1<<20) != 0 {
		t.Fatalf("MaxFrame is %d, and the reference states whole MiB", MaxFrame)
	}
	for _, row := range []string{
		fmt.Sprintf("| %d | the tether | bytes of standard output,", FrameOutput),
		fmt.Sprintf("| %d | the tether | bytes of standard error,", FrameLog),
		fmt.Sprintf("| %d | the caller | bytes of standard input, at most %d MiB;", FrameInput, MaxFrame>>20),
	} {
		if !strings.Contains(string(text), row) {
			t.Errorf("the reference lacks the row: %s", row)
		}
	}
}
