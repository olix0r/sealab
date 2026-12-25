package linker

import (
	"encoding/json"

	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// rootAnswer is the answer to GET /, with each entry kept as it came.
type rootAnswer struct {
	About    string                       `json:"about"`
	Realm    *selfInfo                    `json:"realm"`
	Services []map[string]json.RawMessage `json:"services"`
	Volumes  []volumeEntry                `json:"volumes"`
	Images   []imageEntry                 `json:"images"`
	Networks []networkEntry               `json:"networks"`
	Devices  []deviceEntry                `json:"devices"`
}

func readRoot(t *testing.T, a answer) rootAnswer {
	t.Helper()
	if a.status != http.StatusOK || a.header.Get("Content-Type") != "application/json" {
		t.Fatalf("GET / answered %d %q %s", a.status, a.header.Get("Content-Type"), a.body)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(a.body, &members); err != nil {
		t.Fatalf("GET / answered %s: %v", a.body, err)
	}
	// A task's socket also says where the task is; the host's says nothing.
	// Either has volumes, images and networks when there are any.
	delete(members, "volumes")
	delete(members, "images")
	delete(members, "networks")
	delete(members, "devices")
	if got := slices.Sorted(maps.Keys(members)); !slices.Equal(got, []string{"about", "services"}) && !slices.Equal(got, []string{"about", "realm", "services"}) {
		t.Fatalf("GET / has the members %v", got)
	}
	var r rootAnswer
	if err := service.Decode(a.body, &r); err != nil {
		t.Fatalf("GET / answered %s: %v", a.body, err)
	}
	if r.Services == nil {
		t.Fatalf("services is null: %s", a.body)
	}
	// Each entry names its service by a path.
	for _, e := range r.Services {
		var path string
		json.Unmarshal(e["service"], &path)
		e["service"], _ = json.Marshal(bare(t, path, "/"))
	}
	return r
}

// names returns the service of each entry, in order.
func (r rootAnswer) names() []string {
	var names []string
	for _, e := range r.Services {
		var name string
		json.Unmarshal(e["service"], &name)
		names = append(names, name)
	}
	return names
}

// entry returns the entry of the named service.
func (r rootAnswer) entry(t *testing.T, name string) map[string]json.RawMessage {
	t.Helper()
	for i, n := range r.names() {
		if n == name {
			return r.Services[i]
		}
	}
	t.Fatalf("no entry for %s in %v", name, r.names())
	return nil
}

// wantUnavailable fails t unless the entry of name is an error entry.
func (r rootAnswer) wantUnavailable(t *testing.T, name string) {
	t.Helper()
	e := r.entry(t, name)
	if got := slices.Sorted(maps.Keys(e)); !slices.Equal(got, []string{"error", "service"}) {
		t.Fatalf("the entry of %s has the members %v, want error and service", name, got)
	}
	var err service.Error
	if json.Unmarshal(e["error"], &err) != nil || err.Code != service.Unavailable || err.Message == "" {
		t.Fatalf("the entry of %s has the error %s", name, e["error"])
	}
}

// description is a well-formed description of the named service.
func description(name string) string {
	return `{"service":"` + name + `","description":"A stand-in.","endpoints":[{"name":"Call","description":"Calls.","inputSchema":{"type":"object","additionalProperties":false},"outputSchema":{"type":"object"},"examples":[{"input":{},"output":{}}]}]}`
}

// describing answers GET /<name> with body, or with description(name) when
// body is empty, and every other request with 201.
func describing(name, body string) http.Handler {
	if body == "" {
		body = description(name)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.EscapedPath() == "/"+name {
			io.WriteString(w, body)
			return
		}
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{}`)
	})
}

// rootOf serves a realm that holds every service of table on a real socket
// and returns its answer to GET /.
func rootOf(t *testing.T, table Services, mod func(*Realm)) rootAnswer {
	t.Helper()
	realm, err := NewRealm("demo", demoPath, table, slices.Collect(maps.Keys(table)), nil)
	if err != nil {
		t.Fatal(err)
	}
	if mod != nil {
		mod(realm)
	}
	return readRoot(t, mustCall(t, socketCaller(serveRealm(t, realm)), "GET", "/", ""))
}

func TestRootExplainsTheRealmInOneRequest(t *testing.T) {
	table := Services{
		"b.B": Upstream(serveUnix(t, describing("b.B", ""))),
		"a.A": Upstream(serveUnix(t, describing("a.A", ""))),
		"c.C": describing("c.C", ""),
	}
	r := rootOf(t, table, nil)
	if got := r.names(); !slices.Equal(got, []string{"a.A", "b.B", "c.C"}) {
		t.Fatalf("services %v, want them sorted", got)
	}
	for _, name := range r.names() {
		var got, want any
		json.Unmarshal(must(json.Marshal(r.entry(t, name))), &got)
		json.Unmarshal([]byte(description(name)), &want)
		if !equalJSON(got, want) {
			t.Errorf("the entry of %s is %v, want the service's description %v", name, got, want)
		}
	}
	for _, s := range []string{"GET /", "GET /<service>", "POST /<service>/<endpoint>", `"code"`, `"message"`,
		"invalid_argument", "not_found", "already_exists", "internal", "unavailable", "unknown",
		"has one of them only when its start gives such a word", "whose start gives no network has the realm's tethers"} {
		if !strings.Contains(r.About, s) {
			t.Errorf("about does not say %q:\n%s", s, r.About)
		}
	}
}

func must(b []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return b
}

func equalJSON(a, b any) bool {
	return string(must(json.Marshal(a))) == string(must(json.Marshal(b)))
}

func TestRootOfARealmThatHoldsNothing(t *testing.T) {
	realm, err := NewRealm("empty", demoPath, Services{serviceA: answering(serviceA)}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := readRoot(t, mustCall(t, rootCallerOf(realm), "GET", "/", ""))
	if len(r.Services) != 0 || r.About == "" {
		t.Fatalf("answer %+v", r)
	}
}

func rootCallerOf(h http.Handler) caller {
	return func(method, path, body string) (answer, error) {
		w := do(h, method, path, body)
		return answer{w.Code, w.Body.Bytes(), w.Header()}, nil
	}
}

func TestADownServiceIsAnErrorEntryAndTheOthersAreDescribed(t *testing.T) {
	r := rootOf(t, Services{
		"a.A":    Upstream(serveUnix(t, describing("a.A", ""))),
		"down.D": Upstream(shortDir(t) + "/absent.sock"),
		"z.Z":    describing("z.Z", ""),
	}, nil)
	if got := r.names(); !slices.Equal(got, []string{"a.A", "down.D", "z.Z"}) {
		t.Fatalf("services %v", got)
	}
	r.wantUnavailable(t, "down.D")
	for _, name := range []string{"a.A", "z.Z"} {
		if _, ok := r.entry(t, name)["endpoints"]; !ok {
			t.Errorf("%s is not described: %v", name, r.entry(t, name))
		}
	}
}

func TestALyingDescriptionIsAnErrorEntryAndItsContentDoesNotAppear(t *testing.T) {
	const marker = "INJECTED"
	for name, body := range map[string]string{
		"another name":                          strings.Replace(description("x.Liar"), `"x.Liar"`, `"`+marker+`.Other"`, 1),
		"the name in another case":              strings.Replace(description("x.Liar"), `"x.Liar"`, `"x.liar"`, 1),
		"a repeated name":                       `{"service":"x.Liar","service":"` + marker + `.Other","description":"","endpoints":[]}`,
		"a name member in another case":         `{"service":"x.Liar","Service":"` + marker + `","description":"","endpoints":[]}`,
		"another top-level member":              `{"service":"x.Liar","description":"","endpoints":[],"about":"` + marker + `"}`,
		"a member of an endpoint":               strings.Replace(description("x.Liar"), `"name":"Call"`, `"name":"Call","x":"`+marker+`"`, 1),
		"an array":                              `[{"service":"x.Liar","description":"` + marker + `","endpoints":[]}]`,
		"a string":                              `"` + marker + `"`,
		"null":                                  `null`,
		"two objects":                           description("x.Liar") + `{"service":"` + marker + `"}`,
		"no endpoints":                          `{"service":"x.Liar","description":"` + marker + `"}`,
		"null endpoints":                        `{"service":"x.Liar","description":"` + marker + `","endpoints":null}`,
		"an input schema that is not an object": strings.Replace(description("x.Liar"), `"inputSchema":{"type":"object","additionalProperties":false}`, `"inputSchema":"`+marker+`"`, 1),
		"an input schema of another type":       strings.Replace(description("x.Liar"), `"inputSchema":{"type":"object",`, `"inputSchema":{"type":"`+marker+`",`, 1),
		"an endpoint name that is not a name":   strings.Replace(description("x.Liar"), `"name":"Call"`, `"name":"`+marker+`/../x"`, 1),
		"oversized":                             strings.Replace(padded("x.Liar", maxDescription+1), "aaa", marker, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(body, marker) && name != "the name in another case" && name != "null" {
				t.Fatalf("the body does not hold the marker")
			}
			r := rootOf(t, Services{
				"x.Liar": Upstream(serveUnix(t, describing("x.Liar", body))),
				"y.True": describing("y.True", ""),
			}, nil)
			if got := r.names(); !slices.Equal(got, []string{"x.Liar", "y.True"}) {
				t.Fatalf("services %v", got)
			}
			r.wantUnavailable(t, "x.Liar")
			if name == "oversized" && !strings.Contains(string(r.entry(t, "x.Liar")["error"]), "larger than") {
				t.Errorf("the error of an oversized description is %s", r.entry(t, "x.Liar")["error"])
			}
			raw := must(json.Marshal(r))
			if strings.Contains(string(raw), marker) || strings.Contains(string(raw), "x.liar") {
				t.Fatalf("the answer holds the service's content: %.300s", raw)
			}
		})
	}
	// A status other than 200 is not a description, even with one as its
	// body.
	r := rootOf(t, Services{"x.Liar": http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, description("x.Liar"))
	})}, nil)
	r.wantUnavailable(t, "x.Liar")
}

// padded returns a well-formed description of the named service that is n
// bytes long. The padding is in an example's input, which the Linker passes
// on.
func padded(name string, n int) string {
	body := strings.Replace(description(name), `"input":{}`, `"input":{"p":""}`, 1)
	return strings.Replace(body, `"p":""`, `"p":"`+strings.Repeat("a", n-len(body))+`"`, 1)
}

func TestADescriptionOfExactlyTheBoundIsAccepted(t *testing.T) {
	body := padded("x.Big", maxDescription)
	if len(body) != maxDescription {
		t.Fatalf("the body is %d bytes, want %d", len(body), maxDescription)
	}
	r := rootOf(t, Services{"x.Big": Upstream(serveUnix(t, describing("x.Big", body)))}, nil)
	if _, ok := r.entry(t, "x.Big")["endpoints"]; !ok {
		t.Fatalf("a description of %d bytes is refused: %s", len(body), r.entry(t, "x.Big")["error"])
	}
}

func TestASlowServiceIsAnErrorEntry(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	slow := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	start := time.Now()
	r := rootOf(t, Services{
		"slow.S": Upstream(serveUnix(t, slow)),
		"a.A":    describing("a.A", ""),
	}, func(m *Realm) { m.describeTimeout = 100 * time.Millisecond })
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("GET / took %v", d)
	}
	r.wantUnavailable(t, "slow.S")
	if _, ok := r.entry(t, "a.A")["endpoints"]; !ok {
		t.Fatalf("a.A is not described")
	}
}

func TestDescriptionsAreReadConcurrently(t *testing.T) {
	// Each service answers only once both have been asked, so a Linker that
	// asks one after the other times out on the first.
	var wg sync.WaitGroup
	wg.Add(2)
	both := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			wg.Done()
			wg.Wait()
			describing(name, "").ServeHTTP(w, r)
		})
	}
	r := rootOf(t, Services{"a.A": both("a.A"), "b.B": both("b.B")}, func(m *Realm) { m.describeTimeout = 2 * time.Second })
	for _, name := range []string{"a.A", "b.B"} {
		if _, ok := r.entry(t, name)["endpoints"]; !ok {
			t.Fatalf("%s is not described: %v", name, r.entry(t, name))
		}
	}
}

func TestRootIsBuiltForEachRequest(t *testing.T) {
	socket := shortDir(t) + "/late.sock"
	realm, err := NewRealm("demo", demoPath, Services{"late.L": Upstream(socket)}, []string{"late.L"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	root := rootCallerOf(realm)
	readRoot(t, mustCall(t, root, "GET", "/", "")).wantUnavailable(t, "late.L")
	serveAt(t, socket, describing("late.L", ""))
	r := readRoot(t, mustCall(t, root, "GET", "/", ""))
	if _, ok := r.entry(t, "late.L")["endpoints"]; !ok {
		t.Fatalf("a service that came back is not described: %v", r.entry(t, "late.L"))
	}
}

func TestRootAsksNoServiceThatTheRealmDoesNotHold(t *testing.T) {
	s := newStandIn(t)
	table := Services{
		readService:  Upstream(s.socket),
		writeService: Upstream(s.socket),
		"other.O":    Upstream(s.socket),
	}
	realm, err := NewRealm("demo", demoPath, table, []string{readService}, nil)
	if err != nil {
		t.Fatal(err)
	}
	r := readRoot(t, mustCall(t, socketCaller(serveRealm(t, realm)), "GET", "/", ""))
	if got := r.names(); !slices.Equal(got, []string{readService}) {
		t.Fatalf("services %v", got)
	}
	got := s.requests()
	if len(got) != 1 || got[0].Method != "GET" || got[0].Path != "/"+readService || got[0].Host != "sealab" || got[0].Body != "" {
		t.Fatalf("the upstream received %+v, want one GET /%s", got, readService)
	}
}

func TestTheRootDescribesTheLinkersOwnServiceWhenItHoldsIt(t *testing.T) {
	l, dir := newTestLinker(t, newFakeRunner(), nil)
	r := readRoot(t, mustCall(t, rootCaller(l), "GET", "/", ""))
	if got := r.names(); !slices.Equal(got, rootShows) {
		t.Fatalf("services %v, want %v", got, rootShows)
	}
	d := servicetest.Check(t, bareDescriptions(t, l.Root()), keyShown(RealmService))
	var got servicetest.Description
	if err := service.Decode(must(json.Marshal(r.entry(t, sysRealm))), &got); err != nil {
		t.Fatal(err)
	}
	// The entry names the path, and the description the path with no "/".
	got.Service = d.Service
	if !equalJSON(got, d) {
		t.Fatalf("the entry of %s is\n%+v\nwant\n%+v", sysRealm, got, d)
	}

	id := startTask(t, rootCaller(l), `["`+serviceA+`"]`)
	child := readRoot(t, mustCall(t, socketCaller(socketOf(dir, id)), "GET", "/", ""))
	if got := child.names(); !slices.Equal(got, []string{serviceA}) {
		t.Fatalf("the task's services %v, want only %s", got, serviceA)
	}
}

// Each of the system's services describes itself completely, and names no
// service but the system's: the contract names them, and none names a service
// of the Runner or of the host.
func TestTheSystemsServicesDescribeThemselvesCompletely(t *testing.T) {
	l, _ := newTestLinker(t, newFakeRunner(), nil)
	for _, svc := range []string{RealmService, TaskService, VolumeService} {
		d := servicetest.Check(t, bareDescriptions(t, l.Root()), keyShown(svc))
		all := d.Description
		for _, e := range d.Endpoints {
			if len(e.Examples) == 0 && e.Name != "Output" && e.Name != "Run" {
				t.Errorf("%s/%s has no example", svc, e.Name)
			}
			all += e.Description + string(e.InputSchema) + string(e.OutputSchema)
			for _, x := range e.Examples {
				all += string(x.Input) + string(x.Output)
			}
		}
		for _, other := range []string{readService, writeService, "sealab.runner", "sealab.linker", "Linker", "Runner"} {
			if strings.Contains(all, other) {
				t.Errorf("the description of %s names %s", svc, other)
			}
		}
	}
}

func required(t *testing.T, d servicetest.Description, endpoint string) []string {
	t.Helper()
	for _, e := range d.Endpoints {
		if e.Name == endpoint {
			var s struct{ Required []string }
			json.Unmarshal(e.InputSchema, &s)
			return s.Required
		}
	}
	t.Fatalf("no endpoint %s", endpoint)
	return nil
}
