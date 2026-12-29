//! `sealab-tether` in the seat of podman's monitor, as podman, the runtime and
//! systemd see it: the two pipes of podman, the line of the runtime, the files,
//! the status and the end.
//!
//! The test plays podman. It makes the two pipes, sets the variables, starts
//! the tether with a monitor's line, sends the byte and reads the sync pipe. It
//! is a child subreaper, so the tether that stays becomes its child. The
//! runtime is the script `common/runtime.sh`, which starts the text of the file
//! `task` as the task. A datagram socket of the test stands for systemd's.

#[allow(dead_code)]
mod common;

#[cfg(debug_assertions)]
use common::holds_the_end;
use common::{bytes, filters, Dir, KEEP};
use std::fs::{self, File, OpenOptions};
use std::io::{self, BufRead, BufReader, PipeReader, PipeWriter, Read, Write};
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::os::unix::net::{UnixDatagram, UnixListener, UnixStream};
use std::os::unix::process::{CommandExt, ExitStatusExt};
use std::os::unix::thread::JoinHandleExt;
use std::path::PathBuf;
use std::process::{Command, ExitStatus, Stdio};
use std::sync::mpsc;
use std::time::{Duration, Instant};

/// The script that stands for the runtime.
const RUNTIME: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/tests/common/runtime.sh");

/// Waits for the file `go`, and ends also when the test's directory is gone.
const GO: &str = "until [ -e go ] || [ ! -e task ]; do sleep 0.01; done";

/// The longest that a test waits for anything.
const WAIT: Duration = Duration::from_secs(20);

const ID: &str = "0123abc";

/// The directory of one test, with the files of the variables.
struct Test {
    dir: Dir,
    /// The path that starts the tether.
    program: PathBuf,
}

impl Test {
    fn new(name: &str) -> Test {
        let dir = Dir::new(&format!("seat-{name}"));
        for file in ["stdout", "stderr", "facts"] {
            File::create(dir.join(file)).unwrap();
        }
        fs::create_dir(dir.join("exits")).unwrap();
        // It takes each datagram, and closes what comes with it, as systemd does.
        let socket = UnixDatagram::bind(dir.join("systemd")).unwrap();
        std::thread::spawn(move || loop {
            datagram(&socket);
        });
        let program = env!("CARGO_BIN_EXE_sealab-tether").into();
        Test { dir, program }
    }

    fn path(&self, name: &str) -> PathBuf {
        self.dir.join(name)
    }

    fn read(&self, name: &str) -> Vec<u8> {
        fs::read(self.path(name)).unwrap_or_default()
    }

    fn text(&self, name: &str) -> String {
        String::from_utf8_lossy(&self.read(name)).into_owned()
    }

    /// Waits until the file holds `text`, with a bound.
    fn holds(&self, name: &str, text: &[u8]) {
        until(
            || self.read(name) == text,
            || format!("{name} holds {:?}", self.text(name)),
        );
    }

    fn task(&self, text: &str) {
        fs::write(self.path("task"), text).unwrap();
    }

    /// The monitor's line, as podman builds it.
    fn line(&self) -> Vec<String> {
        let path = |name: &str| self.path(name).to_str().unwrap().to_string();
        [
            "--api-version",
            "1",
            "-c",
            ID,
            "-u",
            ID,
            "-r",
            RUNTIME,
            "-b",
            &path("bundle"),
            "-p",
            &path("task.pid"),
            "--exit-dir",
            &path("exits"),
            "--conmon-pidfile",
            &path("seat.pid"),
        ]
        .map(String::from)
        .to_vec()
    }

    /// The command of the tether with this line and the variables of a task
    /// with no tethers.
    fn command(&self, line: &[String]) -> Command {
        let mut command = Command::new(&self.program);
        command
            .args(line)
            .current_dir(&self.dir.0)
            .env("SEALAB_TETHER_STDOUT", self.path("stdout"))
            .env("SEALAB_TETHER_STDOUT_KEEP", "1048576")
            .env("SEALAB_TETHER_STDERR", self.path("stderr"))
            .env("SEALAB_TETHER_STDERR_KEEP", "1048576")
            .env("SEALAB_TETHER_NOTIFY", self.path("systemd"))
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(File::create(self.path("journal")).unwrap());
        command
    }

    /// The command of a task with tethers, whose `up` is `sh` with `script`.
    fn network(&self, script: &str) -> Command {
        fs::write(self.path("up"), script).unwrap();
        let mut command = self.command(&self.line());
        command
            .env("SEALAB_TETHER_ALLOW", "out tcp to host:80")
            .env("SEALAB_TETHER_AT", self.path("ns"))
            .env("SEALAB_TETHER_FACTS", self.path("facts"))
            .env("SEALAB_TETHER_FACTS_KEEP", KEEP.to_string())
            .env("SEALAB_TETHER_TEST_UP", self.path("up"));
        command
    }

    /// The words that the tether itself has said: its lines in the journal.
    fn own(&self) -> Vec<String> {
        self.text("journal")
            .lines()
            .filter(|line| line.starts_with("sealab: "))
            .map(String::from)
            .collect()
    }

    fn start(&self) -> Seat {
        seat(self.command(&self.line()))
    }
}

/// The two pipes of podman, at the tether.
struct Seat {
    sync: mpsc::Receiver<String>,
    /// The process that podman starts has ended with this.
    first: ExitStatus,
    first_pid: u32,
}

/// Starts the tether as podman does, and sends the byte.
fn seat(command: Command) -> Seat {
    seat_naming(command, None)
}

/// As `seat`, and with `pipe`, `SEALAB_TETHER_SERVE` holds the number of the
/// start pipe, 0, or of the sync pipe, 1.
fn seat_naming(mut command: Command, pipe: Option<usize>) -> Seat {
    // SAFETY: the call takes integers alone.
    assert_eq!(
        unsafe { libc::prctl(libc::PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) },
        0
    );
    let (start_read, mut start_write): (PipeReader, PipeWriter) = io::pipe().unwrap();
    let (sync_read, sync_write) = io::pipe().unwrap();
    let numbers = [start_read.as_raw_fd(), sync_write.as_raw_fd()];
    command
        .env("_OCI_STARTPIPE", numbers[0].to_string())
        .env("_OCI_SYNCPIPE", numbers[1].to_string());
    if let Some(at) = pipe {
        command.env("SEALAB_TETHER_SERVE", numbers[at].to_string());
    }
    // SAFETY: the closure calls `fcntl` alone, which is async-signal-safe.
    unsafe {
        command.pre_exec(move || {
            for fd in numbers {
                if libc::fcntl(fd, libc::F_SETFD, 0) < 0 {
                    return Err(io::Error::last_os_error());
                }
            }
            Ok(())
        });
    }
    let mut child = command.spawn().unwrap();
    drop((start_read, sync_write));
    // A tether that reads no byte has ended.
    let _ = start_write.write_all(b"\0");
    let first_pid = child.id();
    let first = child.wait().unwrap();
    let (lines, sync) = mpsc::channel();
    std::thread::spawn(move || {
        for line in BufReader::new(sync_read).lines() {
            let _ = lines.send(line.unwrap());
        }
    });
    Seat {
        sync,
        first,
        first_pid,
    }
}

impl Seat {
    /// The one message of the sync pipe.
    fn message(&self, test: &Test) -> serde_json::Value {
        let line = self.sync.recv_timeout(WAIT);
        let line = line
            .unwrap_or_else(|e| panic!("no message: {e}: {}{}", test.text("journal"), self.first));
        serde_json::from_str(&line).unwrap()
    }

    /// The task runs: the sync pipe gave its pid.
    fn started(&self, test: &Test) -> i32 {
        let message = self.message(test);
        let pid: i32 = test.text("task.pid").trim().parse().unwrap();
        assert_eq!(message, serde_json::json!({ "data": pid }));
        pid
    }

    /// The start failed, and why.
    fn refused(&self, test: &Test) -> String {
        let message = self.message(test);
        assert_eq!(message["data"], -1, "{message}");
        message["message"].as_str().unwrap().to_string()
    }
}

/// One datagram, and the descriptors that came with it.
fn datagram(socket: &UnixDatagram) -> (String, Vec<OwnedFd>) {
    let mut bytes = [0u8; 256];
    // Room for a `cmsghdr` with a few descriptors, aligned as it needs.
    let mut control = [0u64; 16];
    let mut iov = libc::iovec {
        iov_base: bytes.as_mut_ptr().cast(),
        iov_len: bytes.len(),
    };
    // SAFETY: `msghdr` is plain data, and all zero is a valid value of it.
    let mut message: libc::msghdr = unsafe { std::mem::zeroed() };
    message.msg_iov = &mut iov;
    message.msg_iovlen = 1;
    message.msg_control = control.as_mut_ptr().cast();
    message.msg_controllen = std::mem::size_of_val(&control) as _;
    // SAFETY: `message` points at `iov` and `control`, which outlive the call.
    let length = unsafe { libc::recvmsg(socket.as_raw_fd(), &mut message, libc::MSG_CMSG_CLOEXEC) };
    assert!(length >= 0, "no datagram: {}", io::Error::last_os_error());
    let mut passed = Vec::new();
    // SAFETY: the kernel has written the headers that these calls walk, and each
    // descriptor of them is new and has no other owner.
    unsafe {
        let mut header = libc::CMSG_FIRSTHDR(&message);
        while !header.is_null() {
            if (*header).cmsg_type == libc::SCM_RIGHTS {
                let data = libc::CMSG_DATA(header).cast::<libc::c_int>();
                let size = (*header).cmsg_len as usize - libc::CMSG_LEN(0) as usize;
                for at in 0..size / std::mem::size_of::<libc::c_int>() {
                    passed.push(OwnedFd::from_raw_fd(data.add(at).read_unaligned()));
                }
            }
            header = libc::CMSG_NXTHDR(&message, header);
        }
    }
    let text = String::from_utf8_lossy(&bytes[..length as usize]).into_owned();
    (text, passed)
}

/// The pid of the tether that stays.
fn tether(test: &Test) -> libc::pid_t {
    until(|| !test.read("seat.pid").is_empty(), || "no pid".into());
    test.text("seat.pid").trim().parse().unwrap()
}

/// The end of the tether that stays, with a bound.
fn ended(test: &Test) -> ExitStatus {
    let pid = tether(test);
    let deadline = Instant::now() + WAIT;
    loop {
        let mut status = 0;
        // SAFETY: the kernel writes one `int` at `status`.
        let got = unsafe { libc::waitpid(pid, &mut status, libc::WNOHANG) };
        assert!(got >= 0, "{}", io::Error::last_os_error());
        if got == pid {
            return ExitStatus::from_raw(status);
        }
        if Instant::now() >= deadline {
            signal(pid, libc::SIGKILL);
            panic!("the tether does not end: {}", test.text("journal"));
        }
        std::thread::sleep(Duration::from_millis(5));
    }
}

fn until(mut done: impl FnMut() -> bool, say: impl Fn() -> String) {
    let deadline = Instant::now() + WAIT;
    while !done() {
        assert!(Instant::now() < deadline, "{}", say());
        std::thread::sleep(Duration::from_millis(5));
    }
}

fn signal(pid: libc::pid_t, signal: libc::c_int) {
    // SAFETY: the call takes integers alone.
    assert_eq!(unsafe { libc::kill(pid, signal) }, 0);
}

/// The tether exited with `status`, said nothing, and left it in `--exit-dir`.
fn exited(test: &Test, status: i32) {
    exited_saying(test, status, "");
}

/// The same after the end of the caller's connection while the task ran, of
/// which the tether says one line.
fn exited_left(test: &Test, status: i32) {
    exited_saying(
        test,
        status,
        "sealab: the call ended; the task is stopped\n",
    );
}

fn exited_saying(test: &Test, status: i32, said: &str) {
    exited_saying_one_of(test, status, &[said]);
}

/// The same when the task may end before or after the caller leaves: the line
/// of the end of the call comes only in the second case.
fn exited_with_or_without_the_line(test: &Test, status: i32) {
    exited_saying_one_of(
        test,
        status,
        &["", "sealab: the call ended; the task is stopped\n"],
    );
}

fn exited_saying_one_of(test: &Test, status: i32, said: &[&str]) {
    let end = ended(test);
    assert_eq!(end.code(), Some(status), "{end}: {}", test.text("journal"));
    let journal = test.text("journal");
    assert!(
        said.contains(&journal.as_str()),
        "the journal says {journal:?}"
    );
    let files: Vec<_> = fs::read_dir(test.path("exits"))
        .unwrap()
        .map(|entry| entry.unwrap().file_name())
        .collect();
    assert_eq!(files, [ID]);
    assert_eq!(test.text(&format!("exits/{ID}")), status.to_string());
}

/// The tether killed itself, said why in one line, and left no status.
fn killed(test: &Test, why: &str) {
    let end = ended(test);
    assert_eq!(end.signal(), Some(libc::SIGKILL), "{end}");
    let text = test.text("journal");
    let own: Vec<&str> = text
        .lines()
        .filter(|line| line.starts_with("sealab: "))
        .collect();
    assert_eq!(own.len(), 1, "{text}");
    assert!(own[0].contains(why), "{text}");
    assert!(!test.path(&format!("exits/{ID}")).exists());
}

/// The start failed with `why`, in the sync pipe and in one line of the tether's
/// standard error, and the tether exits 1.
fn failed_start(test: &Test, seat: &Seat, why: &str) {
    assert_eq!(seat.first.code(), Some(0));
    let message = seat.refused(test);
    assert!(message.contains(why), "{message}");
    assert_eq!(ended(test).code(), Some(1), "{}", test.text("journal"));
    let own = test.own();
    assert_eq!(own.len(), 1, "{}", test.text("journal"));
    // The words of the runtime are in the message alone.
    assert!(message.starts_with(&own[0]["sealab: ".len()..]), "{own:?}");
    assert!(!test.text("stderr").contains("sealab: "));
    assert!(!test.path(&format!("exits/{ID}")).exists());
}

#[test]
fn the_start_leaves_a_tether_with_a_session_of_its_own_and_gives_podman_the_task() {
    let test = Test::new("start");
    test.task(GO);
    let seat = test.start();
    assert_eq!(seat.first.code(), Some(0), "{}", test.text("journal"));
    let task = seat.started(&test);
    let pid = tether(&test);
    assert_ne!(pid as u32, seat.first_pid);
    // SAFETY: the call takes integers alone.
    assert_eq!(unsafe { libc::getsid(pid) }, pid);
    let status = fs::read_to_string(format!("/proc/{task}/status")).unwrap();
    assert!(status.contains(&format!("\nPPid:\t{pid}\n")), "{status}");
    File::create(test.path("go")).unwrap();
    exited(&test, 0);
}

#[test]
fn every_byte_of_both_streams_is_in_its_file_and_the_status_passes() {
    let test = Test::new("every");
    let mut input = [bytes(300_000, 1), bytes(200_000, 2)];
    for (input, name) in input.iter_mut().zip(["out", "err"]) {
        input.extend(b"\nno newline");
        fs::write(test.path(name), input).unwrap();
    }
    test.task("cat out; cat err >&2; exit 3");
    test.start().started(&test);
    exited(&test, 3);
    assert!(test.read("stdout") == input[0], "standard output differs");
    assert!(test.read("stderr") == input[1], "standard error differs");
}

/// The task has ended while the runtime still runs, and its status is there for
/// the tether all the same.
#[test]
fn a_task_that_ends_before_its_runtime_keeps_its_status() {
    let test = Test::new("at-once");
    test.task("exit 3");
    // Until the task's process is a zombie, or is gone.
    let after = "while s=$(cat /proc/$(cat \"$pidfile\")/stat 2>/dev/null) \
        && case $s in *') Z '*) false ;; esac; do sleep 0.01; done";
    fs::write(test.path("after"), after).unwrap();
    test.start().started(&test);
    exited(&test, 3);
}

/// The line of the runtime, from a monitor's line with long names, the form
/// `--name=VALUE` and options that the tether does not use. A value that looks
/// like an option is a value.
#[test]
fn the_runtime_gets_its_line_and_the_other_options_are_passed_over() {
    let test = Test::new("line");
    test.task("true");
    let path = |name: &str| test.path(name).to_str().unwrap().to_string();
    let line: Vec<String> = [
        "--api-version",
        "1",
        &format!("--cid={ID}"),
        "-s",
        "--syslog",
        "--full-attach",
        "--not-in-the-list",
        "--runtime",
        RUNTIME,
        "--runtime-arg",
        "--root",
        "--runtime-arg=/r=1",
        &format!("--bundle={}", path("bundle")),
        "--container-pidfile",
        &path("task.pid"),
        &format!("--exit-dir={}", path("exits")),
        "-P",
        &path("seat.pid"),
        "--exit-command",
        "/bin/false",
        "--exit-command-arg",
        "-r",
        "--exit-command-arg",
        "--exec-process-spec",
        "--runtime-opt",
        "--no-new-keyring",
        "-n",
        "name",
        "--log-level=error",
        "-l",
        "passthrough:",
    ]
    .map(String::from)
    .to_vec();
    seat(test.command(&line)).started(&test);
    let expected = format!(
        "--systemd-cgroup\n--root\n/r=1\ncreate\n--bundle\n{}\n--pid-file\n{}\n{ID}\n",
        path("bundle"),
        path("task.pid"),
    );
    assert_eq!(test.text("argv"), expected);
    exited(&test, 0);
}

#[test]
fn the_task_has_the_standard_input_of_the_tether() {
    let test = Test::new("stdin");
    fs::write(test.path("input"), "given\n").unwrap();
    test.task("read line; echo \"got $line\"");
    let mut command = test.command(&test.line());
    command.stdin(File::open(test.path("input")).unwrap());
    seat(command).started(&test);
    exited(&test, 0);
    assert_eq!(test.text("stdout"), "got given\n");
}

/// Counts each SIGTERM, ends after `go` appears, and exits 9.
fn stopped() -> String {
    format!("n=0; trap 'n=$((n+1)); echo term' TERM; echo up; {GO}; echo got $n; exit 9")
}

#[test]
fn a_stop_during_the_start_reaches_the_task_after_it() {
    let test = Test::new("early");
    test.task(GO);
    fs::write(
        test.path("before"),
        ": > started; until [ -e return ]; do sleep 0.01; done",
    )
    .unwrap();
    let seat = test.start();
    until(|| test.path("started").exists(), || "no runtime".into());
    signal(tether(&test), libc::SIGTERM);
    File::create(test.path("return")).unwrap();
    seat.message(&test);
    // The task has no handler, so SIGTERM ends it.
    exited(&test, 128 + libc::SIGTERM);
}

#[cfg(debug_assertions)]
#[test]
fn a_stop_before_ready_reaches_the_task_after_the_start() {
    let test = Test::new("unready-stop");
    test.task(GO);
    let script = ": > started; until [ -e return ] || [ ! -e task ]; do sleep 0.01; done; \
                  echo ready; exec sleep 30";
    let seat = seat(test.network(script));
    until(|| test.path("started").exists(), || "no `up`".into());
    signal(tether(&test), libc::SIGTERM);
    File::create(test.path("return")).unwrap();
    seat.message(&test);
    exited(&test, 128 + libc::SIGTERM);
}

#[test]
fn a_runtime_that_fails_is_a_failed_start_with_its_line_in_the_log() {
    let test = Test::new("fails");
    test.task("true");
    fs::write(test.path("before"), "echo 'no such thing' >&2; exit 1").unwrap();
    let seat = test.start();
    failed_start(
        &test,
        &seat,
        "the runtime failed: exit status: 1: no such thing",
    );
    assert!(test.text("stderr").starts_with("no such thing\n"));
}

#[test]
fn the_message_of_a_failed_runtime_holds_the_end_of_its_words_up_to_a_bound() {
    let test = Test::new("words");
    test.task("true");
    fs::write(
        test.path("before"),
        "echo first >&2; printf '%05000d\\n' 0 >&2; echo last >&2; exit 1",
    )
    .unwrap();
    let seat = test.start();
    let message = seat.refused(&test);
    assert!(message.ends_with("0\nlast"), "{message}");
    assert!(!message.contains("first"), "{message}");
    assert!(message.len() < 4200, "{}", message.len());
    assert_eq!(ended(&test).code(), Some(1), "{}", test.text("journal"));
}

/// The tether does not wait for the end of this `up`, which outlives the stop.
/// The runtime says nothing, so the message holds no word of `up`.
#[cfg(debug_assertions)]
#[test]
fn a_failed_start_stops_the_network() {
    let test = Test::new("refused-up");
    test.task("true");
    fs::write(test.path("before"), "exit 1").unwrap();
    let script = "trap ': > stopped' TERM; echo earlier >&2; echo ready; \
                  while [ -e task ]; do sleep 0.01; done";
    let seat = seat(test.network(script));
    failed_start(&test, &seat, "the runtime failed: exit status: 1");
    assert_eq!(
        test.text("journal"),
        "earlier\nsealab: the runtime failed: exit status: 1\n"
    );
    until(|| test.path("stopped").exists(), || "`up` runs on".into());
}

#[test]
fn a_pidfile_that_cannot_be_written_fails_the_start_and_runs_no_runtime() {
    let test = Test::new("pidfile");
    test.task("true");
    let mut line = test.line();
    *line.last_mut().unwrap() = "/no/such/seat.pid".to_string();
    let seat = seat(test.command(&line));
    let message = seat.refused(&test);
    assert!(
        message.starts_with("cannot write the pidfile /no/such/seat.pid: "),
        "{message}"
    );
    // The sync pipe ends with the tether, whose pid no file holds.
    assert_eq!(
        seat.sync.recv_timeout(WAIT),
        Err(mpsc::RecvTimeoutError::Disconnected)
    );
    assert!(!test.path("argv").exists(), "the runtime ran");
}

#[test]
fn a_start_that_lacks_a_variable_or_a_file_runs_no_runtime() {
    for (name, variable, why) in [
        (
            "stdout",
            "SEALAB_TETHER_STDOUT",
            "SEALAB_TETHER_STDOUT is not set",
        ),
        (
            "keep",
            "SEALAB_TETHER_STDOUT_KEEP",
            "SEALAB_TETHER_STDOUT_KEEP is not set",
        ),
    ] {
        let test = Test::new(&format!("lacks-{name}"));
        test.task("true");
        let mut command = test.command(&test.line());
        command.env_remove(variable);
        let seat = seat(command);
        failed_start(&test, &seat, why);
        assert!(!test.path("argv").exists(), "the runtime ran");
    }
    let cases: [(&str, &str, &str, &str); 3] = [
        (
            "bytes",
            "SEALAB_TETHER_STDOUT_KEEP",
            "4095",
            "takes a whole number of bytes",
        ),
        (
            "absent",
            "SEALAB_TETHER_STDOUT",
            "/no/such",
            "cannot open /no/such",
        ),
        // One variable of the network with no other.
        (
            "some",
            "SEALAB_TETHER_ALLOW",
            "",
            "SEALAB_TETHER_AT is not set",
        ),
    ];
    for (name, variable, value, why) in cases {
        let test = Test::new(&format!("lacks-{name}"));
        test.task("true");
        let mut command = test.command(&test.line());
        command.env(variable, value);
        let seat = seat(command);
        failed_start(&test, &seat, why);
        assert!(!test.path("argv").exists(), "the runtime ran");
    }
}

#[test]
fn a_line_that_it_does_not_take_is_status_2_and_nothing_starts() {
    let test = Test::new("usage");
    test.task("true");
    let good = test.line();
    let changed = |at: usize, to: &str| {
        let mut line = good.clone();
        line[at] = to.to_string();
        line
    };
    let with = |more: &[&str]| {
        let mut line = good.clone();
        line.extend(more.iter().map(|word| word.to_string()));
        line
    };
    for (line, why) in [
        (changed(1, "2"), "--api-version 1, not \"2\""),
        (with(&["--exec-process-spec", "p"]), "podman exec"),
        (with(&["--exec-process-spec=p"]), "podman exec"),
        (with(&["--exit-dir"]), "takes a value"),
        (good[..14].to_vec(), "--conmon-pidfile"),
    ] {
        let seat = seat(test.command(&line));
        assert_eq!(seat.first.code(), Some(2), "{line:?}");
        let text = test.text("journal");
        assert_eq!(text.lines().count(), 1, "{line:?}: {text}");
        assert!(text.starts_with("sealab: "), "{line:?}: {text}");
        assert!(text.contains(why), "{line:?}: {text}");
        assert!(seat.sync.recv_timeout(WAIT).is_err());
        assert!(!test.path("seat.pid").exists());
        assert!(!test.path("argv").exists());
    }
}

/// It is believed that podman asks its monitor for its version before it takes
/// it, and reads the first line alone. `sealab host install` asks for the lines
/// of the caller and of the handed caller, which no `conmon` prints.
#[test]
fn it_says_a_version_of_the_monitor() {
    let out = Command::new(env!("CARGO_BIN_EXE_sealab-tether"))
        .arg("--version")
        .output()
        .unwrap();
    assert_eq!(out.status.code(), Some(0), "{out:?}");
    assert_eq!(
        out.stdout,
        b"conmon version 2.1.13\ncaller: SEALAB_TETHER_CALLER\nhanded: SEALAB_TETHER_LINKER\n"
    );
}

/// Holds the pipe `fd` of the task open, from outside the task.
fn hold(task: i32, fd: i32) -> File {
    OpenOptions::new()
        .write(true)
        .open(format!("/proc/{task}/fd/{fd}"))
        .unwrap()
}

#[test]
fn a_pipe_that_does_not_end_ends_the_tether_after_2_seconds() {
    let test = Test::new("held");
    test.task(&format!("echo kept; {GO}"));
    let task = test.start().started(&test);
    test.holds("stdout", b"kept\n");
    let held = hold(task, 1);
    let start = Instant::now();
    File::create(test.path("go")).unwrap();
    killed(&test, "a pipe did not end within 2 seconds");
    let took = start.elapsed();
    drop(held);
    assert!(took >= Duration::from_secs(2), "{took:?}");
    assert!(took < Duration::from_secs(10), "{took:?}");
    assert_eq!(test.text("stdout"), "kept\n");
}

#[test]
fn the_tether_is_confined_after_the_start() {
    let test = Test::new("confined");
    test.task(&format!("{GO}; echo late"));
    test.start().started(&test);
    let pid = tether(&test).to_string();
    until(|| filters(&pid) > filters("self"), || "no filter".into());
    File::create(test.path("go")).unwrap();
    exited(&test, 0);
    assert_eq!(test.text("stdout"), "late\n");
}

#[cfg(debug_assertions)]
/// An `up` that says `ready`, and on SIGTERM says `stopped` and ends.
fn up() -> String {
    "printf '%s\\n' \"$@\" > up.argv; echo $$ > up.pid; \
     trap 'echo stopped; exit 0' TERM; echo '{\"ev\":\"a\"}'; sleep 0.2; : > readying; echo ready; \
     echo '{\"ev\":\"b\"}'; until [ -e up.go ] || [ ! -e task ]; do sleep 0.01; done"
        .to_string()
}

#[cfg(debug_assertions)]
#[test]
fn the_runtime_starts_after_ready_and_the_facts_go_to_their_file() {
    let test = Test::new("network");
    test.task(GO);
    fs::write(test.path("before"), "[ -e readying ] && : > after").unwrap();
    let seat = seat(test.network(&up()));
    seat.started(&test);
    assert!(test.path("after").exists(), "the runtime before `ready`");
    let expected = format!(
        "up\n--allow\nout tcp to host:80\n--facts\n/dev/stdout\n--at\n{}\n",
        test.path("ns").display()
    );
    assert_eq!(test.text("up.argv"), expected);
    test.holds("facts", b"{\"ev\":\"a\"}\nready\n{\"ev\":\"b\"}\n");
    File::create(test.path("go")).unwrap();
    // The task's end stops `up`, whose last words are in the facts.
    exited(&test, 0);
    test.holds("facts", b"{\"ev\":\"a\"}\nready\n{\"ev\":\"b\"}\nstopped\n");
}

/// `up` would say `READY=1` to the unit, which hears of the tether alone.
#[cfg(debug_assertions)]
#[test]
fn up_has_no_notify_socket() {
    let test = Test::new("notify");
    test.task("true");
    let script = "echo \"${NOTIFY_SOCKET-none}\" > socket; echo ready; exec sleep 30";
    let mut command = test.network(script);
    command.env("NOTIFY_SOCKET", test.path("notify"));
    seat(command).started(&test);
    exited(&test, 0);
    assert_eq!(test.text("socket"), "none\n");
}

/// The task waits for `written`, because its end stops the network, which may
/// not have written `more` yet.
#[cfg(debug_assertions)]
#[test]
fn the_facts_keep_their_end() {
    let test = Test::new("facts-end");
    let input = bytes(10 * KEEP + 123, 6);
    fs::write(test.path("more"), &input).unwrap();
    test.task("while [ ! -e written ]; do sleep 0.01; done");
    let script = "echo ready; cat more; : > written; exec sleep 30";
    let seat = seat(test.network(script));
    seat.started(&test);
    exited(&test, 0);
    let all = [b"ready\n".as_slice(), &input].concat();
    holds_the_end(&test.path("facts"), &all);
}

/// With no seam, the tether starts itself as `up`, whose words are on the
/// tether's standard error.
#[test]
fn the_network_is_the_tether_itself_as_up() {
    let test = Test::new("itself");
    test.task("true");
    let mut command = test.network("");
    command
        .env_remove("SEALAB_TETHER_TEST_UP")
        .env("SEALAB_TETHER_ALLOW", "nonsense");
    let seat = seat(command);
    failed_start(&test, &seat, "the network ended before it was ready");
    let log = test.text("journal");
    assert!(log.starts_with("sealab-tether: "), "{log}");
    assert!(log.contains("nonsense"), "{log}");
}

#[cfg(debug_assertions)]
#[test]
fn an_up_that_ignores_the_stop_ends_the_tether_after_5_seconds() {
    let test = Test::new("stubborn");
    test.task(GO);
    let script = "echo $$ > up.pid; trap '' TERM; echo ready; exec sleep 30";
    let seat = seat(test.network(script));
    seat.started(&test);
    let start = Instant::now();
    File::create(test.path("go")).unwrap();
    killed(
        &test,
        "the facts of the network did not end within 5 seconds",
    );
    let took = start.elapsed();
    signal(test.text("up.pid").trim().parse().unwrap(), libc::SIGKILL);
    assert!(took >= Duration::from_secs(5), "{took:?}");
    assert!(took < Duration::from_secs(15), "{took:?}");
}

/// The command of a task whose systemd is the test itself, at `socket`.
fn watched_by(test: &Test, socket: &UnixDatagram, name: impl AsRef<std::ffi::OsStr>) -> Command {
    socket.set_read_timeout(Some(WAIT)).unwrap();
    let mut command = test.command(&test.line());
    command.env("SEALAB_TETHER_NOTIFY", name);
    command
}

/// The barrier of `sd_notify_barrier`: podman hears of the task only when
/// systemd has closed the descriptor, so systemd knows the main process before a
/// task that ends at once can end it.
#[test]
fn systemd_has_the_main_process_before_podman_has_the_task() {
    let test = Test::new("barrier");
    test.task(GO);
    let socket = UnixDatagram::bind(test.path("held")).unwrap();
    let seat = seat(watched_by(&test, &socket, test.path("held")));
    let (first, passed) = datagram(&socket);
    let pid = tether(&test);
    assert_eq!(first, format!("MAINPID={pid}\nREADY=1"));
    assert!(passed.is_empty());
    assert!(test.path("task.pid").exists(), "before the runtime");
    let (second, passed) = datagram(&socket);
    assert_eq!(second, "BARRIER=1");
    assert_eq!(passed.len(), 1);
    assert_eq!(
        seat.sync.recv_timeout(Duration::from_millis(300)),
        Err(mpsc::RecvTimeoutError::Timeout)
    );
    drop(passed);
    seat.started(&test);
    File::create(test.path("go")).unwrap();
    exited(&test, 0);
}

/// The tether's standard error is the file of the task's standard error, as the
/// unit has it.
#[cfg(debug_assertions)]
fn appending(test: &Test, command: &mut Command) {
    let file = OpenOptions::new().append(true).open(test.path("stderr"));
    command.stderr(file.unwrap());
}

#[cfg(debug_assertions)]
#[test]
fn the_file_of_standard_error_holds_each_writer_and_counts_each_byte() {
    let test = Test::new("writers");
    fs::write(test.path("stderr"), "before\n").unwrap();
    test.task(&format!("echo task >&2; {GO}"));
    let mut command = test.network(&up());
    appending(&test, &mut command);
    let seat = seat(command);
    seat.started(&test);
    test.holds("stderr", b"before\ntask\n");
    File::create(test.path("up.go")).unwrap();
    assert_eq!(ended(&test).signal(), Some(libc::SIGKILL));
    let all = "before\ntask\nsealab: the network of this task ended, so the task ends\n";
    assert_eq!(test.text("stderr"), all);
    assert_eq!(
        fs::metadata(test.path("stderr")).unwrap().len(),
        all.len() as u64
    );
}

#[test]
fn the_message_of_a_failed_runtime_holds_the_words_of_no_other_writer() {
    let test = Test::new("other-words");
    test.task("true");
    fs::write(
        test.path("before"),
        "echo other >> stderr; echo mine >&2; exit 1",
    )
    .unwrap();
    let message = test.start().refused(&test);
    assert_eq!(message, "the runtime failed: exit status: 1: mine");
    assert_eq!(ended(&test).code(), Some(1), "{}", test.text("journal"));
}

/// The tether's line begins with `sealab: ` for a write that fails too.
#[test]
fn a_write_that_fails_is_a_line_of_the_tether() {
    let test = Test::new("full");
    test.task("echo lost");
    let mut command = test.command(&test.line());
    command.env("SEALAB_TETHER_STDOUT", "/dev/full");
    seat(command).started(&test);
    assert_eq!(ended(&test).code(), Some(0), "{}", test.text("journal"));
    let journal = test.text("journal");
    assert!(
        journal.starts_with("sealab: cannot write /dev/full"),
        "{journal}"
    );
}

/// `up` holds no pipe of the task: its words go to the tether's standard error,
/// and it gets its SIGTERM when both pipes have ended.
#[cfg(debug_assertions)]
#[test]
fn the_network_is_stopped_after_both_pipes_and_holds_neither() {
    let test = Test::new("order");
    test.task(GO);
    let script = "trap ': > stopped; exit 0' TERM; echo from-up >&2; echo ready; \
                  while [ -e task ]; do sleep 0.01; done";
    let mut command = test.network(script);
    appending(&test, &mut command);
    let task = seat(command).started(&test);
    test.holds("stderr", b"from-up\n");
    let held = hold(task, 2);
    let pid = tether(&test);
    File::create(test.path("go")).unwrap();
    until(
        || !PathBuf::from(format!("/proc/{task}")).join("fd/0").exists(),
        || "the task runs on".into(),
    );
    std::thread::sleep(Duration::from_millis(500));
    assert!(
        !test.path("stopped").exists(),
        "a stop before the pipes ended"
    );
    // SAFETY: the call takes integers alone.
    assert_eq!(unsafe { libc::kill(pid, 0) }, 0, "the tether has ended");
    drop(held);
    until(|| test.path("stopped").exists(), || "no SIGTERM".into());
    let start = Instant::now();
    assert_eq!(ended(&test).code(), Some(0), "{}", test.text("stderr"));
    assert!(
        start.elapsed() < Duration::from_secs(2),
        "{:?}",
        start.elapsed()
    );
    assert_eq!(test.text("stderr"), "from-up\n");
}

/// The test in the place of the Linker: the socket of an attached task.
struct Linker(UnixStream);

/// Starts an attached task, and takes the tether's connection.
fn attached(test: &Test) -> (Seat, Linker) {
    attached_by(test, test.command(&test.line()))
}

fn attached_by(test: &Test, mut command: Command) -> (Seat, Linker) {
    let listener = UnixListener::bind(test.path("caller")).unwrap();
    command.env("SEALAB_TETHER_CALLER", test.path("caller"));
    let seat = seat(command);
    listener.set_nonblocking(true).unwrap();
    let mut taken = None;
    until(
        || {
            taken = listener.accept().ok();
            taken.is_some()
        },
        || format!("no connection: {}", test.text("journal")),
    );
    let stream = taken.unwrap().0;
    stream.set_nonblocking(false).unwrap();
    stream.set_read_timeout(Some(WAIT)).unwrap();
    stream.set_write_timeout(Some(WAIT)).unwrap();
    (seat, Linker(stream))
}

/// The header of a frame.
fn header(kind: u8, length: u32) -> [u8; 5] {
    let [a, b, c, d] = length.to_be_bytes();
    [kind, a, b, c, d]
}

/// What the tether sent until the end of the connection.
#[derive(Default)]
struct Sent {
    /// The bytes of kinds 1 and 2.
    streams: [Vec<u8>; 2],
    /// The empty frame of each kind came.
    ended: [bool; 2],
}

impl Linker {
    fn send(&mut self, kind: u8, bytes: &[u8]) {
        self.0.write_all(&header(kind, bytes.len() as u32)).unwrap();
        self.0.write_all(bytes).unwrap();
    }

    /// The next frame, and `None` at the end of the connection.
    fn frame(&mut self) -> Option<(u8, Vec<u8>)> {
        let mut head = [0; 5];
        match self.0.read_exact(&mut head) {
            Ok(()) => {}
            Err(error) if error.kind() == io::ErrorKind::UnexpectedEof => return None,
            // A close with bytes of the test that the tether has not read.
            Err(error) if error.kind() == io::ErrorKind::ConnectionReset => return None,
            Err(error) => panic!("no frame: {error}"),
        }
        let length = u32::from_be_bytes([head[1], head[2], head[3], head[4]]);
        assert!(length <= 64 * 1024, "a frame of {length} bytes");
        let mut bytes = vec![0; length as usize];
        // The tether can drop the connection within a frame.
        self.0.read_exact(&mut bytes).ok()?;
        Some((head[0], bytes))
    }

    /// Reads to the end of the connection.
    fn all(&mut self) -> Sent {
        let mut sent = Sent::default();
        while let Some((kind, bytes)) = self.frame() {
            assert!(kind == 1 || kind == 2, "a frame of kind {kind}");
            let at = usize::from(kind - 1);
            assert!(!sent.ended[at], "a frame after the empty frame");
            sent.ended[at] = bytes.is_empty();
            sent.streams[at].extend(bytes);
        }
        sent
    }
}

/// The task's first process is gone: the tether has reaped it.
fn gone(task: i32) {
    until(
        || !PathBuf::from(format!("/proc/{task}")).exists(),
        || "the task runs on".into(),
    );
}

/// Gives the task's standard output a pipe of 1 MiB, which holds what the
/// connection does not take. The task writes into it with `dd`, not `cat`: the
/// `cat` of GNU coreutils 9.12 sets its output pipe to 512 KiB, which is too
/// small for the bytes.
fn widen(task: i32, fd: i32) {
    let pipe = hold(task, fd);
    // SAFETY: the call takes integers alone.
    let size = unsafe { libc::fcntl(pipe.as_raw_fd(), libc::F_SETPIPE_SZ, 1 << 20) };
    assert_eq!(size, 1 << 20, "{}", io::Error::last_os_error());
}

#[test]
fn an_attached_task_sends_each_byte_of_both_streams_and_then_the_ends() {
    let test = Test::new("attached");
    let input = [bytes(300_000, 11), bytes(200_000, 12)];
    fs::write(test.path("out"), &input[0]).unwrap();
    fs::write(test.path("err"), &input[1]).unwrap();
    test.task("cat out; cat err >&2; exit 3");
    let (seat, mut linker) = attached(&test);
    seat.started(&test);
    let sent = linker.all();
    assert_eq!(sent.ended, [true, true]);
    assert!(sent.streams[0] == input[0], "standard output differs");
    assert!(sent.streams[1] == input[1], "standard error differs");
    exited(&test, 3);
    assert!(test.read("stdout") == input[0], "the file differs");
    assert!(test.read("stderr") == input[1], "the file differs");
}

#[test]
fn the_frames_of_input_are_the_standard_input_of_an_attached_task() {
    let test = Test::new("input");
    test.task("cat; echo end");
    let (seat, mut linker) = attached(&test);
    seat.started(&test);
    linker.send(5, b"one\n");
    linker.send(5, b"two\n");
    linker.send(5, b"");
    let sent = linker.all();
    assert_eq!(sent.streams[0], b"one\ntwo\nend\n");
    exited(&test, 0);
}

/// Input past what the pipe and the connection hold comes whole.
#[test]
fn a_long_input_reaches_the_task_whole() {
    let test = Test::new("long-input");
    test.task("until [ -e go ]; do sleep 0.01; done; cat > got");
    let (seat, mut linker) = attached(&test);
    seat.started(&test);
    let input = bytes(3 << 20, 13);
    let all = input.clone();
    let writer = std::thread::spawn(move || {
        // Frames whose ends fall within the reads of the tether.
        for part in all.chunks(100_003) {
            linker.send(5, part);
        }
        linker.send(5, b"");
        linker
    });
    std::thread::sleep(Duration::from_millis(100));
    File::create(test.path("go")).unwrap();
    let mut linker = writer.join().unwrap();
    linker.all();
    exited(&test, 0);
    assert!(test.read("got") == input, "the input differs");
}

#[test]
fn a_full_receiver_makes_the_task_wait_in_its_write() {
    let test = Test::new("full-receiver");
    let input = bytes(4 << 20, 14);
    fs::write(test.path("out"), &input).unwrap();
    test.task("cat out; : > done");
    let (seat, mut linker) = attached(&test);
    seat.started(&test);
    std::thread::sleep(Duration::from_secs(1));
    assert!(!test.path("done").exists(), "the task did not wait");
    assert!(test.read("stdout").len() < input.len() / 2);
    let sent = linker.all();
    assert!(sent.streams[0] == input, "standard output differs");
    assert_eq!(sent.ended, [true, true]);
    exited(&test, 0);
}

/// The 2 seconds that the pipes have after the task do not count while the
/// receiver is full.
#[test]
fn a_receiver_that_reads_late_gets_each_byte_after_the_tasks_end() {
    let test = Test::new("late");
    let input = bytes(800_000, 15);
    fs::write(test.path("out"), &input).unwrap();
    test.task(&format!("{GO}; dd if=out bs=64k status=none; exit 6"));
    let (seat, mut linker) = attached(&test);
    let task = seat.started(&test);
    widen(task, 1);
    File::create(test.path("go")).unwrap();
    gone(task);
    std::thread::sleep(Duration::from_millis(2500));
    assert!(test.read("stdout").len() < input.len(), "not full");
    let sent = linker.all();
    assert!(sent.streams[0] == input, "standard output differs");
    assert_eq!(sent.ended, [true, true]);
    exited(&test, 6);
}

#[test]
fn the_end_of_the_connection_stops_the_task_and_is_no_fault() {
    let test = Test::new("hangup");
    test.task(&stopped());
    let (seat, mut linker) = attached(&test);
    seat.started(&test);
    assert_eq!(linker.frame(), Some((1, b"up\n".to_vec())));
    drop(linker);
    test.holds("stdout", b"up\nterm\n");
    std::thread::sleep(Duration::from_millis(100));
    File::create(test.path("go")).unwrap();
    exited_left(&test, 9);
    // One SIGTERM, and the bytes after it.
    assert_eq!(test.text("stdout"), "up\nterm\ngot 1\n");
}

/// The frames that were not sent are dropped, and the files take each byte.
#[test]
fn a_full_receiver_that_leaves_holds_back_no_byte_of_the_files() {
    let test = Test::new("full-leaves");
    let input = bytes(900_000, 16);
    fs::write(test.path("out"), &input).unwrap();
    test.task("trap '' TERM; cat out; exit 5");
    let (seat, linker) = attached(&test);
    seat.started(&test);
    std::thread::sleep(Duration::from_millis(200));
    drop(linker);
    // Whether `cat` has ended when the caller leaves depends on the size of
    // its pipe, which differs between builds of coreutils.
    exited_with_or_without_the_line(&test, 5);
    assert!(test.read("stdout") == input, "the file differs");
}

/// Process 1 of a task ignores SIGTERM when it has no handler. The task reads on:
/// the end of the connection is no end of its caller's input, on which `cat`
/// ends with status 0.
#[test]
fn a_task_that_ignores_the_stop_is_killed_10_seconds_after_the_connection() {
    let test = Test::new("ignores");
    test.task("trap '' TERM; echo up; exec cat");
    let (seat, mut linker) = attached(&test);
    seat.started(&test);
    assert_eq!(linker.frame(), Some((1, b"up\n".to_vec())));
    let start = Instant::now();
    drop(linker);
    exited_left(&test, 128 + libc::SIGKILL);
    let took = start.elapsed();
    assert!(took >= Duration::from_secs(10), "{took:?}");
    assert!(took < Duration::from_secs(15), "{took:?}");
    assert_eq!(test.text("stdout"), "up\n");
}

#[test]
fn a_stop_does_not_wait_for_a_receiver_that_does_not_read() {
    let test = Test::new("stop-full");
    fs::write(test.path("out"), bytes(4 << 20, 17)).unwrap();
    test.task("exec cat out");
    let (seat, mut linker) = attached(&test);
    let task = seat.started(&test);
    std::thread::sleep(Duration::from_millis(200));
    signal(tether(&test), libc::SIGTERM);
    gone(task);
    let start = Instant::now();
    exited(&test, 128 + libc::SIGTERM);
    let took = start.elapsed();
    assert!(took >= Duration::from_millis(1500), "{took:?}");
    assert!(took < Duration::from_secs(3), "{took:?}");
    assert_eq!(linker.all().ended, [false, false]);
}

#[test]
fn a_stop_goes_on_sending_to_a_receiver_that_reads() {
    let test = Test::new("stop-reads");
    test.task("trap 'echo bye; exit 8' TERM; echo up; while :; do sleep 0.01; done");
    let (seat, mut linker) = attached(&test);
    seat.started(&test);
    assert_eq!(linker.frame(), Some((1, b"up\n".to_vec())));
    signal(tether(&test), libc::SIGTERM);
    let sent = linker.all();
    assert_eq!(sent.streams[0], b"bye\n");
    assert_eq!(sent.ended, [true, true]);
    exited(&test, 8);
}

#[test]
fn a_task_that_closes_both_streams_keeps_the_connection() {
    let test = Test::new("closed");
    test.task(&format!("exec >&- 2>&-; {GO}"));
    let (seat, mut linker) = attached(&test);
    seat.started(&test);
    let mut ends = [linker.frame().unwrap(), linker.frame().unwrap()];
    ends.sort();
    assert_eq!(ends, [(1, vec![]), (2, vec![])]);
    let wait = Some(Duration::from_millis(500));
    linker.0.set_read_timeout(wait).unwrap();
    let none = uninterrupted(|| linker.0.read(&mut [0])).unwrap_err();
    assert_eq!(none.kind(), io::ErrorKind::WouldBlock);
    linker.0.set_read_timeout(Some(WAIT)).unwrap();
    File::create(test.path("go")).unwrap();
    assert_eq!(linker.frame(), None);
    exited(&test, 0);
}

#[test]
fn a_caller_with_no_listener_is_a_failed_start_that_runs_no_runtime() {
    let test = Test::new("no-listener");
    test.task("true");
    let mut command = test.command(&test.line());
    command.env("SEALAB_TETHER_CALLER", test.path("nobody"));
    let seat = seat(command);
    failed_start(&test, &seat, "cannot connect to the caller");
    assert!(!test.path("argv").exists(), "the runtime ran");
}

/// The empty frames can come before the end, or not, so the test asks for none.
#[test]
fn a_failed_start_ends_the_connection_of_an_attached_task() {
    let test = Test::new("attached-fails");
    test.task("true");
    fs::write(test.path("before"), "echo 'no such thing' >&2; exit 1").unwrap();
    let (seat, mut linker) = attached(&test);
    linker.all();
    failed_start(
        &test,
        &seat,
        "the runtime failed: exit status: 1: no such thing",
    );
}

#[test]
fn a_frame_that_the_tether_cannot_read_ends_the_connection() {
    for (name, head) in [("kind", header(9, 0)), ("length", header(5, (1 << 20) + 1))] {
        let test = Test::new(&format!("frame-{name}"));
        test.task(&stopped());
        let (seat, mut linker) = attached(&test);
        seat.started(&test);
        test.holds("stdout", b"up\n");
        linker.0.write_all(&head).unwrap();
        test.holds("stdout", b"up\nterm\n");
        assert_eq!(linker.all().ended, [false, false]);
        File::create(test.path("go")).unwrap();
        exited_left(&test, 9);
    }
}

/// Writes input until the tether takes no more.
fn fill(linker: &mut Linker) {
    linker.0.set_nonblocking(true).unwrap();
    let part = [header(5, 4096).as_slice(), &[b'x'; 4096]].concat();
    let mut since = Instant::now();
    while since.elapsed() < Duration::from_millis(300) {
        match linker.0.write(&part) {
            Ok(length) if length == part.len() => since = Instant::now(),
            // A part of a frame: the frame is never whole.
            Ok(_) => break,
            Err(error) if error.kind() == io::ErrorKind::WouldBlock => {
                std::thread::sleep(Duration::from_millis(5));
            }
            Err(error) => panic!("{error}"),
        }
    }
    linker.0.set_nonblocking(false).unwrap();
}

#[test]
fn input_that_the_task_does_not_read_holds_back_no_output_and_hides_no_hangup() {
    let test = Test::new("unread");
    let input = bytes(900_000, 18);
    fs::write(test.path("out"), &input).unwrap();
    test.task(&format!(
        "trap 'exit 7' TERM; {GO}; cat out; while :; do sleep 0.01; done"
    ));
    let (seat, mut linker) = attached(&test);
    seat.started(&test);
    fill(&mut linker);
    File::create(test.path("go")).unwrap();
    let mut got = Vec::new();
    while got.len() < input.len() {
        let (kind, bytes) = linker.frame().expect("the connection ended");
        assert_eq!(kind, 1);
        got.extend(bytes);
    }
    assert!(got == input, "standard output differs");
    drop(linker);
    exited_left(&test, 7);
}

/// A task that closes its standard input gets the rest of it dropped.
#[test]
fn input_of_a_task_that_closed_it_is_dropped() {
    let test = Test::new("closed-input");
    test.task(&format!("exec <&-; echo closed; {GO}"));
    let (seat, mut linker) = attached(&test);
    seat.started(&test);
    assert_eq!(linker.frame(), Some((1, b"closed\n".to_vec())));
    for _ in 0..64 {
        linker.send(5, &[0; 64 * 1024]);
    }
    File::create(test.path("go")).unwrap();
    assert_eq!(linker.all().ended, [true, true]);
    exited(&test, 0);
}

/// The fault reads the pipes whatever the receiver does, so the files have what
/// they held.
#[cfg(debug_assertions)]
#[test]
fn a_lost_network_under_a_full_receiver_leaves_the_bytes_in_the_files() {
    let test = Test::new("lost-full");
    let input = bytes(800_000, 19);
    fs::write(test.path("out"), &input).unwrap();
    test.task(&format!(
        "until [ -e wide ]; do sleep 0.01; done; dd if=out bs=64k status=none; : > printed; {GO}"
    ));
    let (seat, _linker) = attached_by(&test, test.network(&up()));
    widen(seat.started(&test), 1);
    File::create(test.path("wide")).unwrap();
    until(|| test.path("printed").exists(), || "not printed".into());
    assert!(test.read("stdout").len() < input.len(), "not full");
    File::create(test.path("up.go")).unwrap();
    killed(&test, "the network of this task ended");
    assert!(test.read("stdout") == input, "the file differs");
}

/// The row stands in all the room of the line, as two arguments where it has a
/// text, with zeros after it. The kernel's name of the tether is
/// `sealab-tether`, and `exe` is the binary. The runtime holds the start, so the tether is not yet
/// confined, and its `exe` can be read.
#[cfg(debug_assertions)]
#[test]
fn the_tether_shows_its_row_in_place_of_its_line() {
    let long = "x".repeat(200);
    let cases = [
        (Some("sealab/arb driver"), "sealab-tether sealab/arb driver"),
        (None, "sealab-tether"),
        (Some(long.as_str()), "sealab-tether"),
        (Some("a\nb"), "sealab-tether"),
    ];
    for (n, (text, row)) in cases.into_iter().enumerate() {
        for network in [false, true] {
            let mut test = Test::new(&format!("row-{n}-{network}"));
            // The Runner runs a file with the version in its name.
            test.program = test.path("sealab-tether-0.0.0");
            std::os::unix::fs::symlink(env!("CARGO_BIN_EXE_sealab-tether"), &test.program).unwrap();
            test.task("true");
            fs::write(test.path("before"), GO).unwrap();
            let mut command = match network {
                true => test.network(&up()),
                false => test.command(&test.line()),
            };
            match text {
                Some(text) => command.env("SEALAB_TETHER_FOR", text),
                None => command.env_remove("SEALAB_TETHER_FOR"),
            };
            let seat = seat(command);
            until(|| test.path("argv").exists(), || test.text("journal"));
            let proc = PathBuf::from(format!("/proc/{}", tether(&test)));
            let line = fs::read(proc.join("cmdline")).unwrap();
            let exe = fs::read_link(proc.join("exe")).unwrap();
            let comm = fs::read_to_string(proc.join("comm")).unwrap();
            File::create(test.path("go")).unwrap();
            seat.started(&test);
            exited(&test, 0);
            let mut shown = line.split(|byte| *byte == 0);
            let first = String::from_utf8_lossy(shown.next().unwrap());
            assert_eq!(first, "sealab-tether", "{text:?} {network}");
            let arguments: Vec<_> = shown
                .take_while(|argument| !argument.is_empty())
                .map(String::from_utf8_lossy)
                .collect();
            let joined = [vec![first], arguments].concat().join(" ");
            assert_eq!(joined, row, "{text:?} {network}");
            assert_eq!(comm, "sealab-tether\n", "{text:?} {network}");
            let rest = &line[row.len()..];
            assert!(rest.len() > 100 && rest.iter().all(|byte| *byte == 0));
            let binary = fs::canonicalize(env!("CARGO_BIN_EXE_sealab-tether")).unwrap();
            assert_eq!(exe, binary);
        }
    }
}

/// The records between the tether and the Linker that hands it the caller of an
/// attached task. The test stands for that Linker.
struct Records(socket2::Socket);

fn record_socket() -> socket2::Socket {
    use socket2::{Domain, Socket, Type};
    Socket::new(Domain::UNIX, Type::SEQPACKET, None).unwrap()
}

impl Records {
    /// Listens where the tether of a new task connects.
    fn listen(test: &Test) -> socket2::Socket {
        let socket = record_socket();
        let path = test.path("linker.sock");
        socket
            .bind(&socket2::SockAddr::unix(path).unwrap())
            .unwrap();
        socket.listen(1).unwrap();
        socket.set_read_timeout(Some(WAIT)).unwrap();
        socket
    }

    /// The connection of the tether to `listener`.
    fn accept(listener: &socket2::Socket) -> Records {
        let accepted = uninterrupted(|| listener.accept());
        Records::greet(accepted.expect("the tether did not connect").0)
    }

    fn greet(socket: socket2::Socket) -> Records {
        socket.set_read_timeout(Some(WAIT)).unwrap();
        let linker = Records(socket);
        linker.0.send(&[1, 0, 0, 0, 1]).unwrap();
        linker
    }

    /// The tether is at its start, and asks for the caller.
    fn asked(&self) {
        let (bytes, passed) = first_record(self.0.as_raw_fd());
        assert_eq!((bytes, passed.len()), (vec![3], 0));
    }

    /// Hands the tether one end of a new connection to a caller, with `early`
    /// as what the Linker has read from it. It gives the caller's end.
    fn hand(&self, early: &[u8]) -> Linker {
        let (given, caller) = UnixStream::pair().unwrap();
        let record = [&[6], early].concat();
        send_with(self.0.as_raw_fd(), &record, given.as_raw_fd());
        handed_end(caller)
    }

    /// Each descriptor of the start has been given.
    fn done(&self) {
        self.0.send(&[4]).unwrap();
    }
}

fn first_record(socket: i32) -> (Vec<u8>, Vec<OwnedFd>) {
    let mut bytes = [0u8; 256];
    let mut control = [0u64; 16];
    let mut iov = libc::iovec {
        iov_base: bytes.as_mut_ptr().cast(),
        iov_len: bytes.len(),
    };
    // SAFETY: `msghdr` is plain data, and all zero is a valid value of it.
    let mut message: libc::msghdr = unsafe { std::mem::zeroed() };
    message.msg_iov = &mut iov;
    message.msg_iovlen = 1;
    message.msg_control = control.as_mut_ptr().cast();
    message.msg_controllen = std::mem::size_of_val(&control) as _;
    let got = uninterrupted(|| {
        // SAFETY: `message` points at `iov` and `control`, which outlive the call.
        let length = unsafe { libc::recvmsg(socket, &mut message, libc::MSG_CMSG_CLOEXEC) };
        usize::try_from(length).map_err(|_| io::Error::last_os_error())
    });
    let length = got.expect("no record");
    assert!(length > 0, "no record: the end of the connection");
    let mut passed = Vec::new();
    // SAFETY: as in `datagram`.
    unsafe {
        let header = libc::CMSG_FIRSTHDR(&message);
        if !header.is_null() && (*header).cmsg_type == libc::SCM_RIGHTS {
            let data = libc::CMSG_DATA(header).cast::<libc::c_int>();
            passed.push(OwnedFd::from_raw_fd(data.read_unaligned()));
        }
    }
    (bytes[..length].to_vec(), passed)
}

fn send_with(socket: i32, bytes: &[u8], fd: i32) {
    send_passing(socket, bytes, &[fd]);
}

/// Sends one record with each descriptor of `fds`, of which there are two at
/// most.
fn send_passing(socket: i32, bytes: &[u8], fds: &[i32]) {
    let mut control = [0u64; 16];
    let mut iov = libc::iovec {
        iov_base: bytes.as_ptr() as *mut _,
        iov_len: bytes.len(),
    };
    // SAFETY: `msghdr` is plain data, and all zero is a valid value of it.
    let mut message: libc::msghdr = unsafe { std::mem::zeroed() };
    message.msg_iov = &mut iov;
    message.msg_iovlen = 1;
    message.msg_control = control.as_mut_ptr().cast();
    let size = 4 * fds.len() as u32;
    // SAFETY: `control` is larger than the space of two descriptors, so the
    // header and its data lie inside it.
    unsafe {
        message.msg_controllen = libc::CMSG_SPACE(size) as _;
        let header = libc::CMSG_FIRSTHDR(&message);
        (*header).cmsg_level = libc::SOL_SOCKET;
        (*header).cmsg_type = libc::SCM_RIGHTS;
        (*header).cmsg_len = libc::CMSG_LEN(size) as _;
        for (at, fd) in fds.iter().enumerate() {
            libc::CMSG_DATA(header)
                .cast::<libc::c_int>()
                .add(at)
                .write_unaligned(*fd);
        }
        if fds.is_empty() {
            message.msg_control = std::ptr::null_mut();
            message.msg_controllen = 0;
        }
        assert!(libc::sendmsg(socket, &message, 0) >= 0);
    }
}

impl Test {
    /// The command of the tether of an attached task whose Linker hands it the
    /// caller.
    fn command_of_handed(&self, task: &str) -> Command {
        self.task(task);
        let mut command = self.command(&self.line());
        command
            .env("SEALAB_TETHER_LINKER", self.path("linker.sock"))
            .env("SEALAB_TETHER_CALLER", self.path("linker.sock"));
        command
    }

    /// Starts that tether, with `early` as what the Linker has read from the
    /// caller. It gives the Linker and the caller's end.
    fn handed(&self, task: &str, early: &[u8]) -> (Seat, Records, Linker) {
        let listener = Records::listen(self);
        let seat = seat(self.command_of_handed(task));
        let linker = Records::accept(&listener);
        linker.asked();
        let caller = linker.hand(early);
        linker.done();
        (seat, linker, caller)
    }
}

/// Calls again while a signal interrupts. The kernel does not restart a socket
/// call that has a timeout, so a signal that arrives during one makes it fail
/// with `EINTR`. Under load the tests of the seat met that failure. Which signal
/// it was is not known; a `SIGCHLD` of a child that a test starts is likely.
fn uninterrupted<T>(mut call: impl FnMut() -> io::Result<T>) -> io::Result<T> {
    loop {
        match call() {
            Err(error) if error.kind() == io::ErrorKind::Interrupted => {}
            done => return done,
        }
    }
}

fn read_end(stream: &mut UnixStream) {
    let got = uninterrupted(|| stream.read(&mut [0; 1]));
    assert_eq!(got.unwrap(), 0, "no end of the stream");
}

/// Runs `wait` in a thread that a signal interrupts many times, and then does
/// `end`, which ends the wait.
fn interrupted<T: Send + 'static>(
    wait: impl FnOnce() -> T + Send + 'static,
    end: impl FnOnce(),
) -> T {
    extern "C" fn taken(_: libc::c_int) {}
    let handler = taken as extern "C" fn(libc::c_int) as libc::sighandler_t;
    // SAFETY: the handler does nothing.
    assert_ne!(
        unsafe { libc::signal(libc::SIGUSR1, handler) },
        libc::SIG_ERR
    );
    let waiter = std::thread::spawn(wait);
    for _ in 0..50 {
        std::thread::sleep(Duration::from_millis(2));
        // SAFETY: the thread is not joined, so its handle names it.
        unsafe { libc::pthread_kill(waiter.as_pthread_t(), libc::SIGUSR1) };
    }
    end();
    waiter.join().expect("the wait did not go on")
}

/// A signal that interrupts a socket call with a timeout makes the call fail.
#[test]
fn a_bounded_wait_on_a_socket_goes_on_after_a_signal() {
    let (mut stream, peer) = UnixStream::pair().unwrap();
    stream.set_read_timeout(Some(WAIT)).unwrap();
    interrupted(move || read_end(&mut stream), || drop(peer));

    let test = Test::new("signal");
    let listener = Records::listen(&test);
    let path = socket2::SockAddr::unix(test.path("linker.sock")).unwrap();
    let other = record_socket();
    let linker = interrupted(
        move || Records::accept(&listener),
        || other.connect(&path).unwrap(),
    );
    let record = interrupted(
        move || first_record(linker.0.as_raw_fd()).0,
        || {
            other.send(&[9]).unwrap();
        },
    );
    // The greeting of `accept` waits at `other`, and `linker` gets this.
    assert_eq!(record, [9]);
}

/// The end of a connection that the Linker hands, as the caller holds it.
fn handed_end(stream: UnixStream) -> Linker {
    stream.set_read_timeout(Some(WAIT)).unwrap();
    stream.set_write_timeout(Some(WAIT)).unwrap();
    Linker(stream)
}

/// The frames of standard input that hold `text`, and the empty one.
fn input_of(text: &[u8]) -> Vec<u8> {
    [&header(5, text.len() as u32)[..], text, &header(5, 0)[..]].concat()
}

/// The frames of the caller up to the status, which it returns after them.
fn to_status(caller: &mut Linker) -> (Sent, serde_json::Value) {
    let mut sent = Sent::default();
    loop {
        let (kind, bytes) = caller.frame().expect("a status");
        if kind == 3 {
            return (sent, serde_json::from_slice(&bytes).unwrap());
        }
        let at = usize::from(kind - 1);
        sent.ended[at] = bytes.is_empty();
        sent.streams[at].extend(bytes);
    }
}

#[test]
fn a_handed_caller_gets_both_streams_and_then_the_status() {
    let test = Test::new("handed");
    // The input came with the connection, and no byte of it follows.
    let (seat, _linker, mut caller) =
        test.handed("cat; echo note >&2; exit 3", &input_of(b"early\n"));
    seat.started(&test);
    let (sent, status) = to_status(&mut caller);
    assert_eq!(sent.ended, [true, true]);
    assert_eq!(sent.streams[0], b"early\n");
    assert_eq!(sent.streams[1], b"note\n");
    assert_eq!(
        status,
        serde_json::json!({"state": "failed", "exit_code": 3})
    );
    exited(&test, 3);
}

#[test]
fn a_stop_says_stopped_in_the_status_of_a_handed_caller() {
    let test = Test::new("handed-stop");
    // The script starts nothing in the background. A shell can lose a signal
    // that it sends to a new child, and that child then holds both pipes, so
    // the tether fails the run with no status.
    let task = format!("trap 'exit 0' TERM; echo up; {GO}");
    let (seat, _linker, mut caller) = test.handed(&task, &[]);
    seat.started(&test);
    assert_eq!(caller.frame(), Some((1, b"up\n".to_vec())));
    // SAFETY: the call takes integers alone.
    assert_eq!(unsafe { libc::kill(tether(&test), libc::SIGTERM) }, 0);
    let (_, status) = to_status(&mut caller);
    assert_eq!(
        status,
        serde_json::json!({"state": "stopped", "exit_code": 0})
    );
}

#[test]
fn a_handed_caller_of_a_failed_start_gets_the_words_and_the_linker_what_they_were() {
    let test = Test::new("handed-failed");
    fs::write(test.path("before"), "echo no such command >&2; exit 127\n").unwrap();
    let (seat, linker, mut caller) = test.handed("true", &[]);
    assert!(seat.refused(&test).contains("no such command"));
    let (bytes, passed) = first_record(linker.0.as_raw_fd());
    assert_eq!((bytes[0], passed.len()), (7, 0));
    let mut log = Vec::new();
    while let Some((kind, frame)) = caller.frame() {
        assert!(kind != 3, "a status of a task that did not run");
        if kind == 2 {
            log.extend(frame);
        }
    }
    // The bit of the log says that the caller has bytes of it.
    assert_eq!(bytes[1] & 1 == 1, !log.is_empty(), "{log:?}");
}

#[test]
fn a_start_with_no_handed_caller_is_refused() {
    let test = Test::new("handed-none");
    let listener = Records::listen(&test);
    let seat = seat(test.command_of_handed("true"));
    let linker = Records::accept(&listener);
    linker.asked();
    linker.done();
    let why = seat.refused(&test);
    assert!(why.contains("gave no connection to the caller"), "{why}");
}

#[test]
fn a_handed_caller_stays_when_the_linker_goes_after_the_start() {
    let test = Test::new("handed-alone");
    let (seat, linker, mut caller) = test.handed(&format!("cat; {GO}; echo late"), &[]);
    seat.started(&test);
    drop(linker);
    caller.0.write_all(&input_of(b"on\n")).unwrap();
    assert_eq!(caller.frame(), Some((1, b"on\n".to_vec())));
    File::create(test.path("go")).unwrap();
    let (sent, status) = to_status(&mut caller);
    assert_eq!(sent.streams[0], b"late\n");
    assert_eq!(
        status,
        serde_json::json!({"state": "exited", "exit_code": 0})
    );
    exited(&test, 0);
}

#[test]
fn a_handed_start_connects_again_to_a_linker_that_comes() {
    let test = Test::new("handed-late");
    let seat = seat(test.command_of_handed("true"));
    std::thread::sleep(Duration::from_millis(500));
    let listener = Records::listen(&test);
    let linker = Records::accept(&listener);
    linker.asked();
    let _caller = linker.hand(&[]);
    linker.done();
    seat.started(&test);
    exited(&test, 0);
}

#[test]
fn a_linker_that_goes_during_a_handed_start_leaves_the_tether_for_the_next() {
    let test = Test::new("handed-gone");
    let listener = Records::listen(&test);
    let seat = seat(test.command_of_handed("true"));
    let first = Records::accept(&listener);
    first.asked();
    drop(first);
    let next = Records::accept(&listener);
    next.asked();
    let _caller = next.hand(&[]);
    next.done();
    seat.started(&test);
    exited(&test, 0);
}

#[test]
fn a_tether_says_its_version_to_a_linker_of_another_and_tries_the_next() {
    let test = Test::new("handed-version");
    let listener = Records::listen(&test);
    let seat = seat(test.command_of_handed("true"));
    let accepted = uninterrupted(|| listener.accept());
    let (other, _) = accepted.expect("the tether did not connect");
    other.set_read_timeout(Some(WAIT)).unwrap();
    other.send(&[1, 0, 0, 0, 2]).unwrap();
    // It says its own version, asks for nothing, and ends the connection.
    let mut buf = [0u8; 8];
    let said = uninterrupted(|| (&other).read(&mut buf)).unwrap();
    assert_eq!(buf[..said], [6, 0, 0, 0, 1]);
    let ended = uninterrupted(|| (&other).read(&mut buf)).unwrap();
    assert_eq!(ended, 0, "the tether said {:?}", &buf[..ended]);
    let next = Records::accept(&listener);
    next.asked();
    let _caller = next.hand(&[]);
    next.done();
    seat.started(&test);
    exited_saying(&test, 0, "sealab: the Linker speaks another version\n");
}

#[test]
fn a_handed_start_that_no_linker_serves_fails_after_its_bound() {
    let test = Test::new("handed-bound");
    let began = Instant::now();
    let seat = seat(test.command_of_handed("true"));
    let message = seat.refused(&test);
    let waited = began.elapsed();
    assert!(
        message.contains("no Linker handed the tether the caller"),
        "{message}"
    );
    assert!(
        (Duration::from_secs(9)..Duration::from_secs(15)).contains(&waited),
        "the start failed after {waited:?}, want 10 s"
    );
}

/// The number under which the tether of a served task gets its listening socket:
/// above each number that this process has open.
const SERVE_AT: i32 = 900;

/// The id of a served task.
const TASK_ID: &str = "k3v9x2ma";

/// The test in the place of the Runner, which binds the task's socket, and of
/// the Linker, which delivers on it, as `docs/reference/connect.md` says.
struct Bound {
    /// Open until the tether has inherited it.
    _listener: socket2::Socket,
}

/// One delivery, at the Linker's end, and the client's end of its connection.
struct Delivery(socket2::Socket);

/// A `CONNECT` as the page lays it out.
fn connect_record(name: &str, rest: &str, early: &[u8]) -> Vec<u8> {
    let trace = b"00-4bf92f3577b34da6a3ce929d0e0e4736-b7ad6b7169203331-01";
    let mut record = vec![1];
    record.extend([7; 16]);
    record.extend(trace);
    record.push(0);
    for text in [
        b"/k3v9x2ma".as_slice(),
        name.as_bytes(),
        rest.as_bytes(),
        b"",
        early,
    ] {
        record.extend((text.len() as u16).to_be_bytes());
        record.extend(text);
    }
    record
}

impl Bound {
    /// Binds the task's socket, and gives `command` the variables and the
    /// descriptor of a served task.
    fn new(test: &Test, command: &mut Command) -> Bound {
        let socket = record_socket();
        let path = test.path("task.sock");
        socket
            .bind(&socket2::SockAddr::unix(path).unwrap())
            .unwrap();
        socket.listen(8).unwrap();
        let fd = socket.as_raw_fd();
        command
            .env("SEALAB_TETHER_SERVE", SERVE_AT.to_string())
            .env("SEALAB_TETHER_TASK", TASK_ID);
        // SAFETY: the closure calls `dup2` alone, which is async-signal-safe.
        unsafe {
            command.pre_exec(move || {
                if libc::dup2(fd, SERVE_AT) < 0 {
                    return Err(io::Error::last_os_error());
                }
                Ok(())
            });
        }
        Bound { _listener: socket }
    }

    /// Connects, and sends `record` with one end of a new connection. It gives
    /// the delivery and the client's end.
    fn deliver(&self, test: &Test, record: &[u8]) -> (Delivery, Linker) {
        let (given, client) = UnixStream::pair().unwrap();
        let delivery = self.send(test, record, &[given.as_raw_fd()]);
        (delivery, handed_end(client))
    }

    /// Connects, and sends `record` with each descriptor of `fds`.
    fn send(&self, test: &Test, record: &[u8], fds: &[i32]) -> Delivery {
        let socket = record_socket();
        let path = test.path("task.sock");
        socket
            .connect(&socket2::SockAddr::unix(path).unwrap())
            .unwrap();
        socket.set_read_timeout(Some(WAIT)).unwrap();
        send_passing(socket.as_raw_fd(), record, fds);
        Delivery(socket)
    }
}

impl Delivery {
    /// The next message of the tether, or nothing at the end of the delivery.
    fn answer(&self) -> Vec<u8> {
        let mut bytes = [0; 8192];
        // SAFETY: the kernel writes at most `bytes.len()` bytes of `bytes`.
        let got = uninterrupted(|| {
            let length = unsafe {
                libc::recv(
                    self.0.as_raw_fd(),
                    bytes.as_mut_ptr().cast(),
                    bytes.len(),
                    0,
                )
            };
            usize::try_from(length).map_err(|_| io::Error::last_os_error())
        });
        bytes[..got.expect("no answer")].to_vec()
    }

    fn accepted(&self) {
        let id = TASK_ID.as_bytes();
        let expected = [&[2, 3, 0, id.len() as u8][..], id].concat();
        assert_eq!(self.answer(), expected);
    }

    fn switched(&self) {
        self.0.send(&[4]).unwrap();
    }
}

/// Starts a served task, and gives the delivery and the client of it, after
/// `SWITCHED`.
fn served(test: &Test, task: &str, early: &[u8]) -> (Seat, Linker) {
    test.task(task);
    served_by(test, test.command(&test.line()), early)
}

fn served_by(test: &Test, mut command: Command, early: &[u8]) -> (Seat, Linker) {
    let bound = Bound::new(test, &mut command);
    let seat = seat(command);
    let (delivery, client) = bound.deliver(test, &connect_record("task", "/Run", early));
    delivery.accepted();
    delivery.switched();
    (seat, client)
}

/// Each frame up to the end of the connection.
fn frames(client: &mut Linker) -> Vec<(u8, Vec<u8>)> {
    std::iter::from_fn(|| client.frame()).collect()
}

fn json(bytes: &[u8]) -> serde_json::Value {
    serde_json::from_slice(bytes).unwrap()
}

#[test]
fn a_served_task_takes_input_and_gives_both_streams_and_then_the_status() {
    let test = Test::new("served");
    // The first frame came with the delivery, and the rest comes after it.
    let early = [&header(5, 4)[..], b"one\n"].concat();
    test.task("cat; echo note >&2; exit 3");
    let mut command = test.command(&test.line());
    // Each of these alone would fail the start: nothing listens there.
    command
        .env("SEALAB_TETHER_CALLER", test.path("nobody"))
        .env("SEALAB_TETHER_LINKER", test.path("nobody"));
    let (seat, mut client) = served_by(&test, command, &early);
    // A frame of kind 0 says nothing, whatever it holds.
    client.0.write_all(&header(0, 3)).unwrap();
    client.0.write_all(b"xyz").unwrap();
    seat.started(&test);
    // The tether closed the one copy of its listening socket.
    let path = socket2::SockAddr::unix(test.path("task.sock")).unwrap();
    let late = record_socket().connect(&path).map_err(|error| error.kind());
    assert_eq!(late.unwrap_err(), io::ErrorKind::ConnectionRefused);
    client.0.write_all(&input_of(b"two\n")).unwrap();
    let (sent, status) = to_status(&mut client);
    assert_eq!(sent.ended, [true, true]);
    assert_eq!(sent.streams[0], b"one\ntwo\n");
    assert_eq!(sent.streams[1], b"note\n");
    assert_eq!(
        status,
        serde_json::json!({"state": "failed", "exit_code": 3})
    );
    assert_eq!(client.frame(), None);
    exited(&test, 3);
}

#[test]
fn a_served_task_does_not_start_and_its_client_gets_no_byte_before_switched() {
    let test = Test::new("served-waits");
    test.task("echo up");
    let mut command = test.command(&test.line());
    let bound = Bound::new(&test, &mut command);
    let seat = seat(command);
    let (delivery, mut client) = bound.deliver(&test, &connect_record("task", "/Run", b""));
    delivery.accepted();
    std::thread::sleep(Duration::from_millis(300));
    assert!(!test.path("argv").exists(), "the runtime ran");
    client.0.set_nonblocking(true).unwrap();
    let early = client.0.read(&mut [0; 1]).map_err(|error| error.kind());
    assert_eq!(early.unwrap_err(), io::ErrorKind::WouldBlock);
    client.0.set_nonblocking(false).unwrap();
    delivery.switched();
    seat.started(&test);
    let (sent, _) = to_status(&mut client);
    assert_eq!(sent.streams[0], b"up\n");
    exited(&test, 0);
}

#[test]
fn a_delivery_that_ends_before_switched_fails_the_start() {
    let test = Test::new("served-void");
    test.task("echo up");
    let mut command = test.command(&test.line());
    let bound = Bound::new(&test, &mut command);
    let seat = seat(command);
    let (delivery, mut client) = bound.deliver(&test, &connect_record("task", "/Run", b""));
    delivery.accepted();
    drop(delivery);
    let why = seat.refused(&test);
    assert!(why.contains("SWITCHED"), "{why}");
    assert_eq!(client.frame(), None);
    assert!(!test.path("argv").exists(), "the runtime ran");
}

#[test]
fn a_message_that_is_no_switched_fails_the_start() {
    for message in [&[9][..], &[4, 0], &[4, 0, 0]] {
        let test = Test::new("served-other");
        test.task("echo up");
        let mut command = test.command(&test.line());
        let bound = Bound::new(&test, &mut command);
        let seat = seat(command);
        let (delivery, mut client) = bound.deliver(&test, &connect_record("task", "/Run", b""));
        delivery.accepted();
        delivery.0.send(message).unwrap();
        let why = seat.refused(&test);
        assert!(why.contains("SWITCHED"), "{message:?}: {why}");
        assert_eq!(client.frame(), None, "{message:?}");
        assert!(!test.path("argv").exists(), "{message:?}: the runtime ran");
    }
}

#[test]
fn a_delivery_that_the_tether_does_not_take_leaves_the_next_one() {
    let test = Test::new("served-next");
    test.task("echo up");
    let mut command = test.command(&test.line());
    let bound = Bound::new(&test, &mut command);
    let seat = seat(command);
    let good = connect_record("task", "/Run", b"");
    // A name or a rest that the tether does not serve gets a refusal.
    for (name, rest) in [("tusk", "/Run"), ("task", "/Show"), ("task", "")] {
        let (delivery, mut client) = bound.deliver(&test, &connect_record(name, rest, b""));
        let answer = delivery.answer();
        assert_eq!(&answer[..12], b"\x03\x00\x09not_found", "{name} {rest}");
        assert_eq!(delivery.answer(), b"", "the delivery stays open");
        assert_eq!(client.frame(), None);
    }
    // A record that breaks the page gets no answer.
    let cut = good[..good.len() - 1].to_vec();
    let long = [&good[..], b"x"].concat();
    let mut speaker = good.clone();
    speaker[72] = 2;
    let mut unknown = good.clone();
    unknown[0] = 9;
    for record in [cut, long, speaker, unknown] {
        let (delivery, mut client) = bound.deliver(&test, &record);
        assert_eq!(delivery.answer(), b"", "{record:?}");
        assert_eq!(client.frame(), None);
    }
    // A CONNECT carries exactly one descriptor.
    let (first, second) = UnixStream::pair().unwrap();
    for fds in [&[][..], &[first.as_raw_fd(), second.as_raw_fd()]] {
        let delivery = bound.send(&test, &good, fds);
        assert_eq!(delivery.answer(), b"", "{} descriptors", fds.len());
    }
    drop((first, second));
    let (delivery, mut client) = bound.deliver(&test, &good);
    delivery.accepted();
    delivery.switched();
    seat.started(&test);
    let (sent, _) = to_status(&mut client);
    assert_eq!(sent.streams[0], b"up\n");
    // The tether says a line for each record that it does not take.
    assert_eq!(ended(&test).code(), Some(0), "{}", test.text("journal"));
}

#[test]
fn a_served_task_that_no_delivery_reaches_is_not_started() {
    let test = Test::new("served-none");
    test.task("echo up");
    let mut command = test.command(&test.line());
    let _bound = Bound::new(&test, &mut command);
    let why = seat(command).refused(&test);
    assert!(why.contains("within 10 s"), "{why}");
    assert!(!test.path("argv").exists(), "the runtime ran");
}

#[test]
fn a_served_client_of_a_failed_start_gets_the_log_and_then_the_status() {
    let test = Test::new("served-failed");
    fs::write(test.path("before"), "echo no such command >&2; exit 127\n").unwrap();
    let (seat, mut client) = served(&test, "true", b"");
    assert!(seat.refused(&test).contains("no such command"));
    let got = frames(&mut client);
    let (status, rest) = got.split_last().expect("no frame");
    assert_eq!(status.0, 3, "{got:?}");
    assert_eq!(json(&status.1), serde_json::json!({"state": "failed"}));
    let log: Vec<u8> = rest
        .iter()
        .filter(|f| f.0 == 2)
        .flat_map(|f| f.1.clone())
        .collect();
    let log = String::from_utf8_lossy(&log);
    assert!(log.contains("no such command"), "{log}");
    // The end of each stream comes once, after its bytes.
    for kind in [1, 2] {
        let of_kind: Vec<bool> = rest
            .iter()
            .filter(|f| f.0 == kind)
            .map(|f| f.1.is_empty())
            .collect();
        assert_eq!(of_kind.iter().filter(|empty| **empty).count(), 1, "{got:?}");
        assert_eq!(of_kind.last(), Some(&true), "{got:?}");
    }
}

/// The words of `up` go to the file of standard error, by no pipe.
#[test]
fn a_served_client_of_a_network_that_fails_gets_its_words() {
    let test = Test::new("served-network");
    test.task("true");
    let mut command = test.network("echo cannot make the island >&2; exit 3");
    // As the unit does: the file of standard error holds the tether's words.
    let log = OpenOptions::new().append(true).open(test.path("stderr"));
    command.stderr(log.unwrap());
    let (seat, mut client) = served_by(&test, command, b"");
    seat.refused(&test);
    let got = frames(&mut client);
    let log: Vec<u8> = got
        .iter()
        .filter(|f| f.0 == 2)
        .flat_map(|f| f.1.clone())
        .collect();
    let log = String::from_utf8_lossy(&log);
    assert!(log.contains("cannot make the island"), "{log}");
    assert!(log.contains("sealab: the network ended"), "{log}");
    assert_eq!(got.last().map(|f| f.0), Some(3), "{got:?}");
}

/// The task takes no input, so the tether reads none, and no read sees the end.
#[test]
fn a_served_client_that_closes_its_write_side_has_left() {
    let test = Test::new("served-half");
    let task = format!("trap ': > stopped; exit 0' TERM; echo up; {GO}");
    let (seat, mut client) = served(&test, &task, b"");
    seat.started(&test);
    assert_eq!(client.frame(), Some((1, b"up\n".to_vec())));
    client.0.write_all(&header(5, 100 << 10)).unwrap();
    client.0.write_all(&vec![b'a'; 100 << 10]).unwrap();
    client.0.shutdown(std::net::Shutdown::Write).unwrap();
    until(|| test.path("stopped").exists(), || "no SIGTERM".into());
    assert_eq!(ended(&test).code(), Some(0), "{}", test.text("stderr"));
}

#[test]
fn a_fault_of_the_tether_is_the_last_frame_of_a_served_client() {
    let test = Test::new("served-fault");
    test.task(&format!("echo up; {GO}"));
    let command = test.network(&up());
    let (seat, mut client) = served_by(&test, command, b"");
    seat.started(&test);
    assert_eq!(client.frame(), Some((1, b"up\n".to_vec())));
    File::create(test.path("up.go")).unwrap();
    let got = frames(&mut client);
    let (kind, bytes) = got.last().expect("no frame");
    assert_eq!(*kind, 4, "{got:?}");
    assert_eq!(
        json(bytes),
        serde_json::json!({
            "code": "internal",
            "message": "the network of this task ended, so the task ends",
        })
    );
}

#[test]
fn a_line_whose_serve_variable_holds_no_socket_exits_2() {
    let test = Test::new("served-line");
    test.task("true");
    for value in ["", "x", "2", "901"] {
        let mut command = test.command(&test.line());
        command.env("SEALAB_TETHER_SERVE", value);
        let got = seat(command);
        assert_eq!(
            got.first.code(),
            Some(2),
            "{value:?}: {}",
            test.text("journal")
        );
        assert!(test.text("journal").contains("SEALAB_TETHER_SERVE"));
    }
    for pipe in [0, 1] {
        let got = seat_naming(test.command(&test.line()), Some(pipe));
        let journal = test.text("journal");
        assert_eq!(got.first.code(), Some(2), "pipe {pipe}: {journal}");
        let why = "SEALAB_TETHER_SERVE holds the descriptor";
        assert!(journal.contains(why), "pipe {pipe}: {journal}");
    }
}

#[test]
fn a_served_task_with_no_id_of_a_task_is_not_started() {
    for id in ["", "K3V9", "a-b", &"a".repeat(33)] {
        let test = Test::new("served-id");
        test.task("echo up");
        let mut command = test.command(&test.line());
        let _bound = Bound::new(&test, &mut command);
        command.env("SEALAB_TETHER_TASK", id);
        let why = seat(command).refused(&test);
        assert!(why.contains("SEALAB_TETHER_TASK"), "{id:?}: {why}");
    }
}

/// The runtime leaves a writer behind, which fills the connection.
#[test]
fn a_served_client_that_takes_nothing_holds_no_failed_start() {
    let test = Test::new("served-full");
    let before = "head -c 4194304 /dev/zero >&2 & sleep 0.2; exit 1\n";
    fs::write(test.path("before"), before).unwrap();
    let (seat, mut client) = served(&test, "true", b"");
    seat.refused(&test);
    assert_eq!(ended(&test).code(), Some(1));
    let mut got = Vec::new();
    client.0.read_to_end(&mut got).unwrap();
    // The connection is cut: no status follows the bytes that it took.
    assert!(!got.ends_with(br#"{"state":"failed"}"#));
}

/// The bytes of the frames of `kind`.
fn of_kind(frames: &[(u8, Vec<u8>)], kind: u8) -> Vec<u8> {
    let of_kind = frames.iter().filter(|frame| frame.0 == kind);
    of_kind.flat_map(|frame| frame.1.clone()).collect()
}

/// The client reads nothing for a while, so the tether holds bytes for it and
/// the pipe holds more, and then it reads all.
#[cfg(debug_assertions)]
#[test]
fn a_served_client_that_is_behind_a_failed_start_gets_each_byte_of_the_pipes() {
    let test = Test::new("served-behind");
    let input = [bytes(800_000, 23), b"last\n".to_vec()].concat();
    fs::write(test.path("out"), &input).unwrap();
    let before = "echo $$ > runtime.pid\n\
                  until [ -e wide ]; do sleep 0.01; done\n\
                  dd if=out bs=64k status=none >&2; : > printed; exit 1\n";
    fs::write(test.path("before"), before).unwrap();
    let (seat, mut client) = served(&test, "true", b"");
    until(
        || test.text("runtime.pid").ends_with('\n'),
        || "no pid".into(),
    );
    widen(test.text("runtime.pid").trim().parse().unwrap(), 2);
    File::create(test.path("wide")).unwrap();
    until(|| test.path("printed").exists(), || "not printed".into());
    std::thread::sleep(Duration::from_millis(500));
    assert!(test.read("stderr").len() < input.len(), "not full");
    let got = frames(&mut client);
    seat.refused(&test);
    assert!(test.read("stderr") == input, "the file differs");
    assert!(of_kind(&got, 2) == input, "standard error differs");
    assert_eq!(got.last().map(|frame| frame.0), Some(3));
}

#[cfg(debug_assertions)]
#[test]
fn a_served_client_that_is_behind_a_lost_network_gets_each_byte_of_the_pipes() {
    let test = Test::new("served-behind-lost");
    let input = bytes(800_000, 29);
    fs::write(test.path("out"), &input).unwrap();
    test.task(&format!(
        "until [ -e wide ]; do sleep 0.01; done; dd if=out bs=64k status=none; : > printed; {GO}"
    ));
    let command = test.network(&up());
    let (seat, mut client) = served_by(&test, command, b"");
    widen(seat.started(&test), 1);
    File::create(test.path("wide")).unwrap();
    until(|| test.path("printed").exists(), || "not printed".into());
    assert!(test.read("stdout").len() < input.len(), "not full");
    File::create(test.path("up.go")).unwrap();
    std::thread::sleep(Duration::from_millis(500));
    let got = frames(&mut client);
    killed(&test, "the network of this task ended");
    assert!(test.read("stdout") == input, "the file differs");
    assert!(of_kind(&got, 1) == input, "standard output differs");
    assert_eq!(got.last().map(|frame| frame.0), Some(4));
}
