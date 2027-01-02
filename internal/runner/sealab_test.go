package runner

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

var (
	sealabID = strings.Repeat("5", 64)
	imageID  = strings.Repeat("a", 64)
	otherID  = strings.Repeat("b", 64)
)

// config is what the stand-in of podman's service says of an image: one layer,
// the id imageID and the command "run", and each member of more in place of
// these.
func config(more map[string]any) string {
	c := map[string]any{"Id": imageID, "Layers": 1, "Workdir": "", "User": "", "Env": nil, "Entrypoint": nil, "Cmd": []string{"run"}, "Label": "", "StopSignal": ""}
	maps.Copy(c, more)
	layers := slices.Repeat([]string{"sha256:1"}, c["Layers"].(int))
	data, err := json.Marshal(map[string]any{"Id": c["Id"], "RootFS": map[string]any{"Layers": layers}, "Config": map[string]any{
		"WorkingDir": c["Workdir"], "User": c["User"], "Env": c["Env"], "Entrypoint": c["Entrypoint"], "Cmd": c["Cmd"], "StopSignal": c["StopSignal"],
		"Labels": map[string]any{"devcontainer.metadata": c["Label"]},
	}})
	if err != nil {
		panic(err)
	}
	return string(data)
}

// mounted is a Runner that has the image localhost/sealab:dev, on a fake
// manager whose service answers each inspection with what image gives.
type mounted struct {
	r      *Runner
	h      http.Handler
	f      *fakeManager
	image  map[string]any
	links  string
	starts int
}

// newMounted returns a mounted Runner. Its realms directory holds a directory
// for each id that start uses, ef00 and on.
func newMounted(t *testing.T) *mounted {
	t.Helper()
	_, f, realms := newRunner(t, "ef00", "ef01", "ef02", "ef03")
	r := &Runner{PodmanSocket: f.service(t), Manager: f, Podman: "/usr/bin/podman", Output: t.TempDir(), Realms: realms, SealabImage: "localhost/sealab:dev"}
	m := &mounted{r: r, f: f, links: "ok\x00"}
	f.inspect = func(name string) (int, string) {
		if name == "localhost/sealab:dev" {
			return http.StatusOK, `{"Id":"` + sealabID + `"}`
		}
		return http.StatusOK, config(m.image)
	}
	if err := r.FindSealabImage(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.h = service.Handler(r.Services()...)
	f.imageAnswer = func([]string) ([]byte, error) { return []byte(m.links), nil }
	return m
}

// start starts the next task, of localhost/client:dev with the members of
// more, and returns the answer and the arguments of its podman run.
func (m *mounted) start(t *testing.T, more string) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	id := []string{"ef00", "ef01", "ef02", "ef03"}[m.starts]
	m.starts++
	w := call(t, m.h, "/sealab.runner.Write/Start", `{"id":"`+id+`","image":"localhost/client:dev"`+more+`}`, nil)
	return w, m.f.started["sealab-realm-"+id+".service"].Argv
}

func (m *mounted) run(t *testing.T, more string) []string {
	t.Helper()
	w, argv := m.start(t, more)
	if w.Code != 200 {
		t.Fatalf("Start answered %d %s", w.Code, w.Body)
	}
	return argv
}

// after returns the arguments of podman run after its "--": the image and what
// the task runs.
func after(argv []string) []string { return argv[slices.Index(argv, "--")+1:] }

// options returns the arguments before the "--" that start with one of
// prefixes.
func options(argv []string, prefixes ...string) []string {
	var got []string
	for _, a := range argv[:slices.Index(argv, "--")] {
		if slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(a, p) }) {
			got = append(got, a)
		}
	}
	return got
}

func message(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var e service.Error
	json.Unmarshal(w.Body.Bytes(), &e)
	return e.Message
}

// The Runner resolves its image to an id at its start, by podman's service, and
// does not start without the image.
func TestTheRunnerFindsItsSealabImageAtItsStart(t *testing.T) {
	_, f, _ := newRunner(t)
	socket := f.service(t)
	for _, c := range []struct {
		status int
		body   string
		found  bool
	}{
		{http.StatusOK, `{"Id":"` + sealabID + `"}`, true},
		{http.StatusNotFound, noImage, false},
		{http.StatusInternalServerError, `{"cause":"broken","response":500}`, false},
		{http.StatusOK, "", false},
		{http.StatusOK, `{"Id":"--all"}`, false},
	} {
		r := &Runner{Manager: f, PodmanSocket: socket, Podman: "/usr/bin/podman", Output: t.TempDir(), SealabImage: "localhost/sealab:dev"}
		f.queries = nil
		f.inspect = func(string) (int, string) { return c.status, c.body }
		err := r.FindSealabImage(context.Background())
		if c.found && err != nil || !c.found && (err == nil || !strings.Contains(err.Error(), "localhost/sealab:dev")) {
			t.Errorf("%d %q: %v", c.status, c.body, err)
		}
		want := []string{"/images/localhost/sealab:dev/json"}
		if !slices.Equal(f.queries, want) || len(f.asks) != 0 {
			t.Errorf("the service got %q and the units %q, want %q", f.queries, f.asks, want)
		}
	}
}

// A task with the mount gets the image sealab at /run/sealab-bin, podman's
// init, and no program in front of its own: the run has no entry point and no
// stop signal of the Runner's, so podman takes both from the image. The run
// names the image of the task by the id that the Runner read, and the path of
// the mount is checked with the rest.
func TestStartMountsSealabAndPutsNothingBeforeTheCommand(t *testing.T) {
	m := newMounted(t)
	argv := m.run(t, `,"args":["sh","-c","true"]`)
	want := []string{"--init", "--mount=type=image,src=" + sealabID + ",dst=/run/sealab-bin"}
	got := options(argv, "--entrypoint", "--mount", "--stop-signal", "--init")
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the run has %q, want %q", got, want)
	}
	if got, want := after(argv), []string{imageID, "sh", "-c", "true"}; !slices.Equal(got, want) {
		t.Errorf("after \"--\" the run has %q, want %q", got, want)
	}
	links := m.f.imageAsks[len(m.f.imageAsks)-1]
	if links[4] != imageScript || links[7] != imageID || !slices.Contains(links[8:], "/run/sealab-bin") {
		t.Errorf("the check of the links got %q", links[7:])
	}
}

// The command of a task is what podman makes of the image and the arguments of
// the task. An entry point that is the proxy, as of an image built before, runs
// the proxy of the mount with the entry point's other words, then the arguments
// of the task, or the image's own command without them.
func TestStartRunsTheImagesOwnCommandAndTheProxyOfAnEarlierImage(t *testing.T) {
	type words = []string
	const proxy = "--entrypoint=/run/sealab-bin/sealab-proxy"
	for _, c := range []struct {
		name  string
		image map[string]any
		args  string
		entry words
		want  words
	}{
		{"the image's command", map[string]any{"Cmd": words{"node", "a.js"}}, "", nil, nil},
		{"the entry point and the command", map[string]any{"Entrypoint": words{"/e"}, "Cmd": words{"c"}}, "", nil, nil},
		{"the entry point and the arguments", map[string]any{"Entrypoint": words{"/e", "-x"}, "Cmd": words{"c"}}, `,"args":["a"]`, nil, words{"a"}},
		{"an entry point alone", map[string]any{"Entrypoint": words{"/e"}, "Cmd": nil}, "", nil, nil},
		{"an empty entry point", map[string]any{"Entrypoint": words{""}, "Cmd": words{"c"}}, "", nil, nil},
		{"a stop signal", map[string]any{"StopSignal": "SIGWINCH"}, "", nil, nil},
		{"our proxy as the entry point", map[string]any{"Entrypoint": words{"/usr/local/bin/sealab-proxy", "--"}, "Cmd": words{"c"}}, "", words{proxy}, words{"--", "c"}},
		{"our proxy with options", map[string]any{"Entrypoint": words{"sealab-proxy", "--require", "openai", "--"}}, `,"args":["a"]`, words{proxy}, words{"--require", "openai", "--", "a"}},
		{"a stop signal and our proxy", map[string]any{"StopSignal": "28", "Entrypoint": words{"/sealab-proxy", "--"}}, "", words{proxy}, words{"--", "run"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMounted(t)
			m.image = c.image
			argv := m.run(t, c.args)
			if got := options(argv, "--entrypoint", "--stop-signal"); !slices.Equal(got, c.entry) {
				t.Errorf("the run has %q, want %q", got, c.entry)
			}
			if got, want := after(argv), append(words{imageID}, c.want...); !slices.Equal(got, want) {
				t.Errorf("after \"--\" the run has %q, want %q", got, want)
			}
		})
	}
	m := newMounted(t)
	m.image = map[string]any{"Cmd": nil}
	w, _ := m.start(t, "")
	wantCode(t, w, service.InvalidArgument)
	if got := message(t, w); got != "the image names no command: give one after --" || len(m.f.started) != 0 {
		t.Errorf("the refusal %q, the units %v", got, m.f.started)
	}
}

// The user is the image's, when it is not root, else that of the label
// devcontainer.metadata, else root. Only a root image's label is read.
func TestStartTakesTheUserOfTheImageOrOfItsLabel(t *testing.T) {
	for _, c := range []struct {
		name, user, label string
		want              []string
	}{
		{"no user and no label", "", "", nil},
		{"the image's user", "vscode", `[{"remoteUser":"node"}]`, nil},
		{"the image's user, with a label that is none", "1000:1000", `7`, nil},
		{"the image's user with a group", "node:node", `[{"remoteUser":"x"}]`, nil},
		{"the last remoteUser", "", `[{"remoteUser":"a","containerUser":"c"},{"remoteUser":"b"},{"containerUser":"d"}]`, []string{"--user=b"}},
		{"the last containerUser", "root", `[{"containerUser":"c"},{"containerUser":"d"}]`, []string{"--user=d"}},
		{"one object", "0", `{"containerUser":"node"}`, []string{"--user=node"}},
		{"root with a group", "0:0", `[{"remoteUser":"node"}]`, []string{"--user=node"}},
		{"root by name with a group", "root:root", `[{"remoteUser":"node"}]`, []string{"--user=node"}},
		{"an empty list", "", `[]`, nil},
		{"no user in the label", "", `[{"id":"x"}]`, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMounted(t)
			m.image = map[string]any{"User": c.user, "Label": c.label}
			if got := options(m.run(t, ""), "--user"); !slices.Equal(got, c.want) {
				t.Errorf("the run has %q, want %q", got, c.want)
			}
		})
	}
	for _, label := range []string{`not json`, `"node"`, `7`, `null`, `["node"]`, `[{"remoteUser":7}]`, `[{"containerUser":null}]`, `{"remoteUser":["node"]}`, `[{"remoteUser":"a"},null]`} {
		m := newMounted(t)
		m.image = map[string]any{"Label": label}
		w, _ := m.start(t, "")
		wantCode(t, w, service.InvalidArgument)
		if got, want := message(t, w), "the label devcontainer.metadata of the image is malformed: set USER in a Containerfile"; got != want || len(m.f.started) != 0 {
			t.Errorf("%s: the refusal %q, the units %v", label, got, m.f.started)
		}
	}
}

// The directories of the mount come first on PATH and PYTHONPATH, before the
// value of the task, else that of the image, else podman's default.
func TestStartPutsTheMountFirstOnThePaths(t *testing.T) {
	const defaults = "--env=PATH=/run/sealab-bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	const python = "--env=PYTHONPATH=/run/sealab-bin/python"
	for _, c := range []struct {
		name  string
		image []string
		env   string
		want  []string
	}{
		{"neither", nil, "", []string{defaults, python}},
		{"the image's", []string{"PATH=/first", "PATH=/image/bin:/bin", "PYTHONPATH=/image/py", "PATHX=/x"}, "", []string{"--env=PATH=/run/sealab-bin:/image/bin:/bin", python + ":/image/py"}},
		{"the task's", []string{"PATH=/image/bin", "PYTHONPATH=/image/py"}, `,"env":{"PATH":"/task","PYTHONPATH":"/task/py"}`, []string{"--env=PATH=/run/sealab-bin:/task", python + ":/task/py"}},
		{"empty", []string{"PATH=/image/bin"}, `,"env":{"PATH":"","PYTHONPATH":""}`, []string{"--env=PATH=/run/sealab-bin", python}},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMounted(t)
			m.image = map[string]any{"Env": c.image}
			if got := options(m.run(t, c.env), "--env=PATH=", "--env=PYTHONPATH="); !slices.Equal(got, c.want) {
				t.Errorf("the run has %q, want %q", got, c.want)
			}
		})
	}
}

// Without the config of the image the Runner knows neither its command nor its
// user.
func TestStartRefusesAnImageWhoseConfigPodmanDoesNotGive(t *testing.T) {
	for _, c := range []struct {
		name   string
		status int
		body   string
	}{
		{"a failure", http.StatusInternalServerError, config(nil)},
		{"no answer", http.StatusOK, ""},
		{"no id", http.StatusOK, config(map[string]any{"Id": ""})},
		{"an id of another form", http.StatusOK, config(map[string]any{"Id": "--all"})},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := newMounted(t)
			m.f.inspect = func(string) (int, string) { return c.status, c.body }
			w, _ := m.start(t, "")
			wantCode(t, w, service.Unavailable)
			if got := message(t, w); !strings.Contains(got, "localhost/client:dev") || len(m.f.started) != 0 {
				t.Errorf("the refusal %q, the units %v", got, m.f.started)
			}
		})
	}
}

// An image that the host lacks does not come by a second try, and the host
// pulls none.
func TestStartSaysThatTheHostLacksTheImage(t *testing.T) {
	m := newMounted(t)
	m.f.inspect = func(string) (int, string) { return http.StatusNotFound, noImage }
	w, _ := m.start(t, "")
	wantCode(t, w, service.InvalidArgument)
	if got, want := message(t, w), "the host has no image localhost/client:dev"; got != want || len(m.f.started) != 0 {
		t.Errorf("the refusal %q, want %q, the units %v", got, want, m.f.started)
	}
}

// A realm chooses the working directories and the mounts, so the kept answers
// have a bound.
func TestTheKeptAnswersOfTheCheckOfLinksHaveABound(t *testing.T) {
	m := newMounted(t)
	ask := func(i, asks int) {
		t.Helper()
		if _, err := m.r.checkLinks(context.Background(), true, []string{imageID, strconv.Itoa(i)}); err != nil {
			t.Fatal(err)
		}
		if got := m.linkAsks(); asks != 0 && got != asks {
			t.Errorf("after the ask for %d the check ran %d times, want %d", i, got, asks)
		}
	}
	for i := range 1024 {
		ask(i, 0)
	}
	ask(0, 1024)
	ask(1024, 1025)
	ask(0, 1026)
	ask(1024, 1026)
}

// The image that a start runs is the one that was checked: a new image under
// the same name is checked for itself, and a kept answer is of one id.
func TestANewImageUnderTheSameNameIsCheckedAgain(t *testing.T) {
	m := newMounted(t)
	if got := after(m.run(t, ""))[0]; got != imageID {
		t.Fatalf("the run names %q, want the id %q", got, imageID)
	}
	m.image, m.links = map[string]any{"Id": otherID}, "link\x00/vol\x00/srv\x00"
	w, _ := m.start(t, "")
	wantCode(t, w, service.InvalidArgument)
	m.image, m.links = nil, "link\x00/vol\x00/srv\x00"
	if got := after(m.run(t, ""))[0]; got != imageID {
		t.Errorf("the run names %q, want the id %q", got, imageID)
	}
}

// linkAsks counts the runs of the check of the links.
func (m *mounted) linkAsks() (n int) {
	for _, argv := range m.f.imageAsks {
		if argv[4] == imageScript {
			n++
		}
	}
	return n
}

// The answer of the check of the links holds for one image, one list of mounts
// and one working directory of the task. A failure is not kept.
func TestStartKeepsTheAnswerOfTheCheckOfLinks(t *testing.T) {
	m := newMounted(t)
	for i, c := range []struct {
		more string
		asks int
	}{
		{"", 1},
		{"", 1},
		{`,"workdir":"/srv"`, 2},
	} {
		m.run(t, c.more)
		if got := m.linkAsks(); got != c.asks {
			t.Errorf("after start %d the check ran %d times, want %d", i, got, c.asks)
		}
	}
	m = newMounted(t)
	m.links = "what"
	w, _ := m.start(t, "")
	wantCode(t, w, service.Internal)
	m.links = "ok\x00"
	m.run(t, "")
	m.f.asked = listed
	m.run(t, `,"volumes":[{"name":"team.src","path":"/vol/src"}]`)
	if got := m.linkAsks(); got != 3 {
		t.Errorf("after a failure, a start and a start with a volume the check ran %d times, want 3", got)
	}
}

// The look at the WORKDIR in the realm directory is at the host's files, which
// change, so it runs at each start.
func TestStartLooksAtTheWorkdirAtEachStart(t *testing.T) {
	m := newMounted(t)
	m.image = map[string]any{"Workdir": "/run/sealab/x"}
	for i := range 2 {
		id := []string{"ef00", "ef01"}[i]
		m.f.dirs[filepath.Join(m.f.realms, id)] = true
		m.f.dirs[filepath.Join(m.f.realms, id, "x")] = i == 0
	}
	m.run(t, "")
	w, _ := m.start(t, "")
	wantCode(t, w, service.InvalidArgument)
}

// The mount hides what an image has at /run/sealab-bin, so an image cannot
// start there.
func TestStartRefusesAWorkdirBelowTheMount(t *testing.T) {
	m := newMounted(t)
	m.image = map[string]any{"Workdir": "/run/sealab-bin/python"}
	w, _ := m.start(t, "")
	wantCode(t, w, service.InvalidArgument)
	if got := message(t, w); !strings.Contains(got, "/run/sealab-bin") || !strings.Contains(got, "--workdir") {
		t.Errorf("the refusal %q", got)
	}
	m.run(t, `,"workdir":"/srv"`)
	m.image = map[string]any{"Workdir": "/run/sealab-binary"}
	m.run(t, "")
}

// Without the image sealab a start is that of an image that holds sealab: it
// names the image by its name and takes nothing from its config, and no answer
// of the check is kept, because a new image can take the name.
func TestWithoutASealabImageAStartNamesTheImageByItsName(t *testing.T) {
	m := newMounted(t)
	m.r.SealabImage = ""
	m.f.inspect = func(string) (int, string) {
		return http.StatusOK, config(map[string]any{"Label": `[{"remoteUser":"node"}]`, "StopSignal": "SIGWINCH"})
	}
	for range 2 {
		argv := m.run(t, "")
		if got := options(argv, "--entrypoint", "--mount", "--user", "--stop-signal", "--env"); len(got) != 0 {
			t.Errorf("the run has %q", got)
		}
		if got := options(argv, "--init"); !slices.Equal(got, []string{"--init"}) {
			t.Errorf("the run has %q, want --init", got)
		}
		if got := after(argv); !slices.Equal(got, []string{"localhost/client:dev"}) {
			t.Errorf("after \"--\" the run has %q", got)
		}
	}
	if got := m.linkAsks(); got != 2 {
		t.Errorf("the check ran %d times, want 2", got)
	}
}
