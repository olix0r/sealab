package linker

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// asked returns the texts of each call of CheckAllowances since the last asked.
func (f *fakeRunner) asked() [][]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.checks
	f.checks = nil
	return out
}

func wantAsked(t *testing.T, fr *fakeRunner, what string, want ...string) {
	t.Helper()
	var got []string
	for _, texts := range fr.asked() {
		got = append(got, texts...)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("%s: the Runner was asked for %q, want %q", what, got, want)
	}
}

// A Bind of the root asks the Runner for the texts that it adds or changes,
// and for no other.
func TestABindOfTheRootAsksForTheNewTexts(t *testing.T) {
	fr := newFakeRunner()
	_, root := newIslandLinker(t, fr, nil, map[string]string{"/a": "out a", "/b": "out b"})
	wantAsked(t, fr, "the first Bind", "out a", "out b")
	giveRoot(t, root, `"island":{"/a":"out a","/b":"out b2","/c":"out c","/d":"out c"}`)
	wantAsked(t, fr, "a change and two added paths of one text", "out b2", "out c")
	const keeps = `"images":{"img":"localhost/img"},"island":{"/a":"out a","/b":"out b2","/c":"out c","/d":"out c"}`
	giveRoot(t, root, `"exact":true,`+keeps)
	wantAsked(t, fr, "an exact Bind of the island that stays")
	giveRoot(t, root, `"exact":true,"images":{"img":"localhost/img"},"island":{"/a":"out a"}`)
	wantAsked(t, fr, "a removal")
	giveRoot(t, root, `"images":{"other":"localhost/other"}`)
	wantAsked(t, fr, "a Bind that touches no allowance")
}

// The refusal of the Runner reaches the caller with the path of the allowance,
// and nothing changes.
func TestARefusalOfAnAllowanceNamesItsPath(t *testing.T) {
	fr := newFakeRunner()
	l, root := newIslandLinker(t, fr, nil, map[string]string{"/a": "out a"})
	before := readRecordMap(t, l, rootRecordID)
	fr.checkFault = func(text string) error {
		if text == "out bad" {
			return service.Errorf(service.InvalidArgument, `"out bad" is no allowance: rasta does not read it`)
		}
		return nil
	}
	m := refused(t, root, `{"island":{"/good":"out good","/llm":"out bad"}}`)
	for _, want := range []string{"/llm", "rasta does not read it"} {
		if !strings.Contains(m, want) {
			t.Errorf("the refusal %q lacks %q", m, want)
		}
	}
	if strings.Contains(m, "/good") {
		t.Errorf("the refusal %q names another path", m)
	}
	wantIsland(t, root, "", "/a=out a")
	if after := readRecordMap(t, l, rootRecordID); !jsonEqual(after["island"], before["island"]) {
		t.Errorf("the record of the root is %v, and was %v", after, before)
	}
}

// With no rasta a Bind that adds an allowance gets the Runner's line. One that
// only removes, or that touches none, passes: an operator clears an island on a
// host that lost rasta.
func TestAHostWithNoRastaRemovesAllowancesAndAddsNone(t *testing.T) {
	fr := newFakeRunner()
	_, root := newIslandLinker(t, fr, nil, map[string]string{"/a": "out a"})
	fr.checkFault = func(string) error { return service.Errorf(service.Unavailable, noRasta) }
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"island":{"/b":"out b"}}`)
	wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
	if m := messageOf(a); m != noRasta {
		t.Errorf("the message is %q, want %q", m, noRasta)
	}
	wantIsland(t, root, "", "/a=out a")
	giveRoot(t, root, `"images":{"other":"localhost/other"}`)
	giveRoot(t, root, `"exact":true,"images":{"img":"localhost/img"}`)
	wantIsland(t, root, "")
}

// The Runner is asked with no lock of the Linker held, and a root that changed
// meanwhile refuses the call rather than take a text that nobody checked.
func TestTheRunnerIsAskedWithNoLockHeld(t *testing.T) {
	fr := newFakeRunner()
	l, root := newIslandLinker(t, fr, nil, map[string]string{"/a": "out a"})
	fr.checkFault = func(string) error {
		if !l.mu.TryLock() {
			t.Error("the Linker holds its lock while the Runner checks")
			return nil
		}
		l.mu.Unlock()
		return nil
	}
	giveRoot(t, root, `"island":{"/b":"out b"}`)
	var once bool
	fr.checkFault = func(string) error {
		if !once {
			once = true
			giveRoot(t, root, `"exact":true,"images":{"img":"localhost/img"}`)
		}
		return nil
	}
	// The call adds /c, and keeps /a as the root held it at the check.
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"island":{"/a":"out a","/c":"out c"}}`)
	wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
	wantIsland(t, root, "")
}

// An "in" allowance takes "from host" alone, and the Runner is not asked about
// another.
func TestAnInboundAllowanceTakesFromHostAlone(t *testing.T) {
	fr := newFakeRunner()
	_, root := newIslandLinker(t, fr, nil, map[string]string{"/ok": "in tcp 8080 from host"})
	fr.asked()
	for _, text := range []string{"in tcp 8080 from any", "in tcp 8080", "in from host.example", "in tcp 8080 from host "} {
		m := refused(t, root, `{"island":{"/in":"`+text+`"}}`)
		if !strings.Contains(m, `an "in" allowance takes "from host" alone for now`) || !strings.Contains(m, "/in") {
			t.Errorf("%q: the message is %q", text, m)
		}
	}
	wantAsked(t, fr, "a refused text")
	wantIsland(t, root, "", "/ok=in tcp 8080 from host")
}

// A restore asks the Runner nothing, so a Linker starts on a host with no
// rasta and holds what it held.
func TestARestoreAsksNothingOfTheRunner(t *testing.T) {
	fr := newFakeRunner()
	l, root := newIslandLinker(t, fr, nil, map[string]string{"/a": "out a"})
	newIsland(t, root, "top", `{"/a":"/a"}`)
	fr.asked()
	fr.checkFault = func(string) error { return service.Errorf(service.Unavailable, noRasta) }
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = relink(t, fr, l, nil)
	wantAsked(t, fr, "a restore")
	wantIsland(t, rootCaller(l), "", "/a=out a")
	wantIsland(t, rootCaller(l), "top", "/a=out a|/a=/a")
}

// A record of the root with an inbound text that is not from the host is held,
// as for any text that fails its check: the root then holds no word and no
// allowance, so a realm that takes one from it is held too.
func TestARecordOfTheRootWithAnInboundTextIsHeld(t *testing.T) {
	fr := newFakeRunner()
	l, root := newIslandLinker(t, fr, nil, map[string]string{"/a": "out a"})
	newIsland(t, root, "top", `{"/a":"/a"}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	putRecord(t, l, rootRecordID, map[string]any{"island": map[string]string{"/a": "in tcp 1 from any"}})
	l = relink(t, fr, l, nil)
	root = rootCaller(l)
	wantIsland(t, root, "")
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"top"}`), http.StatusNotFound, service.NotFound)
}
