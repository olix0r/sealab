package linker

import (
	"net/http"
	"slices"
	"testing"
)

// brokenFixture is a team of realms below the root: b has a daemon that serves
// git, and g is empty. The root binds /blue=./b and /green=./g, and lends both
// to team, which binds /svc=/blue. team/a holds the binds given.
func brokenFixture(t *testing.T, binds string) *serveFixture {
	t.Helper()
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "b", "g")
	f.daemonIn(t, "b", "git", "git")
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/blue":"./b","/green":"./g"}}`)
	newNamed(t, root, `{"name":"team","bind":{"/svc":"/blue","/dir":"/blue","/green":"/green","/sys/service":"/sys/service"}}`)
	newNamed(t, root, `{"name":"team/a","bind":{`+binds+`,"/sys/service":"/sys/service"}}`)
	return f
}

// pathsListed returns the paths of the list of the realm of c.
func pathsListed(t *testing.T, c caller) []string {
	t.Helper()
	paths, _ := listedPaths(t, c, "/", "services")
	return paths
}

// teamBinds makes a Bind of team by the root, which must be taken.
func teamBinds(t *testing.T, f *serveFixture, body string) {
	t.Helper()
	callOK(t, rootCaller(f.l), realmSvc+"/Bind", body)
}

// restoresEach restarts the Linker, and fails the test when it holds a realm,
// which it does for one that does not restore, or lacks one of realms.
func restoresEach(t *testing.T, f *serveFixture, realms ...string) {
	t.Helper()
	l2 := relink(t, f.fr, f.l, f.config)
	wantNoneHeld(t, l2)
	for _, name := range realms {
		callOK(t, rootCaller(l2), realmSvc+"/Show", `{"realm":"`+name+`"}`)
	}
}

// wantNoneHeld fails the test when l holds a realm.
func wantNoneHeld(t *testing.T, l *Linker) {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.heldRealms {
		t.Errorf("the realm %s is held after a restart", r.ID)
	}
}

func TestAChangeAboveThatBreaksABindBelowIsTaken(t *testing.T) {
	f := brokenFixture(t, `"/git":"/svc/git","/set/git":"/svc/git"`)
	root := rootCaller(f.l)
	teamBinds(t, f, `{"realm":"team","bind":{"/svc":"/green"}}`)
	a := f.taskIn(t, "team/a")
	reaches(t, a, "/git/Call", "unavailable")
	// Its description is unavailable too, and not absent: sealab proxy says
	// which from that.
	wantCodeOf(t, mustCall(t, a, "GET", "/git", ""), http.StatusServiceUnavailable, "unavailable")
	if got := pathsListed(t, a); slices.Contains(got, "/git") || slices.Contains(got, "/set/git") {
		t.Errorf("the list holds a broken bind: %v", got)
	}
	// A set lists no broken bind.
	for _, e := range callOK(t, a, "/sys/service/Describe", `{"service":"/set"}`)["entries"].([]any) {
		t.Errorf("the set of a broken bind has the entry %v", e)
	}
	// The maker sees the bind, and why it leads nowhere.
	shown := callOK(t, root, realmSvc+"/Show", `{"realm":"team/a"}`)["services"]
	if !slices.ContainsFunc(shown.([]any), func(s any) bool { return s.(map[string]any)["name"] == "git" }) {
		t.Errorf("Show lacks the broken bind: %v", shown)
	}
	why := callOK(t, root, realmSvc+"/Explain", `{"realm":"team/a","path":"/git"}`)
	if why["end"] != "unavailable" || why["reason"] == nil {
		t.Errorf("Explain of the broken bind is %v", why)
	}
	restoresEach(t, f, "team", "team/a")
}

func TestABrokenBindWorksAgainWhenItsServerIsThere(t *testing.T) {
	f := brokenFixture(t, `"/git":"/svc/git"`)
	teamBinds(t, f, `{"realm":"team","bind":{"/svc":"/green"}}`)
	a := f.taskIn(t, "team/a")
	reaches(t, a, "/git/Call", "unavailable")
	f.daemonIn(t, "g", "git", "git")
	reaches(t, a, "/git/Call", "g /git/Call")
	if got := pathsListed(t, a); !slices.Contains(got, "/git") {
		t.Errorf("the list lacks the bind that works again: %v", got)
	}
}

func TestAChangeAboveThatPutsABindBelowAServerIsTaken(t *testing.T) {
	f := brokenFixture(t, `"/s":"/svc","/s/more":"/dir/git"`)
	teamBinds(t, f, `{"realm":"team","bind":{"/svc":"/blue/git"}}`)
	a := f.taskIn(t, "team/a")
	reaches(t, a, "/s/more/Call", "unavailable")
	got := pathsListed(t, a)
	if !slices.Contains(got, "/s") || slices.Contains(got, "/s/more") {
		t.Errorf("the list is %v, want /s and not /s/more", got)
	}
	restoresEach(t, f, "team", "team/a")
}

func TestABrokenLongerBindDoesNotFallThroughToAShorterOne(t *testing.T) {
	f := brokenFixture(t, `"/svc":"/svc","/svc/git":"/dir/git"`)
	teamBinds(t, f, `{"realm":"team","bind":{"/dir":"/green"}}`)
	a := f.taskIn(t, "team/a")
	// /svc holds git, and the longer bind takes the path all the same.
	reaches(t, a, "/svc/git/Call", "unavailable")
	if got := pathsListed(t, a); slices.Contains(got, "/svc/git") {
		t.Errorf("the list holds the shorter bind's server at a broken bind: %v", got)
	}
}

// The source holds each right side, which a restore needs: it refuses the
// removal of one that a realm two levels below needs.
func TestAnUnbindThatARealmBelowNeedsToRestoreIsRefused(t *testing.T) {
	f := brokenFixture(t, `"/git":"/svc/git"`)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"team/a/k","bind":{"/g":"/git"}}`)
	wantCodeOf(t, mustCall(t, root, "POST", realmSvc+"/Bind", `{"realm":"team","unbind":{"bind":["/svc"]}}`), http.StatusBadRequest, "invalid_argument")
	restoresEach(t, f, "team", "team/a", "team/a/k")
}

// hasNoEntry fails the test when List of /sys/service of c has the path.
func hasNoEntry(t *testing.T, c caller, path string) {
	t.Helper()
	if got := pathsListed(t, c); slices.Contains(got, path) {
		t.Errorf("the list holds %s, which leads nowhere: %v", path, got)
	}
}

// A broken bind can end at a set that the root lends and that lacks the part.
// It answers unavailable, and not as a path that no bind names.
func TestABrokenBindToAPathThatALentSetLacksAnswersUnavailable(t *testing.T) {
	f := brokenFixture(t, `"/git":"/svc/git","/s":"/svc"`)
	root := rootCaller(f.l)
	callOK(t, root, realmSvc+"/Bind", `{"bind":{"/base/x":"./g"}}`)
	callOK(t, root, realmSvc+"/Bind", `{"realm":"team","bind":{"/svc":"/base"}}`)
	a := f.taskIn(t, "team/a")
	reaches(t, a, "/git/Call", "unavailable")
	// No bind names this path: the set of /s lacks it.
	reaches(t, a, "/s/git/Call", "not_found")
	why := callOK(t, root, realmSvc+"/Explain", `{"realm":"team/a","path":"/git"}`)
	if why["end"] != "unavailable" {
		t.Errorf("Explain of the broken bind is %v", why)
	}
	hasNoEntry(t, a, "/git")
}
