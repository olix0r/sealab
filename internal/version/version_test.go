package version

import (
	"encoding/json"
	"runtime/debug"
	"testing"
)

const (
	testRevision = "8989caff1564c6b4666563ea44671b4d95adaafe"
	testDate     = "2026-12-26T19:17:46Z"
)

// Each kind of build gives the three values and modified, and a value of the
// linker wins over that of Go.
func TestOfTakesEachValueFromTheLinkerOrFromGo(t *testing.T) {
	info := func(version string, settings ...string) *debug.BuildInfo {
		b := &debug.BuildInfo{Main: debug.Module{Version: version}}
		for i := 0; i < len(settings); i += 2 {
			b.Settings = append(b.Settings, debug.BuildSetting{Key: settings[i], Value: settings[i+1]})
		}
		return b
	}
	git := func(version, modified string) *debug.BuildInfo {
		return info(version, "vcs", "git", "vcs.revision", testRevision, "vcs.time", testDate, "vcs.modified", modified)
	}
	for _, c := range []struct {
		name                  string
		info                  *debug.BuildInfo
		version, commit, date string
		want                  Build
	}{
		{name: "a commit with a tag", info: git("v0.1.0", "false"),
			want: Build{Version: "v0.1.0", Commit: testRevision, Date: testDate}},
		{name: "a commit after a tag", info: git("v0.1.1-0.20261226200923-9b7feb3904da", "false"),
			want: Build{Version: "v0.1.1-0.20261226200923-9b7feb3904da", Commit: testRevision, Date: testDate}},
		{name: "no tag", info: git("v0.0.0-20261226191746-8989caff1564", "false"),
			want: Build{Version: "v0.0.0-20261226191746-8989caff1564", Commit: testRevision, Date: testDate}},
		{name: "changes in the tree", info: git("v0.1.0+dirty", "true"),
			want: Build{Version: "v0.1.0+dirty", Commit: testRevision, Date: testDate, Modified: true}},
		{name: "jj or an archive", info: info("(devel)")},
		{name: "go install", info: info("v0.1.0"), want: Build{Version: "v0.1.0"}},
		{name: "no build information"},
		{name: "Nix", info: info("(devel)"), version: "0-unstable-2026-12-26", commit: testRevision, date: testDate,
			want: Build{Version: "0-unstable-2026-12-26", Commit: testRevision, Date: testDate}},
		{name: "Nix with changes", info: info("(devel)"), version: "0-unstable-2026-12-26", commit: testRevision + "-dirty", date: testDate,
			want: Build{Version: "0-unstable-2026-12-26", Commit: testRevision, Date: testDate, Modified: true}},
		{name: "default.nix", info: info("(devel)"), version: "0-unstable", want: Build{Version: "0-unstable"}},
		{name: "the linker over Go", info: git("v0.1.0", "true"), version: "one", commit: "two", date: "three",
			want: Build{Version: "one", Commit: "two", Date: "three"}},
	} {
		if got := Of(c.info, c.version, c.commit, c.date); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

// The text has three lines, and a value that the build lacks is "unknown".
func TestTheTextOfABuildHasThreeLines(t *testing.T) {
	for _, c := range []struct {
		b    Build
		want string
	}{
		{Build{Version: "v0.1.0", Commit: testRevision, Date: testDate},
			"version  v0.1.0\ncommit   " + testRevision + "\ndate     " + testDate + "\n"},
		{Build{}, "version  unknown\ncommit   unknown\ndate     unknown\n"},
		{Build{Commit: testRevision, Modified: true},
			"version  unknown\ncommit   " + testRevision + " with changes\ndate     unknown\n"},
	} {
		if got := c.b.Text(); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.b, got, c.want)
		}
	}
}

// --json leaves out a string that the build lacks, and always has modified.
func TestTheJSONOfABuildLeavesOutWhatItLacks(t *testing.T) {
	got, err := json.Marshal(Build{})
	if err != nil || string(got) != `{"modified":false}` {
		t.Errorf("got %s, %v", got, err)
	}
}
