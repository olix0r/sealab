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
	// A release with no entry above it gets none.
	got = upgradeEntries(&version.Build{Version: "v0.3.0", Commit: "bbbb"}, nil, ownBuild, "# Changes\n\n## v0.3.0, 2026-12-04\n\n## 2026-12-01: a\n")
	if strings.Contains(got, "## 2026-") || strings.Contains(got, "cannot know") || strings.Contains(got, "These are the entries") {
		t.Errorf("a release with no entry above it:\n%s", got)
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
		"`units/sealab-telemetry.container`",
		"`MemoryMax=`",
		`10. Do "The daemons"`,
		"### A step back",
		"the older binary's list in FILE",
		"Steps 8 and 9: when OLD has no `units/sealab-telemetry.container`",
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

// A restart ends no task but one that an earlier version attached to its call,
// so the step that warns of a restart names that task alone.
func TestTheUpgradeStepsSayWhichTaskARestartCanEnd(t *testing.T) {
	if want := "an earlier version's `sealab task run` without `--detach`"; !strings.Contains(upgradeSteps, want) {
		t.Errorf("the steps do not warn of %q:\n%s", want, upgradeSteps)
	}
}
