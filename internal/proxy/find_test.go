package proxy

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/find/findtest"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// The proxy takes a model from the set /model, and searches GET / when there
// is no set. It takes the intake of telemetry by its path, and else by today's
// name. With the paths it reads no GET /.
func TestTheProxyFindsItsServicesByTheirPathsFirst(t *testing.T) {
	for _, c := range []struct {
		says                   string
		layout                 findtest.Layout
		model, telemetry, fail string
	}{
		{says: "paths", layout: findtest.Paths, model: "/model/anthropic", telemetry: "/telemetry/write"},
		{says: "names", layout: findtest.Names, model: "/anthropic", telemetry: "/sealab.telemetry.write"},
		{says: "another protocol", layout: findtest.Other, telemetry: "/sealab.telemetry.write", fail: "this realm's name /model/anthropic is held by a service of another protocol (the protocol example.com/other/v1), and the kind anthropic speaks anthropic.com/messages/v1: " +
			"the maker of this realm binds a service of the protocol anthropic.com/messages/v1 under another name of the set, with sealab realm bind REALM --bind /model/OTHER=SOURCE, and sets SEALAB_PROXY_ANTHROPIC_SERVICE to OTHER"},
	} {
		t.Run(c.says, func(t *testing.T) {
			s := &findtest.Stand{Layout: c.layout, Refuse: c.layout == findtest.Paths}
			r := newRun(t, servicetest.Listen(t, s), holdScript)
			r.c.otlpAddress = freeAddress(t)
			if c.fail != "" {
				r.c.Require = []string{"anthropic"}
				status, err := r.runBounded(t)
				if status != 1 || err == nil || !strings.Contains(err.Error(), c.fail) {
					t.Errorf("status %d, %v, want %q", status, err, c.fail)
				}
				return
			}
			status, err := r.during(t, func() {
				post := func(client *http.Client, url string) {
					resp, err := client.Post(url, "application/json", strings.NewReader("{}"))
					if err != nil {
						t.Error(err)
						return
					}
					io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
				}
				post(r.anthropicAddress(), "http://localhost/v1/messages")
				post(http.DefaultClient, "http://"+r.c.otlpAddress+"/v1/traces")
			})
			if err != nil || status != 3 {
				t.Fatalf("status %d, %v: %s", status, err, r.errput())
			}
			if s.Count("POST "+c.model+"/Messages") != 1 || s.Count("POST "+c.telemetry+"/Traces") != 1 {
				t.Errorf("saw %v, want a call of %s and of %s", s.Seen(), c.model, c.telemetry)
			}
			if s.Count("GET /model") != 1 || s.Count("GET /telemetry/write") != 1 {
				t.Errorf("saw %v, want one GET of each path", s.Seen())
			}
			if c.layout == findtest.Paths && s.Count("GET /") != 0 {
				t.Errorf("saw %v, want no GET /", s.Seen())
			}
		})
	}
}

// A required kind that the set /model does not hold is named by its path, in
// the words of bindLine with the realm's name.
func TestAKindThatTheSetLacksIsNamedByItsPath(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	r := newRun(t, servicetest.Listen(t, s), `: > "$DIR/ran"`)
	r.c.Environ = append(r.c.Environ, "SEALAB_PROXY_ANTHROPIC_SERVICE=llama")
	status, err := r.runBounded(t)
	for _, want := range []string{"holds no name /model/llama", "--bind /model/llama=SOURCE", "the realm work,"} {
		if status != 1 || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("status %d, %v, want %q", status, err, want)
		}
	}
}

// Only a set with entries takes the place of GET /. At any other answer to
// GET /model the proxy searches GET / for the model, as it does for
// not_found.
func TestAnyAnswerThatIsNoSetLeavesTheSearchOfTheList(t *testing.T) {
	for says, answer := range map[string]struct {
		status int
		body   string
	}{
		"a server named model": {http.StatusOK, `{"service":"/model","description":"A server.","endpoints":[]}`},
		"unavailable":          {http.StatusServiceUnavailable, `{"code":"unavailable","message":"down"}`},
		"another error":        {http.StatusInternalServerError, `broken`},
		"no JSON":              {http.StatusOK, `broken`},
	} {
		t.Run(says, func(t *testing.T) {
			s := &findtest.Stand{Layout: findtest.Names}
			odd := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/model" {
					w.WriteHeader(answer.status)
					io.WriteString(w, answer.body)
					return
				}
				s.ServeHTTP(w, r)
			})
			r := newRun(t, servicetest.Listen(t, odd), holdScript)
			r.c.otlpAddress = freeAddress(t)
			r.c.Require = []string{"anthropic"}
			status, err := r.during(t, func() {
				resp, err := r.anthropicAddress().Post("http://localhost/v1/messages", "application/json", strings.NewReader("{}"))
				if err != nil {
					t.Error(err)
					return
				}
				resp.Body.Close()
			})
			if err != nil || status != 3 {
				t.Fatalf("status %d, %v: %s", status, err, r.errput())
			}
			if s.Count("POST /anthropic/Messages") != 1 {
				t.Errorf("saw %v, want a call of /anthropic", s.Seen())
			}
		})
	}
}

// bindLine says "of the root" of a name with parts alone: a name of one part
// can be the last part of a longer one.
func TestBindLineSaysOfTheRootForANameWithParts(t *testing.T) {
	if got := bindLine("anthropic", "p", "team/work"); !strings.Contains(got, "the realm team/work of the root,") {
		t.Errorf("%q", got)
	}
	if got := bindLine("anthropic", "p", "work"); !strings.Contains(got, "the realm work,") || strings.Contains(got, "of the root") {
		t.Errorf("%q", got)
	}
}
