//go:build cgo

package telemetry

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	ossignal "os/signal"
	"path/filepath"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/service"
)

// CommandName is the name of the binary of the service.
const CommandName = "sealab-svc-telemetry"

// Run runs the service and returns its exit status: 0 after a stop, and 1
// when it cannot start or cannot serve. It prints the help on stdout and
// every error on stderr.
func Run(args []string, stdout, stderr io.Writer) int {
	err := serve(context.Background(), args, stdout, stderr)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	default:
		fmt.Fprintf(stderr, "%s: %v\n", CommandName, err)
		return 1
	}
}

// served reports whether a program holds the unix socket at path. A socket
// that a program left behind refuses a connection, and a path with nothing
// has none: nothing serves those. Any other failure is of a program that
// still holds the socket, such as a server of connect/v1, whose socket takes no
// stream, and one that is slow and whose queue of connections is full.
func served(path string) bool {
	c, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		return !errors.Is(err, syscall.ECONNREFUSED) && !errors.Is(err, fs.ErrNotExist)
	}
	c.Close()
	return true
}

func serve(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet(CommandName, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	socket := fs.String("socket", "", "the unix socket on which the program serves "+otlp.WriteName+" and "+otlp.ReadName+" to the Linker, which names it with --telemetry; no task mounts its directory")
	dir := fs.String("state", "", "the directory of the store, the database "+storeFile+" and the files that SQLite keeps beside it; it exists, and the group and others have no access to it")
	forward := fs.String("forward-socket", "", "the unix socket of the next receiver of OTLP over HTTP, such as a standard collector; each kept export goes to it too")
	maxBytes := fs.Int64("max-bytes", DefaultMaxBytes, "the most bytes of exports to keep; above it the oldest exports go, and the rows that the service read out of them stay")
	maxRows := fs.Int64("max-rows-bytes", DefaultMaxRowsBytes, "the most bytes of the rows that the service reads out of the exports, model calls, calls that wait and spans, by their sizes; above it the rows of the exports that arrived first go")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fmt.Fprintf(stdout, "usage: %s --socket PATH --state DIR [OPTION]...\n\nOptions:\n", CommandName)
			fs.PrintDefaults()
		}
		return err
	}
	if *socket == "" || *dir == "" || fs.NArg() != 0 {
		return errors.New("it needs --socket and --state, and no argument")
	}
	if !filepath.IsAbs(*socket) || !filepath.IsAbs(*dir) {
		return errors.New("it needs an absolute --socket and an absolute --state")
	}
	if *forward != "" && !filepath.IsAbs(*forward) {
		return errors.New("it needs an absolute --forward-socket")
	}
	if *maxBytes < 1 {
		return errors.New("it needs --max-bytes of at least 1")
	}
	if *maxRows < 1 {
		return errors.New("it needs --max-rows-bytes of at least 1")
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	s, err := New(Config{Dir: *dir, MaxBytes: *maxBytes, MaxRowsBytes: *maxRows, ForwardSocket: *forward, Log: log})
	if err != nil {
		return err
	}
	defer s.Close()
	srv := service.NewServer(service.Handler(append(s.Services(), s.ReadServices()...)...))
	// A shutdown waits for each call, and a follow ends only when its caller
	// goes or the service says so.
	srv.RegisterOnShutdown(s.EndFollows)
	// service.ServeAt removes a socket that is in its place, which is right
	// for one that this program left behind and wrong for one that another
	// program serves: that program would run on with no socket, and this one
	// would answer in its place. So this start takes no socket that answers.
	// The check holds at this start alone: nothing checks the other program's
	// start.
	if served(*socket) {
		return fmt.Errorf("the socket %s is served by another program: stop that program, or name another socket", *socket)
	}
	ctx, stop := ossignal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	log.Info("the telemetry service serves", slog.String("socket", *socket), slog.String("state", *dir), slog.Bool("forward", *forward != ""))
	return service.ServeAt(ctx, *socket, srv, otlp.WriteName, otlp.ReadName)
}
