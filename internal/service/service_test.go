package service

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

type echoIn struct {
	Word  string `json:"word,omitempty" jsonschema:"The word to return."`
	Times int    `json:"times,omitempty" jsonschema:"How often to say it."`
}

type echoOut struct {
	Word string `json:"word" jsonschema:"The word."`
}

func echoService() Service {
	return Service{
		Name:        "test.Echo",
		Description: "Returns words.",
		Endpoints: []Endpoint{
			{
				Name:        "Say",
				Description: "Returns the word.",
				Examples:    []Example{{Input: `{"word":"hello"}`, Output: `{"word":"hello"}`}},
				Call: Typed(func(_ context.Context, in echoIn) (echoOut, error) {
					if in.Word == "missing" {
						return echoOut{}, Errorf(NotFound, "no word %s", in.Word)
					}
					if in.Word == "broken" {
						return echoOut{}, errors.New("a detail that a client must not see")
					}
					return echoOut{Word: in.Word}, nil
				}),
			},
		},
	}
}

// do sends a request in the scope of the root realm.
func do(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, "http://sealab"+path, strings.NewReader(body))
	r.Header.Set(ScopeHeader, "/")
	h.ServeHTTP(w, r)
	return w
}

func wantError(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var e struct{ Code, Message string }
	if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatalf("body %q is not an error: %v", w.Body.String(), err)
	}
	if w.Code != status || e.Code != code || e.Message == "" {
		t.Fatalf("answer %d %q, want %d %s", w.Code, w.Body.String(), status, code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type %q", ct)
	}
}

func TestACallReturnsTheEndpointsAnswer(t *testing.T) {
	w := do(Handler(echoService()), "POST", "/test.Echo/Say", `{"word":"hello"}`)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"word":"hello"}` {
		t.Fatalf("answer %d %q", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type %q", ct)
	}
}

func TestAnEmptyBodyIsAnEmptyInput(t *testing.T) {
	for _, body := range []string{"", "{}"} {
		w := do(Handler(echoService()), "POST", "/test.Echo/Say", body)
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"word":""}` {
			t.Fatalf("body %q: answer %d %q", body, w.Code, w.Body.String())
		}
	}
}

func TestTheDescriptionHasExactlyTheMembersOfTheContract(t *testing.T) {
	w := do(Handler(echoService()), "GET", "/test.Echo", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	var d map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(d)); !slices.Equal(got, []string{"description", "endpoints", "service"}) {
		t.Fatalf("members %v", got)
	}
	var endpoints []map[string]json.RawMessage
	if err := json.Unmarshal(d["endpoints"], &endpoints); err != nil || len(endpoints) != 1 {
		t.Fatalf("endpoints %s: %v", d["endpoints"], err)
	}
	if got := slices.Sorted(maps.Keys(endpoints[0])); !slices.Equal(got, []string{"description", "examples", "inputSchema", "name", "outputSchema"}) {
		t.Fatalf("endpoint members %v", got)
	}
	want := map[string]string{
		"service":     `"test.Echo"`,
		"description": `"Returns words."`,
	}
	for k, v := range want {
		if string(d[k]) != v {
			t.Errorf("%s is %s, want %s", k, d[k], v)
		}
	}
	e := endpoints[0]
	for k, v := range map[string]string{
		"name":         `"Say"`,
		"description":  `"Returns the word."`,
		"inputSchema":  `{"type":"object","properties":{"word":{"type":"string","description":"The word to return."},"times":{"type":"integer","description":"How often to say it."}},"additionalProperties":false}`,
		"outputSchema": `{"type":"object","properties":{"word":{"type":"string","description":"The word."}},"required":["word"],"additionalProperties":false}`,
		"examples":     `[{"input":{"word":"hello"},"output":{"word":"hello"}}]`,
	} {
		if string(e[k]) != v {
			t.Errorf("%s is\n %s\nwant\n %s", k, e[k], v)
		}
	}
}

func TestAnEndpointWithoutExamplesServesAnEmptyList(t *testing.T) {
	s := echoService()
	s.Endpoints[0].Examples = nil
	w := do(Handler(s), "GET", "/test.Echo", "")
	if !strings.Contains(w.Body.String(), `"examples":[]`) {
		t.Fatalf("description %s", w.Body.String())
	}
}

func TestTheDescriptionDoesNotEscapeHTMLCharacters(t *testing.T) {
	s := echoService()
	s.Description = "Call POST /<service>/<endpoint> & read."
	w := do(Handler(s), "GET", "/test.Echo", "")
	if !strings.Contains(w.Body.String(), `"Call POST /<service>/<endpoint> & read."`) {
		t.Fatalf("description %s", w.Body.String())
	}
}

type requiredIn struct {
	Image  string            `json:"image" jsonschema:"An image."`
	Args   []string          `json:"args,omitempty" jsonschema:"Arguments."`
	Mounts []requiredMount   `json:"mounts,omitempty" jsonschema:"Mounts."`
	Env    map[string]string `json:"env,omitempty" jsonschema:"Variables."`
}

type requiredMount struct {
	Source   string `json:"source" jsonschema:"A source."`
	ReadOnly bool   `json:"read_only,omitempty" jsonschema:"Read only."`
}

func requiredService() Service {
	return Service{Name: "test.Required", Endpoints: []Endpoint{{
		Name: "Take",
		Call: Typed(func(_ context.Context, in requiredIn) (struct{}, error) { return struct{}{}, nil }),
	}}}
}

func TestABodyThatDoesNotFitTheSchemaSaysWhatIsWrong(t *testing.T) {
	h := Handler(requiredService())
	for body, want := range map[string]string{
		`{}`:                          `missing member "image"`,
		`{"image":3}`:                 `at image: want string, got integer`,
		`{"image":"i","IMAGE":"j"}`:   `unknown member "IMAGE"; the members are "image", "args", "mounts", "env"`,
		`{"image":"i","mounts":[{}]}`: `at mounts[]: missing member "source"`,
		`{"image":"i","mounts":[{"source":true}]}`:       `at mounts[].source: want string, got boolean`,
		`{"image":"i","mounts":[{"source":"/a","x":1}]}`: `at mounts[]: unknown member "x"; the members are "source", "read_only"`,
		`{"image":"i","mounts":{}}`:                      `at mounts: want array, got object`,
		`{"image":"i","env":{"A":1}}`:                    `at env.*: want string, got integer`,
		`{"image":"i","args":null}`:                      `at args: want array, got null`,
		`{"image":"i","mounts":null}`:                    `at mounts: want array, got null`,
		`{"image":"i","env":null}`:                       `at env: want object, got null`,
	} {
		w := do(h, "POST", "/test.Required/Take", body)
		wantError(t, w, 400, InvalidArgument)
		var e Error
		json.Unmarshal(w.Body.Bytes(), &e)
		if !strings.Contains(e.Message, want) {
			t.Errorf("body %s: message %q, want it to contain %q", body, e.Message, want)
		}
	}
	for _, body := range []string{`{"image":"i"}`, `{"image":"i","mounts":[],"env":{}}`, `{"image":"i","mounts":[{"source":"/a"}]}`} {
		if w := do(h, "POST", "/test.Required/Take", body); w.Code != http.StatusOK {
			t.Errorf("body %s: answer %d %s", body, w.Code, w.Body.String())
		}
	}
}

func TestAMessageDoesNotEchoALargeValue(t *testing.T) {
	h := Handler(requiredService())
	big := strings.Repeat("a", 4096)
	for _, body := range []string{
		`{"image":["` + big + `"]}`,
		`{"image":{"` + big + `":1}}`,
		`{"image":"i","` + big + `":1}`,
	} {
		w := do(h, "POST", "/test.Required/Take", body)
		wantError(t, w, 400, InvalidArgument)
		if len(w.Body.String()) > 1024 {
			t.Errorf("a message of %d bytes: %.200s", len(w.Body.String()), w.Body.String())
		}
	}
}

func TestTypedRefusesATypeThatIsNotAStruct(t *testing.T) {
	for name, f := range map[string]func(){
		"pointer input": func() {
			Typed(func(context.Context, *echoIn) (echoOut, error) { return echoOut{}, nil })
		},
		"map output": func() {
			Typed(func(context.Context, echoIn) (map[string]string, error) { return nil, nil })
		},
		"an unsupported member": func() {
			Typed(func(context.Context, struct{ C chan int }) (echoOut, error) { return echoOut{}, nil })
		},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: Typed did not panic", name)
				}
			}()
			f()
		}()
	}
}

func TestErrors(t *testing.T) {
	h := Handler(echoService())
	wantError(t, do(h, "POST", "/test.Echo/Say", `{"word":"missing"}`), 404, "not_found")
	wantError(t, do(h, "POST", "/test.Echo/Say", `{"word":`), 400, "invalid_argument")
	wantError(t, do(h, "POST", "/test.Echo/Say", `{"other":1}`), 400, "invalid_argument")
	wantError(t, do(h, "POST", "/test.Echo/Say", `{"word":"a"} {"word":"b"}`), 400, "invalid_argument")
	wantError(t, do(h, "POST", "/test.Echo/Other", `{}`), 404, "not_found")
	wantError(t, do(h, "POST", "/other.Service/Say", `{}`), 404, "not_found")
	wantError(t, do(h, "GET", "/other.Service", ``), 404, "not_found")
	wantError(t, do(h, "GET", "/", ``), 404, "not_found")
	wantError(t, do(h, "GET", "/test.Echo/Say", ``), 400, "invalid_argument")
	wantError(t, do(h, "POST", "/test.Echo", `{}`), 400, "invalid_argument")
}

func TestABodyIsExactlyOneJSONObject(t *testing.T) {
	h := Handler(echoService())
	for _, body := range []string{
		`{}]`,
		`{}}`,
		`{} {}`,
		`{}x`,
		`[]`,
		`"x"`,
		`null`,
		`1`,
		`true`,
		"\u00a0",
		"\v",
	} {
		t.Run(body, func(t *testing.T) {
			wantError(t, do(h, "POST", "/test.Echo/Say", body), 400, "invalid_argument")
		})
	}
	for _, body := range []string{"", " ", "\n\t", ` {"word":"a"} `, "{\"word\":\"a\"}\n"} {
		if w := do(h, "POST", "/test.Echo/Say", body); w.Code != http.StatusOK {
			t.Errorf("body %q: answer %d %q", body, w.Code, w.Body.String())
		}
	}
}

// recordingService records whether its endpoint ran.
func recordingService(ran *bool) Service {
	return Service{Name: "test.Raw", Endpoints: []Endpoint{{
		Name: "Take",
		Call: Typed(func(_ context.Context, _ struct{}) (struct{}, error) {
			*ran = true
			return struct{}{}, nil
		}),
	}}}
}

func TestTheHandlerRefusesABodyThatIsNotOneObjectForEveryEndpoint(t *testing.T) {
	var ran bool
	h := Handler(recordingService(&ran))
	for _, body := range []string{`{}]`, `{} {}`, `[]`, `"x"`, `null`} {
		ran = false
		wantError(t, do(h, "POST", "/test.Raw/Take", body), 400, "invalid_argument")
		if ran {
			t.Fatalf("body %q reached the endpoint", body)
		}
	}
	ran = false
	if w := do(h, "POST", "/test.Raw/Take", ""); w.Code != http.StatusOK || !ran {
		t.Fatalf("an empty body: answer %d, the endpoint ran: %v", w.Code, ran)
	}
}

func TestABodyOfMoreThanOneMebibyteIsInvalid(t *testing.T) {
	h := Handler(echoService())
	frame := len(`{"word":""}`)
	fits := `{"word":"` + strings.Repeat("a", maxBody-frame) + `"}`
	if len(fits) != maxBody {
		t.Fatalf("the body is %d bytes, want %d", len(fits), maxBody)
	}
	if w := do(h, "POST", "/test.Echo/Say", fits); w.Code != http.StatusOK {
		t.Fatalf("a body of exactly 1 MiB: answer %d %.200q", w.Code, w.Body.String())
	}
	over := `{"word":"` + strings.Repeat("a", maxBody-frame+1) + `"}`
	wantError(t, do(h, "POST", "/test.Echo/Say", over), 400, "invalid_argument")
}

// Every member of nestedIn is optional, so that a body below fails for its
// names alone.
type nestedIn struct {
	Name  string            `json:"name,omitempty"`
	Items []nestedItem      `json:"items,omitempty"`
	Env   map[string]string `json:"env,omitempty"`
	Inner *nestedItem       `json:"inner,omitempty"`
}

type nestedItem struct {
	ReadOnly bool `json:"read_only,omitempty"`
}

func TestMemberNamesAreComparedByteForByte(t *testing.T) {
	var got nestedIn
	h := Handler(Service{Name: "test.Nested", Endpoints: []Endpoint{{
		Name: "Take",
		Call: Typed(func(_ context.Context, in nestedIn) (struct{}, error) {
			got = in
			return struct{}{}, nil
		}),
	}}})
	call := func(_ context.Context, body json.RawMessage) (any, error) {
		w := do(h, "POST", "/test.Nested/Take", string(body))
		if w.Code == http.StatusOK {
			return nil, nil
		}
		var e Error
		json.Unmarshal(w.Body.Bytes(), &e)
		return nil, &e
	}
	for _, body := range []string{
		`{"NAME":"x"}`,
		`{"Name":"x"}`,
		`{"items":[{"READ_ONLY":true}]}`,
		`{"inner":{"Read_Only":true}}`,
		`{"name":"x","NAME":"y"}`,
		`{"name":"x","name":"y"}`,
		`{"env":{"K":"a","K":"b"}}`,
	} {
		got = nestedIn{}
		_, err := call(context.Background(), json.RawMessage(body))
		var e *Error
		if !errors.As(err, &e) || e.Code != InvalidArgument {
			t.Errorf("body %s: error %v, want invalid_argument; the input was %+v", body, err, got)
		}
	}
	// A map's keys are data, not member names, so their case is free.
	_, err := call(context.Background(), json.RawMessage(`{"name":"x","items":[{"read_only":true}],"env":{"K":"a","k":"b"},"inner":{"read_only":true}}`))
	if err != nil {
		t.Fatalf("an exact body: %v", err)
	}
	if got.Name != "x" || len(got.Items) != 1 || !got.Items[0].ReadOnly || got.Env["K"] != "a" || got.Env["k"] != "b" || got.Inner == nil || !got.Inner.ReadOnly {
		t.Fatalf("input %+v", got)
	}
}

func TestAServiceWithoutEndpointsDescribesAnEmptyList(t *testing.T) {
	w := do(Handler(Service{Name: "test.Empty"}), "GET", "/test.Empty", "")
	if got, want := strings.TrimSpace(w.Body.String()), `{"service":"test.Empty","description":"","endpoints":[]}`; w.Code != http.StatusOK || got != want {
		t.Fatalf("answer %d %s, want %s", w.Code, got, want)
	}
}

func TestAnUnknownFailureIsInternalAndHidesItsDetail(t *testing.T) {
	w := do(Handler(echoService()), "POST", "/test.Echo/Say", `{"word":"broken"}`)
	wantError(t, w, 500, "internal")
	if strings.Contains(w.Body.String(), "detail") {
		t.Fatalf("the answer leaks the failure: %s", w.Body.String())
	}
}

func TestOneHandlerServesSeveralServices(t *testing.T) {
	second := echoService()
	second.Name = "test.Second"
	h := Handler(echoService(), second)
	for _, path := range []string{"/test.Echo/Say", "/test.Second/Say"} {
		if w := do(h, "POST", path, `{}`); w.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, w.Code)
		}
	}
}

func TestAnErrorKeepsItsCodeWhenWrapped(t *testing.T) {
	err := Errorf(Unavailable, "down")
	var e *Error
	if !errors.As(err, &e) || e.Code != Unavailable || e.Status() != 503 {
		t.Fatalf("error %v", err)
	}
}

func TestUnknownIsConnectsCodeWithStatus500(t *testing.T) {
	var e *Error
	if err := Errorf(Unknown, "lost"); !errors.As(err, &e) || e.Code != "unknown" || e.Status() != http.StatusInternalServerError {
		t.Fatalf("error %v", err)
	}
}

type nullOut struct {
	Items []string       `json:"items" jsonschema:"Items."`
	Code  *int           `json:"code,omitempty" jsonschema:"A code."`
	Deep  []nullOutInner `json:"deep" jsonschema:"Inner objects."`
}

type nullOutInner struct {
	Tags []string          `json:"tags" jsonschema:"Tags."`
	Opt  *string           `json:"opt,omitempty" jsonschema:"An option."`
	By   map[string]string `json:"by,omitempty" jsonschema:"A map."`
}

// hasNull reports whether a schema, at any depth, allows null.
func hasNull(t *testing.T, raw []byte) bool {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	var walk func(any) bool
	walk = func(v any) bool {
		switch v := v.(type) {
		case map[string]any:
			if ty, ok := v["type"]; ok {
				if s, ok := ty.(string); ok && s == "null" {
					return true
				}
				if l, ok := ty.([]any); ok {
					for _, x := range l {
						if x == "null" {
							return true
						}
					}
				}
			}
			for _, x := range v {
				if walk(x) {
					return true
				}
			}
		case []any:
			for _, x := range v {
				if walk(x) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}

func TestADerivedSchemaNeverAllowsNull(t *testing.T) {
	s := Service{Name: "test.Null", Description: "d", Endpoints: []Endpoint{{
		Name: "Take",
		Call: Typed(func(_ context.Context, in requiredIn) (nullOut, error) { return nullOut{}, nil }),
	}}}
	w := do(Handler(s), "GET", "/test.Null", "")
	var d struct {
		Endpoints []struct {
			InputSchema  json.RawMessage `json:"inputSchema"`
			OutputSchema json.RawMessage `json:"outputSchema"`
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	e := d.Endpoints[0]
	for name, raw := range map[string]json.RawMessage{"inputSchema": e.InputSchema, "outputSchema": e.OutputSchema} {
		if hasNull(t, raw) {
			t.Errorf("%s allows null: %s", name, raw)
		}
	}
	for _, want := range []string{`"items":{"type":"array"`, `"code":{"type":"integer"`, `"opt":{"type":"string"`} {
		if !strings.Contains(string(e.OutputSchema), want) {
			t.Errorf("outputSchema lacks %s: %s", want, e.OutputSchema)
		}
	}
}
