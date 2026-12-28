package linker

import (
	"cmp"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"tangled.org/olix0r.net/sealab/service"
)

// A restart that holds a realm keeps what the realm holds through the realm
// above: a call that takes it away is refused, as for a realm that is served.
func TestARemovalKeepsWhatARealmThatARestoreHoldsHolds(t *testing.T) {
	words := `"images":{"img":"img"}`
	// keep is an exact Bind of the realm a that keeps its volume and its image.
	keep := `{"realm":"a","exact":true,"bind":` + spawning + `,"volumes":["host.src:src"],` + words + `}`
	netRoot, net := `"networks":{"net":"`+inet+`"}`, `,"networks":{"net":"net"}`
	cardRoot, card := `"devices":{"card":"`+gpu+`"}`, `,"devices":{"card":"card"}`
	llmRoot := `"tethers":{"/providers/anthropic":"` + anthropicOut + `"}`
	llm, lent := `,"tethers":{"/llm":"/providers/anthropic"}`, `,"tethers":{"/llm":"/llm"}`
	more := `["` + RealmService + `","` + TaskService + `","` + serviceA + `"]`
	bare := `{"realm":"a","exact":true,"bind":` + spawning + `,"volumes":["host.src:src"],` + words + `}`
	facts := "," + factsAttrs
	for name, c := range map[string]struct {
		realm, call, body, want string
		// held is the maker of the held realm: "a", or "" for the host.
		held string
		// root is what the root is given. The held realm takes takes, and
		// the realm a, when it is the maker, takes lends.
		root, lends, takes string
		// binds are the binds of the maker, spawning when empty.
		binds string
		// record is set in the record of the held realm.
		record map[string]any
	}{
		"a volume of the host":      {call: volumeSvc + "/Remove", body: `{"name":"host.src"}`, want: "%s (held)"},
		"a volume of a realm":       {held: "a", call: volumeSvc + "/Remove", body: `{"realm":"a","name":"notes"}`, want: "a/%s (held)"},
		"an image of a realm":       {held: "a", call: realmSvc + "/Bind", body: `{"realm":"a","unbind":{"images":["img"]}}`, want: "a/%s --image img"},
		"an image of the root":      {call: realmSvc + "/Bind", body: `{"unbind":{"images":["img"]}}`, want: "%s --image img"},
		"an exact Bind of images":   {held: "a", call: realmSvc + "/Bind", body: `{"realm":"a","exact":true,"bind":` + spawning + `,"volumes":["host.src:src"]}`, want: "a/%s --image img"},
		"an exact Bind of volumes":  {held: "a", call: realmSvc + "/Bind", body: `{"realm":"a","exact":true,"bind":` + spawning + `,` + words + `}`, want: "a/%s --mount src"},
		"an exact Bind of the root": {call: realmSvc + "/Bind", body: `{"exact":true,"images":{"img2":"localhost/img2"}}`, want: "%s --image img"},

		"a network of a realm":             {held: "a", root: netRoot, lends: net, takes: net, call: realmSvc + "/Bind", body: `{"realm":"a","unbind":{"networks":["net"]}}`, want: "a/%s --network net"},
		"a device of a realm":              {held: "a", root: cardRoot, lends: card, takes: card, call: realmSvc + "/Bind", body: `{"realm":"a","unbind":{"devices":["card"]}}`, want: "a/%s --device card"},
		"a tether of a realm":              {held: "a", root: llmRoot, lends: llm, takes: lent, call: realmSvc + "/Bind", body: `{"realm":"a","unbind":{"tethers":["/llm"]}}`, want: "a/%s --tether /llm"},
		"an exact Bind of networks":        {held: "a", root: netRoot, lends: net, takes: net, call: realmSvc + "/Bind", body: keep, want: "a/%s --network net"},
		"an exact Bind of devices":         {held: "a", root: cardRoot, lends: card, takes: card, call: realmSvc + "/Bind", body: keep, want: "a/%s --device card"},
		"an exact Bind of tethers":         {held: "a", root: llmRoot, lends: llm, takes: lent, call: realmSvc + "/Bind", body: keep, want: "a/%s --tether /llm"},
		"an exact Bind of a root's tether": {root: llmRoot, takes: llm, call: realmSvc + "/Bind", body: `{"exact":true,"images":{"i":"localhost/i","img":"localhost/img","img2":"localhost/img2"}}`, want: "%s --tether /llm"},

		"an exact Bind of binds":                        {held: "a", binds: more, takes: `,"bind":["` + serviceA + `"]`, call: realmSvc + "/Bind", body: bare, want: "a/%s --bind /" + serviceA},
		"an exact Bind of attributes":                   {held: "a", lends: facts, takes: facts, call: realmSvc + "/Bind", body: bare, want: "a/%s --attr sealab.telemetry/facts=enabled"},
		"an exact Bind of an attribute by its old name": {held: "a", lends: facts, record: map[string]any{"services": map[string]string{OldFactsName: OldFactsName}}, call: realmSvc + "/Bind", body: bare, want: "a/%s --attr sealab.telemetry/facts=enabled"},
	} {
		t.Run(name, func(t *testing.T) {
			fr := newFakeRunner()
			fr.volumes = []string{"host.src"}
			l, _ := newTestLinker(t, fr, nil)
			root := rootCaller(l)
			if c.root != "" {
				giveRoot(t, root, c.root)
			}
			taken := words
			if c.held == "" {
				// A realm that is served takes no word that the case takes away.
				taken = `"images":{"img2":"img2"}`
			}
			binds := cmp.Or(c.binds, spawning)
			newNamed(t, root, `{"name":"a","bind":`+binds+`,"volumes":["host.src:src"],`+taken+c.lends+`}`)
			callOK(t, root, volumeSvc+"/New", `{"realm":"a","name":"notes"}`)
			body := `{"name":"h","volumes":["host.src:src"],` + words + c.takes + `}`
			if c.held == "a" {
				body = `{"name":"a/h","volumes":["src:src","notes:notes"],` + words + c.takes + `}`
			}
			h := newNamed(t, root, body)
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			putRecord(t, l, h, map[string]any{"name": "Bad Name"})
			putRecord(t, l, h, c.record)
			l2 := relink(t, fr, l, nil)
			root = rootCaller(l2)
			if got := mustCall(t, root, "POST", realmSvc+"/Show", `{"realm":"`+h+`"}`); got.status == http.StatusOK {
				t.Fatalf("the realm restores: %s", got.body)
			}
			got := mustCall(t, root, "POST", c.call, c.body)
			wantCodeOf(t, got, http.StatusBadRequest, service.InvalidArgument)
			if want := fmt.Sprintf(c.want, h); !strings.Contains(string(got.body), want) {
				t.Fatalf("the refusal is %s, want it to say %q", got.body, want)
			}
		})
	}
}

// A realm that a later check of the Runner's list holds keeps what it takes,
// as one that a restore held does. A tether of the root that it takes stays.
func TestARemovalKeepsWhatARealmThatAReconcileHoldsHolds(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"tethers":{"/providers/anthropic":"`+anthropicOut+`"}`)
	h := newNamed(t, root, `{"name":"h","tethers":{"/llm":"/providers/anthropic"}}`)
	setParent(fr, h, "zzzzzzzz")
	if err := l.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := mustCall(t, root, "POST", realmSvc+"/Bind", `{"unbind":{"tethers":["/providers/anthropic"]}}`)
	wantCodeOf(t, got, http.StatusBadRequest, service.InvalidArgument)
	if want := "h --tether /llm"; !strings.Contains(string(got.body), want) {
		t.Fatalf("the refusal is %s, want it to say %q", got.body, want)
	}
}

// A restart or a later check that holds a daemon or a task keeps the words that
// it names: a call that takes one away is refused.
func TestARemovalKeepsTheWordsThatAHeldDaemonOrTaskNames(t *testing.T) {
	const names = `"image":"img","network":"net","devices":["card"]`
	for name, c := range map[string]struct {
		// kind is how the holder is made and held: "daemon", "task", "a task
		// that a check holds", "a task of a daemon", "a task of a task", "a task
		// of a task that a check holds" or "a task of a held task". The last
		// three are a task with img2 that a task with img ran.
		kind, body string
		want       []string
	}{
		"a daemon's image":          {kind: "daemon", body: `{"realm":"a","unbind":{"images":["img"]}}`, want: []string{"the daemon d in the realm a --image img"}},
		"a daemon's network":        {kind: "daemon", body: `{"realm":"a","unbind":{"networks":["net"]}}`, want: []string{"the daemon d in the realm a --network net"}},
		"a daemon's device":         {kind: "daemon", body: `{"realm":"a","unbind":{"devices":["card"]}}`, want: []string{"the daemon d in the realm a --device card"}},
		"an exact Bind":             {kind: "daemon", body: `{"realm":"a","exact":true,"bind":` + spawning + `}`, want: []string{"the daemon d in the realm a --image img --network net --device card"}},
		"an exact Bind of root":     {kind: "daemon", body: `{"exact":true}`, want: []string{"the daemon d in the realm a --image img --network net --device card"}},
		"a task's image":            {kind: "task", body: `{"realm":"a","unbind":{"images":["img"]}}`, want: []string{"the task %s in the realm a --image img"}},
		"a task's network":          {kind: "task", body: `{"realm":"a","unbind":{"networks":["net"]}}`, want: []string{"the task %s in the realm a --network net"}},
		"a task's device":           {kind: "task", body: `{"realm":"a","unbind":{"devices":["card"]}}`, want: []string{"the task %s in the realm a --device card"}},
		"a task that a check holds": {kind: "a task that a check holds", body: `{"realm":"a","unbind":{"images":["img"]}}`, want: []string{"the task %s in the realm a --image img"}},
		"a task of a daemon":        {kind: "a task of a daemon", body: `{"realm":"a","exact":true,"bind":` + spawning + `}`, want: []string{"the task %s in the realm a --image img"}},

		"a task of a task":                    {kind: "a task of a task", body: `{"realm":"a","unbind":{"images":["img2"]}}`, want: []string{"the task %s in the realm a --image img2"}},
		"a task of a task that a check holds": {kind: "a task of a task that a check holds", body: `{"realm":"a","unbind":{"images":["img2"]}}`, want: []string{"the task %s in the realm a --image img2"}},
		"a task of a held task":               {kind: "a task of a held task", body: `{"realm":"a","unbind":{"images":["img2"]}}`, want: []string{"the task %s in the realm a --image img2"}},
	} {
		t.Run(name, func(t *testing.T) {
			fr := newFakeRunner()
			l, _ := newTestLinker(t, fr, nil)
			root := rootCaller(l)
			giveRoot(t, root, `"networks":{"net":"`+inet+`"},"devices":{"card":"`+gpu+`"}`)
			newNamed(t, root, `{"name":"a","bind":`+spawning+`,"images":{"img":"img","img2":"img2"},"networks":{"net":"net"},"devices":{"card":"card"}}`)
			// id is the held daemon or task, and above the task that ran it.
			var id, above string
			switch c.kind {
			case "daemon":
				id = callOK(t, root, taskSvc+"/NewDaemon", `{"name":"d","realm":"a",`+names+`,"args":["run"]}`)["id"].(string)
				waitFor(t, func() bool { return lastTaskOf(fr, id) != "" })
				callOK(t, root, taskSvc+"/StopDaemon", `{"realm":"a","daemon":"d"}`)
			case "a task of a daemon":
				d := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"d","realm":"a",`+names+`,"args":["run"]}`)["id"].(string)
				waitFor(t, func() bool { id = lastTaskOf(fr, d); return id != "" })
				waitFor(t, func() bool { _, err := l.realmNamed(nil, "a"); return err == nil && taskRuns(l, id) })
			case "a task of a task", "a task of a task that a check holds", "a task of a held task":
				above = spawnIn(t, root, `{"realm":"a",`+names+`}`)
				id = spawnIn(t, socketCaller(socketOf(l.dir, above)), `{"image":"img2"}`)
			default:
				id = spawnIn(t, root, `{"realm":"a",`+names+`}`)
			}
			switch c.kind {
			case "daemon", "task", "a task of a task", "a task of a held task":
				if err := l.Close(); err != nil {
					t.Fatal(err)
				}
				set, held := map[string]any{"inherits": false}, id
				switch c.kind {
				case "daemon":
					set = map[string]any{"cron": "never"}
				case "a task of a held task":
					// The task above is held, and id with it.
					held = above
				}
				putRecord(t, l, held, set)
				l = relink(t, fr, l, nil)
				root = rootCaller(l)
			default:
				setParent(fr, id, "zzzzzzzz")
				if err := l.reconcile(t.Context()); err != nil {
					t.Fatal(err)
				}
				if c.kind == "a task of a daemon" {
					callOK(t, root, taskSvc+"/StopDaemon", `{"realm":"a","daemon":"d"}`)
				}
			}
			got := mustCall(t, root, "POST", realmSvc+"/Bind", c.body)
			wantCodeOf(t, got, http.StatusBadRequest, service.InvalidArgument)
			for _, want := range c.want {
				if strings.Contains(want, "%s") {
					want = fmt.Sprintf(want, id)
				}
				if !strings.Contains(string(got.body), want) {
					t.Errorf("the refusal is %s, want it to say %q", got.body, want)
				}
			}
		})
	}
}

// A held daemon keeps the words that it names and no other, and a held task
// that ended keeps none.
func TestAHeldDaemonOrEndedTaskKeepsNoWordThatItDoesNotName(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"networks":{"net":"`+inet+`"}`)
	newNamed(t, root, `{"name":"a","bind":`+spawning+`,"images":{"img":"img"},"networks":{"net":"net"}}`)
	d := callOK(t, root, taskSvc+"/NewDaemon", `{"name":"d","realm":"a","image":"img","args":["run"]}`)["id"].(string)
	waitFor(t, func() bool { return lastTaskOf(fr, d) != "" })
	callOK(t, root, taskSvc+"/StopDaemon", `{"realm":"a","daemon":"d"}`)
	id := spawnIn(t, root, `{"realm":"a","image":"img","network":"net"}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	putRecord(t, l, d, map[string]any{"cron": "never"})
	putRecord(t, l, id, map[string]any{"inherits": false, "ended": true})
	root = rootCaller(relink(t, fr, l, nil))
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","unbind":{"networks":["net"]}}`)
}

// A held task keeps no word when its record holds the intent to remove, when
// its realm was removed since, and a task that a restore removes with its daemon
// keeps none.
func TestAHeldOrRemovedTaskThatKeepsNoWord(t *testing.T) {
	for name, c := range map[string]struct {
		// daemon says that a daemon ran the task, and not the host.
		daemon bool
		// set is set in the record of the daemon, or of the task with no
		// daemon. The Runner lists the task below another parent with disputed.
		set      map[string]any
		disputed bool
		// remove removes the realm of the task before the call.
		remove bool
		body   string
	}{
		"the intent to remove":           {set: map[string]any{"closing": true}, disputed: true, body: `{"realm":"a","unbind":{"networks":["net"]}}`},
		"a realm that went":              {set: map[string]any{"inherits": false}, remove: true, body: `{"unbind":{"networks":["net"]}}`},
		"a daemon that is being removed": {daemon: true, set: map[string]any{"closing": true}, body: `{"realm":"a","unbind":{"networks":["net"]}}`},
	} {
		t.Run(name, func(t *testing.T) {
			fr := newFakeRunner()
			l, _ := newTestLinker(t, fr, nil)
			root := rootCaller(l)
			giveRoot(t, root, `"networks":{"net":"`+inet+`"}`)
			newNamed(t, root, `{"name":"a","bind":`+spawning+`,"images":{"img":"img"},"networks":{"net":"net"}}`)
			var id, held string
			if c.daemon {
				held = callOK(t, root, taskSvc+"/NewDaemon", `{"name":"d","realm":"a","image":"img","network":"net","args":["run"]}`)["id"].(string)
				waitFor(t, func() bool { id = lastTaskOf(fr, held); return id != "" && taskRuns(l, id) })
			} else {
				id = spawnIn(t, root, `{"realm":"a","image":"img","network":"net"}`)
				held = id
			}
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			putRecord(t, l, held, c.set)
			if c.disputed {
				setParent(fr, id, "zzzzzzzz")
			}
			root = rootCaller(relink(t, fr, l, nil))
			if c.remove {
				callOK(t, root, realmSvc+"/Remove", `{"realm":"a"}`)
			}
			callOK(t, root, realmSvc+"/Bind", c.body)
		})
	}
}

// A restart or a later check that holds a task keeps the tethers that it
// started with: a call that takes one away is refused. A removal of a tether
// that it did not start with, or in another realm, is taken, and so is a removal
// while the realm no longer gives a path of the task with the task's text.
func TestARemovalKeepsTheTethersThatAHeldTaskStartedWith(t *testing.T) {
	llm := `{"realm":"a","unbind":{"tethers":["/llm"]}}`
	for name, c := range map[string]struct {
		// kind is how the task is made and held: "task", "a task that a check
		// holds" or "a task of a held task".
		kind, body string
		// first, when set, is a Bind that is taken while the task is held.
		first string
		// gone says that the task's record has the tether /old, which its realm
		// does not have.
		gone bool
		// taken says that the call is taken.
		taken bool
	}{
		"a restore":                 {kind: "task", body: llm},
		"a later check":             {kind: "a task that a check holds", body: llm},
		"a task of a held task":     {kind: "a task of a held task", body: llm},
		"an exact Bind":             {kind: "task", body: `{"realm":"a","exact":true,"bind":` + spawning + `,"images":{"img":"img"}}`},
		"a tether that came late":   {kind: "task", body: `{"realm":"a","unbind":{"tethers":["/late"]}}`, taken: true},
		"a tether of another realm": {kind: "task", body: `{"realm":"b","unbind":{"tethers":["/llm"]}}`, taken: true},
		"a text that changed":       {kind: "task", first: `{"realm":"a","tethers":{"/llm":"/providers/openai"}}`, body: `{"realm":"a","unbind":{"tethers":["/late"]}}`, taken: true},
		"a tether that was gone":    {kind: "task", gone: true, body: `{"realm":"a","unbind":{"tethers":["/late"]}}`, taken: true},
	} {
		t.Run(name, func(t *testing.T) {
			fr := newFakeRunner()
			l, _ := newTestLinker(t, fr, nil)
			root := rootCaller(l)
			giveRoot(t, root, `"tethers":{"/providers/anthropic":"`+anthropicOut+`","/providers/openai":"`+openaiOut+`"}`)
			llmTether := `"tethers":{"/llm":"/providers/anthropic"}`
			newNamed(t, root, `{"name":"a","bind":`+spawning+`,"images":{"img":"img"},`+llmTether+`}`)
			newNamed(t, root, `{"name":"b",`+llmTether+`}`)
			id := spawnIn(t, root, `{"realm":"a","image":"img"}`)
			held := id
			if c.kind == "a task of a held task" {
				id = spawnIn(t, socketCaller(socketOf(l.dir, held)), `{"image":"img"}`)
			}
			// The realm a gains a tether after the task started.
			callOK(t, root, realmSvc+"/Bind", `{"realm":"a","exact":true,"bind":`+spawning+`,"images":{"img":"img"},"tethers":{"/llm":"/providers/anthropic","/late":"/providers/openai"}}`)
			if c.kind == "a task that a check holds" {
				setParent(fr, id, "zzzzzzzz")
				reconciled(t, l)
			} else {
				if err := l.Close(); err != nil {
					t.Fatal(err)
				}
				fields := map[string]any{"inherits": false}
				if c.gone {
					fields["tethers"] = map[string]string{"/llm": anthropicOut, "/old": openaiOut}
				}
				putRecord(t, l, held, fields)
				root = rootCaller(relink(t, fr, l, nil))
			}
			if c.first != "" {
				callOK(t, root, realmSvc+"/Bind", c.first)
			}
			got := mustCall(t, root, "POST", realmSvc+"/Bind", c.body)
			if c.taken {
				if got.status != http.StatusOK {
					t.Fatalf("the call gets %d: %s", got.status, got.body)
				}
				return
			}
			wantCodeOf(t, got, http.StatusBadRequest, service.InvalidArgument)
			if want := "the task " + id + " in the realm a --tether /llm"; !strings.Contains(string(got.body), want) {
				t.Errorf("the refusal is %s, want it to say %q", got.body, want)
			}
		})
	}
}

// A task that ended, and that a later check holds, keeps no word and no tether.
func TestAnEndedTaskThatACheckHoldsKeepsNoWordAndNoTether(t *testing.T) {
	fr := newFakeRunner()
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	giveRoot(t, root, `"tethers":{"/providers/anthropic":"`+anthropicOut+`"}`)
	newNamed(t, root, `{"name":"a","bind":`+spawning+`,"images":{"img":"img"},"tethers":{"/llm":"/providers/anthropic"}}`)
	id := spawnIn(t, root, `{"realm":"a","image":"img"}`)
	endRun(fr, id, "failed", ptr(3))
	reconciled(t, l)
	setParent(fr, id, "zzzzzzzz")
	reconciled(t, l)
	if taskRuns(l, id) {
		t.Fatal("the check does not hold the task")
	}
	callOK(t, root, realmSvc+"/Bind", `{"realm":"a","unbind":{"images":["img"],"tethers":["/llm"]}}`)
}

// A held task below a task whose record is missing or does not parse keeps no
// word and no tether: the records do not lead from it to its realm.
func TestAHeldTaskBelowARecordThatCannotBeReadKeepsNothing(t *testing.T) {
	for name, lose := range map[string]func(string) error{
		"missing":        os.Remove,
		"does not parse": func(path string) error { return os.WriteFile(path, []byte("{"), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			fr := newFakeRunner()
			l, _ := newTestLinker(t, fr, nil)
			root := rootCaller(l)
			giveRoot(t, root, `"tethers":{"/providers/anthropic":"`+anthropicOut+`"}`)
			newNamed(t, root, `{"name":"a","bind":`+spawning+`,"images":{"img":"img"},"tethers":{"/llm":"/providers/anthropic"}}`)
			above := spawnIn(t, root, `{"realm":"a","image":"img"}`)
			spawnIn(t, socketCaller(socketOf(l.dir, above)), `{"image":"img"}`)
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			if err := lose(filepath.Join(l.state, above+".json")); err != nil {
				t.Fatal(err)
			}
			root = rootCaller(relink(t, fr, l, nil))
			callOK(t, root, realmSvc+"/Bind", `{"realm":"a","unbind":{"images":["img"],"tethers":["/llm"]}}`)
		})
	}
}

// taskRuns reports whether the Linker holds the task id.
func taskRuns(l *Linker, id string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.realms[id] != nil
}

// A held realm whose record holds the intent to remove keeps nothing: the
// operator asked for its removal.
func TestAHeldRealmThatIsBeingRemovedKeepsNothing(t *testing.T) {
	fr := newFakeRunner()
	fr.volumes = []string{"host.src"}
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	h := newNamed(t, root, `{"name":"h","volumes":["host.src:src"]}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	putRecord(t, l, h, map[string]any{"closing": true})
	setParent(fr, h, "zzzzzzzz")
	root = rootCaller(relink(t, fr, l, nil))
	callOK(t, root, volumeSvc+"/Remove", `{"name":"host.src"}`)
}

// List and Show of the volumes name each held realm that holds a volume, and
// mark it as held.
func TestVolumeListAndShowNameAHeldHolder(t *testing.T) {
	fr := newFakeRunner()
	fr.volumes = []string{"host.src"}
	l, _ := newTestLinker(t, fr, nil)
	root := rootCaller(l)
	newNamed(t, root, `{"name":"a","bind":`+spawning+`}`)
	callOK(t, root, volumeSvc+"/New", `{"realm":"a","name":"notes"}`)
	h := newNamed(t, root, `{"name":"h","volumes":["host.src/ws:src:ro"]}`)
	k := newNamed(t, root, `{"name":"a/k","volumes":["notes:n"]}`)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	putRecord(t, l, h, map[string]any{"name": "Bad Name"})
	putRecord(t, l, k, map[string]any{"name": "Bad Name"})
	root = rootCaller(relink(t, fr, l, nil))
	src := `{"name":"host.src","realms":[{"realm":"` + h + `","name":"src","mode":"ro","part":"ws","held":true}]}`
	notes := `{"name":"notes","owner":"a","realms":[{"realm":"a/` + k + `","name":"n","mode":"rw","held":true}]}`
	for call, want := range map[[2]string]string{
		{"Show", `{"name":"host.src"}`}:          src,
		{"Show", `{"name":"notes","realm":"a"}`}: notes,
		{"List", `{}`}:                           `{"volumes":[` + src + `,` + notes + `]}`,
	} {
		got := mustCall(t, root, "POST", volumeSvc+"/"+call[0], call[1])
		if strings.TrimSpace(string(got.body)) != want {
			t.Errorf("%s %s answers %s, want %s", call[0], call[1], got.body, want)
		}
	}
}
