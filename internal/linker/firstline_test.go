package linker

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// withFirstLine is the description of the named service that states
// first_line as value.
func withFirstLine(name, value string) string {
	return strings.Replace(description(name), `"endpoints"`, `"first_line":`+value+`,"endpoints"`, 1)
}

// A service states first_line as the number 1, and each entry of its
// description carries the member as the service wrote it. A description that
// states none gives an entry with none.
func TestADescriptionCarriesFirstLineAsTheServiceStatesIt(t *testing.T) {
	realm, err := NewRealm("demo", demoPath, Services{
		"x.Moved": describing("x.Moved", withFirstLine("x.Moved", "1")),
		"y.Stays": describing("y.Stays", ""),
	}, []string{"x.Moved", "y.Stays"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := socketCaller(serveRealm(t, realm))
	root := readRoot(t, mustCall(t, c, "GET", "/", ""))
	for name, want := range map[string]string{"x.Moved": "1", "y.Stays": ""} {
		a := mustCall(t, c, "GET", "/"+name, "")
		var one map[string]json.RawMessage
		if a.status != http.StatusOK || json.Unmarshal(a.body, &one) != nil {
			t.Fatalf("GET /%s answers %d %s", name, a.status, a.body)
		}
		for from, entry := range map[string]map[string]json.RawMessage{"GET /": root.entry(t, name), "GET /" + name: one} {
			if got := string(entry["first_line"]); got != want || entry["endpoints"] == nil {
				t.Errorf("%s gives %s the first_line %q, want %q: %s", from, name, got, want, entry["error"])
			}
		}
	}
}

// A first_line that is not the number 1 fails the check, and the error names
// the member.
func TestADescriptionWithAnotherFirstLineIsRefusedByName(t *testing.T) {
	for _, value := range []string{"0", "2", "1.0", `"1"`, "true", "null", "[1]", "{}"} {
		t.Run(value, func(t *testing.T) {
			r := rootOf(t, Services{"x.Liar": describing("x.Liar", withFirstLine("x.Liar", value))}, nil)
			r.wantUnavailable(t, "x.Liar")
			if got := string(r.entry(t, "x.Liar")["error"]); !strings.Contains(got, "first_line is not the number 1") {
				t.Errorf("the error is %s", got)
			}
		})
	}
}

// The description of a server carries first_line too.
func TestTheDescriptionOfAServerCarriesFirstLine(t *testing.T) {
	f := newServeFixture(t)
	_, inB, _ := f.wired(t)
	f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Replace(describes, `"endpoints"`, `"first_line":1,"endpoints"`, 1))
	}))
	a := mustCall(t, socketCaller(socketOf(f.dir, inB)), "GET", "/inbox", "")
	var entry map[string]json.RawMessage
	if a.status != http.StatusOK || json.Unmarshal(a.body, &entry) != nil || string(entry["first_line"]) != "1" {
		t.Errorf("GET /inbox answers %d %s", a.status, a.body)
	}
}
