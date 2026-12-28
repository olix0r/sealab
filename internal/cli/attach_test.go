package cli

import (
	"bufio"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/service"
)

// attachServer is a stand-in for a Linker whose description of the task
// service says attach. It serves Run by the handler run, and returns its
// socket.
func attachServer(t *testing.T, run func(w http.ResponseWriter, r *http.Request)) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "sl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "r.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := linker.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/sys/task" {
			io.WriteString(w, `{"service":"sys/task","protocol":"`+linker.TaskProtocol+`","attach":1,"description":"d","endpoints":[]}`)
			return
		}
		run(w, r)
	}), slog.New(slog.DiscardHandler))
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return sock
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

// A command asks for the connection when the description says attach: after
// the 101 it sends its input in frames, and it reads the frames of the answer.
// A status that names no task is of the task of the answer.
func TestTaskRunAsksForTheConnection(t *testing.T) {
	seen := make(chan []string, 1)
	sock := attachServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "sealab-frames")
		w.Header().Set(taskIDHeader, "t0000001")
		w.WriteHeader(http.StatusSwitchingProtocols)
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		input, _ := inputOf(brw)
		seen <- []string{r.Proto, r.Header.Get("Sealab-Attach"), string(body), input}
		service.WriteFrame(conn, service.FrameOutput, []byte("data\n"))
		service.WriteFrame(conn, service.FrameLog, []byte("note\n"))
		service.WriteFrame(conn, service.FrameStatus, []byte(`{"state":"failed","exit_code":3}`))
	})
	var out, errb syncBuffer
	code := Run([]string{"task", "run", "-i", "--realm", "daftpunk", "runs"}, strings.NewReader("fed\n"), &out, &errb, at(sock))
	if code != 3 || out.String() != "data\n" || errb.String() != "note\ntask t0000001 failed, exit 3\n" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out.String(), errb.String())
	}
	want := []string{"HTTP/1.1", "frames", `{"realm":"daftpunk","image":"runs"}` + "\n", "fed\n"}
	select {
	case got := <-seen:
		if !slices.Equal(got, want) {
			t.Errorf("the server saw %q, want %q", got, want)
		}
	default:
		t.Error("the server gave no connection")
	}
}

// A Linker that refuses the call that asks, as one that forwards it to a
// server does, gets the call of HTTP/2, with the input whole.
func TestTaskRunThatIsRefusedAsksAsBefore(t *testing.T) {
	var protos []string
	var body string
	sock := attachServer(t, func(w http.ResponseWriter, r *http.Request) {
		protos = append(protos, r.Proto)
		if r.ProtoMajor != 2 {
			service.WriteError(w, service.Errorf(service.InvalidArgument, "Run takes HTTP/2"))
			return
		}
		br := bufio.NewReader(r.Body)
		line, _ := br.ReadString('\n')
		rest, _ := io.ReadAll(br)
		body = line + string(rest)
		w.Header().Set(taskIDHeader, "t0000001")
		service.WriteFrame(w, service.FrameStatus, []byte(`{"id":"t0000001","state":"exited","exit_code":0}`))
	})
	var out, errb syncBuffer
	code := Run([]string{"task", "run", "-i", "--realm", "daftpunk", "runs"}, strings.NewReader("fed\n"), &out, &errb, at(sock))
	if code != 0 || errb.String() != "" || !slices.Equal(protos, []string{"HTTP/1.1", "HTTP/2.0"}) || !strings.HasSuffix(body, "}\nfed\n") {
		t.Errorf("exit %d, stderr %q, calls %q with %q", code, errb.String(), protos, body)
	}
}

// A connection that ends before a status is unavailable, as an answer is.
func TestTaskRunOfAConnectionWithoutAStatusIsUnavailable(t *testing.T) {
	sock := attachServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "sealab-frames")
		w.Header().Set(taskIDHeader, "t0000001")
		w.WriteHeader(http.StatusSwitchingProtocols)
		if conn, brw, err := http.NewResponseController(w).Hijack(); err == nil {
			// The input is read, so that the close resets nothing.
			inputOf(brw)
			conn.Close()
		}
	})
	var out, errb syncBuffer
	code := Run([]string{"task", "run", "--realm", "daftpunk", "runs"}, strings.NewReader(""), &out, &errb, at(sock))
	if code != 1 || !strings.Contains(errb.String(), "unavailable: the answer of task t0000001 ended before its status") {
		t.Errorf("exit %d, stderr %q", code, errb.String())
	}
}

// An interrupt closes the connection that the command asked for, and ends the
// command with canceled and 130, before the 101 and after it.
func TestTaskRunInterruptOfAnAskedCallIsCanceledWithStatus130(t *testing.T) {
	for _, tc := range []struct {
		name     string
		switched bool
		want     string
	}{
		{"before the 101", false, "sealab: canceled: the call was interrupted before the answer gave the task's id\n"},
		{"after the 101", true, "said\nsealab: canceled: the task t0000001 was interrupted, and it ends with its call\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			arrived := make(chan struct{})
			sock := attachServer(t, func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				if !tc.switched {
					close(arrived)
					<-r.Context().Done()
					return
				}
				w.Header().Set("Connection", "Upgrade")
				w.Header().Set("Upgrade", "sealab-frames")
				w.Header().Set(taskIDHeader, "t0000001")
				w.WriteHeader(http.StatusSwitchingProtocols)
				conn, brw, err := http.NewResponseController(w).Hijack()
				if err != nil {
					return
				}
				defer conn.Close()
				inputOf(brw)
				service.WriteFrame(conn, service.FrameLog, []byte("said\n"))
				close(arrived)
				io.Copy(io.Discard, brw)
			})
			f := &followRun{done: make(chan int, 1)}
			go func() {
				f.done <- Run([]string{"task", "run", "--realm", "daftpunk", "runs"}, strings.NewReader(""), &f.out, &f.errb, at(sock))
			}()
			<-arrived
			if tc.switched {
				// The command has read the 101 when it has printed the log.
				waitUntilCLI(t, func() bool { return f.errb.String() != "" })
			}
			if code := interrupt(t, f); code != 130 || f.errb.String() != tc.want {
				t.Errorf("exit %d, stderr %q, want %q", code, f.errb.String(), tc.want)
			}
		})
	}
}

// A refusal with a code other than invalid_argument is the answer: the command
// does not call again, which could start a second task.
func TestTaskRunMakesOneCallAtAnUnavailableAnswer(t *testing.T) {
	var protos []string
	sock := attachServer(t, func(w http.ResponseWriter, r *http.Request) {
		protos = append(protos, r.Proto)
		service.WriteError(w, service.Errorf(service.Unavailable, "the cap is reached"))
	})
	var out, errb syncBuffer
	code := Run([]string{"task", "run", "--realm", "daftpunk", "runs"}, strings.NewReader(""), &out, &errb, at(sock))
	if code != 1 || errb.String() != "sealab: unavailable: the cap is reached\n" || !slices.Equal(protos, []string{"HTTP/1.1"}) {
		t.Errorf("exit %d, stderr %q, calls %q", code, errb.String(), protos)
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
	sock := attachServer(t, func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Connection", "Upgrade")
		w.Header().Set("Upgrade", "sealab-frames")
		w.Header().Set(taskIDHeader, "t0000001")
		w.WriteHeader(http.StatusSwitchingProtocols)
		conn, brw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		input, err := inputOf(brw)
		seen <- read{input, err}
	})
	stdin := io.MultiReader(strings.NewReader("fed\n"), iotest.ErrReader(errors.New("torn")))
	var out, errb syncBuffer
	code := Run([]string{"task", "run", "-i", "--realm", "daftpunk", "runs"}, stdin, &out, &errb, at(sock))
	if got := <-seen; got.input != "fed\n" || got.err == nil {
		t.Errorf("the server read %q and the error %v, want %q and an error", got.input, got.err, "fed\n")
	}
	if code != 1 || !strings.Contains(errb.String(), "unavailable: the answer of task t0000001 ended before its status") {
		t.Errorf("exit %d, stderr %q", code, errb.String())
	}
}
