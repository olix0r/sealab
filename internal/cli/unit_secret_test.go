package cli

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The Linker's unit decrypts the key of the store before its start, where the
// Linker reads it. The step asks nothing of a host with no store, it can fail,
// and no key of an earlier start stays after it. No memory of the unit goes to
// swap. It runs each program by its path, which the install rewrites: a user
// unit of NixOS has another PATH.
func TestTheLinkersUnitDecryptsTheKeyOfTheStoreBeforeItsStart(t *testing.T) {
	data, err := os.ReadFile("../../units/sealab-linker.container")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	if !slices.Contains(lines, "MemorySwapMax=0") {
		t.Error("the unit lacks MemorySwapMax=0")
	}
	dir := t.TempDir()
	specifiers := strings.NewReplacer("%t", dir+"/run", "%S", dir+"/state")
	var argv, step []string
	for _, line := range lines {
		if value, ok := strings.CutPrefix(line, "Exec="); ok {
			argv = shellWords(t, specifiers.Replace(value))
		}
		// "-" has systemd go on when the step fails.
		if value, ok := strings.CutPrefix(line, "ExecStartPre=-"); ok && strings.Contains(value, "systemd-creds") {
			// systemd reads $$ as $.
			step = shellWords(t, specifiers.Replace(strings.ReplaceAll(value, "$$", "$")))
		}
	}
	f, err := parseLinker(argv[1:], io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if f.secretKey == "" || len(step) == 0 {
		t.Fatalf("the unit gives the Linker the key %q by the step %q", f.secretKey, step)
	}
	mount := "Volume=%t/sealab/key:%t/sealab/key:ro"
	if filepath.Dir(f.secretKey) != dir+"/run/sealab/key" || !slices.Contains(lines, mount) {
		t.Errorf("the key %s is not below the mount %s", f.secretKey, mount)
	}
	bin := t.TempDir()
	ran := filepath.Join(bin, "ran")
	// The stand-ins are at their paths in the place of /usr/bin, and the step
	// has no PATH that finds another.
	for _, program := range []string{"rm", "timeout"} {
		real, err := exec.LookPath(program)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(real, filepath.Join(bin, program)); err != nil {
			t.Fatal(err)
		}
	}
	path := "PATH=" + os.Getenv("PATH") + "\n"
	creds := "#!/bin/sh\n" + path + "echo \"$@\" >>" + ran + "\n[ \"$(cat \"$4\")\" = good ] || exit 1\necho key >\"$5\"\n"
	if err := os.WriteFile(filepath.Join(bin, "systemd-creds"), []byte(creds), 0o755); err != nil {
		t.Fatal(err)
	}
	sealed := filepath.Join(f.state, "secrets", "key")
	for _, d := range []string{filepath.Dir(sealed), filepath.Dir(f.secretKey)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The step bounds systemd-creds, so that one that hangs does not use the
	// time that systemd gives the start of the unit.
	bound := slices.IndexFunc(step, func(w string) bool { return strings.Contains(w, "/usr/bin/timeout 20 /usr/bin/systemd-creds ") })
	if bound < 0 {
		t.Fatalf("the step does not run systemd-creds under timeout 20, each by its path: %q", step)
	}
	step[bound] = strings.Replace(step[bound], "timeout 20 ", "timeout 1 ", 1)
	step[bound] = strings.ReplaceAll(step[bound], "/usr/bin/", bin+"/")
	run := func() error {
		cmd := exec.Command(step[0], step[1:]...)
		cmd.Env = []string{"PATH=/nonexistent"}
		return cmd.Run()
	}
	// A key of an earlier start, and no store.
	os.WriteFile(f.secretKey, []byte("old"), 0o600)
	if err := run(); err != nil {
		t.Fatalf("with no store: %v", err)
	}
	if _, err := os.Lstat(f.secretKey); err == nil {
		t.Error("with no store, the key of an earlier start stays")
	}
	if _, err := os.Lstat(ran); err == nil {
		t.Error("with no store, the step runs systemd-creds")
	}
	os.WriteFile(sealed, []byte("good"), 0o600)
	if err := run(); err != nil {
		t.Fatalf("with a store: %v", err)
	}
	if got, err := os.ReadFile(f.secretKey); err != nil || string(got) != "key\n" {
		t.Errorf("the key is %q, %v", got, err)
	}
	if got, _ := os.ReadFile(ran); string(got) != "decrypt --user --name=sealab-store "+sealed+" "+f.secretKey+"\n" {
		t.Errorf("systemd-creds ran with %q", got)
	}
	if err := os.WriteFile(filepath.Join(bin, "systemd-creds"), []byte("#!/bin/sh\n"+path+"exec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if start := time.Now(); run() == nil || time.Since(start) > 10*time.Second {
		t.Errorf("a systemd-creds that hangs: the step ends after %v", time.Since(start))
	}
	if err := os.WriteFile(filepath.Join(bin, "systemd-creds"), []byte(creds), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(sealed, []byte("bad"), 0o600)
	if err := run(); err == nil {
		t.Error("the step of a key that does not open does not fail")
	}
	if _, err := os.Lstat(f.secretKey); err == nil {
		t.Error("with a key that does not open, the key of an earlier start stays")
	}
}
