package linker

import (
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// A property test of the names that a realm holds. A case is a sequence of
// 10 to 40 operations from a seed: New and Remove of realms, a maker's Bind
// with and without exact, an inward Bind, NewDaemon with serve, StopDaemon,
// StartDaemon, RemoveDaemon, and a restart of the Linker. After each operation
// the Linker must agree with the model of propnames_model_test.go on the code
// of the answer, on what each realm holds, on its record, and on where a call
// of each name goes and which caller its server receives; after a restart, on
// each held set, and no realm is held.
// A failure prints the seed and the operations that ran. SEALAB_PROP_CASES
// gives the number of cases, 50 by default, and SEALAB_PROP_SEED runs the one
// case of that seed.

var (
	nmRealmNames  = []string{"a", "b", "c"}
	nmServeNames  = []string{"s1", "s2", "s3"}
	nmDaemonNames = []string{"d1", "d2"}
	// nmKeys are the names that a maker binds. Each name of the system is bound
	// under itself alone.
	nmKeys = []string{"s1", "s2", "s3", serviceA, "test.B", RealmService, RealmService}
)

// nmOp is one operation of a case.
type nmOp struct {
	kind   string // new, remove, bind, exact, own, mkdaemon, stop, start, rmdaemon, restart, sweep
	realm  string // the path of the realm
	name   string // the daemon, or the inward name
	target string // REALM/.../NAME of an inward name
	bind   map[string]string
	serve  []string
	fail   bool // the Runner refuses to make the daemon
	window bool // an operation runs while the Linker works without its lock
	quiet  bool // no check follows: it is the first part of a longer step
}

func (o *nmOp) String() string {
	s := o.kind + " " + o.realm
	if o.name != "" {
		s += " " + o.name
	}
	if o.target != "" {
		s += " =" + o.target
	}
	if o.bind != nil {
		s += " bind " + jsonOf(o.bind)
	}
	if o.serve != nil {
		s += " serve " + jsonOf(o.serve)
	}
	if o.fail {
		s += " (Make fails)"
	}
	if o.window {
		s += " (with an operation in the window)"
	}
	return s
}

type nmDriver struct {
	t     *testing.T
	f     *serveFixture
	m     *nm
	rng   *rand.Rand
	seed  uint64
	steps []string
	// hs runs a function inside a log line of the Linker.
	hs   *hooks
	last string // the message of the last answer that d.code read
}

func (d *nmDriver) failf(format string, args ...any) {
	d.t.Helper()
	d.t.Fatalf("seed %d: %s\nsequence:\n  %s", d.seed, fmt.Sprintf(format, args...), strings.Join(d.steps, "\n  "))
}

func (d *nmDriver) root() caller { return rootCaller(d.f.l) }

func (d *nmDriver) code(a answer) string {
	d.last = messageOf(a)
	return nmCode(a)
}

func nmCode(a answer) string {
	if a.status == http.StatusOK {
		return "ok"
	}
	var e service.Error
	json.Unmarshal(a.body, &e)
	return e.Code
}

func (d *nmDriver) pick(list []string) string { return list[d.rng.IntN(len(list))] }

func (d *nmDriver) paths() []string { return slices.Sorted(maps.Keys(d.m.realms)) }

// pairs draws names to bind from the source at parent: mostly names that it
// holds, and now and then one that it may not.
func (d *nmDriver) pairs(parent string) map[string]string {
	src := d.m.sources(parent)
	var plain []string
	for _, s := range src {
		if s != RealmService {
			plain = append(plain, s)
		}
	}
	// A name that the source serves or took inward is the one to lend.
	var lent []string
	if p := d.m.realms[parent]; p != nil {
		lent = nmHeldWith(nil, p.own, p.served(false))
	}
	bind := map[string]string{}
	for range d.rng.IntN(4) {
		key := d.pick(nmKeys)
		switch {
		case key == RealmService:
			bind[key] = key
		case len(lent) > 0 && d.rng.IntN(2) == 0:
			bind[key] = d.pick(lent)
		case len(plain) == 0 || d.rng.IntN(12) == 0:
			bind[key] = d.pick([]string{serviceA, "test.B", "s1", "s2"})
		default:
			bind[key] = d.pick(plain)
		}
	}
	return bind
}

// realm returns a path of a live realm, and now and then one that is not.
func (d *nmDriver) realm() string {
	if ps := d.paths(); len(ps) > 0 && d.rng.IntN(25) != 0 {
		return d.pick(ps)
	}
	return d.pick(nmRealmNames)
}

func (d *nmDriver) daemonOf(r *nmRealm) *nmDaemon {
	if r == nil || len(r.daemons) == 0 {
		return nil
	}
	return r.daemons[d.rng.IntN(len(r.daemons))]
}

// next draws the operations of the next step: one, or the few that make an
// exact Bind able to change a realm.
func (d *nmDriver) next() []*nmOp {
	n := d.rng.IntN(100)
	if len(d.m.realms) < 2 && n >= 14 && d.rng.IntN(3) > 0 {
		n = 0
	}
	switch {
	case n < 10:
		path := d.pick(nmRealmNames)
		if ps := d.paths(); d.rng.IntN(4) > 0 && len(ps) > 0 {
			if p := d.pick(ps); strings.Count(p, "/") < 3 {
				path = p + "/" + path
			}
		}
		bind := d.pairs(nmParent(path))
		// A realm that holds the system's service can bind inward.
		if d.rng.IntN(4) > 0 {
			bind[RealmService] = RealmService
		}
		return []*nmOp{{kind: "new", realm: path, bind: bind}}
	case n < 13:
		return []*nmOp{{kind: "remove", realm: d.realm()}}
	case n < 27:
		path := d.realm()
		return []*nmOp{{kind: "bind", realm: path, bind: d.upward(path, d.pairs(nmParent(path)))}}
	case n < 35:
		path := d.realm()
		bind := d.upward(path, d.pairs(nmParent(path)))
		if d.rng.IntN(3) == 0 {
			bind = nil
		}
		ops := []*nmOp{{kind: "exact", realm: path, bind: bind}}
		if r := d.m.realms[path]; r != nil && d.rng.IntN(4) > 0 {
			ops = []*nmOp{{kind: "sweep", realm: path, quiet: true}}
			for _, c := range d.m.subtree(r) {
				for _, dm := range c.daemons {
					ops = append(ops, &nmOp{kind: "stop", realm: c.path, name: dm.name, quiet: true})
				}
			}
			ops = append(ops, &nmOp{kind: "exact", realm: path, bind: bind})
		}
		return ops
	case n < 48:
		return []*nmOp{d.ownOp()}
	case n < 64:
		var serve []string
		for range d.rng.IntN(3) {
			serve = append(serve, d.pick(nmServeNames))
		}
		name := d.pick(nmDaemonNames)
		if r := d.m.realms[d.realm()]; r != nil {
			// A name that the realm has already is rare.
			for _, dm := range r.daemons {
				if dm.name == name && d.rng.IntN(5) > 0 {
					name = nmDaemonNames[(slices.Index(nmDaemonNames, name)+1)%len(nmDaemonNames)]
				}
			}
			return []*nmOp{{kind: "mkdaemon", realm: r.path, name: name, serve: serve, fail: d.rng.IntN(5) == 0, window: d.rng.IntN(2) == 0}}
		}
		return []*nmOp{{kind: "mkdaemon", realm: d.realm(), name: name, serve: serve}}
	case n < 70:
		return d.daemonOp("stop")
	case n < 76:
		return d.daemonOp("start")
	case n < 90:
		return d.daemonOp("rmdaemon")
	case n < 91:
		return []*nmOp{{kind: "restart"}}
	default:
		path := d.realm()
		return []*nmOp{{kind: "bind", realm: path, bind: d.pairs(nmParent(path))}}
	}
}

// under returns the path of each realm below the realm at path, and the path
// from that realm to it.
func (d *nmDriver) under(path string) (realms []*nmRealm, rel []string) {
	for _, p := range d.paths() {
		if r, ok := strings.CutPrefix(p, path+"/"); ok {
			realms, rel = append(realms, d.m.realms[p]), append(rel, r)
		}
	}
	return realms, rel
}

// upward adds to bind, now and then, a name that a realm below the realm at
// path holds, by the path that makes it an inward name of that realm.
func (d *nmDriver) upward(path string, bind map[string]string) map[string]string {
	r := d.m.realms[path]
	if r == nil || d.rng.IntN(2) == 0 {
		return bind
	}
	var held []string
	realms, rel := d.under(path)
	for i, c := range realms {
		for _, n := range c.held() {
			if target := rel[i] + "/" + n; n != RealmService && (d.m.takes(r, target) || d.rng.IntN(8) == 0) {
				held = append(held, target)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.own)) {
		// An exact Bind may give an inward name as the realm holds it.
		if target := r.own[name]; target != "" && d.rng.IntN(3) == 0 {
			bind[name] = target
		}
	}
	if len(held) > 0 {
		bind[d.pick(nmServeNames)] = d.pick(held)
	}
	return bind
}

// randomTarget draws a path of one to three realms, which may lead nowhere.
func (d *nmDriver) randomTarget() string {
	target := d.pick(nmServeNames)
	for range d.rng.IntN(3) + 1 {
		target = d.pick(nmRealmNames) + "/" + target
	}
	return target
}

// ownOp draws an inward Bind. Most are about a name of a realm below, at any
// depth: one that a daemon of that realm serves or that it holds inward, which the
// realm takes, or one that it holds from above, which it does not. A path of two
// or more realms that the realm takes is drawn first.
func (d *nmDriver) ownOp() *nmOp {
	var valid, inward, chain, deep []*nmOp
	for _, p := range d.paths() {
		r := d.m.realms[p]
		var name string
		for _, n := range append([]string{serviceA}, nmServeNames...) {
			if !slices.Contains(r.held(), n) {
				name = n
			}
		}
		if name == "" {
			name = d.pick(nmServeNames)
		}
		realms, rel := d.under(p)
		for i, c := range realms {
			for _, n := range c.held() {
				// A target at a path of the system is refused: see
				// belowserver_test.go.
				if n == RealmService {
					continue
				}
				op := &nmOp{kind: "own", realm: p, name: name, target: rel[i] + "/" + n}
				if strings.Contains(rel[i], "/") && d.m.takes(r, op.target) {
					deep = append(deep, op)
				}
				switch _, in := c.own[n]; {
				case c.servedBy(n, false) != nil && !in:
					valid = append(valid, op)
				case in && c.servedBy(n, false) == nil:
					chain = append(chain, op)
				default:
					inward = append(inward, op)
				}
			}
		}
	}
	switch n := d.rng.IntN(10); {
	case n < 4 && len(deep) > 0:
		return deep[d.rng.IntN(len(deep))]
	case n < 3 && len(chain) > 0:
		return chain[d.rng.IntN(len(chain))]
	case n < 6 && len(valid) > 0:
		return valid[d.rng.IntN(len(valid))]
	case n < 8 && len(inward) > 0:
		return inward[d.rng.IntN(len(inward))]
	}
	return &nmOp{kind: "own", realm: d.realm(), name: d.pick(nmServeNames), target: d.randomTarget()}
}

// scaffold draws the first operations of a case: a tower of realms that hold
// the system's service, and daemons in the two realms below that serve names,
// so that the operations that follow have something to take, lend and keep.
func (d *nmDriver) scaffold() []*nmOp {
	var ops []*nmOp
	path := ""
	var paths, serves []string
	for depth := 0; depth < 3; depth++ {
		if path != "" {
			path += "/"
		}
		path += d.pick(nmRealmNames)
		// The realm above is not made yet, so a realm below the top one takes no
		// name of it but the system's.
		bind := map[string]string{}
		if depth == 0 {
			bind = d.pairs("")
		}
		if d.rng.IntN(10) > 0 {
			bind[RealmService] = RealmService
		}
		ops = append(ops, &nmOp{kind: "new", realm: path, bind: bind})
		if depth > 0 && d.rng.IntN(5) > 0 {
			serve := []string{d.pick(nmServeNames)}
			if d.rng.IntN(2) == 0 {
				serve = append(serve, d.pick(nmServeNames))
			}
			if serve[0] == serve[len(serve)-1] {
				serve = serve[:1]
			}
			ops = append(ops, &nmOp{kind: "mkdaemon", realm: path, name: d.pick(nmDaemonNames), serve: serve, window: d.rng.IntN(2) == 0})
			if depth == 2 {
				serves = serve
			}
		}
		paths = append(paths, path)
	}
	// The realm in the middle takes a name of the realm below it, and the one
	// above takes the name that the middle one took, a chain, or the name of the
	// realm below, by its path.
	if len(serves) > 0 && d.rng.IntN(4) > 0 {
		ops = append(ops, &nmOp{kind: "own", realm: paths[1], name: "s3", target: nmPart(paths[2]) + "/" + serves[0]})
		// The name is one that the maker of the top realm did not bind.
		name := "s2"
		for _, n := range nmServeNames {
			if _, bound := ops[0].bind[n]; !bound {
				name = n
			}
		}
		switch d.rng.IntN(4) {
		case 0:
			ops = append(ops, &nmOp{kind: "own", realm: paths[0], name: name, target: nmPart(paths[1]) + "/s3"})
		case 1, 2:
			ops = append(ops, &nmOp{kind: "own", realm: paths[0], name: name, target: nmPart(paths[1]) + "/" + nmPart(paths[2]) + "/" + serves[0]})
		}
	}
	return ops
}

func (d *nmDriver) daemonOp(kind string) []*nmOp {
	path := d.realm()
	op := &nmOp{kind: kind, realm: path, name: d.pick(nmDaemonNames), window: d.rng.IntN(4) > 0}
	if dm := d.daemonOf(d.m.realms[path]); dm != nil && d.rng.IntN(8) > 0 {
		op.name = dm.name
	}
	// A daemon that serves a name is the one whose removal keeps or drops it.
	if kind == "rmdaemon" && d.rng.IntN(4) > 0 {
		var servers []*nmOp
		for _, p := range d.paths() {
			for _, dm := range d.m.realms[p].daemons {
				if len(dm.serve) > 0 {
					servers = append(servers, &nmOp{kind: kind, realm: p, name: dm.name, window: op.window})
				}
			}
		}
		if len(servers) > 0 {
			op = servers[d.rng.IntN(len(servers))]
		}
	}
	return []*nmOp{op}
}

// nested draws an operation for a window: one that a maker's or a task's call
// may make while the Linker works on a daemon.
func (d *nmDriver) nested() *nmOp {
	switch d.rng.IntN(4) {
	case 0:
		path := d.pick(d.paths())
		return &nmOp{kind: "bind", realm: path, bind: d.pairs(nmParent(path)), quiet: true}
	case 1:
		path := d.pick(d.paths())
		return &nmOp{kind: "bind", realm: path, bind: map[string]string{d.pick(nmServeNames): d.pick(nmHost[:2])}, quiet: true}
	case 2:
		path := d.pick(d.paths())
		return &nmOp{kind: "own", realm: path, name: d.pick(nmServeNames), target: d.randomTarget(), quiet: true}
	default:
		path := d.pick(nmRealmNames)
		if ps := d.paths(); len(ps) > 0 {
			if p := d.pick(ps); strings.Count(p, "/") < 3 {
				path = p + "/" + path
			}
		}
		return &nmOp{kind: "new", realm: path, bind: d.pairs(nmParent(path)), quiet: true}
	}
}

// run applies the operation to the Linker, and to the model when the model
// says it takes. It fails the test when the answers differ.
func (d *nmDriver) run(op *nmOp) {
	d.t.Helper()
	d.steps = append(d.steps, op.String())
	// A start that the model counts comes before the operation: a stop that
	// races with a first start is no order that the contract gives.
	d.settle()
	root, m := d.root(), d.m
	if op.bind == nil {
		op.bind = map[string]string{}
	}
	if op.serve == nil && op.kind == "mkdaemon" {
		op.serve = []string{}
	}
	r := m.realms[op.realm]
	var want, got string
	switch op.kind {
	case "new":
		code, commit := m.planNew(op.realm, op.bind)
		want = code
		body := jsonOf(map[string]any{"name": op.realm, "bind": asPaths(op.bind), "images": map[string]string{"img": "img"}})
		a := mustCall(d.t, root, "POST", realmSvc+"/New", body)
		got = d.code(a)
		if got == "ok" && want == "ok" {
			var out struct{ ID string }
			json.Unmarshal(a.body, &out)
			commit(out.ID)
		}
	case "remove":
		want = "ok"
		if r == nil {
			want = "not_found"
		}
		got = d.code(mustCall(d.t, root, "POST", realmSvc+"/Remove", `{"realm":"`+op.realm+`"}`))
		if want == "ok" && got == "ok" {
			m.removeRealm(r)
		}
	case "bind", "exact":
		code, commit := m.planBind(r, op.bind, op.kind == "exact")
		want = code
		body := map[string]any{"realm": op.realm, "bind": asPaths(op.bind), "exact": op.kind == "exact"}
		if op.kind == "exact" {
			body["images"] = map[string]string{"img": "img"}
		}
		got = d.code(mustCall(d.t, root, "POST", realmSvc+"/Bind", jsonOf(body)))
		if want == "ok" && got == "ok" {
			commit()
		}
	case "own":
		if r == nil {
			d.steps = d.steps[:len(d.steps)-1]
			return
		}
		code, commit := m.planOwn(r, op.name, op.target)
		want = code
		got = d.code(mustCall(d.t, d.taskOf(r), "POST", realmSvc+"/Bind", jsonOf(map[string]any{"bind": asPaths(map[string]string{op.name: op.target})})))
		if want == "ok" && got == "ok" {
			commit()
		}
	case "mkdaemon":
		want, got = d.makeDaemon(op, r)
	case "stop", "start", "rmdaemon":
		want, got = d.daemonCall(op, r)
	case "restart":
		want, got = "ok", "ok"
		d.restart()
	case "sweep":
		want, got = "ok", "ok"
		if r != nil {
			d.sweep(r)
		}
	}
	if want != got {
		d.failf("%s: the answer is %s %s, the model says %s", op, got, d.last, want)
	}
}

// taskOf returns a caller that is a task of r, which it starts when the realm
// has none.
func (d *nmDriver) taskOf(r *nmRealm) caller {
	if r.task == "" {
		r.task = spawnIn(d.t, d.root(), `{"realm":"`+r.path+`","image":"img"}`)
	}
	return socketCaller(socketOf(d.f.dir, r.task))
}

// sweep ends the tasks that the test runs in r and below it.
func (d *nmDriver) sweep(r *nmRealm) {
	for _, c := range d.m.subtree(r) {
		if c.task != "" {
			callOK(d.t, d.root(), taskSvc+"/Stop", `{"task":"`+c.task+`"}`)
			callOK(d.t, d.root(), taskSvc+"/Remove", `{"task":"`+c.task+`"}`)
			c.task = ""
		}
	}
}

func (d *nmDriver) restart() {
	d.hs = d.f.restartHooked(d.t, nil, nil)
	// A task that runs goes on: the new Linker serves it, and starts no other.
	if log := d.f.log.String(); strings.Contains(log, `"msg":"held`) {
		d.failf("after a restart the Linker holds a realm: %s", log)
	}
}

func (d *nmDriver) makeDaemon(op *nmOp, r *nmRealm) (want, got string) {
	m, fr := d.m, d.f.fr
	want = m.planDaemon(r, op.name, op.serve)
	var dm *nmDaemon
	if want == "ok" {
		dm = &nmDaemon{name: op.name, realm: r.path, serve: slices.Clone(op.serve), starting: true}
		r.daemons = append(r.daemons, dm)
		if op.fail {
			want = "invalid_argument"
		}
	}
	// The hook runs in the Runner's Make, with no lock of the Linker held:
	// the daemon is starting, and the Linker is open to other calls.
	fr.mu.Lock()
	fr.onMake = func(in runner.MakeInput) {
		if in.Label == nil || *in.Label != op.name {
			return
		}
		fr.mu.Lock()
		fr.onMake = nil
		fr.mu.Unlock()
		if op.window {
			d.window()
		}
		if op.fail {
			fr.mu.Lock()
			fr.makeErr = service.Errorf(service.InvalidArgument, "the fake refuses to make the daemon")
			fr.mu.Unlock()
		}
	}
	fr.mu.Unlock()
	body := jsonOf(map[string]any{"name": op.name, "realm": op.realm, "image": "img", "args": []string{"run"}, "serve": op.serve})
	a := mustCall(d.t, d.root(), "POST", taskSvc+"/NewDaemon", body)
	fr.mu.Lock()
	fr.onMake, fr.makeErr = nil, nil
	fr.mu.Unlock()
	got = d.code(a)
	if dm != nil {
		if got == "ok" {
			var out struct{ ID string }
			json.Unmarshal(a.body, &out)
			dm.id, dm.starting, dm.starts = out.ID, false, 1
		} else {
			r.daemons = slices.DeleteFunc(r.daemons, func(x *nmDaemon) bool { return x == dm })
		}
	}
	return want, got
}

// window runs one nested operation, and checks what the Linker holds in it.
func (d *nmDriver) window() {
	if len(d.m.realms) == 0 {
		return
	}
	d.steps = append(d.steps, "  in the window:")
	d.run(d.nested())
	d.checkHeld()
}

func (d *nmDriver) daemonCall(op *nmOp, r *nmRealm) (want, got string) {
	var dm *nmDaemon
	if r != nil {
		for _, x := range r.daemons {
			if x.name == op.name {
				dm = x
			}
		}
	}
	want = "ok"
	if dm == nil {
		want = "not_found"
	}
	endpoint := map[string]string{"stop": "/StopDaemon", "start": "/StartDaemon", "rmdaemon": "/RemoveDaemon"}[op.kind]
	if op.kind == "rmdaemon" && dm != nil {
		d.settle()
		d.m.removeDaemon(r, dm)
		// The Linker has let go of its lock while it closes the daemon, and
		// while it ends the daemon's task: the operation runs in one of them.
		fr := d.f.fr
		fired := false
		fire := func() {
			if !fired {
				fired = true
				if op.window {
					d.window()
				}
			}
		}
		d.hs.at("daemon removed", dm.id, fire)
		fr.mu.Lock()
		fr.beforeStop = func(string) { fire() }
		fr.mu.Unlock()
		defer func() {
			fr.mu.Lock()
			fr.beforeStop = nil
			fr.mu.Unlock()
			fire()
		}()
		// A task of the daemon that runs goes on until the Linker has ended it.
		if !dm.stopped {
			r.leaving++
			defer func() { r.leaving-- }()
		}
	}
	got = d.code(mustCall(d.t, d.root(), "POST", taskSvc+endpoint, jsonOf(map[string]string{"daemon": op.name, "realm": op.realm})))
	if want == "ok" && got == "ok" {
		switch op.kind {
		case "stop":
			dm.stopped, dm.bound = true, nil
		case "start":
			if dm.stopped {
				dm.stopped, dm.bound = false, nil
				dm.starts++
			}
		}
	}
	return want, got
}

func (d *nmDriver) startsOf(id string) int {
	n := 0
	for _, c := range d.f.fr.callLog() {
		if w := strings.Fields(c); len(w) == 3 && w[0] == "Start" && strings.HasSuffix(w[1], id) {
			n++
		}
	}
	return n
}

// settle waits until each daemon that is not stopped has had the start that
// the model counts, and binds a server on each name that the daemon serves.
func (d *nmDriver) settle() {
	d.t.Helper()
	for _, r := range d.m.realms {
		for _, dm := range r.daemons {
			if dm.starting || dm.stopped {
				continue
			}
			for i := 0; d.startsOf(dm.id) < dm.starts; i++ {
				if i > 2500 {
					d.failf("the daemon %s of %s has had %d starts, the model says %d", dm.name, r.path, d.startsOf(dm.id), dm.starts)
				}
				time.Sleep(2 * time.Millisecond)
			}
			if len(dm.serve) > 0 && dm.bound == nil {
				dm.bound = map[string]bool{}
				for _, n := range dm.serve {
					d.f.bind(d.t, dm.id, n, saysCaller)
					dm.bound[n] = true
				}
			}
		}
	}
}

// heldNames returns the names that the tasks of r hold, from the Linker's
// held set: the answer of Show reads the same set, and costs the fetch of each
// description.
func (d *nmDriver) heldNames(r *nmRealm) []string {
	l := d.f.l
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.realms[r.id]
	if c == nil {
		d.failf("the Linker has no realm %s", r.path)
	}
	return slices.Sorted(slices.Values(heldOf(c).names))
}

// checkShow compares what Show of each realm lists with the model.
func (d *nmDriver) checkShow() {
	d.t.Helper()
	for _, path := range d.paths() {
		a := mustCall(d.t, d.root(), "POST", realmSvc+"/Show", `{"realm":"`+path+`"}`)
		if a.status != http.StatusOK {
			d.failf("Show of %s answers %d %s", path, a.status, a.body)
		}
		var show map[string]any
		json.Unmarshal(a.body, &show)
		bareShow(d.t, show)
		if got, want := nmNames(show), shownList(d.m.realms[path].held()); !slices.Equal(got, want) {
			d.failf("Show of %s lists %v, the model says %v", path, got, want)
		}
	}
}

// checkHeld compares what each realm holds, and its record, with the model.
func (d *nmDriver) checkHeld() {
	d.t.Helper()
	for _, path := range d.paths() {
		r := d.m.realms[path]
		got, want := d.heldNames(r), shownSorted(slices.Values(r.held()))
		if !slices.Equal(got, want) {
			d.failf("%s holds %v, the model says %v", path, got, want)
		}
		if len(got) > maxNames {
			d.failf("%s holds %d names, more than %d", path, len(got), maxNames)
		}
		rec := readRecordMap(d.t, d.f.l, r.id)
		for _, c := range []struct {
			key  string
			want map[string]string
		}{{"services", r.services}, {"own", r.own}} {
			g, _ := rec[c.key].(map[string]any)
			w := map[string]any{}
			for k, v := range c.want {
				w[shownIn(k)] = shownIn(v)
			}
			if len(g) != len(w) || len(w) > 0 && fmt.Sprint(g) != fmt.Sprint(w) {
				d.failf("the record of %s holds %s %v, the model says %v", path, c.key, g, w)
			}
		}
		for _, dm := range r.daemons {
			if dm.starting {
				continue
			}
			rec := readRecordMap(d.t, d.f.l, dm.id)
			serve, _ := rec["serve"].([]any)
			stopped, _ := rec["stopped"].(bool)
			if fmt.Sprint(serve) != fmt.Sprint(anySlice(dm.serve)) || stopped != dm.stopped {
				d.failf("the record of the daemon %s in %s holds serve %v stopped %v, the model says %v %v", dm.name, path, serve, stopped, dm.serve, dm.stopped)
			}
		}
	}
}

// nmNames returns the names of the services of a Show, none for a realm that
// holds none.
func nmNames(show map[string]any) []string {
	if show["services"] == nil {
		return nil
	}
	return nameList(show)
}

func anySlice(s []string) []any {
	var out []any
	for _, x := range s {
		out = append(out, x)
	}
	return out
}

// saysCaller answers each call with the realm path that the server received.
var saysCaller = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	fmt.Fprint(w, strings.Join(r.Header.Values(service.ScopeHeader), " and "))
})

// checkCalls calls each name that the model says a realm holds, and that a
// host does not serve, from a task of the realm. A server receives the path of
// that task as the model says it.
func (d *nmDriver) checkCalls() {
	d.t.Helper()
	for _, path := range d.paths() {
		r := d.m.realms[path]
		var names []string
		for _, name := range r.held() {
			if d.m.resolve(r, name).class != "host" {
				names = append(names, name)
			}
		}
		if len(names) == 0 {
			continue
		}
		c := d.taskOf(r)
		for _, name := range names {
			end := d.m.resolve(r, name)
			want := map[string]int{"unavailable": http.StatusServiceUnavailable, "server": http.StatusOK}[end.class]
			if end.class == "server" && !end.daemon.bound[end.name] {
				want = http.StatusServiceUnavailable
			}
			a := mustCall(d.t, c, "POST", "/"+name+"/Call", `{}`)
			if a.status != want {
				d.failf("a call of %s from a task of %s answers %d %s, the model says %s (%d)", name, path, a.status, a.body, end.class, want)
			}
			if want != http.StatusOK {
				continue
			}
			if from := d.m.callerPath(r, end.daemon.realm); string(a.body) != from {
				d.failf("the server of %s in %s receives the caller %s for a task of %s, the model says %s", name, end.daemon.realm, a.body, path, from)
			}
		}
	}
}

// check compares the Linker with the model. It checks the names that each
// realm holds, and the calls of each realm to them. It calls one name that no
// realm holds, in one realm, as well.
func (d *nmDriver) check() {
	d.t.Helper()
	d.settle()
	d.checkHeld()
	d.checkCalls()
	if ps := d.paths(); len(ps) > 0 {
		r := d.m.realms[d.pick(ps)]
		name := d.pick([]string{"s1", "s2", "s3", "other"})
		if !slices.Contains(r.held(), name) && r.task != "" {
			if a := mustCall(d.t, d.taskOf(r), "POST", "/"+name+"/Call", `{}`); a.status != http.StatusNotFound {
				d.failf("a call of %s from a task of %s answers %d %s, which the realm does not hold", name, r.path, a.status, a.body)
			}
		}
	}
}

// held returns the names that each realm holds, to compare before and after a
// restart.
func (d *nmDriver) held() map[string][]string {
	out := map[string][]string{}
	for _, path := range d.paths() {
		out[path] = d.heldNames(d.m.realms[path])
	}
	return out
}

func propCases(t *testing.T) (seeds []uint64) {
	if s := os.Getenv("SEALAB_PROP_SEED"); s != "" {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return []uint64{n}
	}
	cases := 50
	if s := os.Getenv("SEALAB_PROP_CASES"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			t.Fatal(err)
		}
		cases = n
	}
	for i := range cases {
		seeds = append(seeds, uint64(i)+1)
	}
	return seeds
}

// The Linker holds the names that the model holds, in each realm, in its
// record and at each call, after each operation and after each restart.
// The cases share one Linker, which a case leaves with no realm: a Linker
// costs more to make than a case costs to run.
func TestTheLinkerAgreesWithTheModelOfNames(t *testing.T) {
	// The Linker's spans go to a channel that nothing else reads here: the
	// Linker's close waits for it.
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	f := newServeFixture(t)
	go func() {
		for {
			select {
			case <-f.telemetry:
			case <-stop:
				return
			}
		}
	}()
	callOK(t, rootCaller(f.l), realmSvc+"/Remove", `{"realm":"a"}`)
	hs := f.restartHooked(t, nil, nil)
	for _, seed := range propCases(t) {
		d := &nmDriver{t: t, f: f, hs: hs, m: newNM(), rng: rand.New(rand.NewPCG(seed, 0x6e616d6573)), seed: seed}
		// Most cases are short, and some run the 40 operations.
		ops := 10 + d.rng.IntN(d.rng.IntN(31)+1)
		pending := d.scaffold()
		for i := 0; i < ops; i++ {
			steps := d.next
			if len(pending) > 0 {
				steps = func() []*nmOp { op := pending[0]; pending = pending[1:]; return []*nmOp{op} }
			}
			for _, op := range steps() {
				var before map[string][]string
				if op.kind == "restart" {
					before = d.held()
				}
				d.run(op)
				if op.kind == "restart" {
					if after := d.held(); !maps.EqualFunc(before, after, slices.Equal[[]string]) {
						d.failf("a restart changes what the realms hold: %v, then %v", before, after)
					}
					d.checkShow()
				}
				if !op.quiet {
					d.check()
				}
			}
		}
		if seed%5 == 0 {
			d.checkShow()
		}
		for _, path := range d.paths() {
			if nmParent(path) == "" {
				callOK(t, d.root(), realmSvc+"/Remove", `{"realm":"`+path+`"}`)
			}
		}
	}
}
