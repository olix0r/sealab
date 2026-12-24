package proxy

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/service"
	"tangled.org/olix0r.net/sealab/service/servicetest"
)

// inboxRun is a run that asks for the inbox, with a directory of the test as
// the directory of the served names.
func inboxRun(t *testing.T) *run {
	t.Helper()
	r := newRun(t, servicetest.Listen(t, holdsAnthropic(anthropicService)), holdScript)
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

// ended fails the test unless the run ends with the status of holdScript.
func ended(t *testing.T, status int, err error) {
	t.Helper()
	if status != 3 || err != nil {
		t.Fatalf("status %d, %v", status, err)
	}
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
