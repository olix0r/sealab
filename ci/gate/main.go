// Command gate runs the whole suite of sealab on a commit, and serves the
// results under one name. It is a tool of sealab's own development.
// docs/reference/building.md, "The gate", says how to run it and call it.
//
// "gate suite DIR" is the program of the task of a run: it runs the suite on
// the source in DIR/src, and writes the output and a report in DIR.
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
	if len(args) == 2 && args[0] == "suite" {
		err = writeReport(ctx, args[1])
	} else {
		err = serve(ctx, args, os.Stderr)
	}
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(os.Stderr, "gate: %v\n", err)
		return 1
	}
	return 0
}

func writeReport(ctx context.Context, dir string) error {
	rep := runSuite(ctx, dir)
	data, err := json.Marshal(rep)
	if err != nil {
		return err
	}
	return replace(filepath.Join(dir, reportFile), data)
}

func serve(ctx context.Context, args []string, stderr io.Writer) error {
	cfg := config{Socket: service.RealmSocket}
	fs := flag.NewFlagSet("gate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&cfg.Name, "name", "", "the name that it serves, a label or a service name")
	fs.StringVar(&cfg.State, "state", "", "the gate's directory on the disk")
	fs.StringVar(&cfg.Work, "work", "/vol/work", "the volume of the runs, at this path in the gate's realm and in that of the runs")
	fs.StringVar(&cfg.Realm, "realm", "suite", "the realm of the runs, directly below the gate's")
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
	case !filepath.IsAbs(cfg.State) || !filepath.IsAbs(cfg.Work):
		return errors.New("it needs an absolute --state and --work")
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
