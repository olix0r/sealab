package sealab

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const loginName = "antigravity-oauth-token"

// login is a login file with made-up tokens that ends at expiry.
func login(access string, expiry time.Time) string {
	return `{"token":{"access_token":"` + access + `","token_type":"Bearer","refresh_token":"refresh-` + access + `","expiry":"` +
		expiry.UTC().Format(time.RFC3339) + `"},"auth_method":"consumer","id_token_email":"person@example.invalid"}` + "\n"
}

// unifiedLogin is a login of the unified kind: login with the member unified.
func unifiedLogin(access string, expiry time.Time) string {
	l := login(access, expiry)
	return strings.TrimSuffix(l, "}\n") + `,"unified":true,"tier_display_name":"Free"}` + "\n"
}

type result struct {
	status         int
	stdout, stderr string
}

// agyPath is the path by which the login names agy: under the name on the path,
// its arguments would be a task.
const agyPath = "/usr/local/libexec/sealab/agy"

// standIn writes an agy that runs script, and returns the directory of the
// record and a directory for PATH that holds no agy. The stand-in is below it,
// where only the copy of loginScript finds it.
func standIn(t *testing.T, script string) (rec, bin string) {
	t.Helper()
	rec, bin = t.TempDir(), t.TempDir()
	dir := filepath.Join(bin, "libexec")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agy"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return rec, bin
}

// loginScript is a copy of sealab-agy-login that runs the stand-in of bin in
// the place of the image's agy.
func loginScript(t *testing.T, bin string) string {
	t.Helper()
	data, err := os.ReadFile("sealab-agy-login")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), agyPath) {
		t.Fatalf("sealab-agy-login does not name %s", agyPath)
	}
	script := filepath.Join(bin, "sealab-agy-login")
	if err := os.WriteFile(script, []byte(strings.ReplaceAll(string(data), agyPath, filepath.Join(bin, "libexec", "agy"))), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

// run runs sealab-agy-login with args under a made-up environment, with a
// standard input that holds a line.
func runLogin(t *testing.T, bin, rec string, env []string, args ...string) result {
	t.Helper()
	cmd := exec.Command("/bin/sh", append([]string{loginScript(t, bin)}, args...)...)
	cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "REC=" + rec}, env...)
	cmd.Stdin = strings.NewReader("a line\n")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	r := result{stdout: out.String(), stderr: errb.String()}
	var xe *exec.ExitError
	if errors.As(err, &xe) {
		r.status = xe.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return r
}

func readFile(t *testing.T, dir, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func lines(s string) []string { return strings.Split(strings.TrimSuffix(s, "\n"), "\n") }

// A stand-in agy for sealab-agy-login. "agy login --no-browser" prints an
// address, reads a code from standard input, and writes $REC/new as the login.
// "agy models" records the login that it finds, prints a token, and writes
// $REC/new as the login unless there is no such file. The stand-in records its
// arguments and its home. Like agy 1.5.32, it writes the login of the kind in
// the file $REC/kind, "unified" or "both" or none for the plain kind, and a
// unified login is at the name with -unified, with an empty file -session
// beside it. "both" writes $REC/plain as a plain login too. "agy models" takes
// a unified login only when the session file is beside it, and otherwise ends
// with no call, as agy does when it asks for a new login.
const loginAgy = `echo "$*" >> "$REC/calls"
echo "$AGY_CLI_DISABLE_AUTO_UPDATE" > "$REC/noupdate"
printf '%s\n' "$HOME" >> "$REC/homes"
stat -c %a "$HOME" > "$REC/homemode"
d="$HOME/.gemini/antigravity-cli"
t="$d/antigravity-oauth-token"
u="$t-unified"
kind=$(cat "$REC/kind" 2>/dev/null)
case "$1" in
login)
	echo "open https://accounts.example.invalid/auth?code_challenge=secret-address"
	read -r code; echo "$code" > "$REC/code"
	[ -f "$REC/fail" ] && exit "$(cat "$REC/fail")"
	mkdir -p "$d/cache"; echo '{}' > "$d/cache/onboarding.json"
	case "$kind" in
	unified) [ -f "$REC/new" ] && { cp "$REC/new" "$u"; : > "$u-session"; } ;;
	both) cp "$REC/new" "$u"; : > "$u-session"; cp "$REC/plain" "$t" ;;
	*) [ -f "$REC/new" ] && cp "$REC/new" "$t" ;;
	esac
	exit 0 ;;
models)
	if [ -f "$u" ]; then
		stat -c %a "$u-session" > "$REC/sessionmode" 2>/dev/null || exit 0
		[ -s "$u-session" ] && exit 0
		t=$u
	fi
	[ -f "$t" ] && cp "$t" "$REC/seen"
	echo "token access-new-secret person@example.invalid" | tee /dev/stderr
	[ -f "$REC/during" ] && sh -c "$(cat "$REC/during")"
	[ -f "$REC/new" ] && { rm -f "$t"; cp "$REC/new" "$t"; }
	exit 0 ;;
esac
`

// timeoutShim is a timeout that records its arguments before the command, which
// is the first absolute path, and runs the command.
const timeoutShim = `bound=
while [ "${1#/}" = "$1" ]; do bound="$bound $1"; shift; done
echo "$bound" > "$REC/bound"
exec "$@"
`

type loginEnv struct {
	t        *testing.T
	rec, bin string
	secret   string
	env      []string
}

func newLoginEnv(t *testing.T, agy string) *loginEnv {
	t.Helper()
	rec, bin := standIn(t, agy)
	if err := os.WriteFile(filepath.Join(bin, "timeout"), []byte("#!/bin/sh\n"+timeoutShim), 0o755); err != nil {
		t.Fatal(err)
	}
	secret := t.TempDir()
	return &loginEnv{t, rec, bin, secret, []string{"SEALAB_AGY_LOGIN_DIR=" + secret}}
}

func (e *loginEnv) write(path, text string) {
	e.t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

func (e *loginEnv) run(args ...string) result {
	e.t.Helper()
	return runLogin(e.t, e.bin, e.rec, e.env, args...)
}

// held checks that the secret's directory holds the login with the text, in
// the mode 0600, and nothing else.
func (e *loginEnv) held(want string) {
	e.t.Helper()
	es, err := os.ReadDir(e.secret)
	if err != nil || len(es) != 1 || es[0].Name() != loginName {
		e.t.Fatalf("the directory holds %v, %v; want the login alone", es, err)
	}
	info, _ := es[0].Info()
	if info.Mode().Perm() != 0o600 {
		e.t.Errorf("login mode %v, want 0600", info.Mode().Perm())
	}
	if got := readFile(e.t, e.secret, loginName); got != want {
		e.t.Errorf("login %q, want %q", got, want)
	}
}

// homesGone checks that each home of agy is removed.
func (e *loginEnv) homesGone() {
	e.t.Helper()
	data, err := os.ReadFile(filepath.Join(e.rec, "homes"))
	if err != nil {
		e.t.Fatalf("agy did not run: %v", err)
	}
	for _, h := range lines(string(data)) {
		if !strings.HasPrefix(h, "/var/tmp/") {
			e.t.Errorf("home %q is not below /var/tmp", h)
		}
		if _, err := os.Stat(h); err == nil {
			e.t.Errorf("home %s stays", h)
		}
	}
	if got := strings.TrimSpace(readFile(e.t, e.rec, "homemode")); got != "700" {
		e.t.Errorf("home mode %s, want 700", got)
	}
}

func (e *loginEnv) ran() bool {
	_, err := os.Stat(filepath.Join(e.rec, "calls"))
	return err == nil
}

var now = time.Now()

func TestTheLoginRunsAgyOnTheCallersTerminalAndPutsTheLoginInPlace(t *testing.T) {
	e := newLoginEnv(t, loginAgy)
	fresh := login("access-fresh", now.Add(time.Hour))
	e.write(filepath.Join(e.rec, "new"), fresh)
	e.write(filepath.Join(e.secret, loginName), login("access-old", now.Add(-time.Hour)))
	r := e.run()
	if r.status != 0 {
		t.Fatalf("status %d, stderr %q", r.status, r.stderr)
	}
	e.held(fresh)
	if got := readFile(t, e.rec, "calls"); got != "login --no-browser\n" {
		t.Errorf("agy ran as %q", got)
	}
	if got := readFile(t, e.rec, "code"); got != "a line\n" {
		t.Errorf("agy read the code %q from standard input", got)
	}
	if !strings.Contains(r.stdout, "https://accounts.example.invalid/auth") {
		t.Errorf("the address of agy does not reach the person: %q", r.stdout)
	}
	e.homesGone()
}

// agy 1.5.32 writes a unified login at another name. The program takes it, and
// takes it before a plain one that is there too.
func TestTheLoginTakesAUnifiedLoginAndPutsItInPlaceOfTheLogin(t *testing.T) {
	for _, kind := range []string{"unified", "both"} {
		e := newLoginEnv(t, loginAgy)
		fresh := unifiedLogin("access-fresh", now.Add(time.Hour))
		e.write(filepath.Join(e.rec, "kind"), kind)
		e.write(filepath.Join(e.rec, "new"), fresh)
		e.write(filepath.Join(e.rec, "plain"), login("access-plain", now.Add(time.Hour)))
		e.write(filepath.Join(e.secret, loginName), login("access-old", now.Add(-time.Hour)))
		r := e.run()
		if r.status != 0 {
			t.Fatalf("%s: status %d, stderr %q", kind, r.status, r.stderr)
		}
		e.held(fresh)
		e.homesGone()
	}
}

func TestAFailedLoginChangesNothing(t *testing.T) {
	for _, c := range []struct {
		name   string
		fail   string
		status int
	}{{"status of agy", "7", 7}, {"no file", "", 1}} {
		t.Run(c.name, func(t *testing.T) {
			e := newLoginEnv(t, loginAgy)
			old := login("access-old", now.Add(-time.Hour))
			e.write(filepath.Join(e.secret, loginName), old)
			if c.fail != "" {
				e.write(filepath.Join(e.rec, "fail"), c.fail)
				e.write(filepath.Join(e.rec, "new"), login("access-bad", now.Add(time.Hour)))
			}
			r := e.run()
			if r.status != c.status {
				t.Errorf("status %d, want %d; stderr %q", r.status, c.status, r.stderr)
			}
			e.held(old)
			e.homesGone()
		})
	}
}

func TestARenewalOfAFreshLoginStartsNoAgy(t *testing.T) {
	for _, left := range []time.Duration{240 * time.Second, 10 * time.Minute} {
		e := newLoginEnv(t, loginAgy)
		// The program reads the clock, and the package's now can be too old for
		// a login that ends this near the margin.
		l := login("access-old", time.Now().Add(left))
		e.write(filepath.Join(e.secret, loginName), l)
		r := e.run("--renew")
		if r.status != 0 || r.stdout != "" || r.stderr != "" || e.ran() {
			t.Errorf("%v: status %d, stdout %q, stderr %q, agy ran %v", left, r.status, r.stdout, r.stderr, e.ran())
		}
		e.held(l)
	}
}

func TestARenewalRenewsALoginThatEndsWithinTheMargin(t *testing.T) {
	for _, left := range []time.Duration{200 * time.Second, 225 * time.Second, -time.Hour} {
		e := newLoginEnv(t, loginAgy)
		old := login("access-old", now.Add(left))
		fresh := login("access-fresh", now.Add(time.Hour))
		e.write(filepath.Join(e.secret, loginName), old)
		e.write(filepath.Join(e.rec, "new"), fresh)
		r := e.run("--renew")
		if r.status != 0 || r.stdout != "" || r.stderr != "" {
			t.Errorf("%v: status %d, stdout %q, stderr %q", left, r.status, r.stdout, r.stderr)
		}
		e.held(fresh)
		if got := readFile(t, e.rec, "calls"); got != "models\n" {
			t.Errorf("%v: agy ran as %q", left, got)
		}
		if got := readFile(t, e.rec, "seen"); got != old {
			t.Errorf("%v: agy saw the login %q, want a copy of %q", left, got, old)
		}
		if got := strings.TrimSpace(readFile(t, e.rec, "bound")); got != "-k 5 60" {
			t.Errorf("%v: bound %q, want -k 5 60", left, got)
		}
		e.homesGone()
	}
}

// A unified login is at the name with -unified in the home, with an empty
// session file of mode 0600 beside it, and the renewal reads the renewed login
// from that name. A login that is not unified is at the plain name, and no
// session file is there.
func TestARenewalPutsAUnifiedLoginAtTheUnifiedNameWithTheSessionFile(t *testing.T) {
	e := newLoginEnv(t, loginAgy)
	old := unifiedLogin("access-old", now.Add(time.Minute))
	fresh := unifiedLogin("access-fresh", now.Add(time.Hour))
	e.write(filepath.Join(e.secret, loginName), old)
	e.write(filepath.Join(e.rec, "kind"), "unified")
	e.write(filepath.Join(e.rec, "new"), fresh)
	r := e.run("--renew")
	if r.status != 0 || r.stdout != "" || r.stderr != "" {
		t.Errorf("status %d, stdout %q, stderr %q", r.status, r.stdout, r.stderr)
	}
	e.held(fresh)
	if got := readFile(t, e.rec, "seen"); got != old {
		t.Errorf("agy saw the login %q, want a copy of %q", got, old)
	}
	if got := strings.TrimSpace(readFile(t, e.rec, "sessionmode")); got != "600" {
		t.Errorf("session file mode %q, want 600", got)
	}
	e.homesGone()
}

func TestARenewalPutsAPlainLoginAtThePlainNameWithNoSessionFile(t *testing.T) {
	e := newLoginEnv(t, loginAgy)
	e.write(filepath.Join(e.secret, loginName), login("access-old", now.Add(time.Minute)))
	e.write(filepath.Join(e.rec, "new"), login("access-fresh", now.Add(time.Hour)))
	if r := e.run("--renew"); r.status != 0 {
		t.Fatalf("status %d, stderr %q", r.status, r.stderr)
	}
	if _, err := os.Stat(filepath.Join(e.rec, "sessionmode")); err == nil {
		t.Error("agy found a unified login for a plain one")
	}
}

// Under --renew nothing of agy reaches the output, and nothing of the login.
func TestARenewalThatFailsSaysWhatToDoAndKeepsTheOldLogin(t *testing.T) {
	old := login("access-old", now.Add(time.Minute))
	for _, c := range []struct {
		name string
		new  string
	}{
		{"no new file", ""},
		{"the same expiry", old},
		{"an earlier expiry", login("access-earlier", now.Add(30*time.Second))},
		{"no login", "{}\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newLoginEnv(t, loginAgy)
			e.write(filepath.Join(e.secret, loginName), old)
			if c.new != "" {
				e.write(filepath.Join(e.rec, "new"), c.new)
			}
			r := e.run("--renew")
			if r.status != 1 || r.stdout != "" || strings.Count(r.stderr, "\n") != 1 || !strings.Contains(r.stderr, "sealab-agy-login") ||
				!strings.Contains(r.stderr, "the next run tries again") || !strings.Contains(r.stderr, "needs a new one: run sealab-agy-login with no argument") ||
				strings.Contains(r.stderr, "secret") || strings.Contains(r.stderr, "person@") || strings.Contains(r.stderr, "refresh-") {
				t.Errorf("status %d, stdout %q, stderr %q", r.status, r.stdout, r.stderr)
			}
			e.held(old)
			e.homesGone()
		})
	}
}

// An agy that ignores TERM ends by the KILL that follows the bound. The real
// timeout runs it, with the options of the program and shorter times: without
// -k it waits for agy without end.
func TestARenewalKillsAnAgyThatIgnoresTheEndOfItsBound(t *testing.T) {
	real, err := exec.LookPath("timeout")
	if err != nil {
		t.Fatal(err)
	}
	// exec keeps the pid and the ignored TERM: the sleep is the process that
	// timeout signals, and no other process stays.
	e := newLoginEnv(t, `printf '%s\n' "$HOME" >> "$REC/homes"
stat -c %a "$HOME" > "$REC/homemode"
echo $$ > "$REC/pid"
trap '' TERM
exec sleep 30
`)
	e.write(filepath.Join(e.bin, "timeout"), "#!/bin/sh\n"+`if [ "$1" = -k ]; then
	shift 3
	exec `+real+` -k 1 1 "$@"
fi
shift
exec `+real+` 1 "$@"
`)
	if err := os.Chmod(filepath.Join(e.bin, "timeout"), 0o755); err != nil {
		t.Fatal(err)
	}
	old := login("access-old", now.Add(time.Minute))
	e.write(filepath.Join(e.secret, loginName), old)
	cmd := exec.Command("/bin/sh", loginScript(t, e.bin), "--renew")
	cmd.Env = append([]string{"PATH=" + e.bin + ":/usr/bin:/bin", "REC=" + e.rec}, e.env...)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var xe *exec.ExitError
		if !errors.As(err, &xe) || xe.ExitCode() != 1 || !strings.Contains(errb.String(), "the login did not renew") {
			t.Errorf("end %v, stderr %q; want status 1 and the line of a login that did not renew", err, errb.String())
		}
	case <-time.After(10 * time.Second):
		cmd.Process.Kill()
		// timeout is in a process group of its own: end agy by its pid.
		if pid, err := strconv.Atoi(strings.TrimSpace(readFile(t, e.rec, "pid"))); err == nil {
			syscall.Kill(pid, syscall.SIGKILL)
		}
		t.Fatal("the renewal does not end")
	}
	e.held(old)
	e.homesGone()
}

func TestARenewalWithNoLoginSaysWhatToDo(t *testing.T) {
	e := newLoginEnv(t, loginAgy)
	r := e.run("--renew")
	if r.status != 1 || r.stdout != "" || strings.Count(r.stderr, "\n") != 1 || e.ran() {
		t.Errorf("status %d, stdout %q, stderr %q, agy ran %v", r.status, r.stdout, r.stderr, e.ran())
	}
	if es, _ := os.ReadDir(e.secret); len(es) != 0 {
		t.Errorf("the directory holds %v", es)
	}
}

// A login that a person made while --renew ran stays.
func TestARenewalKeepsALoginThatChangedWhileItRan(t *testing.T) {
	e := newLoginEnv(t, loginAgy)
	e.write(filepath.Join(e.secret, loginName), login("access-old", now.Add(time.Minute)))
	e.write(filepath.Join(e.rec, "new"), login("access-renewed", now.Add(time.Hour)))
	person := login("access-person", now.Add(2*time.Hour))
	e.write(filepath.Join(e.rec, "person"), person)
	e.write(filepath.Join(e.rec, "during"), `cp "$REC/person" "`+e.secret+`/x" && mv "`+e.secret+`/x" "`+e.secret+`/`+loginName+`"`)
	r := e.run("--renew")
	if r.stdout != "" || r.stderr != "" {
		t.Errorf("status %d, stdout %q, stderr %q", r.status, r.stdout, r.stderr)
	}
	e.held(person)
	e.homesGone()
}

func TestTheOtherArgumentsAreRefused(t *testing.T) {
	for _, args := range [][]string{{"--renewal"}, {"--renew", "x"}, {""}} {
		e := newLoginEnv(t, loginAgy)
		r := e.run(args...)
		if r.status != 2 || strings.Count(r.stderr, "\n") != 1 || e.ran() {
			t.Errorf("%q: status %d, stderr %q, agy ran %v", args, r.status, r.stderr, e.ran())
		}
	}
}

func TestTheDirectoryIsTheMountOfTheSecretByDefault(t *testing.T) {
	data, err := os.ReadFile("sealab-agy-login")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "/run/sealab/secret") {
		t.Error("the program does not name /run/sealab/secret")
	}
}

// A signal for the program reaches agy, and the program removes the home and
// leaves the directory as it was.
func TestASignalEndsTheProgramAndRemovesTheHome(t *testing.T) {
	for _, args := range [][]string{nil, {"--renew"}} {
		e := newLoginEnv(t, `trap 'exit 1' TERM
printf '%s\n' "$HOME" >> "$REC/homes"
stat -c %a "$HOME" > "$REC/homemode"
echo up > "$REC/up"
while :; do sleep 0.05; done
`)
		old := login("access-old", now.Add(time.Minute))
		e.write(filepath.Join(e.secret, loginName), old)
		cmd := exec.Command("/bin/sh", append([]string{loginScript(t, e.bin)}, args...)...)
		cmd.Env = append([]string{"PATH=" + e.bin + ":/usr/bin:/bin", "REC=" + e.rec}, e.env...)
		cmd.Stdin = strings.NewReader("")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 100; i++ {
			if _, err := os.Stat(filepath.Join(e.rec, "up")); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			var xe *exec.ExitError
			if !errors.As(err, &xe) || xe.ExitCode() != 1 {
				t.Errorf("%q: end %v, want status 1", args, err)
			}
		case <-time.After(10 * time.Second):
			cmd.Process.Kill()
			t.Fatalf("%q: the program does not end", args)
		}
		e.held(old)
		e.homesGone()
	}
}

// A Ctrl-C at the terminal goes to the whole process group. A shell starts a
// command in the background with INT ignored, so the stand-in leaves INT as it
// finds it, and the program must end it by another signal.
func TestAnInterruptOfTheProcessGroupEndsTheProgramAndRemovesTheHome(t *testing.T) {
	e := newLoginEnv(t, `printf '%s\n' "$HOME" >> "$REC/homes"
stat -c %a "$HOME" > "$REC/homemode"
echo up > "$REC/up"
exec sleep 6
`)
	old := login("access-old", now.Add(time.Minute))
	e.write(filepath.Join(e.secret, loginName), old)
	cmd := exec.Command("/bin/sh", loginScript(t, e.bin))
	cmd.Env = append([]string{"PATH=" + e.bin + ":/usr/bin:/bin", "REC=" + e.rec}, e.env...)
	cmd.Stdin = strings.NewReader("")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(filepath.Join(e.rec, "up")); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		t.Fatal("the program does not end at INT")
	}
	e.held(old)
	e.homesGone()
}

// An image or a realm can set CLOUD_CODE_URL, and no proxy listens for the
// login: agy must speak to Google, in both modes.
func TestTheLoginUnsetsCloudCodeURLBeforeItRunsAgy(t *testing.T) {
	for _, renew := range []bool{false, true} {
		e := newLoginEnv(t, loginAgy)
		e.env = append(e.env, "CLOUD_CODE_URL=http://127.0.0.1:11812")
		e.write(filepath.Join(e.rec, "new"), login("access-fresh", now.Add(time.Hour)))
		e.write(filepath.Join(e.secret, loginName), login("access-old", now.Add(-time.Hour)))
		args := []string{}
		if renew {
			args = append(args, "--renew")
		}
		// The stand-in's case arms exit; the env line must come first.
		e.write(filepath.Join(e.bin, "libexec", "agy"), "#!/bin/sh\nenv > \"$REC/env\"\n"+loginAgy)
		if err := os.Chmod(filepath.Join(e.bin, "libexec", "agy"), 0o755); err != nil {
			t.Fatal(err)
		}
		if r := e.run(args...); r.status != 0 {
			t.Fatalf("renew %v: status %d, stderr %q", renew, r.status, r.stderr)
		}
		if env := readFile(t, e.rec, "env"); strings.Contains(env, "CLOUD_CODE_URL") {
			t.Errorf("renew %v: agy sees CLOUD_CODE_URL", renew)
		}
	}
}

// agy holds the token that renews the login, so it fetches no release of
// itself. The program sets the switch, because no front starts this agy.
func TestTheLoginRunsAgyWithItsUpdateOff(t *testing.T) {
	e := newLoginEnv(t, loginAgy)
	e.write(filepath.Join(e.rec, "new"), login("access-new", time.Now().Add(time.Hour)))
	for _, args := range [][]string{nil, {"--renew"}} {
		e.write(filepath.Join(e.secret, loginName), login("access-old", time.Now().Add(-time.Hour)))
		e.run(args...)
		if got := readFile(t, e.rec, "noupdate"); got != "true\n" {
			t.Errorf("%q: AGY_CLI_DISABLE_AUTO_UPDATE is %q, want true", args, got)
		}
	}
}
