// Command sealab-svc-jev runs the inference service for TypeSafe's Jev, as a
// service of the host or as a task that serves: it serves one service name on
// one unix socket, and passes each call to the SystemOne API with the key in one key file.
// docs/reference/inference.md, "The Jev service", says what it does.
package main

import (
	"flag"
	"io"
	"os"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/inference/jev"
)

const name = "sealab-svc-jev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run runs the service: see inference.Command.
func run(args []string, stdout, stderr io.Writer) int {
	return inference.Command{
		Name:    name,
		Example: "main.jev",
		KeyHelp: "the file that holds the key for TypeSafe's API, read at each call; the group and others must have no access to it or to its directory",
		Origin:  jev.Origin,
		Flags: func(*flag.FlagSet) func() (inference.Provider, []any, error) {
			return func() (inference.Provider, []any, error) { return jev.Provider(), nil, nil }
		},
	}.Run(args, stdout, stderr)
}
