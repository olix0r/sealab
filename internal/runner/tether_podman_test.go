package runner

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// These tests start tasks that have tethers, with real units, podman and
// sealab-tether. The variable tetherProgram names sealab-tether on the host,
// and without it each test skips.
const tetherProgram = "SEALAB_TEST_TETHER"

// A tether that leads to nothing that a test asks for, and the start of the
// line that says that the end of the task's network ended the task.
const (
	quietTether = "out tcp to example.com:80"
	// The line of the unit of the network of an attached task goes on with a
	// result in parentheses, and the line of sealab-tether in the monitor's
	// seat with a comma.
	tetherEnded = "sealab: the network of this task ended"
)

// testProgram returns the program sealab-tether that SEALAB_TEST_TETHER names,
// which each task of a test on the host needs, for its unit or for its logger, and skips without
// one.
func testProgram(t *testing.T) string {
	t.Helper()
	program := os.Getenv(tetherProgram)
	if program == "" {
		t.Skipf("%s is not set", tetherProgram)
	}
	if !filepath.IsAbs(program) {
		t.Fatalf("%s=%q is not an absolute path", tetherProgram, program)
	}
	return program
}

// takes fails the test unless sealab-tether takes each text, so that a text of
// a test that is not of its language reads as that, and not as a fault of a
// task.
func (e *podmanEnv) takes(t *testing.T, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if out, err := exec.Command(e.podman, "unshare", e.r.SealabTether, "check", "--allow", text).CombinedOutput(); err != nil {
			t.Fatalf("sealab-tether refuses the text %q: %v: %s", text, err, out)
		}
	}
}

// assertTetherGone fails the test when anything of the task and of its tethers
// remains: what assertNothingLeft looks for, the unit of its network, the two
// loggers, and the files of its tethers and of the output.
func (e *podmanEnv) assertTetherGone(t *testing.T, id string, c container) {
	t.Helper()
	e.assertNothingLeft(t, id, c)
	deadline := time.Now().Add(20 * time.Second)
	for {
		listed, err := e.m.listed(testContext(t), e.names.tether(id), e.names.logger(id), e.names.tetherLogger(id))
		if err != nil {
			t.Fatal(err)
		}
		if len(listed) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("units of the tethers are still loaded: %+v", listed)
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, f := range []string{e.r.tetherPath(id), e.r.tetherPath(id) + tetherLock, filepath.Join(e.output, id), filepath.Join(e.output, id+logSuffix), filepath.Join(e.output, id+factsSuffix)} {
		if _, err := os.Lstat(f); !os.IsNotExist(err) {
			t.Errorf("the file %s of a removed task: %v", f, err)
		}
	}
}

// remove removes a task that has ended.
func (e *podmanEnv) remove(t *testing.T, id string) {
	t.Helper()
	call(t, e.h, "/"+WriteService+"/Remove", `{"id":"`+id+`"}`, &struct{}{})
}

// logAfterAWhile is the log of the task once its logger has had a second to
// take each line, so that a line that must not be there has had its time.
func (e *podmanEnv) logAfterAWhile(t *testing.T, id string) string {
	t.Helper()
	time.Sleep(time.Second)
	return string(e.streamOf(t, id, StreamStderr))
}

func (e *podmanEnv) logWith(t *testing.T, id, part string) string {
	t.Helper()
	got := string(e.errorUntil(t, id, func(got string) bool { return strings.Contains(got, part) }))
	if !strings.Contains(got, part) {
		t.Errorf("the log lacks %q: %q", part, got)
	}
	return got
}

func wantStatus(t *testing.T, task Task, state string, status int) {
	t.Helper()
	if task.State != state || task.ExitCode == nil || *task.ExitCode != status {
		t.Errorf("the task is %s, want %s with status %d", show(task), state, status)
	}
}

// The rows of sealab-tether's RFC 0002, "What the container must be", as the container
// reads them.
func TestTheContainerWithTethersIsWhatSealabTetherNeeds(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	e.takes(t, quietTether)
	id := e.newRun(t)
	script := `
		echo "net $(stat -Lc %i /proc/self/ns/net)"
		echo "ipc $(readlink /proc/self/ns/ipc)"
		echo "pid1 $(cat /proc/1/comm)"
		echo "uidmap $(tr -s ' ' < /proc/self/uid_map | tr '\n' ';')"
		echo "soft $(ulimit -Sn)"
		echo "hard $(ulimit -Hn)"
		sed 's/^/resolv /' /etc/resolv.conf
		sed 's/^/hosts /' /etc/hosts
		sleep 300`
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", script}, Tethers: []string{quietTether}})
	e.waitState(t, id, StateRunning, 30*time.Second)
	c := e.inspect(t, id)
	rows := map[string][]string{}
	deadline := time.Now().Add(10 * time.Second)
	for len(rows["hosts"]) == 0 && time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		rows = map[string][]string{}
		for line := range strings.Lines(string(e.outputOf(t, id))) {
			name, rest, _ := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
			rows[name] = append(rows[name], rest)
		}
	}
	one := func(t *testing.T, name string) string {
		t.Helper()
		if len(rows[name]) != 1 {
			t.Fatalf("the task said %q of %s", rows[name], name)
		}
		return rows[name][0]
	}
	// The namespace is mounted in podman's mount namespace alone.
	t.Run("the network is that of the tethers", func(t *testing.T) {
		if got, want := one(t, "net"), e.podmanOut(t, "unshare", "stat", "-Lc", "%i", e.r.tetherPath(id)); got != want {
			t.Errorf("the task's network namespace is %s, and that of its tethers %s", got, want)
		}
	})
	t.Run("the only resolver is sealab-tether's, with no search", func(t *testing.T) {
		var servers []string
		for _, line := range rows["resolv"] {
			f := strings.Fields(line)
			switch {
			case len(f) > 1 && f[0] == "nameserver":
				servers = append(servers, f[1])
			case len(f) > 1 && f[0] == "search" && f[1] != ".":
				t.Errorf("resolv.conf has %q", line)
			}
		}
		if !slices.Equal(servers, []string{tetherHost}) {
			t.Errorf("the task's resolvers are %q", servers)
		}
	})
	t.Run("the hosts file is not the host's", func(t *testing.T) {
		host, err := os.ReadFile("/etc/hosts")
		if err != nil {
			t.Fatal(err)
		}
		var named []string
		for _, line := range rows["hosts"] {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			if f[0] == tetherHost {
				named = append(named, f[1:]...)
			}
			if ip := net.ParseIP(f[0]); ip != nil && !ip.IsLoopback() && f[0] != tetherHost && strings.Contains(string(host), f[0]) {
				t.Errorf("the task's hosts has the host's line %q", line)
			}
		}
		for _, name := range []string{"host.sealab.internal", "host.rasta.internal"} {
			if !slices.Contains(named, name) {
				t.Errorf("no line names %s: %q", name, rows["hosts"])
			}
		}
	})
	t.Run("the processes are the task's own", func(t *testing.T) {
		if got := one(t, "pid1"); got != "sh" {
			t.Errorf("pid 1 is %q", got)
		}
	})
	t.Run("the IPC namespace is the task's own", func(t *testing.T) {
		host, err := os.Readlink("/proc/self/ns/ipc")
		if err != nil {
			t.Fatal(err)
		}
		if got := one(t, "ipc"); got == host {
			t.Errorf("the task has the host's IPC namespace %s", got)
		}
	})
	t.Run("the user namespace is podman's", func(t *testing.T) {
		var want []string
		for line := range strings.Lines(e.podmanOut(t, "unshare", "cat", "/proc/self/uid_map")) {
			want = append(want, strings.Join(strings.Fields(line), " "))
		}
		var got []string
		for _, line := range strings.Split(one(t, "uidmap"), ";") {
			if f := strings.Fields(line); len(f) > 0 {
				got = append(got, strings.Join(f, " "))
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("the task's uid_map is %q, and podman's %q", got, want)
		}
	})
	t.Run("the open descriptors are a quarter of sealab-tether's", func(t *testing.T) {
		want := strconv.Itoa(containerFiles)
		if soft, hard := one(t, "soft"), one(t, "hard"); soft != want || hard != want {
			t.Errorf("the limits are %s and %s, want %s", soft, hard, want)
		}
	})
	e.stop(t, id)
	e.assertTetherGone(t, id, c)
}

// An end of the task itself ends its network, and no line says that the network
// ended the task.
func TestATaskWithTethersThatExitsLeavesNothing(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	e.takes(t, quietTether)
	for status, state := range map[int]string{0: StateExited, 7: StateFailed} {
		id := e.newRun(t)
		e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", fmt.Sprintf("echo said >&2; exit %d", status)}, Tethers: []string{quietTether}})
		wantStatus(t, e.waitState(t, id, state, 30*time.Second), state, status)
		e.logWith(t, id, "said\n")
		if log := e.logAfterAWhile(t, id); strings.Contains(log, tetherEnded) {
			t.Errorf("status %d: the log is %q", status, log)
		}
		e.stop(t, id)
		e.assertTetherGone(t, id, container{})
	}
}

// A Stop of the task, and a Stop of the realm above it, end the task as they
// end one with no tether.
func TestAStopOfATaskWithTethersLeavesNothing(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	e.takes(t, quietTether)
	for _, ofRealm := range []bool{false, true} {
		id, scope, stopped := e.newRun(t), "/", ""
		stopped = id
		if ofRealm {
			stopped = e.newRun(t)
			call(t, e.h, "/"+WriteService+"/Make", `{"id":"`+stopped+`"}`, &struct{}{})
			scope = "/" + stopped
		}
		e.startIn(t, scope, StartInput{ID: id, Image: testImage, Args: []string{"sleep", "300"}, Tethers: []string{quietTether}})
		e.waitState(t, id, StateRunning, 30*time.Second)
		c := e.inspect(t, id)
		if !stopTask(t, e.h, "/", stopped) {
			t.Fatalf("the stop of %s is not done", stopped)
		}
		wantStatus(t, e.waitState(t, id, StateStopped, 30*time.Second), StateStopped, 137)
		if log := e.logAfterAWhile(t, id); strings.Contains(log, tetherEnded) {
			t.Errorf("of the realm %v: the log is %q", ofRealm, log)
		}
		e.remove(t, stopped)
		e.assertTetherGone(t, id, c)
		if ofRealm {
			e.assertNothingLeft(t, stopped, container{})
		}
	}
}

// A Remove of the realm above ends a task that has tethers, and removes
// the files of its tethers.
func TestARemoveOfARealmWithATaskWithTethersLeavesNothing(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	e.takes(t, quietTether)
	h, id := e.newRun(t), e.newRun(t)
	call(t, e.h, "/"+WriteService+"/Make", `{"id":"`+h+`"}`, &struct{}{})
	e.startIn(t, "/"+h, StartInput{ID: id, Image: testImage, Args: []string{"sleep", "300"}, Tethers: []string{quietTether}})
	e.waitState(t, id, StateRunning, 30*time.Second)
	c := e.inspect(t, id)
	e.remove(t, h)
	e.assertTetherGone(t, id, c)
	e.assertNothingLeft(t, h, container{})
}

// A task with a tether has its own status, and its file of the facts holds the
// line "ready" of the network, which is no part of the stream tether.
func TestATaskWithATetherExitsWithItsStatus(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	e.takes(t, quietTether)
	id := e.newRun(t)
	from := e.cursor(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", "exit 3"}, Tethers: []string{quietTether}})
	ev, _ := e.waitEnd(t, from, id)
	if ev.State != StateFailed || ev.ExitCode == nil || *ev.ExitCode != 3 {
		t.Errorf("the end is %s, want failed with status 3", showEvents([]Event{ev}))
	}
	if got, err := os.ReadFile(filepath.Join(e.output, id+factsSuffix)); err != nil || !strings.HasPrefix(string(got), "ready\n") {
		t.Errorf("the file of the facts holds %q (%v)", got, err)
	}
	if got := string(e.streamOf(t, id, StreamTether)); strings.HasPrefix(got, "ready\n") {
		t.Errorf("the stream tether is %q", got)
	}
	e.stop(t, id)
	e.assertTetherGone(t, id, container{})
}

// A kill of sealab-tether in the seat, or of the network that it started, while
// the task runs, fails the task for the reason tether, with no status. The
// unit keeps no process, and podman no record. A network that ends says so in
// the log.
func TestAKillOfTheTetherOrOfItsNetworkEndsTheTask(t *testing.T) {
	t.Parallel()
	systemctl, err := exec.LookPath("systemctl")
	if err != nil {
		t.Skip("systemctl is missing")
	}
	for name, network := range map[string]bool{"the main process": false, "the network": true} {
		t.Run(name, func(t *testing.T) {
			e := testPodman(t)
			e.takes(t, quietTether)
			id := e.newRun(t)
			from := e.cursor(t)
			e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sleep", "300"}, Tethers: []string{quietTether}})
			e.waitState(t, id, StateRunning, 30*time.Second)
			c := e.inspect(t, id)
			out, err := exec.Command(systemctl, "--user", "show", "--value", "--property=MainPID", e.unitName(t, id)).Output()
			if err != nil {
				t.Fatalf("systemctl show: %v", err)
			}
			victim, err := strconv.Atoi(strings.TrimSpace(string(out)))
			if err != nil || victim <= 0 {
				t.Fatalf("the unit's main pid is %q", out)
			}
			if network {
				// The children of the tether are the task's first process and
				// "sealab-tether up".
				main := victim
				victim = 0
				for pid := range e.processes(t, id) {
					stat, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
					_, after, _ := strings.Cut(string(stat), ") ")
					if f := strings.Fields(after); len(f) > 1 && f[1] == strconv.Itoa(main) && pid != c.PID {
						victim = pid
					}
				}
				if victim == 0 {
					t.Fatalf("the tether %d has no child beside the task: %v", main, e.processes(t, id))
				}
			}
			if err := syscall.Kill(victim, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			ev, _ := e.waitEnd(t, from, id)
			run, _ := e.get(t, id)
			if ev.State != StateFailed || ev.Reason != ReasonTether || ev.ExitCode != nil || run.Reason != ReasonTether || run.ExitCode != nil {
				t.Errorf("the event %s, and Get gives %s for %q, want failed for %q with no status", showEvents([]Event{ev}), show(run), run.Reason, ReasonTether)
			}
			if network {
				e.logWith(t, id, "sealab: the network of this task ended, so the task ends\n")
			}
			e.noProcessLeft(t, id)
			if err := exec.Command(e.podman, "container", "exists", "--", e.container(id)).Run(); !isExit(err, 1) {
				t.Errorf("podman keeps a record of the container: %v", err)
			}
			e.stop(t, id)
			e.assertTetherGone(t, id, c)
		})
	}
}

// portInUse holds a TCP port of the host, and returns the tether that claims
// it for a task and the line that says that it is in use.
func portInUse(t *testing.T) (tether, says string) {
	t.Helper()
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	port := l.Addr().(*net.TCPAddr).Port
	return fmt.Sprintf("in tcp %d from host", port), fmt.Sprintf("sealab-tether: port %d of the host (tcp) is in use", port)
}

// A network that does not start fails the start of the task, with the reason of
// sealab-tether in its log.
func TestATethersUnitThatDoesNotStartFailsItsTaskWithTheReason(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	port, inUse := portInUse(t)
	e.takes(t, port)
	for name, c := range map[string]struct {
		text, says string
	}{
		"a port in use":       {text: port, says: inUse},
		"a text of no tether": {text: "out nonsense", says: "sealab-tether"},
	} {
		t.Run(name, func(t *testing.T) {
			e := testPodman(t)
			id := e.newRun(t)
			e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"echo", "ran"}, Tethers: []string{c.text}})
			task := e.waitState(t, id, StateFailed, 30*time.Second)
			if task.ExitCode == nil || *task.ExitCode == 0 {
				t.Errorf("the task is %s", show(task))
			}
			e.logWith(t, id, c.says)
			if log := e.logAfterAWhile(t, id); strings.Contains(log, tetherEnded) {
				t.Errorf("the log is %q", log)
			}
			if out := e.outputOf(t, id); len(out) != 0 {
				t.Errorf("the task ran: %q", out)
			}
			e.stop(t, id)
			e.assertTetherGone(t, id, container{})
		})
	}
}

// StartForeground of a task whose network does not start gives the reason and
// ends.
func TestStartForegroundOfATethersUnitThatDoesNotStartEnds(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	port, inUse := portInUse(t)
	e.takes(t, port)
	id := e.newRun(t)
	sock := servicetest.Listen(t, e.h)
	resp := servicetest.Post(t, sock, "/", startForegroundPath, strings.NewReader(`{"id":"`+id+`","image":"`+testImage+`","tethers":["`+port+`"]}`))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("answer %d %s", resp.StatusCode, body)
	}
	// An answer that does not end is cut, so that the test ends.
	late := time.AfterFunc(time.Minute, func() { resp.Body.Close() })
	defer late.Stop()
	var log strings.Builder
	for {
		kind, payload := frame(t, resp)
		if kind == service.FrameLog {
			if payload == "" {
				break
			}
			log.WriteString(payload)
		}
	}
	if !strings.Contains(log.String(), inUse) {
		t.Errorf("the log lacks %q: %q", inUse, log.String())
	}
	e.stop(t, id)
	e.assertTetherGone(t, id, container{})
}

// needName skips a test on a host that cannot reach name.
func needName(t *testing.T, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp", name+":80")
	if err != nil {
		t.Skipf("the host has no route to %s: %v", name, err)
	}
	c.Close()
}

// reach asks each name for its page, $0 and then the others, and says for each
// whether an answer of HTTP came back.
const reach = `for name in "$0" "$@"; do
	if timeout 15 bash -c 'exec 3<>/dev/tcp/$0/80 && printf "HEAD / HTTP/1.0\r\nHost: %s\r\n\r\n" "$0" >&3 && head -n1 <&3 | grep -q ^HTTP/' "$name" 2>/dev/null
	then echo "$name reached"
	else echo "$name not reached"
	fi
done
sleep 5`

// Two tasks with tethers run at once, and each reaches the name that its
// tether leads to and not the other's. Each has its own facts.
func TestTwoTasksWithTethersEachReachTheirOwnName(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	names := []string{"example.com", "example.org"}
	ids := []string{e.newRun(t), e.newRun(t)}
	for _, name := range names {
		needName(t, name)
		e.takes(t, "out tcp to "+name+":80")
	}
	for i, id := range ids {
		e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", reach, names[i], names[1-i]}, Tethers: []string{"out tcp to " + names[i] + ":80"}})
	}
	for i, id := range ids {
		wantStatus(t, e.waitState(t, id, StateExited, time.Minute), StateExited, 0)
		if got, want := string(e.outputOf(t, id)), names[i]+" reached\n"+names[1-i]+" not reached\n"; got != want {
			t.Errorf("the task of %s said %q, want %q", names[i], got, want)
		}
		time.Sleep(time.Second)
		facts := string(e.streamOf(t, id, StreamTether))
		if facts == "" || strings.HasPrefix(facts, "ready\n") {
			t.Errorf("the facts of the task of %s are %q", names[i], facts)
		}
		e.stop(t, id)
		e.assertTetherGone(t, id, container{})
	}
}

// A task with the two rules of one tether reaches both places, and not a third.
// The Linker gives the Runner each rule as a text of its own.
func TestATaskWithTwoRulesReachesBothPlacesAndNoThird(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	names := []string{"example.com", "example.org", "example.net"}
	for _, name := range names {
		needName(t, name)
	}
	rules := []string{"out tcp to example.com:80", "out tcp to example.org:80"}
	e.takes(t, rules...)
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: append([]string{"sh", "-c", reach}, names...), Tethers: rules})
	wantStatus(t, e.waitState(t, id, StateExited, time.Minute), StateExited, 0)
	if got, want := string(e.outputOf(t, id)), "example.com reached\nexample.org reached\nexample.net not reached\n"; got != want {
		t.Errorf("the task said %q, want %q", got, want)
	}
	e.stop(t, id)
	e.assertTetherGone(t, id, container{})
}

// A Runner that starts while a task with tethers runs leaves the task and its
// network as they are, and sees the task's end.
func TestARunnerThatStartsLeavesATaskWithTethersAndSeesItsEnd(t *testing.T) {
	t.Parallel()
	e := testPodman(t)
	e.takes(t, quietTether)
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", "sleep 8; exit 7"}, Tethers: []string{quietTether}})
	e.waitState(t, id, StateRunning, 30*time.Second)
	c := e.inspect(t, id)
	e.stopWatch()

	old := e.r
	r := &Runner{Manager: old.Manager, Podman: old.Podman, SealabTether: old.SealabTether, Realms: old.Realms, Watcher: old.Watcher, Output: old.Output,
		SystemdCat: old.SystemdCat, names: old.names}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Watch(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	e.h, e.r = service.Handler(r.Services()...), r
	from := e.cursor(t)
	if _, err := e.podmanOutput("unshare", "stat", e.r.tetherPath(id)); err != nil {
		t.Errorf("the file of the tethers is gone: %v", err)
	}
	ev, _ := e.waitEnd(t, from, id)
	if ev.State != StateFailed || ev.ExitCode == nil || *ev.ExitCode != 7 {
		t.Errorf("the end is %s, want failed with status 7", showEvents([]Event{ev}))
	}
	e.stop(t, id)
	e.assertTetherGone(t, id, c)
}

func (e *podmanEnv) podmanOutput(args ...string) ([]byte, error) {
	return exec.Command(e.podman, args...).Output()
}

// A task with a part of a volume runs podman run inside podman unshare, and
// finds its network there.
func TestATaskWithAPartOfAVolumeHasTethers(t *testing.T) {
	if !unshared(t) {
		return
	}
	e := testPodman(t)
	e.takes(t, quietTether)
	label, dir := partVolume(t, e)
	if err := os.MkdirAll(filepath.Join(dir, "d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "d", "f"), []byte("here\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	id := e.newRun(t)
	e.start(t, StartInput{ID: id, Image: testImage, Args: []string{"sh", "-c", "cat /vol/p/f; ls /sys/class/net | wc -l"},
		Volumes: []Volume{{Name: label, Path: "/vol/p", Part: "d"}}, Tethers: []string{quietTether}})
	wantStatus(t, e.waitState(t, id, StateExited, 30*time.Second), StateExited, 0)
	if out := string(e.outputOf(t, id)); !strings.HasPrefix(out, "here\n") || out == "here\n1\n" {
		t.Errorf("the task said %q, want the file and more than the loopback", out)
	}
	e.stop(t, id)
	e.assertTetherGone(t, id, container{})
}
