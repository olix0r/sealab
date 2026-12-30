package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab"
)

// checkAt runs "sealab linker --check" with the environment env.
func checkAt(env map[string]string, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := Run(append([]string{"linker", "--check"}, args...), strings.NewReader(""), &out, &errb, lookup(env))
	return code, out.String(), errb.String()
}

// hostDirs makes the state directory at the place of the unit, below the home
// that env gives.
func hostDirs(t *testing.T) (env map[string]string, state string) {
	t.Helper()
	home := t.TempDir()
	state = filepath.Join(home, ".local", "state", "sealab", "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	return map[string]string{"HOME": home}, state
}

func writeRecordFile(t *testing.T, state, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(state, name), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

const rootAtVersion = `{"id":"root-realm","own":{"/sys/version":"./svc/x"}}`

// The command reads the place of the unit with no flag, and its status says
// whether a switch may go on.
func TestLinkerCheckReadsThePlaceOfTheUnit(t *testing.T) {
	env, state := hostDirs(t)
	code, out, errb := checkAt(env)
	if code != 0 || errb != "" || !strings.Contains(out, "can start") {
		t.Fatalf("no record: exit %d, %q, %q", code, out, errb)
	}
	writeRecordFile(t, state, "root-realm.json", rootAtVersion)
	code, out, errb = checkAt(env)
	if code != 1 || out != "" || strings.Count(errb, "\n") != 1 || !strings.HasPrefix(errb, "sealab: linker: the record of the root binds /sys/version") || !strings.Contains(errb, "sealab realm unbind --bind /sys/version") {
		t.Errorf("a refusal: exit %d, %q, %q", code, out, errb)
	}
	// XDG_STATE_HOME moves the state, and --state names its place.
	env["XDG_STATE_HOME"] = t.TempDir()
	if code, _, errb := checkAt(env); code != 0 {
		t.Errorf("another XDG_STATE_HOME: exit %d, %q", code, errb)
	}
	if code, _, errb := checkAt(env, "--state", state); code != 1 {
		t.Errorf("--state: exit %d, %q", code, errb)
	}
}

// A start refuses a state directory that is not an absolute path, so the
// check refuses it too.
func TestLinkerCheckRefusesARelativeStateDirectory(t *testing.T) {
	env, _ := hostDirs(t)
	code, out, errb := checkAt(env, "--state", "state")
	if code != 1 || out != "" || errb != "sealab: linker: the state directory \"state\" is not an absolute path\n" {
		t.Errorf("exit %d, %q, %q", code, out, errb)
	}
}

// A check that cannot run does not stop a switch.
func TestLinkerCheckSaysWhenItCannotRun(t *testing.T) {
	code, out, errb := checkAt(map[string]string{})
	if code != 0 || out != "" || !strings.Contains(errb, "cannot check") {
		t.Errorf("no home: exit %d, %q, %q", code, out, errb)
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	env, state := hostDirs(t)
	if err := os.Chmod(state, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(state, 0o700) })
	code, out, errb = checkAt(env)
	if code != 0 || out != "" || !strings.Contains(errb, "cannot check") || !strings.Contains(errb, "permission denied") {
		t.Errorf("no right to read: exit %d, %q, %q", code, out, errb)
	}
}

// A record holds the values of variables, and some are tokens. No output of a
// check holds one, whatever the refusal.
func TestLinkerCheckShowsNoValue(t *testing.T) {
	const mark = "MARKEDVALUE"
	members := `"env":{"TOKEN":"` + mark + `"},"args":["` + mark + `"],"workdir":"/` + mark + `"`
	records := map[string]string{
		"abcdefgh.json": `{"id":"abcdefgh","parent":"root","name":"a","no_run":true,` + members + `}`,
		"bcdefghi.json": `{"id":"bcdefghi","parent":"abcdefgh","inherits":true,` + members + `}`,
		"cdefghij.json": `{"id":"cdefghij","parent":"abcdefgh","name":"d","daemon":true,` + members + `}`,
		// Each does not parse, by a value that the decoder's error can quote.
		"defghijk.json": `{"id":"defghijk","env":"` + mark + `"}`,
		"efghijkl.json": `{"id":"efghijkl","env":{"TOKEN":123454321}}`,
		"fghijklm.json": `{"id":"fghijklm","args":["` + mark + `"` + mark,
	}
	root := func(own string) string { return `{"id":"root-realm","own":{` + own + `},` + members + `}` }
	for name, make := range map[string]func(state string){
		"no refusal":           func(state string) { writeRecordFile(t, state, "root-realm.json", root(``)) },
		"a path of the system": func(state string) { writeRecordFile(t, state, "root-realm.json", root(`"/sys/version":"./svc/x"`)) },
		"a root record with a wrong form": func(state string) {
			writeRecordFile(t, state, "root-realm.json", `{"id":"root-realm","images":"`+mark+`","env":{"T":123454321}}`)
		},
		"a record that cannot be read": func(state string) { os.Mkdir(filepath.Join(state, "ghijklmn.json"), 0o700) },
	} {
		env, state := hostDirs(t)
		for file, data := range records {
			writeRecordFile(t, state, file, data)
		}
		make(state)
		code, out, errb := checkAt(env)
		if all := out + errb; strings.Contains(all, mark) || strings.Contains(all, "123454321") {
			t.Errorf("%s: a value is in the output: %s", name, all)
		}
		if (code == 0) != (name == "no refusal" || name == "a root record with a wrong form") {
			t.Errorf("%s: exit %d, %q, %q", name, code, out, errb)
		}
	}
}

// An argument is a misuse of the command line, and no fault of sealab.
func TestLinkerCheckWithAnArgumentIsAMisuse(t *testing.T) {
	code, out, errb := checkAt(map[string]string{}, "extra")
	wantRefusal(t, "linker --check extra", code, out, errb, 2, "invalid_argument: linker --check takes no argument", "")
}

// The line of a check that cannot run holds names of files, which may hold a
// control character.
func TestLinkerCheckThatCannotRunPrintsNoControlCharacter(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	env, _ := hostDirs(t)
	state := filepath.Join(t.TempDir(), "a\x1b[2J\nb")
	if err := os.Mkdir(state, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(state, 0o700) })
	code, out, errb := checkAt(env, "--state", state)
	if code != 0 || out != "" || !strings.Contains(errb, "cannot check") || strings.Contains(errb, "\x1b") || strings.Count(errb, "\n") != 1 {
		t.Errorf("exit %d, %q, %q", code, out, errb)
	}
}

// The place that the command reads with no flag is that of the Linker's unit: a
// check of another place says nothing of the unit's Linker.
func TestLinkerCheckReadsTheDirectoryThatTheUnitNames(t *testing.T) {
	_, argv, _ := strings.Cut(sealab.LinkerUnit, "\nExec=linker ")
	argv, _, _ = strings.Cut(argv, "\n")
	home, run := t.TempDir(), t.TempDir()
	// %S is the user's state directory and %t the runtime directory.
	f, err := parseLinker(strings.Fields(strings.NewReplacer("%S", filepath.Join(home, ".local", "state"), "%t", run).Replace(argv)), io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"HOME": home}
	if err := os.MkdirAll(f.state, 0o700); err != nil {
		t.Fatal(err)
	}
	writeRecordFile(t, f.state, "root-realm.json", rootAtVersion)
	if code, out, errb := checkAt(env); code != 1 {
		t.Errorf("the check does not read %s: exit %d, %q, %q", f.state, code, out, errb)
	}
}
