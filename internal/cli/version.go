package cli

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
)

// The linker sets these with -X, for a build of Nix (nix/packages.nix), which
// has no directory of a VCS for Go to read. They are variables of type string
// with no value, because -X can set no other.
var buildVersion, buildCommit, buildDate string

// build says which build a binary is. An empty string is a value that the
// build does not hold.
type build struct {
	Version  string `json:"version,omitempty"`
	Commit   string `json:"commit,omitempty"`
	Date     string `json:"date,omitempty"`
	Modified bool   `json:"modified"`
}

// buildOf takes each value from the linker, and else from Go's information,
// which may be nil. A commit of the linker ends with -dirty when its tree had
// changes, as the dirtyRev of a flake does.
func buildOf(info *debug.BuildInfo, version, commit, date string) build {
	var revision, time string
	var modified bool
	if info != nil {
		// Go gives "(devel)" for a version that it does not know.
		if version == "" && info.Main.Version != "(devel)" {
			version = info.Main.Version
		}
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				revision = s.Value
			case "vcs.time":
				time = s.Value
			case "vcs.modified":
				modified = s.Value == "true"
			}
		}
	}
	// The changes are those of the tree of the commit that is printed.
	if commit != "" {
		commit, modified = strings.CutSuffix(commit, "-dirty")
	}
	return build{Version: version, Commit: cmp.Or(commit, revision), Date: cmp.Or(date, time), Modified: modified}
}

// text is the three lines of "sealab version".
func (b build) text() string {
	commit := cmp.Or(b.Commit, "unknown")
	if b.Modified {
		commit += " with changes"
	}
	return fmt.Sprintf("version  %s\ncommit   %s\ndate     %s\n", cmp.Or(b.Version, "unknown"), commit, cmp.Or(b.Date, "unknown"))
}

// versionCommand is no noun. It calls no service, so it refuses --realm.
var versionCommand = command{noun: "version", hints: map[string]string{"realm": "it says which build the binary is, in no realm"}}

const versionHelp = `Print which build the binary is.

It prints the version, the commit and the date of the commit, one on each line.
A value that the build does not hold is "unknown". The line of the commit ends
with "with changes" when the tree of the build had changes that no commit holds.
It calls no service, so it works on a host where nothing of sealab runs, and in
a task with no service.

Examples:
  sealab version
  sealab version --json

Usage:
  sealab version [options]

Options:
  --json      print one object with the members version, commit, date and
              modified; a string that the build does not hold is absent
  -h, --help  print this help

The guide to work in a realm: sealab skill
`

func runVersion(args []string, stdout, stderr io.Writer) int {
	asJSON := slices.Contains(beforeDashDash(args), "--json")
	usage := usageOf(versionHelp)
	a, err := versionCommand.parse(args)
	if err == nil && !a.help {
		if len(a.pos) != 0 {
			err = usagef("\"sealab version\" takes no argument")
		} else {
			err = versionCommand.noRest(a)
		}
	}
	if err != nil {
		return report(err, asJSON, usage, stdout, stderr)
	}
	if a.help {
		io.WriteString(stdout, versionHelp)
		return 0
	}
	info, _ := debug.ReadBuildInfo()
	b := buildOf(info, buildVersion, buildCommit, buildDate)
	// A write to a closed standard output is said with the status, as for
	// the verbs of a noun.
	signal.Ignore(syscall.SIGPIPE)
	c := &client{stdout: stdout}
	if a.json {
		out, _ := json.Marshal(b)
		return report(c.write(printRaw(stdout, out)), a.json, usage, stdout, stderr)
	}
	_, err = io.WriteString(stdout, b.text())
	return report(c.write(err), a.json, usage, stdout, stderr)
}
