package linker

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// This property runs a daemon that serves through random operations, and
// compares the Linker with a model that holds only what the contract says:
//
//   - at each Start of the Runner the directory serve of the daemon is empty;
//   - a call into a served name gets the answer of the socket that the last
//     task of the serving daemon bound, or is unavailable;
//   - when the daemon has no task that the Linker takes for live, the
//     directory serve is empty;
//   - the directory of a daemon exists exactly while its record does, and
//     serve exists, with mode 0777, exactly for a daemon that serves.
//
// A task that the test binds for stands in with a unix socket of its own,
// which answers with the token "DAEMON/TASK". A socket outlives the end of
// its task, as a process that the task left behind does, so that a socket
// that the Linker leaves in serve stays reachable.
//
// SEALAB_PROP_CASES sets the number of cases, and SEALAB_PROP_SEED runs one
// seed alone.

var (
	propServeDaemons = []string{"d1", "d2"}
	propNames        = []string{"s1", "s2", "s3"}
)

// propServeOp is one operation of a case.
type propServeOp struct {
	kind  string
	d     string
	names []string
	state string
	dur   time.Duration
}

func (o propServeOp) String() string {
	s := o.kind
	for _, v := range []string{o.d, o.state, strings.Join(o.names, ","), o.dur.String()} {
		if v != "" && v != "0s" {
			s += " " + v
		}
	}
	return s
}

// propTask is a task of a daemon as the model has it.
type propTask struct {
	id, daemon string
	// ended says that the Runner holds the task as ended, and learned that
	// the Linker knows it, by a reconcile, a restart or a stop.
	ended, learned, removed bool
	bound                   map[string]bool
}

// propDaemon is a daemon as the model has it.
type propDaemon struct {
	name, id string
	serve    []string
	stopped  bool
	tasks    []*propTask
	// late says that a socket was bound after the Linker had emptied serve for the
	// end of the last task, as a process that the task left behind does. The
	// next start empties it.
	late bool
}

func (m *propDaemon) last() *propTask {
	if len(m.tasks) == 0 {
		return nil
	}
	return m.tasks[len(m.tasks)-1]
}

// live reports whether the Linker takes the last task of the daemon for live.
func (m *propDaemon) live() bool {
	t := m.last()
	return t != nil && !t.removed && !(t.ended && t.learned)
}

// propStart is a start of a serving task that the hook saw.
type propStart struct{ daemon, task string }

type propServeCase struct {
	t    *testing.T
	d    *daemonTest
	rng  *rand.Rand
	seed uint64
	ops  []propServeOp

	daemons map[string]*propDaemon // by name, while it exists
	ever    []*propDaemon
	tasks   map[string]*propTask
	caller  caller

	mu         sync.Mutex
	starts     []propStart
	synced     int
	violations []string
	failNext   string
	servers    []*http.Server
}

func (c *propServeCase) hookFail(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.violations = append(c.violations, fmt.Sprintf(format, args...))
}

// daemonOfTask returns the id of the daemon that started the task: the last id
// of the scope of the Runner's Start.
func (c *propServeCase) daemonOfTask(task string) string {
	for _, line := range c.d.fr.callLog() {
		if w := strings.Fields(line); len(w) == 3 && w[0] == "Start" && w[2] == task {
			return path.Base(w[1])
		}
	}
	return ""
}

// onStart runs inside Start of the Runner.
func (c *propServeCase) onStart(in runner.StartInput) error {
	if !in.Serve {
		return nil
	}
	daemon := c.daemonOfTask(in.ID)
	dir := filepath.Join(c.d.dir, daemon, "serve")
	es, err := os.ReadDir(dir)
	if err != nil || len(es) > 0 {
		var names []string
		for _, e := range es {
			names = append(names, e.Name())
		}
		c.hookFail("at the start of task %s the directory serve of daemon %s holds %v, %v", in.ID, daemon, names, err)
	}
	c.mu.Lock()
	fail := c.failNext
	c.failNext = ""
	if fail == "" {
		c.starts = append(c.starts, propStart{daemon, in.ID})
	}
	c.mu.Unlock()
	switch fail {
	case "invalid":
		return service.Errorf(service.InvalidArgument, "the Runner starts nothing")
	case "unavailable":
		// The container started, and left sockets, before the answer was lost.
		for _, n := range propNames {
			c.listen(daemon, n, "phantom")
		}
		return service.Errorf(service.Unavailable, "the Runner cannot be reached")
	}
	return nil
}

// listen binds NAME.sock in serve of the daemon as a task would, with mode
// 0666, and answers each request with token.
func (c *propServeCase) listen(daemon, name, token string) {
	p := filepath.Join(c.d.dir, daemon, "serve", name+".sock")
	os.Remove(p)
	ln, err := net.Listen("unix", p)
	if err != nil {
		c.hookFail("the test cannot bind %s: %v", p, err)
		return
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	if err := os.Chmod(p, 0o666); err != nil {
		c.hookFail("the test cannot chmod %s: %v", p, err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, token) })}
	c.mu.Lock()
	c.servers = append(c.servers, srv)
	c.mu.Unlock()
	go srv.Serve(ln)
}

// kick waits until the loop of the daemon has done each step that the state
// before the call called for.
func (c *propServeCase) kick(id string) {
	c.d.l.mu.Lock()
	ch := c.d.l.realms[id]
	c.d.l.mu.Unlock()
	if ch == nil {
		c.t.Fatalf("seed %d: the Linker holds no daemon %s\n%s", c.seed, id, c.sequence())
	}
	for range 2 {
		ch.run.kick <- struct{}{}
		deadline := time.Now().Add(5 * time.Second)
		for len(ch.run.kick) > 0 {
			if time.Now().After(deadline) {
				c.t.Fatalf("seed %d: the loop of daemon %s does not take a kick\n%s", c.seed, id, c.sequence())
			}
			time.Sleep(50 * time.Microsecond)
		}
	}
}

func (c *propServeCase) sequence() string {
	var b strings.Builder
	for i, o := range c.ops {
		fmt.Fprintf(&b, "  %d. %s\n", i+1, o)
	}
	return b.String()
}

// sync takes the starts that the hook saw into the model.
func (c *propServeCase) sync() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.starts[c.synced:] {
		for _, m := range c.ever {
			if m.id == s.daemon {
				t := &propTask{id: s.task, daemon: s.daemon, bound: map[string]bool{}}
				m.tasks = append(m.tasks, t)
				c.tasks[s.task] = t
				m.late = false
			}
		}
	}
	c.synced = len(c.starts)
}

func (c *propServeCase) learn() {
	for _, m := range c.daemons {
		for _, t := range m.tasks {
			if t.ended {
				t.learned = true
			}
		}
	}
}

func (c *propServeCase) existing() []*propDaemon {
	var out []*propDaemon
	for _, n := range propServeDaemons {
		if m := c.daemons[n]; m != nil {
			out = append(out, m)
		}
	}
	return out
}

func (c *propServeCase) spawnCaller() {
	id := spawnIn(c.t, c.d.root, `{"realm":"a","image":"img"}`)
	c.caller = socketCaller(socketOf(c.d.dir, id))
}

// pick draws one daemon of the model that satisfies ok, or nil.
func (c *propServeCase) pick(ok func(*propDaemon) bool) *propDaemon {
	var cands []*propDaemon
	for _, m := range c.existing() {
		if ok(m) {
			cands = append(cands, m)
		}
	}
	if len(cands) == 0 {
		return nil
	}
	return cands[c.rng.IntN(len(cands))]
}

func (c *propServeCase) subset(max int) []string {
	var out []string
	for _, n := range propNames {
		if c.rng.IntN(3) == 0 && len(out) < max {
			out = append(out, n)
		}
	}
	return out
}

// draw draws the next operation, which the state of the model allows.
func (c *propServeCase) draw() propServeOp {
	running := func(m *propDaemon) bool { t := m.last(); return t != nil && !t.removed && !t.ended }
	endedTask := func(m *propDaemon) bool { t := m.last(); return t != nil && !t.removed && t.ended }
	serving := func(m *propDaemon) bool { return len(m.serve) > 0 && m.last() != nil }
	for {
		switch n := c.rng.IntN(100); {
		case n < 12:
			var free []string
			for _, name := range propServeDaemons {
				if c.daemons[name] == nil || c.rng.IntN(5) == 0 {
					free = append(free, name)
				}
			}
			if len(free) == 0 {
				continue
			}
			return propServeOp{kind: "new", d: free[c.rng.IntN(len(free))], names: c.subset(2)}
		case n < 24:
			if m := c.pick(running); m != nil {
				return propServeOp{kind: "end", d: m.name, state: []string{runner.StateExited, runner.StateFailed, runner.StateStopped}[c.rng.IntN(3)]}
			}
		case n < 28:
			return propServeOp{kind: "learn"}
		case n < 40:
			// A task of a stopped daemon is ended and known: this removes it, often.
			if c.rng.IntN(2) == 0 {
				if m := c.pick(func(m *propDaemon) bool { return m.stopped && endedTask(m) }); m != nil {
					return propServeOp{kind: "rmtask", d: m.name}
				}
			}
			// The Linker has not yet seen the end of the task that this removes, most often.
			if m := c.pick(func(m *propDaemon) bool { return endedTask(m) && !m.last().learned }); m != nil {
				return propServeOp{kind: "rmtask", d: m.name}
			}
			if m := c.pick(endedTask); m != nil {
				return propServeOp{kind: "rmtask", d: m.name}
			}
		case n < 48:
			if m := c.pick(func(*propDaemon) bool { return true }); m != nil {
				return propServeOp{kind: "stop", d: m.name}
			}
		case n < 56:
			if m := c.pick(func(m *propDaemon) bool { return m.stopped }); m != nil {
				return propServeOp{kind: "start", d: m.name}
			}
		case n < 61:
			if m := c.pick(func(*propDaemon) bool { return true }); m != nil {
				return propServeOp{kind: "remove", d: m.name}
			}
		case n < 71:
			if m := c.pick(serving); m != nil {
				return propServeOp{kind: "bind", d: m.name, names: slices.Compact(slices.Sorted(slices.Values(append(c.subset(3), m.serve...))))}
			}
		case n < 81:
			return propServeOp{kind: "call", names: []string{propNames[c.rng.IntN(len(propNames))]}}
		case n < 85:
			return propServeOp{kind: "failnext", state: []string{"invalid", "unavailable"}[c.rng.IntN(2)]}
		case n < 93:
			return propServeOp{kind: "advance", dur: []time.Duration{time.Second, 3 * time.Second, 70 * time.Second}[c.rng.IntN(3)]}
		default:
			return propServeOp{kind: "restart"}
		}
	}
}

func (c *propServeCase) apply(o propServeOp) string {
	root := c.d.root
	m := c.daemons[o.d]
	body := `{"daemon":"` + o.d + `","realm":"a"}`
	status := func(path, body string, want int) string {
		if a := mustCall(c.t, root, "POST", path, body); a.status != want {
			return fmt.Sprintf("%s answers %d %s, want %d", path, a.status, a.body, want)
		}
		return ""
	}
	switch o.kind {
	case "new":
		free := c.daemons[o.d] == nil
		for _, other := range c.existing() {
			for _, n := range o.names {
				if slices.Contains(other.serve, n) {
					free = false
				}
			}
		}
		in := map[string]any{"name": o.d, "realm": "a", "image": "img", "args": []string{"run"}}
		if len(o.names) > 0 {
			in["serve"] = o.names
		}
		data, _ := json.Marshal(in)
		a := mustCall(c.t, root, "POST", taskSvc+"/NewDaemon", string(data))
		if !free {
			if a.status != http.StatusConflict {
				return fmt.Sprintf("NewDaemon of a name that is taken answers %d %s, want 409", a.status, a.body)
			}
			return ""
		}
		if a.status != http.StatusOK {
			return fmt.Sprintf("NewDaemon answers %d %s", a.status, a.body)
		}
		var out struct{ ID string }
		json.Unmarshal(a.body, &out)
		nm := &propDaemon{name: o.d, id: out.ID, serve: o.names}
		c.daemons[o.d] = nm
		c.ever = append(c.ever, nm)
	case "end":
		t := m.last()
		var code *int
		if o.state == runner.StateExited {
			code = ptr(0)
		} else {
			code = ptr(1)
		}
		endRun(c.d.fr, t.id, o.state, code)
		t.ended = true
	case "learn":
		if err := c.d.l.reconcile(context.Background()); err != nil {
			return err.Error()
		}
		c.learn()
	case "rmtask":
		t := m.last()
		t.removed = true
		// The removal marks the daemon dirty, so that the loop empties serve
		// again, even of a socket that a process of the task bound late.
		m.late = false
		return status(taskSvc+"/Remove", `{"task":"`+t.id+`"}`, http.StatusOK)
	case "stop":
		m.stopped = true
		for _, t := range m.tasks {
			t.ended, t.learned = true, true
		}
		return status(taskSvc+"/StopDaemon", body, http.StatusOK)
	case "start":
		m.stopped = false
		return status(taskSvc+"/StartDaemon", body, http.StatusOK)
	case "remove":
		delete(c.daemons, o.d)
		return status(taskSvc+"/RemoveDaemon", body, http.StatusOK)
	case "bind":
		t := m.last()
		if t.learned || t.removed {
			m.late = true
		}
		for _, n := range o.names {
			c.listen(m.id, n, m.id+"/"+t.id)
			t.bound[n] = true
		}
	case "call":
		return c.call(o.names[0])
	case "failnext":
		c.mu.Lock()
		c.failNext = o.state
		c.mu.Unlock()
	case "advance":
		c.d.clk.advance(o.dur)
	case "restart":
		c.d.restart()
		c.learn()
		c.spawnCaller()
	}
	return ""
}

// call calls the served name from a task of the realm and compares the answer
// with the model.
func (c *propServeCase) call(name string) string {
	var x *propDaemon
	for _, m := range c.existing() {
		if slices.Contains(m.serve, name) {
			x = m
		}
	}
	if x == nil {
		// No daemon serves the name, so the realm holds no such name.
		a := mustCall(c.t, c.caller, "POST", "/"+name+"/Call", `{}`)
		if a.status != http.StatusNotFound {
			return fmt.Sprintf("a call of %s, which no daemon serves now, answers %d %s, want not found", name, a.status, a.body)
		}
		return ""
	}
	a := mustCall(c.t, c.caller, "POST", "/"+name+"/Call", `{}`)
	t := x.last()
	if a.status == http.StatusOK {
		switch {
		case x.stopped:
			return fmt.Sprintf("a call of %s reaches %s of the stopped daemon %s", name, a.body, x.name)
		case t == nil || string(a.body) != x.id+"/"+t.id:
			return fmt.Sprintf("a call of %s reaches %s, and the task of daemon %s is %v", name, a.body, x.name, t)
		}
		return ""
	}
	if a.status != http.StatusServiceUnavailable {
		return fmt.Sprintf("a call of %s answers %d %s, want unavailable", name, a.status, a.body)
	}
	if t != nil && !x.stopped && !t.ended && !t.removed && t.bound[name] {
		return fmt.Sprintf("a call of %s is unavailable, and the task %s of daemon %s runs and bound it", name, t.id, x.name)
	}
	return ""
}

// check compares the files with the model.
func (c *propServeCase) check() string {
	c.mu.Lock()
	vs := slices.Clone(c.violations)
	c.mu.Unlock()
	if len(vs) > 0 {
		return strings.Join(vs, "; ")
	}
	exists := map[string]bool{}
	for _, m := range c.existing() {
		exists[m.id] = true
	}
	var wantServe []string
	for _, m := range c.ever {
		_, derr := os.Lstat(filepath.Join(c.d.dir, m.id))
		_, rerr := os.Lstat(recordFile(c.d.l, m.id))
		if (derr == nil) != exists[m.id] || (rerr == nil) != exists[m.id] {
			return fmt.Sprintf("daemon %s (%s) exists: %v; its directory: %v, its record: %v", m.name, m.id, exists[m.id], derr, rerr)
		}
		if !exists[m.id] {
			continue
		}
		info, err := os.Lstat(filepath.Join(c.d.dir, m.id, "serve"))
		if len(m.serve) == 0 {
			if err == nil {
				return fmt.Sprintf("daemon %s serves nothing and has a directory serve", m.name)
			}
			continue
		}
		wantServe = append(wantServe, m.id)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0o777 {
			return fmt.Sprintf("the directory serve of daemon %s is %v, %v; want a directory of mode 0777", m.name, info, err)
		}
		if es, _ := os.ReadDir(filepath.Join(c.d.dir, m.id, "serve")); len(es) > 0 && !m.live() && !m.late {
			var names []string
			for _, e := range es {
				names = append(names, e.Name())
			}
			return fmt.Sprintf("the directory serve of daemon %s holds %v and no task of it is live", m.name, names)
		}
	}
	// A directory serve of mode 0777 is the daemon's, and a task's mount point has 0755.
	dirs, _ := filepath.Glob(filepath.Join(c.d.dir, "*", "serve"))
	var got []string
	for _, p := range dirs {
		if info, err := os.Lstat(p); err == nil && info.Mode().Perm() == 0o777 {
			got = append(got, filepath.Base(filepath.Dir(p)))
		}
	}
	slices.Sort(got)
	slices.Sort(wantServe)
	if !slices.Equal(got, wantServe) {
		return fmt.Sprintf("the directories serve of mode 0777 are of %v, want %v", got, wantServe)
	}
	return ""
}

func (c *propServeCase) run(n int) {
	c.t.Helper()
	fail := func(what string) {
		c.t.Helper()
		c.t.Fatalf("seed %d, rerun with SEALAB_PROP_SEED=%d: %s\nthe operations up to the failure, which is the last:\n%s", c.seed, c.seed, what, c.sequence())
	}
	for range n {
		o := c.draw()
		if len(c.ops) == 0 {
			o = propServeOp{kind: "new", d: "d1", names: []string{"s1"}}
		}
		c.ops = append(c.ops, o)
		if what := c.apply(o); what != "" {
			fail(what)
		}
		for _, m := range c.existing() {
			c.kick(m.id)
		}
		c.sync()
		if what := c.check(); what != "" {
			fail(what)
		}
	}
}

func runPropServe(t *testing.T, seed uint64) {
	d := newDaemonTest(t)
	c := &propServeCase{t: t, d: d, seed: seed, rng: rand.New(rand.NewPCG(seed, 1)), daemons: map[string]*propDaemon{}, tasks: map[string]*propTask{}}
	d.fr.mu.Lock()
	d.fr.onStart = c.onStart
	d.fr.mu.Unlock()
	t.Cleanup(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, s := range c.servers {
			s.Close()
		}
	})
	c.spawnCaller()
	c.run(10 + c.rng.IntN(31))
}

// Serve and its sockets hold across the life of a daemon: see the comment at
// the top of this file.
func TestServeAndItsSocketsHoldAcrossTheLifeOfADaemon(t *testing.T) {
	if seed := treeSetting("SEALAB_PROP_SEED", 0); seed != 0 {
		runPropServe(t, seed)
		return
	}
	n := treeSetting("SEALAB_PROP_CASES", 50)
	for i := range n {
		t.Run(fmt.Sprint("seed", i+1), func(t *testing.T) {
			t.Parallel()
			runPropServe(t, i+1)
		})
	}
}
