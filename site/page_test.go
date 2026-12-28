package site

import (
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/version"
)

var (
	// An arm of the loop that parses the script's arguments.
	arm = regexp.MustCompile(`(?m)^\s*(--[a-z-]+)\)`)
	// A row of the page's table of the options.
	row = regexp.MustCompile("(?m)^\\| `(--[a-z-]+)")
	// The arguments that a command of the page gives the script.
	given = regexp.MustCompile("(?:sh -s --|sh install\\.sh)([^`\n]*)")
)

func options(re *regexp.Regexp, text string) []string {
	var out []string
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	slices.Sort(out)
	return out
}

// The page's table has the options of the script, and each command of the page
// gives the script those alone.
func TestThePageNamesTheOptionsOfTheScript(t *testing.T) {
	page, err := os.ReadFile("install.md")
	if err != nil {
		t.Fatal(err)
	}
	want := options(arm, string(script(t)))
	if got := options(row, string(page)); !slices.Equal(got, want) {
		t.Errorf("the table of the page has %v, and the script %v", got, want)
	}
	commands := given.FindAllStringSubmatch(string(page), -1)
	if len(commands) == 0 {
		t.Fatal("no command of the page gives the script an argument")
	}
	for _, c := range commands {
		for _, word := range strings.Fields(c[1]) {
			if strings.HasPrefix(word, "--") && !slices.Contains(want, word) {
				t.Errorf("%q: the script has no option %s", c[0], word)
			}
		}
	}
}

// The page takes the image of a service by the version of the installed sealab:
// its line gives the word that "sealab version" prints, in a shell of POSIX.
func TestThePageTakesTheVersionOfTheInstalledSealab(t *testing.T) {
	page, err := os.ReadFile("install.md")
	if err != nil {
		t.Fatal(err)
	}
	line := regexp.MustCompile(`(?m)^V=\$\(.*\)$`).FindString(string(page))
	if line == "" {
		t.Fatal("no line of the page sets V by a command")
	}
	dir := t.TempDir()
	text := version.Build{Version: "v1.2.3-rc.4", Commit: "abc", Date: "d", Platform: "linux/amd64", BuiltBy: "release"}.Text()
	if err := os.WriteFile(dir+"/sealab", []byte("#!/bin/sh\n[ \"$*\" = version ] || exit 2\ncat <<'END'\n"+text+"END\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", line+"\nprintf %s \"$V\"")
	cmd.Env = []string{"PATH=" + dir + ":" + os.Getenv("PATH")}
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "v1.2.3-rc.4" {
		t.Errorf("%s: got %q and %v", line, out, err)
	}
}
