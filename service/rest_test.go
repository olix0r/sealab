package service_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// A request two or three parts below the name reaches the endpoint of the
// first, and Rest gives it what follows, to a typed endpoint and to a stream.
func TestHandlerGivesAPathBelowAnEndpointWithItsRest(t *testing.T) {
	type out struct {
		Rest string `json:"rest"`
	}
	h := service.Handler(service.Service{Name: "graph", Endpoints: []service.Endpoint{
		{Name: "Typed", Call: service.Typed(func(ctx context.Context, _ struct{}) (out, error) {
			return out{service.Rest(ctx)}, nil
		}), TakesRest: true},
		{Name: "Stream", Call: service.Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `{"rest":"`+service.Rest(r.Context())+`"}`)
		})), TakesRest: true},
	}})
	do := func(method, path string) (int, string) {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set(service.ScopeHeader, "/")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	for _, ep := range []string{"Typed", "Stream"} {
		for below, rest := range map[string]string{"": "", "/a": "a", "/a/b.c": "a/b.c"} {
			path := "/graph/" + ep + below
			if code, body := do("POST", path); code != 200 || body != `{"rest":"`+rest+`"}` {
				t.Errorf("POST %s: %d %s, want the rest %q", path, code, body, rest)
			}
		}
		for _, below := range []string{"/", "//a", "/../a", "/.", "/a/"} {
			if code, body := do("POST", "/graph/"+ep+below); code != 404 {
				t.Errorf("POST /graph/%s%s: %d %s, want 404", ep, below, code, body)
			}
		}
		if code, body := do("GET", "/graph/"+ep+"/a"); code != 400 {
			t.Errorf("GET below the name: %d %s", code, body)
		}
	}
	if code, _ := do("POST", "/graph/None/a"); code != 404 {
		t.Errorf("POST /graph/None/a: %d", code)
	}
}

// An endpoint that does not say that it takes a rest answers not_found for a
// path below it (point 6 of the forms), typed or a stream, and runs for its own
// path.
func TestHandlerAnswersNotFoundBelowAnEndpointThatTakesNoRest(t *testing.T) {
	var runs int
	h := service.Handler(service.Service{Name: "graph", Endpoints: []service.Endpoint{
		{Name: "Typed", Call: service.Typed(func(context.Context, struct{}) (struct{}, error) {
			runs++
			return struct{}{}, nil
		})},
		{Name: "Stream", Call: service.Stream(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { runs++ }))},
	}})
	do := func(method, path string) int {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set(service.ScopeHeader, "/")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}
	for _, ep := range []string{"Typed", "Stream"} {
		for _, method := range []string{"POST", "GET"} {
			if code := do(method, "/graph/"+ep+"/a"); code != 404 {
				t.Errorf("%s below %s: %d, want 404", method, ep, code)
			}
		}
		if code := do("POST", "/graph/"+ep); code != 200 {
			t.Errorf("POST %s: %d", ep, code)
		}
	}
	if runs != 2 {
		t.Errorf("the endpoints ran %d times, want 2", runs)
	}
}
