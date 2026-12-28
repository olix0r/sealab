package cli

import (
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/version"
)

// A text in the form of CHANGES.md, with one version between its entries.
const upgradeChanges = "# Changes\n\nThe head.\n\n" +
	"## 2026-12-03: c\n\n### Do\n\nDo c.\n\n" +
	"## 2026-12-02: b\n\n### New\n\nB.\n\n" +
	"## v0.2.0, 2026-12-02\n\n" +
	"## 2026-12-01: a\n\n### New\n\nA.\n"

var ownBuild = version.Build{Version: "v0.2.1-0.20261203000000-aaaaaaaaaaaa", Commit: "aaaa"}

func TestTheUpgradeTopicGivesTheEntriesNewerThanAReleaseThatRuns(t *testing.T) {
	got := upgradeEntries(&version.Build{Version: "v0.2.0", Commit: "bbbb"}, nil, ownBuild, upgradeChanges)
	for _, s := range []string{"v0.2.0", "## 2026-12-03: c", "## 2026-12-02: b"} {
		if !strings.Contains(got, s) {
			t.Errorf("the entries lack %q:\n%s", s, got)
		}
	}
	for _, s := range []string{"The head.", "## 2026-12-01: a", "cannot know"} {
		if strings.Contains(got, s) {
			t.Errorf("the entries hold %q:\n%s", s, got)
		}
	}
}

// A version is the whole of its heading up to the comma, so a release, its
// prereleases and two numbers that start alike are all apart.
func TestTheUpgradeTopicFindsTheHeadingOfAPrereleaseThatRuns(t *testing.T) {
	const (
		release = "## v0.2.0, 2026-12-04\n\n"
		rc10    = "## v0.2.0-rc.10, 2026-12-03\n\n"
		rc1     = "## v0.2.0-rc.1, 2026-12-02\n\n"
		all     = "# Changes\n\n## 2026-12-05: d\n\n" + release + "## 2026-12-04: c\n\n" + rc10 + "## 2026-12-03: b\n\n" + rc1 + "## 2026-12-01: a\n"
	)
	entries := []string{"## 2026-12-05: d", "## 2026-12-04: c", "## 2026-12-03: b", "## 2026-12-01: a"}
	for run, newer := range map[string]int{"v0.2.0": 1, "v0.2.0-rc.10": 2, "v0.2.0-rc.1": 3} {
		got := upgradeEntries(&version.Build{Version: run, Commit: "bbbb"}, nil, ownBuild, all)
		for i, e := range entries {
			if strings.Contains(got, e) != (i < newer) {
				t.Errorf("%s: %q:\n%s", run, e, got)
			}
		}
	}
	for run, heading := range map[string]string{"v0.2.0": rc1, "v0.2.0-rc.1": release, "v0.2.0-rc.2": rc10} {
		got := upgradeEntries(&version.Build{Version: run, Commit: "bbbb"}, nil, ownBuild, "# Changes\n\n"+heading+"## 2026-12-01: a\n")
		if !strings.Contains(got, "cannot know") {
			t.Errorf("%s with %q:\n%s", run, heading, got)
		}
	}
}

func TestTheUpgradeTopicLeavesOutNoEntryWhenItCannotKnow(t *testing.T) {
	for name, c := range map[string]struct {
		run *version.Build
		err error
	}{
		"between two commits":     {run: &version.Build{Version: "v0.2.1-0.20261202000000-bbbbbbbbbbbb", Commit: "bbbb"}},
		"a build of Nix":          {run: &version.Build{Version: "v0.2.0-unstable-2026-12-02", Commit: "bbbb"}},
		"a version with no entry": {run: &version.Build{Version: "v0.3.0", Commit: "bbbb"}},
		"the same commit changed": {run: &version.Build{Commit: "aaaa", Modified: true}},
		"no build":                {run: &version.Build{}},
		"no Linker":               {err: errors.New("cannot reach the socket")},
	} {
		got := upgradeEntries(c.run, c.err, ownBuild, upgradeChanges)
		for _, s := range []string{"cannot know", "## 2026-12-03: c", "## 2026-12-02: b", "## v0.2.0, 2026-12-02", "## 2026-12-01: a"} {
			if !strings.Contains(got, s) {
				t.Errorf("%s: the entries lack %q:\n%s", name, s, got)
			}
		}
		if c.err != nil && !strings.Contains(got, c.err.Error()) {
			t.Errorf("%s: the entries do not say why:\n%s", name, got)
		}
		commit := "COMMIT"
		if c.run != nil && c.run.Commit != "" {
			commit = c.run.Commit
		}
		if !strings.Contains(got, "git show "+commit+":CHANGES.md") {
			t.Errorf("%s: the entries do not say how to read the file of the commit:\n%s", name, got)
		}
	}
}

func TestTheUpgradeTopicSaysWhenItsOwnBuildRuns(t *testing.T) {
	run := ownBuild
	got := upgradeEntries(&run, nil, ownBuild, upgradeChanges)
	if !strings.Contains(got, "no entry is newer") || strings.Contains(got, "## 2026-12-0") {
		t.Errorf("the entries:\n%s", got)
	}
}

// The topic asks the Linker that runs, at its socket.
func TestSkillUpgradeAsksTheLinkerWhichVersionRuns(t *testing.T) {
	h := newTestHost(t)
	changes, err := os.ReadFile("../../CHANGES.md")
	if err != nil {
		t.Fatal(err)
	}
	code, out, errb := h.sealab("skill", "upgrade")
	_, newest, _ := strings.Cut(string(changes), "\n## ")
	newest, _, _ = strings.Cut(newest, "\n")
	if code != 0 || errb != "" || !strings.Contains(out, "The Linker that runs is version ") || !strings.Contains(out, "## "+newest) {
		t.Errorf("exit %d, stderr %q:\n%s", code, errb, out)
	}
	// With no Linker, the topic still gives its steps and every entry.
	code, out, errb = sealabAt("/nowhere/sealab.sock", "skill", "upgrade")
	if code != 0 || errb != "" || !strings.Contains(out, "## With Nix") || !strings.Contains(out, "cannot reach the socket") || !strings.Contains(out, "## "+newest) {
		t.Errorf("with no Linker: exit %d, stderr %q:\n%s", code, errb, out)
	}
}

// A Linker with no /sys/version answers not_found, which says nothing to a
// reader of the topic.
func TestSkillUpgradeSaysThatTheLinkerHasNoVersion(t *testing.T) {
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(404)
		io.WriteString(w, `{"code":"not_found","message":"not found"}`+"\n")
	}))
	code, out, errb := sealabAt(sock, "skill", "upgrade")
	for _, s := range []string{"cannot know which entries are newer", "has no /sys/version", "older than /sys/version"} {
		if !strings.Contains(out, s) {
			t.Errorf("exit %d, stderr %q: the topic lacks %q:\n%s", code, errb, s, out)
		}
	}
	if strings.Contains(out, "not_found: not found") {
		t.Errorf("the topic holds the answer of the Linker:\n%s", out)
	}
}

// A text in the form of CHANGES.md with a fenced line that looks like the
// heading of an entry, and a list that lacks the entry in the middle.
const (
	fencedChanges = "# Changes\n\n" +
		"## 2026-12-03: c\n\n### Do\n\n```\n## 2026-12-09: in a fence\n```\n\n" +
		"## 2026-12-02: b\n\n### New\n\nB.\n\n" +
		"## v0.2.0, 2026-12-02\n\n" +
		"## 2026-12-01: a\n\n### New\n\nA.\n"
	listOfB = "## 2026-12-02: b\n\n### New\n\nB.\n"
)

// The entries that a list lacks are those whose headings it lacks, wherever
// they stand. The heading of a version is no entry, and a line in a fence is
// no heading.
func TestUpgradeDashGivesEachEntryThatTheListLacksInTheOrderOfTheFile(t *testing.T) {
	got, err := upgradeLacked(listOfB, fencedChanges)
	if err != nil {
		t.Fatal(err)
	}
	_, entries, _ := strings.Cut(got, "\n\n## ")
	want := "2026-12-03: c\n\n### Do\n\n```\n## 2026-12-09: in a fence\n```\n\n## 2026-12-01: a\n\n### New\n\nA.\n"
	if entries != want || !strings.Contains(got, "Your list lacks 2 entries of this binary.") || strings.Contains(got, "step back, or another branch") {
		t.Errorf("the entries:\n%s", got)
	}
}

// A list with an entry that the binary lacks comes from a newer build, or from
// another branch, and its heading is another program's text.
func TestUpgradeDashSaysThatTheListHoldsAnEntryThatItLacks(t *testing.T) {
	got, err := upgradeLacked("## 2026-12-09: \x1b[2Jz\n\n"+fencedChanges, fencedChanges)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"Your list lacks no entry of this binary.", "Your list holds 1 entry that this binary lacks: that is a step back, or another branch.", "- 2026-12-09: "} {
		if !strings.Contains(got, s) {
			t.Errorf("the answer lacks %q:\n%q", s, got)
		}
	}
	if strings.Contains(got, "\x1b") {
		t.Errorf("the answer holds a control character:\n%q", got)
	}
}

// upgradeDash runs "sealab skill upgrade -" with stdin, at a Linker that nothing may
// ask.
func upgradeDash(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	sock := unixListen(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("the topic asked the Linker for %s", r.URL.Path)
	}))
	return runInAt(sock, stdin, append([]string{"skill", "upgrade", "-"}, args...)...)
}

// The installed binary's list lacks an entry in the middle, as after a merge
// of two branches: the command prints the steps and that entry.
func TestSkillUpgradeDashPrintsAnEntryInTheMiddleThatTheListLacks(t *testing.T) {
	_, changes, _ := run("skill", "changes")
	parts := strings.Split(changes, "\n## ")
	// The entry in the middle is the second dated heading after the first: a
	// heading of a version names no entry.
	i, dated := 0, 0
	for i = 1; i < len(parts); i++ {
		if strings.HasPrefix(parts[i], "20") {
			if dated++; dated == 3 {
				break
			}
		}
	}
	missed, _, _ := strings.Cut(parts[i], "\n")
	old := strings.Join(append(parts[:i:i], parts[i+1:]...), "\n## ")
	code, out, errb := upgradeDash(t, old)
	if code != 0 || errb != "" || !strings.HasPrefix(out, upgradeSteps) || !strings.Contains(out, "Your list lacks 1 entry of this binary.") {
		t.Fatalf("exit %d, stderr %q:\n%s", code, errb, out)
	}
	_, entries, _ := strings.Cut(strings.TrimPrefix(out, upgradeSteps), "\n\n## ")
	if heading, _, _ := strings.Cut(entries, "\n"); heading != missed || strings.Contains(entries, "\n## 20") {
		t.Errorf("the entries are not %q alone:\n%s", missed, entries)
	}
}

// A text with no heading of an entry is no list, so the command says what it
// wants, and never that no entry is newer.
func TestSkillUpgradeDashRefusesATextWithNoEntry(t *testing.T) {
	for name, stdin := range map[string]string{
		"empty":            "",
		"an error":         "sealab: invalid_argument: no topic\n",
		"a version alone":  "## v0.2.0, 2026-12-02\n",
		"a fenced heading": "```\n## 2026-12-01: a\n```\n",
	} {
		code, out, errb := upgradeDash(t, stdin)
		if code != 2 || out != "" || !strings.Contains(errb, "`sealab skill changes`") || !strings.Contains(errb, "no heading of an entry") {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", name, code, out, errb)
		}
	}
}

// The argument "-" is the only one, and help after it is help.
func TestSkillUpgradeTakesNoArgumentButDash(t *testing.T) {
	code, out, errb := run("skill", "upgrade", "FILE")
	wantRefusal(t, "skill upgrade FILE", code, out, errb, 2, "invalid_argument: skill upgrade takes no argument but -", "")
	code, out, errb = upgradeDash(t, listOfB, "FILE")
	wantRefusal(t, "skill upgrade - FILE", code, out, errb, 2, "invalid_argument: skill upgrade takes no argument but -", "")
	if code, out, errb := upgradeDash(t, "", "--help"); code != 0 || out != skillHelp || errb != "" {
		t.Errorf("skill upgrade - --help: exit %d, %q, %q", code, out, errb)
	}
	if !strings.Contains(skillHelp, "sealab skill upgrade -\n") {
		t.Errorf("the help of skill:\n%s", skillHelp)
	}
}

// Without "-", the topic still guesses by the order of the file, so before the
// entries it gives the exact way.
func TestTheUpgradeTopicGivesTheExactWayBeforeItsEntries(t *testing.T) {
	for name, c := range map[string]struct {
		run *version.Build
		err error
	}{
		"a release":                 {run: &version.Build{Version: "v0.2.0", Commit: "bbbb"}},
		"a release with none above": {run: &version.Build{Version: "v0.3.0", Commit: "bbbb"}},
		"between two commits":       {run: &version.Build{Version: "v0.2.1-0.20261202000000-bbbbbbbbbbbb", Commit: "bbbb"}},
		"no Linker":                 {err: errors.New("cannot reach the socket")},
	} {
		changes := upgradeChanges
		if name == "a release with none above" {
			changes = "# Changes\n\n## v0.3.0, 2026-12-04\n\n## 2026-12-01: a\n"
		}
		got := upgradeEntries(c.run, c.err, ownBuild, changes)
		before, _, _ := strings.Cut(got, "\n## 2026-")
		for _, s := range []string{"The exact way is `-`", "`sealab skill changes | nix run --inputs-from . sealab#sealab -- skill upgrade -`", "`bin/sealab skill upgrade - < FILE`", "`sealab skill changes > FILE`"} {
			if !strings.Contains(before, s) {
				t.Errorf("%s: before the entries, the topic lacks %q:\n%s", name, s, got)
			}
		}
	}
}

// The steps hold what an agent must not miss, and each command that they give
// is a command.
func TestTheUpgradeTopicGivesTheStepsNixFirst(t *testing.T) {
	text, ok := guideTopic("upgrade")
	if !ok {
		t.Fatal("no topic upgrade")
	}
	at := 0
	for _, s := range []string{
		"get the new one, and ask that one",
		"`sealab skill changes > FILE`",
		"ask your user before you change",
		"`sealab task list`",
		"## With Nix",
		"`nix flake update sealab`",
		"`sealab skill changes | nix run --inputs-from . sealab#sealab -- skill upgrade -`",
		"Do the Do parts",
		"Switch",
		"the switch runs `sealab linker --check`",
		"`systemctl --user is-active sealab-apply`",
		`6. Do "The daemons"`,
		"the older binary's list in FILE",
		"old `flake.lock`",
		"## By hand",
		"`sealab skill changes > FILE`",
		"`git fetch --tags`",
		"`git checkout VERSION`",
		"`CGO_ENABLED=0 go build -o bin/sealab ./cmd/sealab`",
		"`bin/sealab skill upgrade - < FILE`",
		"`bin/sealab linker --check`",
		"with the Linker that runs",
		"`command -v sealab`",
		"a copy, and no link to `bin/sealab`",
		"`git diff --stat OLD HEAD -- tether`",
		"`cargo install --locked --path tether`",
		"`go build` and `cp` too",
		"`bin/sealab realm show`",
		"`grep -h ^Image= ~/.config/containers/systemd/*.container`",
		"An image that you pulled is not yours to build",
		"to a new file, and compare",
		"`MemoryMax=`",
		`11. Do "The daemons"`,
		"### A step back",
		"the older binary's list in FILE",
		"## The daemons",
		"podman ps -q --filter name=sealab-task-",
		"`sealab task list`",
		"and no other",
		"serves others first",
		"`sealab daemon stop NAME --realm REALM`",
		"`--cron`",
	} {
		i := strings.Index(text[at:], s)
		if i < 0 {
			t.Fatalf("the steps lack %q after byte %d:\n%s", s, at, text)
		}
		at += i
	}
	for _, m := range regexp.MustCompile("`(sealab [^`]*)`").FindAllStringSubmatch(text, -1) {
		wantACommand(t, m[1])
	}
}

// A switch leaves the task of a daemon on its old image, as a restart by hand
// does, so both ways and the step back of each lead to one step on the daemons,
// which stands below both.
func TestTheUpgradeTopicLeadsBothWaysToOneStepOnTheDaemons(t *testing.T) {
	_, ways, _ := strings.Cut(upgradeSteps, "\n## With Nix\n")
	nix, ways, _ := strings.Cut(ways, "\n## By hand\n")
	hand, daemons, found := strings.Cut(ways, "\n## The daemons\n")
	if !found {
		t.Fatalf("no part on the daemons below the ways:\n%s", upgradeSteps)
	}
	nixForward, nixBack, _ := strings.Cut(nix, "\nA step back")
	for name, part := range map[string]string{"with Nix": nixForward, "a step back with Nix": nixBack, "by hand": hand} {
		if !strings.Contains(part, `"The daemons"`) {
			t.Errorf("%s: nothing leads to the step on the daemons:\n%s", name, part)
		}
	}
	// The switch does not wait for the images, and before they are loaded the
	// step on the daemons finds none to start again.
	if wait, _, found := strings.Cut(nixBack, `"The daemons"`); !found || !strings.Contains(wait, "do step 5") {
		t.Errorf("a step back with Nix: it does not wait for the images before the step on the daemons:\n%s", nixBack)
	}
	for _, s := range []string{"podman ps -q --filter name=sealab-task-", "`sealab daemon stop ", "`sealab daemon start ", "`--cron`"} {
		if !strings.Contains(daemons, s) || strings.Count(upgradeSteps, s) != 1 {
			t.Errorf("%q does not stand once, in the part on the daemons", s)
		}
	}
}

// The topic gives the build of sealab-tether with the command of the document
// that it names.
func TestTheUpgradeTopicBuildsTheTetherAsTheDocumentDoes(t *testing.T) {
	doc, err := os.ReadFile("../../docs/reference/install.md")
	if err != nil {
		t.Fatal(err)
	}
	_, install, _ := strings.Cut(string(doc), "\n## Install\n")
	install, _, _ = strings.Cut(install, "\n### ")
	m := regexp.MustCompile("`(cargo [^`]*)`").FindStringSubmatch(upgradeSteps)
	if m == nil || !strings.Contains(install, "\n"+m[1]+"\n") {
		t.Errorf("the command %q is not in the part Install:\n%s", m, install)
	}
}

// The topic sends a reader to "The images" for all the commands of each image.
// bridge.md holds none of those of the bridge image, so that part names the
// Containerfile whose head holds them.
func TestTheImagesLeadToTheCommandsOfTheBridgeImage(t *testing.T) {
	doc, err := os.ReadFile("../../docs/reference/install.md")
	if err != nil {
		t.Fatal(err)
	}
	_, images, _ := strings.Cut(string(doc), "\n### The images\n")
	images, _, _ = strings.Cut(images, "\n### ")
	const file = "images/bridge/Containerfile"
	if !strings.Contains(images, "the comment at the head of `"+file+"` gives its commands") {
		t.Errorf("the part The images does not lead to %s:\n%s", file, images)
	}
	containerfile, err := os.ReadFile("../../" + file)
	if err != nil {
		t.Fatal(err)
	}
	head, _, _ := strings.Cut(string(containerfile), "\nFROM ")
	for _, s := range []string{"cargo build ", "\n#   cp ", "\n#   podman build "} {
		if !strings.Contains(head, s) {
			t.Errorf("the head of %s lacks %q:\n%s", file, s, head)
		}
	}
}

// "git pull" fails in a checkout of a tag or a commit, and cannot go to an older
// commit.
func TestAnUpdateTakesAVersionWithNoGitPull(t *testing.T) {
	doc, err := os.ReadFile("../../docs/reference/install.md")
	if err != nil {
		t.Fatal(err)
	}
	_, update, _ := strings.Cut(string(doc), "\n## Update an install\n")
	update, _, _ = strings.Cut(update, "\n## ")
	for name, text := range map[string]string{"the topic": upgradeSteps, "Update an install": update} {
		if strings.Contains(text, "git pull") {
			t.Errorf("%s gives git pull:\n%s", name, text)
		}
		for _, s := range []string{"git fetch --tags", "git checkout VERSION"} {
			if !strings.Contains(text, s) {
				t.Errorf("%s lacks %q:\n%s", name, s, text)
			}
		}
	}
}

// The newer binary alone knows what to undo, and the build of the older one
// replaces it. So a step back asks before it takes the older commit, and only
// then does the steps by hand, from the build to the last one.
func TestAStepBackByHandAsksTheNewerBinaryBeforeTheBuild(t *testing.T) {
	_, hand, _ := strings.Cut(upgradeSteps, "\n## By hand\n")
	hand, _, _ = strings.Cut(hand, "\n## The daemons\n")
	forward, back, found := strings.Cut(hand, "\n### A step back\n")
	if !found {
		t.Fatalf("no part for a step back by hand:\n%s", hand)
	}
	steps := regexp.MustCompile(`(?m)^(\d+)\. .*`).FindAllStringSubmatch(forward, -1)
	number := func(command string) string {
		for _, m := range steps {
			if strings.Contains(m[0], command) {
				return m[1]
			}
		}
		t.Fatalf("no step gives %q:\n%s", command, forward)
		return ""
	}
	build := number("go build -o bin/sealab ")
	at := 0
	for _, s := range []string{
		"1. Before any build",
		"`sealab skill upgrade - < FILE`",
		"from the newest to the oldest",
		"`git show OLD:CHANGES.md > FILE`",
		"`git checkout OLD`",
		"steps " + build + " to " + steps[len(steps)-1][1] + ` of "By hand"`,
		"Step " + number("linker --check") + ": run `bin/sealab linker --check`",
		"Step " + number("git diff --stat") + ": run `git diff --stat OLD NEW -- tether`",
	} {
		i := strings.Index(back[at:], s)
		if i < 0 {
			t.Fatalf("a step back lacks %q after byte %d:\n%s", s, at, back)
		}
		at += i
	}
}

// The topic has the steps for an install of "sealab host install".
func TestTheTopicUpgradeGivesTheStepsForTheFilesOfARelease(t *testing.T) {
	_, part, found := strings.Cut(upgradeSteps, "\n## From the files of a release\n")
	part, _, _ = strings.Cut(part, "\n## ")
	at := 0
	for _, step := range []string{"`sealab skill changes > FILE`", "`sh install.sh`", "`sealab skill upgrade - < FILE`", "`sealab host install --dry-run`", "`sealab host install`"} {
		i := strings.Index(part[at:], step)
		if !found || i < 0 {
			t.Fatalf("the steps lack %s, in this order:\n%s", step, part)
		}
		at += i
	}
}

// An update moves a tag and leaves the word "sealab", so the steps ask for
// nothing about it, and the help says what the command does with the word.
func TestTheStepsAndTheHelpSayWhereTheWordSealabLeads(t *testing.T) {
	_, part, _ := strings.Cut(upgradeSteps, "\n## From the files of a release\n")
	part, _, _ = strings.Cut(part, "\n## ")
	if s := "When it puts the old units back, run `sh install.sh --version OLD` too.\n5. Do \"The daemons\", below, and what is left of the Do parts.\n"; !strings.Contains(part, s) {
		t.Errorf("steps 4 and 5 lack %q:\n%s", s, part)
	}
	help := strings.Join(strings.Fields(hostInstallHelp), " ")
	for _, s := range []string{
		`gives the image of that version the tag "localhost/sealab:installed", and gives the root the word "sealab" for that tag when the root lacks the word.`,
		`A word "sealab" that leads elsewhere stays as it is, and the command says where it leads.`,
		`Each install moves the tag. A task that runs keeps its image, and a task that starts later takes the image of the new version.`,
		`the command puts the old units and the tag back, starts the old units and ends with an error.`,
	} {
		if !strings.Contains(help, s) {
			t.Errorf("the help lacks %q:\n%s", s, hostInstallHelp)
		}
	}
}

// The exact way has a command for each of the three ways to install.
func TestTheExactWayNamesEachWayToInstall(t *testing.T) {
	for _, s := range []string{
		"`sealab skill changes | nix run --inputs-from . sealab#sealab -- skill upgrade -` with Nix",
		"`sealab skill upgrade - < FILE` from the files of a release",
		"by hand `bin/sealab skill upgrade - < FILE`",
		"before the new binary took the place of the old one",
	} {
		if !strings.Contains(exactWay, s) {
			t.Errorf("the exact way lacks %q:\n%s", s, exactWay)
		}
	}
}

// A build of Nix is that of the module or of a profile. The unit that "sealab
// host install" wrote tells the two apart, and the steps for a profile update
// it, not a flake.
func TestTheTopicUpgradeGivesTheStepsForANixProfile(t *testing.T) {
	if s := "When the first line of `~/.config/containers/systemd/sealab-linker.container` says that `sealab host install` wrote it, take \"From a Nix profile\" for `nix`"; !strings.Contains(upgradeSteps, s) {
		t.Errorf("the topic lacks %q:\n%s", s, upgradeSteps)
	}
	_, part, _ := strings.Cut(upgradeSteps, "\n## From a Nix profile\n")
	part, _, _ = strings.Cut(part, "\n## ")
	if s := "Take the steps of \"From the files of a release\", with `nix profile upgrade --refresh sealab` as step 2, and `nix profile rollback` for each `sh install.sh --version OLD`."; !strings.Contains(part, s) {
		t.Errorf("the part lacks %q:\n%s", s, part)
	}
	// Step 2 of those steps is the one that gets the new files.
	if s := "\n2. Get the new files: "; !strings.Contains(upgradeSteps, s) {
		t.Errorf("the topic lacks %q:\n%s", s, upgradeSteps)
	}
	if s := "`sealab skill upgrade - < FILE` from the files of a release and from a Nix profile"; !strings.Contains(exactWay, s) {
		t.Errorf("the exact way lacks %q:\n%s", s, exactWay)
	}
}
