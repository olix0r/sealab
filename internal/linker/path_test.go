package linker

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"tangled.org/olix0r.net/sealab/internal/runner"
)

// The tests of an inward name that takes a path. They use the realms of
// chainFixture: svc/bsky/mods, where the daemon serves inbox, and team.

const (
	holdsSystem = `"bind":["sealab.realm","sealab.task"]`
	rootPath    = "svc/bsky/mods/inbox"
)

// taskIn returns a caller that is a new task of the realm.
func (f *chainFixture) taskIn(t *testing.T, realm string) caller {
	t.Helper()
	return socketCaller(socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"`+realm+`","image":"img"}`)))
}

// hold gives the realm sealab.realm and sealab.task.
func (f *chainFixture) hold(t *testing.T, realm string) {
	t.Helper()
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"`+realm+`",`+holdsSystem+`}`)
}

func (f *chainFixture) wantCall(t *testing.T, c caller, name string, status int) {
	t.Helper()
	if a := mustCall(t, c, "POST", "/"+name+"/Call", `{}`); a.status != status {
		t.Errorf("a call of %s answers %d %s, want %d", name, a.status, a.body, status)
	}
}

// posts returns the calls of s, without the reads of its description.
func posts(s *serverStandIn) []serverSeen {
	return slices.DeleteFunc(s.calls(), func(c serverSeen) bool { return c.method != http.MethodPost })
}

// The root, a maker's Bind that names a realm and a task's own Bind each take a
// path, read in the realm that takes the name. The call reaches the daemon
// three realms down, the holder and its maker see the whole path, and a realm
// that holds the name from above sees none.
func TestACallGoesThroughAPathOfThreeRealms(t *testing.T) {
	f := newChainFixture(t)
	s := f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			io.WriteString(w, describes)
			return
		}
		io.WriteString(w, `{}`)
	}))
	f.hold(t, "svc")
	f.hold(t, "team")
	callOK(t, f.root, realmSvc+"/Bind", `{"bind":{"m":"`+rootPath+`"}}`)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"team","bind":["m"]}`)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc","bind":{"maker":"bsky/mods/inbox"}}`)
	svc := f.taskIn(t, "svc")
	if a := bindOwn(t, svc, `{"bind":{"own":"bsky/mods/inbox"}}`); a.status != http.StatusOK {
		t.Fatalf("the Bind of the task answers %d %s", a.status, a.body)
	}
	f.wantCall(t, f.taskIn(t, "team"), "m", http.StatusOK)
	f.wantCall(t, svc, "maker", http.StatusOK)
	f.wantCall(t, svc, "own", http.StatusOK)
	for _, c := range s.calls() {
		if c.method == http.MethodPost && c.path != "/inbox/Call" {
			t.Errorf("the server got %s, want /inbox/Call", c.path)
		}
	}
	for realm, want := range map[string]map[string]string{
		"":     {"m": rootPath},
		"svc":  {"maker": "bsky/mods/inbox", "own": "bsky/mods/inbox"},
		"team": {"m": "/" + rootPath},
	} {
		got := f.sourcesOf(t, realm)
		for name, source := range want {
			if got[name] != source {
				t.Errorf("Show of %q gives %s the source %q, want %q", realm, name, got[name], source)
			}
		}
	}
	for _, c := range []struct {
		who          caller
		name, source string
	}{{svc, "own", "bsky/mods/inbox"}, {f.taskIn(t, "team"), "m", ""}} {
		e := nameEntryOf(t, callOK(t, c.who, realmSvc+"/Show", `{}`), c.name)
		if got, _ := e["source"].(string); got != c.source {
			t.Errorf("a task's own Show gives %s the source %q, want %q", c.name, got, c.source)
		}
	}
	if got := protocolOf(t, f.serveFixture, "svc", "own"); got != "x.example/inbox/v1" {
		t.Errorf("Show gives a name of a path the protocol %q", got)
	}
}

// The record holds the path as the call gave it, and a restore keeps it. A
// name of one realm stays in the record as it was given.
func TestTheRecordHoldsAPathAndARestoreKeepsIt(t *testing.T) {
	f := newChainFixture(t)
	s := f.bind(t, f.daemon, "inbox", answersOK)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc/bsky","bind":{"one":"mods/inbox"}}`)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc","bind":{"two":"bsky/mods/inbox"}}`)
	callOK(t, f.root, realmSvc+"/Bind", `{"bind":{"m":"`+rootPath+`"}}`)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"team","bind":["m"]}`)
	f.restart(t, nil)
	f.root = rootCaller(f.l)
	for realm, want := range map[string][2]string{"svc/bsky": {"one", "mods/inbox"}, "svc": {"two", "bsky/mods/inbox"}} {
		out := callOK(t, f.root, realmSvc+"/Show", `{"realm":"`+realm+`"}`)
		id, _ := out["id"].(string)
		own, _ := readRecordMap(t, f.l, id)["own"].(map[string]any)
		if len(own) != 1 || own[want[0]] != want[1] {
			t.Errorf("the record of %s holds %v, want %s=%s", realm, own, want[0], want[1])
		}
	}
	f.wantCall(t, f.taskIn(t, "team"), "m", http.StatusOK)
	if got := posts(s); len(got) != 1 {
		t.Errorf("the server got %v", got)
	}
}

// A restore checks the form of a path alone: a path to realms that are not
// there restores, and a call of its name answers unavailable. A path of more
// parts than a path has holds the realm.
func TestARestoreChecksTheFormOfAPathAlone(t *testing.T) {
	long := strings.Repeat("x/", runner.MaxDepth-1)
	for target, restores := range map[string]bool{
		"gone/further/inbox": true,
		long + "inbox":       true,
		// The parts below a served name count against the bound of a path.
		"x/" + long + "s":                        true,
		strings.Repeat("x/", maxPathParts) + "s": false,
		"gone//inbox":                            false,
		"gone/../inbox":                          false,
	} {
		f := newChainFixture(t)
		id := newNamed(t, f.root, `{"name":"solo",`+holdsSystem+`}`)
		f.restart(t, map[string]map[string]any{id: {"own": map[string]string{"m": target}}})
		held := strings.Contains(f.log.String(), "a realm cannot be restored")
		if held == restores {
			t.Errorf("a record with the target %q is held: %v", target, held)
			continue
		}
		if restores {
			wantCodeOf(t, mustCall(t, f.taskIn(t, "solo"), "POST", "/m/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
		}
	}
}

// A path reads no bind: one that ends at a name that the last realm holds
// inward is refused, with the path to the daemon, which is taken.
func TestAPathThatEndsAtAnInwardNameIsRefused(t *testing.T) {
	f := newChainFixture(t)
	s := f.bind(t, f.daemon, "inbox", answersOK)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc/bsky","bind":{"held":"mods/inbox"}}`)
	refusedAtBind(t, mustCall(t, f.root, "POST", realmSvc+"/Bind", `{"bind":{"m":"svc/bsky/held"}}`), "the bind through held",
		"./svc/bsky/held meets the bind of /held of the realm svc/bsky, and a local path reads no bind: give ./svc/bsky/mods/inbox")
	callOK(t, f.root, realmSvc+"/Bind", `{"bind":{"m":"svc/bsky/mods/inbox"}}`)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"team","bind":["m"]}`)
	f.wantCall(t, f.taskIn(t, "team"), "m", http.StatusOK)
	if got := posts(s); len(got) != 1 || got[0].path != "/inbox/Call" {
		t.Errorf("the server got %v, want one call of /inbox/Call", got)
	}
}

// A path stays by its names when a realm on it is removed: the call answers
// unavailable, and reaches the daemon when the realms are made again.
func TestAPathHoldsByNamesWhenARealmOnItIsMadeAgain(t *testing.T) {
	f := newChainFixture(t)
	f.bind(t, f.daemon, "inbox", answersOK)
	callOK(t, f.root, realmSvc+"/Bind", `{"bind":{"m":"`+rootPath+`"}}`)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"team","bind":["m"]}`)
	team := f.taskIn(t, "team")
	callOK(t, f.root, realmSvc+"/Remove", `{"realm":"svc/bsky"}`)
	f.wantCall(t, team, "m", http.StatusServiceUnavailable)
	for _, n := range []string{"svc/bsky", "svc/bsky/mods"} {
		newNamed(t, f.root, `{"name":"`+n+`"}`)
	}
	d := callOK(t, f.root, taskSvc+"/NewDaemon", `{"name":"mods","realm":"svc/bsky/mods","image":"img","args":["run"],"serve":["inbox"]}`)["id"].(string)
	f.bind(t, d, "inbox", answersOK)
	f.wantCall(t, team, "m", http.StatusOK)
}

// A Bind checks each realm of a path and the name that the last one offers, and
// the message names what is missing. A path has no empty part, no "..", and no
// more parts than a path has.
func TestABindSaysWhichPartOfAPathIsMissing(t *testing.T) {
	f := newChainFixture(t)
	f.hold(t, "svc")
	svc := f.taskIn(t, "svc")
	for source, want := range map[string]string{
		"gone/mods/inbox":   "the realm has no realm gone below it",
		"bsky/gone/inbox":   "the realm bsky has no realm gone below it",
		"bsky/mods/missing": "the realm bsky/mods holds no served name missing",
		"bsky/missing":      "the realm bsky holds no served name missing",
	} {
		a := bindOwn(t, svc, `{"bind":{"x":"`+source+`"}}`)
		wantCodeOf(t, a, http.StatusNotFound, "not_found")
		if m := messageOf(a); !strings.Contains(m, want) {
			t.Errorf("%s: the message is %q, want %q", source, m, want)
		}
	}
	a := mustCall(t, f.root, "POST", realmSvc+"/Bind", `{"bind":{"x":"svc/gone/inbox"}}`)
	wantCodeOf(t, a, http.StatusNotFound, "not_found")
	if m, want := messageOf(a), "the realm svc has no realm gone below it"; !strings.Contains(m, want) {
		t.Errorf("the message is %q, want %q", m, want)
	}
	long := strings.Repeat("x/", runner.MaxDepth-1)
	wantCodeOf(t, bindOwn(t, svc, `{"bind":{"x":"`+long+`inbox"}}`), http.StatusNotFound, "not_found")
	for _, source := range []string{strings.Repeat("x/", maxPathParts) + "inbox", "bsky//inbox", "/bsky/mods/inbox", "bsky/../inbox", "bsky/mods/"} {
		a := bindOwn(t, svc, `{"bind":{"x":"`+source+`"}}`)
		wantCodeOf(t, a, http.StatusBadRequest, "invalid_argument")
		if m, want := messageOf(a), "NAME=REALM/.../NAME2, a path of at most 32 parts"; !strings.Contains(m, want) {
			t.Errorf("%s: the message is %q, want %q", source, m, want)
		}
	}
	if own := f.sourcesOf(t, "svc"); own["x"] != "" {
		t.Errorf("svc holds %v", own)
	}
}

// A maker's exact Bind that does not give a path keeps it while each realm of
// it is there and the last one offers the name, and drops it else. An exact
// Bind that gives the path as the realm holds it keeps it, whatever it leads to.
func TestAnExactBindKeepsAPathAsItKeepsAnInwardName(t *testing.T) {
	const rest = `"images":{"img":"img"},"bind":{"sealab.realm":"sealab.realm","sealab.task":"sealab.task"`
	for _, c := range []struct {
		name  string
		gone  string // what goes before the Bind: a realm, the daemon or nothing
		give  bool
		keeps bool
	}{
		{"not given, there", "", false, true},
		{"not given, a realm gone", "svc/bsky", false, false},
		{"not given, the last realm gone", "svc/bsky/mods", false, false},
		{"not given, the name gone", "daemon", false, false},
		{"given, a realm gone", "svc/bsky", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newChainFixture(t)
			f.hold(t, "svc")
			callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc","bind":{"m":"bsky/mods/inbox"}}`)
			callOK(t, f.root, taskSvc+"/StopDaemon", `{"realm":"svc/bsky/mods","daemon":"mods"}`)
			waitFor(t, func() bool { return !f.taskLives() })
			switch c.gone {
			case "":
			case "daemon":
				callOK(t, f.root, taskSvc+"/RemoveDaemon", `{"realm":"svc/bsky/mods","daemon":"mods"}`)
			default:
				callOK(t, f.root, realmSvc+"/Remove", `{"realm":"`+c.gone+`"}`)
			}
			give := ""
			if c.give {
				give = `,"m":"bsky/mods/inbox"`
			}
			callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc","exact":true,`+rest+give+`}}`)
			if got := f.sourcesOf(t, "svc")["m"]; (got == "bsky/mods/inbox") != c.keeps {
				t.Errorf("m has the source %q, and the name is to stay: %v", got, c.keeps)
			}
		})
	}
}

// A task's own exact Bind that gives a path as its realm holds it keeps it with
// no check of what it leads to.
func TestATasksExactBindKeepsAPathThatItGives(t *testing.T) {
	f := newChainFixture(t)
	f.hold(t, "svc")
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc","bind":{"m":"bsky/mods/inbox"}}`)
	callOK(t, f.root, realmSvc+"/Remove", `{"realm":"svc/bsky"}`)
	callOK(t, f.taskIn(t, "svc"), realmSvc+"/Bind", `{"exact":true,"bind":{"m":"bsky/mods/inbox"}}`)
	if got := f.sourcesOf(t, "svc")["m"]; got != "bsky/mods/inbox" {
		t.Errorf("m has the source %q", got)
	}
}

// A realm may have the name sealab, which no service name may.
func TestARealmOnAPathMayBeNamedSealab(t *testing.T) {
	f := newChainFixture(t)
	for _, n := range []string{"svc/sealab", "svc/sealab/deep"} {
		newNamed(t, f.root, `{"name":"`+n+`"}`)
	}
	d := callOK(t, f.root, taskSvc+"/NewDaemon", `{"name":"d","realm":"svc/sealab/deep","image":"img","args":["run"],"serve":["x"]}`)["id"].(string)
	f.bind(t, d, "x", answersOK)
	callOK(t, f.root, realmSvc+"/Bind", `{"bind":{"m":"svc/sealab/deep/x"}}`)
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"team","bind":["m"]}`)
	f.wantCall(t, f.taskIn(t, "team"), "m", http.StatusOK)
}

// A maker lends a name that its holder has by a path as any name. The open calls
// count by the realm directly below the holder, not by a realm of the path, and
// the server receives the caller's path as for any call. A Bind of a realm
// takes a source with a "/" for a path from that realm, and a New takes it for
// a path from the maker.
func TestALentNameOfAPathCountsByTheRealmBelowItsHolder(t *testing.T) {
	f := newChainFixture(t)
	f.hold(t, "svc")
	callOK(t, f.root, realmSvc+"/Bind", `{"realm":"svc","bind":{"m":"bsky/mods/inbox"}}`)
	ids := map[string]string{}
	for _, n := range []string{"svc/c", "svc/c/d", "svc/c/e", "svc/f"} {
		ids[n] = newNamed(t, f.root, `{"name":"`+n+`","bind":["m"]}`)
	}
	wantCodeOf(t, mustCall(t, f.root, "POST", realmSvc+"/Bind", `{"realm":"svc/c","bind":{"n":"bsky/mods/inbox"}}`), http.StatusNotFound, "not_found")
	callOK(t, f.root, realmSvc+"/New", `{"name":"svc/g","bind":{"n":"bsky/mods/inbox"},"images":{"img":"img"}}`)
	release := make(chan struct{})
	s := f.bind(t, f.daemon, "inbox", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		io.WriteString(w, `{}`)
	}))
	inD, inE, inF := f.taskIn(t, "svc/c/d"), f.taskIn(t, "svc/c/e"), f.taskIn(t, "svc/f")
	var wg sync.WaitGroup
	for i := range maxServeCallsFrom {
		who := inD
		if i%2 == 1 {
			who = inE
		}
		wg.Go(func() { mustCall(t, who, "POST", "/m/Call", `{}`) })
	}
	waitFor(t, func() bool { return len(s.calls()) >= maxServeCallsFrom })
	wantCodeOf(t, mustCall(t, inE, "POST", "/m/Call", `{}`), http.StatusServiceUnavailable, "unavailable")
	wg.Go(func() { mustCall(t, inF, "POST", "/m/Call", `{}`) })
	waitFor(t, func() bool { return len(s.calls()) > maxServeCallsFrom })
	close(release)
	wg.Wait()
	// The lowest realm that holds the daemon and the caller is svc.
	last := s.calls()[len(s.calls())-1]
	if want := "/" + ids["svc/f"] + "/"; !strings.HasPrefix(last.scope, want) {
		t.Errorf("the server received the caller %q, want it below %s", last.scope, want)
	}
}

// The descriptions of Bind and of source state an inward name as a path, with
// the bound on its realms.
func TestTheDescriptionsStateAnInwardNameAsAPath(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	body := string(mustCall(t, rootCaller(l), "GET", "/"+RealmService, "").body)
	for _, s := range []string{
		"NAME=REALM/.../NAME2",
		fmt.Sprintf("at most %d realms", runner.MaxDepth-1),
		"REALM/.../NAME for an inward name",
	} {
		if !strings.Contains(body, s) {
			t.Errorf("the description of %s does not say %q", realmSvc, s)
		}
	}
	for _, s := range []string{"REALM/NAME2", "REALM/NAME "} {
		if strings.Contains(body, s) {
			t.Errorf("the description of %s says %q", realmSvc, s)
		}
	}
}
