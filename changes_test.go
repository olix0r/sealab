package sealab

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// The most lines of an entry below its heading, blank lines apart.
const entryLines = 25

var heading = regexp.MustCompile(`^## (\d{4}-\d{2}-\d{2}): (\S.*)$`)

// faults gives each way in which text lacks the form of CHANGES.md. An entry
// is a line "## DATE: NAME" and its parts, in the order of partNames. The
// newest entry is first, two entries may have one date, and no two have one
// heading, because a reader stops at a heading that they know.
func faults(text string) []string {
	partNames := []string{"New", "Do", "Stop using", "Going back"}
	var found []string
	bad := func(format string, args ...any) { found = append(found, fmt.Sprintf(format, args...)) }
	var entry, date string
	var lines, last, body int
	seen, fenced := map[string]bool{}, false
	closePart := func() {
		if last > 0 && body == 0 {
			bad("%q: the part %s is empty", entry, partNames[last-1])
		}
	}
	closeEntry := func() {
		closePart()
		if entry == "" {
			return
		}
		if last == 0 {
			bad("%q: no part", entry)
		}
		if lines > entryLines {
			bad("%q: %d lines, and %d is the most", entry, lines, entryLines)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		if !fenced && strings.HasPrefix(line, "## ") {
			closeEntry()
			m := heading.FindStringSubmatch(line)
			if m == nil {
				bad("%q: not \"## DATE: NAME\"", line)
			} else if _, err := time.Parse(time.DateOnly, m[1]); err != nil {
				bad("%q: no date", line)
			} else {
				if date != "" && m[1] > date {
					bad("%q: newer than the entry above it", line)
				}
				date = m[1]
			}
			if seen[line] {
				bad("%q: twice", line)
			}
			seen[line] = true
			entry, lines, last, body = line, 0, 0, 0
			continue
		}
		if entry == "" || strings.TrimSpace(line) == "" {
			continue
		}
		lines++
		if name, ok := strings.CutPrefix(line, "### "); ok && !fenced {
			closePart()
			at := slices.Index(partNames, name) + 1
			switch {
			case at == 0:
				bad("%q: unknown part %q", entry, name)
			case at <= last:
				bad("%q: the part %s is twice or out of order", entry, name)
			default:
				last = at
			}
			body = 0
			continue
		}
		if last == 0 {
			bad("%q: a line before the first part: %q", entry, line)
		}
		body++
	}
	closeEntry()
	if fenced {
		bad("a fence is open at the end")
	}
	if len(seen) == 0 {
		bad("no entry")
	}
	return found
}

func TestChangesHasItsForm(t *testing.T) {
	for _, f := range faults(Changes) {
		t.Error(f)
	}
}

// The check of the form finds each fault, so a pass of CHANGES.md says
// something.
func TestTheFormOfChangesRefusesEachFault(t *testing.T) {
	entry := func(date, name string) string { return "## " + date + ": " + name + "\n\n### New\n\nText.\n\n" }
	good := "# Changes\n\n" + entry("2026-12-02", "b") + entry("2026-12-02", "c") + entry("2026-12-01", "a") +
		"## 2026-11-30: d\n\n### Do\n\n```\n## not a heading\n```\n\n### Going back\n\nText.\n"
	if f := faults(good); f != nil {
		t.Errorf("a good text has faults: %q", f)
	}
	for name, bad := range map[string]string{
		"a date out of order": entry("2026-12-01", "a") + entry("2026-12-02", "b"),
		"no date":             "## Tethers\n\n### New\n\nText.\n",
		"a date that is none": entry("2026-13-01", "a"),
		"one heading twice":   entry("2026-12-01", "a") + entry("2026-12-01", "a"),
		"an unknown part":     "## 2026-12-01: a\n\n### Notes\n\nText.\n",
		"a part twice":        "## 2026-12-01: a\n\n### Do\n\nText.\n\n### Do\n\nText.\n",
		"parts out of order":  "## 2026-12-01: a\n\n### Do\n\nText.\n\n### New\n\nText.\n",
		"an empty part":       "## 2026-12-01: a\n\n### New\n\n### Do\n\nText.\n",
		"an empty last part":  "## 2026-12-01: a\n\n### New\n",
		"no part":             "## 2026-12-01: a\n\n",
		"text with no part":   "## 2026-12-01: a\n\nText.\n\n### New\n\nText.\n",
		"a long entry":        "## 2026-12-01: a\n\n### New\n\n" + strings.Repeat("Text.\n", entryLines),
		"an open fence":       "## 2026-12-01: a\n\n### New\n\n```\n",
		"no entry":            "# Changes\n",
	} {
		if faults(bad) == nil {
			t.Errorf("%s: no fault", name)
		}
	}
}

// The head of the file gives a reader the two commands, and what to do with a
// binary that has no such topic.
func TestTheHeadOfChangesSaysWhereToBegin(t *testing.T) {
	head, _, _ := strings.Cut(Changes, "\n## ")
	for _, s := range []string{
		"sealab skill changes | grep -m1 '^## '",
		"bin/sealab skill changes",
		"nix run --inputs-from . sealab -- skill changes",
		"Ask the installed binary before the build",
		"read every entry",
		"An update without Nix has these steps",
	} {
		if !strings.Contains(head, s) {
			t.Errorf("the head lacks %q", s)
		}
	}
}
