package sealab

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/internal/inference/antigravity"
)

// accessFile is the access file of the login text: the three members that the
// service reads.
func accessFile(t *testing.T, text string) map[string]any {
	t.Helper()
	var l struct {
		AuthMethod string `json:"auth_method"`
		Token      struct {
			AccessToken string `json:"access_token"`
			Expiry      string `json:"expiry"`
		} `json:"token"`
	}
	if err := json.Unmarshal([]byte(text), &l); err != nil {
		t.Fatal(err)
	}
	return map[string]any{
		"auth_method": l.AuthMethod,
		"token":       map[string]any{"access_token": l.Token.AccessToken, "expiry": l.Token.Expiry},
	}
}

// newAccessEnv is a loginEnv with the access directory.
func newAccessEnv(t *testing.T, agy string) (*loginEnv, string) {
	t.Helper()
	e := newLoginEnv(t, agy)
	dir := t.TempDir()
	e.env = append(e.env, "SEALAB_AGY_ACCESS_DIR="+dir)
	return e, dir
}

// shared checks that the access directory holds one file of mode 0600, the
// access file of the login, and that the service takes its token from it. It
// returns the text of the file.
func shared(t *testing.T, dir, login string) string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil || len(es) != 1 || es[0].Name() != loginName {
		t.Fatalf("the access directory holds %v, %v; want the access file alone", es, err)
	}
	if info, _ := es[0].Info(); info.Mode().Perm() != 0o600 {
		t.Errorf("access file mode %v, want 0600", info.Mode().Perm())
	}
	text := readFile(t, dir, loginName)
	var got map[string]any
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("the access file is not one JSON object: %v: %q", err, text)
	}
	want := accessFile(t, login)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("access file %v, want %v", got, want)
	}
	h := http.Header{}
	if _, refused := antigravity.Provider(nil).Account.SetCredential(h, []byte(text)); refused != nil {
		t.Errorf("the service refuses the access file: %s", refused.Record)
	}
	token := want["token"].(map[string]any)["access_token"].(string)
	if got := h.Get("Authorization"); got != "Bearer "+token {
		t.Errorf("the service sends %q from the access file", got)
	}
	return text
}

// A run of a fresh login starts no agy. It writes an access file that is
// missing or differs from the login, such as one that holds the whole login.
func TestARenewalOfAFreshLoginRepairsTheAccessFileWithTheThreeMembersAlone(t *testing.T) {
	fresh := unifiedLogin("access-fresh", now.Add(time.Hour))
	for name, have := range map[string]string{
		"missing": "",
		"stale":   `{"auth_method":"consumer","token":{"access_token":"access-old","expiry":"2001-01-01T00:00:00Z"}}` + "\n",
		"whole":   fresh,
	} {
		t.Run(name, func(t *testing.T) {
			e, dir := newAccessEnv(t, loginAgy)
			e.write(filepath.Join(e.secret, loginName), fresh)
			if have != "" {
				e.write(filepath.Join(dir, loginName), have)
			}
			r := e.run("--renew")
			if r.status != 0 || r.stdout != "" || r.stderr != "" || e.ran() {
				t.Errorf("status %d, stdout %q, stderr %q, agy ran %v", r.status, r.stdout, r.stderr, e.ran())
			}
			text := shared(t, dir, fresh)
			for _, secret := range []string{"refresh", "person@", "id_token", "token_type", "unified", "tier"} {
				if strings.Contains(text, secret) {
					t.Errorf("the access file holds %q: %q", secret, text)
				}
			}
			e.held(fresh)
		})
	}
}

// A run that changes nothing writes nothing: the access file stays the same
// file, with the same time.
func TestARunThatChangesNothingLeavesTheAccessFile(t *testing.T) {
	e, dir := newAccessEnv(t, loginAgy)
	e.write(filepath.Join(e.secret, loginName), login("access-fresh", now.Add(time.Hour)))
	path := filepath.Join(dir, loginName)
	stat := func() os.FileInfo {
		if r := e.run("--renew"); r.status != 0 {
			t.Fatalf("status %d, stderr %q", r.status, r.stderr)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	first := stat()
	old := now.Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	second := stat()
	if !os.SameFile(first, second) || !second.ModTime().Equal(old) {
		t.Errorf("the second run wrote the access file: time %v, want %v", second.ModTime(), old)
	}
}

func TestALoginAndARenewalWriteTheAccessFile(t *testing.T) {
	for _, args := range [][]string{nil, {"--renew"}} {
		e, dir := newAccessEnv(t, loginAgy)
		fresh := login("access-fresh", now.Add(time.Hour))
		old := login("access-old", now.Add(time.Minute))
		e.write(filepath.Join(e.rec, "new"), fresh)
		e.write(filepath.Join(e.secret, loginName), old)
		if r := e.run(args...); r.status != 0 {
			t.Fatalf("%q: status %d, stderr %q", args, r.status, r.stderr)
		}
		e.held(fresh)
		shared(t, dir, fresh)
		e.homesGone()
	}
}

// A renewal that fails still repairs the access file: the login can last some
// minutes.
func TestARenewalThatFailsRepairsTheAccessFile(t *testing.T) {
	e, dir := newAccessEnv(t, loginAgy)
	old := login("access-old", now.Add(3*time.Minute))
	e.write(filepath.Join(e.secret, loginName), old)
	if r := e.run("--renew"); r.status != 1 || strings.Count(r.stderr, "\n") != 1 {
		t.Errorf("status %d, stderr %q", r.status, r.stderr)
	}
	shared(t, dir, old)
}

// A run that ends after it wrote the login, and before the access file is in
// place, leaves the access file of the old login. The next run repairs it. The
// stand-in mv kills the program at its first rename into the access directory.
func TestARunThatEndsBetweenTheLoginAndTheAccessFileIsRepairedByTheNext(t *testing.T) {
	e, dir := newAccessEnv(t, loginAgy)
	old := login("access-old", now.Add(time.Minute))
	fresh := login("access-fresh", now.Add(time.Hour))
	e.write(filepath.Join(e.secret, loginName), old)
	e.write(filepath.Join(e.rec, "new"), fresh)
	oldAccess, err := json.Marshal(accessFile(t, old))
	if err != nil {
		t.Fatal(err)
	}
	// The text that the program writes, so that the first run has no repair.
	e.write(filepath.Join(dir, loginName), string(oldAccess)+"\n")
	shim := filepath.Join(e.bin, "mv")
	if err := os.WriteFile(shim, []byte(`#!/bin/sh
for last; do :; done
case "$last" in "`+dir+`"/*) kill -9 "$PPID"; exit 1 ;; esac
PATH=/usr/bin:/bin exec mv "$@"
`), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := runLogin(t, e.bin, e.rec, e.env, "--renew")
	if cmd.status != -1 {
		t.Fatalf("the first run ends with status %d, stderr %q; want a kill", cmd.status, cmd.stderr)
	}
	// The kill leaves the home of the run and the new access file.
	t.Cleanup(func() {
		for _, h := range lines(readFile(t, e.rec, "homes")) {
			os.RemoveAll(h)
		}
	})
	if got := readFile(t, e.secret, loginName); got != fresh {
		t.Fatalf("the login is %q at the kill, want the new one", got)
	}
	if got := readFile(t, dir, loginName); got != string(oldAccess)+"\n" {
		t.Fatalf("the access file is %q at the kill, want the old one", got)
	}
	if err := os.Remove(shim); err != nil {
		t.Fatal(err)
	}
	left, err := filepath.Glob(filepath.Join(dir, ".*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range left {
		os.Remove(f)
	}
	if r := e.run("--renew"); r.status != 0 {
		t.Fatalf("status %d, stderr %q", r.status, r.stderr)
	}
	shared(t, dir, fresh)
}

// A login whose three members are not strings can hold the whole token in one
// of them. The program writes no access file of it.
func TestALoginWithAMemberThatIsNoStringGivesNoAccessFile(t *testing.T) {
	for _, l := range []string{
		`{"auth_method":"consumer","token":{"access_token":{"refresh_token":"refresh-x"},"expiry":"2099-01-01T00:00:00Z"}}`,
		`{"auth_method":{"refresh_token":"refresh-x"},"token":{"access_token":"access-x","expiry":"2099-01-01T00:00:00Z"}}`,
		`{"token":{"access_token":"access-x","expiry":"2099-01-01T00:00:00Z"}}`,
		``,
	} {
		e, dir := newAccessEnv(t, loginAgy)
		e.write(filepath.Join(e.secret, loginName), l)
		kept := `{"kept":true}` + "\n"
		e.write(filepath.Join(dir, loginName), kept)
		r := e.run("--renew")
		if got := readFile(t, dir, loginName); got != kept {
			t.Errorf("%q: the access file is %q", l, got)
		}
		if r.status != 1 || strings.Contains(r.stderr, "refresh-") {
			t.Errorf("%q: status %d, stderr %q", l, r.status, r.stderr)
		}
	}
}

// An access file that cannot be written does not stop the renewal of the login.
func TestAnAccessFileThatCannotBeWrittenStillRenewsTheLogin(t *testing.T) {
	e := newLoginEnv(t, loginAgy)
	e.env = append(e.env, "SEALAB_AGY_ACCESS_DIR="+filepath.Join(t.TempDir(), "absent"))
	fresh := login("access-fresh", now.Add(time.Hour))
	e.write(filepath.Join(e.secret, loginName), login("access-old", now.Add(time.Minute)))
	e.write(filepath.Join(e.rec, "new"), fresh)
	r := e.run("--renew")
	if r.status != 1 || r.stdout != "" || strings.Count(r.stderr, "\n") != 1 || !strings.Contains(r.stderr, "cannot write the access file") || strings.Contains(r.stderr, "access-") {
		t.Errorf("status %d, stdout %q, stderr %q", r.status, r.stdout, r.stderr)
	}
	e.held(fresh)
}

// The access file has the name of the login, so in the directory of the login
// it would take the place of the token that renews the login.
func TestTheDirectoryOfTheLoginIsRefusedAsTheAccessDirectory(t *testing.T) {
	for _, linked := range []bool{false, true} {
		e := newLoginEnv(t, loginAgy)
		dir := e.secret
		if linked {
			dir = filepath.Join(t.TempDir(), "link")
			if err := os.Symlink(e.secret, dir); err != nil {
				t.Fatal(err)
			}
		}
		e.env = append(e.env, "SEALAB_AGY_ACCESS_DIR="+dir)
		old := login("access-old", now.Add(time.Hour))
		e.write(filepath.Join(e.secret, loginName), old)
		for _, args := range [][]string{nil, {"--renew"}} {
			r := e.run(args...)
			if r.status != 2 || strings.Count(r.stderr, "\n") != 1 || e.ran() {
				t.Errorf("%v %q: status %d, stderr %q, agy ran %v", linked, args, r.status, r.stderr, e.ran())
			}
		}
		e.held(old)
	}
}

// With no access directory, or an empty name of one, a run renames the login
// into place and no other file.
func TestWithNoAccessDirectoryARunWritesTheLoginAlone(t *testing.T) {
	for _, env := range [][]string{nil, {"SEALAB_AGY_ACCESS_DIR="}} {
		e := newLoginEnv(t, loginAgy)
		e.env = append(e.env, env...)
		if err := os.WriteFile(filepath.Join(e.bin, "mv"), []byte(`#!/bin/sh
for last; do :; done
echo "$last" >> "$REC/renames"
PATH=/usr/bin:/bin exec mv "$@"
`), 0o755); err != nil {
			t.Fatal(err)
		}
		e.write(filepath.Join(e.secret, loginName), login("access-old", now.Add(time.Minute)))
		e.write(filepath.Join(e.rec, "new"), login("access-fresh", now.Add(time.Hour)))
		for _, args := range [][]string{{"--renew"}, {"--renew"}} {
			if r := e.run(args...); r.status != 0 || r.stdout != "" || r.stderr != "" {
				t.Errorf("%q: status %d, stdout %q, stderr %q", env, r.status, r.stdout, r.stderr)
			}
		}
		if got, want := readFile(t, e.rec, "renames"), filepath.Join(e.secret, loginName)+"\n"; got != want {
			t.Errorf("%q: renames %q, want %q", env, got, want)
		}
	}
}
