// Command gate runs on a commit the tests of sealab that its change needs, and
// serves the results under one name. It is a tool of sealab's own development.
// docs/reference/building.md, "The gate", says how to run it and call it.
//
// "gate fetch DIR" is the program of the first task of a run: it fetches the
// crates of the source in DIR/src, and writes what it could not in DIR.
// "gate suite DIR" is the program of the second: it builds the programs of the
// source, runs the suite on it, and writes the output and a report in DIR. With
// a last argument "machine" it gives a machine the tests that skip.
// "gate machine DIR OUT MACHINE DEADLINE" is the program of the third: it runs
// those tests in the machine that the directory MACHINE holds, until DEADLINE,
// and writes the output and a report in OUT.
// "gate build JOB CLOSURE OUT DISK TOOLS DEADLINE" is the program of the Nix
// build: it builds the checks of the directory JOB in a machine with Nix,
// which the disk of DISK and the qemu of TOOLS boot, and puts the closure of
// their test drivers in CLOSURE. It writes its output in OUT and its report in
// CLOSURE. "gate check CLOSURE OUT NAME DEADLINE" runs the test driver of one
// check, and writes its output and a report in OUT.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

func main() { os.Exit(run(os.Args[1:])) }

// run runs the gate, or the suite, and returns its exit status.
func run(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	var err error
	switch {
	case len(args) == 2 && args[0] == "suite":
		err = writeJSON(args[1], reportFile, runSuite(ctx, args[1], false))
	case len(args) == 3 && args[0] == "suite" && args[2] == "machine":
		err = writeJSON(args[1], reportFile, runSuite(ctx, args[1], true))
	case len(args) == 5 && args[0] == "machine":
		var deadline time.Time
		if deadline, err = time.Parse(time.RFC3339, args[4]); err == nil {
			err = writeJSON(args[2], reportFile, runMachine(ctx, args[1], args[2], args[3], deadline))
		}
	case len(args) == 7 && args[0] == "build":
		var deadline time.Time
		if deadline, err = time.Parse(time.RFC3339, args[6]); err == nil {
			rep := runBuild(ctx, args[1], args[2], args[3], args[4], args[5], deadline)
			// No driver can write the volume of the closure.
			err = writeJSON(args[2], reportFile, rep)
		}
	case len(args) == 5 && args[0] == "check":
		var deadline time.Time
		if deadline, err = time.Parse(time.RFC3339, args[4]); err == nil {
			rep := runCheck(ctx, args[1], args[2], args[3], deadline)
			err = writeJSON(args[2], reportFile, rep)
		}
	case len(args) == 2 && args[0] == "fetch":
		err = writeJSON(args[1], fetchFile, fetch(ctx, args[1]))
	default:
		err = serve(ctx, args, os.Stderr)
	}
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintf(os.Stderr, "gate: %v\n", err)
		return 1
	}
	return 0
}

func writeJSON(dir, name string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return replace(filepath.Join(dir, name), data)
}

func serve(ctx context.Context, args []string, stderr io.Writer) error {
	cfg := config{Socket: service.RealmSocket}
	fs := flag.NewFlagSet("gate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&cfg.Name, "name", "", "the name that it serves, a label or a service name")
	fs.StringVar(&cfg.State, "state", "", "the gate's directory on the disk")
	fs.StringVar(&cfg.Work, "work", "/vol/work", "the volume of the runs, at this path in the gate's realm and in that of the runs")
	fs.StringVar(&cfg.Realm, "realm", "suite", "the realm of the runs, directly below the gate's")
	fs.StringVar(&cfg.Fetch, "fetch", "fetch", "the realm of the fetch of the crates, directly below the gate's")
	fs.StringVar(&cfg.Crates, "crates", "/vol/crates", "the volume of the crates, at this path in the realm of the fetch and in that of the runs")
	fs.StringVar(&cfg.Image, "image", "dev", "the word of the image of the runs")
	fs.StringVar(&cfg.Machine, "machine", "machine", "the realm of the machine, directly below the gate's; a gate with none runs no machine")
	fs.StringVar(&cfg.MachineImage, "machine-image", "gate-machine", "the word of the image of the machine's task")
	fs.StringVar(&cfg.VM, "vm", "/vol/vm", "the volume that the machine writes, at this path in the gate's realm and in that of the machine")
	fs.StringVar(&cfg.MachineFiles, "machine-files", "/vol/machine", "the volume that holds the machine, at this path in the realm of the machine")
	fs.StringVar(&cfg.Nix, "nix", "nix", "the realm of the Nix build, directly below the gate's; a gate with none, or with no --check realm, leaves the Nix checks for the host")
	fs.StringVar(&cfg.Check, "check", "check", "the realm of the test drivers of the Nix checks, directly below the gate's")
	fs.StringVar(&cfg.NixImage, "nix-image", "gate-nix", "the word of the image of the tasks of the Nix checks")
	fs.StringVar(&cfg.Job, "job", "/vol/job", "the volume of what the gate gives the Nix checks, at this path in the gate's realm and in the two of the checks")
	fs.StringVar(&cfg.Closure, "closure", "/vol/closure", "the volume of the closures of the test drivers, at this path in the gate's realm and in that of the Nix build")
	fs.StringVar(&cfg.CheckClosure, "check-closure", "/vol/nix", "the path of the volume of --closure in the realm of the test drivers")
	fs.StringVar(&cfg.NixOut, "nix-out", "/vol/nixout", "the volume of the outputs of the Nix checks, at this path in the gate's realm and in the two of the checks")
	fs.StringVar(&cfg.Disk, "disk", "/vol/disk", "the volume of the disk of the machine of the Nix build, at this path in its realm")
	fs.StringVar(&cfg.Tools, "tools", "/vol/nix", "the volume that holds qemu, at this path in the realm of the Nix build")
	fs.StringVar(&cfg.Remote, "remote", "sealab::s/git", "the git remote of the commits")
	fs.DurationVar(&cfg.Daily, "daily", 24*time.Hour, "how often the gate runs the whole suite on a main that moved; 0 for never")
	fs.BoolVar(&cfg.AfterMerge, "after-merge", true, "runs the whole suite on a main that moved, after each merge")
	if err := fs.Parse(args); err != nil {
		return err
	}
	switch {
	case cfg.Name == "" || cfg.State == "" || fs.NArg() != 0:
		return errors.New("it needs --name and --state, and no argument")
	case !service.ValidServedName(cfg.Name):
		return fmt.Errorf("--name is %q, which is not a service name: %s", cfg.Name, service.ServedNameForm)
	case !filepath.IsAbs(cfg.Job) || !filepath.IsAbs(cfg.Closure) || !filepath.IsAbs(cfg.CheckClosure) || !filepath.IsAbs(cfg.NixOut) || !filepath.IsAbs(cfg.Disk) || !filepath.IsAbs(cfg.Tools):
		return errors.New("it needs an absolute --job, --closure, --check-closure, --nix-out, --disk and --tools")
	case !filepath.IsAbs(cfg.State) || !filepath.IsAbs(cfg.Work) || !filepath.IsAbs(cfg.Crates) || !filepath.IsAbs(cfg.VM) || !filepath.IsAbs(cfg.MachineFiles):
		return errors.New("it needs an absolute --state, --work, --crates, --vm and --machine-files")
	}
	logger := slog.New(slog.NewTextHandler(stderr, nil))
	g, err := newGate(cfg, logger)
	if err != nil {
		return err
	}
	// The worker ends with the service, and the gate waits for it.
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.work(ctx)
	}()
	defer func() {
		cancel()
		<-done
	}()
	logger.Info("the gate serves", slog.String("service", cfg.Name), slog.String("state", cfg.State))
	return service.ServeNamed(ctx, cfg.Name, service.NewServer(service.Handler(g.services()...)))
}
