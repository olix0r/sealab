package linker

// An answer about a realm and a record give each bind as two paths. A test of
// a behavior that names a bind by its left side, as a=b does, reads them
// through these, which fail the test on a form that is not a path and then
// take the leading "/" or "./" off.

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// bare takes prefix off s, which must have it. An absent member is "". A given
// path of two parts or more keeps its "/": without it, it is no name that a
// test can give back.
func bare(t *testing.T, s, prefix string) string {
	t.Helper()
	if s != "" && !strings.HasPrefix(s, prefix) {
		t.Errorf("%q does not start with %q, as a path of this kind does", s, prefix)
	}
	if rest := strings.TrimPrefix(s, prefix); prefix != "/" || !strings.Contains(rest, "/") {
		return rest
	}
	return s
}

// The paths at which the root holds the system's services, as bare gives
// them. The tests state them here, and take none from the code that they test.
const (
	sysRealm   = "/sys/realm"
	sysTask    = "/sys/task"
	sysVolume  = "/sys/volume"
	sysVersion = "/sys/version"
	sysService = "/sys/service"
	telWrite   = "/telemetry/write"
	telRead    = "/telemetry/read"
)

// shownAs maps each name of today to the path that it is read as.
var shownAs = map[string]string{
	"sealab.realm":           sysRealm,
	"sealab.task":            sysTask,
	"sealab.volume":          sysVolume,
	"sealab.telemetry.write": telWrite,
	"sealab.telemetry.read":  telRead,
}

// keyShown returns the key of the path that name is shown as: the path with
// no "/" first for a name of today, and name itself for any other.
func keyShown(name string) string {
	if p, ok := shownAs[name]; ok {
		return p[1:]
	}
	return name
}

// shownIn returns the path that a record or an answer of Show holds for name:
// the path of a name of today, and name itself for any other.
func shownIn(name string) string {
	if p, ok := shownAs[name]; ok {
		return p
	}
	return name
}

// shownList returns names as an answer of Show lists them: each as shownIn
// gives it, in the order of the keys.
func shownList(names []string) []string {
	out := slices.Clone(names)
	slices.SortFunc(out, func(a, b string) int { return strings.Compare(keyShown(a), keyShown(b)) })
	for i, n := range out {
		out[i] = shownIn(n)
	}
	return out
}

// bareShow rewrites the entries of services of an answer of Show, New, Bind or
// List.
func bareShow(t *testing.T, answer map[string]any) {
	t.Helper()
	list, _ := answer["services"].([]any)
	for _, s := range list {
		e, ok := s.(map[string]any)
		if !ok || e["name"] == nil {
			continue
		}
		e["name"] = bare(t, e["name"].(string), "/")
		if to, ok := e["to"].(string); ok {
			e["to"] = bare(t, to, "/")
		}
		if given, ok := e["given"].(string); ok && !strings.HasPrefix(given, "./") {
			e["given"] = bare(t, given, "/")
		} else if ok {
			e["given"] = bare(t, given, "./")
		}
		// A source that starts with "/" is a path of realms from the
		// caller's base.
		if source, ok := e["source"].(string); ok {
			e["source"] = strings.TrimPrefix(source, "./")
		}
	}
	realms, _ := answer["realms"].([]any)
	for _, r := range realms {
		if m, ok := r.(map[string]any); ok {
			bareShow(t, m)
		}
	}
}

// bareRecord rewrites the binds of a record. A record that a test wrote in the
// form of before, and that no change has written since, stays.
func bareRecord(t *testing.T, record map[string]any) {
	t.Helper()
	for member, prefix := range map[string]string{"services": "/", "own": "./"} {
		m, ok := record[member].(map[string]any)
		if !ok {
			continue
		}
		// A path of two parts keeps its "/" in either form, so it says nothing.
		written := false
		for left := range m {
			written = written || strings.HasPrefix(left, "/") && !strings.Contains(left[1:], "/")
		}
		if !written {
			continue
		}
		out := map[string]any{}
		for left, right := range m {
			to := right.(string)
			if member == "services" && strings.HasPrefix(to, "./") {
				to = bare(t, to, "./")
			} else {
				to = bare(t, to, prefix)
			}
			out[bare(t, left, "/")] = to
		}
		record[member] = out
	}
}

// bareEntries is bareShow for entries that a test decoded.
func bareEntries(entries []nameEntry) error {
	for i := range entries {
		e := &entries[i]
		for _, side := range []*string{&e.Name, &e.To} {
			if *side != "" && !strings.HasPrefix(*side, "/") {
				return fmt.Errorf("%q is no given path", *side)
			}
			*side = strings.TrimPrefix(*side, "/")
		}
		e.Given = strings.TrimPrefix(strings.TrimPrefix(e.Given, "/"), "./")
		e.Source = strings.TrimPrefix(e.Source, "./")
	}
	return nil
}

// bareDecoded is bareEntries for an answer of the realm service.
func bareDecoded(out any) error {
	switch o := out.(type) {
	case *realmOutput:
		for _, r := range o.Realms {
			if err := bareEntries(r.Services); err != nil {
				return err
			}
		}
		return bareEntries(o.Services)
	case *realmListOutput:
		for _, r := range o.Realms {
			if err := bareEntries(r.Services); err != nil {
				return err
			}
		}
	}
	return nil
}

// bareService is a description with its member service, which the Linker
// sets to a given path and writes first, as the name alone. An error stays as
// it is.
func bareService(t *testing.T, body []byte) []byte {
	t.Helper()
	const member = `{"service":"`
	rest, ok := bytes.CutPrefix(body, []byte(member))
	if !ok {
		return body
	}
	path, ok := bytes.CutPrefix(rest, []byte("/"))
	if !ok {
		t.Errorf("the description %.80s names no given path", body)
		return body
	}
	return append([]byte(member), path...)
}

// bareDescriptions is h with bareService over each answer to a GET, for
// servicetest, which asks for a service by its name.
func bareDescriptions(t *testing.T, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			h.ServeHTTP(w, r)
			return
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		maps.Copy(w.Header(), rec.Header())
		w.Header().Del("Content-Length")
		w.WriteHeader(rec.Code)
		w.Write(bareService(t, rec.Body.Bytes()))
	})
}
