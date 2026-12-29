package servicetest

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// recorder is a testing.TB that records failures instead of failing.
type recorder struct {
	testing.TB
	mu   sync.Mutex
	errs []string
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	// As testing.T.FailNow does.
	panic(fatal{})
}

type fatal struct{}

// check runs Check on s and returns the failures that it reports.
func check(t *testing.T, s service.Service) []string {
	r := &recorder{TB: t}
	func() {
		defer func() {
			if v := recover(); v != nil && v != (fatal{}) {
				panic(v)
			}
		}()
		Check(r, service.Handler(s), s.Name)
	}()
	return r.errs
}

type in struct {
	ID   string `json:"id" jsonschema:"An id."`
	Note string `json:"note,omitempty" jsonschema:"A note."`
}

type out struct {
	State string `json:"state" jsonschema:"A state."`
	Code  *int   `json:"code,omitempty" jsonschema:"A code."`
}

type bare struct {
	ID string `json:"id"`
}

func good() service.Service {
	return service.Service{
		Name:        "test.Good",
		Description: "A service.",
		Endpoints: []service.Endpoint{{
			Name:        "Get",
			Description: "Gets.",
			Examples:    []service.Example{{Input: `{"id":"a"}`, Output: `{"state":"failed","code":1}`}},
			Call:        service.Typed(func(context.Context, in) (out, error) { return out{}, nil }),
		}},
	}
}

func TestACompleteDescriptionPasses(t *testing.T) {
	if errs := check(t, good()); len(errs) != 0 {
		t.Fatalf("failures %q", errs)
	}
}

func TestCheckFindsWhatIsWrong(t *testing.T) {
	for _, c := range []struct {
		name, want string
		mod        func(*service.Service)
	}{
		{"an input without a required member", "the input of example 0", func(s *service.Service) {
			s.Endpoints[0].Examples[0].Input = `{"note":"x"}`
		}},
		{"an input with an unknown member", "the input of example 0", func(s *service.Service) {
			s.Endpoints[0].Examples[0].Input = `{"id":"a","ID":"b"}`
		}},
		{"an output of the wrong type", "the output of example 0", func(s *service.Service) {
			s.Endpoints[0].Examples[0].Output = `{"state":1}`
		}},
		{"an output with an unknown member", "the output of example 0", func(s *service.Service) {
			s.Endpoints[0].Examples[0].Output = `{"state":"x","exit":1}`
		}},
		{"a member without prose", "id has no prose", func(s *service.Service) {
			s.Endpoints[0].Call = service.Typed(func(context.Context, bare) (out, error) { return out{}, nil })
			s.Endpoints[0].Examples = nil
		}},
		{"a service without prose", "the prose", func(s *service.Service) { s.Description = "" }},
		{"an endpoint without prose", "no prose", func(s *service.Service) { s.Endpoints[0].Description = "" }},
		{"an escaped character", "without <", func(s *service.Service) {
			s.Endpoints[0].Call = service.Typed(func(context.Context, struct {
				A string `json:"a" jsonschema:"A <b>."`
			}) (out, error) {
				return out{}, nil
			})
			s.Endpoints[0].Examples = nil
		}},
	} {
		s := good()
		c.mod(&s)
		errs := check(t, s)
		if !strings.Contains(strings.Join(errs, "\n"), c.want) {
			t.Errorf("%s: failures %q, want one that says %q", c.name, errs, c.want)
		}
	}
}

func TestCheckRefusesASchemaThatAllowsNull(t *testing.T) {
	inner := service.Handler(good())
	for _, c := range []struct{ name, from, to string }{
		{"a nullable member", `"state":{"type":"string"`, `"state":{"type":["null","string"]`},
		{"a nullable pointer", `"code":{"type":"integer"`, `"code":{"type":["null","integer"]`},
	} {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rec := httptest.NewRecorder()
			inner.ServeHTTP(rec, r)
			body := strings.Replace(rec.Body.String(), c.from, c.to, 1)
			if body == rec.Body.String() {
				t.Fatalf("%s: %q is not in %s", c.name, c.from, body)
			}
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(body))
		})
		r := &recorder{TB: t}
		func() {
			defer func() {
				if v := recover(); v != nil && v != (fatal{}) {
					panic(v)
				}
			}()
			Check(r, h, "test.Good")
		}()
		if !strings.Contains(strings.Join(r.errs, "\n"), "allows null") {
			t.Errorf("%s: failures %q, want one that says \"allows null\"", c.name, r.errs)
		}
	}
}

// Check and Output send the root's scope, and Serve sends the scope that a
// test chooses.
func TestTheHelpersSendAScope(t *testing.T) {
	s := service.Service{
		Name:        "test.Scope",
		Description: "Says the scope.",
		Endpoints: []service.Endpoint{{
			Name:        "Say",
			Description: "Returns the scope.",
			Examples:    []service.Example{},
			Call: service.Typed(func(ctx context.Context, _ struct{}) (out, error) {
				p, err := service.Scope(ctx)
				return out{State: p.String()}, err
			}),
		}},
	}
	h := service.Handler(s)
	Check(t, h, s.Name)
	for _, scope := range []string{"/", "/ab/cd"} {
		w := Serve(h, scope, "POST", "/test.Scope/Say", "")
		if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"state":"`+scope+`"}` {
			t.Errorf("scope %s: answer %d %s", scope, w.Code, w.Body.String())
		}
		Output(t, h, s.Name, "Say", w.Body.Bytes())
	}
}

// first_line is not a member of the contract.
func TestCheckRefusesADescriptionWithFirstLine(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"service":"main.moved","description":"A service.","first_line":1,"endpoints":[]}`)
	})
	r := &recorder{TB: t}
	func() {
		defer func() {
			if v := recover(); v != nil && v != (fatal{}) {
				panic(v)
			}
		}()
		Check(r, h, "main.moved")
	}()
	if len(r.errs) == 0 {
		t.Error("Check reports nothing, want a failure that names first_line")
	}
}
