package linker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/service"
)

func ptr[T any](v T) *T { return &v }

func TestNewPassesTheLimitsAndRecordsThem(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	id := newNamed(t, rootCaller(l), `{"name":"work-a","memory_max":268435456,"processes_max":256}`)
	got := fr.made()[0]
	if got.ID != id || got.MemoryMax != 268435456 || got.ProcessesMax != 256 {
		t.Fatalf("the Runner got %+v", got)
	}
	rec := readRecordMap(t, l, id)
	if rec["name"] != "work-a" || rec["memory_max"] != float64(268435456) || rec["processes_max"] != float64(256) {
		t.Fatalf("the record is %v", rec)
	}
	// A task names no limit: its realm's bind it.
	tk := spawnIn(t, rootCaller(l), `{"realm":"work-a","image":"img"}`)
	if s := fr.started()[0]; s.MemoryMax != 0 || s.ProcessesMax != 0 {
		t.Fatalf("the Runner got the limits %d and %d for a task", s.MemoryMax, s.ProcessesMax)
	}
	// GET / of the task says the limits that bind it.
	var self struct {
		Realm selfInfo `json:"realm"`
	}
	json.Unmarshal(mustCall(t, socketCaller(socketOf(l.dir, tk)), "GET", "/", "").body, &self)
	if !reflect.DeepEqual(self.Realm, selfInfo{Name: "work-a", Task: tk, MemoryMax: 268435456, ProcessesMax: 256}) {
		t.Fatalf("GET / says %+v", self.Realm)
	}
}

// A task takes no memory limit of its own: its realm's binds it, also a limit
// above the default of a realm.
func TestATaskInARealmOf4GiBHas4GiB(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"big","memory_max":4294967296}`)
	tk := spawnIn(t, root, `{"realm":"big","image":"img"}`)
	var self struct {
		Realm selfInfo `json:"realm"`
	}
	json.Unmarshal(mustCall(t, socketCaller(socketOf(l.dir, tk)), "GET", "/", "").body, &self)
	if self.Realm.MemoryMax != 4<<30 {
		t.Fatalf("GET / of the task gives the memory limit %d, want %d", self.Realm.MemoryMax, uint64(4<<30))
	}
}

// A realm that names no limit gets the defaults, and one below another of the
// same maker none of its own.
func TestNewGivesARealmWithNoLimitTheDefaults(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a"}`)
	newNamed(t, root, `{"name":"a/b"}`)
	newNamed(t, root, `{"name":"a/c","memory_max":1073741824}`)
	newNamed(t, root, `{"name":"d","processes_max":0}`)
	got := fr.made()
	if got[0].MemoryMax != runner.DefaultMemoryMax || got[0].ProcessesMax != defaultProcesses {
		t.Fatalf("the Runner got %+v for a realm with no limit", got[0])
	}
	if got[1].MemoryMax != 0 || got[1].ProcessesMax != 0 {
		t.Fatalf("the Runner got %+v for a realm below another", got[1])
	}
	if got[2].MemoryMax != 1073741824 || got[2].ProcessesMax != 0 {
		t.Fatalf("the Runner got %+v for a realm below another with a limit", got[2])
	}
	if got[3].ProcessesMax != defaultProcesses {
		t.Fatalf("the Runner got %+v for a realm with processes_max 0", got[3])
	}
}

func TestNewRefusesALimitByTheRunnersRulesBeforeItActs(t *testing.T) {
	fr := newFakeRunner()
	l, dir := newTestLinker(t, fr, nil)
	a := mustCall(t, rootCaller(l), "POST", realmSvc+"/New", `{"name":"a","processes_max":63}`)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	var e service.Error
	json.Unmarshal(a.body, &e)
	if !strings.Contains(e.Message, fmt.Sprint(runner.MinProcesses)) {
		t.Fatalf("the refusal %q does not name the least processes_max", e.Message)
	}
	for _, label := range []string{strings.Repeat("x", 64), "a\u0007b", "A", "1a", "a_b"} {
		wantCodeOf(t, mustCall(t, rootCaller(l), "POST", realmSvc+"/New", `{"name":"`+label+`"}`), http.StatusBadRequest, service.InvalidArgument)
	}
	if n := len(fr.made()); n != 0 {
		t.Fatalf("the Runner got %d Makes", n)
	}
	if es := entries(t, dir); len(es) != 0 {
		t.Fatalf("the realm directory holds %v", es)
	}
	if es := entries(t, l.state); len(es) != 0 {
		t.Fatalf("the state directory holds %v", es)
	}
	// The least value is allowed, and so is the longest name.
	newNamed(t, rootCaller(l), fmt.Sprintf(`{"name":"%s","processes_max":%d}`, strings.Repeat("x", maxNamePart), runner.MinProcesses))
}

func TestTheLogLinesCarryTheNameAndTheLabel(t *testing.T) {
	fr := newFakeRunner()
	var log lockedBuffer
	l1, _ := newTestLinker(t, fr, logTo(&log))
	root := rootCaller(l1)
	realm := newNamed(t, root, `{"name":"work"}`)
	kept := spawnIn(t, root, `{"realm":"work","image":"img","label":"work-a"}`)
	stopped := spawnIn(t, root, `{"realm":"work","image":"img","label":"work-b"}`)
	callOK(t, root, taskSvc+"/Stop", `{"realm":"work","task":"work-b"}`)
	callOK(t, root, taskSvc+"/Remove", `{"realm":"work","task":"work-b"}`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	relink(t, fr, l1, logTo(&log))
	for _, c := range []struct{ msg, id, key, value string }{
		{"realm made", realm, "name", "work"},
		{"task started", kept, "label", "work-a"},
		{"task started", stopped, "label", "work-b"},
		{"task ended", stopped, "label", "work-b"},
		{"task removed", stopped, "label", "work-b"},
		{"realm restored", realm, "name", "work"},
		{"task restored", kept, "label", "work-a"},
	} {
		found := false
		for _, line := range logLines(t, &log, c.msg) {
			if line["realm"] == c.id {
				found = true
				if line[c.key] != c.value {
					t.Errorf("%q of %s has the %s %v, want %q", c.msg, c.id, c.key, line[c.key], c.value)
				}
			}
		}
		if !found {
			t.Errorf("no %q line for %s", c.msg, c.id)
		}
	}
}

func TestTheCapOnStartsInFlightRefusesASpawn(t *testing.T) {
	fr := newFakeRunner()
	entered, release := make(chan struct{}), make(chan struct{})
	first := true
	l, _ := newTestLinker(t, fr, func(c *Config) { c.MaxStarts = 1 })
	newNamed(t, rootCaller(l), `{"name":"a"}`)
	fr.mu.Lock()
	fr.onStart = func(runner.StartInput) error {
		if first {
			first = false
			close(entered)
			<-release
		}
		return nil
	}
	fr.mu.Unlock()
	done := make(chan answer)
	go func() {
		a, _ := rootCaller(l)("POST", taskSvc+"/Spawn", `{"realm":"a","image":"img"}`)
		done <- a
	}()
	<-entered
	r := mustCall(t, rootCaller(l), "POST", taskSvc+"/Spawn", `{"realm":"a","image":"img"}`)
	wantCodeOf(t, r, http.StatusServiceUnavailable, service.Unavailable)
	var e service.Error
	json.Unmarshal(r.body, &e)
	if !strings.Contains(e.Message, "1 start in flight") {
		t.Fatalf("the refusal %q does not name the cap and its value", e.Message)
	}
	close(release)
	if a := <-done; a.status != http.StatusOK {
		t.Fatalf("the first Spawn answered %d %s", a.status, a.body)
	}
	spawnIn(t, rootCaller(l), `{"realm":"a","image":"img"}`)
}

// The modes are set and not left to the umask.
func TestTheModesOfTheRealmDirectoriesAndSockets(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	dir := shortDir(t)
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fr := newFakeRunner()
	l, err := newLinkerAt(t, fr, dir, filepath.Join(shortDir(t), "state"), nil)
	if err != nil {
		t.Fatal(err)
	}
	id := startTask(t, rootCaller(l), "")
	realm := realmOfTask(t, l, id)
	want := map[string]os.FileMode{
		dir:                       os.ModeDir | 0o700,
		filepath.Join(dir, realm): os.ModeDir | 0o711,
		filepath.Join(dir, id):    os.ModeDir | 0o711,
		socketOf(dir, id):         os.ModeSocket | 0o666,
	}
	check := func() {
		t.Helper()
		for path, mode := range want {
			info, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode() != mode {
				t.Errorf("%s: mode %v, want %v", path, info.Mode(), mode)
			}
		}
	}
	check()

	// A restart sets the modes again, also on what an earlier Linker made
	// with other modes.
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]os.FileMode{dir: 0o775, filepath.Join(dir, id): 0o700} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	relink(t, fr, l, nil)
	check()
}

// The prose of the services gives the Runner's numbers and the Linker's own.
func TestTheServicesGiveTheirNumbers(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	type described struct {
		Description string
		Endpoints   []struct {
			Name        string
			Description string
			InputSchema struct {
				Properties map[string]struct{ Description string }
			}
		}
	}
	read := func(svc string) described {
		var d described
		if err := json.Unmarshal(mustCall(t, rootCaller(l), "GET", "/"+svc, "").body, &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	realm, task := read(RealmService), read(TaskService)
	want := func(where, text string, says ...string) {
		t.Helper()
		for _, s := range says {
			if !strings.Contains(text, s) {
				t.Errorf("%s does not say %q:\n%s", where, s, text)
			}
		}
	}
	for _, e := range realm.Endpoints {
		switch e.Name {
		case "New":
			want("bind", e.InputSchema.Properties["bind"].Description, fmt.Sprintf("At most %d names.", maxNames))
			want("processes_max", e.InputSchema.Properties["processes_max"].Description, fmt.Sprintf("At least %d. When absent or 0: %d for", runner.MinProcesses, defaultProcesses))
			want("memory_max", e.InputSchema.Properties["memory_max"].Description, fmt.Sprintf("When absent: 2 GiB (%d bytes)", runner.DefaultMemoryMax))
			want("memory_max", e.InputSchema.Properties["memory_max"].Description, fmt.Sprintf("At most 1 PiB (%d bytes)", uint64(maxMemoryMax)))
			want("cpu_max", e.InputSchema.Properties["cpu_max"].Description, fmt.Sprintf("and at most %d, 1000 cores", maxCPUMax))
			want("New", e.Description, fmt.Sprintf("a memory_max above 1 PiB, a cpu_max above %d", maxCPUMax))
			want("name", e.InputSchema.Properties["name"].Description, fmt.Sprintf("at most %d bytes", maxNamePart))
			want("env", e.InputSchema.Properties["env"].Description, fmt.Sprintf("At most %d variables, of at most %d bytes", maxEnv, maxEnvBytes))
			want("workdir", e.InputSchema.Properties["workdir"].Description, runner.WorkdirRule)
			want("volumes", e.InputSchema.Properties["volumes"].Description, fmt.Sprintf("holds at most %d parts", runner.MaxParts))
			want("New", e.Description, fmt.Sprintf("more than %d parts of volumes", runner.MaxParts))
		}
	}
	want(TaskService, task.Description, fmt.Sprintf("at most %d ended tasks", maxEndedInRealm),
		fmt.Sprintf("the host at most %d in all", DefaultMaxEnded))
	for _, e := range task.Endpoints {
		switch e.Name {
		case "Spawn":
			want("label", e.InputSchema.Properties["label"].Description, fmt.Sprintf("at most %d bytes", maxNamePart))
			want("workdir", e.InputSchema.Properties["workdir"].Description, runner.WorkdirRule)
		case "Wait":
			want("timeout_seconds", e.InputSchema.Properties["timeout_seconds"].Description, fmt.Sprintf("from 0 to %d", runner.MaxWaitSeconds))
		case "Output":
			want("Output", e.Description, fmt.Sprintf("An answer holds at most %d bytes", runner.DefaultOutputLimit), runner.OutputDroppedHeader, "stream, stdout or stderr, stdout when absent", "the counts output_kept and output_dropped",
				"from the host's journal", `a blank line and a \r at a line's end do not come back`, "the journal can drop lines when the tasks of the host print fast",
				"For stderr, the end of the log, then each later line until the task has ended",
				"lines, a count of lines of stderr", "lines is below 0 or above 0 for stdout")
			for _, gone := range []string{"stderr_kept", "stderr_dropped", "last bytes are kept"} {
				if strings.Contains(e.Description, gone) {
					t.Errorf("the description of Output says %q", gone)
				}
			}
		case "Run":
			want("Run", e.Description, "the log also goes to the host's journal")
		}
	}
}
