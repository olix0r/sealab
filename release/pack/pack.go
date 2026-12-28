// Command pack writes the files and the images of a release from the programs
// that release/build compiled (docs/reference/releasing.md). The same input
// gives the same bytes: each file of an archive has the time of the commit, a fixed
// mode, no owner, and its place by name.
package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"time"
	"unicode"
)

// dep is a module or a crate that is in a binary. Dir holds its source.
type dep struct{ Kind, Name, Version, Sum, Dir, License, LicenseFile string }

type binary struct {
	Name, Path string
	Deps       []dep
}

// toolchain is a part of a toolchain that is in a binary, with the files of its
// license.
type toolchain struct {
	Name  string
	Files []string
}

type input struct {
	// Version, Revision and Time are those of the commit.
	Version, Revision string
	Time              time.Time
	// Binaries are those of programs.
	Binaries []binary
	// Files are the files of the checkout that a release holds, by their names.
	Files      map[string]string
	Toolchains []toolchain
}

var programs = []string{"sealab", "sealab-tether", "sealab-bridge", "sealab-svc-anthropic", "sealab-svc-openai",
	"sealab-svc-antigravity", "sealab-svc-items", "sealab-svc-telemetry", "sealab-svc-git"}

const arch = "linux-amd64"

// file is a file of a tar, or a link to another, or with a name that ends with
// "/" a directory.
type file struct {
	name string
	mode int64
	data []byte
	link string
}

func tarball(files []file, when time.Time) ([]byte, error) {
	slices.SortFunc(files, func(a, b file) int { return cmp.Compare(a.name, b.name) })
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, f := range files {
		h := &tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.data)), ModTime: when,
			Typeflag: tar.TypeReg, Format: tar.FormatUSTAR}
		switch {
		case f.link != "":
			h.Typeflag, h.Linkname = tar.TypeSymlink, f.link
		case strings.HasSuffix(f.name, "/"):
			h.Typeflag = tar.TypeDir
		}
		if err := w.WriteHeader(h); err != nil {
			return nil, err
		}
		if _, err := w.Write(f.data); err != nil {
			return nil, err
		}
	}
	err := w.Close()
	return buf.Bytes(), err
}

// packed is data in gzip, with no name and no time in its header.
func packed(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(data); err != nil {
		return nil, err
	}
	err := w.Close()
	return buf.Bytes(), err
}

// ociArchive is an oci-archive of one image from scratch: one layer of the
// files, one config and one manifest, with the name localhost/NAME:VERSION.
// podman load keeps the digest of its manifest, and so does a copy to a
// registry that preserves digests. The second result is that digest, in hex.
func ociArchive(name, version, revision, user string, files []file, when time.Time) ([]byte, string, error) {
	plain, err := tarball(files, when)
	if err != nil {
		return nil, "", err
	}
	layer, err := packed(plain)
	if err != nil {
		return nil, "", err
	}
	blobs := []file{{name: "blobs/", mode: 0o755}, {name: "blobs/sha256/", mode: 0o755}}
	// add makes a blob of data and gives its descriptor.
	add := func(kind string, data []byte) map[string]any {
		sum := fmt.Sprintf("%x", sha256.Sum256(data))
		blobs = append(blobs, file{name: "blobs/sha256/" + sum, mode: 0o644, data: data})
		return map[string]any{"mediaType": "application/vnd.oci.image." + kind, "digest": "sha256:" + sum, "size": len(data)}
	}
	run := map[string]any{"Entrypoint": []string{"/" + name}, "WorkingDir": "/", "Labels": map[string]string{
		// GitHub ties a package of ghcr.io to the repository by this one.
		"org.opencontainers.image.source":   "https://github.com/olix0r/sealab",
		"org.opencontainers.image.version":  version,
		"org.opencontainers.image.revision": revision,
	}}
	if user != "" {
		run["User"] = user
	}
	// A map of strings, numbers and slices has one JSON, with its keys in order.
	marshal := func(v any) []byte {
		data, _ := json.Marshal(v)
		return data
	}
	config := add("config.v1+json", marshal(map[string]any{
		"architecture": "amd64", "os": "linux", "created": when.UTC().Format(time.RFC3339), "config": run,
		"rootfs": map[string]any{"type": "layers", "diff_ids": []string{fmt.Sprintf("sha256:%x", sha256.Sum256(plain))}},
	}))
	manifest := add("manifest.v1+json", marshal(map[string]any{
		"schemaVersion": 2, "mediaType": "application/vnd.oci.image.manifest.v1+json",
		"config": config, "layers": []any{add("layer.v1.tar+gzip", layer)},
	}))
	manifest["annotations"] = map[string]string{"org.opencontainers.image.ref.name": "localhost/" + name + ":" + version}
	blobs = append(blobs,
		file{name: "index.json", mode: 0o644, data: marshal(map[string]any{"schemaVersion": 2, "manifests": []any{manifest}})},
		file{name: "oci-layout", mode: 0o644, data: []byte(`{"imageLayoutVersion":"1.0.0"}`)})
	data, err := tarball(blobs, when)
	return data, strings.TrimPrefix(manifest["digest"].(string), "sha256:"), err
}

var (
	noticeName  = regexp.MustCompile(`(?i)^(licen[cs]e|copying|unlicense|notice|patents|copyright)([-._].*)?$`)
	licenseName = regexp.MustCompile(`(?i)^(licen[cs]e|copying|unlicense)([-._].*)?$`)
)

// licenses is the text of the license files of a module or a crate, with its
// notices, or "" when it has no license.
func licenses(d dep) (string, error) {
	found, err := os.ReadDir(d.Dir)
	if err != nil {
		return "", err
	}
	var names []string
	licensed := d.LicenseFile != ""
	for _, e := range found {
		if !e.IsDir() && noticeName.MatchString(e.Name()) {
			names = append(names, e.Name())
			licensed = licensed || licenseName.MatchString(e.Name())
		}
	}
	if !licensed {
		return "", nil
	}
	if d.LicenseFile != "" && !slices.Contains(names, d.LicenseFile) {
		names = append(names, d.LicenseFile)
	}
	var out strings.Builder
	for _, name := range names {
		text, err := os.ReadFile(filepath.Join(d.Dir, name))
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&out, "\n--- %s\n\n%s", name, text)
	}
	return out.String(), nil
}

// thirdParty is the file THIRD-PARTY of the binaries. It fails for a module or a
// crate with no license text, and names each. A crate that ships none and lets
// the reader choose Apache-2.0 is under it: the files of Rust hold that text.
func thirdParty(binaries []binary, toolchains []toolchain) ([]byte, error) {
	var deps []dep
	for _, b := range binaries {
		for _, d := range b.Deps {
			// Go's own license is that of the toolchain.
			if d.Name != "std" || d.Kind != "go" {
				deps = append(deps, d)
			}
		}
	}
	order := func(a, b dep) int {
		return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.Name, b.Name), cmp.Compare(a.Version, b.Version))
	}
	slices.SortFunc(deps, order)
	deps = slices.CompactFunc(deps, func(a, b dep) bool { return order(a, b) == 0 })
	var out bytes.Buffer
	out.WriteString("The licenses of the software of others that is in these programs.\n")
	for _, t := range toolchains {
		fmt.Fprintf(&out, "\n=== %s\n", t.Name)
		for _, path := range t.Files {
			text, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			fmt.Fprintf(&out, "\n--- %s\n\n%s", filepath.Base(path), text)
		}
	}
	var missing []string
	for _, d := range deps {
		text, err := licenses(d)
		if err != nil {
			return nil, err
		}
		if text == "" && slices.Contains(strings.Split(strings.ReplaceAll(d.License, "/", " OR "), " OR "), "Apache-2.0") {
			text = "\nIts files hold no license. It is \"" + d.License + "\", and here under Apache-2.0, whose text is Apache-2.0.txt above.\n"
		}
		if text == "" {
			missing = append(missing, d.Name+" "+d.Version)
		}
		fmt.Fprintf(&out, "\n=== %s %s\n%s", d.Name, d.Version, text)
	}
	if missing != nil {
		return nil, fmt.Errorf("no license text: %s", strings.Join(missing, ", "))
	}
	return out.Bytes(), nil
}

// cyclonedx is the list of the parts of the binaries, a document of CycloneDX
// 1.6 in JSON. Its serial number is of its content, so two builds of one commit
// give the same bytes.
func cyclonedx(binaries []binary, version string, when time.Time) []byte {
	libraries := map[string]map[string]any{}
	var components, dependencies []any
	for _, b := range binaries {
		components = append(components, map[string]any{"type": "application", "bom-ref": b.Name, "name": b.Name, "version": version})
		holds := []string{}
		for _, d := range b.Deps {
			kind, name, v := "cargo", d.Name, d.Version
			if d.Kind == "go" {
				kind = "golang"
				// Go's own library has the name that scanners know.
				if name == "std" {
					name, v = "stdlib", strings.TrimPrefix(v, "go")
				}
			}
			purl := "pkg:" + kind + "/" + name + "@" + v
			holds = append(holds, purl)
			library := map[string]any{"type": "library", "bom-ref": purl, "name": name, "version": v, "purl": purl}
			if sum, ok := strings.CutPrefix(d.Sum, "sha256:"); ok && sum != "" {
				library["hashes"] = []any{map[string]string{"alg": "SHA-256", "content": sum}}
			}
			// The sum of a Go module is a hash of its tree, and none of CycloneDX.
			if strings.HasPrefix(d.Sum, "h1:") {
				library["properties"] = []any{map[string]string{"name": "sealab:go:sum", "value": d.Sum}}
			}
			libraries[purl] = library
		}
		slices.Sort(holds)
		dependencies = append(dependencies, map[string]any{"ref": b.Name, "dependsOn": slices.Compact(holds)})
	}
	for _, purl := range slices.Sorted(maps.Keys(libraries)) {
		components = append(components, libraries[purl])
	}
	doc := map[string]any{"bomFormat": "CycloneDX", "specVersion": "1.6", "version": 1,
		"metadata":   map[string]any{"timestamp": when.UTC().Format(time.RFC3339)},
		"components": components, "dependencies": dependencies}
	data, _ := json.Marshal(doc)
	sum := sha256.Sum256(data)
	// A UUID of version 8 holds what its maker chooses.
	sum[6], sum[8] = sum[6]&0x0f|0x80, sum[8]&0x3f|0x80
	doc["serialNumber"] = fmt.Sprintf("urn:uuid:%x-%x-%x-%x-%x", sum[:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
	data, _ = json.MarshalIndent(doc, "", "  ")
	return append(data, '\n')
}

// pack writes into out the files of the release, and below images/ the images.
// It writes none when it fails to make one.
func pack(in input, out string) error {
	binaries := slices.Clone(in.Binaries)
	slices.SortFunc(binaries, func(a, b binary) int { return cmp.Compare(a.Name, b.Name) })
	var fail error
	read := func(path string) []byte {
		data, err := os.ReadFile(path)
		fail = cmp.Or(fail, err)
		return data
	}
	programData := map[string][]byte{}
	for _, b := range binaries {
		programData[b.Name] = read(b.Path)
	}
	for _, name := range programs {
		if _, ok := programData[name]; !ok {
			return fmt.Errorf("no program %s", name)
		}
	}
	static := func(name string, mode int64, as string) file {
		return file{name: as, mode: mode, data: read(in.Files[name])}
	}
	archive := func(data []byte, err error) []byte {
		fail = cmp.Or(fail, err)
		return data
	}
	images, digests := map[string][]byte{}, map[string]string{}
	image := func(name, user string, files ...file) []byte {
		files = append(files, file{name: name, mode: 0o755, data: programData[name]})
		data, digest, err := ociArchive(name, in.Version, in.Revision, user, files, in.Time)
		images[name], digests[name] = archive(data, err), digest
		return data
	}
	targz := func(files []file) []byte {
		return archive(packed(archive(tarball(files, in.Time))))
	}

	all := archive(thirdParty(binaries, in.Toolchains))
	// alone is THIRD-PARTY of one program, for an image or an archive of it.
	alone := func(name string) file {
		holds := []string{"Go"}
		switch name {
		case "sealab-bridge":
			holds = []string{"Rust", "musl"}
		case "sealab-svc-telemetry":
			holds = []string{"Go", "musl"}
		}
		one := slices.DeleteFunc(slices.Clone(binaries), func(b binary) bool { return b.Name != name })
		with := slices.DeleteFunc(slices.Clone(in.Toolchains), func(t toolchain) bool { return !slices.Contains(holds, t.Name) })
		return file{name: "THIRD-PARTY", mode: 0o644, data: archive(thirdParty(one, with))}
	}

	// The layout of the image sealab is that of images/sealab/Containerfile.
	seal := []file{
		alone("sealab"),
		static("sealab-agy-login", 0o755, "sealab-agy-login"),
		{name: "python/", mode: 0o755},
		static("sealab.py", 0o644, "python/sealab.py"),
	}
	for _, link := range []string{"sealab-proxy", "git-remote-sealab", "claude", "codex", "agy", "sealab-claude-inbox"} {
		seal = append(seal, file{name: link, mode: 0o777, link: "sealab"})
	}
	share := "share/sealab/" + in.Version + "/"
	main := []file{
		{name: "share/doc/sealab/THIRD-PARTY", mode: 0o644, data: all},
		static("UNLICENSE", 0o644, "share/doc/sealab/UNLICENSE"),
		static("NOTICE", 0o644, "share/doc/sealab/tether/NOTICE"),
		static("LICENSE-APACHE", 0o644, "share/doc/sealab/tether/LICENSE-APACHE"),
		{name: share + "sealab.oci.tar", mode: 0o644, data: image("sealab", "", seal...)},
		{name: share + "telemetry.oci.tar", mode: 0o644, data: image("sealab-svc-telemetry", "", alone("sealab-svc-telemetry"))},
	}
	for _, name := range []string{"sealab", "sealab-tether", "sealab-bridge"} {
		main = append(main, file{name: "bin/" + name, mode: 0o755, data: programData[name]})
	}

	for _, name := range []string{"sealab-svc-anthropic", "sealab-svc-openai", "sealab-svc-antigravity", "sealab-svc-items"} {
		image(name, "", alone(name))
	}
	// The bridge takes datagrams from any sender, so it is not the root of its
	// container (images/bridge/Containerfile).
	image("sealab-bridge", "1000:1000", alone("sealab-bridge"))
	// The line of each image has the form of one of sha256sum.
	var list bytes.Buffer
	for _, name := range slices.Sorted(maps.Keys(digests)) {
		fmt.Fprintf(&list, "%s  %s\n", digests[name], name)
	}

	suffix := "-" + in.Version + "-" + arch
	release := map[string][]byte{
		"sealab" + suffix + ".tar.gz": targz(main),
		"sealab-svc-git" + suffix + ".tar.gz": targz([]file{
			{name: "sealab-svc-git", mode: 0o755, data: programData["sealab-svc-git"]},
			alone("sealab-svc-git"),
			static("UNLICENSE", 0o644, "UNLICENSE"),
		}),
		"sealab-" + in.Version + ".cdx.json": cyclonedx(binaries, in.Version, in.Time),
		"images.txt":                         list.Bytes(),
		"install.sh":                         read(in.Files["install.sh"]),
	}
	if fail != nil {
		return fail
	}

	var names []string
	for name := range release {
		names = append(names, name)
	}
	slices.Sort(names)
	var sums bytes.Buffer
	for _, name := range names {
		fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(release[name]), name)
	}
	release["SHA256SUMS"] = sums.Bytes()
	for _, name := range append(names, "SHA256SUMS") {
		if err := os.WriteFile(filepath.Join(out, name), release[name], 0o644); err != nil {
			return err
		}
	}
	if err := os.Mkdir(filepath.Join(out, "images"), 0o755); err != nil {
		return err
	}
	for name, data := range images {
		if err := os.WriteFile(filepath.Join(out, "images", name+".oci.tar"), data, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// escaped is a path or a version as the module cache names it.
func escaped(s string) string {
	var out strings.Builder
	for _, r := range s {
		if unicode.IsUpper(r) {
			out.WriteByte('!')
			r = unicode.ToLower(r)
		}
		out.WriteRune(r)
	}
	return out.String()
}

// goDeps are Go and the modules of a binary.
func goDeps(info *debug.BuildInfo, modcache string) []dep {
	deps := []dep{{Kind: "go", Name: "std", Version: info.GoVersion, Sum: "-"}}
	for _, m := range info.Deps {
		if m.Replace != nil {
			m = m.Replace
		}
		deps = append(deps, dep{Kind: "go", Name: m.Path, Version: m.Version, Sum: m.Sum,
			Dir: modcache + "/" + escaped(m.Path) + "@" + escaped(m.Version)})
	}
	return deps
}

// crateDeps are the crates of a binary: those of the lines of "cargo tree" that
// come from a registry, by "cargo metadata" and Cargo.lock.
func crateDeps(tree, metadata, lock []byte) ([]dep, error) {
	var meta struct {
		Packages []struct {
			Name, Version, Source string
			ManifestPath          string `json:"manifest_path"`
			License               string
			LicenseFile           string `json:"license_file"`
		}
	}
	if err := json.Unmarshal(metadata, &meta); err != nil {
		return nil, fmt.Errorf("cargo metadata: %w", err)
	}
	sums := map[string]string{}
	for _, block := range strings.Split(string(lock), "[[package]]")[1:] {
		values := map[string]string{}
		for _, line := range strings.Split(block, "\n") {
			if k, v, ok := strings.Cut(line, " = "); ok {
				values[k] = strings.Trim(v, `"`)
			}
		}
		sums[values["name"]+" "+values["version"]] = values["checksum"]
	}
	var deps []dep
	seen := map[string]bool{}
	for _, line := range strings.Split(string(tree), "\n") {
		words := strings.Fields(line)
		if len(words) < 2 {
			continue
		}
		name, version := words[0], strings.TrimPrefix(words[1], "v")
		key := name + " " + version
		if seen[key] {
			continue
		}
		seen[key] = true
		known := false
		for _, p := range meta.Packages {
			if p.Name != name || p.Version != version {
				continue
			}
			known = true
			// A package with no source is one of this repository.
			if p.Source != "" {
				deps = append(deps, dep{Kind: "crate", Name: name, Version: version, Sum: "sha256:" + sums[key],
					Dir: filepath.Dir(p.ManifestPath), License: p.License, LicenseFile: p.LicenseFile})
			}
		}
		if !known {
			return nil, fmt.Errorf("cargo metadata has no crate %s", key)
		}
	}
	slices.SortFunc(deps, func(a, b dep) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.Version, b.Version)) })
	return deps, nil
}

// rustPrograms are the programs that Cargo builds, with the directory of the
// package of each.
var rustPrograms = map[string]string{"sealab-tether": "tether", "sealab-bridge": "bridge"}

// toolchains are those that leave their own code in a program.
func toolchains(goroot, rustdoc, musl string, glibc []string) []toolchain {
	return []toolchain{
		{Name: "Go", Files: []string{goroot + "/LICENSE", goroot + "/PATENTS"}},
		{Name: "Rust", Files: []string{rustdoc + "/COPYRIGHT-library.html", rustdoc + "/licenses/Apache-2.0.txt", rustdoc + "/licenses/MIT.txt"}},
		{Name: "musl", Files: []string{musl}},
		{Name: "glibc", Files: glibc},
	}
}

// gather reads the input of a release: the programs in bin, and beside each
// program of Rust the files NAME.tree and NAME.json of Cargo. The working
// directory is the checkout. The version, the commit and the time are those
// that Go gives sealab, which are what "sealab version" prints.
func gather(bin, modcache, goroot, rustdoc, musl string, glibc []string) (input, error) {
	in := input{Files: map[string]string{
		"sealab.py":        "images/sealab/sealab.py",
		"sealab-agy-login": "images/sealab/sealab-agy-login",
		"install.sh":       "site/install.sh",
		"UNLICENSE":        "UNLICENSE",
		"NOTICE":           "tether/NOTICE",
		"LICENSE-APACHE":   "tether/LICENSE-APACHE",
	}}
	in.Toolchains = toolchains(goroot, rustdoc, musl, glibc)
	for _, name := range programs {
		b := binary{Name: name, Path: filepath.Join(bin, name)}
		if dir, ok := rustPrograms[name]; ok {
			var texts [3][]byte
			for i, path := range []string{b.Path + ".tree", b.Path + ".json", dir + "/Cargo.lock"} {
				var err error
				if texts[i], err = os.ReadFile(path); err != nil {
					return in, err
				}
			}
			deps, err := crateDeps(texts[0], texts[1], texts[2])
			if err != nil {
				return in, fmt.Errorf("%s: %w", name, err)
			}
			b.Deps = deps
		} else {
			info, err := buildinfo.ReadFile(b.Path)
			if err != nil {
				return in, err
			}
			b.Deps = goDeps(info, modcache)
			if name == "sealab" {
				if in.Version, in.Revision, in.Time, err = stamp(info); err != nil {
					return in, err
				}
			}
		}
		in.Binaries = append(in.Binaries, b)
	}
	return in, nil
}

// stamp is the version of the commit that Go gives a binary, with its hash and
// its time.
func stamp(info *debug.BuildInfo) (string, string, time.Time, error) {
	var when time.Time
	var revision string
	for _, s := range info.Settings {
		switch {
		case s.Key == "vcs.revision":
			revision = s.Value
		case s.Key == "vcs.time":
			t, err := time.Parse(time.RFC3339, s.Value)
			if err != nil {
				return "", "", when, err
			}
			when = t
		case s.Key == "vcs.modified" && s.Value == "true":
			return "", "", when, fmt.Errorf("sealab is of a tree with changes")
		}
	}
	if v := info.Main.Version; v == "" || v == "(devel)" || revision == "" || when.IsZero() {
		return "", "", when, fmt.Errorf("sealab holds no version and date of a commit")
	}
	return info.Main.Version, revision, when, nil
}

func main() {
	bin := flag.String("bin", "", "the directory of the programs")
	out := flag.String("out", "", "the directory of the release")
	modcache := flag.String("gomodcache", "", "Go's module cache")
	goroot := flag.String("goroot", "", "the directory of Go")
	rustdoc := flag.String("rustdoc", "", "the directory of the licenses of Rust")
	musl := flag.String("musl", "", "the copyright file of musl")
	glibc := flag.String("glibc", "", "the copyright file of glibc")
	lgpl := flag.String("lgpl", "", "the text of the license of glibc")
	flag.Parse()
	in, err := gather(*bin, *modcache, *goroot, *rustdoc, *musl, []string{*glibc, *lgpl})
	if err == nil {
		err = pack(in, *out)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "release/build:", err)
		os.Exit(1)
	}
}
