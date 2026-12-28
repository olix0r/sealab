package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// madeUp is a release of made-up programs, whose files are below dir.
func madeUp(t *testing.T, dir string) input {
	t.Helper()
	write(t, filepath.Join(dir, "mod/LICENSE"), "license of the module\n")
	write(t, filepath.Join(dir, "mod/PATENTS"), "patents of the module\n")
	write(t, filepath.Join(dir, "crate/LICENSE-MIT"), "license of the crate\n")
	in := input{Version: "v0.1.0", Revision: "0123abcd", Time: time.Unix(1_800_000_000, 0), Files: map[string]string{}}
	for _, name := range programs {
		b := binary{Name: name, Path: write(t, filepath.Join(dir, "bin", name), "program "+name+"\n")}
		if name == "sealab-tether" || name == "sealab-bridge" {
			b.Deps = []dep{{Kind: "crate", Name: "ring", Version: "0.17.0", Sum: "sha256:aa", Dir: filepath.Join(dir, "crate")}}
		} else {
			b.Deps = []dep{{Kind: "go", Name: "std", Version: "go1.27.4", Sum: "-"},
				{Kind: "go", Name: "example.com/mod", Version: "v1.0.0", Sum: "h1:bb", Dir: filepath.Join(dir, "mod")}}
		}
		in.Binaries = append(in.Binaries, b)
	}
	for _, name := range []string{"sealab.py", "sealab-agy-login", "install.sh", "UNLICENSE", "NOTICE", "LICENSE-APACHE"} {
		in.Files[name] = write(t, filepath.Join(dir, "files", name), "file "+name+"\n")
	}
	in.Toolchains = []toolchain{{Name: "Go", Files: []string{write(t, filepath.Join(dir, "go/LICENSE"), "license of Go\n")}},
		{Name: "musl", Files: []string{write(t, filepath.Join(dir, "musl"), "license of musl\n")}},
		{Name: "Rust", Files: []string{write(t, filepath.Join(dir, "rust"), "license of Rust\n")}},
		{Name: "glibc", Files: []string{write(t, filepath.Join(dir, "glibc"), "license of glibc\n")}}}
	return in
}

type entry struct {
	mode       int64
	text, link string
}

// entries are those of a tar, which gzip may hold.
func entries(t *testing.T, data []byte) map[string]entry {
	t.Helper()
	var r io.Reader = bytes.NewReader(data)
	if z, err := gzip.NewReader(bytes.NewReader(data)); err == nil {
		r = z
	}
	found := map[string]entry{}
	for tr := tar.NewReader(r); ; {
		h, err := tr.Next()
		if err == io.EOF {
			return found
		}
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		found[h.Name] = entry{h.Mode, string(text), h.Linkname}
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func names[V any](m map[string]V) []string {
	var out []string
	for n := range m {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

func TestTheFilesOfARelease(t *testing.T) {
	out := t.TempDir()
	if err := pack(madeUp(t, t.TempDir()), out); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range files {
		got = append(got, f.Name())
	}
	want := []string{
		"SHA256SUMS", "images", "images.txt", "install.sh",
		"sealab-svc-git-v0.1.0-linux-amd64.tar.gz",
		"sealab-v0.1.0-linux-amd64.tar.gz",
		"sealab-v0.1.0.cdx.json",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got the files %q, want %q", got, want)
	}

	var sums strings.Builder
	// The directory images is no file of the release.
	for _, name := range want[2:] {
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(read(t, filepath.Join(out, name))), name)
	}
	if got := string(read(t, filepath.Join(out, "SHA256SUMS"))); got != sums.String() {
		t.Errorf("got the sums\n%s\nwant\n%s", got, sums.String())
	}

	main := entries(t, read(t, filepath.Join(out, "sealab-v0.1.0-linux-amd64.tar.gz")))
	wantMain := []string{
		"bin/sealab", "bin/sealab-bridge", "bin/sealab-tether",
		"share/doc/sealab/THIRD-PARTY", "share/doc/sealab/UNLICENSE",
		"share/doc/sealab/tether/LICENSE-APACHE", "share/doc/sealab/tether/NOTICE",
		"share/sealab/v0.1.0/sealab.oci.tar", "share/sealab/v0.1.0/telemetry.oci.tar",
	}
	if got := names(main); !slices.Equal(got, wantMain) {
		t.Fatalf("got the main archive %q, want %q", got, wantMain)
	}
	if m := main["bin/sealab-tether"].mode; m != 0o755 {
		t.Errorf("got the mode %o of a program, want 755", m)
	}
	third := main["share/doc/sealab/THIRD-PARTY"].text
	for _, text := range []string{"license of the module", "patents of the module", "license of the crate", "license of Go",
		"license of musl", "license of Rust", "license of glibc"} {
		if n := strings.Count(third, text); n != 1 {
			t.Errorf("THIRD-PARTY holds %q %d times, want once", text, n)
		}
	}

	git := entries(t, read(t, filepath.Join(out, "sealab-svc-git-v0.1.0-linux-amd64.tar.gz")))
	if got, want := names(git), []string{"THIRD-PARTY", "UNLICENSE", "sealab-svc-git"}; !slices.Equal(got, want) {
		t.Fatalf("got the archive of the git service %q, want %q", got, want)
	}
	if strings.Contains(git["THIRD-PARTY"].text, "license of the crate") {
		t.Error("the licenses of the git service hold that of a crate, which it does not hold")
	}

	if got := string(read(t, filepath.Join(out, "install.sh"))); got != "file install.sh\n" {
		t.Errorf("got install.sh %q", got)
	}
}

// images.txt names each image of images/ by the digest of its manifest, and
// the main archive holds the bytes of two of them.
func TestTheListOfImages(t *testing.T) {
	out := t.TempDir()
	if err := pack(madeUp(t, t.TempDir()), out); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(filepath.Join(out, "images"))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	var list strings.Builder
	for _, f := range files {
		got = append(got, f.Name())
		index := entries(t, read(t, filepath.Join(out, "images", f.Name())))["index.json"].text
		var parsed struct{ Manifests []struct{ Digest string } }
		if err := json.Unmarshal([]byte(index), &parsed); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&list, "%s  %s\n", strings.TrimPrefix(parsed.Manifests[0].Digest, "sha256:"), strings.TrimSuffix(f.Name(), ".oci.tar"))
	}
	want := []string{"sealab-bridge.oci.tar", "sealab-svc-anthropic.oci.tar", "sealab-svc-antigravity.oci.tar",
		"sealab-svc-items.oci.tar", "sealab-svc-openai.oci.tar", "sealab-svc-telemetry.oci.tar", "sealab.oci.tar"}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("got the images %q, want %q", got, want)
	}
	// The lines are in the order of the names, which is not that of the files.
	lines := strings.SplitAfter(list.String(), "\n")
	lines = lines[:len(lines)-1]
	slices.SortFunc(lines, func(a, b string) int { return strings.Compare(strings.Fields(a)[1], strings.Fields(b)[1]) })
	if got, want := string(read(t, filepath.Join(out, "images.txt"))), strings.Join(lines, ""); got != want {
		t.Errorf("got images.txt\n%s\nwant\n%s", got, want)
	}
	main := entries(t, read(t, filepath.Join(out, "sealab-v0.1.0-linux-amd64.tar.gz")))
	for archived, name := range map[string]string{"sealab.oci.tar": "sealab.oci.tar", "telemetry.oci.tar": "sealab-svc-telemetry.oci.tar"} {
		if main["share/sealab/v0.1.0/"+archived].text != string(read(t, filepath.Join(out, "images", name))) {
			t.Errorf("the main archive has other bytes of %s", name)
		}
	}
}

// bom is what a test reads of the list of parts.
type bom struct {
	BomFormat, SpecVersion, SerialNumber string
	Version                              int
	Metadata                             struct{ Timestamp string }
	Components                           []struct {
		Type, Name, Version, Purl string
		Ref                       string `json:"bom-ref"`
		Hashes                    []struct{ Alg, Content string }
		Properties                []struct{ Name, Value string }
	}
	Dependencies []struct {
		Ref       string
		DependsOn []string
	}
}

func parts(t *testing.T, in input) bom {
	t.Helper()
	out := t.TempDir()
	if err := pack(in, out); err != nil {
		t.Fatal(err)
	}
	var b bom
	if err := json.Unmarshal(read(t, filepath.Join(out, "sealab-"+in.Version+".cdx.json")), &b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestTheListOfParts(t *testing.T) {
	in := madeUp(t, t.TempDir())
	b := parts(t, in)
	serial := regexp.MustCompile(`^urn:uuid:[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	if b.BomFormat != "CycloneDX" || b.SpecVersion != "1.6" || b.Version != 1 || !serial.MatchString(b.SerialNumber) {
		t.Errorf("got the format %q %q, the version %d and the serial number %q", b.BomFormat, b.SpecVersion, b.Version, b.SerialNumber)
	}
	if want := in.Time.UTC().Format(time.RFC3339); b.Metadata.Timestamp != want {
		t.Errorf("got the time %q, want that of the commit, %q", b.Metadata.Timestamp, want)
	}

	var apps, libraries []string
	for _, c := range b.Components {
		switch c.Type {
		case "application":
			apps = append(apps, c.Ref)
			if c.Name != c.Ref || c.Version != "v0.1.0" {
				t.Errorf("got the program %+v", c)
			}
		case "library":
			if c.Ref != c.Purl {
				t.Errorf("got the reference %q of %q", c.Ref, c.Purl)
			}
			line := c.Name + " " + c.Version + " " + c.Purl
			for _, h := range c.Hashes {
				line += " " + h.Alg + "=" + h.Content
			}
			for _, p := range c.Properties {
				line += " " + p.Name + "=" + p.Value
			}
			libraries = append(libraries, line)
		default:
			t.Errorf("got the type %q of %q", c.Type, c.Name)
		}
	}
	want := slices.Clone(programs)
	slices.Sort(want)
	if !slices.Equal(apps, want) {
		t.Errorf("got the programs %q, want %q", apps, want)
	}
	wantLibraries := []string{
		"ring 0.17.0 pkg:cargo/ring@0.17.0 SHA-256=aa",
		"example.com/mod v1.0.0 pkg:golang/example.com/mod@v1.0.0 sealab:go:sum=h1:bb",
		"stdlib 1.27.4 pkg:golang/stdlib@1.27.4",
	}
	if !slices.Equal(libraries, wantLibraries) {
		t.Errorf("got the libraries\n%q\nwant\n%q", libraries, wantLibraries)
	}

	holds := map[string][]string{}
	for _, d := range b.Dependencies {
		holds[d.Ref] = d.DependsOn
	}
	for _, name := range programs {
		want := []string{"pkg:golang/example.com/mod@v1.0.0", "pkg:golang/stdlib@1.27.4"}
		if name == "sealab-tether" || name == "sealab-bridge" {
			want = []string{"pkg:cargo/ring@0.17.0"}
		}
		if !slices.Equal(holds[name], want) {
			t.Errorf("%s holds %q, want %q", name, holds[name], want)
		}
	}

	// The serial number names this list and no other.
	in.Binaries[0].Deps[0].Version += "1"
	if other := parts(t, in); other.SerialNumber == b.SerialNumber {
		t.Errorf("two lists have the serial number %q", b.SerialNumber)
	}
}

// image is what an archive of an image says.
func image(t *testing.T, data []byte) (name string, config map[string]any, files map[string]entry) {
	t.Helper()
	blobs := entries(t, data)
	blob := func(digest any) []byte {
		hex := strings.TrimPrefix(digest.(string), "sha256:")
		text := blobs["blobs/sha256/"+hex].text
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(text))); got != hex {
			t.Fatalf("the blob %s has the sum %s", hex, got)
		}
		return []byte(text)
	}
	parse := func(data []byte) (m map[string]any) {
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if got := blobs["oci-layout"].text; got != `{"imageLayoutVersion":"1.0.0"}` {
		t.Fatalf("got oci-layout %q", got)
	}
	index := parse([]byte(blobs["index.json"].text))["manifests"].([]any)
	if len(index) != 1 {
		t.Fatalf("got %d manifests", len(index))
	}
	m := index[0].(map[string]any)
	name, _ = m["annotations"].(map[string]any)["org.opencontainers.image.ref.name"].(string)
	manifest := parse(blob(m["digest"]))
	config = parse(blob(manifest["config"].(map[string]any)["digest"]))
	layers := manifest["layers"].([]any)
	if len(layers) != 1 {
		t.Fatalf("got %d layers", len(layers))
	}
	layer := blob(layers[0].(map[string]any)["digest"])
	z, err := gzip.NewReader(bytes.NewReader(layer))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := config["rootfs"].(map[string]any)["diff_ids"].([]any)[0], fmt.Sprintf("sha256:%x", sha256.Sum256(plain)); got != want {
		t.Errorf("got the diff id %s, want %s", got, want)
	}
	return name, config, entries(t, plain)
}

func TestTheImages(t *testing.T) {
	out := t.TempDir()
	if err := pack(madeUp(t, t.TempDir()), out); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		user any
	}{
		{"sealab-svc-telemetry", nil},
		{"sealab-svc-anthropic", nil},
		{"sealab-svc-openai", nil},
		{"sealab-svc-antigravity", nil},
		{"sealab-svc-items", nil},
		{"sealab-bridge", "1000:1000"},
		{"sealab", nil},
	} {
		name, config, files := image(t, read(t, filepath.Join(out, "images", c.name+".oci.tar")))
		if want := "localhost/" + c.name + ":v0.1.0"; name != want {
			t.Errorf("got the name %q, want %q", name, want)
		}
		run := config["config"].(map[string]any)
		if got := fmt.Sprint(run["Entrypoint"]); got != "[/"+c.name+"]" || run["User"] != c.user {
			t.Errorf("%s: got the entry point %s and the user %v", c.name, got, run["User"])
		}
		labels := map[string]any{"org.opencontainers.image.source": "https://github.com/olix0r/sealab",
			"org.opencontainers.image.version": "v0.1.0", "org.opencontainers.image.revision": "0123abcd"}
		if !reflect.DeepEqual(run["Labels"], labels) {
			t.Errorf("%s: got the labels %v, want %v", c.name, run["Labels"], labels)
		}
		if e := files[c.name]; e.text != "program "+c.name+"\n" || e.mode != 0o755 {
			t.Errorf("%s: got the program %+v", c.name, e)
		}
		// The bridge is of crates and musl, the telemetry service of Go and
		// musl, and the others of Go alone.
		party, bridge := files["THIRD-PARTY"].text, c.name == "sealab-bridge"
		for text, want := range map[string]bool{
			"license of the crate": bridge, "license of Rust": bridge, "license of the module": !bridge, "license of Go": !bridge,
			"license of musl":  bridge || c.name == "sealab-svc-telemetry",
			"license of glibc": false,
		} {
			if strings.Contains(party, text) != want {
				t.Errorf("%s: THIRD-PARTY has %q: %v, want %v", c.name, text, !want, want)
			}
		}
		if c.name != "sealab" && len(files) != 2 {
			t.Errorf("%s: got the files %q, want the program and THIRD-PARTY", c.name, names(files))
		}
		if c.name != "sealab" {
			continue
		}
		want := []string{"THIRD-PARTY", "agy", "claude", "codex", "git-remote-sealab", "python/", "python/sealab.py",
			"sealab", "sealab-agy-login", "sealab-claude-inbox", "sealab-proxy"}
		if got := names(files); !slices.Equal(got, want) {
			t.Fatalf("got the files of the image sealab %q, want %q", got, want)
		}
		if files["claude"].link != "sealab" || files["python/sealab.py"].mode != 0o644 || files["sealab-agy-login"].mode != 0o755 {
			t.Errorf("got %+v, %+v and %+v", files["claude"], files["python/sealab.py"], files["sealab-agy-login"])
		}
	}
}

// The files of two runs have other directories, times and modes, and the
// release has the same bytes.
func TestTwoRunsGiveTheSameBytes(t *testing.T) {
	var sums [2]string
	for i := range sums {
		dir, out := t.TempDir(), t.TempDir()
		in := madeUp(t, dir)
		when := time.Unix(int64(1000+i*5000), 0)
		for _, b := range in.Binaries {
			if err := os.Chtimes(b.Path, when, when); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(b.Path, os.FileMode(0o700+i*0o55)); err != nil {
				t.Fatal(err)
			}
		}
		if i == 1 {
			slices.Reverse(in.Binaries)
		}
		if err := pack(in, out); err != nil {
			t.Fatal(err)
		}
		sums[i] = string(read(t, filepath.Join(out, "SHA256SUMS")))
	}
	if sums[0] != sums[1] {
		t.Errorf("got two sums:\n%s\n%s", sums[0], sums[1])
	}
}

func TestAModuleOrACrateWithNoLicenseIsNamed(t *testing.T) {
	for _, c := range []struct{ file, want string }{
		{"mod/LICENSE", "example.com/mod v1.0.0"},
		{"crate/LICENSE-MIT", "ring 0.17.0"},
	} {
		dir, out := t.TempDir(), t.TempDir()
		in := madeUp(t, dir)
		if err := os.Remove(filepath.Join(dir, c.file)); err != nil {
			t.Fatal(err)
		}
		// A file of patents is no license.
		err := pack(in, out)
		if err == nil || !strings.Contains(err.Error(), "no license text: "+c.want) {
			t.Errorf("without %s: got %v", c.file, err)
		}
		if left, _ := os.ReadDir(out); len(left) != 0 {
			t.Errorf("without %s: %d files are in OUT", c.file, len(left))
		}
	}
}

// Apache-2.0 asks for its text and names no owner, so a crate that offers it and
// ships no text is under it. MIT names its owner, whom only the crate can state.
func TestACrateWithNoTextIsUnderApacheWhenItOffersThat(t *testing.T) {
	for license, want := range map[string]bool{
		"MIT OR Apache-2.0": true, "Apache-2.0/MIT": true, "Apache-2.0": true,
		"MIT": false, "": false, "MIT AND Apache-2.0": false, "Apache-2.0 WITH LLVM-exception": false,
	} {
		b := binary{Name: "sealab-bridge", Deps: []dep{{Kind: "crate", Name: "a", Version: "1.0.0", License: license, Dir: t.TempDir()}}}
		out, err := thirdParty([]binary{b}, nil)
		if got := err == nil && strings.Contains(string(out), "here under Apache-2.0"); got != want {
			t.Errorf("%q: got %v, want %v: %v", license, got, want, err)
		}
	}
}

func TestTheModulesOfAGoBinary(t *testing.T) {
	info := &debug.BuildInfo{GoVersion: "go1.27.4", Deps: []*debug.Module{
		{Path: "github.com/Big/mod", Version: "v1.0.0", Sum: "h1:aa"},
		{Path: "example.com/old", Version: "v1.0.0", Replace: &debug.Module{Path: "example.com/new", Version: "v2.0.0", Sum: "h1:bb"}},
	}}
	want := []dep{
		{Kind: "go", Name: "std", Version: "go1.27.4", Sum: "-"},
		{Kind: "go", Name: "github.com/Big/mod", Version: "v1.0.0", Sum: "h1:aa", Dir: "/m/github.com/!big/mod@v1.0.0"},
		{Kind: "go", Name: "example.com/new", Version: "v2.0.0", Sum: "h1:bb", Dir: "/m/example.com/new@v2.0.0"},
	}
	if got := goDeps(info, "/m"); !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

// The tree of Cargo names the crates that are in the binary. The package
// itself, at a path, is none of them.
func TestTheCratesOfARustBinary(t *testing.T) {
	tree := "sealab-bridge v0.1.0 (/src/bridge)\nring v0.17.0\nlibc v0.2.0\nring v0.17.0 (*)\n\n"
	metadata := `{"packages":[
		{"name":"sealab-bridge","version":"0.1.0","source":null,"manifest_path":"/src/bridge/Cargo.toml","license_file":null},
		{"name":"ring","version":"0.17.0","source":"registry+x","manifest_path":"/c/ring-0.17.0/Cargo.toml","license_file":"terms.txt","license":"MIT OR ISC"},
		{"name":"libc","version":"0.2.0","source":"registry+x","manifest_path":"/c/libc-0.2.0/Cargo.toml","license_file":null},
		{"name":"cc","version":"1.0.0","source":"registry+x","manifest_path":"/c/cc-1.0.0/Cargo.toml","license_file":null}]}`
	lock := "version = 4\n\n[[package]]\nname = \"libc\"\nversion = \"0.2.0\"\nchecksum = \"11\"\n\n" +
		"[[package]]\nname = \"ring\"\nversion = \"0.17.0\"\nchecksum = \"22\"\ndependencies = [\n \"libc\",\n]\n"
	want := []dep{
		{Kind: "crate", Name: "libc", Version: "0.2.0", Sum: "sha256:11", Dir: "/c/libc-0.2.0"},
		{Kind: "crate", Name: "ring", Version: "0.17.0", Sum: "sha256:22", Dir: "/c/ring-0.17.0", License: "MIT OR ISC", LicenseFile: "terms.txt"},
	}
	got, err := crateDeps([]byte(tree), []byte(metadata), []byte(lock))
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %+v and %v, want %+v", got, err, want)
	}
	if _, err := crateDeps([]byte("other v1.0.0\n"), []byte(metadata), []byte(lock)); err == nil || !strings.Contains(err.Error(), "other 1.0.0") {
		t.Errorf("a crate that the metadata lacks: got %v", err)
	}
}

// The LGPL asks for its text beside the copyright of glibc.
func TestTheToolchainsHoldTheLicensesOfGlibc(t *testing.T) {
	// The directory has no program, so gather fails, with the toolchains there.
	in, _ := gather(t.TempDir(), "", "go", "rust", "musl", []string{"copyright", "lgpl"})
	for _, tool := range in.Toolchains {
		if tool.Name == "glibc" {
			if !slices.Equal(tool.Files, []string{"copyright", "lgpl"}) {
				t.Errorf("got %q", tool.Files)
			}
			return
		}
	}
	t.Error("no glibc")
}

// The version of a release is that of the commit that Go stamped, and a tree
// with changes or with no commit has none.
func TestTheVersionIsThatOfTheCommit(t *testing.T) {
	info := func(version, when, modified string) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Version: version}, Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "0123abcd"}, {Key: "vcs.time", Value: when}, {Key: "vcs.modified", Value: modified}}}
	}
	const when = "2026-12-26T19:17:46Z"
	v, revision, at, err := stamp(info("v0.1.0-rc.1", when, "false"))
	if err != nil || v != "v0.1.0-rc.1" || revision != "0123abcd" || at.Format(time.RFC3339) != when {
		t.Errorf("got %q, %q, %v and %v", v, revision, at, err)
	}
	noCommit := info("v0.1.0", when, "false")
	noCommit.Settings = noCommit.Settings[1:]
	for _, bad := range []*debug.BuildInfo{info("(devel)", when, "false"), info("v0.1.0+dirty", when, "true"), noCommit, {Main: debug.Module{Version: "v0.1.0"}}} {
		if v, _, _, err := stamp(bad); err == nil {
			t.Errorf("%+v: got the version %q", bad, v)
		}
	}
}

// The page of the releases names each file that the packing writes.
func TestThePageNamesEachFile(t *testing.T) {
	out := t.TempDir()
	if err := pack(madeUp(t, t.TempDir()), out); err != nil {
		t.Fatal(err)
	}
	page := string(read(t, "../../docs/reference/releasing.md"))
	files, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	main := entries(t, read(t, filepath.Join(out, "sealab-v0.1.0-linux-amd64.tar.gz")))
	want := names(main)
	for _, f := range files {
		if !f.IsDir() {
			want = append(want, f.Name())
		}
	}
	images, err := os.ReadDir(filepath.Join(out, "images"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range images {
		want = append(want, "images/"+f.Name())
	}
	for _, name := range want {
		// The licenses are one directory there.
		if strings.HasPrefix(name, "share/doc/") {
			name = "share/doc/sealab/"
		}
		if name = strings.ReplaceAll(name, "v0.1.0", "VERSION"); !strings.Contains(page, "`"+name+"`") {
			t.Errorf("the page does not name %s", name)
		}
	}
}
