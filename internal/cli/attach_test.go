package cli

import (
	"bufio"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
