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
	"net/http"
	"os"
	ossignal "os/signal"
	"path/filepath"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// CommandName is the name of the binary of the service.
const CommandName = "sealab-svc-telemetry"

// headTimeout bounds the time to read the head of a request, as the Linker
// bounds it on a realm socket.
const headTimeout = 10 * time.Second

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
// still holds the socket, such as one that is slow and whose queue of
// connections is full.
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
	name := fs.String("name", "", "the name of the service of the host that takes the exports; the Linker sends its spans to the name sealab.telemetry.write alone")
	socket := fs.String("socket", "", "the unix socket of that service, in a directory that no task mounts")
	readName := fs.String("read-name", "", "the name of the service of the host that answers a reader, such as sealab.telemetry.read; without it, the program serves no reader")
	readSocket := fs.String("read-socket", "", "the unix socket of the read service, in a directory of its own that no task mounts; without it, the socket is where the Linker finds the read name: in the directory of that name beside the directory of --socket, under the file name of --socket")
	dir := fs.String("state", "", "the directory of the store, the database "+storeFile+" and the files that SQLite keeps beside it; it exists, and the group and others have no access to it")
	forward := fs.String("forward-socket", "", "the unix socket of the next receiver of OTLP over HTTP, such as a standard collector; each kept export goes to it too")
	maxBytes := fs.Int64("max-bytes", DefaultMaxBytes, "the most bytes of exports to keep; above it the oldest exports go, and the rows that the service read out of them stay")
	maxRows := fs.Int64("max-rows-bytes", DefaultMaxRowsBytes, "the most bytes of the rows that the service reads out of the exports, model calls, calls that wait and spans, by their sizes; above it the rows of the exports that arrived first go")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fmt.Fprintf(stdout, "usage: %s --name SERVICE --socket PATH --state DIR [OPTION]...\n\nOptions:\n", CommandName)
			fs.PrintDefaults()
		}
		return err
	}
	if *name == "" || *socket == "" || *dir == "" || fs.NArg() != 0 {
		return errors.New("it needs --name, --socket and --state, and no argument")
	}
	if !filepath.IsAbs(*socket) || !filepath.IsAbs(*dir) {
		return errors.New("it needs an absolute --socket and an absolute --state")
	}
	if *forward != "" && !filepath.IsAbs(*forward) {
		return errors.New("it needs an absolute --forward-socket")
	}
	if *readName == "" && *readSocket != "" {
		return errors.New("it needs --read-socket with --read-name alone: a socket serves a name")
	}
	// The read name becomes a part of a path below, so it is checked first:
	// an error about that path would name a directory that the name made up.
	if *readName != "" && !service.ValidServiceName(*readName) {
		return fmt.Errorf("%q is no service name", *readName)
	}
	if *readName != "" && *readName == *name {
		return errors.New("the read service needs another name than the service that takes the exports")
	}
	derived := *readName != "" && *readSocket == ""
	if derived {
		// The Linker finds a service at one file name in the directory of
		// its name, and the directories of all names are in one directory.
		*readSocket = filepath.Join(filepath.Dir(filepath.Dir(*socket)), *readName, filepath.Base(*socket))
	}
	if *readSocket != "" && !filepath.IsAbs(*readSocket) {
		return errors.New("it needs an absolute --read-socket")
	}
	if *readSocket != "" && filepath.Clean(*readSocket) == filepath.Clean(*socket) {
		return errors.New("it needs a --read-socket of its own: one socket serves one name")
	}
	if *maxBytes < 1 {
		return errors.New("it needs --max-bytes of at least 1")
	}
	if *maxRows < 1 {
		return errors.New("it needs --max-rows-bytes of at least 1")
	}
	if derived {
		// A socket in a directory that is absent would fail at its bind, with
		// an error of the system that names no cause.
		if st, err := os.Stat(filepath.Dir(*readSocket)); err != nil || !st.IsDir() {
			return fmt.Errorf("the directory %s of the read service is absent: its unit makes and mounts it with --also %s, or --read-socket names the socket", filepath.Dir(*readSocket), *readName)
		}
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	s, err := New(Config{Name: *name, ReadName: *readName, Dir: *dir, MaxBytes: *maxBytes, MaxRowsBytes: *maxRows, ForwardSocket: *forward, Log: log})
	if err != nil {
		return err
	}
	defer s.Close()
	server := func(services []service.Service) *http.Server {
		srv := &http.Server{
			Handler: service.Handler(services...),
			// "OPTIONS *" must reach the rules, as on a realm socket: Go answers it
			// with 200 before the handler sees it.
			DisableGeneralOptionsHandler: true,
			ReadHeaderTimeout:            headTimeout,
		}
		// A shutdown waits for each call, and a follow ends only when its
		// caller goes or the service says so.
		srv.RegisterOnShutdown(s.EndFollows)
		return srv
	}
	// service.ServeUnix removes a socket that is in its place, which is right
	// for one that this program left behind and wrong for one that another
	// program serves: that program would run on with no socket, and this one
	// would answer under its name. So this start takes no socket that
	// answers.
	//
	// The check holds at this start alone, and it does not make a name the
	// name of one program. Nothing checks the other program's start, and a
	// listener removes its socket's path when it closes, so a stop of
	// either program removes what is at the path then, the other's socket
	// too. The operator keeps the second name apart from every other unit:
	// a unit has one name of its own, and nothing else does that for the
	// second.
	for _, path := range []string{*socket, *readSocket} {
		if path != "" && served(path) {
			return fmt.Errorf("the socket %s is served by another program: a name has one program, so stop the other one, or give this service another name", path)
		}
	}
	ctx, stop := ossignal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	log.Info("the telemetry service serves", slog.String("service", *name), slog.String("read_service", *readName), slog.String("state", *dir), slog.Bool("forward", *forward != ""))
	if *readSocket == "" {
		return service.ServeUnix(ctx, *socket, server(s.Services()))
	}
	// Each service has its socket, and one that cannot serve ends both.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 2)
	go func() { done <- service.ServeUnix(ctx, *socket, server(s.Services())) }()
	go func() { done <- service.ServeUnix(ctx, *readSocket, server(s.ReadServices())) }()
	err = <-done
	cancel()
	return errors.Join(err, <-done)
}
