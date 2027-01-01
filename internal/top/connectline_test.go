package top

import (
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/telemetry/otlp"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
)

// The line of the span of a connection shows the names, and of a refusal the
// status and the reason. Lines fold as repeats only when they show the same.
func TestTheLineOfAConnectionShowsTheNames(t *testing.T) {
	ask := func(id int, speaker string, facts ...string) readapi.Span {
		s := sp("/", speaker, sid(id), sid(99), otlp.ConnectionSpanName, id, 1)
		for i := 0; i < len(facts); i += 2 {
			if s.Facts == nil {
				s.Facts = map[string]string{}
			}
			s.Facts[facts[i]] = facts[i+1]
		}
		return s
	}
	const status, asked, held, root, reason = "http.response.status_code", "url.path", "sealab.service", "sealab.host_service", "error.message"
	missed := func(id int, path string) readapi.Span {
		return ask(id, "system", asked, path, status, "404", reason, "not found")
	}
	spans := []readapi.Span{
		ask(1, "system", asked, "/svc/messages", held, "svc/messages", root, "bot", status, "101"),
		ask(2, "system", asked, "/sys/task/Run", held, "sys/task", root, "sys/task", status, "101"),
		missed(3, "/svc/mesages"),
		missed(4, "/other"),
		missed(5, "/other"),
		// An older Linker's spans.
		ask(6, "system", held, "inbox"),
		ask(7, "system", status, "404"),
		ask(8, "system"),
		// A task's word is no name.
		ask(9, "task", held, "forged"),
	}
	tree := buildTree(append(spans, sp("/", "task", sid(99), "", "turn", 0, 100)))
	tv := &traceView{traceData: &traceData{}}
	tv.lines = tree.lines(map[spanKey]bool{tree.roots[0].key: true})
	var got []string
	for i := 1; i < len(tv.lines); i++ {
		got = append(got, strings.TrimSpace(tv.partsOf(i).text(false)))
	}
	want := []string{
		"connect svc/messages → bot",
		"connect sys/task",
		"connect svc/mesages: 404 not found",
		"connect other ×2 (longest 1ms): 404 not found",
		"connect inbox",
		"connect: 404 not found",
		otlp.ConnectionSpanName + " ×2 (longest 1ms)",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the lines are\n%q\nwant\n%q", got, want)
	}
	// "sealab view" writes the row of a line with the same text.
	rd := &rowReader{traceView: tv}
	if got := rd.rowOf(tv.lines[1]); got.Name != otlp.ConnectionSpanName || got.Connect != "connect svc/messages → bot" {
		t.Errorf("the row of a connection is %+v", got)
	}
}

// A later level of a chain says of a connection what its own line would say.
func TestAChainShowsTheNamesOfAConnection(t *testing.T) {
	ask := sp("/", "system", sid(2), sid(1), otlp.ConnectionSpanName, 2, 1)
	ask.Facts = map[string]string{"sealab.service": "svc/messages", "sealab.host_service": "bot"}
	tree := buildTree([]readapi.Span{
		sp("/", "task", sid(99), "", "job", 0, 100),
		sp("/", "task", sid(1), sid(99), "step", 1, 50),
		ask,
	})
	tv := &traceView{traceData: &traceData{}}
	tv.lines = tree.lines(map[spanKey]bool{})
	want := "job › step › connect svc/messages → bot"
	if got := strings.TrimSpace(tv.partsOf(0).text(false)); got != want {
		t.Errorf("the line of the chain is %q, want %q", got, want)
	}
}

// Two groups of repeats of refused asks below one span open each by itself.
func TestEachGroupOfConnectionsOpensByItself(t *testing.T) {
	spans := []readapi.Span{sp("/", "task", sid(99), "", "turn", 0, 100)}
	for i, path := range []string{"/one", "/one", "/other", "/other"} {
		s := sp("/", "system", sid(i+1), sid(99), otlp.ConnectionSpanName, i+1, 1)
		s.Facts = map[string]string{"url.path": path, "http.response.status_code": "404"}
		spans = append(spans, s)
	}
	tree := buildTree(spans)
	unfolded := map[spanKey]bool{tree.roots[0].key: true}
	closed := tree.lines(unfolded)
	if len(closed) != 3 || closed[1].group == nil {
		t.Fatalf("%d lines, want the turn and two groups", len(closed))
	}
	unfolded[closed[1].group.key] = true
	tv := &traceView{traceData: &traceData{}}
	tv.lines = tree.lines(unfolded)
	var got []string
	for i := 1; i < len(tv.lines); i++ {
		got = append(got, strings.TrimSpace(tv.partsOf(i).text(false)))
	}
	want := []string{
		"connect one: 404 not found",
		"connect one: 404 not found",
		"connect other ×2 (longest 1ms): 404 not found",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the lines are\n%q\nwant\n%q", got, want)
	}
}
