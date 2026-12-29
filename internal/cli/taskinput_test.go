package cli

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// echoHost is runHost with a realm echoes whose image echo gives its input back
// as output.
func echoHost(t *testing.T) *testHost {
	t.Helper()
	h := runHost(t)
	h.runner.plan["localhost/echo:dev"] = memPlan{echo: true, exit: exitCode(0)}
	h.runner.plan["localhost/fails:dev"] = memPlan{echo: true, exit: exitCode(3)}
	h.must(t, "realm", "bind", "--image", "echo=localhost/echo:dev", "--image", "fails=localhost/fails:dev")
	h.must(t, "realm", "new", "echoes", "--bind", "/sys/service", "--bind", "/sealab.task", "--image", "echo", "--image", "fails")
	return h
}

// runInput runs the command at the root of h with stdin.
func runInput(h *testHost, stdin io.Reader, args ...string) (int, string, string) {
	var out, errb syncBuffer
	code := Run(args, stdin, &out, &errb, at(h.root))
	return code, out.String(), errb.String()
}

// -i and --stdin send the standard input to the task, also with --serve.
func TestTaskRunWithStdinSendsTheInput(t *testing.T) {
	h := echoHost(t)
	for _, flags := range [][]string{{"-i"}, {"--stdin"}, {"-i", "--serve", "attached"}} {
		args := append(append([]string{"task", "run", "--realm", "echoes"}, flags...), "echo")
		code, out, errb := runInput(h, strings.NewReader("from stdin\n"), args...)
		if code != 0 || out != "from stdin\n" || errb != "" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", flags, code, out, errb)
		}
	}
}

// unread fails the test when it is read.
type unread struct{ t *testing.T }

func (u unread) Read([]byte) (int, error) {
	u.t.Error("the command read its standard input")
	return 0, io.EOF
}

// Without -i the command reads no byte of its standard input, and the task's
// input is at its end.
func TestTaskRunWithoutStdinReadsNothing(t *testing.T) {
	h := echoHost(t)
	for _, flags := range [][]string{nil, {"--detach"}, {"--serve", "attached"}} {
		args := append(append([]string{"task", "run", "--realm", "echoes"}, flags...), "echo")
		code, out, errb := runInput(h, unread{t}, args...)
		if code != 0 || errb != "" {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", flags, code, out, errb)
		}
	}
}

// inputFile is a file that holds text, at offset.
func inputFile(t *testing.T, text string, offset int64) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	return f
}

const notSent = "sealab: standard input not sent to the task; -i sends it, without --detach\n"

// A file with bytes that nothing has read gets one line on standard error, and
// no other kind of input does. The file keeps its offset, and the status is the
// task's.
func TestTaskRunSaysThatItDidNotSendAFile(t *testing.T) {
	h := echoHost(t)
	pipe := func(t *testing.T) *os.File {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close(); w.Close() })
		if _, err := w.WriteString("line\n"); err != nil {
			t.Fatal(err)
		}
		return r
	}
	socket := func(t *testing.T) *os.File {
		fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
		if err != nil {
			t.Fatal(err)
		}
		a, b := os.NewFile(uintptr(fds[0]), "socket"), os.NewFile(uintptr(fds[1]), "peer")
		t.Cleanup(func() { a.Close(); b.Close() })
		return a
	}
	null := func(t *testing.T) *os.File {
		f, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	for _, c := range []struct {
		name  string
		input func(t *testing.T) *os.File
		says  bool
	}{
		{"a file at 0", func(t *testing.T) *os.File { return inputFile(t, "line\n", 0) }, true},
		{"an empty file", func(t *testing.T) *os.File { return inputFile(t, "", 0) }, false},
		{"a file past 0", func(t *testing.T) *os.File { return inputFile(t, "one\ntwo\n", 4) }, false},
		{"a pipe", pipe, false},
		{"a socket", socket, false},
		{"a device", null, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := c.input(t)
			before, _ := f.Seek(0, io.SeekCurrent)
			want := ""
			if c.says {
				want = notSent
			}
			code, out, errb := runInput(h, f, "task", "run", "--realm", "echoes", "fails")
			if code != 3 || out != "" || !strings.HasPrefix(errb, want+"task ") {
				t.Errorf("exit %d, stdout %q, stderr %q, want %q and the end line", code, out, errb, want)
			}
			code, _, errb = runInput(h, f, "task", "run", "--detach", "--json", "--realm", "echoes", "echo")
			if code != 0 || errb != want {
				t.Errorf("--detach --json: exit %d, stderr %q, want %q", code, errb, want)
			}
			if after, _ := f.Seek(0, io.SeekCurrent); after != before {
				t.Errorf("the offset went from %d to %d", before, after)
			}
		})
	}
}

// With -i the command says nothing of the file that it sends.
func TestTaskRunWithStdinSaysNothingOfAFile(t *testing.T) {
	h := echoHost(t)
	code, out, errb := runInput(h, inputFile(t, "line\n", 0), "task", "run", "-i", "--realm", "echoes", "echo")
	if code != 0 || out != "line\n" || errb != "" {
		t.Errorf("exit %d, stdout %q, stderr %q", code, out, errb)
	}
}

// --stdin with --detach is refused before any call.
func TestTaskRunRefusesStdinWithDetach(t *testing.T) {
	sock := unixListen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("the command called %s", r.URL.Path)
	}))
	for _, args := range [][]string{
		{"task", "run", "-i", "--detach", "runs"},
		{"task", "run", "--stdin", "-d", "--serve", "inbox", "--realm", "daftpunk", "runs"},
	} {
		var out, errb syncBuffer
		code := Run(args, unread{t}, &out, &errb, at(sock))
		if code != 2 || out.String() != "" || !strings.HasPrefix(errb.String(), "sealab: invalid_argument: --stdin goes without --detach: a detached task gets no input\n") {
			t.Errorf("%q: exit %d, stdout %q, stderr %q", args, code, out.String(), errb.String())
		}
	}
}

// The habits of other runtimes are refused with the flag to write, and -i is a
// flag of task run alone.
func TestTaskRunRefusesTheOtherSpellingsOfStdin(t *testing.T) {
	for _, c := range []struct {
		args []string
		says string
	}{
		{[]string{"task", "run", "--interactive", "base"}, `"--interactive" is not a flag of "sealab task run"; -i, --stdin sends standard input to the task, which gets no terminal`},
		{[]string{"task", "run", "-it", "base"}, `"-it" is not a flag of "sealab task run"; letters do not combine, and a task gets no terminal: -i, --stdin sends standard input`},
		{[]string{"task", "run", "-ti", "base"}, `"-ti" is not a flag of "sealab task run"; letters do not combine, and a task gets no terminal: -i, --stdin sends standard input`},
		{[]string{"task", "run", "-t", "base"}, `"-t" is not a flag of "sealab task run"`},
		{[]string{"task", "list", "-i"}, `"-i" is not a flag of "sealab task list"`},
		{[]string{"daemon", "new", "d", "-i", "base"}, `"-i" is not a flag of "sealab daemon new"`},
	} {
		code, _, errb := run(c.args...)
		if code != 2 || !strings.HasPrefix(errb, "sealab: invalid_argument: "+c.says+"\n") {
			t.Errorf("%q: exit %d, stderr %q", c.args, code, errb)
		}
	}
}
