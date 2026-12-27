package sealab

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// The files that hold the version of a Rust package, in the order of the
// arguments of versionFaults.
var versionFiles = [4]struct{ path, table, name string }{
	{"tether/Cargo.toml", "[package]", "sealab-tether"},
	{"tether/Cargo.lock", "[[package]]", "sealab-tether"},
	{"bridge/Cargo.toml", "[package]", "sealab-bridge"},
	{"bridge/Cargo.lock", "[[package]]", "sealab-bridge"},
}

// versionFaults gives each file whose version is not the newest one that
// changes names. With no heading of a version there, the four are equal to
// each other.
func versionFaults(changes string, texts [4]string) []string {
	var versions [4]string
	for i, f := range versionFiles {
		versions[i] = tomlVersion(texts[i], f.table, f.name)
	}
	want, from := newestVersion(changes), "CHANGES.md names"
	if want == "" {
		want, from = versions[0], versionFiles[0].path+" has"
	}
	var found []string
	for i, f := range versionFiles {
		switch v := versions[i]; {
		case v == "":
			found = append(found, fmt.Sprintf("%s: no version of %s in a table %s", f.path, f.name, f.table))
		// With no heading and no version in tether/Cargo.toml, there is
		// nothing to hold the others to.
		case want != "" && v != want:
			found = append(found, fmt.Sprintf("%s: the version of %s is %q: change it to %q, as %s", f.path, f.name, v, want, from))
		}
	}
	return found
}

// newestVersion is that of the first heading of a version outside the fences,
// or "" with none.
func newestVersion(changes string) string {
	fenced := false
	for _, line := range strings.Split(changes, "\n") {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		if m := versionHeading.FindStringSubmatch(line); m != nil && !fenced {
			v := m[1] + "." + m[2] + "." + m[3]
			if m[4] != "" {
				v += "-rc." + m[4]
			}
			return v
		}
	}
	return ""
}

// tomlVersion is the version in the first table of the header that has the
// name, or "" with none. The table of a dependency has another header.
func tomlVersion(text, header, name string) string {
	var table, named, version string
	// The header "[" at the end closes the last table.
	for _, line := range append(strings.Split(text, "\n"), "[") {
		if strings.HasPrefix(line, "[") {
			if table == header && named == name {
				return version
			}
			table, named, version = line, "", ""
		} else if v, ok := strings.CutPrefix(line, "name = "); ok {
			named = strings.Trim(v, `"`)
		} else if v, ok := strings.CutPrefix(line, "version = "); ok {
			version = strings.Trim(v, `"`)
		}
	}
	return ""
}

func TestTheRustPackagesHaveTheVersionOfChanges(t *testing.T) {
	var texts [4]string
	for i, f := range versionFiles {
		text, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatal(err)
		}
		texts[i] = string(text)
	}
	for _, f := range versionFaults(Changes, texts) {
		t.Error(f)
	}
}

// The check finds each fault, so a pass of the four files says something. A
// "version" of a dependency is not that of the package.
func TestTheVersionCheckRefusesEachFault(t *testing.T) {
	manifest := func(name, v string) string {
		return "[dependencies.a]\nversion = \"7.0.0\"\n\n[package]\nname = \"" + name + "\"\nversion = \"" + v +
			"\"\n\n[dependencies]\nb = { version = \"8\" }\n\n[dependencies.c]\nversion = \"9.0.0\"\n"
	}
	lock := func(name, v string) string {
		return "version = 4\n\n[[package]]\nname = \"a\"\nversion = \"7.0.0\"\n\n[[package]]\nname = \"" + name +
			"\"\nversion = \"" + v + "\"\n\n[[package]]\nname = \"c\"\nversion = \"9.0.0\"\n"
	}
	texts := func(v string) [4]string {
		return [4]string{
			manifest("sealab-tether", v), lock("sealab-tether", v),
			manifest("sealab-bridge", v), lock("sealab-bridge", v),
		}
	}
	// A heading in a fence names no version, and the first one outside is the
	// newest.
	released := "# Changes\n\n```\n## v9.9.9, 2026-12-31\n```\n\n## 2026-12-26: a\n\n## v0.2.0, 2026-12-26\n\n## v0.1.0, 2026-12-25\n"
	unreleased := "# Changes\n\n## 2026-12-26: a\n"
	for name, changes := range map[string]string{"a heading": released, "no heading": unreleased} {
		if f := versionFaults(changes, texts("0.2.0")); f != nil {
			t.Errorf("%s: a good text has faults: %q", name, f)
		}
	}
	// A prerelease is a version, and its release is another one.
	prerelease := "# Changes\n\n## 2026-12-26: a\n\n## v0.2.0-rc.1, 2026-12-26\n\n## v0.1.0, 2026-12-25\n"
	if f := versionFaults(prerelease, texts("0.2.0-rc.1")); f != nil {
		t.Errorf("a prerelease: a good text has faults: %q", f)
	}
	if f := versionFaults(prerelease, texts("0.2.0")); len(f) != len(versionFiles) || !strings.Contains(f[0], `change it to "0.2.0-rc.1"`) {
		t.Errorf("a prerelease and the version of its release: got %q", f)
	}
	for i, f := range versionFiles {
		bad := texts("0.2.0")
		bad[i] = strings.Replace(bad[i], `"0.2.0"`, `"0.1.0"`, 1)
		want := []string{f.path + `: the version of ` + f.name + ` is "0.1.0": change it to "0.2.0", as CHANGES.md names`}
		if got := versionFaults(released, bad); !slices.Equal(got, want) {
			t.Errorf("%s with a heading: got %q, want %q", f.path, got, want)
		}
		// With no heading, tether/Cargo.toml says what the other three have.
		if i > 0 {
			want = []string{f.path + `: the version of ` + f.name + ` is "0.1.0": change it to "0.2.0", as tether/Cargo.toml has`}
			if got := versionFaults(unreleased, bad); !slices.Equal(got, want) {
				t.Errorf("%s with no heading: got %q, want %q", f.path, got, want)
			}
		}
		bad = texts("0.2.0")
		bad[i] = strings.Replace(bad[i], f.name, "other", 1)
		want = []string{f.path + ": no version of " + f.name + " in a table " + f.table}
		if got := versionFaults(released, bad); !slices.Equal(got, want) {
			t.Errorf("%s with no package: got %q, want %q", f.path, got, want)
		}
	}
}
