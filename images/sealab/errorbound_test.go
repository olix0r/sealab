package sealab

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// The refusals of sealab.serve cut a long message as service.WriteError does: at
// a whole character, and only above the bound.
func TestARefusalOfServeCutsItsMessageAsGoDoes(t *testing.T) {
	for _, c := range []struct{ name, expr, message string }{
		{"at the bound", `"a" * 4096`, strings.Repeat("a", 4096)},
		{"above the bound", `"a" * 4097`, strings.Repeat("a", 4097)},
		{"in a character", `"a" + "é" * 3000`, "a" + strings.Repeat("é", 3000)},
	} {
		got := run(t, nil, "/none.sock", fmt.Sprintf(`import json, sealab; print(sealab._refusal("internal", %s)[1].decode())`, c.expr))
		w := httptest.NewRecorder()
		service.WriteError(w, &service.Error{Code: service.Internal, Message: c.message})
		var want map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &want); err != nil {
			t.Fatal(err)
		}
		if got["message"] != want["message"] {
			m, _ := got["message"].(string)
			t.Errorf("%s: a message of %d bytes, want one of %d", c.name, len(m), len(want["message"].(string)))
		}
	}
}
