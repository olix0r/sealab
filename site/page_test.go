package site

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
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
