// Package top is the command "sealab top": a view of the realms and the
// tasks of a host or of a realm, in a terminal, as a tree with what each
// uses. It is also the views "sealab view task" and "sealab view realm", each
// the tree of the spans of one task, of one realm or of the host.
//
// It reads the Linker's socket: the lists of the realms and of the tasks,
// and Usage and Follow of the telemetry service's read service. It finds each
// by its path, and else by today's name (internal/find). It changes nothing, and keeps nothing between two
// runs.
package top

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/connectclient"
	"tangled.org/olix0r.net/sealab/internal/find"
	system "tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/telemetry/readapi"
	"tangled.org/olix0r.net/sealab/service"
)

// client reads a Linker's socket.
type client struct {
	socket string
	// http has a bound for each call; stream has none, as a Follow lasts
	// until the caller ends it.
	http, stream *http.Client
	// cache is the decisions of system, when the context carries none.
	cache find.Cache
}

func newClient(socket string) *client {
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	return &client{
		socket: socket,
		http:   &http.Client{Timeout: connectclient.CallTimeout, Transport: transport},
		stream: &http.Client{Transport: transport},
	}
}

// send sends one request and returns the answer of a 200, or an error that
// says the code and the message of any other.
func (c *client) send(ctx context.Context, h *http.Client, method, path string, body any) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://sealab"+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if connect := connectclient.From(ctx, c.socket); connect != nil {
		h = &http.Client{Timeout: h.Timeout, Transport: connect}
	}
	resp, err := h.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the socket %s does not answer: %w", c.socket, err)
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		answer, _ := io.ReadAll(io.LimitReader(resp.Body, connectclient.MaxErrorBody))
		e := cmp.Or(connectclient.DecodeError(answer), &service.Error{})
		return nil, &callError{path, resp.StatusCode, e.Code, e.Message}
	}
	return resp, nil
}

// callError is the answer of a call that is no 200.
type callError struct {
	path   string
	status int
	code   string
	text   string
}

func (e *callError) Error() string {
	return fmt.Sprintf("%s answers %d %s: %s", e.path, e.status, e.code, e.text)
}

// isCode says that err is the answer of a call with the code.
func isCode(err error, code string) bool {
	var e *callError
	return errors.As(err, &e) && e.code == code
}

// call sends one request and decodes the answer of a 200.
func (c *client) call(ctx context.Context, method, path string, body, out any) error {
	resp, err := c.send(ctx, c.http, method, path, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, connectclient.MaxLargeAnswer))
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := json.Unmarshal(answer, out); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// system returns the name by which the view calls s: see find.Cache.Find.
func (c *client) system(ctx context.Context, s find.Service) (string, error) {
	return find.From(ctx, &c.cache).Find(s, func(url string) ([]byte, error) {
		var d json.RawMessage
		err := c.call(ctx, "GET", url, nil, &d)
		return d, err
	}, func(err error) bool { return isCode(err, "not_found") })
}

// sys calls an endpoint of the service of the system s, and decodes the answer
// of a 200.
func (c *client) sys(ctx context.Context, s find.Service, endpoint string, body, out any) error {
	name, err := c.system(ctx, s)
	if err != nil {
		return err
	}
	return c.call(ctx, "POST", find.URL(name, endpoint), body, out)
}

// realm is a realm of the Linker's list.
type realm struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	// Networks are the networks that the realm holds.
	Networks []holdNetwork `json:"networks"`
	// Devices are the devices that the realm holds.
	Devices []holdDevice `json:"devices"`
	// Tethered says that the realm holds a tether.
	Tethered bool `json:"tethered"`
	// MemoryBytes and CPUUsec are the realm's own figures, counted for it
	// with every task and realm below it; they are nil when the list gives
	// none.
	MemoryBytes *uint64 `json:"memory_bytes"`
	CPUUsec     *uint64 `json:"cpu_usec"`
}

// task is a task of the Linker's list.
type task struct {
	ID    string `json:"id"`
	Realm string `json:"realm"`
	// Below is the id of the task that ran this one with no realm named,
	// or empty: the path of this task is then below that task's path.
	Below   string `json:"below"`
	TraceID string `json:"trace_id"`
	Label   string `json:"label"`
	State   string `json:"state"`
	// Word is the word of the image in its realm.
	Word    string   `json:"word"`
	Network string   `json:"network"`
	Devices []string `json:"devices"`
	// Tethered says that the task started with a tether.
	Tethered    bool    `json:"tethered"`
	MemoryBytes *uint64 `json:"memory_bytes"`
	CPUUsec     *uint64 `json:"cpu_usec"`
	// StartedAt is when the system accepted the task. A daemon's task that
	// started last is the one that its line opens when no task is live.
	StartedAt time.Time `json:"started_at"`
	// daemon says that this is a daemon of the Linker's list. It stands in
	// the place of a task, and its tasks have its id in Below. failed says that
	// the daemon waits after a run that failed.
	daemon, failed bool
	// of is the daemon's own entry of the list, when daemon is true.
	of daemon
}

// daemon is a daemon of the Linker's list.
type daemon struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Realm string `json:"realm"`
	// Word is the word of the image in its realm.
	Word    string   `json:"word"`
	Network string   `json:"network"`
	Devices []string `json:"devices"`
	// Tethered says that the next task of the daemon gets tethers.
	Tethered  bool   `json:"tethered"`
	State     string `json:"state"`
	LastState string `json:"last_state"`
	// NextAt is when the next task starts, and zero unless the daemon waits.
	NextAt time.Time `json:"next_at"`
	// Cron is the daemon's schedule in UTC, or empty.
	Cron string `json:"cron"`
	// Serve are the names that the daemon serves, and Local says that they are
	// local: the Linker makes no bind of them.
	Serve []string `json:"serve"`
	Local bool     `json:"local"`
	// Task is the id of the task that is live, or empty.
	Task string `json:"task"`
	// LastExitCode is the exit status of the last run, or nil.
	LastExitCode *int `json:"last_exit_code"`
}

// snapshot is one read of the socket.
type snapshot struct {
	at     time.Time
	realms []realm
	tasks  []task
	rows   []readapi.UsageRow
	// reader is the name of the read service, or empty when the socket has
	// none that answers.
	reader string
	// sought is the form of the read service's name that a message gives when
	// reader is empty.
	sought string
	// noUsage says why the snapshot has no usage, or is empty when it has.
	noUsage string
	// self is the id of the caller's task at a task's socket, or empty on
	// the host.
	self string
	// services are the names that the socket lists, with their protocols.
	services []listedService
}

// listedService is a name of the listing that GET / gives.
type listedService struct{ name, protocol string }

// maxParts is the most parts of one answer of Usage that the view reads.
var maxParts = 1000

// lists reads the lists of the realms and of the tasks, and the name of the
// read service, with no usage. A socket that does not answer gives an error.
func (c *client) lists(ctx context.Context, at time.Time) (*snapshot, error) {
	s := &snapshot{at: at}
	var realms struct {
		Realms []realm `json:"realms"`
	}
	if err := c.sys(ctx, find.Realm, "List", map[string]bool{"usage": true}, &realms); err != nil {
		return nil, err
	}
	var tasks struct {
		Tasks   []task   `json:"tasks"`
		Daemons []daemon `json:"daemons"`
	}
	// The view shows the memory and the processor of each task, so it asks
	// for them.
	if err := c.sys(ctx, find.Task, "List", map[string]bool{"usage": true}, &tasks); err != nil {
		return nil, err
	}
	s.realms, s.tasks = realms.Realms, tasks.Tasks
	for _, d := range tasks.Daemons {
		s.tasks = append(s.tasks, task{ID: d.ID, Realm: d.Realm, Label: d.Name, State: d.State, Word: d.Word, Network: d.Network, Devices: d.Devices, Tethered: d.Tethered, daemon: true, of: d,
			failed: d.State == "waiting" && d.LastState == "failed"})
	}
	var listing struct {
		// Realm says where the caller is: on a task's socket, Task is the
		// caller's task; on the host it is absent.
		Realm *struct {
			Task string `json:"task"`
		} `json:"realm"`
		Services []struct {
			Service  string          `json:"service"`
			Protocol string          `json:"protocol"`
			Error    json.RawMessage `json:"error"`
		} `json:"services"`
	}
	// A read service that does not answer costs the view its usage alone.
	reader, readErr := c.system(ctx, find.TelemetryRead)
	s.sought = system.TelemetryReadName
	switch {
	case readErr != nil:
		s.sought = find.TelemetryRead.Path
	case reader == find.TelemetryRead.Path:
		s.reader = reader
	}
	// The listing says where the caller is, and lists the services for the
	// view of a service. No path says either.
	if err := c.call(ctx, "GET", "/", nil, &listing); err != nil {
		return nil, err
	}
	if listing.Realm != nil {
		s.self = listing.Realm.Task
	}
	// The read service is the one by the system's name, if it answers and
	// states the protocol. No other name leads to it: a server can state
	// the protocol too, and the protocol grants nothing.
	for _, svc := range listing.Services {
		s.services = append(s.services, listedService{svc.Service, svc.Protocol})
		if reader == system.TelemetryReadName && find.URL(svc.Service) == find.URL(reader) && svc.Protocol == readapi.Protocol && len(svc.Error) == 0 {
			s.reader = svc.Service
		}
	}
	return s, nil
}

// noReader says that no read service answers at the socket that where names.
func (s *snapshot) noReader(where string) string {
	return "no service " + s.sought + " of the protocol " + readapi.Protocol + " answers at " + where
}

// read reads one snapshot. A socket with no read service gives a snapshot
// with no usage, and a socket that does not answer gives an error.
func (c *client) read(ctx context.Context, at time.Time) (*snapshot, error) {
	s, err := c.lists(ctx, at)
	if err != nil {
		return nil, err
	}
	if s.reader == "" {
		s.noUsage = "no usage: " + s.noReader(c.socket)
		return s, nil
	}
	rows, _, err := c.usage(ctx, s.reader, readapi.UsageInput{})
	if err != nil {
		s.noUsage = "no usage: " + err.Error()
		return s, nil
	}
	s.rows = rows
	return s, nil
}

// servedCalls reads the calls that the servers of connections state of the
// name from the path and below. A read service with no endpoint Calls has none.
func (c *client) servedCalls(ctx context.Context, reader, path, name string) ([]intoCall, error) {
	var out readapi.CallsOutput
	switch err := c.call(ctx, "POST", find.URL(reader, "Calls"), readapi.CallsInput{Service: name, Path: path}, &out); {
	case isCode(err, "not_found"):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return servedInto(out.Calls), nil
}

// usage reads each part of the answer of Usage of the read service reader
// for in, and returns the rows and the latest rows_after of the parts. A
// service that never ends its parts must not hold the view, so the parts
// have a bound.
func (c *client) usage(ctx context.Context, reader string, in readapi.UsageInput) ([]readapi.UsageRow, string, error) {
	var rows []readapi.UsageRow
	after := ""
	for part := 0; ; part++ {
		var out readapi.UsageOutput
		if err := c.call(ctx, "POST", find.URL(reader, "Usage"), in, &out); err != nil {
			return nil, "", err
		}
		rows = append(rows, out.Rows...)
		after = later(after, out.RowsAfter)
		if out.More == "" {
			return rows, after, nil
		}
		if part+1 == maxParts {
			return nil, "", fmt.Errorf("%s has more than %d parts", find.URL(reader, "Usage"), maxParts)
		}
		in.After = out.More
	}
}

// later returns the later of two times in RFC 3339, either of which can be
// empty. A text that is no time is the earlier.
func later(a, b string) string {
	ta, _ := time.Parse(time.RFC3339Nano, a)
	tb, _ := time.Parse(time.RFC3339Nano, b)
	if tb.After(ta) {
		return b
	}
	return a
}

// followLine is one line of the answer of Follow.
type followLine struct {
	Export json.RawMessage `json:"export"`
	Path   string          `json:"path"`
	Cursor string          `json:"cursor"`
	Gone   bool            `json:"gone"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// maxFollowLine is the most bytes of one line of Follow: the service's
// bound of 2 MiB, and room for the members around the export.
const maxFollowLine = 3 << 20

// follow reads Follow of the read service reader for the traces of path and
// below, after cursor, or with no cursor from the last-th newest export that
// the service holds, or from the oldest export that it keeps when last is 0,
// and calls each for each line, until ctx ends or the answer ends. With once
// the answer ends after the exports that the service held when the call
// began, and the caller sees io.EOF at its end. It returns why the answer
// ended: a line with an error ends it with that error.
func (c *client) follow(ctx context.Context, reader, path, cursor string, last int, once bool, each func(followLine)) error {
	in := struct {
		Path    string   `json:"path"`
		Signals []string `json:"signals"`
		Cursor  string   `json:"cursor,omitempty"`
		Last    int      `json:"last,omitempty"`
		Once    bool     `json:"once,omitempty"`
	}{path, []string{"traces"}, cursor, last, once}
	resp, err := c.send(ctx, c.stream, "POST", find.URL(reader, "Follow"), in)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), maxFollowLine)
	for sc.Scan() {
		var l followLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return fmt.Errorf("a line of Follow is no JSON object: %w", err)
		}
		if l.Error != nil {
			return fmt.Errorf("Follow ends with %s: %s", l.Error.Code, l.Error.Message)
		}
		each(l)
	}
	if err := sc.Err(); err != nil {
		return err
	}
	return io.EOF
}

// stateCell is the text of the cell of a state that is no daemon's wait: the
// word of the state for the states that the Runner names, and the first 4
// letters of any other.
func stateCell(state string) string {
	switch state {
	case "running":
		return "run"
	case "stopped":
		return "stop"
	case "exited":
		return "exit"
	}
	if r := []rune(state); len(r) > 4 {
		return string(r[:4])
	}
	return state
}

// cell is the text of the cell of the state of the daemon: "run" while its
// task runs, and while it waits the time to its next start at the time at, or
// "never" when it has none. The time is the only text of a wait, so a time in
// the cell always means that the daemon waits.
func (d daemon) cell(at time.Time) string {
	if d.State == "running" {
		return "run"
	}
	if d.State != "waiting" {
		return stateCell(d.State)
	}
	if d.NextAt.IsZero() {
		return "never"
	}
	return until(d.NextAt.Sub(at))
}

// until writes the time left as the greatest whole unit of s, m, h and d,
// with 0s for a time that has passed.
func until(left time.Duration) string {
	switch {
	case left <= 0:
		return "0s"
	case left < time.Minute:
		return strconv.Itoa(int((left+time.Second-1)/time.Second)) + "s"
	case left < time.Hour:
		return strconv.Itoa(int(left/time.Minute)) + "m"
	case left < 24*time.Hour:
		return strconv.Itoa(int(left/time.Hour)) + "h"
	}
	return strconv.Itoa(int(left/(24*time.Hour))) + "d"
}

// detail says in words what the cells do not: the state in full,
// the time of the next start, the schedule, and the state and the exit status
// of the last run.
func (d daemon) detail(at time.Time) string {
	parts := []string{d.State}
	if d.State == "waiting" {
		if d.NextAt.IsZero() {
			parts = append(parts, "no next start")
		} else {
			parts = append(parts, "next "+until(d.NextAt.Sub(at))+" ("+d.NextAt.UTC().Format("2006-01-02 15:04")+" UTC)")
		}
	}
	if d.Cron != "" {
		parts = append(parts, "cron "+d.Cron)
	}
	if len(d.Serve) > 0 {
		parts = append(parts, "serve "+servedNames(d.Serve, d.Local))
	}
	if d.LastState != "" {
		last := "last " + d.LastState
		if d.LastExitCode != nil {
			last += " exit " + strconv.Itoa(*d.LastExitCode)
		}
		parts = append(parts, last)
	}
	return strings.Join(parts, ", ")
}

// servedNames are the names that a daemon serves as a line shows them: a local
// name as ./NAME.
func servedNames(serve []string, local bool) string {
	names := slices.Clone(serve)
	if local {
		for i := range names {
			names[i] = "./" + names[i]
		}
	}
	return strings.Join(names, ", ")
}
