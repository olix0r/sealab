package gitservice

import (
	"bytes"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/service"
)

// With the switch in its environment, the helper asks for the git service, and
// reads the list of the realm from /sys/service to say why a name is not there.
func TestWithTheSwitchTheHelperAsksForItsService(t *testing.T) {
	needGit(t)
	const trace = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	id := strings.Repeat("a", 40)
	l := connecttest.New(t)
	l.Discovery(`{"services":[{"service":"git/other","protocol":"`+Protocol+`"}]}`, nil)
	l.Serve("/git/sealab", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Refs" {
			io.WriteString(w, `{"head":"refs/heads/a","refs":[{"ref":"refs/heads/a","id":"`+id+`"}]}`)
		}
	}))
	run := func(name string) (string, error) {
		var out bytes.Buffer
		h := &Helper{Name: name, Socket: l.Socket, GitDir: t.TempDir(), Env: append(gitEnv(t), connectclient.SwitchEnv+"=1", service.TraceEnv+"="+trace)}
		err := h.Run(t.Context(), strings.NewReader("list\n"), &out)
		return out.String(), err
	}
	if out, err := run("git/sealab"); err != nil || out != id+" refs/heads/a\n@refs/heads/a HEAD\n\n" {
		t.Errorf("list: %v %q", err, out)
	}
	if _, err := run("git/none"); err == nil || !strings.Contains(err.Error(), "--bind /git/none=SOURCE") {
		t.Errorf("a list of a path that the realm does not hold: %v", err)
	}
	if got := l.Paths(); !slices.Equal(got, []string{"/git/sealab", "/git/none", "/sys/service"}) {
		t.Errorf("asks %v", got)
	}
	for _, a := range l.Asks() {
		if got := a.Header.Get(service.TraceHeader); got != trace {
			t.Errorf("the ask for %s has Traceparent %q", a.Path, got)
		}
	}
}
