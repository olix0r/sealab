//go:build cgo

package label

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/bsky"
	"tangled.org/olix0r.net/sealab/internal/host"
	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

// commandRig is a state directory, a key file and the flags that name them.
type commandRig struct {
	state, sock, services string
	args                  []string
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
	// The directory above that of the socket is the directory of the services.
	sock := host.SocketPath(sd, "label")
	if err := os.Mkdir(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	return &commandRig{state, sock, sd, []string{"--name", "label", "--socket", sock, "--state", state, "--key", key, "--did", didLabeler, "--value", "spam"}}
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
	for _, f := range []string{"--name", "--state", "--key", "--did", "--value"} {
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

func TestTheFlagAppealsTakesTheNameOfAnotherService(t *testing.T) {
	c := newCommandRig(t)
	for _, bad := range []string{"", "label", "sealab.realm", "a b", "../x", "a/b", "/a", "bsky.", "--value", strings.Repeat("a", 49)} {
		if code, msg := runOnce(c.with("--appeals", bad)); code != 1 || !strings.Contains(msg, "appeals") {
			t.Errorf("%q: %d %q", bad, code, msg)
		}
	}
	// A socket in the directory of the name is the labeler's own.
	own := append([]string{}, c.args...)
	own[1] = "other"
	if code, msg := runOnce(append(own, "--appeals", "label")); code != 1 || !strings.Contains(msg, "own socket") {
		t.Errorf("its own socket: %d %q", code, msg)
	}
	// Its own name is refused also when its socket is in another directory.
	if code, msg := runOnce(append(own, "--appeals", "other")); code != 1 || !strings.Contains(msg, "names this service") {
		t.Errorf("its own name: %d %q", code, msg)
	}
	if code, msg := runOnce(c.with("--appeals", "bsky.read", "--insecure-directory-upstream", "http://127.0.0.1:1")); code != 1 || !strings.Contains(msg, "insecure-directory-upstream") {
		t.Errorf("a flag for a directory: %d %q", code, msg)
	}
	for _, s := range []struct {
		args          []string
		status, other int
	}{
		{nil, 404, 404},
		{[]string{"--appeals", "bsky.read"}, 405, 401},
	} {
		// No service has the name, and the start neither fails nor waits.
		stderr, stop := start(t, c.with(s.args...), c.state, c.sock)
		line := stderr.String()
		if has := strings.Contains(line, "key_service=bsky.read\n"); has != (len(s.args) > 0) || strings.Contains(line, "level=WARN") {
			t.Errorf("%v: the start line is %s", s.args, line)
		}
		for _, path := range []string{"/xrpc/tools.ozone.inbox.appealActionedSubject", "/xrpc/com.atproto.moderation.createReport"} {
			for method, want := range map[string]int{"GET": s.status, "POST": s.other} {
				if got, body := c.public(t, method, path, "", "{}"); got != want {
					t.Errorf("%v: %s %s: %d %s, want %d", s.args, method, path, got, body, want)
				}
			}
		}
		if err := stop(); err != nil {
			t.Errorf("%v: %v", s.args, err)
		}
	}
}

// public makes one request to the public socket.
func (c *commandRig) public(t *testing.T, method, path, token, body string) (int, string) {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(c.state, PublicDir, PublicSocket))
	}}}
	req, err := http.NewRequest(method, "http://label"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestASignedAppealBecomesANegationThroughTheRealReadService runs the program
// with the read service of Bluesky beside it, on the sockets where two units
// have them, and a stand-in for the directory of the accounts alone.
func TestASignedAppealBecomesANegationThroughTheRealReadService(t *testing.T) {
	key, stale := newK256(t), newK256(t)
	document := func(k signer) string {
		return jsonText(obj{"@context": []string{"https://www.w3.org/ns/did/v1"}, "id": subjectA, "verificationMethod": []obj{
			{"id": subjectA + "#atproto", "type": "Multikey", "controller": subjectA, "publicKeyMultibase": k.multikey},
		}})
	}
	var mu sync.Mutex
	var hits []string
	status, doc := 200, document(stale)
	directory := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		hits = append(hits, r.Method+" "+r.RequestURI)
		w.WriteHeader(status)
		io.WriteString(w, doc)
	}))
	defer directory.Close()
	set := func(s int, d string) {
		mu.Lock()
		defer mu.Unlock()
		status, doc = s, d
	}
	origin, err := bsky.ParseOrigin(directory.URL)
	if err != nil {
		t.Fatal(err)
	}
	c := newCommandRig(t)
	stderr, stop := start(t, c.with("--appeals", "bsky.read"), c.state, c.sock)
	defer stop()
	post := servicetest.Post(t, c.sock, "/", "/label/Apply", strings.NewReader(pair(subjectA, "spam")))
	post.Body.Close()
	if post.StatusCode != 200 {
		t.Fatalf("Apply: %d", post.StatusCode)
	}
	appeal := func(what, did string, want int, name string) {
		t.Helper()
		now := time.Now().Unix()
		token := key.tokenOf(obj{"typ": "JWT", "alg": key.alg}, obj{"iss": did, "aud": didLabeler, "lxm": appealMethod, "iat": now, "exp": now + 60})
		got, body := c.public(t, "POST", "/xrpc/"+appealMethod, token, jsonText(bodyOf(appealMethod, did)))
		if got != want || !strings.Contains(body, name) {
			t.Errorf("%s: %d %s, want %d %s", what, got, body, want, name)
		}
	}
	appeal("the read service is down", subjectA, 502, "UpstreamFailure")

	sock := host.SocketPath(c.services, "bsky.read")
	if err := os.Mkdir(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	read := bsky.New(bsky.Config{Name: "bsky.read", Origin: origin, ImageOrigin: origin, DirectoryOrigin: origin})
	go func() { done <- service.ServeUnix(ctx, sock, &http.Server{Handler: service.Handler(read)}) }()
	defer func() { cancel(); <-done }()
	for i := 0; ; i++ {
		if conn, err := net.Dial("unix", sock); err == nil {
			conn.Close()
			break
		} else if i > 500 {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	appeal("an account with no label", subjectB, 403, "NotAppealable")
	mu.Lock()
	early := slices.Clone(hits)
	mu.Unlock()
	if len(early) != 0 {
		t.Errorf("requests to the directory before the first lookup: %v", early)
	}
	appeal("the key of the document is another", subjectA, 401, "BadJwtSignature")
	set(200, jsonText(obj{"id": subjectA}))
	appeal("a document with no key", subjectA, 401, "BadJwtSignature")
	set(404, `{"message":"their-text"}`)
	appeal("no such account", subjectA, 401, "BadJwtSignature")
	set(500, "")
	appeal("the directory fails", subjectA, 502, "UpstreamFailure")
	set(200, "their-text")
	appeal("the directory gives no document", subjectA, 502, "UpstreamFailure")
	set(200, document(key))
	appeal("the good key", subjectA, 200, `"labelRemoved"`)
	mu.Lock()
	defer mu.Unlock()
	if len(hits) != 6 || slices.ContainsFunc(hits, func(h string) bool { return h != "GET /"+subjectA }) {
		t.Errorf("the requests to the directory: %v", hits)
	}
	if _, body := c.public(t, "GET", queryPath+"?uriPatterns=*", "", ""); strings.Contains(body, subjectA) {
		t.Errorf("the label holds after the appeal: %s", body)
	}
	if log := stderr.String(); !strings.Contains(log, "value=spam neg=true seq=2") || strings.Contains(log, subjectA) {
		t.Errorf("the log: %s", log)
	}
}
