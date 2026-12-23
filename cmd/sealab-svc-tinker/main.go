// Command sealab-svc-tinker runs the inference service for Thinking Machines'
// Tinker, as a service of the host or as a task of a daemon: it serves one service name on one unix
// socket, and passes each call to the Tinker API with the key in one key file.
// docs/reference/inference.md, "The Tinker service", says what it does.
package main

import (
	"flag"
	"io"
	"os"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/inference/tinker"
)

const name = "sealab-svc-tinker"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run runs the service: see inference.Command.
func run(args []string, stdout, stderr io.Writer) int {
	return inference.Command{
		Name:    name,
		Example: "tinker",
		KeyHelp: "the file that holds the key for Tinker's API, which starts with tml-, read at each call; the group and others must have no access to it or to its directory",
		Origin:  tinker.Origin,
		Flags: func(*flag.FlagSet) func() (inference.Provider, []any, error) {
			return func() (inference.Provider, []any, error) { return tinker.Provider(nil), nil, nil }
		},
	}.Run(args, stdout, stderr)
}
