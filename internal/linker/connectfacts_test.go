package linker

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"tangled.org/olix0r.net/sealab/service"
)

// The span of each ask says the path that the client asked for, and of a
// refusal its reason, both cleaned and cut.
func TestTheSpanOfAnAskSaysWhatWasAskedAndWhyItWasRefused(t *testing.T) {
	f, got, _, inB, _ := connectFixture(t)
	path := "/" + f.a + "/" + f.b + "/" + inB
	socket := socketOf(f.dir, inB)
	// span returns the next span of an ask of the task.
	span := func() map[string]any {
		t.Helper()
		deadline := time.After(5 * time.Second)
		for {
			select {
			case s := <-f.telemetry:
				for _, sp := range s.spans {
					if s.path == path && sp["name"] == "sealab.connection" {
						return sp
					}
				}
			case <-deadline:
				t.Fatal("no span of a connection")
			}
		}
	}
	text := func(sp map[string]any, key string) string {
		v, _ := attrValue(sp, key)["stringValue"].(string)
		return v
	}
	check := func(what, asked, reason string) {
		t.Helper()
		sp := span()
		if got := text(sp, "url.path"); got != asked {
			t.Errorf("%s: url.path is %q, want %q", what, got, asked)
		}
		if got := text(sp, "error.message"); got != reason {
			t.Errorf("%s: error.message is %q, want %q", what, got, reason)
		}
	}

	a := sendAsk(t, socket, askHead("/inbox/x"))
	d := nextDelivery(t, got)
	d.accept(t, 1, "")
	a.wantSwitch(t, "h2c", "")
	check("a switch", "/inbox/x", "")

	for _, c := range []struct {
		what, ask string
		status    int
		code      string
		asked     string
	}{
		{"a name that is none", "/nothing/x", 404, service.NotFound, "/nothing/x"},
		{"a query", "/inbox?a=1,b=2", 400, service.InvalidArgument, "/inbox?"},
		{"an absolute URL", "http://user:pw@host/inbox?key=s3cret", 400, service.InvalidArgument, "/inbox?"},
		{"a format character", "/a\u202eb//", 400, service.InvalidArgument, "/a?b//"},
		{"a path above the bound", "/" + strings.Repeat("a", 3000), 400, service.InvalidArgument, "/" + strings.Repeat("a", maxAskPath-1)},
		{"a cut inside a character", "/" + strings.Repeat("é", 1000), 400, service.InvalidArgument, "/" + strings.Repeat("é", (maxAskPath-1)/2)},
	} {
		message := sendAsk(t, socket, askHead(c.ask)).wantRefusal(t, c.status, c.code)
		check(c.what, c.asked, message)
	}

	// A server's refusal is the server's text.
	a = sendAsk(t, socket, askHead("/inbox/none"))
	nextDelivery(t, got).refuse(t, service.NotFound, "no\x1b\n"+strings.Repeat("é", 1500))
	a.wantRefusal(t, 404, service.NotFound)
	sp := span()
	reason := text(sp, "error.message")
	if !strings.HasPrefix(reason, "no??é") || len(reason) > 512 || len(reason) < 500 || !utf8.ValidString(reason) {
		t.Errorf("a server's refusal: error.message has %d bytes, %.40q", len(reason), reason)
	}
}

// The message of a start object that is refused can quote it, and an argument
// or a value of env can be a secret. The caller gets the message, and the span
// does not.
func TestTheSpanOfARefusedStartHoldsNoTextOfTheStartObject(t *testing.T) {
	f := newServeFixture(t)
	caller := startTask(t, rootCaller(f.l), spawning)
	socket := socketOf(f.dir, caller)
	for what, object := range map[string]string{
		"a value in env":             `{"image":"img","env":["TOKEN=s3cret"]}`,
		"a value in args":            `{"image":"img","args":"claude s3cret"}`,
		"a name of env that is none": `{"image":"img","env":{"A=s3cret":"v"}}`,
	} {
		message := sendAsk(t, socket, askHead("/sys/task/Run")+object+"\n").wantRefusal(t, 400, service.InvalidArgument)
		if !strings.Contains(message, "s3cret") {
			t.Errorf("%s: the caller reads %q, want the text of the object", what, message)
		}
		deadline := time.After(5 * time.Second)
		for found := false; !found; {
			select {
			case s := <-f.telemetry:
				for _, sp := range s.spans {
					if attrValue(sp, "url.path")["stringValue"] != "/sys/task/Run" {
						continue
					}
					found = true
					if got := attrValue(sp, "error.message")["stringValue"]; got != "the start object is refused" {
						t.Errorf("%s: error.message is %q", what, got)
					}
				}
			case <-deadline:
				t.Fatalf("%s: no span of a connection", what)
			}
		}
	}
}
