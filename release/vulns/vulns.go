// Command vulns is release/check: it looks for the vulnerabilities of the files
// of a release (docs/reference/releasing.md). It reads each binary out of the
// archives and the images, so what it judges is what a person gets.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// sqliteModule holds the C of SQLite, which the telemetry service links, and
// govulncheck does not see.
const sqliteModule = "github.com/mattn/go-sqlite3"

// sqlite is the version of that module in this checkout, and that of the SQLite
// in it.
type sqlite struct{ module, version string }

type checker struct {
	// govulncheck is the program, osv the server of api.osv.dev, which serves
	// the advisories of RustSec, and download the page of SQLite's releases.
	govulncheck, osv, download string
	// locks are the files Cargo.lock.
	locks  []string
	sqlite sqlite
}

var goPrograms = []string{"sealab", "sealab-svc-anthropic", "sealab-svc-openai", "sealab-svc-antigravity",
	"sealab-svc-items", "sealab-svc-telemetry", "sealab-svc-git"}

var client = &http.Client{Timeout: time.Minute}

// get is the body of the answer to a GET, or to a POST of body.
func get(url string, body []byte) ([]byte, error) {
	var resp *http.Response
	var err error
	if body == nil {
		resp, err = client.Get(url)
	} else {
		resp, err = client.Post(url, "application/json", bytes.NewReader(body))
	}
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

// binaries adds to found each program of ELF in data, which is a file of a
// release or a part of one, by its name and its sum. An archive can hold
// another, as an image holds its layer.
func binaries(name string, data []byte, found map[string]map[[32]byte][]byte) error {
	if bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
		z, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if data, err = io.ReadAll(z); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	switch {
	case bytes.HasPrefix(data, []byte("\x7fELF")):
		if found[name] == nil {
			found[name] = map[[32]byte][]byte{}
		}
		found[name][sha256.Sum256(data)] = data
	// The mark of a header of tar.
	case len(data) > 262 && string(data[257:262]) == "ustar":
		for r := tar.NewReader(bytes.NewReader(data)); ; {
			h, err := r.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if h.Typeflag != tar.TypeReg {
				continue
			}
			inner, err := io.ReadAll(r)
			if err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			if err := binaries(path.Base(h.Name), inner, found); err != nil {
				return err
			}
		}
	}
	return nil
}

// files reads the files that SHA256SUMS of dir names, and refuses one with
// another sum.
func files(dir string) (map[string][]byte, error) {
	sums, err := os.ReadFile(filepath.Join(dir, "SHA256SUMS"))
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for _, line := range strings.Split(strings.TrimSpace(string(sums)), "\n") {
		sum, name, ok := strings.Cut(line, "  ")
		if !ok || name != filepath.Base(name) {
			return nil, fmt.Errorf("SHA256SUMS has the line %q", line)
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		if fmt.Sprintf("%x", sha256.Sum256(data)) != sum {
			return nil, fmt.Errorf("%s is not the file of SHA256SUMS", name)
		}
		out[name] = data
	}
	return out, nil
}

// layers are those of the image in an oci-archive whose manifest has the sum
// digest. It takes each blob by its sum, so they are what a registry gives for
// that digest.
func layers(archive []byte, digest string) ([][]byte, error) {
	blobs := map[string][]byte{}
	for r := tar.NewReader(bytes.NewReader(archive)); ; {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if blobs[h.Name], err = io.ReadAll(r); err != nil {
			return nil, err
		}
	}
	blob := func(sum string) ([]byte, error) {
		data, ok := blobs["blobs/sha256/"+sum]
		if !ok || fmt.Sprintf("%x", sha256.Sum256(data)) != sum {
			return nil, fmt.Errorf("no blob with the sum %s", sum)
		}
		return data, nil
	}
	data, err := blob(digest)
	if err != nil {
		return nil, err
	}
	var manifest struct{ Layers []struct{ Digest string } }
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, err
	}
	var out [][]byte
	for _, l := range manifest.Layers {
		data, err := blob(strings.TrimPrefix(l.Digest, "sha256:"))
		if err != nil {
			return nil, err
		}
		out = append(out, data)
	}
	return out, nil
}

// images adds to release the layers of each image that its images.txt names.
// The images are below images/ of dir.
func images(dir string, release map[string][]byte) error {
	for _, line := range strings.Split(strings.TrimSpace(string(release["images.txt"])), "\n") {
		digest, name, ok := strings.Cut(line, "  ")
		if !ok || name != filepath.Base(name) {
			return fmt.Errorf("images.txt has the line %q", line)
		}
		data, err := os.ReadFile(filepath.Join(dir, "images", name+".oci.tar"))
		if err != nil {
			return err
		}
		found, err := layers(data, digest)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		for i, layer := range found {
			release[fmt.Sprintf("images/%s/%d", name, i)] = layer
		}
	}
	return nil
}

// checkGo runs govulncheck on each Go binary, and gives those that call a
// vulnerability.
func (c checker) checkGo(release map[string][]byte, w io.Writer) ([]string, error) {
	found := map[string]map[[32]byte][]byte{}
	for name, data := range release {
		if err := binaries(name, data, found); err != nil {
			return nil, err
		}
	}
	dir, err := os.MkdirTemp("", "release-check")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	var called []string
	for _, name := range goPrograms {
		var read int
		for sum, data := range found[name] {
			// A program of Rust has no information of Go.
			if _, err := buildinfo.Read(bytes.NewReader(data)); err != nil {
				continue
			}
			read++
			file := filepath.Join(dir, name)
			if err := os.WriteFile(file, data, 0o700); err != nil {
				return nil, err
			}
			fmt.Fprintf(w, "govulncheck %s (sha256 %x)\n", name, sum[:6])
			cmd := exec.Command(c.govulncheck, "-mode=binary", file)
			cmd.Stdout, cmd.Stderr = w, w
			err := cmd.Run()
			// govulncheck ends with 3 for a vulnerability that is called.
			var exit *exec.ExitError
			if errors.As(err, &exit) && exit.ExitCode() == 3 {
				called = append(called, name)
			} else if err != nil {
				return nil, fmt.Errorf("govulncheck %s: %w", name, err)
			}
		}
		if read == 0 {
			return nil, fmt.Errorf("the release has no Go binary %s", name)
		}
	}
	return called, nil
}

type crate struct{ name, version string }

// crates are those of a registry in the lock files.
func (c checker) crates() ([]crate, error) {
	var out []crate
	for _, lock := range c.locks {
		text, err := os.ReadFile(lock)
		if err != nil {
			return nil, err
		}
		for _, block := range strings.Split(string(text), "[[package]]")[1:] {
			values := map[string]string{}
			for _, line := range strings.Split(block, "\n") {
				if k, v, ok := strings.Cut(line, " = "); ok {
					values[k] = strings.Trim(v, `"`)
				}
			}
			if values["source"] != "" {
				out = append(out, crate{values["name"], values["version"]})
			}
		}
	}
	return out, nil
}

// holders reads the list of parts of the release, a file of CycloneDX, and
// gives for the package URL of each module and crate the binaries that hold it.
func holders(release map[string][]byte) (map[string][]string, error) {
	for name, data := range release {
		if !strings.HasSuffix(name, ".cdx.json") {
			continue
		}
		var bom struct {
			Dependencies []struct {
				Ref       string
				DependsOn []string
			}
		}
		if err := json.Unmarshal(data, &bom); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out := map[string][]string{}
		for _, d := range bom.Dependencies {
			for _, purl := range d.DependsOn {
				out[purl] = append(out[purl], d.Ref)
			}
		}
		return out, nil
	}
	return nil, errors.New("the release has no file *.cdx.json")
}

// checkRust prints each advisory of a crate of the lock files, and gives those
// of a vulnerability in a crate that holds says a binary holds. An advisory
// that only informs, such as one of a crate with no maintainer, is printed.
func (c checker) checkRust(holds map[string][]string, w io.Writer) ([]string, error) {
	crates, err := c.crates()
	if err != nil {
		return nil, err
	}
	type query struct {
		Package map[string]string `json:"package"`
		Version string            `json:"version"`
	}
	var queries []query
	for _, cr := range crates {
		queries = append(queries, query{map[string]string{"ecosystem": "crates.io", "name": cr.name}, cr.version})
	}
	body, err := json.Marshal(map[string]any{"queries": queries})
	if err != nil {
		return nil, err
	}
	data, err := get(c.osv+"/v1/querybatch", body)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Results []struct {
			Vulns []struct{ ID string }
			Next  string `json:"next_page_token"`
		}
	}
	if err := json.Unmarshal(data, &answer); err != nil || len(answer.Results) != len(crates) {
		return nil, fmt.Errorf("%s gave %d answers for %d crates: %v", c.osv, len(answer.Results), len(crates), err)
	}
	var bad []string
	for i, result := range answer.Results {
		cr := crates[i]
		if result.Next != "" {
			return nil, fmt.Errorf("%s has more advisories of %s than one answer holds", c.osv, cr.name)
		}
		for _, v := range result.Vulns {
			data, err := get(c.osv+"/v1/vulns/"+v.ID, nil)
			if err != nil {
				return nil, err
			}
			var advisory struct {
				Summary  string
				Affected []struct {
					Specific struct{ Informational string } `json:"database_specific"`
				}
			}
			if err := json.Unmarshal(data, &advisory); err != nil {
				return nil, err
			}
			var informs string
			for _, a := range advisory.Affected {
				informs = a.Specific.Informational
			}
			in := holds["pkg:cargo/"+cr.name+"@"+cr.version]
			where := "in no binary"
			if in != nil {
				where = "in " + strings.Join(in, " and ")
			}
			if informs != "" {
				where += ", " + informs
			} else if in != nil {
				bad = append(bad, v.ID)
			}
			fmt.Fprintf(w, "%s: %s %s, %s: %s\n", v.ID, cr.name, cr.version, where, advisory.Summary)
		}
	}
	return bad, nil
}

var newestSQLite = regexp.MustCompile(`(?m)^PRODUCT,([0-9.]+),[^,]*sqlite-amalgamation-`)

// checkSQLite says whether the SQLite of the release is the newest one. A
// newer release says of no vulnerability, so this ends the check with no error.
func (c checker) checkSQLite(holds map[string][]string, w io.Writer) {
	held := "pkg:golang/" + sqliteModule + "@" + c.sqlite.module
	if c.sqlite.version == "" || holds[held] == nil {
		fmt.Fprintf(w, "cannot say which SQLite the release holds: run this in the checkout of the release\n")
		return
	}
	data, err := get(c.download, nil)
	var newest []byte
	if m := newestSQLite.FindSubmatch(data); m != nil {
		newest = m[1]
	}
	switch {
	case err != nil || newest == nil:
		fmt.Fprintf(w, "cannot compare SQLite %s with its newest release: read %s (%v)\n", c.sqlite.version, c.download, err)
	case string(newest) == c.sqlite.version:
		fmt.Fprintf(w, "SQLite %s is the newest release\n", c.sqlite.version)
	default:
		fmt.Fprintf(w, "SQLite %s: the newest release is %s: read https://sqlite.org/changes.html\n", c.sqlite.version, newest)
	}
}

// check looks at the release in dir, writes what it finds to w, and fails for a
// vulnerability that a binary calls.
func (c checker) check(dir string, w io.Writer) error {
	release, err := files(dir)
	if err != nil {
		return err
	}
	if err := images(dir, release); err != nil {
		return err
	}
	holds, err := holders(release)
	if err != nil {
		return err
	}
	called, err := c.checkGo(release, w)
	if err != nil {
		return err
	}
	// Of a crate, nothing says what a binary calls: each vulnerability of one
	// that a binary holds counts.
	crates, err := c.checkRust(holds, w)
	if err != nil {
		return err
	}
	c.checkSQLite(holds, w)
	if bad := slices.Concat(called, crates); len(bad) != 0 {
		return fmt.Errorf("vulnerabilities: %s", strings.Join(bad, ", "))
	}
	return nil
}

// checkoutSQLite reads the module of SQLite that go.mod names. It is empty when
// Go's module cache lacks the module.
func checkoutSQLite() sqlite {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Version}}\n{{.Dir}}", sqliteModule).Output()
	version, dir, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	if err != nil || dir == "" {
		return sqlite{}
	}
	header, _ := os.ReadFile(filepath.Join(dir, "sqlite3-binding.h"))
	m := regexp.MustCompile(`(?m)^#define SQLITE_VERSION\s+"([0-9.]+)"`).FindSubmatch(header)
	if m == nil {
		return sqlite{}
	}
	return sqlite{module: version, version: string(m[1])}
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: release/check OUT")
		os.Exit(2)
	}
	c := checker{govulncheck: "govulncheck", osv: "https://api.osv.dev", download: "https://sqlite.org/download.html",
		locks: []string{"bridge/Cargo.lock", "tether/Cargo.lock"}, sqlite: checkoutSQLite()}
	if err := c.check(os.Args[1], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "release/check:", err)
		os.Exit(1)
	}
}
