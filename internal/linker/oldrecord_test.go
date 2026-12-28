package linker

import (
	"os"
	"testing"
)

// The record of a realm from an older Linker can hold attrs, and can bind the
// name sealab.telemetry.facts to itself. A restore ignores both, whatever the
// realm above holds, and writes nothing. The next change writes the record
// without them.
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
