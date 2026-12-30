package linker

import (
	"os"
	"testing"
)

// The record of a realm from an older Linker can hold attrs, and can bind the
// name sealab.telemetry.facts to itself, written bare. A restore ignores both,
// whatever the realm above holds, and writes nothing. The next change writes
// the record without them.
func TestARestoreIgnoresTheAttributesOfAnOldRecord(t *testing.T) {
	const oldName = "sealab.telemetry.facts"
	facts := map[string]string{"sealab.telemetry/facts": "enabled"}
	for what, records := range map[string]struct{ above, below map[string]any }{
		"attrs above and below": {map[string]any{"attrs": facts}, map[string]any{"attrs": facts}},
		"attrs below alone":     {nil, map[string]any{"attrs": facts}},
		"the old name below":    {map[string]any{"attrs": facts}, map[string]any{"services": map[string]string{oldName: oldName}}},
		"the old name in both": {
			map[string]any{"services": map[string]string{"test.B": "test.B", oldName: oldName}},
			map[string]any{"services": map[string]string{oldName: oldName}},
		},
	} {
		t.Run(what, func(t *testing.T) {
			f := newServeFixture(t)
			set := map[string]map[string]any{f.b: records.below}
			if records.above != nil {
				set[f.a] = records.above
			}
			f.restart(t, set)
			before, err := os.ReadFile(f.l.recordPath(f.b))
			if err != nil {
				t.Fatal(err)
			}
			f.restart(t, nil)
			after, err := os.ReadFile(f.l.recordPath(f.b))
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Errorf("a restore wrote the record: %s, was %s", after, before)
			}
			root := rootCaller(f.l)
			out := callOK(t, root, realmSvc+"/Show", `{"realm":"a/b"}`)
			if got, ok := out["attrs"]; ok {
				t.Errorf("Show gives attrs %v", got)
			}
			if got := nameList(out); contains(got, oldName) {
				t.Errorf("Show gives the names %v, want no %s", got, oldName)
			}
			// The restart starts a task of srv at a time of its own, and a
			// change of env is refused while a task runs or starts.
			if out := callOK(t, root, taskSvc+"/StopDaemon", `{"daemon":"srv","realm":"a/b"}`); out["done"] != true {
				t.Fatalf("StopDaemon: %v", out)
			}
			callOK(t, root, realmSvc+"/Bind", `{"realm":"a/b","env":{"A":"b"}}`)
			rec := readRecordMap(t, f.l, f.b)
			if got, ok := rec["attrs"]; ok {
				t.Errorf("the record holds attrs %v", got)
			}
			if got, _ := rec["services"].(map[string]any); got[oldName] != nil {
				t.Errorf("the record still binds %s: %v", oldName, got)
			}
		})
	}
}

// The way back to rc.3 starts with a Bind of a new live limit on each realm
// below another one: the Bind writes the record without attrs.
func TestABindOfTheLiveLimitAloneDropsTheAttributesOfAnOldRecord(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	f.restart(t, map[string]map[string]any{f.b: rc3Attrs})
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", `{"realm":"a/b","live_max":1000}`)
	if got, ok := readRecordMap(t, f.l, f.b)["attrs"]; ok {
		t.Errorf("the record holds attrs %v", got)
	}
}

// A realm can bind a name that is spelled like the old name of an attribute. A
// Linker writes such a bind as two paths, so a restore keeps it: only a record
// from before attributes writes the name bare.
func TestARestoreKeepsABindOfTheOldName(t *testing.T) {
	const name = "sealab.telemetry.facts"
	f := newServeFixture(t)
	f.restart(t, map[string]map[string]any{f.daemon: {"serve": []string{"inbox"}}})
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/`+name+`":"./a/b/inbox"}}`)
	newNamed(t, root, `{"name":"c","bind":["/`+name+`"]}`)
	newNamed(t, root, `{"name":"c/d","bind":["/`+name+`"]}`)
	f.restart(t, nil)
	for _, realm := range []string{"c", "c/d"} {
		out := callOK(t, rootCaller(f.l), realmSvc+"/Show", `{"realm":"`+realm+`"}`)
		if got := nameList(out); !contains(got, name) {
			t.Errorf("after a restart, %s holds %v, want %s", realm, got, name)
		}
	}
}
