package linker

import (
	"context"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// The property of this file: the Linker's count of open calls into a served
// name equals the count of a model that counts by the rule of the contract
// ("A call into a served name"), at each step of a sequence of operations, and
// is zero when the sequence ends. A case is a seed. The variable
// SEALAB_PROP_CASES gives the number of cases, SEALAB_PROP_FROM the first seed,
// and SEALAB_PROP_SEED runs one seed alone.
//
// The realm a holds the inward names bot and adm, which lead to the names
// inbox and admin that the daemons srv and srv2 of the realm a/b serve. The
// realm a/b and each realm below it hold inbox and admin, and each realm below
// a holds bot and adm. A realm that calls gets one task, which it spawns at its first call. The servers are stand-ins that
// the test binds, and each call tells its server its kind by a number in the
// query, so that the test knows which calls have crossed the bound.

// propRealms are the realms of a case, a parent before its children.
var propRealms = []string{
	"a", "a/b",
	"a/b/c1", "a/b/c2", "a/b/c3", "a/b/c4", "a/b/c5", "a/b/c6", "a/b/c7", "a/b/c8",
	"a/b/c1/d2", "a/b/c1/d2/d3", "a/b/c1/d2/d3/d4",
	"a/b/c2/e2", "a/b/c2/e2/e3",
}

// propServed names the daemon (0 for srv, 1 for srv2), the served name and the
// holder of each name that a call uses.
var propServed = map[string]struct {
	daemon         int
	served, holder string
}{
	"inbox": {0, "inbox", "a/b"},
	"admin": {1, "admin", "a/b"},
	"bot":   {0, "inbox", "a"},
	"adm":   {1, "admin", "a"},
}

var propDaemons = []string{"srv", "srv2"}

func propUnder(realm, above string) bool {
	return realm == above || strings.HasPrefix(realm, above+"/")
}

// propHolds says whether a task of realm holds name.
func propHolds(realm, name string) bool { return propUnder(realm, propServed[name].holder) }

// propCounted is the realm that the bound counts for a call from realm into a
// name that holder holds: the holder for its own task, and the realm directly
// below the holder on the path of the caller.
func propCounted(realm, holder string) string {
	if realm == holder {
		return holder
	}
	rest := strings.TrimPrefix(realm, holder+"/")
	first, _, _ := strings.Cut(rest, "/")
	return holder + "/" + first
}

// propOp is one operation of a case.
type propOp struct {
	verb  string // open, fill, release, cancel, stop, remove
	kind  string // of an open: stall, stream, answer, close
	realm string
	name  string
	n     int // the number of calls of a fill, the index of a daemon, or the pick of a call
}

func (o propOp) String() string {
	switch o.verb {
	case "open":
		return fmt.Sprintf("open %s from %s into %s", o.kind, o.realm, o.name)
	case "fill":
		return fmt.Sprintf("fill %d stalls from %s into %s", o.n, o.realm, o.name)
	case "release", "cancel":
		return fmt.Sprintf("%s the pending call at pick %d", o.verb, o.n)
	case "stop":
		return "stop the daemon " + propDaemons[o.n]
	}
	return o.verb + " " + o.realm
}

// propSequence draws the operations of a seed. A seed that is a multiple of
// ten first fills the bound of the realm a/b and of the realms a/b/c1
// to a/b/c8, and then one call over the bound of a/b/c1/d2/d3/d4, so that the
// bound of 256 is reached.
func propSequence(seed uint64) []propOp {
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	var ops []propOp
	if seed%10 == 0 {
		for _, r := range propRealms[1:10] {
			ops = append(ops, propOp{verb: "fill", realm: r, name: "inbox", n: maxServeCallsFrom})
		}
		ops = append(ops, propOp{verb: "fill", realm: "a/b/c1/d2/d3/d4", name: "bot", n: maxServeCallsFrom + 1})
	}
	pick := func(from []string) string { return from[rng.IntN(len(from))] }
	// A case calls from a few realms, so that it spawns few tasks and its
	// calls meet.
	callers := slices.Clone(propRealms)
	rng.Shuffle(len(callers), func(i, j int) { callers[i], callers[j] = callers[j], callers[i] })
	callers = callers[:6]
	for n := 10 + rng.IntN(31); len(ops) < n; {
		realm := pick(callers)
		var names []string
		for name := range propServed {
			if propHolds(realm, name) {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		name := pick(names)
		switch r := rng.IntN(100); {
		case r < 45:
			kinds := []string{"stall", "stall", "stall", "stream", "stream", "stream", "answer", "answer", "close"}
			ops = append(ops, propOp{verb: "open", kind: pick(kinds), realm: realm, name: name})
		case r < 55:
			ops = append(ops, propOp{verb: "fill", realm: realm, name: name, n: 1 + rng.IntN(maxServeCallsFrom+8)})
		case r < 75:
			ops = append(ops, propOp{verb: "release", n: rng.IntN(1 << 16)})
		case r < 90:
			ops = append(ops, propOp{verb: "cancel", n: rng.IntN(1 << 16)})
		case r < 95:
			ops = append(ops, propOp{verb: "stop", n: rng.IntN(2)})
		default:
			ops = append(ops, propOp{verb: "remove", realm: pick(propRealms[2:])})
		}
	}
	return ops
}

// propCall is one call of a case and what the client saw of it.
type propCall struct {
	id      int
	kind    string
	realm   string
	name    string
	arrived chan struct{} // the server got the call
	first   chan struct{} // the client read the first byte of a stream
	done    chan struct{} // the client ended
	gate    chan struct{} // the server answers
	cancel  context.CancelFunc
	status  int
	err     error
	once    sync.Once
}

func (c *propCall) release() { c.once.Do(func() { close(c.gate) }) }

// propServers holds the calls that the servers got.
type propServers struct {
	mu       sync.Mutex
	calls    map[int]*propCall
	arrivals [2]int
}

func (s *propServers) handler(daemon int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.Atoi(r.URL.Query().Get("id"))
		s.mu.Lock()
		c := s.calls[id]
		s.arrivals[daemon]++
		s.mu.Unlock()
		close(c.arrived)
		wait := func() bool {
			select {
			case <-c.gate:
				return true
			case <-r.Context().Done():
				return false
			}
		}
		switch c.kind {
		case "close":
			panic(http.ErrAbortHandler)
		case "stall":
			if !wait() {
				return
			}
		case "stream":
			io.WriteString(w, "x")
			w.(http.Flusher).Flush()
			if !wait() {
				return
			}
		}
		io.WriteString(w, `{}`)
	})
}

// propModel counts the open calls as the contract says.
type propModel struct {
	total map[string]int            // by served name
	from  map[string]map[string]int // by served name, by counted realm
}

func (m *propModel) add(served, counted string, d int) {
	m.total[served] += d
	if m.from[served] == nil {
		m.from[served] = map[string]int{}
	}
	if m.from[served][counted] += d; m.from[served][counted] == 0 {
		delete(m.from[served], counted)
	}
}

func propLine(served string, total int, from map[string]int) string {
	var parts []string
	for r, n := range from {
		parts = append(parts, fmt.Sprintf("%s=%d", r, n))
	}
	slices.Sort(parts)
	return fmt.Sprintf("%s: %d [%s]", served, total, strings.Join(parts, " "))
}

func (m *propModel) String() string {
	var lines []string
	for served, total := range m.total {
		if total != 0 {
			lines = append(lines, propLine(served, total, m.from[served]))
		}
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// propCase runs a sequence on a fixture.
type propCase struct {
	t       *testing.T
	f       *serveFixture
	name    map[string]string // the name of a realm by id
	client  map[string]*http.Client
	servers *propServers
	stand   [2]*serverStandIn
	daemons [2]string // the ids
	alive   map[string]bool
	stopped [2]bool
	pending []*propCall
	model   propModel
	next    int
}

// propNeeds returns the realms that the operations use, and their ancestors:
// a case makes only these.
func propNeeds(ops []propOp) []string {
	need := map[string]bool{"a": true, "a/b": true}
	for _, o := range ops {
		for r := o.realm; strings.Contains(r, "/"); r = r[:strings.LastIndex(r, "/")] {
			need[r] = true
		}
	}
	var out []string
	for _, r := range propRealms {
		if need[r] {
			out = append(out, r)
		}
	}
	return out
}

func newPropCase(t *testing.T, realms []string) *propCase {
	f := newServeFixture(t)
	// The span of each call goes to the stand-in of the telemetry, which
	// blocks the Linker's close when nothing reads.
	go func() {
		for range f.telemetry {
		}
	}()
	root := rootCaller(f.l)
	c := &propCase{t: t, f: f, name: map[string]string{}, client: map[string]*http.Client{}, alive: map[string]bool{},
		servers: &propServers{calls: map[int]*propCall{}},
		model:   propModel{total: map[string]int{}, from: map[string]map[string]int{}}}
	ids := map[string]string{"a": f.a, "a/b": f.b}
	for _, r := range realms[2:] {
		ids[r] = newNamed(t, root, `{"name":"`+r+`"}`)
	}
	second := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"srv2","realm":"a/b","image":"img","args":["run"]}`)["id"].(string)
	c.daemons = [2]string{f.daemon, second}
	lent := map[string]string{"inbox": "inbox", "admin": "admin", "bot": "bot", "adm": "adm"}
	set := map[string]map[string]any{
		f.daemon: {"serve": []string{"inbox"}},
		second:   {"serve": []string{"admin"}},
		f.a:      {"own": map[string]string{"bot": "b/inbox", "adm": "b/admin"}},
		f.b:      {"services": map[string]string{"bot": "bot", "adm": "adm"}},
	}
	for _, r := range realms[2:] {
		set[ids[r]] = map[string]any{"services": lent}
	}
	// A Linker that restarts keeps the task of a daemon that runs, and starts
	// one for a daemon whose task has not started. The restart waits for the
	// first, so that each daemon keeps the task whose directory the test binds in.
	for _, d := range c.daemons {
		f.daemonLive(t, d)
	}
	f.restart(t, set)
	f.seenCalls = 0
	root = rootCaller(f.l)
	for i, name := range []string{"inbox", "admin"} {
		c.stand[i] = f.bind(t, c.daemons[i], name, c.servers.handler(i))
	}
	for r, id := range ids {
		c.name[id] = r
		c.alive[r] = true
	}
	t.Cleanup(func() {
		c.servers.mu.Lock()
		defer c.servers.mu.Unlock()
		for _, p := range c.servers.calls {
			p.release()
			p.cancel()
		}
	})
	return c
}

// clientOf returns the client of the task of realm, which it spawns at the
// first call, so that a case spawns only the tasks that it uses.
func (c *propCase) clientOf(realm string) *http.Client {
	if cl := c.client[realm]; cl != nil {
		return cl
	}
	socket := socketOf(c.f.dir, spawnIn(c.t, rootCaller(c.f.l), `{"realm":"`+realm+`","image":"img"}`))
	c.client[realm] = &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
		DisableKeepAlives: true,
	}}
	return c.client[realm]
}

// outcome describes the end of a call. The goroutine of the call writes the
// status and the error before it closes done, so outcome reads them only when
// done is closed.
func (p *propCall) outcome() string {
	select {
	case <-p.done:
		return fmt.Sprintf("status %d, error %v", p.status, p.err)
	default:
		return "the call has not ended"
	}
}

// register makes a call that the servers know by its number.
func (c *propCase) register(realm, name, kind string) (*propCall, context.Context) {
	c.next++
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	p := &propCall{id: c.next, kind: kind, realm: realm, name: name, cancel: cancel,
		arrived: make(chan struct{}), first: make(chan struct{}), done: make(chan struct{}), gate: make(chan struct{})}
	c.servers.mu.Lock()
	c.servers.calls[p.id] = p
	c.servers.mu.Unlock()
	return p, ctx
}

// start sends a call from a task of realm, and returns it.
func (c *propCase) start(realm, name, kind string) *propCall {
	p, ctx := c.register(realm, name, kind)
	client := c.clientOf(realm)
	go func() {
		defer close(p.done)
		req, err := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://sealab/%s/Call?id=%d", name, p.id), strings.NewReader(`{}`))
		if err != nil {
			p.err = err
			return
		}
		resp, err := client.Do(req)
		if err != nil {
			p.err = err
			return
		}
		defer resp.Body.Close()
		p.status = resp.StatusCode
		if kind == "stream" && resp.StatusCode == http.StatusOK {
			var b [1]byte
			if _, err := io.ReadFull(resp.Body, b[:]); err == nil {
				close(p.first)
			}
		}
		io.Copy(io.Discard, resp.Body)
	}()
	return p
}

// admits says what the contract says of a call from realm into name now.
func (c *propCase) admits(realm, name string) (counted string, ok bool) {
	s := propServed[name]
	counted = propCounted(realm, s.holder)
	switch {
	case c.stopped[s.daemon]:
	case c.model.total[s.served] >= maxServeCalls:
	case c.model.from[s.served][counted] >= maxServeCallsFrom:
	default:
		ok = true
	}
	return counted, ok
}

func (c *propCase) fail(format string, args ...any) {
	c.t.Helper()
	c.t.Fatalf(format, args...)
}

// wait fails the case when the channel does not close in time.
func (c *propCase) wait(ch <-chan struct{}, what string) {
	c.t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		c.fail("%s did not happen", what)
	}
}

// open sends a call, waits until the Linker has taken it or refused it, and
// counts it in the model.
func (c *propCase) open(realm, name, kind string) {
	c.t.Helper()
	counted, ok := c.admits(realm, name)
	p := c.start(realm, name, kind)
	what := fmt.Sprintf("the %s call %d from %s into %s", kind, p.id, realm, name)
	switch {
	case !ok:
		c.wait(p.done, what+", which the model refuses, ending")
	case kind == "stall":
		c.wait(p.arrived, what+", which the model admits, reaching the server")
	case kind == "stream":
		c.wait(p.first, what+", which the model admits, streaming")
	default:
		c.wait(p.done, what+", which the model admits, ending")
	}
	reached := false
	select {
	case <-p.arrived:
		reached = true
	default:
	}
	if reached != ok {
		c.fail("%s reached the server: %v; the model says it is admitted: %v (%s)", what, reached, ok, p.outcome())
	}
	if !ok {
		if p.status != http.StatusServiceUnavailable {
			c.fail("%s is refused with %d, error %v, want 503", what, p.status, p.err)
		}
		return
	}
	if kind == "answer" && p.status != http.StatusOK {
		c.fail("%s answers %d, error %v", what, p.status, p.err)
	}
	if kind == "stall" || kind == "stream" {
		c.model.add(propServed[name].served, counted, 1)
		c.pending = append(c.pending, p)
	}
}

// end ends the pending call p in the model, after the client of p has ended.
func (c *propCase) end(p *propCall) {
	c.t.Helper()
	c.wait(p.done, fmt.Sprintf("the end of the call %d from %s", p.id, p.realm))
	c.model.add(propServed[p.name].served, propCounted(p.realm, propServed[p.name].holder), -1)
	c.pending = slices.DeleteFunc(c.pending, func(q *propCall) bool { return q == p })
}

// snapshot is the Linker's count of open calls, in the form of the model's.
func (c *propCase) snapshot() string {
	l := c.f.l
	l.serveCalls.mu.Lock()
	defer l.serveCalls.mu.Unlock()
	var lines []string
	for key, o := range l.serveCalls.open {
		from := map[string]int{}
		for id, n := range o.from {
			from[c.label(id)] += n
		}
		lines = append(lines, c.label(key.realm)+"/"+propLine(key.name, o.total, from))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

func (c *propCase) label(id string) string {
	if n, ok := c.name[id]; ok {
		return n
	}
	return id
}

func (m *propModel) lines() string {
	var out []string
	for _, l := range strings.Split(m.String(), "\n") {
		if l != "" {
			out = append(out, "a/b/"+l)
		}
	}
	return strings.Join(out, "\n")
}

// settle waits until the Linker's count equals the model's. The release of a
// call comes after the client sees the end of the call, so the count may be
// ahead of the model for a moment.
func (c *propCase) settle() {
	c.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got, want := c.snapshot(), c.model.lines()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			c.fail("the Linker counts\n%s\nthe model counts\n%s", got, want)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (c *propCase) pick(n int) *propCall {
	if len(c.pending) == 0 {
		return nil
	}
	return c.pending[n%len(c.pending)]
}

func (c *propCase) step(o propOp) {
	c.t.Helper()
	switch o.verb {
	case "open":
		if c.alive[o.realm] {
			c.open(o.realm, o.name, o.kind)
		}
	case "fill":
		for range o.n {
			if c.alive[o.realm] {
				c.open(o.realm, o.name, "stall")
			}
		}
	case "release":
		if p := c.pick(o.n); p != nil {
			p.release()
			c.wait(p.done, "the end of a released call")
			if p.status != http.StatusOK {
				c.fail("the released call %d from %s answers %d, error %v", p.id, p.realm, p.status, p.err)
			}
			c.end(p)
		}
	case "cancel":
		if p := c.pick(o.n); p != nil {
			p.cancel()
			c.end(p)
		}
	case "stop":
		callOK(c.t, rootCaller(c.f.l), taskSvc+"/StopDaemon", `{"daemon":"`+propDaemons[o.n]+`","realm":"a/b"}`)
		c.stopped[o.n] = true
	case "remove":
		if !c.alive[o.realm] {
			return
		}
		callOK(c.t, rootCaller(c.f.l), realmSvc+"/Remove", `{"realm":"`+o.realm+`"}`)
		for r := range c.alive {
			if propUnder(r, o.realm) {
				c.alive[r] = false
			}
		}
		for _, p := range slices.Clone(c.pending) {
			if propUnder(p.realm, o.realm) {
				c.end(p)
			}
		}
	}
}

// probe sends a call straight to the socket of each server, and returns when
// it has answered: each connection that the Linker made before is then
// accepted, and each connection that the server accepted has its call.
func (c *propCase) probe() {
	c.t.Helper()
	for i, name := range []string{"inbox", "admin"} {
		if c.stopped[i] {
			// The task's directory is gone, and the Linker dials no
			// more.
			continue
		}
		socket := filepath.Join(c.f.dir, lastTaskOf(c.f.fr, c.daemons[i]), serveName, name+".sock")
		client := &http.Client{Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
			DisableKeepAlives: true,
		}}
		p, ctx := c.register("a/b", name, "answer")
		req, _ := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://server/%s/Call?id=%d", name, p.id), nil)
		resp, err := client.Do(req)
		if err != nil {
			c.fail("the probe of %s: %v", name, err)
		}
		resp.Body.Close()
		c.servers.mu.Lock()
		arrivals := c.servers.arrivals[i]
		c.servers.mu.Unlock()
		if accepts := int(c.stand[i].accepts.Load()); accepts != arrivals {
			c.fail("the server of %s accepted %d connections and got %d calls: the Linker dialed a call that it did not pass", name, accepts, arrivals)
		}
	}
}

// propRun runs the sequence of seed, and fails at the first step that the Linker and the
// model count differently, with the prefix up to that step.
func propRun(t *testing.T, seed uint64) {
	ops := propSequence(seed)
	c := newPropCase(t, propNeeds(ops))
	step := -1
	defer func() {
		r := recover()
		if t.Failed() || r != nil {
			var lines []string
			step = min(step, len(ops)-1)
			for _, o := range ops[:step+1] {
				lines = append(lines, "\t"+o.String())
			}
			msg := fmt.Sprintf("seed %d, rerun with SEALAB_PROP_SEED=%d; the failing prefix, %d of %d operations:\n%s", seed, seed, step+1, len(ops), strings.Join(lines, "\n"))
			if r != nil {
				msg += fmt.Sprintf("\npanic: %v\n%s", r, debug.Stack())
			}
			t.Error(msg)
		}
	}()
	for i, o := range ops {
		step = i
		c.step(o)
		c.settle()
	}
	step = len(ops)
	for _, p := range slices.Clone(c.pending) {
		p.release()
		c.end(p)
	}
	c.settle()
	if got := c.snapshot(); got != "" {
		c.fail("calls are open at the end:\n%s", got)
	}
	c.probe()
}

func TestTheCountOfOpenCallsIntoServersAgreesWithTheModel(t *testing.T) {
	if seed := treeSetting("SEALAB_PROP_SEED", 0); seed != 0 {
		propRun(t, seed)
		return
	}
	n := treeSetting("SEALAB_PROP_CASES", 50)
	from := treeSetting("SEALAB_PROP_FROM", 1)
	// Each case has a Linker and a directory of its own.
	t.Run("cases", func(t *testing.T) {
		for i := range n {
			seed := from + i
			t.Run(fmt.Sprint("seed", seed), func(t *testing.T) {
				t.Parallel()
				propRun(t, seed)
			})
		}
	})
}
