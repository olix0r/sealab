package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func tarball(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for name, data := range files {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		w.Write(data)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func gzipped(data []byte) []byte {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	w.Write(data)
	w.Close()
	return buf.Bytes()
}

// goProgram is a Go binary, this test's own, with a mark at its end.
func goProgram(t *testing.T, mark string) []byte {
	t.Helper()
	path, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return append(data, mark...)
}

// ociImage is an oci-archive of an image whose one layer holds the program, and
// the digest of its manifest.
func ociImage(t *testing.T, name string, program []byte) ([]byte, string) {
	t.Helper()
	blobs := map[string][]byte{"index.json": []byte("{}")}
	add := func(data []byte) string {
		sum := fmt.Sprintf("%x", sha256.Sum256(data))
		blobs["blobs/sha256/"+sum] = data
		return sum
	}
	layer := add(gzipped(tarball(t, map[string][]byte{name: program})))
	manifest := add([]byte(`{"layers":[{"digest":"sha256:` + layer + `"}]}`))
	return tarball(t, blobs), manifest
}

// releaseOf is a directory with a release: its archives, with an image in the
// main one, images.txt and the images that it names.
func releaseOf(t *testing.T, mark map[string]string) string {
	t.Helper()
	program := func(name string) []byte { return goProgram(t, "\n"+name+" "+mark[name]+"\n") }
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "images"), 0o755); err != nil {
		t.Fatal(err)
	}
	var list strings.Builder
	var telemetry []byte
	for _, name := range []string{"sealab-svc-anthropic", "sealab-svc-openai", "sealab-svc-antigravity", "sealab-svc-items", "sealab-svc-telemetry"} {
		data, digest := ociImage(t, name, program(name))
		if name == "sealab-svc-telemetry" {
			telemetry = data
		}
		if err := os.WriteFile(filepath.Join(dir, "images", name+".oci.tar"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&list, "%s  %s\n", digest, name)
	}
	files := map[string][]byte{
		"sealab-v1-linux-amd64.tar.gz": gzipped(tarball(t, map[string][]byte{
			"bin/sealab":                        program("sealab"),
			"bin/sealab-tether":                 []byte("\x7fELF of Rust"),
			"share/sealab/v1/telemetry.oci.tar": telemetry,
		})),
		"sealab-svc-git-v1-linux-amd64.tar.gz": gzipped(tarball(t, map[string][]byte{"sealab-svc-git": program("sealab-svc-git")})),
		"images.txt":                           []byte(list.String()),
		"sealab-v1.cdx.json": []byte(`{"dependencies":[
			{"ref":"sealab-tether","dependsOn":["pkg:cargo/libc@0.2.0"]},
			{"ref":"sealab-svc-telemetry","dependsOn":["pkg:golang/github.com/mattn/go-sqlite3@v1.0.0"]}]}`),
	}
	var sums strings.Builder
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), name)
	}
	if err := os.WriteFile(filepath.Join(dir, "SHA256SUMS"), []byte(sums.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// world is a checker with stand-ins: govulncheck, which finds a vulnerability
// that is called in a binary that ends with "called", OSV and SQLite's site.
type world struct {
	checker
	// asked gets the names of the programs that govulncheck read.
	asked string
}

func newWorld(t *testing.T, advisories map[string]string, newest string) *world {
	t.Helper()
	w := &world{asked: filepath.Join(t.TempDir(), "asked")}
	script := filepath.Join(t.TempDir(), "govulncheck")
	text := "#!/bin/sh\n[ \"$1\" = -mode=binary ] || exit 2\necho \"${2##*/}\" >>'" + w.asked + "'\n" +
		"case $(tail -n 1 \"$2\") in *called) echo \"Vulnerability in ${2##*/}\"; exit 3;; *broken) exit 1;; esac\n"
	if err := os.WriteFile(script, []byte(text), 0o755); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/querybatch":
			body, _ := io.ReadAll(r.Body)
			// The queries are those of the lock files, in their order.
			var results []string
			for _, q := range strings.Split(string(body), `"package"`)[1:] {
				result := "{}"
				for id, spec := range advisories {
					crate, _, _ := strings.Cut(spec, " ")
					if strings.Contains(q, `"name":"`+crate+`"`) {
						result = `{"vulns":[{"id":"` + id + `"}]}`
					}
				}
				results = append(results, result)
			}
			fmt.Fprintf(rw, `{"results":[%s]}`, strings.Join(results, ","))
		case strings.HasPrefix(r.URL.Path, "/v1/vulns/"):
			_, kind, _ := strings.Cut(advisories[strings.TrimPrefix(r.URL.Path, "/v1/vulns/")], " ")
			if kind != "" {
				kind = `,"affected":[{"database_specific":{"informational":"` + kind + `"}}]`
			}
			fmt.Fprintf(rw, `{"summary":"a fault"%s}`, kind)
		case r.URL.Path == "/download.html" && newest != "":
			fmt.Fprintf(rw, "PRODUCT,%s,2026/sqlite-amalgamation-1.zip,1,aa\n", newest)
		default:
			rw.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	lock := filepath.Join(t.TempDir(), "Cargo.lock")
	if err := os.WriteFile(lock, []byte("version = 4\n\n[[package]]\nname = \"sealab-tether\"\nversion = \"0.1.0\"\n\n"+
		"[[package]]\nname = \"libc\"\nversion = \"0.2.0\"\nsource = \"registry+x\"\n\n"+
		"[[package]]\nname = \"windows\"\nversion = \"1.0.0\"\nsource = \"registry+x\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w.checker = checker{govulncheck: script, osv: server.URL, download: server.URL + "/download.html",
		locks: []string{lock}, sqlite: sqlite{module: "v1.0.0", version: "3.50.0"}}
	return w
}

func TestCheckReadsEachGoBinary(t *testing.T) {
	w := newWorld(t, nil, "3.50.0")
	var out strings.Builder
	if err := w.check(releaseOf(t, nil), &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	asked, _ := os.ReadFile(w.asked)
	got := strings.Fields(string(asked))
	slices.Sort(got)
	want := slices.Clone(goPrograms)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("govulncheck read %q, want %q", got, want)
	}
	if !strings.Contains(out.String(), "SQLite 3.50.0 is the newest release") {
		t.Errorf("got:\n%s", out.String())
	}
}

func TestCheckFailsForWhatABinaryCalls(t *testing.T) {
	for name, c := range map[string]struct {
		mark       map[string]string
		advisories map[string]string
		newest     string
		fails      string
		says       []string
	}{
		"a call in Go": {mark: map[string]string{"sealab-svc-items": "called"}, newest: "3.50.0",
			fails: "sealab-svc-items", says: []string{"Vulnerability in sealab-svc-items"}},
		"govulncheck that fails": {mark: map[string]string{"sealab": "broken"}, newest: "3.50.0", fails: "govulncheck"},
		"an advisory of a crate of a binary": {advisories: map[string]string{"RUSTSEC-1": "libc"}, newest: "3.50.0",
			fails: "RUSTSEC-1", says: []string{"RUSTSEC-1: libc 0.2.0, in sealab-tether: a fault"}},
		"a crate that no binary holds": {advisories: map[string]string{"RUSTSEC-2": "windows"}, newest: "3.50.0",
			says: []string{"RUSTSEC-2: windows 1.0.0, in no binary: a fault"}},
		"a crate with no maintainer": {advisories: map[string]string{"RUSTSEC-3": "libc unmaintained"}, newest: "3.50.0",
			says: []string{"RUSTSEC-3: libc 0.2.0, in sealab-tether, unmaintained: a fault"}},
		"a newer SQLite":      {newest: "3.51.0", says: []string{"SQLite 3.50.0: the newest release is 3.51.0"}},
		"no answer of SQLite": {says: []string{"cannot compare SQLite 3.50.0 with its newest release"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, c.advisories, c.newest)
			var out strings.Builder
			err := w.check(releaseOf(t, c.mark), &out)
			if c.fails == "" && err != nil || c.fails != "" && (err == nil || !strings.Contains(err.Error(), c.fails)) {
				t.Errorf("got %v, want %q\n%s", err, c.fails, out.String())
			}
			for _, says := range c.says {
				if !strings.Contains(out.String(), says) {
					t.Errorf("got no %q in:\n%s", says, out.String())
				}
			}
		})
	}
}

// dropSum takes from SHA256SUMS each line that holds word.
func dropSum(dir, word string) error {
	sums, err := os.ReadFile(dir + "/SHA256SUMS")
	if err != nil {
		return err
	}
	var kept []string
	for _, line := range strings.SplitAfter(string(sums), "\n") {
		if !strings.Contains(line, word) {
			kept = append(kept, line)
		}
	}
	return os.WriteFile(dir+"/SHA256SUMS", []byte(strings.Join(kept, "")), 0o644)
}

// addSum writes a file of the release, and its line of SHA256SUMS.
func addSum(dir, name string, data []byte) error {
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
		return err
	}
	f, err := os.OpenFile(dir+"/SHA256SUMS", os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%x  %s\n", sha256.Sum256(data), name)
	return err
}

// A release that lacks a binary, or whose file is not that of the sums, is not
// the release that was checked.
func TestCheckRefusesAnotherRelease(t *testing.T) {
	for name, c := range map[string]struct {
		change func(dir string) error
		want   string
	}{
		"a changed file": {func(dir string) error { return os.WriteFile(dir+"/sealab-v1.cdx.json", nil, 0o644) }, "sealab-v1.cdx.json is not the file of SHA256SUMS"},
		"another image": {func(dir string) error {
			data, _ := ociImage(t, "sealab-svc-items", []byte("other"))
			return os.WriteFile(dir+"/images/sealab-svc-items.oci.tar", data, 0o644)
		}, "sealab-svc-items: no blob"},
		"a changed layer": {func(dir string) error {
			path := dir + "/images/sealab-svc-items.oci.tar"
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			// The first byte of the gzip of the layer's program.
			data[bytes.Index(data, []byte{0x1f, 0x8b})+20] ^= 1
			return os.WriteFile(path, data, 0o644)
		}, "sealab-svc-items: no blob"},
		"no list of parts": {func(dir string) error {
			return dropSum(dir, "cdx.json")
		}, "no file *.cdx.json"},
		"a missing binary": {func(dir string) error {
			list, err := os.ReadFile(dir + "/images.txt")
			if err != nil {
				return err
			}
			var kept []string
			for _, line := range strings.SplitAfter(string(list), "\n") {
				if !strings.Contains(line, "items") {
					kept = append(kept, line)
				}
			}
			if err := dropSum(dir, "images.txt"); err != nil {
				return err
			}
			return addSum(dir, "images.txt", []byte(strings.Join(kept, "")))
		}, "no Go binary sealab-svc-items"},
	} {
		dir := releaseOf(t, nil)
		if err := c.change(dir); err != nil {
			t.Fatal(err)
		}
		err := newWorld(t, nil, "3.50.0").check(dir, io.Discard)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", name, err, c.want)
		}
	}
}

// The version of SQLite is that of the module of the telemetry service, and the
// check says when the checkout has another module than the release.
func TestCheckKnowsWhichSQLiteTheReleaseHolds(t *testing.T) {
	w := newWorld(t, nil, "3.50.0")
	w.sqlite.module = "v2.0.0"
	var out strings.Builder
	if err := w.check(releaseOf(t, nil), &out); err != nil {
		t.Fatal(err)
	}
	if want := "cannot say which SQLite the release holds"; !strings.Contains(out.String(), want) {
		t.Errorf("got no %q in:\n%s", want, out.String())
	}
}
