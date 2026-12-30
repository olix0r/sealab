package inference

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os/signal"
	"syscall"

	"tangled.org/olix0r.net/sealab/service"
)

// Command is the command of one provider's service: the flags that every
// inference service has, and what is the provider's own.
type Command struct {
	// Name is the name of the binary, such as sealab-svc-anthropic.
	Name string
	// Example is a name for the help of --name, such as anthropic.
	Example string
	// KeyHelp is the help of --key.
	KeyHelp string
	// Origin is the provider's own address, the default of
	// --insecure-upstream.
	Origin string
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
	svc := fs.String("name", "", "the name that it serves, such as "+c.Example)
	key := fs.String("key", "", c.KeyHelp)
	insecureUpstream := fs.String("insecure-upstream", c.Origin, "INSECURE: send every call, with the credential of this service, to this origin instead of the provider's API, over plain http if the origin says so; the service logs a warning at its start")
	maxCalls := fs.Int("max-calls", DefaultMaxCalls, "the most calls at once of this service; a call above it gets 429")
	maxCallsPerRealm := fs.Int("max-calls-per-realm", DefaultMaxCallsPerRealm, "the most calls at once of one caller's realm path; a call above it gets 429")
	build := c.Flags(fs)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fmt.Fprintf(stdout, "usage: %s --name SERVICE --key FILE [OPTION]...\n\nOptions:\n", c.Name)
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
	if *maxCalls < 1 || *maxCallsPerRealm < 1 {
		return errors.New("it needs --max-calls and --max-calls-per-realm of at least 1")
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	s, err := New(Config{Name: *svc, KeyFile: *key, Provider: provider, Upstream: *insecureUpstream, MaxCalls: *maxCalls, MaxCallsPerRealm: *maxCallsPerRealm, Log: log})
	if err != nil {
		return err
	}
	defer s.Close()
	return Serve(context.Background(), log, s, *svc, attrs...)
}

// ServeNamed is service.ServeNamed. A test sets another, because the directory
// of the served names is in a task alone.
var ServeNamed = service.ServeNamed

// Serve serves s as the server of the name svc in a daemon's task, until ctx
// ends, SIGTERM or SIGINT, and returns nil after a stop. It logs the line that
// the service serves, with the name svc and attrs.
func Serve(ctx context.Context, log *slog.Logger, s *Service, svc string, attrs ...any) error {
	srv := service.NewServer(service.Handler(s.Services()...))
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	log.Info("the inference service serves", append([]any{slog.String("service", svc)}, attrs...)...)
	return ServeNamed(ctx, svc, srv)
}
