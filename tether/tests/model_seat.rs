//! Reference models, bounded-exhaustive grids, and stateful property tests for
//! `sealab-tether` in the monitor's seat (`src/seat.rs`): CLI parsing, start
//! steps 1-9, systemd notify + barrier, sync pipe, network `up` child, signals,
//! dead network, dead task, orphans, pipe/facts bounds, the client of an
//! attached task, and exit file.

#[allow(dead_code)]
mod common;

use common::{bytes, connect_record, without_landlock, Bound};
use proptest::prelude::*;
use std::fs::{self, File, OpenOptions};
use std::io::{self, BufRead, BufReader, PipeReader, PipeWriter, Read, Write};
use std::net::Shutdown;
use std::os::fd::{AsRawFd, FromRawFd, OwnedFd};
use std::os::linux::net::SocketAddrExt;
use std::os::unix::net::{SocketAddr, UnixDatagram, UnixStream};
use std::os::unix::process::{CommandExt, ExitStatusExt};
use std::path::{Path, PathBuf};
use std::process::{Command, ExitStatus, Stdio};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::mpsc;
use std::time::{Duration, Instant};

const BIN: &str = env!("CARGO_BIN_EXE_sealab-tether");
const RUNTIME: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/tests/common/runtime.sh");
const WAIT: Duration = Duration::from_secs(15);
const GO: &str = "until [ -e go ] || [ ! -e task ]; do sleep 0.01; done";
const ID: &str = "cid0123";

static SEQ: AtomicU64 = AtomicU64::new(0);

struct TrialDir(PathBuf);

impl TrialDir {
    fn new(tag: &str) -> Self {
        let id = SEQ.fetch_add(1, Ordering::Relaxed);
        let path = std::env::temp_dir().join(format!(
            "sealab-tether-mseat-{}-{tag}-{id}",
            std::process::id()
        ));
        fs::create_dir(&path).unwrap();
        Self(path)
    }

    fn join(&self, name: &str) -> PathBuf {
        self.0.join(name)
    }
}

impl Drop for TrialDir {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

/// Receives one datagram + SCM_RIGHTS fds from `socket`, returning `None` on timeout.
fn recv_datagram(socket: &UnixDatagram) -> Option<(String, Vec<OwnedFd>)> {
    let mut bytes = [0u8; 256];
    let mut control = [0u64; 16];
    let mut iov = libc::iovec {
        iov_base: bytes.as_mut_ptr().cast(),
        iov_len: bytes.len(),
    };
    // SAFETY: msghdr is zero-initializable.
    let mut msg: libc::msghdr = unsafe { std::mem::zeroed() };
    msg.msg_iov = &mut iov;
    msg.msg_iovlen = 1;
    msg.msg_control = control.as_mut_ptr().cast();
    msg.msg_controllen = std::mem::size_of_val(&control) as _;
    // SAFETY: iov and control outlive recvmsg.
    let n = unsafe { libc::recvmsg(socket.as_raw_fd(), &mut msg, libc::MSG_CMSG_CLOEXEC) };
    if n < 0 {
        return None;
    }
    let mut passed = Vec::new();
    // SAFETY: walk kernel-written cmsg headers.
    unsafe {
        let mut hdr = libc::CMSG_FIRSTHDR(&msg);
        while !hdr.is_null() {
            if (*hdr).cmsg_type == libc::SCM_RIGHTS {
                let data = libc::CMSG_DATA(hdr).cast::<libc::c_int>();
                let size = (*hdr).cmsg_len as usize - libc::CMSG_LEN(0) as usize;
                for at in 0..size / std::mem::size_of::<libc::c_int>() {
                    passed.push(OwnedFd::from_raw_fd(data.add(at).read_unaligned()));
                }
            }
            hdr = libc::CMSG_NXTHDR(&msg, hdr);
        }
    }
    Some((
        String::from_utf8_lossy(&bytes[..n as usize]).into_owned(),
        passed,
    ))
}

struct Fixture {
    dir: TrialDir,
}

impl Fixture {
    fn new(tag: &str) -> Self {
        Self::with_systemd(tag, true)
    }

    fn with_systemd(tag: &str, auto_systemd: bool) -> Self {
        let dir = TrialDir::new(tag);
        for name in ["stdout", "stderr", "facts"] {
            File::create(dir.join(name)).unwrap();
        }
        fs::create_dir(dir.join("exits")).unwrap();
        if auto_systemd {
            let sock = UnixDatagram::bind(dir.join("systemd")).unwrap();
            sock.set_read_timeout(Some(WAIT)).unwrap();
            std::thread::spawn(move || while recv_datagram(&sock).is_some() {});
        }
        Self { dir }
    }

    fn path(&self, name: &str) -> PathBuf {
        self.dir.join(name)
    }

    fn text(&self, name: &str) -> String {
        String::from_utf8_lossy(&fs::read(self.path(name)).unwrap_or_default()).into_owned()
    }

    fn own_lines(&self) -> Vec<String> {
        self.text("journal")
            .lines()
            .filter(|l| l.starts_with("sealab: "))
            .map(String::from)
            .collect()
    }

    fn task(&self, script: &str) {
        fs::write(self.path("task"), script).unwrap();
    }

    fn before(&self, script: &str) {
        fs::write(self.path("before"), script).unwrap();
    }

    fn line(&self) -> Vec<String> {
        let p = |name: &str| self.path(name).to_str().unwrap().to_string();
        [
            "--api-version",
            "1",
            "-c",
            ID,
            "-r",
            RUNTIME,
            "-b",
            &p("bundle"),
            "-p",
            &p("task.pid"),
            "--exit-dir",
            &p("exits"),
            "--conmon-pidfile",
            &p("seat.pid"),
        ]
        .map(String::from)
        .to_vec()
    }

    fn command(&self, line: &[String]) -> Command {
        let mut cmd = Command::new(BIN);
        cmd.args(line)
            .current_dir(&self.dir.0)
            .env("SEALAB_TETHER_STDOUT", self.path("stdout"))
            .env("SEALAB_TETHER_STDOUT_KEEP", "65536")
            .env("SEALAB_TETHER_STDERR", self.path("stderr"))
            .env("SEALAB_TETHER_STDERR_KEEP", "65536")
            .env("SEALAB_TETHER_NOTIFY", self.path("systemd"))
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(File::create(self.path("journal")).unwrap());
        cmd
    }

    #[cfg(debug_assertions)]
    fn network_command(&self, up_script: &str) -> Command {
        fs::write(self.path("up"), up_script).unwrap();
        let mut cmd = self.command(&self.line());
        cmd.env("SEALAB_TETHER_ALLOW", "out tcp to host:80")
            .env("SEALAB_TETHER_AT", self.path("ns"))
            .env("SEALAB_TETHER_FACTS", self.path("facts"))
            .env("SEALAB_TETHER_FACTS_KEEP", "65536")
            .env("SEALAB_TETHER_TEST_UP", self.path("up"));
        cmd
    }

    fn seat_pid(&self) -> libc::pid_t {
        until(
            || !self.text("seat.pid").trim().is_empty(),
            || format!("no seat.pid; journal={}", self.text("journal")),
        );
        self.text("seat.pid").trim().parse().unwrap()
    }

    fn wait_seat(&self) -> ExitStatus {
        let pid = self.seat_pid();
        wait_pid(pid, &self.dir.0)
    }

    fn exit_file(&self) -> Option<String> {
        fs::read_to_string(self.path(&format!("exits/{ID}"))).ok()
    }
}

/// Reads the frames of the client of an attached task to the end: the bytes of
/// both streams, whether the empty frame of each came, and the status.
type Got = ([Vec<u8>; 2], [bool; 2], Option<serde_json::Value>);

fn client(mut stream: UnixStream) -> std::thread::JoinHandle<Got> {
    std::thread::spawn(move || {
        stream.set_read_timeout(Some(WAIT)).unwrap();
        let (mut streams, mut ended) = ([Vec::new(), Vec::new()], [false; 2]);
        let mut status = None;
        let mut header = [0; 5];
        loop {
            match stream.read_exact(&mut header) {
                Ok(()) => {}
                Err(e) if e.kind() == io::ErrorKind::UnexpectedEof => {
                    return (streams, ended, status)
                }
                Err(e) => panic!("no frame: {e}"),
            }
            let [kind, length @ ..] = header;
            let mut payload = vec![0; u32::from_be_bytes(length) as usize];
            stream.read_exact(&mut payload).unwrap();
            assert!(status.is_none(), "a frame after the status");
            if kind == 3 {
                status = Some(serde_json::from_slice(&payload).unwrap());
                continue;
            }
            let at = usize::from(kind - 1);
            assert!(!ended[at], "a frame after the empty frame");
            ended[at] = payload.is_empty();
            streams[at].extend(payload);
        }
    })
}

struct SeatHandle {
    sync: mpsc::Receiver<String>,
    first: ExitStatus,
}

impl SeatHandle {
    fn recv_json(&self, f: &Fixture) -> serde_json::Value {
        let line = self.sync.recv_timeout(WAIT).unwrap_or_else(|e| {
            panic!(
                "no sync message: {e}; first={:?}; journal={}",
                self.first,
                f.text("journal")
            )
        });
        serde_json::from_str(&line).unwrap()
    }

    fn expect_started(&self, f: &Fixture) -> i32 {
        let msg = self.recv_json(f);
        let pid: i32 = f.text("task.pid").trim().parse().unwrap();
        assert_eq!(
            msg,
            serde_json::json!({ "data": pid }),
            "journal={}",
            f.text("journal")
        );
        pid
    }

    fn expect_refused(&self, f: &Fixture) -> String {
        let msg = self.recv_json(f);
        assert_eq!(msg["data"], -1, "expected refusal, got {msg}");
        msg["message"].as_str().unwrap().to_string()
    }
}

/// Spawns `sealab-tether` in the seat with real start and sync pipes.
fn spawn_seat(mut cmd: Command, send_start_byte: bool, close_sync_early: bool) -> SeatHandle {
    // SAFETY: prctl takes integers alone.
    assert_eq!(
        unsafe { libc::prctl(libc::PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) },
        0
    );
    let (start_r, mut start_w): (PipeReader, PipeWriter) = io::pipe().unwrap();
    let (sync_r, sync_w): (OwnedFd, OwnedFd) = if close_sync_early {
        // A socket whose reader is shut down, so that step 8 gets EPIPE. A
        // closed pipe does not do: a child of another test holds each
        // descriptor until its exec, and so can hold a reader.
        let (reader, writer) = UnixStream::pair().unwrap();
        reader.shutdown(Shutdown::Read).unwrap();
        (reader.into(), writer.into())
    } else {
        let (reader, writer) = io::pipe().unwrap();
        (reader.into(), writer.into())
    };
    let fds = [start_r.as_raw_fd(), sync_w.as_raw_fd()];
    cmd.env("_OCI_STARTPIPE", fds[0].to_string())
        .env("_OCI_SYNCPIPE", fds[1].to_string());
    // SAFETY: fcntl is async-signal-safe.
    unsafe {
        cmd.pre_exec(move || {
            for fd in fds {
                if libc::fcntl(fd, libc::F_SETFD, 0) < 0 {
                    return Err(io::Error::last_os_error());
                }
            }
            Ok(())
        });
    }
    let mut child = cmd.spawn().unwrap();
    drop((start_r, sync_w));
    let (tx, rx) = mpsc::channel();
    if !close_sync_early {
        std::thread::spawn(move || {
            for line in BufReader::new(File::from(sync_r))
                .lines()
                .map_while(Result::ok)
            {
                let _ = tx.send(line);
            }
        });
    }
    if send_start_byte {
        let _ = start_w.write_all(b"\0");
    }
    drop(start_w);
    let first = child.wait().unwrap();
    SeatHandle { sync: rx, first }
}

fn wait_pid(pid: libc::pid_t, dir: &Path) -> ExitStatus {
    let deadline = Instant::now() + WAIT;
    loop {
        let mut status = 0;
        // SAFETY: waitpid writes one int.
        let got = unsafe { libc::waitpid(pid, &mut status, libc::WNOHANG) };
        assert!(got >= 0, "waitpid({pid}): {}", io::Error::last_os_error());
        if got == pid {
            return ExitStatus::from_raw(status);
        }
        if Instant::now() >= deadline {
            // SAFETY: kill takes integers alone.
            unsafe { libc::kill(pid, libc::SIGKILL) };
            let journal = fs::read_to_string(dir.join("journal")).unwrap_or_default();
            panic!("seat pid {pid} timed out; journal={journal}");
        }
        std::thread::sleep(Duration::from_millis(5));
    }
}

fn until(mut cond: impl FnMut() -> bool, msg: impl Fn() -> String) {
    let deadline = Instant::now() + WAIT;
    while !cond() {
        assert!(Instant::now() < deadline, "{}", msg());
        std::thread::sleep(Duration::from_millis(5));
    }
}

fn send_sig(pid: libc::pid_t, sig: libc::c_int) {
    // SAFETY: kill takes integers alone.
    assert_eq!(unsafe { libc::kill(pid, sig) }, 0);
}

fn hold_fd(pid: i32, fd: i32) -> File {
    OpenOptions::new()
        .write(true)
        .open(format!("/proc/{pid}/fd/{fd}"))
        .unwrap()
}

// ============================================================================
// Reference Model 1: Seat CLI Parser (`conmon 2.1.13` options)
// ============================================================================

const CONMON_VALUE_OPTS: &[(&str, &str)] = &[
    ("", "--api-version"),
    ("-b", "--bundle"),
    ("-c", "--cid"),
    ("-P", "--conmon-pidfile"),
    ("-p", "--container-pidfile"),
    ("-u", "--cuuid"),
    ("", "--exit-command"),
    ("", "--exit-command-arg"),
    ("", "--exit-delay"),
    ("", "--exit-dir"),
    ("", "--log-level"),
    ("-l", "--log-path"),
    ("", "--log-size-max"),
    ("", "--log-global-size-max"),
    ("", "--log-tag"),
    ("-n", "--name"),
    ("-r", "--runtime"),
    ("", "--runtime-arg"),
    ("", "--runtime-opt"),
    ("", "--sdnotify-socket"),
    ("", "--socket-dir-path"),
    ("-T", "--timeout"),
    ("", "--persist-dir"),
    ("", "--exec-process-spec"),
    ("", "--seccomp-notify-socket"),
    ("", "--seccomp-notify-plugins"),
];

#[derive(Debug, PartialEq, Eq)]
struct ParsedSeatCli {
    cid: String,
    runtime: String,
    bundle: String,
    pidfile: String,
    exit_dir: String,
    conmon_pidfile: String,
    systemd_cgroup: bool,
    runtime_args: Vec<String>,
}

/// The reference parser, after `tether/docs/reference.md`.
fn model_parse_seat_cli(args: &[String]) -> Result<ParsedSeatCli, &'static str> {
    let mut cid = String::new();
    let mut runtime = String::new();
    let mut bundle = String::new();
    let mut pidfile = String::new();
    let mut exit_dir = String::new();
    let mut conmon_pidfile = String::new();
    let mut systemd_cgroup = false;
    let mut runtime_args = Vec::new();

    let mut i = 0;
    while i < args.len() {
        let w = &args[i];
        i += 1;
        let (name, joined_val) = if w.starts_with("--") {
            if let Some(pos) = w.find('=') {
                (&w[..pos], Some(&w[pos + 1..]))
            } else {
                (w.as_str(), None)
            }
        } else {
            (w.as_str(), None)
        };

        if name == "-s" || name == "--systemd-cgroup" {
            systemd_cgroup = true;
            continue;
        }
        let Some(&(_, long)) = CONMON_VALUE_OPTS
            .iter()
            .find(|&&(s, l)| name == l || (!s.is_empty() && name == s))
        else {
            continue;
        };
        let val = match joined_val {
            Some(v) => v.to_string(),
            None => {
                if i >= args.len() {
                    return Err("takes a value");
                }
                let v = args[i].clone();
                i += 1;
                v
            }
        };
        match long {
            "--api-version" if val != "1" => return Err("--api-version 1"),
            "--exec-process-spec" => return Err("podman exec"),
            "--cid" => cid = val,
            "--runtime" => runtime = val,
            "--bundle" => bundle = val,
            "--container-pidfile" => pidfile = val,
            "--exit-dir" => exit_dir = val,
            "--conmon-pidfile" => conmon_pidfile = val,
            "--runtime-arg" => runtime_args.push(val),
            _ => {}
        }
    }

    for (val, err) in [
        (&cid, "--cid"),
        (&runtime, "--runtime"),
        (&bundle, "--bundle"),
        (&pidfile, "--container-pidfile"),
        (&exit_dir, "--exit-dir"),
        (&conmon_pidfile, "--conmon-pidfile"),
    ] {
        if val.is_empty() {
            return Err(err);
        }
    }

    Ok(ParsedSeatCli {
        cid,
        runtime,
        bundle,
        pidfile,
        exit_dir,
        conmon_pidfile,
        systemd_cgroup,
        runtime_args,
    })
}

impl ParsedSeatCli {
    fn expected_runtime_argv(&self) -> Vec<String> {
        let mut out = Vec::new();
        if self.systemd_cgroup {
            out.push("--systemd-cgroup".into());
        }
        out.extend(self.runtime_args.iter().cloned());
        out.extend([
            "create".into(),
            "--bundle".into(),
            self.bundle.clone(),
            "--pid-file".into(),
            self.pidfile.clone(),
            self.cid.clone(),
        ]);
        out
    }
}

// ============================================================================
// Reference Model 2: Seat Lifecycle State Machine
// ============================================================================

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum TaskEnd {
    Exit(i32),
    Signal(i32),
}

#[allow(dead_code)]
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum SigtermAt {
    None,
    #[cfg(debug_assertions)]
    BeforeUpReady,
    DuringRuntime,
    DuringBarrier,
    WhileRunning {
        extra_signals: bool,
    },
    DuringPipeDrain,
}

#[cfg(debug_assertions)]
#[allow(dead_code)]
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum UpBehavior {
    Normal,
    DieBeforeReady { exit_code: i32 },
    DieDuringRuntime,
    DieDuringBarrier,
    DieWhileRunning,
    DieDuringPipeDrain,
    IgnoreSigtermAfterPipes,
}

#[allow(dead_code)]
#[derive(Debug, Clone, PartialEq, Eq)]
enum ExpectedSeatOutcome {
    RefusedStart {
        why_contains: &'static str,
        up_should_stop: bool,
    },
    CleanExit {
        status: i32,
        task_got_sigterm: Option<usize>,
    },
    FaultSigkill {
        why_contains: &'static str,
    },
}

/// Pure reference model predicting the exact observable verdict of a seat run.
fn model_seat_outcome(
    has_network: bool,
    sigterm_at: SigtermAt,
    task_end: TaskEnd,
    pipe_hold_ms: u64,
    #[cfg(debug_assertions)] up: UpBehavior,
) -> ExpectedSeatOutcome {
    #[cfg(debug_assertions)]
    if has_network {
        match up {
            UpBehavior::DieBeforeReady { .. } => {
                return ExpectedSeatOutcome::RefusedStart {
                    why_contains: "the network ended before it was ready",
                    up_should_stop: false,
                };
            }
            UpBehavior::DieDuringRuntime => {
                return ExpectedSeatOutcome::RefusedStart {
                    why_contains: "the network of this task ended",
                    up_should_stop: false,
                };
            }
            UpBehavior::DieDuringBarrier | UpBehavior::DieWhileRunning => {
                return ExpectedSeatOutcome::FaultSigkill {
                    why_contains: "the network of this task ended, so the task ends",
                };
            }
            UpBehavior::Normal
            | UpBehavior::DieDuringPipeDrain
            | UpBehavior::IgnoreSigtermAfterPipes => {}
        }
    }
    let _ = has_network;

    if pipe_hold_ms > 2000 {
        return ExpectedSeatOutcome::FaultSigkill {
            why_contains: "a pipe did not end within 2 seconds",
        };
    }

    #[cfg(debug_assertions)]
    if has_network && matches!(up, UpBehavior::IgnoreSigtermAfterPipes) {
        return ExpectedSeatOutcome::FaultSigkill {
            why_contains: "the facts of the network did not end within 5 seconds",
        };
    }

    let status = match task_end {
        TaskEnd::Exit(n) => n,
        TaskEnd::Signal(s) => 128 + s,
    };
    let task_got_sigterm = match sigterm_at {
        SigtermAt::None | SigtermAt::DuringPipeDrain => Some(0),
        #[cfg(debug_assertions)]
        SigtermAt::BeforeUpReady => Some(1),
        SigtermAt::DuringRuntime | SigtermAt::DuringBarrier | SigtermAt::WhileRunning { .. } => {
            Some(1)
        }
    };
    ExpectedSeatOutcome::CleanExit {
        status,
        task_got_sigterm,
    }
}

fn verify_refused(f: &Fixture, handle: &SeatHandle, why: &str) {
    assert_eq!(handle.first.code(), Some(0));
    let msg = handle.expect_refused(f);
    assert!(msg.contains(why), "expected {why:?} in {msg:?}");
    let end = f.wait_seat();
    assert_eq!(
        end.code(),
        Some(1),
        "expected exit 1, got {end:?}; journal={}",
        f.text("journal")
    );
    let own = f.own_lines();
    assert_eq!(own.len(), 1, "expected 1 sealab line, got {own:?}");
    assert!(
        msg.starts_with(&own[0]["sealab: ".len()..]),
        "msg={msg:?} own={own:?}"
    );
    assert!(f.exit_file().is_none(), "exit file created on failed start");
}

// ============================================================================
// Tier 1: Bounded-Exhaustive Start-Failure Grid (Steps 1-8)
// ============================================================================

/// Step 1: start pipe EOF, invalid/missing/standard `_OCI_STARTPIPE` and
/// `_OCI_SYNCPIPE` env vars.
#[test]
fn start_step1_pipe_failures_grid() {
    // 1a. Start pipe closed (EOF) before sending 1 byte -> first process exits 1,
    // 1 sealab line, no fork, no pidfile, no runtime.
    {
        let f = Fixture::new("eof-startpipe");
        f.task("true");
        let h = spawn_seat(f.command(&f.line()), false, false);
        assert_eq!(h.first.code(), Some(1), "journal={}", f.text("journal"));
        let own = f.own_lines();
        assert_eq!(own.len(), 1, "{own:?}");
        assert!(own[0].contains("cannot read the start pipe"), "{own:?}");
        assert!(!f.path("seat.pid").exists());
        assert!(!f.path("argv").exists());
    }

    // 1b. Missing / bad / std fd numbers in _OCI_STARTPIPE and _OCI_SYNCPIPE -> exit 2.
    for var in ["_OCI_STARTPIPE", "_OCI_SYNCPIPE"] {
        for bad in [
            None,
            Some(""),
            Some("abc"),
            Some("-1"),
            Some("0"),
            Some("1"),
            Some("2"),
            Some("999"),
        ] {
            let f = Fixture::new("bad-oci-pipe");
            f.task("true");
            let mut cmd = f.command(&f.line());
            // Set the other variable to an open pipe fd so we test `var` in isolation.
            let (r, w) = io::pipe().unwrap();
            let other_fd = if var == "_OCI_STARTPIPE" {
                w.as_raw_fd()
            } else {
                r.as_raw_fd()
            };
            let other_var = if var == "_OCI_STARTPIPE" {
                "_OCI_SYNCPIPE"
            } else {
                "_OCI_STARTPIPE"
            };
            cmd.env(other_var, other_fd.to_string());
            match bad {
                None => {
                    cmd.env_remove(var);
                }
                Some(v) => {
                    cmd.env(var, v);
                }
            }
            // SAFETY: fcntl is async-signal-safe.
            unsafe {
                cmd.pre_exec(move || {
                    if libc::fcntl(other_fd, libc::F_SETFD, 0) < 0 {
                        return Err(io::Error::last_os_error());
                    }
                    Ok(())
                });
            }
            let status = cmd.status().unwrap();
            drop((r, w));
            assert_eq!(
                status.code(),
                Some(2),
                "var={var} bad={bad:?} journal={}",
                f.text("journal")
            );
            let own = f.own_lines();
            assert_eq!(own.len(), 1, "var={var} bad={bad:?} own={own:?}");
            assert!(!f.path("seat.pid").exists());
            assert!(!f.path("argv").exists());
        }
    }
}

/// Step 4: Exhaustive 14 non-empty proper subsets of the 4 network env vars
/// (`2^4 - 2 = 14`), plus all required env vars, invalid keep bounds, missing
/// files, bad `--exit-dir`, unremovable stale `DIR/.ID`, and missing Landlock.
#[test]
fn start_step4_env_files_exitdir_landlock_grid() {
    let net_vars = [
        ("SEALAB_TETHER_ALLOW", "out tcp to host:80"),
        ("SEALAB_TETHER_AT", "ns"),
        ("SEALAB_TETHER_FACTS", "facts"),
        ("SEALAB_TETHER_FACTS_KEEP", "65536"),
    ];
    // Exhaustively test all 14 partial subsets (mask 1..=14).
    for mask in 1u8..15 {
        let f = Fixture::new("net-subset");
        f.task("true");
        let mut cmd = f.command(&f.line());
        for (bit, &(k, v)) in net_vars.iter().enumerate() {
            if mask & (1 << bit) != 0 {
                let val = if k == "SEALAB_TETHER_AT" || k == "SEALAB_TETHER_FACTS" {
                    f.path(v).to_str().unwrap().to_string()
                } else {
                    v.to_string()
                };
                cmd.env(k, val);
            }
        }
        let h = spawn_seat(cmd, true, false);
        verify_refused(&f, &h, "is not set");
        assert!(!f.path("argv").exists(), "runtime ran for mask={mask:04b}");
    }

    // All 5 required env vars missing one by one.
    for var in [
        "SEALAB_TETHER_STDOUT",
        "SEALAB_TETHER_STDOUT_KEEP",
        "SEALAB_TETHER_STDERR",
        "SEALAB_TETHER_STDERR_KEEP",
        "SEALAB_TETHER_NOTIFY",
    ] {
        let f = Fixture::new("req-missing");
        f.task("true");
        let mut cmd = f.command(&f.line());
        cmd.env_remove(var);
        let h = spawn_seat(cmd, true, false);
        verify_refused(&f, &h, var);
        assert!(!f.path("argv").exists());
    }

    // Invalid keep values on both STDOUT_KEEP and STDERR_KEEP.
    for var in ["SEALAB_TETHER_STDOUT_KEEP", "SEALAB_TETHER_STDERR_KEEP"] {
        for bad in ["", "0", "4095", "1073741825", "+4096", "-4096", "64k"] {
            let f = Fixture::new("bad-keep");
            f.task("true");
            let mut cmd = f.command(&f.line());
            cmd.env(var, bad);
            let h = spawn_seat(cmd, true, false);
            verify_refused(&f, &h, "takes a whole number of bytes");
            assert!(!f.path("argv").exists());
        }
    }

    // Missing stdout / stderr files (tether creates none).
    for (var, name) in [
        ("SEALAB_TETHER_STDOUT", "stdout"),
        ("SEALAB_TETHER_STDERR", "stderr"),
    ] {
        let f = Fixture::new("missing-file");
        f.task("true");
        fs::remove_file(f.path(name)).unwrap();
        let h = spawn_seat(f.command(&f.line()), true, false);
        verify_refused(&f, &h, "cannot open");
        assert!(!f.path(name).exists(), "{var} was created");
        assert!(!f.path("argv").exists());
    }

    // Bad --exit-dir: missing dir, file instead of dir, unremovable DIR/.ID (a directory).
    {
        let f = Fixture::new("no-exitdir");
        f.task("true");
        fs::remove_dir(f.path("exits")).unwrap();
        let h = spawn_seat(f.command(&f.line()), true, false);
        verify_refused(&f, &h, "cannot open");
        assert!(!f.path("argv").exists());
    }
    {
        let f = Fixture::new("file-exitdir");
        f.task("true");
        fs::remove_dir(f.path("exits")).unwrap();
        File::create(f.path("exits")).unwrap();
        let h = spawn_seat(f.command(&f.line()), true, false);
        verify_refused(&f, &h, "cannot open");
        assert!(!f.path("argv").exists());
    }
    {
        let f = Fixture::new("dir-stale-part");
        f.task("true");
        fs::create_dir(f.path(&format!("exits/.{ID}"))).unwrap();
        let h = spawn_seat(f.command(&f.line()), true, false);
        verify_refused(&f, &h, "cannot remove");
        assert!(!f.path("argv").exists());
    }

    // Kernel without Landlock fails before runtime.
    {
        let f = Fixture::new("no-landlock");
        f.task("true");
        let mut cmd = f.command(&f.line());
        without_landlock(&mut cmd);
        let h = spawn_seat(cmd, true, false);
        verify_refused(&f, &h, "cannot confine the process");
        assert!(!f.path("argv").exists());
    }
}

/// Steps 6, 7, 8 failures: bad runtime, runtime exit/signal + stderr capture,
/// bad task pidfiles, bad notify sockets (relative, absent, dead before barrier),
/// and broken sync pipe.
#[test]
fn start_steps6_to_8_failures_grid() {
    // Step 6a: nonexistent runtime binary.
    {
        let f = Fixture::new("no-rt");
        f.task("true");
        let mut line = f.line();
        let idx = line.iter().position(|x| x == "-r").unwrap();
        line[idx + 1] = "/no/such/runtime".into();
        let h = spawn_seat(f.command(&line), true, false);
        verify_refused(&f, &h, "cannot start the runtime");
    }

    // Step 6b: runtime exits non-zero (1, 126, 127) and killed by signal (9, 15).
    for (script, why) in [
        ("echo 'boom1' >&2; exit 1", "exit status: 1"),
        ("echo 'boom126' >&2; exit 126", "exit status: 126"),
        ("echo 'boom127' >&2; exit 127", "exit status: 127"),
        ("echo 'sig9' >&2; kill -9 $$", "signal: 9"),
        ("echo 'sig15' >&2; kill -15 $$", "signal: 15"),
    ] {
        let f = Fixture::new("rt-fail");
        f.task("true");
        f.before(script);
        let h = spawn_seat(f.command(&f.line()), true, false);
        verify_refused(&f, &h, why);
    }

    // Step 6c: runtime emits non-UTF-8 + >4096 bytes + external writer writes to stderr.
    {
        let f = Fixture::new("rt-nonutf8");
        f.task("true");
        let raw = bytes(6000, 99);
        fs::write(f.path("rt.bin"), &raw).unwrap();
        f.before("echo 'external-noise' >> stderr; cat rt.bin >&2; printf 'TAIL\\n' >&2; exit 1");
        let h = spawn_seat(f.command(&f.line()), true, false);
        let msg = h.expect_refused(&f);
        assert!(msg.ends_with("TAIL"), "msg={msg:?}");
        assert!(
            !msg.contains("external-noise"),
            "external writer leaked into runtime msg"
        );
        assert_eq!(f.wait_seat().code(), Some(1));
    }

    // Step 7a: bad container pidfile (missing, empty, 0, -1, words).
    for (content, why) in [
        (None, "cannot read the pidfile"),
        (Some(""), "holds no pid"),
        (Some("0\n"), "holds no pid"),
        (Some("-5\n"), "holds no pid"),
        (Some("notapid\n"), "holds no pid"),
    ] {
        let f = Fixture::new("bad-taskpid");
        f.task("true");
        // Write a tiny custom runtime that does not write the pidfile (or writes bad content).
        let rt = f.path("bad_rt.sh");
        let body = match content {
            None => "#!/bin/sh\nexit 0\n".to_string(),
            Some(c) => format!(
                "#!/bin/sh\nwhile [ \"$1\" != create ]; do shift; done\nprintf %s '{}' > \"$5\"\n",
                c.replace('\'', "'\\''")
            ),
        };
        fs::write(&rt, body).unwrap();
        let mut perms = fs::metadata(&rt).unwrap().permissions();
        use std::os::unix::fs::PermissionsExt;
        perms.set_mode(0o755);
        fs::set_permissions(&rt, perms).unwrap();
        let mut line = f.line();
        let idx = line.iter().position(|x| x == "-r").unwrap();
        line[idx + 1] = rt.to_str().unwrap().into();
        let h = spawn_seat(f.command(&line), true, false);
        verify_refused(&f, &h, why);
    }

    // Step 7b: bad notify socket (relative path, absent path, empty abstract "@").
    for notify in ["relative/sock", "/no/such/notify.sock", "@"] {
        let f = Fixture::new("bad-notify");
        f.task("true");
        let mut cmd = f.command(&f.line());
        cmd.env("SEALAB_TETHER_NOTIFY", notify);
        let h = spawn_seat(cmd, true, false);
        verify_refused(&f, &h, "cannot tell systemd");
    }

    // Step 7c: systemd socket closes after receiving MAINPID+READY before BARRIER=1.
    {
        let f = Fixture::with_systemd("barrier-closed", false);
        f.task("sleep 0.05");
        let sock_path = f.path("one-shot-systemd");
        let sock = UnixDatagram::bind(&sock_path).unwrap();
        sock.set_read_timeout(Some(WAIT)).unwrap();
        let t = std::thread::spawn(move || {
            let first = recv_datagram(&sock).unwrap();
            assert!(first.0.starts_with("MAINPID="));
            // Drop socket before BARRIER=1 arrives!
            drop(sock);
        });
        let mut cmd = f.command(&f.line());
        cmd.env("SEALAB_TETHER_NOTIFY", &sock_path);
        let _h = spawn_seat(cmd, true, false);
        t.join().unwrap();
        // Either BARRIER send failed (refused start -> exit 1) or barrier read returned
        // cleanly if kernel already queued BARRIER before drop — check both legal outcomes!
        let end = f.wait_seat();
        assert!(
            end.code() == Some(1) || end.code() == Some(0),
            "unexpected exit: {end:?}; journal={}",
            f.text("journal")
        );
    }

    // Step 8: podman closes sync pipe before receiving `{"data": pid}` -> seat fails start,
    // writes 1 sealab line, exits 1, no exit file.
    {
        let f = Fixture::new("closed-sync");
        f.task("true");
        let h = spawn_seat(f.command(&f.line()), true, true);
        assert_eq!(h.first.code(), Some(0));
        let end = f.wait_seat();
        assert_eq!(end.code(), Some(1), "journal={}", f.text("journal"));
        let own = f.own_lines();
        assert_eq!(own.len(), 1, "{own:?}");
        assert!(own[0].contains("cannot tell podman"), "{own:?}");
        assert!(f.exit_file().is_none());
    }
}

// ============================================================================
// Tier 1: Bounded-Exhaustive Adversary Matrix (Signals, Dead Network, Task End)
// ============================================================================

/// Task exit codes and signals grid (`0, 1, 42, 125, 255` and `SIGHUP, SIGKILL,
/// SIGTERM, SIGUSR1`), with orphan grandchildren and pre-existing exit files.
#[test]
fn task_end_status_orphans_and_exit_files_grid() {
    let cases = [
        TaskEnd::Exit(0),
        TaskEnd::Exit(1),
        TaskEnd::Exit(42),
        TaskEnd::Exit(125),
        TaskEnd::Exit(255),
        TaskEnd::Signal(libc::SIGHUP),
        TaskEnd::Signal(libc::SIGKILL),
        TaskEnd::Signal(libc::SIGTERM),
        TaskEnd::Signal(libc::SIGUSR1),
    ];

    for end_kind in cases {
        let f = Fixture::new("end-grid");
        // Plant pre-existing exit file and temp file to verify replacement.
        fs::write(f.path(&format!("exits/{ID}")), "99").unwrap();
        fs::write(f.path(&format!("exits/.{ID}")), "88").unwrap();

        // Spawn two orphan grandchildren (one exits before task, one exits right after
        // closing its inherited fds) to verify subreaper never confuses orphans with task.
        let finish = match end_kind {
            TaskEnd::Exit(n) => format!("exit {n}"),
            TaskEnd::Signal(s) => format!("kill -{s} $$"),
        };
        f.task(&format!(
            "(exit 7) & (sleep 0.05) >/dev/null 2>&1 & echo ok; {finish}"
        ));

        let expected = model_seat_outcome(
            false,
            SigtermAt::None,
            end_kind,
            0,
            #[cfg(debug_assertions)]
            UpBehavior::Normal,
        );
        let h = spawn_seat(f.command(&f.line()), true, false);
        h.expect_started(&f);

        let ExpectedSeatOutcome::CleanExit { status, .. } = expected else {
            unreachable!();
        };
        let actual = f.wait_seat();
        assert_eq!(
            actual.code(),
            Some(status),
            "case={end_kind:?} journal={}",
            f.text("journal")
        );
        assert_eq!(f.text("journal"), "");
        assert_eq!(f.exit_file().as_deref(), Some(status.to_string().as_str()));
        assert!(
            !f.path(&format!("exits/.{ID}")).exists(),
            "leftover temp exit file"
        );
        assert_eq!(f.text("stdout"), "ok\n");
    }
}

/// Signal injection grid across phases: `DuringRuntime`, `DuringBarrier`,
/// `WhileRunning` (with extra signals), and `DuringPipeDrain` (after task exited).
#[test]
fn sigterm_phase_injection_grid() {
    let counting_task = format!(
        "n=0; trap 'n=$((n+1)); echo got_term >> terms' TERM; : > task_up; echo up; {GO}; echo count=$n; exit 11"
    );

    // 1. SIGTERM during runtime create -> delivered to task once after start.
    {
        let f = Fixture::new("sig-runtime");
        f.task(&counting_task);
        f.before(": > in_rt; until [ -e rt_go ]; do sleep 0.01; done");
        let h = spawn_seat(f.command(&f.line()), true, false);
        until(
            || f.path("in_rt").exists(),
            || "runtime did not start".into(),
        );
        send_sig(f.seat_pid(), libc::SIGTERM);
        File::create(f.path("rt_go")).unwrap();
        h.expect_started(&f);
        // Task receives SIGTERM once after start (or dies by default handler before trap is installed).
        // Wait briefly for either exit or trap output.
        let deadline = Instant::now() + Duration::from_secs(5);
        while f.text("terms").is_empty() && Instant::now() < deadline {
            if f.exit_file().is_some() {
                break;
            }
            std::thread::sleep(Duration::from_millis(10));
        }
        File::create(f.path("go")).unwrap();
        let actual = f.wait_seat();
        // Either task trapped SIGTERM (exit 11, count=1) or got SIGTERM before installing trap (exit 143).
        assert!(
            (actual.code() == Some(11) && f.text("stdout").contains("count=1\n"))
                || actual.code() == Some(128 + libc::SIGTERM),
            "actual={actual:?} stdout={:?} journal={}",
            f.text("stdout"),
            f.text("journal")
        );
    }

    // 2. SIGTERM during systemd BARRIER=1 -> barrier completes, SIGTERM delivered once to task!
    {
        let f = Fixture::with_systemd("sig-barrier", false);
        f.task(&counting_task);
        let sock_path = f.path("barrier-sock");
        let sock = UnixDatagram::bind(&sock_path).unwrap();
        sock.set_read_timeout(Some(WAIT)).unwrap();
        let mut cmd = f.command(&f.line());
        cmd.env("SEALAB_TETHER_NOTIFY", &sock_path);
        let h = spawn_seat(cmd, true, false);

        let (m1, p1) = recv_datagram(&sock).unwrap();
        assert!(m1.starts_with("MAINPID="));
        assert!(p1.is_empty());
        let (m2, p2) = recv_datagram(&sock).unwrap();
        assert_eq!(m2, "BARRIER=1");
        assert_eq!(p2.len(), 1);

        // Wait until task has installed its trap (`: > task_up`).
        until(|| f.path("task_up").exists(), || "task not up".into());
        // Inject SIGTERM + SIGHUP + SIGINT while tether is blocked inside tell_systemd barrier!
        let pid = f.seat_pid();
        send_sig(pid, libc::SIGHUP);
        send_sig(pid, libc::SIGTERM);
        send_sig(pid, libc::SIGINT);
        // Release barrier.
        drop(p2);
        h.expect_started(&f);
        until(
            || f.text("terms") == "got_term\n",
            || format!("terms={:?}", f.text("terms")),
        );
        File::create(f.path("go")).unwrap();
        let expected = model_seat_outcome(
            false,
            SigtermAt::DuringBarrier,
            TaskEnd::Exit(11),
            0,
            #[cfg(debug_assertions)]
            UpBehavior::Normal,
        );
        let ExpectedSeatOutcome::CleanExit { status, .. } = expected else {
            unreachable!()
        };
        assert_eq!(f.wait_seat().code(), Some(status));
        assert_eq!(f.text("stdout"), "up\ncount=1\n");
        assert_eq!(f.exit_file().as_deref(), Some("11"));
    }

    // 3. SIGTERM while running + repeated SIGTERM + SIGINT/SIGHUP/SIGUSR1/SIGUSR2.
    {
        let f = Fixture::new("sig-running");
        f.task(&counting_task);
        let h = spawn_seat(f.command(&f.line()), true, false);
        h.expect_started(&f);
        until(|| f.text("stdout") == "up\n", || "task not up".into());
        let pid = f.seat_pid();
        send_sig(pid, libc::SIGTERM);
        until(|| f.text("terms") == "got_term\n", || "no term".into());
        for sig in [
            libc::SIGTERM,
            libc::SIGINT,
            libc::SIGHUP,
            libc::SIGUSR1,
            libc::SIGUSR2,
        ] {
            send_sig(pid, sig);
        }
        std::thread::sleep(Duration::from_millis(80));
        File::create(f.path("go")).unwrap();
        assert_eq!(f.wait_seat().code(), Some(11));
        assert_eq!(f.text("stdout"), "up\ncount=1\n");
    }

    // 4. SIGTERM during 2-second pipe drain (after task already exited) -> tether
    // does NOT die and exits cleanly once pipe closes!
    {
        let f = Fixture::new("sig-drain");
        f.task(&format!("echo hello; {GO}; exit 6"));
        let h = spawn_seat(f.command(&f.line()), true, false);
        let task_pid = h.expect_started(&f);
        until(|| f.text("stdout") == "hello\n", || "no hello".into());
        let held = hold_fd(task_pid, 1);
        File::create(f.path("go")).unwrap();
        // Wait for task process to actually exit (become zombie / reaped).
        until(
            || !PathBuf::from(format!("/proc/{task_pid}/fd/0")).exists(),
            || "task still alive".into(),
        );
        std::thread::sleep(Duration::from_millis(100));
        let pid = f.seat_pid();
        send_sig(pid, libc::SIGTERM);
        send_sig(pid, libc::SIGINT);
        std::thread::sleep(Duration::from_millis(100));
        drop(held);
        assert_eq!(f.wait_seat().code(), Some(6));
        assert_eq!(f.exit_file().as_deref(), Some("6"));
        assert_eq!(f.text("journal"), "");
    }
}

/// Task exits IMMEDIATELY before systemd barrier completes -> seat still sends
/// sync pipe, confines, reaps zombie task, drains pipes, writes exit file cleanly!
#[test]
fn task_exits_before_systemd_barrier_completes() {
    let f = Fixture::with_systemd("early-exit-barrier", false);
    f.task("echo fast; exit 13");
    let sock_path = f.path("b-sock");
    let sock = UnixDatagram::bind(&sock_path).unwrap();
    sock.set_read_timeout(Some(WAIT)).unwrap();
    let mut cmd = f.command(&f.line());
    cmd.env("SEALAB_TETHER_NOTIFY", &sock_path);
    let h = spawn_seat(cmd, true, false);

    let (m1, _) = recv_datagram(&sock).unwrap();
    assert!(m1.starts_with("MAINPID="));
    let (m2, passed) = recv_datagram(&sock).unwrap();
    assert_eq!(m2, "BARRIER=1");

    // Wait until the task has already exited (zombie) while barrier is still held!
    let task_pid: i32 = f.text("task.pid").trim().parse().unwrap();
    until(
        || {
            fs::read_to_string(format!("/proc/{task_pid}/status"))
                .map(|s| s.contains("State:\tZ"))
                .unwrap_or(true)
        },
        || "task did not exit".into(),
    );

    // Release barrier now.
    drop(passed);
    h.expect_started(&f);
    assert_eq!(f.wait_seat().code(), Some(13));
    assert_eq!(f.exit_file().as_deref(), Some("13"));
    assert_eq!(f.text("stdout"), "fast\n");
    assert_eq!(f.text("journal"), "");
}

/// Network (`up`) death matrix across EVERY phase (debug builds only, uses
/// `SEALAB_TETHER_TEST_UP`).
#[cfg(debug_assertions)]
#[test]
fn network_up_lifecycle_and_death_matrix() {
    // 1. up dies before ready (exit 0, exit 1, SIGKILL).
    for (exit_cmd, label) in [("exit 0", "e0"), ("exit 1", "e1"), ("kill -9 $$", "sig9")] {
        let f = Fixture::new(&format!("up-pre-{label}"));
        f.task("true");
        let h = spawn_seat(
            f.network_command(&format!(
                "echo '{{\"ev\":\"pre\"}}'; echo 'no network' >&2; {exit_cmd}"
            )),
            true,
            false,
        );
        verify_refused(&f, &h, "the network ended before it was ready");
        assert!(!f.path("argv").exists());
        // The words of `up` are in the tether's standard error.
        assert!(f.text("journal").starts_with("no network\n"));
        assert_eq!(f.text("facts"), "{\"ev\":\"pre\"}\n");
    }

    // 2. up dies during runtime create -> failed start with LOST.
    {
        let f = Fixture::new("up-rt-die");
        f.task("true");
        f.before("kill -9 $(cat up.pid); sleep 0.1");
        let h = spawn_seat(
            f.network_command("echo $$ > up.pid; echo ready; exec sleep 30"),
            true,
            false,
        );
        verify_refused(&f, &h, "the network of this task ended");
    }

    // 3. up dies during systemd BARRIER=1 -> sync succeeds, then hold() immediately
    // catches up's death and kills itself with SIGKILL + LOST.
    {
        let f = Fixture::with_systemd("up-barrier-die", false);
        f.task(GO);
        let sock_path = f.path("b-sock");
        let sock = UnixDatagram::bind(&sock_path).unwrap();
        sock.set_read_timeout(Some(WAIT)).unwrap();
        let mut cmd = f.network_command("echo $$ > up.pid; echo ready; exec sleep 30");
        cmd.env("SEALAB_TETHER_NOTIFY", &sock_path);
        let h = spawn_seat(cmd, true, false);

        let _ = recv_datagram(&sock).unwrap();
        let (_, barrier) = recv_datagram(&sock).unwrap();
        let up_pid: libc::pid_t = f.text("up.pid").trim().parse().unwrap();
        send_sig(up_pid, libc::SIGKILL);
        std::thread::sleep(Duration::from_millis(50));
        drop(barrier);

        h.expect_started(&f);
        let end = f.wait_seat();
        assert_eq!(end.signal(), Some(libc::SIGKILL), "end={end:?}");
        let own = f.own_lines();
        assert_eq!(own.len(), 1, "{own:?}");
        assert!(own[0].contains("the network of this task ended, so the task ends"));
        assert!(f.exit_file().is_none());
        File::create(f.path("go")).unwrap();
    }

    // 4. up dies while task runs -> drains pending streams + facts, SIGKILL + LOST.
    {
        let f = Fixture::new("up-run-die");
        f.task(&format!("echo from-task; {GO}"));
        let h = spawn_seat(
            f.network_command(
                "echo ready; echo '{\"ev\":\"1\"}'; until [ -e kill_up ]; do sleep 0.01; done; \
                 echo '{\"ev\":\"last\"}'; exit 3",
            ),
            true,
            false,
        );
        h.expect_started(&f);
        until(
            || f.text("stdout") == "from-task\n",
            || "no task stdout".into(),
        );
        File::create(f.path("kill_up")).unwrap();
        let end = f.wait_seat();
        assert_eq!(end.signal(), Some(libc::SIGKILL));
        let own = f.own_lines();
        assert_eq!(own.len(), 1, "{own:?}");
        assert!(own[0].contains("the network of this task ended, so the task ends"));
        assert!(f.exit_file().is_none());
        assert!(f.text("facts").contains("{\"ev\":\"last\"}\n"));
        File::create(f.path("go")).unwrap();
    }

    // 5. up dies AFTER task exits, DURING the 2-second task pipe drain ->
    // task already ended, so tether finishes draining task pipes & facts and exits cleanly!
    {
        let f = Fixture::new("up-die-during-drain");
        f.task(&format!("echo kept; {GO}; exit 5"));
        let h = spawn_seat(
            f.network_command(
                "echo $$ > up.pid; echo ready; until [ -e up_die ]; do sleep 0.01; done; \
                 echo '{\"ev\":\"bye\"}'; exit 3",
            ),
            true,
            false,
        );
        let task_pid = h.expect_started(&f);
        until(|| f.text("stdout") == "kept\n", || "no kept".into());
        let held = hold_fd(task_pid, 1);
        File::create(f.path("go")).unwrap();
        until(
            || !PathBuf::from(format!("/proc/{task_pid}/fd/0")).exists(),
            || "task did not exit".into(),
        );
        std::thread::sleep(Duration::from_millis(80));
        // Now kill up while task stdout pipe is still held!
        File::create(f.path("up_die")).unwrap();
        std::thread::sleep(Duration::from_millis(120));
        drop(held);
        let end = f.wait_seat();
        assert_eq!(
            end.code(),
            Some(5),
            "end={end:?} journal={}",
            f.text("journal")
        );
        assert_eq!(f.exit_file().as_deref(), Some("5"));
        assert_eq!(f.text("journal"), "");
        assert!(f.text("facts").contains("{\"ev\":\"bye\"}\n"));
    }

    // 6. up closes stdout on SIGTERM AND exits non-zero / killed -> clean task exit.
    {
        let f = Fixture::new("up-nonzero-on-stop");
        f.task("exit 4");
        let h = spawn_seat(
            f.network_command(
                "trap 'echo \"{\\\"ev\\\":\\\"end\\\"}\"; exit 3' TERM; echo ready; \
                 while [ -e task ]; do sleep 0.01; done",
            ),
            true,
            false,
        );
        h.expect_started(&f);
        assert_eq!(f.wait_seat().code(), Some(4));
        assert_eq!(f.exit_file().as_deref(), Some("4"));
        assert!(f.text("facts").contains("{\"ev\":\"end\"}\n"));
    }
}

// ============================================================================
// Tier 2: Proptest Suites (CLI, Ready Framing, Randomized Seat Scenarios)
// ============================================================================

#[derive(Debug, Clone)]
enum CliMut {
    /// Insert an extra ignored flag (`--syslog`, `--full-attach`, `--unknown`).
    IgnoredFlag(&'static str),
    /// Insert an ignored value-taking option (separate or `=value`), whose value
    /// may intentionally look like another option (`--exec-process-spec`, `-s`, `--api-version`).
    IgnoredValueOpt {
        opt: &'static str,
        val: String,
        joined: bool,
    },
    /// Enable `-s` or `--systemd-cgroup`.
    SystemdCgroup(bool),
    /// Add a `--runtime-arg` (separate or `=value`).
    RuntimeArg { val: String, joined: bool },
    /// Inject a fault: bad api-version, exec-process-spec, missing required opt, or dangling value opt.
    Fault(CliFault),
}

#[derive(Debug, Clone)]
enum CliFault {
    BadApiVersion(String),
    ExecProcessSpec { joined: bool },
    OmitRequired(usize),
    DanglingValueOpt(&'static str),
}

fn trick_value() -> impl Strategy<Value = String> {
    prop_oneof![
        Just("--exec-process-spec".to_string()),
        Just("--api-version".to_string()),
        Just("-s".to_string()),
        Just("--cid".to_string()),
        Just("val=with=eq".to_string()),
        Just("0".to_string()),
        Just("plain".to_string()),
    ]
}

fn cli_mut_strategy() -> impl Strategy<Value = CliMut> {
    prop_oneof![
        3 => prop::sample::select(&["--syslog", "--full-attach", "--sync", "--no-pivot", "--unknown-flag"][..])
            .prop_map(CliMut::IgnoredFlag),
        4 => (
            prop::sample::select(&[
                "-u", "--cuuid", "--exit-command", "--exit-command-arg",
                "--log-level", "-l", "--log-path", "-n", "--name", "--runtime-opt",
                "-T", "--timeout", "--persist-dir",
            ][..]),
            trick_value(),
            any::<bool>(),
        ).prop_map(|(opt, val, joined)| CliMut::IgnoredValueOpt {
            opt,
            val,
            joined: joined && opt.starts_with("--"),
        }),
        2 => any::<bool>().prop_map(CliMut::SystemdCgroup),
        3 => (
            prop_oneof![Just("--root".to_string()), Just("/r=1".to_string()), Just("--debug".to_string())],
            any::<bool>(),
        ).prop_map(|(val, joined)| CliMut::RuntimeArg { val, joined }),
        2 => prop_oneof![
            Just(CliFault::BadApiVersion("2".into())),
            Just(CliFault::BadApiVersion("0".into())),
            Just(CliFault::BadApiVersion("".into())),
            any::<bool>().prop_map(|joined| CliFault::ExecProcessSpec { joined }),
            (0usize..6).prop_map(CliFault::OmitRequired),
            prop::sample::select(&["--exit-dir", "-c", "--runtime-arg", "--log-level"][..])
                .prop_map(CliFault::DanglingValueOpt),
        ].prop_map(CliMut::Fault),
    ]
}

proptest! {
    #![proptest_config(ProptestConfig {
        cases: 40,
        failure_persistence: None,
        .. ProptestConfig::default()
    })]

    /// Proptest verifying `seat` CLI parsing against `model_parse_seat_cli`
    /// across randomized option permutations, `=`-joined forms, trick values,
    /// and injected faults.
    #[test]
    fn prop_seat_cli_refines_model(
        muts in prop::collection::vec(cli_mut_strategy(), 1..=6),
        use_long_joined in [any::<bool>(); 6],
    ) {
        let f = Fixture::new("pcli");
        f.task("sleep 0.05");
        let p = |name: &str| f.path(name).to_str().unwrap().to_string();

        let required = [
            ("-c", "--cid", ID.to_string()),
            ("-r", "--runtime", RUNTIME.to_string()),
            ("-b", "--bundle", p("bundle")),
            ("-p", "--container-pidfile", p("task.pid")),
            ("--exit-dir", "--exit-dir", p("exits")),
            ("-P", "--conmon-pidfile", p("seat.pid")),
        ];

        let mut omitted = [false; 6];
        let mut bad_api: Option<String> = None;
        let mut dangling: Option<&'static str> = None;

        let mut extra_tokens: Vec<String> = Vec::new();
        for m in &muts {
            match m {
                CliMut::IgnoredFlag(fl) => extra_tokens.push((*fl).to_string()),
                CliMut::IgnoredValueOpt { opt, val, joined } => {
                    if *joined {
                        extra_tokens.push(format!("{opt}={val}"));
                    } else {
                        extra_tokens.push((*opt).to_string());
                        extra_tokens.push(val.clone());
                    }
                }
                CliMut::SystemdCgroup(long) => {
                    extra_tokens.push(if *long { "--systemd-cgroup" } else { "-s" }.into());
                }
                CliMut::RuntimeArg { val, joined } => {
                    if *joined {
                        extra_tokens.push(format!("--runtime-arg={val}"));
                    } else {
                        extra_tokens.push("--runtime-arg".into());
                        extra_tokens.push(val.clone());
                    }
                }
                CliMut::Fault(fault) => match fault {
                    CliFault::BadApiVersion(v) => bad_api = Some(v.clone()),
                    CliFault::ExecProcessSpec { joined } => {
                        if *joined {
                            extra_tokens.push("--exec-process-spec=spec.json".into());
                        } else {
                            extra_tokens.push("--exec-process-spec".into());
                            extra_tokens.push("spec.json".into());
                        }
                    }
                    CliFault::OmitRequired(idx) => omitted[*idx] = true,
                    CliFault::DanglingValueOpt(opt) => dangling = Some(opt),
                },
            }
        }

        let mut args = vec!["--api-version".to_string(), bad_api.unwrap_or_else(|| "1".into())];
        for (i, (short, long, val)) in required.iter().enumerate() {
            if omitted[i] {
                continue;
            }
            if use_long_joined[i] {
                args.push(format!("{long}={val}"));
            } else {
                args.push((*short).to_string());
                args.push(val.clone());
            }
        }
        args.extend(extra_tokens);
        if let Some(opt) = dangling {
            args.push(opt.to_string());
        }

        let expected = model_parse_seat_cli(&args);
        let h = spawn_seat(f.command(&args), true, false);

        match expected {
            Err(_) => {
                prop_assert_eq!(h.first.code(), Some(2), "args={:?} journal={}", args, f.text("journal"));
                let own = f.own_lines();
                prop_assert_eq!(own.len(), 1, "args={:?} journal={}", args, f.text("journal"));
                prop_assert!(!f.path("seat.pid").exists());
                prop_assert!(!f.path("argv").exists());
            }
            Ok(parsed) => {
                prop_assert_eq!(h.first.code(), Some(0), "args={:?} journal={}", args, f.text("journal"));
                h.expect_started(&f);
                let actual_exit = f.wait_seat();
                prop_assert_eq!(actual_exit.code(), Some(0));
                let got_argv: Vec<String> = f.text("argv").lines().map(String::from).collect();
                prop_assert_eq!(got_argv, parsed.expected_runtime_argv());
            }
        }
    }

    /// Proptest over randomized seat lifecycle scenarios (exit codes, signals,
    /// abstract vs path notify socket, SIGTERM injection, external stderr writer,
    /// orphan grandchildren, an attached task) checked against
    /// `model_seat_outcome`. The client of an attached task gets each byte of the
    /// task, none of another writer, and then the status.
    #[test]
    fn prop_seat_lifecycle_refines_model(
        exit_code in prop_oneof![Just(0i32), Just(1), Just(7), Just(125), 0i32..=200],
        by_signal in prop_oneof![Just(None), Just(Some(libc::SIGHUP)), Just(Some(libc::SIGKILL))],
        use_abstract_notify in any::<bool>(),
        inject_sigterm in any::<bool>(),
        with_orphan in any::<bool>(),
        ext_stderr_len in prop_oneof![Just(0usize), 1usize..=80_000],
        attached in any::<bool>(),
    ) {
        let f = Fixture::with_systemd("plife", !use_abstract_notify);
        let mut cmd = f.command(&f.line());
        // The delivery waits at the socket before the tether starts.
        let delivered = attached.then(|| {
            let bound = Bound::new(f.path("task.sock"), &mut cmd);
            let delivery = bound.deliver(&connect_record("task", "/Run", b""));
            (bound, delivery)
        });

        let _abstract_guard = if use_abstract_notify {
            let name = format!("sealab-mseat-{}-{}", std::process::id(), SEQ.fetch_add(1, Ordering::Relaxed));
            let addr = SocketAddr::from_abstract_name(&name).unwrap();
            let sock = UnixDatagram::bind_addr(&addr).unwrap();
            sock.set_read_timeout(Some(WAIT)).unwrap();
            std::thread::spawn(move || {
                while recv_datagram(&sock).is_some() {}
            });
            cmd.env("SEALAB_TETHER_NOTIFY", format!("@{name}"));
            Some(name)
        } else {
            None
        };

        if ext_stderr_len > 0 {
            fs::write(f.path("stderr"), bytes(ext_stderr_len, 55)).unwrap();
        }

        let task_end = match by_signal {
            Some(sig) => TaskEnd::Signal(sig),
            None => TaskEnd::Exit(exit_code),
        };
        let finish = match task_end {
            TaskEnd::Exit(n) => format!("exit {n}"),
            TaskEnd::Signal(s) => format!("kill -{s} $$"),
        };
        let orphan_cmd = if with_orphan { "(exit 3) & " } else { "" };
        if inject_sigterm {
            f.task(&format!(
                "{orphan_cmd}n=0; trap 'n=$((n+1)); echo term > got_term' TERM; echo up; {GO}; echo got=$n; {finish}"
            ));
        } else {
            f.task(&format!("{orphan_cmd}echo out; echo err >&2; {finish}"));
        }

        let sigterm_at = if inject_sigterm {
            SigtermAt::WhileRunning { extra_signals: true }
        } else {
            SigtermAt::None
        };
        let expected = model_seat_outcome(
            false,
            sigterm_at,
            task_end,
            0,
            #[cfg(debug_assertions)]
            UpBehavior::Normal,
        );

        let h = spawn_seat(cmd, true, false);
        let reader = delivered.map(|(_bound, (delivery, stream))| {
            delivery.accepted();
            delivery.switched();
            client(stream)
        });
        h.expect_started(&f);

        if inject_sigterm {
            until(|| f.text("stdout").contains("up\n"), || "task not up".into());
            let pid = f.seat_pid();
            send_sig(pid, libc::SIGTERM);
            until(|| f.path("got_term").exists(), || "no term".into());
            send_sig(pid, libc::SIGTERM);
            send_sig(pid, libc::SIGHUP);
            File::create(f.path("go")).unwrap();
        }

        let ExpectedSeatOutcome::CleanExit { status, task_got_sigterm } = expected else {
            unreachable!();
        };
        let actual = f.wait_seat();
        prop_assert_eq!(actual.code(), Some(status), "journal={}", f.text("journal"));
        prop_assert_eq!(f.exit_file(), Some(status.to_string()));
        prop_assert_eq!(f.text("journal"), "");
        if inject_sigterm && by_signal.is_none() {
            prop_assert!(
                f.text("stdout").contains(&format!("got={}\n", task_got_sigterm.unwrap())),
                "stdout={:?}",
                f.text("stdout")
            );
        }
        // Verify stderr size includes external bytes + task bytes.
        let expected_stderr_len = ext_stderr_len + if inject_sigterm { 0 } else { 4 };
        prop_assert_eq!(fs::metadata(f.path("stderr")).unwrap().len() as usize, expected_stderr_len);
        if let Some(reader) = reader {
            let (streams, ended, told) = reader.join().unwrap();
            let state = match () {
                () if inject_sigterm => "stopped",
                () if status == 0 => "exited",
                () => "failed",
            };
            prop_assert_eq!(told, Some(serde_json::json!({ "state": state, "exit_code": status })));
            prop_assert_eq!(ended, [true, true]);
            prop_assert_eq!(String::from_utf8_lossy(&streams[0]), f.text("stdout"));
            let stderr: &[u8] = if inject_sigterm { b"" } else { b"err\n" };
            prop_assert_eq!(streams[1].as_slice(), stderr);
        }
    }
}

// Proptest over `Ready` line framing through the real seat (debug builds only):
// arbitrary lines and chunk splits around `"ready\n"`, `"ready\r\n"`, `"xready\n"`,
// `"readyx\n"`, `"ready"` without newline.
#[cfg(debug_assertions)]
proptest! {
    #![proptest_config(ProptestConfig {
        cases: 24,
        failure_persistence: None,
        .. ProptestConfig::default()
    })]

    #[test]
    fn prop_up_ready_line_framing_refines_model(
        lines in prop::collection::vec(
            prop_oneof![
                Just("{\"ev\":\"open\"}\n".to_string()),
                Just("ready\n".to_string()),
                Just("ready\r\n".to_string()),
                Just("not ready\n".to_string()),
                Just("readyx\n".to_string()),
                Just("xready\n".to_string()),
                Just("ready".to_string()),
            ],
            1..=5
        ),
        split_ready in any::<bool>(),
    ) {
        let joined: String = lines.concat();
        // Reference oracle: `ready\n` appears as a complete line (either at start
        // of stream or immediately after `\n`).
        let has_ready_line = joined == "ready\n"
            || joined.starts_with("ready\n")
            || joined.contains("\nready\n");

        let f = Fixture::new("pready");
        f.task("sleep 0.05");
        let payload_path = f.path("up_payload");
        fs::write(&payload_path, &joined).unwrap();

        let script = if has_ready_line {
            if split_ready {
                // Emit byte-by-byte / small chunks with dd to force cross-read boundaries.
                format!(
                    "dd if='{}' bs=2 status=none; exec sleep 30",
                    payload_path.display()
                )
            } else {
                format!("cat '{}'; exec sleep 30", payload_path.display())
            }
        } else {
            format!("cat '{}'; exit 0", payload_path.display())
        };

        let h = spawn_seat(f.network_command(&script), true, false);
        if has_ready_line {
            h.expect_started(&f);
            prop_assert_eq!(f.wait_seat().code(), Some(0));
            prop_assert_eq!(f.text("facts"), joined);
        } else {
            verify_refused(&f, &h, "the network ended before it was ready");
            prop_assert!(!f.path("argv").exists());
            prop_assert_eq!(f.text("facts"), joined);
        }
    }
}

/// `_OCI_STARTPIPE` and `_OCI_SYNCPIPE` pointing to the same open
/// descriptor must be refused with exit 2 and one `sealab: ` line instead of
/// constructing two `OwnedFd` handles for one descriptor and aborting on
/// double-close.
#[test]
fn duplicate_oci_start_and_sync_pipe_refused_with_exit_2() {
    let f = Fixture::new("dup-oci-pipe");
    f.task("true");
    let (r, mut w) = io::pipe().unwrap();
    let fd = r.as_raw_fd();
    let mut cmd = f.command(&f.line());
    cmd.env("_OCI_STARTPIPE", fd.to_string())
        .env("_OCI_SYNCPIPE", fd.to_string());
    // SAFETY: fcntl is async-signal-safe.
    unsafe {
        cmd.pre_exec(move || {
            if libc::fcntl(fd, libc::F_SETFD, 0) < 0 {
                return Err(io::Error::last_os_error());
            }
            Ok(())
        });
    }
    let mut child = cmd.spawn().unwrap();
    drop(r);
    let _ = w.write_all(b"\0");
    drop(w);
    let status = child.wait().unwrap();
    assert_eq!(
        status.code(),
        Some(2),
        "expected usage exit 2 for duplicate pipe fd, got {status:?}; journal={}",
        f.text("journal")
    );
    let own = f.own_lines();
    assert_eq!(own.len(), 1, "expected 1 sealab line, got {own:?}");
    assert!(
        !f.path("seat.pid").exists(),
        "seat forked despite duplicate pipe fd"
    );
    assert!(
        !f.path("argv").exists(),
        "runtime ran despite duplicate pipe fd"
    );
}

/// If `up` closes its standard output without printing `ready\n`
/// while staying alive, `start_network` must fail the start promptly, write
/// `{"data": -1, ...}` to the sync pipe, send SIGTERM to `up`, and exit 1
/// rather than hanging forever.
#[cfg(debug_assertions)]
#[test]
fn up_closing_stdout_without_ready_fails_start_and_stops_up() {
    let f = Fixture::new("up-eof-no-ready");
    f.task("true");
    let up = "echo $$ > up.pid; trap ': > up_stopped; exit 0' TERM; echo 'half'; exec 1>&-; while [ -e task ]; do sleep 0.05; done";
    let h = spawn_seat(f.network_command(up), true, false);
    assert_eq!(h.first.code(), Some(0));

    let msg = h.sync.recv_timeout(Duration::from_secs(2));
    if msg.is_err() {
        // Clean up the hung seat and `up` before failing the test.
        for pidfile in ["seat.pid", "up.pid"] {
            if let Ok(pid_s) = fs::read_to_string(f.path(pidfile)) {
                if let Ok(pid) = pid_s.trim().parse::<libc::pid_t>() {
                    // SAFETY: kill takes integers alone.
                    unsafe { libc::kill(pid, libc::SIGKILL) };
                }
            }
        }
        panic!(
            "seat hung waiting for ready after up closed stdout; journal={}",
            f.text("journal")
        );
    }
    let line = msg.unwrap();
    let v: serde_json::Value = serde_json::from_str(&line).unwrap();
    assert_eq!(v["data"], -1, "expected failed start on sync pipe: {line}");
    let end = f.wait_seat();
    assert_eq!(end.code(), Some(1), "journal={}", f.text("journal"));
    let own = f.own_lines();
    assert_eq!(own.len(), 1, "{own:?}");
    until(
        || f.path("up_stopped").exists(),
        || "up did not receive SIGTERM on failed start".into(),
    );
    assert!(
        !f.path("argv").exists(),
        "runtime must not run when up never reached ready"
    );
    assert_eq!(f.text("facts"), "half\n");
}

/// `seat::begin` must block signals before writing its PID to
/// `--conmon-pidfile`. A caller that signals the PID as soon as it is
/// published must not kill the seat by default SIGTERM disposition; the seat
/// must survive start and deliver SIGTERM to the task.
#[test]
fn sigterm_immediately_on_conmon_pidfile_does_not_kill_seat() {
    for attempt in 0..30 {
        let f = Fixture::new(&format!("pidfile-sigterm-{attempt}"));
        f.task("trap ': > stopped; exit 0' TERM; until [ -e go ] || [ ! -e task ]; do sleep 0.01; done");

        let fifo = f.path("seat.pid");
        assert!(Command::new("mkfifo")
            .arg(&fifo)
            .status()
            .unwrap()
            .success());

        // SAFETY: prctl takes integers alone.
        assert_eq!(
            unsafe { libc::prctl(libc::PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) },
            0
        );
        let (start_r, mut start_w) = io::pipe().unwrap();
        let (sync_r, sync_w) = io::pipe().unwrap();
        let fds = [start_r.as_raw_fd(), sync_w.as_raw_fd()];
        let mut cmd = f.command(&f.line());
        cmd.env("_OCI_STARTPIPE", fds[0].to_string())
            .env("_OCI_SYNCPIPE", fds[1].to_string());
        // SAFETY: fcntl is async-signal-safe.
        unsafe {
            cmd.pre_exec(move || {
                for fd in fds {
                    if libc::fcntl(fd, libc::F_SETFD, 0) < 0 {
                        return Err(io::Error::last_os_error());
                    }
                }
                Ok(())
            });
        }
        let mut first = cmd.spawn().unwrap();
        drop((start_r, sync_w));
        start_w.write_all(b"\0").unwrap();
        drop(start_w);

        // Read the PID the instant `seat` writes it to the FIFO and send SIGTERM immediately.
        let mut reader = File::open(&fifo).unwrap();
        let mut buf = [0u8; 32];
        let n = reader.read(&mut buf).unwrap();
        let pid: libc::pid_t = std::str::from_utf8(&buf[..n])
            .unwrap()
            .trim()
            .parse()
            .unwrap();
        send_sig(pid, libc::SIGTERM);
        drop(reader);

        assert_eq!(first.wait().unwrap().code(), Some(0));
        let mut sync_line = String::new();
        let _ = BufReader::new(sync_r).read_line(&mut sync_line);
        let end = wait_pid(pid, &f.dir.0);
        assert!(
            end.signal().is_none() && (end.code() == Some(0) || end.code() == Some(143)),
            "attempt {attempt}: seat was killed by SIGTERM after publishing pidfile (status={end:?}, sync={sync_line:?}, journal={})",
            f.text("journal")
        );
        assert!(
            sync_line.contains("\"data\":") && !sync_line.contains("\"data\":-1"),
            "attempt {attempt}: seat did not complete start after SIGTERM (sync={sync_line:?}, journal={})",
            f.text("journal")
        );
    }
}
