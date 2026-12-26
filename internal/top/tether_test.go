package top

import (
	"strings"
	"testing"

	"github.com/gdamore/tcell/v2"

	"tangled.org/olix0r.net/sealab/internal/rex"
)

// tetherHost is a host with a realm that holds tethers, one that holds a
// network, one that holds both and one that holds neither, and the tasks and
// the daemons that each kind of start gives.
func tetherHost() *host {
	h := colorHost()
	h.realms = `{"realms":[
	 {"id":"rrrr0001","name":"models","tethered":true},
	 {"id":"rrrr0002","name":"wired","networks":[{"network":"inet","source":"pasta"}]},
	 {"id":"rrrr0003","name":"both","tethered":true,"networks":[{"network":"inet","source":"pasta"}]},
	 {"id":"rrrr0004","name":"calm"},
	 {"id":"rrrr0005","name":"lab","tethered":true}]}`
	h.tasks = `{"tasks":[
	 {"id":"tttt0001","realm":"models","label":"tied","state":"running","tethered":true},
	 {"id":"tttt0002","realm":"models","label":"named","state":"running","network":"tether"},
	 {"id":"tttt0003","realm":"calm","label":"bare","state":"running"},
	 {"id":"tttt0004","realm":"both","label":"netted","state":"running","network":"inet"},
	 {"id":"tttt0005","realm":"lab","label":"lead","state":"running","tethered":true},
	 {"id":"tttt0006","realm":"wired","label":"kept","state":"running","below":"dddd0003","tethered":true},
	 {"id":"tttt0007","realm":"wired","label":"other","state":"running"},
	 {"id":"tttt0008","realm":"calm","label":"more","state":"running"},
	 {"id":"tttt0009","realm":"both","label":"also","state":"running"}],
	 "daemons":[
	 {"id":"dddd0001","name":"waits","realm":"models","state":"waiting","tethered":true},
	 {"id":"dddd0002","name":"nets","realm":"models","state":"waiting","network":"inet"},
	 {"id":"dddd0003","name":"runs","realm":"wired","state":"running","task":"tttt0006"}]}`
	return h
}

// The column NET holds "tether" for a task and a daemon with tethers, "-" for
// one with neither a network nor a tether, and on the line of a realm a glyph
// for what it holds. A daemon whose task runs has the word of that task.
func TestTheTreeNamesTheTethersOfALine(t *testing.T) {
	sim, _ := topScreen(t, serveHost(t, tetherHost()), 140)
	for name, want := range map[string][]string{
		"rrrr0001 models/":  {"-", "⇢"},
		"rrrr0002 wired/":   {"-", "⇄"},
		"rrrr0003 both/":    {"-", "⇄⇢"},
		"tttt0001   tied":   {"run", "-", "tether"},
		"tttt0002   named":  {"run", "-", "tether"},
		"tttt0003   bare":   {"run", "-", "-"},
		"tttt0004   netted": {"run", "-", "inet"},
		"rrrr0005 lab#lead": {"run", "-", "tether"},
		"dddd0001   &waits": {"never", "-", "tether"},
		"dddd0002   &nets":  {"never", "-", "inet"},
		"dddd0003   &runs":  {"run", "-", "tether"},
	} {
		wantCells(t, sim, name, want...)
	}
}

// The key i names the tethers of a realm, a task and a daemon beside the
// networks and the devices. A network with the word "tether" is a network.
func TestTheDetailNamesTheTethers(t *testing.T) {
	for line, want := range map[string]string{
		"rrrr0001 models/":  "tethers",
		"rrrr0003 both/":    "networks inet; tethers",
		"tttt0001   tied":   "running, tethers",
		"tttt0002   named":  "running, network tether",
		"dddd0001   &waits": "waiting, no next start, tethers",
		"dddd0003   &runs":  "running, tethers, task tttt0006",
		"rrrr0005 lab#lead": "running, tethers",
	} {
		sim, _ := topScreen(t, serveHost(t, tetherHost()), 140)
		wait(t, sim, line)
		clickOn(t, sim, line)
		rune_(sim, 'i')
		wait(t, sim, want)
	}
}

// tetherRealm is the answer of Show for a realm with two tethers, a network and
// no other thing.
func tetherRealm(id string) (int, string) {
	return 200, `{"id":"` + id + `","name":"team","networks":[{"network":"inet","source":"pasta"}],
	"tethers":[{"name":"/providers/anthropic","text":"out tls to api.anthropic.com:443"},{"name":"/providers/openai","text":"out tls to api.openai.com:443"}]}`
}

// The part holds of the view of a realm has a section tethers after networks,
// with a line for each tether, and Enter on a line opens nothing.
func TestTheViewOfARealmListsItsTethers(t *testing.T) {
	sim := holdScreen(t, tetherRealm, 80, 30)
	wait(t, sim, "tethers    2  /providers/anthropic, /providers/openai")
	nextRow(t, sim, "networks   1", "tethers    2")
	nextRow(t, sim, "tethers    2", "devices    0")
	key(sim, tcell.KeyTab, 0)
	presses(sim, tcell.KeyDown, 5)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "  /providers/anthropic  out tls to api.anthropic.com:443")
	wait(t, sim, "  /providers/openai     out tls to api.openai.com:443")
	key(sim, tcell.KeyDown, 0)
	key(sim, tcell.KeyEnter, 0)
	wait(t, sim, "  /providers/openai     out tls to api.openai.com:443")
	screenLacks(t, sim, " service ")
}

func TestTheViewOfTheRootListsItsTethers(t *testing.T) {
	h := teamHost()
	h.realmShow = tetherRealm
	sim, _ := sizedView(t, serveHost(t, h), rex.View{Kind: rex.Host}, 80, 30)
	wait(t, sim, "tethers    2  /providers/anthropic, /providers/openai")
}

// nextRow says that the row below the one that holds x holds y.
func nextRow(t *testing.T, sim tcell.SimulationScreen, x, y string) {
	t.Helper()
	waitFor(t, y+" below "+x, func() bool {
		rows := text(sim)
		for i, l := range rows[:len(rows)-1] {
			if strings.Contains(l, x) {
				return strings.Contains(rows[i+1], y)
			}
		}
		return false
	})
}

// rulesRealm is the answer of Show for a realm with a tether of three rules and
// one of one.
func rulesRealm(id string) (int, string) {
	return 200, `{"id":"` + id + `","name":"team","networks":[{"network":"inet","source":"pasta"}],
	"tethers":[{"name":"/net/cloudflared","text":"out udp to a.example.com:7844; out udp to b.example.com:7844; out tls to 192.0.2.1:853"},
	{"name":"/web","text":"out tls to example.com:443"}]}`
}

// The section tethers of a view has a line for each rule, with the path on the
// first alone. Its count and its folded line are of the paths.
func TestTheViewOfARealmHasALineForEachRuleOfATether(t *testing.T) {
	sim := holdScreen(t, rulesRealm, 100, 30)
	wait(t, sim, "tethers    2  /net/cloudflared, /web")
	key(sim, tcell.KeyTab, 0)
	presses(sim, tcell.KeyDown, 5)
	key(sim, tcell.KeyRight, 0)
	wait(t, sim, "tethers    2")
	nextRow(t, sim, "  /net/cloudflared  out udp to a.example.com:7844", "                    out udp to b.example.com:7844")
	nextRow(t, sim, "out udp to b.example.com:7844", "                    out tls to 192.0.2.1:853")
	nextRow(t, sim, "out tls to 192.0.2.1:853", "  /web              out tls to example.com:443")
}
