package linker

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// A restart that holds a realm keeps what the realm holds through the realm
// above: a call that takes it away is refused, as for a realm that is served.
func TestARemovalKeepsWhatARealmThatARestoreHoldsHolds(t *testing.T) {
	words := `"images":{"img":"img"}`
	for name, c := range map[string]struct {
		realm, call, body, want string
		// held is the maker of the held realm: "a", or "" for the host.
		held string
	}{
		"a volume of the host":      {call: volumeSvc + "/Remove", body: `{"name":"host.src"}`, want: "%s (held)"},
		"a volume of a realm":       {held: "a", call: volumeSvc + "/Remove", body: `{"realm":"a","name":"notes"}`, want: "a/%s (held)"},
		"an image of a realm":       {held: "a", call: realmSvc + "/Bind", body: `{"realm":"a","unbind":{"images":["img"]}}`, want: "a/%s --image img"},
		"an image of the root":      {call: realmSvc + "/Bind", body: `{"unbind":{"images":["img"]}}`, want: "%s --image img"},
		"an exact Bind of images":   {held: "a", call: realmSvc + "/Bind", body: `{"realm":"a","exact":true,"bind":` + spawning + `,"volumes":["host.src:src"]}`, want: "a/%s --image img"},
		"an exact Bind of volumes":  {held: "a", call: realmSvc + "/Bind", body: `{"realm":"a","exact":true,"bind":` + spawning + `,` + words + `}`, want: "a/%s --mount src"},
		"an exact Bind of the root": {call: realmSvc + "/Bind", body: `{"exact":true,"images":{"img2":"localhost/img2"}}`, want: "%s --image img"},
	} {
		t.Run(name, func(t *testing.T) {
			fr := newFakeRunner()
			fr.volumes = []string{"host.src"}
			l, _ := newTestLinker(t, fr, nil)
			root := rootCaller(l)
			taken := words
			if c.held == "" {
				// A realm that is served takes no word that the case takes away.
				taken = `"images":{"img2":"img2"}`
			}
			newNamed(t, root, `{"name":"a","bind":`+spawning+`,"volumes":["host.src:src"],`+taken+`}`)
			callOK(t, root, volumeSvc+"/New", `{"realm":"a","name":"notes"}`)
			body := `{"name":"h","volumes":["host.src:src"],` + words + `}`
			if c.held == "a" {
				body = `{"name":"a/h","volumes":["src:src","notes:notes"],` + words + `}`
			}
			h := newNamed(t, root, body)
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			putRecord(t, l, h, map[string]any{"name": "Bad Name"})
			l2 := relink(t, fr, l, nil)
			root = rootCaller(l2)
			if got := mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"`+h+`"}`); got.status == http.StatusOK {
				t.Fatalf("the realm restores: %s", got.body)
			}
			got := mustCall(t, root, "POST", c.call, c.body)
			wantCodeOf(t, got, http.StatusBadRequest, service.InvalidArgument)
			if want := fmt.Sprintf(c.want, h); !strings.Contains(string(got.body), want) {
				t.Fatalf("the refusal is %s, want it to say %q", got.body, want)
			}
		})
	}
}

// A realm that a later check of the Runner's list holds keeps what it takes,
// as one that a restore held does. A tether of the root that it takes stays.
func TestARemovalKeepsWhatARealmThatAReconcileHoldsHolds(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"tethers":{"/providers/anthropic":"`+anthropicOut+`"}`)
	h := newNamed(t, root, `{"name":"h","tethers":{"/llm":"/providers/anthropic"}}`)
	setParent(fr, h, "zzzzzzzz")
	if err := l.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := mustCall(t, root, "POST", realmSvc+"/Bind", `{"unbind":{"tethers":["/providers/anthropic"]}}`)
	wantCodeOf(t, got, http.StatusBadRequest, service.InvalidArgument)
	if want := "h --tether /llm"; !strings.Contains(string(got.body), want) {
		t.Fatalf("the refusal is %s, want it to say %q", got.body, want)
	}
}
