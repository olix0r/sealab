package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/bsky"
	"tangled.org/olix0r.net/sealab/internal/service"
	"tangled.org/olix0r.net/sealab/internal/service/servicetest"
)

func TestTheServiceNeedsItsFlags(t *testing.T) {
	if _, err := os.Stat(service.ServeDir); err == nil {
		t.Skip("this is a task that serves a name, so the program would serve without --socket")
	}
	for args, want := range map[*[]string]string{
		&[]string{"--mode", "read", "--socket", "/s"}:                                                                                                                                            "--name",
		&[]string{"--name", "bsky.read", "--mode", "read"}:                                                                                                                                       "without --socket",
		&[]string{"--name", "bsky.read", "--socket", "/s"}:                                                                                                                                       "--mode",
		&[]string{"--name", "bsky.read", "--socket", "s", "--mode", "read"}:                                                                                                                      "--socket needs an absolute path",
		&[]string{"--name", "bsky.read", "--socket", "", "--mode", "read"}:                                                                                                                       "--socket needs an absolute path",
		&[]string{"--name", "../x", "--mode", "read"}:                                                                                                                                            "not a service name",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "post"}:                                                                                                                     "read and account",
		&[]string{"--name", "bsky.inbox", "--socket", "/s", "--mode", "inbox", "--account", "bot.example", "--key", "/k"}:                                                                        "read and account",
		&[]string{"--name", "bsky.act", "--socket", "/s", "--mode", "act", "--account", "bot.example", "--key", "/k"}:                                                                            "read and account",
		&[]string{"--name", "bsky.account", "--socket", "/s", "--mode", "account", "--key", "/k"}:                                                                                                "--account",
		&[]string{"--name", "bsky.account", "--socket", "/s", "--mode", "account", "--account", "bot.example"}:                                                                                   "--key",
		&[]string{"--name", "bsky.account", "--socket", "/s", "--mode", "account", "--account", "bot.example", "--key", "/k", "--pds", "http://h"}:                                               "--pds",
		&[]string{"--name", "bsky.account", "--socket", "/s", "--mode", "account", "--account", "bot.example", "--key", "/k", "--max-likes-per-hour", "-1"}:                                      "--max-likes-per-hour",
		&[]string{"--name", "bsky.account", "--socket", "/s", "--mode", "account", "--account", "bot.example", "--key", "/k", "--max-replies-per-hour", "-1"}:                                    "--max-replies-per-hour",
		&[]string{"--name", "bsky.account", "--socket", "/s", "--mode", "account", "--account", "bot.example", "--key", "/k", "--max-posts-per-hour", "-1"}:                                      "--max-posts-per-hour",
		&[]string{"--name", "bsky.account", "--socket", "/s", "--mode", "account", "--account", "bot.example", "--key", "/k", "--max-follows-per-hour", "-1"}:                                    "--max-follows-per-hour",
		&[]string{"--name", "bsky.account", "--socket", "/s", "--mode", "account", "--account", "bot.example", "--key", "/k", "--max-unfollows-per-hour", "-1"}:                                  "--max-unfollows-per-hour",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--max-unfollows-per-hour", "5"}:                                                                                    "--max-unfollows-per-hour",
		&[]string{"--name", "bsky.account", "--socket", "/s", "--mode", "account", "--account", "bot.example", "--key", "/k", "--max-labeler-per-hour", "-1"}:                                    "--max-labeler-per-hour",
		&[]string{"--name", "bsky.account", "--socket", "/s", "--mode", "account", "--account", "bot.example", "--key", "/k", "--max-starter-pack-records-per-hour", "-1"}:                       "--max-starter-pack-records-per-hour",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--max-labeler-per-hour", "5"}:                                                                                      "--max-labeler-per-hour",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--max-starter-pack-records-per-hour", "5"}:                                                                         "--max-starter-pack-records-per-hour",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--max-replies-per-hour", "5"}:                                                                                      "--max-replies-per-hour",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--max-posts-per-hour", "5"}:                                                                                        "--max-posts-per-hour",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--max-follows-per-hour", "5"}:                                                                                      "--max-follows-per-hour",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--max-likes-per-hour", "5"}:                                                                                        "--max-likes-per-hour",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--key", "/k"}:                                                                                                      "--key",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--account", "bot.example"}:                                                                                         "--account",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--pds", "https://h"}:                                                                                               "--pds",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--insecure-upstream", "https://h/p"}:                                                                               "https://h/p",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--insecure-image-upstream", "https://h/p"}:                                                                         "--insecure-image-upstream",
		&[]string{"--name", "bsky.account", "--socket", "/s", "--mode", "account", "--account", "bot.example", "--key", "/k", "--insecure-image-upstream", "http://h"}:                           "--insecure-image-upstream",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--insecure-stream-upstream", "http://h"}:                                                                           "ws or wss",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--insecure-stream-upstream", "wss://h/p"}:                                                                          "wss://h/p",
		&[]string{"--name", "bsky.account", "--socket", "/s", "--mode", "account", "--account", "bot.example", "--key", "/k", "--insecure-stream-upstream", "ws://h"}:                            "--insecure-stream-upstream",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--insecure-directory-upstream", "plc.directory"}:                                                                   "--insecure-directory-upstream",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--insecure-directory-upstream", "ftp://h"}:                                                                         "--insecure-directory-upstream",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "--insecure-directory-upstream", "https://h/p"}:                                                                     "https://h/p",
		&[]string{"--name", "bsky.account", "--socket", "/s", "--mode", "account", "--account", "bot.example", "--key", "/k", "--insecure-directory-upstream", "http://h"}:                       "--insecure-directory-upstream is for the mode read",
		&[]string{"--name", "delve.read", "--socket", "/s", "--mode", "read", "--network", "delve", "--insecure-directory-upstream", "http://h"}:                                                 "--insecure-directory-upstream is for the network bluesky",
		&[]string{"--name", "delve.read", "--socket", "/s", "--mode", "read", "--network", "other"}:                                                                                              "bluesky and delve",
		&[]string{"--name", "delve.read", "--socket", "/s", "--mode", "read", "--network", "delve", "--insecure-stream-upstream", "ws://h"}:                                                      "--insecure-stream-upstream",
		&[]string{"--name", "delve.account", "--socket", "/s", "--mode", "account", "--network", "delve", "--account", "bot.example", "--key", "/k", "--max-labeler-per-hour", "1"}:              "--max-labeler-per-hour",
		&[]string{"--name", "delve.account", "--socket", "/s", "--mode", "account", "--network", "delve", "--account", "bot.example", "--key", "/k", "--max-starter-pack-records-per-hour", "1"}: "--max-starter-pack-records-per-hour",
		&[]string{"--name", "delve.account", "--socket", "/s", "--mode", "account", "--network", "delve", "--account", "bot.example", "--key", "/k"}:                                             "needs --pds",
		&[]string{"--name", "bsky.read", "--socket", "/s", "--mode", "read", "extra"}:                                                                                                            "no argument",
	} {
		var stderr strings.Builder
		if code := run(*args, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), want) {
			t.Errorf("%v: exit %d, stderr %q", *args, code, stderr.String())
		}
	}
}

func TestTheHelpGoesToStandardOutput(t *testing.T) {
	var stdout, stderr strings.Builder
	if code := run([]string{"--help"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "--mode") || stderr.Len() != 0 {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
}

func TestTheServiceStopsAtAKeyFileOfAnotherMode(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "secret")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte("pw-app-password"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	args := []string{"--name", "bsky.account", "--socket", "/s", "--mode", "account", "--account", "bot.example", "--key", key}
	if code := run(args, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), "0644") || strings.Contains(stderr.String(), "pw-app-password") {
		t.Errorf("exit %d, stderr %q", code, stderr.String())
	}
}

// serveAndStop runs serve until the socket exists, stops it by its context,
// and returns the exit of serve and what it logged.
func serveAndStop(t *testing.T, args ...string) (error, string) {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "s")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stderr syncBuffer
	done := make(chan error, 1)
	go func() { done <- serve(ctx, append(args, "--socket", sock), io.Discard, &stderr) }()
	for i := 0; i < 500; i++ {
		select {
		case err := <-done:
			return err, stderr.String()
		default:
		}
		// The path is there before the server listens on it.
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		return err, stderr.String()
	case <-time.After(5 * time.Second):
		t.Fatal("serve did not stop")
		return nil, ""
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func goodKey(t *testing.T) string {
	dir := filepath.Join(t.TempDir(), "secret")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte("pw-app-password"), 0o600); err != nil {
		t.Fatal(err)
	}
	return key
}

const warning = "not the default of its mode"

func TestTheServiceStartsInEachModeAndWarnsOfAnotherOrigin(t *testing.T) {
	key := goodKey(t)
	account := []string{"--name", "bsky.account", "--mode", "account", "--account", "bot.example", "--key", key}
	read := []string{"--name", "bsky.read", "--mode", "read"}
	for _, c := range []struct {
		name string
		args []string
		warn bool
		want string
	}{
		{"account default", account, false, "origin=https://bsky.social account=bot.example max_likes_per_hour=20 max_replies_per_hour=20 max_posts_per_hour=0 max_follows_per_hour=0 max_unfollows_per_hour=0 max_labeler_per_hour=4 max_starter_pack_records_per_hour=0"},
		{"account pds in capitals", append(append([]string{}, account...), "--pds", "HTTPS://bsky.social"), false, "origin=https://bsky.social"},
		{"account bounds", append(append([]string{}, account...), "--max-likes-per-hour", "0", "--max-replies-per-hour", "3", "--max-posts-per-hour", "2", "--max-labeler-per-hour", "0", "--max-starter-pack-records-per-hour", "9"), false, "max_likes_per_hour=0 max_replies_per_hour=3 max_posts_per_hour=2 max_follows_per_hour=0 max_unfollows_per_hour=0 max_labeler_per_hour=0 max_starter_pack_records_per_hour=9"},
		{"account upstream", append(append([]string{}, account...), "--insecure-upstream", "http://127.0.0.1:1"), true, "origin=http://127.0.0.1:1"},
		{"read default", read, false, "origin=https://public.api.bsky.app image_origin=https://cdn.bsky.app stream_origin=wss://jetstream.us-east.bsky.network directory_origin=https://plc.directory\n"},
		{"read delve", append(append([]string{}, read...), "--network", "delve"), false, "network=delve origin=https://api.delve.town image_origin=https://api.delve.town\n"},
		{"read delve upstream", append(append([]string{}, read...), "--network", "delve", "--insecure-upstream", "https://public.api.bsky.app"), true, "network=delve origin=https://public.api.bsky.app"},
		{"account delve, Bluesky's server", append(append([]string{}, account...), "--network", "delve", "--pds", "https://bsky.social"), false, "network=delve origin=https://bsky.social account=bot.example max_likes_per_hour=20 max_replies_per_hour=20 max_posts_per_hour=0 max_follows_per_hour=0 max_unfollows_per_hour=0\n"},
		{"account delve, follow bounds", append(append([]string{}, account...), "--network", "delve", "--pds", "https://pds.delve.town", "--max-follows-per-hour", "2", "--max-unfollows-per-hour", "3"), false, "max_posts_per_hour=0 max_follows_per_hour=2 max_unfollows_per_hour=3\n"},
		{"account delve, its own server", append(append([]string{}, account...), "--network", "delve", "--pds", "https://pds.delve.town"), false, "network=delve origin=https://pds.delve.town"},
		{"read stream upstream", append(append([]string{}, read...), "--insecure-stream-upstream", "ws://127.0.0.1:1"), true, "stream_origin=ws://127.0.0.1:1"},
		{"read directory upstream", append(append([]string{}, read...), "--insecure-directory-upstream", "http://127.0.0.1:1"), true, "directory_origin=http://127.0.0.1:1"},
		{"read image upstream", append(append([]string{}, read...), "--insecure-image-upstream", "http://127.0.0.1:1"), true, "image_origin=http://127.0.0.1:1"},
		{"read upstream", append(append([]string{}, read...), "--insecure-upstream", "http://127.0.0.1:1"), true, "origin=http://127.0.0.1:1"},
	} {
		err, log := serveAndStop(t, c.args...)
		if err != nil || !strings.Contains(log, c.want) || strings.Contains(log, warning) != c.warn || strings.Contains(log, "pw-app-password") {
			t.Errorf("%s: err %v, log %q", c.name, err, log)
		}
	}
}

// The start line holds the origins that the service got.
func TestTheReadServiceOfDelveCallsNoHostOfBluesky(t *testing.T) {
	err, log := serveAndStop(t, "--name", "delve.read", "--mode", "read", "--network", "delve")
	if err != nil || strings.Count(log, "origin=") != 2 || strings.Count(log, "origin=https://api.delve.town") != 2 || strings.Contains(log, "bsky") {
		t.Errorf("err %v, log %q", err, log)
	}
}

func TestTheReadServiceLogsTheLineThatAWaitBegins(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer upstream.Close()
	sock := filepath.Join(t.TempDir(), "s")
	ctx, cancel := context.WithCancel(context.Background())
	var stderr syncBuffer
	done := make(chan error, 1)
	args := []string{"--name", "bsky.read", "--mode", "read", "--insecure-upstream", upstream.URL, "--socket", sock}
	go func() { done <- serve(ctx, args, io.Discard, &stderr) }()
	defer func() {
		cancel()
		<-done
	}()
	for i := 0; i < 500; i++ {
		// The path is there before the server listens on it.
		if c, err := net.Dial("unix", sock); err == nil {
			c.Close()
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", sock)
	}}}
	req := servicetest.NewRequest("/", "POST", "/bsky.read/Profile", `{"actor":"did:plc:aaaaaaaaaaaaaaaaaaaaaaaa"}`)
	req.RequestURI = ""
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if log := stderr.String(); !strings.Contains(log, "wait") || !strings.Contains(log, "seconds=5") {
		t.Errorf("the log has no line for a wait: %q", log)
	}
}

// The start line reads the network from the flag, so only the description
// shows which network the service itself got.
func TestTheServiceServesTheNetworkOfItsFlag(t *testing.T) {
	key := goodKey(t)
	for _, c := range []struct{ mode, network, want string }{
		{"read", "", bsky.ReadProtocol},
		{"read", "bluesky", bsky.ReadProtocol},
		{"read", "delve", bsky.DelveReadProtocol},
		{"account", "", bsky.AccountProtocol},
		{"account", "bluesky", bsky.AccountProtocol},
		{"account", "delve", bsky.DelveAccountProtocol},
	} {
		t.Run(c.mode+" "+c.network, func(t *testing.T) {
			name := "bsky." + c.mode
			sock := filepath.Join(t.TempDir(), "s")
			args := []string{"--name", name, "--mode", c.mode, "--socket", sock}
			if c.mode == "account" {
				args = append(args, "--account", "bot.example", "--key", key)
			}
			if c.network != "" {
				args = append(args, "--network", c.network)
			}
			if c.mode == "account" && c.network == "delve" {
				args = append(args, "--pds", "https://pds.delve.town")
			}
			ctx, cancel := context.WithCancel(context.Background())
			var stderr syncBuffer
			done := make(chan error, 1)
			go func() { done <- serve(ctx, args, io.Discard, &stderr) }()
			defer func() {
				cancel()
				<-done
			}()
			for i := 0; i < 500; i++ {
				// The path is there before the server listens on it.
				if c, err := net.Dial("unix", sock); err == nil {
					c.Close()
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			}}}
			req := servicetest.NewRequest("/", "GET", "/"+name, "")
			req.RequestURI = ""
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("%v, log %q", err, stderr.String())
			}
			defer resp.Body.Close()
			var got struct {
				Protocol string `json:"protocol"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != http.StatusOK || got.Protocol != c.want {
				t.Fatalf("status %d, err %v, protocol %q, want %q", resp.StatusCode, err, got.Protocol, c.want)
			}
		})
	}
}
