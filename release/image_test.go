package release

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

const containerfile = "../images/release/Containerfile"

func readText(t *testing.T, path string) string {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// The base is named by its digest, and Go is that of go.mod.
func TestTheBuildImageNamesItsBaseAndItsGo(t *testing.T) {
	text := readText(t, containerfile)
	if !regexp.MustCompile(`(?m)^FROM \S+@sha256:[0-9a-f]{64}$`).MatchString(text) {
		t.Error("the base has no digest")
	}
	want := regexp.MustCompile(`(?m)^go (\S+)$`).FindStringSubmatch(readText(t, "../go.mod"))[1]
	got := regexp.MustCompile(`(?m)^ARG GO_VERSION=(\S+)$`).FindStringSubmatch(text)
	if got == nil || got[1] != want && !strings.HasPrefix(got[1], want+".") {
		t.Errorf("got the Go %q, want that of go.mod, %s", got, want)
	}
}

// The first RUN of the image ends the build while one value is FILL.
func TestTheBuildImageFailsOnAValueToFillIn(t *testing.T) {
	_, run, ok := strings.Cut(readText(t, containerfile), "\nRUN ")
	if !ok {
		t.Fatal("no RUN")
	}
	run, _, _ = strings.Cut(run, "\n")
	for value, want := range map[string]bool{"FILL": false, "20261201T000000Z": true} {
		cmd := exec.Command("/bin/sh", "-c", run)
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SNAPSHOT=" + value}
		if out, err := cmd.CombinedOutput(); (err == nil) != want {
			t.Errorf("with %s: got %v and:\n%s", value, err, out)
		}
	}
}
