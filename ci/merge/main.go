// Command merge brings finished branches to main: it joins a branch with the
// latest main, asks the gate for the result of the joined commit, and pushes
// that commit when the gate passes and no check stays for a host. It serves
// one name. It is a tool of sealab's own development.
// docs/reference/building.md, "The merge queue", says how to run it and call it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"tangled.org/olix0r.net/sealab/service"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if err := serve(ctx, os.Args[1:], os.Stderr); err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(os.Stderr, "merge: %v\n", err)
		os.Exit(1)
	}
}

func serve(ctx context.Context, args []string, stderr io.Writer) error {
	cfg := config{Socket: service.RealmSocket}
	fs := flag.NewFlagSet("merge", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&cfg.Name, "name", "", "the name that it serves, a label or a service name")
	fs.StringVar(&cfg.State, "state", "", "the queue's directory on the disk")
	fs.StringVar(&cfg.Remote, "remote", "sealab::s/git", "the git remote")
	fs.StringVar(&cfg.Gate, "gate", "/ci/gate", "the name of the gate that it calls")
	fs.StringVar(&cfg.Main, "main", "main", "the branch that it moves")
	fs.StringVar(&cfg.Try, "try", "queue/try", "the working branch, which holds the commit that the gate runs")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch {
	case cfg.Name == "" || cfg.State == "" || fs.NArg() != 0:
		return errors.New("it needs --name and --state, and no argument")
	case !service.ValidServedName(cfg.Name):
		return fmt.Errorf("--name is %q, which is not a service name: %s", cfg.Name, service.ServedNameForm)
	case !filepath.IsAbs(cfg.State):
		return errors.New("it needs an absolute --state")
	case !strings.HasPrefix(cfg.Gate, "/"):
		return errors.New("--gate is the path of a name, such as /ci/gate")
	case cfg.Main == "" || cfg.Try == "" || cfg.Main == cfg.Try:
		// The queue rewinds the working branch.
		return errors.New("--main and --try name two different branches")
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	q, err := newQueue(cfg, logger)
	if err != nil {
		return err
	}
	// The worker ends with the service, and the queue waits for it.
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		q.work(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	logger.Info("the queue serves", slog.String("service", cfg.Name), slog.String("main", cfg.Main), slog.String("state", cfg.State))
	return service.ServeNamed(ctx, cfg.Name, service.NewServer(service.Handler(q.services()...)))
}
