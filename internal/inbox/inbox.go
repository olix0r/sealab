// Package inbox is the inbox of a task: the queue of the messages that other
// tasks send it, under a served name and a local address. The front of a harness
// that reads messages serves it. The inbox is no kind of provider.
package inbox

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// Protocol is the protocol of the inbox.
const Protocol = "sealab.olix0r.net/inbox/v1"

// Var is the variable that names the inbox.
const Var = "SEALAB_INBOX"

const (
	// maxText is the most bytes of the text of a message.
	maxText = 64 << 10
	// maxQueue is the most messages that wait.
	maxQueue = 64
	// maxWait is the most seconds that a Take waits.
	maxWait = 3600
	// maxInboxName is the most bytes of a name that a daemon may serve: a
	// unix socket's path holds 107 bytes.
	maxInboxName = 107 - len(service.ServeDir) - len("/") - len(".sock")
)

// Name is the name of the inbox for value, the value of Var: the value, or
// "inbox" when it is empty. It must be a name that a daemon may serve, as the
// Linker's NewDaemon takes it: a name that service.ValidServedName takes, of at
// most maxInboxName bytes.
// The Linker refuses a name of today of a service of the system.
func Name(value string) (string, error) {
	name := cmp.Or(value, "inbox")
	if !service.ValidServedName(name) || len(name) > maxInboxName {
		return "", fmt.Errorf("the variable %s does not hold a name that a daemon may serve: %.256q is not a service name of at most %d bytes: %s", Var, name, maxInboxName, service.ServedNameForm)
	}
	return name, nil
}

// message is one message that waits, and what Take gives of it.
type message struct {
	From string `json:"from"`
	Text string `json:"text"`
	At   string `json:"at"`
}

// inbox is the queue of the messages that wait. The text of a message is
// content of a task: the inbox writes no text on standard error, in a log or in
// a span.
type inbox struct {
	stderr io.Writer
	// prefix starts each line on stderr.
	prefix string
	mu     sync.Mutex
	queue  []message
	// arrived is closed, and made anew, when a message comes.
	arrived chan struct{}
	// ended says that the run ends: the queue takes and gives no more.
	ended bool
	// answers counts the answers of Take that hold messages and are not yet
	// written.
	answers sync.WaitGroup
}

type sendInput struct {
	Text string `json:"text" jsonschema:"The message: a string that is not empty, of at most 65536 bytes."`
}

func (b *inbox) send(ctx context.Context, in sendInput) (struct{}, error) {
	from, err := service.Scope(ctx)
	switch {
	case err != nil:
		return struct{}{}, err
	case in.Text == "" || len(in.Text) > maxText:
		return struct{}{}, service.Errorf(service.InvalidArgument, "text is %d bytes: it holds 1 to %d", len(in.Text), maxText)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case b.ended:
		return struct{}{}, service.Errorf(service.Unavailable, "the inbox ends")
	case len(b.queue) >= maxQueue:
		return struct{}{}, service.Errorf(service.Unavailable, "the inbox is full: %d messages wait", len(b.queue))
	}
	b.queue = append(b.queue, message{From: from.String(), Text: in.Text, At: time.Now().UTC().Format(time.RFC3339)})
	close(b.arrived)
	b.arrived = make(chan struct{})
	return struct{}{}, nil
}

// handler serves the inbox under the served name.
func (b *inbox) handler(name string) http.Handler {
	return service.Handler(service.Service{
		Name:        name,
		Protocol:    Protocol,
		Description: "The inbox of a task: a caller sends text, and a program of the task reads it.",
		Endpoints: []service.Endpoint{{
			Name:        "Send",
			Description: fmt.Sprintf("Puts one message in the queue, with the caller's path and the time, and answers without a wait for a reader. invalid_argument: the text is empty or above %d bytes. unavailable: the inbox is full, with %d messages that wait, or it ends.", maxText, maxQueue),
			Examples:    []service.Example{{Input: `{"text":"The tests pass."}`, Output: `{}`}},
			Call:        service.Typed(b.send),
		}},
	})
}

// takeMessages waits at most wait for a message, and removes all that wait. It
// gives none when ctx ends first. A caller that gets messages calls
// answers.Done after it wrote them.
func (b *inbox) takeMessages(ctx context.Context, wait time.Duration) []message {
	end := time.After(wait)
	over := false
	for {
		b.mu.Lock()
		// A caller that went away takes nothing.
		if ctx.Err() != nil || b.ended {
			b.mu.Unlock()
			return nil
		}
		if len(b.queue) > 0 {
			messages := b.queue
			b.queue = nil
			b.answers.Add(1)
			b.mu.Unlock()
			return messages
		}
		arrived := b.arrived
		b.mu.Unlock()
		if over {
			return nil
		}
		select {
		case <-arrived:
		case <-ctx.Done():
		case <-end:
			over = true
		}
	}
}

// waitOf reads the body of a Take.
func waitOf(w http.ResponseWriter, r *http.Request) (time.Duration, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
	if err != nil {
		return 0, service.Errorf(service.InvalidArgument, "the body cannot be read")
	}
	var in struct {
		// The raw value tells null from a member that is not there.
		Wait json.RawMessage `json:"wait"`
	}
	if err := service.Decode(body, &in); err != nil {
		return 0, err
	}
	if in.Wait == nil {
		return 0, nil
	}
	seconds, err := strconv.Atoi(string(in.Wait))
	if err != nil || seconds < 0 || seconds > maxWait {
		return 0, service.Errorf(service.InvalidArgument, "wait is a whole number of seconds from 0 to %d", maxWait)
	}
	return time.Duration(seconds) * time.Second, nil
}

// take serves the local address: POST /Take and nothing else.
func (b *inbox) take(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.EscapedPath() != "/Take":
		service.WriteError(w, service.Errorf(service.NotFound, "the address has POST /Take and nothing else"))
		return
	case r.Method != http.MethodPost:
		service.WriteError(w, service.Errorf(service.InvalidArgument, "a call is made with POST"))
		return
	}
	wait, err := waitOf(w, r)
	if err != nil {
		service.WriteError(w, err)
		return
	}
	messages := b.takeMessages(r.Context(), wait)
	n := len(messages)
	if n > 0 {
		defer b.answers.Done()
	} else {
		messages = []message{}
	}
	body, _ := json.Marshal(map[string][]message{"messages": messages})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	_, err = w.Write(body)
	if err == nil {
		// Write only fills a buffer: the flush says whether the answer went.
		err = http.NewResponseController(w).Flush()
	}
	if err != nil && n > 0 {
		fmt.Fprintf(b.stderr, "%s: the answer to a Take cannot be written, and its messages are lost: %d\n", b.prefix, n)
	}
}

// Config is one inbox.
type Config struct {
	// ServeDir is the directory of the served names; service.ServeDir when "".
	ServeDir string
	// Dir is the directory of the local address.
	Dir string
	// Name is the served name, as Name gives it.
	Name string
	// Prefix starts each line on Stderr: the name of the caller's program.
	Prefix string
	Stderr io.Writer
}

// Serve serves the inbox of the task when the directory of the served names is
// there: the name, as service.ServeNamed serves one, and the local address
// inbox.sock in Dir. The name takes deliveries of connect/v1 when
// service.ConnectEnv says so. Both are ready when it returns. end closes both, with each
// call that is open, and says on Stderr how many messages were not read.
func Serve(c Config) (end func(), err error) {
	serveDir := cmp.Or(c.ServeDir, service.ServeDir)
	if info, err := os.Stat(serveDir); err != nil || !info.IsDir() {
		return func() {}, nil
	}
	b := &inbox{stderr: c.Stderr, prefix: c.Prefix, arrived: make(chan struct{})}
	namedServer := service.NewServer(b.handler(c.Name))
	named, endNamed, err := service.ListenServed(serveDir, c.Name, namedServer)
	if err != nil {
		return nil, fmt.Errorf("cannot serve the inbox: %w", err)
	}
	if err := MakeDir(c.Dir); err != nil {
		named.Close()
		endNamed()
		return nil, err
	}
	// The directory is closed to others, so the mode of this socket opens
	// nothing. A stale socket is replaced, as for the name.
	local, err := service.ListenNamed(c.Dir, "inbox")
	if err != nil {
		named.Close()
		endNamed()
		return nil, fmt.Errorf("cannot serve the local address of the inbox: %w", err)
	}
	servers := map[net.Listener]*http.Server{
		named: namedServer,
		local: service.NewServer(http.HandlerFunc(b.take)),
	}
	for ln, srv := range servers {
		go srv.Serve(ln)
	}
	return func() {
		b.mu.Lock()
		b.ended = true
		unread := len(b.queue)
		b.mu.Unlock()
		// Close waits for no call. It fails a write that waits for its
		// reader, and the Take of that write then says its line.
		for _, srv := range servers {
			srv.Close()
		}
		b.answers.Wait()
		endNamed()
		if unread > 0 {
			fmt.Fprintf(c.Stderr, "%s: the inbox ends with messages that were not read: %d\n", c.Prefix, unread)
		}
	}, nil
}

// MakeDir makes the directory of the unix addresses, dir, when it is not there,
// and sets its mode to 0700. It refuses a dir that is a link or that another
// user owns.
func MakeDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("cannot make the directory of the addresses: %w", err)
	}
	// Chmod follows a link, so the directory is looked at as it is.
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("cannot look at the directory of the addresses: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("the directory of the addresses %s is a link or no directory", dir)
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("the directory of the addresses %s belongs to another user", dir)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("cannot close the directory of the addresses to others: %w", err)
	}
	return nil
}
