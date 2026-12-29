package proxy

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference"
	"tangled.org/olix0r.net/sealab/internal/inference/anthropic"
	"tangled.org/olix0r.net/sealab/internal/inference/antigravity"
	"tangled.org/olix0r.net/sealab/internal/inference/openai"
	"tangled.org/olix0r.net/sealab/internal/inference/tinker"
)

// A harness gets one error for one status, whether the inference service of its
// provider or the proxy of its task answers it.
func TestTheServiceAndTheProxyOfAProviderGiveOneErrorForAStatus(t *testing.T) {
	anthropicProvider, err := anthropic.Provider(anthropic.KindKey)
	if err != nil {
		t.Fatal(err)
	}
	openaiProvider, err := openai.Provider(openai.KindKey, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	providers := map[string]inference.Provider{
		"anthropic":   anthropicProvider,
		"openai":      openaiProvider,
		"antigravity": antigravity.Provider(time.Now),
		"tinker":      tinker.Provider(time.Now),
	}
	for _, k := range Kinds {
		p, ok := providers[k.Name]
		if !ok {
			t.Errorf("no provider for the kind %s", k.Name)
			continue
		}
		for _, status := range []int{400, 401, 402, 403, 404, 409, 413, 429, 500, 502, 503, 504, 529} {
			service := httptest.NewRecorder()
			p.WriteError(service, inference.Failure{Status: status, Message: "m"})
			proxy := httptest.NewRecorder()
			// The code is sealab's, and a service's own error has none.
			k.Error(proxy, status, "", "m")
			var got, want any
			if err := json.Unmarshal(proxy.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(service.Body.Bytes(), &want); err != nil {
				t.Fatal(err)
			}
			g, _ := json.Marshal(got)
			w, _ := json.Marshal(want)
			if string(g) != string(w) {
				t.Errorf("%s %d: the proxy gives %s, the service %s", k.Name, status, g, w)
			}
		}
	}
}
