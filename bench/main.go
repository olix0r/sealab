// The command bench measures the same workloads in the bare host, in plain
// podman, and in the tasks of sealab. docs/reference/building.md, "The
// benchmark", says how to run it.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	realmSocket = "/run/sealab/sealab.sock"
	memory      = "4G"
	mount       = "/vol/work"
)

type options struct {
	realm, out, image, volume, src string
	cpus, runs                     int
	quick                          bool
}

func main() {
	var err error
	switch {
	case len(os.Args) > 1 && os.Args[1] == "true":
		return
	case len(os.Args) > 1 && os.Args[1] == "worker":
		err = worker(os.Args[2:])
	case len(os.Args) > 2 && os.Args[1] == "serve":
		err = serveCalls(os.Args[2])
	default:
		err = run(os.Args[1:])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	o := options{}
	f := flag.NewFlagSet("bench", flag.ExitOnError)
	f.StringVar(&o.realm, "realm", "bench", "the realm that the run makes, uses and removes")
	f.IntVar(&o.cpus, "cpus", 4, "the processors of each way, fewer than the host has")
	f.BoolVar(&o.quick, "quick", false, "measure each row once, and the build with a warm cache alone")
	f.StringVar(&o.out, "out", "bin/bench", "the folder for the file of every run")
	f.StringVar(&o.image, "image", "", "on a host, the full name of an image with go, git and tar, in place of golang; in a realm, a word of its images (default dev)")
	f.StringVar(&o.volume, "volume", "", "in a realm, the volume, or volume/path, that the run lends to its realms")
	f.StringVar(&o.src, "src", ".", "the checkout of sealab")
	f.Parse(args)
	if f.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", f.Arg(0))
	}
	o.runs = 5
	if o.quick {
		o.runs = 1
	}
	var set unix.CPUSet
	if err := unix.SchedGetaffinity(0, &set); err != nil {
		return err
	}
	if o.cpus < 1 || o.cpus >= set.Count() {
		return fmt.Errorf("--cpus %d: give at least 1 and fewer than the %d processors that this process has", o.cpus, set.Count())
	}
	// A signal ends the measures, and the removal of what the run made goes
	// on: the context stays registered until run returns, so that a second
	// signal does not end the program.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()

	b := &bench{options: o, ctx: ctx, report: report{Started: time.Now().UTC().Format(time.RFC3339), Quick: o.quick, Skipped: map[string]string{}}}
	for c := 0; len(b.report.CPUs) < o.cpus; c++ {
		if set.IsSet(c) {
			b.report.CPUs = append(b.report.CPUs, c)
		}
	}
	// A folder that cannot be made or written ends the run before it measures.
	if err := os.MkdirAll(o.out, 0o755); err != nil {
		return err
	}
	probe, err := os.CreateTemp(o.out, ".bench-*")
	if err != nil {
		return err
	}
	probe.Close()
	if err := os.Remove(probe.Name()); err != nil {
		return err
	}
	_, err = os.Stat(realmSocket)
	b.inRealm = err == nil
	defer b.clean()
	if err := b.setUp(); err != nil {
		return err
	}
	b.measure()
	// The interrupt fails what was under way, so an interrupted run has no
	// table to read.
	if err := ctx.Err(); err != nil {
		return err
	}
	b.versions()
	return b.finish(os.Stdout)
}

// finish writes the file of every run and prints the table to w, also when the
// file cannot be written.
func (b *bench) finish(w io.Writer) error {
	err := b.write()
	fmt.Fprint(w, b.report.table())
	return err
}

type bench struct {
	options
	ctx     context.Context
	inRealm bool
	report  report
	ways    []*way
	// removals undo what the run made, the last first.
	removals []func(context.Context) error
	// info holds the facts that each way told.
	info map[string]map[string]string
}

// way is one column of the table.
type way struct {
	name string
	// The paths as a process of the way sees them.
	inputs, dir, tmp string
	// addr is the server of the network rows, and call the service of the
	// calls rows, each as the way reaches it, or "".
	addr, call string
	// command runs args in the way, bounded as the way is, with its standard
	// input when stdin is set.
	command func(ctx context.Context, stdin bool, args ...string) *exec.Cmd
	// start runs true in the way, from nothing.
	start func(ctx context.Context) *exec.Cmd
	// memory is the resident memory of the unit of an idle task, in bytes.
	memory func(ctx context.Context) (float64, error)
}

func lastLines(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return strings.Join(lines[max(len(lines)-3, 0):], "; ")
}

// execute starts a command in a group of its own, so that the interrupt of a
// terminal reaches it only through the context.
func execute(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGINT) }
	cmd.WaitDelay = 20 * time.Second
	return cmd
}

// stdout runs cmd and returns its standard output. The error holds the end of
// its standard error.
func stdout(cmd *exec.Cmd) ([]byte, error) {
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if err := cmd.Run(); err != nil {
		name := strings.Join(cmd.Args[:min(len(cmd.Args), 3)], " ")
		return out.Bytes(), fmt.Errorf("%s: %w: %s", name, err, lastLines(errs.String()))
	}
	return out.Bytes(), nil
}

func (b *bench) do(name string, args ...string) error {
	_, err := stdout(execute(b.ctx, name, args...))
	return err
}

func (b *bench) sealab(args ...string) error { return b.do("sealab", args...) }

// made records how to remove a thing. The caller records it before it makes the
// thing, so that an interrupt leaves nothing. It records it only after a check
// that found none, or the run can remove what it did not make. A "show" of
// sealab says that there is none with not_found alone.
func (b *bench) made(name string, args ...string) {
	b.removals = append(b.removals, func(ctx context.Context) error {
		_, err := stdout(execute(ctx, name, args...))
		return err
	})
}

func (b *bench) clean() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	for _, remove := range slices.Backward(b.removals) {
		// The removal of a realm can go on after the command ends, and a
		// volume stays in use until it is done.
		err := remove(ctx)
		// A thing that the run did not get to make is not there.
		for tries := 0; err != nil && !notFound(err) && tries < 30; tries++ {
			time.Sleep(time.Second)
			err = remove(ctx)
		}
		if err != nil && !notFound(err) {
			fmt.Fprintln(os.Stderr, "bench: left behind:", err)
		}
	}
}

// notFound says that sealab answered that there is no such thing.
func notFound(err error) bool { return strings.Contains(err.Error(), "not_found") }

func say(format string, args ...any) { fmt.Fprintf(os.Stderr, "bench: "+format+"\n", args...) }

// setUp makes the inputs, the realms and the ways. An error ends the run; a way
// that the host cannot run is skipped.
func (b *bench) setUp() error {
	part := strings.ReplaceAll(b.realm, "-", "_")
	if strings.Contains(b.realm, "/") {
		return fmt.Errorf("--realm %s: give one part of a name", b.realm)
	}
	if _, err := stdout(execute(b.ctx, "sealab", "realm", "show", b.realm)); err == nil {
		return fmt.Errorf("the realm %s exists: the run uses a realm that it makes", b.realm)
	} else if !notFound(err) {
		return err
	}

	base := os.TempDir()
	if !b.inRealm {
		cache, err := os.UserCacheDir()
		if err != nil {
			return err
		}
		if err := os.MkdirAll(cache, 0o755); err != nil {
			return err
		}
		base = cache
	}
	work, err := os.MkdirTemp(base, "sealab-bench-")
	if err != nil {
		return err
	}
	b.removals = append(b.removals, func(context.Context) error { return os.RemoveAll(work) })
	inputs := filepath.Join(work, "in")
	say("making the inputs")
	if err := b.inputs(work, inputs); err != nil {
		return err
	}

	image := b.image
	var tether, port, volume string
	if b.inRealm {
		if image == "" {
			image = "dev"
		}
		if b.volume == "" {
			return errors.New("in a realm, give --volume: a volume or volume/path of this realm that the run may write")
		}
		volume = b.volume
		b.report.Skipped["bare"] = "the program runs in a task, which starts no process of the host"
		b.report.Skipped["podman"] = b.report.Skipped["bare"]
		b.report.Skipped["task+tether"] = "the program runs in a task, which cannot make a tether to the server of the benchmark"
		b.report.Skipped["sandbox+tether"] = b.report.Skipped["task+tether"]
	} else {
		if volume, tether, port, err = b.host(work, part, &image); err != nil {
			return err
		}
	}

	// The realm of the run holds what it lends to the realm of each way. Its
	// memory holds one way and the server.
	word := image
	if !b.inRealm {
		word = b.realm
	}
	top := []string{"realm", "new", b.realm, "--image", word, "--volume", volume + ":work", "--memory", "6G", "--processes", "1024"}
	if tether != "" {
		top = append(top, "--tether", tether)
	}
	b.made("sealab", "realm", "remove", b.realm)
	if err := b.sealab(top...); err != nil {
		return err
	}
	child := func(name string, extra ...string) error {
		args := []string{"realm", "new", b.realm + "/" + name, "--image", word, "--volume", "work:work",
			"--cpus", strconv.Itoa(b.cpus), "--memory", memory, "--processes", "512"}
		return b.sealab(append(args, extra...)...)
	}

	// The server of the calls rows is one task, which each way reaches.
	say("starting the server of the calls rows")
	if err := child("srv"); err != nil {
		return err
	}
	srv := b.task(b.realm+"/srv", word)
	if b.inRealm {
		// The volume outlives the run, so the run takes an empty one and
		// empties it again.
		out, err := stdout(srv.command(b.ctx, false, "find", mount, "-mindepth", "1", "-maxdepth", "1"))
		if err != nil {
			return err
		}
		if len(out) > 0 {
			return fmt.Errorf("--volume %s holds files: give an empty one", b.volume)
		}
		b.removals = append(b.removals, func(ctx context.Context) error {
			_, err := stdout(srv.command(ctx, false, "find", mount, "-mindepth", "1", "-delete"))
			return err
		})
	}
	if err := b.fill(srv, inputs); err != nil {
		return err
	}
	id, err := stdout(execute(b.ctx, "sealab", "task", "run", "--detach", "--realm", b.realm+"/srv", "--serve", "bench", word, "--", mount+"/in/bench", "serve", b.cpuArg()))
	if err != nil {
		return err
	}
	if err := b.sealab("realm", "bind", b.realm, "--bind", "/bench=./srv/bench"); err != nil {
		return err
	}
	socket := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "sealab", "realms", strings.TrimSpace(string(id)), "serve", "plain.sock")

	if !b.inRealm {
		b.bareWay(work, port, socket)
		b.podmanWay(image, port, inputs)
	}
	for _, c := range []struct {
		way, realm string
		args       []string
		tether     bool
	}{
		{"task", "plain", []string{"--bind", "/bench"}, false},
		{"task+tether", "tether", nil, true},
		{"sandbox", "box", []string{"--sandbox", "--bind", "/bench"}, false},
		{"sandbox+tether", "boxtether", []string{"--sandbox"}, true},
	} {
		if b.report.Skipped[c.way] != "" {
			continue
		}
		w := b.task(b.realm+"/"+c.realm, word)
		w.name, w.call = c.way, "/bench"
		if c.tether {
			if tether == "" {
				continue
			}
			c.args = append(c.args, "--tether", tether)
			w.addr = "host.sealab.internal:" + port
		}
		w.inputs, w.dir, w.tmp = mount+"/in", mount+"/"+c.realm, "/tmp/bench"
		if err := child(c.realm, c.args...); err != nil {
			b.report.Skipped[c.way] = err.Error()
			continue
		}
		b.add(w)
	}
	return b.ctx.Err()
}

// add keeps the way if it can run true.
func (b *bench) add(w *way) {
	if _, err := stdout(w.start(b.ctx)); err != nil {
		b.report.Skipped[w.name] = err.Error()
		return
	}
	b.ways = append(b.ways, w)
}

// fill copies the inputs to the volume that a way mounts.
func (b *bench) fill(w *way, inputs string) error {
	from := execute(b.ctx, "tar", "-C", filepath.Dir(inputs), "-cf", "-", filepath.Base(inputs))
	to := w.command(b.ctx, true, "tar", "--no-same-owner", "-xf", "-", "-C", mount)
	pipe, err := from.StdoutPipe()
	if err != nil {
		return err
	}
	to.Stdin = pipe
	if err := from.Start(); err != nil {
		return err
	}
	_, err = stdout(to)
	return errors.Join(err, from.Wait())
}

// inputs makes what each way reads: the program as a static binary, the tree of
// the checkout as a git repository, and that tree with its modules.
func (b *bench) inputs(work, inputs string) error {
	tree := filepath.Join(work, "tree")
	if err := copyTree(b.src, tree); err != nil {
		return err
	}
	if err := os.MkdirAll(inputs, 0o755); err != nil {
		return err
	}
	build := execute(b.ctx, "go", "build", "-o", filepath.Join(inputs, "bench"), "./bench")
	build.Dir = b.src
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if _, err := stdout(build); err != nil {
		return err
	}
	id, err := b.commitTree(tree)
	if err != nil {
		return err
	}
	b.report.Tree = id
	if err := b.do("tar", "-C", tree, "-cf", filepath.Join(inputs, "tree.tar"), "."); err != nil {
		return err
	}
	if err := b.do("go", "-C", tree, "mod", "vendor"); err != nil {
		return err
	}
	return b.do("tar", "-C", tree, "--exclude=./.git", "-cf", filepath.Join(inputs, "src.tar"), ".")
}

// commitTree makes tree a git repository with one commit and returns the id of
// the tree of that commit. The commit holds each file of tree, also one that
// git ignores, as the tar files of the inputs do.
func (b *bench) commitTree(tree string) (string, error) {
	git := []string{"-C", tree, "-c", "user.name=bench", "-c", "user.email=bench@localhost", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A", "--force"}, {"commit", "-qm", "bench"}} {
		if err := b.do("git", append(slices.Clone(git), args...)...); err != nil {
			return "", err
		}
	}
	id, err := stdout(execute(b.ctx, "git", append(git, "rev-parse", "HEAD^{tree}")...))
	return strings.TrimSpace(string(id)), err
}

// copyTree copies the files of a checkout, without what a build or a version
// control system keeps in it.
func copyTree(from, to string) error {
	if _, err := os.Stat(filepath.Join(from, "go.mod")); err != nil {
		return fmt.Errorf("--src %s is no checkout of sealab: %w", from, err)
	}
	return filepath.WalkDir(from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		dest := filepath.Join(to, rel)
		switch {
		// A worktree of git has a file .git.
		case d.Name() == ".git" || d.Name() == ".jj" || d.Name() == "target" || rel == "bin":
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		case d.IsDir():
			return os.MkdirAll(dest, 0o755)
		case d.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			return os.Symlink(link, dest)
		case !d.Type().IsRegular():
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(dest, content, info.Mode().Perm())
	})
}

// measure runs each row in each way before the next row, so that the ways of
// one row run close together in time.
func (b *bench) measure() {
	b.info = map[string]map[string]string{}
	for _, row := range rows {
		for _, w := range b.ways {
			if b.ctx.Err() != nil {
				return
			}
			if notApplicable(w.name, row) != "" {
				continue
			}
			var err error
			switch row.key {
			case "start-time":
				err = b.times(w, row.key, func() (float64, error) {
					start := time.Now()
					_, err := stdout(w.start(b.ctx))
					return time.Since(start).Seconds() * 1000, err
				})
			case "start-memory":
				err = b.times(w, row.key, func() (float64, error) {
					n, err := w.memory(b.ctx)
					return n / (1 << 20), err
				})
			// One worker gives the rows of a group, so only the first of
			// the group runs it.
			case "build-cold", "call-count", "call-open":
				continue
			case "build-warm":
				err = b.worker(w, "build", "build-cold", "build-warm")
			case "call-rtt":
				err = b.worker(w, "calls", "call-rtt", "call-count", "call-open")
			default:
				err = b.worker(w, row.key, row.key)
			}
			if err != nil && b.ctx.Err() == nil {
				say("%s, %s: %v", w.name, row.title, err)
			}
		}
	}
}

// times measures one row from outside the way.
func (b *bench) times(w *way, key string, once func() (float64, error)) error {
	say("%s: %s", w.name, rowOf(key).title)
	n := b.runs
	first := 1
	if !b.quick {
		n, first = n+1, 0
	}
	for i := range n {
		v, err := once()
		if err != nil {
			b.report.Failed = append(b.report.Failed, failure{w.name, key, err.Error()})
			return err
		}
		b.report.Samples = append(b.report.Samples, sample{Way: w.name, Row: key, Run: first + i, Warming: first+i == 0, Value: v})
	}
	return nil
}

// worker runs one workload in the way. keys are the rows that it fills.
func (b *bench) worker(w *way, workload string, keys ...string) error {
	say("%s: %s", w.name, workload)
	args := []string{w.inputs + "/bench", "worker", "--workload", workload, "--cpus", b.cpuArg(),
		"--runs", strconv.Itoa(b.runs), "--quick=" + strconv.FormatBool(b.quick),
		"--inputs", w.inputs, "--dir", w.dir, "--tmp", w.tmp, "--addr", w.addr, "--call", w.call}
	ctx, cancel := context.WithTimeout(b.ctx, 15*time.Minute)
	defer cancel()
	out, err := stdout(w.command(ctx, false, args...))
	var samples []sample
	var info map[string]string
	if err == nil {
		samples, info, err = parseRuns(out, w.name, b.runs, !b.quick)
	}
	if err != nil {
		for _, k := range keys {
			b.report.Failed = append(b.report.Failed, failure{w.name, k, err.Error()})
		}
		return err
	}
	b.report.Samples = append(b.report.Samples, samples...)
	for k, v := range info {
		if b.info[k] == nil {
			b.info[k] = map[string]string{}
		}
		b.info[k][w.name] = v
	}
	return nil
}

// cpuArg is the list of the processors, as "0,1,2,3".
func (b *bench) cpuArg() string {
	cpus := make([]string, len(b.report.CPUs))
	for i, c := range b.report.CPUs {
		cpus[i] = strconv.Itoa(c)
	}
	return strings.Join(cpus, ",")
}

// versions notes each fact that differs between the ways, and the bounds.
func (b *bench) versions() {
	b.report.Notes = append(b.report.Notes, fmt.Sprintf("processors %v, memory %s, median of %d runs; a ratio is to bare; a task under sandbox has a quota of %d processors and can run on any of the host; the start of bare and of podman has no bound", b.report.CPUs, memory, b.runs, b.cpus))
	if b.quick {
		b.report.Notes = append(b.report.Notes, "--quick builds with a warm cache only")
	}
	for _, key := range []string{"go", "git", "unpinned"} {
		var values []string
		for _, name := range wayNames {
			if v := b.info[key][name]; v != "" {
				values = append(values, name+" "+v)
			}
		}
		differs := slices.ContainsFunc(wayNames, func(n string) bool {
			v := b.info[key][n]
			return v != "" && !strings.HasSuffix(values[0], " "+v)
		})
		if differs || key == "unpinned" && len(values) > 0 {
			b.report.Notes = append(b.report.Notes, key+": "+strings.Join(values, ", "))
		}
	}
}

func (b *bench) write() error {
	version := func(name string, args ...string) string {
		out, err := stdout(execute(context.Background(), name, args...))
		if err != nil {
			return "not known"
		}
		return strings.TrimSpace(string(out))
	}
	processor := "not known"
	if info, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		if _, after, ok := strings.Cut(string(info), "model name"); ok {
			line, _, _ := strings.Cut(after, "\n")
			processor = strings.TrimSpace(strings.TrimLeft(line, " \t:"))
		}
	}
	b.report.Host = map[string]string{
		"processor":  processor,
		"processors": strconv.Itoa(runtime.NumCPU()),
		"kernel":     version("uname", "-r"),
		"podman":     version("podman", "--version"),
		"runsc":      version("runsc", "--version"),
		"sealab":     version("sealab", "version"),
	}
	content, err := json.MarshalIndent(b.report, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(b.out, 0o755); err != nil {
		return err
	}
	file := filepath.Join(b.out, "bench-"+strings.NewReplacer(":", "", "-", "").Replace(b.report.Started)+".json")
	if err := os.WriteFile(file, append(content, '\n'), 0o644); err != nil {
		return err
	}
	say("every run is in %s", file)
	return nil
}

// listen serves the network rows on the loopback of the host.
func (b *bench) listen() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	b.removals = append(b.removals, func(context.Context) error {
		if err := l.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			return err
		}
		return nil
	})
	go serveStreams(l)
	_, port, err := net.SplitHostPort(l.Addr().String())
	return port, err
}
