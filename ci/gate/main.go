// Command gate runs the whole suite of sealab on a commit, and serves the
// results under one name. It is a tool of sealab's own development.
// docs/reference/building.md, "The gate", says how to run it and call it.
//
// "gate fetch DIR" is the program of the first task of a run: it fetches the
// crates of the source in DIR/src, and writes what it could not in DIR.
// "gate suite DIR" is the program of the second: it builds the programs of the
// source, runs the suite on it, and writes the output and a report in DIR.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"tangled.org/olix0r.net/sealab/service"
)

func main() { os.Exit(run(os.Args[1:])) }

// run runs the gate, or the suite, and returns its exit status.
func run(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	var err error
	switch {
	case len(args) == 2 && args[0] == "suite":
		err = writeJSON(args[1], reportFile, runSuite(ctx, args[1]))
	case len(args) == 2 && args[0] == "fetch":
		err = writeJSON(args[1], fetchFile, fetch(ctx, args[1]))
	default:
		err = serve(ctx, args, os.Stderr)
	}
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(os.Stderr, "gate: %v\n", err)
		return 1
	}
	return 0
}

func writeJSON(dir, name string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return replace(filepath.Join(dir, name), data)
}

func serve(ctx context.Context, args []string, stderr io.Writer) error {
	cfg := config{Socket: service.RealmSocket}
	fs := flag.NewFlagSet("gate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&cfg.Name, "name", "", "the name that it serves, a label or a service name")
	fs.StringVar(&cfg.State, "state", "", "the gate's directory on the disk")
	fs.StringVar(&cfg.Work, "work", "/vol/work", "the volume of the runs, at this path in the gate's realm and in that of the runs")
	fs.StringVar(&cfg.Realm, "realm", "suite", "the realm of the runs, directly below the gate's")
	fs.StringVar(&cfg.Fetch, "fetch", "fetch", "the realm of the fetch of the crates, directly below the gate's")
	fs.StringVar(&cfg.Crates, "crates", "/vol/crates", "the volume of the crates, at this path in the realm of the fetch and in that of the runs")
	fs.StringVar(&cfg.Image, "image", "dev", "the word of the image of the runs")
	fs.StringVar(&cfg.Remote, "remote", "sealab::git", "the git remote of the commits")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch {
	case cfg.Name == "" || cfg.State == "" || fs.NArg() != 0:
		return errors.New("it needs --name and --state, and no argument")
	case !service.ValidServedName(cfg.Name):
		return fmt.Errorf("--name is %q, which is not a service name: %s", cfg.Name, service.ServedNameForm)
	case !filepath.IsAbs(cfg.State) || !filepath.IsAbs(cfg.Work) || !filepath.IsAbs(cfg.Crates):
		return errors.New("it needs an absolute --state, --work and --crates")
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	g, err := newGate(cfg, logger)
	if err != nil {
		return err
	}
	// The worker ends with the service, and the gate waits for it.
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.work(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	logger.Info("the gate serves", slog.String("service", cfg.Name), slog.String("state", cfg.State))
	return service.ServeNamed(ctx, cfg.Name, service.NewServer(service.Handler(g.services()...)))
}
