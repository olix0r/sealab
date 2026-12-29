package cli

import (
	"bufio"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient/connecttest"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/rex/rextest"
	"tangled.org/olix0r.net/sealab/service"
)

const connectTrace = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"

// connectRealm is a stand-in Linker of connect/v1 with discovery, the task
// service and demo.Echo.
func connectRealm(t *testing.T) *connecttest.Linker {
	t.Helper()
	l := connecttest.New(t)
	l.Discovery(answerRoot, map[string]string{
		"/demo.Echo": echoDescription(),
		"/sys/task":  `{"service":"/sys/task","protocol":"` + linker.TaskProtocol + `"}`,
		"/sys/realm": `{"service":"/sys/realm","protocol":"` + linker.RealmProtocol + `"}`,
	})
	l.Serve("/demo.Echo", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Say":
			io.WriteString(w, `{"said":"hi hi"}`)
		case "/Ping":
			io.WriteString(w, `{}`)
		}
	}))
	return l
}

// runConnect runs the command line at l.
func runConnect(l *connecttest.Linker, stdin string, args ...string) (code int, out, errb string) {
	var o, e syncBuffer
	code = Run(args, strings.NewReader(stdin), &o, &e, lookup(map[string]string{
		"SEALAB_SOCKET": l.Socket, service.TraceEnv: connectTrace,
	}))
	return code, o.String(), e.String()
}

// The service list is List of /sys/service, and a call asks for
// its service and sends its endpoint on the connection.
func TestTheServiceVerbsAskForTheService(t *testing.T) {
	l := connectRealm(t)
	code, out, errb := runConnect(l, "", "service", "list")
	if code != 0 || !strings.Contains(out, "demo.Echo") {
		t.Errorf("list: exit %d, %q %q", code, out, errb)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"service", "call", "demo.Echo/Say", "text=hi"}, "hi hi"},
		{[]string{"service", "call", "demo.Echo/Ping"}, "{}"},
	} {
		code, out, errb := runConnect(l, "", c.args...)
		if code != 0 || !strings.Contains(out, c.want) {
			t.Errorf("%v: exit %d, %q %q", c.args, code, out, errb)
		}
	}
	asks := l.Paths()
	if !slices.Contains(asks, "/demo.Echo") || !slices.Contains(asks, "/sys/service") {
		t.Errorf("asks %v", asks)
	}
	for _, a := range l.Asks() {
		if got := a.Header.Get(service.TraceHeader); got != connectTrace {
			t.Errorf("the ask for %s has Traceparent %q", a.Path, got)
		}
	}
}

// A schemaless call copies the answer as it arrives, over the connection: an
// endpoint without schemas, and task output.
func TestAStreamGoesOnTheConnection(t *testing.T) {
	l := connectRealm(t)
	l.Serve("/sys/task", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Output":
			if stream, _ := io.ReadAll(r.Body); strings.Contains(string(stream), "stdout") {
				io.WriteString(w, "the output\n")
			}
		case "/Show":
			io.WriteString(w, `{"id":"t1","state":"exited","exit_code":0}`)
		}
	}))
	code, out, errb := runConnect(l, "", "task", "output", "t1")
	if code != 0 || !strings.Contains(out, "the output") {
		t.Errorf("exit %d, %q %q", code, out, errb)
	}
}

func TestTaskRunAsksForRunAndCarriesFrames(t *testing.T) {
	l := connectRealm(t)
	got := make(chan string, 2)
	l.Frames("/sys/task/Run", "t0000001", func(start string, in io.Reader, out io.Writer) {
		got <- start
		var input []byte
		for {
			_, payload, err := service.ReadFrame(in)
			if err != nil || len(payload) == 0 {
				break
			}
			input = append(input, payload...)
		}
		got <- string(input)
		service.WriteFrame(out, service.FrameAlive, nil)
		service.WriteFrame(out, service.FrameOutput, []byte("out\n"))
		service.WriteFrame(out, service.FrameLog, []byte("log\n"))
		service.WriteFrame(out, service.FrameStatus, []byte(`{"state":"exited","exit_code":3}`))
	})
	code, out, errb := runConnect(l, "typed", "task", "run", "-i", "--realm", "daftpunk", "runs")
	if code != 3 || out != "out\n" || errb != "log\n" {
		t.Errorf("exit %d, %q %q", code, out, errb)
	}
	for _, want := range []string{`{"realm":"daftpunk","image":"runs"}` + "\n", "typed"} {
		select {
		case s := <-got:
			if s != want {
				t.Errorf("the server got %q, want %q", s, want)
			}
		default:
			t.Errorf("the server got no %q", want)
		}
	}
}

// A refusal of Run is the error of the command, also for a realm that holds no
// /sys/task.
func TestARefusedRunSaysWhy(t *testing.T) {
	l := connecttest.New(t)
	l.Discovery(`{"realm":{"name":"reef"},"services":[]}`, nil)
	l.Refuse("/sealab.task/Run", service.NotFound, "no name sealab.task")
	code, _, errb := runConnect(l, "", "task", "run", "--realm", "below", "runs")
	if code == 0 || !strings.Contains(errb, "realm reef does not hold /sys/task") {
		t.Errorf("exit %d, %q", code, errb)
	}
}

// A connection that ends with no status is a cut: the command reads the end
// with Show by the task's id, and does not succeed.
func TestACutRunReadsItsEndWithShow(t *testing.T) {
	l := connectRealm(t)
	l.Frames("/sys/task/Run", "t0000001", func(_ string, _ io.Reader, out io.Writer) {
		service.WriteFrame(out, service.FrameOutput, []byte("part"))
	})
	var asked string
	l.Serve("/sys/task", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked = r.URL.Path + " " + string(body)
		io.WriteString(w, `{"id":"t0000001","state":"exited","exit_code":0}`)
	}))
	code, out, errb := runConnect(l, "", "task", "run", "--realm", "daftpunk", "runs")
	if code == 0 || out != "part" || !strings.Contains(errb, "task t0000001 exited, exit 0") {
		t.Errorf("exit %d, %q %q", code, out, errb)
	}
	if asked != `/Show {"task":"t0000001"}` {
		t.Errorf("asked %q", asked)
	}
}

// A cut makes the tether signal the task, so the task can still run at the
// first Show: the command asks until the task has ended.
func TestACutRunWaitsForATaskThatStillRuns(t *testing.T) {
	quick(t)
	l := connectRealm(t)
	l.Frames("/sys/task/Run", "t0000001", func(string, io.Reader, io.Writer) {})
	var shows atomic.Int32
	l.Serve("/sys/task", "h2c", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if shows.Add(1) == 1 {
			io.WriteString(w, `{"id":"t0000001","state":"running"}`)
			return
		}
		io.WriteString(w, `{"id":"t0000001","state":"exited","exit_code":3}`)
	}))
	code, _, errb := runConnect(l, "", "task", "run", "--realm", "daftpunk", "runs")
	if code != 1 || !strings.Contains(errb, "task t0000001 exited, exit 3") || shows.Load() != 2 {
		t.Errorf("exit %d after %d calls of Show, %q", code, shows.Load(), errb)
	}
}

// The commands that are no verb of a noun ask too: sealab top,
// which reads its REALM before it shows a view, and the ask of sealab upgrade
// for the Linker's build.
func TestTopAndUpgradeAskForTheirServices(t *testing.T) {
	l := connectRealm(t)
	l.Serve("/sys/realm", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		service.WriteError(w, service.Errorf(service.NotFound, "the server knows no realm nosuch"))
	}))
	l.Serve("/sys/version", "h2c", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"version":"v9"}`)
	}))
	var out, errs syncBuffer
	Run([]string{"top", "--open", "tab", "nosuch"}, strings.NewReader(""), &out, &errs, lookup(map[string]string{
		"SEALAB_SOCKET": l.Socket, "PATH": rextest.New(t, "").Dir,
		"REX_BLOCK": testBlock,
	}))
	if !strings.Contains(errs.String(), "the server knows no realm") {
		t.Errorf("top: %q", errs.String())
	}
	b, err := askVersion(lookup(map[string]string{"SEALAB_SOCKET": l.Socket}))
	if err != nil || b.Version != "v9" {
		t.Errorf("askVersion: %+v %v", b, err)
	}
}

// An interrupt closes the connection of Run, and ends the
// command with canceled and 130, before the 101 and after it.
func TestTaskRunInterruptOfAnAskIsCanceledWithStatus130(t *testing.T) {
	for _, tc := range []struct {
		name     string
		switched bool
		want     string
	}{
		{"before the 101", false, "sealab: canceled: the call was interrupted before the answer gave the task's id\n"},
		{"after the 101", true, "said\nsealab: canceled: the task t0000001 was interrupted, and it ends with its call\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := connectRealm(t)
			arrived, ended := make(chan struct{}), make(chan struct{})
			if tc.switched {
				l.Frames("/sys/task/Run", "t0000001", func(_ string, in io.Reader, out io.Writer) {
					service.WriteFrame(out, service.FrameLog, []byte("said\n"))
					close(arrived)
					io.Copy(io.Discard, in)
					close(ended)
				})
			} else {
				l.Raw("/sys/task/Run", func(conn net.Conn, br *bufio.Reader) {
					close(arrived)
					io.Copy(io.Discard, br)
					conn.Close()
					close(ended)
				})
			}
			f := &followRun{done: make(chan int, 1)}
			go func() {
				f.done <- Run([]string{"task", "run", "--realm", "daftpunk", "runs"}, strings.NewReader(""), &f.out, &f.errb, lookup(map[string]string{
					"SEALAB_SOCKET": l.Socket,
				}))
			}()
			<-arrived
			if tc.switched {
				// The command has read the 101 when it has printed the log.
				waitUntilCLI(t, func() bool { return f.errb.String() != "" })
			}
			if code := interrupt(t, f); code != 130 || f.errb.String() != tc.want {
				t.Errorf("exit %d, stderr %q, want %q", code, f.errb.String(), tc.want)
			}
			select {
			case <-ended:
			case <-time.After(5 * time.Second):
				t.Error("the connection stays")
			}
		})
	}
}

// An ask for Run that gets no answer is an error of the socket, which the
// command names.
func TestARunWithNoAnswerToItsAskSaysSo(t *testing.T) {
	l := connectRealm(t)
	l.Raw("/sys/task/Run", func(conn net.Conn, _ *bufio.Reader) { conn.Close() })
	code, _, errb := runConnect(l, "", "task", "run", "--realm", "daftpunk", "runs")
	if code != 1 || !strings.Contains(errb, "unavailable") || !strings.Contains(errb, l.Socket) {
		t.Errorf("exit %d, %q", code, errb)
	}
}

// A status that names no task is of the task of the connection.
func TestTaskRunOfAStatusWithNoIDNamesTheTaskOfTheConnection(t *testing.T) {
	l := connectRealm(t)
	l.Frames("/sys/task/Run", "t0000001", func(_ string, in io.Reader, out io.Writer) {
		inputOf(in)
		service.WriteFrame(out, service.FrameStatus, []byte(`{"state":"failed","exit_code":3}`))
	})
	code, _, errb := runConnect(l, "", "task", "run", "--realm", "daftpunk", "runs")
	if code != 3 || errb != "task t0000001 failed, exit 3\n" {
		t.Errorf("exit %d, %q", code, errb)
	}
}

// A refusal of Run is the answer: the command does not ask again, which could
// start a second task.
func TestTaskRunAsksOnceAtAnUnavailableAnswer(t *testing.T) {
	l := connectRealm(t)
	l.Refuse("/sys/task/Run", service.Unavailable, "the cap is reached")
	code, _, errb := runConnect(l, "", "task", "run", "--realm", "daftpunk", "runs")
	runs := 0
	for _, path := range l.Paths() {
		if path == "/sys/task/Run" {
			runs++
		}
	}
	if code != 1 || errb != "sealab: unavailable: the cap is reached\n" || runs != 1 {
		t.Errorf("exit %d, stderr %q, %d asks of Run", code, errb, runs)
	}
}

// A read of standard input that fails closes the connection with no empty
// frame: the task does not take cut input for whole input.
func TestTaskRunWhoseInputFailsSendsNoEndOfInput(t *testing.T) {
	type read struct {
		input string
		err   error
	}
	seen := make(chan read, 1)
	l := connectRealm(t)
	l.Frames("/sys/task/Run", "t0000001", func(_ string, in io.Reader, _ io.Writer) {
		input, err := inputOf(in)
		seen <- read{input, err}
	})
	stdin := io.MultiReader(strings.NewReader("fed\n"), iotest.ErrReader(errors.New("torn")))
	var out, errb syncBuffer
	code := Run([]string{"task", "run", "-i", "--realm", "daftpunk", "runs"}, stdin, &out, &errb, at(l.Socket))
	if got := <-seen; got.input != "fed\n" || got.err == nil {
		t.Errorf("the server read %q and the error %v, want %q and an error", got.input, got.err, "fed\n")
	}
	if code != 1 || !strings.Contains(errb.String(), "unavailable: the answer of task t0000001 ended before its status") {
		t.Errorf("exit %d, stderr %q", code, errb.String())
	}
}

// inputOf reads frames of input up to the empty one.
func inputOf(r io.Reader) (string, error) {
	var got strings.Builder
	for {
		kind, payload, err := service.ReadFrame(r)
		if err != nil || kind != service.FrameInput {
			return got.String(), err
		}
		if len(payload) == 0 {
			return got.String(), nil
		}
		got.Write(payload)
	}
}
