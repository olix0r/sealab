package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// checkRasta stands in for rasta check: it takes one allowance, and refuses
// every other text with status 2 and a reason on standard error.
const checkRasta = `#!/bin/sh
[ "$#" = 3 ] && [ "$1 $2" = "check --allow" ] || { echo "rasta: not a check: $*" >&2; exit 64; }
case $3 in
"out tls to api.example.com:443") exit 0 ;;
"out crash") exit 1 ;;
esac
printf 'rasta: no such allowance: %s\n' "$3" >&2
exit 2
`

const noRastaMessage = `this host has no rasta, so no task runs in an island: see "Islands" in docs/reference/install.md`

// rastaRunner returns a Runner with the rasta at path, whose asks run here as
// the unit would run them on the host.
func rastaRunner(t *testing.T, rasta string) (http.Handler, *fakeManager) {
	t.Helper()
	f := newFake()
	f.answer = func(argv []string) ([]byte, error) {
		return exec.Command(argv[0], argv[1:]...).Output()
	}
	r := &Runner{Manager: f, Podman: "/usr/bin/podman", Realms: t.TempDir(), Rasta: rasta}
	return service.Handler(r.Services()...), f
}

func stubRasta(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "rasta")
	if err := os.WriteFile(path, []byte(checkRasta), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func checkAllowancesCall(t *testing.T, h http.Handler, texts ...string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]any{"allowances": texts})
	if err != nil {
		t.Fatal(err)
	}
	return call(t, h, "/"+WriteService+"/CheckAllowances", string(body), nil)
}

func wantError(t *testing.T, w *httptest.ResponseRecorder, code string, says ...string) {
	t.Helper()
	wantCode(t, w, code)
	var e service.Error
	json.Unmarshal(w.Body.Bytes(), &e)
	for _, s := range says {
		if !strings.Contains(e.Message, s) {
			t.Errorf("the message %q does not say %q", e.Message, s)
		}
	}
}

func TestCheckAllowancesTakesWhatRastaTakes(t *testing.T) {
	rasta := stubRasta(t)
	h, f := rastaRunner(t, rasta)
	w := checkAllowancesCall(t, h, "out tls to api.example.com:443", "out tls to api.example.com:443")
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "{}" {
		t.Fatalf("answer %d %s", w.Code, w.Body)
	}
	if len(f.asks) != 1 {
		t.Fatalf("%d units, want one: %q", len(f.asks), f.asks)
	}
}

func TestCheckAllowancesGivesTheReasonOfRasta(t *testing.T) {
	h, _ := rastaRunner(t, stubRasta(t))
	w := checkAllowancesCall(t, h, "out tls to api.example.com:443", "out nothing")
	wantError(t, w, service.InvalidArgument, `"out nothing"`, "rasta: no such allowance: out nothing")
}

// A text is an argument of rasta, and no part of the shell's program.
func TestCheckAllowancesRunsNoWordOfAText(t *testing.T) {
	h, f := rastaRunner(t, stubRasta(t))
	mark := filepath.Join(t.TempDir(), "ran")
	text := `out $(touch ` + mark + `) "; touch ` + mark + `; "`
	wantError(t, checkAllowancesCall(t, h, text), service.InvalidArgument, "no such allowance: "+text)
	if _, err := os.Lstat(mark); err == nil {
		t.Fatal("a word of the text ran")
	}
	argv := f.asks[0]
	if argv[0] != "/bin/sh" || argv[1] != "-c" || strings.Contains(argv[2], "touch") || argv[len(argv)-1] != text {
		t.Fatalf("the unit runs %q", argv)
	}
}

func TestCheckAllowancesOfAHostWithNoRasta(t *testing.T) {
	for name, rasta := range map[string]string{"no option": "", "no program": filepath.Join(t.TempDir(), "rasta")} {
		t.Run(name, func(t *testing.T) {
			h, f := rastaRunner(t, rasta)
			wantError(t, checkAllowancesCall(t, h, "out tls to api.example.com:443"), service.Unavailable, noRastaMessage)
			if rasta == "" && len(f.asks) != 0 {
				t.Errorf("a unit ran with no rasta: %q", f.asks)
			}
		})
	}
}

// A status that is neither of rasta check's two says nothing of the text.
func TestCheckAllowancesThatRastaDoesNotAnswer(t *testing.T) {
	h, f := rastaRunner(t, stubRasta(t))
	wantError(t, checkAllowancesCall(t, h, "out crash"), service.Internal)
	f.answer = func([]string) ([]byte, error) { return nil, context.DeadlineExceeded }
	wantError(t, checkAllowancesCall(t, h, "out crash"), service.Internal)
	f.answer = func([]string) ([]byte, error) { return nil, nil }
	wantError(t, checkAllowancesCall(t, h, "out crash"), service.Internal)
}

// The bounds of a text are those of the root's island, so that a text that
// passes here is one that a start takes.
func TestCheckAllowancesBoundsItsTextsBeforeItAsks(t *testing.T) {
	h, f := rastaRunner(t, stubRasta(t))
	for _, c := range []struct {
		texts []string
		says  string
	}{
		{make([]string, MaxAllowances+1), "at most 64"},
		{[]string{"tls to a:443"}, `starts with "in " or "out "`},
		{[]string{"out tls\nto a:443"}, "printable ASCII"},
		{[]string{"out tls to a:443,b:443"}, "comma"},
		{[]string{"out " + strings.Repeat("a", 1021)}, "at most 1024 bytes"},
	} {
		wantError(t, checkAllowancesCall(t, h, c.texts...), service.InvalidArgument, c.says)
	}
	if len(f.asks) != 0 {
		t.Errorf("a unit ran: %q", f.asks)
	}
}
