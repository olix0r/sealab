package cli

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
	"strconv"
	"syscall"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// Getenv looks up an environment variable, as os.LookupEnv does.
type Getenv func(string) (string, bool)

// Main runs the command with the process's standard input and returns its
// exit status.
func Main(args []string, stdout, stderr io.Writer, getenv Getenv) int {
	return Run(args, os.Stdin, stdout, stderr, getenv)
}

// Run runs the command and returns its exit status: 0 when done, 1 when a
// call failed, 2 for a misuse, and for "task wait" and "task run" the task's
// own status.
//
// The command is a noun and a verb. The commands runner and linker
// run the system's own parts in their units, and no help that a user reads
// names them. The command skill prints the guide of an agent, and is no noun:
// alone, it prints the core of the guide, with a topic it prints that topic,
// where a noun alone prints its help. The command version says which build the
// binary is, and is no noun either. The command proxy serves the address of one
// service while a command runs, and is no noun. The core has at most 400 words, 40 lines
// and 2,400 bytes, and each topic a bound of words (TestTheGuideKeepsItsSizes).
// No guide text states a rule that a help states: the help of a command is the
// home of its rules.
// TestTheGuideNamesEachCommandThatAnAgentUses reads the core and the topics
// together, through wholeGuide.
// TestTheGuideSaysWhatRealmShowPrintsInATask reads the core, and
// TestTheGuideSaysWhichNameAnAgentNeedsInItsRealm reads the agent topic.
// See the comment of guide in skill.go.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv Getenv) int {
	if len(args) == 0 {
		fmt.Fprint(stdout, topHelp())
		return 0
	}
	noun, rest := args[0], args[1:]
	var err error
	switch noun {
	case "-h", "--help", "-help":
		fmt.Fprint(stdout, topHelp())
		return 0
	case "help":
		return help(rest, stdout, stderr)
	case "runner":
		err = runRunner(rest, stdout, stderr)
	case "linker":
		err = runLinker(rest, stdout, stderr, getenv)
	case "version":
		return runVersion(rest, stdout, stderr)
	case "skill":
		return runSkill(rest, stdin, stdout, stderr, getenv)
	case "proxy":
		return runProxyService(rest, stdin, stdout, stderr, getenv)
	case "top":
		return runTop(rest, stdin, stdout, stderr, getenv)
	default:
		return runNoun(noun, rest, stdin, stdout, stderr, getenv)
	}
	return report(err, false, "", stdout, stderr)
}

// newFlags makes a flag set that prints its errors on stderr.
func newFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("sealab "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {}
	return fs
}

func parse(fs *flag.FlagSet, args []string, stdout io.Writer) error {
	err := fs.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fs.SetOutput(stdout)
		fmt.Fprintf(stdout, "usage: %s [OPTION]... [ARGUMENT]...\n\nOptions:\n", fs.Name())
		fs.PrintDefaults()
	}
	return err
}

// signalContext ends at SIGTERM or SIGINT.
func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
}

// userManager is what the Runner runs on.
type userManager interface {
	runner.Manager
	runner.Watcher
	Close() error
}

// newUserManager connects to the user manager of the account, whose cgroup
// tree is at cgroup. A test gives a stand-in.
var newUserManager = func(cgroup string) (userManager, error) {
	m, err := runner.NewSystemd()
	if err != nil {
		return nil, err
	}
	m.Cgroup = cgroup
	return m, nil
}

func runRunner(args []string, stdout, stderr io.Writer) error {
	r, socket, cgroup, err := parseRunner(args, stdout, stderr)
	if err != nil {
		return err
	}
	// Before the Runner asks the host for anything, and before its watch
	// sweeps the output directory of the Runner that serves.
	if err := service.Unserved(socket); err != nil {
		return fmt.Errorf("the Runner does not start: %w", err)
	}
	m, err := newUserManager(cgroup)
	if err != nil {
		return fmt.Errorf("cannot connect to the user manager: %w", err)
	}
	defer m.Close()
	log := slog.New(slog.NewTextHandler(stderr, nil))
	r.Manager, r.Watcher, r.Log = m, m, log
	ctx, stop := signalContext()
	defer stop()
	if err := r.StartPodman(ctx); err != nil {
		return fmt.Errorf("the Runner does not start: %w", err)
	}
	if r.SealabImage != "" {
		if err := r.FindSealabImage(ctx); err != nil {
			return fmt.Errorf("the Runner does not start: %w", err)
		}
	}
	r.FindCAFile(ctx)
	// Watch sweeps the output directory once it has a listing that no
	// reload of systemd overlapped.
	go r.Watch(ctx)
	srv := service.NewServer(service.Handler(r.Services()...))
	// A held Wait answers at once at shutdown, so that it does not hold
	// the shutdown for its whole time.
	srv.RegisterOnShutdown(r.Close)
	return service.ServeUnix(ctx, socket, srv)
}

// parseRunner reads the arguments of the command runner, and returns the Runner
// that they make, which has no manager yet, its socket and its cgroup tree.
func parseRunner(args []string, stdout, stderr io.Writer) (r *runner.Runner, socketPath, cgroupDir string, err error) {
	fail := func(err error) (*runner.Runner, string, string, error) { return nil, "", "", err }
	fs := newFlags("runner", stderr)
	socket := fs.String("socket", "", "the unix socket to serve")
	podman := fs.String("podman", "/usr/bin/podman", "the path of podman on the host")
	realms := fs.String("realms", "", "the directory that holds the realm directories, at the same path here and on the host; the Runner only reads it")
	output := fs.String("output", "", "the directory of the files that hold what each task printed on standard output, of the seccomp profile of the tasks, and of podman.sock, the socket of podman's service, whose path is at most 107 bytes; at the same path here and on the host; on a disk, not on a tmpfs")
	limit := fs.Int64("output-limit", runner.DefaultOutputLimit, "the number of bytes of a task's standard output that the Runner keeps, the first ones, at most 1 GiB, and the bound of an answer with the end of its log")
	sealabTether := fs.String("sealab-tether", "", "the absolute path of sealab-tether on the host, which carries the streams of each task in the place of podman's monitor, and makes a task's network from its tethers; the Runner does not start without it")
	sealabRunsc := fs.String("sealab-runsc", "", "the absolute path of gVisor's runsc on the host, under which each task under sandbox runs; without it, the Runner refuses each such task")
	sealabImage := fs.String("sealab-image", "", "the full name of the image sealab in the host's storage, such as localhost/sealab:dev, which each task then gets at /run/sealab-bin, so that its image needs no part of sealab; without it, each image holds sealab itself")
	caFile := fs.String("ca-file", host.CAFile, "the absolute path of the host's bundle of certificate authorities, which a task with a network or with tethers gets, read-only, at "+runner.CAPath+"; with --ca-file=, no task gets one")
	systemdCat := fs.String("systemd-cat", "/usr/bin/systemd-cat", "the path of systemd-cat on the host, under which a task's stop commands print to the journal and not into the task's output")
	cgroup := fs.String("cgroup", runner.DefaultCgroup, "the directory of the host's cgroup tree, where the Runner reads the memory and the processor time of a task and of a realm; without the tree, it gives neither")
	if err := parse(fs, args, stdout); err != nil {
		return fail(err)
	}
	if *socket == "" || *realms == "" || *output == "" || fs.NArg() != 0 {
		return fail(errors.New("runner needs --socket, --realms and --output, and no argument"))
	}
	if *limit < 1 {
		return fail(errors.New("runner needs an --output-limit of 1 or more"))
	}
	if !filepath.IsAbs(*output) || filepath.Clean(*output) != *output {
		return fail(fmt.Errorf("the output directory %q is not a clean absolute path", *output))
	}
	if err := runner.CheckOutput(*output); err != nil {
		return fail(fmt.Errorf("the Runner does not start: %w", err))
	}
	if !filepath.IsAbs(*cgroup) {
		return fail(fmt.Errorf("--cgroup %q is not an absolute path", *cgroup))
	}
	if !filepath.IsAbs(*podman) {
		return fail(fmt.Errorf("--podman %q is not an absolute path", *podman))
	}
	if *sealabTether != "" && !filepath.IsAbs(*sealabTether) {
		return fail(fmt.Errorf("--sealab-tether %q is not an absolute path", *sealabTether))
	}
	if *sealabRunsc != "" && !runner.ValidRunsc(*sealabRunsc) {
		return fail(fmt.Errorf("--sealab-runsc %q is not a clean absolute path of letters, digits and . _ + -", *sealabRunsc))
	}
	if !filepath.IsAbs(*systemdCat) {
		return fail(fmt.Errorf("--systemd-cat %q is not an absolute path", *systemdCat))
	}
	if *sealabImage != "" && !runner.ValidImage(*sealabImage) {
		return fail(fmt.Errorf("--sealab-image %q is not the full name of an image", *sealabImage))
	}
	// The path is a part of a --volume of podman, as the realms directory is.
	if *caFile != "" && !runner.ValidRealms(*caFile) {
		return fail(fmt.Errorf("--ca-file %q is not a clean absolute path without a colon and a comma", *caFile))
	}
	if !runner.ValidRealms(*realms) {
		return fail(fmt.Errorf("the realms directory %q is not a clean absolute path without a colon and a comma", *realms))
	}
	if info, err := os.Stat(*realms); err != nil {
		return fail(fmt.Errorf("the realms directory: %w", err))
	} else if !info.IsDir() {
		return fail(fmt.Errorf("the realms directory %s is not a directory", *realms))
	}
	if *sealabTether == "" {
		return fail(errors.New("the Runner does not start: it needs --sealab-tether PATH, because every install needs sealab-tether, which writes the log of each task; docs/reference/install.md, \"Install\", says how to build it"))
	}
	return &runner.Runner{
		Podman:       *podman,
		SealabTether: *sealabTether,
		Runsc:        *sealabRunsc,
		SealabImage:  *sealabImage,
		CAFile:       *caFile,
		Realms:       *realms,
		Output:       *output,
		OutputLimit:  *limit,
		// No task mounts the output directory, and no other unit of sealab
		// does: the socket gives all of the account's podman.
		PodmanSocket: filepath.Join(*output, "podman.sock"),
		SystemdCat:   *systemdCat,
	}, *socket, *cgroup, nil
}

// linkerFlags are the settings of the command linker.
type linkerFlags struct {
	// socket is the root realm's socket.
	socket        string
	realms, state string
	// telemetry is the socket of the telemetry service, or empty for none.
	telemetry string
	// secretKey is the file with the key of the store of secrets, or empty
	// for none.
	secretKey string
	// runner is the Runner's socket, which serves both of its services.
	runner                         string
	maxRealms, maxStarts, maxConns int
	// check asks whether a Linker can start over state, in place of a
	// start.
	check bool
	// callsGiven says that the command got the flag --calls, which does
	// nothing.
	callsGiven bool
}

func runLinker(args []string, stdout, stderr io.Writer, getenv Getenv) error {
	f, err := parseLinker(args, stdout, stderr)
	if err != nil {
		return err
	}
	if f.check {
		return runCheck(f, stdout, stderr, getenv)
	}
	// Before the Linker reads a record: its start writes records, makes and
	// removes realms, and stops tasks, which are those of the Linker that
	// serves.
	if err := service.Unserved(f.socket); err != nil {
		return fmt.Errorf("the Linker does not start: %w", err)
	}
	log := slog.New(slog.NewTextHandler(stderr, nil))
	ctx, stop := signalContext()
	defer stop()
	l, err := startLinker(f, log)
	if err != nil {
		return err
	}
	serveErr := service.ServeUnixWith(ctx, f.socket, linker.NewServer(l.Root(), log), l.Listener)
	return errors.Join(serveErr, l.Close())
}

// parseLinker reads the arguments of the command linker.
func parseLinker(args []string, stdout, stderr io.Writer) (linkerFlags, error) {
	fs := newFlags("linker", stderr)
	var f linkerFlags
	fs.StringVar(&f.socket, "socket", "", "the unix socket of the root realm")
	fs.StringVar(&f.realms, "realms", "", "the directory that holds the realm directories")
	fs.StringVar(&f.state, "state", "", "the directory of the records from which the Linker rebuilds its realms at start; not in the realms directory")
	fs.StringVar(&f.telemetry, "telemetry", "", "the unix socket of the telemetry service, which serves "+linker.TelemetryWritePath+" and "+linker.TelemetryReadPath+" of the realm "+linker.SystemRealm+"; the Linker sends its own records there from its start; without it, the realm holds neither name")
	fs.StringVar(&f.runner, "runner", "", "the Runner's unix socket")
	fs.StringVar(&f.secretKey, "secret-key", "", "the file that holds the key of the store of secrets, which the unit decrypts before the start; the file need not be there; without the flag, no secret can be set")
	fs.IntVar(&f.maxRealms, "max-realms", linker.DefaultMaxRealms, "the greatest number of live realms and tasks, below the root; a New, a Run or a Spawn past it is refused; at most "+strconv.Itoa(runner.MaxListTasks-linker.DefaultMaxEnded))
	fs.IntVar(&f.maxStarts, "max-starts", linker.DefaultMaxStarts, "the greatest number of starts in flight; a New, a Run or a Spawn past it is refused")
	fs.IntVar(&f.maxConns, "max-connections", linker.DefaultMaxConnections, "the greatest number of open connections to one realm socket, the root's included, counted for each realm apart; a connection past it gets unavailable and is closed")
	fs.BoolVar(new(bool), "calls", true, "does nothing: a unit of v0.1.0-rc.4 can hold this flag, and the Linker starts with it")
	fs.BoolVar(&f.check, "check", false, "start nothing: say whether a Linker of this binary can start with the records of this host, and change nothing. --state names another place than that of the unit, and the command needs no other flag. The status is 1 when it cannot start, and 0 also when the check cannot run, which it then says")
	if err := parse(fs, args, stdout); err != nil {
		return f, err
	}
	fs.Visit(func(given *flag.Flag) { f.callsGiven = f.callsGiven || given.Name == "calls" })
	if f.check {
		if fs.NArg() != 0 {
			return f, usagef("linker --check takes no argument")
		}
		return f, nil
	}
	if f.maxRealms < 1 || f.maxStarts < 1 || f.maxConns < 1 {
		return f, errors.New("linker needs --max-realms, --max-starts and --max-connections of 1 or more")
	}
	if f.socket == "" || f.realms == "" || f.state == "" || f.runner == "" || fs.NArg() != 0 {
		return f, errors.New("linker needs --socket, --realms, --state and --runner, and no argument")
	}
	return f, nil
}

// startLinker makes the Linker of f. The Linker reaches the Runner's Read for
// its realms and the Runner's Write for itself on the one socket of the
// Runner, and no realm reaches the Write.
func startLinker(f linkerFlags, log *slog.Logger) (*linker.Linker, error) {
	if !filepath.IsAbs(f.runner) {
		return nil, errors.New("linker needs an absolute --runner")
	}
	if f.callsGiven {
		log.Warn("the flag --calls does nothing: remove it from the unit of the Linker")
	}
	return linker.New(linker.Config{
		Telemetry:      f.telemetry,
		Read:           linker.Upstream(f.runner),
		Runner:         linker.NewRunnerClient(f.runner, log),
		RealmDir:       f.realms,
		SocketDir:      filepath.Dir(f.socket),
		StateDir:       f.state,
		SecretKey:      f.secretKey,
		Log:            log,
		MaxRealms:      f.maxRealms,
		MaxStarts:      f.maxStarts,
		MaxConnections: f.maxConns,
	})
}
