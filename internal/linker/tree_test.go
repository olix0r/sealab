package linker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"sealab/internal/runner"
	"sealab/internal/service"
)

// The property test of the realm tree. A seed draws a sequence of calls of the
// host: New, Bind (with exact, volumes, env, workdir and limits), Spawn, End,
// Remove, the volumes that a realm owns, the daemons, and a restart of the
// Linker between any two steps. The Linker and the model of tree_model_test.go
// take the sequence, and after each step the test compares:
//
//   - the code of the call;
//   - List and Show of each realm, with the daemons, the owned volumes, the
//     environment, the working directory and the limits of the realm;
//   - what each realm holds, which Show gives and the model computes by a walk
//     down the records from the host: services, images and volumes, with the
//     mode that attenuates;
//   - the limits that the Runner got in Make and Limit;
//   - the volumes, the environment and the working directory of each task
//     that the Runner started.
//
// A pool of two or three names for each kind makes the calls meet. See
// docs/reference/building.md, "Build and test", for the
// seeds.

type pkind int

const (
	pNew pkind = iota + 1
	pBind
	pSpawn
	pEnd
	pRemoveRealm
	pNewVolume
	pRemoveVolume
	pNewDaemon
	pStopDaemon
	pStartDaemon
	pRemoveDaemon
	pRestart
)

var pkindNames = map[pkind]string{
	pNew: "pNew", pBind: "pBind", pSpawn: "pSpawn", pEnd: "pEnd", pRemoveRealm: "pRemoveRealm",
	pNewVolume: "pNewVolume", pRemoveVolume: "pRemoveVolume", pNewDaemon: "pNewDaemon",
	pStopDaemon: "pStopDaemon", pStartDaemon: "pStartDaemon", pRemoveDaemon: "pRemoveDaemon", pRestart: "pRestart",
}

// A pop is one call of the host. A realm is named by its path from the host,
// such as a/b.
type pop struct {
	Kind    pkind
	Path    string            // the realm that the call names; New: the realm to make
	Name    string            // a volume or a daemon
	Word    string            // Spawn and NewDaemon: the image
	Task    int               // End: the nth task that a Spawn made
	Bind    map[string]string // New, Bind: the names
	Images  map[string]string // New, Bind: each word with the word of the source that it leads to
	Volumes []string
	Env     map[string]string
	Workdir string
	Mem     uint64
	Procs   uint64
	CPU     uint64
	Exact   bool
}

// imagesAt gives the sources of the images as the call writes them: a realm
// directly below the host takes full names, and a realm below another takes
// words.
func (o pop) imagesAt(top bool) map[string]string {
	if len(o.Images) == 0 {
		return nil
	}
	out := map[string]string{}
	for w, s := range o.Images {
		if top {
			s = "localhost/" + s
		}
		out[w] = s
	}
	return out
}

func (o pop) GoString() string {
	s := "{Kind: " + pkindNames[o.Kind]
	v := reflect.ValueOf(o)
	for i := 1; i < v.NumField(); i++ {
		if f := v.Field(i); !f.IsZero() {
			format := "%#v"
			if f.Kind() == reflect.Uint64 {
				format = "%d"
			}
			s += fmt.Sprintf(", %s: "+format, v.Type().Field(i).Name, f.Interface())
		}
	}
	return s + "}"
}

func treeSource(ops []pop) string {
	var b strings.Builder
	b.WriteString("[]pop{\n")
	for _, o := range ops {
		b.WriteString("\t" + o.GoString() + ",\n")
	}
	return b.String() + "}"
}

// pres is what the model says of a step.
type pres struct {
	code    string
	realm   *prealm
	task    *ptask // Spawn: the task made
	ended   *ptask // End: the task ended
	daemon  *pdaemon
	removal removal // Remove, RemoveDaemon
	started bool    // StartDaemon: a task starts
}

func hostIsTop(key string) bool { return !strings.Contains(key, "/") }

// do runs a step in the model.
func (m *pmodel) do(o pop) (res pres) {
	switch o.Kind {
	case pNew:
		res.realm, res.code = m.newRealm(o.Path, o.args(hostIsTop(o.Path)))
	case pBind:
		res.realm, res.code = m.bind(o.Path, o.args(hostIsTop(o.Path)))
	case pSpawn:
		res.task, res.code = m.spawn(o.Path, o.Word)
	case pEnd:
		res.ended = m.end(o.Task)
	case pRemoveRealm:
		res.removal, res.code = m.removeRealm(o.Path)
	case pNewVolume:
		res.code = m.newVolume(o.Path, o.Name)
	case pRemoveVolume:
		res.code = m.removeVolume(o.Path, o.Name)
	case pNewDaemon:
		res.daemon, res.code = m.newDaemon(o.Path, o.Name, o.Word, o.Env, o.Workdir)
	case pStopDaemon:
		res.code = m.stopDaemon(o.Path, o.Name)
	case pStartDaemon:
		res.daemon, res.started, res.code = m.startDaemon(o.Path, o.Name)
	case pRemoveDaemon:
		res.removal, res.code = m.removeDaemon(o.Path, o.Name)
	}
	return res
}

// pdriver runs the Linker beside the model.
type pdriver struct {
	m      *pmodel
	s      *sut
	starts int                  // the starts of the Runner that the driver has read
	want   []startWant          // the starts that the model expects and the Runner has not shown
	limits map[string][3]uint64 // by realm id: what the Runner holds
}

// startWant is a start that the model expects: a task in the realm r, from the
// daemon d, or from no daemon.
type startWant struct {
	r    *prealm
	d    *pdaemon
	word string // the image word of a task that a Spawn made
}

func (d *pdriver) call(path string, body map[string]any) (answer, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return answer{}, err
	}
	return d.s.call(nil, path, string(b))
}

func sparse(body map[string]any, kv ...any) map[string]any {
	for i := 0; i < len(kv); i += 2 {
		if !reflect.ValueOf(kv[i+1]).IsZero() {
			body[kv[i].(string)] = kv[i+1]
		}
	}
	return body
}

func tfault(check, got, want, format string, args ...any) *fault {
	return &fault{check, got, want, fmt.Sprintf(format, args...)}
}

// waitStarts waits until the Runner has n starts: the loop of a daemon starts
// its task after the call has answered.
func (d *pdriver) waitStarts(n int) error {
	deadline := time.Now().Add(5 * time.Second)
	for len(d.s.fr.started()) < n {
		if time.Now().After(deadline) {
			return tfault("a daemon starts a task", "no start", "a start", "the Runner has %d starts, and the model expects %d", len(d.s.fr.started()), n)
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}

// step runs one op in the model and in the Linker, and compares them.
func (d *pdriver) step(o pop) error {
	if o.Kind == pRestart {
		if err := d.s.restart(); err != nil {
			return fmt.Errorf("restart: %w", err)
		}
		return d.settled()
	}
	if o.Kind == pEnd {
		res := d.m.do(o)
		if res.ended != nil {
			zero := 0
			endRun(d.s.fr, res.ended.id, "exited", &zero)
			if err := d.s.l.reconcile(context.Background()); err != nil {
				return fmt.Errorf("reconcile: %w", err)
			}
		}
		return d.settled()
	}
	res := d.m.do(o)
	if res.code == codeSkip {
		return d.settled()
	}
	var path string
	var body map[string]any
	var out any
	switch o.Kind {
	case pNew:
		a := o.args(hostIsTop(o.Path))
		path, out = realmSvc+"/New", new(realmOutput)
		body = sparse(map[string]any{"name": o.Path}, "bind", a.bind, "images", a.images, "volumes", a.volumes, "env", a.env, "workdir", a.workdir,
			"memory_max", a.mem, "processes_max", a.procs, "cpu_max", a.cpu)
	case pBind:
		a := o.args(hostIsTop(o.Path))
		path, out = realmSvc+"/Bind", new(realmOutput)
		body = sparse(map[string]any{"realm": o.Path}, "bind", a.bind, "images", a.images, "volumes", a.volumes, "env", a.env, "workdir", a.workdir,
			"memory_max", a.mem, "processes_max", a.procs, "cpu_max", a.cpu, "exact", a.exact)
	case pSpawn:
		path, out, body = taskSvc+"/Spawn", new(spawnOutput), map[string]any{"realm": o.Path, "image": o.Word}
	case pRemoveRealm:
		path, out, body = realmSvc+"/Remove", new(removeOutput), map[string]any{"realm": o.Path}
	case pNewVolume:
		path, out, body = volumeSvc+"/New", new(volumeOutput), map[string]any{"name": o.Name, "realm": o.Path}
	case pRemoveVolume:
		path, out, body = volumeSvc+"/Remove", new(struct{}), map[string]any{"name": o.Name, "realm": o.Path}
	case pNewDaemon:
		path, out = taskSvc+"/NewDaemon", new(daemonOutput)
		body = sparse(map[string]any{"name": o.Name, "realm": o.Path, "image": o.Word}, "env", o.Env, "workdir", o.Workdir)
	case pStopDaemon:
		path, out, body = taskSvc+"/StopDaemon", new(daemonStopOutput), map[string]any{"daemon": o.Name, "realm": o.Path}
	case pStartDaemon:
		path, out, body = taskSvc+"/StartDaemon", new(daemonOutput), map[string]any{"daemon": o.Name, "realm": o.Path}
	case pRemoveDaemon:
		path, out, body = taskSvc+"/RemoveDaemon", new(daemonRemoveOutput), map[string]any{"daemon": o.Name, "realm": o.Path}
	}
	b, _ := json.Marshal(body)
	a, err := d.s.call(nil, path, string(b))
	if err != nil {
		return fmt.Errorf("%s %s: %w", path, b, err)
	}
	if got := outcome(a); got != orSucceeds(res.code) {
		return &fault{path, got, orSucceeds(res.code), fmt.Sprintf("%s %s: the Linker answers %d %s, the model says %s", path, b, a.status, a.body, orSucceeds(res.code))}
	}
	if res.code == "" {
		if err := json.Unmarshal(a.body, out); err != nil {
			return tfault(path, unreadable, succeeds, "%s %s: %s: %v", path, b, a.body, err)
		}
		if err := d.learn(o, res, out); err != nil {
			return err
		}
	}
	return d.settled()
}

func orSucceeds(code string) string {
	if code == "" {
		return succeeds
	}
	return code
}

// learn reads the answer of a call that the model says succeeds.
func (d *pdriver) learn(o pop, res pres, out any) error {
	switch v := out.(type) {
	case *realmOutput:
		if o.Kind == pNew {
			res.realm.id = v.ID
		}
	case *spawnOutput:
		res.task.id = v.ID
		d.want = append(d.want, startWant{r: res.task.realm, word: o.Word})
	case *removeOutput:
		got, want := removal{v.TasksStopped, v.TasksRemoved, v.Realms}, res.removal
		if got != want || !v.Done {
			return tfault(realmSvc+"/Remove", "removal "+fmt.Sprint(got), "removal "+fmt.Sprint(want), "the Linker removed %+v (done %v), the model says %+v", got, v.Done, want)
		}
	case *daemonOutput:
		if o.Kind == pNewDaemon || res.started {
			d.want = append(d.want, startWant{r: d.m.realms[o.Path], d: res.daemon})
		}
	case *daemonRemoveOutput:
		got, want := removal{v.TasksStopped, v.TasksRemoved, 0}, res.removal
		want.Realms = 0
		if got != want || !v.Done {
			return tfault(taskSvc+"/RemoveDaemon", "removal "+fmt.Sprint(got), "removal "+fmt.Sprint(want), "the Linker removed %+v (done %v), the model says %+v", got, v.Done, want)
		}
	case *daemonStopOutput:
		if !v.Done {
			return tfault(taskSvc+"/StopDaemon", "not done", "done", "the stop of a daemon did not land")
		}
	}
	return nil
}

func (d *pdriver) idOf(key string) string {
	if key == "" {
		return ""
	}
	if r := d.m.realms[key]; r != nil {
		return r.id
	}
	return "?" + key
}

// wantStart gives the start that the model expects for a task of w.
func (d *pdriver) wantStart(w startWant) (runner.StartInput, string) {
	h, code := d.m.heldOf(w.r)
	if code != "" {
		return runner.StartInput{}, code
	}
	in := runner.StartInput{Env: maps.Clone(w.r.rec.env), Workdir: w.r.rec.workdir}
	if w.d != nil {
		in.Image = h.images[w.d.word]
		if in.Env == nil && len(w.d.env) > 0 {
			in.Env = map[string]string{}
		}
		maps.Copy(in.Env, w.d.env)
		if w.d.workdir != "" {
			in.Workdir = w.d.workdir
		}
	}
	for _, name := range slices.Sorted(maps.Keys(h.volumes)) {
		v := h.volumes[name]
		in.Volumes = append(in.Volumes, runner.Volume{Name: v.name, Realm: d.idOf(v.owner), Path: "/vol/" + name, Mode: v.mode, Part: v.part})
	}
	return in, ""
}

// settled is agree for a Linker that finishes a removal or an end after its
// answer: it asks again until the two agree, for a few seconds. A daemon's
// supervisor never ends, so the Linker's own wait for the work that it
// started cannot serve.
func (d *pdriver) settled() error {
	deadline := time.Now().Add(3 * time.Second)
	for {
		err := d.agree()
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// agree compares what the Linker answers with what the model says, after a
// step.
func (d *pdriver) agree() error {
	// A task that a daemon starts is started after the call answered.
	if err := d.waitStarts(d.starts + len(d.want)); err != nil {
		return err
	}
	if err := d.checkStarts(); err != nil {
		return err
	}
	live := d.m.sorted()
	a, err := d.call(realmSvc+"/List", map[string]any{})
	if err != nil {
		return err
	}
	list, err := decodeAs[realmListOutput](a)
	if err != nil || a.status != http.StatusOK {
		return tfault("List of realms", unreadable, succeeds, "List: %d %s: %v", a.status, a.body, err)
	}
	var got, want []string
	for _, e := range list.Realms {
		var names []string
		for _, n := range e.Services {
			names = append(names, n.Name+">"+n.To)
		}
		slices.Sort(names)
		got = append(got, fmt.Sprintf("%s %v running=%d ended=%d", e.Name, names, e.TasksRunning, e.TasksEnded))
	}
	for _, r := range live {
		h, _ := d.m.heldOf(r)
		run, ended := d.m.counts(r)
		want = append(want, fmt.Sprintf("%s %v running=%d ended=%d", r.key, sortedPairs(h.services), run, ended))
	}
	if !slices.Equal(got, want) {
		return tfault("List of realms", "differs", "the model's list", "the Linker lists\n  %q\nthe model says\n  %q", got, want)
	}
	for _, r := range live {
		if err := d.showRealm(r); err != nil {
			return err
		}
	}
	if err := d.listDaemons(); err != nil {
		return err
	}
	if err := d.checkLimits(live); err != nil {
		return err
	}
	return d.checkOwned(live)
}

func (d *pdriver) showRealm(r *prealm) error {
	a, err := d.call(realmSvc+"/Show", map[string]any{"realm": r.key})
	if err != nil {
		return err
	}
	if a.status != http.StatusOK {
		return tfault("Show of a realm", outcome(a), succeeds, "Show %s: %d %s", r.key, a.status, a.body)
	}
	o, err := decodeAs[realmOutput](a)
	if err != nil {
		return tfault("Show of a realm", unreadable, succeeds, "Show %s: %v", r.key, err)
	}
	if r.id == "" {
		return tfault("Show of a realm", "no id", "an id", "the model holds %s, and no call learned its id", r.key)
	}
	if o.ID != r.id {
		return tfault("Show of a realm", "id", "the id of the realm", "Show %s answers the id %s, the realm has %s", r.key, o.ID, r.id)
	}
	got := pview{Name: o.Name, Workdir: o.Workdir, Limits: [3]uint64{o.MemoryMax, o.ProcessesMax, o.CPUMax}, Owned: o.Owned}
	for _, n := range o.Services {
		got.Services = append(got.Services, n.Name+">"+n.To)
	}
	for _, i := range o.Images {
		got.Images = append(got.Images, i.Image+">"+i.Source)
	}
	for _, x := range o.Volumes {
		got.Volumes = append(got.Volumes, fmt.Sprintf("%s>%s %s %s", x.Name, x.Source, x.Mode, x.Path))
	}
	got.Env = sortedPairs(o.Env)
	for _, dm := range o.Daemons {
		got.Daemons = append(got.Daemons, fmt.Sprintf("%s %s %s %s starts=%d env=%v workdir=%q", dm.Name, dm.Word, dm.Image, dm.State, dm.Starts, sortedPairs(dm.Env), dm.Workdir))
	}
	for _, s := range [][]string{got.Services, got.Images, got.Volumes, got.Daemons} {
		slices.Sort(s)
	}
	want := d.m.view(r)
	if diff := diffOf(got, want); diff != "" {
		field, _, _ := strings.Cut(strings.TrimPrefix(diff, "."), " ")
		field, _, _ = strings.Cut(field, "[")
		return tfault("Show of a realm", differs+": "+field, "the model's view", "Show %s: %s\nthe Linker answers\n  %+v\nthe model says\n  %+v", r.key, diff, got, want)
	}
	return nil
}

func (d *pdriver) listDaemons() error {
	a, err := d.call(taskSvc+"/ListDaemons", map[string]any{})
	if err != nil {
		return err
	}
	o, err := decodeAs[daemonListOutput](a)
	if err != nil || a.status != http.StatusOK {
		return tfault("ListDaemons", unreadable, succeeds, "ListDaemons: %d %s: %v", a.status, a.body, err)
	}
	var got, want []string
	for _, dm := range o.Daemons {
		got = append(got, fmt.Sprintf("%s/%s %s %s %s starts=%d", dm.Realm, dm.Name, dm.Word, dm.Image, dm.State, dm.Starts))
	}
	for _, r := range d.m.sorted() {
		for _, dm := range r.daemons {
			state := "running"
			if dm.stopped {
				state = "stopped"
			}
			want = append(want, fmt.Sprintf("%s/%s %s %s %s starts=%d", r.key, dm.name, dm.word, d.m.shownImage(r, dm), state, dm.starts))
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return tfault("ListDaemons", "differs", "the model's list", "ListDaemons answers\n  %q\nthe model says\n  %q", got, want)
	}
	return nil
}

// checkLimits compares the limits that the Runner holds for each realm, and
// the number of Limit calls that it got.
func (d *pdriver) checkLimits(live []*prealm) error {
	held := map[string][3]uint64{}
	for _, mk := range d.s.fr.made() {
		held[mk.ID] = [3]uint64{mk.MemoryMax, mk.ProcessesMax, mk.CPUMax}
	}
	limited := d.s.fr.limited()
	for _, l := range limited {
		held[l.ID] = [3]uint64{l.MemoryMax, l.ProcessesMax, l.CPUMax}
	}
	for _, r := range live {
		if got, want := held[r.id], [3]uint64{r.rec.mem, r.rec.procs, r.rec.cpu}; got != want {
			return tfault("the Runner's limits", fmt.Sprint(got), fmt.Sprint(want), "the Runner holds the limits %v for %s, the model says %v", got, r.key, want)
		}
	}
	if len(limited) != d.m.limits {
		return tfault("the Runner's Limit calls", strconv.Itoa(len(limited)), strconv.Itoa(d.m.limits), "the Runner got %d Limit calls, the model says %d", len(limited), d.m.limits)
	}
	return nil
}

// checkOwned compares the volumes that the Runner holds for each realm with the
// volumes that the model says the realm owns.
func (d *pdriver) checkOwned(live []*prealm) error {
	for _, r := range live {
		scope, parts := "", strings.Split(r.key, "/")
		for i := range parts {
			scope += "/" + d.m.realms[strings.Join(parts[:i+1], "/")].id
		}
		got := d.s.fr.ownedIn(scope)
		if !slices.Equal(slices.Sorted(slices.Values(got)), r.owned) && (len(got) > 0 || len(r.owned) > 0) {
			return tfault("the Runner's owned volumes", fmt.Sprint(got), fmt.Sprint(r.owned), "the Runner holds the owned volumes %v for %s, the model says %v", got, r.key, r.owned)
		}
	}
	return nil
}

// checkStarts compares each start that the Runner got since the last check
// with the start that the model expects.
func (d *pdriver) checkStarts() error {
	got := d.s.fr.started()
	if len(got) != d.starts+len(d.want) {
		return tfault("the Runner's starts", strconv.Itoa(len(got)-d.starts), strconv.Itoa(len(d.want)), "the Runner got %d starts since the last step, the model expects %d", len(got)-d.starts, len(d.want))
	}
	for i, w := range d.want {
		g := got[d.starts+i]
		want, code := d.wantStart(w)
		if code != "" {
			return tfault("the Runner's starts", "a realm that holds nothing", "a realm that holds", "the model's walk to %s fails with %s", w.r.key, code)
		}
		if w.d == nil {
			h, _ := d.m.heldOf(w.r)
			want.Image = h.images[w.word]
		}
		delete(g.Env, service.TraceEnv)
		if len(g.Env) == 0 {
			g.Env = nil
		}
		if len(want.Env) == 0 {
			want.Env = nil
		}
		g.ID, g.Label, g.CPUMax, g.MemoryMax, g.ProcessesMax, g.Args = "", nil, 0, 0, 0, nil
		if diff := diffOf(startView(g), startView(want)); diff != "" {
			field, _, _ := strings.Cut(strings.TrimPrefix(diff, "."), " ")
			field, _, _ = strings.Cut(field, "[")
			return tfault("the Runner's starts", differs+": "+field, "the model's start", "the Runner started a task of %s with\n  %+v\nthe model says\n  %+v", w.r.key, startView(g), startView(want))
		}
	}
	d.starts += len(d.want)
	d.want = nil
	return nil
}

type startFields struct {
	Image, Workdir string
	Env            []string
	Volumes        []string
}

func startView(in runner.StartInput) startFields {
	v := startFields{Image: in.Image, Workdir: in.Workdir, Env: sortedPairs(in.Env)}
	for _, x := range in.Volumes {
		v.Volumes = append(v.Volumes, fmt.Sprintf("%s %s %s %s part=%q", x.Name, x.Realm, x.Path, x.Mode, x.Part))
	}
	return v
}

// finish spawns a task in each realm that holds an image, so that the Runner's
// start shows what the realm holds.
func (d *pdriver) finish() error {
	for _, r := range d.m.sorted() {
		h, _ := d.m.heldOf(r)
		for _, w := range slices.Sorted(maps.Keys(h.images)) {
			if err := d.step(pop{Kind: pSpawn, Path: r.key, Word: w}); err != nil {
				return fmt.Errorf("the probe of %s: %w", r.key, err)
			}
			break
		}
	}
	return nil
}

// runTree gives ops to a new Linker and to the model, and returns the first
// difference.
func runTree(ops []pop) (err error) {
	s, err := newSut()
	if err != nil {
		return err
	}
	defer s.close()
	d := &pdriver{m: newPModel(), s: s}
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	for i, o := range ops {
		if err := d.step(o); err != nil {
			return fmt.Errorf("step %d, %#v: %w", i, o, err)
		}
	}
	return d.finish()
}

// The generator.

var (
	treeParts    = []string{"a", "b", "c"}
	treeVolNames = []string{"w0", "w1", "w2"} // the names that a realm gives its volumes
	treeOwned    = []string{"w1", "o0", "o1"} // the names of the volumes that a realm owns: w1 meets a name that a realm holds
	treeWords    = []string{"img", "tool"}
	treeDaemons  = []string{"d0", "d1"}
)

func choose[T any](r *rand.Rand, xs ...T) T { return xs[r.IntN(len(xs))] }

func randomPath(r *rand.Rand) string {
	n := 1 + r.IntN(3)
	var ps []string
	for range n {
		ps = append(ps, choose(r, treeParts...))
	}
	return strings.Join(ps, "/")
}

// source gives the realm that a realm at key is made below, or nil.
func (m *pmodel) sourceOf(key string) *prealm {
	if i := strings.LastIndex(key, "/"); i >= 0 {
		return m.realms[key[:i]]
	}
	return nil
}

// genBody draws the members of a New or a Bind, for a realm whose source is p.
func genBody(r *rand.Rand, m *pmodel, p *prealm, o *pop) {
	var names []string
	var images, vols []string
	if p == nil {
		names, vols = treeHostHolds, []string{"v0", "v1"}
	} else {
		names = slices.Sorted(maps.Keys(p.rec.services))
		if h, c := m.heldOf(p); c == "" {
			images = slices.Sorted(maps.Keys(h.images))
			vols = slices.Sorted(maps.Keys(h.volumes))
		}
		vols = append(vols, p.owned...)
	}
	for range choose(r, 0, 0, 1, 1, 2, 3) {
		if o.Bind == nil {
			o.Bind = map[string]string{}
		}
		switch {
		case r.IntN(12) == 0:
			pair := choose(r, [2]string{"z", TaskService}, [2]string{RealmService, "x"}, [2]string{"x", "y"}, [2]string{VolumeService, VolumeService}, [2]string{"y", serviceA})
			o.Bind[pair[0]] = pair[1]
		case len(names) > 0:
			to := choose(r, names...)
			name := to
			if !reservedName(to) && r.IntN(2) == 0 {
				name = choose(r, "x", "y")
			}
			o.Bind[name] = to
		}
	}
	for range choose(r, 0, 1, 1, 2, 2) {
		if p != nil && len(images) == 0 && r.IntN(8) > 0 {
			break
		}
		if o.Images == nil {
			o.Images = map[string]string{}
		}
		from := choose(r, "img", "tool", "nope")
		if len(images) > 0 && r.IntN(8) > 0 {
			from = choose(r, images...)
		}
		o.Images[choose(r, treeWords...)] = from
	}
	for range choose(r, 0, 0, 1, 1, 2, 3) {
		if len(vols) == 0 && r.IntN(8) > 0 {
			break
		}
		src := choose(r, "w0", "w1", "o0")
		if len(vols) > 0 && r.IntN(8) > 0 {
			src = choose(r, vols...)
		} else if p == nil {
			src = "v2"
		}
		switch r.IntN(8) {
		case 0:
			src += "/x"
		case 1:
			src += "/x/y"
		case 2:
			if r.IntN(10) == 0 {
				src += "/.."
			}
		}
		v := src + ":" + choose(r, treeVolNames...)
		switch r.IntN(4) {
		case 0:
			v += ":ro"
		case 1:
			v += ":rw"
		}
		if r.IntN(60) == 0 {
			v = src
		}
		o.Volumes = append(o.Volumes, v)
	}
	for range choose(r, 0, 0, 0, 1, 2) {
		if o.Env == nil {
			o.Env = map[string]string{}
		}
		k := choose(r, "A", "B", "C")
		if r.IntN(40) == 0 {
			k = "1x"
		}
		o.Env[k] = choose(r, "1", "2")
	}
	o.Workdir = choose(r, "", "", "", "/vol/w0", "/opt/app", "/srv")
	if r.IntN(50) == 0 {
		o.Workdir = "tmp/x"
	}
	o.Mem = choose[uint64](r, 0, 0, 0, 0, 0, 1<<30, 2<<30, 3<<30)
	o.Procs = choose[uint64](r, 0, 0, 0, 0, 0, 64, 200)
	o.CPU = choose[uint64](r, 0, 0, 0, 0, 0, 10, 500)
	if r.IntN(40) == 0 {
		o.Mem = 1 << 51
	}
	if r.IntN(40) == 0 {
		o.Procs = 10
	}
	if r.IntN(40) == 0 {
		o.CPU = 5
	}
}

// genNew draws a New, mostly below a realm that the model holds.
func genNew(r *rand.Rand, m *pmodel) pop {
	o := pop{Kind: pNew, Path: choose(r, treeParts...)}
	if live := m.sorted(); len(live) > 0 && r.IntN(10) > 2 {
		var ok []*prealm
		for _, x := range live {
			if depthOf(x.key) < 4 {
				ok = append(ok, x)
			}
		}
		if len(ok) > 0 {
			o.Path = choose(r, ok...).key + "/" + o.Path
		}
	} else if r.IntN(12) == 0 {
		o.Path = randomPath(r)
	}
	p := m.sourceOf(o.Path)
	genBody(r, m, p, &o)
	if r.IntN(3) > 0 && len(o.Bind) == 0 {
		o.Bind = map[string]string{RealmService: RealmService, TaskService: TaskService}
		if p != nil && (p.rec.services[RealmService] == "" || p.rec.services[TaskService] == "") {
			o.Bind = nil
		}
	}
	return o
}

// genOp draws a step that reads the model, so that most steps name what the
// sequence made.
func genOp(r *rand.Rand, m *pmodel) pop {
	live := m.sorted()
	existing := func() string {
		if len(live) > 0 && r.IntN(25) > 0 {
			return choose(r, live...).key
		}
		return randomPath(r)
	}
	// wordOf draws an image word that the realm at key holds, mostly.
	wordOf := func(key string) string {
		if x := m.realms[key]; x != nil && r.IntN(8) > 0 {
			if h, c := m.heldOf(x); c == "" && len(h.images) > 0 {
				return choose(r, slices.Sorted(maps.Keys(h.images))...)
			}
		}
		return choose(r, "img", "tool", "none", "Bad", "")
	}
	// daemonAt draws a realm and a daemon that the model holds, mostly.
	daemonAt := func() (string, string) {
		var all [][2]string
		for _, x := range live {
			for _, d := range x.daemons {
				all = append(all, [2]string{x.key, d.name})
			}
		}
		if len(all) > 0 && r.IntN(6) > 0 {
			p := choose(r, all...)
			return p[0], p[1]
		}
		return existing(), choose(r, treeDaemons...)
	}
	var o pop
	k := r.IntN(100)
	switch {
	case k < 24:
		o = genNew(r, m)
	case k < 46:
		o.Kind = pBind
		o.Path = existing()
		genBody(r, m, m.sourceOf(o.Path), &o)
		o.Exact = r.IntN(4) == 0
	case k < 54:
		o.Kind = pSpawn
		o.Path = existing()
		o.Word = wordOf(o.Path)
	case k < 59:
		o.Kind = pEnd
		o.Task = 1 + r.IntN(len(m.tasks)+1)
		var running []int
		for i, t := range m.tasks {
			if t.state == stateRunning {
				running = append(running, i+1)
			}
		}
		if len(running) > 0 && r.IntN(6) > 0 {
			o.Task = choose(r, running...)
		}
	case k < 61:
		o.Kind = pRemoveRealm
		o.Path = existing()
	case k < 69:
		o.Kind = pNewVolume
		o.Path, o.Name = existing(), choose(r, treeOwned...)
	case k < 74:
		o.Kind = pRemoveVolume
		o.Path, o.Name = existing(), choose(r, treeOwned...)
		for _, x := range live {
			if len(x.owned) > 0 && r.IntN(3) > 0 {
				o.Path, o.Name = x.key, choose(r, x.owned...)
			}
		}
	case k < 81:
		o.Kind = pNewDaemon
		o.Path, o.Name = existing(), choose(r, treeDaemons...)
		o.Word = wordOf(o.Path)
		if r.IntN(3) == 0 {
			o.Env = map[string]string{choose(r, "A", "B"): choose(r, "1", "2")}
		}
		o.Workdir = choose(r, "", "", "", "/vol/w0", "/opt/app")
	case k < 86:
		o.Kind = pStopDaemon
		o.Path, o.Name = daemonAt()
	case k < 91:
		o.Kind = pStartDaemon
		o.Path, o.Name = daemonAt()
	case k < 94:
		o.Kind = pRemoveDaemon
		o.Path, o.Name = daemonAt()
	default:
		o.Kind = pRestart
	}
	return o
}

// deepOpening makes a chain of realms to the greatest depth, so that the
// steps after it meet the limit: a realm at depth 15 that holds the services
// that spawn, a realm at depth 16, and daemons whose tasks would be too deep.
func deepOpening() []pop {
	chain := func(n int) string { return strings.Repeat("a/", n-1) + "a" }
	spawn := map[string]string{RealmService: RealmService, TaskService: TaskService}
	var ops []pop
	for d := 1; d <= 14; d++ {
		ops = append(ops, pop{Kind: pNew, Path: chain(d), Bind: spawn, Images: map[string]string{"img": "img"}})
	}
	return append(ops,
		pop{Kind: pNew, Path: chain(15), Bind: spawn},
		pop{Kind: pNew, Path: chain(15), Images: map[string]string{"img": "img"}},
		pop{Kind: pNew, Path: chain(16)},
		pop{Kind: pBind, Path: chain(15), Bind: spawn},
		pop{Kind: pNewDaemon, Path: chain(14), Name: "d0", Word: "img"},
		pop{Kind: pNewDaemon, Path: chain(15), Name: "d0", Word: "img"},
		pop{Kind: pNewDaemon, Path: chain(13), Name: "d0", Word: "img"},
		pop{Kind: pBind, Path: chain(13), Mem: 1 << 30},
		pop{Kind: pSpawn, Path: chain(15), Word: "img"},
		pop{Kind: pRestart},
		pop{Kind: pRemoveRealm, Path: chain(14)})
}

// treeSequence draws the sequence of a seed.
func treeSequence(seed uint64) []pop {
	r := rand.New(rand.NewPCG(seed, 0x5ea1ab))
	m := newPModel()
	var ops []pop
	add := func(o pop) {
		ops = append(ops, o)
		m.do(o)
	}
	if seed%25 == 0 {
		for _, o := range deepOpening() {
			add(o)
		}
	}
	// The first steps make realms, so that the rest meet something.
	for range 2 + r.IntN(3) {
		add(genNew(r, m))
	}
	for n := 8 + r.IntN(30); n > 0; n-- {
		add(genOp(r, m))
	}
	return ops
}

// treeSetting reads a setting of the environment, or gives the default.
func treeSetting(name string, def uint64) uint64 {
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.ParseUint(v, 10, 64)
	if err != nil {
		panic(name + " is no number: " + v)
	}
	return n
}

// shrinkOps drops steps while the sequence still fails as the first one did.
func shrinkOps(ops []pop, fails func([]pop) bool) []pop {
	for chunk := len(ops) / 2; chunk >= 1; chunk /= 2 {
		for changed := true; changed; {
			changed = false
			for i := 0; i+chunk <= len(ops); {
				if cand := slices.Concat(ops[:i], ops[i+chunk:]); fails(cand) {
					ops, changed = cand, true
				} else {
					i += chunk
				}
			}
		}
	}
	return ops
}

// treeSignature names a failure by its check and its two outcomes, without the
// values that differ from one sequence to the next.
func treeSignature(err error) string {
	var f *fault
	if errors.As(err, &f) {
		return fmt.Sprintf("%s: the Linker %s, the model %s", f.check, f.got, f.want)
	}
	if strings.Contains(err.Error(), "panic:") {
		return "panic"
	}
	return "another failure"
}

func treeFailure(t *testing.T, seed uint64, ops []pop, err error) {
	t.Helper()
	sig := treeSignature(err)
	if treeSetting("SEALAB_TREE_NOSHRINK", 0) != 0 {
		t.Fatalf("seed %d: %v\n%s", seed, err, treeSource(ops))
	}
	cut := shrinkOps(ops, func(o []pop) bool { e := runTree(o); return e != nil && treeSignature(e) == sig })
	t.Fatalf("seed %d: rerun with SEALAB_TREE_SEED=%d\nthe sequence of %d steps, cut down to %d:\n%s\nit failed with: %v\nthe cut sequence fails with: %v",
		seed, seed, len(ops), len(cut), treeSource(cut), err, runTree(cut))
}

// The short run is part of go test. SEALAB_TREE_SEQUENCES sets the number of
// sequences, SEALAB_TREE_FROM the first seed, and SEALAB_TREE_SEED runs one
// seed alone.
func TestTheLinkerAgreesWithTheModelOfTheTree(t *testing.T) {
	if seed := treeSetting("SEALAB_TREE_SEED", 0); seed != 0 {
		ops := treeSequence(seed)
		t.Logf("seed %d:\n%s", seed, treeSource(ops))
		if err := runTree(ops); err != nil {
			treeFailure(t, seed, ops, err)
		}
		return
	}
	n := treeSetting("SEALAB_TREE_SEQUENCES", 300)
	if raceDetector {
		n = treeSetting("SEALAB_TREE_SEQUENCES", 30)
	}
	from := treeSetting("SEALAB_TREE_FROM", 1)
	i, err := searchAll(int(n), func(i int) error { return runTree(treeSequence(from + uint64(i))) })
	if err != nil {
		seed := from + uint64(i)
		treeFailure(t, seed, treeSequence(seed), err)
	}
	t.Logf("%d sequences from seed %d", n, from)
}

// The cut-down drops each step that the failure does not need.
func TestTheCutDownOfATreeSequenceKeepsTheStepsThatTheFailureNeeds(t *testing.T) {
	ops := []pop{{Kind: pNew, Path: "a"}, {Kind: pRestart}, {Kind: pNewVolume, Path: "a", Name: "o0"}, {Kind: pRestart}, {Kind: pRemoveVolume, Path: "a", Name: "o0"}, {Kind: pEnd, Task: 1}}
	needs := func(o []pop) bool {
		return slices.ContainsFunc(o, func(x pop) bool { return x.Kind == pNewVolume }) && slices.ContainsFunc(o, func(x pop) bool { return x.Kind == pRemoveVolume })
	}
	got := shrinkOps(ops, needs)
	if want := []pop{ops[2], ops[4]}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the cut sequence is %s, want %s", treeSource(got), treeSource(want))
	}
}

// A seed draws the same sequence each time, so that a failure reruns.
func TestASeedDrawsOneSequenceOfTheTree(t *testing.T) {
	for _, seed := range []uint64{7, 25} {
		if a, b := treeSequence(seed), treeSequence(seed); !reflect.DeepEqual(a, b) {
			t.Fatalf("seed %d draws two sequences:\n%s\n%s", seed, treeSource(a), treeSource(b))
		}
	}
}

// The sequences of a seed that is a multiple of 25 reach the greatest depth:
// the model makes the realm at depth 15, and refuses the realm at depth 16 and
// the one at depth 15 that holds the services that spawn.
func TestTheDeepOpeningReachesTheDepthLimit(t *testing.T) {
	m := newPModel()
	ops := deepOpening()
	for _, o := range ops[:len(ops)-1] { // the last step removes the chain
		m.do(o)
	}
	chain := func(n int) string { return strings.Repeat("a/", n-1) + "a" }
	if m.realms[chain(15)] == nil || m.realms[chain(16)] != nil {
		t.Fatalf("the model holds the realm at depth 15: %v, and the realm at depth 16: %v", m.realms[chain(15)] != nil, m.realms[chain(16)] != nil)
	}
	if spawnsM(m.realms[chain(15)].rec.services) {
		t.Fatal("the realm at depth 15 holds the services that spawn")
	}
}

// A daemon holds what its realm holds, and each task of it runs the image that
// the realm's word leads to when the task starts. Show gives that same image.
func TestADaemonShowsTheImageThatItsTasksRun(t *testing.T) {
	s, err := newSut()
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	d := &pdriver{m: newPModel(), s: s}
	for _, o := range []pop{
		{Kind: pNew, Path: "a", Images: map[string]string{"img": "img", "tool": "tool"}},
		{Kind: pNewDaemon, Path: "a", Name: "d0", Word: "img"},
		{Kind: pStopDaemon, Path: "a", Name: "d0"},
		{Kind: pBind, Path: "a", Images: map[string]string{"img": "tool"}},
		{Kind: pStartDaemon, Path: "a", Name: "d0"},
	} {
		if err := d.step(o); err != nil {
			t.Fatalf("%#v: %v", o, err)
		}
	}
	a, err := d.call(taskSvc+"/ShowDaemon", map[string]any{"daemon": "d0", "realm": "a"})
	if err != nil {
		t.Fatal(err)
	}
	out, _ := decodeAs[daemonOutput](a)
	starts := s.fr.started()
	if ran := starts[len(starts)-1].Image; out.Image != ran {
		t.Fatalf("ShowDaemon gives the image %s, and the last task of the daemon ran %s", out.Image, ran)
	}
}
