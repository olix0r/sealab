package linker

import (
	"io"
	"net/http"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/service"
)

// The read half of the telemetry service has a name of the system's too. A
// realm binds it as it binds the intake: under its own name alone.
func TestARealmBindsTheReadServiceUnderItsOwnNameAlone(t *testing.T) {
	const read = host.TelemetryReadName
	for name, c := range map[string]struct {
		bound boundNames
		want  string
	}{
		"its own name":         {boundNames{read: read}, ""},
		"both names":           {boundNames{read: read, host.TelemetryWriteName: host.TelemetryWriteName}, ""},
		"another name for it":  {boundNames{"telemetry_read": read}, refusal("telemetry_read", read)},
		"its name for another": {boundNames{read: serviceA}, refusal(read, serviceA)},
		"a name below it":      {boundNames{read + ".x": read + ".x"}, refusal(read+".x", read+".x")},
		"its name in capitals": {boundNames{"sealab.telemetry.Read": "sealab.telemetry.Read"}, refusal("sealab.telemetry.Read", "sealab.telemetry.Read")},
		"a name beside it":     {boundNames{"sealab.telemetry.send": "sealab.telemetry.send"}, refusal("sealab.telemetry.send", "sealab.telemetry.send")},
	} {
		err := c.bound.check()
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: the check of a bind gives %v", name, err)
		case c.want != "" && (err == nil || err.Error() != c.want):
			t.Errorf("%s: the check of a bind gives %v, want %s", name, err, c.want)
		}
		if err := checkSystemNames("dev", c.bound); (err == nil) != (c.want == "") {
			t.Errorf("%s: the check of a realm's names gives %v", name, err)
		}
	}
}

func refusal(name, to string) string {
	return "invalid_argument: bind gives " + name + "=" + to + "; among names starting with sealab in any case, bind only sealab.realm, sealab.task, sealab.volume, sealab.telemetry.write, sealab.telemetry.read and sealab.telemetry.facts, each under its own name"
}

// A record of a realm that binds the read service restores, and the task
// reaches the service after the restart.
func TestARestartRestoresARealmThatBindsTheReadService(t *testing.T) {
	fr := newFakeRunner()
	table := func(c *Config) { c.Services.(*fakeHost).put(host.TelemetryReadName, answering("read")) }
	l1, dir := newTestLinker(t, fr, table)
	id := startTask(t, rootCaller(l1), `["`+host.TelemetryReadName+`"]`)
	if err := l1.Close(); err != nil {
		t.Fatal(err)
	}
	l2 := relink(t, fr, l1, table)
	l2.cascade.Wait()
	wantOpen(t, dir, id)
	if a := mustCall(t, socketCaller(socketOf(dir, id)), "POST", "/"+host.TelemetryReadName+"/Traces", `{}`); a.status != http.StatusOK {
		t.Fatalf("after the restart a call of %s answers %d %s", host.TelemetryReadName, a.status, a.body)
	}
}

// The Linker sends the read service nothing (a request that speaks as the
// system is the Linker's): a host that has it and not the
// intake gets no span, and a host that has both sends the spans to the intake
// alone.
func TestTheLinkerSendsNothingToTheReadService(t *testing.T) {
	got := make(chan sent, 16)
	fromLinker := make(chan string, 16)
	readStandIn := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(service.SpeakerHeader) == service.SpeakerSystem {
			fromLinker <- r.URL.Path
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, "{}")
	})
	var table *fakeHost
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		table = c.Services.(*fakeHost)
		table.put(host.TelemetryReadName, readStandIn)
	})
	task := socketCaller(socketOf(dir, startTask(t, rootCaller(l), `["`+serviceA+`","`+host.TelemetryReadName+`"]`)))
	for range 3 {
		mustCall(t, task, "POST", "/"+serviceA+"/Echo", `{}`)
		mustCall(t, task, "POST", "/"+host.TelemetryReadName+"/Traces", `{}`)
	}
	if n := len(l.spans.queue); n != 0 || l.spans.dropped.Load() != 0 {
		t.Fatalf("with the read service alone, %d spans wait and %d are dropped, want none made", n, l.spans.dropped.Load())
	}
	table.put(host.TelemetryWriteName, telemetryStandIn(got, http.StatusOK))
	mustCall(t, task, "POST", "/"+serviceA+"/Echo", `{}`)
	mustCall(t, task, "POST", "/"+host.TelemetryReadName+"/Traces", `{}`)
	next(t, got)
	time.Sleep(100 * time.Millisecond)
	select {
	case p := <-fromLinker:
		t.Fatalf("the Linker sent %s to the read service, want nothing", p)
	default:
	}
}
