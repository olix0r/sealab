package linker

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

const (
	ruleOne = "out udp to region1.v2.argotunnel.com:7844"
	ruleTwo = "out udp to region2.v2.argotunnel.com:7844"
	ruleDNS = "out tls to 1.1.1.1:853"
	stored3 = ruleOne + "; " + ruleTwo + "; " + ruleDNS
)

// spaced3 is the three rules of stored3 as an operator writes them in a shell:
// with line ends, other white space, a rule twice and a last ";".
const spaced3 = "\n\t" + ruleOne + ";\r\n  " + ruleTwo + " ;\n  " + ruleDNS + ";" + ruleOne + " ;\n"

// manyRules returns a text of n rules.
func manyRules(prefix string, n int) string {
	var rules []string
	for i := range n {
		rules = append(rules, fmt.Sprintf("out %s%02d", prefix, i))
	}
	return strings.Join(rules, "; ")
}

// wantCalls compares the calls of CheckTethers since the last, each with its
// texts.
func wantCalls(t *testing.T, fr *fakeRunner, what string, want ...[]string) {
	t.Helper()
	got := fr.asked()
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Errorf("%s: the Runner got the calls %q, want %q", what, got, want)
	}
}

// A text of several rules is stored with "; " between two, each rule once, in
// the order given, and the Runner checks its rules in one call.
func TestATextOfSeveralRulesHasOneStoredForm(t *testing.T) {
	fr := newFakeRunner()
	l, root := newTetherLinker(t, fr, nil, map[string]string{"/net/cloudflared": spaced3})
	wantCalls(t, fr, "the Bind", []string{ruleOne, ruleTwo, ruleDNS})
	wantTethers(t, root, "", "/net/cloudflared="+stored3)
	if got := readRecordMap(t, l, rootRecordID)["tethers"]; !jsonEqual(got, map[string]any{"/net/cloudflared": stored3}) {
		t.Errorf("the record holds %v", got)
	}
}

// The Linker compares the stored forms: other white space is no change, and
// another order or another rule is one, which waits for the tasks.
func TestOtherWhiteSpaceIsNoChangeOfATether(t *testing.T) {
	fr := newFakeRunner()
	_, root := newTetherLinker(t, fr, nil, map[string]string{"/net/a": stored3})
	newTetherRealm(t, root, "top", `{"/n":"/net"}`)
	spawnIn(t, root, `{"realm":"top","image":"img"}`)
	fr.asked()
	giveTethers(t, root, map[string]string{"/net/a": spaced3})
	wantCalls(t, fr, "other white space")
	for what, text := range map[string]string{
		"another order": ruleTwo + "; " + ruleOne + "; " + ruleDNS,
		"an added rule": stored3 + "; out more",
	} {
		if m := refused(t, root, `{"tethers":`+jsonOf(map[string]string{"/net/a": text})+`}`); !strings.Contains(m, "only a change that adds") {
			t.Errorf("%s: the refusal is %q", what, m)
		}
	}
	// A new path below a prefix is taken at any time.
	giveTethers(t, root, map[string]string{"/net/b": "out b"})
	wantTethers(t, root, "top", "/n/a="+stored3+"|/n=/net", "/n/b=out b|/n=/net")
}

// A text is one rule or more, with ";" between two, and each rule has the
// checks of a rule. A refusal of a rule names the path and that rule.
func TestTheRootRefusesATextThatIsNoListOfRules(t *testing.T) {
	_, root := newTetherLinker(t, newFakeRunner(), nil, map[string]string{"/kept": "out kept"})
	long := "out " + strings.Repeat("a", runner.MaxRuleText-4)
	giveTethers(t, root, map[string]string{"/long": long + "; " + "out b" + "; " + long + ";"})
	for _, c := range []struct{ text, want string }{
		{"", "holds no rule"},
		{" \n", "holds no rule"},
		{";", "holds no rule"},
		{"out a;;out b", "holds an empty rule"},
		{";out a", "holds an empty rule"},
		{"out a;;", "holds an empty rule"},
		{"out a\nout b", `holds a line end with no ";" before it: a semicolon goes between two rules`},
		{"out a\r\nout b", "a semicolon goes between two rules"},
		{"out a, out b", "holds a comma: a semicolon goes between two rules"},
		{"out a,\nout b", "a semicolon goes between two rules"},
		{"out a; tls to x; out c", `/a, "tls to x", is no rule`},
		{"out a; " + long + "a; out c", "is no rule: it has at most 1024 bytes"},
		{"out a; /kept", "starts with \"in \" or \"out \""},
		{"out a; out é", `/a, "out é", is no rule: it holds printable ASCII alone`},
	} {
		if m := refused(t, root, `{"tethers":`+jsonOf(map[string]string{"/a": c.text})+`}`); !strings.Contains(m, c.want) || !strings.Contains(m, "/a") {
			t.Errorf("%q: the message is %q, want %q", c.text, m, c.want)
		}
	}
	wantTethers(t, root, "", "/kept=out kept", "/long="+long+"; out b")
}

// The refusal of sealab-tether names the path and the one rule that it refuses.
func TestARefusalOfARuleNamesThePathAndTheRule(t *testing.T) {
	fr := newFakeRunner()
	_, root := newTetherLinker(t, fr, nil, map[string]string{"/a": "out a"})
	fr.checkFault = func(text string) error {
		if text == "out bad" {
			return service.Errorf(service.InvalidArgument, `%q is no rule: sealab-tether does not read it`, text)
		}
		return nil
	}
	m := refused(t, root, `{"tethers":{"/llm":"out good; out bad; out c"}}`)
	if want := `the source of /llm: "out bad" is no rule: sealab-tether does not read it`; m != want {
		t.Errorf("the message is %q, want %q", m, want)
	}
	wantTethers(t, root, "", "/a=out a")
}

// The root holds 64 rules, and a realm 64 after the prefixes are read. A rule
// in two tethers counts twice.
func TestTheBoundOfTethersCountsRules(t *testing.T) {
	fr := newFakeRunner()
	_, root := newTetherLinker(t, fr, nil, map[string]string{"/many/a": manyRules("w", 32), "/many/b": manyRules("w", 30)})
	if m := refused(t, root, `{"tethers":{"/c":"`+manyRules("c", 3)+`"}}`); !strings.Contains(m, "the root holds at most 64 rules") {
		t.Errorf("the refusal of the root is %q", m)
	}
	// 62 rules and 2 more.
	giveTethers(t, root, map[string]string{"/two": "out x; out y"})
	newTetherRealm(t, root, "all", `{"/a":"/many/a","/b":"/many/a"}`)
	for _, c := range []string{`{"/a":"/many/a","/b":"/many/a","/c":"/two"}`, `{"/m":"/many","/two":"/two","/more":"/two"}`} {
		a := mustCall(t, root, "POST", realmSvc+"/New", `{"name":"over","tethers":`+c+`}`)
		wantCodeOf(t, a, http.StatusBadRequest, service.InvalidArgument)
		if m := messageOf(a); !strings.Contains(m, "a realm holds at most 64 rules") {
			t.Errorf("%s: the refusal is %q", c, m)
		}
	}
	newTetherRealm(t, root, "full", `{"/m":"/many","/two":"/two"}`)
}

// A rule that a tether gains can take a realm below over its bound.
func TestARuleThatABindAddsPastTheBoundOfARealmIsRefused(t *testing.T) {
	_, root := newTetherLinker(t, newFakeRunner(), nil, map[string]string{"/many": manyRules("w", 32)})
	newTetherRealm(t, root, "twice", `{"/a":"/many","/b":"/many"}`)
	m := refused(t, root, `{"tethers":{"/many":"`+manyRules("w", 33)+`"}}`)
	if !strings.Contains(m, "the realm twice") || !strings.Contains(m, "at most 64 rules") {
		t.Errorf("the refusal is %q", m)
	}
}

// A start gives the Runner each rule of the realm's tethers, sorted, each
// once, and no semicolon.
func TestAStartGivesTheRunnerEachRuleOnce(t *testing.T) {
	fr, _, root := tetherStartTest(t)
	giveTethers(t, root, map[string]string{"/x/a": "out c; out a", "/x/b": "out b; out c"})
	newWords(t, root, `{"name":"two","tethers":{"/a":"/x/a","/b":"/x/b","/again":"/x/a"}}`, "img")
	spawnIn(t, root, `{"realm":"two","image":"img"}`)
	wantStart(t, fr, "Spawn", "", []string{"out a", "out b", "out c"})
}

// A record with a text of several rules restores, and one whose text has other
// white space restores in the stored form.
func TestARestoreOfATetherOfSeveralRules(t *testing.T) {
	fr := newFakeRunner()
	l, root := newTetherLinker(t, fr, nil, map[string]string{"/a": stored3})
	newTetherRealm(t, root, "top", `{"/a":"/a"}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	putRecord(t, l, rootRecordID, map[string]any{"tethers": map[string]string{"/a": stored3, "/b": "out b "}})
	fr.asked()
	l = relink(t, fr, l, nil)
	root = rootCaller(l)
	wantTethers(t, root, "", "/a="+stored3, "/b=out b")
	wantTethers(t, root, "top", "/a="+stored3+"|/a=/a")
	giveTethers(t, root, map[string]string{"/b": "out b"})
	wantCalls(t, fr, "a restore, and the same rule")
}
