package runner

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

const (
	hostCA  = "/etc/ssl/certs/ca-certificates.crt"
	caMount = "--volume=" + hostCA + ":/run/sealab-certs/ca-certificates.crt:ro"
)

// certified is a mounted Runner with a bundle of certificate authorities, whose
// host says of the file what there holds.
func certified(t *testing.T) (m *mounted, there *string) {
	t.Helper()
	m = newMounted(t)
	m.r.CAFile, m.r.SealabTether = hostCA, "/opt/sealab-tether"
	there = new(string)
	*there = "yes\n"
	m.f.answer = func(argv []string) ([]byte, error) {
		// The check of sealab-tether is not the question for the bundle.
		if argv[len(argv)-1] == m.r.SealabTether {
			return []byte("yes\n"), nil
		}
		return []byte(*there), nil
	}
	return m, there
}

// linked returns the paths of the last check of the links.
func (m *mounted) linked() []string {
	return m.f.imageAsks[len(m.f.imageAsks)-1][8:]
}

// A task with a network or with tethers gets the host's bundle, read-only, at a
// path of sealab's, which the check of the links looks at too. The Runner asks
// the host for the file, and does not look itself.
func TestStartGivesATaskWithANetworkOrTethersTheHostsCertificates(t *testing.T) {
	for name, more := range map[string]string{
		"a network": `,"network":"pasta"`,
		"tethers":   `,"tethers":["out tls to example.com:443"]`,
	} {
		t.Run(name, func(t *testing.T) {
			m, _ := certified(t)
			argv := m.run(t, more)
			if !slices.Contains(argv, caMount) || slices.Index(argv, caMount) > slices.Index(argv, "--") {
				t.Errorf("the run lacks %q: %q", caMount, argv)
			}
			if !slices.Contains(m.linked(), "/run/sealab-certs/ca-certificates.crt") {
				t.Errorf("the check of the links got %q", m.linked())
			}
			if !asksFor(m.f.asks, hostCA) {
				t.Errorf("the Runner asked the host %q", m.f.asks)
			}
		})
	}
}

// A task with no network and no tether has the arguments that it has with no
// bundle, and the Runner asks the host nothing for it.
func TestStartGivesATaskWithNoNetworkNoCertificates(t *testing.T) {
	m, _ := certified(t)
	m.r.CAFile = ""
	before := m.run(t, "")
	m.r.CAFile = hostCA
	asked := len(m.f.asks)
	// The two tasks differ in their id alone.
	got := m.run(t, "")
	for i := range before {
		before[i] = strings.ReplaceAll(before[i], "ef00", "ef01")
	}
	if !slices.Equal(got, before) {
		t.Errorf("the run has %q, want %q", got, before)
	}
	if asksFor(m.f.asks[asked:], hostCA) || slices.ContainsFunc(m.linked(), certs) {
		t.Errorf("the Runner asked %q and checked %q", m.f.asks[asked:], m.linked())
	}
}

// asksFor says whether one of asks ends with the path.
func asksFor(asks [][]string, path string) bool {
	return slices.ContainsFunc(asks, func(argv []string) bool { return argv[len(argv)-1] == path })
}

func certs(s string) bool { return strings.Contains(s, "sealab-certs") }

// With --ca-file=, no task gets a bundle.
func TestStartWithNoCAFileGivesNoCertificates(t *testing.T) {
	m, _ := certified(t)
	m.r.CAFile = ""
	asked := len(m.f.asks)
	if argv := m.run(t, `,"network":"pasta"`); slices.ContainsFunc(argv, certs) || asksFor(m.f.asks[asked:], hostCA) {
		t.Errorf("the run has %q, and the Runner asked %q", argv, m.f.asks[asked:])
	}
}

// Each start takes the file as it is then: one that went away stops no start,
// and one that is back is mounted again.
func TestStartGoesOnWithoutAHostsCertificatesThatAreNotThere(t *testing.T) {
	m, there := certified(t)
	for _, c := range []struct {
		answer string
		mount  bool
	}{{"yes\n", true}, {"no\n", false}, {"yes\n", true}} {
		*there = c.answer
		// Ask the check of the links anew, so that linked shows it.
		m.r.linkAnswers = nil
		argv := m.run(t, `,"network":"pasta"`)
		if slices.Contains(argv, caMount) != c.mount || slices.ContainsFunc(m.linked(), certs) != c.mount {
			t.Errorf("the host said %q: the run has %q and the check %q", c.answer, argv, m.linked())
		}
	}
}

// A start whose question the host does not answer starts nothing: a task
// without its certificates would fail later, with no word of why.
func TestStartStartsNothingWhenTheHostDoesNotSayWhetherItHasCertificates(t *testing.T) {
	m, _ := certified(t)
	m.f.answer = func([]string) ([]byte, error) { return nil, errors.New("unit failed") }
	w, _ := m.start(t, `,"network":"pasta"`)
	wantCode(t, w, service.Internal)
	if got := message(t, w); strings.Contains(got, hostCA) || len(m.f.started) != 0 {
		t.Errorf("the refusal %q, the units %v", got, m.f.started)
	}
}

// The mount hides what an image has there, so an image's working directory is
// not below it in a task that has the mount.
func TestStartRefusesAWorkdirBelowTheCertificates(t *testing.T) {
	m, _ := certified(t)
	for _, dir := range []string{"/run/sealab-certs/ca-certificates.crt", "/run/sealab-certs/x"} {
		m.image = map[string]any{"Workdir": dir}
		w, _ := m.start(t, `,"network":"pasta"`)
		wantCode(t, w, service.InvalidArgument)
		if got := message(t, w); !strings.Contains(got, "/run/sealab-certs") || !strings.Contains(got, "--workdir") {
			t.Errorf("%s: the refusal %q", dir, got)
		}
	}
	// With no network, the task has nothing there.
	m.run(t, "")
}

// The Runner looks for the file at its start, and says once when it is not
// there.
func TestTheRunnerSaysAtItsStartThatTheHostLacksItsCertificates(t *testing.T) {
	for _, c := range []struct {
		file, answer string
		err          error
		asks, lines  int
	}{
		{hostCA, "yes\n", nil, 1, 0},
		{hostCA, "no\n", nil, 1, 1},
		{hostCA, "", errors.New("unit failed"), 1, 1},
		{"", "no\n", nil, 0, 0},
	} {
		_, f, _ := newRunner(t)
		f.answer = func([]string) ([]byte, error) { return []byte(c.answer), c.err }
		var log strings.Builder
		r := &Runner{PodmanSocket: f.service(t), Manager: f, CAFile: c.file, Log: slog.New(slog.NewTextHandler(&log, nil))}
		r.FindCAFile(context.Background())
		if len(f.asks) != c.asks || strings.Count(log.String(), "\n") != c.lines || c.lines > 0 && !strings.Contains(log.String(), hostCA) {
			t.Errorf("%q, %q, %v: asked %q, logged %q", c.file, c.answer, c.err, f.asks, log.String())
		}
	}
}

// The script says of the host's path whether podman can mount it as a file. A
// link to a file is one, as on a distribution whose bundle is a link.
func TestTheScriptOfTheCertificatesTellsAFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := errors.Join(os.WriteFile(file, nil, 0o600), os.Symlink(file, filepath.Join(dir, "link")), os.Symlink(dir+"/gone", filepath.Join(dir, "dangling"))); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{file: "yes\n", dir + "/link": "yes\n", dir: "no\n", dir + "/dangling": "no\n", dir + "/absent": "no\n"} {
		out, err := exec.Command("/bin/sh", "-c", caScript, "sh", path).Output()
		if err != nil || string(out) != want {
			t.Errorf("%s: %q, %v, want %q", path, out, err, want)
		}
	}
}

// A task that has the bundle gets SSL_CERT_FILE and GIT_SSL_CAINFO with its
// path, each only where neither the task, which holds what its realm sets, nor
// the image sets it. A variable that is set and empty stays. A task with no
// bundle gets neither, with and without the image sealab.
func TestStartPointsATaskAtTheHostsCertificates(t *testing.T) {
	const ssl, git = "--env=SSL_CERT_FILE=", "--env=GIT_SSL_CAINFO="
	const at = "/run/sealab-certs/ca-certificates.crt"
	for _, c := range []struct {
		name        string
		image       []string
		more, there string
		want        []string
	}{
		{"neither sets them", []string{"SSL_CERT_FILES=/x"}, `,"network":"pasta"`, "yes\n", []string{git + at, ssl + at}},
		{"with tethers", nil, `,"tethers":["out tls to example.com:443"]`, "yes\n", []string{git + at, ssl + at}},
		{"the task sets one", nil, `,"network":"pasta","env":{"SSL_CERT_FILE":"/mine"}`, "yes\n", []string{ssl + "/mine", git + at}},
		{"the image sets one", []string{"GIT_SSL_CAINFO=/its"}, `,"network":"pasta"`, "yes\n", []string{ssl + at}},
		{"each set and empty", []string{"GIT_SSL_CAINFO="}, `,"network":"pasta","env":{"SSL_CERT_FILE":""}`, "yes\n", []string{ssl}},
		{"no file", nil, `,"network":"pasta"`, "no\n", nil},
		{"no network", nil, ``, "yes\n", nil},
	} {
		for _, sealab := range []bool{true, false} {
			t.Run(c.name, func(t *testing.T) {
				m, there := certified(t)
				*there = c.there
				m.image = map[string]any{"Env": c.image}
				if !sealab {
					m.r.SealabImage = ""
				}
				got := options(m.run(t, c.more), ssl, git)
				want := slices.Clone(c.want)
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Errorf("with the image sealab %v the run has %q, want %q", sealab, got, want)
				}
			})
		}
	}
}

// The mount of the certificates does not hang on the image sealab: without it,
// a container of an image that holds nothing of sealab has the file too.
func TestStartGivesTheCertificatesWithoutASealabImageToo(t *testing.T) {
	_, f, _ := newRunner(t, "ef56")
	f.answer = func([]string) ([]byte, error) { return []byte("yes\n"), nil }
	r := &Runner{PodmanSocket: f.service(t), Manager: f, Podman: "/usr/bin/podman", Output: t.TempDir(), Realms: f.realms, CAFile: hostCA}
	var out startOutput
	call(t, service.Handler(r.Services()...), "/sealab.runner.Write/Start", `{"id":"ef56","image":"localhost/client:dev","network":"pasta"}`, &out)
	if argv := f.started["sealab-realm-ef56.service"].Argv; !slices.Contains(argv, caMount) {
		t.Errorf("the run lacks %q: %q", caMount, argv)
	}
}
