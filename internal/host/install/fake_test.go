package install

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab"
	"tangled.org/olix0r.net/sealab/internal/version"
)

// fake is a host with stand-ins for podman, systemctl, loginctl, sealab-tether
// and the Linker.
type fake struct {
	t *testing.T
	h *Host
	// changes holds each call that changes the host, in order.
	changes []string
	steps   []string
	linger  bool
	images  map[string]bool   // by name@digest
	tags    map[string]string // the digest that a tag holds
	active  map[string]bool   // by service
	stale   map[string]bool   // NeedDaemonReload, by service
	loaded  map[string]bool   // by service
	source  map[string]string
	envs    map[string]string // Environment of a task's unit
	words   map[string]string
	realms  map[string]string
	runs    version.Build // what the Linker answers, while it is active
	nix     bool
	// fail gives the error of a call that starts with the key.
	fail map[string]error
	// deaf says that the Linker of this image does not answer.
	deaf string
	// lost is the archive whose load succeeds and leaves no image.
	lost    string
	checked error
	// tether is what "sealab-tether --version" answers.
	tether string
}

const (
	sealabDigest    = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
	telemetryDigest = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

func build(v string) version.Build { return version.Build{Version: v, Commit: "c-" + v} }

func put(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

// archive writes an OCI archive whose index names digest.
func archive(t *testing.T, path, digest string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := tar.NewWriter(f)
	index := fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"digest":%q}]}`, digest)
	if err := w.WriteHeader(&tar.Header{Name: "index.json", Mode: 0o644, Size: int64(len(index))}); err != nil {
		t.Fatal(err)
	}
	w.Write([]byte(index))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

// release lays the files of the version v at prefix, and makes its binary the
// one that runs.
func (f *fake) release(prefix, v, sealabImage, telemetry string) {
	f.t.Helper()
	for _, p := range []string{"bin/sealab", "bin/sealab-tether"} {
		put(f.t, filepath.Join(prefix, p), "", 0o755)
	}
	dir := filepath.Join(prefix, "share", "sealab", v)
	archive(f.t, filepath.Join(dir, "sealab.oci.tar"), sealabImage)
	archive(f.t, filepath.Join(dir, "telemetry.oci.tar"), telemetry)
	f.h.Exe, f.h.Build = filepath.Join(prefix, "bin", "sealab"), build(v)
}

// newFake is a host with no sealab that passes each check, with the files of
// v0.1.0.
func newFake(t *testing.T) *fake {
	t.Helper()
	dir := t.TempDir()
	f := &fake{t: t, images: map[string]bool{}, active: map[string]bool{}, tags: map[string]string{}, stale: map[string]bool{}, loaded: map[string]bool{}, source: map[string]string{}, envs: map[string]string{}, words: map[string]string{}, realms: map[string]string{}, fail: map[string]error{},
		tether: "conmon version 2.1.13\nserve: SEALAB_TETHER_SERVE\n"}
	root := filepath.Join(dir, "root")
	put(t, filepath.Join(root, "proc/sys/kernel/osrelease"), "6.12.1-amd64\n", 0o644)
	for _, p := range []string{"usr/bin/podman", "usr/bin/systemd-cat", "usr/bin/mkdir", "usr/bin/rm", "usr/bin/timeout", "bin/sh", "usr/lib/systemd/user-generators/podman-user-generator"} {
		put(t, filepath.Join(root, p), "", 0o755)
	}
	for _, p := range []string{"etc/subuid", "etc/subgid"} {
		put(t, filepath.Join(root, p), "other:1:1\nme:100000:65536\n", 0o644)
	}
	f.h = &Host{
		ConfigHome: filepath.Join(dir, "config"), StateHome: filepath.Join(dir, "state"), RuntimeDir: filepath.Join(dir, "run"),
		UID: 1000, User: "me", Root: root, Run: f.run, Linker: f,
		Check:      func() error { return f.checked },
		RunnerUnit: sealab.RunnerUnit, LinkerUnit: sealab.LinkerUnit, TelemetryUnit: sealab.TelemetryUnit,
		Step: func(s string) { f.steps = append(f.steps, s) },
		Wait: 200 * time.Millisecond, Pause: time.Millisecond,
	}
	f.release(filepath.Join(dir, "prefix"), "v0.1.0", sealabDigest, telemetryDigest)
	return f
}

func (f *fake) unitPath(name string) string {
	return filepath.Join(f.h.ConfigHome, "containers", "systemd", name+".container")
}

func (f *fake) read(name string) string {
	b, err := os.ReadFile(f.unitPath(name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		f.t.Fatal(err)
	}
	return string(b)
}

// image is the name@digest that the unit of the service runs.
func (f *fake) image(service string) string {
	for line := range strings.Lines(f.read(strings.TrimSuffix(service, ".service"))) {
		if v, ok := strings.CutPrefix(line, "Image="); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func (f *fake) run(_ context.Context, name string, args ...string) (string, error) {
	call := filepath.Base(name) + " " + strings.Join(args, " ")
	for prefix, err := range f.fail {
		if strings.HasPrefix(call, prefix) {
			return "", err
		}
	}
	change := func() { f.changes = append(f.changes, call) }
	switch filepath.Base(name) {
	case "sealab-tether":
		if slices.Equal(args, []string{"--version"}) {
			return f.tether, nil
		}
	case "loginctl":
		if args[0] == "show-user" {
			if f.linger {
				return "yes\n", nil
			}
			return "no\n", nil
		}
		change()
		f.linger = true
		return "", nil
	case "podman":
		// id is the digest of the image of name, or "". The stand-in takes
		// it for the id.
		id := func(name string) string {
			if f.images[name] {
				_, digest, _ := strings.Cut(name, "@")
				return digest
			}
			if strings.HasPrefix(name, "sha256:") {
				return name
			}
			return f.tags[name]
		}
		switch {
		case args[0] == "image" && args[1] == "exists":
			if f.images[args[2]] {
				return "", nil
			}
			return "", errors.New("exit status 1")
		case args[0] == "image" && args[1] == "inspect":
			if got := id(args[len(args)-1]); got != "" {
				return got + "\n", nil
			}
			return "", errors.New("image not known")
		case args[0] == "tag":
			if id(args[1]) == "" {
				return "", errors.New("image not known")
			}
			change()
			f.tags[args[2]] = id(args[1])
			return "", nil
		case args[0] == "load":
			change()
			if filepath.Base(args[2]) == f.lost {
				return "", nil
			}
			for suffix, ref := range map[string]string{"sealab.oci.tar": "localhost/sealab", "telemetry.oci.tar": "localhost/sealab-svc-telemetry"} {
				if filepath.Base(args[2]) == suffix {
					digest, err := archiveDigest(args[2])
					if err != nil {
						return "", err
					}
					f.images[ref+"@"+digest] = true
				}
			}
			return "", nil
		}
	case "systemctl":
		args = args[1:] // --user
		switch args[0] {
		case "show":
			property, unit := strings.TrimPrefix(args[1], "--property="), args[len(args)-1]
			switch property {
			case "LoadState":
				if f.nix && unit == "sealab-apply.service" {
					return "loaded\n", nil
				}
				if f.loaded[unit] {
					return "loaded\n", nil
				}
				return "not-found\n", nil
			case "SourcePath":
				return f.source[unit] + "\n", nil
			case "ActiveState":
				if f.active[unit] {
					return "active\n", nil
				}
				return "inactive\n", nil
			case "NeedDaemonReload":
				if f.stale[unit] {
					return "yes\n", nil
				}
				return "no\n", nil
			case "Environment":
				return f.envs[unit] + "\n", nil
			}
		case "list-units":
			var out strings.Builder
			for _, unit := range slices.Sorted(maps.Keys(f.envs)) {
				fmt.Fprintf(&out, "%s loaded active running sealab: a task\n", unit)
			}
			return out.String(), nil
		case "daemon-reload":
			change()
			clear(f.stale)
			clear(f.loaded)
			for _, unit := range []string{linkerService, runnerService, telemetryService, oldTelemetryUnit + ".service"} {
				f.loaded[unit] = f.read(strings.TrimSuffix(unit, ".service")) != ""
			}
			return "", nil
		case "restart":
			change()
			for _, unit := range args[1:] {
				if !f.loaded[unit] {
					return "", errors.New("Unit " + unit + " not found")
				}
				f.active[unit] = true
				if unit == "sealab-linker.service" {
					digest := f.image(unit)
					f.runs = f.h.Build
					for ref, v := range builds {
						if strings.HasSuffix(digest, ref) {
							f.runs = build(v)
						}
					}
				}
			}
			return "", nil
		case "stop":
			change()
			for _, unit := range args[1:] {
				f.active[unit] = false
			}
			return "", nil
		}
	}
	f.t.Errorf("a call that the fake does not know: %s", call)
	return "", errors.New("unknown")
}

// builds says which version the image of a digest holds.
var builds = map[string]string{sealabDigest: "v0.1.0"}

func (f *fake) Version(context.Context) (version.Build, error) {
	if !f.active["sealab-linker.service"] || f.deaf != "" && strings.HasSuffix(f.image("sealab-linker.service"), f.deaf) {
		return version.Build{}, errors.New("no answer")
	}
	return f.runs, nil
}

// Word answers only while the Linker runs, as the socket of the host does.
func (f *fake) Word(_ context.Context, word string) (string, error) {
	if !f.active["sealab-linker.service"] {
		return "", errors.New("no answer")
	}
	return f.words[word], f.fail["word"]
}

func (f *fake) Bind(_ context.Context, word, image string) error {
	if err := f.fail["bind"]; err != nil {
		return err
	}
	f.changes = append(f.changes, "bind "+word+"="+image)
	f.words[word] = image
	return nil
}

func (f *fake) Realms(context.Context) (map[string]string, error) { return f.realms, nil }

func (f *fake) install(o Options) error { return f.h.Install(context.Background(), o) }

func (f *fake) must(o Options) {
	f.t.Helper()
	if err := f.install(o); err != nil {
		var r *Refusal
		if errors.As(err, &r) {
			f.t.Fatalf("install: refused: %q", r.Problems)
		}
		f.t.Fatalf("install: %v", err)
	}
}

// refused returns the problems of an install that the checks must stop before
// any change.
func (f *fake) refused(o Options) []string {
	f.t.Helper()
	before := len(f.changes)
	err := f.install(o)
	var r *Refusal
	if !errors.As(err, &r) {
		f.t.Fatalf("install was not refused: %v", err)
	}
	if len(f.changes) != before {
		f.t.Fatalf("a refused install changed the host: %q", f.changes[before:])
	}
	return r.Problems
}

func sum(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
