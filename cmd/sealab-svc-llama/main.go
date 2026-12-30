// Command sealab-svc-llama runs the inference service for a llama.cpp server,
// as a service of the host or as a task that serves: it serves one name on one unix socket, and
// passes each call to POST /v1/messages or POST /v1/decide of the server on
// another unix socket.
// With --server it runs the server as its child, and ends with it; without,
// the server is the host's own. It holds no key.
// docs/reference/inference.md, "The llama service", says what it does.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/inference/llama"
	"tangled.org/olix0r.net/sealab/service"
)

const name = "sealab-svc-llama"

// stopGrace is how long the service waits for the server to end after
// SIGTERM, before it kills the server.
const stopGrace = 5 * time.Second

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
	svc := fs.String("name", "", "the name that it serves, a label or a service name, such as main.llama")
	socket := fs.String("socket", "", "the unix socket to serve as a service of the host, in a directory that no task mounts; without it, the program serves as a task that serves the name, in "+service.ServeDir)
	upstream := fs.String("upstream", "", "the unix socket of the llama.cpp server; the default is upstream.sock in the directory of --socket, or in the directory for temporary files without it")
	server := fs.String("server", "", "the absolute path of the llama.cpp server, which the service runs as its child with the arguments after --, then --host, or the flag of --server-socket-flag, and the upstream path; the service serves at once, so a call before the server listens gets 502; the service ends when the server ends")
	socketFlag := fs.String("server-socket-flag", "--host", "the flag before the upstream path in the command of --server, for a server of the same API that takes its socket by another flag")
	maxCalls := fs.Int("max-calls", inference.DefaultMaxCalls, "the most calls at once of this service; a call above it gets 429")
	maxCallsPerRealm := fs.Int("max-calls-per-realm", inference.DefaultMaxCallsPerRealm, "the most calls at once of one caller's realm path; a call above it gets 429")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fmt.Fprintf(stdout, "usage: %s --name SERVICE [--socket PATH] [--upstream PATH] [--server PROGRAM] [OPTION]... [-- ARG...]\n\nOptions:\n", name)
			fs.PrintDefaults()
		}
		return err
	}
	if *svc == "" || (*server == "" && fs.NArg() != 0) {
		return errors.New("it needs --name, and no argument without --server")
	}
	if *server != "" && !filepath.IsAbs(*server) {
		return errors.New("it needs an absolute --server")
	}
	flagGiven := false
	fs.Visit(func(f *flag.Flag) { flagGiven = flagGiven || f.Name == "server-socket-flag" })
	if flagGiven && (*server == "" || *socketFlag == "") {
		return errors.New("it needs --server and a value with --server-socket-flag")
	}
	if err := service.CheckSocketFlag(fs, *svc, *socket); err != nil {
		return err
	}
	if *upstream == "" {
		dir := filepath.Dir(*socket)
		if *socket == "" {
			// No other task has this directory. The serve directory holds only the sockets of served names, which the Linker dials.
			dir = os.TempDir()
		}
		*upstream = filepath.Join(dir, "upstream.sock")
	}
	if !filepath.IsAbs(*upstream) {
		return errors.New("it needs an absolute --upstream")
	}
	if *maxCalls < 1 || *maxCallsPerRealm < 1 {
		return errors.New("it needs --max-calls and --max-calls-per-realm of at least 1")
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	provider := llama.Provider()
	s, err := inference.New(inference.Config{
		Name: *svc, Provider: provider, Upstream: provider.Origin, Dial: llama.Dial(*upstream),
		MaxCalls: *maxCalls, MaxCallsPerRealm: *maxCallsPerRealm, Log: log,
	})
	if err != nil {
		return err
	}
	defer s.Close()
	if *server == "" {
		return inference.Serve(context.Background(), log, s, *svc, *socket, slog.String("upstream", *upstream))
	}
	return serveWithServer(log, s, *svc, *socket, *upstream, *server, *socketFlag, fs.Args(), stdout, stderr)
}

// serveWithServer runs the server as a child, and serves until a signal, an
// error of the socket, or the end of the server. No path returns while the
// server runs. A stop by signal returns nil; the end of the server by itself
// returns an error that names its exit state, so that systemd restarts the
// unit.
func serveWithServer(log *slog.Logger, s *inference.Service, svc, socket, upstream, server, socketFlag string, args []string, stdout, stderr io.Writer) error {
	// A file of an earlier server at the path would make the new server's bind fail.
	if err := os.Remove(upstream); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// The signals are caught before the server starts, so that none kills the
	// service while the server runs.
	sig, stopSig := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stopSig()
	cmd := exec.Command(server, append(slices.Clone(args), socketFlag, upstream)...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	go func() {
		cmd.Wait()
		close(exited)
	}()
	// Serve adds the signals itself, but returns only after its own shutdown
	// wait: the server must hear SIGTERM at once, as a container's stop gives
	// about 10 seconds in all.
	go func() {
		select {
		case <-sig.Done():
			cmd.Process.Signal(syscall.SIGTERM)
		case <-exited:
		}
	}()
	ctx, end := context.WithCancel(context.Background())
	go func() {
		<-exited
		end()
	}()
	err := inference.Serve(ctx, log, s, svc, socket, slog.String("upstream", upstream))
	select {
	case <-exited:
	default:
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(stopGrace):
			cmd.Process.Kill()
			<-exited
		}
	}
	switch {
	case err != nil:
		return err
	case sig.Err() != nil:
		return nil
	}
	return fmt.Errorf("the server ended: %s", cmd.ProcessState)
}
