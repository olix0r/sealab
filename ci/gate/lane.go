package main

import (
	"context"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// The gate has two lanes, each with at most one run: one for the calls of Check,
// and one for the whole runs of main that the gate starts itself.
//
// A lane has its own directory in each volume that a run of it writes while the
// other lane runs: the volumes of the runs, of the machine and of the crates.
// Those of the lane of the calls are the volumes themselves, and those of the
// other are mainDir in each. The suite and the machine of the second lane run in
// realms of their own when the gate has them: a realm bounds the memory and the
// processes of all its tasks.
//
// A realm that the lanes share is held by one lane at a time. The Nix part is
// one such: the disk of its build is one, and the volume of the closure is at a
// fixed path in the realm of the test drivers.

// mainDir is the directory of the second lane in a volume, and the end of the
// name of each of its realms.
const mainDir = "main"

// lane is the part of the gate that runs one line. Its cfg and its clients are
// those of the lane.
type lane struct {
	*gate
	// own says that it is the lane of the runs of main.
	own bool
	cfg config

	tasks, fetches, machines, nixes, checks *taskClient
}

func (g *gate) lane(own bool) *lane {
	cfg := g.cfg
	if own {
		for _, volume := range []*string{&cfg.Work, &cfg.VM, &cfg.Crates} {
			if *volume != "" {
				*volume = filepath.Join(*volume, mainDir)
			}
		}
	}
	l := &lane{gate: g, own: own, cfg: cfg,
		tasks: newTaskClient(cfg, cfg.Realm), fetches: newTaskClient(cfg, cfg.Fetch), machines: newTaskClient(cfg, cfg.Machine),
		nixes: newTaskClient(cfg, cfg.Nix), checks: newTaskClient(cfg, cfg.Check)}
	l.machines.image, l.machines.devices = cfg.MachineImage, []string{"kvm"}
	for _, c := range []*taskClient{l.nixes, l.checks} {
		c.image, c.devices = cfg.NixImage, []string{"kvm"}
	}
	return l
}

// findRealms gives the second lane its own realm of the suite and of the
// machine, when the gate has one. Else the lane shares that of the calls.
func (l *lane) findRealms(ctx context.Context) error {
	if !l.own {
		return nil
	}
	for _, r := range []struct {
		name  string
		realm *string
		tasks *taskClient
	}{{l.gate.cfg.Realm, &l.cfg.Realm, l.tasks}, {l.gate.cfg.Machine, &l.cfg.Machine, l.machines}} {
		if r.name == "" {
			continue
		}
		name := r.name + "-" + mainDir
		switch _, err := l.gate.tasks.show(ctx, name); {
		case isCode(err, service.NotFound):
			name = r.name
		case err != nil:
			return err
		}
		*r.realm, r.tasks.realm = name, name
	}
	return nil
}

// claim is a realm that a lane holds for a task.
type claim struct {
	own   bool
	realm string
}

// parts are the realms that the lanes hold.
type parts struct {
	mu sync.Mutex
	// held has the claims, each by the label of its task.
	held map[string]claim
	// waits counts the parts of the lane of the calls that wait. While one
	// does, the other lane starts none.
	waits int
	// had says that the run of a call that is under way has had its suite.
	// Until then the other lane does not take the realm of the suites, which
	// the two can share.
	had bool
	// changed closes at each change of held or of waits.
	changed chan struct{}
}

func newParts() *parts {
	return &parts{held: map[string]claim{}, changed: make(chan struct{})}
}

// signal wakes each lane that waits. The caller holds p.mu.
func (p *parts) signal() {
	close(p.changed)
	p.changed = make(chan struct{})
}

// hold claims realm for the task label, whatever the other lane holds: the task
// is there.
func (l *lane) hold(label, realm string) {
	l.parts.mu.Lock()
	defer l.parts.mu.Unlock()
	l.parts.held[label] = claim{l.own, realm}
	l.parts.signal()
}

// take claims realm for the task label, and says whether it did. The other lane
// must hold nothing of that realm, and, when it holds a part, the memory that
// binds the gate must hold the realms of both lanes. The lane of the runs of
// main also leaves the calls what they wait for. With wait it takes the
// claim when that is so, and an error says that ctx ended. Without wait the
// memory must hold the realm beside each that a lane holds, and beside.
func (l *lane) take(ctx context.Context, label, realm string, wait bool, beside ...string) (bool, error) {
	p := l.parts
	waiting := false
	defer func() {
		if waiting {
			p.mu.Lock()
			defer p.mu.Unlock()
			p.waits--
			p.signal()
		}
	}()
	for {
		l.mu.Lock()
		asked := len(l.st.Queue) > 0
		l.mu.Unlock()
		p.mu.Lock()
		if _, ok := p.held[label]; ok {
			p.mu.Unlock()
			return true, nil
		}
		changed := p.changed
		realms := append([]string{realm}, beside...)
		others, taken := false, l.own && (p.waits > 0 || asked && !p.had && realm == l.gate.cfg.Realm)
		for _, c := range p.held {
			realms = append(realms, c.realm)
			if c.own != l.own {
				others, taken = true, taken || c.realm == realm
			}
		}
		alone := len(p.held) == 0 && len(beside) == 0
		p.mu.Unlock()
		ok := !taken
		if ok && (others || !wait && !alone) {
			slices.Sort(realms)
			var err error
			if ok, err = l.fits(ctx, slices.Compact(realms)...); err != nil {
				return false, err
			}
		}
		p.mu.Lock()
		if changed != p.changed {
			p.mu.Unlock()
			continue
		}
		if ok {
			p.held[label] = claim{l.own, realm}
			p.signal()
			p.mu.Unlock()
			return true, nil
		}
		if !wait {
			p.mu.Unlock()
			return false, nil
		}
		if !l.own && !waiting {
			waiting = true
			p.waits++
		}
		p.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

// release gives up the claim of the task label, when there is one.
func (l *lane) release(label string) {
	l.parts.mu.Lock()
	defer l.parts.mu.Unlock()
	if c, ok := l.parts.held[label]; ok && !c.own && c.realm == l.cfg.Realm {
		l.parts.had = true
	}
	delete(l.parts.held, label)
	l.parts.signal()
}

// releaseAll gives up each claim of the lane, at the end of its run.
func (l *lane) releaseAll() {
	l.parts.mu.Lock()
	defer l.parts.mu.Unlock()
	maps.DeleteFunc(l.parts.held, func(_ string, c claim) bool { return c.own == l.own })
	if !l.own {
		l.parts.had = false
	}
	l.parts.signal()
}

// rejoin claims what the tasks of the run under way hold, before either lane
// starts a part.
func (l *lane) rejoin(ctx context.Context) {
	e, ok := l.head()
	if !ok || e.ID == "" {
		return
	}
	err := l.findRealms(ctx)
	held := func(c *taskClient, label, realm string, ended bool) {
		if err != nil {
			return
		}
		state, serr := c.state(ctx, label)
		switch {
		case isCode(serr, service.NotFound):
		case serr != nil:
			err = serr
		case ended || state == "starting" || state == "running":
			l.hold(label, realm)
		}
	}
	held(l.tasks, e.label(), l.cfg.Realm, false)
	if e.Machine {
		held(l.machines, e.machineLabel(), l.cfg.Machine, false)
	}
	// The Nix part holds its realm from its build to the end of its drivers.
	if _, done := l.nixKept(e); !done && e.Choice != nil && len(e.Choice.Nix) > 0 {
		held(l.nixes, e.buildLabel(), l.cfg.Nix, true)
	}
	if err != nil && ctx.Err() == nil {
		l.logger.Warn("the gate cannot tell what the run under way holds", slog.String("commit", e.Commit), slog.Any("error", err))
	}
}

// drop ends what the run of e has left, after it gave the result or broke.
func (l *lane) drop(ctx context.Context, e entry, broke bool) {
	warn := func(label string, err error) {
		if err != nil {
			l.logger.Warn("the task stays", slog.String("task", label), slog.Any("error", err))
		}
	}
	// A run that broke can leave its machine under way.
	if e.Machine {
		warn(e.machineLabel(), l.machines.end(ctx, e.machineLabel()))
	}
	// A run that broke can leave its suite under way too, and the next
	// run takes the directory in which it writes.
	drop := l.tasks.remove
	if broke {
		drop = l.tasks.end
	}
	warn(e.label(), drop(ctx, e.label()))
	l.nixTasks(e, func(c *taskClient, label string) {
		drop := c.remove
		if broke {
			drop = c.end
		}
		warn(label, drop(ctx, label))
	})
}

// run runs the line of the lane, one commit at a time, until ctx ends. The end
// of ctx ends no task: a new start joins it.
func (l *lane) run(ctx context.Context) {
	for ctx.Err() == nil {
		e, ok := l.head()
		if !ok {
			if l.own && l.next(ctx) {
				continue
			}
			var tick <-chan time.Time
			switch {
			case l.own && l.cfg.AfterMerge:
				tick = time.After(mergePoll)
			case l.own && l.cfg.Daily > 0:
				tick = time.After(l.cfg.Daily / 24)
			}
			select {
			case <-l.wakeOf(l.own):
			case <-tick:
			case <-ctx.Done():
			}
			continue
		}
		var res *Result
		var rep *report
		err := l.findRealms(ctx)
		if err == nil {
			res, rep, err = l.runOne(ctx, &e)
		}
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			l.logger.Error("the run broke", slog.String("commit", e.Commit), slog.Any("error", err))
			err = service.Errorf(service.Unavailable, "the run of %s broke: %v", e.Commit, err)
		} else {
			// Before the callers have their answer, so that List says it then.
			l.note(ctx, *res, e.Own || e.Commit == e.Main)
		}
		since := l.finish(e, res, rep, err)
		l.drop(ctx, e, err != nil)
		l.forgetNix(e)
		l.releaseAll()
		if err == nil {
			l.filing.Lock()
			l.fileItem(ctx)
			l.fileSlow(ctx)
			// A run with no -race can say that main fails, and not that the
			// fault that a run with -race found is gone.
			if res.Covers.Whole && (e.Daily || (e.Own || e.Commit == e.Main) && (res.Covers.Race || res.Result == failed)) {
				l.fileMain(ctx, *res, since)
			}
			l.filing.Unlock()
		}
	}
}

// label names the tasks of the run of e. The runs of the second lane say so.
func (e entry) label() string {
	if e.Own {
		return strings.Join([]string{"gate", mainDir, e.ID}, "-")
	}
	return "gate-" + e.ID
}
