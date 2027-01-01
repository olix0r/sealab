package proxy

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/find/findtest"
	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
)

// The proxy reads a model and the intake of telemetry at their paths alone, and
// reads no set. With the paths it reads no GET /.
func TestTheProxyFindsItsServicesByTheirPathsAlone(t *testing.T) {
	for _, c := range []struct {
		says                   string
		layout                 findtest.Layout
		model, telemetry, fail string
	}{
		{says: "paths", layout: findtest.Paths, model: "/s/messages", telemetry: "/s/telemetry"},
		{says: "another protocol", layout: findtest.Other, fail: "this realm's name /s/messages is held by a service of another protocol (the protocol example.com/other/v1), and the kind anthropic speaks anthropic.com/messages/v1: " +
			"the maker of this realm binds a service of the protocol anthropic.com/messages/v1 under another path, with sealab realm bind REALM --bind /s/OTHER=SOURCE, and sets SEALAB_PROXY_ANTHROPIC_SERVICE to /s/OTHER"},
	} {
		t.Run(c.says, func(t *testing.T) {
			s := &findtest.Stand{Layout: c.layout, Refuse: c.layout == findtest.Paths}
			r := newRun(t, standIn(t, s), holdScript)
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
			if s.Count("GET /s") != 0 || s.Count("GET /s/messages") != 1 || s.Count("GET /s/telemetry") != 1 {
				t.Errorf("saw %v, want one GET of each path", s.Seen())
			}
			if c.layout == findtest.Paths && s.Count("GET /") != 0 {
				t.Errorf("saw %v, want no GET /", s.Seen())
			}
		})
	}
}

// A socket that serves the intake by an earlier Linker's name alone, or another
// protocol at its path, gives no address of OTLP, and the proxy asks for no
// list to find one.
func TestTheProxyTakesNoIntakeFromTheList(t *testing.T) {
	for says, layout := range map[string]findtest.Layout{"names": findtest.Names, "another protocol": findtest.Other} {
		t.Run(says, func(t *testing.T) {
			s := &findtest.Stand{Layout: layout}
			h := holds(context.Background(), standIn(t, s), nil, ReadTimeout)
			if h.Telemetry != "" || s.Count("GET /s/telemetry") != 1 {
				t.Errorf("Telemetry = %q, want none; saw %v", h.Telemetry, s.Seen())
			}
		})
	}
}

// The variable of a kind takes a path of the realm. The proxy reads the
// description at that path, and looks in no set and in no list for it.
func TestTheVariableOfAKindTakesAPath(t *testing.T) {
	const variable = "SEALAB_PROXY_ANTHROPIC_SERVICE="
	s := &findtest.Stand{Layout: findtest.Paths, Described: map[string]string{
		"/guard/budget": "anthropic.com/messages/v1", "/guard/other": "example.com/other/v1",
	}}
	r := newRun(t, standIn(t, s), holdScript)
	r.c.otlpAddress = freeAddress(t)
	r.c.Environ = append(r.c.Environ, variable+"/guard/budget")
	status, err := r.during(t, func() {
		resp, err := r.anthropicAddress().Post("http://localhost/v1/messages", "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Error(err)
			return
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	})
	if err != nil || status != 3 {
		t.Fatalf("status %d, %v: %s", status, err, r.errput())
	}
	if s.Count("POST /guard/budget/Messages") != 1 || s.Count("GET /guard/budget") != 1 {
		t.Errorf("saw %v, want one GET and one call of /guard/budget", s.Seen())
	}
	for value, wants := range map[string][]string{
		"/guard/none":  {"holds no name /guard/none"},
		"/guard/other": {"this realm's name /guard/other is held by a service of another protocol (the protocol example.com/other/v1)", "--bind /guard/OTHER=SOURCE", "to /guard/OTHER"},
		"guard/none":   {"holds no name /guard/none"},
		"/guard//x":    {"does not hold a path of the realm"},
		"./guard":      {"does not hold a path of the realm"},
	} {
		r := newRun(t, standIn(t, s), `: > "$DIR/ran"`)
		r.c.Environ = append(r.c.Environ, variable+value)
		status, err := r.runBounded(t)
		for _, want := range wants {
			if status != 1 || err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: status %d, %v, want %q", value, status, err, want)
			}
		}
	}
}

// A failed read of one path fails the kind of that path alone: a kind whose
// variable gives another path is served, and so is the address of telemetry.
func TestAPathIsServedWhenTheReadOfAnotherFails(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths, Described: map[string]string{"/guard/budget": "anthropic.com/messages/v1"}}
	down := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/s/responses" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		s.ServeHTTP(w, r)
	})
	r := newRun(t, standIn(t, down), holdScript)
	r.c.Environ = append(r.c.Environ, "SEALAB_PROXY_ANTHROPIC_SERVICE=/guard/budget")
	r.c.otlpAddress = freeAddress(t)
	status, err := r.during(t, func() {
		for client, url := range map[*http.Client]string{
			r.anthropicAddress(): "http://localhost/v1/messages",
			http.DefaultClient:   "http://" + r.c.otlpAddress + "/v1/traces",
		} {
			resp, err := client.Post(url, "application/json", strings.NewReader("{}"))
			if err != nil {
				t.Error(err)
				continue
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("%s: status %d", url, resp.StatusCode)
			}
		}
	})
	if err != nil || status != 3 {
		t.Fatalf("status %d, %v: %s", status, err, r.errput())
	}
	if s.Count("POST /guard/budget/Messages") != 1 {
		t.Errorf("saw %v, want one call of /guard/budget", s.Seen())
	}
	if e := r.errput(); !strings.Contains(e, "a kind is not served, because the proxy cannot read its path") || !strings.Contains(e, "the description of /s/responses with status 503") {
		t.Errorf("standard error: %q", e)
	}
}

// A required kind whose path the realm does not hold is named by that path, in
// the words of bindLine with the realm's name.
func TestAKindThatTheRealmLacksIsNamedByItsPath(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Paths}
	r := newRun(t, standIn(t, s), `: > "$DIR/ran"`)
	r.c.Environ = append(r.c.Environ, "SEALAB_PROXY_ANTHROPIC_SERVICE=/s/llama")
	status, err := r.runBounded(t)
	for _, want := range []string{"holds no name /s/llama", "--bind /s/llama=SOURCE", "the realm work,"} {
		if status != 1 || err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("status %d, %v, want %q", status, err, want)
		}
	}
}

// The proxy takes a model from its path alone. A realm that holds the
// service in its list, at /anthropic, holds no model, and the line says to bind
// /s/messages. A set at /s or at /model changes nothing.
func TestAModelThatOnlyTheListHoldsIsNotServed(t *testing.T) {
	const variable = "SEALAB_PROXY_ANTHROPIC_SERVICE="
	for says, c := range map[string]struct {
		body, env string
		at        string
		model     string
	}{
		"no set":             {model: "/s/messages"},
		"no set, a variable": {env: "/s/messages", model: "/s/messages"},
		"a set at /s":        {at: "/s", body: `{"entries":[{"service":"/s/messages","protocol":"anthropic.com/messages/v1"}]}`, model: "/s/messages"},
		"a model at /model":  {at: "/model", body: `{"entries":[{"service":"/model/anthropic","protocol":"anthropic.com/messages/v1"}]}`, model: "/s/messages"},
	} {
		t.Run(says, func(t *testing.T) {
			s := &findtest.Stand{Layout: findtest.Names}
			odd := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if c.at != "" && r.URL.Path == c.at {
					io.WriteString(w, c.body)
					return
				}
				s.ServeHTTP(w, r)
			})
			r := newRun(t, standIn(t, odd), `: > "$DIR/ran"`)
			r.c.otlpAddress = freeAddress(t)
			r.c.Require = []string{"anthropic"}
			if c.env != "" {
				r.c.Environ = append(r.c.Environ, variable+c.env)
			}
			status, err := r.runBounded(t)
			for _, want := range []string{"holds no name " + c.model, "--bind " + c.model + "=SOURCE", "the realm work,"} {
				if status != 1 || err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("status %d, %v, want %q", status, err, want)
				}
			}
		})
	}
}

// An answer of GET of a kind's path that is neither not_found nor JSON is the
// failure that the line gives: it says nothing of what the realm holds there.
func TestAFailedReadOfAModelIsTheError(t *testing.T) {
	for says, c := range map[string]struct {
		status     int
		body, want string
	}{
		"unavailable": {http.StatusServiceUnavailable, ``, "the description of /s/messages with status 503"},
		"no JSON":     {http.StatusOK, `broken`, "answered GET /s/messages with no JSON"},
	} {
		t.Run(says, func(t *testing.T) {
			s := &findtest.Stand{Layout: findtest.Names}
			odd := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/s/messages" {
					w.WriteHeader(c.status)
					io.WriteString(w, c.body)
					return
				}
				s.ServeHTTP(w, r)
			})
			r := newRun(t, standIn(t, odd), `: > "$DIR/ran"`)
			r.c.Require = []string{"anthropic"}
			status, err := r.runBounded(t)
			if status != 1 || err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("status %d, %v, want %q", status, err, c.want)
			}
		})
	}
}

// An error of sealab's own to the read of a kind's path does not say that the
// realm holds the path: the Linker can answer so for any path. Each kind that
// is not required gets a line of its own with the message, and the command
// runs.
func TestAnErrorOfSealabsToTheReadOfAKindsPathGivesALineForEachKind(t *testing.T) {
	const message = "the realm is answering other requests for descriptions"
	s := &findtest.Stand{Layout: findtest.Names}
	busy := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, k := range Kinds {
			if r.URL.Path == k.DefaultService {
				w.WriteHeader(http.StatusServiceUnavailable)
				io.WriteString(w, `{"code":"unavailable","message":"`+message+`"}`)
				return
			}
		}
		s.ServeHTTP(w, r)
	})
	r := newRun(t, standIn(t, busy), `: > "$DIR/ran"`)
	status, err := r.runBounded(t)
	if status != 0 || err != nil || !r.ran() {
		t.Fatalf("status %d, %v, ran %v", status, err, r.ran())
	}
	var want []string
	for _, k := range r.c.kinds {
		want = append(want, fmt.Sprintf("%s: the kind %s is not served: the realm socket cannot describe this realm's name %s now, so the proxy does not know what the realm holds there: %s", Name, k.Name, k.DefaultService, message))
	}
	if got := strings.Split(strings.TrimSuffix(r.errput(), "\n"), "\n"); !slices.Equal(got, want) {
		t.Errorf("standard error holds the %d lines %q, want %q", len(got), got, want)
	}
}

// A realm that describes an intake at the path from before, and none at
// /s/telemetry, gives no address of OTLP.
func TestTheProxyTakesNoIntakeAtAnOtherPath(t *testing.T) {
	s := &findtest.Stand{Layout: findtest.Names, Described: map[string]string{"/telemetry/write": otlp.Protocol}}
	h := holds(context.Background(), standIn(t, s), nil, ReadTimeout)
	if h.Telemetry != "" {
		t.Errorf("Telemetry = %q, want none; saw %v", h.Telemetry, s.Seen())
	}
}
