// Command sealab runs the Linker and the Runner, and calls the root realm.
// Under the name git-remote-sealab, it is git's helper for a remote
// sealab::NAME (docs/reference/git.md, "The git service"). Under the name sealab-proxy,
// it is the entry wrapper of a task's container (docs/reference/agents.md, "The proxy").
package main

import (
	"os"
	"path/filepath"

	"tangled.org/olix0r.net/sealab/internal/cli"
	"tangled.org/olix0r.net/sealab/internal/gitservice"
	"tangled.org/olix0r.net/sealab/internal/proxy"
)

func main() {
	switch filepath.Base(os.Args[0]) {
	case gitservice.HelperName:
		os.Exit(cli.RemoteHelper(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.LookupEnv))
	case proxy.Name:
		os.Exit(cli.ProxyMain(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.LookupEnv))
	}
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr, os.LookupEnv))
}
