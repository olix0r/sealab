package linker

import (
	"net/http"
	"os"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/host"
)

// The intake has the name sealab.telemetry.write on the host. A realm that
// binds the name without its last part binds a name like any other.
func TestTheIntakeHasNoNameButItsOwn(t *testing.T) {
	const old, write = "sealab.telemetry", "sealab.telemetry.write"
	for _, name := range []string{write, old + "x", old} {
		if err := (boundNames{name: name}).check(); err != nil {
			t.Errorf("the check of a bind of %s gives %v", name, err)
		}
	}
	if host.ValidName(old) || !host.ValidName(write) {
		t.Errorf("a service of the host can have %s: %v, and %s: %v; want false and true", old, host.ValidName(old), write, host.ValidName(write))
	}
}

// A start restores a realm whose record has the name without its last part,
// and keeps the record: the name is a name like any other, and leads to
// nothing, as the host has no such service. The record reaches the intake when
// both sides of the binding are its name of today or its path.
func TestARestoreKeepsARealmThatHoldsTheNameBesideTheIntake(t *testing.T) {
	const old, write = "sealab.telemetry", "sealab.telemetry.write"
	fr := newFakeRunner()
	table := func(c *Config) { c.Services.(*fakeHost).put(write, answering("intake")) }
	l1, dir := newTestLinker(t, fr, table)
	id := startTask(t, rootCaller(l1), `["/`+write+`"]`)
	realm := realmOfTask(t, l1, id)
	data, err := os.ReadFile(recordFile(l1, realm))
	if err != nil {
		t.Fatal(err)
	}
	now := `"` + telWrite + `":"` + telWrite + `"`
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
	wantOpen(t, dir, id)
	in := socketCaller(socketOf(dir, id))
	wantCodeOf(t, mustCall(t, in, "POST", "/"+old+"/Traces", `{}`), http.StatusServiceUnavailable, "unavailable")
	wantCodeOf(t, mustCall(t, in, "POST", "/"+write+"/Traces", `{}`), http.StatusNotFound, "not_found")
	if after, err := os.ReadFile(recordFile(l2, realm)); err != nil || string(after) != before {
		t.Fatalf("the start changed the record to %s: %v", after, err)
	}
	if err := l2.Close(); err != nil {
		t.Fatal(err)
	}
	writeRaw(t, l2, realm, strings.Replace(string(data), now, `"`+write+`":"`+write+`"`, 1))
	l3 := relink(t, fr, l2, table)
	l3.cascade.Wait()
	wantOpen(t, dir, id)
	for _, path := range []string{"/" + write, telWrite} {
		if a := mustCall(t, socketCaller(socketOf(dir, id)), "POST", path+"/Traces", `{}`); a.status != http.StatusOK {
			t.Fatalf("after the change of the record a call of %s answers %d %s", path, a.status, a.body)
		}
	}
}
