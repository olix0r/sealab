// Command sealab runs the Linker and the Runner, and calls the root realm.
// Under the name git-remote-sealab, it is git's helper for a remote
// sealab::NAME (docs/reference/git.md, "The git service"). Under the name sealab-proxy,
// it is the proxy of a program of a task (docs/reference/agents.md, "The proxy").
// Under the name of a harness it is the front of that harness, and under the
// name sealab-claude-inbox the command of a hook (docs/reference/agents.md,
// "The fronts").
package main

import (
	"os"
	"path/filepath"

	"tangled.org/olix0r.net/sealab/internal/cli"
	"tangled.org/olix0r.net/sealab/internal/front"
	"tangled.org/olix0r.net/sealab/internal/gitservice"
	"tangled.org/olix0r.net/sealab/internal/proxy"
)

func main() {
	name := filepath.Base(os.Args[0])
	if name == proxy.Name || name == "sealab" && len(os.Args) > 1 && os.Args[1] == "proxy" {
		proxy.UnblockStops()
	}
	switch {
	case name == gitservice.HelperName:
		os.Exit(cli.RemoteHelper(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.LookupEnv))
	case name == proxy.Name:
		os.Exit(cli.ProxyMain(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.LookupEnv))
	case front.Is(name):
		os.Exit(front.Run(front.Config{Name: name, Args: os.Args[1:], Environ: os.Environ(), Socket: cli.RealmSocket(os.LookupEnv)}))
	case name == front.HookName:
		os.Exit(front.Hook(front.HookConfig{Args: os.Args[1:], Environ: os.Environ(), Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr}))
	}
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr, os.LookupEnv))
}
