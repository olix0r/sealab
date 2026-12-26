package linker

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// asked returns the texts of each call of CheckTethers since the last asked.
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
	_, root := newTetherLinker(t, fr, nil, map[string]string{"/a": "out a", "/b": "out b"})
	wantAsked(t, fr, "the first Bind", "out a", "out b")
	giveRoot(t, root, `"tethers":{"/a":"out a","/b":"out b2","/c":"out c","/d":"out c"}`)
	wantAsked(t, fr, "a change and two added paths of one text", "out b2", "out c", "out c")
	const keeps = `"images":{"img":"localhost/img"},"tethers":{"/a":"out a","/b":"out b2","/c":"out c","/d":"out c"}`
	giveRoot(t, root, `"exact":true,`+keeps)
	wantAsked(t, fr, "an exact Bind of the tethers that stay")
	giveRoot(t, root, `"exact":true,"images":{"img":"localhost/img"},"tethers":{"/a":"out a"}`)
	wantAsked(t, fr, "a removal")
	giveRoot(t, root, `"images":{"other":"localhost/other"}`)
	wantAsked(t, fr, "a Bind that touches no tether")
}

// The refusal of the Runner reaches the caller with the path of the tether,
// and nothing changes.
func TestARefusalOfATetherNamesItsPath(t *testing.T) {
	fr := newFakeRunner()
	l, root := newTetherLinker(t, fr, nil, map[string]string{"/a": "out a"})
	before := readRecordMap(t, l, rootRecordID)
	fr.checkFault = func(text string) error {
		if text == "out bad" {
			return service.Errorf(service.InvalidArgument, `"out bad" is no rule: sealab-tether does not read it`)
		}
		return nil
	}
	m := refused(t, root, `{"tethers":{"/good":"out good","/llm":"out bad"}}`)
	for _, want := range []string{"/llm", "sealab-tether does not read it"} {
		if !strings.Contains(m, want) {
			t.Errorf("the refusal %q lacks %q", m, want)
		}
	}
	if strings.Contains(m, "/good") {
		t.Errorf("the refusal %q names another path", m)
	}
	wantTethers(t, root, "", "/a=out a")
	if after := readRecordMap(t, l, rootRecordID); !jsonEqual(after["tethers"], before["tethers"]) {
		t.Errorf("the record of the root is %v, and was %v", after, before)
	}
}

// With no sealab-tether a Bind that adds a tether gets the Runner's line. One that
// only removes, or that touches none, passes: an operator clears tethers on a
// host that lost sealab-tether.
func TestAHostWithNoSealabTetherRemovesTethersAndAddsNone(t *testing.T) {
	fr := newFakeRunner()
	_, root := newTetherLinker(t, fr, nil, map[string]string{"/a": "out a"})
	fr.checkFault = func(string) error { return service.Errorf(service.Unavailable, noSealabTether) }
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"tethers":{"/b":"out b"}}`)
	wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
	if m := messageOf(a); m != noSealabTether {
		t.Errorf("the message is %q, want %q", m, noSealabTether)
	}
	wantTethers(t, root, "", "/a=out a")
	giveRoot(t, root, `"images":{"other":"localhost/other"}`)
	giveRoot(t, root, `"exact":true,"images":{"img":"localhost/img"}`)
	wantTethers(t, root, "")
}

// The Runner is asked with no lock of the Linker held, and a root that changed
// meanwhile refuses the call rather than take a text that nobody checked.
func TestTheRunnerIsAskedWithNoLockHeld(t *testing.T) {
	fr := newFakeRunner()
	l, root := newTetherLinker(t, fr, nil, map[string]string{"/a": "out a"})
	fr.checkFault = func(string) error {
		if !l.mu.TryLock() {
			t.Error("the Linker holds its lock while the Runner checks")
			return nil
		}
		l.mu.Unlock()
		return nil
	}
	giveRoot(t, root, `"tethers":{"/b":"out b"}`)
	var once bool
	fr.checkFault = func(string) error {
		if !once {
			once = true
			giveRoot(t, root, `"exact":true,"images":{"img":"localhost/img"}`)
		}
		return nil
	}
	// The call adds /c, and keeps /a as the root held it at the check.
	a := mustCall(t, root, "POST", realmSvc+"/Bind", `{"tethers":{"/a":"out a","/c":"out c"}}`)
	wantCodeOf(t, a, http.StatusServiceUnavailable, service.Unavailable)
	wantTethers(t, root, "")
}

// An "in" tether takes a source other than the host: a Bind of the root has
// the Runner check its text, and a restart keeps it.
func TestAnInboundTetherTakesAPrefixAndPublic(t *testing.T) {
	const prefix, public = "in tcp 8080 from 192.168.1.0/24", "in udp 4433 from public"
	fr := newFakeRunner()
	l, root := newTetherLinker(t, fr, nil, map[string]string{"/prefix": prefix, "/public": public})
	wantAsked(t, fr, "the Bind", prefix, public)
	wantTethers(t, root, "", "/prefix="+prefix, "/public="+public)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = relink(t, fr, l, nil)
	wantTethers(t, rootCaller(l), "", "/prefix="+prefix, "/public="+public)
}

// The Linker judges no language of an "in" tether: the Runner is asked about
// each text, and its refusal reaches the caller with the path.
func TestTheRunnerJudgesAnInboundTether(t *testing.T) {
	fr := newFakeRunner()
	_, root := newTetherLinker(t, fr, nil, map[string]string{"/ok": "in tcp 8080 from host"})
	fr.asked()
	fr.checkFault = func(text string) error {
		return service.Errorf(service.InvalidArgument, "%q is no rule", text)
	}
	for _, text := range []string{"in tcp 8080 from any", "in from host.example", "in tcp 8080"} {
		m := refused(t, root, `{"tethers":{"/in":"`+text+`"}}`)
		if want := `the source of /in: "` + text + `" is no rule`; m != want {
			t.Errorf("%q: the message is %q, want %q", text, m, want)
		}
		wantAsked(t, fr, text, text)
	}
	wantTethers(t, root, "", "/ok=in tcp 8080 from host")
}

// A restore asks the Runner nothing, so a Linker starts on a host with no
// sealab-tether and holds what it held.
func TestARestoreAsksNothingOfTheRunner(t *testing.T) {
	fr := newFakeRunner()
	l, root := newTetherLinker(t, fr, nil, map[string]string{"/a": "out a"})
	newTetherRealm(t, root, "top", `{"/a":"/a"}`)
	fr.asked()
	fr.checkFault = func(string) error { return service.Errorf(service.Unavailable, noSealabTether) }
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	l = relink(t, fr, l, nil)
	wantAsked(t, fr, "a restore")
	wantTethers(t, rootCaller(l), "", "/a=out a")
	wantTethers(t, rootCaller(l), "top", "/a=out a|/a=/a")
}
