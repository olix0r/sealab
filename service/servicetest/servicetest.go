// Package servicetest checks a service's description as a client reads it,
// and calls a service as the Linker does.
package servicetest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"

	"tangled.org/olix0r.net/sealab/service"
)

// Description is a description as docs/realm-contract.md, "Descriptions",
// gives it.
type Description struct {
	Service string `json:"service"`
	// Protocol is the protocol that the service states in its description, or "".
	Protocol string `json:"protocol"`
	// FirstLine is 1 when the service states that it reads the first line of a
	// connection, or 0.
	FirstLine int `json:"first_line"`
	// Attach is 1 when the service states that its Run takes a call that asks
	// for the connection, or 0.
	Attach      int        `json:"attach"`
	Description string     `json:"description"`
	Endpoints   []Endpoint `json:"endpoints"`
}

// Endpoint is one entry of Description.Endpoints. An endpoint in another
// format has a nil InputSchema, OutputSchema and Examples.
type Endpoint struct {
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema"`
	Examples     []Example       `json:"examples"`
}

// Example is one entry of Endpoint.Examples.
type Example struct {
	Input  json.RawMessage `json:"input"`
	Output json.RawMessage `json:"output"`
}

// NewRequest makes a request as the Linker forwards it: with exactly one
// service.ScopeHeader, whose value is scope. A test chooses the scope; the
// other helpers of this package use the root's, "/".
func NewRequest(scope, method, path, body string) *http.Request {
	r := httptest.NewRequest(method, "http://sealab"+path, strings.NewReader(body))
	r.Header.Set(service.ScopeHeader, scope)
	return r
}

// Serve sends one request in scope to h and returns the answer.
func Serve(h http.Handler, scope, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, NewRequest(scope, method, path, body))
	return w
}

// Check reads the description of the named service from h and fails t unless
// it is complete: it has exactly the members of the contract; the service,
// each endpoint and each member of each schema has prose; each input schema
// is an object that allows no other member; each output schema is an object;
// no schema, at any depth, has a type that includes "null"; and each example
// fits the schemas of its endpoint. An endpoint in another format has prose
// and no other member but its name. It returns the description.
func Check(t testing.TB, h http.Handler, name string) Description {
	t.Helper()
	w := Serve(h, "/", "GET", "/"+name, "")
	if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("%s: answer %d %q %s", name, w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	body := w.Body.Bytes()
	for _, esc := range []string{"\\u003c", "\\u003e", "\\u0026"} {
		if bytes.Contains(body, []byte(esc)) {
			t.Errorf("%s: the description holds %s; write the prose without <, > and &", name, esc)
		}
	}
	var d Description
	if err := service.Decode(body, &d); err != nil {
		t.Fatalf("%s: the description does not have the members of the contract: %v", name, err)
	}
	var members struct {
		Service, Description, Endpoints json.RawMessage
	}
	json.Unmarshal(body, &members)
	if members.Service == nil || members.Description == nil || d.Endpoints == nil {
		t.Fatalf("%s: a member is absent or null: %s", name, body)
	}
	if d.Service != name || d.Description == "" {
		t.Errorf("%s: the description names %q and has the prose %q", name, d.Service, d.Description)
	}
	var present struct {
		Endpoints []map[string]json.RawMessage `json:"endpoints"`
	}
	json.Unmarshal(body, &present)
	for i, e := range d.Endpoints {
		where := name + "/" + e.Name
		if strings.TrimSpace(e.Description) == "" {
			t.Errorf("%s: no prose", where)
		}
		if len(present.Endpoints[i]) == 2 {
			// An endpoint in another format: Decode has checked that
			// its two members are name and description.
			continue
		}
		if e.Examples == nil {
			t.Errorf("%s: examples is absent or null", where)
		}
		for _, c := range []struct {
			name string
			raw  json.RawMessage
		}{{"inputSchema", e.InputSchema}, {"outputSchema", e.OutputSchema}} {
			for _, at := range nullable("", c.raw) {
				t.Errorf("%s %s: %s allows null; a schema must say what the service does", where, c.name, at)
			}
		}
		in := schema(t, where+" inputSchema", e.InputSchema)
		out := schema(t, where+" outputSchema", e.OutputSchema)
		if in.Type != "object" || out.Type != "object" {
			t.Errorf("%s: the schemas have the types %q and %q, want object", where, in.Type, out.Type)
		}
		if a := in.AdditionalProperties; a == nil || a.Not == nil {
			t.Errorf("%s: inputSchema allows other members", where)
		}
		for _, missing := range undocumented("", in) {
			t.Errorf("%s inputSchema: %s has no prose", where, missing)
		}
		for _, missing := range undocumented("", out) {
			t.Errorf("%s outputSchema: %s has no prose", where, missing)
		}
		for i, x := range e.Examples {
			if err := Fits(in, x.Input); err != nil {
				t.Errorf("%s: the input of example %d does not fit: %v", where, i, err)
			}
			if err := Fits(out, x.Output); err != nil {
				t.Errorf("%s: the output of example %d does not fit: %v", where, i, err)
			}
		}
	}
	return d
}

// Output fails t unless body fits the output schema of the named endpoint, as
// h describes it.
func Output(t testing.TB, h http.Handler, svc, endpoint string, body []byte) {
	t.Helper()
	w := Serve(h, "/", "GET", "/"+svc, "")
	var d Description
	if err := json.Unmarshal(w.Body.Bytes(), &d); err != nil {
		t.Fatalf("%s: %v", svc, err)
	}
	for _, e := range d.Endpoints {
		if e.Name == endpoint {
			if err := Fits(schema(t, endpoint, e.OutputSchema), body); err != nil {
				t.Fatalf("%s/%s: the answer %s does not fit outputSchema: %v", svc, endpoint, body, err)
			}
			return
		}
	}
	t.Fatalf("%s has no endpoint %s", svc, endpoint)
}

// Listen serves h on a new unix socket, as a service listens for the Linker,
// and returns the socket's path. The server closes at the end of the test.
// Post calls it.
func Listen(t testing.TB, h http.Handler) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "st")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return socket
}

// Post sends a call in scope to the service on socket, as the Linker forwards
// it: a POST of path with exactly one service.ScopeHeader. body is sent as it
// is read, with its length when it is a *bytes.Reader, a *bytes.Buffer or a
// *strings.Reader, and in chunks otherwise; nil sends no body. Post returns
// as soon as the head of the answer arrives, so a test reads the answer part
// by part. The test closes the body of the answer.
func Post(t testing.TB, socket, scope, path string, body io.Reader) *http.Response {
	t.Helper()
	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
			DisableKeepAlives: true,
		},
		// A service never redirects, and a test must see one that does.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequest(http.MethodPost, "http://sealab"+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(service.ScopeHeader, scope)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	return resp
}

// Fits reports whether the JSON value data fits s.
func Fits(s *jsonschema.Schema, data json.RawMessage) error {
	r, err := s.Resolve(nil)
	if err != nil {
		return err
	}
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	return r.Validate(v)
}

func schema(t testing.TB, where string, raw json.RawMessage) *jsonschema.Schema {
	t.Helper()
	var s jsonschema.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("%s: %s is not a schema: %v", where, raw, err)
	}
	return &s
}

// undocumented lists the members within s that have no prose.
func undocumented(at string, s *jsonschema.Schema) []string {
	if s == nil {
		return nil
	}
	var missing []string
	for name, p := range s.Properties {
		path := strings.TrimPrefix(at+"."+name, ".")
		if p.Description == "" {
			missing = append(missing, path)
		}
		missing = append(missing, undocumented(path, p)...)
	}
	missing = append(missing, undocumented(at+"[]", s.Items)...)
	if a := s.AdditionalProperties; a != nil && a.Not == nil {
		missing = append(missing, undocumented(at+".*", a)...)
	}
	return missing
}

// nullable lists the places within the schema raw whose type includes "null".
func nullable(at string, raw json.RawMessage) []string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	var found []string
	var walk func(at string, v any)
	walk = func(at string, v any) {
		switch v := v.(type) {
		case map[string]any:
			switch ty := v["type"].(type) {
			case string:
				if ty == "null" {
					found = append(found, where(at))
				}
			case []any:
				if slices.Contains(ty, any("null")) {
					found = append(found, where(at))
				}
			}
			for k, x := range v {
				walk(at+"/"+k, x)
			}
		case []any:
			for i, x := range v {
				walk(at+"/"+strconv.Itoa(i), x)
			}
		}
	}
	walk(at, v)
	slices.Sort(found)
	return found
}

func where(at string) string {
	if at == "" {
		return "the schema"
	}
	return at
}
