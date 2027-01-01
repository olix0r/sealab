package cli

import (
	"reflect"
	"strings"
	"testing"
)

// The commands read none of the five names of before as a path: a call with
// --realm of such a name reaches what the realm holds under it.
func TestAServiceCallOfANameOfBeforeIsACallOfThatName(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	t.Cleanup(h.serve(t, "team.anthropic", "anthropic.com/messages/v1"))
	h.must(t, "realm", "new", "daftpunk", "--bind", "/sealab.task=/team.anthropic")
	out := h.must(t, "service", "describe", "--realm", "daftpunk", "sealab.task/Ask")
	if !strings.Contains(out, "$ sealab service call --realm daftpunk /sealab.task/Ask text=hi") {
		t.Errorf("describe --realm:\n%s", out)
	}
	if out := h.must(t, "service", "call", "--realm", "daftpunk", "sealab.task/Ask", "text=hi"); out != `{"from":"team.anthropic"}`+"\n" {
		t.Errorf("call --realm: %q", out)
	}
}

// A bind of a text under a name of before is a bind of that name.
func TestApplyBindsANameOfBeforeAsItIsGiven(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	t.Cleanup(h.serve(t, "team.posts", "example.org/posts/v1"))
	h.must(t, "realm", "new", "dev", "--bind", "/sys/service", "--bind", "/sys/realm", "--bind", "/foo=/team.posts", "--image", "runs")
	id := h.task(t, "dev")
	socket := socketOf(h, id)
	text := `{` + protocolOf + `,"realms":{"a":{"bind":{"/sealab.task":"/foo"}}}}`
	if code, out, errb := applyAt(socket, text, "-"); code != 0 || out != "realm a: made\n" || errb != "" {
		t.Errorf("apply: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	if code, out, errb := applyAt(socket, text, "--check", "-"); code != 0 || out != "" || errb != "" {
		t.Errorf("apply --check of the same text: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	want := map[string]string{"/sealab.task": "/foo"}
	if got := bindsIn(t, h, id, "a"); !reflect.DeepEqual(got, want) {
		t.Errorf("realm a holds %v, want %v", got, want)
	}
}
