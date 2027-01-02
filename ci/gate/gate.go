package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// What the gate keeps has these bounds.
const (
	maxResults = 200
	maxLogs    = 20
	// maxLog is the most bytes of one output. JSON can double it, and a
	// client reads at most 16 MiB of an answer.
	maxLog      = 4 << 20
	maxFailures = 50
	maxFlakes   = 500
	// maxCommits is the most commits that a flaky test keeps.
	maxCommits = 20
)

// mergePoll is how often the gate looks for a merge. A test sets a shorter one.
var mergePoll = time.Minute

// recent is how long a flake counts for the item.
const recent = 7 * 24 * time.Hour

// config is what the flags give, and the socket of the realm.
type config struct {
	Name, State, Work, Realm, Image, Remote, Socket string
	// Daily is how often the gate runs the whole suite on a main that moved,
	// or 0 for never.
	Daily time.Duration
	// AfterMerge runs the whole suite on a main that moved, after each merge.
	AfterMerge bool
	// Fetch is the realm of the fetch of the crates, and Crates the volume
	// that holds them.
	Fetch, Crates string
	// Machine is the realm of the machine, MachineImage the word of its image,
	// VM the volume that it writes, and MachineFiles the volume that holds the
	// machine, at its path in that realm.
	Machine, MachineImage, VM, MachineFiles string
	// Nix is the realm of the build with Nix, Check that of the test drivers,
	// and NixImage the word of the image of both. Job is the volume of what the
	// gate gives them, Closure that of the drivers and of the report of the
	// build, NixOut that of their
	// outputs, and Disk that of the machine of the build. Tools is the store
	// that holds qemu, in the realm of the build.
	Nix, Check, NixImage, Job, Closure, NixOut, Disk, Tools string
	// CheckClosure is the path of the volume of Closure in the realm of Check.
	CheckClosure string
}

// entry is a commit in the queue of a lane. The first one runs.
type entry struct {
	Commit string `json:"commit"`
	// ID names the task of the run, and Main is main at its start. Both and
	// Started are empty until the run starts.
	ID      string    `json:"id,omitempty"`
	Main    string    `json:"main,omitempty"`
	Started time.Time `json:"started,omitzero"`
	// Machine says that the run has a machine, which ends at Deadline.
	Machine  bool      `json:"machine,omitempty"`
	Deadline time.Time `json:"deadline,omitzero"`
	// Late counts the fetches of the crates that met their limit.
	Late int `json:"late,omitempty"`
	// Full asks for the whole suite, and Daily says that the gate asked for
	// the run itself.
	Full  bool `json:"full,omitempty"`
	Daily bool `json:"daily,omitempty"`
	// First says that the entry goes ahead of those in its line without it.
	First bool `json:"first,omitempty"`
	// Own says that the entry is in the line of the runs of main.
	Own bool `json:"own,omitempty"`
	// Choice is what the run runs, and nil until it is known.
	Choice *choice `json:"choice,omitempty"`
}

// key names the run of e: a run that must be whole is not one that may not be.
type key struct {
	commit    string
	full, own bool
}

func (e entry) key() key { return key{e.Commit, e.Full, e.Own} }

// whole is the last whole run of main with -race.
type whole struct {
	Commit string    `json:"commit"`
	At     time.Time `json:"at"`
}

// flake is what the gate keeps of one flaky test.
type flake struct {
	testName
	Flaked int       `json:"flaked"`
	Runs   int       `json:"runs"`
	Last   time.Time `json:"last"`
	// At holds the times of the flakes that are recent.
	At       []time.Time `json:"at"`
	Commits  []string    `json:"commits"`
	Said     string      `json:"said"`
	NewFlaky bool        `json:"new_flaky,omitempty"`
}

// state is what the file state.json holds.
type state struct {
	// Queue is the line of the calls, and Main that of the runs of main.
	Queue []entry `json:"queue"`
	Main  []entry `json:"main_queue,omitempty"`
	// Results and Logs have the oldest first.
	Results []Result `json:"results"`
	Flakes  []*flake `json:"flakes"`
	// Short are the runs of a part of the last 7 days, the oldest first.
	Short []shortRun `json:"short,omitempty"`
	// Logs are the commits whose output is kept.
	Logs []string `json:"logs"`
	// Whole is the last whole run of main with -race, and Since holds what each
	// run of a part left out since then, the oldest first.
	Whole whole    `json:"whole,omitzero"`
	Since []Covers `json:"since,omitempty"`
	// Tried is when the gate last asked for a run of main itself.
	Tried time.Time `json:"tried,omitzero"`
	// Tested is the newest commit of main that passed a whole run, and MainRun
	// the newest whole run of main.
	Tested  *testedMain `json:"tested,omitempty"`
	MainRun *mainRun    `json:"main_run,omitempty"`
	Asked   *askedMain  `json:"asked,omitempty"`
}

// shortRun is what the gate keeps of the time of a run of a part.
type shortRun struct {
	Commit  string    `json:"commit"`
	At      time.Time `json:"at"`
	Seconds int       `json:"seconds"`
	// Slowest is the part that took longest.
	Slowest Part `json:"slowest"`
}

// call is a run that callers wait for.
type call struct {
	done chan struct{}
	res  Result
	err  error
}

type gate struct {
	cfg    config
	logger *slog.Logger
	git    *mirror
	// tasks calls the services of the gate's realm. Each lane has its own
	// clients for its tasks.
	tasks *taskClient

	// wake holds one value for a lane when its line may have a new entry.
	wake [2]chan struct{}

	// parts holds the realms that the lanes hold.
	parts *parts
	// noting and filing hold the two lanes one after the other.
	noting, filing sync.Mutex

	// mu guards st and calls, and holds each write of the state beside the
	// others.
	mu    sync.Mutex
	st    state
	calls map[key]*call
}

// newGate reads the state of the directory cfg.State.
func newGate(cfg config, logger *slog.Logger) (*gate, error) {
	g := &gate{cfg: cfg, logger: logger, calls: map[key]*call{}, parts: newParts(), tasks: newTaskClient(cfg, cfg.Realm),
		wake: [2]chan struct{}{make(chan struct{}, 1), make(chan struct{}, 1)}}
	if err := os.MkdirAll(filepath.Join(cfg.State, "logs"), 0o700); err != nil {
		return nil, err
	}
	var err error
	if g.git, err = newMirror(filepath.Join(cfg.State, "repo.git"), cfg.Remote); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(g.stateFile())
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(data, &g.st); err != nil {
			return nil, fmt.Errorf("the file %s does not parse: %v", g.stateFile(), err)
		}
	}
	for i := range g.st.Results {
		// A result of a gate that ran only the whole suite.
		if g.st.Results[i].Covers == nil {
			covers := wholeCovers()
			covers.Why, covers.Host = "an earlier gate ran the commit", []string{hostUnknown}
			g.st.Results[i].Covers = &covers
		}
	}
	// A gate with one line ran the run of the day in it. One that has not
	// started goes to its own.
	g.st.Queue = slices.DeleteFunc(g.st.Queue, func(e entry) bool {
		if !e.Daily || e.ID != "" || e.Own {
			return false
		}
		e.Own = true
		g.st.Main = []entry{e}
		return true
	})
	for _, e := range slices.Concat(g.st.Queue, g.st.Main) {
		g.calls[e.key()] = &call{done: make(chan struct{})}
	}
	return g, nil
}

func (g *gate) stateFile() string { return filepath.Join(g.cfg.State, "state.json") }

// save writes the state. The caller holds g.mu.
func (g *gate) save() error {
	data, err := json.Marshal(g.st)
	if err != nil {
		return err
	}
	return replace(g.stateFile(), data)
}

// replace puts data in place of the file at path, so that a reader and a
// crash find one file whole.
func replace(path string, data []byte) error {
	next := path + ".new"
	f, err := os.OpenFile(next, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if err := cmp.Or(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(next, path)
}

func (g *gate) result(commit string) (Result, bool) {
	i := slices.IndexFunc(g.st.Results, func(r Result) bool { return r.Commit == commit })
	if i < 0 {
		return Result{}, false
	}
	return g.st.Results[i], true
}

var commitID = regexp.MustCompile(`^[0-9a-f]{4,40}$`)

// resolve gives the full id of the commit that id names. It asks the remote
// only when the copy does not hold the commit.
func (g *gate) resolve(ctx context.Context, id string) (string, error) {
	if !commitID.MatchString(id) {
		return "", service.Errorf(service.InvalidArgument, "commit is not an id: 4 to 40 of 0-9 and a-f")
	}
	if full, err := g.git.resolve(ctx, id); err == nil {
		return full, nil
	}
	if err := g.git.fetch(ctx); err != nil {
		return "", service.Errorf(service.Unavailable, "the gate cannot fetch: %v", err)
	}
	full, err := g.git.resolve(ctx, id)
	if err != nil {
		if n, err := g.git.commits(ctx, id); err == nil && n > 1 {
			return "", service.Errorf(service.InvalidArgument, "the id %s names more than one commit: give more of it", id)
		}
		return "", service.Errorf(service.NotFound, "no commit %s on a branch or a tag of the remote", id)
	}
	return full, nil
}

// check gives the result of the commit, from the state or from a run.
func (g *gate) check(ctx context.Context, in checkInput) (Result, error) {
	full := in.Commit
	g.mu.Lock()
	r, ok := g.result(full)
	g.mu.Unlock()
	if ok && answers(r, in.Again, in.Full) {
		return r, nil
	}
	full, err := g.resolve(ctx, in.Commit)
	if err != nil {
		return Result{}, err
	}
	c, r, err := g.join(checkInput{full, in.Again, in.Full, in.First})
	if c == nil {
		return r, err
	}
	select {
	case <-c.done:
		return c.res, c.err
	case <-ctx.Done():
	case <-service.Stopping(ctx):
	}
	return Result{}, service.Errorf(service.Unavailable, "the call ends before the run of %s, which goes on", full)
}

// answers says whether the kept result r answers a call with again and full. A
// run of the whole suite that left the Nix checks out is not full.
func answers(r Result, again, full bool) bool {
	return !again && (!full || r.Covers.Whole && r.Covers.NoNix == "")
}

// join returns the run of the commit, which it puts in the queue when it is
// not there, or no run and the result that there is. With Full it joins no run
// that may be of a part. With First the run goes ahead of those that wait
// without it. in.Commit is a full id.
func (g *gate) join(in checkInput) (*call, Result, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if r, ok := g.result(in.Commit); ok && answers(r, in.Again, in.Full) {
		return nil, r, nil
	}
	// The run of main that is under way answers the call too.
	joins := func(e entry) bool { return e.Commit == in.Commit && (e.Full || !in.Full) }
	before := g.st.Queue
	if i := slices.IndexFunc(before, joins); i >= 0 {
		e := before[i]
		if i > 0 && in.First && !e.First {
			e.First = true
			g.st.Queue = enqueue(slices.Delete(slices.Clone(before), i, i+1), e)
			if err := g.save(); err != nil {
				// The run is in the line all the same.
				g.st.Queue = before
				g.logger.Error("the gate cannot write its state", slog.Any("error", err))
			}
		}
		return g.calls[e.key()], Result{}, nil
	}
	if i := slices.IndexFunc(g.st.Main, joins); i >= 0 {
		return g.calls[g.st.Main[i].key()], Result{}, nil
	}
	e := entry{Commit: in.Commit, Full: in.Full, First: in.First}
	g.st.Queue = enqueue(slices.Clone(before), e)
	if err := g.save(); err != nil {
		g.st.Queue = before
		return nil, Result{}, service.Errorf(service.Unavailable, "the gate cannot write its state: %v", err)
	}
	c := &call{done: make(chan struct{})}
	g.calls[e.key()] = c
	select {
	case g.wakeOf(false) <- struct{}{}:
	default:
	}
	return c, Result{}, nil
}

// enqueue puts e in line: at the end, or with First after the last entry that
// has it. The entry at the start runs, so e never goes ahead of it.
func enqueue(line []entry, e entry) []entry {
	at := len(line)
	if e.First {
		for at > 1 && !line[at-1].First {
			at--
		}
	}
	return slices.Insert(line, at, e)
}

// work runs the two lanes until ctx ends.
func (g *gate) work(ctx context.Context) {
	calls, main := g.lane(false), g.lane(true)
	// A new start claims what each run under way holds, before a lane starts
	// a part.
	calls.rejoin(ctx)
	main.rejoin(ctx)
	var both sync.WaitGroup
	both.Go(func() { calls.run(ctx) })
	both.Go(func() { main.run(ctx) })
	both.Wait()
}

// line is the queue of a lane: that of the calls, or that of the runs of main.
func (s *state) line(own bool) *[]entry {
	if own {
		return &s.Main
	}
	return &s.Queue
}

// head gives the first entry of the line of the lane, which runs.
func (l *lane) head() (entry, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if line := *l.st.line(l.own); len(line) > 0 {
		return line[0], true
	}
	return entry{}, false
}

func (g *gate) wakeOf(own bool) chan struct{} {
	if own {
		return g.wake[1]
	}
	return g.wake[0]
}

// setHead writes e, the first entry of the line of the lane.
func (l *lane) setHead(e entry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	(*l.st.line(l.own))[0] = e
	return l.save()
}

// runOne runs the suite on the commit of e, the first of the queue, and
// judges what it said. An error says that the gate could not tell.
func (g *lane) runOne(ctx context.Context, e *entry) (*Result, *report, error) {
	if e.ID == "" {
		e.ID, e.Started = strings.ToLower(rand.Text()[:8]), time.Now().UTC()
		if err := g.setHead(*e); err != nil {
			return nil, nil, err
		}
	}
	dir := filepath.Join(g.cfg.Work, "run")
	_, err := g.tasks.state(ctx, e.label())
	if isCode(err, service.NotFound) {
		// A fetch of an earlier start would write in the directory.
		if err := g.fetches.end(ctx, e.fetchLabel()); err != nil {
			return nil, nil, err
		}
		if err := g.prepare(ctx, e, dir); err != nil {
			return nil, nil, err
		}
		if err := g.fetchCrates(ctx, e, dir); err != nil {
			return nil, nil, err
		}
		if _, err := g.take(ctx, e.label(), g.cfg.Realm, true); err != nil {
			return nil, nil, err
		}
		has, herr := g.hasMachine(ctx)
		if herr != nil {
			return nil, nil, herr
		}
		args := []string{filepath.Join(dir, binaryFile), "suite", dir}
		if has {
			args = append(args, "machine")
		}
		e.Machine, e.Deadline = has, time.Now().UTC().Add(machineLimit).Truncate(time.Second)
		if err := g.setHead(*e); err != nil {
			return nil, nil, err
		}
		err = g.tasks.spawn(ctx, e.label(), filepath.Join(dir, srcDir),
			map[string]string{"GOCACHE": filepath.Join(g.cfg.Work, "gocache"), "CARGO_HOME": g.cfg.Crates}, args...)
	}
	if err != nil {
		return nil, nil, err
	}
	// With the memory for both, the machine runs beside the suite, and else
	// after it.
	if e.Machine {
		both, err := g.take(ctx, e.machineLabel(), g.cfg.Machine, false)
		if err != nil {
			return nil, nil, err
		}
		if both {
			if err := g.startMachine(ctx, e, dir); err != nil {
				return nil, nil, err
			}
		}
	}
	// The Nix part runs beside what the memory holds: the suite and the
	// machine, the machine alone, and else neither.
	nctx, cancel := context.WithCancel(ctx)
	var nix chan nixDone
	defer func() {
		cancel()
		if nix != nil {
			<-nix
		}
	}()
	// startNix starts the Nix part when the run has one, it is not under way,
	// and the memory holds it beside the tasks of beside.
	startNix := func(beside ...string) error {
		if nix != nil || e.Choice == nil || len(e.Choice.Nix) == 0 {
			return nil
		}
		if _, done := g.nixKept(*e); !done && len(beside) > 0 {
			if ok, err := g.take(ctx, e.buildLabel(), g.cfg.Nix, false, beside...); err != nil || !ok {
				return err
			}
		}
		nix = make(chan nixDone, 1)
		go func(e entry) { nix <- g.runNix(nctx, e) }(*e)
		return nil
	}
	machine := []string{}
	if e.Machine {
		machine = []string{g.cfg.Machine}
	}
	if err := startNix(append([]string{g.cfg.Realm}, machine...)...); err != nil {
		return nil, nil, err
	}
	taskState, err := g.tasks.wait(ctx, e.label())
	if err != nil {
		return nil, nil, err
	}
	g.release(e.label())

	// A test of the commit can write the volume of the runs, so the gate
	// follows no link out of it. It opens the volume and not the directory of
	// the run: a pipe in place of that directory would hold the open.
	root, err := os.OpenRoot(g.cfg.Work)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	run := filepath.Base(dir)
	out, _ := readBounded(root, filepath.Join(run, logFile), maxLog)
	if taskState != "exited" {
		said := g.tasks.said(ctx, e.label())
		g.saveLog(e.Commit, append(out, "== the task "+taskState+"\n"+said...))
		return nil, nil, fmt.Errorf("its task %s: %s", taskState, tail(said))
	}
	g.saveLog(e.Commit, out)
	rep := &report{}
	if err := readJSON(root, filepath.Join(run, reportFile), rep); err != nil {
		return nil, nil, err
	}
	if rep.Broken != "" {
		return nil, nil, errors.New(rep.Broken)
	}
	if e.Machine {
		if err := startNix(machine...); err != nil {
			return nil, nil, err
		}
	}
	var log []byte
	if e.Machine {
		said, err := g.joinMachine(ctx, e, dir, rep)
		log = slices.Concat(out, []byte("== machine\n"), said)
		g.saveLog(e.Commit, log)
		if err != nil {
			return nil, nil, err
		}
	} else {
		log = append(out, "== machine\n"+noMachine+"\n"...)
		g.saveLog(e.Commit, log)
	}
	if err := startNix(); err != nil {
		return nil, nil, err
	}
	if nix != nil {
		d := <-nix
		nix = nil
		g.saveLog(e.Commit, append(log, d.log...))
		if d.err != nil {
			return nil, nil, d.err
		}
		rep.Ran = append(rep.Ran, d.rep.Ran...)
		rep.Failures = append(rep.Failures, d.rep.Failures...)
		rep.Parts = append(rep.Parts, d.rep.Parts...)
		// A build with no time leaves the run open, unless the commit fails
		// whatever that build would say.
		if d.rep.Late != "" && !slices.ContainsFunc(rep.Failures, func(f failure) bool { return !f.PassedAlone }) {
			return nil, nil, fmt.Errorf("the Nix build: it had no time for the build of %s", d.rep.Late)
		}
	}
	res, err := g.judge(ctx, *e, rep)
	return res, rep, err
}

func (e entry) fetchLabel() string { return e.label() + "-fetch" }

// fetchCrates fetches the crates of the source in dir, in a task of the realm
// of the fetches. While crates.io does not answer, it tries again after a
// pause, so that the commit stays in the queue. A fetch that meets its limit
// with no such answer is tried fetchTries times in all, and then is an error. A
// source with no crate needs no task.
func (g *lane) fetchCrates(ctx context.Context, e *entry, dir string) error {
	c, err := readChoice(dir)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(programs, func(p program) bool {
		_, ok := manifest(filepath.Join(dir, srcDir), p.dir)
		return ok && c.needs(p)
	}) {
		return nil
	}
	label := e.fetchLabel()
	for pause := time.Second; ; pause = min(2*pause, time.Minute) {
		if err := g.fetches.spawn(ctx, label, "/", map[string]string{"CARGO_HOME": g.cfg.Crates},
			filepath.Join(dir, binaryFile), "fetch", dir); err != nil {
			return err
		}
		state, err := g.fetches.wait(ctx, label)
		if err != nil {
			return err
		}
		if state != "exited" {
			return fmt.Errorf("the task of the fetch %s: %s", state, tail(g.fetches.said(ctx, label)))
		}
		root, err := os.OpenRoot(g.cfg.Work)
		if err != nil {
			return err
		}
		var f fetched
		err = readJSON(root, filepath.Join(filepath.Base(dir), fetchFile), &f)
		root.Close()
		if err := cmp.Or(err, g.fetches.remove(ctx, label)); err != nil {
			return err
		}
		if f.Broken != "" {
			return errors.New(f.Broken)
		}
		if f.Late != "" {
			e.Late++
			if err := g.setHead(*e); err != nil {
				return err
			}
			if e.Late >= fetchTries {
				return fmt.Errorf("%s, in %d tries", f.Late, e.Late)
			}
		}
		said := cmp.Or(f.Network, f.Late)
		if said == "" {
			return nil
		}
		g.logger.Warn("the gate cannot fetch the crates", slog.String("commit", e.Commit), slog.String("error", said))
		select {
		case <-time.After(pause):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// readJSON reads the value of the file name of root.
func readJSON(root *os.Root, name string, v any) error {
	data, err := readBounded(root, name, 32<<20)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("the file %s does not parse: %v", filepath.Base(name), err)
	}
	return nil
}

// readBounded reads the file name of root. Of a file above limit bytes, it
// reads the start and the end.
func readBounded(root *os.Root, name string, limit int64) ([]byte, error) {
	// The open of a pipe would else wait for a writer.
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a file", name)
	}
	if info.Size() <= limit {
		return io.ReadAll(io.LimitReader(f, limit))
	}
	if filepath.Base(name) != logFile {
		return nil, fmt.Errorf("%s has more than %d bytes", name, limit)
	}
	head, end := make([]byte, limit/4), make([]byte, limit-limit/4)
	if _, err := f.ReadAt(head, 0); err != nil {
		return nil, err
	}
	if _, err := f.ReadAt(end, info.Size()-int64(len(end))); err != nil {
		return nil, err
	}
	return slices.Concat(head, []byte(cutNote(info.Size()-limit)), end), nil
}

func cutNote(n int64) string { return fmt.Sprintf("\n… %d bytes cut …\n", n) }

// realDir makes the directory at path. A test of the other lane writes the
// volume that holds it, and can have put a link in its place.
func realDir(path string) error {
	if info, err := os.Lstat(path); err == nil && !info.IsDir() {
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return os.MkdirAll(path, 0o700)
}

// prepare puts the source of the commit and the program of the suite in dir.
func (g *lane) prepare(ctx context.Context, e *entry, dir string) error {
	if g.own {
		if err := cmp.Or(realDir(g.cfg.Work), realDir(g.cfg.Crates)); err != nil {
			return err
		}
	}
	if err := removeAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := g.update(ctx, e.Commit); err != nil {
		return err
	}
	main, err := g.git.resolve(ctx, "refs/heads/main")
	if err != nil {
		return errors.New("the remote has no branch main")
	}
	e.Main = main
	if err := g.setHead(*e); err != nil {
		return err
	}
	src := filepath.Join(dir, srcDir)
	if err := g.git.export(ctx, e.Commit, src); err != nil {
		return err
	}
	c, err := g.choose(ctx, e.Commit, main, src, dir, e.Full)
	if err != nil {
		return err
	}
	c.setNix(src)
	// The race detector makes the searches over a model many times dearer, so
	// only the run that nobody waits for has it.
	c.Race = e.Daily
	if len(c.Nix) > 0 {
		has, err := g.hasNix(ctx)
		if err != nil {
			return err
		}
		if !has {
			for _, word := range c.Nix {
				c.Host = append(c.Host, "`"+word+"`: the gate has no realm for it")
			}
			c.LeftOut = append(c.LeftOut, c.Nix...)
			slices.Sort(c.LeftOut)
			c.Nix = nil
		}
	}
	e.Choice = &c
	if err := g.setHead(*e); err != nil {
		return err
	}
	if err := writeJSON(dir, choiceFile, c); err != nil {
		return err
	}
	return copyProgram(filepath.Join(dir, binaryFile))
}

// update fetches the remote for a run of commit. While the remote does not
// answer, it goes on when the copy holds the commit and main, and else tries
// again after a pause, so that the commit stays in the queue. An error says
// that ctx ended.
func (g *gate) update(ctx context.Context, commit string) error {
	for pause := time.Second; ; pause = min(2*pause, time.Minute) {
		err := g.git.fetch(ctx)
		if err == nil {
			return nil
		}
		g.logger.Warn("the gate cannot fetch", slog.String("commit", commit), slog.Any("error", err))
		_, noCommit := g.git.resolve(ctx, commit)
		_, noMain := g.git.resolve(ctx, "refs/heads/main")
		if noCommit == nil && noMain == nil {
			return nil
		}
		select {
		case <-time.After(pause):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// removeAll removes dir, whatever a test left in it: directories with no right
// to read or to write, and paths above the limit of the kernel. It follows no
// link. It moves each directory up into dir before it goes below it, so each
// path that it uses is short, and it holds no directory open.
func removeAll(dir string) error {
	// A test can take the rights of the volume that holds dir.
	openUp(filepath.Dir(dir))
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !info.IsDir():
		return os.Remove(dir)
	}
	openUp(dir)
	for moved := 0; ; {
		all, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		if len(all) == 0 {
			return os.Remove(dir)
		}
		for _, d := range all {
			path := filepath.Join(dir, d.Name())
			if d.IsDir() {
				openUp(path)
				below, err := os.ReadDir(path)
				if err != nil {
					return err
				}
				for _, b := range below {
					from := filepath.Join(path, b.Name())
					if !b.IsDir() {
						if err := os.Remove(from); err != nil {
							return err
						}
						continue
					}
					// A move to another directory needs the right to write
					// the one that moves.
					openUp(from)
					// The test chose the names in dir, so the next number can
					// be one of them.
					to, free := "", error(nil)
					for free == nil {
						to = filepath.Join(dir, strconv.Itoa(moved))
						moved++
						_, free = os.Lstat(to)
					}
					if !errors.Is(free, fs.ErrNotExist) {
						return free
					}
					if err := os.Rename(from, to); err != nil {
						return err
					}
				}
			}
			if err := os.Remove(path); err != nil {
				return err
			}
		}
	}
}

// openUp gives the owner each right on the directory at path. When it cannot,
// the step that needs the right says why.
func openUp(path string) {
	if info, err := os.Lstat(path); err == nil && info.IsDir() {
		os.Chmod(path, info.Mode()|0o700)
	}
}

func copyProgram(to string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return copyFile(self, to)
}

// judge makes the result of a run from its report. A test that passed on the
// second try passes the commit only when main has it.
func (g *gate) judge(ctx context.Context, e entry, rep *report) (*Result, error) {
	var alone []testName
	for _, f := range rep.Failures {
		if f.PassedAlone {
			alone = append(alone, f.testName)
		}
	}
	inMain, err := g.git.tests(ctx, e.Main, alone)
	if err != nil {
		return nil, err
	}
	res := &Result{Commit: e.Commit, Result: passed, Passed: rep.Passed, Failed: rep.Failed, NotRun: rep.NotRun,
		Seconds: int(time.Since(e.Started).Seconds()), Machine: noMachine, Failures: []Failure{}, Flaky: []Failure{}}
	if e.Machine {
		res.Machine = machineRan
		if rep.NoBatch {
			res.Machine = noSkip
		}
	}
	res.Slowest = slowest(rep.Parts)
	covers := wholeCovers()
	if e.Choice != nil {
		covers = e.Choice.Covers
	}
	res.Covers = &covers
	for _, f := range rep.Failures {
		x := Failure{Package: f.Package, Test: f.Test, Text: f.Text}
		if f.PassedAlone && inMain[f.testName] {
			res.Flaky = append(res.Flaky, x)
			continue
		}
		x.NewFlaky = f.PassedAlone
		res.Failures = append(res.Failures, x)
		res.Result = failed
	}
	return res, nil
}

// finish takes e out of the queue, keeps what its run gave, and answers its
// callers. A run with an error gives no result. It returns what the runs since
// the last whole run of main left out, before this one.
func (g *gate) finish(e entry, res *Result, rep *report, err error) (since []Covers) {
	g.mu.Lock()
	defer g.mu.Unlock()
	line := g.st.line(e.Own)
	*line = slices.DeleteFunc(*line, func(q entry) bool { return q.key() == e.key() })
	since = slices.Clone(g.st.Since)
	var kept Result
	if err == nil {
		g.recordFlakes(*res, rep.Ran)
		if n := len(res.Failures) - maxFailures; n > 0 {
			res.Failures = append(res.Failures[:maxFailures], Failure{Text: fmt.Sprintf("%d more failures: Log has them", n)})
		}
		g.st.Results = slices.DeleteFunc(g.st.Results, func(r Result) bool { return r.Commit == res.Commit })
		g.st.Results = append(g.st.Results, *res)
		g.st.Results = g.st.Results[max(len(g.st.Results)-maxResults, 0):]
		kept = *res
		switch c := res.Covers; {
		case c == nil:
		case c.Whole && c.Race:
			g.st.Whole, g.st.Since = whole{e.Commit, time.Now().UTC()}, nil
		case !c.Whole:
			g.recordShort(*res)
			g.st.Since = append(g.st.Since, *c)
			g.st.Since = g.st.Since[max(len(g.st.Since)-maxResults, 0):]
		}
	}
	if serr := g.save(); serr != nil {
		g.logger.Error("the gate cannot write its state", slog.Any("error", serr))
	}
	if c := g.calls[e.key()]; c != nil {
		c.res, c.err = kept, err
		delete(g.calls, e.key())
		close(c.done)
	}
	return since
}

// slowest gives the parts that took longest, the longest first. A test of the
// commit can write the report, so a name is cut.
func slowest(parts []Part) []Part {
	parts = slices.Clone(parts)
	slices.SortStableFunc(parts, func(a, b Part) int { return cmp.Compare(b.Seconds, a.Seconds) })
	parts = parts[:min(len(parts), maxSlowest)]
	for i := range parts {
		parts[i].Name = parts[i].Name[:min(len(parts[i].Name), maxPartName)]
	}
	return parts
}

// recordShort keeps the time of res, the result of a run of a part. The caller
// holds g.mu.
func (g *gate) recordShort(res Result) {
	now := time.Now().UTC()
	run := shortRun{Commit: res.Commit, At: now, Seconds: res.Seconds}
	if len(res.Slowest) > 0 {
		run.Slowest = res.Slowest[0]
	}
	g.st.Short = append(slices.DeleteFunc(g.st.Short, func(r shortRun) bool { return now.Sub(r.At) > recent }), run)
}

// recordFlakes records each test of res that failed and then passed, and
// counts the run for each test that the gate knows as flaky. The caller holds
// g.mu.
func (g *gate) recordFlakes(res Result, ran []testName) {
	now := time.Now().UTC()
	flaked := map[testName]bool{}
	for i, f := range slices.Concat(res.Flaky, res.Failures) {
		name := testName{f.Package, f.Test}
		if i >= len(res.Flaky) && !f.NewFlaky || flaked[name] {
			continue
		}
		flaked[name] = true
		at := slices.IndexFunc(g.st.Flakes, func(k *flake) bool { return k.testName == name })
		if at < 0 {
			at = len(g.st.Flakes)
			g.st.Flakes = append(g.st.Flakes, &flake{testName: name})
		}
		k := g.st.Flakes[at]
		k.Flaked++
		k.Last, k.Said, k.NewFlaky = now, f.Text, f.NewFlaky
		k.At = append(slices.DeleteFunc(k.At, func(t time.Time) bool { return now.Sub(t) > recent }), now)
		if !slices.Contains(k.Commits, res.Commit) {
			k.Commits = append(k.Commits, res.Commit)
			k.Commits = k.Commits[max(len(k.Commits)-maxCommits, 0):]
		}
	}
	had := map[testName]bool{}
	for _, name := range ran {
		had[name] = true
	}
	for _, k := range g.st.Flakes {
		if had[k.testName] || flaked[k.testName] {
			k.Runs++
		}
	}
	slices.SortStableFunc(g.st.Flakes, func(a, b *flake) int { return b.Last.Compare(a.Last) })
	g.st.Flakes = g.st.Flakes[:min(len(g.st.Flakes), maxFlakes)]
}

func (g *gate) logPath(commit string) string {
	return filepath.Join(g.cfg.State, "logs", commit+".log")
}

// saveLog keeps out as the output of the last run of the commit, and drops the
// outputs of the oldest runs.
func (g *gate) saveLog(commit string, out []byte) {
	if len(out) > maxLog {
		out = slices.Concat(out[:maxLog/4], []byte(cutNote(int64(len(out)-maxLog))), out[len(out)-maxLog*3/4:])
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	err := replace(g.logPath(commit), out)
	if err == nil {
		g.st.Logs = append(slices.DeleteFunc(g.st.Logs, func(c string) bool { return c == commit }), commit)
		for len(g.st.Logs) > maxLogs {
			os.Remove(g.logPath(g.st.Logs[0]))
			g.st.Logs = g.st.Logs[1:]
		}
		err = g.save()
	}
	if err != nil {
		g.logger.Error("the gate cannot keep an output", slog.String("commit", commit), slog.Any("error", err))
	}
}
