package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// fakeManager stands in for systemd. It knows that a slice holds the units
// whose names start with its stem.
type fakeManager struct {
	// noSeat makes Ask answer that the host cannot run the program of the
	// seat.
	noSeat bool
	units  map[string]Unit
	// slices and started hold what StartSlice and Start were given.
	slices  map[string]Slice
	started map[string]Command
	sliceOf map[string]string
	// order lists the names that StartSlice and Start made, in turn.
	order []string
	stops []string
	// ended lists the stems that StopServices was given.
	ended []string
	// asked is what Ask answers to podman volume ls, or no volume, and
	// asks lists each command that it ran. Ask answers podman volume ls
	// with the volumes of asked that have the label of its filter, as
	// podman does. It answers create with its last
	// argument and rm with each name, one to a line, as podman prints the
	// names that they act on, unless refuse holds the command's verb among
	// its words. A create of a name that volumes has answers nothing, and a
	// create adds its name to volumes, also a refused one, as a create whose
	// answer is lost.
	asked string
	// containers is what Ask answers to podman ps, in podman's JSON, or no
	// container. podman rm of containers answers their names.
	containers string
	asks       [][]string
	refuse     string
	volumes    map[string]bool
	// stopErr, when set, is the answer of Stop.
	stopErr error
	// dirs holds the host's paths that are directories. Ask answers
	// podman unshare stat with a line for each of its paths that is in
	// dirs, as stat prints the type of each file that it finds. links holds
	// the paths that are links, and a stat that asks for the path too gives
	// it after the type.
	dirs  map[string]bool
	links map[string]bool
	// answer, when set, answers every Ask in place of the rules above.
	answer func(argv []string) ([]byte, error)
	// stderrs holds a copy of the standard error that each unit got when
	// keepStderr is set, so that a test writes where the task would. The
	// copy stays open, as systemd's does while the unit runs.
	keepStderr bool
	stderrs    map[string]*os.File
	// usage answers Usage for the units that it holds; usageReads lists
	// the names of each Usage. usageLate makes Usage wait until its context
	// ends and answer what it holds then.
	usage      map[string]Usage
	usageReads [][]string
	usageLate  bool

	imageAsks [][]string
	// imageContext, when set, gets the context of each ask of an image.
	imageContext func(context.Context)
	// imageAnswer, when set, answers the ask of an image.
	imageAnswer func(argv []string) ([]byte, error)
	// realms is the Runner's directory of realms.
	realms string
}

func newFake() *fakeManager {
	return &fakeManager{
		units: map[string]Unit{}, slices: map[string]Slice{},
		started: map[string]Command{}, sliceOf: map[string]string{},
		volumes: map[string]bool{}, dirs: map[string]bool{}, links: map[string]bool{}, stderrs: map[string]*os.File{},
	}
}

func (f *fakeManager) StartSlice(_ context.Context, name string, s Slice) error {
	if _, ok := f.units[name]; ok {
		return ErrExists
	}
	f.units[name] = Unit{Name: name, Description: s.Description, Active: "active"}
	f.slices[name] = s
	f.order = append(f.order, name)
	return nil
}

func (f *fakeManager) SliceLimits(_ context.Context, name string) (Slice, error) {
	s, ok := f.slices[name]
	if _, loaded := f.units[name]; !ok || !loaded {
		return Slice{}, ErrNoUnit
	}
	return Slice{MemoryMax: s.MemoryMax, TasksMax: s.TasksMax, CPUMax: s.CPUMax}, nil
}

func (f *fakeManager) SetSliceLimits(_ context.Context, name string, s Slice) error {
	old, ok := f.slices[name]
	if _, loaded := f.units[name]; !ok || !loaded {
		return ErrNoUnit
	}
	old.MemoryMax, old.TasksMax, old.CPUMax = s.MemoryMax, s.TasksMax, s.CPUMax
	f.slices[name] = old
	return nil
}

func (f *fakeManager) Start(_ context.Context, unit, slice, description string, cmd Command) error {
	if _, ok := f.units[unit]; ok {
		return ErrExists
	}
	if f.keepStderr {
		// systemd keeps a copy of the unit's standard error.
		cp, err := dupFile(cmd.Stderr)
		if err != nil {
			return err
		}
		f.stderrs[unit] = cp
	}
	f.units[unit] = Unit{Name: unit, Description: description, Active: "active"}
	f.started[unit] = cmd
	f.sliceOf[unit] = slice
	f.order = append(f.order, unit)
	return nil
}

// loggerCall is what a logger was started with.
type loggerCall struct {
	slice string
	argv  []string
	input *os.File
}

// The ask of an image is kept apart from asks, which hold what a test says of
// volumes and directories. With no imageAnswer, the answer to an ask of an image
// is that of one with a layer, no WORKDIR and no link.
func (f *fakeManager) Ask(_ context.Context, _ string, argv []string) ([]byte, error) {
	// The ask whether the host can run the program of the seat is not in asks:
	// every start of a detached task makes it.
	if isSeatAsk(argv) {
		if f.noSeat {
			return []byte("no\n"), nil
		}
		if f.answer == nil {
			return []byte("yes\n"), nil
		}
	}
	f.asks = append(f.asks, argv)
	if f.answer != nil {
		return f.answer(argv)
	}
	if argv[1] == "unshare" {
		var out strings.Builder
		for _, p := range argv[slices.Index(argv, "--")+1:] {
			path := ""
			if slices.Contains(argv, "--format=%F %n") {
				path = " " + p
			}
			switch {
			case f.dirs[p]:
				out.WriteString("directory" + path + "\n")
			case f.links[p]:
				out.WriteString("symbolic link" + path + "\n")
			}
		}
		return []byte(out.String()), nil
	}
	switch argv[1] {
	case "ps":
		if f.containers == "" {
			return []byte("[]"), nil
		}
		return []byte(f.containers), nil
	case "rm":
		return []byte(strings.Join(argv[slices.Index(argv, "--")+1:], "\n") + "\n"), nil
	}
	verb, last := argv[2], argv[len(argv)-1]
	exists := f.volumes[last]
	if verb == "create" {
		f.volumes[last] = true
	}
	switch {
	case verb == "ls" && f.asked == "":
		return []byte("[]"), nil
	case verb == "ls":
		var all, out []podmanVolume
		if err := json.Unmarshal([]byte(f.asked), &all); err != nil {
			return nil, err
		}
		for _, v := range all {
			key, ok := strings.CutPrefix(last, "--filter=label=")
			if _, has := v.Labels[key]; !ok || has {
				out = append(out, v)
			}
		}
		return json.Marshal(out)
	case slices.Contains(strings.Fields(f.refuse), verb), verb == "create" && exists:
		return nil, nil
	case verb == "rm":
		return []byte(strings.Join(argv[3:], "\n") + "\n"), nil
	}
	return []byte(last + "\n"), nil
}

// askImage answers an ask of an image.
func (f *fakeManager) askImage(ctx context.Context, argv []string) ([]byte, error) {
	f.imageAsks = append(f.imageAsks, argv)
	if f.imageContext != nil {
		f.imageContext(ctx)
	}
	switch {
	case f.imageAnswer != nil:
		return f.imageAnswer(argv)
	case argv[4] == inspectScript:
		return []byte(inspected("")), nil
	}
	return []byte("ok\x00"), nil
}

func (f *fakeManager) Read(ctx context.Context, _ string, argv []string) (io.ReadCloser, error) {
	if len(argv) > 4 && (argv[4] == inspectScript || argv[4] == configScript || argv[4] == imageScript) {
		out, err := f.askImage(ctx, argv)
		if err != nil {
			return nil, err
		}
		return io.NopCloser(bytes.NewReader(out)), nil
	}
	return io.NopCloser(strings.NewReader("")), nil
}

func (f *fakeManager) List(_ context.Context, patterns ...string) ([]Unit, error) {
	var out []Unit
	for name, u := range f.units {
		for _, p := range patterns {
			if ok, _ := path.Match(p, name); ok {
				out = append(out, u)
				break
			}
		}
	}
	return out, nil
}

func (f *fakeManager) Stop(_ context.Context, stem string) error {
	if f.stopErr != nil {
		return f.stopErr
	}
	if _, ok := f.units[stem+".slice"]; !ok {
		return ErrNoUnit
	}
	f.stops = append(f.stops, stem)
	for name := range f.units {
		if name == stem+".slice" || name == stem+".service" || strings.HasPrefix(name, stem+"-") {
			delete(f.units, name)
		}
	}
	return nil
}

// StopServices ends each service of the subtree of stem that is starting or
// running, as systemd's stop would: a running one fails with the status that
// podman gives a container that it killed, and one that was starting goes
// with no status. It leaves every slice.
func (f *fakeManager) StopServices(_ context.Context, stem string) error {
	if _, ok := f.units[stem+".slice"]; !ok {
		return ErrNoUnit
	}
	f.ended = append(f.ended, stem)
	for name, u := range f.units {
		if !strings.HasSuffix(name, ".service") || name != stem+".service" && !strings.HasPrefix(name, stem+"-") {
			continue
		}
		switch {
		case u.Active == "active" || u.Active == "reloading" || u.Active == "deactivating":
			u.Active, u.Job, u.ExitCode = "failed", "", code(137)
			f.units[name] = u
		case u.Active == "activating" || u.Active == "inactive" && u.Job == "start":
			delete(f.units, name)
		}
	}
	return nil
}

// add puts the slice and the task's unit of the realm at p, as a Start would
// leave them, with the task's unit in the state active.
func (f *fakeManager) add(p, desc, active string) {
	st := "sealab-realm" + strings.ReplaceAll(p, "/", "-")
	f.units[st+".slice"] = Unit{Name: st + ".slice", Description: desc, Active: "active"}
	if active != "" {
		f.units[st+".service"] = Unit{Name: st + ".service", Description: desc, Active: active}
	}
}

// callAs posts body to path in scope. A success must fit the endpoint's
// outputSchema.
func callAs(t *testing.T, h http.Handler, scope, path, body string, out any) *httptest.ResponseRecorder {
	t.Helper()
	w := servicetest.Serve(h, scope, "POST", path, body)
	if w.Code == http.StatusOK {
		svc, endpoint, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		servicetest.Output(t, h, svc, endpoint, w.Body.Bytes())
	}
	if out != nil {
		if w.Code != http.StatusOK {
			t.Fatalf("%s in %s: answer %d %s", path, scope, w.Code, w.Body.String())
		}
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: body %q: %v", path, w.Body.String(), err)
		}
	}
	return w
}

// call is callAs in the scope of the root.
func call(t *testing.T, h http.Handler, path, body string, out any) *httptest.ResponseRecorder {
	t.Helper()
	return callAs(t, h, "/", path, body, out)
}

func wantCode(t *testing.T, w *httptest.ResponseRecorder, code string) {
	t.Helper()
	var e service.Error
	json.Unmarshal(w.Body.Bytes(), &e)
	if e.Code != code {
		t.Fatalf("answer %d %s, want the code %s", w.Code, w.Body.String(), code)
	}
}

// newRunner returns a Runner on a fake manager. Its realms directory holds a
// directory for each of ids.
func newRunner(t *testing.T, ids ...string) (http.Handler, *fakeManager, string) {
	t.Helper()
	f := newFake()
	realms := t.TempDir()
	for _, id := range ids {
		if err := os.Mkdir(filepath.Join(realms, id), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.realms = realms
	r := &Runner{Manager: f, Podman: "/usr/bin/podman", Realms: realms, Output: t.TempDir()}
	return service.Handler(r.Services()...), f, realms
}

func TestStartMakesTheSliceThenTheRunNamedByThePath(t *testing.T) {
	h, f, realms := newRunner(t, "ab12", "cd34")
	f.add("/ab12", `sealab task "work-a"`, "active")
	var out struct{ ID string }
	callAs(t, h, "/ab12", "/sealab.runner.Write/Start", `{
		"id": "cd34",
		"image": "localhost/client:dev",
		"args": ["curl", "-sS", "http://sealab/"],
		"env": {"B": "2", "A": "1"},
		"label": "sleep-c",
		"memory_max": 268435456,
		"processes_max": 64
	}`, &out)
	if out.ID != "cd34" {
		t.Fatalf("id %q", out.ID)
	}
	if want := []string{"sealab.slice", "sealab-realm.slice", "sealab-realm-ab12-cd34.slice", "sealab-realm-ab12-cd34.service"}; !reflect.DeepEqual(f.order, want) {
		t.Fatalf("made %q, want %q", f.order, want)
	}
	if got, want := f.slices["sealab-realm-ab12-cd34.slice"], (Slice{Description: `sealab task "sleep-c"`, MemoryMax: 268435456, TasksMax: 64}); got != want {
		t.Fatalf("the slice %+v, want %+v", got, want)
	}
	if got := f.sliceOf["sealab-realm-ab12-cd34.service"]; got != "sealab-realm-ab12-cd34.slice" {
		t.Fatalf("the task is in the slice %q", got)
	}
	if got := f.units["sealab-realm-ab12-cd34.service"].Description; got != `sealab task "sleep-c"` {
		t.Fatalf("the task's description %q", got)
	}
	got := f.started["sealab-realm-ab12-cd34.service"]
	// The task's standard error is the file of its log.
	if got.Stderr == nil || len(got.Env) == 0 {
		t.Fatalf("the task's command has no Stderr or no variable: %+v", got)
	}
	got.Stderr = nil
	result := strings.TrimPrefix(got.Env[0], "SEALAB_TETHER_STDOUT=")
	want := Command{
		Argv: []string{
			"/bin/sh", "-c", notifyScript, "sh",
			"/usr/bin/podman", "--conmon", "", "run", "--rm",
			"--cgroups=split", "--detach", "--sdnotify=ignore", "--conmon-pidfile=" + result + ".pid", "--replace",
			"--network=none", "--pull=never", "--log-driver=passthrough",
			"--read-only", "--read-only-tmpfs=true", "--image-volume=ignore",
			"--no-healthcheck",
			"--systemd=false", "--passwd=false",
			"--cap-drop=all", "--security-opt=no-new-privileges",
			"--security-opt=seccomp=" + filepath.Join(filepath.Dir(result), seccompFile),
			"--label=io.containers.capabilities=",
			"--name=" + "sealab-task-cd34",
			"--env=A=1", "--env=B=2",
			"--volume=" + realms + "/cd34:/run/sealab:ro",
			"--", "localhost/client:dev", "curl", "-sS", "http://sealab/",
		},
		Stop: []string{
			"/usr/bin/podman", "rm", "--force", "--ignore", "--volumes", "--time=10",
			"--", "sealab-task-cd34",
		},
		Env: []string{
			"SEALAB_TETHER_STDOUT=" + result, "SEALAB_TETHER_STDOUT_KEEP=1048576",
			"SEALAB_TETHER_STDERR=" + result + ".log", "SEALAB_TETHER_STDERR_KEEP=16777216",
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("command\n got %+v\nwant %+v", got, want)
	}
}

func TestStartKeepsTheSlicesAboveThatExist(t *testing.T) {
	h, f, _ := newRunner(t, "one", "two")
	call(t, h, "/sealab.runner.Write/Start", `{"id":"one","image":"localhost/i"}`, &struct{}{})
	call(t, h, "/sealab.runner.Write/Start", `{"id":"two","image":"localhost/i"}`, &struct{}{})
	if got := f.slices["sealab-realm.slice"]; got != (Slice{Description: "sealab realms"}) {
		t.Fatalf("the top slice %+v", got)
	}
	if got := f.slices["sealab-realm-one.slice"]; got != (Slice{Description: "sealab task", MemoryMax: DefaultMemoryMax}) {
		t.Fatalf("a slice without limits or label is %+v", got)
	}
}

// A start directly below the root that names no memory_max gets
// DefaultMemoryMax on its slice, as Make does. A start below a realm that
// names none gets no limit of its own: the realm's binds it, so a realm of 4
// GiB gives its task 4 GiB. A start that names one keeps its own. The prose
// of memory_max gives the default.
func TestStartGivesATaskBelowTheRootTheDefaultAndATaskBelowARealmNoLimitOfItsOwn(t *testing.T) {
	h, f, _ := newRunner(t, "top", "low", "own", "big", "inbig")
	call(t, h, "/sealab.runner.Write/Start", `{"id":"top","image":"localhost/i"}`, &struct{}{})
	callAs(t, h, "/top", "/sealab.runner.Write/Start", `{"id":"low","image":"localhost/i"}`, &struct{}{})
	call(t, h, "/sealab.runner.Write/Start", `{"id":"own","image":"localhost/i","memory_max":134217728}`, &struct{}{})
	call(t, h, "/sealab.runner.Write/Make", `{"id":"big","memory_max":4294967296}`, &struct{}{})
	callAs(t, h, "/big", "/sealab.runner.Write/Start", `{"id":"inbig","image":"localhost/i"}`, &struct{}{})
	for slice, want := range map[string]uint64{
		"sealab-realm-top.slice":       DefaultMemoryMax,
		"sealab-realm-top-low.slice":   0,
		"sealab-realm-own.slice":       128 << 20,
		"sealab-realm-big.slice":       4 << 30,
		"sealab-realm-big-inbig.slice": 0,
	} {
		if got := f.slices[slice].MemoryMax; got != want {
			t.Errorf("%s has MemoryMax %d, want %d", slice, got, want)
		}
	}
	if DefaultMemoryMax != 2<<30 {
		t.Errorf("DefaultMemoryMax is %d, and the prose says 2 GiB", DefaultMemoryMax)
	}
	for _, e := range servicetest.Check(t, h, WriteService).Endpoints {
		if e.Name != "Start" {
			continue
		}
		var in struct {
			Properties map[string]struct{ Description string }
		}
		json.Unmarshal(e.InputSchema, &in)
		if want := "When absent, the limit is 2 GiB (" + strconv.FormatUint(DefaultMemoryMax, 10) + " bytes)"; !strings.Contains(in.Properties["memory_max"].Description, want) {
			t.Errorf("the prose of memory_max does not say %q: %s", want, in.Properties["memory_max"].Description)
		}
	}
}

func TestStartRequiresAnID(t *testing.T) {
	h, f, _ := newRunner(t)
	wantCode(t, call(t, h, "/sealab.runner.Write/Start", `{"image":"localhost/i"}`, nil), service.InvalidArgument)
	if len(f.order) != 0 {
		t.Fatalf("made %v", f.order)
	}
}

func TestStartRefusesAnIDInUseAtAnyDepth(t *testing.T) {
	h, f, _ := newRunner(t, "one", "two", "x")
	f.add("/one", "sealab task", "active")
	f.add("/one/two", "sealab task", "")
	for _, c := range []struct{ scope, id string }{{"/", "one"}, {"/", "two"}, {"/one", "two"}, {"/one", "one"}} {
		wantCode(t, callAs(t, h, c.scope, "/sealab.runner.Write/Start", `{"id":"`+c.id+`","image":"localhost/i"}`, nil), service.AlreadyExists)
	}
	// A sibling whose id only begins the same way is another id.
	f.add("/xy", "sealab task", "active")
	call(t, h, "/sealab.runner.Write/Start", `{"id":"x","image":"localhost/i"}`, &struct{}{})
}

func TestStartBelowACallerThatIsNotLiveIsNotFound(t *testing.T) {
	h, f, _ := newRunner(t, "c")
	f.add("/gone", "sealab task", "")
	f.add("/failed", "sealab task", "failed")
	f.add("/stopping", "sealab task", "deactivating")
	f.units["sealab-realm-stopping.service"] = Unit{Name: "sealab-realm-stopping.service", Active: "deactivating", Job: "stop"}
	for _, scope := range []string{"/absent", "/gone", "/failed", "/stopping", "/gone/deeper"} {
		wantCode(t, callAs(t, h, scope, "/sealab.runner.Write/Start", `{"id":"c","image":"localhost/i"}`, nil), service.NotFound)
	}
	f.add("/new", "sealab task", "activating")
	callAs(t, h, "/new", "/sealab.runner.Write/Start", `{"id":"c","image":"localhost/i"}`, &struct{}{})
}

func TestStartRefusesARealmDirectoryThatIsMissingOrALink(t *testing.T) {
	h, f, realms := newRunner(t, "target")
	if err := os.Symlink(filepath.Join(realms, "target"), filepath.Join(realms, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realms, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"missing", "link", "file"} {
		wantCode(t, call(t, h, "/sealab.runner.Write/Start", `{"id":"`+id+`","image":"localhost/i"}`, nil), service.InvalidArgument)
	}
	if len(f.order) != 0 {
		t.Fatalf("made %v", f.order)
	}
}

func TestStartRefusesADepthPast16(t *testing.T) {
	h, f, _ := newRunner(t, "p16", "p17")
	scope := ""
	for i := 1; i <= 15; i++ {
		scope += fmt.Sprintf("/p%d", i)
		f.add(scope, "sealab task", "active")
	}
	callAs(t, h, scope, "/sealab.runner.Write/Start", `{"id":"p16","image":"localhost/i"}`, &struct{}{})
	w := callAs(t, h, scope+"/p16", "/sealab.runner.Write/Start", `{"id":"p17","image":"localhost/i"}`, nil)
	wantCode(t, w, service.InvalidArgument)
	if !strings.Contains(w.Body.String(), "16") {
		t.Fatalf("the refusal %s does not give the greatest depth", w.Body.String())
	}
}

// The unit name is the limit for long ids: systemd refuses a name over 255
// bytes.
func TestStartRefusesANameTooLongForSystemd(t *testing.T) {
	long := strings.Repeat("a", 32)
	h, f, _ := newRunner(t, long+"8")
	scope := ""
	for i := 1; i <= 6; i++ {
		scope += "/" + long[:31] + strconv.Itoa(i)
	}
	f.add(scope, "sealab task", "active")
	wantCode(t, callAs(t, h, scope, "/sealab.runner.Write/Start", `{"id":"`+long+`8","image":"localhost/i"}`, nil), service.InvalidArgument)
}

// With depth 16 and a unit name of 255 bytes at most, the cgroup path of a
// run stays far below systemd's limit of 4096 bytes, at any length of id, in
// the installed names and in the longer names of the tests.
func TestTheNamesOfTheDeepestRealmFit(t *testing.T) {
	worst := 0
	for _, ns := range []names{{}, randomNames(t)} {
		for n := 1; n <= service.MaxIDLength; n++ {
			p := service.RootPath()
			cgroup := len(ns.top()) + 1 + len(ns.realmsSlice()) + 1
			for d := 1; d <= MaxDepth; d++ {
				p, _ = p.Child(strings.Repeat("a", n))
				if len(ns.stem(p)+serviceSuffix) > maxUnitName {
					break
				}
				cgroup += len(ns.stem(p)+sliceSuffix) + 1
				worst = max(worst, cgroup+len(ns.stem(p)+serviceSuffix))
			}
		}
	}
	t.Logf("the longest cgroup path below the user manager is %d bytes", worst)
	if worst > 3000 {
		t.Fatalf("a task's cgroup path below the user manager can be %d bytes", worst)
	}
}

func TestStartRefusesALabelThatIsTooLongOrHasAControlCharacter(t *testing.T) {
	h, f, _ := newRunner(t, "a", "b", "c")
	for _, label := range []string{strings.Repeat("x", 65), "a\nb", "a\u0000", "\u007f", "\u0085"} {
		wantCode(t, call(t, h, "/sealab.runner.Write/Start", `{"id":"a","image":"localhost/i","label":"`+label+`"}`, nil), service.InvalidArgument)
	}
	call(t, h, "/sealab.runner.Write/Start", `{"id":"a","image":"localhost/i","label":"`+strings.Repeat("x", 64)+`"}`, &struct{}{})
	call(t, h, "/sealab.runner.Write/Start", `{"id":"b","image":"localhost/i","label":""}`, &struct{}{})
	call(t, h, "/sealab.runner.Write/Start", `{"id":"c","image":"localhost/i","label":"ä \"q\" %t $HOME"}`, &struct{}{})
	var runs struct{ Tasks []Task }
	call(t, h, "/sealab.runner.Read/List", `{}`, &runs)
	got := map[string]*string{}
	for _, r := range runs.Tasks {
		got[r.ID] = r.Label
	}
	if got["a"] == nil || *got["a"] != strings.Repeat("x", 64) || got["b"] == nil || *got["b"] != "" || got["c"] == nil || *got["c"] != `ä "q" %t $HOME` {
		t.Fatalf("labels %q %q %q", deref(got["a"]), deref(got["b"]), deref(got["c"]))
	}
	if d := f.units["sealab-realm-b.service"].Description; d != `sealab task ""` {
		t.Fatalf("the description of an empty label is %q", d)
	}
}

func deref(s *string) string {
	if s == nil {
		return "<none>"
	}
	return strconv.Quote(*s)
}

// The least processes_max is sealab's rule, and the prose says so with no
// reason that names the backend.
func TestStartRefusesAProcessLimitBelowTheLeast(t *testing.T) {
	h, f, _ := newRunner(t, "a")
	w := call(t, h, "/sealab.runner.Write/Start", fmt.Sprintf(`{"id":"a","image":"localhost/i","processes_max":%d}`, MinProcesses-1), nil)
	wantCode(t, w, service.InvalidArgument)
	if !strings.Contains(w.Body.String(), strconv.Itoa(MinProcesses)) {
		t.Fatalf("the refusal %s does not give the least value", w.Body.String())
	}
	call(t, h, "/sealab.runner.Write/Start", fmt.Sprintf(`{"id":"a","image":"localhost/i","processes_max":%d}`, MinProcesses), &struct{}{})
	if got := f.slices["sealab-realm-a.slice"].TasksMax; got != MinProcesses {
		t.Fatalf("TasksMax %d", got)
	}
	// The prose gives the least value.
	for _, e := range servicetest.Check(t, h, WriteService).Endpoints {
		if e.Name != "Start" {
			continue
		}
		var in struct {
			Properties map[string]struct{ Description string }
		}
		json.Unmarshal(e.InputSchema, &in)
		least := "least value is " + strconv.Itoa(MinProcesses)
		if !strings.Contains(in.Properties["processes_max"].Description, least) || !strings.Contains(e.Description, "below "+strconv.Itoa(MinProcesses)) {
			t.Errorf("the prose of Start does not give the least processes_max %d", MinProcesses)
		}
	}
}

// A value that podman would read as an option, or that would split one
// argument into two fields, must not reach the argument list.
func TestStartRefusesInputThatWouldChangeThePodmanCommand(t *testing.T) {
	for name, body := range map[string]string{
		"no image":               `{"id":"a"}`,
		"image with a transport": `{"id":"a","image":"oci-archive:/etc/passwd"}`,
		"image is a short name":  `{"id":"a","image":"ubuntu:24.04"}`,
		"image is an option":     `{"id":"a","image":"--privileged"}`,
		"id with a slash":        `{"id":"a/b","image":"localhost/i"}`,
		"id with a dot":          `{"id":"a.b","image":"localhost/i"}`,
		"id with a dash":         `{"id":"a-b","image":"localhost/i"}`,
		"id in upper case":       `{"id":"ABC","image":"localhost/i"}`,
		"id too long":            `{"id":"` + strings.Repeat("a", 33) + `","image":"localhost/i"}`,
		"env key with equals":    `{"id":"a","image":"localhost/i","env":{"A=B":"c"}}`,
		"env key empty":          `{"id":"a","image":"localhost/i","env":{"":"c"}}`,
		"env key with a dash":    `{"id":"a","image":"localhost/i","env":{"-e":"c"}}`,
		"a mount":                `{"id":"a","image":"localhost/i","mounts":[{"source":"/","target":"/data"}]}`,
		"a network option":       `{"id":"a","image":"localhost/i","network":"host"}`,
		"a negative limit":       `{"id":"a","image":"localhost/i","memory_max":-1}`,
	} {
		h, f, _ := newRunner(t, "a")
		w := call(t, h, "/sealab.runner.Write/Start", body, nil)
		var e service.Error
		json.Unmarshal(w.Body.Bytes(), &e)
		if e.Code != service.InvalidArgument {
			t.Errorf("%s: answer %d %s, want invalid_argument", name, w.Code, w.Body.String())
		}
		if len(f.order) != 0 {
			t.Errorf("%s: units were made: %v", name, f.order)
		}
	}
}

// The tree of these tests: /a holds /a/b and /a/c, /a/b holds /a/b/d, and /ab
// and /x are siblings of /a.
func tree(f *fakeManager) {
	one := 1
	f.add("/a", `sealab task "work-a"`, "active")
	f.add("/a/b", "sealab task", "activating")
	f.add("/a/c", `sealab task ""`, "failed")
	f.units["sealab-realm-a-c.service"] = Unit{Name: "sealab-realm-a-c.service", Description: `sealab task ""`, Active: "failed", ExitCode: &one}
	f.add("/a/b/d", "sealab task", "")
	f.add("/ab", "sealab task", "active")
	f.add("/x", "sealab task", "inactive")
	f.units["sealab-linker.service"] = Unit{Name: "sealab-linker.service", Active: "active"}
	f.units["sealab-realm.slice"] = Unit{Name: "sealab-realm.slice", Active: "active"}
}

func label(s string) *string { return &s }

func TestListGivesTheTasksOfTheScopeAndTheirParentsInIt(t *testing.T) {
	h, f, _ := newRunner(t)
	tree(f)
	one, zero := 1, 0
	for scope, want := range map[string][]Task{
		"/": {
			{ID: "a", Label: label("work-a"), State: "running"},
			{ID: "ab", State: "running"},
			{ID: "b", Parent: "a", State: "starting"},
			{ID: "c", Parent: "a", Label: label(""), State: "failed", ExitCode: &one, Reason: "self"},
			{ID: "d", Parent: "b", State: "exited", ExitCode: &zero, Reason: "self"},
			{ID: "x", State: "exited", ExitCode: &zero, Reason: "self"},
		},
		"/a": {
			{ID: "a", Label: label("work-a"), State: "running"},
			{ID: "b", Parent: "a", State: "starting"},
			{ID: "c", Parent: "a", Label: label(""), State: "failed", ExitCode: &one, Reason: "self"},
			{ID: "d", Parent: "b", State: "exited", ExitCode: &zero, Reason: "self"},
		},
		"/a/b":    {{ID: "b", State: "starting"}, {ID: "d", Parent: "b", State: "exited", ExitCode: &zero, Reason: "self"}},
		"/a/b/d":  {{ID: "d", State: "exited", ExitCode: &zero, Reason: "self"}},
		"/ab":     {{ID: "ab", State: "running"}},
		"/absent": {},
	} {
		var out struct{ Tasks []Task }
		callAs(t, h, scope, "/sealab.runner.Read/List", ``, &out)
		if !reflect.DeepEqual(out.Tasks, want) {
			t.Errorf("scope %s: tasks\n got %s\nwant %s", scope, showAll(out.Tasks), showAll(want))
		}
	}
}

func showAll(tasks []Task) string {
	var b strings.Builder
	for _, task := range tasks {
		fmt.Fprintf(&b, "%s ", show(task))
	}
	return b.String()
}

// A task outside the scope gets the answer of an id that no task has: the
// same status, headers and body.
func TestGetOutsideTheScopeIsNotFoundAsAnUnknownID(t *testing.T) {
	h, f, _ := newRunner(t)
	tree(f)
	var task Task
	callAs(t, h, "/a", "/sealab.runner.Read/Get", `{"id":"d"}`, &task)
	if task.ID != "d" || task.Parent != "b" || task.State != "exited" {
		t.Fatalf("task %s", show(task))
	}
	task = Task{}
	callAs(t, h, "/a", "/sealab.runner.Read/Get", `{"id":"a"}`, &task)
	if task.ID != "a" || task.Parent != "" {
		t.Fatalf("the scope's own task %s", show(task))
	}
	unknown := callAs(t, h, "/ab", "/sealab.runner.Read/Get", `{"id":"nosuch"}`, nil)
	wantCode(t, unknown, service.NotFound)
	for _, c := range []struct{ scope, id string }{{"/ab", "a"}, {"/ab", "d"}, {"/a/b", "a"}, {"/a/b", "c"}, {"/a", "ab"}} {
		w := callAs(t, h, c.scope, "/sealab.runner.Read/Get", `{"id":"`+c.id+`"}`, nil)
		if w.Code != unknown.Code || w.Body.String() != unknown.Body.String() || !reflect.DeepEqual(w.Header(), unknown.Header()) {
			t.Errorf("%s in %s: %d %v %s, want %d %v %s", c.id, c.scope, w.Code, w.Header(), w.Body.String(), unknown.Code, unknown.Header(), unknown.Body.String())
		}
	}
	wantCode(t, call(t, h, "/sealab.runner.Read/Get", `{"id":"*"}`, nil), service.InvalidArgument)
}

// A Stop ends the services of a task in the scope and below it, and leaves
// every slice, so that each task stays readable.
func TestStopEndsTheTasksOfARealmInTheScopeAndKeepsTheirSlices(t *testing.T) {
	_, h, f, _ := outputRunner(t, 0)
	tree(f)
	wantCode(t, callAs(t, h, "/ab", "/sealab.runner.Write/Stop", `{"id":"b"}`, nil), service.NotFound)
	wantCode(t, callAs(t, h, "/a/c", "/sealab.runner.Write/Stop", `{"id":"b"}`, nil), service.NotFound)
	if !stopTask(t, h, "/a", "b") {
		t.Fatal("the stop is not done")
	}
	if !reflect.DeepEqual(f.ended, []string{"sealab-realm-a-b"}) || len(f.stops) != 0 {
		t.Fatalf("ended %v, stopped %v", f.ended, f.stops)
	}
	for _, name := range []string{"sealab-realm-a-b.slice", "sealab-realm-a-b-d.slice", "sealab-realm-a-c.service"} {
		if _, ok := f.units[name]; !ok {
			t.Errorf("%s is gone", name)
		}
	}
	if got, _ := getTask(t, h, "/a", "b"); got.State != "stopped" {
		t.Fatalf("b after the stop: %s", got)
	}
	wantCode(t, call(t, h, "/sealab.runner.Write/Stop", `{"id":"../x"}`, nil), service.InvalidArgument)
	// A task whose unit is gone and whose slice stays has ended: a Stop is
	// done at once, and asks systemd for nothing.
	if !stopTask(t, h, "/", "x") || len(f.ended) != 1 {
		t.Fatalf("a Stop of an ended task asked for %v", f.ended)
	}
}

// A Remove stops the slice of a task in the scope that has ended, which ends
// and clears everything below it. A task that is starting or running is not
// removed.
func TestRemoveStopsTheSliceOfATaskInTheScope(t *testing.T) {
	h, f, _ := newRunner(t)
	tree(f)
	wantCode(t, callAs(t, h, "/ab", "/sealab.runner.Write/Remove", `{"id":"b"}`, nil), service.NotFound)
	wantCode(t, callAs(t, h, "/a", "/sealab.runner.Write/Remove", `{"id":"b"}`, nil), service.InvalidArgument)
	stopTask(t, h, "/a", "b")
	callAs(t, h, "/a", "/sealab.runner.Write/Remove", `{"id":"b"}`, &struct{}{})
	if !reflect.DeepEqual(f.stops, []string{"sealab-realm-a-b"}) {
		t.Fatalf("stops %v", f.stops)
	}
	for _, name := range []string{"sealab-realm-a-b.slice", "sealab-realm-a-b.service", "sealab-realm-a-b-d.slice"} {
		if _, ok := f.units[name]; ok {
			t.Errorf("%s remains", name)
		}
	}
	if _, ok := f.units["sealab-realm-a-c.service"]; !ok {
		t.Error("the sibling's unit went too")
	}
	wantCode(t, callAs(t, h, "/a", "/sealab.runner.Write/Remove", `{"id":"b"}`, nil), service.NotFound)
	wantCode(t, call(t, h, "/sealab.runner.Write/Remove", `{"id":"../x"}`, nil), service.InvalidArgument)
	// A task whose unit is gone and whose slice stays is removed as any other.
	call(t, h, "/sealab.runner.Write/Remove", `{"id":"x"}`, &struct{}{})
}

func TestEveryRequestNeedsExactlyOneScope(t *testing.T) {
	h, f, _ := newRunner(t, "a")
	tree(f)
	for _, req := range []struct{ method, path, body string }{
		{"POST", "/sealab.runner.Read/List", `{}`},
		{"POST", "/sealab.runner.Read/Get", `{"id":"a"}`},
		{"POST", "/sealab.runner.Write/Stop", `{"id":"a"}`},
		{"POST", "/sealab.runner.Write/Remove", `{"id":"a"}`},
		{"POST", "/sealab.runner.Write/Start", `{"id":"a","image":"localhost/i"}`},
		{"GET", "/sealab.runner.Read", ``},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(req.method, "http://sealab"+req.path, strings.NewReader(req.body)))
		wantCode(t, w, service.InvalidArgument)
		r := servicetest.NewRequest("/", req.method, req.path, req.body)
		r.Header.Add(service.ScopeHeader, "/a")
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		wantCode(t, w, service.InvalidArgument)
	}
	if len(f.stops) != 0 || len(f.ended) != 0 || len(f.order) != 0 {
		t.Fatalf("a call acted: stops %v and %v, made %v", f.stops, f.ended, f.order)
	}
}

func TestTheReadServiceCannotStartStopOrRemove(t *testing.T) {
	h, f, _ := newRunner(t)
	for _, path := range []string{"/sealab.runner.Read/Start", "/sealab.runner.Read/Stop", "/sealab.runner.Read/Remove"} {
		wantCode(t, call(t, h, path, `{"id":"one","image":"localhost/i"}`, nil), service.NotFound)
	}
	if len(f.started) != 0 {
		t.Fatalf("a unit was started: %v", f.started)
	}
}

func TestBothServicesDescribeThemselvesCompletely(t *testing.T) {
	h, _, _ := newRunner(t)
	for name, endpoints := range map[string][]string{
		ReadService:  {"List", "Get", "Wait", "Output", "Version", "Volumes"},
		WriteService: {"Start", "Make", "Limit", "Stop", "Remove", "MakeVolume", "RemoveVolume", "CheckTethers"},
	} {
		d := servicetest.Check(t, h, name)
		var got []string
		for _, e := range d.Endpoints {
			got = append(got, e.Name)
			if len(e.Examples) == 0 && e.InputSchema != nil {
				t.Errorf("%s/%s has no example", name, e.Name)
			}
		}
		if !reflect.DeepEqual(got, endpoints) {
			t.Errorf("%s: endpoints %v, want %v", name, got, endpoints)
		}
	}
}

// An attached task starts as any task does, with Start and a caller: the
// Runner takes no byte of a task.
func TestTheRunnerServesNoStartForeground(t *testing.T) {
	h, f, _ := newRunner(t, "ab12")
	w := servicetest.Serve(h, "/", "POST", "/"+WriteService+"/StartForeground", `{"id":"ab12","image":"localhost/i"}`)
	if w.Code != http.StatusNotFound || len(f.order) != 0 {
		t.Errorf("answer %d %s, made %q; want 404 and nothing", w.Code, w.Body, f.order)
	}
}

func TestAMalformedBodySaysWhichMemberIsWrong(t *testing.T) {
	h, f, _ := newRunner(t)
	for body, want := range map[string]string{
		`{"id":"a"}`:              `missing member "image"`,
		`{"image":"localhost/i"}`: `missing member "id"`,
		`{"id":"a","image":"localhost/i","Image":"j"}`:         `unknown member "Image"`,
		`{"id":"a","image":"localhost/i","args":"sh"}`:         `at args: want array, got string`,
		`{"id":"a","image":"localhost/i","networks":["x"]}`:    `unknown member "networks"`,
		`{"id":"a","image":"localhost/i","mounts":[]}`:         `unknown member "mounts"`,
		`{"id":"a","image":"localhost/i","args":null}`:         `at args: want array, got null`,
		`{"id":"a","image":"localhost/i","label":null}`:        `at label: want string, got null`,
		`{"id":"a","image":"localhost/i","env":null}`:          `at env: want object, got null`,
		`{"id":"a","image":"localhost/i","processes_max":"1"}`: `at processes_max: want integer, got string`,
	} {
		w := call(t, h, "/"+WriteService+"/Start", body, nil)
		var e service.Error
		json.Unmarshal(w.Body.Bytes(), &e)
		if e.Code != service.InvalidArgument || !strings.Contains(e.Message, want) {
			t.Errorf("body %s: answer %d %s, want invalid_argument that says %q", body, w.Code, w.Body.String(), want)
		}
	}
	if len(f.order) != 0 {
		t.Fatalf("a unit was made: %v", f.order)
	}
}

func TestAnEmptyListIsAnEmptyArrayAndNeverNull(t *testing.T) {
	h, _, _ := newRunner(t)
	w := call(t, h, "/"+ReadService+"/List", `{}`, nil)
	if got := strings.TrimSpace(w.Body.String()); got != `{"tasks":[]}` {
		t.Errorf("List of no tasks answers %s", got)
	}
	// outputSchema does not allow null, so a null answer fails here.
	servicetest.Output(t, h, ReadService, "List", []byte(`{"tasks":[]}`))
}

func TestValidImageAcceptsOnlyFullNamesOfImages(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("a1", 32)
	for _, name := range []string{
		"quay.io/podman/stable:latest",
		"localhost/sealab:dev",
		"docker.io/library/ubuntu:24.04",
		"localhost:5000/a/b",
		"localhost/a" + digest,
		"quay.io/a/b.c_d__e--f:v1.2-3" + digest,
		"registry.example.com:443/x/y",
	} {
		if !ValidImage(name) {
			t.Errorf("%q is refused, want accepted", name)
		}
	}
	for _, name := range []string{
		"oci-archive:/run/user/1007/imgtest/a.tar", "oci-archive:/etc/passwd", "dir:/etc",
		"docker://docker.io/library/alpine", "containers-storage:localhost/sealab:dev",
		"containers-storage:[overlay@/tmp/x]busybox", "docker-daemon:a:b", "oci:/x", "sif:/x",
		"dir:5/x", "ubuntu:24.04", "ubuntu", "myhost/x", "-x", "", "--privileged",
		"localhost/a b", "localhost/a\n", "\nlocalhost/a", "LOCALHOST/a", "localhost/A",
		"localhost//a", "localhost/a:", "localhost/a@sha256:short", "localhost/a:-x",
		"localhost/a:" + strings.Repeat("x", 129), "localhost/a/", "localhost/-a", "localhost/a-",
		"localhost/a___b", "localhost/a..b", "localhost:/a", "localhost:x/a", ".localhost/a",
		"localhost/a" + digest + "x", "localhost/a@sha256:" + strings.Repeat("A", 64),
		strings.Repeat("a1", 32), "sha256:" + strings.Repeat("a1", 32),
	} {
		if ValidImage(name) {
			t.Errorf("%q is accepted, want refused", name)
		}
	}
}

// An error that quotes the body stays far below the 1 MiB that a client reads
// of one answer, also when JSON makes each byte of the quote six.
func TestAnErrorOfAHugeIDStaysSmall(t *testing.T) {
	h, _, _ := newRunner(t)
	body := `{"id":"` + strings.Repeat("&", 1<<20-16) + `"}`
	for _, p := range []string{"/" + ReadService + "/Get", "/" + WriteService + "/Stop", "/" + WriteService + "/Remove", "/" + ReadService + "/Output"} {
		w := servicetest.Serve(h, "/", "POST", p, body)
		wantCode(t, w, service.InvalidArgument)
		if w.Body.Len() > 64<<10 {
			t.Errorf("%s: an error of %d bytes", p, w.Body.Len())
		}
	}
}

// The largest task that List can show fits maxTaskJSON, so MaxListTasks tasks
// fit in 1 MiB.
func TestTheLargestTaskFitsItsBound(t *testing.T) {
	label := strings.Repeat("<", maxLabel)
	id := strings.Repeat("z", 32)
	task := Task{ID: id, Parent: id, Label: &label, State: "starting", ExitCode: code(-1 << 31), Reason: ReasonStopped,
		OutputKept: 1<<63 - 1, OutputDropped: 1<<63 - 1}
	b, _ := json.Marshal(task)
	if len(b)+1 > maxTaskJSON {
		t.Fatalf("a task of %d bytes, and the bound is %d", len(b), maxTaskJSON)
	}
	if n := len(`{"tasks":[]}`) + MaxListTasks*maxTaskJSON; n > 1<<20 {
		t.Fatalf("%d tasks take up to %d bytes", MaxListTasks, n)
	}
}

// List refuses a scope with more tasks than fit in 1 MiB, with a small error,
// and does not build the answer.
func TestListRefusesMoreTasksThanFitInAnAnswer(t *testing.T) {
	h, f, _ := newRunner(t)
	for i := range MaxListTasks + 1 {
		f.add("/r"+strconv.Itoa(i), `sealab task "`+strings.Repeat("<", maxLabel)+`"`, "active")
	}
	w := call(t, h, "/"+ReadService+"/List", `{}`, nil)
	wantCode(t, w, service.Internal)
	if w.Body.Len() > 4<<10 || !strings.Contains(w.Body.String(), strconv.Itoa(MaxListTasks)) {
		t.Fatalf("answer of %d bytes: %.200s", w.Body.Len(), w.Body.String())
	}
	delete(f.units, "sealab-realm-r0.slice")
	delete(f.units, "sealab-realm-r0.service")
	w = call(t, h, "/"+ReadService+"/List", `{}`, nil)
	if w.Code != http.StatusOK || w.Body.Len() > 1<<20 {
		t.Fatalf("List of %d tasks: %d with %d bytes", MaxListTasks, w.Code, w.Body.Len())
	}
}

// isSeatAsk reports whether argv asks the host about the program of the seat.
func isSeatAsk(argv []string) bool { return len(argv) > 2 && argv[2] == seatScript }

// dupFile returns a copy of f, as systemd keeps one of a unit's descriptor, or
// nil for none.
func dupFile(f *os.File) (*os.File, error) {
	if f == nil {
		return nil, nil
	}
	fd, err := syscall.Dup(int(f.Fd()))
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), f.Name()), nil
}
