package rex

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
)

const (
	block = "block:11111111-1111-1111-1111-111111111111"
	pane  = "block:22222222-2222-2222-2222-222222222222"
)

func newRex(t *testing.T, behave string) (*Rex, *rextest.Stub) {
	t.Helper()
	s := rextest.New(t, behave)
	r, err := Find(s.Getenv(block), "/usr/bin/sealab", "/run/s.sock")
	if err != nil {
		t.Fatal(err)
	}
	r.Timeout = 2 * time.Second
	return r, s
}

// Each place gives the arguments whole, and no shell reads them.
func TestOpenGivesRexItsArgumentsWhole(t *testing.T) {
	r, s := newRex(t, "")
	for _, c := range []struct {
		where, near string
		view        View
		want        []string
	}{
		{"right", "", View{Kind: Task, ID: "tttt0001"}, []string{"split", "-s", block, "-b", block, "--split=right", "--focus=false", "--json", "--label", "task tttt0001", "--env", "SEALAB_SOCKET=/run/s.sock", "--", "/usr/bin/sealab", "view", "task", "tttt0001"}},
		{"below", pane, View{Kind: Task, ID: "tttt0001"}, []string{"split", "-s", pane, "-b", pane, "--split=below", "--focus=false", "--json", "--label", "task tttt0001", "--env", "SEALAB_SOCKET=/run/s.sock", "--", "/usr/bin/sealab", "view", "task", "tttt0001"}},
		{"tab", "", View{Kind: Task, ID: "tttt0001"}, []string{"run", "-s", block, "--focus=false", "--json", "--label", "task tttt0001", "--env", "SEALAB_SOCKET=/run/s.sock", "--", "/usr/bin/sealab", "view", "task", "tttt0001"}},
		{"right", "", View{Kind: Realm, ID: "rrrr0001"}, []string{"split", "-s", block, "-b", block, "--split=right", "--focus=false", "--json", "--label", "realm rrrr0001", "--env", "SEALAB_SOCKET=/run/s.sock", "--", "/usr/bin/sealab", "view", "realm", "rrrr0001"}},
		{"below", pane, View{Kind: Top}, []string{"split", "-s", pane, "-b", pane, "--split=below", "--focus=false", "--json", "--label", "top", "--env", "SEALAB_SOCKET=/run/s.sock", "--", "/usr/bin/sealab", "top"}},
		{"right", "", View{Kind: Host, ID: ""}, []string{"split", "-s", block, "-b", block, "--split=right", "--focus=false", "--json", "--label", "realm /", "--env", "SEALAB_SOCKET=/run/s.sock", "--", "/usr/bin/sealab", "view", "realm"}},
	} {
		pane, err := r.Open(context.Background(), c.where, c.near, c.view)
		if err != nil || !strings.HasPrefix(pane, "block:") {
			t.Fatalf("%s: %q, %v", c.where, pane, err)
		}
		calls := s.Calls()
		if got := calls[len(calls)-1]; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: rex got\n%q\nwant\n%q", c.where, got, c.want)
		}
	}
}

// Rex is present with a block and a program on the path, and with nothing
// else.
func TestRexIsPresentWithABlockAndAProgram(t *testing.T) {
	s := rextest.New(t, "")
	for name, getenv := range map[string]func(string) (string, bool){
		"no block":    s.Getenv(""),
		"no program":  rextest.New(t, "").Getenv(block), // the path of another directory
		"empty block": func(k string) (string, bool) { return "", k == "REX_BLOCK" },
	} {
		if name == "no program" {
			getenv = func(k string) (string, bool) {
				if k == "REX_BLOCK" {
					return block, true
				}
				return t.TempDir(), k == "PATH"
			}
		}
		if _, err := Find(getenv, "/p", "/s"); !errors.Is(err, ErrAbsent) {
			t.Errorf("%s: %v, want ErrAbsent", name, err)
		}
	}
}

// Status 3 says that the pane is gone, and any other status is a failure
// that says the first line of rex's standard error, on one line.
func TestRexSaysAGonePaneAndAFailure(t *testing.T) {
	r, _ := newRex(t, `echo 'Error: block target "block:1" not found' >&2; exit 3`)
	if _, err := r.Open(context.Background(), "below", pane, View{Kind: Task, ID: "t"}); !errors.Is(err, ErrGone) {
		t.Errorf("split: %v, want ErrGone", err)
	}
	if _, err := r.Open(context.Background(), "below", pane, View{Kind: Task, ID: "t"}); err == nil || !strings.Contains(err.Error(), `block target "block:1" not found`) {
		t.Errorf("split: %v, want what rex wrote", err)
	}
	if err := r.Focus(context.Background(), "block:1"); !errors.Is(err, ErrGone) {
		t.Errorf("focus: %v, want ErrGone", err)
	}
	r, _ = newRex(t, `exit 3`)
	if err := r.Focus(context.Background(), "block:1"); !errors.Is(err, ErrGone) || err.Error() != "the pane is gone" {
		t.Errorf("a status 3 with no standard error: %q, want %q", err, "the pane is gone")
	}
	r, _ = newRex(t, `printf 'boom\001\tnow\nsecond line\n' >&2; exit 1`)
	_, err := r.Open(context.Background(), "right", "", View{Kind: Task, ID: "t"})
	if err == nil || errors.Is(err, ErrGone) || !strings.Contains(err.Error(), "boom") || strings.ContainsAny(err.Error(), "\n\t\x01") || strings.Contains(err.Error(), "second") {
		t.Errorf("failure: %v", err)
	}
}

// A call that does not end is stopped after the timeout, and an answer
// with no pane is a failure.
func TestRexCallsEndAndAnswerAPane(t *testing.T) {
	r, _ := newRex(t, `sleep 30`)
	r.Timeout = 200 * time.Millisecond
	start := time.Now()
	if _, err := r.Open(context.Background(), "right", "", View{Kind: Task, ID: "t"}); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("a call that hangs: %v after %v", err, time.Since(start))
	}
	r, _ = newRex(t, `echo '{"block_ids":[]}'; exit 0`)
	if _, err := r.Open(context.Background(), "right", "", View{Kind: Task, ID: "t"}); err == nil {
		t.Error("an answer with no pane is no failure")
	}
}

const (
	traceID = "0af7651916cd43dd8448eb211c80319c"
	spanID  = "b7ad6b7169203331"
)

// A trace opens as "view trace TRACE", with --span when the view has a span,
// and its label has the first 8 digits of the trace.
func TestOpenGivesRexTheViewOfATrace(t *testing.T) {
	r, s := newRex(t, "")
	head := []string{"split", "-s", block, "-b", block, "--split=right", "--focus=false", "--json", "--label"}
	tail := []string{"--env", "SEALAB_SOCKET=/run/s.sock", "--", "/usr/bin/sealab", "view", "trace", traceID}
	for _, c := range []struct {
		view View
		want []string
	}{
		{View{Kind: Trace, ID: traceID}, append(append(append([]string{}, head...), "trace 0af76519"), tail...)},
		{View{Kind: Trace, ID: traceID, Span: spanID}, append(append(append([]string{}, head...), "trace 0af76519"), append(tail, "--span", spanID)...)},
	} {
		if _, err := r.Open(context.Background(), "right", "", c.view); err != nil {
			t.Fatal(err)
		}
		calls := s.Calls()
		if got := calls[len(calls)-1]; !reflect.DeepEqual(got, c.want) {
			t.Errorf("rex got\n%q\nwant\n%q", got, c.want)
		}
	}
}

// Only ids of the right form reach rex: an id that is an option, one of 31
// digits, one that is all zeros and a span of 15 digits open nothing.
func TestOpenOfATraceChecksTheFormOfItsIds(t *testing.T) {
	r, s := newRex(t, "")
	for _, v := range []View{
		{Kind: Trace, ID: "--x"},
		{Kind: Trace, ID: traceID[:31]},
		{Kind: Trace, ID: strings.Repeat("0", 32)},
		{Kind: Trace, ID: traceID + "0"},
		{Kind: Trace, ID: strings.Repeat("g", 32)},
		{Kind: Trace, ID: traceID, Span: spanID[:15]},
		{Kind: Trace, ID: traceID, Span: strings.Repeat("0", 16)},
		{Kind: Trace, ID: traceID, Span: "--span=1234567"},
	} {
		if _, err := r.Open(context.Background(), "right", "", v); err == nil {
			t.Errorf("%+v opened", v)
		}
	}
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
}

func TestTheFormOfAnId(t *testing.T) {
	for id, want := range map[string]bool{traceID: true, strings.ToUpper(traceID): true, traceID[:31]: false, "": false, strings.Repeat("0", 32): false, "--x": false} {
		if got := IsTraceID(id); got != want {
			t.Errorf("IsTraceID(%q) = %v", id, got)
		}
	}
	for id, want := range map[string]bool{spanID: true, spanID[:15]: false, strings.Repeat("0", 16): false, traceID: false} {
		if got := IsSpanID(id); got != want {
			t.Errorf("IsSpanID(%q) = %v", id, got)
		}
	}
}

// Only a pane id of the right form reaches rex as the pane to split.
func TestOpenChecksTheFormOfThePaneToSplit(t *testing.T) {
	r, s := newRex(t, "")
	for _, near := range []string{"--x", "block:2222", "main", "block:22222222-2222-2222-2222-22222222222g", pane + "0", "BLOCK:22222222-2222-2222-2222-222222222222"} {
		if _, err := r.Open(context.Background(), "right", near, View{Kind: Task, ID: "tttt0001"}); err == nil {
			t.Errorf("near %q opened", near)
		}
	}
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
	for id, want := range map[string]bool{pane: true, "block:AAAAAAAA-2222-2222-2222-22222222222B": true, "block:1": false, "": false, "--x": false, pane[6:]: false} {
		if got := IsPaneID(id); got != want {
			t.Errorf("IsPaneID(%q) = %v", id, got)
		}
	}
}

// A span opens as "view span TRACE SPAN", and its label has the word span and
// the first 8 digits of the span.
func TestOpenGivesRexTheViewOfASpan(t *testing.T) {
	r, s := newRex(t, "")
	if _, err := r.Open(context.Background(), "below", pane, View{Kind: Span, ID: traceID, Span: spanID}); err != nil {
		t.Fatal(err)
	}
	want := []string{"split", "-s", pane, "-b", pane, "--split=below", "--focus=false", "--json", "--label", "span b7ad6b71", "--env", "SEALAB_SOCKET=/run/s.sock", "--", "/usr/bin/sealab", "view", "span", traceID, spanID}
	if got := s.Calls()[0]; !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// A span needs both ids, of the form that "sealab view span" takes.
func TestOpenOfASpanChecksTheFormOfItsIds(t *testing.T) {
	r, s := newRex(t, "")
	for _, v := range []View{
		{Kind: Span, ID: traceID},
		{Kind: Span, Span: spanID},
		{Kind: Span, ID: "--x", Span: spanID},
		{Kind: Span, ID: traceID, Span: spanID[:15]},
		{Kind: Span, ID: traceID, Span: strings.Repeat("0", 16)},
		{Kind: Span, ID: traceID, Span: "--span=1234567"},
	} {
		if _, err := r.Open(context.Background(), "right", "", v); err == nil {
			t.Errorf("%+v opened", v)
		}
	}
	if n := len(s.Calls()); n != 0 {
		t.Errorf("rex got %d calls", n)
	}
}

// Close gives rex the pane whole, says a gone pane as ErrGone, and passes no
// text that is no pane id.
func TestCloseClosesAPaneByItsFullId(t *testing.T) {
	r, s := newRex(t, "")
	if err := r.Close(context.Background(), pane); err != nil {
		t.Fatal(err)
	}
	if got, want := s.Calls()[0], []string{"block", "close", pane}; !reflect.DeepEqual(got, want) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
	for _, bad := range []string{"--x", "main", "block:1", ""} {
		if err := r.Close(context.Background(), bad); err == nil {
			t.Errorf("Close(%q) went on", bad)
		}
	}
	if n := len(s.Calls()); n != 1 {
		t.Errorf("rex got %d calls", n)
	}
	r, _ = newRex(t, `exit 3`)
	if err := r.Close(context.Background(), pane); !errors.Is(err, ErrGone) {
		t.Errorf("a gone pane: %v, want ErrGone", err)
	}
	r, _ = newRex(t, `echo 'no way' >&2; exit 1`)
	if err := r.Close(context.Background(), pane); err == nil || errors.Is(err, ErrGone) || !strings.Contains(err.Error(), "no way") {
		t.Errorf("a failure: %v", err)
	}
	r, _ = newRex(t, `sleep 30`)
	r.Timeout = 200 * time.Millisecond
	if err := r.Close(context.Background(), pane); err == nil {
		t.Error("a close that hangs is no failure")
	}
}

// The view of "sealab top" opens as "top", with the id of the realm that it
// starts at when it has one, and the label has that id. An id of another form
// opens nothing.
func TestOpenGivesRexTheTopOfARealm(t *testing.T) {
	r, s := newRex(t, "")
	head := []string{"split", "-s", block, "-b", block, "--split=right", "--focus=false", "--json", "--label"}
	tail := []string{"--env", "SEALAB_SOCKET=/run/s.sock", "--", "/usr/bin/sealab", "top"}
	for _, c := range []struct {
		view View
		want []string
	}{
		{View{Kind: Top}, append(append(append([]string{}, head...), "top"), tail...)},
		{View{Kind: Top, ID: "k3v9x2ma"}, append(append(append([]string{}, head...), "top k3v9x2ma"), append(tail, "k3v9x2ma")...)},
	} {
		if _, err := r.Open(context.Background(), "right", "", c.view); err != nil {
			t.Fatal(err)
		}
		calls := s.Calls()
		if got := calls[len(calls)-1]; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v: rex got\n%q\nwant\n%q", c.view, got, c.want)
		}
	}
	n := len(s.Calls())
	for _, id := range []string{"--x", "a b", "A", "k3v9x2ma/k3v9x2mb", strings.Repeat("a", 33)} {
		if _, err := r.Open(context.Background(), "right", "", View{Kind: Top, ID: id}); err == nil {
			t.Errorf("the id %q opened a pane", id)
		}
	}
	if got := len(s.Calls()); got != n {
		t.Errorf("rex got %d calls for ids that are no ids", got-n)
	}
}

// The output of a task opens as "view output ID", with the id in its label.
func TestOpenGivesRexTheViewOfAnOutput(t *testing.T) {
	r, s := newRex(t, "")
	if _, err := r.Open(context.Background(), "below", "", View{Kind: Output, ID: "6f9yphxl"}); err != nil {
		t.Fatal(err)
	}
	want := []string{"split", "-s", block, "-b", block, "--split=below", "--focus=false", "--json", "--label", "output 6f9yphxl", "--env", "SEALAB_SOCKET=/run/s.sock", "--", "/usr/bin/sealab", "view", "output", "6f9yphxl"}
	if got := s.Calls(); !reflect.DeepEqual(got, [][]string{want}) {
		t.Errorf("rex got\n%q\nwant\n%q", got, want)
	}
}

// The usage of a realm opens as "view usage ID", of a task as "view usage
// --task ID", and of the host as "view usage", with the window when there is
// one. The label is "usage ID", or "usage host", and an id of another form
// opens nothing.
func TestOpenGivesRexTheViewOfTheUsage(t *testing.T) {
	r, s := newRex(t, "")
	head := []string{"split", "-s", block, "-b", block, "--split=right", "--focus=false", "--json", "--label"}
	tail := []string{"--env", "SEALAB_SOCKET=/run/s.sock", "--", "/usr/bin/sealab", "view", "usage"}
	call := func(label string, args ...string) []string {
		return append(append(append(append([]string{}, head...), label), tail...), args...)
	}
	for _, c := range []struct {
		view View
		want []string
	}{
		{View{Kind: Usage}, call("usage host")},
		{View{Kind: Usage, ID: "k3v9x2ma"}, call("usage k3v9x2ma", "k3v9x2ma")},
		{View{Kind: UsageTask, ID: "6f9yphxl"}, call("usage 6f9yphxl", "--task", "6f9yphxl")},
		{View{Kind: Usage, ID: "k3v9x2ma", Window: "1h"}, call("usage k3v9x2ma", "--window", "1h", "k3v9x2ma")},
	} {
		if _, err := r.Open(context.Background(), "right", "", c.view); err != nil {
			t.Fatal(err)
		}
		calls := s.Calls()
		if got := calls[len(calls)-1]; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v: rex got\n%q\nwant\n%q", c.view, got, c.want)
		}
	}
	n := len(s.Calls())
	for _, v := range []View{{Kind: Usage, ID: "a b"}, {Kind: UsageTask, ID: "--x"}, {Kind: UsageTask}, {Kind: Usage, Window: "2h"}} {
		if _, err := r.Open(context.Background(), "right", "", v); err == nil {
			t.Errorf("%+v opened a pane", v)
		}
	}
	if got := len(s.Calls()); got != n {
		t.Errorf("rex got %d calls for views that are none", got-n)
	}
}

// A service opens as "view service NAME", with "--realm ID" for a realm and
// none for the host's path. A name or a realm id of another form opens
// nothing: the name reaches the program's arguments.
func TestOpenGivesRexTheViewOfAService(t *testing.T) {
	r, s := newRex(t, "")
	head := []string{"split", "-s", block, "-b", block, "--split=right", "--focus=false", "--json", "--label"}
	tail := []string{"--env", "SEALAB_SOCKET=/run/s.sock", "--", "/usr/bin/sealab", "view", "service"}
	call := func(label string, args ...string) []string {
		return append(append(append(append([]string{}, head...), label), tail...), args...)
	}
	for _, c := range []struct {
		view View
		want []string
	}{
		{View{Kind: Service, ID: "bsky.read"}, call("service bsky.read", "bsky.read")},
		{View{Kind: Service, ID: "bsky.read", Realm: "k3v9x2ma"}, call("service bsky.read", "bsky.read", "--realm", "k3v9x2ma")},
	} {
		if _, err := r.Open(context.Background(), "right", "", c.view); err != nil {
			t.Fatal(err)
		}
		calls := s.Calls()
		if got := calls[len(calls)-1]; !reflect.DeepEqual(got, c.want) {
			t.Errorf("%+v: rex got\n%q\nwant\n%q", c.view, got, c.want)
		}
	}
	n := len(s.Calls())
	for _, v := range []View{{Kind: Service}, {Kind: Service, ID: "--x"}, {Kind: Service, ID: "a b"}, {Kind: Service, ID: "a", Realm: "a b"}} {
		if _, err := r.Open(context.Background(), "right", "", v); err == nil {
			t.Errorf("%+v opened a pane", v)
		}
	}
	if got := len(s.Calls()); got != n {
		t.Errorf("a refused view called rex")
	}
}

// A view in a new pane takes the switch of connect/v1 from its caller: a new
// pane has the environment of Rex's server, and not the caller's.
func TestOpenPassesTheSwitchOfConnect(t *testing.T) {
	s := rextest.New(t, "")
	get := s.Getenv(block)
	r, err := Find(func(k string) (string, bool) {
		if k == connectclient.SwitchEnv {
			return "1", true
		}
		return get(k)
	}, "/usr/bin/sealab", "/run/s.sock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Open(t.Context(), "tab", "", View{Kind: Top}); err != nil {
		t.Fatal(err)
	}
	want := []string{"run", "-s", block, "--focus=false", "--json", "--label", "top", "--env", "SEALAB_SOCKET=/run/s.sock", "--env", "SEALAB_CONNECT=1", "--", "/usr/bin/sealab", "top"}
	if got := s.Calls(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("rex got %q, want %q", got, want)
	}
}
