package linker

import (
	"encoding/json"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/service"
)

const realmNameAttr = "sealab.realm.name"

// A task's start and its life state the last part of its realm's name, and
// no signal of the task's path holds a part of a name above it.
func TestTheLifeOfATaskNamesItsRealmAlone(t *testing.T) {
	g := newTraceRigWith(t, "", make(chan sent, 256))
	newNamed(t, rootCaller(g.l), `{"name":"top","bind":["`+RealmService+`","`+TaskService+`","`+seesService+`"]}`)
	newNamed(t, rootCaller(g.l), `{"name":"top/viewnear","bind":["`+TaskService+`","`+seesService+`"]}`)
	var exports []string
	note := func(sp map[string]any) { b, _ := json.Marshal(sp); exports = append(exports, string(b)) }
	start := func(realm string) (id, span string) {
		t.Helper()
		id, _ = g.spawn(t, "", `{"realm":"`+realm+`","image":"img"}`)
		_, _, span = g.lifeOf(t, id)
		rec := g.nextLogs(t).records[0]
		note(rec)
		if got := attr(rec, realmNameAttr); got != "viewnear" && got != "dev" {
			t.Errorf("the record of the start of %s states the realm name %q, want its realm's last part", id, got)
		}
		return id, span
	}
	wantName := func(what, span, want string) {
		t.Helper()
		sp := g.spanOf(t, span).span
		note(sp)
		if got := attr(sp, realmNameAttr); got != want {
			t.Errorf("%s: the span of the life states the realm name %q, want %q", what, got, want)
		}
	}

	id, span := start("dev")
	endRun(g.fr, id, "exited", ptr(0))
	reconciled(t, g.l)
	wantName("a task that exited", span, "dev")

	id, span = start("top/viewnear")
	endRun(g.fr, id, "failed", ptr(3))
	reconciled(t, g.l)
	wantName("a task of a realm two levels down that failed", span, "viewnear")

	id, span = start("dev")
	callOK(t, rootCaller(g.l), taskSvc+"/Stop", `{"task":"`+id+`"}`)
	wantName("a task that a Stop ended", span, "dev")

	id, span = start("dev")
	g.fr.forget(id)
	reconciled(t, g.l)
	wantName("a task that the Runner lost", span, "dev")

	id, span = start("dev")
	endRun(g.fr, id, "failed", ptr(3))
	callOK(t, rootCaller(g.l), taskSvc+"/Remove", `{"task":"`+id+`"}`)
	wantName("a task that a Remove took at once", span, "dev")

	id, span = start("top/viewnear")
	below, _ := g.spawnFrom(t, id, "")
	_, _, belowSpan := g.lifeOf(t, below)
	note(g.nextLogs(t).records[0])
	callOK(t, rootCaller(g.l), realmSvc+"/Remove", `{"realm":"top"}`)
	wantName("a task that the removal of its realm took", span, "viewnear")
	wantName("a task below a task that went with its realm", belowSpan, "viewnear")

	above, aboveSpan := start("dev")
	below, _ = g.spawnFrom(t, above, "")
	_, _, belowSpan = g.lifeOf(t, below)
	note(g.nextLogs(t).records[0])
	endRun(g.fr, above, "exited", ptr(0))
	reconciled(t, g.l)
	wantName("a task that exited", aboveSpan, "dev")
	wantName("a task below a task that ended while the Linker ran", belowSpan, "dev")

	// A task that ended while no Linker ran, and one that the Runner lost.
	lost, lostSpan := start("dev")
	above, aboveSpan = start("dev")
	below, _ = g.spawnFrom(t, above, "")
	_, _, belowSpan = g.lifeOf(t, below)
	if err := g.l.Close(); err != nil {
		t.Fatal(err)
	}
	g.fr.forget(lost)
	endRun(g.fr, above, "exited", ptr(0))
	g.l = relink(t, g.fr, g.l, g.mod)
	wantName("a task that the Runner lost while no Linker ran", lostSpan, "dev")
	wantName("a task that exited while no Linker ran", aboveSpan, "dev")
	wantName("a task whose starter ended while no Linker ran", belowSpan, "dev")

	for _, e := range exports {
		if strings.Contains(e, `"top"`) || strings.Contains(e, `top/`) {
			t.Errorf("an export of a task's path holds a name above its realm: %s", e)
		}
	}
}

// A task that is in no realm has no realm name.
func TestATaskInNoRealmStatesNoRealmName(t *testing.T) {
	task := &child{id: "k3v9x2ma", path: service.RootPath()}
	rec := record{Trace: "00-" + strings.Repeat("1", 32) + "-" + strings.Repeat("2", 16) + "-01", Span: strings.Repeat("3", 16)}
	for name, sp := range map[string]callSpan{"start": startOf(task, rec), "life": lifeOf(task, rec, rec.StartedAt, nil)} {
		if sp.life == nil {
			t.Fatalf("the %s of a task has no life", name)
		}
		if got := sp.life.realm; got != "" {
			t.Errorf("the %s of a task in no realm states the realm name %q", name, got)
		}
	}
	for _, rec := range recordsOf([]callSpan{startOf(task, rec)})["resourceLogs"].([]any)[0].(map[string]any)["scopeLogs"].([]any)[0].(map[string]any)["logRecords"].([]any) {
		if got := attr(rec.(map[string]any), realmNameAttr); got != "" {
			t.Errorf("the record of the start of a task in no realm states the realm name %q", got)
		}
	}
	span := lifeSpan(lifeOf(task, rec, rec.StartedAt, nil), func(k, v string) map[string]any {
		return map[string]any{"key": k, "value": map[string]any{"stringValue": v}}
	}, nil)
	if got := attr(span, realmNameAttr); got != "" {
		t.Errorf("the span of the life of a task in no realm states the realm name %q", got)
	}
}
