package sealab

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The most lines of an entry below its heading, blank lines apart.
const entryLines = 25

var (
	heading        = regexp.MustCompile(`^## (\d{4}-\d{2}-\d{2}): (\S.*)$`)
	versionHeading = regexp.MustCompile(`^## v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-rc\.([1-9]\d*))?, (\d{4}-\d{2}-\d{2})$`)
)

// faults gives each way in which text lacks the form of CHANGES.md. An entry
// is a line "## DATE: NAME" and its parts, in the order of partNames. The
// newest entry is first, two entries may have one date, and no two have one
// heading, because a reader stops at a heading that they know. A line
// "## vMAJOR.MINOR.PATCH, DATE" among the entries has no text of its own. A
// prerelease has "-rc.N" after PATCH, and is lower than its release. A version
// is lower than each one above it, and no heading of either kind has a later
// date than one above it.
func faults(text string) []string {
	partNames := []string{"New", "Do", "Stop using", "Going back"}
	var found []string
	bad := func(format string, args ...any) { found = append(found, fmt.Sprintf(format, args...)) }
	var entry, date, under string // under is a version heading, up to the next heading
	var version []int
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
	dated := func(line, day string) {
		if _, err := time.Parse(time.DateOnly, day); err != nil {
			bad("%q: no date", line)
			return
		}
		if date != "" && day > date {
			bad("%q: newer than the heading above it", line)
		}
		date = day
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		if !fenced && strings.HasPrefix(line, "## ") {
			closeEntry()
			entry, under, lines, last, body = "", "", 0, 0, 0
			if m := versionHeading.FindStringSubmatch(line); m != nil {
				dated(line, m[5])
				// With no N, the release is above each of its prereleases.
				v := []int{0, 0, 0, math.MaxInt}
				for i := range v {
					if m[i+1] != "" {
						v[i], _ = strconv.Atoi(m[i+1])
					}
				}
				if version != nil && slices.Compare(v, version) >= 0 {
					bad("%q: not below the version above it", line)
				}
				under, version = line, v
				continue
			}
			if m := heading.FindStringSubmatch(line); m == nil {
				bad("%q: not \"## DATE: NAME\" or \"## vMAJOR.MINOR.PATCH, DATE\"", line)
			} else {
				dated(line, m[1])
			}
			if seen[line] {
				bad("%q: twice", line)
			}
			seen[line] = true
			entry = line
			continue
		}
		if under != "" && strings.TrimSpace(line) != "" {
			bad("%q: a line below a version: %q", under, line)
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
	version := func(v, date string) string { return "## " + v + ", " + date + "\n\n" }
	good := "# Changes\n\n" + version("v0.10.0", "2026-12-02") + entry("2026-12-02", "b") + entry("2026-12-02", "c") +
		version("v0.9.1", "2026-12-01") + entry("2026-12-01", "a") +
		version("v0.9.1-rc.10", "2026-12-01") + version("v0.9.1-rc.2", "2026-12-01") + version("v0.9.1-rc.1", "2026-12-01") +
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

		"a version and no entry":   version("v0.1.0", "2026-12-01"),
		"a version with a part":    version("v0.1.0", "2026-12-01") + "### New\n\nText.\n\n" + entry("2026-12-01", "a"),
		"text below a version":     version("v0.1.0", "2026-12-01") + "Text.\n\n" + entry("2026-12-01", "a"),
		"a version with no date":   "## v0.1.0\n\n" + entry("2026-12-01", "a"),
		"a version date not real":  version("v0.1.0", "2026-13-01") + entry("2026-12-01", "a"),
		"a version of two numbers": version("v0.1", "2026-12-01") + entry("2026-12-01", "a"),
		"a leading zero":           version("v0.01.0", "2026-12-01") + entry("2026-12-01", "a"),
		"a version too old":        version("v0.1.0", "2026-12-01") + entry("2026-12-02", "a"),
		"a version too new":        entry("2026-12-01", "a") + version("v0.1.0", "2026-12-02") + entry("2026-12-01", "b"),
		"a version that rises": version("v0.9.0", "2026-12-02") + entry("2026-12-02", "a") +
			version("v0.10.0", "2026-12-01") + entry("2026-12-01", "b"),
		"one version twice": version("v0.1.0", "2026-12-02") + entry("2026-12-02", "a") +
			version("v0.1.0", "2026-12-01") + entry("2026-12-01", "b"),

		"a prerelease above its release": version("v0.1.0-rc.1", "2026-12-01") + version("v0.1.0", "2026-12-01") + entry("2026-12-01", "a"),
		"a prerelease that rises":        version("v0.1.0-rc.1", "2026-12-01") + version("v0.1.0-rc.2", "2026-12-01") + entry("2026-12-01", "a"),
		"one prerelease twice":           version("v0.1.0-rc.1", "2026-12-01") + version("v0.1.0-rc.1", "2026-12-01") + entry("2026-12-01", "a"),
		"a prerelease of zero":           version("v0.1.0-rc.0", "2026-12-01") + entry("2026-12-01", "a"),
		"a prerelease with a zero first": version("v0.1.0-rc.01", "2026-12-01") + entry("2026-12-01", "a"),
		"a prerelease with no number":    version("v0.1.0-rc", "2026-12-01") + entry("2026-12-01", "a"),
		"another suffix":                 version("v0.1.0-beta.1", "2026-12-01") + entry("2026-12-01", "a"),
	} {
		if faults(bad) == nil {
			t.Errorf("%s: no fault", name)
		}
	}
}

// The head of the file gives a reader the form of a version's heading and the
// topic that has the steps of an update. The steps are in the topic alone.
func TestTheHeadOfChangesNamesTheTopicOfAnUpgrade(t *testing.T) {
	head, _, _ := strings.Cut(Changes, "\n## ")
	for _, s := range []string{"`sealab skill upgrade`", "## vMAJOR.MINOR.PATCH, DATE", "`-rc.N`", "No heading on `main` changes"} {
		if !strings.Contains(head, s) {
			t.Errorf("the head lacks %q", s)
		}
	}
	if strings.Contains(head, "systemctl") || strings.Contains(head, "```") {
		t.Errorf("the head holds steps:\n%s", head)
	}
}
