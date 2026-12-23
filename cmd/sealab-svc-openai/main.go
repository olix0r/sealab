// Command sealab-svc-openai runs the inference service for the provider
// OpenAI, as a service of the host or as a task of a daemon: it serves one service name on one unix
// socket, and passes each call to the Responses API with the credential of
// one key file. docs/reference/inference.md, "The inference service", says what it does.
package main

import (
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/inference/openai"
)

const name = "sealab-svc-openai"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run runs the service: see inference.Command.
func run(args []string, stdout, stderr io.Writer) int {
	return inference.Command{
		Name:    name,
		Example: "main.openai",
		KeyHelp: "the file that holds the credential for OpenAI, an API key or the auth.json of a login of the Codex CLI, read at each call; the group and others must have no access to it or to its directory",
		Origin:  openai.Origin,
		Flags: func(fs *flag.FlagSet) func() (inference.Provider, []any, error) {
			kindFlag := fs.String("kind", string(openai.KindAuto), "the kind of the credential in --key: auto, the kind by the content of the file that each call reads, a JSON object for a login and one line for an API key; key, an API key, sent to the Responses API as Authorization: Bearer; or account, the auth.json of a login of the Codex CLI, whose access token and account id go to the backend of that CLI. The service never refreshes a login and never writes")
			return func() (inference.Provider, []any, error) {
				kind, err := openai.ParseKind(*kindFlag)
				if err != nil {
					return inference.Provider{}, nil, fmt.Errorf("it needs --kind auto, --kind key or --kind account: %w", err)
				}
				provider, err := openai.Provider(kind, nil)
				// The line names the setting: with auto, the kind is known only at a call.
				return provider, []any{slog.String("kind", string(kind))}, err
			}
		},
	}.Run(args, stdout, stderr)
}
