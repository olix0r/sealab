package linker

import (
	"net/http"
	"os"
	"strings"
	"testing"
)

// A start restores a realm whose record from before has the name without its
// last part, and keeps the record: the name is a name like any other, and leads
// to nothing, as the host has no such service. The record reaches the intake
// when both sides of the binding are its name from before, which the start
// writes as its path.
func TestARestoreKeepsARealmThatHoldsTheNameBesideTheIntake(t *testing.T) {
	const old, write = "sealab.telemetry", "sealab.telemetry.write"
	fr := newFakeRunner()
	table := func(c *Config) { c.system.(*fakeHost).put(TelemetryWritePath, answering("intake")) }
	l1, dir := newTestLinker(t, fr, table)
	id := startTask(t, rootCaller(l1), `["`+telWrite+`"]`)
	realm := realmOfTask(t, l1, id)
	data, err := os.ReadFile(recordFile(l1, realm))
	if err != nil {
		t.Fatal(err)
	}
	now := `"` + telWrite + `":"` + telWrite + `"`
	if !strings.Contains(string(data), now) || !strings.Contains(string(data), `,"paths":true`) {
		t.Fatalf("the record is %s, want it to hold %s", data, now)
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	fromBefore := func(name string) string {
		s := strings.Replace(string(data), `,"paths":true`, "", 1)
		return strings.Replace(s, now, `"`+name+`":"`+name+`"`, 1)
	}
	before := fromBefore(old)
	writeRaw(t, l1, realm, before)
	l2 := relink(t, fr, l1, table)
	l2.cascade.Wait()
	wantOpen(t, dir, id)
	in := socketCaller(socketOf(dir, id))
	wantCodeOf(t, mustCall(t, in, "POST", "/"+old+"/Traces", `{}`), http.StatusServiceUnavailable, "unavailable")
	wantCodeOf(t, mustCall(t, in, "POST", telWrite+"/Traces", `{}`), http.StatusNotFound, "not_found")
	if after, err := os.ReadFile(recordFile(l2, realm)); err != nil || string(after) != before {
		t.Fatalf("the start changed the record to %s: %v", after, err)
	}
	if err := l2.Close(); err != nil {
		t.Fatal(err)
	}
	writeRaw(t, l2, realm, fromBefore(write))
	l3 := relink(t, fr, l2, table)
	l3.cascade.Wait()
	wantOpen(t, dir, id)
	task := socketCaller(socketOf(dir, id))
	if a := mustCall(t, task, "POST", telWrite+"/Traces", `{}`); a.status != http.StatusOK {
		t.Fatalf("after the change of the record a call of %s answers %d %s", telWrite, a.status, a.body)
	}
	wantCodeOf(t, mustCall(t, task, "POST", "/"+write+"/Traces", `{}`), http.StatusNotFound, "not_found")
}
