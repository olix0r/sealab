package linker

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// bridgeProgram is the variable that names the program sealab-bridge. The tests
// that join two Linkers skip without it.
const bridgeProgram = "SEALAB_TEST_BRIDGE"

// bridge runs two bridges over the loopback: the one of the lender asks the Linker
// at the socket to, and the one of the borrower serves the socket from. It returns
// when they have a link.
func bridge(t *testing.T, from, to string) {
	t.Helper()
	bin := os.Getenv(bridgeProgram)
	if bin == "" {
		t.Skipf("%s names no sealab-bridge", bridgeProgram)
	}
	dir := shortDir(t)
	key := func(name string) (file, public string) {
		file = filepath.Join(dir, name)
		out, err := exec.Command(bin, "key", "--key", file).Output()
		if err != nil {
			t.Fatalf("the key of a bridge: %v", err)
		}
		return file, strings.TrimSpace(string(out))
	}
	lenderKey, lender := key("lender")
	borrowerKey, borrower := key("borrower")
	free, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := free.LocalAddr().(*net.UDPAddr).Port
	free.Close()
	up := make(chan struct{})
	start := func(linked chan<- struct{}, args ...string) {
		cmd := exec.Command(bin, args...)
		log, err := cmd.StderrPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		read := make(chan struct{})
		go func() {
			defer close(read)
			for lines := bufio.NewScanner(log); lines.Scan(); {
				if linked != nil && strings.Contains(lines.Text(), "link up") {
					close(linked)
					linked = nil
				}
			}
		}()
		t.Cleanup(func() {
			cmd.Process.Kill()
			<-read
			cmd.Wait()
		})
	}
	start(nil, "--key", lenderKey, "--peer", borrower, "--connect", to, "--addr", "127.0.0.1", "--port", strconv.Itoa(port))
	start(up, "--key", borrowerKey, "--peer", lender, "--serve", from, "--addr", "127.0.0.1", "--peer-addr", "127.0.0.1:"+strconv.Itoa(port))
	select {
	case <-up:
	case <-time.After(30 * time.Second):
		t.Fatal("no link between the bridges")
	}
}

// A task of one host calls a service of another through the Linker of each, two
// bridges, and a server of the library of services. The server sees the task of the
// lender's bridge as the caller. The borrower's realm lists what the lender's
// lends, and a name that it does not lend is not found.
func TestACallCrossesABridgeBetweenTwoLinkers(t *testing.T) {
	if os.Getenv(bridgeProgram) == "" {
		t.Skipf("%s names no sealab-bridge", bridgeProgram)
	}
	// The lender: the daemon of a/b serves inbox, and the realm us lends it as
	// /cider to the task of the bridge.
	lender := newServeFixture(t)
	lender.wired(t)
	type seen struct{ caller, path string }
	got := make(chan seen, 4)
	calls := service.Handler(service.Service{Name: "inbox", Description: "Holds letters.", Endpoints: []service.Endpoint{{
		Name: "Get", Description: "Gives a letter.",
		Call: service.Typed(func(context.Context, struct{}) (struct {
			Letter string `json:"letter"`
		}, error) {
			return struct {
				Letter string `json:"letter"`
			}{"hello"}, nil
		}),
	}}})
	srv := service.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			got <- seen{r.Header.Get(service.ScopeHeader), r.URL.Path}
		}
		calls.ServeHTTP(w, r)
	}))
	ln, end, err := service.ListenServed(lender.serveDir(t, lender.daemon), "inbox", srv)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); end() })
	newNamed(t, rootCaller(lender.l), `{"name":"us","bind":{"/cider":"./a/b/inbox","/sys/service":"/sys/service"}}`)
	lends := spawnIn(t, rootCaller(lender.l), `{"realm":"us","image":"img"}`)

	// The borrower: the daemon of a/b is the bridge, and serves inbox.
	borrower := newServeFixture(t)
	_, inB, _ := borrower.wired(t)
	bridge(t, filepath.Join(borrower.serveDir(t, borrower.daemon), "inbox.sock"), socketOf(lender.dir, lends))

	socket := socketOf(borrower.dir, inB)
	if a := askLines(t, socket, "/inbox/cider", "Get", "", "", `{}`); a.status != http.StatusOK || !strings.Contains(a.body, `"letter":"hello"`) {
		t.Fatalf("the call across the bridge answers %d %s", a.status, a.body)
	}
	if want := (seen{"/" + realmOfTask(t, lender.l, lends) + "/" + lends, "/inbox/Get"}); len(got) != 1 || <-got != want {
		t.Errorf("the server did not get one call as %v", want)
	}
	if a := askLines(t, socket, "/inbox/none", "Get", "", "", `{}`); a.status != http.StatusNotFound {
		t.Errorf("a name that the lender does not lend answers %d %s, want 404", a.status, a.body)
	}
	if a := mustCall(t, socketCaller(socket), "GET", "/inbox", ""); a.status != http.StatusOK || !strings.Contains(string(a.body), `"service":"/inbox/cider"`) {
		t.Errorf("the description of the bridge is %d %s, want the set with /inbox/cider", a.status, a.body)
	}
	if a := mustCall(t, socketCaller(socket), "GET", "/inbox/cider", ""); a.status != http.StatusOK || !strings.Contains(string(a.body), "Holds letters.") {
		t.Errorf("the description of the service across the bridge is %d %s", a.status, a.body)
	}
}

// A bind can lead below a server to an endpoint, and with TakesRest the call goes
// on below it: a server of the library serves the rest of the ask.
func TestABindBelowAnEndpointReachesAServerOfTheLibrary(t *testing.T) {
	f := newServeFixture(t)
	f.wired(t)
	srv := service.NewServer(service.Handler(service.Service{Name: "inbox", Description: "d", Endpoints: []service.Endpoint{{
		Name: "Get", Description: "d", TakesRest: true,
		Call: service.Stream(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "rest "+service.Rest(r.Context()))
		})),
	}}}))
	ln, end, err := service.ListenServed(f.serveDir(t, f.daemon), "inbox", srv)
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close(); end() })
	newNamed(t, rootCaller(f.l), `{"name":"us","bind":{"/get":"./a/b/inbox/Get"}}`)
	socket := socketOf(f.dir, spawnIn(t, rootCaller(f.l), `{"realm":"us","image":"img"}`))
	for _, c := range []struct{ name, endpoint, want string }{
		{"/get", "", "rest "}, {"/get", "a", "rest a"}, {"/get", "a/b", "rest a/b"}, {"/get/a", "b", "rest a/b"},
	} {
		if a := askLines(t, socket, c.name, c.endpoint, "", "", ""); a.status != http.StatusOK || a.body != c.want {
			t.Errorf("POST /%s at %s: %d %q, want %q", c.endpoint, c.name, a.status, a.body, c.want)
		}
	}
	sendAsk(t, socket, askHead("/get/a/../b")).wantRefusal(t, 400, "invalid_argument")
}
