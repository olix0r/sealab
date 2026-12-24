// Command sealab-svc-anthropic runs the inference service for the
// provider Anthropic, as a service of the host or as a task that serves: it serves one
// service name on one unix socket,
// and passes each call to the Messages API with the credential of one key
// file. docs/reference/inference.md, "The inference service", says what it does.
package main

import (
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/inference/anthropic"
)

const name = "sealab-svc-anthropic"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run runs the service: see inference.Command.
func run(args []string, stdout, stderr io.Writer) int {
	return inference.Command{
		Name:    name,
		Example: "main.anthropic",
		KeyHelp: "the file that holds the credential for Anthropic's API, read at each call; the group and others must have no access to it or to its directory",
		Origin:  anthropic.Origin,
		Flags: func(fs *flag.FlagSet) func() (inference.Provider, []any, error) {
			kindFlag := fs.String("kind", string(anthropic.KindAuto), "the kind of the credential in --key: auto, the kind by the prefix of the credential that each call reads, sk-ant-api for an API key and sk-ant-oat for an OAuth token; key, an API key, sent as x-api-key; or token, an OAuth token of claude setup-token, sent as Authorization: Bearer")
			return func() (inference.Provider, []any, error) {
				kind, err := anthropic.ParseKind(*kindFlag)
				if err != nil {
					return inference.Provider{}, nil, fmt.Errorf("it needs --kind auto, --kind key or --kind token: %w", err)
				}
				provider, err := anthropic.Provider(kind)
				// The line names the setting: with auto, the kind is known only at a call.
				return provider, []any{slog.String("kind", string(kind))}, err
			}
		},
	}.Run(args, stdout, stderr)
}
