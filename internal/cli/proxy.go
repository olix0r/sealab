package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"

	"tangled.org/olix0r.net/sealab/internal/inbox"
	"tangled.org/olix0r.net/sealab/internal/proxy"
	"tangled.org/olix0r.net/sealab/service"
)

// proxyUsage is the help of sealab-proxy. The binary answers to that name as
// it does to git-remote-sealab, and the command line of sealab names neither.
var proxyUsage = `usage: ` + proxy.Name + ` [--require KIND]... [--inbox] [--] COMMAND [ARG]...

Runs COMMAND in a task, with the addresses of the providers that the realm
holds. This is the entry point of an image that runs a program which needs
a provider's address: the image's own ENV lines give the program that address.

The proxy stays the container's first process. It runs COMMAND as a child with
the standard input, output and error of the task and the proxy's own
environment, as it is. It passes each stop on to COMMAND, and kills COMMAND 8
seconds after the first. While COMMAND runs, the proxy reaps every process that
COMMAND leaves. It ends when COMMAND ends. When COMMAND fails, the lines about
calls that failed go to standard error. Each such line is for one code of
sealab's own that the realm socket answered, and it comes once for each kind
and code.

At its start the proxy reads once what the realm holds: the set of models at
GET /model, or GET / when there is no set. It serves a local address for each
kind of provider that the realm holds. With the set, the realm's name of a kind
is the path /model/ and the name below. A call of one of the
provider's paths on that address becomes a call of the realm's name on the
realm socket. The kinds are:

` + kindsHelp() + `
The realm's name of a kind is the value of its variable, or the default when
the variable is not set. A variable that is empty is not set. A value that is
no valid name of a service ends the proxy before COMMAND starts. The proxy
finds each kind by its name. The name must also have the kind's protocol, a
check that only catches a name bound to a service of another API and grants
nothing. For each kind:

  required     the variable is set, or --require names the kind. The proxy
               ends before COMMAND starts, with one line, when it cannot serve
               the kind: the realm socket gives no answer, the name is absent
               or has another protocol, or the address cannot be made. The
               line says what the maker of the realm does.
  not required the variable is not set and --require does not name the kind.
               The proxy serves the kind when the default name is there with
               the protocol. Otherwise it says why on standard error in one
               line, except when the realm holds no default name, and COMMAND
               runs either way.

The entry point of the agent image, sealab-agent, requires the kind of its
harness, always: anthropic for claude, openai for codex and antigravity for agy.
When the realm socket gives no answer and no kind is required, no kind is
served, and COMMAND runs. An address that another proxy of the container serves
already, for the same kind and the same name of the realm, is left as it is:
that proxy serves it, and this proxy removes nothing of it. An address that a program holds that is no such proxy, or a proxy
of another name, is a failed listen: an error for a required kind, and a line
on standard error for any other.

With --inbox, and when the task has the directory ` + service.ServeDir + `, the proxy also
serves the inbox of the task before COMMAND starts: a served name, so that a
caller sends text to the task. Without that directory there is no inbox, and the
proxy says nothing of it. The name is the value of SEALAB_INBOX, or inbox when
the variable is not set or is empty. A value that is no name that a daemon may
serve ends the proxy before COMMAND starts, with one line. When the proxy
cannot make a socket of the inbox, it ends in the same way. The name speaks
` + inbox.Protocol + `. Its one endpoint, Send, takes
{"text": "..."} with 1 to 65536 bytes of text. The queue is in memory and holds
at most 64 messages.

The processes of the task read the queue at
  ` + proxy.DefaultDir + `/inbox.sock
with POST /Take, which takes {} or {"wait": SECONDS}, from 0 to 3600, and
removes the messages that it gives:
  {"messages": [{"from": "/a/b", "text": "...", "at": "2026-01-02T03:04:05Z"}]}
The proxy says on standard error, in one line each, how many messages it lost
in an answer that it could not write, and how many nobody read when it ends.

Exit status: that of COMMAND, or 128 and the number of the signal that ended
it. When the proxy ends before COMMAND starts, its own status comes first: 1
for an error, 2 for a misuse, 126 for a COMMAND that is found and cannot be
started, 127 for one that is not found, and 128 and the number of a stop that
came before COMMAND started.

Options:
  --require KIND   a kind that must be served: when it is not, the proxy ends
                   with the same line, before COMMAND starts
  --inbox          serve the inbox of the task
  --               what follows is COMMAND
`

func kindsHelp() string {
	var b strings.Builder
	for _, k := range proxy.Kinds {
		fmt.Fprintf(&b, "  %-10s protocol %s\n", k.Name, k.Protocol)
		for _, c := range k.Calls {
			call, endpoint := c.Path, c.Endpoint
			if c.Method != "" {
				call = c.Method + " " + call
			}
			if c.Part != "" {
				call += "ID"
				endpoint += " with the query " + c.Part + "=ID"
			}
			fmt.Fprintf(&b, "             call %s, endpoint %s\n", call, endpoint)
		}
		fmt.Fprintf(&b, "             variable %s, default name %s\n             address %s %s\n",
			k.ServiceVar(), k.DefaultService, k.Network, proxyAddress(k))
	}
	return b.String()
}

// proxyAddress is the address of a kind as the help says it.
func proxyAddress(k proxy.Kind) string {
	if k.Network == "unix" {
		return proxy.DefaultDir + "/" + k.Address
	}
	return k.Address
}

// ProxyMain runs the proxy, as the binary runs under the name sealab-proxy:
// args are the arguments after the name. It returns the exit status: the
// command's, 2 for a misuse, 126 for a command that cannot start, 127 for one
// that is not found, and 1 for an error of the proxy's own.
func ProxyMain(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv Getenv) int {
	var require []string
	var inbox bool
	rest := args
parse:
	for len(rest) > 0 {
		a := rest[0]
		switch {
		case isHelp(a):
			fmt.Fprint(stdout, proxyUsage)
			return 0
		case a == "--":
			rest = rest[1:]
			break parse
		case a == "--inbox":
			inbox = true
			rest = rest[1:]
		case a == "--require":
			if len(rest) < 2 {
				return proxyUsageError(stderr, "--require needs a kind")
			}
			require = append(require, rest[1])
			rest = rest[2:]
		case strings.HasPrefix(a, "--require="):
			require = append(require, strings.TrimPrefix(a, "--require="))
			rest = rest[1:]
		case strings.HasPrefix(a, "-"):
			return proxyUsageError(stderr, "unknown option "+a)
		default:
			break parse
		}
	}
	for _, k := range require {
		if _, ok := proxy.Lookup(k); !ok {
			return proxyUsageError(stderr, fmt.Sprintf("unknown kind %q", k))
		}
	}
	if len(rest) == 0 {
		return proxyUsageError(stderr, "no command")
	}
	out, ok1 := stdout.(*os.File)
	errOut, ok2 := stderr.(*os.File)
	if !ok1 || !ok2 {
		fmt.Fprintf(stderr, "%s: it needs files for its standard output and standard error\n", proxy.Name)
		return 1
	}
	in, _ := stdin.(*os.File)
	path, err := exec.LookPath(rest[0])
	if err != nil {
		// A command that is not found gives 127. One that is found and
		// is no executable (a file without the mode, a directory) gives 126.
		// The text of a task with a slash is a path to the system, so a
		// stat that fails on it finds no command: a part that is too long,
		// below a file, or below a directory that the user cannot read.
		// The error of a stat is a PathError. A directory and a missing
		// mode give a bare errno. The command may be the text of a task,
		// so each line holds its start alone, and the error without it.
		var statFailed *fs.PathError
		if errors.Is(err, exec.ErrNotFound) || errors.As(err, &statFailed) {
			fmt.Fprintf(stderr, "%s: the first argument, %.40q, is no program of the image: the first argument of a task names the program that it runs\n", proxy.Name, rest[0])
			return 127
		}
		fmt.Fprintf(stderr, "%s: cannot run %.40q: %v\n", proxy.Name, rest[0], errors.Unwrap(err))
		return 126
	}
	sock, err := socketPath(getenv)
	if err != nil {
		sock = containerSocket
	}
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(signals)
	status, err := proxy.Run(context.Background(), proxy.Config{
		Socket:  sock,
		Require: require,
		Inbox:   inbox,
		Path:    path,
		Args:    rest,
		Environ: os.Environ(),
		Stdin:   in,
		Stdout:  out,
		Stderr:  errOut,
		Signals: signals,
	})
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s\n", proxy.Name, oneLine(err.Error()))
	}
	return status
}

func proxyUsageError(stderr io.Writer, msg string) int {
	fmt.Fprintf(stderr, "%s: %s\n", proxy.Name, msg)
	return 2
}
