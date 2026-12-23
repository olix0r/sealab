package cli

import (
	"maps"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// A maker gives a realm its environment with --env KEY=VALUE at new and at
// bind. realm show prints it, and each task of the realm has it, under its
// own --env.
func TestARealmsEnvironmentIsGivenWithEnvAndShown(t *testing.T) {
	h := newTestHost(t)
	out := h.must(t, "realm", "new", "dev", "--env", "GOCACHE=/vol/gocache", "--env", "MODE=a=b", "--env", "EMPTY=", "--env", "ODD=\x1b[2J", "--image", "runs")
	wantLines(t, "realm new", out, `VARIABLE +VALUE`, `EMPTY +''`, `GOCACHE +/vol/gocache`, `MODE +a=b`, `ODD +"\\x1b\[2J"`)
	id := h.task(t, "dev", "--env", "MODE=task")
	h.runner.mu.Lock()
	got := givenEnv(h.runner.starts[len(h.runner.starts)-1].Env)
	h.runner.mu.Unlock()
	if want := map[string]string{"GOCACHE": "/vol/gocache", "MODE": "task", "EMPTY": "", "ODD": "\x1b[2J"}; !maps.Equal(got, want) {
		t.Errorf("the task's environment is %v, want %v", got, want)
	}
	wantLines(t, "realm show", h.must(t, "realm", "show", "dev"), `GOCACHE +/vol/gocache`)
	h.runner.end(id, 0, "")
	h.must(t, "task", "wait", id)
	wantLines(t, "realm bind", h.must(t, "realm", "bind", "dev", "--env", "A=b", "--env", "MODE=bound"), `GOCACHE +/vol/gocache`, `MODE +bound`, `A +b`)
	code, out, errb := h.sealab("realm", "bind", "dev", "--env", "A")
	wantRefusal(t, "an env at bind that is no KEY=VALUE", code, out, errb, 2, `invalid_argument: --env "A" is not KEY=VALUE`, "  sealab realm bind [options] [NAME]\n")
	for _, bad := range []string{"A", "=b"} {
		code, out, errb := h.sealab("realm", "new", "x", "--env", bad)
		wantRefusal(t, "--env "+bad, code, out, errb, 2, `invalid_argument: --env "`+bad+`" is not KEY=VALUE`, "  sealab realm new [options] NAME\n")
	}
	code, out, errb = h.sealab("realm", "new", "x", "--env", "A=1", "--env", "A=2")
	wantRefusal(t, "a key twice", code, out, errb, 2, "invalid_argument: --env gives A twice", "  sealab realm new [options] NAME\n")
	code, out, errb = h.sealab("realm", "new", "x", "--env", "1A=b")
	wantRefusal(t, "a key that is no name", code, out, errb, 1, `invalid_argument: "1A" is not the name of an environment variable`, "")
}

// givenEnv returns the environment of a started task as its makers gave it:
// without the trace context of the call, which the Linker sets and which
// differs at each call.
func givenEnv(env map[string]string) map[string]string {
	env = maps.Clone(env)
	delete(env, service.TraceEnv)
	return env
}
