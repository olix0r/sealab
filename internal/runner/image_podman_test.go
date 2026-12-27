package runner

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// buildImage builds an image of the lines of a Containerfile on top of
// testImage, and arranges its removal.
func (e *podmanEnv) buildImage(t *testing.T, lines ...string) string {
	t.Helper()
	text := strings.NewReader("FROM " + testImage + "\n" + strings.Join(lines, "\n") + "\n")
	return e.makeImage(t, text, func(image string) []string {
		return []string{"build", "--pull=never", "--network=none", "--format=docker", "--tag=" + image, "--file=-", t.TempDir()}
	})
}

// makeImage runs podman with the arguments that args gives for a new image
// name, and the input in, and arranges the removal of the image.
func (e *podmanEnv) makeImage(t *testing.T, in io.Reader, args func(image string) []string) string {
	t.Helper()
	image := "localhost/sealab-test-" + strings.ToLower(rand.Text()) + ":latest"
	cmd := exec.Command(e.podman, args(image)...)
	cmd.Stdin = in
	t.Cleanup(func() { exec.Command(e.podman, "rmi", "--force", image).Run() })
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("podman %q: %v: %s", cmd.Args, err, out)
	}
	return image
}

// linkImage makes an image that holds the links links, by their paths, and the
// directories that they lie in, and arranges its removal. A build cannot put a
// link at /run or /dev, which are mounts while its commands run.
func (e *podmanEnv) linkImage(t *testing.T, links map[string]string) string {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	write := func(h *tar.Header) {
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
	}
	// podman imports no archive that names a path twice.
	made := map[string]bool{}
	for link, target := range links {
		name := strings.TrimPrefix(link, "/")
		for i, c := range name {
			if c == '/' && !made[name[:i+1]] {
				made[name[:i+1]] = true
				write(&tar.Header{Typeflag: tar.TypeDir, Name: name[:i+1], Mode: 0o755})
			}
		}
		write(&tar.Header{Typeflag: tar.TypeSymlink, Name: name, Linkname: target, Mode: 0o777})
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return e.makeImage(t, &buf, func(image string) []string { return []string{"import", "-", image} })
}

// refusedAndNothingMade starts the task in, with an id of its own, and fails
// the test unless the start is refused and the realm directory and each
// directory of dirs hold what they held before.
func (e *podmanEnv) refusedAndNothingMade(t *testing.T, in StartInput, dirs ...string) {
	t.Helper()
	cursor := e.cursor(t)
	id := e.newRun(t)
	dirs = append(dirs, filepath.Join(e.realms, id))
	var before [][]string
	for _, d := range dirs {
		before = append(before, listTree(t, e, d))
	}
	in.ID, in.Args = id, []string{"true"}
	body, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	w := call(t, e.h, "/"+WriteService+"/Start", string(body), nil)
	if w.Code == http.StatusOK {
		e.waitEnd(t, cursor, id)
		e.stop(t, id)
	}
	for i, d := range dirs {
		if after := listTree(t, e, d); !slices.Equal(before[i], after) {
			t.Errorf("%s held %q, and after the start %q", d, before[i], after)
		}
	}
	wantCode(t, w, service.InvalidArgument)
}

// With real podman: an image with a link on the path of a mount of the task
// makes nothing in the realm directory or in a read-only volume, also through a
// chain of links, in each order of the volumes' names. The runtime follows such
// a link and makes the directory that it mounts on.
func TestAnImagesLinkLeadsNoMountOfATaskIntoTheHost(t *testing.T) {
	e := testPodman(t)
	var labels, dirs [3]string
	for i := range labels {
		labels[i], dirs[i] = partVolume(t, e)
	}
	at := func(i int, path, mode string) Volume { return Volume{Name: labels[i], Path: path, Mode: mode} }
	type links = map[string]string
	type test struct {
		name  string
		links links
		vols  []Volume
	}
	cases := []test{{"a parent into the realm directory", links{"/vol": "/run/sealab"}, []Volume{at(0, "/vol/src", "ro")}}}
	for _, p := range []string{"/run", "/dev", "/var/tmp"} {
		cases = append(cases, test{p + " into a read-only volume", links{p: "/vol/src"}, []Volume{at(0, "/vol/src", "ro")}})
	}
	for _, n := range [][3]string{{"a", "m", "z"}, {"z", "m", "a"}} {
		x, m, y := "/vol/"+n[0], "/vol/"+n[1], "/vol/"+n[2]
		cases = append(cases,
			test{x + " through a link below " + y, links{x: y + "/l", y + "/l": "/srv"}, []Volume{at(0, x, ""), at(1, y, "ro")}},
			test{x + " through " + y + " into the realm directory", links{x: y + "/l", y + "/l": "/run/sealab/x"}, []Volume{at(0, x, ""), at(1, y, "")}},
			test{m + " through " + y + " into " + x, links{m: y + "/l", y + "/l": x + "/made"}, []Volume{at(0, x, "ro"), at(1, m, ""), at(2, y, "")}})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e.refusedAndNothingMade(t, StartInput{Image: e.linkImage(t, c.links), Volumes: c.vols}, dirs[:]...)
		})
	}
}

// With real podman: the WORKDIR of an image that is missing in a read-only
// volume or in the realm directory starts no task and makes nothing there. So
// does a link on the path of the working directory, the image's or the task's
// own.
func TestAnImagesWorkingDirectoryMakesNothingInTheHost(t *testing.T) {
	e := testPodman(t)
	src, srcDir := partVolume(t, e)
	ro := []Volume{{Name: src, Path: "/vol/src", Mode: "ro"}}
	for name, c := range map[string]struct {
		own   string
		lines []string
	}{
		"in a read-only volume":                {"", []string{"WORKDIR /vol/src/x"}},
		"through a link":                       {"", []string{"RUN mkdir -p /vol/src && ln -s /vol/src /data", "WORKDIR /data/x"}},
		"in the realm directory":               {"", []string{"WORKDIR /run/sealab/x"}},
		"behind a link that the volume covers": {"", []string{"RUN mkdir -p /vol/src && ln -s /srv /vol/src/x", "WORKDIR /vol/src/x"}},
		"the task's own":                       {"/data/x", []string{"RUN ln -s /vol/src /data"}},
		// podman cuts it in the inspect.
		"too long": {"", []string{"WORKDIR /" + strings.Repeat("abcdefghi/", 150)}},
	} {
		t.Run(name, func(t *testing.T) {
			e.refusedAndNothingMade(t, StartInput{Image: e.buildImage(t, c.lines...), Workdir: c.own, Volumes: ro}, srcDir)
		})
	}
}

// With real podman: an ordinary image starts in its WORKDIR. The WORKDIR may
// be on the image's root, also one that the image's files lack, which podman
// makes in the container, or be a directory of a read-only volume.
// The image may have links that no mount and no working directory passes.
func TestAnOrdinaryImageStartsInItsWorkingDirectory(t *testing.T) {
	e := testPodman(t)
	src, _ := partVolume(t, e)
	run := func(t *testing.T, in StartInput) string {
		t.Helper()
		ev, out := e.runForOutput(t, in)
		if ev.ExitCode == nil || *ev.ExitCode != 0 {
			t.Fatalf("the task ended %+v", ev)
		}
		return out
	}
	rw := []Volume{{Name: src, Path: "/vol/src"}}
	ro := []Volume{{Name: src, Path: "/vol/src", Mode: "ro"}}
	run(t, StartInput{Image: testImage, Args: []string{"mkdir", "/vol/src/ws"}, Volumes: rw})
	for name, c := range map[string]struct {
		lines []string
		want  string
	}{
		"on the root":            {[]string{"WORKDIR /made/by/build"}, "/made/by/build\n"},
		"in a read-only volume":  {[]string{"WORKDIR /vol/src/ws"}, "/vol/src/ws\n"},
		"with a link of its own": {[]string{"RUN ln -s /tmp /elsewhere", "WORKDIR /srv"}, "/srv\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := run(t, StartInput{Image: e.buildImage(t, c.lines...), Args: []string{"pwd", "-P"}, Volumes: ro}); got != c.want {
				t.Fatalf("the task printed %q, want %q", got, c.want)
			}
		})
	}
}

// runAsAnotherUser is runForOutput for a task whose user is not root. crun
// gives the file of the standard output to the user of the container. The
// Runner of a test runs on the host and not in its container, so it cannot open
// that file until the test takes it back in podman's user namespace.
func (e *podmanEnv) runAsAnotherUser(t *testing.T, in StartInput) (Event, string) {
	t.Helper()
	in.ProcessesMax = MinProcesses
	cursor := e.cursor(t)
	in.ID = e.newRun(t)
	e.start(t, in)
	ev, _ := e.waitEnd(t, cursor, in.ID)
	if err := exec.Command(e.podman, "unshare", "chown", "0:0", filepath.Join(e.output, in.ID)).Run(); err != nil {
		t.Fatal(err)
	}
	out := string(e.outputOf(t, in.ID))
	e.stop(t, in.ID)
	return ev, out
}

// With real podman: podman mounts in a task nothing but what the check of the
// image looks at, also for a program that is an init and a user that the image
// does not know. A new podman with one more mount fails here.
func TestPodmanMountsNoMoreThanTheCheckLooksAt(t *testing.T) {
	e := testPodman(t)
	src, _ := partVolume(t, e)
	image := e.buildImage(t,
		`RUN printf '#!/bin/sh\nexec cat /proc/self/mountinfo\n' >/sbin/init && chmod 755 /sbin/init`,
		"USER 4242", `ENTRYPOINT ["/sbin/init"]`)
	ev, out := e.runAsAnotherUser(t, StartInput{Image: image, Volumes: []Volume{{Name: src, Path: "/vol/src"}}})
	if ev.ExitCode == nil || *ev.ExitCode != 0 || !strings.Contains(out, " /proc ") {
		t.Fatalf("the task ended %+v and printed %q", ev, out)
	}
	known := append([]string{realmMount, "/vol/src"}, podmanMounts...)
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		// The fifth field is the path of the mount.
		fields := strings.Fields(line)
		if len(fields) < 5 {
			t.Fatalf("the line %q of mountinfo", line)
		}
		// A mount below another of the list lies on no file of the image.
		if at := fields[4]; at != "/" && !slices.ContainsFunc(known, func(m string) bool { return at == m || strings.HasPrefix(at, m+"/") }) {
			t.Errorf("the task has a mount at %s, which the check does not look at", at)
		}
	}
}

// With real podman: an image of no layer starts no task.
func TestAnImageOfNoLayerStartsNoTask(t *testing.T) {
	e := testPodman(t)
	image := e.makeImage(t, strings.NewReader("FROM scratch\nENV A=1\n"), func(image string) []string {
		return []string{"build", "--network=none", "--tag=" + image, "--file=-", t.TempDir()}
	})
	e.refusedAndNothingMade(t, StartInput{Image: image})
}

// With real podman: the HEALTHCHECK of an image does not run.
func TestTheHealthCheckOfAnImageDoesNotRun(t *testing.T) {
	e := testPodman(t)
	// The number marks the process of this test's check among those of the
	// host.
	raw := make([]byte, 3)
	rand.Read(raw)
	seconds := strconv.Itoa(100000 + int(raw[0])<<16 + int(raw[1])<<8 + int(raw[2]))
	image := e.buildImage(t, "HEALTHCHECK --interval=2s --timeout=60s CMD sleep "+seconds)
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: image, Args: []string{"sleep", "60"}})
	e.waitState(t, id, StateRunning, 30*time.Second)
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		cmdlines, err := filepath.Glob("/proc/[0-9]*/cmdline")
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range cmdlines {
			if line, err := os.ReadFile(p); err == nil && bytes.Equal(line, []byte("sleep\x00"+seconds+"\x00")) {
				t.Fatalf("the health check of the image runs: %s", p)
			}
		}
	}
	e.stop(t, id)
}

// With real podman: a task of an image that holds nothing of sealab runs its
// command under the proxy of the image sealab, with its names on the PATH, as
// the user of the image's label and in the image's WORKDIR. The image sealab is
// the one that SEALAB_TEST_SEALAB_IMAGE names, built from this tree.
func TestAnImageWithoutSealabRunsWithTheMount(t *testing.T) {
	sealab := os.Getenv("SEALAB_TEST_SEALAB_IMAGE")
	if sealab == "" {
		t.Skip("SEALAB_TEST_SEALAB_IMAGE names no image of this build")
	}
	e := testPodman(t)
	e.r.SealabImage = sealab
	if err := e.r.FindSealabImage(context.Background()); err != nil {
		t.Fatal(err)
	}
	image := e.buildImage(t, `LABEL devcontainer.metadata='[{"remoteUser":"ubuntu"}]'`, "ENV PATH=/usr/bin:/bin", "STOPSIGNAL SIGWINCH", "WORKDIR /srv")
	ev, out := e.runAsAnotherUser(t, StartInput{Image: image, Args: []string{"sh", "-c", `id -un; echo "$HOME $PATH $PYTHONPATH"; pwd; command -v sealab`}})
	want := "ubuntu\n/home/ubuntu /run/sealab-bin:/usr/bin:/bin /run/sealab-bin/python\n/srv\n/run/sealab-bin/sealab\n"
	if ev.ExitCode == nil || *ev.ExitCode != 0 || out != want {
		t.Errorf("the task ended %+v and printed %q, want %q", ev, out, want)
	}
}

// With real podman: a task with a network has the host's bundle at
// /run/sealab-certs, read-only, and no variable without the proxy, and a task
// with no network has no file there.
func TestATaskWithANetworkHasTheHostsCertificates(t *testing.T) {
	e := testPodman(t)
	e.r.CAFile = writeCA(t)
	const script = `f=/run/sealab-certs/ca-certificates.crt
if [ -e $f ]; then cat $f; (echo x >>$f) 2>/dev/null || echo read-only; else echo none; fi
echo "${SSL_CERT_FILE-unset}"`
	for network, want := range map[string]string{"pasta": "a bundle\nread-only\nunset\n", "": "none\nunset\n"} {
		ev, out := e.runAsAnotherUser(t, StartInput{Image: testImage, Network: network, Args: []string{"sh", "-c", script}})
		if ev.ExitCode == nil || *ev.ExitCode != 0 || out != want {
			t.Errorf("with the network %q the task ended %+v and printed %q, want %q", network, ev, out, want)
		}
	}
}

// With real podman: the proxy of the image sealab, which
// SEALAB_TEST_SEALAB_IMAGE names, points a program of an image with no part of
// sealab at the host's bundle.
func TestTheProxyOfTheMountPointsAProgramAtTheHostsCertificates(t *testing.T) {
	sealab := os.Getenv("SEALAB_TEST_SEALAB_IMAGE")
	if sealab == "" {
		t.Skip("SEALAB_TEST_SEALAB_IMAGE names no image of this build")
	}
	e := testPodman(t)
	e.r.SealabImage, e.r.CAFile = sealab, writeCA(t)
	if err := e.r.FindSealabImage(context.Background()); err != nil {
		t.Fatal(err)
	}
	ev, out := e.runAsAnotherUser(t, StartInput{Image: testImage, Network: "pasta", Args: []string{"sh", "-c", `cat "$SSL_CERT_FILE" "$GIT_SSL_CAINFO"`}})
	if want := "a bundle\na bundle\n"; ev.ExitCode == nil || *ev.ExitCode != 0 || out != want {
		t.Errorf("the task ended %+v and printed %q, want %q", ev, out, want)
	}
}

// writeCA writes a file that stands for the host's bundle, and returns its
// path.
func writeCA(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(path, []byte("a bundle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}
