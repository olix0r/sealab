package service_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// A handler of an endpoint in another format can copy the request's headers
// onward, so it gets no header whose name starts with Sealab-, in any letter
// case.
func TestAStreamHandlerGetsNoSealabHeader(t *testing.T) {
	got := make(chan http.Header, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Clone()
	}))
	defer upstream.Close()
	pass := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out, err := http.NewRequestWithContext(r.Context(), http.MethodPost, upstream.URL, nil)
		if err != nil {
			t.Error(err)
			return
		}
		out.Header = r.Header.Clone()
		resp, err := upstream.Client().Do(out)
		if err != nil {
			t.Error(err)
			return
		}
		io.Copy(w, resp.Body)
		resp.Body.Close()
	})
	for name, call := range map[string]service.Call{"Stream": service.Stream(pass), "Switching": service.Switching(pass)} {
		t.Run(name, func(t *testing.T) {
			h := service.Handler(service.Service{
				Name: "test.Pass", Description: "Passes.",
				Endpoints: []service.Endpoint{{Name: "Call", Description: "Passes.", Call: call}},
			})
			req := servicetest.NewRequest("/ab/cd", "POST", "/test.Pass/Call", "")
			req.Header.Set("Sealab-Duplex", "1")
			req.Header["sealab-anything"] = []string{"x"}
			req.Header.Set("Sealabs-Own", "kept")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				t.Fatalf("the answer is %d %s", w.Code, w.Body.String())
			}
			header := <-got
			for name := range header {
				if strings.HasPrefix(strings.ToLower(name), "sealab-") {
					t.Errorf("the upstream received %s: %q", name, header[name])
				}
			}
			if header.Get("Sealabs-Own") != "kept" {
				t.Errorf("the upstream received Sealabs-Own %q, want the caller's", header.Get("Sealabs-Own"))
			}
		})
	}
}
