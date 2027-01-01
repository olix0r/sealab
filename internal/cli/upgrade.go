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
	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/printable"
	"tangled.org/olix0r.net/sealab/internal/version"
)

// askVersionWait bounds the question to the Linker. The Linker waits 2
// seconds for its Runner.
const askVersionWait = 10 * time.Second

// upgradeSteps is the topic upgrade, up to the entries of CHANGES.md.
const upgradeSteps = `# Upgrade sealab

An installed binary does not know the changes of a newer one: get the new one, and ask that one.
On the host, as sealab's user, do these steps.
The line ` + "`built by`" + ` of ` + "`sealab version`" + ` says ` + "`nix`" + `, ` + "`release`" + ` or ` + "`go`" + `.
When the first line of ` + "`~/.config/containers/systemd/sealab-linker.container`" + ` says that ` + "`sealab host install`" + ` wrote it, take "From a Nix profile" for ` + "`nix`" + `, and else "From the files of a release".
Else take "With Nix", for ` + "`nix`" + `, and "By hand" for ` + "`go`" + `.

On a new install, and after each update, do "The names below /s", below.

Before you change anything:

- Write down what ` + "`sealab realm show`" + ` prints, and keep the list of the installed binary: ` + "`sealab skill changes > FILE`" + `. A step back keeps the older FILE.
- For each Do part, look at what it touches here: scripts, units, the description, realms and daemons, and ask your user before you change one.
- Look with ` + "`sealab task list`" + ` for an earlier version's ` + "`sealab task run`" + ` without ` + "`--detach`" + `: the restart can end it. Wait, or tell its owner.

## With Nix

In your flake's directory:

1. Keep a copy of ` + "`flake.lock`" + `, and run ` + "`nix flake update sealab`" + `.
2. Run ` + "`sealab skill changes | nix run --inputs-from . sealab#sealab -- skill upgrade -`" + `. It changes nothing. Follow what it prints.
3. Do the Do parts, from the oldest to the newest.
4. Switch, with home-manager or NixOS. First the switch runs ` + "`sealab linker --check`" + ` of the new version, and stops when the new Linker cannot start: then take the way out that the line gives, and switch again. NixOS with no ` + "`system.preSwitchChecks`" + ` has no check, so run it first, as the account of sealab.
5. As that account, see that ` + "`systemctl --user is-active sealab-apply`" + ` prints ` + "`active`" + `: it can print ` + "`activating`" + ` first. The unit fails when the Linker that runs has another build than it loaded.
6. Do "The daemons", below.

A step back: with the older binary's list in FILE, do the Going back parts that the newer binary's ` + "`sealab skill upgrade - < FILE`" + ` prints, from the newest to the oldest, put back the old ` + "`flake.lock`" + `, switch, do step 5, and do "The daemons".

## From the files of a release

1. Note OLD, the version that ` + "`sealab version`" + ` prints, and keep the list: ` + "`sealab skill changes > FILE`" + `.
2. Get the new files: ` + "`curl -fsSLO https://github.com/olix0r/sealab/releases/latest/download/install.sh`" + `, then ` + "`sh install.sh`" + `, with ` + "`--prefix`" + ` as at the install, and ` + "`--version VERSION`" + ` for a release candidate.
3. Run ` + "`sealab skill upgrade - < FILE`" + `, and do what a Do part asks for before the restart.
4. Run ` + "`sealab host install --dry-run`" + `, then ` + "`sealab host install`" + `, with ` + "`--no-telemetry`" + ` when the install has no telemetry service. When it puts the old units back, run ` + "`sh install.sh --version OLD`" + ` too.
5. Do "The daemons", below, and what is left of the Do parts.
6. For each word of the root that leads to an image ` + "`ghcr.io/olix0r/NAME`" + ` of a release, as ` + "`sealab realm show`" + ` prints them, run ` + "`podman pull ghcr.io/olix0r/NAME:VERSION`" + `, with the VERSION that ` + "`sealab version`" + ` now prints. Stop each daemon that runs the word, run ` + "`sealab realm bind --image WORD=ghcr.io/olix0r/NAME:VERSION`" + `, and start the daemon again.

A step back: first run the newer ` + "`sealab skill upgrade - < FILE`" + ` with the older list, and do its Going back parts, from the newest to the oldest. Then run ` + "`sh install.sh --version OLD`" + ` and ` + "`sealab host install`" + `, and step 6 with OLD: for ` + "`v0.1.0-rc.1`" + `, see Going back. Before you get a version with no ` + "`sealab host install`" + `, run ` + "`sealab host uninstall`" + `.

## From a Nix profile

Take the steps of "From the files of a release", with ` + "`nix profile upgrade --refresh sealab`" + ` as step 2, and ` + "`nix profile rollback`" + ` for each ` + "`sh install.sh --version OLD`" + `. A rollback takes back the last change of the whole profile: look at ` + "`nix profile history`" + ` first.

## By hand

In the checkout.

1. Write down the checkout's commit, OLD, and keep the list: ` + "`sealab skill changes > FILE`" + `.
2. Run ` + "`git fetch --tags`" + `, and then ` + "`git checkout VERSION`" + `, where VERSION is a tag such as ` + "`v0.1.0`" + `, a commit, or ` + "`origin/main`" + ` for the newest.
3. Build the binary: ` + "`CGO_ENABLED=0 go build -o bin/sealab ./cmd/sealab`" + `.
4. Run ` + "`bin/sealab skill upgrade - < FILE`" + `, and do what a Do part asks for before the restart. Then run ` + "`bin/sealab linker --check`" + `: at an error, do not restart, and take the way out that it gives, with the Linker that runs.
5. When the file that ` + "`command -v sealab`" + ` names is a copy, and no link to ` + "`bin/sealab`" + `, copy the new one there.
6. When ` + "`git diff --stat OLD HEAD -- tether`" + ` prints a line, build ` + "`sealab-tether`" + ` again: ` + "`cargo install --locked --path tether`" + ` (` + "`docs/reference/install.md`" + `, "Install").
7. Build again each image that you built, in the order of ` + "`install.md`" + `, "The images", with all its commands there or in a document that it names, ` + "`go build`" + ` and ` + "`cp`" + ` too, or it gets old files. ` + "`bin/sealab realm show`" + ` prints the images of the root's words, and ` + "`grep -h ^Image= ~/.config/containers/systemd/*.container`" + ` those of the units. An image that you pulled is not yours to build.
8. Copy ` + "`units/sealab-telemetry.container`" + `, ` + "`units/sealab-runner.container`" + ` and ` + "`units/sealab-linker.container`" + ` to ` + "`~/.config/containers/systemd/`" + `, with what you changed, such as a flag or ` + "`MemoryMax=`" + `.
9. Run ` + "`systemctl --user daemon-reload`" + `, then ` + "`systemctl --user restart sealab-telemetry sealab-runner sealab-linker`" + `. Compare ` + "`bin/sealab version`" + ` with ` + "`bin/sealab service call /sys/version/Get`" + `. Then bind each image word that ` + "`bin/sealab realm show`" + ` prints again: ` + "`bin/sealab realm bind --image WORD=SOURCE`" + `.
10. Do "The daemons", below.
11. Do the rest of the Do parts. ` + "`sealab realm list`" + ` and ` + "`sealab daemon list`" + ` change only as the Do parts say.

### A step back

1. Before any build, with the older binary's list in FILE, run the newer ` + "`sealab skill upgrade - < FILE`" + ` (` + "`bin/sealab`" + ` if ` + "`sealab`" + ` is an older copy). Do its Going back parts, from the newest to the oldest. Without FILE, ` + "`git show OLD:CHANGES.md > FILE`" + ` writes it.
2. Write down the checkout's commit, NEW, and run ` + "`git checkout OLD`" + `.
3. Do steps 3 to 11 of "By hand", which differ here:
   - Step 4: run ` + "`bin/sealab linker --check`" + ` alone, not ` + "`skill upgrade -`" + `.
   - Step 6: run ` + "`git diff --stat OLD NEW -- tether`" + `.
   - Steps 8 and 9: when OLD has no ` + "`units/sealab-telemetry.container`" + `, leave ` + "`sealab-telemetry`" + ` out of both, and make the unit of telemetry as the Going back part says.
   - Step 11: do what is left of the Going back parts, not of the Do parts.

## The names below /s

No install and no Linker makes a name ` + "`/s/JOB`" + `, where sealab's tools look. On the host, bind each one that this host offers and ` + "`sealab realm show`" + ` does not list: the root refuses a second bind. For the spans of sealab's servers, and for the model's service of ` + "`docs/reference/install.md`" + `, "An agent with a model":

` + "```" + `
sealab realm bind --bind /s/telemetry=./sys/telemetry/write
sealab realm bind --bind /s/messages=./anthropic/anthropic
` + "```" + `

- ` + "`/s/telemetry`" + `: the spans of sealab's servers. Skip it with no telemetry service.
- ` + "`/s/messages`" + `, ` + "`/s/responses`" + `, ` + "`/s/agy`" + `, ` + "`/s/tinker`" + `: the model of Claude Code, Codex, agy and Tinker.
- ` + "`/s/git`" + ` and ` + "`/s/items`" + `: the git of the gate and the merge queue, and the gate's open items. Where ` + "`/git`" + ` or ` + "`/items`" + ` is a set, a realm takes one server in it: ` + "`--bind /s/git=/git/NAME`" + `. With the ` + "`git`" + ` fragment of the Nix module, it takes ` + "`--bind /s/git=/svc/git`" + `.
With a fragment, the source of a model is ` + "`./svc/NAME/NAME`" + `, such as ` + "`/s/messages=./svc/anthropic/anthropic`" + `.

A realm takes a name of the root with ` + "`--bind /s/NAME`" + `. A server's realm needs ` + "`/s/telemetry`" + ` too. Without the root's line, no realm directly below the root takes that short form. A server whose realm lacks the name sends no span: one of package ` + "`service`" + ` writes one line in its log.
To see that it works, ` + "`sealab realm explain /s/telemetry`" + ` ends at the server ` + "`write`" + ` of ` + "`sys/telemetry`" + `, and ` + "`sealab realm show REALM`" + ` lists the name.

## The daemons

A task keeps its old image. This prints the ids of the tasks whose image no word has:

` + "```" + `
podman ps -q --filter name=sealab-task- | xargs -r podman container inspect --format '{{.Name}} {{.Image}}' | while read -r name id; do podman image exists "localhost/sealab-bound:$id" || echo "${name#sealab-task-}"; done
` + "```" + `

` + "`sealab task list`" + ` shows a daemon's task below it. Restart each daemon of such a task, and no other, one that serves others first: ` + "`sealab daemon stop NAME --realm REALM`" + `, then ` + "`sealab daemon start NAME --realm REALM`" + `. Leave a ` + "`--cron`" + ` daemon that waits: its next task takes the new image. To run such a daemon at once, stop it first, then start it with ` + "`--now`" + `.
`

// askVersion asks the Linker that runs for its build.
func askVersion(getenv Getenv) (*version.Build, error) {
	sock, err := socketPath(getenv)
	if err != nil {
		return nil, err
	}
	ctx := withTraceParent(context.Background(), getenv)
	defer connectclient.CloseAll(ctx)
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
	// The comma keeps v0.1.0 apart from v0.1.0-rc.1, and rc.1 from rc.10.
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
	"`sealab skill changes | nix run --inputs-from . sealab#sealab -- skill upgrade -` with Nix, " +
	"`sealab skill upgrade - < FILE` from the files of a release and from a Nix profile, and by hand `bin/sealab skill upgrade - < FILE`, " +
	"with the FILE that `sealab skill changes > FILE` wrote before the new binary took the place of the old one.\n"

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
