// Command sealab-svc-antigravity runs the inference service for the
// Antigravity CLI, agy, as a daemon of a realm: it serves one name, and passes each call to Google's Cloud Code endpoint with the
// access token of the login in one file, a login or its access file.
// docs/reference/inference.md, "The Antigravity service", says what it does.
package main

import (
	"flag"
	"io"
	"os"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/inference/antigravity"
)

const name = "sealab-svc-antigravity"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run runs the service: see inference.Command.
func run(args []string, stdout, stderr io.Writer) int {
	return inference.Command{
		Name:    name,
		Example: "main.antigravity",
		KeyHelp: "the login file of agy, or the access file that sealab-agy-login writes from it, which the service reads at each call and never writes, the one kind of credential of this service; the group and others must have no access to it or to its directory",
		Origin:  antigravity.Origin,
		Flags: func(*flag.FlagSet) func() (inference.Provider, []any, error) {
			return func() (inference.Provider, []any, error) { return antigravity.Provider(nil), nil, nil }
		},
	}.Run(args, stdout, stderr)
}
