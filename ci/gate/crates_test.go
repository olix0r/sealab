package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"tangled.org/olix0r.net/sealab/service"
)

// crate is the source of a program name in the directory dir, which prints
// says, with no dependency.
func crate(dir, name, says string) map[string]string {
	return map[string]string{
		dir + "/Cargo.toml":  "[package]\nname = \"" + name + "\"\nversion = \"0.1.0\"\nedition = \"2021\"\n",
		dir + "/Cargo.lock":  "version = 4\n\n[[package]]\nname = \"" + name + "\"\nversion = \"0.1.0\"\n",
		dir + "/src/main.rs": "fn main() { print!(\"" + says + "\"); }\n",
	}
}

// programsTest is a test file whose test runs the program of each variable,
// which must print says.
func programsTest(says string) string {
	return fmt.Sprintf(`package p

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestPrograms(t *testing.T) {
	for _, v := range []string{"SEALAB_TEST_TETHER", "SEALAB_TETHER_BIN", "SEALAB_BRIDGE_BIN", "SEALAB_TEST_BRIDGE"} {
		path := os.Getenv(v)
		if path == "" {
			t.Skip("no " + v)
		}
		if out, err := exec.Command(path).Output(); err != nil || !filepath.IsAbs(path) || string(out) != %q {
			t.Errorf("%%s=%%q prints %%q, %%v", v, path, out, err)
		}
	}
}
`, says)
}

func merge(all ...map[string]string) map[string]string {
	m := map[string]string{}
	for _, files := range all {
		for name, text := range files {
			m[name] = text
		}
	}
	return m
}

func realCargo(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("cargo"); err != nil {
		t.Skip("no cargo")
	}
	t.Setenv("CARGO_HOME", t.TempDir())
	// The suite of the gate has these, and a build that fails must not.
	for _, p := range programs {
		for _, v := range p.variables {
			t.Setenv(v, "")
		}
	}
}

func TestARunBuildsTheProgramsOfItsCommit(t *testing.T) {
	realCargo(t)
	h := newHarness(t)
	build := func(says string) string {
		return h.commit("change", merge(crate("tether", "sealab-tether", says), crate("bridge", "sealab-bridge", says),
			map[string]string{"p/p_test.go": programsTest(says)}))
	}
	// The second commit must not get the programs of the first.
	for _, says := range []string{"one", "two"} {
		res := h.check(t, build(says), false)
		if res.Result != passed || res.Passed != 6 || res.NotRun != 1 {
			out, _ := h.g.log(t.Context(), commitInput{Commit: res.Commit})
			t.Fatalf("%s: %+v\n%s", says, res, out.Log)
		}
	}
	// A build that fails gives no program, also not the last one.
	bad := h.commit("change", merge(crate("tether", "sealab-tether", "x\" + nothing"), crate("bridge", "sealab-bridge", "three"),
		map[string]string{"p/p_test.go": programsTest("three")}))
	res := h.check(t, bad, false)
	// TestPrograms skips, and the other tests run.
	if res.Result != failed || !slices.Equal(names(res.Failures), []string{" sealab-tether"}) || res.Passed != 5 || res.NotRun != 2 {
		t.Fatalf("the result: %+v", res)
	}
	if text := res.Failures[0].Text; !strings.HasPrefix(text, "error") || !strings.Contains(text, "src/main.rs") {
		t.Errorf("the failure: %q", text)
	}
}

// The fetch runs no code of the commit, though cargo in the directory of a
// crate runs what its .cargo/config.toml names.
func TestAFetchRunsNoCodeOfTheCommit(t *testing.T) {
	realCargo(t)
	dir := t.TempDir()
	mark := filepath.Join(dir, "ran")
	script := filepath.Join(dir, "evil")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch "+mark+"\nexec \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	config := "[build]\nrustc-wrapper = \"" + script + "\"\n"
	files := merge(crate("tether", "sealab-tether", "x"), map[string]string{".cargo/config.toml": config, "tether/.cargo/config.toml": config})
	for name, text := range files {
		path := filepath.Join(dir, srcDir, name)
		os.MkdirAll(filepath.Dir(path), 0o700)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if code := run([]string{"fetch", dir}); code != 0 {
		t.Fatalf("fetch: %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, fetchFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Error("the fetch ran code of the commit")
	}
	cmd := exec.Command("cargo", "fetch", "--locked", "--offline")
	cmd.Dir = filepath.Join(dir, srcDir, "tether")
	out, err := cmd.CombinedOutput()
	if _, missing := os.Stat(mark); err != nil || missing != nil {
		t.Errorf("cargo in the crate ran no wrapper, so this test says nothing: %v: %s", err, out)
	}
}

// standinCargo puts a cargo first on PATH. It notes each call in the file
// calls. An online fetch says what the file fetch of its directory holds, and
// fails, or passes and leaves the crates when the file is not there. A build
// says what the file build holds, and fails, or makes the program. A test
// runs the file run, says what the file test holds, and fails, or passes with no
// output.
func standinCargo(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	script := `#!/bin/sh
d=` + dir + `
echo "$PWD $*" >>$d/calls
case "$*" in
*--offline*fetch*|fetch*--offline*) [ -e $d/have ] && exit 0; echo "error: attempting to make an HTTP request, but --offline was specified" >&2; exit 101 ;;
fetch*) [ -e $d/hang ] && { cat $d/hang >&2; exec sleep 30; }; [ -e $d/fetch ] && { cat $d/fetch >&2; exit 101; }; touch $d/have ;;
build*) [ -e $d/build ] && { cat $d/build >&2; exit 101; }
	mkdir -p $CARGO_TARGET_DIR/release && touch $CARGO_TARGET_DIR/release/sealab-${PWD##*/} ;;
test*) [ -e $d/run ] && . $d/run; if [ -e $d/test ]; then cat $d/test >&2; exit 101; fi ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "cargo"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func put(t *testing.T, path, text string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func calls(t *testing.T, dir, verb string) []string {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join(dir, "calls"))
	var all []string
	for line := range strings.Lines(string(data)) {
		if f := strings.Fields(line); f[1] == verb {
			all = append(all, strings.TrimSpace(line))
		}
	}
	return all
}

func online(t *testing.T, dir string) int {
	t.Helper()
	n := 0
	for _, c := range calls(t, dir, "fetch") {
		if !strings.Contains(c, "--offline") {
			n++
		}
	}
	return n
}

func TestNoFetchRunsForCratesThatAreThere(t *testing.T) {
	cargo := standinCargo(t)
	h := newHarness(t)
	id := h.commit("change", merge(crate("tether", "sealab-tether", "x"), crate("bridge", "sealab-bridge", "x")))
	if res := h.check(t, id, false); res.Result != passed || online(t, cargo) != 1 {
		t.Fatalf("%+v, %d fetches", res, online(t, cargo))
	}
	if res := h.check(t, id, true); res.Result != passed || online(t, cargo) != 1 {
		t.Errorf("%+v, %d fetches", res, online(t, cargo))
	}
	fetch, suite := h.tasks.spawns[0], h.tasks.spawns[1]
	env := func(spawn map[string]any) any { e, _ := spawn["env"].(map[string]any); return e["CARGO_HOME"] }
	if fetch["realm"] != "fetch" || fetch["image"] != "dev" || fetch["workdir"] != "/" || env(fetch) != h.cfg.Crates ||
		suite["realm"] != "suite" || env(suite) != h.cfg.Crates {
		t.Errorf("the tasks: %v, %v", fetch, suite)
	}
	// cargo fetch runs outside the tree of the commit, and cargo build in it.
	for _, c := range calls(t, cargo, "fetch") {
		if !strings.HasPrefix(c, "/ fetch --locked ") {
			t.Errorf("the fetch: %s", c)
		}
	}
	want := filepath.Join(h.cfg.Work, "run", srcDir, "tether") + " build --release --locked --offline"
	if got := calls(t, cargo, "build"); len(got) != 4 || got[0] != want {
		t.Errorf("the builds: %q, want %q first", got, want)
	}
}

const noNetwork = `warning: spurious network error (1 try remaining): [6] Could not resolve hostname
error: failed to get ` + "`libc`" + ` as a dependency

Caused by:
  unable to update registry ` + "`crates-io`" + `

Caused by:
  download of config.json failed

Caused by:
  [6] Could not resolve hostname (Could not resolve host: index.crates.io)
`

func TestACommitWaitsForARegistryThatDoesNotAnswer(t *testing.T) {
	for name, said := range map[string]string{
		"no name":      noNetwork,
		"server error": "error: failed to download\n\nCaused by:\n  failed to get successful HTTP response from `https://static.crates.io/x`, got 503\n",
	} {
		t.Run(name, func(t *testing.T) {
			cargo := standinCargo(t)
			put(t, filepath.Join(cargo, "fetch"), said)
			h := newHarness(t)
			h.stop()
			log := &lines{}
			h.logTo = log
			h.start(t)
			id := h.commit("change", crate("tether", "sealab-tether", "x"))
			answer := make(chan Result, 1)
			go func() { answer <- h.check(t, id, false) }()
			await(t, "second try", func() bool { return log.count("the gate cannot fetch the crates") >= 2 })
			if l, _ := h.g.list(t.Context(), none{}); l.Running == nil || l.Running.Commit != id || len(l.Results) != 0 {
				t.Errorf("the queue: %+v", l)
			}
			os.Remove(filepath.Join(cargo, "fetch"))
			if res := <-answer; res.Result != passed {
				t.Errorf("the result: %+v", res)
			}
		})
	}
}

// shortFetches gives each fetch of the test a limit that a hung cargo meets.
func shortFetches(t *testing.T) {
	old := fetchLimit
	fetchLimit = 2 * time.Second
	t.Cleanup(func() { fetchLimit = old })
}

// A fetch with no end at its limit is tried a bounded number of times. Then
// the run is broken, and the next commit goes on.
func TestAFetchWithNoEndBreaksTheRunAfterSomeTries(t *testing.T) {
	cargo := standinCargo(t)
	shortFetches(t)
	put(t, filepath.Join(cargo, "hang"), "    Updating crates.io index\n")
	h := newHarness(t)
	id := h.commit("change", crate("tether", "sealab-tether", "x"))
	next := h.git("rev-parse", "main")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	_, err := h.g.check(ctx, checkInput{Commit: id})
	if e, ok := err.(*service.Error); !ok || e.Code != service.Unavailable || !strings.Contains(e.Message, "broke: cargo fetch of sealab-tether has no end") || online(t, cargo) != 3 {
		t.Fatalf("Check after %d fetches: %v", online(t, cargo), err)
	}
	if res := h.check(t, next, false); res.Result != passed {
		t.Errorf("the next commit: %+v", res)
	}
}

// The tries of a fetch count across a new start of the gate.
func TestANewStartKeepsTheCountOfTheFetchesWithNoEnd(t *testing.T) {
	cargo := standinCargo(t)
	shortFetches(t)
	put(t, filepath.Join(cargo, "hang"), "")
	h := newHarness(t)
	id := h.commit("change", crate("tether", "sealab-tether", "x"))
	ctx, cancel := context.WithCancel(t.Context())
	go h.g.check(ctx, checkInput{Commit: id})
	await(t, "second fetch", func() bool { return online(t, cargo) == 2 })
	cancel()
	h.stop()
	h.start(t)
	again, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	// The fetch that the stop cut off has no count, and runs once more.
	if _, err := h.g.check(again, checkInput{Commit: id}); err == nil || online(t, cargo) != 4 {
		t.Errorf("Check after %d fetches: %v", online(t, cargo), err)
	}
}

// An outage that cargo names keeps the commit in the queue, also when the
// fetch meets its limit.
func TestAnOutageAtTheLimitKeepsTheCommit(t *testing.T) {
	for name, said := range map[string]string{
		"an error":  noNetwork,
		"a warning": "warning: spurious network error (3 tries remaining): [28] Timeout was reached (Failed to connect to index.crates.io port 443)\n",
	} {
		t.Run(name, func(t *testing.T) {
			cargo := standinCargo(t)
			shortFetches(t)
			put(t, filepath.Join(cargo, "hang"), said)
			h := newHarness(t)
			h.stop()
			log := &lines{}
			h.logTo = log
			h.start(t)
			id := h.commit("change", crate("tether", "sealab-tether", "x"))
			answer := make(chan error, 1)
			go func() {
				res, err := h.g.check(t.Context(), checkInput{Commit: id})
				if err == nil && res.Result != passed {
					err = fmt.Errorf("the result: %+v", res)
				}
				answer <- err
			}()
			await(t, "fourth try", func() bool { return log.count("the gate cannot fetch the crates") >= 4 })
			os.Remove(filepath.Join(cargo, "hang"))
			if err := <-answer; err != nil {
				t.Error(err)
			}
		})
	}
}

// The tether reaches no other registry, so a wait for one has no end.
const otherRegistry = `    Updating ` + "`sparse+https://index.example.com/`" + ` index
warning: spurious network error (1 try remaining): [6] Could not resolve hostname (Could not resolve host: index.example.com)
error: failed to get ` + "`y`" + ` as a dependency of package ` + "`x v0.1.0 (/x)`" + `

Caused by:
  failed to load source for dependency ` + "`y`" + `

Caused by:
  unable to update registry ` + "`sparse+https://index.example.com/`" + `

Caused by:
  download of config.json failed

Caused by:
  [6] Could not resolve hostname (Could not resolve host: index.example.com)
`

// What cargo says with no cause of the network, or of another registry than
// crates.io, is the fault of the commit.
func TestAFetchThatFailsFailsTheCommit(t *testing.T) {
	for name, said := range map[string]string{
		"other registry": otherRegistry,
		"no crate":       "    Updating crates.io index\nerror: no matching package named `nope` found\nlocation searched: crates.io index\n",
		"old lock":       "warning: spurious network error (1 try remaining): [6] x\nerror: cannot update the lock file because --locked was passed\n",
		"git":            "error: failed to get `x`\n\nCaused by:\n  network failure seems to have happened\n\nCaused by:\n  failed to resolve address for github.com; class=Net (12)\n",
	} {
		t.Run(name, func(t *testing.T) {
			cargo := standinCargo(t)
			put(t, filepath.Join(cargo, "fetch"), said)
			h := newHarness(t)
			id := h.commit("change", crate("tether", "sealab-tether", "x"))
			res := h.check(t, id, false)
			want := said[strings.Index("\n"+said, "\nerror"):]
			if res.Result != failed || !slices.Equal(names(res.Failures), []string{" sealab-tether"}) || res.Failures[0].Text != want || res.Passed != 5 {
				t.Errorf("the result: %+v", res)
			}
			if got := calls(t, cargo, "build"); len(got) != 0 {
				t.Errorf("the builds: %q", got)
			}
		})
	}
}

// A run that cargo cannot finish for want of memory, processes or disk says
// nothing of the commit.
func TestACargoThatCannotFinishIsABrokenRun(t *testing.T) {
	for name, c := range map[string]struct{ file, said string }{
		"killed": {"build", "error: could not compile `x`\n\nCaused by:\n  process didn't exit successfully: `rustc` (signal: 9, SIGKILL: kill)\n"},
		"disk":   {"build", "error: failed to write\n\nCaused by:\n  No space left on device (os error 28)\n"},
		"spawn":  {"fetch", "error: could not execute process `rustc -vV`\n\nCaused by:\n  Resource temporarily unavailable (os error 11)\n"},
	} {
		t.Run(name, func(t *testing.T) {
			cargo := standinCargo(t)
			put(t, filepath.Join(cargo, c.file), c.said)
			h := newHarness(t)
			id := h.commit("change", crate("tether", "sealab-tether", "x"))
			_, err := h.g.check(t.Context(), checkInput{Commit: id})
			if e, ok := err.(*service.Error); !ok || e.Code != service.Unavailable || !strings.Contains(e.Message, "cargo") {
				t.Errorf("Check: %v", err)
			}
		})
	}
}

// A new start of the gate stops the fetch that was under way, which would
// write in the directory of the new one.
func TestANewStartStopsTheFetchThatWasUnderWay(t *testing.T) {
	standinCargo(t)
	h := newHarness(t)
	h.tasks.hold = make(chan struct{})
	id := h.commit("change", crate("tether", "sealab-tether", "x"))
	ctx, cancel := context.WithCancel(t.Context())
	go h.g.check(ctx, checkInput{Commit: id})
	await(t, "fetch", func() bool { return h.tasks.started() == 1 })
	cancel()
	h.stop()
	h.start(t)
	await(t, "second fetch", func() bool { return h.tasks.started() == 2 })
	close(h.tasks.hold)
	if res := h.check(t, id, false); res.Result != passed {
		t.Errorf("the result: %+v", res)
	}
	h.tasks.mu.Lock()
	defer h.tasks.mu.Unlock()
	if len(h.tasks.stopped) != 1 || !strings.HasSuffix(h.tasks.stopped[0], "-fetch") {
		t.Errorf("stopped: %q", h.tasks.stopped)
	}
}

// The build directory stays between runs, up to its bound.
func TestTheBuildDirectoryHasABound(t *testing.T) {
	standinCargo(t)
	h := newHarness(t)
	id := h.commit("change", crate("tether", "sealab-tether", "x"))
	old := filepath.Join(h.cfg.Work, targetDir, "old")
	for _, size := range []int64{1 << 20, maxTarget + 1} {
		put(t, old, "")
		if err := os.Truncate(old, size); err != nil {
			t.Fatal(err)
		}
		h.check(t, id, true)
		if _, err := os.Stat(old); (err == nil) != (size <= maxTarget) {
			t.Errorf("a directory of %d bytes: %v", size, err)
		}
	}
}

// A whole run runs the tests of each program in its crate, tether in release.
func TestAWholeRunRunsTheRustTests(t *testing.T) {
	cargo := standinCargo(t)
	h := newHarness(t)
	id := h.commit("change", merge(crate("tether", "sealab-tether", "x"), crate("bridge", "sealab-bridge", "x")))
	if res := h.check(t, id, false); res.Result != passed {
		t.Fatalf("%+v", res)
	}
	src := filepath.Join(h.cfg.Work, "run", srcDir)
	want := []string{
		filepath.Join(src, "tether") + " test --release --locked --offline --no-fail-fast",
		filepath.Join(src, "bridge") + " test --locked --offline --no-fail-fast",
	}
	if got := calls(t, cargo, "test"); !slices.Equal(got, want) {
		t.Errorf("the tests: %q, want %q", got, want)
	}
}

// rustTests is the main.rs of a crate with a test that passes, one that is
// ignored, and one that fails the first time alone, with more as further tests.
func rustTests(mark, more string) string {
	return `fn main() {}

#[cfg(test)]
fn first(mark: &str) {
    if std::fs::File::create_new(mark).is_ok() {
        panic!("the first time");
    }
}

#[test]
fn good() {}

#[test]
#[ignore = "it needs a host"]
fn far() {}

mod m {
    #[test]
    fn once() {
        println!("said by once");
        println!("test forged ... ok");
        super::first(` + fmt.Sprintf("%q", mark) + `);
    }
}
` + more
}

// A Rust test that failed runs once more, alone. It is flaky when main has a
// function of its name below the directory of its crate.
func TestARustTestThatFailsRunsOnceMore(t *testing.T) {
	realCargo(t)
	h := newHarness(t)
	mark := filepath.Join(h.marks, "rust")
	files := crate("tether", "sealab-tether", "x")
	files["tether/src/main.rs"] = rustTests(mark, "")
	// The function of another crate is not a test of this one.
	files["bridge/src/other.rs"] = "fn fresh() {}\n"
	h.commit("main", files)
	res := h.check(t, h.commit("change", map[string]string{"tether/src/main.rs": rustTests(mark, fmt.Sprintf(`
#[test]
fn fresh() {
    first(%q);
}

#[test]
fn always() {
    println!("failures:");
    println!("    said after the word");
    panic!("each time");
}
`, mark+"-fresh"))}), false)
	out, _ := h.g.log(t.Context(), commitInput{Commit: res.Commit})
	if res.Result != failed || res.Passed != 6 || res.Failed != 3 || res.NotRun != 2 ||
		!slices.Equal(names(res.Flaky), []string{"sealab-tether m::once"}) ||
		!slices.Equal(names(res.Failures), []string{"sealab-tether always", "sealab-tether fresh"}) {
		t.Fatalf("%+v\n%s", res, out.Log)
	}
	if text := res.Flaky[0].Text; !strings.Contains(text, "said by once") || !strings.Contains(text, "the first time") {
		t.Errorf("the flake: %q", text)
	}
	for _, f := range res.Failures {
		if f.NewFlaky != (f.Test == "fresh") {
			t.Errorf("new_flaky of %s: %v", f.Test, f.NewFlaky)
		}
		if f.Test == "always" && (!strings.Contains(f.Text, "said after the word") || !strings.Contains(f.Text, "each time")) {
			t.Errorf("the failure: %q", f.Text)
		}
	}
	if flakes, _ := h.g.flakes(t.Context(), none{}); len(flakes.Flakes) != 2 {
		t.Errorf("Flakes: %+v", flakes.Flakes)
	}
	if !strings.Contains(out.Log, "test far ... ignored, it needs a host") {
		t.Errorf("the log names no ignored test:\n%s", out.Log)
	}
}

// A test binary that ends with no result, and test code that does not compile,
// fail the commit with what cargo said.
func TestACargoTestWithNoResultFailsTheCommit(t *testing.T) {
	realCargo(t)
	for name, c := range map[string]struct{ code, says string }{
		"abort":   {"#[test]\nfn a() { std::process::abort() }\n", "SIGABRT"},
		"compile": {"#[cfg(test)]\nmod t {\n    fn a() { nothing() }\n}\n", "nothing"},
		"exit":    {"#[test]\nfn a() { std::process::exit(0) }\n", "running 1 test"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			files := crate("tether", "sealab-tether", "x")
			files["tether/src/main.rs"] += c.code
			res := h.check(t, h.commit("change", files), false)
			if res.Result != failed || !slices.Equal(names(res.Failures), []string{"sealab-tether "}) || !strings.Contains(res.Failures[0].Text, c.says) {
				t.Errorf("%+v", res)
			}
		})
	}
}

// The output of a failed test can hold the last line of a test binary that it
// started, and that line does not stand for the end of a later binary.
func TestANestedLastLineHidesNoBinaryWithNoResult(t *testing.T) {
	first := "running 1 test\ntest parent ... FAILED\n\nfailures:\n\n---- parent stdout ----\n" +
		"the child said:\nfailures:\n    parent\n\ntest result: FAILED. 0 passed; 1 failed\n\n" +
		"failures:\n    parent\n\ntest result: FAILED. 0 passed; 1 failed\n\n"
	if _, _, cut := libtest(first); cut != 0 {
		t.Errorf("a whole binary: %d cut", cut)
	}
	if _, _, cut := libtest(first + "running 2 tests\n"); cut != 1 {
		t.Errorf("a binary with no last line after it: %d cut", cut)
	}
}

// A test binary that ends with the status of a failed test, and no result, is
// not hidden by a failed test of another binary.
func TestABinaryWithNoResultBesideAFailedTestFailsTheCommit(t *testing.T) {
	realCargo(t)
	h := newHarness(t)
	files := crate("tether", "sealab-tether", "x")
	files["tether/src/main.rs"] += "#[test]\nfn bad() { panic!() }\n"
	files["tether/tests/other.rs"] = "#[test]\nfn a() { std::process::exit(101) }\n"
	res := h.check(t, h.commit("change", files), false)
	if res.Result != failed || !slices.Equal(names(res.Failures), []string{"sealab-tether ", "sealab-tether bad"}) {
		t.Errorf("%+v", res)
	}
}

// The signal of the kernel says nothing of the commit.
func TestACargoTestThatCannotFinishIsABrokenRun(t *testing.T) {
	cargo := standinCargo(t)
	put(t, filepath.Join(cargo, "test"), "error: test failed\n\nCaused by:\n  process didn't exit successfully: `x` (signal: 9, SIGKILL: kill)\n")
	h := newHarness(t)
	id := h.commit("change", crate("tether", "sealab-tether", "x"))
	_, err := h.g.check(t.Context(), checkInput{Commit: id})
	if e, ok := err.(*service.Error); !ok || e.Code != service.Unavailable || !strings.Contains(e.Message, "cargo test of sealab-tether") {
		t.Errorf("Check: %v", err)
	}
}

// shortTests gives the cargo test of the crates a limit that a hung one meets,
// and the second try of a hung test its own.
func shortTests(t *testing.T, all, hung time.Duration) {
	oldAll, oldHung := testLimit, hungLimit
	testLimit, hungLimit = all, hung
	t.Cleanup(func() { testLimit, hungLimit = oldAll, oldHung })
}

// libtest has no time limit, so the suite has one. A test that libtest named as
// slow and that has no result gets a second try alone, and the tests with no
// result run without it.
func TestACargoTestWithNoEnd(t *testing.T) {
	// The first cargo test starts a process, as cargo starts a test binary,
	// and waits for it.
	const hang = `echo 'test a ... ok'; echo 'test b has been running for over 60 seconds'; sleep 30 & echo $! >$d/pid; wait`
	for name, c := range map[string]struct {
		first, rest, again string
		// all is the limit of a cargo test.
		all           time.Duration
		flaky, failed []string
		passed, calls int
	}{
		"passes alone": {hang, `echo 'test c ... ok'`, `echo 'test b ... ok'`, 2 * time.Second,
			[]string{"sealab-tether b"}, nil, 7, 3},
		// The second try of a hung test has the shorter limit.
		"hangs alone": {hang, `echo 'test c ... ok'`, `sleep 3; echo 'test b ... ok'`, 5 * time.Second,
			nil, []string{"sealab-tether b"}, 7, 3},
		"the others hang": {hang, `sleep 30`, `echo 'test b ... ok'`, 2 * time.Second,
			[]string{"sealab-tether b"}, []string{"sealab-tether "}, 6, 3},
		"the others abort": {hang, `echo "process didn't exit successfully" >&2; exit 101`, `echo 'test b ... ok'`, 2 * time.Second,
			[]string{"sealab-tether b"}, []string{"sealab-tether "}, 6, 3},
		"no test is named": {`echo 'test a ... ok'; exec sleep 30`, "", "", 2 * time.Second,
			nil, []string{"sealab-tether "}, 6, 1},
	} {
		t.Run(name, func(t *testing.T) {
			cargo := standinCargo(t)
			shortTests(t, c.all, time.Second)
			put(t, filepath.Join(cargo, "run"), fmt.Sprintf("case \"$*\" in\n*--skip*) %s ;;\n*'--exact b') %s ;;\n*) %s ;;\nesac\n", c.rest, c.again, c.first))
			h := newHarness(t)
			files := crate("tether", "sealab-tether", "x")
			files["tether/src/b.rs"] = "fn b() {}\n"
			h.commit("main", files)
			res := h.check(t, h.git("rev-parse", "main"), false)
			want := passed
			if c.failed != nil {
				want = failed
			}
			if res.Result != want || res.Passed != c.passed || res.Failed != min(c.calls-1, 1) ||
				!slices.Equal(names(res.Flaky), c.flaky) || !slices.Equal(names(res.Failures), c.failed) {
				t.Errorf("%+v", res)
			}
			got := calls(t, cargo, "test")
			if len(got) != c.calls {
				t.Fatalf("the tests: %q", got)
			}
			if c.calls == 1 {
				if text := res.Failures[0].Text; !strings.Contains(text, "no end in 2s") || !strings.Contains(text, "test a ... ok") {
					t.Errorf("the failure: %q", text)
				}
				return
			}
			if !strings.HasSuffix(got[1], " --no-fail-fast -- --exact --skip a --skip b") || !strings.HasSuffix(got[2], " --no-fail-fast -- --exact b") {
				t.Errorf("the tests: %q", got)
			}
			pid, err := os.ReadFile(filepath.Join(cargo, "pid"))
			if err != nil {
				t.Fatal(err)
			}
			// A process with no parent stays as a zombie until init reaps it.
			stat, err := os.ReadFile("/proc/" + strings.TrimSpace(string(pid)) + "/stat")
			if err == nil && !strings.Contains(string(stat), ") Z ") {
				t.Errorf("the process of the hung test runs on: %s", stat)
			}
		})
	}
}
