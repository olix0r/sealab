package linker

import (
	"net/http"
	"strings"
	"testing"
)

// A description has no member first_line: the check refuses it as it refuses
// each member that the contract does not list.
func TestADescriptionWithFirstLineIsRefused(t *testing.T) {
	for _, value := range []string{"1", "0", "null"} {
		t.Run(value, func(t *testing.T) {
			body := strings.Replace(description("x.Old"), `"endpoints"`, `"first_line":`+value+`,"endpoints"`, 1)
			r := rootOf(t, map[string]http.Handler{"x.Old": describing("x.Old", body)}, nil)
			r.wantUnavailable(t, "x.Old")
			if got := string(r.entry(t, "x.Old")["error"]); !strings.Contains(got, "exactly the members of a description") {
				t.Errorf("the error is %s", got)
			}
		})
	}
}
