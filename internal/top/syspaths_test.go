package top

import (
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// The Linker names the span of a call by the path of the root that it
// reached. A call of /sys/task that started one task gives its line to the
// task, as a span of the name of before does.
func TestACallOfTheTaskPathThatStartedOneTaskShowsOnNoLine(t *testing.T) {
	for _, name := range []string{"sys/task/Run", "sys/task/Spawn"} {
		call := sp("/", "system", sid(1), "", name, 0, 5)
		life := sp("/r/a", "system", sid(2), sid(1), otlp.TaskSpanName, 10, 100)
		if got := picture(buildTree([]readapi.Span{call, life}).lines(nil)); strings.Join(got, "|") != "sealab.task /r/a +0" {
			t.Errorf("a call of %s of one task: %q", name, got)
		}
	}
	// A call of another endpoint of the path shows.
	call := sp("/", "system", sid(1), "", "sys/task/List", 0, 5)
	life := sp("/r/a", "system", sid(2), sid(1), otlp.TaskSpanName, 10, 100)
	if got := picture(buildTree([]readapi.Span{call, life}).lines(nil)); len(got) != 2 {
		t.Errorf("a call of sys/task/List: %q", got)
	}
}

// An export of the telemetry service at its path is no call of the Linker's
// load, and a call of the task service at its path is one.
func TestAnExportAtThePathOfTheIntakeIsNoCall(t *testing.T) {
	now := time.Unix(1000, 0)
	for span, want := range map[string]int{"s/telemetry/Traces": 0, "sys/telemetry/write/Traces": 0, "telemetry/write/Traces": 0, "sys/telemetry/read/Usage": 1, "sys/task/Run": 1} {
		if got := callsIn(export("system", [3]any{span, now.Add(-time.Second), now})); len(got) != want {
			t.Errorf("%s: %d calls, want %d", span, len(got), want)
		}
	}
}

// A call of a path that is spelled as a name of before is no call of the task
// service, and the view has its spans as of any other service.
func TestANameOfBeforeIsNoServiceOfTheSystem(t *testing.T) {
	call := sp("/", "system", sid(1), "", "sealab.task/Spawn", 0, 5)
	life := sp("/r/a", "system", sid(2), sid(1), otlp.TaskSpanName, 10, 100)
	if got := picture(buildTree([]readapi.Span{call, life}).lines(nil)); len(got) != 2 {
		t.Errorf("a call of sealab.task/Spawn: %q", got)
	}
	if spanless("sealab.realm") {
		t.Error("the view takes sealab.realm to have no spans")
	}
}
