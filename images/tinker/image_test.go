package tinker

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/proxy"
)

// instructions reads the Containerfile without its comments, each instruction
// on one line with its continuations joined.
func instructions(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile("Containerfile")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	cur := ""
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if cont, ok := strings.CutSuffix(line, `\`); ok {
			cur += cont
			continue
		}
		cur += line
		if s := strings.Join(strings.Fields(cur), " "); s != "" {
			out = append(out, s)
		}
		cur = ""
	}
	return out
}

func has(list []string, s string) bool {
	for _, e := range list {
		if e == s {
			return true
		}
	}
	return false
}

func TestTheImageStandsOnTheLowerStageAndCopiesTheBinaryLast(t *testing.T) {
	in := instructions(t)
	var pre []string
	for _, i := range in {
		if strings.HasPrefix(i, "FROM ") {
			break
		}
		pre = append(pre, i)
	}
	for _, want := range []string{
		"ARG BASE=localhost/sealab-base-lower:dev",
		"ARG SEALAB=localhost/sealab-base:dev",
	} {
		if !has(pre, want) {
			t.Errorf("no ARG before the first FROM: want %q", want)
		}
	}
	var froms []string
	for _, i := range in {
		if strings.HasPrefix(i, "FROM ") {
			froms = append(froms, i)
		}
	}
	if len(froms) != 2 || froms[0] != "FROM ${SEALAB} AS sealab" || froms[1] != "FROM ${BASE}" {
		t.Errorf("the FROM instructions are %q, want FROM ${SEALAB} AS sealab and FROM ${BASE}", froms)
	}
	const copyBinary = "COPY --from=sealab /usr/local/bin/sealab /usr/local/bin/sealab"
	if len(in) == 0 || in[len(in)-1] != copyBinary {
		t.Errorf("the last instruction is not %q", copyBinary)
	}
	var users []string
	for _, i := range in {
		if strings.HasPrefix(i, "USER ") {
			users = append(users, i)
		}
	}
	if len(users) < 2 || users[0] != "USER 0" || users[len(users)-1] != "USER 1000:1000" {
		t.Errorf("the USER instructions are %q, want USER 0 first (the install into /opt) and USER 1000:1000 last", users)
	}
}

func TestTheImageInstallsTheLockedListWithHashesAndNothingElse(t *testing.T) {
	var run []string
	for _, i := range instructions(t) {
		if strings.HasPrefix(i, "RUN ") {
			run = append(run, i)
		}
	}
	all := strings.Join(run, "\n")
	for _, want := range []string{
		"pip install --require-hashes --no-cache-dir",
		"-r /tmp/requirements.txt",
		"--index-url https://pypi.org/simple",
		"--extra-index-url https://download.pytorch.org/whl/cpu",
		"apt-get install -y --no-install-recommends ca-certificates python3-venv",
		"python3 -m venv /opt/tinker",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("no RUN holds %q", want)
		}
	}
	for _, bad := range []string{"uv ", "gcc", "build-essential", "pip install tinker"} {
		if strings.Contains(all, bad) {
			t.Errorf("a RUN holds %q; the image installs the locked list alone", bad)
		}
	}
}

func TestTheListPinsTheThreePackagesWithAHashEach(t *testing.T) {
	data, err := os.ReadFile("requirements.txt")
	if err != nil {
		t.Fatal(err)
	}
	for pin, name := range map[string]string{
		"tinker==0.43.0":       "tinker",
		"tml-renderers==0.5.2": "tml-renderers",
		"torch==2.15.0+cpu":    "torch",
	} {
		re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(pin) + ` \\\n(    --hash=sha256:[0-9a-f]{64}( \\)?\n)+`)
		if !re.Match(data) {
			t.Errorf("the list has no pin %s with hashes", name)
		}
	}
}

func TestTheEnvironmentHoldsTheKindsAddressAndTheKeyThatTheServiceRemoves(t *testing.T) {
	k, ok := proxy.Lookup("tinker")
	if !ok {
		t.Fatal("the proxy has no kind tinker")
	}
	in := instructions(t)
	for _, want := range []string{
		"PATH=/opt/tinker/bin:$PATH",
		"TINKER_BASE_URL=http://" + k.Address,
		"TINKER_API_KEY=tml-sealab-placeholder",
		"TINKER_TELEMETRY=0",
	} {
		found := false
		for _, i := range in {
			if strings.HasPrefix(i, "ENV ") && has(strings.Fields(i), want) {
				found = true
			}
		}
		if !found {
			t.Errorf("no ENV sets %s", want)
		}
	}
}
