package linker

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

const (
	formatEndpoint = `{"name":"Messages","description":"Carries the Messages API of a provider, as its documentation defines it. Use the provider's own tooling."}`
	typedEndpoint  = `{"name":"Call","description":"Calls.","inputSchema":{"type":"object"},"outputSchema":{"type":"object"},"examples":[]}`
)

func describedAs(name string, endpoints ...string) string {
	return `{"service":"` + name + `","description":"A stand-in.","endpoints":[` + strings.Join(endpoints, ",") + `]}`
}

// An endpoint in another format has a name and a description and no schema
// and no examples, and GET / passes it with exactly those two members.
func TestGETRootPassesAnEndpointWithoutSchemas(t *testing.T) {
	r := rootOf(t, Services{readService: describing(readService, describedAs(readService, formatEndpoint, typedEndpoint))}, nil)
	var endpoints []map[string]json.RawMessage
	if err := json.Unmarshal(r.entry(t, readService)["endpoints"], &endpoints); err != nil || len(endpoints) != 2 {
		t.Fatalf("endpoints %s: %v", r.entry(t, readService)["endpoints"], err)
	}
	if got := slices.Sorted(maps.Keys(endpoints[0])); !slices.Equal(got, []string{"description", "name"}) {
		t.Fatalf("the endpoint without schemas has the members %v", got)
	}
	if got := slices.Sorted(maps.Keys(endpoints[1])); !slices.Equal(got, []string{"description", "examples", "inputSchema", "name", "outputSchema"}) {
		t.Fatalf("the endpoint with schemas has the members %v", got)
	}
	if string(endpoints[1]["examples"]) != "[]" {
		t.Fatalf("an empty list of examples became %s", endpoints[1]["examples"])
	}
}

// An endpoint has both schemas or neither, and an endpoint without schemas
// has no examples.
func TestGETRootRefusesAnEndpointWithOneSchema(t *testing.T) {
	for name, ep := range map[string]string{
		"input alone":            `{"name":"E","description":"d","inputSchema":{"type":"object"},"examples":[]}`,
		"output alone":           `{"name":"E","description":"d","outputSchema":{"type":"object"},"examples":[]}`,
		"input alone, no list":   `{"name":"E","description":"d","inputSchema":{"type":"object"}}`,
		"examples alone":         `{"name":"E","description":"d","examples":[]}`,
		"null schemas":           `{"name":"E","description":"d","inputSchema":null,"outputSchema":null}`,
		"null examples":          `{"name":"E","description":"d","examples":null}`,
		"no description":         `{"name":"E"}`,
		"a null description":     `{"name":"E","description":null}`,
		"a description not text": `{"name":"E","description":7}`,
		"schemas, no examples":   `{"name":"E","description":"d","inputSchema":{"type":"object"},"outputSchema":{"type":"object"}}`,
		"schemas, null examples": `{"name":"E","description":"d","inputSchema":{"type":"object"},"outputSchema":{"type":"object"},"examples":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := rootOf(t, Services{readService: describing(readService, describedAs(readService, ep))}, nil)
			r.wantUnavailable(t, readService)
		})
	}
}

// A description of a service has its prose, as text.
func TestGETRootRefusesAServiceWithoutProse(t *testing.T) {
	for name, body := range map[string]string{
		"no description":     `{"service":"` + readService + `","endpoints":[]}`,
		"a null description": `{"service":"` + readService + `","description":null,"endpoints":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			r := rootOf(t, Services{readService: describing(readService, body)}, nil)
			r.wantUnavailable(t, readService)
		})
	}
}

// The prose of the two services of the system, and of GET /, names the caller
// as "the caller", and never as "you". The raw answer holds every description
// and every member of each schema.
func TestTheDescriptionsOfTheSystemNeverSayYou(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	second := regexp.MustCompile(`(?i)\byou(r|rs)?\b`)
	for _, path := range []string{"/" + RealmService, "/" + TaskService, "/"} {
		body := string(mustCall(t, rootCaller(l), "GET", path, "").body)
		for _, m := range second.FindAllStringIndex(body, -1) {
			t.Errorf("GET %s says %q", path, body[max(0, m[0]-40):min(len(body), m[1]+40)])
		}
	}
}

func TestAboutSaysWhatAnEndpointWithoutSchemasIs(t *testing.T) {
	if !strings.Contains(about, "without schemas") || !strings.Contains(about, "another format") {
		t.Fatalf("about does not say what an endpoint without schemas is: %s", about)
	}
}

// One realm builds at most maxDescribing answers to GET / at once, so that a
// realm that asks for GET / on every connection it may open holds a bounded
// number of descriptions. A GET / that finds no place in time answers
// unavailable.
func TestARealmBuildsFewAnswersToGETRootAtOnce(t *testing.T) {
	var now, most atomic.Int32
	release := make(chan struct{})
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := now.Add(1)
		defer now.Add(-1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(description(readService)))
	})
	realm, err := NewRealm("demo", demoPath, Services{readService: slow}, []string{readService}, nil)
	if err != nil {
		t.Fatal(err)
	}
	realm.describeTimeout = 500 * time.Millisecond
	c := socketCaller(serveRealm(t, realm))
	var wg sync.WaitGroup
	answers := make([]answer, 3*maxDescribing)
	for i := range answers {
		wg.Go(func() { answers[i] = mustCall(t, c, "GET", "/", "") })
	}
	time.Sleep(200 * time.Millisecond)
	close(release)
	wg.Wait()
	if m := most.Load(); m > maxDescribing {
		t.Fatalf("%d descriptions were read at once, want at most %d", m, maxDescribing)
	}
	for _, a := range answers {
		if a.status != http.StatusOK {
			wantCodeOf(t, a, http.StatusServiceUnavailable, "unavailable")
		}
	}
}

// A worker of GET / holds its place until it ends, also after the answer: a
// description handler that never ends takes a place for good, and the
// realm then answers GET / with unavailable and starts no other worker.
func TestAWorkerOfGETRootHoldsItsPlaceUntilItEnds(t *testing.T) {
	var now, started atomic.Int32
	release := make(chan struct{})
	stuck := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started.Add(1)
		now.Add(1)
		defer now.Add(-1)
		// It ignores the request's context.
		<-release
	})
	defer close(release)
	realm, err := NewRealm("demo", demoPath, Services{readService: stuck}, []string{readService}, nil)
	if err != nil {
		t.Fatal(err)
	}
	realm.describeTimeout = 100 * time.Millisecond
	c := socketCaller(serveRealm(t, realm))
	for i := range 3 * maxDescribing {
		a := mustCall(t, c, "GET", "/", "")
		if i >= maxDescribing && a.status != http.StatusServiceUnavailable {
			t.Fatalf("GET / number %d answers %d with every place held", i+1, a.status)
		}
	}
	if n := now.Load(); n > maxDescribing {
		t.Fatalf("%d workers of GET / run at once, want at most %d", n, maxDescribing)
	}
	if n := started.Load(); n != maxDescribing {
		t.Fatalf("%d workers started, want %d", n, maxDescribing)
	}
}

// An answer that lists names fetches the description of each service that
// they reach once, however many names reach it, and gives each name its own
// entry.
func TestAnAnswerFetchesEachDescriptionOnce(t *testing.T) {
	var fetches atomic.Int32
	inner := stating(serviceA, proto)
	counted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			fetches.Add(1)
		}
		inner.ServeHTTP(w, r)
	})
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) {
		c.Services = hostOf(map[string]http.Handler{serviceA: counted})
	})
	services := strings.TrimSuffix(aliases(20, serviceA), "}") + `,"` + RealmService + `":"` + RealmService + `"}`
	id := startTask(t, rootCaller(l), services)
	c := socketCaller(socketOf(dir, id))
	realm := realmOfTask(t, l, id)
	// New answers with the protocols of the names, which is one fetch too.
	if n := fetches.Swap(0); n != 1 {
		t.Fatalf("New fetched the description %d times, want once", n)
	}

	r := readRoot(t, mustCall(t, c, "GET", "/", ""))
	if n := fetches.Swap(0); n != 1 {
		t.Fatalf("GET / fetched the description %d times, want once", n)
	}
	if got := len(r.names()); got != 21 {
		t.Fatalf("GET / lists %d entries, want 21: %v", got, r.names())
	}
	for i := range 20 {
		name := fmt.Sprintf("a%d", i)
		var e struct{ Service, Protocol string }
		if err := json.Unmarshal(mustMarshal(t, r.entry(t, name)), &e); err != nil || e.Service != name || e.Protocol != proto {
			t.Fatalf("the entry of %s is %+v, %v", name, e, err)
		}
	}

	for _, call := range []struct {
		c    caller
		body string
	}{{c, `{}`}, {rootCaller(l), `{"realm":"` + realm + `"}`}} {
		got := callOK(t, call.c, realmSvc+"/Show", call.body)["services"].([]any)
		if n := fetches.Swap(0); n != 1 {
			t.Fatalf("Show %s fetched the description %d times, want once", call.body, n)
		}
		if len(got) != 21 {
			t.Fatalf("Show %s lists %v", call.body, got)
		}
		for _, e := range got {
			if e := e.(map[string]any); e["name"] != RealmService && e["protocol"] != proto {
				t.Fatalf("Show %s gives %v", call.body, e)
			}
		}
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The Linker sets the member service of a description to the realm's own name,
// and sets nothing else. A service of the host that names itself in its prose,
// in a header or in a body tells a realm that holds it under another name its
// name: the Linker passes all of these as the service wrote them.
// docs/realm-contract.md, "What a realm can learn about names", says so, and
// this test keeps the contract to what the Linker does.
func TestTheLinkerHidesTheNameOfAServiceOfTheHostOnlyInWhatItWrites(t *testing.T) {
	const name = "team.anthropic"
	desc := strings.Replace(description(name), `"A stand-in."`, `"The instance `+name+`."`, 1)
	svc := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			fmt.Fprint(w, desc)
			return
		}
		w.Header().Set("X-Served-By", name)
		fmt.Fprintf(w, `{"by":%q}`, name)
	})
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Services = hostOf(map[string]http.Handler{name: svc}) })
	id := startTask(t, rootCaller(l), `{"anthropic":"`+name+`","`+RealmService+`":"`+RealmService+`"}`)
	child := socketCaller(socketOf(dir, id))

	e := readRoot(t, mustCall(t, child, "GET", "/", "")).entry(t, "anthropic")
	var prose string
	json.Unmarshal(e["description"], &prose)
	if string(e["service"]) != `"anthropic"` || prose != "The instance "+name+"." {
		t.Fatalf("the entry has service %s and the prose %q", e["service"], prose)
	}
	a := mustCall(t, child, "POST", "/anthropic/Call", `{}`)
	if a.status != http.StatusOK || a.header.Get("X-Served-By") != name || !strings.Contains(string(a.body), name) {
		t.Fatalf("the call answered %d, X-Served-By %q, %s", a.status, a.header.Get("X-Served-By"), a.body)
	}
	if got := callOK(t, child, realmSvc+"/Show", `{}`); strings.Contains(fmt.Sprint(got), name) {
		t.Fatalf("Show gives %v", got)
	}
}

// A service of the host whose program does not answer: GET / gives an entry
// that says so, under the name that the caller holds, and a call of its
// description says the same.
func TestADescriptionOfAServiceWhoseProgramDoesNotAnswerSaysSo(t *testing.T) {
	h := testTable()
	h.put("team.down", Upstream(filepath.Join(t.TempDir(), "absent.sock")))
	l, dir := newTestLinker(t, newFakeRunner(), func(c *Config) { c.Services = h })
	root := rootCaller(l)
	want := "the program that serves team.down does not answer"
	if got := entryError(t, readRoot(t, mustCall(t, root, "GET", "/", "")), "team.down"); got != want {
		t.Fatalf("the root's entry says %q, want %q", got, want)
	}
	newNamed(t, root, `{"name":"a","bind":{"anthropic":"team.down","sealab.task":"sealab.task"}}`)
	task := socketCaller(socketOf(dir, spawnIn(t, root, `{"realm":"a","image":"img"}`)))
	if got := entryError(t, readRoot(t, mustCall(t, task, "GET", "/", "")), "anthropic"); got != "the program that serves anthropic does not answer" {
		t.Fatalf("the task's entry says %q", got)
	}
	r := mustCall(t, task, "GET", "/anthropic", "")
	wantCodeOf(t, r, http.StatusServiceUnavailable, service.Unavailable)
	if !strings.Contains(string(r.body), "the program that serves anthropic does not answer") {
		t.Fatalf("GET /anthropic answered %s", r.body)
	}
}

// entryError returns the message of the error of the entry of name.
func entryError(t *testing.T, r rootAnswer, name string) string {
	t.Helper()
	for _, e := range r.Services {
		var svc string
		json.Unmarshal(e["service"], &svc)
		if svc != name {
			continue
		}
		var er struct{ Message string }
		json.Unmarshal(e["error"], &er)
		return er.Message
	}
	t.Fatalf("no entry of %s", name)
	return ""
}

// An image is a word of a realm, and no word of the system is the name of a
// harness: the image of the agents has one word, and the arguments of a task
// name the program that it runs.
func TestNoPublishedInputGivesAHarnessAsTheWordOfAnImage(t *testing.T) {
	run := service.SchemaFor[runInput]()
	for name, words := range map[string]string{
		"New":            service.SchemaFor[newInput]().Properties["images"].Description,
		"Bind":           service.SchemaFor[bindInput]().Properties["images"].Description,
		"Run and Spawn":  run.Properties["image"].Description,
		"New of daemons": service.SchemaFor[daemonNewInput]().Properties["image"].Description,
	} {
		if words == "" || regexp.MustCompile(`\b(claude|codex|agy)\b`).MatchString(words) {
			t.Errorf("the description of the images of %s: %q", name, words)
		}
	}
	want := "What the image runs: a program and its arguments, such as claude and its task in the image of the agents. When absent, the image's own command runs."
	if got := run.Properties["args"].Description; got != want {
		t.Errorf("the description of the arguments of Run and Spawn: %q, want %q", got, want)
	}
}
