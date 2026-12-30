package linker

// The tests of the realm sys: docs/realm-contract.md, "The realm `sys`".

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// Each call that names the realm sys or a realm below it is refused, for the
// root too, and a name that only holds "sys" is a name like any other.
func TestNoCallMakesOrChangesTheRealmSys(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "srv", "x")
	for _, realm := range []string{"sys", "sys/telemetry", "sys/x", "sys/a/b"} {
		for _, c := range []struct{ path, body string }{
			{"/sys/realm/New", `{"name":"R"}`},
			{"/sys/realm/New", `{"name":"R","images":{"img":"img"},"bind":["/svc"]}`},
			{"/sys/realm/Bind", `{"realm":"R","bind":{"/x":"/sys/task"}}`},
			{"/sys/realm/Bind", `{"realm":"R","unbind":{"bind":["/task"]}}`},
			{"/sys/realm/Remove", `{"realm":"R"}`},
			{"/sys/realm/Show", `{"realm":"R"}`},
			{"/sys/realm/Explain", `{"realm":"R","path":"/task"}`},
			{"/sys/task/NewDaemon", `{"realm":"R","name":"d","image":"img","args":["run"],"serve":["x"]}`},
			{"/sys/task/Spawn", `{"realm":"R","image":"img"}`},
			{"/sys/volume/New", `{"realm":"R","name":"v"}`},
		} {
			body := strings.Replace(c.body, `"R"`, `"`+realm+`"`, 1)
			if m := refusedWith(t, root, c.path, body, "invalid_argument"); !strings.Contains(m, "the realm sys is the Linker's own") {
				t.Errorf("POST %s %s: the refusal is %q", c.path, body, m)
			}
		}
	}
	// The root's right side leads into sys, and never makes or serves a name there.
	refusedWith(t, root, "/sys/realm/Bind", `{"bind":{"/x":"./sys/x"}}`, "not_found")
	for _, name := range []string{"system", "telemetry", "linker", "unit", "svc/sys", "svc/sys/x"} {
		newNamed(t, root, `{"name":"`+name+`"}`)
	}
	callOK(t, root, "/sys/task/List", `{}`)
	if got := setEntriesOf(t, root, "/sys"); strings.Join(got, " ") != strings.Join(inSys, " ") {
		t.Errorf("/sys holds %q, want %q", got, inSys)
	}
}

// A realm of an operator that the store holds under the name sys goes with no
// name of the system: the restore holds it, and its record stays.
func TestTheRestoreHoldsARealmOfTheNameSys(t *testing.T) {
	const id, data = "h2n6c4vr", `{"id":"h2n6c4vr","parent":"root","name":"sys","no_run":true,"is_realm":true}`
	state := filepath.Join(shortDir(t), "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, id+".json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	log := new(lockedBuffer)
	l, err := newLinkerAt(t, newFakeRunner(), shortDir(t), state, func(c *Config) { c.Log = slog.New(slog.NewTextHandler(log, nil)) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), id) || !strings.Contains(log.String(), "held") {
		t.Errorf("the log names no held realm %s:\n%s", id, log)
	}
	callOK(t, rootCaller(l), "/sys/task/List", `{}`)
	if got, err := os.ReadFile(recordFile(l, id)); err != nil || string(got) != data {
		t.Errorf("the record is %s, %v", got, err)
	}
}

// The Linker reaches both names of telemetry at the one socket of its settings,
// and sends its own spans there. It starts with no server at the socket, and
// counts what it drops.
func TestTheLinkerReachesTelemetryAtTheSocketOfItsSettings(t *testing.T) {
	socket := filepath.Join(shortDir(t), "telemetry.sock")
	log := new(lockedBuffer)
	l, _ := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.system, c.Telemetry, c.Log = nil, socket, slog.New(slog.NewJSONHandler(log, nil))
	})
	root := rootCaller(l)
	if m := refusedWith(t, root, "/telemetry/read/Usage", `{}`, "unavailable"); m == "" {
		t.Error("the refusal has no message")
	}
	waitFor(t, func() bool { return strings.Contains(log.String(), "spans dropped") })

	got := make(chan sent, 64)
	mux := http.NewServeMux()
	mux.Handle("/telemetry/write/", telemetryStandIn(got, http.StatusOK))
	mux.Handle("/telemetry/read/", answering(TelemetryReadPath))
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- service.ServeAt(ctx, socket, &http.Server{Handler: mux}, TelemetryWritePath, TelemetryReadPath)
	}()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	waitFor(t, func() bool { _, err := os.Stat(socket); return err == nil })
	callOK(t, root, "/telemetry/read/Usage", `{}`)
	for deadline := time.After(10 * time.Second); ; {
		select {
		case s := <-got:
			if s.speaker != service.SpeakerSystem {
				t.Fatalf("an export has the speaker %q, want the system", s.speaker)
			}
			return
		case <-deadline:
			t.Fatal("no export of the Linker's comes")
		}
	}
}

// A bind names a whole service of sys, also by a local path of the root, in New
// and in each form of Bind. The whole service is a source.
func TestALocalRightSideBelowAServiceOfSysIsRefused(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "srv", "x")
	newNamed(t, root, `{"name":"r","bind":{"/x":"./svc/x"}}`)
	for _, to := range []string{"./sys/task/Run", "./sys/telemetry/write/v1"} {
		for _, c := range []struct{ path, body string }{
			{"/sys/realm/New", `{"name":"q","bind":{"/x":"TO"}}`},
			{"/sys/realm/Bind", `{"realm":"r","bind":{"/x":"TO"}}`},
			{"/sys/realm/Bind", `{"bind":{"/x":"TO"}}`},
		} {
			body := strings.Replace(c.body, "TO", to, 1)
			if m := refusedWith(t, root, c.path, body, "invalid_argument"); !strings.Contains(m, "is to "+to+", which is below a service of the system") {
				t.Errorf("POST %s %s: the refusal is %q", c.path, body, m)
			}
		}
	}
	callOK(t, root, "/sys/realm/Bind", `{"bind":{"/x":"./sys/task"}}`)
}

// The realm sys gains no name while the Linker runs, so each realm that holds a
// set of it is refused a bind of a path that the set lacks.
func TestABindOfAPathThatSysLacksIsRefusedInEachRealm(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"w","bind":["/sys","/telemetry"]}`)
	newNamed(t, root, `{"name":"w/k","bind":["/sys"]}`)
	for _, body := range []string{
		`{"name":"w/n","bind":["/sys/nope"]}`,
		`{"name":"w/n","bind":["/telemetry/nope"]}`,
		`{"name":"w/k/n","bind":["/sys/nope"]}`,
	} {
		refusedWith(t, root, "/sys/realm/New", body, "not_found")
	}
	refusedWith(t, root, "/sys/realm/Bind", `{"realm":"w/k","bind":{"/n":"/telemetry/nope"}}`, "not_found")
}
