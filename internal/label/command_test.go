//go:build cgo

package label

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sealab/internal/bsky"
	"sealab/internal/service/servicetest"
)

// commandRig is a state directory, a key file and the flags that name them.
type commandRig struct {
	state, sock string
	args        []string
}

func newCommandRig(t *testing.T) *commandRig {
	t.Helper()
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.Mkdir(secret, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(secret, "key")
	if err := os.WriteFile(key, []byte(testKeyHex+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := t.TempDir()
	os.Chmod(state, 0o700)
	// A socket path is short, so the socket is in a directory of its own.
	sd, err := os.MkdirTemp("", "ls")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sd) })
	sock := filepath.Join(sd, "s.sock")
	return &commandRig{state, sock, []string{"--name", "label", "--socket", sock, "--state", state, "--key", key, "--did", didLabeler, "--value", "spam"}}
}

func (c *commandRig) with(extra ...string) []string {
	return append(append([]string{}, c.args...), extra...)
}

func runOnce(args []string) (int, string) {
	var stderr strings.Builder
	return func() (int, string) {
		code := 0
		if err := serve(context.Background(), args, io.Discard, &stderr); err != nil {
			code = 1
			stderr.WriteString(err.Error())
		}
		return code, stderr.String()
	}()
}

func TestTheProgramNeedsItsFlagsAndRefusesWhatItCannotServe(t *testing.T) {
	c := newCommandRig(t)
	without := func(flag string) []string {
		var out []string
		for i := 0; i < len(c.args); i += 2 {
			if c.args[i] != flag {
				out = append(out, c.args[i], c.args[i+1])
			}
		}
		return out
	}
	for _, f := range []string{"--name", "--socket", "--state", "--key", "--did", "--value"} {
		if code, msg := runOnce(without(f)); code != 1 || !strings.Contains(msg, "it needs") {
			t.Errorf("without %s: %d %q", f, code, msg)
		}
	}
	for _, bad := range [][]string{
		{"--value", "Spam"}, {"--value", "1spam"}, {"--value", "spam-"}, {"--value", "-spam"}, {"--value", "a_b"}, {"--value", strings.Repeat("a", 65)}, {"--value", ""}, {"--value", "!hide"},
		{"--value", "spam"}, // twice
		{"--did", "bot.example"}, {"--max-changes-per-hour", "-1"}, {"--max-changes-per-second", "-1"}, {"--max-streams", "0"}, {"extra"},
	} {
		args := c.with(bad...)
		if bad[0] == "--did" {
			args = append(without("--did"), bad...)
		}
		if code, msg := runOnce(args); code != 1 || msg == "" {
			t.Errorf("%v: %d %q", bad, code, msg)
		}
	}
	// The key follows the rules of the other key files, and an error shows none of it.
	zero := filepath.Join(filepath.Dir(c.args[7]), "zero")
	os.WriteFile(zero, []byte(strings.Repeat("0", 64)), 0o600)
	args := append(without("--key"), "--key", zero)
	if code, msg := runOnce(args); code != 1 || !strings.Contains(msg, "zero or not below") {
		t.Errorf("a zero key: %d %q", code, msg)
	}
	if _, err := os.Stat(filepath.Join(c.state, PublicDir)); err == nil {
		t.Error("a start that failed on its key made the public directory")
	}
	if !bsky.LabelValueForm.MatchString(strings.Repeat("a", 64)) || bsky.LabelValueForm.MatchString(strings.Repeat("a", 65)) {
		t.Error("a value has 1 to 64 characters")
	}
}

// start runs the program until the returned stop is called, and waits for
// both sockets.
func start(t *testing.T, args []string, state, sock string) (stderr *syncBuf, stop func() error) {
	t.Helper()
	stderr = &syncBuf{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, args, io.Discard, stderr) }()
	public := filepath.Join(state, PublicDir, PublicSocket)
	for i := 0; i < 500; i++ {
		select {
		case err := <-done:
			cancel()
			done <- err
			return stderr, func() error { return <-done }
		default:
		}
		c1, e1 := net.Dial("unix", sock)
		c2, e2 := net.Dial("unix", public)
		if e1 == nil {
			c1.Close()
		}
		if e2 == nil {
			c2.Close()
		}
		if e1 == nil && e2 == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return stderr, func() error { cancel(); return <-done }
}

func TestTheProgramServesTwoSocketsAndTheDatabaseIsNotInThePublicDirectory(t *testing.T) {
	c := newCommandRig(t)
	stderr, stop := start(t, c.args, c.state, c.sock)
	line := stderr.String()
	for _, want := range []string{"the label service serves", "did=" + didLabeler, "values=spam", "max_changes_per_hour=4000", "max_changes_per_second=4", "max_streams=64", "newest_seq=0",
		"public_key=" + publicKeyMultibase(testKey(t).PubKey())} {
		if !strings.Contains(line, want) {
			t.Errorf("the start line lacks %s: %s", want, line)
		}
	}
	if strings.Contains(line, testKeyHex) {
		t.Error("the start line holds the key")
	}
	st, err := os.Stat(filepath.Join(c.state, PublicDir))
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
		t.Errorf("the public directory: %v %v", st, err)
	}
	entries, _ := os.ReadDir(filepath.Join(c.state, PublicDir))
	if len(entries) != 1 || entries[0].Name() != "label.sock" {
		t.Errorf("the public directory holds %v, want the socket alone", entries)
	}
	if _, err := os.Stat(filepath.Join(c.state, storeFile)); err != nil {
		t.Errorf("the database is not below the state directory: %v", err)
	}
	// A call on the first socket, and a read on the public one.
	post := servicetest.Post(t, c.sock, "/", "/label/Apply", strings.NewReader(pair(subjectA, "spam")))
	body, _ := io.ReadAll(post.Body)
	post.Body.Close()
	if post.StatusCode != 200 || !strings.Contains(string(body), `"changed":true`) {
		t.Errorf("Apply: %d %s", post.StatusCode, body)
	}
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(c.state, PublicDir, PublicSocket))
	}}}
	resp, err := client.Get("http://label" + queryPath)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), subjectA) {
		t.Errorf("queryLabels: %d %s", resp.StatusCode, body)
	}
	if err := stop(); err != nil {
		t.Errorf("a stop ends with %v", err)
	}
	// The second start names the newest number, and another DID stops it.
	stderr, stop = start(t, c.args, c.state, c.sock)
	if !strings.Contains(stderr.String(), "newest_seq=1") {
		t.Errorf("the second start line: %s", stderr)
	}
	stop()
	other := strings.Replace(strings.Join(c.args, "\x00"), didLabeler, "did:plc:zzzzzzzzzzzzzzzzzzzzzzzz", 1)
	if code, msg := runOnce(strings.Split(other, "\x00")); code != 1 || !strings.Contains(msg, "DID") {
		t.Errorf("another DID: %d %q", code, msg)
	}
}

func TestTheFlagAppealsServesThePathsAndNamesTheDirectory(t *testing.T) {
	c := newCommandRig(t)
	for _, bad := range []string{"plc.directory", "https://plc.directory/", "ftp://plc.directory", "https://u@plc.directory", "https://plc.directory?x"} {
		if code, msg := runOnce(c.with("--appeals", "--insecure-directory-upstream", bad)); code != 1 || !strings.Contains(msg, "--insecure-directory-upstream") {
			t.Errorf("%s: %d %q", bad, code, msg)
		}
	}
	for _, origin := range []string{DefaultDirectory, "http://127.0.0.1:1"} {
		if code, msg := runOnce(c.with("--insecure-directory-upstream", origin)); code != 1 || !strings.Contains(msg, "--appeals") {
			t.Errorf("the directory without --appeals: %d %q", code, msg)
		}
	}
	if DefaultDirectory != "https://plc.directory" {
		t.Errorf("the default is %q", DefaultDirectory)
	}
	const warning = "the service calls a directory origin that is not the default"
	for _, s := range []struct {
		args          []string
		origin        string
		warns         bool
		status, other int
	}{
		{nil, "", false, 404, 404},
		{[]string{"--appeals"}, DefaultDirectory, false, 405, 401},
		{[]string{"--appeals", "--insecure-directory-upstream", "http://127.0.0.1:1"}, "http://127.0.0.1:1", true, 405, 401},
	} {
		stderr, stop := start(t, c.with(s.args...), c.state, c.sock)
		line := stderr.String()
		if has := strings.Contains(line, "directory_origin="); has != (s.origin != "") || !strings.Contains(line, s.origin) {
			t.Errorf("%v: the start line is %s", s.args, line)
		}
		if strings.Contains(line, warning) != s.warns {
			t.Errorf("%v: the warning: %s", s.args, line)
		}
		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(c.state, PublicDir, PublicSocket))
		}}}
		for _, path := range []string{"/xrpc/tools.ozone.inbox.appealActionedSubject", "/xrpc/com.atproto.moderation.createReport"} {
			for method, want := range map[string]int{"GET": s.status, "POST": s.other} {
				req, _ := http.NewRequest(method, "http://label"+path, strings.NewReader("{}"))
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
				if resp.StatusCode != want {
					t.Errorf("%v: %s %s: %d, want %d", s.args, method, path, resp.StatusCode, want)
				}
			}
		}
		if err := stop(); err != nil {
			t.Errorf("%v: %v", s.args, err)
		}
	}
}
