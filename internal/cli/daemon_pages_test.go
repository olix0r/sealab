package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Each block of a page that makes a volume, a realm and a daemon that serves
// runs, line by line, against a Linker, and the root then reaches the server's
// name. The parse of each command alone misses an image word, a volume or a
// served name that no line before gave.
func TestTheBlocksThatMakeAServiceADaemonRun(t *testing.T) {
	// The stand-in for the Runner ends no program, so "task run" would wait.
	line := regexp.MustCompile(`(?m)^ *(?:bin/)?(sealab (?:realm|volume|daemon) [^#\n]+)`)
	home := regexp.MustCompile(`--dir \S+`)
	root := regexp.MustCompile(`--bind (/[a-z.]+)=\./`)
	for page, least := range map[string]int{
		"site/install.md": 1, "docs/reference/inference.md": 5,
		"docs/reference/install.md": 1, "docs/reference/services.md": 1, "docs/reference/git.md": 1,
	} {
		text, err := os.ReadFile("../../" + page)
		if err != nil {
			t.Fatal(err)
		}
		ran := 0
		for i, block := range strings.Split(string(text), "```") {
			if i%2 == 0 || !strings.Contains(block, "volume new") || !strings.Contains(block, "--serve ") {
				continue
			}
			ran++
			h := startTestHost(t, true)
			// The page's reader has the images and the volume of an earlier page.
			h.must(t, "realm", "bind", "--image", "base=localhost/sealab-base:dev", "--image", "work=localhost/sealab-work:dev")
			h.must(t, "volume", "new", "src")
			block = strings.ReplaceAll(block, "\\\n", "")
			for _, m := range line.FindAllStringSubmatch(block, -1) {
				dir := filepath.Join(t.TempDir(), "secret")
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				words := shellWords(t, strings.ReplaceAll(home.ReplaceAllString(m[1], "--dir "+dir), ":$V", ":1"))
				if code, _, errb := h.sealab(words[1:]...); code != 0 {
					t.Fatalf("%s: %s: exit %d, %s", page, m[1], code, errb)
				}
			}
			for _, m := range root.FindAllStringSubmatch(block, -1) {
				if out := h.must(t, "realm", "explain", m[1]); !strings.Contains(out, "daemon") {
					t.Errorf("%s: %s leads to no daemon:\n%s", page, m[1], out)
				}
			}
		}
		if ran < least {
			t.Errorf("%s has %d blocks that make a service a daemon, want %d or more", page, ran, least)
		}
	}
}
