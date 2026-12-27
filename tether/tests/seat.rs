//! `sealab-tether` in the seat of podman's monitor, as podman, the runtime and
//! systemd see it: the two pipes of podman, the line of the runtime, the files,
//! the status and the end.
//!
//! The test plays podman. It makes the two pipes, sets the variables, starts
//! the tether with a monitor's line, sends the byte and reads the sync pipe. It
//! is a child subreaper, so the tether that stays becomes its child. The
//! runtime is the script `common/runtime.sh`, which starts the text of the file
//! `task` as the task. A datagram socket of the test stands for systemd's.

mod common;

use common::{bytes, filters, first_data, holds_the_end, without_landlock, Dir, KEEP};
use std::fs::{self, File, OpenOptions};
use std::io::{self, BufRead, BufReader, PipeReader, PipeWriter, Write};
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::os::linux::net::SocketAddrExt;
use std::os::unix::fs::MetadataExt;
use std::os::unix::net::{SocketAddr, UnixDatagram};
use std::os::unix::process::{CommandExt, ExitStatusExt};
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
        Test { dir }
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
        let mut command = Command::new(env!("CARGO_BIN_EXE_sealab-tether"));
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
fn seat(mut command: Command) -> Seat {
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
    let length =
        unsafe { libc::recvmsg(socket.as_raw_fd(), &mut message, libc::MSG_CMSG_CLOEXEC) };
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
    let end = ended(test);
    assert_eq!(end.code(), Some(status), "{end}: {}", test.text("journal"));
    assert_eq!(test.text("journal"), "");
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
fn a_result_past_the_bound_keeps_the_first_bytes_and_counts_each() {
    let test = Test::new("bound");
    let input = bytes(5_000_000, 3);
    fs::write(test.path("out"), &input).unwrap();
    let block = fs::metadata(test.path("stdout")).unwrap().blksize();
    // The bound falls within a block.
    let keep = 3 * block + 100;
    let kept = 4 * block;
    test.task("cat out");
    let mut command = test.command(&test.line());
    command.env("SEALAB_TETHER_STDOUT_KEEP", keep.to_string());
    seat(command).started(&test);
    exited(&test, 0);
    let file = test.path("stdout");
    let meta = fs::metadata(&file).unwrap();
    assert_eq!(meta.len(), input.len() as u64);
    assert_eq!(first_data(&file), 0);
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
    test.task("cat err >&2");
    let mut command = test.command(&test.line());
    command.env("SEALAB_TETHER_STDERR_KEEP", KEEP.to_string());
    seat(command).started(&test);
    exited(&test, 0);
    holds_the_end(&test.path("stderr"), &input);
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
fn a_stop_reaches_the_task_once() {
    let test = Test::new("stop");
    test.task(&stopped());
    test.start().started(&test);
    test.holds("stdout", b"up\n");
    let pid = tether(&test);
    signal(pid, libc::SIGTERM);
    test.holds("stdout", b"up\nterm\n");
    // It ends by none of these, and the task gets no second signal.
    for other in [libc::SIGTERM, libc::SIGINT, libc::SIGHUP, libc::SIGUSR1] {
        signal(pid, other);
    }
    std::thread::sleep(Duration::from_millis(100));
    File::create(test.path("go")).unwrap();
    exited(&test, 9);
    assert_eq!(test.text("stdout"), "up\nterm\ngot 1\n");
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
fn a_task_that_a_signal_ends_gives_128_and_the_signal() {
    let test = Test::new("signal");
    test.task("echo last; kill -9 $$");
    test.start().started(&test);
    exited(&test, 137);
    assert_eq!(test.text("stdout"), "last\n");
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
fn a_kernel_that_cannot_confine_fails_the_start() {
    let test = Test::new("kernel");
    test.task("true");
    let mut command = test.command(&test.line());
    without_landlock(&mut command);
    let seat = seat(command);
    failed_start(&test, &seat, "cannot confine the process");
    assert!(!test.path("argv").exists(), "the runtime ran");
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
/// it.
#[test]
fn it_says_a_version_of_the_monitor() {
    let out = Command::new(env!("CARGO_BIN_EXE_sealab-tether"))
        .arg("--version")
        .output()
        .unwrap();
    assert_eq!(out.status.code(), Some(0), "{out:?}");
    assert_eq!(out.stdout, b"conmon version 2.1.13\n");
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
    format!(
        "printf '%s\\n' \"$@\" > up.argv; echo $$ > up.pid; \
         trap 'echo stopped; exit 0' TERM; echo '{{\"ev\":\"a\"}}'; sleep 0.2; : > readying; echo ready; \
         echo '{{\"ev\":\"b\"}}'; until [ -e up.go ] || [ ! -e task ]; do sleep 0.01; done"
    )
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

#[cfg(debug_assertions)]
#[test]
fn an_up_that_ends_while_the_runtime_runs_is_a_failed_start() {
    let test = Test::new("early-loss");
    test.task("true");
    fs::write(test.path("before"), "kill -9 $(cat up.pid); sleep 0.2").unwrap();
    let seat = seat(test.network("echo $$ > up.pid; echo ready; exec sleep 30"));
    failed_start(&test, &seat, "the network of this task ended");
}

#[cfg(debug_assertions)]
#[test]
fn the_facts_keep_their_end() {
    let test = Test::new("facts-end");
    let input = bytes(10 * KEEP + 123, 6);
    fs::write(test.path("more"), &input).unwrap();
    test.task("true");
    let seat = seat(test.network("echo ready; cat more; exec sleep 30"));
    seat.started(&test);
    exited(&test, 0);
    let all = [b"ready\n".as_slice(), &input].concat();
    holds_the_end(&test.path("facts"), &all);
}

#[cfg(debug_assertions)]
#[test]
fn an_up_that_ends_before_ready_is_a_failed_start() {
    let test = Test::new("unready");
    test.task("true");
    let seat = seat(test.network("echo half; echo 'no network' >&2; exit 0"));
    failed_start(&test, &seat, "the network ended before it was ready");
    assert!(!test.path("argv").exists(), "the runtime ran");
    assert!(test.text("journal").starts_with("no network\n"));
    assert_eq!(test.text("facts"), "half\n");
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
fn an_up_that_ends_while_the_task_runs_ends_the_tether() {
    let test = Test::new("lost");
    test.task(GO);
    let seat = seat(test.network(&up()));
    seat.started(&test);
    File::create(test.path("up.go")).unwrap();
    killed(&test, "the network of this task ended, so the task ends");
    assert_eq!(
        test.text("journal"),
        "sealab: the network of this task ended, so the task ends\n"
    );
    assert_eq!(test.text("stderr"), "");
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
    killed(&test, "the facts of the network did not end within 5 seconds");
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

#[test]
fn the_notify_socket_can_have_an_abstract_name() {
    let test = Test::new("abstract");
    test.task("true");
    let name = format!("sealab-tether-test-{}", std::process::id());
    let address = SocketAddr::from_abstract_name(&name).unwrap();
    let socket = UnixDatagram::bind_addr(&address).unwrap();
    let seat = seat(watched_by(&test, &socket, format!("@{name}")));
    assert!(datagram(&socket).0.starts_with("MAINPID="));
    drop(datagram(&socket));
    seat.started(&test);
    exited(&test, 0);
}

#[test]
fn a_start_that_cannot_tell_systemd_is_a_failed_start() {
    let test = Test::new("unset-notify");
    test.task("true");
    let mut command = test.command(&test.line());
    command.env_remove("SEALAB_TETHER_NOTIFY");
    failed_start(&test, &seat(command), "SEALAB_TETHER_NOTIFY is not set");
    assert!(!test.path("argv").exists(), "the runtime ran");

    let test = Test::new("no-notify");
    test.task("true");
    let mut command = test.command(&test.line());
    command.env("SEALAB_TETHER_NOTIFY", test.path("nobody"));
    failed_start(&test, &seat(command), "cannot tell systemd");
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

/// A task that writes no byte on standard error trims nothing, so the end does.
#[test]
fn the_bytes_of_other_writers_are_within_the_bound_at_the_end() {
    let test = Test::new("others");
    let input = bytes(10 * KEEP + 123, 7);
    fs::write(test.path("stderr"), &input).unwrap();
    test.task("true");
    let mut command = test.command(&test.line());
    command.env("SEALAB_TETHER_STDERR_KEEP", KEEP.to_string());
    seat(command).started(&test);
    exited(&test, 0);
    holds_the_end(&test.path("stderr"), &input);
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

#[test]
fn the_end_replaces_the_files_that_an_earlier_end_left() {
    let test = Test::new("left");
    test.task("exit 4");
    fs::write(test.path(&format!("exits/{ID}")), "137").unwrap();
    fs::write(test.path(&format!("exits/.{ID}")), "13").unwrap();
    test.start().started(&test);
    exited(&test, 4);
}
