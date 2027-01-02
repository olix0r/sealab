package linker

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// These tests hold what the checks of a Bind cost in trees that they can walk
// too much, each small enough to run with the suite.

// manySetNames gives four names of the set /set, each bound to to.
func manySetNames(to string) binds {
	var out binds
	for i := range 4 {
		out = append(out, [2]string{fmt.Sprintf("/set/k%d", i), to})
	}
	return out
}

// Each realm of a chain has four names of one set of the realm above, so the
// paths to a bind that x gets grow four times at each realm. A check that lists
// them holds l.mu for seconds and allocates GBs in it. The task beside the
// chain reaches nothing that changes, so the change is taken.
func TestAChangeAboveManyPathsOfRunningTasksCostsLittle(t *testing.T) {
	d := newDaemonTest(t, func(c *Config) { c.MaxRealms = 511 })
	newNamed(t, d.root, `{"name":"x","bind":{"/set/p":"/sys","/q":"/sys"}}`)
	newNamed(t, d.root, `{"name":"x/e","bind":{"/q":"/q"}}`)
	spawnIn(t, d.root, `{"realm":"x/e","image":"img"}`)
	name, to := "x", "/set/p"
	for range 12 {
		name += "/d"
		newNamed(t, d.root, `{"name":"`+name+`","bind":`+manySetNames(to).String()+`}`)
		to = "/set"
	}
	const add, remove = `{"realm":"x","bind":{"/set/p/new":"/sys"}}`, `{"realm":"x","unbind":{"bind":["/set/p/new"]}}`
	costs(t, d.l, d.root, add)
	costs(t, d.l, d.root, remove)
	spawnIn(t, d.root, `{"realm":"`+name+`","image":"img"}`)
	wantCodeOf(t, mustCall(t, d.root, "POST", "/sys/realm/Bind", add), http.StatusBadRequest, service.InvalidArgument)
}

// A realm does not reach a bind that x adds or takes away when a longer bind of
// a realm between takes its path first, here the bind of x that was there
// before. Its task does not hold the change. The task of a realm whose path
// takes the bind does.
func TestALongerBindFarAboveTakesThePathOfATask(t *testing.T) {
	d := newDaemonTest(t)
	newNamed(t, d.root, `{"name":"x","bind":{"/a/deep":"/sys"}}`)
	newNamed(t, d.root, `{"name":"x/p","bind":{"/k":"/a"}}`)
	newNamed(t, d.root, `{"name":"x/p/q","bind":{"/m":"/k/deep"}}`)
	spawnIn(t, d.root, `{"realm":"x/p/q","image":"img"}`)
	const add, remove = `{"realm":"x","bind":{"/a":"/sys"}}`, `{"realm":"x","unbind":{"bind":["/a"]}}`
	callOK(t, d.root, "/sys/realm/Bind", add)
	callOK(t, d.root, "/sys/realm/Bind", remove)
	spawnIn(t, d.root, `{"realm":"x/p","image":"img"}`)
	a := mustCall(t, d.root, "POST", "/sys/realm/Bind", add)
	wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
	if !strings.Contains(messageOf(a), " runs in the realm x/p: ") {
		t.Errorf("the refusal is %s, want one that names the task of x/p", a.body)
	}
}
