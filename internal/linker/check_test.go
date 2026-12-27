package linker

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
)

// checkHost is the two directories that a check reads, and the realm
// directory that a start needs beside them.
type checkHost struct{ realms, state, services string }

func newCheckHost(t *testing.T) checkHost {
	t.Helper()
	dir, err := os.MkdirTemp("", "chk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		os.Chmod(filepath.Join(dir, "state"), 0o700)
		os.Chmod(filepath.Join(dir, "s"), 0o700)
		os.RemoveAll(dir)
	})
	h := checkHost{filepath.Join(dir, "r"), filepath.Join(dir, "state"), filepath.Join(dir, "s")}
	for _, d := range []string{h.realms, h.state, h.services} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func (h checkHost) write(t *testing.T, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(h.state, name), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (h checkHost) check(listed func()) error {
	return Check(CheckConfig{StateDir: h.state, ServicesDir: h.services, pause: time.Millisecond, listed: listed})
}

// start is the error of a start over what h holds, as the command linker
// gives it.
func (h checkHost) start(t *testing.T) error {
	t.Helper()
	dir, err := host.OpenDir(h.services)
	if err != nil {
		return err
	}
	l, err := New(Config{Services: HostDir(dir, nil), Read: http.NotFoundHandler(), Runner: newFakeRunner(), RealmDir: h.realms, SocketDir: shortDir(t), StateDir: h.state})
	if err == nil {
		l.Close()
	}
	return err
}

const rootMeetsVersion = `{"id":"root-realm","own":{"/sys/version":"./svc/x"}}`

func TestTheCheckSaysWhatTheStartSays(t *testing.T) {
	for name, make := range map[string]func(t *testing.T, h checkHost){
		"a bind of the root meets a path of the system": func(t *testing.T, h checkHost) {
			h.write(t, "root-realm.json", rootMeetsVersion)
		},
		"a service of the host has the name of a set": func(t *testing.T, h checkHost) {
			os.Mkdir(filepath.Join(h.services, "sys"), 0o700)
		},
		"the services are a file": func(t *testing.T, h checkHost) {
			os.Remove(h.services)
			os.WriteFile(h.services, nil, 0o600)
		},
		"a record is a directory": func(t *testing.T, h checkHost) {
			os.Mkdir(filepath.Join(h.state, "abcdefgh.json"), 0o700)
		},
	} {
		h := newCheckHost(t)
		make(t, h)
		got := h.check(nil)
		want := h.start(t)
		if want == nil {
			t.Fatalf("%s: the Linker starts", name)
		}
		if got == nil || got.Error() != want.Error() || errors.Is(got, ErrNoCheck) {
			t.Errorf("%s: the check says %v, and the start %v", name, got, want)
		}
	}
}

// A state directory that is a file fails a start before it reads a record,
// with another line.
func TestTheCheckRefusesAStateThatIsAFile(t *testing.T) {
	h := newCheckHost(t)
	os.Remove(h.state)
	os.WriteFile(h.state, nil, 0o600)
	if err := h.check(nil); err == nil || errors.Is(err, ErrNoCheck) || !strings.HasPrefix(err.Error(), "linker: the state directory: ") {
		t.Errorf("the check says %v", err)
	}
}

// What a start holds is no refusal: the Linker starts.
func TestTheCheckPassesWhereTheLinkerStarts(t *testing.T) {
	for name, make := range map[string]func(t *testing.T, h checkHost){
		"no record":          func(*testing.T, checkHost) {},
		"no state directory": func(_ *testing.T, h checkHost) { os.Remove(h.state) },
		"a realm with no parent": func(t *testing.T, h checkHost) {
			h.write(t, "abcdefgh.json", `{"id":"abcdefgh","parent":"zzzzzzzz","name":"a","no_run":true}`)
		},
		"a record that does not parse":      func(t *testing.T, h checkHost) { h.write(t, "abcdefgh.json", `{`) },
		"a root record that does not parse": func(t *testing.T, h checkHost) { h.write(t, "root-realm.json", `{`) },
	} {
		h := newCheckHost(t)
		make(t, h)
		if err := h.check(nil); err != nil {
			t.Errorf("%s: the check says %v", name, err)
		}
		if name == "no state directory" {
			if _, err := os.Lstat(h.state); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the check made the state directory: %v", err)
			}
		}
		if err := h.start(t); err != nil {
			t.Errorf("%s: the start says %v", name, err)
		}
	}
	h := newCheckHost(t)
	os.Remove(h.services)
	if err := h.check(nil); err != nil {
		t.Errorf("no directory of services: the check says %v", err)
	}
}

// listing is each entry at and below root, with its mode, size and times.
func listing(t *testing.T, roots ...string) string {
	t.Helper()
	var b strings.Builder
	for _, root := range roots {
		filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				t.Fatal(err)
			}
			info, err := d.Info()
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&b, path, info.Mode(), info.Size(), info.ModTime().UnixNano())
			return nil
		})
	}
	return b.String()
}

// The file of a write that has not reached its rename can be the write of the
// Linker that runs, so a check leaves it, and everything else.
func TestTheCheckWritesNothing(t *testing.T) {
	h := newCheckHost(t)
	h.write(t, ".abcdefgh.json.123", "half")
	h.write(t, "abcdefgh.json", `{"id":"abcdefgh","parent":"root","name":"a","no_run":true}`)
	h.write(t, "root-realm.json", rootMeetsVersion)
	for _, d := range []string{h.state, h.services} {
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	before := listing(t, h.realms, h.state, h.services)
	if err := h.check(nil); err == nil {
		t.Fatal("the check passes")
	}
	if after := listing(t, h.realms, h.state, h.services); after != before {
		t.Errorf("before the check:\n%safter it:\n%s", before, after)
	}
}

// The Linker that runs writes meanwhile, so one read can see what no start
// would.
func TestTheCheckRefusesWhatThreeReadsGive(t *testing.T) {
	record := `{"id":"abcdefgh","parent":"root","name":"a","no_run":true}`
	h := newCheckHost(t)
	h.write(t, "abcdefgh.json", record)
	reads := 0
	gone := func() {
		if reads++; reads == 1 {
			os.Remove(filepath.Join(h.state, "abcdefgh.json"))
		}
	}
	if err := h.check(gone); err != nil || reads != 2 {
		t.Errorf("a record that goes after the list: %d reads, %v", reads, err)
	}

	h = newCheckHost(t)
	if err := os.Symlink("nowhere", filepath.Join(h.state, "abcdefgh.json")); err != nil {
		t.Fatal(err)
	}
	reads = 0
	if err := h.check(func() { reads++ }); err == nil || errors.Is(err, ErrNoCheck) || reads != 3 {
		t.Errorf("a record that no read can read: %d reads, %v", reads, err)
	}

	// A refusal that differs from read to read says nothing of a start.
	h = newCheckHost(t)
	ids := []string{"aaaaaaaa", "bbbbbbbb", "cccccccc", "dddddddd"}
	link := filepath.Join(h.state, ids[0]+recordSuffix)
	os.Symlink("nowhere", link)
	reads = 0
	err := h.check(func() {
		os.Remove(link)
		reads++
		link = filepath.Join(h.state, ids[reads]+recordSuffix)
		os.Symlink("nowhere", link)
	})
	if !errors.Is(err, ErrNoCheck) {
		t.Errorf("refusals that differ: %v", err)
	}
}

func TestTheCheckSaysWhenItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	for name, dir := range map[string]func(checkHost) string{
		"the state":    func(h checkHost) string { return h.state },
		"the services": func(h checkHost) string { return h.services },
	} {
		h := newCheckHost(t)
		if err := os.Chmod(dir(h), 0); err != nil {
			t.Fatal(err)
		}
		if err := h.check(nil); !errors.Is(err, ErrNoCheck) || !errors.Is(err, fs.ErrPermission) {
			t.Errorf("%s: the check says %v", name, err)
		}
	}
}
