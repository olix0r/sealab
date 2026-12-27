package site

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const (
	v1 = "v0.1.0"
	v2 = "v0.2.0"
)

// member is one member of an archive. With no kind it is a file.
type member struct {
	name, body string
	kind       byte
}

func archive(t *testing.T, members []member) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	w := tar.NewWriter(zw)
	for _, m := range members {
		h := &tar.Header{Name: m.name, Typeflag: m.kind, Mode: 0o755}
		switch {
		case m.kind == tar.TypeSymlink || m.kind == tar.TypeLink:
			h.Linkname = m.body
		case strings.HasSuffix(m.name, "/"):
			h.Typeflag = tar.TypeDir
		default:
			h.Typeflag, h.Size = tar.TypeReg, int64(len(m.body))
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Size > 0 {
			io.WriteString(w, m.body)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// members are those of the main archive of a version.
func members(version string) []member {
	out := []member{{name: "bin/"}, {name: "share/"}, {name: "share/sealab/"}, {name: "share/sealab/" + version + "/"}, {name: "share/doc/sealab/"}}
	for _, name := range installed(version) {
		out = append(out, member{name: name, body: name + " of " + version})
	}
	return out
}

func installed(version string) []string {
	return []string{
		"bin/sealab", "bin/sealab-tether", "bin/sealab-bridge",
		"share/sealab/" + version + "/sealab.oci.tar", "share/sealab/" + version + "/telemetry.oci.tar",
		"share/doc/sealab/UNLICENSE",
	}
}

func mainName(version string) string { return "sealab-" + version + "-linux-amd64.tar.gz" }

func imageName(name, version string) string { return name + "-" + version + "-linux-amd64.oci.tar" }

// releases is a stand-in for the releases of the repository.
type releases struct {
	mu     sync.Mutex
	files  map[string][]byte // by "VERSION/FILE"
	latest string
	cut    string        // the file whose download ends early
	stall  string        // the file whose download stops half way
	held   chan struct{} // closed when the stall begins
	asked  []string
	url    string
}

// add gives a version its files and their SHA256SUMS.
func (r *releases) add(version string, files map[string][]byte) {
	var sums strings.Builder
	for name, body := range files {
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(body), name)
		r.files[version+"/"+name] = body
	}
	r.files[version+"/SHA256SUMS"] = []byte(sums.String())
}

func serve(t *testing.T) *releases {
	t.Helper()
	r := &releases{files: map[string][]byte{}, latest: v1, held: make(chan struct{})}
	for _, v := range []string{v1, v2, "v0.3.0-rc.1"} {
		r.add(v, map[string][]byte{
			mainName(v):                          archive(t, members(v)),
			imageName("sealab-svc-anthropic", v): []byte("anthropic of " + v),
			imageName("sealab-bridge", v):        []byte("bridge of " + v),
		})
	}
	done := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.asked = append(r.asked, req.URL.Path)
		path, ok := strings.CutPrefix(req.URL.Path, "/download/")
		if file, latest := strings.CutPrefix(req.URL.Path, "/latest/download/"); latest {
			path, ok = r.latest+"/"+file, true
		}
		body, found := r.files[path]
		cut, stall := r.cut != "" && strings.HasSuffix(path, r.cut), r.stall != "" && strings.HasSuffix(path, r.stall)
		r.mu.Unlock()
		if !ok || !found {
			http.NotFound(w, req)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		switch {
		case cut:
			w.Write(body[:len(body)/2])
		case stall:
			w.Write(body[:len(body)/2])
			w.(http.Flusher).Flush()
			close(r.held)
			<-done
		default:
			w.Write(body)
		}
	}))
	t.Cleanup(func() { close(done); s.Close() })
	r.url = s.URL
	return r
}

// host is one run's surroundings: a home, a prefix below it and a TMPDIR.
type host struct {
	t                      *testing.T
	r                      *releases
	home, prefix, tmp, bin string
	path                   string
}

func newHost(t *testing.T, r *releases) *host {
	dir := t.TempDir()
	h := &host{t: t, r: r, home: dir, prefix: dir + "/.local", tmp: dir + "/tmp", bin: dir + "/stubs", path: os.Getenv("PATH")}
	for _, d := range []string{h.tmp, h.bin} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

// stub puts a script of sh before the program of the same name.
func (h *host) stub(name, body string) {
	h.t.Helper()
	real, err := exec.LookPath(name)
	if err != nil {
		h.t.Fatal(err)
	}
	text := "#!/bin/sh\nREAL=" + real + "\n" + body + "\n"
	if err := os.WriteFile(h.bin+"/"+name, []byte(text), 0o755); err != nil {
		h.t.Fatal(err)
	}
	h.path = h.bin + ":" + os.Getenv("PATH")
}

func script(t *testing.T) []byte {
	t.Helper()
	text, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// command gives the script to sh through a pipe, as "curl URL | sh" does.
func (h *host) command(text []byte, args ...string) *exec.Cmd {
	sh, err := exec.LookPath("sh")
	if err != nil {
		h.t.Fatal(err)
	}
	cmd := exec.Command(sh, append([]string{"-s", "--"}, args...)...)
	cmd.Stdin = bytes.NewReader(text)
	cmd.Dir = h.home
	cmd.Env = []string{"HOME=" + h.home, "PATH=" + h.path, "TMPDIR=" + h.tmp, "SEALAB_RELEASES=" + h.r.url}
	return cmd
}

func (h *host) run(args ...string) (string, error) {
	out, err := h.command(script(h.t), args...).CombinedOutput()
	return string(out), err
}

func (h *host) install(args ...string) string {
	h.t.Helper()
	out, err := h.run(args...)
	if err != nil {
		h.t.Fatalf("install.sh %v: %v\n%s", args, err, out)
	}
	return out
}

// snapshot is each file and directory of the home but the TMPDIR and the
// stubs, with what a write would change.
func (h *host) snapshot() map[string]string {
	h.t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(h.home, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == h.tmp || path == h.bin {
			return filepath.SkipDir
		}
		if path == h.home {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		s := info.Mode().String()
		if info.Mode().IsRegular() {
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			s += fmt.Sprintf(" %d %d %q", info.Sys().(*syscall.Stat_t).Ino, info.ModTime().UnixNano(), body)
		}
		out[strings.TrimPrefix(path, h.home+"/")] = s
		return nil
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

func (h *host) wantSame(before map[string]string) {
	h.t.Helper()
	after := h.snapshot()
	for name, s := range after {
		if before[name] != s {
			h.t.Errorf("%s changed: %q, was %q", name, s, before[name])
		}
	}
	for name := range before {
		if _, ok := after[name]; !ok {
			h.t.Errorf("%s is gone", name)
		}
	}
}

// wantVersion checks that each program and each archive is that of version.
func (h *host) wantVersion(version string) {
	h.t.Helper()
	for _, name := range installed(version) {
		body, err := os.ReadFile(h.prefix + "/" + name)
		if err != nil || string(body) != name+" of "+version {
			h.t.Errorf("%s: %q, %v; want that of %s", name, body, err, version)
		}
		mode := fs.FileMode(0o644)
		if strings.HasPrefix(name, "bin/") {
			mode = 0o755
		}
		if info, err := os.Stat(h.prefix + "/" + name); err == nil && info.Mode().Perm() != mode {
			h.t.Errorf("%s has the mode %v, want %v", name, info.Mode().Perm(), mode)
		}
	}
}

// wantNoLeftovers checks that a run left nothing in TMPDIR, and no file
// beside those of a release.
func (h *host) wantNoLeftovers() {
	h.t.Helper()
	left, err := os.ReadDir(h.tmp)
	if err != nil || len(left) != 0 {
		h.t.Error("left in TMPDIR:", left, err)
	}
	for name := range h.snapshot() {
		if strings.Contains(name, ".sealab-new") {
			h.t.Error("left:", name)
		}
	}
}

func lastLine(out string) string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	return lines[len(lines)-1]
}

func TestAFreshInstallPutsEachFileBelowThePrefix(t *testing.T) {
	h := newHost(t, serve(t))
	out := h.install("--version", v1)
	h.wantVersion(v1)
	h.wantNoLeftovers()
	var files []string
	for name, s := range h.snapshot() {
		if !strings.HasPrefix(s, "d") {
			files = append(files, strings.TrimPrefix(name, ".local/"))
		}
	}
	want := installed(v1)
	slices.Sort(files)
	slices.Sort(want)
	if !slices.Equal(files, want) {
		t.Errorf("files %v, want %v", files, want)
	}
	if got := lastLine(out); got != "next: sealab host install" {
		t.Errorf("last line %q", got)
	}
	if line := `export PATH="` + h.prefix + `/bin:$PATH"`; !strings.Contains(out, line) {
		t.Errorf("no line %q in:\n%s", line, out)
	}
	if strings.Contains(out, "podman load") {
		t.Errorf("a load line with no --image:\n%s", out)
	}
}

func TestThePrefixCanBeGivenAndABinInPATHNeedsNoLine(t *testing.T) {
	h := newHost(t, serve(t))
	h.path = h.home + "/pre/bin:" + h.path
	out := h.install("--version", v1, "--prefix", "pre/")
	h.prefix = h.home + "/pre"
	h.wantVersion(v1)
	if strings.Contains(out, "export PATH") {
		t.Errorf("a PATH line for a bin that is in PATH:\n%s", out)
	}
	if _, err := os.Lstat(h.home + "/.local"); err == nil {
		t.Error("the default prefix was written too")
	}
}

func TestASecondRunChangesNothing(t *testing.T) {
	h := newHost(t, serve(t))
	h.install("--version", v1, "--image", "sealab-bridge")
	before := h.snapshot()
	out := h.install("--version", v1, "--image", "sealab-bridge")
	h.wantSame(before)
	h.wantNoLeftovers()
	if !strings.Contains(out, "already") || !strings.Contains(out, "podman load") {
		t.Errorf("output:\n%s", out)
	}
}

// A second run repairs what differs from the release, and no more.
func TestASecondRunPutsBackAFileThatDiffers(t *testing.T) {
	h := newHost(t, serve(t))
	h.install("--version", v1)
	before := h.snapshot()
	if err := os.Chmod(h.prefix+"/bin/sealab", 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(h.prefix + "/bin/sealab-tether"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sealab-bridge", h.prefix+"/bin/sealab-tether"); err != nil {
		t.Fatal(err)
	}
	h.install("--version", v1)
	h.wantVersion(v1)
	after := h.snapshot()
	if name := ".local/bin/sealab-bridge"; after[name] != before[name] {
		t.Error("a file that did not differ was written")
	}
}

func TestAnotherVersionReplacesTheProgramsAndKeepsTheArchives(t *testing.T) {
	h := newHost(t, serve(t))
	h.install("--version", v1, "--image", "sealab-bridge")
	h.install("--version", v2)
	h.wantVersion(v2)
	for _, name := range []string{"sealab.oci.tar", "telemetry.oci.tar", imageName("sealab-bridge", v1)} {
		if _, err := os.Stat(h.prefix + "/share/sealab/" + v1 + "/" + name); err != nil {
			t.Error(err)
		}
	}
	h.install("--version", v1)
	h.wantVersion(v1)
}

func TestWithNoVersionTheNewestReleaseIsTaken(t *testing.T) {
	r := serve(t)
	r.latest = v2
	h := newHost(t, r)
	h.install()
	h.wantVersion(v2)
	if !slices.Contains(r.asked, "/download/"+v2+"/"+mainName(v2)) {
		t.Error("the archive is not from the version that SHA256SUMS names:", r.asked)
	}
}

func TestAPrereleaseNeedsItsVersion(t *testing.T) {
	r := serve(t)
	r.latest = "v0.3.0-rc.1"
	h := newHost(t, r)
	if out, err := h.run(); err == nil || !strings.Contains(out, "--version v0.3.0-rc.1") {
		t.Errorf("%v\n%s", err, out)
	}
	h.wantSame(map[string]string{})
	h.install("--version", "v0.3.0-rc.1")
	h.wantVersion("v0.3.0-rc.1")
}

func TestAnImageGetsItsArchiveAndItsLoadLine(t *testing.T) {
	h := newHost(t, serve(t))
	out := h.install("--version", v1, "--image", "sealab-svc-anthropic", "--image", "sealab-bridge")
	for name, body := range map[string]string{"sealab-svc-anthropic": "anthropic", "sealab-bridge": "bridge"} {
		file := h.prefix + "/share/sealab/" + v1 + "/" + imageName(name, v1)
		got, err := os.ReadFile(file)
		if err != nil || string(got) != body+" of "+v1 {
			t.Error(file, string(got), err)
		}
		if line := `podman load -i "` + file + `"` + "\n"; !strings.Contains(out, line) {
			t.Errorf("no line %q in:\n%s", line, out)
		}
	}
}

func TestADryRunWritesNothing(t *testing.T) {
	h := newHost(t, serve(t))
	out := h.install("--version", v1, "--dry-run")
	h.wantSame(map[string]string{})
	h.wantNoLeftovers()
	for _, name := range installed(v1) {
		if !strings.Contains(out, "would write "+h.prefix+"/"+name+"\n") {
			t.Errorf("no line for %s:\n%s", name, out)
		}
	}
	h.install("--version", v1)
	before := h.snapshot()
	if out := h.install("--version", v1, "--dry-run"); strings.Contains(out, "would write") {
		t.Errorf("an install that is there:\n%s", out)
	}
	h.wantSame(before)
}

// Each run that cannot install changes nothing in a prefix that holds a
// version, and says what is wrong.
func TestARunThatCannotInstallChangesNothing(t *testing.T) {
	main := func(extra ...member) func(*host) {
		return func(h *host) {
			h.r.add(v2, map[string][]byte{mainName(v2): archive(h.t, append(members(v2), extra...))})
		}
	}
	tools := func(without string) func(*host) {
		return func(h *host) {
			for _, name := range []string{"sh", "uname", "curl", "tar", "gzip", "sha256sum", "mktemp", "mkdir", "cp", "chmod", "mv", "rm", "rmdir"} {
				real, err := exec.LookPath(name)
				if err != nil {
					h.t.Fatal(err)
				}
				if name != without {
					if err := os.Symlink(real, h.bin+"/"+name); err != nil {
						h.t.Fatal(err)
					}
				}
			}
			h.path = h.bin
		}
	}
	uname := func(system, machine string) func(*host) {
		return func(h *host) {
			h.stub("uname", `case $1 in -s) echo `+system+` ;; -m) echo `+machine+` ;; esac`)
		}
	}
	put := func(name string, dir bool) func(*host) {
		return func(h *host) {
			path := h.prefix + "/" + name
			os.RemoveAll(path)
			var err error
			if dir {
				err = os.MkdirAll(path, 0o755)
			} else {
				err = os.WriteFile(path, []byte("x"), 0o644)
			}
			if err != nil {
				h.t.Fatal(err)
			}
		}
	}
	image := []string{"--version", v2, "--image", "sealab-bridge"}
	cases := []struct {
		name  string
		setup func(*host)
		args  []string // by default --version v2
		says  string
	}{
		{name: "the sum of the archive differs", setup: func(h *host) { h.r.files[v2+"/"+mainName(v2)] = archive(h.t, members("other")) }, says: "sum differs"},
		{name: "the sum of an image differs", setup: func(h *host) { h.r.files[v2+"/"+imageName("sealab-bridge", v2)] = []byte("other") }, args: image, says: "sum differs"},
		{name: "SHA256SUMS does not name the archive", setup: func(h *host) { h.r.add(v2, map[string][]byte{"other": nil}) }, says: "SHA256SUMS does not name " + mainName(v2)},
		{name: "SHA256SUMS does not name the image", args: []string{"--version", v2, "--image", "sealab-svc-none"}, says: "SHA256SUMS does not name " + imageName("sealab-svc-none", v2)},
		{name: "the download of the archive ends early", setup: func(h *host) { h.r.cut = mainName(v2) }, says: "cannot get"},
		{name: "the download of the sums ends early", setup: func(h *host) { h.r.cut = "SHA256SUMS" }, says: "cannot get"},
		{name: "no such version", args: []string{"--version", "v9.9.9"}, says: "cannot get"},
		{name: "no form of a version", args: []string{"--version", "v1/../.."}, says: "not a version"},
		{name: "an image name with a path", args: []string{"--version", v2, "--image", "../x"}, says: "not a name of an image"},
		{name: "another system", setup: uname("Darwin", "x86_64"), says: "Linux on x86-64 alone"},
		{name: "another processor", setup: uname("Linux", "aarch64"), says: "Linux on x86-64 alone"},
		{name: "a name above the prefix", setup: main(member{name: "../evil"}), says: "leaves the prefix"},
		{name: "a name that climbs out", setup: main(member{name: "share/doc/sealab/../../../../evil"}), says: "leaves the prefix"},
		{name: "an absolute name", setup: main(member{name: "/tmp/evil"}), says: "leaves the prefix"},
		{name: "a symlink", setup: main(member{name: "share/doc/sealab/l", body: "/etc", kind: tar.TypeSymlink}), says: "no file and no directory"},
		{name: "a hard link", setup: main(member{name: "share/doc/sealab/l", body: "bin/sealab", kind: tar.TypeLink}), says: "no file and no directory"},
		{name: "another top directory", setup: main(member{name: "etc/evil"}), says: "no file of a release"},
		{name: "another program", setup: main(member{name: "bin/ls"}), says: "no file of a release"},
		{name: "archives of another version", setup: main(member{name: "share/sealab/" + v1 + "/sealab.oci.tar"}), says: "no file of a release"},
		{name: "no program", setup: func(h *host) {
			h.r.add(v2, map[string][]byte{mainName(v2): archive(h.t, []member{{name: "share/doc/sealab/x"}})})
		}, says: "no bin/sealab"},
		{name: "not an archive", setup: func(h *host) { h.r.add(v2, map[string][]byte{mainName(v2): []byte("text")}) }, says: "cannot read"},
		{name: "a directory in the place of a file", setup: put("bin/sealab-bridge", true), says: "is a directory"},
		{name: "a file in the place of a directory", setup: put("share/sealab/"+v2, false), says: "cannot make"},
		{name: "a write that fails", setup: func(h *host) {
			h.stub("cp", `case $2 in *telemetry*) echo "no space" >&2; exit 1 ;; esac; exec $REAL "$@"`)
		}, says: "cannot write"},
		{name: "no curl", setup: tools("curl"), says: "needs curl"},
		{name: "no tar", setup: tools("tar"), says: "needs tar"},
		{name: "no gzip", setup: tools("gzip"), says: "needs gzip"},
		{name: "no sha256sum", setup: tools("sha256sum"), says: "needs sha256sum"},
		{name: "an unknown argument", args: []string{"--force"}, says: "usage:"},
		{name: "an option with no value", args: []string{"--version"}, says: "needs a value"},
		{name: "an option with an empty value", args: []string{"--prefix", ""}, says: "needs a value"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHost(t, serve(t))
			h.install("--version", v1)
			if c.setup != nil {
				c.setup(h)
			}
			args := c.args
			if args == nil {
				args = []string{"--version", v2}
			}
			before := h.snapshot()
			out, err := h.run(args...)
			if err == nil || !strings.Contains(out, c.says) {
				t.Errorf("err %v, want %q in:\n%s", err, c.says, out)
			}
			h.wantSame(before)
			h.wantNoLeftovers()
		})
	}
}

// The control of the cases above: the tools that they allow are enough.
func TestTheToolsThatItNamesAreEnough(t *testing.T) {
	h := newHost(t, serve(t))
	for _, name := range []string{"sh", "uname", "curl", "tar", "gzip", "sha256sum", "mktemp", "mkdir", "cp", "chmod", "mv", "rm", "rmdir"} {
		real, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, h.bin+"/"+name); err != nil {
			t.Fatal(err)
		}
	}
	h.path = h.bin
	h.install("--version", v1)
	h.wantVersion(v1)
}

func TestAnArchiveOfNamesWithADotInstalls(t *testing.T) {
	r := serve(t)
	dotted := []member{{name: "./"}}
	for _, m := range members(v1) {
		m.name = "./" + m.name
		dotted = append(dotted, m)
	}
	r.add(v1, map[string][]byte{mainName(v1): archive(t, dotted)})
	h := newHost(t, r)
	h.install("--version", v1)
	h.wantVersion(v1)
}

// A signal during the download or the copies leaves the old version. One
// during the renames lets them end.
func TestARunThatIsStoppedLeavesOneVersionWhole(t *testing.T) {
	old := func(t *testing.T) *host {
		h := newHost(t, serve(t))
		h.install("--version", v1)
		return h
	}
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP} {
		t.Run("in the download, by "+sig.String(), func(t *testing.T) {
			h := old(t)
			h.r.stall = mainName(v2)
			before := h.snapshot()
			cmd := h.command(script(t), "--version", v2)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-h.r.held:
			case <-time.After(10 * time.Second):
				t.Fatal("no download")
			}
			syscall.Kill(-cmd.Process.Pid, sig)
			if err := cmd.Wait(); err == nil {
				t.Error("a stopped run ended well")
			}
			h.wantSame(before)
			h.wantNoLeftovers()
		})
		// The signal goes to the shell, after the program that it waits for.
		for _, program := range []string{"cp", "mv"} {
			t.Run("at each "+program+", by "+sig.String(), func(t *testing.T) {
				h := old(t)
				h.stub(program, `$REAL "$@" || exit; kill -`+strconv.Itoa(int(sig))+` $PPID`)
				before := h.snapshot()
				out, err := h.run("--version", v2)
				if program == "cp" {
					if err == nil {
						t.Error("a stopped run ended well:", out)
					}
					h.wantSame(before)
				} else {
					if err != nil {
						t.Error(err, out)
					}
					h.wantVersion(v2)
				}
				h.wantNoLeftovers()
			})
		}
	}
}

// A reader that goes away, as "| head" does, stops no rename.
func TestAClosedOutputLeavesOneVersionWhole(t *testing.T) {
	h := newHost(t, serve(t))
	h.install("--version", v1)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	read.Close()
	defer write.Close()
	cmd := h.command(script(t), "--version", v2)
	cmd.Stdout = write
	cmd.Run()
	h.wantVersion(v2)
	h.wantNoLeftovers()
}

// "curl URL | sh" runs what has come when the download ends early.
func TestACutScriptRunsNothing(t *testing.T) {
	r := serve(t)
	h := newHost(t, r)
	text := bytes.TrimRight(script(t), "\n")
	for n := range len(text) {
		h.command(text[:n]).Run()
		if len(r.asked) != 0 {
			t.Fatalf("the first %d bytes ran; they end %q", n, text[max(0, n-40):n])
		}
	}
	h.wantSame(map[string]string{})
}
