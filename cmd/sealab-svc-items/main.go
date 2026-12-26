// Command sealab-svc-items serves one list of open items, under one name, as a
// daemon of a realm or a task that serves. docs/reference/services.md, "A list
// of open items", says how to run it.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/internal/itemservice"
	"tangled.org/olix0r.net/sealab/service"
)

const name = "sealab-svc-items"

// headTimeout bounds the time to read the head of a request, as the Linker
// bounds it on a realm socket.
const headTimeout = 10 * time.Second

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run runs the service and returns its exit status: 0 after a stop, and 1
// when it cannot start or cannot serve. It prints the help on stdout and
// every error on stderr.
func run(args []string, stdout, stderr io.Writer) int {
	err := serve(args, stdout, stderr)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	default:
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 1
	}
}

func serve(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	svc := fs.String("name", "", "the name that it serves, a label or a service name, such as atrt")
	state := fs.String("state", "", "the service's directory on the disk; the list is "+itemservice.File+" in it")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fmt.Fprintf(stdout, "usage: %s --name NAME --state DIR\n\nOptions:\n", name)
			fs.PrintDefaults()
		}
		return err
	}
	if *svc == "" || *state == "" || fs.NArg() != 0 {
		return errors.New("it needs --name and --state, and no argument")
	}
	if !service.ValidServedName(*svc) {
		return fmt.Errorf("--name is %q, which is not a service name: %s", *svc, service.ServedNameForm)
	}
	if !filepath.IsAbs(*state) {
		return errors.New("it needs an absolute --state")
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	s, err := itemservice.New(*svc, *state, log)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: headTimeout}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	log.Info("the items service serves", slog.String("service", *svc), slog.String("state", *state))
	return service.ServeNamed(ctx, *svc, srv)
}
