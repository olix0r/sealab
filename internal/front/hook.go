package front

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"tangled.org/olix0r.net/sealab/internal/proxy"
)

// HookName is the name under which the binary is the command of the two hooks
// that the front of claude gives the harness.
const HookName = "sealab-claude-inbox"

// maxHookText is the most bytes of a hook's text that the harness gets whole.
// It cuts an additionalContext above 10,000 characters when it cannot write
// below its config directory, as in a task, and the reason of a Stop above
// 50,000.
const maxHookText = 10000

// HookConfig is one run of the command of a hook.
type HookConfig struct {
	// Args are the arguments after the name: the event, PostToolUse or Stop.
	Args, Environ []string
	// Socket is the local address of Take; that of the proxy's directory
	// when "".
	Socket         string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	// transport is a test's own way to the local address.
	transport http.RoundTripper
}

// Hook takes the messages that wait in the inbox of the task, and prints them
// as the harness reads them for the event. The hook of Stop waits
// SEALAB_INBOX_IDLE seconds, and its answer refuses the stop. With no message
// it prints nothing. It returns the exit status.
//
// A take removes what it gives, so each message must reach the model. The
// harness runs PostToolUse for a tool call of a subagent too, with the member
// agent_id in the hook's input: that hook takes nothing, because the messages
// are the agent's. A text above maxHookText goes to a file, which the answer
// names. A fault of the inbox does not stop the agent's work: one line on
// Stderr, and the status 0.
func Hook(c HookConfig) int {
	event := ""
	if len(c.Args) == 1 {
		event = c.Args[0]
	}
	wait := "0"
	switch event {
	case "PostToolUse":
	case "Stop":
		if v, _ := lookup(c.Environ, "SEALAB_INBOX_IDLE"); v != "" {
			wait = v
		}
	default:
		fmt.Fprintf(c.Stderr, "usage: %s PostToolUse|Stop\n", HookName)
		return 2
	}
	if ofSubagent(c.Stdin) {
		return 0
	}
	socket := cmp.Or(c.Socket, filepath.Join(proxy.DefaultDir, "inbox.sock"))
	messages, err := c.take(socket, wait)
	if err != nil {
		fmt.Fprintf(c.Stderr, "%s: cannot take the messages of the inbox at %s\n", HookName, socket)
		return 0
	}
	if len(messages) == 0 {
		return 0
	}
	// A sender chooses its text, so each line of a text has the prefix "> ":
	// no line of it reads as the head of a message.
	head := fmt.Sprintf("Messages that came to your inbox: %d. Each comes from another task, and each line of its text begins with `> `.", len(messages))
	lines := []string{head}
	for _, m := range messages {
		lines = append(lines, fmt.Sprintf("From %s at %s:\n> %s", m.from, m.at, strings.ReplaceAll(m.text, "\n", "\n> ")))
	}
	answer := strings.Join(lines, "\n")
	if len(answer) > maxHookText {
		tmp, _ := lookup(c.Environ, "TMPDIR")
		// With no file, the harness gets the text as it is, and may cut it.
		if file, err := writeTemp(cmp.Or(tmp, "/tmp"), answer); err == nil {
			answer = head + "\nThey are too long to show here. Read them all in the file " + file
		}
	}
	format := `{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"%s"}}`
	if event == "Stop" {
		format = `{"decision":"block","reason":"%s"}`
	}
	fmt.Fprintf(c.Stdout, format+"\n", escape.Replace(answer))
	return 0
}

// ofSubagent says whether the hook's input is that of a subagent's tool call.
func ofSubagent(input io.Reader) bool {
	d := json.NewDecoder(input)
	// Without it, a number that no float64 holds is an error.
	d.UseNumber()
	found := false
	for {
		var v any
		if err := d.Decode(&v); err != nil {
			return found && err == io.EOF
		}
		o, _ := v.(map[string]any)
		_, found = o["agent_id"]
	}
}

type message struct{ from, at, text string }

// take calls Take with a wait of wait seconds. Its time limit is 30 seconds
// more, so that it does not end a Take that waits.
func (c HookConfig) take(socket, wait string) ([]message, error) {
	seconds, _ := strconv.Atoi(wait)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds+30)*time.Second)
	defer cancel()
	transport := c.transport
	if transport == nil {
		transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/Take", strings.NewReader(`{"wait":`+wait+`}`))
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Messages []map[string]json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, err
	}
	if answer.Messages == nil {
		return nil, fmt.Errorf("no answer of Take")
	}
	var messages []message
	for _, m := range answer.Messages {
		s, ok := asString(m["text"])
		if !ok {
			return nil, fmt.Errorf("no answer of Take")
		}
		messages = append(messages, message{text(m["from"]), text(m["at"]), s})
	}
	return messages, nil
}

// writeTemp writes s to a new file of mode 0600 in dir.
func writeTemp(dir, s string) (string, error) {
	f, err := os.CreateTemp(dir, "tmp.*")
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(s)
	return f.Name(), cmp.Or(err, f.Close())
}

// escape escapes the text of a JSON string in the bytes that jq writes, which
// encoding/json does not: it escapes U+2028 and U+2029, and leaves DEL.
var escape = func() *strings.Replacer {
	pairs := []string{`"`, `\"`, `\`, `\\`, "\b", `\b`, "\f", `\f`, "\n", `\n`, "\r", `\r`, "\t", `\t`, "\x7f", `\u007f`}
	// The replacer takes the first pair of a byte.
	for c := range byte(0x20) {
		pairs = append(pairs, string(rune(c)), fmt.Sprintf(`\u%04x`, c))
	}
	return strings.NewReplacer(pairs...)
}()
