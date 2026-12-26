package linker

// The tests of the version service at /sys/version: docs/realm-contract.md,
// "The system's paths" and "The system's services".

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/internal/version"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

const versionGet = "/sys/version/Get"

// linkerBuild gives this process the build of a Linker, for one test.
func linkerBuild(t *testing.T) {
	t.Helper()
	v, c, d := version.BuildVersion, version.BuildCommit, version.BuildDate
	t.Cleanup(func() { version.BuildVersion, version.BuildCommit, version.BuildDate = v, c, d })
	version.BuildVersion, version.BuildCommit, version.BuildDate = "v1", "linkerc", "2026-12-26T00:00:00Z"
}

const linkerAnswer = `{"version":"v1","commit":"linkerc","date":"2026-12-26T00:00:00Z","modified":false,"platform":"` + runtime.GOOS + "/" + runtime.GOARCH + `","built_by":"go"}`

func runnerSays(f *serveFixture, answer func(context.Context) (runner.VersionOutput, error)) {
	f.fr.mu.Lock()
	defer f.fr.mu.Unlock()
	f.fr.version = answer
}

func runnerAnswers(out runner.VersionOutput, err error) func(context.Context) (runner.VersionOutput, error) {
	return func(context.Context) (runner.VersionOutput, error) { return out, err }
}

// sameJSON fails the test unless the answer is 200 with exactly the members of
// want.
func sameJSON(t *testing.T, what string, a answer, want string) {
	t.Helper()
	var got, w map[string]any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if a.status != http.StatusOK || json.Unmarshal(a.body, &got) != nil {
		t.Fatalf("%s: answer %d %s, want %s", what, a.status, a.body, want)
	}
	g, _ := json.Marshal(got)
	wj, _ := json.Marshal(w)
	if string(g) != string(wj) {
		t.Errorf("%s: answer %s, want %s", what, g, wj)
	}
}

// Get gives the build of the Linker, that of the Runner and whether the Runner
// has sealab-tether, and no other member.
func TestVersionGivesTheBuildOfTheLinkerAndOfTheRunner(t *testing.T) {
	linkerBuild(t)
	f := newServeFixture(t)
	root := rootCaller(f.l)
	for _, tethers := range []bool{true, false} {
		runnerSays(f, runnerAnswers(runner.VersionOutput{Build: version.Build{Commit: "runnerc", Modified: true, Platform: "linux/riscv64", BuiltBy: "nix"}, Tethers: tethers}, nil))
		want := linkerAnswer[:len(linkerAnswer)-1] + `,"runner":{"commit":"runnerc","modified":true,"platform":"linux/riscv64","built_by":"nix"},"tethers":` + map[bool]string{true: "true", false: "false"}[tethers] + `}`
		sameJSON(t, "Get", mustCall(t, root, "POST", versionGet, `{}`), want)
	}
}

// A Runner that is older, is away, fails or does not answer in 2 seconds gives
// the answer without it, and no word of its error.
func TestVersionWithNoWordFromTheRunnerGivesTheLinkerAlone(t *testing.T) {
	linkerBuild(t)
	f := newServeFixture(t)
	root := rootCaller(f.l)
	for name, err := range map[string]error{
		"older":  service.Errorf(service.NotFound, "secret-word"),
		"away":   service.Errorf(service.Unavailable, "secret-word"),
		"failed": service.Errorf(service.Internal, "secret-word"),
	} {
		runnerSays(f, runnerAnswers(runner.VersionOutput{Tethers: true}, err))
		sameJSON(t, name, mustCall(t, root, "POST", versionGet, `{}`), linkerAnswer)
	}
	runnerSays(f, func(ctx context.Context) (runner.VersionOutput, error) {
		<-ctx.Done()
		return runner.VersionOutput{}, ctx.Err()
	})
	began := time.Now()
	sameJSON(t, "hangs", mustCall(t, root, "POST", versionGet, `{}`), linkerAnswer)
	if took := time.Since(began); took < time.Second || took > 4*time.Second {
		t.Errorf("a Runner that hangs holds Get for %v, want about 2s", took)
	}
}

// The end of the caller ends the request to the Runner.
func TestTheEndOfTheCallerEndsTheCallOfTheRunner(t *testing.T) {
	f := newServeFixture(t)
	asked, ended := make(chan struct{}), make(chan struct{})
	runnerSays(f, func(ctx context.Context) (runner.VersionOutput, error) {
		close(asked)
		<-ctx.Done()
		close(ended)
		return runner.VersionOutput{}, ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequest("POST", versionGet, strings.NewReader(`{}`)).WithContext(ctx)
		f.l.Root().ServeHTTP(httptest.NewRecorder(), req)
	}()
	select {
	case <-asked:
	case <-done:
		t.Fatal("the call ends and the Runner is not asked")
	case <-time.After(5 * time.Second):
		t.Fatal("the Runner is not asked")
	}
	cancel()
	select {
	case <-ended:
	case <-time.After(time.Second):
		t.Error("the call of the Runner goes on after its caller left")
	}
	<-done
}

// A realm holds /sys/version when its maker binds it, under the path or another,
// or binds the set /sys, and no other realm does. A name of today of the path
// is none.
func TestARealmHoldsTheVersionWhenItsMakerBindsIt(t *testing.T) {
	linkerBuild(t)
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"none"}`)
	newNamed(t, root, `{"name":"single","bind":["/sys/task"]}`)
	newNamed(t, root, `{"name":"one","bind":["/sys/version"]}`)
	newNamed(t, root, `{"name":"set","bind":["/sys"]}`)
	newNamed(t, root, `{"name":"other","bind":{"/peer/v":"/sys/version"}}`)
	newNamed(t, root, `{"name":"other/below","bind":{"/w":"/peer/v"}}`)
	check := func() {
		t.Helper()
		root := rootCaller(f.l)
		for _, realm := range []string{"none", "single"} {
			c := f.taskIn(t, realm)
			wantCodeOf(t, mustCall(t, c, "POST", versionGet, `{}`), 404, "not_found")
			if names := heldNames(t, c); slices.Contains(names, "/sys/version") {
				t.Errorf("GET / of %s lists %v", realm, names)
			}
		}
		for realm, path := range map[string]string{"one": versionGet, "set": versionGet, "other": "/peer/v/Get", "other/below": "/w/Get"} {
			sameJSON(t, realm, mustCall(t, f.taskIn(t, realm), "POST", path, `{}`), linkerAnswer)
		}
		if got := setEntriesOf(t, f.taskIn(t, "set"), "/sys"); !slices.Contains(got, "/sys/version") {
			t.Errorf("GET /sys of set lists %v", got)
		}
		if got, want := bindsOf(t, root, "other"), []string{"/peer/v=/sys/version"}; !slices.Equal(got, want) {
			t.Errorf("Show of other gives %v, want %v", got, want)
		}
	}
	check()
	f.restart(t, nil)
	check()
	// A record of a bind whose two sides are the path keeps it.
	newNamed(t, rootCaller(f.l), `{"name":"own","bind":["/sys/version"]}`)
	f.restart(t, nil)
	root = rootCaller(f.l)
	if got, want := bindsOf(t, root, "one"), []string{"/sys/version=/sys/version"}; !slices.Equal(got, want) {
		t.Errorf("Show of one after a restart gives %v, want %v", got, want)
	}
	sameJSON(t, "own", mustCall(t, f.taskIn(t, "own"), "POST", versionGet, `{}`), linkerAnswer)
}

// The root takes no bind at, above or below the path. A realm below the root
// binds what it likes there, and keeps it over a restart.
func TestTheRootTakesNoBindThereAndARealmBelowKeepsItsOwn(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	f.realms(t, "svc")
	f.daemonIn(t, "svc", "srv", "x")
	for _, path := range []string{"/sys/version", "/sys/version/deep"} {
		refusedWith(t, root, "/sys/realm/Bind", `{"bind":{"`+path+`":"./svc/x"}}`, "already_exists")
	}
	newNamed(t, root, `{"name":"own","bind":{"/sys/version":"/test.B"}}`)
	check := func() {
		t.Helper()
		reaches(t, f.taskIn(t, "own"), "/sys/version/Call", hostAnswer("test.B", "/Call"))
	}
	check()
	f.restart(t, nil)
	check()
}

// The path has a description with its protocol, at the root and in a realm
// under its own path.
func TestTheDescriptionOfTheVersionService(t *testing.T) {
	f := newServeFixture(t)
	// The examples have the form of the schemas.
	servicetest.Check(t, service.Handler(f.l.versionService()), VersionPath)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"other","bind":{"/v":"/sys/version"}}`)
	for path, c := range map[string]caller{"/sys/version": root, "/v": f.taskIn(t, "other")} {
		a := mustCall(t, c, "GET", path, "")
		var d struct {
			Service, Protocol string
			Endpoints         []struct{ Name string }
		}
		if json.Unmarshal(a.body, &d); a.status != http.StatusOK || d.Service != path || d.Protocol != VersionProtocol || len(d.Endpoints) != 1 || d.Endpoints[0].Name != "Get" {
			t.Errorf("GET %s answers %d %s", path, a.status, a.body)
		}
	}
}

// The path has no name of today: sealab.version reaches nothing, in a request
// and in a bind.
func TestTheVersionHasNoNameOfToday(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"set","bind":["/sys"]}`)
	for _, c := range []caller{root, f.taskIn(t, "set")} {
		for _, path := range []string{"/sealab.version", "/sealab.version/Get"} {
			wantCodeOf(t, mustCall(t, c, "POST", path, `{}`), 404, "not_found")
		}
	}
	refusedWith(t, root, "/sys/realm/New", `{"name":"x","bind":["/sealab.version"]}`, "not_found")
}

// A bind names a whole service of the system.
func TestABindBelowTheVersionServiceIsRefused(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"one","bind":{"/v":"/sys/version"}}`)
	for _, body := range []string{`{"name":"x","bind":{"/v":"/sys/version/Get"}}`, `{"name":"one/x","bind":{"/w":"/v/Get"}}`} {
		m := refusedWith(t, root, "/sys/realm/New", body, "invalid_argument")
		if !strings.Contains(m, "below a service of the system") {
			t.Errorf("%s is refused with %q", body, m)
		}
	}
}

// The root holds /sys/version with no bind, and Explain ends at it.
func TestExplainLeadsToTheVersionService(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	newNamed(t, root, `{"name":"one","bind":{"/v":"/sys/version"}}`)
	out := callOK(t, root, "/sys/realm/Explain", `{"realm":"one","path":"/v"}`)
	if out["end"] != "server" || out["name"] != "sys/version" {
		t.Errorf("Explain of /v gives %v", maps.Clone(out))
	}
}

// Until the restore is whole, a call answers unavailable.
func TestVersionIsUnavailableWhileTheLinkerRestores(t *testing.T) {
	f := newServeFixture(t)
	f.l.mu.Lock()
	f.l.restoring = true
	f.l.mu.Unlock()
	wantCodeOf(t, mustCall(t, rootCaller(f.l), "POST", versionGet, `{}`), 503, "unavailable")
}

// A call of the version service makes no span, as a call of the other services
// of the system that a view reads.
func TestACallOfTheVersionServiceMakesNoSpan(t *testing.T) {
	if !NoSpan(VersionPath) {
		t.Error("NoSpan of the version path is false")
	}
}

// A record from before the root held the path can bind below it, where the
// root then served a name. The bind leads to nothing now, in the realm and in a
// realm below, and reaches no endpoint of the service.
func TestARecordOfABindBelowTheVersionServiceReachesNothing(t *testing.T) {
	f := newServeFixture(t)
	root := rootCaller(f.l)
	old := newNamed(t, root, `{"name":"old","bind":["/sys/version"]}`)
	below := newNamed(t, root, `{"name":"old/below","bind":["/sys/version"]}`)
	f.restart(t, map[string]map[string]any{
		old:   {"services": map[string]string{"/w": "/sys/version/Get"}},
		below: {"services": map[string]string{"/u": "/w"}},
	})
	wantCodeOf(t, mustCall(t, f.taskIn(t, "old"), "POST", "/w", `{}`), 503, "unavailable")
	// GET / says of the bind what it says of one below another service of the
	// system.
	if got := string(mustCall(t, f.taskIn(t, "old"), "GET", "/", "").body); !strings.Contains(got, `{"service":"/w","error":{"code":"unavailable","message":"the host has no service of this name now"}}`) {
		t.Errorf("GET / of old gives %s", got)
	}
	wantCodeOf(t, mustCall(t, f.taskIn(t, "old/below"), "POST", "/u", `{}`), 503, "unavailable")
}
