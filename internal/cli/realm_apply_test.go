package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// readOnly serves a socket in front of the socket of the task id, and returns
// its path. It passes each GET, Show and List of /sys/realm, and fails the test
// at any other call. edit, when not nil, changes each answer of Show.
func readOnly(t *testing.T, h *testHost, id string, edit func(map[string]any)) string {
	t.Helper()
	return inFront(t, h, id, edit, nil)
}

// inFront is readOnly, and it gives each call to first, when not nil, with the
// proxy that passes a call on. A call that first says it took goes no further.
func inFront(t *testing.T, h *testHost, id string, edit func(map[string]any), first func(http.ResponseWriter, *http.Request, http.Handler) bool) string {
	t.Helper()
	task := filepath.Join(h.realms, id, "sealab.sock")
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) { r.Out.URL.Scheme, r.Out.URL.Host = "http", "sealab" },
		Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", task)
		}},
		ModifyResponse: func(resp *http.Response) error {
			if edit == nil || resp.Request.URL.Path != "/sys/realm/Show" {
				return nil
			}
			var answer map[string]any
			if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
				return err
			}
			edit(answer)
			b, err := json.Marshal(answer)
			resp.Body, resp.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
			resp.Header.Del("Content-Length")
			return err
		},
	}
	dir, err := os.MkdirTemp("", "dpx-ro")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "ro.sock")
	stop := serveFor(t, socket, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if first != nil && first(w, r, proxy) {
			return
		}
		switch {
		case r.Method == http.MethodGet, r.URL.Path == "/sys/realm/Show", r.URL.Path == "/sys/realm/List":
			proxy.ServeHTTP(w, r)
		default:
			t.Errorf("apply made the call %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(stop)
	return socket
}

// applyAt runs "sealab realm apply" at socket with stdin.
func applyAt(socket, stdin string, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	code := Run(append([]string{"realm", "apply"}, args...), strings.NewReader(stdin), &out, &errb, at(socket))
	return code, out.String(), errb.String()
}

// applyHost makes the realm blog with a task, and by calls of that task the
// realm's inside. It returns the host and the task's id.
func applyHost(t *testing.T) (*testHost, string) {
	t.Helper()
	h := newTestHost(t)
	t.Cleanup(h.serve(t, "team.posts", "example.org/posts/v1"))
	h.runner.volumes = []string{"team.code", "team.docs"}
	h.must(t, "realm", "bind", "--network", "inet=pasta:--map-guest-addr,none", "--device", "gpu=nvidia.com/gpu=0")
	h.must(t, "realm", "new", "blog", "--bind", "sealab.realm", "--bind", "sealab.task", "--bind", "sealab.volume", "--bind", "posts.read=team.posts",
		"--image", "runs", "--network", "inet", "--device", "gpu", "--volume", "team.code:code", "--volume", "team.docs:docs:ro")
	id := h.task(t, "blog")
	for _, args := range [][]string{
		{"volume", "new", "index"},
		{"realm", "new", "search", "--bind", "posts.read", "--bind", "sealab.task", "--image", "runs", "--network", "inet", "--device", "gpu",
			"--volume", "code:code:ro", "--volume", "code/sub:sub", "--volume", "docs:docs", "--volume", "index:index",
			"--env", "DATA_DIR=/vol/index", "--env", "TOKEN=live-secret", "--workdir", "/vol/code",
			"--memory", "256M", "--processes", "64", "--cpus", "1.5"},
		{"daemon", "new", "server", "--realm", "search", "--serve", "find", "--env", "MODE=live-secret", "--workdir", "/tmp",
			"--network", "inet", "--device", "gpu", "runs", "--", "python3", "lookup.py"},
		{"daemon", "new", "nightly", "--realm", "search", "--cron", "0  3 * * *", "runs"},
		{"daemon", "new", "tick", "--realm", "search", "--cron", "0 1 * * *", "runs"},
		{"realm", "bind", "--bind", "find=search/find", "--bind", "seek=search/find"},
		{"realm", "new", "other", "--bind", "posts=posts.read", "--bind", "find", "--image", "tools=runs"},
		// A realm further below is in no text of blog.
		{"realm", "new", "search/deeper"},
	} {
		if code, out, errb := h.in(id, args...); code != 0 {
			t.Fatalf("sealab %s: exit %d\nstdout: %s\nstderr: %s", quoteArgs(args), code, out, errb)
		}
	}
	return h, id
}

const printedInside = `{
  "protocol": "sealab.olix0r.net/realm/v1",
  "volumes": [
    "index"
  ],
  "bind": {
    "/find": "./search/find",
    "/seek": "./search/find"
  },
  "realms": {
    "other": {
      "bind": {
        "/find": "/find",
        "/posts": "/posts.read"
      },
      "images": {
        "tools": "runs"
      }
    },
    "search": {
      "bind": [
        "/posts.read",
        "/sys/task"
      ],
      "images": {
        "runs": "runs"
      },
      "networks": {
        "inet": "inet"
      },
      "devices": {
        "gpu": "gpu"
      },
      "volumes": [
        "code:code:ro",
        "docs:docs",
        "index:index",
        "code/sub:sub"
      ],
      "env": {
        "DATA_DIR": "/vol/index",
        "TOKEN": "live-secret"
      },
      "workdir": "/vol/code",
      "memory_max": 268435456,
      "processes_max": 64,
      "cpu_max": 1500,
      "daemons": {
        "nightly": {
          "image": "runs",
          "cron": "0 3 * * *"
        },
        "server": {
          "image": "runs",
          "args": [
            "python3",
            "lookup.py"
          ],
          "network": "inet",
          "devices": [
            "gpu"
          ],
          "env": {
            "MODE": "live-secret"
          },
          "workdir": "/tmp",
          "serve": [
            "find"
          ]
        },
        "tick": {
          "image": "runs",
          "cron": "0 1 * * *"
        }
      }
    }
  }
}
`

func TestApplyPrintsTheInsideAndCheckOfThatTextFindsNoDifference(t *testing.T) {
	t.Parallel()
	h, id := applyHost(t)
	socket := readOnly(t, h, id, nil)

	for _, args := range [][]string{{"--print"}, {"--print", "--json"}} {
		code, out, errb := applyAt(socket, "", args...)
		if code != 0 || errb != "" || out != printedInside {
			t.Fatalf("realm apply %v: exit %d, stderr %q, stdout:\n%s", args, code, errb, out)
		}
	}
	file := filepath.Join(t.TempDir(), "blog.json")
	if err := os.WriteFile(file, []byte(printedInside), 0o600); err != nil {
		t.Fatal(err)
	}
	// An object of names, a mount with the mode rw and a schedule with two
	// spaces state the same inside.
	other := " \n" + strings.NewReplacer(`"0 3 * * *"`, `"0  3 * * *"`, `"index:index"`, `"index:index:rw"`,
		`"bind": [
        "/posts.read",
        "/sys/task"
      ],`, `"bind": {"sealab.task": "sealab.task", "posts.read": "posts.read"},`).Replace(printedInside)
	for _, form := range []string{`"cron": "0  3 * * *"`, `"index:index:rw",`, `"bind": {"sealab.task": "sealab.task", "posts.read": "posts.read"},`} {
		if !strings.Contains(other, form) {
			t.Fatalf("the other text lacks %s:\n%s", form, other)
		}
	}
	for _, c := range []struct{ file, stdin string }{{file, ""}, {"-", printedInside}, {"-", other}} {
		if code, out, errb := applyAt(socket, c.stdin, "--check", c.file); code != 0 || out != "" || errb != "" {
			t.Errorf("realm apply --check %s: exit %d, stdout %q, stderr %q", c.file, code, out, errb)
		}
	}
	if code, out, errb := applyAt(socket, printedInside, "--check", "-", "--json"); code != 0 || out != `{"differences":[]}`+"\n" || errb != "" {
		t.Errorf("--check --json of no difference: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

func TestApplyCheckWritesEachDifferenceOnALineInAFixedOrder(t *testing.T) {
	t.Parallel()
	h, id := applyHost(t)
	socket := readOnly(t, h, id, nil)
	const text = `{
  "protocol": "sealab.olix0r.net/realm/v1",
  "volumes": ["cache"],
  "bind": {"find": "search/nothing", "api": "search/find"},
  "realms": {
    "extra": {},
    "search": {
      "bind": {"posts.read": "sealab.task", "extra": "posts.read"},
      "images": {"base": "base2", "more": "runs"},
      "devices": {"gpu": "gpu"},
      "volumes": ["code:code", "code/sub:sub", "docs:docs", "new:new:ro"],
      "env": {"DATA_DIR": "text-secret", "ADDED": "text-secret"},
      "workdir": "/vol/other",
      "processes_max": 128,
      "cpu_max": 1500,
      "daemons": {
        "nightly": {"image": "runs", "cron": "0 5 * * *"},
        "server": {"image": "base", "args": ["python3", "other.py"], "devices": ["gpu"], "env": {"MODE": "text-secret"}, "serve": ["more", "find"]},
        "weekly": {"image": "runs", "cron": "0 4 * * 1"}
      }
    }
  }
}`
	const want = `volume cache: missing
volume index: not stated
inward /api: missing: text "./search/find", realm -
inward /find: differs: text "./search/nothing", realm "./search/find"
inward /seek: not stated: text -, realm "./search/find"
realm extra: missing
realm other: not stated
bind search /extra: missing: text "/posts.read", realm -
bind search /posts.read: differs: text "/sys/task", realm "/posts.read"
bind search /sys/task: not stated: text -, realm "/sys/task"
image search base: missing: text "base2", realm -
image search more: missing: text "runs", realm -
image search runs: not stated: text -, realm "runs"
network search inet: not stated: text -, realm "inet"
mount search code: differs: text "code:code:rw", realm "code:code:ro"
mount search index: not stated: text -, realm "index:index:rw"
mount search new: missing: text "new:new:ro", realm -
env search ADDED: missing
env search DATA_DIR: differs
env search TOKEN: not stated
workdir search: differs: text "/vol/other", realm "/vol/code"
memory_max search: not stated: text -, realm 268435456
processes_max search: differs: text 128, realm 64
cron search/nightly: differs: text "0 5 * * *", realm "0 3 * * *"
image search/server: differs: text "base", realm "runs"
args search/server: differs: text ["python3","other.py"], realm ["python3","lookup.py"]
network search/server: not stated: text -, realm "inet"
env search/server MODE: differs
workdir search/server: not stated: text -, realm "/tmp"
serve search/server: differs: text ["find","more"], realm ["find"]
daemon search/tick: not stated
daemon search/weekly: missing
`
	code, out, errb := applyAt(socket, text, "--check", "-")
	if code != 3 || errb != "" || out != want {
		t.Errorf("--check: exit %d, stderr %q, stdout:\n%s\nwant:\n%s", code, errb, out, want)
	}

	code, out, errb = applyAt(socket, text, "--check", "-", "--json")
	var got struct {
		Differences []map[string]any `json:"differences"`
	}
	if code != 3 || errb != "" || json.Unmarshal([]byte(out), &got) != nil || len(got.Differences) != strings.Count(want, "\n") || strings.Count(out, "\n") != 1 {
		t.Fatalf("--check --json: exit %d, stderr %q, stdout %s", code, errb, out)
	}
	for i, one := range map[int]string{
		0:  `{"kind":"volume","name":"cache","status":"missing"}`,
		8:  `{"kind":"bind","name":"/posts.read","realm":"search","status":"differs","text":"/sys/task","live":"/posts.read"}`,
		18: `{"kind":"env","name":"DATA_DIR","realm":"search","status":"differs"}`,
		22: `{"kind":"processes_max","realm":"search","status":"differs","text":128,"live":64}`,
		31: `{"kind":"daemon","realm":"search","daemon":"weekly","status":"missing"}`,
	} {
		var w map[string]any
		if err := json.Unmarshal([]byte(one), &w); err != nil {
			t.Fatal(err)
		}
		a, _ := json.Marshal(got.Differences[i])
		b, _ := json.Marshal(w)
		if string(a) != string(b) {
			t.Errorf("difference %d is %s, want %s", i, a, b)
		}
	}
	if strings.Contains(out, "secret") {
		t.Errorf("--check --json shows a value of a variable: %s", out)
	}
}

// What Show gives in no form that New takes is left out of the text and named.
func TestApplyPrintNamesWhatItLeavesOut(t *testing.T) {
	t.Parallel()
	h, id := applyHost(t)
	socket := readOnly(t, h, id, func(answer map[string]any) {
		if answer["name"] != "search" {
			return
		}
		for _, member := range []string{"images", "networks", "devices"} {
			for _, e := range answer[member].([]any) {
				delete(e.(map[string]any), "given")
			}
		}
		for _, d := range answer["daemons"].([]any) {
			if d := d.(map[string]any); d["name"] == "tick" {
				d["word"] = ""
			}
		}
	})
	code, out, errb := applyAt(socket, "", "--print")
	want := `sealab: image runs of realm search is left out: /sys/realm/Show gives no word for it
sealab: network inet of realm search is left out: /sys/realm/Show gives no word for it
sealab: device gpu of realm search is left out: /sys/realm/Show gives no word for it
sealab: daemon tick of realm search is left out: /sys/realm/Show gives no word for its image
`
	if code != 1 || errb != want {
		t.Errorf("--print: exit %d, stderr:\n%s\nwant:\n%s", code, errb, want)
	}
	for _, gone := range []string{`"inet": "inet"`, `"gpu": "gpu"`, `"runs": "runs"`, `"tick"`} {
		if strings.Contains(out, gone) {
			t.Errorf("the text holds %s:\n%s", gone, out)
		}
	}
	if !json.Valid([]byte(out)) || !strings.Contains(out, `"nightly"`) {
		t.Errorf("--print gives no text of the rest:\n%s", out)
	}
	// The text of the whole realm states what Show gave no word for.
	code, out, _ = applyAt(socket, printedInside, "--check", "-")
	if code != 3 || !strings.Contains(out, `image search runs: differs: text "runs", realm -`+"\n") || !strings.Contains(out, `image search/tick: differs: text "runs", realm -`+"\n") {
		t.Errorf("--check of what Show gave no word for: exit %d:\n%s", code, out)
	}
}

func TestApplyPrintNamesADaemonStoppedByHand(t *testing.T) {
	t.Parallel()
	h, id := applyHost(t)
	if code, _, errb := h.in(id, "daemon", "stop", "nightly", "--realm", "search"); code != 0 {
		t.Fatal(errb)
	}
	socket := readOnly(t, h, id, nil)
	code, out, errb := applyAt(socket, "", "--print")
	if code != 0 || out != printedInside || errb != "sealab: daemon nightly of realm search is stopped; the text holds its definition\n" {
		t.Errorf("--print: exit %d, stderr %q, stdout:\n%s", code, errb, out)
	}
	if code, out, errb := applyAt(socket, printedInside, "--check", "-"); code != 0 || out != "" || errb != "" {
		t.Errorf("--check with a stopped daemon: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// An inward name of the caller's realm with the empty target that no live
// daemon serves is no part of the text, and --print names it.
func TestApplyPrintNamesANameThatNothingServes(t *testing.T) {
	t.Parallel()
	h, id := applyHost(t)
	h.must(t, "daemon", "new", "mail", "--realm", "blog", "--serve", "inbox", "runs")
	if code, _, errb := h.in(id, "realm", "bind", "search", "--bind", "inbox"); code != 0 {
		t.Fatal(errb)
	}
	h.must(t, "daemon", "remove", "mail", "--realm", "blog")
	socket := readOnly(t, h, id, nil)
	// The realm below keeps the name that its maker lends.
	want := strings.Replace(printedInside, `"bind": [
        "/posts.read",`, `"bind": [
        "/inbox",
        "/posts.read",`, 1)
	code, out, errb := applyAt(socket, "", "--print")
	if code != 0 || out != want || errb != "sealab: nothing serves the name /inbox of the realm now; the text leaves it out\n" {
		t.Errorf("--print: exit %d, stderr %q, stdout:\n%s", code, errb, out)
	}
	if code, out, errb := applyAt(socket, want, "--check", "-"); code != 0 || out != "" || errb != "" {
		t.Errorf("--check of the printed text: exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// --print names no name that only a stopped daemon of the realm serves, when
// the name is no inward name. It names one that is an inward name, which a
// removal left with the empty target.
func TestApplyPrintNamesAStoppedDaemonsNameOnlyWhenItIsAnInwardName(t *testing.T) {
	t.Parallel()
	h, id := applyHost(t)
	h.must(t, "daemon", "new", "mail", "--realm", "blog", "--serve", "inbox", "runs")
	if code, _, errb := h.in(id, "realm", "bind", "search", "--bind", "inbox"); code != 0 {
		t.Fatal(errb)
	}
	socket := readOnly(t, h, id, nil)
	printed := func(stage, want string) {
		t.Helper()
		code, out, errb := applyAt(socket, "", "--print")
		if code != 0 || errb != want || strings.Contains(out, `"/inbox": "`) {
			t.Errorf("--print with %s: exit %d, stderr %q, want %q, stdout:\n%s", stage, code, errb, want, out)
		}
	}
	h.must(t, "daemon", "stop", "mail", "--realm", "blog")
	printed("a stopped daemon of a served name", "")
	h.must(t, "daemon", "remove", "mail", "--realm", "blog")
	h.must(t, "daemon", "new", "post", "--realm", "blog", "--serve", "inbox", "runs")
	printed("a live daemon of an inward name", "")
	h.must(t, "daemon", "stop", "post", "--realm", "blog")
	printed("a stopped daemon of an inward name", "sealab: nothing serves the name /inbox of the realm now; the text leaves it out\n")
}

func TestApplyRefusesAWrongTextBeforeTheFirstCall(t *testing.T) {
	t.Parallel()
	const p = `"protocol":"sealab.olix0r.net/realm/v1"`
	const noVolumeName = `is not the name of a volume: one or more parts joined by ".", each an ASCII letter, then ASCII letters, digits or "_", at most 48 bytes in all, and no start with sealab in any case`
	const noVariable = `: a name is not the name of a variable: letters, digits and "_", and no digit first`
	in := func(realm string) string { return `{` + p + `,"realms":{"a":{` + realm + `}}}` }
	daemon := func(d string) string { return in(`"daemons":{"d":{` + d + `}}`) }
	for _, c := range []struct{ name, text, message string }{
		{"not JSON", "protocol: x\n", `apply reads JSON alone, and a text in JSON starts with "{"`},
		{"empty", " \n", `apply reads JSON alone, and a text in JSON starts with "{"`},
		{"syntax", "{\n  " + p + ",\n}", `line 3, column 1: invalid character '}' looking for beginning of object key string`},
		{"a second value", `{` + p + `} {}`, `line 1, column 43: invalid character '{' after top-level value`},
		{"unknown member", `{` + p + `,"env":{}}`, `the text: unknown member "env"`},
		{"unknown member by its case", in(`"Env":{}`), `realms.a: unknown member "Env"`},
		{"unknown member of a daemon", daemon(`"image":"x","name":"d"`), `realms.a.daemons.d: unknown member "name"`},
		{"twice", `{` + p + `,` + p + `}`, `the text: the member "protocol" is given twice`},
		{"twice below", in(`"env":{"K":"1","K":"2"}`), `realms.a.env: the member "K" is given twice`},
		{"a name twice in a list", in(`"bind":["x","x"]`), `realms.a.bind[1]: "x" is given twice`},
		{"a volume twice", `{` + p + `,"volumes":["x","x"]}`, `volumes[1]: "x" is given twice`},
		{"a name that no volume has", `{` + p + `,"volumes":["a-b"]}`, `volumes[0]: "a-b" ` + noVolumeName},
		{"a name of the system's", `{` + p + `,"volumes":["sealab.telemetry.write"]}`, `volumes[0]: "sealab.telemetry.write" ` + noVolumeName},
		{"two mounts of a name", in(`"volumes":["x:v","y:v"]`), `realms.a.volumes[1]: the name v is given twice`},
		{"no protocol", `{}`, `the text: the member "protocol" is missing; it is "sealab.olix0r.net/realm/v1"`},
		{"unknown protocol", `{"protocol":"x/v2"}`, `protocol: "x/v2" is no protocol that apply knows; it knows "sealab.olix0r.net/realm/v1"`},
		{"a number for a string", `{"protocol":1}`, `protocol: want a string, not a number`},
		{"null", `{` + p + `,"realms":null}`, `realms: want an object, not null`},
		{"a list for an object", `{` + p + `,"bind":["a"]}`, `bind: want an object, not a list`},
		{"a number for a list", `{` + p + `,"volumes":1}`, `volumes: want a list, not a number`},
		{"a string for a number", in(`"processes_max":"64"`), `realms.a.processes_max: want a whole number of 0 or more, not a string`},
		{"a fraction", in(`"memory_max":1.5`), `realms.a.memory_max: want a whole number of 0 or more, not 1.5`},
		{"a number in env", in(`"env":{"K":1}`), `realms.a.env.K: want a string, not a number`},
		{"a number for bind", in(`"bind":1`), `realms.a.bind: want a list or an object, not a number`},
		{"a mount at the top", `{` + p + `,"volumes":["code:code"]}`, `volumes[0]: "code:code" is a mount, and the top lists the names of the volumes that the realm owns`},
		{"a bare name in a realm", in(`"volumes":["code"]`), `realms.a.volumes[0]: "code" is no mount: a realm takes SOURCE:NAME, SOURCE:NAME:ro or SOURCE:NAME:rw`},
		{"a wrong mode", in(`"volumes":["c:c:x"]`), `realms.a.volumes[0]: "c:c:x" is no mount: a realm takes SOURCE:NAME, SOURCE:NAME:ro or SOURCE:NAME:rw`},
		{"a path in bind", in(`"bind":{"find":"search/find"}`), `realms.a.bind.find: "search/find" is a path, and a stated realm takes only a name that its maker lends; its inward names are in its own text`},
		{"a path in a list of bind", in(`"bind":["search/find"]`), `realms.a.bind[0]: "search/find" is a path, and a stated realm takes only a name that its maker lends; its inward names are in its own text`},
		{"a bare name at the top", `{` + p + `,"bind":{"a":"b"}}`, `bind.a: "b" is no path REALM/.../NAME with no leading "/"`},
		{"a leading slash", `{` + p + `,"bind":{"a":"/b/c"}}`, `bind.a: "/b/c" is no path REALM/.../NAME with no leading "/"`},
		{"an empty source", in(`"images":{"base":""}`), `realms.a.images.base: the source is empty`},
		{"a path as a realm", `{` + p + `,"realms":{"a/b":{}}}`, `realms["a/b"]: "a/b" is not the name of a realm: one part, a lower-case letter, then lower-case letters, digits or "-", at most 63 bytes`},
		{"a wrong daemon name", in(`"daemons":{"D":{"image":"x"}}`), `realms.a.daemons.D: "D" is not the name of a daemon: one part, a lower-case letter, then lower-case letters, digits or "-", at most 63 bytes`},
		{"a daemon with no image", daemon(``), `realms.a.daemons.d: the member "image" is missing`},
		{"a device twice", daemon(`"image":"x","devices":["g","g"]`), `realms.a.daemons.d.devices[1]: "g" is given twice`},
		{"a value in a name", in(`"env":{"TOKEN=secret":""}`), `realms.a.env` + noVariable},
		{"a value in a daemon's name", daemon(`"image":"x","env":{"TOKEN: secret":""}`), `realms.a.daemons.d.env` + noVariable},
		{"a value in a name of a number", in(`"env":{"TOKEN=secret":1}`), `realms.a.env` + noVariable},
		{"a value in a daemon's name of a number", daemon(`"image":"x","env":{"TOKEN=secret":1}`), `realms.a.daemons.d.env` + noVariable},
		{"a value in a name given twice", in(`"env":{"TOKEN=secret":"","TOKEN=secret":""}`), `realms.a.env` + noVariable},
		{"a value in a daemon's name given twice", daemon(`"image":"x","env":{"TOKEN=secret":"","TOKEN=secret":""}`), `realms.a.daemons.d.env` + noVariable},
		{"a value in a name of an object", in(`"env":{"TOKEN=secret":{"x":1,"x":2}}`), `realms.a.env` + noVariable},
		{"a value that is an object", in(`"env":{"K":{"secret":1,"secret":2}}`), `realms.a.env.K: a member is given twice`},
		{"a value deep in an object", in(`"env":{"K":{"secret":{"x":1,"x":2}}}`), `realms.a.env.K: a member is given twice`},
		{"a list for env", in(`"env":[{"TOKEN=secret":1,"TOKEN=secret":2}]`), `realms.a.env: a member is given twice`},
		{"a value in an env at the top", `{` + p + `,"env":{"TOKEN=secret":1,"TOKEN=secret":2}}`, `env` + noVariable},
		{"a value in an env of another case", in(`"Env":{"TOKEN=secret":1,"TOKEN=secret":2}`), `realms.a.Env` + noVariable},
		{"a realm with the name env", `{` + p + `,"realms":{"env":{"workdir":"/a","workdir":"/b"}}}`, `realms.env: the member "workdir" is given twice`},
		{"a value in a realm with the name env", `{` + p + `,"realms":{"env":{"env":{"TOKEN=secret":1}}}}`, `realms.env.env` + noVariable},
		{"a served name twice", daemon(`"image":"x","serve":["g","g"]`), `realms.a.daemons.d.serve[1]: "g" is given twice`},
		{"too large", "{" + strings.Repeat(" ", maxText), "the text is larger than 1 MiB"},
	} {
		// The socket does not exist: a call would be refused as unavailable.
		code, out, errb := applyAt("/nonexistent/sealab.sock", c.text, "--check", "-")
		wantRefusal(t, c.name, code, out, errb, 1, "invalid_argument: standard input: "+c.message, "")
	}
	code, out, errb := applyAt("/nonexistent/sealab.sock", "", "--check", "/nonexistent/blog.json")
	wantRefusal(t, "a missing file", code, out, errb, 1, "not_found: open /nonexistent/blog.json: no such file or directory", "")
	dir := t.TempDir()
	code, out, errb = applyAt("/nonexistent/sealab.sock", "", "--check", dir)
	wantRefusal(t, "a directory", code, out, errb, 1, "invalid_argument: read "+dir+": is a directory", "")
}

func TestApplyMisuse(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	h.must(t, "realm", "new", "dev", "--bind", "sealab.realm", "--bind", "sealab.task", "--image", "runs")
	socket := readOnly(t, h, h.task(t, "dev"), nil)
	usage := usageOf(realmApplyHelp)
	const text = `{"protocol":"sealab.olix0r.net/realm/v1"}`
	for _, c := range []struct {
		name, socket, message string
		args                  []string
	}{
		{"neither", socket, `"sealab realm apply" needs FILE, --print or --check FILE`, nil},
		{"both", socket, `"sealab realm apply" takes FILE, --print or --check, one of them`, []string{"--print", "--check", "-"}},
		{"a FILE and --print", socket, `"sealab realm apply" takes FILE, --print or --check, one of them`, []string{"--print", "x"}},
		{"a FILE and --check", socket, `"sealab realm apply" takes FILE, --print or --check, one of them`, []string{"--check", "-", "x"}},
		{"two FILEs", socket, `"sealab realm apply" takes one FILE, and "y" is a second`, []string{"x", "y"}},
		{"apply on the host", h.root, `"sealab realm apply" acts in the realm of a task: the root has no text`, []string{"-"}},
		{"--realm", socket, `"--realm" is not a flag of "sealab realm apply"; apply acts on the realm of its task: sealab task run --realm NAME IMAGE -- sealab realm apply`, []string{"--print", "--realm", "dev"}},
		{"print on the host", h.root, `"sealab realm apply" acts in the realm of a task: the root has no text`, []string{"--print"}},
		{"check on the host", h.root, `"sealab realm apply" acts in the realm of a task: the root has no text`, []string{"--check", "-"}},
	} {
		code, out, errb := applyAt(c.socket, text, c.args...)
		wantRefusal(t, c.name, code, out, errb, 2, "invalid_argument: "+c.message, usage)
	}
	var w, e bytes.Buffer
	if code := Run([]string{"apply"}, strings.NewReader(""), &w, &e, at(socket)); code != 2 || !strings.Contains(e.String(), `"apply" is no noun; the noun is realm`) {
		t.Errorf("sealab apply: exit %d, stderr %q", code, e.String())
	}
}

// A text that gives one path as a name of today and as the path is refused:
// the two are one left side, and no order of them says which bind stands.
func TestApplyRefusesATextThatGivesAPathInTwoForms(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	h.must(t, "realm", "new", "dev", "--bind", "sealab.realm", "--bind", "sealab.task", "--image", "runs")
	socket := readOnly(t, h, h.task(t, "dev"), nil)
	const text = `{"protocol":"sealab.olix0r.net/realm/v1","realms":{"a":{"bind":{"sealab.task":"/sys/task","/sys/task":"/sys/realm"}}}}`
	for _, args := range [][]string{{"--check", "-"}, {"-"}} {
		code, out, errb := applyAt(socket, text, args...)
		wantRefusal(t, strings.Join(args, " "), code, out, errb, 1, "invalid_argument: standard input: realms.a.bind: the path /sys/task is given twice", "")
	}
}

// A realm that lacks sealab.realm cannot read its inside.
func TestApplyInARealmWithoutSealabRealm(t *testing.T) {
	t.Parallel()
	h := newTestHost(t)
	h.must(t, "realm", "new", "bare", "--image", "runs")
	code, out, errb := h.in(h.task(t, "bare"), "realm", "apply", "--print")
	wantRefusal(t, "apply --print", code, out, errb, 1, "not_found: realm bare does not hold /sys/realm", "")
}

// The order of the devices and of the served names of a daemon says nothing,
// and a variable with an empty value is a variable.
func TestApplyComparesListsAsSetsAndAnEmptyVariable(t *testing.T) {
	t.Parallel()
	parse := func(realm string) *realmText {
		text, err := parseText([]byte(`{"protocol":"sealab.olix0r.net/realm/v1","realms":{"a":{` + realm + `}}}`))
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	ordered := parse(`"daemons":{"d":{"image":"x","devices":["a","b"],"serve":["c","d"]}}`)
	reversed := parse(`"daemons":{"d":{"image":"x","devices":["b","a"],"serve":["d","c"]}}`)
	if got := differences(ordered, reversed); len(got) != 0 {
		t.Errorf("the same devices and names in another order differ: %+v", got)
	}
	got := differences(parse(`"env":{"EMPTY":""}`), parse(``))
	if len(got) != 1 || got[0].line() != "env a EMPTY: missing" {
		t.Errorf("an empty variable that the realm lacks: %+v", got)
	}
}

// referenceOfText is the section of the reference about a text.
func referenceOfText(t *testing.T) string {
	t.Helper()
	doc, err := os.ReadFile("../../docs/reference/realms.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(doc), "\n## A realm's inside as a text\n")
	section, _, closed := strings.Cut(section, "\n## ")
	if !ok || !closed {
		t.Fatal("the reference has no section about a text")
	}
	return section
}

// The example of the reference is a text that apply reads.
func TestTheExampleTextOfTheReferenceIsRead(t *testing.T) {
	t.Parallel()
	_, example, found := strings.Cut(referenceOfText(t), "\n```json\n")
	example, _, closed := strings.Cut(example, "\n```\n")
	if !found || !closed {
		t.Fatal("the reference has no example of a text")
	}
	if _, err := parseText([]byte(example)); err != nil {
		t.Errorf("the example of the reference is refused: %v", err)
	}
}

// The sample output of --check in the reference is what the command writes of a
// text that differs from the realm of applyHost.
func TestTheSampleOfCheckInTheReferenceIsWhatItWrites(t *testing.T) {
	t.Parallel()
	h, id := applyHost(t)
	var text map[string]any
	if err := json.Unmarshal([]byte(printedInside), &text); err != nil {
		t.Fatal(err)
	}
	object := func(v any) map[string]any { return v.(map[string]any) }
	realms := object(text["realms"])
	search := object(realms["search"])
	daemons := object(search["daemons"])
	text["volumes"] = []string{"cache", "index"}
	object(text["bind"])["/find"] = "search/nothing"
	delete(realms, "other")
	object(search["env"])["DATA_DIR"] = "/vol/other"
	search["processes_max"] = 128
	object(daemons["nightly"])["cron"] = "0 5 * * *"
	delete(daemons, "tick")
	b, err := json.Marshal(text)
	if err != nil {
		t.Fatal(err)
	}
	_, sample, ok := strings.Cut(referenceOfText(t), "writes each difference on one line:\n\n```\n")
	sample, _, closed := strings.Cut(sample, "```\n")
	if !ok || !closed {
		t.Fatal("the reference has no sample of --check")
	}
	if code, out, errb := applyAt(readOnly(t, h, id, nil), string(b), "--check", "-"); code != 3 || errb != "" || out != sample {
		t.Errorf("--check: exit %d, stderr %q, stdout:\n%s\nthe reference shows:\n%s", code, errb, out, sample)
	}
}

func TestTheReferenceGivesTheBoundOfAText(t *testing.T) {
	t.Parallel()
	if want := fmt.Sprintf("A text over %d MiB is refused", maxText>>20); !strings.Contains(referenceOfText(t), want) {
		t.Errorf("the reference does not say: %s", want)
	}
}

// The line of a part that is left out names the realm service in the form that
// apply found, which is its path when the path describes the protocol.
func TestApplyPrintNamesTheRealmServiceByItsPath(t *testing.T) {
	t.Parallel()
	h, id := applyHost(t)
	today := readOnly(t, h, id, func(answer map[string]any) {
		if answer["name"] != "search" {
			return
		}
		for _, e := range answer["images"].([]any) {
			delete(e.(map[string]any), "given")
		}
	})
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.Out.URL.Scheme, r.Out.URL.Host = "http", "sealab"
		},
		Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", today)
		}},
	}
	socket := servicetest.Listen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/sys/realm" {
			io.WriteString(w, `{"service":"/sys/realm","protocol":"sealab.olix0r.net/realm/v1","description":"A stand-in.","endpoints":[]}`)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	code, _, errb := applyAt(socket, "", "--print")
	want := "sealab: image runs of realm search is left out: /sys/realm/Show gives no word for it\n"
	if code != 1 || errb != want {
		t.Errorf("exit %d, stderr:\n%s\nwant:\n%s", code, errb, want)
	}
}
