//! `sealab-tether run`, as a caller sees it: the two files, the notify socket,
//! its own standard error and how it ends.
//!
//! The command of each test is a script, `COMMAND` below. It runs the text
//! `before`, starts a second process in a session of its own that runs the text
//! `task` with the inherited streams, writes that process's pid to the pidfile,
//! and returns 0. The second process is what the pidfile names.

mod common;

use common::{bytes, filters, first_data, holds_the_end, without_landlock, Dir, KEEP};
use std::fs::{self, File, OpenOptions};
use std::io::ErrorKind;
use std::os::fd::AsRawFd;
use std::os::unix::fs::MetadataExt;
use std::os::unix::net::UnixDatagram;
use std::os::unix::process::ExitStatusExt;
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Output, Stdio};
use std::time::{Duration, Instant};

/// `$1` is the pidfile, `$2` is `before`, `$3` is `task`.
const COMMAND: &str = r#"
eval "$2"
setsid sh -c "$3" &
echo $! > "$1"
"#;

/// The longest that a test waits for anything.
const WAIT: Duration = Duration::from_secs(20);

/// The directory of one test, with the files of the line, and a notify socket.
struct Test {
    dir: Dir,
    notify: UnixDatagram,
}

impl Test {
    fn new(name: &str) -> Test {
        let dir = Dir::new(name);
        File::create(dir.join("stdout")).unwrap();
        File::create(dir.join("stderr")).unwrap();
        let notify = UnixDatagram::bind(dir.join("notify")).unwrap();
        notify.set_read_timeout(Some(WAIT)).unwrap();
        Test { dir, notify }
    }

    fn path(&self, name: &str) -> PathBuf {
        self.dir.join(name)
    }

    fn read(&self, name: &str) -> Vec<u8> {
        fs::read(self.path(name)).unwrap_or_default()
    }

    /// The line with these bounds, and this command after `--`.
    fn line(&self, keep: (u64, usize), command: &[&str]) -> Command {
        let mut line = Command::new(env!("CARGO_BIN_EXE_sealab-tether"));
        line.arg("run")
            .arg("--stdout")
            .arg(self.path("stdout"))
            .args(["--stdout-keep", &keep.0.to_string()])
            .arg("--stderr")
            .arg(self.path("stderr"))
            .args(["--stderr-keep", &keep.1.to_string()])
            .arg("--pidfile")
            .arg(self.path("pid"))
            .arg("--")
            .args(command)
            .current_dir(&self.dir.0)
            .env("NOTIFY_SOCKET", self.path("notify"))
            .stdin(Stdio::null())
            .stdout(Stdio::piped())
            .stderr(Stdio::piped());
        line
    }

    /// The line with `COMMAND`.
    fn script(&self, keep: (u64, usize), before: &str, task: &str) -> Command {
        let pid = self.path("pid");
        let pid = pid.to_str().unwrap();
        self.line(keep, &["sh", "-c", COMMAND, "sh", pid, before, task])
    }

    fn start(&self, before: &str, task: &str) -> Child {
        self.script((1 << 20, 1 << 20), before, task)
            .spawn()
            .unwrap()
    }

    fn run(&self, before: &str, task: &str) -> Output {
        ended(self.start(before, task))
    }

    /// The next message on the notify socket.
    fn ready(&self) {
        let mut message = [0; 64];
        let length = self.notify.recv(&mut message).expect("no message");
        assert_eq!(&message[..length], b"READY=1");
    }

    /// The notify socket holds no message.
    fn no_message(&self) {
        self.notify.set_nonblocking(true).unwrap();
        let none = self.notify.recv(&mut [0; 64]).unwrap_err();
        assert_eq!(none.kind(), ErrorKind::WouldBlock);
    }

    /// Waits until the file holds `text`, with a bound.
    fn holds(&self, name: &str, text: &[u8]) {
        let say = || {
            let held = self.read(name);
            format!("{name} holds {:?}", String::from_utf8_lossy(&held))
        };
        until(|| self.read(name) == text, say);
    }
}

fn until(mut done: impl FnMut() -> bool, say: impl Fn() -> String) {
    let deadline = Instant::now() + WAIT;
    while !done() {
        assert!(Instant::now() < deadline, "{}", say());
        std::thread::sleep(Duration::from_millis(5));
    }
}

/// The end of the tether, with a bound. Its standard output takes nothing.
fn ended(mut child: Child) -> Output {
    let deadline = Instant::now() + WAIT;
    while child.try_wait().unwrap().is_none() {
        if Instant::now() >= deadline {
            let _ = child.kill();
            panic!("the tether does not end: {:?}", child.wait_with_output());
        }
        std::thread::sleep(Duration::from_millis(5));
    }
    let out = child.wait_with_output().unwrap();
    assert_eq!(out.stdout, b"", "{out:?}");
    out
}

fn said(out: &Output) -> String {
    String::from_utf8(out.stderr.clone()).unwrap()
}

/// The tether exited with `status`, and said nothing.
fn exited(out: &Output, status: i32) {
    assert_eq!(out.status.code(), Some(status), "{out:?}");
    assert_eq!(said(out), "");
}

/// The tether killed itself, and said why in one line.
fn killed(out: &Output, why: &str) {
    assert_eq!(out.status.signal(), Some(libc::SIGKILL), "{out:?}");
    let text = said(out);
    assert_eq!(text.lines().count(), 1, "{text}");
    assert!(text.starts_with("sealab-tether run: "), "{text}");
    assert!(text.contains(why), "{text}");
}

#[test]
fn every_byte_of_both_streams_is_in_its_file_and_the_status_passes() {
    let test = Test::new("every");
    let mut input = [bytes(300_000, 1), bytes(200_000, 2)];
    for (input, name) in input.iter_mut().zip(["out", "err"]) {
        input.extend(b"\nno newline");
        fs::write(test.path(name), input).unwrap();
    }
    let out = test.run("", "cat out; cat err >&2; exit 7");
    exited(&out, 7);
    test.ready();
    assert!(test.read("stdout") == input[0], "standard output differs");
    assert!(test.read("stderr") == input[1], "standard error differs");
}

#[test]
fn the_command_has_the_standard_input_of_the_tether() {
    let test = Test::new("stdin");
    fs::write(test.path("input"), "given\n").unwrap();
    let mut line = test.script((4096, 4096), "cat > got", "true");
    line.stdin(File::open(test.path("input")).unwrap());
    exited(&ended(line.spawn().unwrap()), 0);
    assert_eq!(test.read("got"), b"given\n");
}

/// The first hole of the file.
fn first_hole(file: &Path) -> u64 {
    let file = File::open(file).unwrap();
    // SAFETY: the call takes no pointer.
    let at = unsafe { libc::lseek(file.as_raw_fd(), 0, libc::SEEK_HOLE) };
    u64::try_from(at).unwrap()
}

#[test]
fn a_result_past_the_bound_keeps_the_first_bytes_and_counts_each() {
    let test = Test::new("bound");
    let input = bytes(5_000_000, 3);
    fs::write(test.path("out"), &input).unwrap();
    let block = fs::metadata(test.path("stdout")).unwrap().blksize();
    // The bound falls within a block.
    let keep = 3 * block + 100;
    let kept = 4 * block;
    let out = ended(test.script((keep, KEEP), "", "cat out").spawn().unwrap());
    exited(&out, 0);
    let file = test.path("stdout");
    let meta = fs::metadata(&file).unwrap();
    assert_eq!(meta.len(), input.len() as u64);
    assert_eq!((first_data(&file), first_hole(&file)), (0, kept));
    let text = test.read("stdout");
    assert!(text[..kept as usize] == input[..kept as usize]);
    assert!(text[kept as usize..].iter().all(|b| *b == 0));
    assert!(meta.blocks() * 512 <= kept + block, "{}", meta.blocks());
}

#[test]
fn the_log_keeps_its_end() {
    let test = Test::new("end");
    let input = bytes(40 * KEEP + 123, 4);
    fs::write(test.path("err"), &input).unwrap();
    let out = ended(test.script((4096, KEEP), "", "cat err >&2").spawn().unwrap());
    exited(&out, 0);
    holds_the_end(&test.path("stderr"), &input);
}

#[test]
fn ready_comes_once_after_the_command_returned_and_it_has_no_notify_socket() {
    let test = Test::new("ready");
    let before = r#"echo "${NOTIFY_SOCKET-none}" > socket; sleep 0.3; : > returning"#;
    let child = test.start(before, "until [ -e go ]; do sleep 0.01; done");
    test.ready();
    assert!(test.path("returning").exists(), "ready before the command");
    File::create(test.path("go")).unwrap();
    exited(&ended(child), 0);
    test.no_message();
    assert_eq!(test.read("socket"), b"none\n");
}

#[test]
fn a_command_that_fails_is_a_failed_start_with_its_line_in_the_log() {
    let test = Test::new("fails");
    let child = test.start("echo 'no such image' >&2; exit 125", "true");
    exited(&ended(child), 125);
    test.no_message();
    assert_eq!(test.read("stderr"), b"no such image\n");
}

#[test]
fn a_command_that_a_signal_ends_gives_128_and_the_number() {
    let test = Test::new("command-signal");
    let out = test.run("echo out; echo log >&2; kill -9 $$", "true");
    exited(&out, 137);
    test.no_message();
    assert_eq!(test.read("stdout"), b"out\n");
    assert_eq!(test.read("stderr"), b"log\n");
}

#[test]
fn a_command_that_does_not_start_ends_the_tether() {
    let test = Test::new("no-command");
    let out = ended(test.line((4096, 4096), &["/no/such"]).spawn().unwrap());
    killed(&out, "cannot start the command: No such file or directory");
    test.no_message();
}

#[test]
fn with_no_notify_socket_the_task_runs_and_its_status_passes() {
    let test = Test::new("unnotified");
    let mut line = test.script((4096, 4096), "", "echo ran; exit 4");
    line.env_remove("NOTIFY_SOCKET");
    exited(&ended(line.spawn().unwrap()), 4);
    assert_eq!(test.read("stdout"), b"ran\n");
}

/// The tether reads while the command runs: a command that says more than a
/// pipe holds returns.
#[test]
fn a_command_that_says_more_than_a_pipe_holds_returns() {
    let test = Test::new("much");
    let input = bytes(500_000, 5);
    fs::write(test.path("err"), &input).unwrap();
    exited(&test.run("cat err >&2", "true"), 0);
    assert!(test.read("stderr") == input);
}

fn signal(child: &Child, signal: libc::c_int) {
    // SAFETY: the call takes integers alone.
    assert_eq!(unsafe { libc::kill(child.id() as libc::pid_t, signal) }, 0);
}

/// Counts each SIGTERM, ends after `go` appears, and exits 9.
const STOPPED: &str = "n=0; trap 'n=$((n+1)); : > stopped; echo term' TERM; echo up; \
    until [ -e go ]; do sleep 0.01; done; echo got $n; exit 9";

#[test]
fn a_stop_reaches_the_process_of_the_pidfile_once() {
    let test = Test::new("stop");
    let child = test.start("", STOPPED);
    test.ready();
    test.holds("stdout", b"up\n");
    signal(&child, libc::SIGTERM);
    test.holds("stdout", b"up\nterm\n");
    // It ends by none of these, and the process gets no second signal.
    for other in [libc::SIGTERM, libc::SIGINT, libc::SIGHUP, libc::SIGUSR1] {
        signal(&child, other);
    }
    std::thread::sleep(Duration::from_millis(100));
    File::create(test.path("go")).unwrap();
    exited(&ended(child), 9);
    assert_eq!(test.read("stdout"), b"up\nterm\ngot 1\n");
}

/// As `COMMAND`, but it returns after `return` appears, with the process of the
/// pidfile already there.
const LATE_COMMAND: &str = r#"
eval "$2"
setsid sh -c "$3" &
echo $! > "$1"
until [ -e return ]; do sleep 0.01; done
"#;

#[test]
fn a_stop_during_the_start_reaches_the_command_and_then_the_process() {
    let test = Test::new("early");
    // The queue of the notify socket is full, so `READY=1` waits.
    let other = UnixDatagram::unbound().unwrap();
    other.set_nonblocking(true).unwrap();
    let mut filled = 0;
    while other.send_to(b"other", test.path("notify")).is_ok() {
        filled += 1;
    }
    let pid = test.path("pid");
    let before = "trap 'echo term >> terms' TERM";
    let pid = pid.to_str().unwrap();
    let command = ["sh", "-c", LATE_COMMAND, "sh", pid, before, STOPPED];
    let child = test.line((4096, 4096), &command).spawn().unwrap();
    test.holds("stdout", b"up\n");
    signal(&child, libc::SIGTERM);
    test.holds("terms", b"term\n");
    // The command gets no second signal.
    signal(&child, libc::SIGTERM);
    std::thread::sleep(Duration::from_millis(100));
    File::create(test.path("return")).unwrap();
    until(|| test.path("stopped").exists(), || "no SIGTERM".into());
    for _ in 0..filled {
        test.notify.recv(&mut [0; 64]).unwrap();
    }
    test.ready();
    File::create(test.path("go")).unwrap();
    exited(&ended(child), 9);
    assert_eq!(test.read("stdout"), b"up\nterm\ngot 1\n");
    assert_eq!(test.read("terms"), b"term\n");
}

#[test]
fn a_stop_that_ends_the_command_is_a_failed_start() {
    let test = Test::new("early-end");
    let child = test.start(": > started; until [ -e go ]; do sleep 0.01; done", "true");
    until(|| test.path("started").exists(), || "no command".into());
    signal(&child, libc::SIGTERM);
    exited(&ended(child), 128 + libc::SIGTERM);
    test.no_message();
}

#[test]
fn a_process_that_a_signal_ends_is_no_status() {
    let test = Test::new("signal");
    let out = test.run("", "echo last; kill -9 $$");
    killed(&out, "signal: 9");
    test.ready();
    assert_eq!(test.read("stdout"), b"last\n");
}

#[test]
fn a_pidfile_that_names_no_process_of_the_task_ends_the_tether() {
    for (name, text, why) in [
        ("missing", None, "No such file or directory"),
        ("words", Some("x"), "holds no pid"),
        ("group", Some("0"), "holds no pid"),
        ("other", Some("1"), "No child processes"),
    ] {
        let test = Test::new(&format!("pidfile-{name}"));
        if let Some(text) = text {
            fs::write(test.path("pid"), text).unwrap();
        }
        let out = ended(test.line((4096, 4096), &["true"]).spawn().unwrap());
        killed(&out, why);
    }
}

#[test]
fn a_pipe_that_does_not_end_ends_the_tether_after_2_seconds() {
    let test = Test::new("held");
    let child = test.start("", "echo kept; until [ -e go ]; do sleep 0.01; done");
    test.ready();
    test.holds("stdout", b"kept\n");
    let pid = String::from_utf8(test.read("pid")).unwrap();
    // This process is outside the task, and holds the pipe past its end.
    let held = OpenOptions::new()
        .write(true)
        .open(format!("/proc/{}/fd/1", pid.trim()))
        .unwrap();
    let start = Instant::now();
    File::create(test.path("go")).unwrap();
    let out = ended(child);
    let took = start.elapsed();
    drop(held);
    killed(&out, "a pipe did not end");
    assert!(took >= Duration::from_secs(2), "{took:?}");
    assert!(took < Duration::from_secs(10), "{took:?}");
    assert_eq!(test.read("stdout"), b"kept\n");
}

#[test]
fn a_file_that_is_not_there_is_status_2_and_nothing_starts() {
    for name in ["stdout", "stderr"] {
        let test = Test::new(&format!("absent-{name}"));
        fs::remove_file(test.path(name)).unwrap();
        let out = test.run(": > started", "true");
        assert_eq!(out.status.code(), Some(2), "{out:?}");
        let text = said(&out);
        assert_eq!(text.lines().count(), 1, "{text}");
        assert!(text.contains("No such file or directory"), "{text}");
        assert!(!test.path(name).exists(), "{name} is made");
        assert!(!test.path("started").exists(), "the command ran");
        test.no_message();
    }
}

#[test]
fn a_line_that_it_cannot_read_is_status_2_and_nothing_starts() {
    let test = Test::new("usage");
    let out = test.path("stdout");
    let out = out.to_str().unwrap();
    #[rustfmt::skip]
    let good = [
        "--stdout", out, "--stdout-keep", "4096",
        "--stderr", out, "--stderr-keep", "4096",
        "--pidfile", "pid",
        "--", "touch", "started",
    ];
    let run = |args: &[&str]| {
        Command::new(env!("CARGO_BIN_EXE_sealab-tether"))
            .arg("run")
            .args(args)
            .current_dir(&test.dir.0)
            .stdin(Stdio::null())
            .output()
            .unwrap()
    };
    let changed = |at: usize, to: &'static str| {
        let mut args = good;
        args[at] = to;
        args.to_vec()
    };
    let mut lines = vec![
        Vec::new(),
        good[..10].to_vec(),
        // No command.
        good[..11].to_vec(),
        changed(0, "--result"),
        changed(10, "touch"),
    ];
    for at in [3, 7] {
        for bytes in ["", "x", "+4096", "4095", "1073741825"] {
            lines.push(changed(at, bytes));
        }
    }
    for args in lines {
        let out = run(&args);
        assert_eq!(out.status.code(), Some(2), "{args:?}: {out:?}");
        let text = said(&out);
        assert_eq!(text.lines().count(), 1, "{args:?}: {text}");
        assert!(text.contains("sealab-tether run"), "{args:?}: {text}");
        assert!(!test.path("started").exists(), "{args:?}");
    }
    // The line that the others change is a good one: it starts the command,
    // which leaves no pidfile.
    assert_eq!(run(&good).status.signal(), Some(libc::SIGKILL));
    assert!(test.path("started").exists());
}

#[test]
fn a_failed_write_of_the_result_is_said_once_and_the_task_goes_on() {
    let test = Test::new("full");
    fs::remove_file(test.path("stdout")).unwrap();
    std::os::unix::fs::symlink("/dev/full", test.path("stdout")).unwrap();
    let out = test.run(
        "",
        "head -c 300000 /dev/zero; sleep 0.1; echo more; echo log >&2; exit 5",
    );
    assert_eq!(out.status.code(), Some(5), "{out:?}");
    let text = said(&out);
    assert_eq!(text.lines().count(), 1, "{text}");
    assert!(text.contains("No space left on device"), "{text}");
    assert_eq!(test.read("stderr"), b"log\n");
}

#[test]
fn the_tether_is_confined_after_ready() {
    let test = Test::new("confined");
    let child = test.start("", "until [ -e go ]; do sleep 0.01; done; echo late");
    test.ready();
    let tether = child.id().to_string();
    until(|| filters(&tether) > filters("self"), || "no filter".into());
    File::create(test.path("go")).unwrap();
    exited(&ended(child), 0);
    assert_eq!(test.read("stdout"), b"late\n");
}

#[test]
fn a_kernel_that_cannot_confine_fails_the_start() {
    let test = Test::new("kernel");
    let mut line = test.script((4096, 4096), ": > started", "true");
    let out = ended(without_landlock(&mut line).spawn().unwrap());
    assert_eq!(out.status.code(), Some(1), "{out:?}");
    let release = fs::read_to_string("/proc/sys/kernel/osrelease").unwrap();
    let expected = format!(
        "sealab-tether run: this kernel, {}, cannot confine the process: \
         sealab needs Linux 6.12 or later (Landlock: the kernel has none: ",
        release.trim_end()
    );
    let text = said(&out);
    assert!(text.starts_with(&expected), "{text}");
    assert_eq!(text.lines().count(), 1, "{text}");
    assert!(!test.path("started").exists(), "the command ran");
    test.no_message();
}
