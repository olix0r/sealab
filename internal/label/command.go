//go:build cgo

package label

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	ossignal "os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"tangled.org/olix0r.net/sealab/internal/bsky"
	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// CommandName is the name of the binary of the service.
const CommandName = "sealab-svc-label"

// PublicDir and PublicSocket are where the public socket is, below --state.
// The directory holds the socket alone, so that the unit of a tunnel can
// mount it without the database.
const (
	PublicDir    = "public"
	PublicSocket = "label.sock"
)

// Run runs the service and returns its exit status: 0 after a stop, and 1
// when it cannot start or cannot serve. It prints the help on stdout and
// every error on stderr.
func Run(args []string, stdout, stderr io.Writer) int {
	ctx, stop := ossignal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	err := serve(ctx, args, stdout, stderr)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	default:
		fmt.Fprintf(stderr, "%s: %v\n", CommandName, err)
		return 1
	}
}

func serve(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet(CommandName, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	name := fs.String("name", "", "the service name that it serves, such as bsky.label")
	socket := fs.String("socket", "", "the unix socket of the calls, as a service of the host, in a directory that no task mounts; without it, the program serves as a task of a daemon that serves the name, in "+service.ServeDir)
	dir := fs.String("state", "", "the directory of the log, the database "+storeFile+"; it exists, and the group and others have no access to it; the program makes "+PublicDir+" in it, for the public socket")
	keyFile := fs.String("key", "", "the file that holds the signing key: 32 bytes as 64 hexadecimal digits")
	did := fs.String("did", "", "the DID of the labeler")
	var values []string
	fs.Func("value", "a label value that Apply and Remove take, from a to z and -, at most 64 characters; the flag repeats, and one is required", func(v string) error {
		values = append(values, v)
		return nil
	})
	perHour := fs.Int("max-changes-per-hour", 4000, "the most changes of the log in an hour, 0 or more")
	perSecond := fs.Int("max-changes-per-second", 4, "the most changes of the log in a second, 0 or more")
	maxStreams := fs.Int("max-streams", 64, "the most streams of subscribeLabels at once, 1 or more")
	firstSeq := int64(1)
	fs.Func("first-seq", fmt.Sprintf("the sequence number of the first entry of an empty log, a whole number from 1 to %d (default 1); a log with entries goes on from its newest entry", int64(MaxFirstSeq)), func(v string) error {
		n, err := strconv.ParseUint(v, 10, 63)
		if err != nil || n < 1 || n > MaxFirstSeq {
			return fmt.Errorf("it must be a whole number from 1 to %d", int64(MaxFirstSeq))
		}
		firstSeq = int64(n)
		return nil
	})
	var appeals string
	fs.Func("appeals", "take the appeal of an account on the public socket, and exclude the account from each value; `NAME` is the service that gives the key of an account, with the endpoint SigningKey, such as bsky.read; its socket is NAME/"+host.SocketName+" in the directory above that of --socket, and without --socket it is a name of the task's realm; it may be down, and an appeal then fails", func(v string) error {
		if !host.ValidName(v) {
			return errors.New("it must be the name of a service of the host")
		}
		appeals = v
		return nil
	})
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fmt.Fprintf(stdout, "usage: %s --name SERVICE [--socket PATH] --state DIR --key FILE --did DID --value VALUE [--value VALUE]... [OPTION]...\n\nOptions:\n", CommandName)
			fs.PrintDefaults()
		}
		return err
	}
	if *name == "" || *dir == "" || *keyFile == "" || *did == "" || len(values) == 0 || fs.NArg() != 0 {
		return errors.New("it needs --name, --state, --key, --did and at least one --value, and no argument")
	}
	if !service.ValidServiceName(*name) {
		return fmt.Errorf("%q is no service name", *name)
	}
	if err := service.CheckSocketFlag(fs, *name, *socket); err != nil {
		return err
	}
	if !filepath.IsAbs(*dir) {
		return errors.New("it needs an absolute --state")
	}
	if !bsky.ValidDID(*did) {
		return fmt.Errorf("--did is %q, and it must be a DID: did:plc: and 24 characters of base32 in lower case, or did:web: and a host", *did)
	}
	seen := map[string]bool{}
	for _, v := range values {
		if !bsky.LabelValueForm.MatchString(v) {
			return fmt.Errorf("--value is %q, and it must match %s", v, bsky.LabelValueForm)
		}
		if seen[v] {
			return fmt.Errorf("--value %q is given twice", v)
		}
		seen[v] = true
	}
	for f, n := range map[string]int{"max-changes-per-hour": *perHour, "max-changes-per-second": *perSecond} {
		if n < 0 {
			return fmt.Errorf("--%s is %d, and it must be 0 or more", f, n)
		}
	}
	if *maxStreams < 1 {
		return fmt.Errorf("--max-streams is %d, and it must be 1 or more", *maxStreams)
	}
	var dialKeys func(context.Context) (net.Conn, error)
	switch {
	case appeals != "" && *socket == "":
		// The realm of the task holds the name, and the Linker states the caller.
		if appeals == *name {
			return errors.New("--appeals names this service, and it must name another service")
		}
		dialKeys = func(ctx context.Context) (net.Conn, error) {
			return new(net.Dialer).DialContext(ctx, "unix", service.RealmSocket)
		}
	case appeals != "":
		// The Linker finds each service in a directory of its name, and those
		// directories are in one directory.
		dir := filepath.Dir(filepath.Dir(*socket))
		if appeals == *name || host.SocketPath(dir, appeals) == filepath.Clean(*socket) {
			return errors.New("--appeals names this service or its own socket, and it must name another service")
		}
		services, err := host.DirAt(dir)
		if err != nil {
			return fmt.Errorf("--appeals: %w", err)
		}
		dialKeys = func(ctx context.Context) (net.Conn, error) { return services.Dial(ctx, appeals) }
	}
	key, err := ReadKey(*keyFile)
	if err != nil {
		return fmt.Errorf("--key: %w", err)
	}
	publicDir := filepath.Join(*dir, PublicDir)
	if err := os.Mkdir(publicDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if st, err := os.Stat(publicDir); err != nil || !st.IsDir() {
		return fmt.Errorf("%s is not a directory", publicDir)
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	l, err := New(Config{Name: *name, Dir: *dir, DID: *did, Key: key, Values: values, MaxPerHour: *perHour, MaxPerSecond: *perSecond, MaxStreams: *maxStreams, FirstSeq: firstSeq, KeyService: appeals, DialKeys: dialKeys, Log: log})
	if err != nil {
		return err
	}
	defer l.Close()
	newest, err := l.Newest()
	if err != nil {
		return err
	}
	attrs := []any{slog.String("service", *name), slog.String("did", *did), slog.String("values", strings.Join(values, ",")),
		slog.Int("max_changes_per_hour", *perHour), slog.Int("max_changes_per_second", *perSecond), slog.Int("max_streams", *maxStreams),
		slog.Int64("newest_seq", newest), slog.String("public_key", l.PublicKey())}
	if appeals != "" {
		attrs = append(attrs, slog.String("key_service", appeals))
	}
	log.Info("the label service serves", attrs...)
	// Each socket has its server, and one that cannot serve ends both.
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	calls := &http.Server{Handler: service.Handler(l.Service()), ReadHeaderTimeout: defaultHeadTimeout}
	done := make(chan error, 2)
	go func() { done <- service.ServeAt(ctx, *socket, *name, calls) }()
	go func() { done <- service.ServeUnix(ctx, filepath.Join(publicDir, PublicSocket), l.PublicServer()) }()
	err = <-done
	stop()
	return errors.Join(err, <-done)
}
