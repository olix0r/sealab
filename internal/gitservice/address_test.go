package gitservice

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// keyed is the configuration of a service of remote with a key of SSH, whose
// file is no key: no test here reaches a server.
func keyed(t *testing.T, remote, address string) Config {
	t.Helper()
	needGit(t)
	dir := t.TempDir()
	for _, f := range []string{"key", KnownHosts} {
		if err := os.WriteFile(filepath.Join(dir, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return Config{
		Name: "git.test", Remote: remote, Address: address, Key: filepath.Join(dir, "key"),
		Copy: filepath.Join(dir, "copy.git"), Log: discardLog, Env: []string{"PATH=" + os.Getenv("PATH")},
	}
}

// sshCommand is the command that s gives to git for SSH.
func sshCommand(t *testing.T, s *Service) string {
	t.Helper()
	for _, kv := range s.env {
		if v, ok := strings.CutPrefix(kv, "GIT_SSH_COMMAND="); ok {
			return v
		}
	}
	t.Fatal("no GIT_SSH_COMMAND")
	return ""
}

func TestTheSSHCommandDialsTheAddress(t *testing.T) {
	for _, c := range []struct{ remote, alias string }{
		{"box:sealab.git", "box"},
		{"src@box:sealab.git", "box"},
		{"src@Box.example.org:a/b.git", "Box.example.org"},
		{"192.0.2.1:sealab.git", "192.0.2.1"},
		{"src@[2001:db8::1]:sealab.git", "2001:db8::1"},
		{"[2001:db8::1]:sealab.git", "2001:db8::1"},
		{"ssh://box/sealab.git", "box"},
		{"ssh://src@box/sealab.git", "box"},
		{"ssh://src@box:/sealab.git", "box"},
		{"ssh://src@box:22/sealab.git", "box"},
		{"ssh://src@box:022/sealab.git", "box"},
		{"ssh://box:2222/sealab.git", "[box]:2222"},
		{"ssh://src@box:2222/sealab.git", "[box]:2222"},
		{"ssh://src@[2001:db8::1]/sealab.git", "2001:db8::1"},
		{"ssh://src@[2001:db8::1]:2222/sealab.git", "[2001:db8::1]:2222"},
	} {
		cfg := keyed(t, c.remote, "")
		s, err := New(cfg)
		if err != nil {
			t.Fatalf("%s: %v", c.remote, err)
		}
		plain := "ssh -F /dev/null -i '" + cfg.Key + "' -o IdentitiesOnly=yes -o UserKnownHostsFile='" + filepath.Join(filepath.Dir(cfg.Key), KnownHosts) + "' -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes -o BatchMode=yes -o ConnectTimeout=30"
		if got := sshCommand(t, s); got != plain {
			t.Errorf("%s without an address:\n got %s\nwant %s", c.remote, got, plain)
		}
		cfg = keyed(t, c.remote, "host.sealab.internal")
		if s, err = New(cfg); err != nil {
			t.Fatalf("%s: %v", c.remote, err)
		}
		want := "ssh -F /dev/null -i '" + cfg.Key + "' -o IdentitiesOnly=yes -o UserKnownHostsFile='" + filepath.Join(filepath.Dir(cfg.Key), KnownHosts) + "' -o GlobalKnownHostsFile=/dev/null -o StrictHostKeyChecking=yes -o BatchMode=yes -o ConnectTimeout=30" +
			" -o 'HostName=host.sealab.internal' -o 'HostKeyAlias=" + c.alias + "'"
		if got := sshCommand(t, s); got != want {
			t.Errorf("%s with an address:\n got %s\nwant %s", c.remote, got, want)
		}
	}
}

// TestGitHandsSSHTheAddressAndThePortOfTheRemote runs git with a script in
// the place of ssh, which writes its arguments: the shell of git keeps each
// option whole, and git gives the port of the remote.
func TestGitHandsSSHTheAddressAndThePortOfTheRemote(t *testing.T) {
	cfg := keyed(t, "ssh://src@box:2222/sealab.git", "2001:db8::2")
	bin := t.TempDir()
	args := filepath.Join(bin, "args")
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >'"+args+"'\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg.Env = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH")}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gitRun(context.Background(), s.env, cfg.Copy, nil, "ls-remote", cfg.Remote); err == nil {
		t.Fatal("ls-remote passed with an ssh that fails")
	}
	b, err := os.ReadFile(args)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	for _, pair := range [][2]string{{"-o", "HostName=2001:db8::2"}, {"-o", "HostKeyAlias=[box]:2222"}, {"-p", "2222"}} {
		if i := slices.Index(got, pair[1]); i < 1 || got[i-1] != pair[0] {
			t.Errorf("ssh got no %s %s: %q", pair[0], pair[1], got)
		}
	}
}

// TestSSHReadsTheOptions asks the real ssh what it makes of the command.
func TestSSHReadsTheOptions(t *testing.T) {
	if _, err := exec.LookPath("ssh"); err != nil {
		t.Skip("ssh is missing")
	}
	for _, c := range []struct{ remote, args, alias, port string }{
		{"src@box:sealab.git", "src@box", "box", "22"},
		{"ssh://src@box:2222/sealab.git", "-p 2222 src@box", "[box]:2222", "2222"},
	} {
		s, err := New(keyed(t, c.remote, "host.sealab.internal"))
		if err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("sh", "-c", sshCommand(t, s)+" -G "+c.args).CombinedOutput()
		if err != nil {
			t.Fatalf("ssh -G: %v %s", err, out)
		}
		lines := strings.Split(string(out), "\n")
		for _, want := range []string{"hostname host.sealab.internal", "hostkeyalias " + c.alias, "port " + c.port} {
			if !slices.Contains(lines, want) {
				t.Errorf("%s: ssh -G has no line %q:\n%s", c.remote, want, out)
			}
		}
	}
}

func TestAnAddressThatTheServiceCannotDialIsRefused(t *testing.T) {
	refused := func(c Config, part string) {
		t.Helper()
		_, err := New(c)
		if err == nil || !strings.Contains(err.Error(), "--address") || !strings.Contains(err.Error(), part) {
			t.Errorf("remote %q, address %q: %v, want --address and %q", c.Remote, c.Address, err, part)
		}
		if _, err := os.Stat(c.Copy); err == nil {
			t.Errorf("remote %q, address %q: a copy was made", c.Remote, c.Address)
		}
	}
	for _, remote := range []string{
		"/srv/sealab.git", "sealab.git", "./a:b", "file:///srv/sealab.git", "https://box/sealab.git",
		"git://box/sealab.git", "sealab::git", "ssh://box",
	} {
		refused(keyed(t, remote, "host.sealab.internal"), "not over SSH")
	}
	for _, address := range []string{
		"a b", "a'b", "$(id)", "a;b", "a\nb", "-oProxyCommand=id", "a..b", "a-", ".", "host:22", "[::1]",
		"src@host", "%h", "a_b", "fe80::1%eth0", "::1%'", strings.Repeat("a.", 127) + "a",
	} {
		refused(keyed(t, "src@box:sealab.git", address), "no DNS name and no IP address")
	}
	for _, remote := range []string{
		"src@bo'x:sealab.git", "src@$(id):sealab.git", ":sealab.git", "src@:sealab.git",
		"ssh:///sealab.git", "ssh://bo%78/sealab.git", "ssh://box:a'b/sealab.git", "ssh://box:65536/sealab.git",
		"[box:2222]:sealab.git", "[fe80::1%';id;']:sealab.git",
	} {
		refused(keyed(t, remote, "host.sealab.internal"), "the remote")
	}
	c := keyed(t, "src@box:sealab.git", "host.sealab.internal")
	c.Key = ""
	refused(c, "--key")
	for _, address := range []string{"box", "host.sealab.internal", "a-1.example.org.", "192.0.2.1", "::1", "2001:db8::2"} {
		if _, err := New(keyed(t, "src@box:sealab.git", address)); err != nil {
			t.Errorf("%s: %v", address, err)
		}
	}
}
