package proxy

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// inboxScript is holdScript, and says which sockets of the inbox were there when
// the command started.
const inboxScript = `if [ -S "$DIR/serve/inbox.sock" ]; then : > "$DIR/name-up"; fi
if [ -S "$DIR/addr/inbox.sock" ]; then : > "$DIR/local-up"; fi
` + holdScript

// inboxRun is a run that asks for the inbox, with a directory of the test as
// the directory of the served names.
func inboxRun(t *testing.T) *run {
	t.Helper()
	r := newRun(t, servicetest.Listen(t, holdsAnthropic(anthropicService)), inboxScript)
	r.c.Inbox = true
	r.c.ServeDir = r.path("serve")
	if err := os.Mkdir(r.c.ServeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return r
}

// served is a client of the served name, as the Linker calls it.
func (r *run) served(name string) *http.Client {
	return unixClient(filepath.Join(r.c.ServeDir, name+".sock"))
}

// local is a client of the local address of the inbox.
func (r *run) local() *http.Client {
	return unixClient(filepath.Join(r.c.Dir, "inbox.sock"))
}

// request sends one request, with the caller's path from when it is not "",
// and returns the status and the body of the answer.
func request(t *testing.T, client *http.Client, method, path, from, body string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://sealab"+path, strings.NewReader(body))
	if err != nil {
		t.Error(err)
		return 0, ""
	}
	if from != "" {
		req.Header.Set(service.ScopeHeader, from)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Errorf("%s %s: %v", method, path, err)
		return 0, ""
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Errorf("%s %s: %v", method, path, err)
	}
	return resp.StatusCode, strings.TrimSpace(string(answer))
}

func (r *run) send(t *testing.T, from, text string) (int, string) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"text": text})
	return request(t, r.served("inbox"), "POST", "/inbox/Send", from, string(body))
}

type taken struct {
	From string `json:"from"`
	Text string `json:"text"`
	At   string `json:"at"`
}

// take calls Take and returns the messages. It fails the test for an answer
// that holds no list.
func (r *run) take(t *testing.T, body string) []taken {
	t.Helper()
	status, answer := request(t, r.local(), "POST", "/Take", "", body)
	var out struct {
		Messages []taken `json:"messages"`
	}
	if err := service.Decode([]byte(answer), &out); status != http.StatusOK || err != nil || out.Messages == nil {
		t.Errorf("Take %s: status %d, %q, %v", body, status, answer, err)
	}
	return out.Messages
}

func texts(messages []taken) []string {
	var out []string
	for _, m := range messages {
		out = append(out, m.Text)
	}
	return out
}

// errorCode is the code of an answer that is an error of sealab's own.
func errorCode(t *testing.T, answer string) string {
	t.Helper()
	code, _, ok := sealabError([]byte(answer))
	if !ok {
		t.Errorf("not an error of sealab's own: %q", answer)
	}
	return code
}

// ended fails the test unless the run ends with the status of holdScript.
func ended(t *testing.T, status int, err error) {
	t.Helper()
	if status != 3 || err != nil {
		t.Fatalf("status %d, %v", status, err)
	}
}

// A bad name ends the proxy also in a task with no directory of served names:
// the maker's mistake shows before the maker asks for that directory.
func TestABadNameOfTheInboxEndsTheProxyWithNoDirectoryToo(t *testing.T) {
	r := inboxRun(t)
	os.Remove(r.c.ServeDir)
	r.c.Environ = append(r.c.Environ, "SEALAB_INBOX=no name")
	if status, err := r.runBounded(t); status != 1 || err == nil || r.ran() {
		t.Errorf("status %d, %v, ran %v", status, err, r.ran())
	}
}

// Without the flag the proxy binds nothing, and reads no variable of the inbox:
// a value that is no name costs nothing.
func TestWithoutTheFlagTheProxyBindsNoSocketOfAnInbox(t *testing.T) {
	for _, value := range []string{"mine", "no name"} {
		r := inboxRun(t)
		r.c.Inbox = false
		r.c.Environ = append(r.c.Environ, "SEALAB_INBOX="+value)
		status, err := r.during(t, func() {
			if entries, err := os.ReadDir(r.c.ServeDir); err != nil || len(entries) != 0 {
				t.Errorf("the directory of servers holds %v, %v", entries, err)
			}
			if _, err := os.Lstat(filepath.Join(r.c.Dir, "inbox.sock")); err == nil {
				t.Error("the local address is there")
			}
		})
		ended(t, status, err)
	}
}

// With the flag and no directory of served names, there is no inbox, the proxy
// says nothing, and the command runs.
func TestWithNoDirectoryOfServedNamesThereIsNoInbox(t *testing.T) {
	for _, file := range []bool{false, true} {
		r := inboxRun(t)
		os.Remove(r.c.ServeDir)
		if file {
			os.WriteFile(r.c.ServeDir, nil, 0o600)
		}
		status, err := r.during(t, func() {
			if _, err := os.Lstat(filepath.Join(r.c.Dir, "inbox.sock")); err == nil {
				t.Error("the local address is there")
			}
		})
		ended(t, status, err)
		if !r.ran() || r.errput() != "" {
			t.Errorf("ran %v, stderr %q", r.ran(), r.errput())
		}
	}
}

// Both sockets are there when the command starts, the served one with the mode
// that the system dials, and neither is there after the end.
func TestTheInboxIsServedBeforeTheCommandStarts(t *testing.T) {
	r := inboxRun(t)
	name := filepath.Join(r.c.ServeDir, "inbox.sock")
	// A socket that an earlier run left is replaced.
	stale, err := net.Listen("unix", name)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	stale.Close()
	status, err := r.during(t, func() {
		for _, up := range []string{"name-up", "local-up"} {
			if _, err := os.Stat(r.path(up)); err != nil {
				t.Errorf("%s: the socket was not there at the start", up)
			}
		}
		if info, err := os.Stat(name); err != nil || info.Mode().Perm() != 0o666 {
			t.Errorf("the served socket: %v, %v", info, err)
		}
	})
	ended(t, status, err)
	for _, path := range []string{name, filepath.Join(r.c.Dir, "inbox.sock")} {
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("%s is there after the end", path)
		}
	}
}

// A socket of the inbox that cannot be made ends the proxy: the command would
// run with no inbox, or with one that nothing reads.
func TestASocketOfTheInboxThatCannotBeMadeEndsTheProxy(t *testing.T) {
	for _, local := range []bool{false, true} {
		r := inboxRun(t)
		dir := r.c.ServeDir
		if local {
			dir = r.c.Dir
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		path := filepath.Join(dir, "inbox.sock")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		status, err := r.runBounded(t)
		if status != 1 || err == nil || !strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "\n") || r.ran() {
			t.Errorf("%s: status %d, %v, ran %v", path, status, err, r.ran())
		}
	}
}

func TestTheVariableNamesTheInbox(t *testing.T) {
	// 84 bytes is the most of a name that a daemon serves.
	for value, name := range map[string]string{"": "inbox", "mine": "mine", "a.b": "a.b", strings.Repeat("a", 84): strings.Repeat("a", 84)} {
		r := inboxRun(t)
		// A shorter directory, so that the path of the longest name fits.
		r.c.ServeDir = shortDir(t)
		r.c.Environ = append(r.c.Environ, "SEALAB_INBOX="+value)
		status, err := r.during(t, func() {
			if got, answer := request(t, r.served(name), "GET", "/"+name, "/a", ""); got != http.StatusOK {
				t.Errorf("GET /%s: %d %s", name, got, answer)
			}
		})
		ended(t, status, err)
	}
	for _, value := range []string{"no name", "a/b", "a\nb", "sealab", "SeaLab.inbox", strings.Repeat("a", 85)} {
		r := inboxRun(t)
		r.c.Environ = append(r.c.Environ, "SEALAB_INBOX="+value)
		status, err := r.runBounded(t)
		if status != 1 || err == nil || !strings.Contains(err.Error(), "SEALAB_INBOX") || strings.Contains(err.Error(), "\n") || r.ran() {
			t.Errorf("%q: status %d, %v, ran %v", value, status, err, r.ran())
		}
	}
}

func TestTheInboxDescribesItself(t *testing.T) {
	r := inboxRun(t)
	status, err := r.during(t, func() {
		got, answer := request(t, r.served("inbox"), "GET", "/inbox", "/a", "")
		var d struct {
			Service, Protocol, Description string
			Endpoints                      []struct {
				Name        string
				InputSchema json.RawMessage
				Examples    []json.RawMessage
			}
		}
		if err := json.Unmarshal([]byte(answer), &d); got != http.StatusOK || err != nil {
			t.Fatalf("GET /inbox: %d %s %v", got, answer, err)
		}
		if d.Service != "inbox" || d.Protocol != "sealab.olix0r.net/inbox/v1" || d.Description == "" ||
			len(d.Endpoints) != 1 || d.Endpoints[0].Name != "Send" || len(d.Endpoints[0].InputSchema) == 0 || len(d.Endpoints[0].Examples) != 1 {
			t.Errorf("the description: %s", answer)
		}
		for _, from := range []string{"", "a"} {
			got, answer := request(t, r.served("inbox"), "GET", "/inbox", from, "")
			if got != http.StatusBadRequest || errorCode(t, answer) != "invalid_argument" {
				t.Errorf("GET /inbox from %q: %d %s", from, got, answer)
			}
		}
	})
	ended(t, status, err)
}

// The bound of a text is in bytes: "é" has two.
func TestSendTakesATextOfAtMost65536Bytes(t *testing.T) {
	r := inboxRun(t)
	edge := strings.Repeat("é", 32768)
	status, err := r.during(t, func() {
		for _, text := range []string{"x", edge} {
			if got, answer := r.send(t, "/a", text); got != http.StatusOK || answer != "{}" {
				t.Errorf("Send of %d bytes: %d %.100s", len(text), got, answer)
			}
		}
		long, _ := json.Marshal(map[string]string{"text": edge + "x"})
		for _, body := range []string{string(long), `{"text":""}`, `{}`, ``, `{"text":1}`, `{"text":null}`, `{"text":"a","more":1}`, `{"Text":"a"}`, `"a"`} {
			got, answer := request(t, r.served("inbox"), "POST", "/inbox/Send", "/a", body)
			if got != http.StatusBadRequest || errorCode(t, answer) != "invalid_argument" {
				t.Errorf("Send %.40s: %d %.100s", body, got, answer)
			}
		}
		if got := texts(r.take(t, "{}")); !slices.Equal(got, []string{"x", edge}) {
			t.Errorf("the queue holds %d messages", len(got))
		}
	})
	ended(t, status, err)
}

func TestTheQueueHoldsAtMost64MessagesWithTheirCallerAndTime(t *testing.T) {
	r := inboxRun(t)
	status, err := r.during(t, func() {
		before := time.Now().UTC().Truncate(time.Second)
		for i := range 64 {
			if got, answer := r.send(t, "/a/b", string(rune('0'+i))); got != http.StatusOK {
				t.Fatalf("Send %d: %d %s", i, got, answer)
			}
		}
		got, answer := r.send(t, "/a/b", "more")
		if got != http.StatusServiceUnavailable || errorCode(t, answer) != "unavailable" || !strings.Contains(answer, "the inbox is full") {
			t.Errorf("Send into a full queue: %d %s", got, answer)
		}
		messages := r.take(t, "{}")
		if len(messages) != 64 {
			t.Fatalf("Take gave %d messages", len(messages))
		}
		for i, m := range messages {
			at, err := time.Parse("2006-01-02T15:04:05Z", m.At)
			if m.From != "/a/b" || m.Text != string(rune('0'+i)) || err != nil || at.Before(before) || at.After(time.Now()) {
				t.Errorf("message %d: %+v", i, m)
			}
		}
		// A Take removes what it gives, and the queue has room again.
		if got, answer := r.send(t, "/", "more"); got != http.StatusOK {
			t.Errorf("Send after Take: %d %s", got, answer)
		}
		if got := r.take(t, "{}"); len(got) != 1 || got[0].From != "/" || got[0].Text != "more" {
			t.Errorf("the second Take: %+v", got)
		}
	})
	ended(t, status, err)
}

func TestTheLocalAddressIsNoKind(t *testing.T) {
	r := inboxRun(t)
	r.c.Require = []string{"inbox"}
	if status, err := r.runBounded(t); status != 1 || err == nil || !strings.Contains(err.Error(), "unknown kind") {
		t.Errorf("status %d, %v", status, err)
	}
	if _, ok := Lookup("inbox"); ok {
		t.Error("Kinds holds the inbox")
	}
}

func TestTakeWaitsForAMessageOrForTheEndOfTheWait(t *testing.T) {
	r := inboxRun(t)
	status, err := r.during(t, func() {
		start := time.Now()
		if got := r.take(t, `{"wait":0}`); len(got) != 0 {
			t.Errorf("Take of an empty queue: %+v", got)
		}
		if got := r.take(t, `{"wait":1}`); len(got) != 0 || time.Since(start) < time.Second {
			t.Errorf("a wait that ends: %+v after %v", got, time.Since(start))
		}
		sent := make(chan struct{})
		go func() {
			defer close(sent)
			time.Sleep(200 * time.Millisecond)
			r.send(t, "/a", "later")
		}()
		if got := texts(r.take(t, `{"wait":3600}`)); !slices.Equal(got, []string{"later"}) {
			t.Errorf("a Take that waits: %v", got)
		}
		<-sent
	})
	ended(t, status, err)
}

func TestEachMessageGoesToOneOfTwoTakesAtOnce(t *testing.T) {
	r := inboxRun(t)
	status, err := r.during(t, func() {
		got := make(chan []taken, 2)
		for range 2 {
			go func() { got <- r.take(t, `{"wait":1}`) }()
		}
		time.Sleep(200 * time.Millisecond)
		r.send(t, "/a", "one")
		first, second := <-got, <-got
		if all := append(texts(first), texts(second)...); !slices.Equal(all, []string{"one"}) {
			t.Errorf("the two Takes gave %v", all)
		}
	})
	ended(t, status, err)
}

func TestATakeWhoseCallerGoesAwayTakesNoMessage(t *testing.T) {
	r := inboxRun(t)
	status, err := r.during(t, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		req, _ := http.NewRequestWithContext(ctx, "POST", "http://sealab/Take", strings.NewReader(`{"wait":3600}`))
		if resp, err := r.local().Do(req); err == nil {
			t.Errorf("the Take answered %d", resp.StatusCode)
			resp.Body.Close()
		}
		// The server learns of the closed connection a moment later.
		time.Sleep(200 * time.Millisecond)
		r.send(t, "/a", "kept")
		if got := texts(r.take(t, "{}")); !slices.Equal(got, []string{"kept"}) {
			t.Errorf("the next Take gave %v", got)
		}
		if got := r.errput(); got != "" {
			t.Errorf("stderr %q", got)
		}
	})
	ended(t, status, err)
}

// A caller that reads nothing and closes leaves an answer that cannot be
// written. The answer is larger than what the socket holds.
func TestAnAnswerThatCannotBeWrittenIsSaidInOneLine(t *testing.T) {
	r := inboxRun(t)
	status, err := r.during(t, func() {
		for range 64 {
			r.send(t, "/a", strings.Repeat("s", 65536))
		}
		conn, err := net.Dial("unix", filepath.Join(r.c.Dir, "inbox.sock"))
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(conn, "POST /Take HTTP/1.1\r\nHost: sealab\r\nContent-Length: 2\r\n\r\n{}")
		// The first byte of the answer says that the Take has its messages.
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := conn.Read(make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		conn.Close()
		for range 500 {
			if r.errput() != "" {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if got := r.take(t, "{}"); len(got) != 0 {
			t.Errorf("%d messages are still there", len(got))
		}
	})
	ended(t, status, err)
	if got, want := r.errput(), "sealab-proxy: the answer to a Take cannot be written, and its messages are lost: 64\n"; got != want {
		t.Errorf("stderr %q, want %q", got, want)
	}
}

func TestAnyOtherRequestOfTheLocalAddressGetsAnErrorOfSealabsForm(t *testing.T) {
	r := inboxRun(t)
	status, err := r.during(t, func() {
		r.send(t, "/a", "kept")
		for _, c := range []struct{ method, path, body, code string }{
			{"GET", "/", "", "not_found"},
			{"GET", "/Take", "", "invalid_argument"},
			{"OPTIONS", "*", "", "not_found"},
			{"POST", "/Send", `{"text":"a"}`, "not_found"},
			{"POST", "/Take/", `{}`, "not_found"},
			{"POST", "/inbox/Send", `{"text":"a"}`, "not_found"},
			{"POST", "/Take", ``, "invalid_argument"},
			{"POST", "/Take", `[]`, "invalid_argument"},
			{"POST", "/Take", `{} {}`, "invalid_argument"},
			{"POST", "/Take", `{"more":1}`, "invalid_argument"},
			{"POST", "/Take", `{"wait":-1}`, "invalid_argument"},
			{"POST", "/Take", `{"wait":3601}`, "invalid_argument"},
			{"POST", "/Take", `{"wait":1.5}`, "invalid_argument"},
			{"POST", "/Take", `{"wait":"1"}`, "invalid_argument"},
			{"POST", "/Take", `{"wait":null}`, "invalid_argument"},
		} {
			client := r.local()
			var answer string
			if c.path == "*" {
				conn, err := net.Dial("unix", filepath.Join(r.c.Dir, "inbox.sock"))
				if err != nil {
					t.Fatal(err)
				}
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				io.WriteString(conn, "OPTIONS * HTTP/1.1\r\nHost: sealab\r\nConnection: close\r\n\r\n")
				all, _ := io.ReadAll(conn)
				conn.Close()
				_, answer, _ = strings.Cut(string(all), "\r\n\r\n")
			} else {
				_, answer = request(t, client, c.method, c.path, "", c.body)
			}
			if got := errorCode(t, strings.TrimSpace(answer)); got != c.code {
				t.Errorf("%s %s %s: %q, want the code %s", c.method, c.path, c.body, answer, c.code)
			}
		}
		if got := texts(r.take(t, "{}")); !slices.Equal(got, []string{"kept"}) {
			t.Errorf("the queue holds %v", got)
		}
	})
	ended(t, status, err)
}

// An open Take, an open Send and their sockets do not hold the end. The proxy
// says how many messages nobody read.
func TestTheProxyEndsWithItsCommandAndSaysHowManyMessagesWereNotRead(t *testing.T) {
	r := inboxRun(t)
	var open []net.Conn
	dial := func(path, head string) {
		conn, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, conn)
		io.WriteString(conn, head)
	}
	status, err := r.during(t, func() {
		// A Send whose body never ends.
		dial(filepath.Join(r.c.ServeDir, "inbox.sock"), "POST /inbox/Send HTTP/1.1\r\nHost: sealab\r\nSealab-Realm: /a\r\nContent-Length: 100\r\n\r\n{")
		r.send(t, "/a", "one")
		r.send(t, "/a", "two")
		time.Sleep(100 * time.Millisecond)
	})
	ended(t, status, err)
	if got, want := r.errput(), "sealab-proxy: the inbox ends with messages that were not read: 2\n"; got != want {
		t.Errorf("stderr %q, want %q", got, want)
	}

	// An open Take holds nothing either, and an empty queue is no line.
	r = inboxRun(t)
	status, err = r.during(t, func() {
		dial(filepath.Join(r.c.Dir, "inbox.sock"), "POST /Take HTTP/1.1\r\nHost: sealab\r\nContent-Length: 13\r\n\r\n{\"wait\":3600}")
		time.Sleep(100 * time.Millisecond)
	})
	ended(t, status, err)
	if r.errput() != "" {
		t.Errorf("stderr %q", r.errput())
	}
	for _, c := range open {
		c.Close()
	}
}

// A text is content of a task: it is in no line, no log and no telemetry of the
// proxy's.
func TestNoTextOfAMessageIsInWhatTheProxyWrites(t *testing.T) {
	var logged syncBuffer
	oldLog, oldSlog := log.Writer(), slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	log.SetOutput(&logged)
	t.Cleanup(func() { slog.SetDefault(oldSlog); log.SetOutput(oldLog) })

	const secret = "aVerySecretText"
	rl := holdsTelemetry(host.TelemetryWriteName)
	r := inboxRun(t)
	r.c.Socket = servicetest.Listen(t, rl)
	r.c.otlpAddress = freeAddress(t)
	status, err := r.during(t, func() {
		r.send(t, "/a", secret)
		r.take(t, "{}")
		for range 65 {
			r.send(t, "/a", secret)
		}
	})
	ended(t, status, err)
	for where, got := range map[string]string{"stderr": r.errput(), "stdout": r.out(), "the log": logged.String()} {
		if strings.Contains(got, secret) {
			t.Errorf("%s holds the text: %.200q", where, got)
		}
	}
	// The proxy sends no telemetry of its own, and no call at all.
	if seen := rl.seen(); len(seen) != 0 {
		t.Errorf("the realm saw %+v", seen)
	}
	if !strings.Contains(r.errput(), "not read: 64") {
		t.Errorf("the run left no messages: %q", r.errput())
	}
}
