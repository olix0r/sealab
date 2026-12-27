package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab"
	"tangled.org/olix0r.net/sealab/internal/printable"
	"tangled.org/olix0r.net/sealab/internal/version"
)

// askVersionWait bounds the question to the Linker. The Linker waits 2
// seconds for its Runner.
const askVersionWait = 10 * time.Second

// upgradeSteps is the topic upgrade, up to the entries of CHANGES.md.
const upgradeSteps = `# Upgrade sealab

An installed binary does not know the changes of a newer one: get the new one, and ask that one.
Do these steps on the host, as the user of sealab.
The line ` + "`built by`" + ` of ` + "`sealab version`" + ` says ` + "`nix`" + ` for the steps with Nix, and ` + "`go`" + ` for those by hand.

Before you change anything:

- Write down what ` + "`sealab realm show`" + ` prints, and keep the list of the installed binary: ` + "`sealab skill changes > FILE`" + `.
- For each Do part, look at what it touches here: scripts, units, the description, realms and daemons. Then ask your user before you change one of them.
- Look with ` + "`sealab task list`" + ` for a ` + "`sealab task run`" + ` that somebody waits for: the restart ends it. Wait for it, or tell who runs it.

## With Nix

In your flake's directory:

1. Keep a copy of ` + "`flake.lock`" + `, and run ` + "`nix flake update sealab`" + `.
2. Run ` + "`sealab skill changes | nix run --inputs-from . sealab -- skill upgrade -`" + `. It changes nothing on the host. Go on with what it prints.
3. Do the Do parts, from the oldest to the newest.
4. Switch, with home-manager or NixOS. First the switch runs ` + "`sealab linker --check`" + ` of the new version, and stops when the new Linker cannot start: then take the way out that the line gives, and switch again. NixOS with no ` + "`system.preSwitchChecks`" + ` has no check, so run it first, as the account of sealab.
5. As that account, see that ` + "`systemctl --user is-active sealab-apply`" + ` prints ` + "`active`" + `: it can print ` + "`activating`" + ` for a while. The unit fails when the Linker that runs has another build than it loaded.
6. Do "The daemons", below.

A step back: with the older binary's list in FILE, do the Going back parts of the entries that the newer binary's ` + "`sealab skill upgrade - < FILE`" + ` prints, from the newest to the oldest, put back the old ` + "`flake.lock`" + `, switch, do step 5, and do "The daemons".

## By hand

In the checkout.

1. Write down the commit of the checkout, OLD, and keep the list: ` + "`sealab skill changes > FILE`" + `. The build replaces a ` + "`bin/sealab`" + ` that ` + "`PATH`" + ` links to.
2. Get the new code with ` + "`git pull`" + `, and build the binary: ` + "`CGO_ENABLED=0 go build -o bin/sealab ./cmd/sealab`" + `.
3. Run ` + "`bin/sealab skill upgrade - < FILE`" + `, and do what a Do part asks for before the restart. Then run ` + "`bin/sealab linker --check`" + `: at an error, do not restart, and take the way out that its line gives, with the Linker that runs.
4. ` + "`command -v sealab`" + ` says which file runs. When it is a copy, and no link to ` + "`bin/sealab`" + `, copy the new one there.
5. When ` + "`git diff --stat OLD HEAD -- tether`" + ` prints a line, build ` + "`sealab-tether`" + ` again: ` + "`cargo install --locked --path tether`" + ` (` + "`docs/reference/install.md`" + `, "Tethers").
6. Build again each image that you built, in the order of that file's "The images". ` + "`bin/sealab realm show`" + ` prints the images of the root's words, and ` + "`grep -h ^Image= ~/.config/containers/systemd/*.container`" + ` those of the units. An image that you pulled is not yours to build.
7. Copy ` + "`units/sealab-runner.container`" + ` and ` + "`units/sealab-linker.container`" + ` to ` + "`~/.config/containers/systemd/`" + `, and put back what you had added to them, such as ` + "`--sealab-tether PATH`" + `.
8. For each service of the host, print its unit with ` + "`bin/sealab host unit`" + ` and the options of its install to a new file, and compare it with the old one, which shows those options. When the two are the same, keep the old one: a new image needs the restart alone. Else take the new one, and put back what you had added, such as ` + "`MemoryMax=`" + `.
9. Run ` + "`systemctl --user daemon-reload`" + `, then ` + "`systemctl --user restart sealab-runner sealab-linker`" + `, and restart each service of the host with a new image or unit. Compare ` + "`bin/sealab version`" + ` with ` + "`bin/sealab service call /sys/version/Get`" + `.
10. Do "The daemons", below.
11. Do what is left of the Do parts. See that ` + "`sealab realm list`" + ` and ` + "`sealab daemon list`" + ` show what they showed before, but for what a Do part changes.

A step back is the same steps with the older commit. First, with the older binary's list in FILE, do the Going back parts of the entries that the newer binary's ` + "`bin/sealab skill upgrade - < FILE`" + ` prints.

## The daemons

A task keeps its old image. This prints the ids of those tasks:

` + "```" + `
podman ps -q --filter name=sealab-task- | xargs -r podman container inspect --format '{{.Name}} {{.Image}} {{.ImageName}}' | while read -r name id image; do [ "$(podman image inspect --format '{{.Id}}' "$image")" = "$id" ] || echo "${name#sealab-task-}"; done
` + "```" + `

In ` + "`sealab task list`" + `, a daemon's task stands below the daemon. Restart each daemon of such a task, and no other, one that serves others first: ` + "`sealab daemon stop NAME --realm REALM`" + `, then ` + "`sealab daemon start NAME --realm REALM`" + `. Leave a ` + "`--cron`" + ` daemon that waits: its next task takes the new image, and a stop and a start run it at once, out of its time.
`

// askVersion asks the Linker that runs for its build.
func askVersion(getenv Getenv) (*version.Build, error) {
	sock, err := socketPath(getenv)
	if err != nil {
		return nil, err
	}
	ctx := withTraceParent(context.Background(), getenv)
	answer, err := doContext(ctx, askVersionWait, sock, http.MethodPost, "/sys/version/Get", []byte("{}"))
	var ae *apiError
	if errors.As(err, &ae) && ae.Code == "not_found" {
		return nil, errors.New("the Linker has no /sys/version here: at the host, that Linker is older than /sys/version, and a realm has the path only when its maker binds it")
	}
	if err != nil {
		return nil, err
	}
	b := &version.Build{}
	return b, json.Unmarshal(answer, b)
}

// upgradeEntries is the end of the topic upgrade: which build runs, and the
// entries of changes that are newer. run is the build of the Linker, or err
// says why it is unknown, and own is the build of this binary, whose file
// changes is.
//
// A build between two headings of a version is told apart by its commit
// alone, which changes does not hold. Do not cut the entries by their dates:
// an entry can reach main after a later date.
func upgradeEntries(run *version.Build, err error, own version.Build, changes string) string {
	const title = "\n## The entries that are newer\n\n"
	_, entries, _ := strings.Cut(changes, "\n## ")
	entries = "## " + entries
	if err != nil {
		return title + fmt.Sprintf("This topic cannot know which entries are newer, because it cannot know which version runs: %v\n", err) +
			exactWay + writeList("COMMIT") + "\n" + entries
	}
	is := fmt.Sprintf("The Linker that runs is version %s, commit %s.\n", orUnknown(run.Version), orUnknown(run.Commit))
	if run.Commit != "" && run.Commit == own.Commit && !run.Modified && !own.Modified {
		return title + is + "It is the build of this binary, so no entry is newer. To upgrade, get the new version, and ask that one.\n"
	}
	// The space and the newline keep v0.1.0 apart from v0.1.0-unstable.
	if newer, _, found := strings.Cut("\n"+entries, "\n## "+run.Version+", "); run.Version != "" && found {
		if newer = strings.TrimPrefix(newer, "\n"); newer == "" {
			return title + is + exactWay + "No entry is above that version.\n"
		}
		return title + is + exactWay + "These are the entries above that version.\n\n" + newer
	}
	return title + is + "This topic cannot know which entries are newer: no heading of a version names that build. " +
		"Between two such headings the commit alone tells two builds apart, and this file holds no commits.\n" +
		exactWay + writeList(cmp.Or(run.Commit, "COMMIT")) + "\n" + entries
}

// exactWay stands before the entries that upgradeEntries picks by their order:
// a merge can put a newer entry below the heading of an older one.
const exactWay = "The exact way is `-`, with the list of the installed binary: " +
	"`sealab skill changes | nix run --inputs-from . sealab -- skill upgrade -` with Nix, " +
	"and by hand `bin/sealab skill upgrade - < FILE`, with the FILE that `sealab skill changes > FILE` wrote before the build.\n"

// writeList says how a reader who kept no list gets that of commit.
func writeList(commit string) string {
	return "All entries follow. Without that FILE, `git show " + commit + ":CHANGES.md > FILE` in a checkout writes it. " +
		"Without either, leave out none.\n"
}

// entryHeading is the heading of an entry of CHANGES.md. The heading of a
// version has another form.
var entryHeading = regexp.MustCompile(`^## \d{4}-\d{2}-\d{2}: \S`)

// entry is an entry of CHANGES.md: its heading, and its text with the heading.
type entry struct{ heading, text string }

// entriesOf returns the entries of text, in its order. A line in a fenced block
// is no heading.
func entriesOf(text string) []entry {
	var entries []entry
	in, fenced := false, false
	for _, line := range strings.SplitAfter(text, "\n") {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		if !fenced && strings.HasPrefix(line, "## ") {
			heading := strings.TrimRight(line, "\r\n")
			if in = entryHeading.MatchString(heading); in {
				entries = append(entries, entry{heading: heading})
			}
		}
		if in {
			entries[len(entries)-1].text += line
		}
	}
	return entries
}

// upgradeLacked is the end of "skill upgrade -": the entries of changes whose
// headings old lacks, where old is what "sealab skill changes" of another
// binary printed. The place of an entry says nothing: two branches each add
// one, so a merge puts an entry below a heading that a reader knows.
func upgradeLacked(old, changes string) (string, error) {
	listed := entriesOf(old)
	if len(listed) == 0 {
		return "", usagef("skill upgrade - wants on standard input what `sealab skill changes` of the installed binary prints, and this text holds no heading of an entry")
	}
	have, both := map[string]bool{}, map[string]bool{}
	for _, e := range listed {
		have[e.heading] = true
	}
	var lacked []string
	for _, e := range entriesOf(changes) {
		if have[e.heading] {
			both[e.heading] = true
		} else {
			lacked = append(lacked, strings.TrimRight(e.text, "\n")+"\n")
		}
	}
	var only strings.Builder
	n := 0
	for _, e := range listed {
		if !both[e.heading] {
			n++
			fmt.Fprintf(&only, "- %s\n", printable.Line(strings.TrimPrefix(e.heading, "## ")))
		}
	}
	out := "\n## The entries that your list lacks\n\nYour list lacks " + entryCount(len(lacked)) + " of this binary.\n"
	if n > 0 {
		out += "Your list holds " + entryCount(n) + " that this binary lacks: that is a step back, or another branch. " +
			"For their Going back parts, give the newer binary the list of this one.\n\n" + only.String()
	}
	if len(lacked) > 0 {
		out += "\nDo their Do parts from the oldest, the last one here. " +
			"For a step back to the build of your list, do their Going back parts from the newest, the first one here.\n\n" +
			strings.Join(lacked, "\n")
	}
	return out, nil
}

func entryCount(n int) string {
	switch n {
	case 0:
		return "no entry"
	case 1:
		return "1 entry"
	}
	return fmt.Sprintf("%d entries", n)
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// upgradeTopic is the whole topic upgrade.
func upgradeTopic(getenv Getenv) string {
	run, err := askVersion(getenv)
	return upgradeSteps + upgradeEntries(run, err, version.Current(), sealab.Changes)
}
