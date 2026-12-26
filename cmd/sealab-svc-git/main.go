// Command sealab-svc-git runs the git service, as a service of the host or as a task that serves: it
// serves one name on one unix socket, for one remote. docs/reference/git.md,
// "The git service", says what it does.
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
	"strings"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/internal/gitservice"
	"tangled.org/olix0r.net/sealab/service"
)

const name = "sealab-svc-git"

// headTimeout bounds the time to read the head of a request, as the Linker
// bounds it on a realm socket.
const headTimeout = 10 * time.Second

// copyDir is the directory of the copy of the remote, in the state's
// directory.
const copyDir = "copy.git"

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

// patterns is the flag --allow, which may repeat.
type patterns []string

func (p *patterns) String() string { return strings.Join(*p, " ") }
func (p *patterns) Set(v string) error {
	if !gitservice.ValidPattern(v) {
		return fmt.Errorf("%q is not the name of a ref that starts with refs/ and has at most one *", v)
	}
	*p = append(*p, v)
	return nil
}

// server is the server of the service, whose calls end after timeout. The
// service ends a call whose body still moves, and the read's deadline ends a
// read of a body that stops, which the service cannot end. The answer has
// headTimeout more, so that the error of a call that ended can be sent.
func server(h http.Handler, timeout time.Duration) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: headTimeout, ReadTimeout: timeout, WriteTimeout: timeout + headTimeout}
}

func serve(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	svc := fs.String("name", "", "the name that it serves, a label or a service name, such as git.sealab")
	socket := fs.String("socket", "", "the unix socket to serve as a service of the host, in a directory that no task mounts; without it, the program serves as a task that serves the name, in "+service.ServeDir)
	state := fs.String("state", "", "the service's directory on the disk; the copy of the remote is "+copyDir+" in it")
	remote := fs.String("remote", "", "the URL of the remote, as git takes it, such as src@localhost:sealab.git")
	key := fs.String("key", "", "the file of the private key of SSH, of mode 0600 or 0400; the file "+gitservice.KnownHosts+" in its directory holds the remote's host key")
	address := fs.String("address", "", "the DNS name or the IP address that SSH dials in the place of the host of --remote; the port stays, and the host key is that of the host of --remote; it needs --key and a --remote over SSH")
	maxPush := fs.Int64("max-push", gitservice.DefaultMaxPush, "the most bytes of a push that the service reads; a push of more is refused")
	maxCalls := fs.Int("max-calls", gitservice.DefaultMaxCalls, "the most calls that run at once; one more answers unavailable")
	timeout := fs.Duration("timeout", gitservice.DefaultTimeout, "the time after which a call ends, also one whose body still moves")
	var allow patterns
	fs.Var(&allow, "allow", "a pattern of the refs that a caller may push: a ref's full name, or a name with one *, which matches any run of characters, as in a refspec; it may repeat; without it, the service pushes no ref")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fmt.Fprintf(stdout, "usage: %s --name SERVICE [--socket PATH] --state DIR --remote URL [--allow PATTERN]... [--key FILE] [--address ADDRESS] [--max-push BYTES] [--max-calls N] [--timeout DURATION]\n\nOptions:\n", name)
			fs.PrintDefaults()
		}
		return err
	}
	if *svc == "" || *state == "" || *remote == "" || fs.NArg() != 0 {
		return errors.New("it needs --name, --state and --remote, and no argument")
	}
	if err := service.CheckSocketFlag(fs, *svc, *socket); err != nil {
		return err
	}
	if !filepath.IsAbs(*state) {
		return errors.New("it needs an absolute --state")
	}
	for flag, v := range map[string]int64{"--max-push": *maxPush, "--max-calls": int64(*maxCalls), "--timeout": int64(*timeout)} {
		if v <= 0 {
			return fmt.Errorf("%s must be above 0", flag)
		}
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	s, err := gitservice.New(gitservice.Config{
		Name:     *svc,
		Remote:   *remote,
		Copy:     filepath.Join(*state, copyDir),
		Allow:    allow,
		Key:      *key,
		Address:  *address,
		Log:      log,
		Env:      []string{"PATH=" + os.Getenv("PATH")},
		MaxPush:  *maxPush,
		MaxCalls: *maxCalls,
		Timeout:  *timeout,
	})
	if err != nil {
		return err
	}
	srv := server(s.Handler(), *timeout)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	serves := []any{slog.String("service", *svc), slog.String("remote", *remote)}
	if *address != "" {
		serves = append(serves, slog.String("address", *address))
	}
	log.Info("the git service serves", append(serves,
		slog.String("allow", allow.String()), slog.Bool("key", *key != ""),
		slog.Int64("max_push", *maxPush), slog.Int("max_calls", *maxCalls), slog.Duration("timeout", *timeout))...)
	return service.ServeAt(ctx, *socket, *svc, srv)
}
