package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// The commands that place a key, wherever a text gives them, run as written:
// the service reads the key that they place, and reads the new key after the
// second command, or the rename, runs again. A stand-in for
// systemd-ask-password writes the made-up key, so no terminal is needed and
// what the program shows is not checked here.
func TestTheCommandsThatPlaceAKeyServeTheService(t *testing.T) {
	bin := t.TempDir()
	stub := "#!/bin/sh\n[ \"$1\" = -n ] && printf %s \"$MADE_UP_KEY\"\n"
	if err := os.WriteFile(filepath.Join(bin, "systemd-ask-password"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	mkdir := regexp.MustCompile("install -d -m 700 (~/[^\\s`]+)")
	place := regexp.MustCompile("\\(umask 077; systemd-ask-password [^`\n]*")

	texts := map[string]string{}
	files, err := filepath.Glob("../../docs/reference/*.md")
	if err != nil || len(files) == 0 {
		t.Fatal(files, err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		texts[filepath.Base(file)] = string(data)
	}
	_, texts["sealab skill agent"], _ = run("skill", "agent")

	found := map[string]bool{}
	for name, text := range texts {
		for _, command := range place.FindAllString(text, -1) {
			found[name] = true
			_, file, _ := strings.Cut(command, "> ~/")
			file, _, _ = strings.Cut(file, ")")
			dir := filepath.Dir(file)
			var made string
			for _, m := range mkdir.FindAllStringSubmatch(text, -1) {
				if m[1] == "~/"+dir {
					made = m[0]
				}
			}
			if made == "" {
				t.Errorf("%s: no command makes the directory of %q", name, command)
				continue
			}
			home := t.TempDir()
			for _, key := range []string{"made-up-key-A", "made-up-key-B"} {
				cmd := exec.Command("sh", "-c", made+"\n"+command)
				cmd.Env = []string{"HOME=" + home, "PATH=" + bin + ":" + os.Getenv("PATH"), "MADE_UP_KEY=" + key}
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("%s: %q: %v: %s", name, command, err, out)
				}
				got, err := service.ReadKey(filepath.Join(home, dir, "key"))
				if err != nil || string(got) != key {
					t.Errorf("%s: after %q the service reads %q, %v; want %q", name, command, got, err, key)
				}
			}
		}
	}
	for _, name := range []string{"install.md", "inference.md", "sealab skill agent"} {
		if !found[name] {
			t.Errorf("%s gives no command that places a key", name)
		}
	}
}

// An agent of the host leaves the key to its user: a key that passes through a
// conversation is in the logs of that conversation.
func TestTheGuideLeavesTheKeyToTheUser(t *testing.T) {
	_, topic, _ := run("skill", "agent")
	for _, s := range []string{
		"give your user this command to run in a terminal of their own",
		"Never ask for a key, and never read its file: a key in a conversation is in its logs.",
	} {
		if !strings.Contains(topic, s) {
			t.Errorf("the topic agent does not say %q", s)
		}
	}
}
