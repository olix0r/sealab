package linker

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// tetheredOf returns the member tethered of each entry of the member list of
// the answer of the call at path, by the key of the entry. An entry with no
// member tethered is false.
func tetheredOf(t *testing.T, c caller, path, list, key string) map[string]bool {
	t.Helper()
	a := mustCall(t, c, "POST", path, `{}`)
	if a.status != http.StatusOK {
		t.Fatalf("%s: answer %d %s", path, a.status, a.body)
	}
	var out map[string][]map[string]any
	// The other members of an answer are no lists.
	var all map[string]json.RawMessage
	if err := json.Unmarshal(a.body, &all); err != nil {
		t.Fatal(err)
	}
	out = map[string][]map[string]any{}
	for name, raw := range all {
		var entries []map[string]any
		if json.Unmarshal(raw, &entries) == nil {
			out[name] = entries
		}
	}
	got := map[string]bool{}
	for _, e := range out[list] {
		v, has := e["tethered"]
		if has && v != true {
			t.Errorf("%s: %v has tethered %v, want true or no member", path, e[key], v)
		}
		got[e[key].(string)] = has
	}
	return got
}

func wantTethered(t *testing.T, what string, got map[string]bool, want map[string]bool) {
	t.Helper()
	for k, w := range want {
		g, ok := got[k]
		if !ok || g != w {
			t.Errorf("%s: %s has tethered %v (in the list: %v), want %v", what, k, g, ok, w)
		}
	}
}

// List of /sys/realm says that a realm holds a tether now, List of /sys/task
// that a task started with one, by its record, and List and ListDaemons that
// the next task of a daemon gets them.
func TestListSaysWhatHasTethers(t *testing.T) {
	fr, l, root := tetherStartTest(t)
	newWords(t, root, `{"name":"plain","bind":["/sys/task"],"networks":{"inet":"inet"}}`, "img")
	tied := spawnIn(t, root, `{"realm":"isle","image":"img"}`)
	netted := spawnIn(t, root, `{"realm":"isle","image":"img","network":"inet"}`)
	bare := spawnIn(t, root, `{"realm":"plain","image":"img"}`)
	daemon := func(name, realm, extra string) {
		t.Helper()
		callOK(t, root, taskSvc+"/NewDaemon", `{"name":"`+name+`","realm":"`+realm+`","image":"img","cron":"0 3 1 * *"`+extra+`}`)
	}
	daemon("waits", "isle", "")
	daemon("nets", "isle", `,"network":"inet"`)
	daemon("none", "plain", "")

	check := func(when string, c caller) {
		t.Helper()
		wantTethered(t, when+" realms", tetheredOf(t, c, realmSvc+"/List", "realms", "name"), map[string]bool{"isle": true, "plain": false})
		wantTethered(t, when+" tasks", tetheredOf(t, c, taskSvc+"/List", "tasks", "id"), map[string]bool{tied: true, netted: false, bare: false})
		for _, p := range []string{"/List", "/ListDaemons"} {
			wantTethered(t, when+" daemons of "+p, tetheredOf(t, c, taskSvc+p, "daemons", "name"), map[string]bool{"waits": true, "nets": false, "none": false})
		}
	}
	check("at first", root)

	// Show and Wait do not give the member.
	for _, c := range []struct{ path, body string }{
		{taskSvc + "/Show", `{"realm":"isle","task":"` + tied + `"}`},
		{taskSvc + "/Wait", `{"realm":"isle","task":"` + tied + `"}`},
		{taskSvc + "/ShowDaemon", `{"realm":"isle","daemon":"waits"}`},
		{realmSvc + "/Show", `{"realm":"isle"}`},
	} {
		a := mustCall(t, root, "POST", c.path, c.body)
		if a.status != http.StatusOK || strings.Contains(string(a.body), `"tethered"`) {
			t.Errorf("%s: answer %d %s", c.path, a.status, a.body)
		}
	}

	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = relink(t, fr, l, nil)
	root = rootCaller(l)
	check("after a restart", root)

	// The realm loses its tethers, once nothing holds them.
	for _, id := range []string{tied, netted} {
		callOK(t, root, taskSvc+"/Stop", `{"realm":"isle","task":"`+id+`"}`)
	}
	for _, name := range []string{"waits", "nets"} {
		callOK(t, root, taskSvc+"/RemoveDaemon", `{"realm":"isle","daemon":"`+name+`"}`)
	}
	lose := `{"realm":"isle","exact":true,"bind":["/sys/task","/sys/realm"],"images":{"img":"img"},"networks":{"inet":"inet"}}`
	waitFor(t, func() bool { return mustCall(t, root, "POST", realmSvc+"/Bind", lose).status == http.StatusOK })
	daemon("late", "isle", "")
	wantTethered(t, "after the loss, realms", tetheredOf(t, root, realmSvc+"/List", "realms", "name"), map[string]bool{"isle": false})
	wantTethered(t, "after the loss, tasks", tetheredOf(t, root, taskSvc+"/List", "tasks", "id"), map[string]bool{tied: true, netted: false})
	wantTethered(t, "after the loss, daemons", tetheredOf(t, root, taskSvc+"/ListDaemons", "daemons", "name"), map[string]bool{"late": false})
}

// A daemon whose task runs has tethers as its realm does, and its task as its
// record does.
func TestListSaysThatADaemonThatRunsHasTethers(t *testing.T) {
	d := newDaemonTest(t)
	giveRoot(t, d.root, `"tethers":{"/a":"`+anthropicOut+`"}`)
	callOK(t, d.root, realmSvc+"/Bind", `{"realm":"a","tethers":{"/a":"/a"}}`)
	d.make("live", "")
	ids := d.starts(1)
	wantTethered(t, "the daemon", tetheredOf(t, d.root, taskSvc+"/List", "daemons", "name"), map[string]bool{"live": true})
	wantTethered(t, "its task", tetheredOf(t, d.root, taskSvc+"/List", "tasks", "id"), map[string]bool{ids[0]: true})
}
