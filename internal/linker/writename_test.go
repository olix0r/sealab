package linker

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/host"
)

// The intake has the name sealab.telemetry.write. A realm that binds the name
// without its last part binds an unknown name that starts with sealab.
func TestTheIntakeHasNoNameButItsOwn(t *testing.T) {
	const old, write = "sealab.telemetry", "sealab.telemetry.write"
	if err := (boundNames{write: write}).check(); err != nil {
		t.Errorf("the check of a bind of %s gives %v", write, err)
	}
	if err := (boundNames{old + "x": old + "x"}).check(); err == nil {
		t.Errorf("the check of a bind of %sx gives no error", old)
	}
	if err := (boundNames{old: old}).check(); err == nil || err.Error() != refusal(old, old) {
		t.Errorf("the check of a bind of %s gives %v, want %s", old, err, refusal(old, old))
	}
	if host.ValidName(old) || !host.ValidName(write) {
		t.Errorf("a service of the host can have %s: %v, and %s: %v; want false and true", old, host.ValidName(old), write, host.ValidName(write))
	}
}

// A start holds a realm whose record has the name without its last part, with
// what is below it, and keeps the record. The record restores when both sides
// of the binding end in ".write".
func TestARestoreHoldsARealmThatHoldsTheIntakeUnderAnotherName(t *testing.T) {
	const old, write = "sealab.telemetry", "sealab.telemetry.write"
	fr := newFakeRunner()
	table := func(c *Config) { c.Services.(*fakeHost).put(write, answering("intake")) }
	l1, dir := newTestLinker(t, fr, table)
	id := startTask(t, rootCaller(l1), `["`+write+`"]`)
	realm := realmOfTask(t, l1, id)
	data, err := os.ReadFile(recordFile(l1, realm))
	if err != nil {
		t.Fatal(err)
	}
	now := `"/` + write + `":"/` + write + `"`
	if !strings.Contains(string(data), now) {
		t.Fatalf("the record is %s, want it to hold %s", data, now)
	}
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	before := strings.Replace(string(data), now, `"`+old+`":"`+old+`"`, 1)
	writeRaw(t, l1, realm, before)
	l2 := relink(t, fr, l1, table)
	l2.cascade.Wait()
	wantKept(t, fr, l2, realm, id)
	if after, err := os.ReadFile(recordFile(l2, realm)); err != nil || string(after) != before {
		t.Fatalf("the start changed the record to %s: %v", after, err)
	}
	if err := l2.Close(); err != nil {
		t.Fatal(err)
	}
	writeRaw(t, l2, realm, string(data))
	l3 := relink(t, fr, l2, table)
	l3.cascade.Wait()
	wantOpen(t, dir, id)
	if a := mustCall(t, socketCaller(socketOf(dir, id)), "POST", "/"+write+"/Traces", `{}`); a.status != http.StatusOK {
		t.Fatalf("after the change of the record a call of %s answers %d %s", write, a.status, a.body)
	}
}
