package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/godbus/dbus/v5"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// checkStub stands in for sealab-tether check: it takes one rule, and refuses
// every other text with status 2 and a reason on standard error.
const checkStub = `#!/bin/sh
[ "$#" = 3 ] && [ "$1 $2" = "check --allow" ] || { echo "sealab-tether: not a check: $*" >&2; exit 64; }
case $3 in
"out tls to api.example.com:443") exit 0 ;;
"out crash") exit 1 ;;
esac
printf 'sealab-tether: no such allowance: %s\n' "$3" >&2
exit 2
`

const noSealabTetherMessage = `this host has no sealab-tether, so no task starts with tethers: see "Tethers" in docs/reference/install.md`

// sealabTetherRunner returns a Runner with the sealab-tether at path, whose asks run here as
// the unit would run them on the host.
func sealabTetherRunner(t *testing.T, program string) (http.Handler, *fakeManager) {
	t.Helper()
	f := newFake()
	f.answer = func(argv []string) ([]byte, error) {
		return exec.Command(argv[0], argv[1:]...).Output()
	}
	r := &Runner{Manager: f, Podman: "/usr/bin/podman", Realms: t.TempDir(), SealabTether: program}
	return service.Handler(r.Services()...), f
}

func stubSealabTether(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sealab-tether")
	if err := os.WriteFile(path, []byte(checkStub), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func checkTethersCall(t *testing.T, h http.Handler, texts ...string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"tethers": texts})
	if err != nil {
		t.Fatal(err)
	}
	return call(t, h, "/"+WriteService+"/CheckTethers", string(body), nil)
}

func wantError(t *testing.T, w *httptest.ResponseRecorder, code string, says ...string) {
	t.Helper()
	wantCode(t, w, code)
	var e service.Error
	json.Unmarshal(w.Body.Bytes(), &e)
	for _, s := range says {
		if !strings.Contains(e.Message, s) {
			t.Errorf("the message %q does not say %q", e.Message, s)
		}
	}
}

func TestCheckTethersTakesWhatSealabTetherTakes(t *testing.T) {
	program := stubSealabTether(t)
	h, f := sealabTetherRunner(t, program)
	w := checkTethersCall(t, h, "out tls to api.example.com:443", "out tls to api.example.com:443")
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "{}" {
		t.Fatalf("answer %d %s", w.Code, w.Body)
	}
	if len(f.asks) != 1 {
		t.Fatalf("%d units, want one: %q", len(f.asks), f.asks)
	}
}

func TestCheckTethersGivesTheReasonOfSealabTether(t *testing.T) {
	h, _ := sealabTetherRunner(t, stubSealabTether(t))
	w := checkTethersCall(t, h, "out tls to api.example.com:443", "out nothing")
	wantError(t, w, service.InvalidArgument, `"out nothing" is no rule`, "sealab-tether: no such allowance: out nothing")
}

// A text is an argument of sealab-tether, and no part of the shell's program.
func TestCheckTethersRunsNoWordOfAText(t *testing.T) {
	h, f := sealabTetherRunner(t, stubSealabTether(t))
	mark := filepath.Join(t.TempDir(), "ran")
	text := `out $(touch ` + mark + `) "& touch ` + mark + `& "`
	wantError(t, checkTethersCall(t, h, text), service.InvalidArgument, "no such allowance: "+text)
	if _, err := os.Lstat(mark); err == nil {
		t.Fatal("a word of the text ran")
	}
	argv := f.asks[0]
	if argv[0] != "/bin/sh" || argv[1] != "-c" || strings.Contains(argv[2], "touch") || argv[len(argv)-1] != text {
		t.Fatalf("the unit runs %q", argv)
	}
}

func TestCheckTethersOfAHostWithNoSealabTether(t *testing.T) {
	for name, program := range map[string]string{"no option": "", "no program": filepath.Join(t.TempDir(), "sealab-tether")} {
		t.Run(name, func(t *testing.T) {
			h, f := sealabTetherRunner(t, program)
			wantError(t, checkTethersCall(t, h, "out tls to api.example.com:443"), service.Unavailable, noSealabTetherMessage)
			if program == "" && len(f.asks) != 0 {
				t.Errorf("a unit ran with no sealab-tether: %q", f.asks)
			}
		})
	}
}

// An empty list asks only whether the host can check a tether.
func TestCheckTethersOfAnEmptyList(t *testing.T) {
	h, f := sealabTetherRunner(t, stubSealabTether(t))
	w := call(t, h, "/"+WriteService+"/CheckTethers", `{"tethers":[]}`, nil)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "{}" {
		t.Errorf("with sealab-tether: answer %d %s", w.Code, w.Body)
	}
	if len(f.asks) != 1 {
		t.Errorf("with sealab-tether: %d units, want one: %q", len(f.asks), f.asks)
	}
	for name, program := range map[string]string{"no option": "", "no program": filepath.Join(t.TempDir(), "sealab-tether")} {
		t.Run(name, func(t *testing.T) {
			h, _ := sealabTetherRunner(t, program)
			w := call(t, h, "/"+WriteService+"/CheckTethers", `{"tethers":[]}`, nil)
			wantError(t, w, service.Unavailable, noSealabTetherMessage)
		})
	}
}

// A status that is neither of sealab-tether check's two says nothing of the text.
func TestCheckTethersThatSealabTetherDoesNotAnswer(t *testing.T) {
	h, f := sealabTetherRunner(t, stubSealabTether(t))
	wantError(t, checkTethersCall(t, h, "out crash"), service.Internal)
	f.answer = func([]string) ([]byte, error) { return nil, context.DeadlineExceeded }
	wantError(t, checkTethersCall(t, h, "out crash"), service.Internal)
	f.answer = func([]string) ([]byte, error) { return nil, nil }
	wantError(t, checkTethersCall(t, h, "out crash"), service.Internal)
}

// The bounds of a text are those of the root's tethers, so that a text that
// passes here is one that a start takes.
func TestCheckTethersBoundsItsTextsBeforeItAsks(t *testing.T) {
	h, f := sealabTetherRunner(t, stubSealabTether(t))
	for _, c := range []struct {
		texts []string
		says  string
	}{
		{make([]string, MaxRules+1), "a task has at most 64 rules"},
		{[]string{"tls to a:443"}, `is no rule: it starts with "in " or "out "`},
		{[]string{"out tls\nto a:443"}, "is no rule: it holds printable ASCII alone"},
		{[]string{"out tls to a:443,b:443"}, "holds a comma: a semicolon goes between two rules"},
		{[]string{"out tls to a:443; out tls to b:443"}, "holds a semicolon: a text here is one rule"},
		{[]string{"out " + strings.Repeat("a", 1021)}, "is no rule: it has at most 1024 bytes"},
	} {
		wantError(t, checkTethersCall(t, h, c.texts...), service.InvalidArgument, c.says)
	}
	if len(f.asks) != 0 {
		t.Errorf("a unit ran: %q", f.asks)
	}
}

// tetherStart is a Runner on the real Systemd and a stand-in bus, with a task
// that has tethers and has a part of a volume.
func tetherStart(t *testing.T) (bus *wireBus, r *Runner) {
	t.Helper()
	bus, m := newWireBus(t)
	answer := func(argv []string) []byte {
		switch {
		case slices.Contains(argv, "--filter=label="+VolumeLabel):
			return []byte(`[{"Name":"sealab-vol-team-src","Mountpoint":"/srv/src","Labels":{"sealab.volume":"team.src"}}]`)
		case slices.Contains(argv, "--filter=label="+RealmLabel):
			return []byte("[]")
		}
		return []byte(strings.Repeat("directory\n", len(argv)-slices.Index(argv, "--")-1))
	}
	r = &Runner{Manager: askedOf{m, answer}, Podman: "/usr/bin/podman", SealabTether: "/opt/sealab-tether", Realms: t.TempDir(), Output: t.TempDir(),
		SystemdCat: "/usr/bin/systemd-cat"}
	if err := os.Mkdir(filepath.Join(r.Realms, "ab12"), 0o700); err != nil {
		t.Fatal(err)
	}
	return bus, r
}

func startWithTethers(t *testing.T, r *Runner, in StartInput) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return call(t, service.Handler(r.Services()...), "/"+WriteService+"/Start", string(body), nil)
}

// callOf returns the call that made unit.
func (b *wireBus) callOf(t *testing.T, unit string) wireCall {
	t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.calls {
		if c.unit == unit {
			return c
		}
	}
	t.Fatalf("no unit %s was made", unit)
	return wireCall{}
}

// execOf returns the arguments and the flags of the one command of a property
// such as ExecStartEx.
func execOf(t *testing.T, props [][]any, name string) (argv, flags []string) {
	t.Helper()
	v, ok := prop(props, name).([][]any)
	if !ok || len(v) != 1 {
		t.Fatalf("%s is %v", name, prop(props, name))
	}
	return v[0][1].([]string), v[0][2].([]string)
}

// fileOf names what the descriptor of the property name is open on.
func fileOf(t *testing.T, props [][]any, name string) string {
	t.Helper()
	fd, ok := prop(props, name).(dbus.UnixFD)
	if !ok {
		t.Fatalf("%s is %v", name, prop(props, name))
	}
	to, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
	if err != nil {
		t.Fatal(err)
	}
	return to
}

var tetherInput = StartInput{
	ID: "ab12", Image: "localhost/client:dev",
	Tethers: []string{"out tls to api.example.com:443", "in tcp 8080 from host"},
	Volumes: []Volume{{Name: "team.src", Path: "/vol/src", Part: "d"}},
}

// listenAndWait is servicetest.Listen, with a wait for each handler at the end
// of the test. The handler of a StartForeground stops the task when the answer
// is cut, and writes in the directories of the test.
func listenAndWait(t *testing.T, h http.Handler) string {
	t.Helper()
	var handlers sync.WaitGroup
	t.Cleanup(handlers.Wait)
	return servicetest.Listen(t, http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		handlers.Add(1)
		defer handlers.Done()
		h.ServeHTTP(w, req)
	}))
}

// startAttached is StartForeground of in. The answer stays open until the test
// ends.
func startAttached(t *testing.T, r *Runner, in StartInput) {
	t.Helper()
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	sock := listenAndWait(t, service.Handler(r.Services()...))
	resp := servicetest.Post(t, sock, "/", startForegroundPath, strings.NewReader(string(body)+"\n"))
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		said, _ := io.ReadAll(resp.Body)
		t.Fatalf("StartForeground answered %d %s", resp.StatusCode, said)
	}
}

// For an attached task, one call makes the task's unit and the unit that holds
// its network, and the
// two are tied so that a network that does not start still gives a task that
// runs and fails.
func TestAStartWithTethersMakesTheTethersUnitInTheSameCall(t *testing.T) {
	bus, r := tetherStart(t)
	startAttached(t, r, tetherInput)
	task := bus.callOf(t, "sealab-realm-ab12.service")
	loggers := []string{"sealab-log-ab12.service", "sealab-tetherlog-ab12.service"}
	for name, want := range map[string][]string{
		"Wants": {"sealab-tether-ab12.service"},
		"After": append(slices.Clone(loggers), "sealab-tether-ab12.service"),
	} {
		if got := prop(task.props, name); !reflect.DeepEqual(got, want) {
			t.Errorf("the task's %s is %v, want %v", name, got, want)
		}
	}
	for _, name := range []string{"BindsTo", "Requires"} {
		if got := prop(task.props, name); got != nil {
			t.Errorf("the task has %s %v", name, got)
		}
	}
	at := filepath.Join(r.Output, "tethers.d", "ab12")
	if info, err := os.Stat(filepath.Dir(at)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the directory of %s: %v, %v", at, info, err)
	}
	argv, _ := execOf(t, task.props, "ExecStartEx")
	// The task has a part of a volume, so a shell runs podman run.
	if argv[0] != "/usr/bin/podman" || argv[1] != "unshare" {
		t.Errorf("the task waits for a route, or runs %q", argv)
	}
	image := slices.Index(argv, "localhost/client:dev")
	for _, option := range []string{
		"--network=ns:" + at, "--dns=10.255.255.1", "--dns-search=.", "--hosts-file=none",
		"--add-host=host.sealab.internal:10.255.255.1", "--add-host=host.rasta.internal:10.255.255.1",
		"--pid=private", "--ipc=private", "--userns=host",
		"--ulimit=nofile=131072:131072",
		// Today's options stay.
		"--read-only", "--cap-drop=all", "--security-opt=no-new-privileges",
	} {
		if i := slices.Index(argv, option); i < 0 || i > image {
			t.Errorf("the task's podman has no option %s: %q", option, argv)
		}
	}
	if slices.Contains(argv, "--network=none") {
		t.Errorf("the task has no network: %q", argv)
	}

	if len(task.aux) != 1 || task.aux[0][0] != "sealab-tether-ab12.service" {
		t.Fatalf("the auxiliary units are %v", task.aux)
	}
	tether := task.aux[0][1].([][]any)
	for name, want := range map[string]any{
		"Slice": "sealab-realm-ab12.slice", "Type": "notify", "NotifyAccess": "all",
		"StopWhenUnneeded": true, "CollectMode": "inactive-or-failed",
		"LimitNOFILE": uint64(524288), "LimitNOFILESoft": uint64(524288),
		"TimeoutStopUSec":   uint64(tetherStepTimeout / time.Microsecond),
		"SuccessExitStatus": []any{[]int32{1}, []int32{}},
	} {
		if got := prop(tether, name); !reflect.DeepEqual(got, want) {
			t.Errorf("the network unit's %s is %#v, want %#v", name, got, want)
		}
	}
	// The unit of the network prints into the log, so it too ends before the
	// loggers do.
	if got := prop(tether, "After"); !reflect.DeepEqual(got, loggers) {
		t.Errorf("the network unit's After is %v, want %v", got, loggers)
	}
	for _, name := range []string{"Wants", "BindsTo", "Requires"} {
		if got := prop(tether, name); got != nil {
			t.Errorf("the network unit has %s %v", name, got)
		}
	}
	run, flags := execOf(t, tether, "ExecStartEx")
	if want := []string{"/usr/bin/podman", "unshare", "/opt/sealab-tether", "up",
		"--allow", "out tls to api.example.com:443", "--allow", "in tcp 8080 from host",
		"--facts", "/dev/stdout", "--at", at}; !slices.Equal(run, want) {
		t.Errorf("the network unit runs %q, want %q", run, want)
	}
	if !slices.Equal(flags, []string{"no-env-expand"}) {
		t.Errorf("the network unit's command has the flags %q", flags)
	}
	post, flags := execOf(t, tether, "ExecStopPostEx")
	want := []string{"/bin/sh", "-c", `"$1" kill --signal=KILL "$2" >/dev/null 2>&1 && echo "sealab: the network of this task ended ($SERVICE_RESULT), so the task ends" >&2`, "sh", "/usr/bin/podman", "sealab-task-ab12"}
	if !slices.Equal(post, want) || !slices.Equal(flags, []string{"no-env-expand", "ignore-failure"}) {
		t.Errorf("after the network unit %q runs with %q", post, flags)
	}

	// The network unit's reason goes where the task's log goes, and its facts to a
	// logger of their own.
	logger := bus.callOf(t, "sealab-log-ab12.service")
	facts := bus.callOf(t, "sealab-tetherlog-ab12.service")
	// The log of an attached task comes to the Runner, which writes it to the
	// logger.
	log := fileOf(t, task.props, "StandardErrorFileDescriptor")
	if got := fileOf(t, logger.props, "StandardInputFileDescriptor"); got == log {
		t.Errorf("the task's standard error is the logger's own pipe %s", got)
	}
	if got := fileOf(t, tether, "StandardErrorFileDescriptor"); got != log {
		t.Errorf("the network unit's standard error is %s, and the task's %s", got, log)
	}
	out := fileOf(t, tether, "StandardOutputFileDescriptor")
	if got := fileOf(t, facts.props, "StandardInputFileDescriptor"); got != out || out == log {
		t.Errorf("the network unit's standard output is %s, its logger reads %s, and the task's %s", out, got, log)
	}
	// Each logger is sealab-tether's on its own file, in the slice of the task's
	// realm. A stop sends it no signal that ends it, so that it writes what its
	// pipe holds, and kills it after a bound.
	for name, c := range map[string]struct {
		call wireCall
		file string
	}{"the log": {logger, "ab12.log"}, "the facts": {facts, "ab12.facts"}} {
		argv, _ := execOf(t, c.call.props, "ExecStartEx")
		if want := []string{"/opt/sealab-tether", "log", "--keep", "16777216", filepath.Join(r.Output, c.file)}; !slices.Equal(argv, want) {
			t.Errorf("the logger of %s runs %q, want %q", name, argv, want)
		}
		for prop_, want := range map[string]any{
			"Slice": "sealab-realm-ab12.slice", "KillSignal": int32(syscall.SIGCONT),
			"TimeoutStopUSec": uint64(2000000), "StandardOutput": "journal", "StandardError": "journal",
		} {
			if got := prop(c.call.props, prop_); !reflect.DeepEqual(got, want) {
				t.Errorf("the logger of %s has %s %#v, want %#v", name, prop_, got, want)
			}
		}
	}
}

func TestAStartThatAsksForTethersWronglyMakesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Runner, *StartInput)
		code   string
		says   string
	}{
		"a network too":         {func(_ *Runner, in *StartInput) { in.Network = "pasta" }, service.InvalidArgument, "tethers"},
		"two rules in one text": {func(_ *Runner, in *StartInput) { in.Tethers = []string{"out a; out b"} }, service.InvalidArgument, "a text here is one rule"},
		"too many":              {func(_ *Runner, in *StartInput) { in.Tethers = make([]string, MaxRules+1) }, service.InvalidArgument, "at most 64"},
		"no rule":               {func(_ *Runner, in *StartInput) { in.Tethers = []string{"out x", "--facts"} }, service.InvalidArgument, `"--facts"`},
		"a comma":               {func(_ *Runner, in *StartInput) { in.Tethers = []string{"out a,b"} }, service.InvalidArgument, "comma"},
		"no sealab-tether":      {func(r *Runner, _ *StartInput) { r.SealabTether = "" }, service.Unavailable, noSealabTetherMessage},
	} {
		t.Run(name, func(t *testing.T) {
			bus, r := tetherStart(t)
			in := tetherInput
			c.change(r, &in)
			wantError(t, startWithTethers(t, r, in), c.code, c.says)
			if len(bus.calls) != 0 {
				t.Errorf("a unit was made: %v", bus.calls)
			}
			if left, err := os.ReadDir(r.Output); err != nil || len(left) != 0 {
				t.Errorf("the output directory holds %v, %v", left, err)
			}
		})
	}
}

// The text of what a network serves is for a reader of a process list, and it
// comes from a user. The network's unit has it printable and short, in its
// environment alone, and no start stops for it.
func TestTheNetworkUnitHasTheTextOfWhatItServes(t *testing.T) {
	for name, c := range map[string]struct{ given, want string }{
		"good":    {"svc/git git", "svc/git git"},
		"odd":     {`a "b" 'c' \d 100% %h $e`, `a "b" 'c' \d 100% %h $e`},
		"control": {"a\nb\x01c\x7f\u00e9\x00", "a?b?c????"},
		"long":    {strings.Repeat("x", 200), strings.Repeat("x", 128)},
		"empty":   {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			bus, r := tetherStart(t)
			in := tetherInput
			in.TetherFor = c.given
			startAttached(t, r, in)
			task := bus.callOf(t, "sealab-realm-ab12.service")
			var want any
			if c.want != "" {
				want = []string{"SEALAB_TETHER_FOR=" + c.want}
			}
			if got := prop(task.aux[0][1].([][]any), "Environment"); !reflect.DeepEqual(got, want) {
				t.Errorf("the network unit's Environment is %q, want %q", got, want)
			}
			if got := prop(task.props, "Environment"); got != nil {
				t.Errorf("the task's unit has the Environment %q", got)
			}
		})
	}
}

// Neither name of the units of a task's tethers is a realm's, so no listing of tasks, no
// watch and no stop of a stem takes one for a task.
func TestTheNamesOfATethersUnitsAreNoRealmsUnits(t *testing.T) {
	for _, n := range []names{{}, {base: "sealabother"}} {
		for name, want := range map[string]string{n.tether("ab12"): "-tether-ab12.service", n.tetherLogger("ab12"): "-tetherlog-ab12.service"} {
			if name != n.baseName()+want {
				t.Errorf("the name is %q, want %q", name, n.baseName()+want)
			}
			if n.owns(name) {
				t.Errorf("%+v owns %q", n, name)
			}
			if _, _, ok := n.parseUnit(name); ok {
				t.Errorf("%+v parses %q as a unit of a realm", n, name)
			}
			for _, p := range append(n.patterns(service.RootPath()), n.ofID("ab12")...) {
				if ok, _ := filepath.Match(p, name); ok {
					t.Errorf("the pattern %q matches %q", p, name)
				}
			}
		}
	}
}

// tethersLeft makes the files that sealab-tether leaves of the network of the task id.
func tethersLeft(t *testing.T, output, id string) []string {
	t.Helper()
	dir := filepath.Join(output, "tethers.d")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	files := []string{filepath.Join(dir, id), filepath.Join(dir, id+".lock")}
	for _, f := range files {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return files
}

func wantThere(t *testing.T, there bool, files []string) {
	t.Helper()
	for _, f := range files {
		if _, err := os.Lstat(f); (err == nil) != there {
			t.Errorf("%s: %v, want it there: %v", f, err, there)
		}
	}
}

func TestARemoveRemovesTheFilesOfTheTasksTethers(t *testing.T) {
	f := newFake()
	r := &Runner{Manager: f, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: t.TempDir()}
	f.add("/a", "sealab task", "failed")
	gone, kept := tethersLeft(t, r.Output, "a"), tethersLeft(t, r.Output, "b")
	call(t, service.Handler(r.Services()...), "/"+WriteService+"/Remove", `{"id":"a"}`, &struct{}{})
	wantThere(t, false, gone)
	wantThere(t, true, kept)
}

// A sweep removes the files of no task, and keeps those of each task that
// systemd holds.
func TestTheSweepRemovesTheTethersOfNoTask(t *testing.T) {
	r := &Runner{Manager: newFake(), Realms: t.TempDir(), Output: t.TempDir()}
	gone, kept := tethersLeft(t, r.Output, "gone"), tethersLeft(t, r.Output, "a")
	n, err := r.sweepOutputLocked([]Unit{{Name: "sealab-realm-a.slice", Description: "sealab task", Active: "active"}})
	if err != nil || n != 2 {
		t.Fatalf("the sweep removed %d files, %v; want 2", n, err)
	}
	wantThere(t, false, gone)
	wantThere(t, true, kept)
}

// The files of an earlier task of an id are not given to a new one, whose
// removal would be tried again against them.
func TestAStartRefusesAnIDWhoseTethersAreNotYetRemoved(t *testing.T) {
	bus, r := tetherStart(t)
	files := tethersLeft(t, r.Output, "ab12")
	wantError(t, startWithTethers(t, r, tetherInput), service.AlreadyExists, "not yet removed")
	wantThere(t, true, files)
	if len(bus.calls) != 0 {
		t.Errorf("a unit was made: %v", bus.calls)
	}
}

// The facts of a task are the file of the logger of its tethers. They are read
// as the log is, and the line "ready" of a log stays.
func TestOutputOfTheTetherStreamGivesTheFactsAsTheLogIsRead(t *testing.T) {
	_, _, sock, out := logRunner(t, 100)
	appendLog(t, out, "a.facts", "ready\nopen a\nrefuse b\n")
	appendLog(t, out, "a.log", "ready\n")
	for _, c := range []struct{ body, want string }{
		{`{"id":"a","stream":"tether"}`, "open a\nrefuse b\n"},
		{`{"id":"a","stream":"tether","lines":1}`, "refuse b\n"},
		{`{"id":"a","stream":"tether","lines":3}`, "open a\nrefuse b\n"},
		{`{"id":"a","stream":"stderr"}`, "ready\n"},
	} {
		if got := answerOf(t, sock, c.body); got != c.want {
			t.Errorf("%s: %q, want %q", c.body, got, c.want)
		}
	}
	resp := servicetest.Post(t, sock, "/", outputPath, strings.NewReader(`{"id":"a","stream":"tether","from":1}`))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("from of the facts answered %d", resp.StatusCode)
	}
}

// The facts name what a task reached, so they have the readers of its other
// streams: the realm of its maker reads them, and a realm outside gets the
// answer for a task that does not exist.
func TestTheFactsHaveTheReadersOfTheLog(t *testing.T) {
	m := &endable{fakeManager: newFake()}
	r := &Runner{Manager: m, Podman: "/usr/bin/podman", Realms: t.TempDir(), Output: t.TempDir()}
	m.add("/maker", "sealab task", "active")
	m.add("/maker/a", "sealab task", "active")
	m.add("/other", "sealab task", "active")
	printed(t, r.Output, "a", nil)
	appendLog(t, r.Output, "a.log", "open secret\n")
	appendLog(t, r.Output, "a.facts", "open secret\n")
	h := service.Handler(r.Services()...)
	outside := servicetest.Serve(h, "/other", "POST", outputPath, `{"id":"a","stream":"tether"}`)
	absent := servicetest.Serve(h, "/other", "POST", outputPath, `{"id":"nobody","stream":"tether"}`)
	wantCode(t, outside, service.NotFound)
	if outside.Body.String() != absent.Body.String() {
		t.Fatalf("outside: %s, absent: %s", outside.Body, absent.Body)
	}
	for _, stream := range []string{"stderr", "tether"} {
		w := servicetest.Serve(h, "/maker", "POST", outputPath, `{"id":"a","stream":"`+stream+`"}`)
		if w.Code != http.StatusOK || w.Body.String() != "open secret\n" {
			t.Errorf("the maker reads %s as %d %q", stream, w.Code, w.Body)
		}
	}
}

// A task that had no tether has no logger of facts, and so no facts.
func TestOutputOfTheTetherStreamOfATaskWithNoneIsEmpty(t *testing.T) {
	_, _, sock, _ := logRunner(t, 0)
	if got := answerOf(t, sock, `{"id":"a","stream":"tether"}`); got != "" {
		t.Fatalf("answer %q", got)
	}
}

// StartForeground with tethers ends with the task, while the unit of its network
// still holds the pipe of the log.
func TestStartForegroundWithTethersEndsWithTheTask(t *testing.T) {
	r, m, sock := foregroundRunner(t)
	r.SealabTether = "/opt/sealab-tether"
	resp := servicetest.Post(t, sock, "/", startForegroundPath, strings.NewReader(`{"id":"a","image":"localhost/i","tethers":["out x"]}`))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("answer %d", resp.StatusCode)
	}
	cmd := m.started["sealab-realm-a.service"]
	if cmd.Tethers == nil {
		t.Fatal("the start has no tethers")
	}
	log := m.unitLog()
	defer log.Close()
	if _, err := log.WriteString("sealab-tether: said\n"); err != nil {
		t.Fatal(err)
	}
	wantFrame(t, resp, service.FrameLog, "sealab-tether: said\n")
	m.end.Store("failed")
	wantEnd(t, resp)
}

// refusedWithPipes is a manager that starts no task unit, and notes at each Stop
// which loggers have a pipe with an end of writing still open.
type refusedWithPipes struct {
	*startFails
	open []string
}

func (m *refusedWithPipes) Stop(ctx context.Context, stem string) error {
	for name, l := range m.loggers {
		fd := int(l.input.Fd())
		if err := syscall.SetNonblock(fd, true); err != nil {
			return err
		}
		// The end of the input reads as no byte and no error.
		if n, err := syscall.Read(fd, make([]byte, 1)); n != 0 || err != nil {
			m.open = append(m.open, name)
		}
	}
	return m.startFails.Stop(ctx, stem)
}

// A logger ends by itself when no end of writing of its pipe is open. The Stop
// of the slice of a start that fails waits for each logger, so the Runner closes
// its ends first: else the Stop takes as long as the kill of a logger.
func TestAStartWithTethersThatFailsClosesTheLoggersPipesBeforeTheStop(t *testing.T) {
	m := &refusedWithPipes{startFails: &startFails{newFake()}}
	r := &Runner{Manager: m, Podman: "/usr/bin/podman", SealabTether: "/opt/sealab-tether", Realms: t.TempDir(), Output: t.TempDir()}
	if err := os.Mkdir(filepath.Join(r.Realms, "ab12"), 0o700); err != nil {
		t.Fatal(err)
	}
	sock := listenAndWait(t, service.Handler(r.Services()...))
	resp := servicetest.Post(t, sock, "/", startForegroundPath, strings.NewReader(`{"id":"ab12","image":"localhost/i","tethers":["out x"]}`))
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK || len(m.stops) != 1 || len(m.loggers) != 2 {
		t.Fatalf("StartForeground answered %d, with the stops %q and %d loggers", resp.StatusCode, m.stops, len(m.loggers))
	}
	if len(m.open) != 0 {
		t.Errorf("at the Stop, the Runner held an end of writing of the pipes of %q", m.open)
	}
}
