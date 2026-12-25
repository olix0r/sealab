package top

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
)

const appleSet = `{"entries":[{"service":"/peers/apple/pear","protocol":"example.com/pear/v1"},{"service":"/peers/apple/inner","set":true},{"service":"/peers/apple/bad","error":{"code":"unavailable","message":"[red]far\u001b side"}}]}`

// bridgeHost is a host whose realm peers/apple reaches a name and serves one
// local name, which answers with a set. The root and the realm press hold it.
func bridgeHost() *host {
	h := teamHost()
	h.listed = `,{"service":"/peers/apple"}`
	h.realms = `{"realms":[
	 {"id":"rrrr0001","name":"team"},
	 {"id":"rrrr0004","name":"peers"},
	 {"id":"rrrr0005","name":"peers/apple"},
	 {"id":"rrrr0006","name":"press"}]}`
	h.tasks = `{"tasks":[],"daemons":[{"id":"dddd0001","name":"bridge","realm":"peers/apple","state":"running","serve":["apple"],"local":true,"task":"tttt0009"}]}`
	h.realmShow = func(id string) (int, string) {
		name, services := map[string]string{"": "", "rrrr0001": "team", "rrrr0004": "peers", "rrrr0005": "peers/apple", "rrrr0006": "press"}[id], ""
		switch id {
		case "":
			services = `{"name":"/peers/apple","source":"./peers/apple/apple"}`
		case "rrrr0005":
			services = `{"name":"/us/cider","source":"/svc/cider/cider"}`
		case "rrrr0006":
			services = `{"name":"/far","source":"/peers/apple/apple"}`
		}
		return 200, `{"id":"` + id + `","name":"` + name + `","services":[` + services + `]}`
	}
	// The root and press lead to the bridge, and so do the paths of team that
	// a test gives it.
	h.explain = func(realm, path string) string {
		const apple = `"end":"server","realm":"peers/apple","name":"apple","daemon":"bridge"`
		switch realm + " " + path {
		case " /peers/apple", "press /far", "team /all/apple/apple":
			return `{"steps":[],` + apple + `}`
		case "team /p":
			return `{"steps":[],` + apple + `,"rest":"pear"}`
		case "team /all":
			return `{"steps":[],"end":"set"}`
		}
		return `{"steps":[],"end":"not_found"}`
	}
	h.describe = map[string]string{
		"peers/apple":       appleSet,
		"peers/apple/inner": `{"entries":[{"service":"/peers/apple/inner/deep","protocol":"example.com/deep/v1"}]}`,
	}
	return h
}

var appleRealm = rex.View{Kind: rex.Realm, ID: "rrrr0005"}

// gets counts the GETs of path that the host answered.
func gets(h *host) (count func(path string) int) {
	var mu sync.Mutex
	seen := map[string]int{}
	h.before = func(method, path string, _ []byte) {
		if method == "GET" {
			mu.Lock()
			defer mu.Unlock()
			seen[path]++
		}
	}
	return func(path string) int { mu.Lock(); defer mu.Unlock(); return seen[path] }
}

// openServes selects the section serves and opens it.
func openServes(t *testing.T, sim tcell.SimulationScreen) {
	t.Helper()
	wait(t, sim, "serves     1  ./apple")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyRight, 0)
}

// A realm shows what it reaches, under that word, and what it serves, after it:
// each name that a daemon serves, a local one too, with who serves it, that it
// is a set, and who holds it. The root serves nothing and has no such section.
func TestARealmShowsWhatItReachesAndWhatItServes(t *testing.T) {
	sim, _ := sizedView(t, serveHost(t, bridgeHost()), appleRealm, 120, 30)
	wait(t, sim, "reaches    1  /us/cider")
	openServes(t, sim)
	wait(t, sim, "./apple  daemon bridge  a set  held by /, press")
	if a, b := rowOf(t, sim, "reaches "), rowOf(t, sim, "serves "); b != a+1 {
		t.Errorf("serves is on row %d and reaches on row %d", b, a)
	}
	screenLacks(t, sim, "services")
	root, _ := sizedView(t, serveHost(t, bridgeHost()), rex.View{Kind: rex.Host}, 120, 30)
	wait(t, root, "reaches    1  /peers/apple")
	screenLacks(t, root, "serves ")
}

// A set opens: its members stand one step in, each with its protocol, "a set"
// or its error, in the bounds of a sender's text. The set of a member is read
// when a person opens it.
func TestASetOfARealmOpensAndReadsAMemberWhenItOpens(t *testing.T) {
	h := bridgeHost()
	count := gets(h)
	sim, _ := sizedView(t, serveHost(t, h), appleRealm, 120, 30)
	openServes(t, sim)
	wait(t, sim, "held by /, press")
	screenLacks(t, sim, "pear")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "    pear", "example.com/pear/v1")
	wait(t, sim, "    inner", "a set")
	wait(t, sim, "    bad", "unavailable: [red]far? side")
	if n := count("/peers/apple/inner"); n != 0 {
		t.Errorf("the member's set was read %d times before a person opened it", n)
	}
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "      deep", "example.com/deep/v1")
	key(sim, tcell.KeyLeft, 0)
	waitFor(t, "the member's set closed", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "deep") })
	wait(t, sim, "pear")
	// Enter opens a set and closes it.
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "      deep")
	key(sim, tcell.KeyEnter, 0)
	waitFor(t, "Enter to close the member's set", func() bool { return !strings.Contains(strings.Join(text(sim), "\n"), "deep") })
}

// A name that the socket has no path to shows "-" and why.
func TestALocalNameThatNoPathLeadsToSaysWhy(t *testing.T) {
	h := bridgeHost()
	shows := h.realmShow
	h.realmShow = func(id string) (int, string) {
		if id == "" || id == "rrrr0006" {
			return 200, `{"id":"` + id + `","name":"` + map[string]string{"rrrr0006": "press"}[id] + `","services":[]}`
		}
		return shows(id)
	}
	sim, _ := sizedView(t, serveHost(t, h), appleRealm, 160, 30)
	openServes(t, sim)
	wait(t, sim, "./apple  daemon bridge  -  held by -  the host reads a local name only through a path that leads to it")
}

// A name that a task serves is a line, which the Show of the task gives. A
// name that Show of the realm has a protocol of is not read from its server.
func TestANameThatATaskServesShows(t *testing.T) {
	h := bridgeHost()
	// A daemon that is stopped serves no name.
	h.tasks = `{"tasks":[{"id":"tttt0007","realm":"peers/apple","state":"running"}],"daemons":[{"id":"dddd0002","name":"gone","realm":"peers/apple","state":"stopped","serve":["old"],"local":true}]}`
	h.show = func(id string) (int, string) {
		return 200, `{"id":"` + id + `","realm":"peers/apple","state":"running","serve":["job"]}`
	}
	shows := h.realmShow
	h.realmShow = func(id string) (int, string) {
		if id == "rrrr0005" {
			return 200, `{"id":"` + id + `","name":"peers/apple","services":[{"name":"/job","protocol":"j/v1","source":"task tttt0007"}]}`
		}
		return shows(id)
	}
	h.explain = func(realm, path string) string {
		if realm+" "+path == "peers/apple /job" {
			return `{"steps":[],"end":"server","realm":"peers/apple","name":"job","task":"tttt0007"}`
		}
		return `{"steps":[],"end":"not_found"}`
	}
	count := gets(h)
	sim, _ := sizedView(t, serveHost(t, h), appleRealm, 120, 30)
	wait(t, sim, "serves     1  ./job")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "./job  task tttt0007  j/v1  held by peers/apple")
	if n := count("/job"); n != 0 {
		t.Errorf("GET /job ran %d times", n)
	}
}

// The view of a service names each realm with a path to its server, with the
// path, and "/" for the root. Enter on one opens the view of that realm. A set
// stands in the place of the endpoints.
func TestTheViewOfAServiceShowsWhoHoldsItAndItsSet(t *testing.T) {
	h := bridgeHost()
	sim := serviceScreen(t, h, rex.View{Kind: rex.Service, ID: "peers/apple"})
	wait(t, sim, "set    ")
	wait(t, sim, "held by", "/, press")
	screenLacks(t, sim, "endpoints")
	wait(t, sim, "  pear", "example.com/pear/v1")
	wait(t, sim, "  inner", "a set")
	key(sim, tcell.KeyTab, 0)
	// The section of the set is open: End selects the line of the holders.
	key(sim, tcell.KeyEnd, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  /      /peers/apple")
	wait(t, sim, "  press  /far")
	key(sim, tcell.KeyEnd, 0)
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "realm   press")
	key(sim, tcell.KeyEscape, 0)
	wait(t, sim, "  press  /far")
}

// A bind that goes on below a server holds a part of it, and shows the whole
// path; a set above the server shows the path below it.
func TestHeldByShowsThePartThatABindHolds(t *testing.T) {
	h := bridgeHost()
	shows := h.realmShow
	h.realmShow = func(id string) (int, string) {
		switch id {
		case "rrrr0001":
			return 200, `{"id":"` + id + `","name":"team","services":[{"name":"/p","source":"/peers/apple/apple/pear"},{"name":"/all","source":"/peers"}]}`
		}
		return shows(id)
	}
	sim := serviceScreen(t, h, rex.View{Kind: rex.Service, ID: "far", Realm: "rrrr0006"})
	wait(t, sim, "held by", "/, press, team")
	// No name of the host leads from far to its server: the path of the root
	// reads the set.
	wait(t, sim, "  pear", "example.com/pear/v1")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyEnd, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  team", "/p → /peers/apple/apple/pear")
	wait(t, sim, "  team", "/all/apple/apple")
}

// The view asks Explain of its own name, which no Show gives when the name is
// below a set. A name that Explain calls a set has no server, and the view says
// so.
func TestTheViewOfAServiceAsksOfItsOwnName(t *testing.T) {
	h := bridgeHost()
	h.listed = `,{"service":"/peers/apple"},{"service":"/below/apple"}`
	all := h.explain
	h.explain = func(realm, path string) string {
		if realm+" "+path == " /below/apple" {
			return all("", "/peers/apple")
		}
		return all(realm, path)
	}
	sim := serviceScreen(t, h, rex.View{Kind: rex.Service, ID: "below/apple"})
	wait(t, sim, "  /      /below/apple")

	h = bridgeHost()
	shows := h.realmShow
	h.realmShow = func(id string) (int, string) {
		if id == "rrrr0001" {
			return 200, `{"id":"` + id + `","name":"team","services":[{"name":"/all","source":"/peers"}]}`
		}
		return shows(id)
	}
	sim = serviceScreen(t, h, rex.View{Kind: rex.Service, ID: "all", Realm: "rrrr0001"})
	wait(t, sim, "held by", "Explain names no server of this name")
}

// At a task's socket the views say that the list is of the caller's realms
// alone.
func TestAtATasksSocketTheViewsSayWhoseRealmsTheyList(t *testing.T) {
	for _, v := range []rex.View{appleRealm, {Kind: rex.Service, ID: "far", Realm: "rrrr0006"}} {
		h := bridgeHost()
		h.self = "tttt0001"
		sim, _ := sizedView(t, serveHost(t, h), v, 140, 30)
		wait(t, sim, "of your realms alone")
	}
}

// At a task's socket the line "/" of the holders is the task's own realm, which
// has no view there: Enter on it opens nothing, with Rex and without it, and
// the line of status says why.
func TestAtATasksSocketEnterOnTheOwnRealmOpensNothing(t *testing.T) {
	const why = "/ is the task's own realm, which has no view"
	for _, withRexToo := range []bool{true, false} {
		t.Run(fmt.Sprintf("rex %v", withRexToo), func(t *testing.T) {
			h := bridgeHost()
			h.self = "tttt0001"
			v := rex.View{Kind: rex.Service, ID: "far", Realm: "rrrr0006"}
			var sim tcell.SimulationScreen
			calls := func() int { return 0 }
			if withRexToo {
				var s *rextest.Stub
				sim, s, _ = withRex(t, h, v)
				calls = func() int { return len(s.Calls()) }
			} else {
				sim = serviceScreen(t, h, v)
			}
			wait(t, sim, "held by", "/, press")
			key(sim, tcell.KeyTab, 0)
			key(sim, tcell.KeyEnd, 0)
			key(sim, tcell.KeyRight, 0)
			wait(t, sim, "  press  /far")
			key(sim, tcell.KeyEnd, 0)
			key(sim, tcell.KeyUp, 0)
			key(sim, tcell.KeyEnter, 0)
			wait(t, sim, why)
			// The view stays.
			wait(t, sim, "  press  /far")
			if n := calls(); n != 0 {
				t.Errorf("%d calls of rex", n)
			}
		})
	}
}

// A read of a realm that fails leaves the other holders, and the view says how
// many realms are missing.
func TestAReadThatFailsSaysHowManyRealmsAreMissing(t *testing.T) {
	h := bridgeHost()
	shows := h.realmShow
	h.realmShow = func(id string) (int, string) {
		if id == "rrrr0006" {
			return 503, `{"code":"unavailable","message":"busy"}`
		}
		return shows(id)
	}
	sim, _ := sizedView(t, serveHost(t, h), appleRealm, 120, 30)
	wait(t, sim, "held by 1 realm missing")
	openServes(t, sim)
	wait(t, sim, "held by /")
}

// The holders are read when a view opens and then once each holdersEvery, and
// not with each read of the realm, at most maxSideReads at once.
func TestTheHoldersAreReadSeldomAndFewAtOnce(t *testing.T) {
	for _, c := range []struct {
		every time.Duration
		again bool
	}{{time.Hour, false}, {50 * time.Millisecond, true}} {
		t.Run(fmt.Sprint(c.every), func(t *testing.T) {
			oldPoll, oldHold := pollEvery, holdersEvery
			pollEvery, holdersEvery = 10*time.Millisecond, c.every
			t.Cleanup(func() { pollEvery, holdersEvery = oldPoll, oldHold })
			h := bridgeHost()
			var realms []string
			for i := range 12 {
				realms = append(realms, fmt.Sprintf(`{"id":"ssss%04d","name":"s%d"}`, i, i))
			}
			h.realms = `{"realms":[{"id":"rrrr0005","name":"peers/apple"},` + strings.Join(realms, ",") + `]}`
			var mu sync.Mutex
			shown := map[string]int{}
			now, most := 0, 0
			h.before = func(_, path string, body []byte) {
				var in struct{ Realm string }
				json.Unmarshal(body, &in)
				if path != "/sealab.realm/Show" || !strings.HasPrefix(in.Realm, "ssss") {
					return
				}
				mu.Lock()
				shown[in.Realm]++
				now++
				most = max(most, now)
				mu.Unlock()
				time.Sleep(10 * time.Millisecond)
				mu.Lock()
				now--
				mu.Unlock()
			}
			of := func() (int, int) { mu.Lock(); defer mu.Unlock(); return shown["ssss0000"], most }
			sim, _ := sizedView(t, serveHost(t, h), appleRealm, 120, 30)
			waitFor(t, "the first read", func() bool { n, _ := of(); return n > 0 })
			wait(t, sim, "serves ")
			// The realm is read again and again: the holders are not.
			time.Sleep(500 * time.Millisecond)
			n, m := of()
			if c.again != (n > 1) {
				t.Errorf("a realm was read %d times", n)
			}
			if m > maxSideReads || m < 2 {
				t.Errorf("%d reads ran at once", m)
			}
		})
	}
}

// At 80 columns the views show the count of the missing realms, at a task's
// socket too.
func TestTheCountOfMissingRealmsFitsANarrowPane(t *testing.T) {
	for _, v := range []rex.View{appleRealm, {Kind: rex.Service, ID: "far", Realm: "rrrr0006"}} {
		h := bridgeHost()
		h.self = "tttt0001"
		shows := h.realmShow
		h.realmShow = func(id string) (int, string) {
			if id == "rrrr0001" {
				return 503, `{"code":"unavailable","message":"busy"}`
			}
			return shows(id)
		}
		sim, _ := sizedView(t, serveHost(t, h), v, 80, 30)
		wait(t, sim, "held by", "1 realm missing; of your realms alone")
	}
}

// The error of a member widens no column: the line of the name keeps who holds
// its server.
func TestALongErrorOfAMemberWidensNoColumn(t *testing.T) {
	h := bridgeHost()
	why := "the server of the name did not answer within 10s: " + strings.Repeat("far ", 30)
	h.describe["peers/apple"] = `{"entries":[{"service":"/peers/apple/bad","error":{"code":"unavailable","message":"` + why + `"}}]}`
	sim, _ := sizedView(t, serveHost(t, h), appleRealm, 80, 30)
	openServes(t, sim)
	wait(t, sim, "held by /, press")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "    bad", "unavailable: the server")
	wait(t, sim, "./apple  daemon bridge  a set  held by /, press")
}

// A set of more members than a view shows has its true count, and a last line
// that says how many are left out.
func TestASetSaysHowManyMembersItLeavesOut(t *testing.T) {
	h := bridgeHost()
	var entries []string
	for i := range 300 {
		entries = append(entries, fmt.Sprintf(`{"service":"/peers/apple/m%03d","protocol":"m/v1"}`, i))
	}
	h.describe["peers/apple"] = `{"entries":[` + strings.Join(entries, ",") + `]}`
	sim := serviceScreen(t, h, rex.View{Kind: rex.Service, ID: "peers/apple"})
	wait(t, sim, "set", "300")
	wait(t, sim, "held by", "/, press")
	key(sim, tcell.KeyTab, 0)
	key(sim, tcell.KeyEnd, 0)
	key(sim, tcell.KeyUp, 0)
	wait(t, sim, "44 members left out")
	wait(t, sim, "  m255")
	screenLacks(t, sim, "m256")
}

// gone makes the realm press or peers/apple of the host removed, when the
// function that it returns is called, and counts the reads of the list of
// realms.
func gone(h *host, id string) (remove func(), lists func() int) {
	var mu sync.Mutex
	removed, n := false, 0
	was := func() bool { mu.Lock(); defer mu.Unlock(); return removed }
	shows, all := h.realmShow, h.realms
	h.realmShow = func(of string) (int, string) {
		if of == id && was() {
			return 404, `{"code":"not_found","message":"no such realm"}`
		}
		return shows(of)
	}
	h.before = func(_, path string, _ []byte) {
		if path != "/sealab.realm/List" {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		n++
		if removed {
			// The handler holds the lock of the host here.
			h.realms = regexp.MustCompile(`,?\s*\{"id":"`+id+`"[^}]*\}`).ReplaceAllString(all, "")
		}
	}
	return func() { mu.Lock(); defer mu.Unlock(); removed = true }, func() int { mu.Lock(); defer mu.Unlock(); return n }
}

// After the realm of a view is removed, the view keeps who holds the server and
// what the realm served, and reads the lists no more.
func TestARemovedRealmKeepsItsSidesAndIsReadNoMore(t *testing.T) {
	for _, c := range []struct {
		v    rex.View
		id   string
		kept []string
	}{
		{rex.View{Kind: rex.Service, ID: "far", Realm: "rrrr0006"}, "rrrr0006", []string{"  press  /far"}},
		{appleRealm, "rrrr0005", []string{"serves     1  ./apple"}},
	} {
		// The reads of the holders see the removal first, and then the view does.
		for _, every := range []struct{ poll, hold time.Duration }{{time.Hour, 20 * time.Millisecond}, {20 * time.Millisecond, 200 * time.Millisecond}} {
			t.Run(fmt.Sprint(c.id, " ", every.hold), func(t *testing.T) {
				oldPoll, oldHold := pollEvery, holdersEvery
				pollEvery, holdersEvery = every.poll, every.hold
				t.Cleanup(func() { pollEvery, holdersEvery = oldPoll, oldHold })
				h := bridgeHost()
				shows := h.realmShow
				h.realmShow = func(id string) (int, string) {
					if id == "" {
						return 200, `{"id":"","name":"","services":[{"name":"/peers/apple","source":"./peers/apple/apple"},{"name":"/far","source":"./team/other"}]}`
					}
					return shows(id)
				}
				remove, lists := gone(h, c.id)
				sim, _ := sizedView(t, serveHost(t, h), c.v, 120, 30)
				if c.v.Kind == rex.Service {
					wait(t, sim, "held by", "/, press")
					key(sim, tcell.KeyTab, 0)
					key(sim, tcell.KeyEnd, 0)
					key(sim, tcell.KeyRight, 0)
				}
				wait(t, sim, c.kept...)
				remove()
				time.Sleep(600 * time.Millisecond)
				n := lists()
				time.Sleep(600 * time.Millisecond)
				if m := lists(); m != n {
					t.Errorf("the lists were read %d times more", m-n)
				}
				wait(t, sim, c.kept...)
				screenLacks(t, sim, "  /      /far")
			})
		}
	}
}
