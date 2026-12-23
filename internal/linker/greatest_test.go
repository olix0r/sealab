package linker

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

// New and Bind refuse a memory_max or a cpu_max above its greatest value, with
// the greatest value in the message, and take the greatest value itself.
func TestNewAndBindRefuseALimitAboveItsGreatest(t *testing.T) {
	for _, m := range []struct {
		member   string
		greatest uint64
	}{
		{"memory_max", maxMemoryMax},
		{"cpu_max", maxCPUMax},
	} {
		t.Run(m.member, func(t *testing.T) {
			l, _ := newTestLinker(t, newFakeRunner(), nil)
			root := rootCaller(l)
			given := func(n uint64) string { return fmt.Sprintf(`"%s":%d`, m.member, n) }
			a := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"over",`+given(m.greatest+1)+`}`)
			wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
			var e struct{ Message string }
			json.Unmarshal(a.body, &e)
			if !strings.Contains(e.Message, fmt.Sprint(m.greatest)) {
				t.Errorf("New's refusal %q does not name the greatest value %d", e.Message, m.greatest)
			}
			if m.member == "cpu_max" {
				// The Runner's own bound is greater: its message must not show.
				a = mustCall(t, root, "POST", realmSvc+"/New", `{"name":"huge",`+given(18446744073709552)+`}`)
				wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
				json.Unmarshal(a.body, &e)
				if !strings.Contains(e.Message, "greatest value is 1000000") {
					t.Errorf("New's refusal %q does not name 1000000", e.Message)
				}
			}
			newNamed(t, root, `{"name":"at",`+given(m.greatest)+`}`)
			newNamed(t, root, `{"name":"other"}`)
			a = mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"other",`+given(m.greatest+1)+`}`)
			wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
			json.Unmarshal(a.body, &e)
			if !strings.Contains(e.Message, fmt.Sprint(m.greatest)) {
				t.Errorf("Bind's refusal %q does not name the greatest value %d", e.Message, m.greatest)
			}
			if m.member == "cpu_max" {
				a = mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"other",`+given(18446744073709552)+`}`)
				wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
				json.Unmarshal(a.body, &e)
				if !strings.Contains(e.Message, "greatest value is 1000000") {
					t.Errorf("Bind's refusal %q does not name 1000000", e.Message)
				}
			}
			a = mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"other",`+given(m.greatest)+`}`)
			if a.status != http.StatusOK {
				t.Fatalf("Bind of the greatest value answered %d %s", a.status, a.body)
			}
		})
	}
}
