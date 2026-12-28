package inference

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// headTimeout bounds the time to read the head of a request, as the Linker
// bounds it on a realm socket. A body and an answer have no bound of time
// here, because a stream can last long.
const headTimeout = 10 * time.Second

// Command is the command of one provider's service: the flags that every
// inference service has, and what is the provider's own.
type Command struct {
	// Name is the name of the binary, such as sealab-svc-anthropic.
	Name string
	// Example is a service name for the help of --name, such as main.anthropic.
	Example string
	// KeyHelp is the help of --key.
	KeyHelp string
	// Origin is the provider's own address, the default of
	// --insecure-upstream.
	Origin string
	// SpanSocket is Config.SpanSocket, which a test sets.
	SpanSocket string
	// Flags adds the provider's own flags to fs. Its result runs after the
	// parse and before the checks of the common flags, so that a wrong value
	// of a flag of the provider is the first refusal. It returns the provider,
	// and the attributes of the line that the service logs at its start. An
	// error of it is the command's error.
	Flags func(fs *flag.FlagSet) func() (Provider, []any, error)
}

// Run runs the service and returns its exit status: 0 after a stop, and 1
// when it cannot start or cannot serve. It prints the help on stdout and
// every error on stderr.
func (c Command) Run(args []string, stdout, stderr io.Writer) int {
	err := c.serve(args, stdout, stderr)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	default:
		fmt.Fprintf(stderr, "%s: %v\n", c.Name, err)
		return 1
	}
}

func (c Command) serve(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet(c.Name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	svc := fs.String("name", "", "the name that it serves, a label or a service name, such as "+c.Example)
	socket := fs.String("socket", "", "the unix socket to serve as a service of the host, in a directory that no task mounts; without it, the program serves as a task that serves the name, in "+service.ServeDir)
	key := fs.String("key", "", c.KeyHelp)
	insecureUpstream := fs.String("insecure-upstream", c.Origin, "INSECURE: send every call, with the credential of this service, to this origin instead of the provider's API, over plain http if the origin says so; the service logs a warning at its start")
	maxCalls := fs.Int("max-calls", DefaultMaxCalls, "the most calls at once of this service; a call above it gets 429")
	maxCallsPerRealm := fs.Int("max-calls-per-realm", DefaultMaxCallsPerRealm, "the most calls at once of one caller's realm path; a call above it gets 429")
	build := c.Flags(fs)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fmt.Fprintf(stdout, "usage: %s --name SERVICE [--socket PATH] --key FILE [OPTION]...\n\nOptions:\n", c.Name)
			fs.PrintDefaults()
		}
		return err
	}
	provider, attrs, err := build()
	if err != nil {
		return err
	}
	if *svc == "" || *key == "" || fs.NArg() != 0 {
		return errors.New("it needs --name and --key, and no argument")
	}
	if err := service.CheckSocketFlag(fs, *svc, *socket); err != nil {
		return err
	}
	if *maxCalls < 1 || *maxCallsPerRealm < 1 {
		return errors.New("it needs --max-calls and --max-calls-per-realm of at least 1")
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	s, err := New(Config{Name: *svc, KeyFile: *key, Provider: provider, Upstream: *insecureUpstream, MaxCalls: *maxCalls, MaxCallsPerRealm: *maxCallsPerRealm, Log: log, Moved: true, SpanSocket: c.SpanSocket})
	if err != nil {
		return err
	}
	defer s.Close()
	return Serve(context.Background(), log, s, *svc, *socket, attrs...)
}

// Serve serves s on the unix socket at socket, or with an empty socket as the
// server of the name svc in a daemon's task, until ctx ends, SIGTERM or
// SIGINT, and returns nil after a stop. It logs the line that the service serves, with
// the service name svc and attrs.
func Serve(ctx context.Context, log *slog.Logger, s *Service, svc, socket string, attrs ...any) error {
	srv := &http.Server{
		Handler: service.Handler(s.Services()...),
		// "OPTIONS *" must reach the rules, as on a realm socket: Go answers it
		// with 200 before the handler sees it.
		DisableGeneralOptionsHandler: true,
		ReadHeaderTimeout:            headTimeout,
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	log.Info("the inference service serves", append([]any{slog.String("service", svc)}, attrs...)...)
	if !s.moved {
		return service.ServeAt(ctx, socket, svc, srv)
	}
	wrap := service.ReadFirstLine(srv, service.StillBound, s.spans)
	if socket == "" {
		return service.ServeNamedWith(ctx, svc, srv, wrap)
	}
	return service.ServeUnixWith(ctx, socket, srv, wrap)
}
