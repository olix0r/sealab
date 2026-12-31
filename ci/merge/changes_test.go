package main

import (
	"os"
	"strings"
	"testing"
)

// both gives a remote whose main and dev/x each changed CHANGES.md from base.
func both(t *testing.T, base, branch, main string, more map[string]string) (*harness, string) {
	h := newHarness(t)
	h.commit("main", map[string]string{"CHANGES.md": base})
	files := map[string]string{"CHANGES.md": branch}
	for name := range more {
		files[name] = "package a // branch\n"
	}
	id := h.commit("dev/x", files)
	files = map[string]string{"CHANGES.md": main}
	for name, text := range more {
		files[name] = text
	}
	h.commit("main", files)
	return h, id
}

// The entries that a branch adds to the real file go above those of main.
func TestTheEntriesOfABranchGoAboveThoseOfMain(t *testing.T) {
	data, err := os.ReadFile("../../CHANGES.md")
	if err != nil {
		t.Fatal(err)
	}
	top, entries, ok := strings.Cut(string(data), "\n## ")
	if !ok {
		t.Fatal("no entry")
	}
	top, entries = top+"\n", "## "+entries
	ours := "## 2027-01-01: of the branch\n\nB.\n\n## 2027-01-01: of the branch too\n\nB.\n\n"
	theirs := "## 2027-01-01: of main\n\nM.\n\n"
	h, id := both(t, string(data), top+ours+entries, top+theirs+entries, nil)
	if a := h.merge(mergeInput{Commit: id, Message: "x"}); a.Result != merged {
		t.Fatalf("%+v", a)
	}
	if got := h.in(h.remote, "show", "main:CHANGES.md"); got != strings.TrimSpace(top+ours+theirs+entries) {
		t.Errorf("the file starts:\n%.600s", got)
	}
}

func TestChangesThatTheRuleDoesNotHoldForAreAConflict(t *testing.T) {
	const one = "## one\n\nOne.\n"
	ours, theirs := head+"## b\n\n"+one, head+"## m\n\n"+one
	for name, c := range map[string]struct {
		branch, main string
		more         map[string]string
		files        string
	}{
		"the branch changed an entry": {branch: head + "## b\n\n## one\n\nOne!\n", main: theirs},
		"main changed an entry":       {branch: ours, main: head + "## m\n\n## one\n\nOne!\n"},
		"the heads differ":            {branch: strings.Replace(ours, "# Changes", "# Ours", 1), main: theirs},
		"an entry below the old ones": {branch: head + one + "\n## b\n", main: head + one + "\n## m\n"},
		"the old list ends a line":    {branch: head + "## b ## one\n\nOne.\n", main: theirs},
		"another file conflicts too":  {branch: ours, main: theirs, more: map[string]string{"a.go": "package a // main\n"}, files: "CHANGES.md a.go"},
	} {
		t.Run(name, func(t *testing.T) {
			h, id := both(t, head+one, c.branch, c.main, c.more)
			main := h.tip("main")
			a := h.merge(mergeInput{Commit: id, Message: "x"})
			want := c.files
			if want == "" {
				want = "CHANGES.md"
			}
			if a.Result != conflict || strings.Join(a.Files, " ") != want || h.tip("main") != main {
				t.Errorf("%+v", a)
			}
		})
	}
}
