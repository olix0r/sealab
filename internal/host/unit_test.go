package host

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func lines(text string) []string { return strings.Split(text, "\n") }

func mustUnit(t *testing.T, u UnitSpec) string {
	t.Helper()
	text, err := Unit(u)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func TestTheUnitCarriesTheHardeningAndTheConvention(t *testing.T) {
	text := mustUnit(t, UnitSpec{
		Name:    "main.anthropic",
		Image:   "localhost/sealab-svc-anthropic:dev",
		Secret:  "/home/u/.config/sealab/secrets/main.anthropic",
		Network: true,
		Args:    []string{"--kind", "key", "--insecure-upstream", "http://host.containers.internal:18080", "--max-calls=32"},
	})
	for _, line := range []string{
		"[Unit]",
		"Description=sealab service main.anthropic",
		"StartLimitIntervalSec=0",
		"[Container]",
		"ContainerName=sealab-svc-main.anthropic",
		"Image=localhost/sealab-svc-anthropic:dev",
		"Exec=--name main.anthropic --socket %t/sealab/services/main.anthropic/service.sock --key /run/sealab/secret/key --kind key --insecure-upstream http://host.containers.internal:18080 --max-calls=32",
		"Volume=%t/sealab/services/main.anthropic:%t/sealab/services/main.anthropic",
		"Volume=/home/u/.config/sealab/secrets/main.anthropic:/run/sealab/secret:ro",
		"Volume=/etc/ssl/certs/ca-certificates.crt:/etc/ssl/certs/ca-certificates.crt:ro",
		"ReadOnly=true",
		"DropCapability=all",
		"NoNewPrivileges=true",
		"Pull=never",
		"[Service]",
		"ExecStartPre=/usr/bin/mkdir -p -m 0700 %t/sealab/services",
		"ExecStartPre=/usr/bin/mkdir -p -m 0700 %t/sealab/services/main.anthropic",
		"Restart=always",
		"RestartSec=1s",
		"RestartSteps=5",
		"RestartMaxDelaySec=60s",
		"[Install]",
		"WantedBy=default.target",
	} {
		if !slices.Contains(lines(text), line) {
			t.Errorf("the unit lacks the line %q:\n%s", line, text)
		}
	}
	if strings.Contains(text, "Network=") || strings.Contains(text, "Environment=") {
		t.Errorf("a unit with a network sets one, or sets a variable:\n%s", text)
	}
}

// With no secret and no network the unit mounts no secret and no bundle of
// certificates, passes no --key, and has no network.
func TestAUnitWithNoSecretAndNoNetwork(t *testing.T) {
	text := mustUnit(t, UnitSpec{Name: "a", Image: "localhost/a:dev"})
	if !slices.Contains(lines(text), "Exec=--name a --socket %t/sealab/services/a/service.sock") || !slices.Contains(lines(text), "Network=none") {
		t.Fatalf("the unit:\n%s", text)
	}
	for _, not := range []string{"--key", SecretMount, "ca-certificates"} {
		if strings.Contains(text, not) {
			t.Errorf("the unit names %s:\n%s", not, text)
		}
	}
	for _, line := range []string{"ReadOnly=true", "DropCapability=all", "NoNewPrivileges=true", "Pull=never", "Volume=%t/sealab/services/a:%t/sealab/services/a"} {
		if !slices.Contains(lines(text), line) {
			t.Errorf("the unit lacks the line %q", line)
		}
	}
}

// podman makes the unit's network at the start from the host's routes of that
// moment, so a unit with a network waits for a default route after it makes
// its directories. A unit with no network or the host's network does not.
func TestAUnitWithANetworkWaitsForADefaultRoute(t *testing.T) {
	const wait = "ExecStartPre=/bin/sh -c 'until ip -4 route show default | grep -q . || ip -6 route show default | grep -q .; do sleep 1; done'"
	text := mustUnit(t, UnitSpec{Name: "a", Image: "localhost/a:dev", Network: true})
	got := lines(text)
	at := slices.Index(got, wait)
	mkdir := slices.Index(got, "ExecStartPre=/usr/bin/mkdir -p -m 0700 %t/sealab/services/a")
	if at < 0 || mkdir < 0 || at < mkdir {
		t.Errorf("the unit does not hold the wait after the mkdir lines:\n%s", text)
	}
	for _, u := range []UnitSpec{
		{Name: "a", Image: "localhost/a:dev"},
		{Name: "a", Image: "localhost/a:dev", HostNetwork: true},
	} {
		if text := mustUnit(t, u); strings.Contains(text, "route") {
			t.Errorf("a unit with no network of podman's waits for a route:\n%s", text)
		}
	}
}

// No value reaches the unit that could add a directive, a second argument or
// an expansion of systemd's, and no refusal shows the value: an argument can
// be a key that was pasted in the wrong place.
func TestUnitRefusesAValueThatAUnitCannotCarry(t *testing.T) {
	good := UnitSpec{Name: "a", Image: "localhost/a:dev", Secret: "/s/a"}
	const pasted = "sk-ant-api03-pasted"
	cases := map[string]func(*UnitSpec){
		"a name of the system's":         func(u *UnitSpec) { u.Name = "sealab.runner.Write" },
		"a name that starts with sealab": func(u *UnitSpec) { u.Name = "SeaLab.x" },
		"a name that is too long":        func(u *UnitSpec) { u.Name = strings.Repeat("a", MaxNameLength+1) },
		"a name with a newline":          func(u *UnitSpec) { u.Name = "a\nExec=x" },
		"no image":                       func(u *UnitSpec) { u.Image = "" },
		"a short image":                  func(u *UnitSpec) { u.Image = "ubuntu" },
		"an image with a newline":        func(u *UnitSpec) { u.Image = "localhost/a:dev\nPodmanArgs=--privileged" },
		"an image with a space":          func(u *UnitSpec) { u.Image = "localhost/a:dev --privileged" },
		"a relative secret":              func(u *UnitSpec) { u.Secret = "s/a" },
		"a secret with a colon":          func(u *UnitSpec) { u.Secret = "/s/a:/etc:rw" },
		"a secret with a space":          func(u *UnitSpec) { u.Secret = "/my secrets/a" },
		"a secret with a specifier":      func(u *UnitSpec) { u.Secret = "/s/%h" },
		"a secret that is not clean":     func(u *UnitSpec) { u.Secret = "/s/../etc" },
		"a secret with a newline":        func(u *UnitSpec) { u.Secret = "/s/a\nPodmanArgs=--privileged" },
		"a relative data":                func(u *UnitSpec) { u.Data = "models" },
		"a data with a colon":            func(u *UnitSpec) { u.Data = "/srv/m:/etc:rw" },
		"an empty argument":              func(u *UnitSpec) { u.Args = []string{"--ok", ""} },
	}
	for _, arg := range []string{
		"two words", "a\nPodmanArgs=--privileged", "%h", "$HOME", "${HOME}", `"q"`, "'q'", `a\b`, "a;b", ";", "a\tb", "a#b", "~",
		strings.Repeat("a", maxArg+1),
		"--name", "-name", "--name=x", "--socket", "--socket=/x", "-socket=/x", "--key", "--key=/x", "-key",
	} {
		if strings.HasPrefix(arg, "-") {
			cases["the flag "+arg] = func(u *UnitSpec) { u.Args = []string{"--ok", arg, pasted} }
		} else {
			cases["the argument "+arg] = func(u *UnitSpec) { u.Args = []string{"--ok", pasted + arg} }
		}
	}
	for name, change := range cases {
		u := good
		u.Args = slices.Clone(good.Args)
		change(&u)
		text, err := Unit(u)
		if err == nil {
			t.Errorf("%s: the unit is\n%s", name, text)
			continue
		}
		if strings.Contains(err.Error(), pasted) || strings.Contains(err.Error(), "sk-ant") {
			t.Errorf("%s: the refusal shows the value: %v", name, err)
		}
	}
	if _, err := Unit(good); err != nil {
		t.Fatal(err)
	}
}

// Quadlet reads the printed unit, and the program's arguments reach podman
// unchanged. The generator only prints: it reads the directory that the test
// names and no unit of the host.
func TestQuadletReadsTheUnitAndPassesTheArgumentsUnchanged(t *testing.T) {
	quadlet := "/usr/libexec/podman/quadlet"
	if _, err := os.Stat(quadlet); err != nil {
		t.Skipf("no Quadlet here: %v", err)
	}
	dir := t.TempDir()
	args := []string{"--kind", "token", "--insecure-upstream", "http://host.containers.internal:18080", "--max-calls=32", "a,b", "x@y+z"}
	text := mustUnit(t, UnitSpec{Name: "dpx.try", Image: "localhost/dpx-try-a:dev", Secret: "/s/dpx.try", Network: true, Args: args})
	if err := os.WriteFile(filepath.Join(dir, UnitFile("dpx.try")), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(quadlet, "-dryrun", "-user")
	cmd.Env = append(os.Environ(), "QUADLET_UNIT_DIRS="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("quadlet: %v\n%s", err, out)
	}
	got := string(out)
	want := "localhost/dpx-try-a:dev --name dpx.try --socket %t/sealab/services/dpx.try/service.sock --key /run/sealab/secret/key " + strings.Join(args, " ")
	var exec string
	for _, l := range lines(got) {
		if strings.HasPrefix(l, "ExecStart=") {
			exec = l
		}
	}
	if !strings.HasSuffix(exec, " "+want) {
		t.Fatalf("the ExecStart is\n%s\nwant it to end in\n%s\nQuadlet printed:\n%s", exec, want, got)
	}
	for _, flag := range []string{"--pull never", "--read-only", "--cap-drop all", "--security-opt=no-new-privileges", "-v /s/dpx.try:/run/sealab/secret:ro"} {
		if !strings.Contains(exec, flag) {
			t.Errorf("the ExecStart lacks %s:\n%s", flag, exec)
		}
	}
	for _, line := range []string{"Restart=always", "RestartSteps=5", "RestartMaxDelaySec=60s", "StartLimitIntervalSec=0",
		"ExecStartPre=/bin/sh -c 'until ip -4 route show default | grep -q . || ip -6 route show default | grep -q .; do sleep 1; done'"} {
		if !slices.Contains(lines(got), line) {
			t.Errorf("the service lacks %s:\n%s", line, got)
		}
	}
}

// A unit with the host's network has Network=host and the bundle of
// certificates, and a unit with a state gives the program a directory of its
// own on the disk, at the same path, which it makes before each start.
func TestAUnitWithTheHostsNetworkAndAState(t *testing.T) {
	text := mustUnit(t, UnitSpec{
		Name:        "git.sealab",
		Image:       "localhost/sealab-svc-git:dev",
		Secret:      "/home/u/.config/sealab/secrets/git.sealab",
		HostNetwork: true,
		State:       true,
		Args:        []string{"--remote", "src@localhost:sealab.git", "--allow", "refs/heads/dev/*"},
	})
	for _, line := range []string{
		"Exec=--name git.sealab --socket %t/sealab/services/git.sealab/service.sock --key /run/sealab/secret/key --state %S/sealab/services/git.sealab --remote src@localhost:sealab.git --allow refs/heads/dev/*",
		"Network=host",
		"Volume=/etc/ssl/certs/ca-certificates.crt:/etc/ssl/certs/ca-certificates.crt:ro",
		"Volume=%S/sealab/services/git.sealab:%S/sealab/services/git.sealab",
		"ExecStartPre=/usr/bin/mkdir -p -m 0700 %S/sealab/services",
		"ExecStartPre=/usr/bin/mkdir -p -m 0700 %S/sealab/services/git.sealab",
	} {
		if !slices.Contains(lines(text), line) {
			t.Errorf("the unit lacks the line %q:\n%s", line, text)
		}
	}
	if strings.Contains(text, "Network=none") {
		t.Errorf("a unit with the host's network has none:\n%s", text)
	}
	plain := mustUnit(t, UnitSpec{Name: "a", Image: "localhost/a:dev"})
	if strings.Contains(plain, "%S") || strings.Contains(plain, "--state") {
		t.Errorf("a unit with no state names one:\n%s", plain)
	}
	if _, err := Unit(UnitSpec{Name: "a", Image: "localhost/a:dev", Network: true, HostNetwork: true}); err == nil {
		t.Error("a unit takes both networks")
	}
	for _, arg := range []string{"--state", "--state=/x", "-state"} {
		if _, err := Unit(UnitSpec{Name: "a", Image: "localhost/a:dev", State: true, Args: []string{arg}}); err == nil {
			t.Errorf("the program's argument %s passes", arg)
		}
	}
}

// A GPU's start hooks write into the root, so a unit with a GPU has a
// writable root. A data directory is mounted read-only.
func TestAUnitWithAGPUAndADataDirectory(t *testing.T) {
	text := mustUnit(t, UnitSpec{Name: "llama", Image: "localhost/sealab-svc-llama:dev", GPU: true, Data: "/srv/models"})
	for _, line := range []string{
		"AddDevice=nvidia.com/gpu=all",
		"Volume=/srv/models:/run/sealab/data:ro",
		"DropCapability=all",
		"NoNewPrivileges=true",
	} {
		if !slices.Contains(lines(text), line) {
			t.Errorf("the unit lacks the line %q:\n%s", line, text)
		}
	}
	if strings.Contains(text, "ReadOnly=true") {
		t.Errorf("a unit with a GPU has a read-only root:\n%s", text)
	}
	plain := mustUnit(t, UnitSpec{Name: "a", Image: "localhost/a:dev"})
	if strings.Contains(plain, "AddDevice") || strings.Contains(plain, DataMount) || !strings.Contains(plain, "ReadOnly=true") {
		t.Errorf("a unit with no GPU and no data is not as before:\n%s", plain)
	}
}

// The unit puts the program's arguments right after its own flags, so a
// second -- reaches the program, and a flag such as --model passes.
func TestASecondSeparatorAndAFlagReachTheProgram(t *testing.T) {
	text := mustUnit(t, UnitSpec{Name: "llama", Image: "localhost/sealab-svc-llama:dev", GPU: true, Data: "/srv/models",
		Args: []string{"--", "--model", "/run/sealab/data/m.gguf"}})
	want := "Exec=--name llama --socket %t/sealab/services/llama/service.sock -- --model /run/sealab/data/m.gguf"
	if !slices.Contains(lines(text), want) {
		t.Errorf("the unit lacks the line %q:\n%s", want, text)
	}
}

// Quadlet makes the host's network and the state's directory flags of
// podman, and passes a pattern with * unchanged.
func TestQuadletReadsTheHostsNetworkAndTheState(t *testing.T) {
	quadlet := "/usr/libexec/podman/quadlet"
	if _, err := os.Stat(quadlet); err != nil {
		t.Skipf("no Quadlet here: %v", err)
	}
	dir := t.TempDir()
	text := mustUnit(t, UnitSpec{Name: "dpx.git", Image: "localhost/dpx-git:dev", HostNetwork: true, State: true, Args: []string{"--allow", "refs/heads/a/*"}})
	if err := os.WriteFile(filepath.Join(dir, UnitFile("dpx.git")), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(quadlet, "-dryrun", "-user")
	cmd.Env = append(os.Environ(), "QUADLET_UNIT_DIRS="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("quadlet: %v\n%s", err, out)
	}
	var exec string
	for _, l := range lines(string(out)) {
		if strings.HasPrefix(l, "ExecStart=") {
			exec = l
		}
	}
	for _, want := range []string{"--network host", "-v %S/sealab/services/dpx.git:%S/sealab/services/dpx.git", " --state %S/sealab/services/dpx.git --allow refs/heads/a/*"} {
		if !strings.Contains(exec, want) {
			t.Errorf("the ExecStart lacks %q:\n%s", want, exec)
		}
	}
}

func TestTheUnitOfTheOpenAIServiceHasNoFlagOfAnotherProvider(t *testing.T) {
	text := mustUnit(t, UnitSpec{
		Name:    "main.openai",
		Image:   "localhost/sealab-svc-openai:dev",
		Secret:  "/home/u/.config/sealab/secrets/main.openai",
		Network: true,
	})
	for _, line := range []string{
		"Image=localhost/sealab-svc-openai:dev",
		"Exec=--name main.openai --socket %t/sealab/services/main.openai/service.sock --key /run/sealab/secret/key",
		"Volume=/home/u/.config/sealab/secrets/main.openai:/run/sealab/secret:ro",
	} {
		if !slices.Contains(lines(text), line) {
			t.Errorf("the unit lacks the line %q:\n%s", line, text)
		}
	}
}

func TestAKeyAfterTheSeparatorNamesOneFileBelowTheSecretsMount(t *testing.T) {
	spec := func(args ...string) UnitSpec {
		return UnitSpec{Name: "main.openai", Image: "localhost/sealab-svc-openai:dev", Secret: "/s/main.openai", Network: true, Args: args}
	}
	for name, c := range map[string]struct {
		args []string
		exec string
	}{
		"two words":          {[]string{"--key", "/run/sealab/secret/auth.json", "--kind", "account"}, "--key /run/sealab/secret/auth.json --kind account"},
		"one word":           {[]string{"--key=/run/sealab/secret/auth.json", "--kind", "account"}, "--key /run/sealab/secret/auth.json --kind account"},
		"a single dash":      {[]string{"-key", "/run/sealab/secret/auth.json"}, "--key /run/sealab/secret/auth.json"},
		"after another flag": {[]string{"--kind", "account", "--key", "/run/sealab/secret/auth.json"}, "--kind account"},
	} {
		text := mustUnit(t, spec(c.args...))
		var exec string
		for _, l := range lines(text) {
			if strings.HasPrefix(l, "Exec=") {
				exec = l
			}
		}
		if strings.Count(exec, "--key") != 1 || !strings.Contains(exec, c.exec) || !strings.Contains(exec, "--key /run/sealab/secret/auth.json") {
			t.Errorf("%s: the line is %q, want one --key with auth.json and %q", name, exec, c.exec)
		}
	}
	for name, args := range map[string][]string{
		"a file of another directory": {"--key", "/etc/auth.json"},
		"a file below a directory":    {"--key", "/run/sealab/secret/d/auth.json"},
		"the mount itself":            {"--key", "/run/sealab/secret"},
		"the mount with a slash":      {"--key", "/run/sealab/secret/"},
		"a path that leaves":          {"--key", "/run/sealab/secret/../auth.json"},
		"a dot":                       {"--key", "/run/sealab/secret/."},
		"a relative path":             {"--key", "auth.json"},
		"no value":                    {"--key"},
		"a value that is a flag":      {"--key", "--kind", "account"},
		"a second key":                {"--key", "/run/sealab/secret/a.json", "--key=/run/sealab/secret/b.json"},
		"a systemd expansion":         {"--key", "/run/sealab/secret/a%t"},
		"a shell expansion":           {"--key", "/run/sealab/secret/$HOME"},
		"a value of white space":      {"--key", "/run/sealab/secret/a b"},
	} {
		_, err := Unit(spec(args...))
		if err == nil {
			t.Errorf("%s: the unit is made", name)
			continue
		}
		if strings.Contains(err.Error(), "auth.json") || len(err.Error()) < 20 {
			t.Errorf("%s: the refusal is %q: it must say why and not show the value", name, err)
		}
	}
	// A unit with no secret mounts no directory, so a file below it has no place.
	u := spec("--key", "/run/sealab/secret/auth.json")
	u.Secret = ""
	if _, err := Unit(u); err == nil {
		t.Error("a unit with no secret takes --key")
	}
}

func TestARefusalOfKeyNamesThePlaceOfTheFlag(t *testing.T) {
	const f = "/run/sealab/secret/a.json"
	for name, c := range map[string]struct {
		args   []string
		secret bool
		want   string
	}{
		"a second key, two words":     {[]string{"--kind", "account", "--kind", "x", "--key", f, "--key", f}, true, "argument 7 is the flag --key"},
		"a second key, one word":      {[]string{"--kind", "account", "--kind", "x", "--key", f, "--key=" + f}, true, "argument 7 is the flag --key"},
		"a second key after a word":   {[]string{"--key", f, "--key", f}, true, "argument 3 is the flag --key"},
		"no secret, two words":        {[]string{"--key", f}, false, "argument 1 is the flag --key"},
		"no secret, one word":         {[]string{"--key=" + f}, false, "argument 1 is the flag --key"},
		"no secret, after a flag":     {[]string{"--kind", "x", "--key", f}, false, "argument 3 is the flag --key"},
		"no secret, after a flag, 1w": {[]string{"--kind", "x", "--key=" + f}, false, "argument 3 is the flag --key"},
	} {
		u := UnitSpec{Name: "main.openai", Image: "localhost/sealab-svc-openai:dev", Network: true, Args: c.args}
		if c.secret {
			u.Secret = "/s/main.openai"
		}
		_, err := Unit(u)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: the refusal is %v, want it to say %q", name, err, c.want)
		}
	}
}

// A program that serves a second name has the directory of that name too:
// the unit makes it and mounts it, as it does the service's own, so that the
// Linker finds the second socket where it finds every socket. The unit
// passes the program no flag for it: the program's own arguments name it.
func TestAUnitOfAProgramThatServesASecondName(t *testing.T) {
	text := mustUnit(t, UnitSpec{
		Name:  "main.telemetry",
		Also:  "main.telemetry_read",
		Image: "localhost/sealab-svc-telemetry:dev",
		State: true,
		Args:  []string{"--read-name", "main.telemetry_read"},
	})
	for _, line := range []string{
		"Exec=--name main.telemetry --socket %t/sealab/services/main.telemetry/service.sock --state %S/sealab/services/main.telemetry --read-name main.telemetry_read",
		"Volume=%t/sealab/services/main.telemetry:%t/sealab/services/main.telemetry",
		"Volume=%t/sealab/services/main.telemetry_read:%t/sealab/services/main.telemetry_read",
		"ExecStartPre=/usr/bin/mkdir -p -m 0700 %t/sealab/services/main.telemetry",
		"ExecStartPre=/usr/bin/mkdir -p -m 0700 %t/sealab/services/main.telemetry_read",
		"Network=none",
		"ReadOnly=true",
	} {
		if !slices.Contains(lines(text), line) {
			t.Errorf("the unit lacks the line %q:\n%s", line, text)
		}
	}
	// The unit has one name: the second name names no unit and no container.
	if !slices.Contains(lines(text), "ContainerName=sealab-svc-main.telemetry") || strings.Contains(text, "sealab-svc-main.telemetry_read") {
		t.Errorf("the unit's container is not that of its first name alone:\n%s", text)
	}
	plain := mustUnit(t, UnitSpec{Name: "a", Image: "localhost/a:dev"})
	if n := strings.Count(plain, "Volume=%t/"); n != 1 {
		t.Errorf("a unit with one name mounts %d directories of services:\n%s", n, plain)
	}
	for what, also := range map[string]string{
		"the same name":             "a",
		"no name of a service":      "a b",
		"a name of the system":      "sealab.realm",
		"a name with a directive":   "b\nVolume=/:/host",
		"a name that is a path":     "../b",
		"a name with an expansion":  "%t",
		"a name that is too long":   strings.Repeat("b", 300),
		"a name that ends in a dot": "b.",
	} {
		if _, err := Unit(UnitSpec{Name: "a", Also: also, Image: "localhost/a:dev"}); err == nil {
			t.Errorf("a unit takes %s as its second name", what)
		} else if strings.Contains(err.Error(), "Volume=") {
			t.Errorf("the refusal of %s shows the value: %v", what, err)
		}
	}
}

func TestQuadletReadsTheSecondName(t *testing.T) {
	quadlet := "/usr/libexec/podman/quadlet"
	if _, err := os.Stat(quadlet); err != nil {
		t.Skipf("no Quadlet here: %v", err)
	}
	dir := t.TempDir()
	text := mustUnit(t, UnitSpec{Name: "main.telemetry", Also: "main.telemetry_read", Image: "localhost/sealab-svc-telemetry:dev", State: true, Args: []string{"--read-name", "main.telemetry_read"}})
	if err := os.WriteFile(filepath.Join(dir, UnitFile("main.telemetry")), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(quadlet, "-dryrun", "-user")
	cmd.Env = append(os.Environ(), "QUADLET_UNIT_DIRS="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("quadlet: %v\n%s", err, out)
	}
	var exec string
	for _, l := range lines(string(out)) {
		if strings.HasPrefix(l, "ExecStart=") {
			exec = l
		}
	}
	for _, want := range []string{
		"-v %t/sealab/services/main.telemetry:%t/sealab/services/main.telemetry ",
		"-v %t/sealab/services/main.telemetry_read:%t/sealab/services/main.telemetry_read ",
		"-v %S/sealab/services/main.telemetry:%S/sealab/services/main.telemetry ",
		"--read-only", "--network none",
		" --state %S/sealab/services/main.telemetry --read-name main.telemetry_read",
	} {
		if !strings.Contains(exec, want) {
			t.Errorf("the ExecStart lacks %q:\n%s", want, exec)
		}
	}
}

// A second name adds lines to a unit and changes none: the unit without it
// is the unit with it, less each line that names the second name or says
// "second name".
func TestASecondNameAddsLinesAndChangesNone(t *testing.T) {
	spec := UnitSpec{Name: "main.telemetry", Image: "localhost/sealab-svc-telemetry:dev", State: true, Args: []string{"--max-bytes", "1000"}}
	plain := mustUnit(t, spec)
	spec.Also = "main.also"
	var kept []string
	for _, line := range strings.SplitAfter(mustUnit(t, spec), "\n") {
		if !strings.Contains(line, "main.also") && !strings.Contains(line, "second name") {
			kept = append(kept, line)
		}
	}
	if got := strings.Join(kept, ""); got != plain {
		t.Fatalf("the unit with a second name, less the lines that name it, is\n%s\nwant the unit without it:\n%s", got, plain)
	}
}

// The telemetry service has a name of the system's, and it has a unit as any
// service of the host has. No other name of the system's has one.
func TestTheTelemetryServiceHasAUnitUnderItsNameOfTheSystems(t *testing.T) {
	text := mustUnit(t, UnitSpec{Name: TelemetryWriteName, Also: "telemetry_read", Image: "localhost/sealab-svc-telemetry:dev", State: true})
	for _, line := range []string{
		"ContainerName=sealab-svc-" + TelemetryWriteName,
		"Volume=%t/sealab/services/" + TelemetryWriteName + ":%t/sealab/services/" + TelemetryWriteName,
		"Volume=%t/sealab/services/telemetry_read:%t/sealab/services/telemetry_read",
	} {
		if !slices.Contains(lines(text), line) {
			t.Errorf("the unit lacks the line %q:\n%s", line, text)
		}
	}
	for _, name := range []string{"sealab.realm", "sealab.telemetry.Read", "Sealab.telemetry"} {
		if _, err := Unit(UnitSpec{Name: name, Image: "localhost/a:dev"}); err == nil {
			t.Errorf("%s has a unit", name)
		}
		if _, err := Unit(UnitSpec{Name: "a", Also: name, Image: "localhost/a:dev"}); err == nil {
			t.Errorf("%s is the second name of a unit", name)
		}
	}
}

// The name of the telemetry service is a service name, so it is the second
// name of a unit too. The operator alone writes a unit, and "sealab host
// unit" keeps no two units apart on any name.
func TestTheTelemetryNameIsTheSecondNameOfAUnitToo(t *testing.T) {
	text := mustUnit(t, UnitSpec{Name: "telemetry_read", Also: TelemetryWriteName, Image: "localhost/sealab-svc-telemetry:dev"})
	if line := "Volume=%t/sealab/services/" + TelemetryWriteName + ":%t/sealab/services/" + TelemetryWriteName; !slices.Contains(lines(text), line) {
		t.Errorf("the unit lacks the line %q:\n%s", line, text)
	}
}

// A unit that serves the intake and the read half of the telemetry service
// has the system's two names.
func TestAUnitServesBothNamesOfTheTelemetryService(t *testing.T) {
	text := mustUnit(t, UnitSpec{Name: TelemetryWriteName, Also: TelemetryReadName, Image: "localhost/sealab-svc-telemetry:dev", State: true, Args: []string{"--read-name", TelemetryReadName}})
	for _, line := range []string{
		"Volume=%t/sealab/services/" + TelemetryWriteName + ":%t/sealab/services/" + TelemetryWriteName,
		"Volume=%t/sealab/services/" + TelemetryReadName + ":%t/sealab/services/" + TelemetryReadName,
		"ExecStartPre=/usr/bin/mkdir -p -m 0700 %t/sealab/services/" + TelemetryReadName,
	} {
		if !slices.Contains(lines(text), line) {
			t.Errorf("the unit lacks the line %q:\n%s", line, text)
		}
	}
}

// TestTheUnitOfTheLabelServiceGivesTheKeyAndTheStateAndNoNetwork holds the
// unit that docs/reference/label.md, "The image and the unit", prints for a
// service without --appeals: the label service needs no option of its own.
func TestTheUnitOfTheLabelServiceGivesTheKeyAndTheStateAndNoNetwork(t *testing.T) {
	text := mustUnit(t, UnitSpec{
		Name:   "bsky.label",
		Image:  "localhost/sealab-svc-label:dev",
		Secret: "/home/u/.config/sealab/secrets/bsky.label",
		State:  true,
		Args:   []string{"--did", "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa", "--value", "spam"},
	})
	for _, want := range []string{
		"--key /run/sealab/secret/key", "--state %S/sealab/services/bsky.label", "--did did:plc:aaaaaaaaaaaaaaaaaaaaaaaa --value spam",
		"Network=none", "Volume=%S/sealab/services/bsky.label:%S/sealab/services/bsky.label",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the unit lacks %q:\n%s", want, text)
		}
	}
}

// A program that calls another service of the host has the directory of that
// service, read-only, and the unit makes it, so that neither unit waits for
// the other at a boot. The unit gives no network and no flag for it.
func TestAUnitOfAProgramThatCallsAService(t *testing.T) {
	// The unit that docs/reference/label.md, "The image and the unit", prints
	// for a label service with --appeals.
	text := mustUnit(t, UnitSpec{
		Name:   "bsky.label",
		Calls:  "bsky.read",
		Image:  "localhost/sealab-svc-label:dev",
		Secret: "/home/u/.config/sealab/secrets/bsky.label",
		State:  true,
		Args:   []string{"--did", "did:plc:aaaaaaaaaaaaaaaaaaaaaaaa", "--value", "spam", "--appeals", "bsky.read"},
	})
	for _, line := range []string{
		"Exec=--name bsky.label --socket %t/sealab/services/bsky.label/service.sock --key /run/sealab/secret/key --state %S/sealab/services/bsky.label --did did:plc:aaaaaaaaaaaaaaaaaaaaaaaa --value spam --appeals bsky.read",
		"Volume=%t/sealab/services/bsky.label:%t/sealab/services/bsky.label",
		"Volume=%t/sealab/services/bsky.read:%t/sealab/services/bsky.read:ro",
		"ExecStartPre=/usr/bin/mkdir -p -m 0700 %t/sealab/services/bsky.label",
		"ExecStartPre=/usr/bin/mkdir -p -m 0700 %t/sealab/services/bsky.read",
		"Network=none", "ReadOnly=true", "DropCapability=all",
	} {
		if !slices.Contains(lines(text), line) {
			t.Errorf("the unit lacks the line %q:\n%s", line, text)
		}
	}
	if strings.Contains(text, CAFile) || strings.Contains(text, "After=") || strings.Contains(text, "Requires=") {
		t.Errorf("the unit has a network's certificates, or an order of units:\n%s", text)
	}
	// Nothing mounts the directory of every service.
	if strings.Contains(text, "Volume=%t/sealab/services:") {
		t.Errorf("the unit mounts every service:\n%s", text)
	}
	for what, calls := range map[string]string{
		"the same name":             "a",
		"the second name":           "a.also",
		"no name of a service":      "a b",
		"a name of the system":      "sealab.realm",
		"a name with a directive":   "b\nVolume=/:/host",
		"a name that is a path":     "../b",
		"a name with an expansion":  "%t",
		"a name with a mode":        "b:rw",
		"a name that is too long":   strings.Repeat("b", 300),
		"a name that ends in a dot": "b.",
	} {
		_, err := Unit(UnitSpec{Name: "a", Also: "a.also", Calls: calls, Image: "localhost/a:dev"})
		if err == nil {
			t.Errorf("a unit calls %s", what)
		} else if !strings.Contains(err.Error(), "--calls") || strings.Contains(err.Error(), "Volume=") {
			t.Errorf("the refusal of %s: %v", what, err)
		}
	}
}

// The service that a program calls adds lines to a unit and changes none: the
// unit without it is the unit with it, less each line that names that service
// or the comment below it.
func TestAServiceToCallAddsLinesAndChangesNone(t *testing.T) {
	for _, spec := range []UnitSpec{
		{Name: "a", Image: "localhost/a:dev"},
		{Name: "a", Also: "b", Image: "localhost/a:dev", State: true, Secret: "/s", Network: true, Data: "/d", Args: []string{"--x"}},
		{Name: "a", Image: "localhost/a:dev", GPU: true, HostNetwork: true},
	} {
		plain := mustUnit(t, spec)
		spec.Calls = "main.called"
		var kept []string
		var added int
		for _, line := range strings.SplitAfter(mustUnit(t, spec), "\n") {
			if strings.Contains(line, "main.called") || strings.Contains(line, "can make each call of it") {
				added++
				continue
			}
			kept = append(kept, line)
		}
		if got := strings.Join(kept, ""); got != plain || added != 4 {
			t.Errorf("the unit with a service to call, less the %d lines that name it, is\n%s\nwant the unit without it:\n%s", added, got, plain)
		}
	}
}

func TestQuadletReadsTheServiceToCall(t *testing.T) {
	quadlet := "/usr/libexec/podman/quadlet"
	if _, err := os.Stat(quadlet); err != nil {
		t.Skipf("no Quadlet here: %v", err)
	}
	dir := t.TempDir()
	text := mustUnit(t, UnitSpec{Name: "bsky.label", Calls: "bsky.read", Image: "localhost/sealab-svc-label:dev", Args: []string{"--appeals", "bsky.read"}})
	if err := os.WriteFile(filepath.Join(dir, UnitFile("bsky.label")), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(quadlet, "-dryrun", "-user")
	cmd.Env = append(os.Environ(), "QUADLET_UNIT_DIRS="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("quadlet: %v\n%s", err, out)
	}
	for _, want := range []string{"-v %t/sealab/services/bsky.read:%t/sealab/services/bsky.read:ro ", "--network none", "--read-only"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the unit of systemd lacks %q:\n%s", want, out)
		}
	}
}
