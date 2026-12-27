package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab"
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

- Write down what ` + "`sealab realm show`" + ` prints, and the first heading that ` + "`sealab skill changes`" + ` of the installed binary prints. They are the way back, and where your reading ends.
- For each Do part, look at what it touches here: scripts, units, the description, realms and daemons. Then ask your user before you change one of them.
- Look with ` + "`sealab task list`" + ` for a ` + "`sealab task run`" + ` that somebody waits for: the restart ends it. Wait for it, or tell who runs it.

## With Nix

In your flake's directory:

1. Keep a copy of ` + "`flake.lock`" + `, and run ` + "`nix flake update sealab`" + `.
2. Run ` + "`nix run --inputs-from . sealab -- skill upgrade`" + `. It is the new version, and it changes nothing on the host. Go on with what it prints.
3. Do the Do parts, from the oldest to the newest.
4. Switch, with home-manager or NixOS. Before it changes anything, the switch runs ` + "`sealab linker --check`" + ` of the new version, and it stops when the new Linker cannot start: then take the way out that the line gives, and switch again. NixOS with no ` + "`system.preSwitchChecks`" + ` has no check, so run it first, as the account of sealab.
5. See that ` + "`systemctl --user is-active sealab-apply`" + ` prints ` + "`active`" + `, as that account: it can print ` + "`activating`" + ` for a while. The unit fails when the Linker that runs has another build than it loaded.

A step back: do the Going back parts of the entries that you leave, which ` + "`sealab skill changes`" + ` of the newer binary prints, put back the old ` + "`flake.lock`" + `, and switch.

## By hand

In the checkout, whose ` + "`docs/reference/install.md`" + ` has each build.

1. Write down the commit of the checkout, and the first heading of ` + "`sealab skill changes`" + `: the build replaces a ` + "`bin/sealab`" + ` that ` + "`PATH`" + ` links to.
2. Get the new code with ` + "`git pull`" + `, and build the binary: ` + "`CGO_ENABLED=0 go build -o bin/sealab ./cmd/sealab`" + `.
3. Run ` + "`bin/sealab skill upgrade`" + `, and do what a Do part asks for before the restart. Then run ` + "`bin/sealab linker --check`" + `: at an error, do not restart, and take the way out that its line gives, with the binary that runs.
4. Build the images again: ` + "`localhost/sealab:dev`" + `, which the two units run, ` + "`localhost/sealab-base:dev`" + `, and each other that ` + "`podman images`" + ` lists and you built.
5. Copy ` + "`units/sealab-runner.container`" + ` and ` + "`units/sealab-linker.container`" + ` to ` + "`~/.config/containers/systemd/`" + `, and put back what you had added to them, such as ` + "`--sealab-tether PATH`" + `.
6. Print the unit of each service of the host again with ` + "`bin/sealab host unit`" + ` and the options of its install. Keep the old unit until the new one runs: it shows the image, the secret and the network.
7. Run ` + "`systemctl --user daemon-reload`" + `, then ` + "`systemctl --user restart sealab-runner sealab-linker`" + `, and restart each service of the host.
8. A daemon's task runs on with the old image: ` + "`sealab daemon stop NAME --realm REALM`" + `, then ` + "`sealab daemon start NAME --realm REALM`" + `. Compare ` + "`bin/sealab version`" + ` with ` + "`bin/sealab service call /sys/version/Get`" + `.
9. Do what is left of the Do parts. See that ` + "`sealab realm list`" + ` and ` + "`sealab daemon list`" + ` show what they showed before, but for what a Do part changes.

A step back is the same steps with the older commit, after the Going back parts of the entries that you leave.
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
			findPlace("COMMIT") + "\n" + entries
	}
	is := fmt.Sprintf("The Linker that runs is version %s, commit %s.\n", orUnknown(run.Version), orUnknown(run.Commit))
	if run.Commit != "" && run.Commit == own.Commit && !run.Modified && !own.Modified {
		return title + is + "It is the build of this binary, so no entry is newer. To upgrade, get the new version, and ask that one.\n"
	}
	// The space and the newline keep v0.1.0 apart from v0.1.0-unstable.
	if newer, _, found := strings.Cut("\n"+entries, "\n## "+run.Version+", "); run.Version != "" && found {
		if newer = strings.TrimPrefix(newer, "\n"); newer == "" {
			return title + is + "No entry is newer than that version.\n"
		}
		return title + is + "These are the entries above that version.\n\n" + newer
	}
	return title + is + "This topic cannot know which entries are newer: no heading of a version names that build. " +
		"Between two such headings the commit alone tells two builds apart, and this file holds no commits.\n" +
		findPlace(cmp.Or(run.Commit, "COMMIT")) + "\n" + entries
}

// findPlace says how a reader finds where to stop, when the topic cannot.
func findPlace(commit string) string {
	return "All entries follow. Read down to the first heading that the installed binary printed for `sealab skill changes | grep -m1 '^## '`, " +
		"or that `git show " + commit + ":CHANGES.md` prints first in a checkout. Without either, leave out none.\n"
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
