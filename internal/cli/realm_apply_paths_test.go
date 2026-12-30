package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
)

// bindsIn returns the binds of the realm that Show gives at the task id, each
// left side with what its maker gave.
func bindsIn(t *testing.T, h *testHost, id, realm string) map[string]string {
	t.Helper()
	code, out, errb := h.in(id, "realm", "show", "--json", realm)
	if code != 0 {
		t.Fatalf("realm show %s: exit %d, stderr %q", realm, code, errb)
	}
	var r realmOut
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	return stated(&r, false).Bind
}

// A path of the system's in a text is sent and compared as the text gives it,
// whatever the caller's own path of that service leads to: the left side is a
// path of the realm below, and the right side is a path of the caller.
func TestApplyOfAPathOfTheSystemsSettlesWhateverTheCallerHolds(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		holds []string
		bind  string
		want  map[string]string
	}{
		{"the caller holds the task service under another path", []string{"--bind", "/t=/sys/task"}, `{"/sys/task":"/t"}`, map[string]string{"/sys/task": "/t"}},
		{"the caller holds no task service", []string{"--bind", "/foo=/team.posts"}, `{"/sys/task":"/foo"}`, map[string]string{"/sys/task": "/foo"}},
		{"the caller's path leads to another service", []string{"--bind", "/sys/task=/team.posts"}, `{"/x":"/sys/task"}`, map[string]string{"/x": "/sys/task"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			h := newTestHost(t)
			t.Cleanup(h.serve(t, "team.posts", "example.org/posts/v1"))
			h.must(t, append([]string{"realm", "new", "dev", "--bind", "/sys/service", "--bind", "/sys/realm", "--image", "runs"}, c.holds...)...)
			id := h.task(t, "dev")
			socket := socketOf(h, id)
			text := `{` + protocolOf + `,"realms":{"a":{"bind":` + c.bind + `}}}`
			if code, out, errb := applyAt(socket, text, "-"); code != 0 || out != "realm a: made\n" || errb != "" {
				t.Errorf("apply: exit %d, stdout %q, stderr %q", code, out, errb)
			}
			for _, args := range [][]string{{"-"}, {"--check", "-"}} {
				if code, out, errb := applyAt(socket, text, args...); code != 0 || out != "" || errb != "" {
					t.Errorf("apply %s of the same text: exit %d, stdout %q, stderr %q", strings.Join(args, " "), code, out, errb)
				}
			}
			if got := bindsIn(t, h, id, "a"); !reflect.DeepEqual(got, c.want) {
				t.Errorf("realm a holds %v, want %v", got, c.want)
			}
		})
	}
}

// socketOf returns the socket of the task id.
func socketOf(h *testHost, id string) string { return filepath.Join(h.realms, id, "sealab.sock") }

// A name of today on the left side of an inward name is read as its path, as
// on the left side of a bind of a realm below.
func TestApplyReadsANameOfTodayInTheInwardNamesAsItsPath(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	h.must(t, "realm", "new", "dev", "--bind", "/sys/service", "--bind", "/sys/realm", "--bind", "/sys/task", "--image", "runs")
	id := h.task(t, "dev")
	socket := socketOf(h, id)
	const text = `{` + protocolOf + `,"bind":{"/sealab.telemetry.write":"./a/guard"},"realms":{"a":{"images":{"runs":"runs"},"daemons":{"g":{"image":"runs","serve":["guard"]}}}}}`
	code, out, errb := applyAt(socket, text, "-")
	if code != 0 || !strings.Contains(out, "inward /telemetry/write: made\n") || errb != "" {
		t.Errorf("apply: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	for _, args := range [][]string{{"-"}, {"--check", "-"}} {
		if code, out, errb := applyAt(socket, text, args...); code != 0 || out != "" || errb != "" {
			t.Errorf("apply %s of the same text: exit %d, stdout %q, stderr %q", strings.Join(args, " "), code, out, errb)
		}
	}
	both := strings.Replace(text, `"bind":{`, `"bind":{"/telemetry/write":"./a/guard",`, 1)
	code, out, errb = applyAt(socket, both, "--check", "-")
	wantRefusal(t, "both forms", code, out, errb, 1, "invalid_argument: standard input: bind: the path /telemetry/write is given twice", "")
}

// A caller that holds a name of today as a path of its own, beside the path of
// that name, lends each as the text gives it: the path of a text stays the
// path, and the name stays the name. A name under itself stays so on both
// sides, as a Linker from before the paths binds it. Only a record from before gives a realm
// both, so a stand-in adds the name to what Show gives of the caller's realm.
func TestApplySendsAPathAndANameThatTheCallerHoldsApart(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	t.Cleanup(h.serve(t, "team.posts", "example.org/posts/v1"))
	h.must(t, "realm", "new", "dev", "--bind", "/sys/service", "--bind", "/sys/realm", "--bind", "/sys/task=/team.posts", "--image", "runs")
	var sent []string
	socket := inFront(t, h, h.task(t, "dev"), func(answer map[string]any) {
		if answer["task"] != nil {
			answer["services"] = append(answer["services"].([]any), map[string]any{"name": "/sealab.task", "protocol": "sealab.olix0r.net/task/v1"})
		}
	}, func(w http.ResponseWriter, r *http.Request, _ http.Handler) bool {
		if r.URL.Path != "/sys/realm/New" {
			return false
		}
		b, _ := io.ReadAll(r.Body)
		sent = append(sent, string(b))
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, `{"code":"internal","message":"a stand-in makes no realm"}`)
		return true
	})
	applyAt(socket, `{`+protocolOf+`,"realms":{"a":{"bind":{"/x":"/sys/task","/y":"/sealab.task","/sealab.task":"/sealab.task"}}}}`, "-")
	if want := []string{`{"name":"a","bind":{"/sealab.task":"/sealab.task","/x":"/sys/task","/y":"/sealab.task"}}`}; !reflect.DeepEqual(sent, want) {
		t.Errorf("apply sent %q, want %q", sent, want)
	}
}

// view service names the service as the realm holds it, whatever the caller's
// own path of that service leads to.
func TestViewServiceOpensThePathThatTheRealmHolds(t *testing.T) {
	withProgram(t)
	h := newTestHost(t)
	h.must(t, "realm", "new", "dev", "--bind", "/sys/service", "--bind", "/sys/realm", "--bind", "/t=/sys/task", "--image", "runs")
	id := h.task(t, "dev")
	if code, _, errb := h.in(id, "realm", "new", "a", "--bind", "/sys/task=/t"); code != 0 {
		t.Fatalf("realm new: exit %d, stderr %q", code, errb)
	}
	socket := socketOf(h, id)
	s := rextest.New(t, "")
	for _, name := range []string{"/sys/task", "sealab.task"} {
		if code, _, errb := inRex(socket, s, "view", "service", "--open", "right", "--realm", "a", name); code != 0 {
			t.Fatalf("view service %s: exit %d, stderr %q", name, code, errb)
		}
	}
	opened := openedView(socket, "service sys/task", "view", "service", "sys/task", "--realm", h.realmIDIn(t, id, "a"))
	if got, want := s.Calls(), [][]string{opened, opened}; !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// realmIDIn returns the id of the realm that the task id made.
func (h *testHost) realmIDIn(t *testing.T, id, realm string) string {
	t.Helper()
	code, out, errb := h.in(id, "realm", "show", "--json", realm)
	if code != 0 {
		t.Fatalf("realm show %s: exit %d, stderr %q", realm, code, errb)
	}
	var r realmOut
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// A text may give a daemon labels to serve, and a bind that reaches one by its
// path. The same text again then changes nothing.
func TestApplyOfADaemonThatServesALabel(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	h.must(t, "realm", "new", "dev", "--bind", "/sys/service", "--bind", "/sys/realm", "--bind", "/sys/task", "--image", "runs")
	id := h.task(t, "dev")
	socket := socketOf(h, id)
	const text = `{` + protocolOf + `,"bind":{"/p":"./w/apple-press"},"realms":{"w":{"images":{"runs":"runs"},"daemons":{"d":{"image":"runs","serve":["apple-press","v1"]}}}}}`
	code, out, errb := applyAt(socket, text, "-")
	if code != 0 || !strings.Contains(out, "realm w: made\n") || !strings.Contains(out, "inward /p: made\n") || errb != "" {
		t.Errorf("apply: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	for _, args := range [][]string{{"-"}, {"--check", "-"}} {
		if code, out, errb := applyAt(socket, text, args...); code != 0 || out != "" || errb != "" {
			t.Errorf("apply %s of the same text: exit %d, stdout %q, stderr %q", strings.Join(args, " "), code, out, errb)
		}
	}
	code, out, errb = h.in(id, "realm", "show", "--json", "w")
	var r realmOut
	if code != 0 || json.Unmarshal([]byte(out), &r) != nil {
		t.Fatalf("realm show w: exit %d, stdout %q, stderr %q", code, out, errb)
	}
	sources := map[string]string{}
	for _, s := range r.Services {
		sources[s.Name] = s.Source
	}
	for _, name := range []string{"/apple-press", "/v1"} {
		if sources[name] != "daemon d" {
			t.Errorf("realm w gives %s the source %q, want %q", name, sources[name], "daemon d")
		}
	}
}
