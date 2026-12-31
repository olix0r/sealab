package top

import (
	"slices"
	"strings"
	"testing"
)

// column returns the text of the column head in the line of the screen that
// holds x: from where the head starts to the next space.
func column(t *testing.T, lines []string, head, x string) string {
	t.Helper()
	at := func(s string) []rune {
		i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, s) })
		if i < 0 {
			t.Fatalf("no line holds %q:\n%s", s, strings.Join(lines, "\n"))
		}
		return []rune(lines[i])
	}
	names := at("NAME")
	i := strings.Index(string(names), head)
	if i < 0 {
		t.Fatalf("no column %s:\n%s", head, strings.Join(lines, "\n"))
	}
	text, _, _ := strings.Cut(string(at(x)[len([]rune(string(names)[:i])):]), " ")
	return text
}

// BOX marks each realm that the list puts under sandbox and each task and
// daemon of such a realm, also of one below, and no other line. DEV has the first device of
// a realm and the count of the others, which a long word does not cut off.
func TestTheTreeMarksWhatRunsUnderSandboxAndNamesTheDevicesOfARealm(t *testing.T) {
	h := &host{
		realms: `{"realms":[{"id":"rrrr0001","name":"boxed","sandbox":true},{"id":"rrrr0002","name":"boxed/inner","sandbox":true},
		 {"id":"rrrr0003","name":"plain"},
		 {"id":"rrrr0004","name":"virt","devices":[{"device":"kvm"},{"device":"tpm"}]},
		 {"id":"rrrr0005","name":"wide","devices":[{"device":"accelerator-zero"},{"device":"tpm"}]}]}`,
		tasks: `{"tasks":[{"id":"tttt0001","realm":"boxed","state":"running"},
		 {"id":"tttt0002","realm":"boxed/inner","state":"running"},{"id":"tttt0003","realm":"boxed/inner","state":"running"},
		 {"id":"tttt0004","realm":"plain","state":"running"},{"id":"tttt0005","realm":"plain","state":"running"}],
		 "daemons":[{"id":"dddd0001","name":"bot","realm":"boxed","state":"waiting"}]}`,
	}
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0005")
	lines := text(sim)
	t.Log("\n" + strings.Join(lines, "\n"))
	for x, want := range map[string]string{
		"boxed/": "▣", "inner/": "▣", "tttt0001": "▣", "tttt0002": "▣", "tttt0003": "▣", "&bot": "▣",
		"plain/": "", "tttt0004": "", "virt/": "", "wide/": "",
	} {
		if got := column(t, lines, "BOX", x); got != want {
			t.Errorf("BOX of %s is %q, want %q", x, got, want)
		}
	}
	for x, want := range map[string]string{"boxed/": "", "virt/": "kvm+1", "wide/": "accelerat…+1"} {
		if got := column(t, lines, "DEV", x); got != want {
			t.Errorf("DEV of %s is %q, want %q", x, got, want)
		}
	}
}

// In a task, the lists give no realm for a task of the caller's own realm: it
// and the caller's task take the member of the listing of the services.
func TestInATaskUnderSandboxTheTasksOfItsRealmAreMarked(t *testing.T) {
	h := &host{self: "tttt0009", selfSandbox: true, realms: `{"realms":[]}`, tasks: `{"tasks":[{"id":"tttt0001","state":"running"}]}`}
	sim, _ := screen(t, serveHost(t, h))
	wait(t, sim, "tttt0001")
	lines := text(sim)
	for _, x := range []string{"this task", "tttt0001"} {
		if got := column(t, lines, "BOX", x); got != "▣" {
			t.Errorf("BOX of %s is %q, want ▣", x, got)
		}
	}
}

// A pane that narrows drops BOX after NET and before ID.
func TestANarrowPaneDropsTheColumnsInOrder(t *testing.T) {
	var dropped []string
	gone := map[int]bool{}
	for width := 200; width > 0; width-- {
		_, shown := fitColumns([][]string{treeHead[:]}, width)
		for _, j := range slices.Backward(treeStays) {
			if !shown[j] && !gone[j] {
				gone[j], dropped = true, append(dropped, treeHead[j])
			}
		}
	}
	want := "DEV IMAGE NET BOX ID MODEL IN OUT CALLS TIME CPU MEM STATE"
	if got := strings.Join(dropped, " "); got != want {
		t.Errorf("the columns drop in the order %q, want %q", got, want)
	}
}
