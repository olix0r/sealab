package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/find"
	"tangled.org/olix0r.net/sealab/internal/linker"
	"tangled.org/olix0r.net/sealab/internal/printable"
	"tangled.org/olix0r.net/sealab/internal/runner"
	"tangled.org/olix0r.net/sealab/service"
)

// The verbs of task call /sys/task: Run, Spawn, List, Show, Wait,
// Output, Stop and Remove.

func taskVerbs() []*verb {
	argsHint := "the task's own arguments go after --"
	bindHint := "a task holds the names of its realm, which \"sealab realm bind\" adds"
	limitHint := "the realm of a task sets its limits, at \"sealab realm new\""
	waitHint := "\"sealab task run\" waits for its task, and --detach starts the task and returns"
	lettersHint := "letters do not combine, and a task gets no terminal: -i, --stdin sends standard input"
	return []*verb{
		{command{noun: "task", verb: "run",
			flags: map[string]kind{"detach": boolFlag, "label": valueFlag, "network": valueFlag, "device": multiFlag, "env": multiFlag, "workdir": valueFlag, "serve": multiFlag, "local": boolFlag, "stdin": boolFlag},
			hints: map[string]string{
				"image": "IMAGE is an argument", "args": argsHint, "arg": argsHint,
				"services": bindHint, "service": bindHint, "bind": bindHint,
				"memory": limitHint, "processes": limitHint, "memory-max": limitHint,
				"for":         "--for is a flag of \"sealab task wait\"",
				"wait":        waitHint,
				"foreground":  waitHint,
				"interactive": "-i, --stdin sends standard input to the task, which gets no terminal",
				"it":          lettersHint,
				"ti":          lettersHint,
			}}, taskRunHelp, taskRun},
		{command{noun: "task", verb: "list", flags: map[string]kind{"follow": boolFlag}}, taskListHelp, taskList},
		{command{noun: "task", verb: "show"}, taskShowHelp, taskShow},
		{command{noun: "task", verb: "wait", flags: map[string]kind{"for": valueFlag, "output": boolFlag}}, taskWaitHelp, taskWait},
		{command{noun: "task", verb: "output", flags: map[string]kind{"follow": boolFlag, "tether": boolFlag}}, taskOutputHelp, taskOutput},
		{command{noun: "task", verb: "stop"}, taskStopHelp, taskStop},
		{command{noun: "task", verb: "remove"}, taskRemoveHelp, taskRemove},
	}
}

// taskOut is a task as /sys/task answers it.
type taskOut struct {
	ID            string    `json:"id"`
	Below         string    `json:"below"`
	Label         string    `json:"label"`
	Daemon        string    `json:"daemon"`
	Realm         string    `json:"realm"`
	Image         string    `json:"image"`
	Word          string    `json:"word"`
	Network       string    `json:"network"`
	Devices       []string  `json:"devices"`
	State         string    `json:"state"`
	ExitCode      *int      `json:"exit_code"`
	Reason        string    `json:"reason"`
	StartedAt     time.Time `json:"started_at"`
	TraceID       string    `json:"trace_id"`
	EndedAt       time.Time `json:"ended_at"`
	OutputKept    int64     `json:"output_kept"`
	OutputDropped int64     `json:"output_dropped"`
	MemoryBytes   *uint64   `json:"memory_bytes"`
	CPUUsec       *uint64   `json:"cpu_usec"`
	// Only Show gives the next six.
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	Workdir string            `json:"workdir"`
	Serve   []string          `json:"serve"`
	Local   bool              `json:"local"`
	Tethers []tetherOut       `json:"tethers"`
	// isDaemon says that the row is a daemon's, which treeOf puts in a tree of
	// tasks, and note is what the daemon's row has in the place of a log line.
	isDaemon bool
	note     string
}

// imageCell is the image of a task as a cell: WORD=FULL NAME, and the full name
// alone for a task in the record of an earlier Linker, which has no word.
func (t *taskOut) imageCell() string {
	if t.Word == "" {
		return t.Image
	}
	return t.Word + "=" + t.Image
}

// imageWord is the image of a task as a cell of a list: its word, and the full
// name alone for a task that has no word.
func (t *taskOut) imageWord() string {
	if t.Word == "" {
		return t.Image
	}
	return t.Word
}

func (t *taskOut) ended() bool {
	return !t.isDaemon && (t.State == "exited" || t.State == "failed" || t.State == "stopped")
}

// status is the exit status of a task as a cell: the number, or "-".
func (t *taskOut) status() string {
	if t.ExitCode == nil {
		return "-"
	}
	return strconv.Itoa(*t.ExitCode)
}

// exit is the exit status of "task wait" and "task run" for a task that
// ended: its own exit status, as a shell reduces it, or 1 when it has none.
func (t *taskOut) exit() int {
	switch {
	case t.ExitCode != nil:
		return (*t.ExitCode%256 + 256) % 256
	case t.State == "exited":
		return 0
	}
	return 1
}

// line is the line of a task's end: its id, its state and its exit status.
func (t *taskOut) line() string {
	s := "task " + t.ID + " " + t.State
	if t.ExitCode != nil {
		s += fmt.Sprintf(", exit %d", *t.ExitCode)
	}
	return s
}

// exitOf returns the error that ends the command with the status of a task
// that ended, or nil for 0.
func exitOf(t *taskOut) error {
	if n := t.exit(); n != 0 {
		return &exitError{code: n}
	}
	return nil
}

// cutLine says that the Runner cut the task's standard output.
func (t *taskOut) cutLine() string {
	return fmt.Sprintf("sealab: task %s: standard output cut, %d of %d bytes kept",
		t.ID, t.OutputKept, t.OutputKept+t.OutputDropped)
}

// taskRef returns the one argument TASK of a verb, and the body that names
// it: the member task, and the member realm from --realm.
func taskRef(cmd *command, a *args) (string, map[string]string, error) {
	if err := cmd.oneArg(a, "TASK"); err != nil {
		return "", nil, err
	}
	return a.pos[0], a.body("task", a.pos[0]), nil
}

// taskIn returns the task that body names, as a message names it: the TASK,
// and its realm when body names a realm. On the host a label names a task only
// in the realm of --realm.
func taskIn(body map[string]string) string {
	if body["realm"] == "" {
		return body["task"]
	}
	return body["task"] + " in realm " + body["realm"]
}

// with returns the members of body, and the member name with value.
func with(body map[string]string, name string, value any) map[string]any {
	out := map[string]any{name: value}
	for k, v := range body {
		out[k] = v
	}
	return out
}

// noTask reports that the lookup did not find the task under the supplied
// reference. On the host, a label with no --realm names no task, and the refusal
// says so. In a realm, the refusal names a realm below where the caller ran a
// task of that label.
func (c *client) noTask(err error, body map[string]string) error {
	if !isCode(err, "not_found") {
		return err
	}
	var ce *cliError
	if errors.As(err, &ce) {
		// The realm lacks /sys/task.
		return err
	}
	ref := body["task"]
	if body["realm"] == "" && runner.ValidNamePart(ref) {
		if r, rerr := c.here(); rerr == nil && r.Realm == nil {
			// An id can have the form of a label too.
			return failf("not_found",
				"cannot resolve %s on the host; a label needs --realm", ref)
		}
	}
	if body["realm"] != "" {
		// The Linker says after the task why a name is not one.
		why := ""
		var answer *apiError
		if errors.As(err, &answer) {
			if _, after, ok := strings.Cut(answer.Message, "task "+ref+" not found"); ok {
				why = after
			}
		}
		return failf("not_found", "task %s not found in realm %s%s", ref, body["realm"], why)
	}
	if runner.ValidNamePart(ref) {
		if r, rerr := c.here(); rerr == nil && r.Realm != nil {
			// A label without --realm names a task that the caller ran
			// without --realm: the caller may mean one in a realm below.
			var out struct {
				Tasks []taskOut `json:"tasks"`
			}
			if _, lerr := c.call(taskService, "List", map[string]string{}, &out); lerr == nil {
				for _, t := range out.Tasks {
					if t.Label == ref && t.Realm != "" && t.Below == "" {
						return failf("not_found",
							"task %[1]s not found; realm %[2]s has a task %[1]s: add --realm %[2]s", ref, t.Realm)
					}
				}
			}
		}
	}
	return failf("not_found", "task %s not found", ref)
}

var pairPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*=`)

// runImage checks the positions of "task run": one IMAGE, and nothing that
// reads as a pair or as a program's argument.
func runImage(a *args) (string, error) {
	if len(a.pos) == 0 {
		return "", usagef("\"sealab task run\" needs IMAGE")
	}
	for _, p := range a.pos {
		if !pairPattern.MatchString(p) {
			continue
		}
		return "", usagef("%q is no argument of \"sealab task run\"; a variable goes in --env", p)
	}
	if len(a.pos) > 1 {
		return "", usagef("%q comes after IMAGE; the task's own arguments go after --", a.pos[1])
	}
	return a.pos[0], nil
}

// envs reads the values of --env: KEY=VALUE, each KEY once. It returns nil
// for none.
func envs(values []string) (map[string]string, error) {
	var env map[string]string
	for _, e := range values {
		k, v, ok := strings.Cut(e, "=")
		if !ok || k == "" {
			return nil, usagef("--env %q is not KEY=VALUE", e)
		}
		if _, dup := env[k]; dup {
			return nil, usagef("--env gives %s twice", k)
		}
		if env == nil {
			env = map[string]string{}
		}
		env[k] = v
	}
	return env, nil
}

// startGrace is how long a Spawn may still answer after an interrupt, so that
// the command can name the task that it started.
const startGrace = 30 * time.Second

func taskRun(c *client, a *args) error {
	image, err := runImage(a)
	if err != nil {
		return err
	}
	env, err := envs(a.multi["env"])
	if err != nil {
		return err
	}
	detach := a.bools["detach"]
	stdin := a.bools["stdin"]
	if stdin && detach {
		return usagef("--stdin goes without --detach: a detached task gets no input")
	}
	if !detach && c.json {
		return usagef("--json goes with --detach: without it the task's standard output is the answer")
	}
	if len(a.multi["serve"]) > 0 && a.realm == "" {
		return usagef("--serve goes with --realm: only the maker of a realm starts a task there that serves names")
	}
	if a.bools["local"] && len(a.multi["serve"]) == 0 {
		return usagef("--local goes with --serve")
	}
	if a.realm == "" {
		r, err := c.here()
		if err != nil {
			return err
		}
		if r.Realm == nil {
			return c.runNeedsRealm()
		}
	}
	in := struct {
		Realm   string            `json:"realm,omitempty"`
		Label   string            `json:"label,omitempty"`
		Image   string            `json:"image"`
		Args    []string          `json:"args,omitempty"`
		Network string            `json:"network,omitempty"`
		Devices []string          `json:"devices,omitempty"`
		Env     map[string]string `json:"env,omitempty"`
		Workdir string            `json:"workdir,omitempty"`
		Serve   []string          `json:"serve,omitempty"`
		Local   bool              `json:"local,omitempty"`
	}{a.realm, a.vals["label"], image, a.rest, a.vals["network"], a.multi["device"], env, a.vals["workdir"], a.multi["serve"], a.bools["local"]}
	if !stdin && unsent(c.stdin) {
		fmt.Fprintln(c.stderr, "sealab: standard input not sent to the task; -i sends it, without --detach")
	}
	if !detach {
		var input io.Reader
		if stdin {
			input = c.stdin
		}
		return c.run(in, input)
	}
	// The start goes on for startGrace after an interrupt, so that the
	// command can say which task started.
	runCtx, cancel := context.WithCancel(context.WithoutCancel(c.ctx))
	defer cancel()
	stopAfter := context.AfterFunc(c.ctx, func() { time.AfterFunc(startGrace, cancel) })
	defer stopAfter()
	starter := *c
	starter.ctx = runCtx
	var out struct {
		ID string `json:"id"`
	}
	answer, err := starter.call(taskService, "Spawn", in, &out)
	if err != nil {
		return err
	}
	if out.ID == "" {
		return failf("internal", "the answer of Spawn has no id")
	}
	if c.json {
		return c.write(printRaw(c.stdout, answer))
	}
	return c.write(printRaw(c.stdout, []byte(out.ID)))
}

// unsent reports whether stdin is a file with bytes that nothing has read, as
// "< FILE" gives it. It reads no byte: it asks for the size and the offset.
//
// A pipe is no such file, with or without bytes in it: the pipe that a caller
// means for the task looks the same as the one that a shell reads its script
// from, so a line for a pipe is often wrong. Do not add it.
func unsent(stdin io.Reader) bool {
	f, ok := stdin.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return false
	}
	at, err := f.Seek(0, io.SeekCurrent)
	return err == nil && at == 0
}

// run calls Run with in. With the switch of connect/v1 it asks for Run (see
// connectRun). Without it, it asks for the connection when the description of
// the task service says attach (see attachRun), and else calls on HTTP/2 by
// prior knowledge: the body is the object and then input, which is nil for a
// task with no input. The answer is frames (see frames). An error before the
// head means that no task ran.
func (c *client) run(in any, input io.Reader) error {
	sock, err := c.socket()
	if err != nil {
		return err
	}
	line, err := json.Marshal(in)
	if err != nil {
		return err
	}
	line = append(line, '\n')
	// The request has its own context. Closing the answer waits for the
	// writer of the request body, which can wait on standard input: only the
	// end of the request's context frees it.
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	tasks, err := c.system(taskService)
	if err != nil {
		if c.ctx.Err() != nil {
			return runInterrupted()
		}
		return err
	}
	path := find.URL(tasks, "Run")
	if connect := connectclient.From(c.ctx, sock); connect != nil {
		return c.connectRun(ctx, connect, sock, path, tasks, line, input)
	}
	if find.From(c.ctx, c.cache).Attaches(find.Task) {
		if refused, err := c.attachRun(ctx, sock, path, tasks, line, input); !refused {
			return err
		}
	}
	body := io.Reader(bytes.NewReader(line))
	if input != nil {
		body = io.MultiReader(body, input)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sealab"+path, body)
	if err != nil {
		return err
	}
	sendTraceParent(req)
	// The input has no length: the body goes out in parts.
	req.ContentLength = -1
	resp, err := newRunClient(sock).Do(req)
	if err != nil {
		if c.ctx.Err() != nil {
			return runInterrupted()
		}
		return unreachable(sock, err)
	}
	// A cancel alone does not end the call: the answer's body closes. The
	// cancel comes first, so that the close does not wait on the input.
	defer func() {
		cancel()
		resp.Body.Close()
	}()
	if resp.StatusCode != http.StatusOK {
		return c.runRefused(tasks, resp)
	}
	return c.frames(resp.Header.Get(taskIDHeader), framesOf(resp.Body))
}

// runInterrupted is the error of a Run that was interrupted before the answer
// gave the task's id.
func runInterrupted() error {
	return &cliError{code: "canceled", exit: 130, msg: "the call was interrupted before the answer gave the task's id"}
}

// runRefused is the error of an answer of Run that started no task, as for an error
// of Spawn.
func (c *client) runRefused(tasks string, resp *http.Response) error {
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorPeek))
	e := error(errorOf(answer))
	if e == nil {
		e = failf("internal", "%s/Run answered status %d", tasks, resp.StatusCode)
	}
	return c.lacking(tasks, e)
}

// lacking is e, or for a not_found the refusal of a realm that does not hold
// the task service tasks.
func (c *client) lacking(tasks string, e error) error {
	if isCode(e, "not_found") {
		if lack := c.lacks(tasks); lack != nil {
			return lack
		}
	}
	return e
}

// attachRun calls Run and asks for the connection: an HTTP/1.1 request whose
// body is line alone. After the 101 the connection carries frames both ways:
// the input goes out in frames of input, and the answer comes as frames. The
// call ends the task when the connection ends. attachRun reports refused when
// the answer is invalid_argument, as from a Linker that forwards the call to a
// server: no task ran, and no byte of input was read.
func (c *client) attachRun(ctx context.Context, sock, path, tasks string, line []byte, input io.Reader) (refused bool, _ error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", sock)
	if err != nil {
		if c.ctx.Err() != nil {
			return false, runInterrupted()
		}
		return false, unreachable(sock, err)
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://sealab"+path, bytes.NewReader(line))
	if err != nil {
		return false, err
	}
	sendTraceParent(req)
	req.Header.Set("Sealab-Attach", "frames")
	br := bufio.NewReader(conn)
	err = req.Write(conn)
	var resp *http.Response
	if err == nil {
		resp, err = http.ReadResponse(br, req)
	}
	if err != nil {
		if c.ctx.Err() != nil {
			return false, runInterrupted()
		}
		return false, unreachable(sock, err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		err := c.runRefused(tasks, resp)
		return isCode(err, "invalid_argument"), err
	}
	go connectclient.SendInput(conn, input)
	return false, c.frames(resp.Header.Get(taskIDHeader), framesOf(br))
}

// connectRun calls Run on a connection of connect/v1: line is the start object
// with its newline, and the connection then carries the frames both ways. The
// call ends the task when the connection ends. A connection that ends with no
// status is a cut, and Show says how the task ended.
func (c *client) connectRun(ctx context.Context, connect *connectclient.Client, sock, path, tasks string, line []byte, input io.Reader) error {
	run, err := connect.Run(ctx, path, line)
	var refused *connectclient.Refusal
	switch {
	case err != nil && c.ctx.Err() != nil:
		return runInterrupted()
	case errors.As(err, &refused):
		_, body := service.EncodeError(refused.Err)
		return c.lacking(tasks, errorOf(body))
	case err != nil:
		return unreachable(sock, err)
	}
	defer run.Close()
	go run.SendInput(input)
	cut := false
	err = c.frames(run.ID, func() (byte, []byte, error) {
		kind, payload, err := run.Next()
		cut = err != nil
		return kind, payload, err
	})
	if cut && c.ctx.Err() == nil {
		return c.cutRun(run.ID, err)
	}
	return err
}

// cutRun is the error of a Run of the task id that was cut: cause, and the end
// of the task that Show gives. The leave of its client ends a task within
// startGrace, so cutRun asks that long. The command does not succeed: output
// of the task can be lost.
func (c *client) cutRun(id string, cause error) error {
	deadline := time.Now().Add(startGrace)
	for {
		var t taskOut
		_, err := c.call(taskService, "Show", map[string]string{"task": id}, &t)
		switch {
		case err == nil && t.ended():
			return failf("unavailable", "%v; %s/Show says: %s; \"sealab task output %s\" reads what it printed", cause, c.named(taskService), t.line(), id)
		case c.ctx.Err() != nil || time.Now().After(deadline) || err != nil && !isCode(err, "unavailable") && !isUnreached(err):
			return cause
		}
		c.pause()
	}
}

// framesOf reads each next frame from r.
func framesOf(r io.Reader) func() (byte, []byte, error) {
	return func() (byte, []byte, error) { return service.ReadFrame(r) }
}

// frames reads the answer of Run for the task id: it copies output to standard
// output and log to standard error as they arrive, and ends with the task's
// status. An answer that ends before a status or an error frame is
// unavailable: the call broke, and the task's id says which task.
func (c *client) frames(id string, next func() (byte, []byte, error)) error {
	const what = "standard output"
	cw := &countingWriter{w: c.stdout}
	for {
		kind, payload, err := next()
		switch {
		case err != nil && c.ctx.Err() != nil:
			return &cliError{code: "canceled", exit: 130, msg: fmt.Sprintf("the task %s was interrupted, and it ends with its call", id)}
		case err != nil:
			return failf("unavailable", "the answer of task %s ended before its status: %v", id, err)
		}
		switch kind {
		case service.FrameOutput:
			if _, err := cw.Write(payload); err != nil {
				if cw.n > 0 && !isBrokenPipe(err) {
					return failf("internal", "%s failed after %d bytes of the output of task %s: %v", what, cw.n, id, err)
				}
				return c.writeTo(what, err)
			}
		case service.FrameLog:
			if _, err := c.stderr.Write(payload); err != nil {
				return c.writeTo("standard error", err)
			}
		case service.FrameStatus:
			// The status of a task's tether names no task.
			t := taskOut{ID: id}
			if err := json.Unmarshal(payload, &t); err != nil {
				return failf("internal", "the status of task %s does not decode: %v", id, err)
			}
			if t.State != "exited" {
				fmt.Fprintln(c.stderr, t.line())
			}
			return exitOf(&t)
		case service.FrameError:
			if e := errorOf(payload); e != nil {
				return e
			}
			return failf("internal", "the error frame of task %s does not decode", id)
		}
	}
}

// newRunClient is newClient with HTTP/2 without TLS alone: a call of
// Run has a body and an answer that overlap.
func newRunClient(socket string) *http.Client {
	c := newClient(socket, 0)
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	c.Transport.(*http.Transport).Protocols = p
	return c
}

// runNeedsRealm is the refusal of "task run" on the host with no --realm.
func (c *client) runNeedsRealm() error {
	return usagef("on the host, \"sealab task run\" needs --realm")
}

// maxHold is the longest hold that Wait allows, in seconds.
const maxHold = runner.MaxWaitSeconds

// holdMargin is added to a hold to make the timeout of the HTTP client,
// which must be longer than the hold.
const holdMargin = 10 * time.Second

// retryPause is how long the command waits before it asks again after
// unavailable. It is a variable for tests.
var retryPause = time.Second

// reconnectFor bounds the time in which a wait or an output asks again after
// calls that the socket did not answer, as while the Linker restarts. A
// Linker that restarts waits up to linker.RestoreWait for the Runner before it
// serves, so the bound is twice that. A wait asks again without a bound after
// unavailable; a follow gives up at the bound after it too, and an output
// without --follow tries outputTries times.
var reconnectFor = 2 * linker.RestoreWait

// pause waits for the next try, or for the end of ctx.
func (c *client) pause() {
	select {
	case <-c.ctx.Done():
	case <-time.After(retryPause):
	}
}

// waitEnd calls Wait until the task that body names has ended, and returns it
// with the last answer. limit, when above 0, bounds the wait. Wait holds each
// call for at most maxHold seconds, and a task that ended answers at once: an
// ended task stays, so a wait that begins after the end still finds it.
func (c *client) waitEnd(body map[string]string, limit time.Duration) (*taskOut, []byte, error) {
	deadline := time.Time{}
	if limit > 0 {
		deadline = time.Now().Add(limit)
	}
	first := true
	// lost is when the socket first gave no answer, of the calls since the
	// last answer.
	var lost time.Time
	for {
		hold := maxHold
		if !deadline.IsZero() {
			left := time.Until(deadline)
			if left <= 0 {
				return nil, nil, failf("deadline_exceeded", "task %s still runs after %s", taskIn(body), limit)
			}
			hold = min(maxHold, int((left+time.Second-1)/time.Second))
		}
		if first {
			// The first call answers at once, so that a not_found of a
			// later call says that the task went during the wait.
			hold = 0
		}
		in := with(body, "timeout_seconds", hold)
		var t taskOut
		answer, err := c.callFor(time.Duration(hold)*time.Second+holdMargin, taskService, "Wait", in, &t)
		switch {
		case c.ctx.Err() != nil:
			return nil, nil, &cliError{code: "canceled", exit: 130,
				msg: fmt.Sprintf("the wait for task %s was interrupted", taskIn(body))}
		case isUnreached(err) && (lost.IsZero() || time.Since(lost) < reconnectFor):
			// The Linker closed the held call, or is not back yet: the
			// task goes on, and the wait asks again.
			if lost.IsZero() {
				lost = time.Now()
			}
			c.pause()
			continue
		case isCode(err, "unavailable"):
			lost = time.Time{}
			c.pause()
			continue
		case isCode(err, "not_found") && !first:
			return nil, nil, failf("not_found", "task %s removed during the wait", taskIn(body))
		case err != nil:
			return nil, nil, c.noTask(err, body)
		}
		first, lost = false, time.Time{}
		if t.ended() {
			return &t, answer, nil
		}
	}
}

// outputTries bounds the calls of Output without --follow that the socket
// answers with unavailable before the first byte of the stream reaches its destination,
// with retryPause between two: about the time of a restart of the Runner. A
// plain read that fails after a byte of its stream reaches its destination does
// not retry that copy. It bounds the Show after the copy in the same way. A follow has no count of tries: reconnectFor bounds it.
const outputTries = 10

// outputDroppedHeader is the header of an answer of Output that gives the
// position of the answer's first byte: the bytes of the output before it.
const outputDroppedHeader = runner.OutputDroppedHeader

// taskIDHeader is the header of an answer of Run that gives the
// task's id.
const taskIDHeader = linker.TaskHeader

// countingWriter counts the bytes that reach w, and keeps the first error of
// a write.
type countingWriter struct {
	w   io.Writer
	n   int64
	err error
}

func (c *countingWriter) Write(b []byte) (int, error) {
	n, err := c.w.Write(b)
	c.n += int64(n)
	if err != nil && c.err == nil {
		c.err = err
	}
	return n, err
}

// outputsOf copies the task's standard output to stdout and its standard
// error to stderr, both at once, as a shell gives a command in the
// foreground its two streams. The order between the two is not kept. When one
// copy fails, it cancels the other, waits for both, and returns the error that
// came first.
func (c *client) outputsOf(ref string, body map[string]string, note, follow bool) error {
	// The socket is found once, before the two copies: each copy is a
	// client of its own, and none writes the other's fields.
	if _, err := c.socket(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(c.ctx)
	defer cancel()
	// Both copies write through one lock, whatever stdout and stderr are:
	// a test of whether they are one writer cannot be made safely.
	mu := new(sync.Mutex)
	out, errs := &lockedWriter{mu: mu, w: c.stdout}, &lockedWriter{mu: mu, w: c.stderr}
	outCopy, errCopy := *c, *c
	outCopy.ctx, errCopy.ctx = ctx, ctx
	outCopy.stderr, errCopy.stderr = errs, errs
	done := make(chan error, 2)
	go func() { done <- errCopy.outputOf(ref, body, note, follow, "stderr", errs) }()
	go func() { done <- outCopy.outputOf(ref, body, note, follow, "stdout", out) }()
	var err error
	for range 2 {
		if e := <-done; e != nil && err == nil {
			err = e
			cancel()
		}
	}
	return err
}

// lockedWriter lets two copies write to one destination, one write at a time.
type lockedWriter struct {
	mu *sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(b)
}

// say writes a line of the command to w.
func say(w io.Writer, format string, args ...any) {
	fmt.Fprintln(w, fmt.Sprintf(format, args...))
}

// outputOf copies one stream of what a task printed to dst as it arrives, and
// holds none of it. With note, it says on stderr how many bytes of standard
// output were dropped before the first byte. With follow, it goes on until a
// follow ends cleanly, which is after the task has ended and the stream is
// copied. A follow that is cut, or that the Linker or the Runner does not
// answer, is asked again from the position after the last byte that this
// stream has copied to dst, and a cut that is healed prints nothing. An error
// answer other than unavailable ends a follow.
// Bytes of standard output that the Runner dropped meanwhile are a gap, and the
// command says on stderr how many.
// The log has no position: a follow of standard error that is cut is asked
// again with no from, the new answer holds the end of the log again, and the
// command says so before its first byte. So it is with the facts of the tethers,
// the stream tether.
func (c *client) outputOf(ref string, body map[string]string, note, follow bool, stream string, dst io.Writer) error {
	// again is what a follow that was cut gets once more, of a stream with no
	// position.
	what, again := "standard output", ""
	switch stream {
	case "stderr":
		what, again = "standard error", "the log"
	case "tether":
		what, again = "the facts of the tethers", "the facts"
	}
	sock, err := c.socket()
	if err != nil {
		return err
	}
	// base is the count of bytes of the stream before the first byte that dst
	// has, once an answer has told it; the next byte to ask for is base plus
	// the bytes that dst has.
	var base int64
	headed, cut := false, false
	var lost time.Time
	cw := &countingWriter{w: dst}
	head := func(resp *http.Response) {
		lost = time.Time{}
		if again != "" {
			if cut {
				say(c.stderr, "sealab: task %s: the follow of %s was cut, and the end of %s comes again", ref, what, again)
				cut = false
			}
			headed = true
			return
		}
		dropped, err := strconv.ParseInt(resp.Header.Get(outputDroppedHeader), 10, 64)
		if headed {
			if gap := dropped - base - cw.n; err == nil && gap > 0 {
				say(c.stderr, "sealab: task %s: %d bytes of %s dropped", ref, gap, what)
				base += gap
			}
			return
		}
		headed = true
		if err != nil {
			return
		}
		base = dropped
		if note && dropped > 0 && follow {
			say(c.stderr, "sealab: task %s: %d bytes of %s dropped", ref, dropped, what)
			note = false
			return
		}
		if !note || dropped <= 0 || resp.ContentLength < 0 {
			return
		}
		say(c.stderr, "sealab: task %s: %d bytes of %s dropped", ref, dropped, what)
		note = false
	}
	for try := 1; ; try++ {
		ask := with(body, "stream", stream)
		if follow {
			ask["follow"] = true
		}
		if headed && stream == "stdout" {
			ask["from"] = base + cw.n
		}
		in, _ := json.Marshal(ask)
		src := &bodySource{r: bytes.NewReader(in), length: int64(len(in)), what: "the task"}
		tasks, err := c.system(taskService)
		if err == nil {
			err = callStream(c.ctx, sock, find.URL(tasks, "Output"), src, cw, head)
		}
		var answered *apiError
		var failed *cliError
		switch {
		case err == nil:
			return nil
		case cw.err != nil:
			if cw.n > 0 && !isBrokenPipe(cw.err) {
				return failf("internal", "%s failed after %d bytes of the output of task %s: %v", what, cw.n, taskIn(body), cw.err)
			}
			return c.writeTo(what, cw.err)
		case c.ctx.Err() != nil:
			if follow {
				return &cliError{code: "canceled", exit: 130, msg: fmt.Sprintf("the follow of task %s was interrupted", taskIn(body))}
			}
			return &cliError{code: "canceled", exit: 130, msg: fmt.Sprintf("interrupted; the output of task %s is cut", taskIn(body))}
		case !follow && isCode(err, "not_found"):
			if lack := c.lacks(tasks); lack != nil {
				return lack
			}
			return c.noTask(err, body)
		case follow && !errors.As(err, &answered) && !errors.As(err, &failed):
			// The stream was cut, and the task goes on: ask again.
		case isUnreached(err) || follow && isCode(err, "unavailable"):
			if lost.IsZero() {
				lost = time.Now()
			}
			if time.Since(lost) >= reconnectFor {
				return err
			}
			try--
		case follow:
			// An answer of the Linker or of the Runner ends the follow with its own error.
			return err
		case cw.n > 0:
			return failf("internal", "the read of %s for task %s was cut after %d bytes: %v", what, taskIn(body), cw.n, err)
		case !isCode(err, "unavailable") || try == outputTries:
			return err
		}
		if follow {
			try = 0
			cut = cut || again != "" && headed
		}
		c.pause()
	}
}

// listLines bounds the rows of a list that get a line, and listReads the reads
// of lines that run at once.
const (
	listLines = 64
	listReads = 8
)

// followEvery is how long a watch waits before it lists again. A test sets it.
var followEvery = 2 * time.Second

// lineCut is the runes that a line keeps when standard output is no terminal:
// the bound of a line that the programs of the harnesses write.
const lineCut = 200

// timeCell is the time of a task as a cell: how long it has run, or ran.
func (t *taskOut) timeCell(now time.Time) string {
	end := now
	if t.ended() {
		end = t.EndedAt
	}
	if t.StartedAt.IsZero() || end.IsZero() {
		return "-"
	}
	return max(end.Sub(t.StartedAt).Round(time.Second), 0).String()
}

// lastLine is the last line of a log that holds a rune to show: invalid UTF-8
// is U+FFFD, each rune that cannot print is a space, and the spaces at both
// ends go. It is "" when no line is left.
func lastLine(log []byte) string {
	lines := strings.Split(strings.ToValidUTF8(string(log), "\uFFFD"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		clean := strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsPrint(r) {
				return r
			}
			return ' '
		}, lines[i]))
		if clean != "" {
			return clean
		}
	}
	return ""
}

// logWidth is the runes of LOG on a terminal of columns columns, after the
// first seven columns of widths and their gaps, and never below 20.
func logWidth(columns int, widths []int) int {
	left := columns - 2*len(widths)
	for _, w := range widths {
		left -= w
	}
	return max(left, 20)
}

// cutRunes cuts s to its first n runes.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

// taskRows is a list of tasks and what a command knows of their lines.
type taskRows struct {
	c     *client
	tasks []taskOut
	// depth is the depth of each task in the tree, by id.
	depth map[string]int
}

// list asks for the tasks of the realm in in, and returns the answer as it came.
func (c *client) list(in map[string]string) (*taskRows, []byte, error) {
	var out struct {
		Tasks   []taskOut   `json:"tasks"`
		Daemons []daemonOut `json:"daemons"`
	}
	answer, err := c.call(taskService, "List", in, &out)
	if err != nil {
		if c.ctx.Err() != nil {
			return nil, nil, c.interrupted()
		}
		return nil, nil, err
	}
	l := &taskRows{c: c, tasks: treeOf(out.Tasks, out.Daemons), depth: map[string]int{}}
	for _, t := range l.tasks {
		d := 0
		if t.Below != "" {
			d = l.depth[t.Below] + 1
		}
		l.depth[t.ID] = d
	}
	return l, answer, nil
}

// interrupted is the error of a list that an interrupt ends.
func (c *client) interrupted() error {
	return &cliError{code: "canceled", exit: 130, msg: "the list of tasks was interrupted"}
}

// running reports whether a task of the list is starting or running.
func (l *taskRows) running() bool {
	for _, t := range l.tasks {
		if !t.ended() && !t.isDaemon {
			return true
		}
	}
	return false
}

// readLines reads the last line of the log of each task of want, as far as the
// bound allows: the tasks that have not ended first, each group in the order of
// the list. It returns the lines by id, the number of tasks that the bound left
// out, and the number of reads that failed.
func (l *taskRows) readLines(want []int) (lines map[string]string, left, failed int) {
	var order []int
	for _, ended := range []bool{false, true} {
		for _, i := range want {
			if l.tasks[i].ended() == ended && !l.tasks[i].isDaemon {
				order = append(order, i)
			}
		}
	}
	if len(order) > listLines {
		left = len(order) - listLines
		order = order[:listLines]
	}
	lines = map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, listReads)
	for _, i := range order {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			line, err := l.c.lastLineOf(l.tasks[i].ID)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed++
				return
			}
			lines[l.tasks[i].ID] = line
		}()
	}
	wg.Wait()
	return lines, left, failed
}

// logLines is the last lines that a list asks of a log. The log can end in
// blank lines, so one line is not enough; a log that ends in logLines of them
// shows no line.
const logLines = 64

// lastLineOf reads the last line of a task's standard error that holds a rune
// to show, with one call of Output: no follow, and no second try.
func (c *client) lastLineOf(id string) (string, error) {
	sock, err := c.socket()
	if err != nil {
		return "", err
	}
	body, _ := json.Marshal(map[string]any{"task": id, "stream": "stderr", "lines": logLines})
	tasks, err := c.system(taskService)
	if err != nil {
		return "", err
	}
	log, err := doContext(c.ctx, 0, sock, http.MethodPost, find.URL(tasks, "Output"), body)
	if err != nil {
		return "", err
	}
	return lastLine(log), nil
}

// cells is the row of a task: its cells, with line under LOG cut to n runes.
func (l *taskRows) cells(t *taskOut, line string, n int, now time.Time) []string {
	if t.isDaemon {
		line = t.note
	}
	return []string{strings.Repeat("  ", l.depth[t.ID]) + t.ID, dash(t.Label), dash(t.Realm), t.imageWord(), t.State, t.status(), t.timeCell(now), dash(cutRunes(line, n))}
}

// notes says on standard error what a read of lines left out or could not read.
func (c *client) notes(left, failed int) {
	if left > 0 {
		say(c.stderr, "sealab: %d rows have no line: a list reads the lines of at most %d rows", left, listLines)
	}
	if failed > 0 {
		say(c.stderr, "sealab: the log of %d tasks could not be read", failed)
	}
}

// taskColumns is the header of the table of a list.
var taskColumns = []string{"TASK", "LABEL", "REALM", "IMAGE", "STATE", "STATUS", "TIME", "LOG"}

// logCut is the cut of LOG for columns of widths: the width that is left on a
// terminal, and lineCut off a terminal.
func (c *client) logCut(widths []int) int {
	if isTerminal(c.stdout) {
		return logWidth(outputWidth(c.stdout, c.getenv), widths[:7])
	}
	return lineCut
}

// table prints the first table of a list, with the lines of its rows, and
// returns the widths of its columns and the cut of LOG.
func (l *taskRows) table(lines map[string]string, now time.Time) ([]int, int, error) {
	c := l.c
	var rows [][]string
	for i := range l.tasks {
		t := &l.tasks[i]
		rows = append(rows, l.cells(t, lines[t.ID], 1<<30, now))
	}
	widths := columnWidths(taskColumns, rows)
	cut := c.logCut(widths)
	for _, r := range rows {
		r[7] = dash(cutRunes(r[7], cut))
	}
	return widths, cut, table(c.stdout, 0, taskColumns, rows)
}

func taskList(c *client, a *args) error {
	if err := c.cmd.noArgs(a, "; one task is \"sealab task show TASK\""); err != nil {
		return err
	}
	follow := a.bools["follow"]
	if follow && c.json {
		return usagef("\"sealab task list --follow\" prints a table, and takes no --json")
	}
	in := a.ofRealm()
	l, answer, err := c.list(in)
	if err != nil {
		return err
	}
	if c.json {
		return c.write(printRaw(c.stdout, answer))
	}
	all := make([]int, len(l.tasks))
	for i := range all {
		all[i] = i
	}
	lines, left, failed := l.readLines(all)
	if c.ctx.Err() != nil {
		return c.interrupted()
	}
	c.notes(left, failed)
	widths, cut, err := l.table(lines, time.Now())
	if err = c.write(err); err != nil || !follow {
		return err
	}
	return c.watch(in, l, lines, widths, cut, left, failed)
}

// printed is what a watch printed last for a task: its state and its line,
// before the cut. The watch cuts both lines at the current cut before it
// compares them, so that a change of the cut alone prints no row.
type printed struct{ state, line string }

// watch lists again each followEvery, until no task of the last list is starting
// or running, and prints a row for each task that is new or whose state or line,
// cut at the current cut of LOG, differs from what the watch printed for it.
// Before a row with a cell wider than its column, it widens the column and
// prints the header again.
func (c *client) watch(in map[string]string, l *taskRows, lines map[string]string, widths []int, cut, left, failed int) error {
	last := map[string]printed{}
	for _, t := range l.tasks {
		last[t.ID] = printed{t.State, dash(lines[t.ID])}
	}
	for l.running() {
		select {
		case <-c.ctx.Done():
			return c.interrupted()
		case <-time.After(followEvery):
		}
		next, _, err := c.list(in)
		if err != nil {
			return err
		}
		l = next
		var want []int
		for i, t := range l.tasks {
			if p, ok := last[t.ID]; !t.ended() || !ok || p.state != t.State {
				want = append(want, i)
			}
		}
		lines, nowLeft, nowFailed := l.readLines(want)
		if c.ctx.Err() != nil {
			return c.interrupted()
		}
		if nowLeft != left {
			left = nowLeft
			c.notes(left, 0)
		}
		if nowFailed != failed {
			failed = nowFailed
			c.notes(0, failed)
		}
		now := time.Now()
		for i := range l.tasks {
			t := &l.tasks[i]
			p, ok := last[t.ID]
			line := p.line
			if got, read := lines[t.ID]; read {
				line = dash(got)
			} else if !ok {
				line = "-"
			}
			if ok && p.state == t.State && cutRunes(p.line, cut) == cutRunes(line, cut) {
				continue
			}
			last[t.ID] = printed{t.State, line}
			cells := l.cells(t, line, cut, now)
			grown := false
			for i, cell := range cells[:7] {
				if w := utf8.RuneCountInString(cell); w > widths[i] {
					widths[i], grown = w, true
				}
			}
			var out strings.Builder
			if grown {
				cut = c.logCut(widths)
				cells[7] = dash(cutRunes(line, cut))
				out.WriteString(tableRow(widths, taskColumns))
			}
			out.WriteString(tableRow(widths, cells))
			if _, err := io.WriteString(c.stdout, out.String()); err != nil {
				return c.write(err)
			}
		}
	}
	return nil
}

func taskShow(c *client, a *args) error {
	_, body, err := taskRef(c.cmd, a)
	if err != nil {
		return err
	}
	// Show asks for the figures of the memory and the processor, which
	// cost the host a read of each; a list does not.
	var t taskOut
	answer, err := c.call(taskService, "Show", with(body, "usage", true), &t)
	if err != nil {
		return c.noTask(err, body)
	}
	return c.print(answer, func(w io.Writer) error {
		var b strings.Builder
		fmt.Fprintf(&b, "task    %s\n", t.ID)
		field(&b, "label", t.Label)
		field(&b, "daemon", t.Daemon)
		field(&b, "realm", t.Realm)
		fmt.Fprintf(&b, "image   %s\n", t.imageCell())
		field(&b, "network", t.Network)
		field(&b, "devices", strings.Join(t.Devices, ", "))
		field(&b, "command", commandOf(t.Args))
		field(&b, "workdir", wordOf(t.Workdir))
		field(&b, "serve", served(t.Serve, t.Local))
		for _, k := range slices.Sorted(maps.Keys(t.Env)) {
			fmt.Fprintf(&b, "env     %s=%s\n", k, printable.Word(t.Env[k]))
		}
		field(&b, "trace", t.TraceID)
		fmt.Fprintf(&b, "state   %s\n", t.State)
		if t.ended() {
			fmt.Fprintf(&b, "status  %s\n", t.status())
			reason := t.Reason
			if reason == "self" {
				reason = "by itself"
			}
			fmt.Fprintf(&b, "reason  %s\n", dash(reason))
		}
		field(&b, "usage", t.usage())
		fmt.Fprintf(&b, "stdout  %d bytes, %d dropped\n", t.OutputKept, t.OutputDropped)
		tetherTable(&b, columnsOf(w), t.Tethers)
		_, err := io.WriteString(w, b.String())
		return err
	})
}

// usage is the memory and the processor time of a running task, as one
// line of show, or "" when the answer has neither.
func (t *taskOut) usage() string { return usageLine(t.MemoryBytes, t.CPUUsec) }

// usageLine writes the memory and the processor time as one line of show, or
// "" when there is neither.
func usageLine(memory, cpu *uint64) string {
	var parts []string
	if memory != nil {
		mem, unit := float64(*memory)/(1<<10), "KiB"
		for _, u := range []string{"MiB", "GiB"} {
			if mem < 1024 {
				break
			}
			mem, unit = mem/1024, u
		}
		parts = append(parts, fmt.Sprintf("%.1f %s of memory", mem, unit))
	}
	if cpu != nil {
		parts = append(parts, fmt.Sprintf("%s of processor", (time.Duration(*cpu)*time.Microsecond).Round(10*time.Millisecond)))
	}
	return strings.Join(parts, ", ")
}

func taskWait(c *client, a *args) error {
	ref, body, err := taskRef(c.cmd, a)
	if err != nil {
		return err
	}
	output := a.bools["output"]
	if output && c.json {
		return usagef("--output goes without --json: with it the task's standard output is the answer")
	}
	var limit time.Duration
	if v, ok := a.vals["for"]; ok {
		limit, err = time.ParseDuration(v)
		if err != nil || limit <= 0 {
			return usagef("--for %q is not a duration above 0, such as 30s or 10m", v)
		}
	}
	end, answer, err := c.waitEnd(body, limit)
	if err != nil {
		return err
	}
	if output {
		// The line of the end comes last, as task run prints it, and a cut
		// result turns the status 0 into 1.
		if err := c.outputsOf(ref, body, false, false); err != nil {
			return err
		}
		cut := c.reportCut(end)
		if end.State != "exited" {
			fmt.Fprintln(c.stderr, end.line())
		}
		if err := exitOf(end); err != nil {
			return err
		}
		return cut
	}
	if c.json {
		if err := c.write(printRaw(c.stdout, answer)); err != nil {
			return err
		}
	} else if err := c.write(printRaw(c.stdout, []byte(end.line()))); err != nil {
		return err
	}
	return exitOf(end)
}

func taskOutput(c *client, a *args) error {
	ref, body, err := taskRef(c.cmd, a)
	if err != nil {
		return err
	}
	// The facts of the tethers are no output of the task, so they come alone,
	// and no count of standard output goes with them.
	if a.bools["tether"] {
		return c.outputOf(ref, body, false, a.bools["follow"], "tether", c.stdout)
	}
	if err := c.outputsOf(ref, body, !c.json, a.bools["follow"]); err != nil {
		return err
	}
	// A parent may read the output after "task wait", with its standard error
	// away: a result that the Runner cut says so here too. Show is asked
	// again after unavailable, as Output is, because the bytes are copied
	// already and the Linker may still restore its state. A failed Show is
	// the command's error.
	var t taskOut
	for try := 1; ; try++ {
		_, err := c.call(taskService, "Show", body, &t)
		if err == nil {
			break
		}
		if !isCode(err, "unavailable") || try == outputTries {
			return c.noTask(err, body)
		}
		select {
		case <-c.ctx.Done():
			return c.noTask(err, body)
		case <-time.After(retryPause):
		}
	}
	return c.reportCut(&t)
}

// reportCut says on stderr that the Runner cut the task's standard output, and
// returns the error that exits 1; it returns nil for a result that is whole.
func (c *client) reportCut(t *taskOut) error {
	if t.OutputDropped > 0 {
		fmt.Fprintln(c.stderr, t.cutLine())
		return &exitError{code: 1}
	}
	return nil
}

func taskStop(c *client, a *args) error {
	ref, body, err := taskRef(c.cmd, a)
	if err != nil {
		return err
	}
	var out struct {
		Done bool `json:"done"`
	}
	answer, err := c.call(taskService, "Stop", body, &out)
	if err != nil {
		return c.noTask(err, body)
	}
	return c.print(answer, func(w io.Writer) error {
		state := "ended"
		if !out.Done {
			state = "stopping"
		}
		_, err := fmt.Fprintf(w, "task %s %s\n", ref, state)
		return err
	})
}

func taskRemove(c *client, a *args) error {
	ref, body, err := taskRef(c.cmd, a)
	if err != nil {
		return err
	}
	answer, err := c.call(taskService, "Remove", body, nil)
	if err != nil {
		return c.noTask(err, body)
	}
	return c.print(answer, func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "task %s removed\n", ref)
		return err
	})
}
