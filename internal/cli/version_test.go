package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/version"
)

const (
	testRevision = "8989caff1564c6b4666563ea44671b4d95adaafe"
	testDate     = "2026-12-26T19:17:46Z"
)

// "sealab version" prints the values of the linker, with no socket to call.
func TestVersionPrintsTheBuildWithNoService(t *testing.T) {
	defer func(v, c, d string) { version.BuildVersion, version.BuildCommit, version.BuildDate = v, c, d }(version.BuildVersion, version.BuildCommit, version.BuildDate)
	version.BuildVersion, version.BuildCommit, version.BuildDate = "0-unstable", testRevision+"-dirty", testDate
	platform := runtime.GOOS + "/" + runtime.GOARCH
	none := filepath.Join(t.TempDir(), "none.sock")
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"version"}, "version   0-unstable\ncommit    " + testRevision + " with changes\ndate      " + testDate + "\nplatform  " + platform + "\nbuilt by  go\n"},
		{[]string{"version", "--json"}, `{"version":"0-unstable","commit":"` + testRevision + `","date":"` + testDate + `","modified":true,"platform":"` + platform + `","built_by":"go"}` + "\n"},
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
	flags := regexp.MustCompile(`"-X ([^="]+)=(\$\{(?:stamp|revision|date)\}|nix)"`).FindAllStringSubmatch(string(nix), -1)
	if len(flags) != 4 {
		t.Fatalf("nix/packages.nix has %d flags -X, want 4", len(flags))
	}
	values := map[string]string{"${stamp}": "v0.1.0", "${revision}": testRevision, "${date}": testDate, "nix": "nix"}
	ldflags := ""
	for _, f := range flags {
		ldflags += " -X " + f[1] + "=" + values[f[2]]
	}
	bin := filepath.Join(t.TempDir(), "sealab")
	if out, err := exec.Command("go", "build", "-buildvcs=false", "-ldflags", ldflags, "-o", bin, "../../cmd/sealab").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	out, err := exec.Command(bin, "version").Output()
	want := "version   v0.1.0\ncommit    " + testRevision + "\ndate      " + testDate + "\nplatform  " + runtime.GOOS + "/" + runtime.GOARCH + "\nbuilt by  nix\n"
	if err != nil || string(out) != want {
		t.Errorf("sealab version: %q, %v, want %q", out, err, want)
	}
}
