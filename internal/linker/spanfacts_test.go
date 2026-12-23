package linker

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// factsBody is the body that the services below answer with.
var factsBody = strings.Repeat("0123456789", 5000)

// callWithFacts makes the task call serviceA/Echo through client, which serves
// handler behind Upstream, and returns the answer and the span of the call.
func callWithFacts(t *testing.T, handler http.Handler, h2 bool) (*http.Response, string, map[string]any) {
	t.Helper()
	got := make(chan sent, 16)
	socket := serveUnix(t, handler)
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services.(*fakeHost).put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
		c.Services.(*fakeHost).put(serviceA, Upstream(socket))
	})
	id := startTask(t, rootCaller(l), `["`+serviceA+`"]`)
	next(t, got) // the span of Spawn
	sock := socketOf(dir, id)
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	if h2 {
		client = clientH2(sock)
	}
	resp, err := client.Post("http://sealab/"+serviceA+"/Echo", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body), next(t, got).spans[0]
}

func TestTheSpanOfACallHoldsTheFactsOfTheService(t *testing.T) {
	svc := service.Service{Name: serviceA, Endpoints: []service.Endpoint{{
		Name: "Echo", Description: "Answers.",
		Call: service.Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f := service.FactsOf(r.Context())
			f.Add("gen_ai.usage.output_tokens", "42")
			f.Add("gen_ai.response.model", "m-1.5")
			io.WriteString(w, factsBody)
		})),
	}}}
	for name, h2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
		t.Run(name, func(t *testing.T) {
			resp, body, sp := callWithFacts(t, service.Handler(svc), h2)
			if body != factsBody {
				t.Errorf("the caller gets %d bytes, want %d", len(body), len(factsBody))
			}
			if len(resp.Trailer) != 0 && resp.Trailer.Get(service.FactsTrailer) != "" {
				t.Errorf("the caller gets the trailer %v", resp.Trailer)
			}
			if v := attrValue(sp, "gen_ai.usage.output_tokens"); v["intValue"] != "42" || len(v) != 1 {
				t.Errorf("the whole number is %v, want the intValue \"42\"", v)
			}
			if v := attrValue(sp, "gen_ai.response.model"); v["stringValue"] != "m-1.5" || len(v) != 1 {
				t.Errorf("the word is %v, want the stringValue \"m-1.5\"", v)
			}
			if attrValue(sp, "sealab.facts_dropped") != nil {
				t.Error("the span says that the list was dropped")
			}
		})
	}
}

func TestTheSpanOfACallSaysThatABrokenListWasDropped(t *testing.T) {
	const secret = "secret.key=sec ret"
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(http.TrailerPrefix+service.FactsTrailer, secret)
		io.WriteString(w, factsBody)
	})
	for name, h2 := range map[string]bool{"HTTP/1.1": false, "HTTP/2": true} {
		t.Run(name, func(t *testing.T) {
			_, body, sp := callWithFacts(t, h, h2)
			if body != factsBody {
				t.Errorf("the caller gets %d bytes, want %d", len(body), len(factsBody))
			}
			if v := attrValue(sp, "sealab.facts_dropped"); v["boolValue"] != true {
				t.Errorf("sealab.facts_dropped is %v, want boolValue true", v)
			}
			list, _ := sp["attributes"].([]any)
			for _, a := range list {
				kv, _ := a.(map[string]any)
				v, _ := kv["value"].(map[string]any)
				for _, x := range v {
					if s, ok := x.(string); ok && strings.Contains(s, "sec") {
						t.Errorf("the attribute %v holds a byte of the trailer", kv)
					}
				}
				if k, _ := kv["key"].(string); strings.Contains(k, "secret") {
					t.Errorf("the attribute %v holds a byte of the trailer", kv)
				}
			}
		})
	}
}

// A key that the span of a call states is no key of a fact, so a service
// cannot state it. error.type is a key of the span of a life.
func TestTheKeysOfTheSpanOfACallAreNoFactKeys(t *testing.T) {
	sp := spanOf("/", "Echo")
	sp.traceBy = service.TraceByLinker
	sp.factsDropped = true
	spans := exportOf([]callSpan{sp})["resourceSpans"].([]any)[0].(map[string]any)["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any)
	attrs := spans[0].(map[string]any)["attributes"].([]any)
	if len(attrs) < 8 {
		t.Fatalf("the span has %d attributes, want at least 8", len(attrs))
	}
	for _, a := range attrs {
		key := a.(map[string]any)["key"].(string)
		if _, err := service.ReadFacts(http.Header{service.FactsTrailer: {key + "=1"}}); err == nil {
			t.Errorf("ReadFacts takes the key %s, which the span states itself", key)
		}
	}
}

// A value is a number only when it has digits alone, no leading zero, and
// fits an int64: the telemetry service reads a count from the intValue.
func TestAFactIsAnIntValueOnlyForAWholeNumber(t *testing.T) {
	sp := spanOf("/", "Echo")
	for _, v := range []string{"0", "7", "9223372036854775807", "007", "9223372036854775808", "1.5", "12a", "m-1"} {
		sp.facts = append(sp.facts, service.Fact{Key: "k" + v[:1] + "." + strings.ReplaceAll(v, ".", "_"), Value: v})
	}
	spans := exportOf([]callSpan{sp})["resourceSpans"].([]any)[0].(map[string]any)["scopeSpans"].([]any)[0].(map[string]any)["spans"].([]any)
	for _, f := range sp.facts {
		_, isInt := attrValue(spans[0].(map[string]any), f.Key)["intValue"]
		if want := strings.Contains("0 7 9223372036854775807", f.Value); isInt != want {
			t.Errorf("%q is an intValue: %v, want %v", f.Value, isInt, want)
		}
	}
}
