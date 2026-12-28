package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/service"
)

// A task describes and calls a model service that says first_line and one that
// does not, which stays on the relay. The command reads the description, and it
// writes no first line: the member asks nothing of a caller.
func TestATaskDescribesAndCallsAServiceThatSaysFirstLine(t *testing.T) {
	type said struct {
		Text string `json:"text" jsonschema:"A text."`
	}
	for _, moved := range []bool{true, false} {
		h := newTestHost(t)
		serveFor(t, filepath.Join(h.services, "main.model", host.SocketName), service.Handler(service.Service{
			Name: "main.model", Description: "A model for the tests.", FirstLine: moved,
			Endpoints: []service.Endpoint{{Name: "Messages", Description: "Answers.", Call: service.Typed(
				func(_ context.Context, in said) (said, error) { return in, nil })}},
		}))
		h.must(t, "realm", "new", "work", "--bind", "model=main.model", "--image", "runs")
		id := h.task(t, "work")
		code, out, errb := h.in(id, "service", "describe", "model")
		if code != 0 {
			t.Fatalf("moved %v: describe: exit %d: %s", moved, code, errb)
		}
		wantLines(t, "describe", out, `/model`, `  Messages  Answers\.`)
		code, out, errb = h.in(id, "service", "describe", "--json", "model")
		if code != 0 || strings.Contains(out, `"first_line":1`) != moved {
			t.Errorf("moved %v: describe --json: exit %d: %s%s", moved, code, out, errb)
		}
		code, out, errb = h.in(id, "service", "call", "model/Messages", "text=hi")
		if code != 0 || out != `{"text":"hi"}`+"\n" {
			t.Errorf("moved %v: call: exit %d: %q %s", moved, code, out, errb)
		}
	}
}
