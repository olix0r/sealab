package cli

import (
	"encoding/json"
	"io"
	"os/signal"
	"slices"
	"syscall"

	"tangled.org/olix0r.net/sealab/internal/version"
)

// versionCommand is no noun. It calls no service, so it refuses --realm.
var versionCommand = command{noun: "version", hints: map[string]string{"realm": "it says which build the binary is, in no realm"}}

const versionHelp = `Print which build the binary is.

It prints the version, the commit, the date of the commit, the platform and
what built the binary, one on each line. A version, commit or date that the
build does not hold is "unknown". The line of the commit ends with "with
changes" when the tree of the build had changes that no commit holds. The line
"built by" says "nix" for a build of Nix, "release" for a release of sealab
and "go" for each other build.
It calls no service, so it works on a host where nothing of sealab runs, and in
a task with no service.

Examples:
  sealab version
  sealab version --json

Usage:
  sealab version [options]

Options:
  --json      print one object with the members version, commit, date,
              modified, platform and built_by; a version, commit or date that
              the build does not hold is absent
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
	b := version.Current()
	// A write to a closed standard output is said with the status, as for
	// the verbs of a noun.
	signal.Ignore(syscall.SIGPIPE)
	c := &client{stdout: stdout}
	if a.json {
		out, _ := json.Marshal(b)
		return report(c.write(printRaw(stdout, out)), a.json, usage, stdout, stderr)
	}
	_, err = io.WriteString(stdout, b.Text())
	return report(c.write(err), a.json, usage, stdout, stderr)
}
