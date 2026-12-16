package linker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"sealab/internal/service"
)

// The driver gives the Linker and the model of model_test.go the same
// sequences of calls, compares them after each call, and holds five laws:
// lawResolvesThroughSource, lawScope (with lawScopeOfActs),
// lawRestartIsInvisible, lawRemovalTakesTheSubtree and
// lawRefusalChangesNothing.
//
// A call names a realm or a task by its index among those that the sequence
// made, so that the removal of one step keeps the meaning of the steps after
// it. An index that names no object names an object that does not exist.

type opKind int

const (
	opNew opKind = iota + 1
	opBind
	opSpawn
	opEnd
	opRemoveRealm
	opRemoveTask
	opShowRealm
	opListRealms
	opShowTask
	opListTasks
	opRoot
	opRestart
)

var kindNames = map[opKind]string{
	opNew: "opNew", opBind: "opBind", opSpawn: "opSpawn", opEnd: "opEnd",
	opRemoveRealm: "opRemoveRealm", opRemoveTask: "opRemoveTask",
	opShowRealm: "opShowRealm", opListRealms: "opListRealms",
	opShowTask: "opShowTask", opListTasks: "opListTasks",
	opRoot: "opRoot", opRestart: "opRestart",
}

// missing is an index that names no realm and no task.
const missing = 9

// An op is one call. An index counts from 1, and 0 names nothing.
type op struct {
	kind    opKind
	by      int  // the caller: 0 the host, n the nth task made
	realm   int  // New: the parent. Bind, Spawn, Show, Remove, List: the realm
	task    int  // End, Show, Remove: the task
	realmID bool // the realm is named by its id
	taskID  bool // the task is named by its id
	part    int  // New: the last part of the name
	bind    int  // New, Bind: an index of bindings, 0 for none
	image   int  // New, Bind: an index of imageSets, 0 for none
	volume  int  // New: an index of volumeSets, 0 for none
	label   int  // Spawn: an index of labels, 0 for none
	word    int  // Spawn: an index of words
}

func (o op) String() string {
	s := "op{kind: " + kindNames[o.kind]
	v := reflect.ValueOf(o)
	for i := 1; i < v.NumField(); i++ {
		if f := v.Field(i); !f.IsZero() {
			s += fmt.Sprintf(", %s: %v", v.Type().Field(i).Name, f)
		}
	}
	return s + "}"
}

func source(ops []op) string {
	var b strings.Builder
	b.WriteString("[]op{\n")
	for _, o := range ops {
		b.WriteString("\t" + strings.TrimPrefix(o.String(), "op") + ",\n")
	}
	return b.String() + "}"
}

var (
	parts = []string{"a", "b", "c"}
	// words holds the images that a Spawn asks for: two words, a word that no
	// realm holds, a value that is no word, a full name and the empty string.
	words = []string{"img", "tool", "none", "Bad", "localhost/img", ""}
	// labels[0] is none.
	labels = []string{"", "l", "m"}
	// bindings holds the member bind of New and Bind, and what it means.
	bindings = []struct {
		json string
		to   map[string]string
	}{
		{},
		{`["sealab.realm","sealab.task"]`, map[string]string{RealmService: RealmService, TaskService: TaskService}},
		{`["sealab.realm"]`, map[string]string{RealmService: RealmService}},
		{`["sealab.task"]`, map[string]string{TaskService: TaskService}},
		{`["test.A"]`, map[string]string{serviceA: serviceA}},
		{`{"x":"test.A"}`, map[string]string{"x": serviceA}},
		{`["x"]`, map[string]string{"x": "x"}},
		{`{"test.A":"x"}`, map[string]string{serviceA: "x"}},
		{`{"sealab.realm":"sealab.realm","sealab.task":"sealab.task","x":"test.A"}`, map[string]string{RealmService: RealmService, TaskService: TaskService, "x": serviceA}},
	}
	// imageSets holds the pairs of a word and the word that it leads to. Below
	// the host, the source is the word; at the host, it is localhost/ and the
	// word. The last set gives a full name in any realm.
	imageSets = [][][2]string{
		nil,
		{{"img", "img"}},
		{{"img", "tool"}},
		{{"img", "img"}, {"tool", "tool"}},
		{{"img", "localhost/img"}},
	}
	// volumeSets holds the volume lists of New, by SOURCE:NAME. A realm below
	// the host takes the names of the volumes of its source, and the host
	// offers v0 and v1. The name differs from the source where it can.
	volumeSets = []struct{ host, below []string }{
		{},
		{[]string{"v0:w0"}, []string{"w0:x0"}},
		{[]string{"v1:v1"}, []string{"w0:v1"}},
	}
)

func volumesOf(set int, below bool) []string {
	if below {
		return volumeSets[set].below
	}
	return volumeSets[set].host
}

func imagesOf(set int, below bool) map[string]string {
	if set == 0 {
		return nil
	}
	out := map[string]string{}
	for _, p := range imageSets[set] {
		switch {
		case strings.Contains(p[1], "/"):
			out[p[0]] = p[1]
		case below:
			out[p[0]] = p[1]
		default:
			out[p[0]] = "localhost/" + p[1]
		}
	}
	return out
}

// sut is the Linker with its fake Runner and its two directories.
type sut struct {
	fr      *fakeRunner
	l       *Linker
	dir     string
	state   string
	base    string
	handle  map[string]string // the Linker's id to the model's handle
	id      map[string]string // the model's handle to the Linker's id
	callers map[string]caller
	cur     snapshot
}

func (s *sut) config() Config {
	return Config{Services: testTable(), Read: outputStandIn(), Runner: s.fr, RealmDir: s.dir, StateDir: s.state, noWatch: true}
}

func newSut() (*sut, error) {
	dir, err := os.MkdirTemp("", "sl")
	if err != nil {
		return nil, err
	}
	base, err := os.MkdirTemp("", "sl")
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	fr := newFakeRunner()
	fr.volumes = []string{"v0", "v1"}
	s := &sut{fr: fr, dir: dir, base: base, state: filepath.Join(base, "state"),
		handle: map[string]string{}, id: map[string]string{}, callers: map[string]caller{}}
	if s.l, err = New(s.config()); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (s *sut) close() {
	if s.l != nil {
		s.l.Close()
	}
	os.RemoveAll(s.dir)
	os.RemoveAll(s.base)
}

func (s *sut) restart() error {
	s.l.Close()
	l, err := New(s.config())
	if err != nil {
		s.l = nil
		return err
	}
	s.l = l
	s.callers = map[string]caller{}
	return nil
}

func (s *sut) call(c *mTask, path, body string) (answer, error) {
	method := "POST"
	if body == "" {
		method = "GET"
	}
	if c == nil {
		return rootCaller(s.l)(method, path, body)
	}
	cl := s.callers[c.handle]
	if cl == nil {
		cl = socketCaller(socketOf(s.dir, s.id[c.handle]))
		s.callers[c.handle] = cl
	}
	return cl(method, path, body)
}

func (s *sut) hand(id string) string {
	if id == "" {
		return ""
	}
	if h, ok := s.handle[id]; ok {
		return h
	}
	return "?" + id
}

func (s *sut) learn(id, handle string) {
	s.handle[id] = handle
	s.id[handle] = id
}

// The driver holds the model, and the Linker unless it only replays a
// sequence into the model.
type driver struct {
	m *model
	s *sut
}

func newDriver(withSut bool) (*driver, error) {
	d := &driver{m: newModel("v0", "v1")}
	if withSut {
		var err error
		if d.s, err = newSut(); err != nil {
			return nil, err
		}
	}
	return d, nil
}

func (d *driver) close() {
	if d.s != nil {
		d.s.close()
	}
}

// caller returns the task of by, or the host for 0. ok is false when the
// sequence made no such task.
func (d *driver) caller(by int) (c *mTask, ok bool) {
	if by == 0 {
		return nil, true
	}
	if by > len(d.m.tasks) {
		return nil, false
	}
	return d.m.tasks[by-1], true
}

// realmAt returns the realm that the index names, gone or not, or nil.
func (d *driver) realmAt(idx int) *mRealm {
	if idx >= 1 && idx <= len(d.m.realms) {
		return d.m.realms[idx-1]
	}
	return nil
}

// realmName is the name by which c writes the realm obj. A name that c cannot
// reach is written as its path from the host, which c reads as it reads any
// name. The name of a realm that is gone is a name that holds nothing, even
// when a later realm has taken the name.
func (d *driver) realmName(c *mTask, obj *mRealm) string {
	switch {
	case obj == nil || obj.gone:
		return "zz"
	case c != nil && obj.below(c.realm):
		return rel(c, obj)
	}
	return obj.key
}

// realmRef gives the reference to the realm that an index names, in the
// model's form and as text for the Linker. It is a name only when that name
// reads, in the lookup of c, as the realm that the index names: another
// realm can have the name that c would read, and then the reference is the id.
// The id of a realm that is gone stays the id that it was.
func (d *driver) realmRef(c *mTask, idx int, byID bool) (realmRef, string) {
	obj := d.realmAt(idx)
	id := "zzzzzzzz"
	if obj != nil && d.s != nil {
		id = d.s.id[obj.handle]
	}
	if !byID {
		text := d.realmName(c, obj)
		if obj == nil || obj.gone || d.m.findRealm(c, realmRef{text: text}) == obj {
			return realmRef{text: text}, text
		}
	}
	return realmRef{byID: true, obj: obj}, id
}

// taskRef gives the reference to the task that an index names, for a call that
// names the realm rref, or none. It is a label only when that label reads, in
// the lookup of c, as the task that the index names.
func (d *driver) taskRef(c *mTask, idx int, byID bool, rref *realmRef) (taskRef, string) {
	obj := d.m.taskAt(idx)
	id := "zzzzzzzz"
	if obj != nil && d.s != nil {
		id = d.s.id[obj.handle]
	}
	if !byID {
		// A task with no label has no name: the reference is its id.
		label := "zz"
		live := obj != nil && !obj.gone
		if live && obj.label != "" {
			label = obj.label
		}
		if x, _ := d.m.findTask(c, taskRef{label: label}, rref, true); !live || x == obj {
			return taskRef{label: label}, label
		}
	}
	return taskRef{byID: true, obj: obj}, id
}

// realmArg is the optional realm of a call: nil, and no text, for none.
func (d *driver) realmArg(c *mTask, o op) (*realmRef, string) {
	if o.realm == 0 {
		return nil, ""
	}
	r, t := d.realmRef(c, o.realm, o.realmID)
	return &r, t
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

func jsonMap(m map[string]string) string { b, _ := json.Marshal(m); return string(b) }

// bodyOf builds a body from members, in order, that are not empty.
func bodyOf(members ...string) string {
	var out []string
	for i := 0; i < len(members); i += 2 {
		if members[i+1] != "" {
			out = append(out, quote(members[i])+":"+members[i+1])
		}
	}
	return "{" + strings.Join(out, ",") + "}"
}

// request is a call with what the model says of it.
type request struct {
	path, body string
	code       string // the model's error code, or "" for success
	want       any    // the model's view of a success
	decode     func(answer) (any, error)
	learn      func(answer) // reads the id of what a success made
}

func (d *driver) hand(id string) string {
	if d.s == nil {
		return id
	}
	return d.s.hand(id)
}

func (d *driver) taskOf(o taskOutput) tview {
	return tview{ID: d.hand(o.ID), Label: o.Label, Realm: o.Realm, Image: o.Image, Word: o.Word, State: o.State, Below: d.hand(o.Below)}
}

func (d *driver) tasksOf(os []taskOutput) []tview {
	var out []tview
	for _, o := range os {
		out = append(out, d.taskOf(o))
	}
	slices.SortFunc(out, func(a, b tview) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func (d *driver) entryOf(e realmEntry) lentry {
	out := lentry{ID: d.hand(e.ID), Name: e.Name, Running: e.TasksRunning, Ended: e.TasksEnded}
	for _, n := range e.Services {
		out.Names = append(out.Names, n.Name+">"+n.To)
	}
	slices.Sort(out.Names)
	return out
}

func (d *driver) entriesOf(es []realmEntry) []lentry {
	var out []lentry
	for _, e := range es {
		out = append(out, d.entryOf(e))
	}
	slices.SortFunc(out, func(a, b lentry) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func (d *driver) realmOf(o realmOutput) rview {
	v := rview{Name: o.Name}
	if o.ID != "" {
		v.ID = d.hand(o.ID)
	}
	if o.Task != "" {
		v.Task = d.hand(o.Task)
	}
	for _, n := range o.Services {
		v.Names = append(v.Names, n.Name+">"+n.To)
	}
	for _, i := range o.Images {
		v.Images = append(v.Images, i.Image+">"+i.Source)
	}
	for _, x := range o.Volumes {
		v.Volumes = append(v.Volumes, x.Name+">"+x.Source)
	}
	slices.Sort(v.Names)
	slices.Sort(v.Images)
	slices.Sort(v.Volumes)
	v.Tasks = d.tasksOf(o.Tasks)
	v.Realms = d.entriesOf(o.Realms)
	return v
}

// unreadableError is an answer that the driver cannot read. what says why,
// without the ids and the texts that differ from one run of a sequence to the
// next, so that it can be part of a signature.
type unreadableError struct{ what, msg string }

func (e *unreadableError) Error() string { return e.msg }

// unreadableFault is the fault of an answer that decode could not read.
func unreadableFault(check string, err error, msg string) *fault {
	got := unreadable
	var u *unreadableError
	if errors.As(err, &u) {
		got += ": " + u.what
	}
	return &fault{check, got, succeeds, msg}
}

// lawFault is the failure of a law: the check that failed, and what the
// Linker and the model say of it. The check names the law.
func lawFault(check, got, want, format string, args ...any) *fault {
	return &fault{check, got, want, fmt.Sprintf(format, args...)}
}

func decodeAs[T any](a answer) (T, error) {
	var out T
	if err := json.Unmarshal(a.body, &out); err != nil {
		return out, fmt.Errorf("%s: %w", a.body, err)
	}
	return out, nil
}

func (d *driver) decodeRealm(a answer) (any, error) {
	o, err := decodeAs[realmOutput](a)
	return d.realmOf(o), err
}

func (d *driver) decodeRealms(a answer) (any, error) {
	o, err := decodeAs[realmListOutput](a)
	return d.entriesOf(o.Realms), err
}

func (d *driver) decodeTask(a answer) (any, error) {
	o, err := decodeAs[taskOutput](a)
	return d.taskOf(o), err
}

func (d *driver) decodeTasks(a answer) (any, error) {
	o, err := decodeAs[taskListOutput](a)
	return d.tasksOf(o.Tasks), err
}

func (d *driver) decodeRoot(a answer) (any, error) {
	o, err := decodeAs[rootAnswer](a)
	v := rootview{}
	if o.Realm != nil {
		v.Name = o.Realm.Name
		v.Task = d.hand(o.Realm.Task)
	}
	for _, e := range o.Services {
		var name string
		json.Unmarshal(e["service"], &name)
		// The fixture serves each name that a realm holds.
		if msg, ok := e["error"]; ok {
			return nil, &unreadableError{"reports the service " + name + " unavailable", fmt.Sprintf("GET / reports the service %s unavailable: %s", name, msg)}
		}
		v.Services = append(v.Services, name)
	}
	for _, i := range o.Images {
		v.Images = append(v.Images, i.Image+">"+i.Source)
	}
	for _, x := range o.Volumes {
		if o.Realm == nil {
			v.Volumes = append(v.Volumes, "source "+x.Source)
		} else {
			v.Volumes = append(v.Volumes, x.Name+" "+x.Path+" "+x.Mode)
		}
	}
	slices.Sort(v.Services)
	slices.Sort(v.Images)
	slices.Sort(v.Volumes)
	return v, err
}

func (d *driver) decodeRemoval(a answer) (any, error) {
	o, err := decodeAs[removeOutput](a)
	if err == nil && !o.Done {
		err = fmt.Errorf("the removal is not done: %s", a.body)
	}
	return removal{o.TasksStopped, o.TasksRemoved, o.Realms}, err
}

func (d *driver) decodeNothing(a answer) (any, error) {
	if strings.TrimSpace(string(a.body)) != "{}" {
		return nil, fmt.Errorf("answer %s, want {}", a.body)
	}
	return nil, nil
}

// build makes the request of o for the caller c, and runs the model on it.
func (d *driver) build(c *mTask, o op) request {
	var rq request
	below := c != nil
	switch o.kind {
	case opNew:
		name := parts[o.part%len(parts)]
		parent := ""
		if o.realm != 0 {
			// The name of the new realm holds the parent as a path, never as an
			// id: a parent that c cannot read by a name is a path that holds
			// nothing.
			parent = "zz"
			if ref, text := d.realmRef(c, o.realm, false); !ref.byID {
				parent = text
			}
			name = parent + "/" + name
			below = true
		}
		images := imagesOf(o.image, below)
		volumes := volumesOf(o.volume, below)
		r, code := d.m.newRealm(c, name, bindings[o.bind].to, images, volumes)
		rq.path, rq.code = realmSvc+"/New", code
		rq.body = bodyOf("name", quote(name), "bind", bindings[o.bind].json, "images", mapOrNone(images), "volumes", listOrNone(volumes))
		rq.decode = d.decodeRealm
		if code == "" {
			rq.want, _ = d.m.showRealm(c, realmRef{byID: true, obj: r})
			rq.learn = func(a answer) {
				out, _ := decodeAs[realmOutput](a)
				d.s.learn(out.ID, r.handle)
			}
		}
	case opBind:
		ref, text := d.realmRef(c, o.realm, o.realmID)
		// The target decides where the images come from, not the way that the
		// call spells it.
		if r := d.realmAt(o.realm); r != nil && r.up != nil {
			below = true
		}
		images := imagesOf(o.image, below)
		r, code := d.m.bind(c, ref, bindings[o.bind].to, images)
		rq.path, rq.code = realmSvc+"/Bind", code
		rq.body = bodyOf("realm", quote(text), "bind", bindings[o.bind].json, "images", mapOrNone(images))
		rq.decode = d.decodeRealm
		if code == "" {
			rq.want, _ = d.m.showRealm(c, realmRef{byID: true, obj: r})
		}
	case opSpawn:
		var ref *realmRef
		text := ""
		if o.realm != 0 {
			r, t := d.realmRef(c, o.realm, o.realmID)
			ref, text = &r, t
		}
		word, label := words[o.word%len(words)], labels[o.label%len(labels)]
		t, code := d.m.spawn(c, ref, label, word)
		rq.path, rq.code = taskSvc+"/Spawn", code
		rq.body = bodyOf("realm", quoteOrNone(text), "label", quoteOrNone(label), "image", quote(word))
		rq.decode = func(a answer) (any, error) { _, err := decodeAs[spawnOutput](a); return nil, err }
		if code == "" {
			rq.learn = func(a answer) {
				out, _ := decodeAs[spawnOutput](a)
				d.s.learn(out.ID, t.handle)
			}
		}
	case opRemoveRealm:
		ref, text := d.realmRef(c, o.realm, o.realmID)
		out, code := d.m.removeRealm(c, ref)
		rq.path, rq.code, rq.want = realmSvc+"/Remove", code, out
		rq.body = bodyOf("realm", quote(text))
		rq.decode = d.decodeRemoval
	case opRemoveTask:
		rref, rtext := d.realmArg(c, o)
		ref, text := d.taskRef(c, o.task, o.taskID, rref)
		rq.path, rq.code = taskSvc+"/Remove", d.m.removeTask(c, ref, rref)
		rq.body = bodyOf("task", quote(text), "realm", quoteOrNone(rtext))
		rq.decode = d.decodeNothing
	case opShowRealm:
		rq.path = realmSvc + "/Show"
		rq.decode = d.decodeRealm
		if o.realm == 0 && c != nil {
			rq.body = "{}"
			rq.want, rq.code = d.m.showSelf(c)
			break
		}
		ref, text := d.realmRef(c, o.realm, o.realmID)
		rq.body = bodyOf("realm", quote(text))
		rq.want, rq.code = d.m.showRealm(c, ref)
	case opListRealms:
		rq.path, rq.body, rq.decode = realmSvc+"/List", "{}", d.decodeRealms
		rq.want, rq.code = d.m.listRealms(c)
	case opShowTask:
		rref, rtext := d.realmArg(c, o)
		ref, text := d.taskRef(c, o.task, o.taskID, rref)
		rq.path, rq.decode = taskSvc+"/Show", d.decodeTask
		rq.body = bodyOf("task", quote(text), "realm", quoteOrNone(rtext))
		rq.want, rq.code = d.m.showTask(c, ref, rref)
	case opListTasks:
		rref, rtext := d.realmArg(c, o)
		rq.path, rq.decode = taskSvc+"/List", d.decodeTasks
		rq.body = bodyOf("realm", quoteOrNone(rtext))
		rq.want, rq.code = d.m.listTasks(c, rref)
	case opRoot:
		rq.path, rq.decode = "/", d.decodeRoot
		rq.want = d.m.root(c)
	}
	return rq
}

func quoteOrNone(s string) string {
	if s == "" {
		return ""
	}
	return quote(s)
}

func mapOrNone(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	return jsonMap(m)
}

func listOrNone(l []string) string {
	if len(l) == 0 {
		return ""
	}
	b, _ := json.Marshal(l)
	return string(b)
}

// errorCode reads the code of an answer that is no success.
func errorCode(a answer) (string, error) {
	if a.status == http.StatusOK {
		return "", fmt.Errorf("answer 200 %s, want an error", a.body)
	}
	var e service.Error
	if err := json.Unmarshal(a.body, &e); err != nil {
		return "", fmt.Errorf("answer %d %s: %w", a.status, a.body, err)
	}
	return e.Code, nil
}

// The outcomes of a call that a fault names, besides an error code.
const (
	succeeds   = "succeeds"
	unreadable = "answers what the driver cannot read"
	differs    = "answers what the model does not say"
)

// outcome is what an answer is: a success, or the code of its error.
func outcome(a answer) string {
	if a.status == http.StatusOK {
		return succeeds
	}
	if code, err := errorCode(a); err == nil {
		return code
	}
	return fmt.Sprintf("answers status %d with no code", a.status)
}

// A fault is a difference between the Linker and the model: the check that
// found it, and what each side said. A cut-down sequence fails as the original
// did only if it fails the same check with the same two outcomes.
type fault struct {
	check, got, want string
	msg              string
}

func (f *fault) Error() string { return f.msg }

// diffOf names the first field of got that differs from want, with both
// values, or returns "" for equal values.
func diffOf(got, want any) string {
	var walk func(path string, g, w reflect.Value) string
	walk = func(path string, g, w reflect.Value) string {
		switch g.Kind() {
		case reflect.Struct:
			for i := range g.NumField() {
				if d := walk(path+"."+g.Type().Field(i).Name, g.Field(i), w.Field(i)); d != "" {
					return d
				}
			}
			return ""
		case reflect.Slice:
			if g.Len() == w.Len() {
				for i := range g.Len() {
					if d := walk(fmt.Sprintf("%s[%d]", path, i), g.Index(i), w.Index(i)); d != "" {
						return d
					}
				}
				return ""
			}
		}
		if fmt.Sprint(g) == fmt.Sprint(w) {
			return ""
		}
		return fmt.Sprintf("%s is %v, the model says %v", path, g, w)
	}
	return walk("", reflect.ValueOf(got), reflect.ValueOf(want))
}

// showFault is the fault of a read of a realm whose answer a with the decoded
// got is not the one that the model says, or nil. msg describes the read.
func showFault(check string, a answer, decoded error, got, want any, msg string) error {
	switch {
	case a.status != http.StatusOK:
		return &fault{check, outcome(a), succeeds, msg}
	case decoded != nil:
		return &fault{check, unreadable, succeeds, msg}
	case !reflect.DeepEqual(got, want):
		return &fault{check, differs + ": " + diffOf(got, want), succeeds, msg}
	}
	return nil
}

// snapshot holds what each caller reads, as the Linker answers it, and what
// the Runner holds. GET / costs the Linker a description of each service, so a
// snapshot reads it only when a law compares it.
type snapshot struct {
	lists map[string][2]answer // by caller: realm List and task List
	root  map[string]answer    // by caller: GET /, or nil
	runs  map[string]runAnswer
}

// party is a caller: the host, whose task is nil, or a task that has a socket.
type party struct {
	key  string // "host", or the task's handle
	task *mTask
}

// callers lists the host, and then each task that has a socket in order of
// making. A check that visits the callers fails at the same caller each time
// that it runs, so a report names the same failure each time.
func (d *driver) callers() []party {
	out := []party{{"host", nil}}
	for _, t := range d.m.tasks {
		if t.callable() {
			out = append(out, party{t.handle, t})
		}
	}
	return out
}

func (d *driver) snapshot(root bool) (snapshot, error) {
	sn := snapshot{lists: map[string][2]answer{}}
	if root {
		sn.root = map[string]answer{}
	}
	for _, p := range d.callers() {
		key, c := p.key, p.task
		for i, path := range []string{realmSvc + "/List", taskSvc + "/List"} {
			a, err := d.s.call(c, path, "{}")
			if err != nil {
				return sn, fmt.Errorf("%s reads %s: %w", key, path, err)
			}
			l := sn.lists[key]
			l[i] = a
			sn.lists[key] = l
		}
		if root {
			a, err := d.s.call(c, "/", "")
			if err != nil {
				return sn, fmt.Errorf("%s reads /: %w", key, err)
			}
			sn.root[key] = a
		}
	}
	d.s.fr.mu.Lock()
	sn.runs = maps.Clone(d.s.fr.runs)
	d.s.fr.mu.Unlock()
	return sn, nil
}

func sameAnswer(a, b answer) bool { return a.status == b.status && bytes.Equal(a.body, b.body) }

// readsDiffer returns the first read that differs between two snapshots as a
// fault of the law, or nil. It compares GET / when both hold it. The check is
// "reads PATH", and its outcomes are the later answer and the earlier one.
func readsDiffer(law string, a, b snapshot) *fault {
	changed := func(path, key string, x, y answer) *fault {
		return lawFault(law+": reads "+path, outcome(y), outcome(x), "%s read\n  %d %s\nand then\n  %d %s", key, x.status, x.body, y.status, y.body)
	}
	if !maps.EqualFunc(a.lists, b.lists, func(x, y [2]answer) bool { return sameAnswer(x[0], y[0]) && sameAnswer(x[1], y[1]) }) {
		for _, key := range slices.Sorted(maps.Keys(a.lists)) {
			x, y := a.lists[key], b.lists[key]
			for i, path := range []string{realmSvc + "/List", taskSvc + "/List"} {
				if !sameAnswer(x[i], y[i]) {
					return changed(path, key, x[i], y[i])
				}
			}
		}
		return lawFault(law+": the callers", "other callers", "the same callers", "the callers differ")
	}
	if a.root != nil && b.root != nil {
		for _, key := range slices.Sorted(maps.Keys(a.root)) {
			if x, y := a.root[key], b.root[key]; !sameAnswer(x, y) {
				return changed("GET /", key, x, y)
			}
		}
	}
	return nil
}

// settle waits for the Linker to finish what an end or a removal started.
// taskBinds and taskRemovals count the calls of a task that the Linker
// accepted, so that a search can show that it reached them.
// taskAdds counts the accepted Binds of a task that add a name and an image.
var taskBinds, taskAdds, taskRemovals atomic.Int64

func (d *driver) settle() { d.s.l.cascade.Wait() }

// step runs one op in the model and, with a Linker, in the Linker.
func (d *driver) step(o op) error {
	// An end and a restart are events of the Runner and of the host, with no
	// caller: they read no index of a task that calls.
	switch o.kind {
	case opEnd:
		if o.task < 1 || o.task > len(d.m.tasks) || d.m.tasks[o.task-1].state != stateRunning || d.m.tasks[o.task-1].gone {
			return nil
		}
		t := d.m.tasks[o.task-1]
		d.m.end(t)
		if d.s == nil {
			return nil
		}
		zero := 0
		endRun(d.s.fr, d.s.id[t.handle], "exited", &zero)
		if err := d.s.l.reconcile(context.Background()); err != nil {
			return fmt.Errorf("reconcile: %w", err)
		}
		d.settle()
		return d.after(true, nil)
	case opRestart:
		if d.s == nil {
			return nil
		}
		prev, err := d.snapshot(true)
		if err != nil {
			return err
		}
		if err := d.s.restart(); err != nil {
			return fmt.Errorf("restart: %w", err)
		}
		return d.after(true, func(cur snapshot) error { return d.lawRestartIsInvisible(prev, cur) })
	}
	c, ok := d.caller(o.by)
	if !ok {
		return nil
	}
	if d.s == nil {
		if c == nil || c.callable() {
			d.build(c, o)
		}
		return nil
	}
	if c != nil && !c.callable() {
		// A task whose socket is gone cannot connect.
		prev, err := d.snapshot(true)
		if err != nil {
			return err
		}
		if a, err := d.s.call(c, "/", ""); err == nil {
			return fmt.Errorf("the task %s has no socket, and GET / answered %d %s", c.handle, a.status, a.body)
		}
		return d.after(true, func(cur snapshot) error { return d.lawRefusalChangesNothing(prev, cur) })
	}
	before := liveSet(d.m)
	prev := d.s.cur
	var rr *mRealm
	var rt *mTask
	switch o.kind {
	case opRemoveRealm:
		ref, _ := d.realmRef(c, o.realm, o.realmID)
		rr = d.m.findRealm(c, ref)
	case opRemoveTask:
		rref, _ := d.realmArg(c, o)
		ref, _ := d.taskRef(c, o.task, o.taskID, rref)
		rt, _ = d.m.findTask(c, ref, rref, true)
	}
	var bound *mRealm
	var names, images int
	if o.kind == opBind {
		ref, _ := d.realmRef(c, o.realm, o.realmID)
		if bound = d.m.findRealm(c, ref); bound != nil {
			names, images = len(bound.names), len(bound.images)
		}
	}
	rq := d.build(c, o)
	refused := rq.code != ""
	if refused {
		// The model refuses, and changed nothing: read what a refusal must
		// leave as it is.
		var err error
		if prev, err = d.snapshot(true); err != nil {
			return err
		}
	}
	a, err := d.s.call(c, rq.path, rq.body)
	if err != nil {
		return fmt.Errorf("%s %s: %w", rq.path, rq.body, err)
	}
	if refused {
		if got := outcome(a); got != rq.code {
			return &fault{rq.path, got, rq.code, fmt.Sprintf("%s %s: the Linker answers %d %s, the model says %s", rq.path, rq.body, a.status, a.body, rq.code)}
		}
	} else {
		if a.status != http.StatusOK {
			return &fault{rq.path, outcome(a), succeeds, fmt.Sprintf("%s %s: the Linker answers %d %s, the model says it succeeds", rq.path, rq.body, a.status, a.body)}
		}
		if rq.learn != nil {
			rq.learn(a)
		}
		got, err := rq.decode(a)
		if err != nil {
			return unreadableFault(rq.path, err, fmt.Sprintf("%s %s: %v", rq.path, rq.body, err))
		}
		if !reflect.DeepEqual(got, rq.want) {
			return &fault{rq.path, differs + ": " + diffOf(got, rq.want), succeeds, fmt.Sprintf("%s %s: the Linker answers\n  %+v\nthe model says\n  %+v", rq.path, rq.body, got, rq.want)}
		}
	}
	d.settle()
	if c != nil && !refused {
		switch o.kind {
		case opBind:
			taskBinds.Add(1)
			if len(bound.names) > names && len(bound.images) > images {
				taskAdds.Add(1)
			}
		case opRemoveTask:
			taskRemovals.Add(1)
		}
	}
	switch {
	case refused:
		return d.after(true, func(cur snapshot) error { return d.lawRefusalChangesNothing(prev, cur) })
	case o.kind == opRemoveRealm || o.kind == opRemoveTask:
		return d.after(true, func(cur snapshot) error { return d.lawRemovalTakesTheSubtree(rr, rt, prev, before) })
	}
	return d.after(true, nil)
}

// after reads the Linker and keeps the reads. It holds law, if any, and then
// compares the reads with the model, so that a law of a step names itself
// before the comparison does.
func (d *driver) after(root bool, law func(snapshot) error) error {
	sn, err := d.snapshot(root)
	if err != nil {
		return err
	}
	d.s.cur = sn
	if law != nil {
		if err := law(sn); err != nil {
			return err
		}
	}
	return d.agree(sn)
}

// agree compares what each caller read with what the model says that it
// reads.
func (d *driver) agree(sn snapshot) error {
	for _, p := range d.callers() {
		key, c := p.key, p.task
		reads := []struct {
			path   string
			a      answer
			decode func(answer) (any, error)
			want   func() (any, string)
		}{
			{realmSvc + "/List", sn.lists[key][0], d.decodeRealms, func() (any, string) { return d.m.listRealms(c) }},
			{taskSvc + "/List", sn.lists[key][1], d.decodeTasks, func() (any, string) { return d.m.listTasks(c, nil) }},
		}
		if sn.root != nil {
			reads = append(reads, struct {
				path   string
				a      answer
				decode func(answer) (any, error)
				want   func() (any, string)
			}{"/", sn.root[key], d.decodeRoot, func() (any, string) { return d.m.root(c), "" }})
		}
		for _, r := range reads {
			want, code := r.want()
			check := "reads " + r.path
			if code != "" {
				if got := outcome(r.a); got != code {
					return &fault{check, got, code, fmt.Sprintf("%s reads %s: the Linker answers %d %s, the model says %s", key, r.path, r.a.status, r.a.body, code)}
				}
				continue
			}
			if r.a.status != http.StatusOK {
				return &fault{check, outcome(r.a), succeeds, fmt.Sprintf("%s reads %s: the Linker answers %d %s, the model says it succeeds", key, r.path, r.a.status, r.a.body)}
			}
			got, err := r.decode(r.a)
			if err != nil {
				return unreadableFault(check, err, fmt.Sprintf("%s reads %s: %v", key, r.path, err))
			}
			if err := d.lawScope(key, c, got); err != nil {
				return err
			}
			if !reflect.DeepEqual(got, want) {
				return &fault{check, differs + ": " + diffOf(got, want), succeeds, fmt.Sprintf("%s reads %s: the Linker answers\n  %+v\nthe model says\n  %+v", key, r.path, got, want)}
			}
		}
	}
	return nil
}

// lawResolvesThroughSource: a realm below holds only what its source held
// when it got it. Each name and each image word of a realm resolves through
// its source: in the model, and in the Linker's answers for the realm and for
// its source, which give the host's name and the full name.
func (d *driver) lawResolvesThroughSource(views map[string]rview) error {
	for _, r := range d.m.live() {
		if r.up == nil {
			continue
		}
		up, ok := views[r.up.handle]
		if !ok {
			return lawFault("lawResolvesThroughSource: the source of a realm", "gone", "held", "%s is below %s, which is gone", r.key, r.up.key)
		}
		for _, n := range slices.Sorted(maps.Keys(r.names)) {
			s := r.names[n]
			if !d.m.sourceHolds(r.up, s) {
				return lawFault("lawResolvesThroughSource: the source of a name", "the source holds no "+s, "the source holds "+s, "the model holds %s as %s in %s, and the source %s holds no %s", n, s, r.key, r.up.key, s)
			}
			if got, want := toOf(views[r.handle].Names, n), toOf(up.Names, s); got != want || got == "" {
				return lawFault("lawResolvesThroughSource: a name leads through its source", fmt.Sprintf("%q", got), fmt.Sprintf("%q", want), "%s holds %s, which leads to %q; its source %s holds %s, which leads to %q", r.key, n, got, r.up.key, s, want)
			}
		}
		for _, w := range slices.Sorted(maps.Keys(r.given)) {
			g := r.given[w]
			if got, want := toOf(views[r.handle].Images, w), toOf(up.Images, g); got != want || got == "" {
				return lawFault("lawResolvesThroughSource: an image leads through its source", fmt.Sprintf("%q", got), fmt.Sprintf("%q", want), "%s holds the image %s, which leads to %q; its source %s holds %s, which leads to %q", r.key, w, got, r.up.key, g, want)
			}
		}
	}
	return nil
}

// reachesSource: each name that a task holds, and that leads to the stand-in
// service of the host, reaches that service when the task calls it.
func (d *driver) reachesSource() error {
	for _, p := range d.callers() {
		key, c := p.key, p.task
		if c == nil {
			continue
		}
		for _, n := range slices.Sorted(maps.Keys(c.realm.names)) {
			if c.realm.lead(n, nil) != serviceA {
				continue
			}
			// A POST reaches the stand-in itself, which names itself in its answer;
			// the answer to a GET is a description that carries the name that
			// the task used.
			a, err := d.s.call(c, "/"+n, "{}")
			if err != nil {
				return err
			}
			if err := reached(key, n, a); err != nil {
				return err
			}
		}
	}
	return nil
}

// reached holds the answer a of a call of the name n to the stand-in. The
// stand-in names the path that it got: the host's name, not the task's alias.
func reached(key, n string, a answer) error {
	var got struct{ Service, Path string }
	json.Unmarshal(a.body, &got)
	if a.status == http.StatusOK && got.Service == serviceA && got.Path == "/"+serviceA {
		return nil
	}
	return lawFault("lawResolvesThroughSource: a task calls "+serviceA,
		fmt.Sprintf("%d, service %q, path %q", a.status, got.Service, got.Path),
		fmt.Sprintf("%d, service %q, path %q", http.StatusOK, serviceA, "/"+serviceA),
		"%s calls %s, which the model leads to %s, and gets %d %s", key, n, serviceA, a.status, a.body)
}

// toOf finds the entry "name>to" of name in a list.
func toOf(entries []string, name string) string {
	for _, e := range entries {
		if n, to, _ := strings.Cut(e, ">"); n == name {
			return to
		}
	}
	return ""
}

// lawScope: a caller sees and acts only on what is below it. Each object in
// its answers is in its scope by the model.
func (d *driver) lawScope(key string, c *mTask, got any) error {
	switch v := got.(type) {
	case []lentry:
		for _, e := range v {
			if r := d.realmOfHandle(e.ID); r == nil || r.gone || !r.below(realmOf(c)) {
				return lawFault("lawScope: a caller sees a realm", "outside its scope", "in its scope", "%s sees the realm %s, which is not below it", key, e.ID)
			}
		}
	case []tview:
		for _, e := range v {
			if t := d.taskOfHandle(e.ID); t == nil || !d.m.sees(c, t) {
				return lawFault("lawScope: a caller sees a task", "outside its scope", "in its scope", "%s sees the task %s, which is not in its scope", key, e.ID)
			}
		}
	}
	return nil
}

func (d *driver) realmOfHandle(h string) *mRealm {
	for _, r := range d.m.realms {
		if r.handle == h {
			return r
		}
	}
	return nil
}

func (d *driver) taskOfHandle(h string) *mTask {
	for _, t := range d.m.tasks {
		if t.handle == h {
			return t
		}
	}
	return nil
}

// lawScopeOfActs: a call on an object outside the scope, or outside the
// authority of the caller, gets the same code as the same call on one that
// does not exist. It holds for each caller, each realm and each task that the
// sequence made, gone or not, for Show, Remove and Bind. A caller has no name
// for an object outside its scope: the id is the one reference that it can
// write.
func (d *driver) lawScopeOfActs() error {
	const bound = `["` + TaskService + `"]`
	for _, p := range d.callers() {
		key, c := p.key, p.task
		for _, r := range d.m.realms {
			if !r.gone && r.below(realmOf(c)) && d.m.holds(c, RealmService) {
				continue
			}
			id := d.s.id[r.handle]
			for _, act := range []struct{ path, rest string }{
				{realmSvc + "/Show", ""},
				{realmSvc + "/Remove", ""},
				{realmSvc + "/Bind", `,"bind":` + bound},
			} {
				if err := d.sameAsMissing(key, c, act.path, "realm", id, act.rest); err != nil {
					return err
				}
			}
		}
		for _, t := range d.m.tasks {
			id := d.s.id[t.handle]
			if !d.m.sees(c, t) {
				if err := d.sameAsMissing(key, c, taskSvc+"/Show", "task", id, ""); err != nil {
					return err
				}
			}
			if !d.m.mayStop(c, t) {
				if err := d.sameAsMissing(key, c, taskSvc+"/Remove", "task", id, ""); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (d *driver) sameAsMissing(key string, c *mTask, path, member, ref, rest string) error {
	body := func(id string) string { return "{" + quote(member) + ":" + quote(id) + rest + "}" }
	a, err := d.s.call(c, path, body(ref))
	if err != nil {
		return err
	}
	b, err := d.s.call(c, path, body("zzzzzzzz"))
	if err != nil {
		return err
	}
	ca, ea := errorCode(a)
	cb, eb := errorCode(b)
	if ea != nil || eb != nil || ca != cb || a.status != b.status {
		return lawFault("lawScope: "+path+" on a "+member+" outside the scope", outcome(a), outcome(b), "%s calls %s on %s, outside its scope or its authority, and gets %d %s; on an object that does not exist it gets %d %s", key, path, ref, a.status, a.body, b.status, b.body)
	}
	return nil
}

// lawRestartIsInvisible: a restart changes nothing that a caller can read.
func (d *driver) lawRestartIsInvisible(before, after snapshot) error {
	if f := readsDiffer("lawRestartIsInvisible", before, after); f != nil {
		f.msg = "lawRestartIsInvisible: across a restart, " + f.msg
		return f
	}
	return nil
}

// lawRefusalChangesNothing: after an answer with an error, what each caller
// reads and what the Runner holds are what they were before the call.
func (d *driver) lawRefusalChangesNothing(before, after snapshot) error {
	if f := readsDiffer("lawRefusalChangesNothing", before, after); f != nil {
		f.msg = "lawRefusalChangesNothing: across a refused call, " + f.msg
		return f
	}
	if !reflect.DeepEqual(before.runs, after.runs) {
		return lawFault("lawRefusalChangesNothing: the Runner", fmt.Sprintf("%d runs", len(after.runs)), fmt.Sprintf("%d runs", len(before.runs)), "lawRefusalChangesNothing: the Runner held %v before a refused call and holds %v after", slices.Sorted(maps.Keys(before.runs)), slices.Sorted(maps.Keys(after.runs)))
	}
	return nil
}

// live is what the model holds alive, by handle.
type live struct {
	realms, tasks map[string]bool
}

func newLive() live { return live{map[string]bool{}, map[string]bool{}} }

func liveSet(m *model) live {
	l := newLive()
	for _, r := range m.live() {
		l.realms[r.handle] = true
	}
	for _, t := range m.tasks {
		if !t.gone {
			l.tasks[t.handle] = true
		}
	}
	return l
}

// minus returns what l holds and x does not.
func (l live) minus(x live) live {
	out := newLive()
	for h := range l.realms {
		if !x.realms[h] {
			out.realms[h] = true
		}
	}
	for h := range l.tasks {
		if !x.tasks[h] {
			out.tasks[h] = true
		}
	}
	return out
}

func (l live) counts() string {
	return fmt.Sprintf("%d realms, %d tasks", len(l.realms), len(l.tasks))
}

func (l live) String() string {
	return fmt.Sprintf("realms %v, tasks %v", slices.Sorted(maps.Keys(l.realms)), slices.Sorted(maps.Keys(l.tasks)))
}

// hostLive reads what the host lists.
func (d *driver) hostLive() (live, error) {
	out := newLive()
	a, err := d.s.call(nil, realmSvc+"/List", "{}")
	if err != nil {
		return out, err
	}
	rs, err := decodeAs[realmListOutput](a)
	if err != nil {
		return out, err
	}
	for _, e := range rs.Realms {
		out.realms[d.s.hand(e.ID)] = true
	}
	a, err = d.s.call(nil, taskSvc+"/List", "{}")
	if err != nil {
		return out, err
	}
	ts, err := decodeAs[taskListOutput](a)
	if err != nil {
		return out, err
	}
	for _, t := range ts.Tasks {
		out.tasks[d.s.hand(t.ID)] = true
	}
	return out, nil
}

// lawRemovalTakesTheSubtree: a removal takes the realm and what is below it,
// and nothing else. It holds in the model, in the host's answers and in the
// Runner. A removal of a task takes the task and the tasks that it ran with no
// realm named. rr or rt is the object that the call named.
func (d *driver) lawRemovalTakesTheSubtree(rr *mRealm, rt *mTask, prev snapshot, before live) error {
	after := liveSet(d.m)
	taken := before.minus(after)
	// The subtree, from the keys of the realms and the chains of the tasks, and
	// not from the model's own removal.
	want := newLive()
	for _, r := range d.m.realms {
		if rr != nil && (r == rr || r.below(rr)) && before.realms[r.handle] {
			want.realms[r.handle] = true
		}
	}
	for _, t := range d.m.tasks {
		if before.tasks[t.handle] && (rt != nil && (t == rt || t.under(rt)) || rr != nil && want.realms[t.realm.handle]) {
			want.tasks[t.handle] = true
		}
	}
	if !reflect.DeepEqual(taken, want) {
		return lawFault("lawRemovalTakesTheSubtree: the model's removal", taken.counts(), want.counts(), "lawRemovalTakesTheSubtree: the model took %v, and the subtree is %v", taken, want)
	}
	got, err := d.hostLive()
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(got, after) {
		return lawFault("lawRemovalTakesTheSubtree: the host's list", got.counts(), after.counts(), "lawRemovalTakesTheSubtree: the host lists %v, and the removal left %v", got, after)
	}
	keep := maps.Clone(prev.runs)
	for h := range taken.realms {
		delete(keep, d.s.id[h])
	}
	for h := range taken.tasks {
		delete(keep, d.s.id[h])
	}
	if !reflect.DeepEqual(keep, d.s.cur.runs) {
		return lawFault("lawRemovalTakesTheSubtree: the Runner", fmt.Sprintf("%d runs", len(d.s.cur.runs)), fmt.Sprintf("%d runs", len(keep)), "lawRemovalTakesTheSubtree: the Runner held %v, the removal took %v, and the Runner holds %v", slices.Sorted(maps.Keys(prev.runs)), taken, slices.Sorted(maps.Keys(d.s.cur.runs)))
	}
	return nil
}

// finish holds the laws that cost a call for each object, at the end of a
// sequence: what each caller reads of GET / and of each realm that it made,
// and the laws of the source and of the scope.
func (d *driver) finish() error {
	if err := d.after(true, nil); err != nil {
		return err
	}
	views := map[string]rview{}
	for _, r := range d.m.live() {
		a, err := d.s.call(nil, realmSvc+"/Show", bodyOf("realm", quote(d.s.id[r.handle])))
		if err != nil {
			return err
		}
		got, err := d.decodeRealm(a)
		if err := showFault("the host shows a realm", a, err, nil, nil, fmt.Sprintf("the host shows %s: the Linker answers %d %s (%v)", r.key, a.status, a.body, err)); err != nil {
			return err
		}
		views[r.handle] = got.(rview)
	}
	if err := d.lawResolvesThroughSource(views); err != nil {
		return err
	}
	if err := d.reachesSource(); err != nil {
		return err
	}
	if err := d.lawScopeOfActs(); err != nil {
		return err
	}
	for _, r := range d.m.live() {
		want, _ := d.m.showRealm(nil, realmRef{byID: true, obj: r})
		if err := showFault("the host shows a realm", answer{status: http.StatusOK}, nil, views[r.handle], want, fmt.Sprintf("the host shows %s: the Linker answers\n  %+v\nthe model says\n  %+v", r.key, views[r.handle], want)); err != nil {
			return err
		}
	}
	for _, p := range d.callers() {
		key, c := p.key, p.task
		if c == nil || !d.m.holds(c, RealmService) {
			continue
		}
		self, _ := d.m.showSelf(c)
		a, err := d.s.call(c, realmSvc+"/Show", "{}")
		if err != nil {
			return err
		}
		got, err := d.decodeRealm(a)
		if err := showFault("a task shows its own realm", a, err, got, self, fmt.Sprintf("%s shows its own realm: the Linker answers %d %s, the model says %+v (%v)", key, a.status, a.body, self, err)); err != nil {
			return err
		}
		for _, r := range d.m.live() {
			if !r.below(c.realm) {
				continue
			}
			want, _ := d.m.showRealm(c, realmRef{byID: true, obj: r})
			a, err := d.s.call(c, realmSvc+"/Show", bodyOf("realm", quote(d.s.id[r.handle])))
			if err != nil {
				return err
			}
			got, err := d.decodeRealm(a)
			if err := showFault("a task shows a realm below it", a, err, got, want, fmt.Sprintf("%s shows %s: the Linker answers %d %s, the model says %+v (%v)", key, r.key, a.status, a.body, want, err)); err != nil {
				return err
			}
		}
	}
	return nil
}

// run gives ops to the Linker and the model, and returns the first
// difference, or a failure of one of the laws.
func run(ops []op) (err error) {
	d, err := newDriver(true)
	if err != nil {
		return err
	}
	defer d.close()
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("panic: %v", p)
		}
	}()
	if d.s.cur, err = d.snapshot(false); err != nil {
		return err
	}
	for i, o := range ops {
		if err := d.step(o); err != nil {
			return fmt.Errorf("step %d, %v: %w", i, o, err)
		}
	}
	return d.finish()
}

// cutDown reduces ops to a sequence that still fails, by removing chunks of
// the steps (ddmin), and then looks, in order of size, at the subsequences of
// ops that are shorter than the cut. fails reports the same failure that ops
// gave. The empty sequence is a candidate.
func cutDown(ops []op, fails func([]op) bool) []op {
	if fails(nil) {
		return nil
	}
	whole := ops
	for n := 2; len(ops) >= 2; {
		size := (len(ops) + n - 1) / n
		reduced := false
		for start := 0; start < len(ops); start += size {
			rest := slices.Concat(ops[:start], ops[min(start+size, len(ops)):])
			if fails(rest) {
				ops, n, reduced = rest, max(n-1, 2), true
				break
			}
		}
		if !reduced {
			if n >= len(ops) {
				break
			}
			n = min(n*2, len(ops))
		}
	}
	// A sequence that no single removal shortens is not always the shortest:
	// look at the shorter subsequences of the whole sequence, in order of size
	// and then in order of position, until the budget is spent. A size that
	// the budget cannot cover is still tried from its first candidate: a
	// reproducer of that size that starts early is found, and one that starts
	// late is not.
	budget := maxSearch
	for size := 1; size < len(ops) && budget > 0; size++ {
		if sub := subsequence(whole, size, fails, &budget); sub != nil {
			return sub
		}
	}
	return ops
}

// maxSearch is the number of candidates that cutDown runs after ddmin. It is
// more than the 17901 subsequences of up to four steps of the longest sequence
// that a seed draws, 26 steps, so that a reproducer of four steps or fewer is
// found wherever it lies, and a reproducer of five steps is found when it
// starts among the first candidates of its size. A larger bound costs a run of
// the Linker for each candidate, and a failing search pays it.
const maxSearch = 25000

// subsequence returns the first subsequence of ops with size steps that fails,
// or nil. It runs at most *budget candidates, and takes each from *budget.
func subsequence(ops []op, size int, fails func([]op) bool, budget *int) []op {
	var walk func(from int, sub []op) []op
	walk = func(from int, sub []op) []op {
		if len(sub) == size {
			if *budget <= 0 {
				return nil
			}
			*budget--
			if fails(sub) {
				return slices.Clone(sub)
			}
			return nil
		}
		for i := from; i <= len(ops)-(size-len(sub)) && *budget > 0; i++ {
			if got := walk(i+1, append(sub, ops[i])); got != nil {
				return got
			}
		}
		return nil
	}
	return walk(0, nil)
}

var lawName = regexp.MustCompile(`law[A-Za-z]+`)

// signature names the failure of err, so that a cut-down sequence has to fail
// as the original did: by the same law, or by the same check with the same
// outcomes of the Linker and of the model.
func signature(err error) string {
	var f *fault
	msg := err.Error()
	switch {
	case errors.As(err, &f):
		return fmt.Sprintf("%s: the Linker %s, the model %s", f.check, f.got, f.want)
	case lawName.MatchString(msg):
		return lawName.FindString(msg)
	case strings.Contains(msg, "panic:"):
		return "panic"
	}
	return "another failure"
}

func failure(t *testing.T, label string, ops []op, err error) {
	t.Helper()
	sig := signature(err)
	cut := cutDown(ops, func(o []op) bool { e := run(o); return e != nil && signature(e) == sig })
	t.Fatalf("%s\nthe sequence of %d steps, cut down to %d:\n%s\nit failed with: %v\nthe cut sequence fails with: %v", label, len(ops), len(cut), source(cut), err, run(cut))
}

// tiny is the alphabet of the search over every sequence: 8 steps, so 584
// sequences of 3 steps or fewer. A longer bound costs more than the race
// detector allows. A realm of the
// alphabet holds both services and an image; the first realm that a sequence
// makes is the realm of the steps that name realm 1, and the first task, task
// 1. A step may name an object that the sequence has not made, and then it
// names one that does not exist. The calls that only read are left to the
// comparison after each step, and the calls of a task to the random search.
var tiny = []op{
	{kind: opNew, bind: 1, image: 1},
	{kind: opNew, realm: 1, bind: 1, image: 1},
	{kind: opBind, realm: 1, bind: 4, image: 3},
	{kind: opSpawn, realm: 1, label: 1},
	{kind: opEnd, task: 1},
	{kind: opRemoveRealm, realm: 1},
	{kind: opRemoveTask, task: 1, taskID: true},
	{kind: opRestart},
}

// everySequence runs yield on each sequence of the alphabet of length 1 to n:
// every one, and no sequence left out because of what an earlier step did.
// A step that names an object that the sequence did not make names one that
// does not exist, and a step that ends a task that does not run changes
// nothing, and both are in the search.
func everySequence(alphabet []op, n int, yield func([]op)) {
	var walk func(prefix []op)
	walk = func(prefix []op) {
		for _, o := range alphabet {
			next := append(slices.Clone(prefix), o)
			yield(next)
			if len(next) < n {
				walk(next)
			}
		}
	}
	walk(nil)
}

// searchAll runs try on each of n inputs on a few goroutines, and returns the
// lowest input that fails. Each run has a Linker of its own.
func searchAll(n int, try func(i int) error) (int, error) {
	var mu sync.Mutex
	next, worst := 0, n
	var worstErr error
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				i := next
				next++
				skip := i >= worst
				mu.Unlock()
				if skip {
					return
				}
				if err := try(i); err != nil {
					mu.Lock()
					if i < worst {
						worst, worstErr = i, err
					}
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	return worst, worstErr
}

// tinyLength is the greatest length of a sequence of the search over every
// sequence of tiny.
const tinyLength = 3

// A search over the sequences of an alphabet covers each of them: the one-step
// End, which ends no task, and the sequences that name what no step made.
func TestEverySequenceOfTheAlphabetIsInTheSearch(t *testing.T) {
	end := op{kind: opEnd, task: 1}
	alphabet := []op{{kind: opNew}, {kind: opSpawn}, end}
	var all [][]op
	everySequence(alphabet, 3, func(ops []op) { all = append(all, ops) })
	if len(all) != 3+9+27 {
		t.Errorf("%d sequences of 3 steps or fewer of an alphabet of 3, want %d", len(all), 3+9+27)
	}
	if !slices.ContainsFunc(all, func(ops []op) bool { return len(ops) == 1 && ops[0] == end }) {
		t.Errorf("the search has no sequence of the End alone")
	}
}

func TestTheLinkerAgreesWithTheModelOnEverySmallSequence(t *testing.T) {
	var all [][]op
	everySequence(tiny, tinyLength, func(ops []op) { all = append(all, ops) })
	want := 0
	for k, n := 1, 1; k <= tinyLength; k++ {
		n *= len(tiny)
		want += n
	}
	if len(all) != want {
		t.Fatalf("%d sequences of %d steps or fewer of an alphabet of %d, want %d", len(all), tinyLength, len(tiny), want)
	}
	if i, err := searchAll(len(all), func(i int) error { return run(all[i]) }); err != nil {
		failure(t, "every sequence", all[i], err)
	}
	t.Logf("%d sequences", len(all))
}

// draw makes one op of the random search from the whole alphabet. It reads
// the model, so that most steps name what the sequence has made and what the
// caller may act on: a step that names something else, or nothing, is one in
// ten.
func draw(r *rand.Rand, m *model) op {
	pick := r.IntN
	var o op
	var c *mTask
	if pick(2) == 1 && len(m.tasks) > 0 {
		o.by = 1 + pick(len(m.tasks))
		if pick(10) > 0 {
			var ok []int
			for i, t := range m.tasks {
				if t.callable() {
					ok = append(ok, i+1)
				}
			}
			if len(ok) > 0 {
				o.by = ok[pick(len(ok))]
			}
		}
		c = m.tasks[o.by-1]
	}
	// among returns an index from the candidates, or one that names nothing.
	among := func(n int, fit func(i int) bool) int {
		var ok []int
		for i := 1; i <= n; i++ {
			if fit(i) {
				ok = append(ok, i)
			}
		}
		if len(ok) > 0 && pick(10) > 0 {
			return ok[pick(len(ok))]
		}
		if pick(2) == 0 {
			return missing
		}
		return 1 + pick(n+1)
	}
	anyRealm := func() int {
		return among(len(m.realms), func(i int) bool {
			return !m.realms[i-1].gone && m.realms[i-1].below(realmOf(c)) && m.holds(c, RealmService)
		})
	}
	o.taskID, o.realmID = pick(10) < 7, pick(4) == 0
	o.part, o.bind, o.image = pick(len(parts)), 1, 1
	if pick(3) == 0 {
		o.bind, o.image = pick(len(bindings)), pick(len(imageSets))
	}
	if pick(5) == 0 {
		o.bind = []int{5, 6, 8}[pick(3)]
	}
	if pick(5) == 0 {
		o.volume = pick(len(volumeSets))
	}
	o.label, o.word = pick(len(labels)), pick(2)
	if pick(6) == 0 {
		o.word = pick(len(words))
	}
	k := pick(100)
	if c != nil && pick(2) == 0 {
		// A task makes realms, binds them, runs tasks, and removes the tasks
		// that it ran: the calls that the host does not make.
		k = []int{0, 30, 40, 40, 60, 75, 75}[pick(7)]
	}
	switch {
	case k < 24:
		o.kind = opNew
		if pick(2) == 0 {
			o.realm = anyRealm()
		}
	case k < 34:
		o.kind = opBind
		o.realm = anyRealm()
		o.bind = 1 + pick(len(bindings)-1)
		if pick(4) > 0 {
			o.bind = 1 + pick(4)
		}
	case k < 54:
		o.kind = opSpawn
		if c == nil || pick(3) == 0 {
			o.realm = anyRealm()
		}
	case k < 68:
		o.kind = opEnd
		o.task = among(len(m.tasks), func(i int) bool { return m.tasks[i-1].state == stateRunning && !m.tasks[i-1].gone })
	case k < 72:
		o.kind = opRemoveRealm
		o.realm = anyRealm()
	case k < 82:
		o.kind = opRemoveTask
		o.task = among(len(m.tasks), func(i int) bool {
			return m.mayStop(c, m.tasks[i-1]) && m.tasks[i-1].state != stateRunning
		})
		if t := m.taskAt(o.task); t != nil && t.above == nil && pick(10) > 0 {
			o.realm = 0
			for i, x := range m.realms {
				if x == t.realm && !x.gone && x.below(realmOf(c)) && pick(2) == 0 {
					o.realm = i + 1
				}
			}
		}
	case k < 86:
		o.kind = opShowRealm
		o.realm = anyRealm()
	case k < 88:
		o.kind = opListRealms
	case k < 92:
		o.kind = opShowTask
		o.task = among(len(m.tasks), func(i int) bool { return m.sees(c, m.tasks[i-1]) })
	case k < 95:
		o.kind = opListTasks
		if pick(2) == 0 {
			o.realm = anyRealm()
		}
	case k < 96:
		o.kind = opRoot
	default:
		o.kind = opRestart
	}
	return o.tidy()
}

func (m *model) taskAt(i int) *mTask {
	if i >= 1 && i <= len(m.tasks) {
		return m.tasks[i-1]
	}
	return nil
}

// tidy clears the members that the kind of o does not read, so that a
// sequence reads as what it does. An end and a restart have no caller.
func (o op) tidy() op {
	t := op{kind: o.kind, by: o.by}
	switch o.kind {
	case opNew:
		t.realm, t.realmID, t.part, t.bind, t.image, t.volume = o.realm, false, o.part, o.bind, o.image, o.volume
	case opBind:
		t.realm, t.realmID, t.bind, t.image = o.realm, o.realmID, o.bind, o.image
	case opSpawn:
		t.realm, t.realmID, t.label, t.word = o.realm, o.realmID, o.label, o.word
	case opEnd:
		t.by, t.task = 0, o.task
	case opRestart:
		t.by = 0
	case opRemoveRealm, opShowRealm:
		t.realm, t.realmID = o.realm, o.realmID
	case opRemoveTask, opShowTask:
		t.task, t.taskID, t.realm, t.realmID = o.task, o.taskID, o.realm, o.realmID
	case opListTasks:
		t.realm, t.realmID = o.realm, o.realmID
	}
	return t
}

// opening is the start of the random sequence of a seed, so that the steps
// after it reach something. Most sequences begin by making a realm that holds
// both services, and a task in it. Each third realm holds an alias of a
// service. Below such a realm, a chain of two realms below it holds an alias
// of the alias, and each hop renames: the first realm calls the service
// test.A, which the host's realm calls x, and the second calls it x again.
// A task runs in each, so that a task calls the stand-in service through one
// binding, two and three. The first realm holds two
// images, and its task makes a realm below it and binds to it a name and an
// image that it lacks. It also runs a task of its own, which ends, and removes
// it.
func opening(seed int) []op {
	if seed%4 == 0 {
		return nil
	}
	ops := []op{
		{kind: opNew, bind: 1 + 7*(seed%3/2), image: 1},
		{kind: opSpawn, realm: 1},
	}
	if seed%3 == 2 {
		ops[0].image = 3
		ops = append(ops,
			op{kind: opNew, realm: 1, bind: 7, image: 1},
			op{kind: opSpawn, realm: 2},
			op{kind: opNew, realm: 2, bind: 5, image: 1},
			op{kind: opSpawn, realm: 3},
			op{kind: opSpawn, by: 1},
			op{kind: opEnd, task: 4},
			op{kind: opRemoveTask, by: 1, task: 4, taskID: true},
			op{kind: opNew, by: 1, part: 1, bind: 1, image: 1},
			op{kind: opBind, by: 1, realm: 4, bind: 6, image: 3})
	}
	return ops
}

func TestTheLinkerAgreesWithTheModelOnRandomSequences(t *testing.T) {
	// The race detector makes a run about 40 times dearer, and the search over
	// every small sequence stays whole there, so the random search is shorter.
	seeds := 200
	if raceDetector {
		seeds = 24
	}
	sequence := func(seed int) []op {
		r := rand.New(rand.NewPCG(uint64(seed)+1, 0))
		d, _ := newDriver(false)
		start := opening(seed)
		ops := make([]op, len(start)+1+r.IntN(15))
		for i := range ops {
			if i < len(start) {
				ops[i] = start[i]
			} else {
				ops[i] = draw(r, d.m)
			}
			d.step(ops[i])
		}
		return ops
	}
	taskBinds.Store(0)
	taskAdds.Store(0)
	taskRemovals.Store(0)
	if i, err := searchAll(seeds, func(i int) error { return run(sequence(i)) }); err != nil {
		failure(t, fmt.Sprintf("seed %d", i+1), sequence(i), err)
	}
	// A search that never gets a task to bind, to bind a name and an image
	// that the realm lacks, or to remove holds nothing of what a task may do.
	if taskBinds.Load() == 0 || taskAdds.Load() == 0 || taskRemovals.Load() == 0 {
		t.Fatalf("the sequences made %d binds, %d of them adding a name and an image, and %d removals of tasks by a task that the Linker accepted", taskBinds.Load(), taskAdds.Load(), taskRemovals.Load())
	}
}

// A name or a label that a caller writes for an index reads, in the lookup of
// the caller, as the object that the index names, or else the reference is the
// id: a realm that is not below the caller, with a realm of the same name
// below it, and a task with a child of the same label, read as the other.
func TestTheReferenceOfAnIndexNamesTheIndexedObject(t *testing.T) {
	d, _ := newDriver(false)
	defer d.close()
	for _, o := range []op{
		{kind: opNew, bind: 1, image: 1},
		{kind: opNew, realm: 1, bind: 1, image: 1},
		{kind: opSpawn, realm: 1, label: 1},
		{kind: opSpawn, by: 1, label: 1},
	} {
		d.step(o)
	}
	c, _ := d.caller(1)
	for idx := range 3 {
		ref, _ := d.realmRef(c, idx, false)
		byID := realmRef{byID: true, obj: d.realmAt(idx)}
		if got, want := d.m.findRealm(c, ref), d.m.findRealm(c, byID); got != want {
			t.Errorf("the reference of realm %d reads as %v, and its id reads as %v", idx, got, want)
		}
	}
	for idx := range 3 {
		ref, _ := d.taskRef(c, idx, false, nil)
		byID := taskRef{byID: true, obj: d.m.taskAt(idx)}
		got, _ := d.m.findTask(c, ref, nil, false)
		if want, _ := d.m.findTask(c, byID, nil, false); got != want {
			t.Errorf("the reference of task %d reads as %v, and its id reads as %v", idx, got, want)
		}
	}
}

// An end is an event of the Runner: it ends the task that it names, whoever
// the sequence names as its caller, and a draw gives it no caller.
func TestAnEndEndsItsTargetWhateverItsCaller(t *testing.T) {
	d, _ := newDriver(false)
	defer d.close()
	for _, o := range []op{{kind: opNew, bind: 1, image: 1}, {kind: opSpawn, realm: 1}, {kind: opEnd, by: 2, task: 1}} {
		d.step(o)
	}
	if got := d.m.tasks[0].state; got != stateExited {
		t.Errorf("the task is %s after an end that names a caller that the sequence did not make, want %s", got, stateExited)
	}
	if got := (op{kind: opEnd, by: 2, task: 1}).tidy(); got.by != 0 || got.task != 1 {
		t.Errorf("an end reads as %v, want the end of task 1 with no caller", got)
	}
}

// A sequence that no single removal shortens is not the shortest: either
// Restart alone, or New, Spawn and End together, make the failure, and the cut
// searches the whole sequence, and keeps the failure that it began with.
func TestTheCutDownFindsTheShortestSequenceOfTheSameFailure(t *testing.T) {
	steps := []op{{kind: opRestart}, {kind: opShowRealm}, {kind: opListRealms}, {kind: opNew}, {kind: opSpawn}, {kind: opEnd}}
	has := func(ops []op, kinds ...opKind) bool {
		for _, o := range ops {
			if len(kinds) > 0 && o.kind == kinds[0] {
				kinds = kinds[1:]
			}
		}
		return len(kinds) == 0
	}
	fails := func(ops []op) bool { return has(ops, opRestart) || has(ops, opNew, opSpawn, opEnd) }
	if got := cutDown(steps, fails); len(got) != 1 || got[0].kind != opRestart {
		t.Fatalf("cut to %v, want the Restart alone", got)
	}
	if got := cutDown(steps, func(ops []op) bool { return true }); len(got) != 0 {
		t.Fatalf("cut to %v, want the empty sequence when it fails too", got)
	}
	if got := cutDown(steps, func(ops []op) bool { return has(ops, opNew, opSpawn, opEnd) }); len(got) != 3 {
		t.Fatalf("cut to %v, want New, Spawn and End", got)
	}
}

// Two failures of one check that differ in what the Linker or the model said
// are two failures: a Spawn on a realm that does not exist, which the Linker
// refuses with another code, is no reproducer of a Spawn that the Linker refuses
// where the model succeeds.
func TestTheSignatureNamesTheCheckAndBothOutcomes(t *testing.T) {
	const spawn = "/sealab.task/Spawn"
	held := fmt.Errorf("step 1: %w", &fault{spawn, "invalid_argument", succeeds, "the Linker refuses"})
	missing := fmt.Errorf("step 0: %w", &fault{spawn, "invalid_argument", "not_found", "the Linker refuses"})
	other := fmt.Errorf("step 1: %w", &fault{"/sealab.task/Show", "invalid_argument", succeeds, "the Linker refuses"})
	all := []error{held, missing, other, fmt.Errorf("step 2: lawScope: x"), fmt.Errorf("panic: x")}
	for i, x := range all {
		for j, y := range all {
			if (i == j) != (signature(x) == signature(y)) {
				t.Errorf("the signatures of %q and %q are %q and %q", x, y, signature(x), signature(y))
			}
		}
	}
	if a, b := signature(fmt.Errorf("step 1: %w", &fault{spawn, "invalid_argument", succeeds, "one"})), signature(held); a != b {
		t.Errorf("the same check with the same outcomes has the signatures %q and %q", a, b)
	}
}

// A key of the images of New or of Bind is the word of an image, or the call
// is invalid: the model takes no realm that holds a key that is no word, so a
// Spawn of that key cannot run.
func TestTheModelRefusesAnImageWhoseKeyIsNoWord(t *testing.T) {
	for _, key := range []string{"Bad", "a/b", "", "1a"} {
		m := newModel()
		images := map[string]string{key: "localhost/img"}
		if _, code := m.newRealm(nil, "a", nil, images, nil); code != codeInvalid {
			t.Errorf("New with the image key %q gives %q, want %s", key, code, codeInvalid)
		}
		m = newModel()
		a, _ := m.newRealm(nil, "a", nil, map[string]string{"img": "localhost/img"}, nil)
		if _, code := m.bind(nil, realmRef{text: "a"}, nil, images); code != codeInvalid {
			t.Errorf("Bind with the image key %q gives %q, want %s", key, code, codeInvalid)
		}
		if _, ok := a.images[key]; ok {
			t.Errorf("Bind took the image key %q", key)
		}
	}
}

// A task with no label has no name, and a parent that the caller cannot read
// by a name is no parent that a name can give: the driver writes the id of the
// task, and for New a parent path that holds nothing.
func TestAReferenceFallsBackToWhatReadsAsTheIndexedObject(t *testing.T) {
	d, _ := newDriver(false)
	defer d.close()
	for _, o := range []op{
		{kind: opNew, bind: 1, image: 1},
		{kind: opSpawn, realm: 1},
		{kind: opNew, realm: 1, bind: 1, image: 1},
	} {
		d.step(o)
	}
	if ref, text := d.taskRef(nil, 1, false, nil); !ref.byID || text == "zz" {
		t.Errorf("the host refers to a live task with no label by %q, want its id", text)
	}
	c, _ := d.caller(1)
	// The task of a is no caller of a/a/b by the parent a: a is no realm that
	// it selects as a parent by a name, since the name a reads as a/a.
	d.step(op{kind: opNew, by: 1, realm: 1, part: 1, bind: 1, image: 1})
	for _, r := range d.m.realms {
		if r.key == "a/a/b" {
			t.Errorf("the model made %s for a parent that %s cannot name", r.key, c.realm.key)
		}
	}
}

// Two answers that differ from the model in different fields, or with other
// values in one field, are two failures; so are the failures of the final
// reads of finish, which name their check and not a plain message.
func TestTheSignatureNamesTheFieldThatDiffersAndItsValues(t *testing.T) {
	const check = "/sealab.realm/New"
	want := rview{ID: "R0", Name: "b", Images: []string{"img>localhost/img"}}
	lostImage := rview{ID: "R0", Name: "b"}
	wrongName := rview{ID: "R0", Name: "a", Images: []string{"img>localhost/img"}}
	otherImage := rview{ID: "R0", Name: "b", Images: []string{"img>localhost/tool"}}
	sig := func(got rview) string {
		return signature(fmt.Errorf("step 1: %w", &fault{check, differs + ": " + diffOf(got, want), succeeds, "x"}))
	}
	all := []string{sig(lostImage), sig(wrongName), sig(otherImage)}
	for i, x := range all {
		for j, y := range all {
			if (i == j) != (x == y) {
				t.Errorf("the signatures %q and %q of two different answers", x, y)
			}
		}
	}
	if !strings.Contains(diffOf(wrongName, want), "Name") {
		t.Errorf("diffOf names %q, want the field Name", diffOf(wrongName, want))
	}
	if got := diffOf(want, want); got != "" {
		t.Errorf("diffOf of equal values is %q, want none", got)
	}
}

// A final read that the Linker answers as the model does not say is a fault
// of its own check, not another failure.
func TestAFinalReadThatDiffersIsAFaultOfItsCheck(t *testing.T) {
	err := showFault("the host shows a realm", answer{status: http.StatusOK}, nil, rview{Name: "a"}, rview{Name: "b"}, "x")
	var f *fault
	if !errors.As(err, &f) || f.check != "the host shows a realm" || !strings.Contains(f.got, "Name") {
		t.Errorf("a final read that differs gives %v, want a fault of its check that names the field", err)
	}
}

// The search after ddmin reaches each size below the sequence that ddmin kept,
// for a sequence of the length that a seed draws: four Restarts or five New
// steps make the failure among 17 steps, and the cut keeps the four.
func TestTheCutDownSearchesTheSizesOfAGeneratedSequence(t *testing.T) {
	var steps []op
	for _, k := range []opKind{opShowRealm, opNew, opRestart, opShowRealm, opShowRealm, opShowRealm, opRestart, opShowRealm, opShowRealm, opRestart, opShowRealm, opNew, opRestart, opNew, opNew, opShowRealm, opNew} {
		steps = append(steps, op{kind: k})
	}
	count := func(ops []op, k opKind) (n int) {
		for _, o := range ops {
			if o.kind == k {
				n++
			}
		}
		return n
	}
	if count(steps, opRestart) != 4 || count(steps, opShowRealm) != 8 || count(steps, opNew) != 5 {
		t.Fatalf("the test makes %d Restarts, %d ShowRealms and %d News, want 4, 8 and 5", count(steps, opRestart), count(steps, opShowRealm), count(steps, opNew))
	}
	fails := func(ops []op) bool { return count(ops, opRestart) >= 4 || count(ops, opNew) >= 5 }
	if got := cutDown(steps, fails); len(got) != 4 {
		t.Fatalf("cut to %d steps, want the 4 Restarts", len(got))
	}
}

// A read that the driver cannot decode, and a law that a call breaks, name the
// service and the outcomes in their signature: a cut sequence that fails for
// another service, or with another answer, is no reproducer.
func TestTheSignatureOfAnUnreadableAnswerNamesTheService(t *testing.T) {
	d, _ := newDriver(false)
	defer d.close()
	list := answer{status: http.StatusOK, body: []byte(`{}`)}
	sig := func(name string) string {
		root := answer{status: http.StatusOK, body: []byte(`{"services":[{"service":"` + name + `","error":"gone"}]}`)}
		sn := snapshot{lists: map[string][2]answer{"host": {list, list}}, root: map[string]answer{"host": root}}
		err := d.agree(sn)
		if err == nil {
			t.Fatalf("a root that reports %s unavailable agrees with the model", name)
		}
		return signature(err)
	}
	if a, b := sig("test.A"), sig("x"); a == b {
		t.Errorf("GET / that reports test.A unavailable and GET / that reports x unavailable have the signature %q", a)
	}
}

func TestTheSignatureOfALawNamesBothOutcomes(t *testing.T) {
	d, err := newDriver(true)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	for _, o := range []op{{kind: opNew, bind: 4, image: 1}, {kind: opSpawn, realm: 1}} {
		if err := d.step(o); err != nil {
			t.Fatal(err)
		}
	}
	reply := func(status int, body string) caller {
		return func(string, string, string) (answer, error) { return answer{status: status, body: []byte(body)}, nil }
	}
	sig := func(c caller) string {
		d.s.callers["T0"] = c
		err := d.reachesSource()
		if err == nil {
			return ""
		}
		return signature(err)
	}
	right := sig(reply(http.StatusOK, `{"service":"test.A","path":"/test.A"}`))
	refused := sig(reply(http.StatusServiceUnavailable, `{"code":"unavailable"}`))
	wrongPath := sig(reply(http.StatusOK, `{"service":"test.A","path":"/x"}`))
	if right != "" {
		t.Fatalf("a call that reaches the stand-in breaks the law: %q", right)
	}
	if refused == "" || refused == wrongPath {
		t.Errorf("a call that gets 503 and a call that gets the wrong path have the signatures %q and %q", refused, wrongPath)
	}
}

// The driver visits the callers in the order of their making, so that the first
// failing check, which names the failure, is the same in each run of a
// sequence.
func TestTheCallersAreVisitedInOrderOfMaking(t *testing.T) {
	d, err := newDriver(true)
	if err != nil {
		t.Fatal(err)
	}
	defer d.close()
	for _, o := range []op{{kind: opNew, bind: 1, image: 1}, {kind: opSpawn, realm: 1}, {kind: opSpawn, realm: 1}, {kind: opSpawn, realm: 1}} {
		if err := d.step(o); err != nil {
			t.Fatal(err)
		}
	}
	var seen []string
	for _, h := range []string{"T0", "T1", "T2"} {
		d.s.callers[h] = func(string, string, string) (answer, error) {
			if !slices.Contains(seen, h) {
				seen = append(seen, h)
			}
			return answer{status: http.StatusOK, body: []byte(`{}`)}, nil
		}
	}
	for name, read := range map[string]struct {
		run  func()
		want []string
	}{
		"snapshot":       {func() { d.snapshot(true) }, []string{"T0", "T1", "T2"}},
		"lawScopeOfActs": {func() { d.lawScopeOfActs() }, []string{"T0"}},
	} {
		for i := range 40 {
			seen = nil
			read.run()
			if !slices.Equal(seen, read.want) {
				t.Fatalf("%s, run %d: the callers were visited as %v, want %v", name, i, seen, read.want)
			}
		}
	}
}

// A law that fails for two names of a realm reports the first name in order.
func TestALawReportsTheFirstOfTwoFailingNames(t *testing.T) {
	d, _ := newDriver(false)
	defer d.close()
	for _, o := range []op{{kind: opNew, bind: 8, image: 1}, {kind: opNew, realm: 1, bind: 1, image: 1}} {
		d.step(o)
	}
	views := map[string]rview{"R0": {}, "R1": {}}
	first := d.lawResolvesThroughSource(views)
	if first == nil {
		t.Fatal("a realm whose names the views lack breaks the law")
	}
	for i := range 40 {
		if err := d.lawResolvesThroughSource(views); err == nil || err.Error() != first.Error() {
			t.Fatalf("run %d reports %v, the first run reported %v", i, err, first)
		}
	}
}

// A sequence of 26 steps whose first five steps, or last six, make the
// failure: the cut is the five. The search of the sizes below the cut that
// ddmin found reaches the first candidate of each size.
func TestTheCutDownReachesAShorterCandidateOfALongSequence(t *testing.T) {
	var steps []op
	for range 5 {
		steps = append(steps, op{kind: opNew})
	}
	for range 15 {
		steps = append(steps, op{kind: opShowRealm})
	}
	for range 6 {
		steps = append(steps, op{kind: opRestart})
	}
	count := func(ops []op, k opKind) (n int) {
		for _, o := range ops {
			if o.kind == k {
				n++
			}
		}
		return n
	}
	calls := 0
	fails := func(ops []op) bool { calls++; return count(ops, opNew) >= 5 || count(ops, opRestart) >= 6 }
	got := cutDown(steps, fails)
	if len(got) != 5 || count(got, opNew) != 5 {
		t.Errorf("cut to %v, want the 5 News", got)
	}
	if calls > 2*maxSearch {
		t.Errorf("the cut ran %d candidates, want at most %d", calls, 2*maxSearch)
	}
}

// The model and the Linker give one code to each source of an image, at the
// host and below a realm, in New and in Bind. An empty code is a success.
func TestTheModelRefusesASourceOfAnImageAsTheLinkerDoes(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("a1", 32)
	sources := []struct{ source, host, below string }{
		{"localhost/img", "", codeInvalid},
		{"localhost:5000/team/img:dev", "", codeInvalid},
		{"registry.example.com/a_b/c__d/e--f:T.1" + digest, "", codeInvalid},
		{"repo/img", codeInvalid, codeInvalid},
		{"img", codeInvalid, ""},
		{"tool", codeInvalid, codeNotFound},
		{"localhost", codeInvalid, codeNotFound},
		{"Bad", codeInvalid, codeInvalid},
		{"1a", codeInvalid, codeInvalid},
		{"", codeInvalid, codeInvalid},
		{strings.Repeat("a", 64), codeInvalid, codeInvalid},
		{"localhost/", codeInvalid, codeInvalid},
		{"Localhost/img", codeInvalid, codeInvalid},
		{"localhost/Img", codeInvalid, codeInvalid},
		{"localhost/img:", codeInvalid, codeInvalid},
		{"localhost/img:-x", codeInvalid, codeInvalid},
		{"localhost/img@sha256:abc", codeInvalid, codeInvalid},
		{"localhost/img" + strings.Replace(digest, "a1", "A1", 1), codeInvalid, codeInvalid},
		{"localhost:/img", codeInvalid, codeInvalid},
		{"localhost:x/img", codeInvalid, codeInvalid},
		{"dir:5/x", codeInvalid, codeInvalid},
		{"oci-archive:/x", codeInvalid, codeInvalid},
		{"-a.b/img", codeInvalid, codeInvalid},
		{"a.b-/img", codeInvalid, codeInvalid},
		{"a.b/c___d", codeInvalid, codeInvalid},
		{"a.b/c-", codeInvalid, codeInvalid},
		{"a.b//c", codeInvalid, codeInvalid},
		{"a.b/c/", codeInvalid, codeInvalid},
		{"a.b/c d", codeInvalid, codeInvalid},
	}
	s, err := newSut()
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	m := newModel("v0", "v1")
	const parent = `{"img":"localhost/img"}`
	for _, name := range []string{"h", "p"} {
		if _, code := m.newRealm(nil, name, nil, map[string]string{"img": "localhost/img"}, nil); code != "" {
			t.Fatalf("the model refuses the realm %s: %s", name, code)
		}
		if a, err := s.call(nil, realmSvc+"/New", bodyOf("name", quote(name), "images", parent)); err != nil || a.status != http.StatusOK {
			t.Fatalf("the Linker refuses the realm %s: %v %d %s", name, err, a.status, a.body)
		}
	}
	// Each realm below p is new, so that a success in New leaves no word in the
	// way of the next call, and each word is new in the Bind.
	for i, c := range sources {
		word := fmt.Sprintf("w%d", i)
		below := fmt.Sprintf("p/q%d", i)
		for _, call := range []struct {
			where, path, body, want string
			model                   func() string
		}{
			{"New at the host", realmSvc + "/New", bodyOf("name", quote(fmt.Sprintf("n%d", i)), "images", jsonMap(map[string]string{word: c.source})), c.host,
				func() string {
					_, code := m.newRealm(nil, fmt.Sprintf("n%d", i), nil, map[string]string{word: c.source}, nil)
					return code
				}},
			{"Bind at the host", realmSvc + "/Bind", bodyOf("realm", quote("h"), "images", jsonMap(map[string]string{word: c.source})), c.host,
				func() string {
					_, code := m.bind(nil, realmRef{text: "h"}, nil, map[string]string{word: c.source})
					return code
				}},
			{"New below a realm", realmSvc + "/New", bodyOf("name", quote(below), "images", jsonMap(map[string]string{word: c.source})), c.below,
				func() string {
					_, code := m.newRealm(nil, below, nil, map[string]string{word: c.source}, nil)
					return code
				}},
		} {
			a, err := s.call(nil, call.path, call.body)
			if err != nil {
				t.Fatal(err)
			}
			got := outcome(a)
			if got == succeeds {
				got = ""
			}
			if got != call.want {
				t.Errorf("%s, the source %q: the Linker answers %q, the table says %q", call.where, c.source, got, call.want)
			}
			if mc := call.model(); mc != call.want {
				t.Errorf("%s, the source %q: the model answers %q, the table says %q", call.where, c.source, mc, call.want)
			}
		}
		// Bind below a realm needs a realm below p that holds no word of the case.
		if a, err := s.call(nil, realmSvc+"/New", bodyOf("name", quote(fmt.Sprintf("p/b%d", i)), "images", `{"img":"img"}`)); err != nil || a.status != http.StatusOK {
			t.Fatalf("the Linker refuses a realm below p: %v %d %s", err, a.status, a.body)
		}
		if _, code := m.newRealm(nil, fmt.Sprintf("p/b%d", i), nil, map[string]string{"img": "img"}, nil); code != "" {
			t.Fatalf("the model refuses a realm below p: %s", code)
		}
		a, err := s.call(nil, realmSvc+"/Bind", bodyOf("realm", quote(fmt.Sprintf("p/b%d", i)), "images", jsonMap(map[string]string{word: c.source})))
		if err != nil {
			t.Fatal(err)
		}
		got := outcome(a)
		if got == succeeds {
			got = ""
		}
		_, code := m.bind(nil, realmRef{text: fmt.Sprintf("p/b%d", i)}, nil, map[string]string{word: c.source})
		if got != c.below || code != c.below {
			t.Errorf("Bind below a realm, the source %q: the Linker answers %q and the model %q, the table says %q", c.source, got, code, c.below)
		}
	}
}
