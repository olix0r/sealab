// Command sealab-svc-bsky runs the Bluesky service, as a service of the host or as a task of a daemon:
// it serves one service name on one unix socket, in one mode, for one network. docs/reference/bluesky.md, "The
// Bluesky service", says what the modes read and account do.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"sealab/internal/bsky"
	"sealab/internal/inference"
	"sealab/internal/service"
)

const name = "sealab-svc-bsky"

// defaultPDS is the account's server when --pds is absent.
const defaultPDS = "https://bsky.social"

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
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	err := serve(ctx, args, stdout, stderr)
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	default:
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 1
	}
}

// serve serves until ctx ends.
func serve(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	svc := fs.String("name", "", "the service name that it serves, such as bsky.read")
	socket := fs.String("socket", "", "the unix socket to serve as a service of the host, in a directory that no task mounts; without it, the program serves as a task of a daemon that serves the name, on "+service.ServeDir+"/SERVICE.sock")
	mode := fs.String("mode", "", "what the service does: read or account")
	network := fs.String("network", "bluesky", "the network that the service serves: bluesky or delve")
	upstream := fs.String("insecure-upstream", "", "the origin that the service calls, a scheme (http or https) and a host without a path; for read the default is the network's public AppView, and for account it is --pds; another origin than the mode's default is for a stand-in")
	imageUpstream := fs.String("insecure-image-upstream", "", "read: the origin of the image host, a scheme (http or https) and a host without a path; the default is the network's, and another origin is for a stand-in")
	streamUpstream := fs.String("insecure-stream-upstream", "", "read: the origin of Jetstream, a scheme (ws or wss) and a host without a path; the default is "+bsky.DefaultStreamOrigin+", and another origin is for a stand-in")
	directoryUpstream := fs.String("insecure-directory-upstream", "", "read: the origin of the directory of accounts, a scheme (http or https) and a host without a path, for bluesky; the default is "+bsky.DefaultDirectoryOrigin+", and another origin is for a stand-in, which can name a key of its own for each account")
	account := fs.String("account", "", "account: the handle of the account to sign in to")
	keyFile := fs.String("key", "", "account: the file that holds the app password")
	pds := fs.String("pds", "", "account: the account's server, an https origin; for bluesky the default is "+defaultPDS+", and delve has none and needs it")
	maxLikes := fs.Int("max-likes-per-hour", 20, "account: the most calls of Like in an hour, 0 or more")
	maxReplies := fs.Int("max-replies-per-hour", 20, "account: the most calls of Reply in an hour, 0 or more")
	maxPosts := fs.Int("max-posts-per-hour", 0, "account: the most calls of Post in an hour, 0 or more; with the default 0 the service starts no thread")
	maxFollows := fs.Int("max-follows-per-hour", 0, "account: the most calls of Follow in an hour, 0 or more; with the default 0 the service follows nobody")
	maxUnfollows := fs.Int("max-unfollows-per-hour", 0, "account: the most calls of Unfollow in an hour, 0 or more; with the default 0 the service takes back no follow")
	maxLabeler := fs.Int("max-labeler-per-hour", 4, "account: the most calls of Labeler in an hour, 0 or more")
	maxPacks := fs.Int("max-starter-pack-records-per-hour", 0, "account: the most records that StarterPack writes in an hour, 0 or more, for bluesky; with the default 0 the service keeps no starter pack")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stdout)
			fmt.Fprintf(stdout, "usage: %s --name SERVICE [--socket PATH] --mode read [--network bluesky|delve] [--insecure-upstream URL] [--insecure-image-upstream URL] [--insecure-stream-upstream URL] [--insecure-directory-upstream URL]\n       %s --name SERVICE [--socket PATH] --mode account --account HANDLE --key FILE [--network bluesky|delve] [--pds URL] [--insecure-upstream URL] [--max-likes-per-hour N] [--max-replies-per-hour N] [--max-posts-per-hour N] [--max-follows-per-hour N] [--max-unfollows-per-hour N] [--max-labeler-per-hour N] [--max-starter-pack-records-per-hour N]\n\nOptions:\n", name, name)
			fs.PrintDefaults()
		}
		return err
	}
	if *svc == "" || *mode == "" || fs.NArg() != 0 {
		return errors.New("it needs --name and --mode, and no argument")
	}
	if *mode != "read" && *mode != "account" {
		return fmt.Errorf("--mode is %q, and the modes are read and account", *mode)
	}
	net, ok := bsky.NetworkOf(*network)
	if !ok {
		return fmt.Errorf("--network is %q, and the networks are bluesky and delve", *network)
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	var svcDef service.Service
	var defaultOrigin, defaultImageOrigin string
	var origin, imageOrigin, streamOrigin, directoryOrigin *url.URL
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	// An empty --socket is a fault of a unit, and not a daemon's task.
	if set["socket"] && !filepath.IsAbs(*socket) {
		return errors.New("--socket needs an absolute path")
	}
	if !set["socket"] {
		if !service.ValidServiceName(*svc) {
			return fmt.Errorf("--name is %q, which is not a service name", *svc)
		}
		if _, err := os.Stat(service.ServeDir); err != nil {
			return fmt.Errorf("without --socket it serves as a task of a daemon that serves a name: %w", err)
		}
	}
	for _, f := range []string{"insecure-image-upstream", "insecure-stream-upstream", "insecure-directory-upstream"} {
		if *mode != "read" && set[f] {
			return fmt.Errorf("--%s is for the mode read, and the mode %s takes none", f, *mode)
		}
	}
	for _, f := range []string{"insecure-stream-upstream", "insecure-directory-upstream", "max-labeler-per-hour", "max-starter-pack-records-per-hour"} {
		if !net.Full() && set[f] {
			return fmt.Errorf("--%s is for the network bluesky, and the network %s takes none", f, *network)
		}
	}
	switch *mode {
	case "read":
		for _, f := range []string{"account", "key", "pds", "max-likes-per-hour", "max-replies-per-hour", "max-posts-per-hour", "max-follows-per-hour", "max-unfollows-per-hour", "max-labeler-per-hour", "max-starter-pack-records-per-hour"} {
			if set[f] {
				return fmt.Errorf("--%s is for the mode account, and the mode read takes none", f)
			}
		}
		var err error
		defaultOrigin, defaultImageOrigin = net.Origins()
		if origin, err = originOf("insecure-upstream", *upstream, defaultOrigin, bsky.ParseOrigin); err != nil {
			return err
		}
		if imageOrigin, err = originOf("insecure-image-upstream", *imageUpstream, defaultImageOrigin, bsky.ParseOrigin); err != nil {
			return err
		}
		if net.Full() {
			if streamOrigin, err = originOf("insecure-stream-upstream", *streamUpstream, bsky.DefaultStreamOrigin, bsky.ParseStreamOrigin); err != nil {
				return err
			}
			if directoryOrigin, err = originOf("insecure-directory-upstream", *directoryUpstream, bsky.DefaultDirectoryOrigin, bsky.ParseOrigin); err != nil {
				return err
			}
		}
		svcDef = bsky.New(bsky.Config{Name: *svc, Network: net, Origin: origin, ImageOrigin: imageOrigin, StreamOrigin: streamOrigin, DirectoryOrigin: directoryOrigin, Log: log})
	case "account":
		for f, n := range map[string]int{"max-likes-per-hour": *maxLikes, "max-replies-per-hour": *maxReplies, "max-posts-per-hour": *maxPosts, "max-follows-per-hour": *maxFollows, "max-unfollows-per-hour": *maxUnfollows, "max-labeler-per-hour": *maxLabeler, "max-starter-pack-records-per-hour": *maxPacks} {
			if n < 0 {
				return fmt.Errorf("--%s is %d, and it must be 0 or more", f, n)
			}
		}
		// An account of Delvetown may be on any server, and the sign-in sends
		// the app password there, so no default picks the server.
		if !net.Full() && *pds == "" {
			return fmt.Errorf("the mode account with --network %s needs --pds, the account's server", *network)
		}
		sess, def, o, err := startSession(*account, *keyFile, *pds, *upstream, log)
		if err != nil {
			return err
		}
		defaultOrigin, origin = def, o
		svcDef = bsky.NewAccount(bsky.AccountConfig{Name: *svc, Network: net, Session: sess, Log: log, MaxLikesPerHour: *maxLikes, MaxRepliesPerHour: *maxReplies, MaxPostsPerHour: *maxPosts, MaxFollowsPerHour: *maxFollows, MaxUnfollowsPerHour: *maxUnfollows, MaxLabelerPerHour: *maxLabeler, MaxPackRecordsPerHour: *maxPacks})
	}
	if origin.String() != defaultOrigin {
		log.Warn("the service calls an origin that is not the default of its mode", slog.String("origin", origin.String()))
	}
	if imageOrigin != nil && imageOrigin.String() != defaultImageOrigin {
		log.Warn("the service calls an image origin that is not the default of its mode", slog.String("image_origin", imageOrigin.String()))
	}
	if streamOrigin != nil && streamOrigin.String() != bsky.DefaultStreamOrigin {
		log.Warn("the service calls a stream origin that is not the default of its mode", slog.String("stream_origin", streamOrigin.String()))
	}
	if directoryOrigin != nil && directoryOrigin.String() != bsky.DefaultDirectoryOrigin {
		log.Warn("the service calls a directory origin that is not the default of its mode", slog.String("directory_origin", directoryOrigin.String()))
	}
	srv := &http.Server{Handler: service.Handler(svcDef), ReadHeaderTimeout: headTimeout}
	attrs := []any{slog.String("service", *svc), slog.String("mode", *mode), slog.String("network", *network), slog.String("origin", origin.String())}
	if *mode == "read" {
		attrs = append(attrs, slog.String("image_origin", imageOrigin.String()))
		if streamOrigin != nil {
			attrs = append(attrs, slog.String("stream_origin", streamOrigin.String()), slog.String("directory_origin", directoryOrigin.String()))
		}
	} else {
		attrs = append(attrs, slog.String("account", *account), slog.Int("max_likes_per_hour", *maxLikes), slog.Int("max_replies_per_hour", *maxReplies), slog.Int("max_posts_per_hour", *maxPosts), slog.Int("max_follows_per_hour", *maxFollows), slog.Int("max_unfollows_per_hour", *maxUnfollows))
		if net.Full() {
			attrs = append(attrs, slog.Int("max_labeler_per_hour", *maxLabeler), slog.Int("max_starter_pack_records_per_hour", *maxPacks))
		}
	}
	log.Info("the Bluesky service serves", attrs...)
	if !set["socket"] {
		return service.ServeNamed(ctx, *svc, srv)
	}
	return service.ServeUnix(ctx, *socket, srv)
}

// originOf returns the origin that the flag gives, or fallback when it is
// empty, as parse reads it. which is the flag's name, without the dashes.
func originOf(which, upstream, fallback string, parse func(string) (*url.URL, error)) (*url.URL, error) {
	if upstream == "" {
		upstream = fallback
	}
	o, err := parse(upstream)
	if err != nil {
		return nil, fmt.Errorf("--%s: %w", which, err)
	}
	return o, nil
}

// startSession checks the flags of the mode account, reads the key file once,
// and returns the account's session, the default origin of the mode, and the
// origin that the service calls.
func startSession(account, keyFile, pds, upstream string, log *slog.Logger) (*bsky.Session, string, *url.URL, error) {
	if account == "" || keyFile == "" {
		return nil, "", nil, errors.New("the mode account needs --account and --key")
	}
	if pds == "" {
		pds = defaultPDS
	}
	pdsOrigin, err := bsky.ParseOrigin(pds)
	if err != nil {
		return nil, "", nil, fmt.Errorf("--pds: %w", err)
	}
	if pdsOrigin.Scheme != "https" {
		return nil, "", nil, fmt.Errorf("--pds is %q, and its scheme must be https", pds)
	}
	def := pdsOrigin.String()
	origin, err := originOf("insecure-upstream", upstream, def, bsky.ParseOrigin)
	if err != nil {
		return nil, "", nil, err
	}
	// The service reads the file again at each sign-in. This read stops a
	// start with a key file that cannot serve, and discards the content.
	if _, err := inference.ReadKey(keyFile); err != nil {
		return nil, "", nil, fmt.Errorf("--key: %w", err)
	}
	return bsky.NewSession(bsky.SessionConfig{Origin: origin, Account: account, KeyFile: keyFile, Log: log}), def, origin, nil
}
