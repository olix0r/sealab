//! Reference models, bounded-exhaustive grids, and stateful property tests for
//! the two stream files of the seat (`stdout` keep-first and `stderr`
//! keep-last), including write failures, `fallocate` failures, a file that an
//! earlier start left, and concurrent external writers.

#[allow(dead_code)]
mod common;

use common::{bytes, first_data};
use proptest::prelude::*;
use std::fs::{self, File, OpenOptions};
use std::io::{BufRead, BufReader, Read, Write};
use std::os::fd::{AsRawFd, FromRawFd};
use std::os::unix::fs::{MetadataExt, OpenOptionsExt};
use std::os::unix::net::UnixDatagram;
use std::os::unix::process::{CommandExt, ExitStatusExt};
use std::path::{Path, PathBuf};
use std::process::{ChildStderr, Command, ExitStatus, Stdio};
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{Duration, Instant};

const BIN: &str = env!("CARGO_BIN_EXE_sealab-tether");
const FREE_MIN: u64 = 64 * 1024;
const WAIT: Duration = Duration::from_secs(20);
const RUNTIME: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/tests/common/runtime.sh");

static SEQ: AtomicU64 = AtomicU64::new(0);

/// Isolated per-trial temporary directory.
struct TrialDir(PathBuf);

impl TrialDir {
    fn new(tag: &str) -> Self {
        let id = SEQ.fetch_add(1, Ordering::Relaxed);
        let path = std::env::temp_dir().join(format!(
            "sealab-tether-mstreams-{}-{tag}-{id}",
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

fn first_hole(file: &Path) -> u64 {
    let file = File::open(file).unwrap();
    // SAFETY: lseek takes no pointer.
    let at = unsafe { libc::lseek(file.as_raw_fd(), 0, libc::SEEK_HOLE) };
    u64::try_from(at).unwrap()
}

/// Installs a seccomp filter that returns `errno` for `syscall_nr`.
fn fail_syscall(command: &mut Command, syscall_nr: i64, errno: i32) {
    let insn = |code: u32, jf, k| libc::sock_filter {
        code: code as u16,
        jt: 0,
        jf,
        k,
    };
    let mut filter = [
        insn(libc::BPF_LD | libc::BPF_W | libc::BPF_ABS, 0, 0),
        insn(
            libc::BPF_JMP | libc::BPF_JEQ | libc::BPF_K,
            1,
            syscall_nr as u32,
        ),
        insn(
            libc::BPF_RET | libc::BPF_K,
            0,
            libc::SECCOMP_RET_ERRNO | errno as u32,
        ),
        insn(libc::BPF_RET | libc::BPF_K, 0, libc::SECCOMP_RET_ALLOW),
    ];
    // SAFETY: prctl is async-signal-safe and `filter` lives inside the closure.
    unsafe {
        command.pre_exec(move || {
            let program = libc::sock_fprog {
                len: filter.len() as u16,
                filter: filter.as_mut_ptr(),
            };
            if libc::prctl(libc::PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != 0
                || libc::prctl(libc::PR_SET_SECCOMP, libc::SECCOMP_MODE_FILTER, &program) != 0
            {
                return Err(std::io::Error::last_os_error());
            }
            Ok(())
        });
    }
}

/// Sets soft `RLIMIT_FSIZE` in the child before exec, and keeps the hard one, so
/// that the runtime can raise its own limit to write its files while
/// `sealab-tether` stays under `limit`.
fn with_fsize_limit(command: &mut Command, limit: u64) {
    // SAFETY: getrlimit/setrlimit are async-signal-safe.
    unsafe {
        command.pre_exec(move || {
            let mut rlim = libc::rlimit {
                rlim_cur: 0,
                rlim_max: 0,
            };
            if libc::getrlimit(libc::RLIMIT_FSIZE, &mut rlim) != 0 {
                return Err(std::io::Error::last_os_error());
            }
            rlim.rlim_cur = limit.min(rlim.rlim_max);
            if libc::setrlimit(libc::RLIMIT_FSIZE, &rlim) != 0 {
                return Err(std::io::Error::last_os_error());
            }
            Ok(())
        });
    }
}

// ============================================================================
// Reference Model 1: Stdout (Head — keep first bytes, then count via sparse size)
// ============================================================================

#[derive(Debug, Clone)]
struct StdoutModel {
    kept_bound: u64,
    block: u64,
    kept: Vec<u8>,
    logical_size: u64,
    written_size: u64,
    failed: bool,
    warnings: usize,
    fsize_limit: Option<u64>,
}

impl StdoutModel {
    fn new(keep: u64, block: u64, fsize_limit: Option<u64>) -> Self {
        Self {
            kept_bound: keep.next_multiple_of(block),
            block,
            kept: Vec::new(),
            logical_size: 0,
            written_size: 0,
            failed: false,
            warnings: 0,
            fsize_limit,
        }
    }

    fn write_chunk(&mut self, chunk: &[u8]) {
        let room = self.kept_bound.saturating_sub(self.logical_size);
        let prev_size = self.logical_size;
        self.logical_size += chunk.len() as u64;
        let to_keep = &chunk[..chunk.len().min(room as usize)];

        if !self.failed && !to_keep.is_empty() {
            if let Some(limit) = self.fsize_limit {
                let avail = limit.saturating_sub(self.written_size) as usize;
                if to_keep.len() > avail {
                    // Kernel performs a partial write up to RLIMIT_FSIZE, then EFBIG.
                    self.kept.extend_from_slice(&to_keep[..avail]);
                    self.written_size += avail as u64;
                    self.failed = true;
                    self.warnings = 1;
                    return;
                }
            }
            self.kept.extend_from_slice(to_keep);
            self.written_size += to_keep.len() as u64;
        }

        if !self.failed && self.logical_size > self.kept_bound {
            if let Some(limit) = self.fsize_limit {
                if self.logical_size > limit {
                    // ftruncate fails with EFBIG; warning emitted once, written_size stays at
                    // previous successful size.
                    let _ = prev_size;
                    self.warnings = 1;
                    return;
                }
            }
            self.written_size = self.logical_size;
        }
    }

    fn verify(&self, file: &Path, tether_stderr: &str) {
        let meta = fs::metadata(file).unwrap();
        let data = fs::read(file).unwrap();

        assert_eq!(
            tether_stderr.lines().count(),
            self.warnings,
            "unexpected warning count: {tether_stderr:?}"
        );
        assert_eq!(
            meta.len(),
            self.written_size,
            "file size mismatch (bound={}, logical={}, failed={})",
            self.kept_bound,
            self.logical_size,
            self.failed
        );
        assert_eq!(data.len() as u64, self.written_size);

        // Kept prefix must match byte-for-byte.
        assert_eq!(
            &data[..self.kept.len()],
            self.kept.as_slice(),
            "kept prefix differs"
        );

        // Everything past kept bytes must be zero (sparse hole).
        assert!(
            data[self.kept.len()..].iter().all(|&b| b == 0),
            "non-zero bytes past kept prefix"
        );

        // When no write failed and total exceeded kept_bound (and resize succeeded),
        // SEEK_DATA / SEEK_HOLE and block usage must hold.
        if !self.failed && self.written_size > self.kept_bound {
            assert_eq!(first_data(file), 0, "SEEK_DATA should be 0");
            assert_eq!(
                first_hole(file),
                self.kept_bound,
                "SEEK_HOLE should equal kept_bound"
            );
            assert!(
                meta.blocks() * 512 <= self.kept_bound + self.block,
                "too many allocated blocks: {} * 512 > {} + {}",
                meta.blocks(),
                self.kept_bound,
                self.block
            );
        }
    }
}

// ============================================================================
// Reference Model 2: Tail (the file of standard error)
// ============================================================================

#[derive(Debug, Clone)]
struct TailModel {
    keep: u64,
    block: u64,
    /// Full logical stream of successfully appended bytes (including preexisting
    /// and external writers).
    stream: Vec<u8>,
    /// True if `fallocate(PUNCH_HOLE)` is failing on the filesystem.
    free_failing: bool,
    /// Offset below which data has already been freed (hole).
    freed: u64,
}

impl TailModel {
    fn new(keep: u64, block: u64, free_failing: bool) -> Self {
        Self {
            keep,
            block,
            stream: Vec::new(),
            free_failing,
            freed: 0,
        }
    }

    fn append_external(&mut self, bytes: &[u8]) {
        self.stream.extend_from_slice(bytes);
    }

    fn verify_normal(&self, file: &Path) {
        assert!(!self.free_failing);
        let meta = fs::metadata(file).unwrap();
        let content = fs::read(file).unwrap();
        let total = self.stream.len() as u64;

        // File size counts every byte taken (never truncated).
        assert_eq!(meta.len(), total, "tail file size mismatch");
        assert_eq!(content.len() as u64, total);

        // Last min(keep, total) bytes match the exact suffix of the stream.
        let kept_len = (self.keep as usize).min(self.stream.len());
        let start = self.stream.len() - kept_len;
        assert_eq!(
            &content[start..],
            &self.stream[start..],
            "last {kept_len} bytes differ"
        );

        // Hole-punching invariants.
        if total > 0 {
            let cut = total.saturating_sub(self.keep);
            let first = first_data(file);
            assert_eq!(first % self.block, 0, "SEEK_DATA {first} not block-aligned");
            assert!(first <= cut, "SEEK_DATA {first} is past cut {cut}");
            assert!(
                first + FREE_MIN + self.block >= cut,
                "SEEK_DATA {first} too far below cut {cut} (block={})",
                self.block
            );
            assert!(
                meta.blocks() * 512 <= self.keep + FREE_MIN + self.block,
                "allocated bytes {} > keep {} + 64KiB + block {}",
                meta.blocks() * 512,
                self.keep,
                self.block
            );
        }
    }

    fn verify_free_failing(&self, file: &Path, tether_stderr: &str) {
        assert!(self.free_failing);
        let meta = fs::metadata(file).unwrap();
        let total_input = self.stream.len() as u64;
        let would_trigger_free = total_input.saturating_sub(self.keep) / self.block * self.block
            >= self.freed + FREE_MIN;

        if would_trigger_free {
            assert_eq!(
                tether_stderr.lines().count(),
                1,
                "expected 1 free-failure warning, got: {tether_stderr:?}"
            );
            assert!(
                tether_stderr.contains("cannot free blocks"),
                "unexpected warning text: {tether_stderr:?}"
            );
            let data = meta.len().saturating_sub(self.freed);
            let upper = (2 * self.keep).max(self.keep + 128 * 1024 + self.block);
            assert!(
                data <= upper,
                "data {data} exceeded bound {upper} (keep={}, block={})",
                self.keep,
                self.block
            );
        } else {
            assert_eq!(
                tether_stderr, "",
                "unexpected warning before free threshold"
            );
            assert_eq!(meta.len(), total_input);
        }

        // Every byte that WAS written must be a prefix of the stream (for single-run).
        let content = fs::read(file).unwrap();
        let len = content.len();
        assert_eq!(
            &content[self.freed as usize..len],
            &self.stream[self.freed as usize..len],
            "written prefix before free-cap differs"
        );
    }
}

// ============================================================================
// Process execution helpers
// ============================================================================

/// What a seat of one test runs with.
#[derive(Default)]
struct Opts {
    stdout_keep: u64,
    stderr_keep: u64,
    /// The soft `RLIMIT_FSIZE` of the tether.
    fsize_limit: Option<u64>,
    /// `fallocate` gives `EOPNOTSUPP`.
    deny_free: bool,
    /// The size that the file of standard output has after each chunk. The
    /// task waits for it before it writes on.
    stdout_sizes: Vec<u64>,
}

/// A seat whose start has succeeded.
struct Seat {
    pid: libc::pid_t,
    /// The words of the tether: its own standard error.
    journal: ChildStderr,
    systemd: std::thread::JoinHandle<()>,
}

/// The end of a seat whose result a failed write cut: `SIGKILL`, and this as
/// its last line.
const CUT: (i32, &str) = (
    -libc::SIGKILL,
    "sealab: the result is cut: a write of it failed\n",
);

impl Seat {
    /// The status of the seat, or its signal below zero, and what it said.
    fn end(mut self) -> (i32, String) {
        let deadline = Instant::now() + WAIT;
        let status = loop {
            let mut raw = 0;
            // SAFETY: waitpid writes an int.
            let got = unsafe { libc::waitpid(self.pid, &mut raw, libc::WNOHANG) };
            assert!(got >= 0);
            if got == self.pid {
                break ExitStatus::from_raw(raw);
            }
            assert!(Instant::now() < deadline, "seat timed out");
            std::thread::sleep(Duration::from_millis(5));
        };
        let _ = self.systemd.join();
        let mut said = String::new();
        self.journal.read_to_string(&mut said).unwrap();
        let code = status.code().or(status.signal().map(|signal| -signal));
        (code.unwrap_or_else(|| panic!("{status}: {said}")), said)
    }
}

/// Starts `sealab-tether` in the seat, whose task is `script`, with these two
/// files of the streams.
fn start_seat(dir: &TrialDir, opts: &Opts, stdout: &Path, stderr: &Path, script: &str) -> Seat {
    static STARTS: AtomicU64 = AtomicU64::new(0);
    let notify_path = dir.join(&format!(
        "notify.{}",
        STARTS.fetch_add(1, Ordering::Relaxed)
    ));
    let exits_dir = dir.join("exits");
    fs::create_dir_all(&exits_dir).unwrap();
    fs::write(dir.join("task"), script).unwrap();

    // Minimal systemd stub that accepts MAINPID+READY and closes BARRIER fd.
    let sock = UnixDatagram::bind(&notify_path).unwrap();
    let systemd = std::thread::spawn(move || {
        for _ in 0..2 {
            let mut buf = [0u8; 256];
            let mut cmsg = [0u64; 16];
            let mut iov = libc::iovec {
                iov_base: buf.as_mut_ptr().cast(),
                iov_len: buf.len(),
            };
            // SAFETY: msghdr is zero-initializable.
            let mut msg: libc::msghdr = unsafe { std::mem::zeroed() };
            msg.msg_iov = &mut iov;
            msg.msg_iovlen = 1;
            msg.msg_control = cmsg.as_mut_ptr().cast();
            msg.msg_controllen = std::mem::size_of_val(&cmsg) as _;
            // SAFETY: pointers in msg outlive recvmsg.
            let n = unsafe { libc::recvmsg(sock.as_raw_fd(), &mut msg, libc::MSG_CMSG_CLOEXEC) };
            if n < 0 {
                break;
            }
            // SAFETY: walk kernel-written cmsg headers and close any passed fds.
            unsafe {
                let mut hdr = libc::CMSG_FIRSTHDR(&msg);
                while !hdr.is_null() {
                    if (*hdr).cmsg_type == libc::SCM_RIGHTS {
                        let data = libc::CMSG_DATA(hdr).cast::<libc::c_int>();
                        let size = (*hdr).cmsg_len as usize - libc::CMSG_LEN(0) as usize;
                        for at in 0..size / std::mem::size_of::<libc::c_int>() {
                            let fd = data.add(at).read_unaligned();
                            drop(std::os::fd::OwnedFd::from_raw_fd(fd));
                        }
                    }
                    hdr = libc::CMSG_NXTHDR(&msg, hdr);
                }
            }
        }
    });

    // Become subreaper so we can waitpid on the forked seat process.
    // SAFETY: prctl takes integers alone.
    assert_eq!(
        unsafe { libc::prctl(libc::PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) },
        0
    );

    let (start_r, mut start_w) = std::io::pipe().unwrap();
    let (sync_r, sync_w) = std::io::pipe().unwrap();
    let fds = [start_r.as_raw_fd(), sync_w.as_raw_fd()];

    let mut cmd = Command::new(BIN);
    cmd.args(["--api-version", "1", "-c", "cid0"]);
    if opts.fsize_limit.is_some() {
        // The runtime raises its limit, for the files that it writes.
        let raise = format!("ulimit -f unlimited; exec sh '{RUNTIME}' \"$0\" \"$@\"");
        cmd.args([
            "-r",
            "/bin/sh",
            "--runtime-arg",
            "-c",
            "--runtime-arg",
            &raise,
        ]);
    } else {
        cmd.args(["-r", RUNTIME]);
    }
    cmd.arg("-b")
        .arg(dir.join("bundle"))
        .arg("-p")
        .arg(dir.join("task.pid"))
        .arg("--exit-dir")
        .arg(&exits_dir)
        .arg("--conmon-pidfile")
        .arg(dir.join("seat.pid"))
        .current_dir(&dir.0)
        .env("_OCI_STARTPIPE", fds[0].to_string())
        .env("_OCI_SYNCPIPE", fds[1].to_string())
        .env("SEALAB_TETHER_STDOUT", stdout)
        .env("SEALAB_TETHER_STDOUT_KEEP", opts.stdout_keep.to_string())
        .env("SEALAB_TETHER_STDERR", stderr)
        .env("SEALAB_TETHER_STDERR_KEEP", opts.stderr_keep.to_string())
        .env("SEALAB_TETHER_NOTIFY", &notify_path)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::piped());
    // SAFETY: fcntl is async-signal-safe.
    unsafe {
        cmd.pre_exec(move || {
            for fd in fds {
                if libc::fcntl(fd, libc::F_SETFD, 0) < 0 {
                    return Err(std::io::Error::last_os_error());
                }
            }
            Ok(())
        });
    }
    if opts.deny_free {
        fail_syscall(&mut cmd, libc::SYS_fallocate, libc::EOPNOTSUPP);
    }
    if let Some(limit) = opts.fsize_limit {
        with_fsize_limit(&mut cmd, limit);
    }

    let mut first = cmd.spawn().unwrap();
    drop((start_r, sync_w));
    start_w.write_all(b"\0").unwrap();
    assert_eq!(first.wait().unwrap().code(), Some(0));
    let journal = first.stderr.take().unwrap();

    let mut line = String::new();
    BufReader::new(sync_r).read_line(&mut line).unwrap();
    let msg: serde_json::Value = serde_json::from_str(&line).unwrap();
    assert!(
        msg["data"].as_i64().is_some_and(|pid| pid > 0),
        "seat failed: {msg}"
    );

    let pid = fs::read_to_string(dir.join("seat.pid"))
        .unwrap()
        .trim()
        .parse()
        .unwrap();
    Seat {
        pid,
        journal,
        systemd,
    }
}

/// A line of a script that waits until `file` holds `size` bytes.
///
/// A write of the task returns before the seat reads the bytes from the pipe,
/// and the seat reads them in parts of any length. A task that must know that
/// the seat has taken its bytes asks the file.
fn wait_for_size(file: &str, size: u64) -> String {
    format!("until [ $(wc -c < {file}) -ge {size} ]; do sleep 0.01; done\n")
}

/// Runs a seat whose task writes `stdout_chunks` and `stderr_chunks`, and then
/// another writer appends `external` to the file of standard error, after the
/// seat has appended the task's bytes. The two files of the streams are those
/// of `dir`, with what they hold.
fn run_seat_streams(
    dir: &TrialDir,
    opts: &Opts,
    stdout_chunks: &[Vec<u8>],
    stderr_chunks: &[Vec<u8>],
    external: &[u8],
) -> (i32, String) {
    let stdout = dir.join("stdout");
    let stderr = dir.join("stderr");
    for file in [&stdout, &stderr] {
        OpenOptions::new()
            .create(true)
            .append(true)
            .open(file)
            .unwrap();
    }
    // Write chunk files so the shell task emits exact binary bytes in separate writes.
    let mut script = String::new();
    for (i, chunk) in stdout_chunks.iter().enumerate() {
        fs::write(dir.join(&format!("out.{i}")), chunk).unwrap();
        script.push_str(&format!("cat out.{i}\n"));
        if let Some(&size) = opts.stdout_sizes.get(i) {
            script.push_str(&wait_for_size("stdout", size));
        }
    }
    for (i, chunk) in stderr_chunks.iter().enumerate() {
        fs::write(dir.join(&format!("err.{i}")), chunk).unwrap();
        script.push_str(&format!("cat err.{i} >&2\n"));
    }
    if !external.is_empty() {
        // External writer appends directly to stderr file (bypassing pipe).
        fs::write(dir.join("ext.bin"), external).unwrap();
        let held = fs::metadata(&stderr).unwrap().len();
        let task: usize = stderr_chunks.iter().map(Vec::len).sum();
        script.push_str(&wait_for_size("stderr", held + task as u64));
        script.push_str("cat ext.bin >> stderr\n");
    }
    start_seat(dir, opts, &stdout, &stderr, &script).end()
}

// ============================================================================
// Tier 1: Bounded-exhaustive boundary grids
// ============================================================================

/// Exhaustive grid over `stdout` keep cutoffs and stream sizes around block
/// boundaries (`0`, `1`, `block-1`, `block`, `block+1`, `kept-1`, `kept`,
/// `kept+1`, `2*kept`).
#[test]
fn stdout_boundary_grid_refines_model() {
    let probe = TrialDir::new("blk");
    let probe_file = probe.join("p");
    File::create(&probe_file).unwrap();
    let block = fs::metadata(&probe_file).unwrap().blksize();

    let keeps = [4096u64, 4097, block * 2 - 1, block * 2, block * 2 + 1];
    for &keep in &keeps {
        let kept = keep.next_multiple_of(block);
        let sizes = [
            0usize,
            1,
            (block - 1) as usize,
            block as usize,
            (kept - 1) as usize,
            kept as usize,
            (kept + 1) as usize,
            (kept + block + 17) as usize,
        ];
        for &sz in &sizes {
            let dir = TrialDir::new("sgrid");
            let data = bytes(sz, keep ^ sz as u64);
            let chunks = if sz == 0 {
                vec![]
            } else {
                // Split across a non-aligned boundary to exercise straddling writes.
                let mid = (sz / 3).max(1).min(sz);
                vec![data[..mid].to_vec(), data[mid..].to_vec()]
            };

            let mut model = StdoutModel::new(keep, block, None);
            for c in &chunks {
                model.write_chunk(c);
            }

            let opts = Opts {
                stdout_keep: keep,
                stderr_keep: 4096,
                ..Opts::default()
            };
            let (status, journal) = run_seat_streams(&dir, &opts, &chunks, &[], b"");
            assert_eq!(status, 0, "journal={journal}");
            model.verify(&dir.join("stdout"), &journal);
        }
    }
}

/// Exhaustive grid over `RLIMIT_FSIZE` failure cutoffs for `stdout`:
/// failing BEFORE `kept_bound` (partial write -> latches failure, size = written)
/// and failing AT/AFTER `kept_bound` (`ftruncate` fails -> kept bytes intact,
/// 1 warning, no data loss).
#[test]
fn stdout_fsize_failure_grid_refines_model() {
    let probe = TrialDir::new("fblk");
    let probe_file = probe.join("p");
    File::create(&probe_file).unwrap();
    let block = fs::metadata(&probe_file).unwrap().blksize();

    let keep = block * 2; // 8192 on 4K fs
    let kept = keep.next_multiple_of(block);
    // Test limits below kept_bound (write fails), right at kept_bound (resize fails),
    // and slightly above kept_bound (first resize succeeds, second resize fails).
    // A limit of less than 16 bytes keeps the tether from its pidfile.
    let limits = [16u64, 137, block, kept - 1, kept, kept + 100];

    for &limit in &limits {
        let dir = TrialDir::new("fsize");
        let c1 = bytes((kept / 2) as usize, 10 + limit);
        let c2 = bytes((kept / 2 + 50) as usize, 20 + limit);
        let c3 = bytes(4096, 30 + limit);
        let chunks = vec![c1, c2, c3];

        // Where the seat's reads end decides where a refused resize leaves
        // the size, so the task writes a chunk after the one before is in.
        let mut model = StdoutModel::new(keep, block, Some(limit));
        let mut stdout_sizes = Vec::new();
        for c in &chunks {
            model.write_chunk(c);
            stdout_sizes.push(model.written_size);
        }

        let opts = Opts {
            stdout_keep: keep,
            stderr_keep: 65536,
            fsize_limit: Some(limit),
            stdout_sizes,
            ..Opts::default()
        };
        let (status, journal) = run_seat_streams(&dir, &opts, &chunks, &[], b"");
        // A refused size keeps each byte of the result, and cuts nothing.
        let (want, last) = if model.failed { CUT } else { (0, "") };
        assert_eq!(status, want, "limit={limit}: {journal}");
        let warned = journal.strip_suffix(last);
        let warned = warned.unwrap_or_else(|| panic!("limit={limit}: {journal}"));
        model.verify(&dir.join("stdout"), warned);
    }
}

/// Exhaustive grid over `Tail` cutoffs: `keep` × total sizes around
/// `keep + 64 KiB` punch threshold, both with working `fallocate` and with
/// `fallocate` returning `EOPNOTSUPP`.
#[test]
fn tail_boundary_grid_refines_model() {
    let probe = TrialDir::new("tblk");
    let probe_file = probe.join("p");
    File::create(&probe_file).unwrap();
    let block = fs::metadata(&probe_file).unwrap().blksize();

    let keeps = [4096u64, 4097, 65536, 100_000];
    for &keep in &keeps {
        let threshold = keep + FREE_MIN;
        let sizes = [
            0usize,
            1,
            (keep - 1) as usize,
            keep as usize,
            (threshold - 1) as usize,
            threshold as usize,
            (threshold + block) as usize,
            (2 * keep + FREE_MIN + block + 37) as usize,
        ];
        for &sz in &sizes {
            for block_fallocate in [false, true] {
                let dir = TrialDir::new("tgrid");
                let data = bytes(sz, keep ^ sz as u64 ^ block_fallocate as u64);
                let chunks: Vec<Vec<u8>> = data.chunks(19_997).map(|s| s.to_vec()).collect();

                let mut model = TailModel::new(keep, block, block_fallocate);
                model.append_external(&data);

                let opts = Opts {
                    stdout_keep: 4096,
                    stderr_keep: keep,
                    deny_free: block_fallocate,
                    ..Opts::default()
                };
                let (status, journal) = run_seat_streams(&dir, &opts, &[], &chunks, b"");
                assert_eq!(status, 0, "journal={journal}");
                let file = dir.join("stderr");
                if block_fallocate {
                    model.verify_free_failing(&file, &journal);
                } else {
                    assert_eq!(journal, "");
                    model.verify_normal(&file);
                }
            }
        }
    }
}

/// Exhaustive grid of `seat` stderr with other writers appending BEFORE, DURING,
/// and WITH ZERO TASK STDERR (verifying that the end of the seat trims other
/// writers' bytes).
#[test]
fn seat_stderr_external_writers_grid_refines_model() {
    let probe = TrialDir::new("eblk");
    let probe_file = probe.join("p");
    File::create(&probe_file).unwrap();
    let block = fs::metadata(&probe_file).unwrap().blksize();
    let keep = 65536u64;

    let cases: &[(usize, usize, usize)] = &[
        // (preexisting, task_stderr, external_during)
        (0, 0, 0),
        (200_000, 0, 0),       // only preexisting > keep + 64 KiB, task silent
        (0, 0, 200_000),       // only external during run, task silent
        (100_000, 0, 100_000), // preexisting + external, task silent
        (100_000, 10, 100_000),
        (50_000, 200_000, 50_000),
        (0, 200_000, 200_000),
    ];

    for &(pre_n, task_n, ext_n) in cases {
        let dir = TrialDir::new("sext");
        let pre = bytes(pre_n, 101);
        let task = bytes(task_n, 202);
        let ext = bytes(ext_n, 303);

        let mut model = TailModel::new(keep, block, false);
        model.append_external(&pre);
        model.append_external(&task);
        model.append_external(&ext);

        let opts = Opts {
            stdout_keep: 4096,
            stderr_keep: keep,
            ..Opts::default()
        };
        fs::write(dir.join("stderr"), &pre).unwrap();
        let task = if task.is_empty() { vec![] } else { vec![task] };
        let (status, journal) = run_seat_streams(&dir, &opts, &[], &task, &ext);
        assert_eq!(status, 0, "journal={journal}");
        assert_eq!(journal, "");
        model.verify_normal(&dir.join("stderr"));
    }
}

/// On a FIFO whose reader drops and returns, `stdout` latches its failure: it
/// drops each later write, and warns once.
#[test]
fn a_failed_write_of_stdout_is_never_tried_again() {
    let dir = TrialDir::new("fifo-contrast");
    let fifo = dir.join("fifo");
    assert!(Command::new("mkfifo")
        .arg(&fifo)
        .status()
        .unwrap()
        .success());

    let open_reader = |p: &Path| {
        OpenOptions::new()
            .read(true)
            .custom_flags(libc::O_NONBLOCK)
            .open(p)
            .unwrap()
    };
    let wait_no_reader = |p: &Path| {
        let deadline = Instant::now() + Duration::from_secs(10);
        let mut opts = OpenOptions::new();
        opts.write(true).custom_flags(libc::O_NONBLOCK);
        while opts.open(p).is_ok() {
            assert!(Instant::now() < deadline);
            std::thread::sleep(Duration::from_millis(5));
        }
    };
    let read_exact_timeout = |r: &mut File, expected: &[u8]| {
        let deadline = Instant::now() + Duration::from_secs(10);
        let mut got = Vec::new();
        let mut buf = [0u8; 64];
        while got.len() < expected.len() {
            assert!(
                Instant::now() < deadline,
                "got {got:?} expected {expected:?}"
            );
            match r.read(&mut buf) {
                Ok(n) if n > 0 => got.extend_from_slice(&buf[..n]),
                _ => std::thread::sleep(Duration::from_millis(5)),
            }
        }
        assert_eq!(got, expected);
    };
    let read_line_timeout = |said: &mut BufReader<&mut ChildStderr>| -> String {
        let mut pfd = libc::pollfd {
            fd: said.get_ref().as_raw_fd(),
            events: libc::POLLIN,
            revents: 0,
        };
        // SAFETY: pfd is valid on stack.
        assert_eq!(unsafe { libc::poll(&mut pfd, 1, 10_000) }, 1);
        let mut line = String::new();
        said.read_line(&mut line).unwrap();
        line
    };

    let stderr_file = dir.join("stderr");
    File::create(&stderr_file).unwrap();
    let mut r1 = open_reader(&fifo);

    let step1 = dir.join("s1");
    let step2 = dir.join("s2");
    let step3 = dir.join("s3");
    let script = format!(
        "printf 'AAA'; until [ -e '{}' ]; do sleep 0.01; done; \
         printf 'BBB'; until [ -e '{}' ]; do sleep 0.01; done; \
         printf 'CCC'; until [ -e '{}' ]; do sleep 0.01; done",
        step1.display(),
        step2.display(),
        step3.display()
    );
    let opts = Opts {
        stdout_keep: 4096,
        stderr_keep: 4096,
        ..Opts::default()
    };
    let mut seat = start_seat(&dir, &opts, &fifo, &stderr_file, &script);

    let mut said = BufReader::new(&mut seat.journal);
    read_exact_timeout(&mut r1, b"AAA");
    drop(r1);
    wait_no_reader(&fifo);

    // Trigger BBB -> EPIPE on stdout FIFO -> 1 warning line.
    File::create(&step1).unwrap();
    let warn = read_line_timeout(&mut said);
    assert!(warn.contains("Broken pipe"), "{warn}");

    // Reopen reader and trigger CCC -> stdout must NOT write CCC!
    let mut r2 = open_reader(&fifo);
    File::create(&step2).unwrap();
    std::thread::sleep(Duration::from_millis(100));
    let mut probe = [0u8; 16];
    let got = r2.read(&mut probe);
    assert!(
        matches!(got, Err(ref e) if e.kind() == std::io::ErrorKind::WouldBlock)
            || matches!(got, Ok(0)),
        "stdout wrote after latching failure: {got:?} {:?}",
        probe
    );

    File::create(&step3).unwrap();
    drop(said);
    let (status, rest) = seat.end();
    assert_eq!((status, rest.as_str()), CUT, "expected no second warning");
}

// ============================================================================
// Tier 2: Stateful Proptest Traces
// ============================================================================

#[derive(Debug, Clone)]
enum TailOp {
    /// Run a seat whose task writes these chunks to standard error.
    SeatRun(Vec<usize>),
    /// External writer appends this many bytes directly.
    ExternalAppend(usize),
}

fn tail_op_strategy() -> impl Strategy<Value = TailOp> {
    prop_oneof![
        3 => prop::collection::vec(
            prop_oneof![
                Just(0usize),
                Just(1),
                Just(4095),
                Just(4096),
                Just(4097),
                1usize..=70_000,
            ],
            1..=4
        ).prop_map(TailOp::SeatRun),
        1 => prop_oneof![Just(1usize), Just(4096), 1usize..=80_000].prop_map(TailOp::ExternalAppend),
    ]
}

proptest! {
    #![proptest_config(ProptestConfig {
        cases: 24,
        failure_persistence: None,
        .. ProptestConfig::default()
    })]

    /// Stateful trace of seats that append to one file of standard error, and of
    /// an external writer, against `TailModel`.
    #[test]
    fn prop_tail_stateful_refines_model(
        keep in prop_oneof![
            Just(4096u64),
            Just(4097),
            Just(8192),
            Just(65536),
            4096u64..=150_000,
        ],
        ops in prop::collection::vec(tail_op_strategy(), 1..=5),
        seed in any::<u64>(),
    ) {
        let dir = TrialDir::new("ptail");
        let file = dir.join("stderr");
        let opts = Opts {
            stdout_keep: 4096,
            stderr_keep: keep,
            ..Opts::default()
        };
        // Determine block size via a sibling probe file.
        let probe = dir.join("probe");
        File::create(&probe).unwrap();
        let block = fs::metadata(&probe).unwrap().blksize();

        let mut model = TailModel::new(keep, block, false);
        let mut s = seed;
        let mut any_seat_run = false;

        for op in ops {
            match op {
                TailOp::SeatRun(lens) => {
                    any_seat_run = true;
                    let mut chunks = Vec::with_capacity(lens.len());
                    for len in lens {
                        s = s.wrapping_add(1);
                        let data = bytes(len, s);
                        model.append_external(&data);
                        chunks.push(data);
                    }
                    let (status, journal) = run_seat_streams(&dir, &opts, &[], &chunks, b"");
                    prop_assert_eq!(status, 0);
                    prop_assert_eq!(journal, "");
                    // Every seat leaves the tail invariant at its end: it trims
                    // then, also when its task wrote nothing.
                    model.verify_normal(&file);
                }
                TailOp::ExternalAppend(len) => {
                    s = s.wrapping_add(1);
                    let data = bytes(len, s);
                    let mut f = OpenOptions::new().create(true).append(true).open(&file).unwrap();
                    f.write_all(&data).unwrap();
                    model.append_external(&data);
                    // Only verify size/suffix while external writer is ahead of next trim.
                    let content = fs::read(&file).unwrap();
                    prop_assert_eq!(content.len(), model.stream.len());
                    if any_seat_run {
                        let kept = (keep as usize).min(model.stream.len());
                        let start = model.stream.len() - kept;
                        prop_assert_eq!(&content[start..], &model.stream[start..]);
                    }
                }
            }
        }
        // Final trim check if last op was ExternalAppend.
        if file.exists() {
            let (status, _) = run_seat_streams(&dir, &opts, &[], &[], b"");
            prop_assert_eq!(status, 0);
            model.verify_normal(&file);
        }
    }

    /// Stateful `stdout` chunked stream refinement against `StdoutModel`.
    #[test]
    fn prop_stdout_chunked_refines_model(
        keep in prop_oneof![Just(4096u64), Just(4097), Just(8192), 4096u64..=32768],
        lens in prop::collection::vec(
            prop_oneof![Just(0usize), Just(1), Just(4095), Just(4096), 1usize..=20_000],
            1..=5
        ),
        seed in any::<u64>(),
    ) {
        let dir = TrialDir::new("pout");
        let probe = dir.join("probe");
        File::create(&probe).unwrap();
        let block = fs::metadata(&probe).unwrap().blksize();

        let mut model = StdoutModel::new(keep, block, None);
        let mut chunks = Vec::with_capacity(lens.len());
        for (i, len) in lens.into_iter().enumerate() {
            let data = bytes(len, seed.wrapping_add(i as u64));
            model.write_chunk(&data);
            chunks.push(data);
        }

        let opts = Opts {
            stdout_keep: keep,
            stderr_keep: 4096,
            ..Opts::default()
        };
        let (status, journal) = run_seat_streams(&dir, &opts, &chunks, &[], b"");
        prop_assert_eq!(status, 0);
        model.verify(&dir.join("stdout"), &journal);
    }

    /// Stateful `stderr` under `fallocate -> EOPNOTSUPP`: verifies bounded growth
    /// and 1-warning law across arbitrary keep bounds and chunk sequences.
    #[test]
    fn prop_tail_free_failure_bounds_growth(
        keep in prop_oneof![Just(4096u64), Just(16384), Just(65536), Just(100_000), 4096u64..=120_000],
        lens in prop::collection::vec(1usize..=70_000, 1..=6),
        seed in any::<u64>(),
    ) {
        let dir = TrialDir::new("pfree");
        let file = dir.join("stderr");
        let probe = dir.join("probe");
        File::create(&probe).unwrap();
        let block = fs::metadata(&probe).unwrap().blksize();

        let mut model = TailModel::new(keep, block, true);
        let mut chunks = Vec::with_capacity(lens.len());
        for (i, len) in lens.into_iter().enumerate() {
            let data = bytes(len, seed.wrapping_add(i as u64));
            model.append_external(&data);
            chunks.push(data);
        }

        let opts = Opts {
            stdout_keep: 4096,
            stderr_keep: keep,
            deny_free: true,
            ..Opts::default()
        };
        let (status, journal) = run_seat_streams(&dir, &opts, &[], &chunks, b"");
        prop_assert_eq!(status, 0);
        model.verify_free_failing(&file, &journal);
    }
}

/// The seat trims a `stderr` file that holds bytes before its first append. When
/// it holds `2 * keep` bytes or more and `fallocate` gives `EOPNOTSUPP`, the
/// seat warns once and appends nothing.
#[test]
fn seat_preexisting_full_stderr_without_free_appends_nothing() {
    let dir = TrialDir::new("seat-full-stderr-no-free");
    let keep = 65_536u64;
    let pre = vec![b'a'; 200_000];
    let err = vec![b'b'; 50_000];
    fs::write(dir.join("stderr"), &pre).unwrap();
    let opts = Opts {
        stdout_keep: 4096,
        stderr_keep: keep,
        deny_free: true,
        ..Opts::default()
    };
    let (code, journal) = run_seat_streams(&dir, &opts, &[], &[err], b"");
    assert_eq!(code, 0, "journal={journal}");
    let final_size = fs::metadata(dir.join("stderr")).unwrap().len();
    assert_eq!(
        final_size,
        pre.len() as u64,
        "seat appended {} bytes to an already-full stderr file when fallocate failed; journal={journal}",
        final_size - pre.len() as u64
    );
    let warnings: Vec<&str> = journal
        .lines()
        .filter(|l| l.starts_with("sealab: cannot free blocks"))
        .collect();
    assert_eq!(
        warnings.len(),
        1,
        "expected 1 free-failure warning, got {warnings:?}"
    );
}
