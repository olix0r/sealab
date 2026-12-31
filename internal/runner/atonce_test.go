package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// meeting is a stand-in for systemd at which each ask of want answers only once
// each of them has been made. A caller that makes one of them after the answer
// to another never meets the rest: alone then lists those that had arrived.
type meeting struct {
	*fakeManager
	// kind names an ask, or gives "" for one that does not wait.
	kind func(argv []string) string
	want []string

	mu    sync.Mutex
	seen  []string
	alone []string
	all   chan struct{}
	once  sync.Once
}

func newMeeting(f *fakeManager, kind func([]string) string, want ...string) *meeting {
	m := &meeting{fakeManager: f, kind: kind, want: want, all: make(chan struct{})}
	f.arrived = func(k string) (int, string, bool) {
		m.meet(k)
		return 0, "", false
	}
	return m
}

func (m *meeting) arrive(argv []string) { m.meet(m.kind(argv)) }

// meet holds the ask of the kind k until each of want was made.
func (m *meeting) meet(k string) {
	if !slices.Contains(m.want, k) {
		return
	}
	m.mu.Lock()
	m.seen = append(m.seen, k)
	met := !slices.ContainsFunc(m.want, func(w string) bool { return !slices.Contains(m.seen, w) })
	m.mu.Unlock()
	if met {
		m.once.Do(func() { close(m.all) })
	}
	select {
	case <-m.all:
	case <-time.After(2 * time.Second):
		m.once.Do(func() {
			m.mu.Lock()
			m.alone = slices.Clone(m.seen)
			m.mu.Unlock()
			close(m.all)
		})
	}
}

func (m *meeting) Ask(ctx context.Context, unit string, argv []string) ([]byte, error) {
	m.arrive(argv)
	// The stand-in of systemd does not know the script of the certificates.
	if argv[len(argv)-1] == hostCA {
		return []byte("yes\n"), nil
	}
	return m.fakeManager.Ask(ctx, unit, argv)
}

func (m *meeting) Read(ctx context.Context, unit string, argv []string) (io.ReadCloser, error) {
	m.arrive(argv)
	return m.fakeManager.Read(ctx, unit, argv)
}

// askKind names each ask of a unit: "links" for the check of links, and else
// its last word.
func askKind(argv []string) string {
	if len(argv) > 4 && argv[4] == imageScript {
		return "links"
	}
	return argv[len(argv)-1]
}

const (
	volumeList = "--filter=label=" + VolumeLabel
	realmList  = "--filter=label=" + RealmLabel
)

// The asks of a start that need the answer of no other ask are made at the same
// time: none of them answers here before each of them was made.
func TestStartAsksTheHostAtOnce(t *testing.T) {
	r, f := sandboxRunner(t)
	f.asked = listed
	r.CAFile = hostCA
	m := newMeeting(f, askKind, volumeList, realmList, "image", hostCA, r.SealabTether, r.Runsc)
	r.Manager = m
	e, argv := startUnder(t, r, f, `,"sandbox":true,"tethers":["out tls to example.com:443"],"volumes":[{"name":"team.src","path":"/vol/src"}]`)
	if e.Code != "" || len(argv) == 0 {
		t.Fatalf("the start: %+v", e)
	}
	if m.alone != nil {
		t.Errorf("only %q were asked at once, want %q", m.alone, m.want)
	}
}

// The asks for the directories need the list of the volumes, and no answer of
// one another: the directories of the host of the volumes, each part, and the
// working directory.
func TestStartAsksForTheDirectoriesAtOnce(t *testing.T) {
	r, f := sandboxRunner(t)
	f.asked = listedDirs
	const src = "/host/volumes/sealab-vol-src/_data"
	f.dirs = dirsOf("/srv/keys/w", "/srv/models/b", src+"/a")
	m := newMeeting(f, askKind, "/srv/models", src+"/a", "/srv/models/b", "/srv/keys/w")
	r.Manager = m
	e, argv := startUnder(t, r, f, startWithDirectories)
	if e.Code != "" || len(argv) == 0 {
		t.Fatalf("the start: %+v", e)
	}
	if m.alone != nil {
		t.Errorf("only %q were asked at once, want %q", m.alone, m.want)
	}
}

// startWithDirectories are the members of a start that asks for each kind of
// directory, of the volumes of listedDirs.
const startWithDirectories = `,"volumes":[{"name":"team.keys","path":"/vol/keys"},{"name":"team.src","path":"/vol/src","part":"a"},{"name":"team.models","path":"/vol/models","part":"b"}],"workdir":"/vol/keys/w"`

// dirsOf holds each element of each of paths as a directory.
func dirsOf(paths ...string) map[string]bool {
	dirs := map[string]bool{"/": true}
	for _, p := range paths {
		for _, e := range elements(p) {
			dirs[e] = true
		}
	}
	return dirs
}

// fault is one ask or query that goes wrong.
type fault struct {
	kind   string
	answer string
	err    error
	// want is a part of the message of the start.
	want string
}

// faulty is a stand-in for systemd and for podman's service at which the asks
// of faults go wrong. The ask of slow answers after the others.
type faulty struct {
	*fakeManager
	faults []fault
	slow   string
}

func (m *faulty) fault(k string) (fault, bool) {
	if k == m.slow {
		time.Sleep(20 * time.Millisecond)
	}
	i := slices.IndexFunc(m.faults, func(f fault) bool { return f.kind == k })
	if i < 0 {
		return fault{}, false
	}
	return m.faults[i], true
}

func (m *faulty) Ask(ctx context.Context, unit string, argv []string) ([]byte, error) {
	if f, ok := m.fault(askKind(argv)); ok {
		return []byte(f.answer), f.err
	}
	if argv[len(argv)-1] == hostCA {
		return []byte("yes\n"), nil
	}
	return m.fakeManager.Ask(ctx, unit, argv)
}

func (m *faulty) Read(ctx context.Context, unit string, argv []string) (io.ReadCloser, error) {
	if f, ok := m.fault(askKind(argv)); ok {
		return io.NopCloser(strings.NewReader(f.answer)), f.err
	}
	return m.fakeManager.Read(ctx, unit, argv)
}

// Of two asks that go wrong, the start answers with the error of the one that
// comes first in the order of the faults below, also when that one answers
// last.
func TestStartAnswersWithTheErrorOfTheFirstAskThatFails(t *testing.T) {
	const src = "/host/volumes/sealab-vol-src/_data"
	broken := errors.New("broken")
	faults := []fault{
		// A caller reads no more of a list of volumes that fails.
		{volumeList, "", broken, "the service failed"},
		{realmList, "{", nil, "the service failed"},
		{"/srv/models", "", broken, "directories of the task's volumes"},
		{src + "/a", "", broken, "whether /vol/src is a directory"},
		{"/srv/keys/w", "", broken, "whether /vol/keys/w is a directory"},
		{hostCA, "", broken, "bundle of certificate authorities"},
		{"image", "", broken, "what the image"},
		{"links", "link\x00/x\x00/y\x00", nil, "has a link at"},
		{"/opt/sealab-tether", "no\n", nil, "no sealab-tether"},
		{testRunsc, "", broken, "can run runsc"},
	}
	start := func(t *testing.T, slow string, bad ...fault) service.Error {
		t.Helper()
		r, f := sandboxRunner(t)
		f.asked, f.dirs = listedDirs, dirsOf("/srv/keys/w", "/srv/models/b", src+"/a")
		r.CAFile = hostCA
		m := &faulty{fakeManager: f, faults: bad, slow: slow}
		r.Manager = m
		f.arrived = func(k string) (int, string, bool) {
			x, ok := m.fault(k)
			if x.err != nil {
				return http.StatusInternalServerError, x.err.Error(), ok
			}
			return http.StatusOK, x.answer, ok
		}
		w := call(t, service.Handler(r.Services()...), "/"+WriteService+"/Start",
			`{"id":"cd34","image":"localhost/i","sandbox":true,"tethers":["out tls to example.com:443"]`+startWithDirectories+`}`, nil)
		var e service.Error
		if w.Code != http.StatusOK {
			json.Unmarshal(w.Body.Bytes(), &e)
		}
		return e
	}
	if e := start(t, ""); e.Code != "" {
		t.Fatalf("with no fault: %+v", e)
	}
	for i, first := range faults {
		for _, later := range faults[i+1:] {
			if e := start(t, first.kind, first, later); !strings.Contains(e.Message, first.want) {
				t.Errorf("%q and %q fail: %q, want %q", first.kind, later.kind, e.Message, first.want)
			}
		}
	}
}
