// Package findtest is a stand-in Linker for the tests of the clients that find
// a service of the system by its path. It states the paths, the names and the
// protocols itself, so that a test does not take them from the code that it
// tests.
package findtest

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sync"
)

// Layout says what the stand-in serves.
type Layout int

const (
	// Paths serves each service at its path alone.
	Paths Layout = iota
	// Names serves today's names alone.
	Names
	// Other serves today's names, and at each path a description with another
	// protocol.
	Other
)

// Layouts are the layouts, each with a name for a subtest.
var Layouts = []struct {
	Says   string
	Layout Layout
}{{"paths", Paths}, {"names", Names}, {"another protocol", Other}}

var system = []struct{ path, name, protocol string }{
	{"/sys/realm", "sealab.realm", "sealab.olix0r.net/realm/v1"},
	{"/sys/task", "sealab.task", "sealab.olix0r.net/task/v1"},
	{"/sys/volume", "sealab.volume", "sealab.olix0r.net/volume/v1"},
	{"/telemetry/write", "sealab.telemetry.write", "opentelemetry.io/otlp/v1"},
	{"/telemetry/read", "sealab.telemetry.read", "sealab.olix0r.net/telemetry/v1"},
}

const anthropic = "anthropic.com/messages/v1"

// Stand is the stand-in. It records each request as "METHOD /PATH".
type Stand struct {
	Layout Layout
	// Refuse makes the list of the realm answer unavailable.
	Refuse bool
	// Answers are the answers of POST by their path. A path with none answers
	// an empty object.
	Answers map[string]string
	// Described holds the protocol of a server at each path that a test adds.
	// GET of the path gives its description, and no listing holds it.
	Described map[string]string

	mu  sync.Mutex
	log []string
}

// Seen returns the requests so far.
func (s *Stand) Seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.log)
}

// Count returns how many requests were line.
func (s *Stand) Count(line string) int {
	n := 0
	for _, l := range s.Seen() {
		if l == line {
			n++
		}
	}
	return n
}

// Target returns the name by which a client of this layout calls the service
// with today's name.
func (s *Stand) Target(name string) string {
	for _, v := range system {
		if v.name == name && s.Layout == Paths {
			return v.path
		}
	}
	return "/" + name
}

func description(service, protocol string) map[string]any {
	return map[string]any{"service": service, "protocol": protocol, "description": "A stand-in.", "endpoints": []any{
		map[string]any{"name": "List", "description": "Lists.", "inputSchema": map[string]any{"type": "object"}, "outputSchema": map[string]any{"type": "object"}, "examples": []any{}},
	}}
}

func refuse(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"code": code, "message": "the stand-in says " + code})
}

func (s *Stand) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.log = append(s.log, r.Method+" "+r.URL.Path)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodPost {
		answer, ok := s.Answers[r.URL.Path]
		if !ok {
			answer = `{}`
		}
		io.WriteString(w, answer)
		return
	}
	switch {
	case r.URL.Path == "/":
		if s.Refuse {
			refuse(w, http.StatusServiceUnavailable, "unavailable")
			return
		}
		var entries []any
		for _, v := range system {
			name := v.name
			if s.Layout == Paths {
				name = v.path
			}
			entries = append(entries, description(name, v.protocol))
		}
		if s.Layout != Paths {
			entries = append(entries, description("anthropic", anthropic))
		}
		json.NewEncoder(w).Encode(map[string]any{"about": "a realm", "realm": map[string]any{"name": "work", "task": "t1"}, "services": entries})
		return
	case r.URL.Path == "/model" && s.Layout != Names:
		protocol := anthropic
		if s.Layout == Other {
			protocol = "example.com/other/v1"
		}
		json.NewEncoder(w).Encode(map[string]any{"entries": []any{description("/model/anthropic", protocol)}})
		return
	}
	if protocol, ok := s.Described[r.URL.Path]; ok {
		json.NewEncoder(w).Encode(description(r.URL.Path, protocol))
		return
	}
	for _, v := range system {
		if r.URL.Path == v.path && s.Layout != Names {
			protocol := v.protocol
			if s.Layout == Other {
				protocol = "example.com/other/v1"
			}
			json.NewEncoder(w).Encode(description(v.path, protocol))
			return
		}
	}
	refuse(w, http.StatusNotFound, "not_found")
}
