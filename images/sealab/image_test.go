package sealab

import (
	"archive/tar"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/front"
	"tangled.org/olix0r.net/sealab/internal/gitservice"
	"tangled.org/olix0r.net/sealab/internal/proxy"
)

// linkNames are the names that the binary answers to, beside its own.
func linkNames() []string {
	return append([]string{proxy.Name, gitservice.HelperName, front.HookName}, front.Names()...)
}

// The image holds each name of the binary as a link to it, the module for
// Python and the program of the login of agy, at the paths that a container
// that mounts the image uses.
func TestTheContainerfileLinksEachNameAndHoldsTheModuleAndTheLogin(t *testing.T) {
	data, err := os.ReadFile("Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, name := range linkNames() {
		if !regexp.MustCompile(`ln -s sealab /out/` + name + `\s`).MatchString(text) {
			t.Errorf("the Containerfile makes no link %s to the binary", name)
		}
	}
	for _, want := range []string{
		"COPY --chmod=0755 sealab sealab-agy-login /out/\n",
		"COPY --chmod=0644 sealab.py /out/python/sealab.py\n",
		"COPY --from=tree /out/ /\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the Containerfile lacks %q", want)
		}
	}
}

// TestTheBuiltImageHoldsTheTreeThatATaskMounts reads the files of the image
// that SEALAB_TEST_SEALAB_IMAGE names, built from this tree by the
// Containerfile beside this test. It skips without the variable, so that it
// judges no image of an earlier build, and without podman.
func TestTheBuiltImageHoldsTheTreeThatATaskMounts(t *testing.T) {
	image := os.Getenv("SEALAB_TEST_SEALAB_IMAGE")
	if image == "" {
		t.Skip("SEALAB_TEST_SEALAB_IMAGE names no image of this build")
	}
	podman, err := exec.LookPath("podman")
	if err != nil {
		t.Skip("podman is missing")
	}
	if err := exec.Command(podman, "image", "exists", image).Run(); err != nil {
		t.Fatalf("the image %s is missing", image)
	}
	out, err := exec.Command(podman, "create", "--pull=never", image).Output()
	if err != nil {
		t.Fatalf("podman create: %v", err)
	}
	id := strings.TrimSpace(string(out))
	t.Cleanup(func() { exec.Command(podman, "rm", id).Run() })
	export := exec.Command(podman, "export", id)
	stream, err := export.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := export.Start(); err != nil {
		t.Fatal(err)
	}
	files := map[string]*tar.Header{}
	for r := tar.NewReader(stream); ; {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		files[strings.TrimSuffix(strings.TrimPrefix(h.Name, "./"), "/")] = h
	}
	if err := export.Wait(); err != nil {
		t.Fatal(err)
	}
	for _, name := range linkNames() {
		if h := files[name]; h == nil || h.Typeflag != tar.TypeSymlink || h.Linkname != "sealab" {
			t.Errorf("%s is no link to sealab: %+v", name, h)
		}
	}
	// The task's user is any user, so each file and directory is open to all.
	for name, mode := range map[string]int64{"sealab": 0o755, "sealab-agy-login": 0o755, "python": 0o755, "python/sealab.py": 0o644} {
		if h := files[name]; h == nil || h.Mode&0o777 != mode {
			t.Errorf("%s: %+v, want the mode %o", name, h, mode)
		}
	}
}
