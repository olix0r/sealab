package cli

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The helps and the guide say that a served name is a label, and that the
// earlier form is still read.
func TestTheHelpsAndTheGuideSayThatAServedNameIsALabel(t *testing.T) {
	_, team, _ := run("skill", "team")
	const label = "a lower-case letter, then lower-case letters, digits or -, with a letter or a digit last"
	for _, c := range []struct{ where, text, says string }{
		{"daemon new", daemonNewHelp, "A NAME is a label: " + label + ", of at most 63 bytes."},
		{"daemon new", daemonNewHelp, "The earlier form is still read"},
		{"task run", taskRunHelp, "NAME is a label, as for \"sealab daemon new\""},
		{"the team topic", team, "whose realm holds SERVED, a label;"},
		{"the team topic", team, "the earlier `_` or dot form is still read."},
	} {
		if !strings.Contains(unbroken(c.text), unbroken(c.says)) {
			t.Errorf("%s does not say %q", c.where, c.says)
		}
	}
}

// The commands take a label to serve, and each shows it.
func TestTheCommandsServeALabel(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "team", "--image", "runs")
	out := h.must(t, "daemon", "new", "press", "--realm", "team", "--serve", "apple-press", "runs")
	daemon := regexp.MustCompile(`id      ([a-z0-9]{8})`).FindStringSubmatch(out)
	if daemon == nil {
		t.Fatalf("daemon new gives no id:\n%s", out)
	}
	task := h.runner.started(t, daemon[1])
	h.eventually(t, `state   running`, "daemon", "show", "press", "--realm", "team")
	ln, err := net.Listen("unix", filepath.Join(h.realms, task, "serve", "apple-press.sock"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ln.Addr().String(), 0o666); err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"service":"apple-press","description":"Presses.","endpoints":[{"name":"Go","description":"Goes.","inputSchema":{"type":"object"},"outputSchema":{"type":"object"},"examples":[]}]}`)
			return
		}
		io.WriteString(w, `{"pressed":true}`)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	wantLines(t, "daemon show", h.must(t, "daemon", "show", "press", "--realm", "team"), `serve   apple-press`)
	wantLines(t, "daemon list", h.must(t, "daemon", "list"), `press +.* +apple-press`)
	wantLines(t, "realm show", h.must(t, "realm", "show", "team"), `/apple-press +- +daemon press|/apple-press .* daemon press`)
	wantLines(t, "service describe", h.must(t, "service", "describe", "apple-press", "--realm", "team"), `/apple-press`, `.*Go.*`)
	h.must(t, "realm", "new", "team/kid", "--bind", "/apple-press", "--image", "runs=runs")
	kid := h.task(t, "team/kid")
	code, out, errb := h.in(kid, "service", "call", "apple-press/Go", "{}")
	if code != 0 || !strings.Contains(out, "pressed") {
		t.Errorf("service call: exit %d: %s%s", code, out, errb)
	}
	h.must(t, "task", "run", "--detach", "--realm", "team", "--serve", "a-b-c", "--local", "runs")
}

// A name of --bind that is a path but for its "/" is refused with the path to
// write.
func TestARefusedBindOfALabelSaysToWriteThePath(t *testing.T) {
	h := newTestHost(t)
	h.must(t, "realm", "new", "team", "--image", "runs")
	h.must(t, "realm", "bind", "team", "--bind", "/apple-press=/sys/task")
	for _, args := range [][]string{
		{"realm", "new", "team/kid", "--bind", "apple-press"},
		{"realm", "new", "work", "--bind", "apple-press=/sys/task"},
		{"realm", "bind", "team", "--bind", "apple-press=/sys/task"},
	} {
		code, _, errb := h.sealab(args...)
		if code == 0 || !strings.Contains(errb, "invalid_argument: ") || !strings.HasSuffix(strings.TrimSpace(errb), ". Write /apple-press.") {
			t.Errorf("%q: exit %d: %q", args, code, errb)
		}
	}
	// A name that no "/" makes a path gets no such sentence.
	if code, _, errb := h.sealab("realm", "new", "work", "--bind", "9a=/sys/task"); code == 0 || strings.Contains(errb, "Write ") {
		t.Errorf("--bind 9a: exit %d: %q", code, errb)
	}
}
