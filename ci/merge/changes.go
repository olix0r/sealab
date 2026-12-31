package main

import (
	"context"
	"strings"
)

// changesFile is the one file that the queue joins by a rule of its own.
const changesFile = "CHANGES.md"

// entries cuts the file into its head and its list of entries. An entry starts
// at a line "## ".
func entries(file string) (head, list string) {
	if strings.HasPrefix(file, "## ") {
		return "", file
	}
	i := strings.Index(file, "\n## ")
	if i < 0 {
		return file, ""
	}
	return file[:i+1], file[i+1:]
}

// addEntries puts the entries that branch adds to base above those of main. It
// does so only when the list of base is the end of the list on both sides and
// the two heads are the same, so that each entry of main stays as it is and in
// its order.
func addEntries(base, main, branch string) (string, bool) {
	_, old := entries(base)
	head, theirs := entries(main)
	ourHead, ours := entries(branch)
	added, ok := strings.CutSuffix(ours, old)
	since, kept := strings.CutSuffix(theirs, old)
	whole := func(s string) bool { return s == "" || strings.HasSuffix(s, "\n") }
	if !ok || !kept || !whole(added) || !whole(since) || head != ourHead {
		return "", false
	}
	return head + added + theirs, true
}

// joinChanges gives tree with the two lists of CHANGES.md joined, or false when
// the rule of addEntries does not hold.
func (m *mirror) joinChanges(ctx context.Context, tree, base, main, commit string) (string, bool, error) {
	var files [3]string
	for i, rev := range []string{base, main, commit} {
		// A side with no such file has nothing to join.
		out, err := m.run(ctx, "", "cat-file", "blob", rev+":"+changesFile)
		if exited(err, 128) {
			return "", false, nil
		}
		if err != nil {
			return "", false, err
		}
		files[i] = out
	}
	joined, ok := addEntries(files[0], files[1], files[2])
	if !ok {
		return "", false, nil
	}
	blob, err := m.run(ctx, joined, "hash-object", "-w", "--stdin", "--no-filters")
	if err != nil {
		return "", false, err
	}
	out, err := m.run(ctx, "", "ls-tree", "-z", tree)
	if err != nil {
		return "", false, err
	}
	var list strings.Builder
	for _, line := range nulls(out) {
		meta, name, _ := strings.Cut(line, "\t")
		if f := strings.Fields(meta); name == changesFile && len(f) == 3 {
			meta = f[0] + " blob " + strings.TrimSpace(blob)
		}
		list.WriteString(meta + "\t" + name + "\x00")
	}
	out, err = m.run(ctx, list.String(), "mktree", "-z")
	return strings.TrimSpace(out), err == nil, err
}
