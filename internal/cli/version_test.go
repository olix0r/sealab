package cli

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"testing"
)

const (
	testRevision = "8989caff1564c6b4666563ea44671b4d95adaafe"
	testDate     = "2026-12-26T19:17:46Z"
)

// Each kind of build gives the three values and modified, and a value of the
// linker wins over that of Go.
func TestBuildOfTakesEachValueFromTheLinkerOrFromGo(t *testing.T) {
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
		want                  build
	}{
		{name: "a commit with a tag", info: git("v0.1.0", "false"),
			want: build{Version: "v0.1.0", Commit: testRevision, Date: testDate}},
		{name: "a commit after a tag", info: git("v0.1.1-0.20261226200923-9b7feb3904da", "false"),
			want: build{Version: "v0.1.1-0.20261226200923-9b7feb3904da", Commit: testRevision, Date: testDate}},
		{name: "no tag", info: git("v0.0.0-20261226191746-8989caff1564", "false"),
			want: build{Version: "v0.0.0-20261226191746-8989caff1564", Commit: testRevision, Date: testDate}},
		{name: "changes in the tree", info: git("v0.1.0+dirty", "true"),
			want: build{Version: "v0.1.0+dirty", Commit: testRevision, Date: testDate, Modified: true}},
		{name: "jj or an archive", info: info("(devel)")},
		{name: "go install", info: info("v0.1.0"), want: build{Version: "v0.1.0"}},
		{name: "no build information"},
		{name: "Nix", info: info("(devel)"), version: "0-unstable-2026-12-26", commit: testRevision, date: testDate,
			want: build{Version: "0-unstable-2026-12-26", Commit: testRevision, Date: testDate}},
		{name: "Nix with changes", info: info("(devel)"), version: "0-unstable-2026-12-26", commit: testRevision + "-dirty", date: testDate,
			want: build{Version: "0-unstable-2026-12-26", Commit: testRevision, Date: testDate, Modified: true}},
		{name: "default.nix", info: info("(devel)"), version: "0-unstable", want: build{Version: "0-unstable"}},
		{name: "the linker over Go", info: git("v0.1.0", "true"), version: "one", commit: "two", date: "three",
			want: build{Version: "one", Commit: "two", Date: "three"}},
	} {
		if got := buildOf(c.info, c.version, c.commit, c.date); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

// The text has three lines, and a value that the build lacks is "unknown".
func TestTheTextOfABuildHasThreeLines(t *testing.T) {
	for _, c := range []struct {
		b    build
		want string
	}{
		{build{Version: "v0.1.0", Commit: testRevision, Date: testDate},
			"version  v0.1.0\ncommit   " + testRevision + "\ndate     " + testDate + "\n"},
		{build{}, "version  unknown\ncommit   unknown\ndate     unknown\n"},
		{build{Commit: testRevision, Modified: true},
			"version  unknown\ncommit   " + testRevision + " with changes\ndate     unknown\n"},
	} {
		if got := c.b.text(); got != c.want {
			t.Errorf("%+v: got %q, want %q", c.b, got, c.want)
		}
	}
}

// --json leaves out a string that the build lacks, and always has modified.
func TestTheJSONOfABuildLeavesOutWhatItLacks(t *testing.T) {
	got, err := json.Marshal(build{})
	if err != nil || string(got) != `{"modified":false}` {
		t.Errorf("got %s, %v", got, err)
	}
}

// "sealab version" prints the values of the linker, with no socket to call.
func TestVersionPrintsTheBuildWithNoService(t *testing.T) {
	defer func(v, c, d string) { buildVersion, buildCommit, buildDate = v, c, d }(buildVersion, buildCommit, buildDate)
	buildVersion, buildCommit, buildDate = "0-unstable", testRevision+"-dirty", testDate
	none := filepath.Join(t.TempDir(), "none.sock")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"version"}, "version  0-unstable\ncommit   " + testRevision + " with changes\ndate     " + testDate + "\n"},
		{[]string{"version", "--json"}, `{"version":"0-unstable","commit":"` + testRevision + `","date":"` + testDate + `","modified":true}` + "\n"},
	} {
		if code, out, errb := runAt(none, c.args...); code != 0 || out != c.want || errb != "" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q, want %q", c.args, code, out, errb, c.want)
		}
	}
}

// "sealab version" takes --json and --help, and refuses the rest as the other
// commands do.
func TestVersionRefusesAnyOtherFlagAndAnyArgument(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"version", "x"}, `"sealab version" takes no argument`},
		{[]string{"version", "--", "x"}, `"sealab version" takes no arguments after --`},
		{[]string{"version", "--x"}, `"--x" is not a flag of "sealab version"`},
		{[]string{"version", "--realm", "r"}, `"--realm" is not a flag of "sealab version"`},
		{[]string{"version", "-r", "r"}, `"-r" is not a flag of "sealab version"`},
	} {
		code, out, errb := run(c.args...)
		if code != 2 || out != "" || !strings.Contains(errb, "sealab: invalid_argument: "+c.want) || !strings.HasSuffix(errb, "\n\nUsage:\n"+usageOf(versionHelp)) {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", c.args, code, out, errb)
		}
		code, out, errb = run(append([]string{"version", "--json"}, c.args[1:]...)...)
		if code != 2 || !strings.HasPrefix(out, `{"code":"invalid_argument"`) || errb != "" {
			t.Errorf("%q with --json: exit %d, stdout %q, stderr %q", c.args, code, out, errb)
		}
	}
}

func TestTheHelpOfVersionIsListedAndAsked(t *testing.T) {
	for _, args := range [][]string{{"version", "--help"}, {"version", "-h"}, {"version", "x", "-help"}, {"help", "version"}} {
		if code, out, errb := run(args...); code != 0 || out != versionHelp || errb != "" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, out, errb)
		}
	}
	if !strings.Contains(topHelp(), "  version           "+firstLine(versionHelp)+"\n") {
		t.Errorf("the top help lacks the line of version:\n%s", topHelp())
	}
	if !strings.Contains(strings.Join(strings.Fields(topHelp()), " "), "service and host takes it, as does version, each verb") {
		t.Errorf("the top help does not say that version takes --json:\n%s", topHelp())
	}
}

// The linker drops a -X flag that names no variable, and says nothing. So a
// binary that is linked with the flags of nix/packages.nix must print them.
func TestTheLinkerFlagsOfNixNameTheVariables(t *testing.T) {
	nix, err := os.ReadFile("../../nix/packages.nix")
	if err != nil {
		t.Fatal(err)
	}
	flags := regexp.MustCompile(`"-X ([^="]+)=\$\{(version|revision|date)\}"`).FindAllStringSubmatch(string(nix), -1)
	if len(flags) != 3 {
		t.Fatalf("nix/packages.nix has %d flags -X, want 3", len(flags))
	}
	values := map[string]string{"version": "0-unstable-2026-12-26", "revision": testRevision, "date": testDate}
	ldflags := ""
	for _, f := range flags {
		ldflags += " -X " + f[1] + "=" + values[f[2]]
	}
	bin := filepath.Join(t.TempDir(), "sealab")
	if out, err := exec.Command("go", "build", "-buildvcs=false", "-ldflags", ldflags, "-o", bin, "../../cmd/sealab").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	out, err := exec.Command(bin, "version").Output()
	want := "version  0-unstable-2026-12-26\ncommit   " + testRevision + "\ndate     " + testDate + "\n"
	if err != nil || string(out) != want {
		t.Errorf("sealab version: %q, %v, want %q", out, err, want)
	}
}
