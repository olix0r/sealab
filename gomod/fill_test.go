package gomod

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The modules of the test are small, and one needs another: rsc.io/sampler
// requires golang.org/x/text, which the test does not name. The proxy holds
// more than these four: "go get" also reads the go.mod of the newest version
// of a module, for its retractions.
var (
	named = []string{
		"github.com/fatih/camelcase@v1.0.0",
		"github.com/ncruces/julianday@v1.0.0",
		"rsc.io/sampler@v1.3.0",
	}
	unnamed = "golang.org/x/text@v0.0.0-20170915032832-14c0d48ead0c"
)

// fill runs fill.sh for the modules of the test with the network, and returns
// the proxy that it leaves. It skips where Go's module proxy does not answer,
// as in a task.
func fill(t *testing.T) string {
	t.Helper()
	client := http.Client{Timeout: 5 * time.Second}
	res, err := client.Head("https://proxy.golang.org/")
	if err != nil {
		t.Skipf("Go's module proxy does not answer: %v", err)
	}
	res.Body.Close()

	stage := t.TempDir()
	gomod := filepath.Join(t.TempDir(), "go.mod")
	if err := os.WriteFile(gomod, []byte("module try\n\ngo 1.21\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", append([]string{"fill.sh", stage, gomod}, named...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("fill.sh: %v\n%s", err, out)
	}
	return filepath.Join(stage, "proxy")
}

// held returns the modules that the fill says the proxy holds, from the file
// "modules" beside it.
func held(t *testing.T, proxy string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(filepath.Dir(proxy), "modules"))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(data))
}

// download runs "go mod download" for each module, one process for each, as
// a task does: with the proxy as its one source, no network, and the module
// cache and the GOPATH that it is given.
func download(t *testing.T, proxy, state string, modules ...string) (string, error) {
	t.Helper()
	work := filepath.Join(state, "work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, m := range modules {
		cmd := exec.Command("go", "mod", "download", m)
		cmd.Dir = work
		cmd.Env = append(os.Environ(),
			"GOPROXY=file://"+proxy,
			"GOSUMDB=sum.golang.org",
			"GOMODCACHE="+filepath.Join(state, "mod"),
			"GOPATH="+filepath.Join(state, "gopath"),
			"GOFLAGS=-modcacherw",
			"GOTOOLCHAIN=local",
			"GOWORK=off",
			"GONOSUMDB=", "GONOPROXY=", "GOPRIVATE=", "GOINSECURE=",
			// A read that leaves the proxy fails at once.
			"HTTPS_PROXY=http://127.0.0.1:9", "HTTP_PROXY=http://127.0.0.1:9", "NO_PROXY=",
		)
		cmd.Stdout, cmd.Stderr = &out, &out
		if err := cmd.Run(); err != nil {
			return out.String(), err
		}
	}
	return out.String(), nil
}

// lookups returns the path of each answer of the checksum database that the
// proxy holds, one for each module.
func lookups(t *testing.T, proxy string) []string {
	t.Helper()
	var files []string
	root := filepath.Join(proxy, "sumdb", "sum.golang.org", "lookup")
	err := filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			files = append(files, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// A task's go checks a record against the newest tree head that it has seen,
// and reads the tiles of that head. The checksum database answers each lookup
// with a head of its own, so a plain copy of a download cache holds the tiles
// of the heads that the download saw, in the order that it saw them, and a
// task that meets the modules in another order asks for a tile that is not
// there. The fill gives every lookup one head and holds the tiles of that
// head, so every order passes.
func TestAFilledProxyPassesInANewStateInAnyOrder(t *testing.T) {
	proxy := fill(t)

	all := held(t, proxy)
	for _, m := range append(slices.Clone(named), unnamed) {
		if !slices.Contains(all, m) {
			t.Errorf("the proxy holds %v, and not %s", all, m)
		}
	}
	files := lookups(t, proxy)
	if len(files) != len(all) {
		t.Errorf("the proxy holds %d lookups for %d modules", len(files), len(all))
	}
	heads := map[string]bool{}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		_, note, ok := strings.Cut(string(data), "\n\ngo.sum database tree\n")
		if !ok {
			t.Fatalf("%s holds no tree head", f)
		}
		size, _, _ := strings.Cut(note, "\n")
		heads[size] = true
	}
	if len(heads) != 1 {
		t.Errorf("the lookups hold %d tree heads, want one: %v", len(heads), heads)
	}
	if _, err := os.Stat(filepath.Join(proxy, "sumdb", "sum.golang.org", "supported")); err != nil {
		t.Errorf("without this file go asks the checksum database itself: %v", err)
	}

	for _, m := range all {
		if out, err := download(t, proxy, t.TempDir(), m); err != nil {
			t.Errorf("%s alone, in a new state: %v\n%s", m, err, out)
		}
	}
	if out, err := download(t, proxy, t.TempDir(), all...); err != nil {
		t.Errorf("all, in one state: %v\n%s", err, out)
	}
	slices.Reverse(all)
	if out, err := download(t, proxy, t.TempDir(), all...); err != nil {
		t.Errorf("all, in one state, in the other order: %v\n%s", err, out)
	}
}

// The fill writes each lookup anew, and the task's go still holds the proxy
// to the signed tree: it refuses a zip with changed code, and it refuses a
// lookup that is changed to match that zip.
func TestAFilledProxyThatIsChangedIsRefused(t *testing.T) {
	proxy := fill(t)
	const module = "github.com/fatih/camelcase@v1.0.0"
	zipPath := filepath.Join(proxy, "github.com", "fatih", "camelcase", "@v", "v1.0.0.zip")

	changeZip(t, zipPath)
	out, err := download(t, proxy, t.TempDir(), module)
	if err == nil || !strings.Contains(out, "checksum mismatch") {
		t.Fatalf("a changed zip: err %v, want a checksum mismatch\n%s", err, out)
	}
	_, rest, _ := strings.Cut(out, "downloaded: ")
	changed, _, _ := strings.Cut(rest, "\n")
	_, rest, _ = strings.Cut(out, "sum.golang.org: ")
	signed, _, _ := strings.Cut(rest, "\n")
	if !strings.HasPrefix(changed, "h1:") || !strings.HasPrefix(signed, "h1:") {
		t.Fatalf("go's message names no pair of sums:\n%s", out)
	}

	lookup := filepath.Join(proxy, "sumdb", "sum.golang.org", "lookup", "github.com", "fatih", "camelcase@v1.0.0")
	data, err := os.ReadFile(lookup)
	if err != nil {
		t.Fatal(err)
	}
	forged := strings.Replace(string(data), signed, changed, 1)
	if forged == string(data) {
		t.Fatalf("the lookup does not hold the sum %s", signed)
	}
	if err := os.WriteFile(lookup, []byte(forged), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err = download(t, proxy, t.TempDir(), module)
	if err == nil || !strings.Contains(out, "cannot authenticate record") {
		t.Fatalf("a lookup changed to match the zip: err %v, want a record that go cannot authenticate\n%s", err, out)
	}
}

// changeZip writes the zip anew, whole, with one more line in its first file
// of Go.
func changeZip(t *testing.T, path string) {
	t.Helper()
	src, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	var buf bytes.Buffer
	dst := zip.NewWriter(&buf)
	done := false
	for _, f := range src.File {
		r, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil {
			t.Fatal(err)
		}
		if !done && strings.HasSuffix(f.Name, ".go") {
			data = append(data, "\n// changed\n"...)
			done = true
		}
		w, err := dst.Create(f.Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if !done {
		t.Fatalf("%s holds no file of Go", path)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}
