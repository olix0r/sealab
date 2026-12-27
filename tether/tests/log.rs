//! `sealab-tether log`, as a caller sees it: the file, the output and the exit
//! status.

use std::fs::{self, File, OpenOptions};
use std::io::{BufRead, BufReader, Read, Seek, Write};
use std::os::fd::AsRawFd;
use std::os::unix::fs::{MetadataExt, OpenOptionsExt};
use std::os::unix::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStderr, Command, Output, Stdio};
use std::time::{Duration, Instant};

const KEEP: usize = 64 * 1024;
/// The least that one free gives back.
const FREE: u64 = 64 * 1024;

/// A directory of one test, which goes with it.
struct Dir(PathBuf);

impl Dir {
    fn new(test: &str) -> Dir {
        let path =
            std::env::temp_dir().join(format!("sealab-tether-log-{}-{test}", std::process::id()));
        fs::create_dir(&path).unwrap();
        Dir(path)
    }

    fn join(&self, name: &str) -> PathBuf {
        self.0.join(name)
    }
}

impl Drop for Dir {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

fn start(keep: usize, file: &Path) -> Child {
    Command::new(env!("CARGO_BIN_EXE_sealab-tether"))
        .args(["log", "--keep", &keep.to_string()])
        .arg(file)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .unwrap()
}

/// Runs `log --keep` over `input`, which it writes in pieces of uneven sizes.
/// The command takes each byte, and exits 0.
fn log(keep: usize, file: &Path, input: &[u8]) -> Output {
    let mut child = start(keep, file);
    let mut stdin = child.stdin.take().unwrap();
    let mut rest = input;
    for size in [1, 7, 4095, 4097, 65536, 100_003, 13].iter().cycle() {
        if rest.is_empty() {
            break;
        }
        let (piece, after) = rest.split_at(rest.len().min(*size));
        stdin.write_all(piece).unwrap();
        rest = after;
    }
    drop(stdin);
    let out = child.wait_with_output().unwrap();
    assert_eq!(out.status.code(), Some(0), "{}", stderr(&out));
    assert_eq!(out.stdout, b"");
    out
}

fn stderr(out: &Output) -> String {
    String::from_utf8(out.stderr.clone()).unwrap()
}

/// `length` bytes of every value, in an order with no short period.
fn bytes(length: usize, seed: u64) -> Vec<u8> {
    let mut state = seed;
    (0..length)
        .map(|_| {
            state = state.wrapping_mul(6364136223846793005).wrapping_add(1);
            (state >> 56) as u8
        })
        .collect()
}

/// The first byte of data of the file.
fn first_data(file: &Path) -> u64 {
    let file = File::open(file).unwrap();
    // SAFETY: the call takes no pointer.
    let at = unsafe { libc::lseek(file.as_raw_fd(), 0, libc::SEEK_DATA) };
    u64::try_from(at).unwrap()
}

/// The file holds the last `KEEP` bytes of `all`, and takes no more room than
/// its bound.
fn holds_the_end(file: &Path, all: &[u8]) {
    let text = fs::read(file).unwrap();
    assert_eq!(text.len(), all.len());
    assert!(
        text[text.len() - KEEP..] == all[all.len() - KEEP..],
        "the last bytes differ"
    );
    let meta = fs::metadata(file).unwrap();
    let block = meta.blksize();
    let cut = (all.len() - KEEP) as u64;
    let first = first_data(file);
    assert!(first <= cut, "{first} is past {cut}");
    assert!(first + FREE + block >= cut, "{first} is far below {cut}");
    assert!(meta.blocks() * 512 <= KEEP as u64 + FREE + block);
}

#[test]
fn a_short_input_is_the_file() {
    let dir = Dir::new("short");
    let file = dir.join("log");
    // No text and no newline: the command reads the bytes for no meaning.
    let mut input = b"\0\xff\xfe\r no newline \x80".to_vec();
    input.extend(bytes(10_000, 1).iter().filter(|b| **b != b'\n'));
    let out = log(KEEP, &file, &input);
    assert_eq!(stderr(&out), "");
    assert_eq!(fs::read(&file).unwrap(), input);
    assert_eq!(fs::metadata(&file).unwrap().mode() & 0o777, 0o600);
}

#[test]
fn a_long_input_leaves_its_end_in_bounded_room() {
    let dir = Dir::new("long");
    let file = dir.join("log");
    let input = bytes(40 * KEEP + 123, 2);
    let out = log(KEEP, &file, &input);
    assert_eq!(stderr(&out), "");
    holds_the_end(&file, &input);
}

#[test]
fn a_second_run_goes_on_at_the_end() {
    let dir = Dir::new("second");
    let file = dir.join("log");
    let mut all = bytes(5 * KEEP + 11, 3);
    log(KEEP, &file, &all);
    let second = bytes(100, 4);
    log(KEEP, &file, &second);
    all.extend(&second);
    holds_the_end(&file, &all);
    let third = bytes(7 * KEEP + 5, 5);
    log(KEEP, &file, &third);
    all.extend(&third);
    holds_the_end(&file, &all);
}

#[test]
fn an_input_that_cannot_be_read_exits_1() {
    let dir = Dir::new("unread");
    let out = Command::new(env!("CARGO_BIN_EXE_sealab-tether"))
        .args(["log", "--keep", "4096"])
        .arg(dir.join("log"))
        // A directory opens, and refuses each read.
        .stdin(File::open(&dir.0).unwrap())
        .output()
        .unwrap();
    assert_eq!(out.status.code(), Some(1), "{}", stderr(&out));
    let text = stderr(&out);
    assert!(
        text.starts_with("sealab-tether log: cannot read standard input: "),
        "{text}"
    );
}

#[test]
fn a_full_disk_takes_the_whole_input_and_is_said_once() {
    let out = log(KEEP, Path::new("/dev/full"), &bytes(20 * KEEP, 6));
    let text = stderr(&out);
    assert_eq!(text.lines().count(), 1, "{text}");
    assert!(text.contains("No space left on device"), "{text}");
}

/// The command opens its file before its confinement, and opens nothing after.
#[test]
fn a_file_that_does_not_open_is_said_once_and_takes_nothing() {
    let dir = Dir::new("open");
    let file = dir.join("no/log");
    let mut child = start(KEEP, &file);
    let mut stdin = child.stdin.take().unwrap();
    let mut said = BufReader::new(child.stderr.take().unwrap());
    let mut text = String::new();
    said.read_line(&mut text).unwrap();
    // The command takes the whole of an input that it cannot keep.
    stdin.write_all(&bytes(20 * KEEP, 7)).unwrap();
    fs::create_dir(dir.join("no")).unwrap();
    stdin.write_all(&bytes(4 * KEEP, 8)).unwrap();
    drop(stdin);
    said.read_to_string(&mut text).unwrap();
    assert_eq!(child.wait().unwrap().code(), Some(0), "{text}");
    assert_eq!(text.lines().count(), 1, "{text}");
    assert!(text.contains("No such file or directory"), "{text}");
    assert!(!file.exists());
    // A pipe takes its last bytes with no read of them. A file as the input
    // shares its offset with the command, which tells how far the command read.
    fs::write(dir.join("input"), bytes(20 * KEEP + 123, 10)).unwrap();
    let mut input = File::open(dir.join("input")).unwrap();
    let out = Command::new(env!("CARGO_BIN_EXE_sealab-tether"))
        .args(["log", "--keep", "4096"])
        .arg(dir.join("none/log"))
        .stdin(input.try_clone().unwrap())
        .output()
        .unwrap();
    assert_eq!(out.status.code(), Some(0), "{}", stderr(&out));
    assert_eq!(stderr(&out).lines().count(), 1, "{}", stderr(&out));
    assert_eq!(input.stream_position().unwrap(), 20 * KEEP as u64 + 123);
}

/// The count of the seccomp filters of a process.
fn filters(process: &str) -> u32 {
    let status = fs::read_to_string(format!("/proc/{process}/status")).unwrap();
    let count = status
        .lines()
        .find_map(|line| line.strip_prefix("Seccomp_filters:"));
    count.unwrap().trim().parse().unwrap()
}

#[test]
fn the_command_is_confined_before_its_first_input() {
    let dir = Dir::new("confined");
    let mut child = start(KEEP, &dir.join("log"));
    let deadline = Instant::now() + Duration::from_secs(10);
    // The test can run under filters of its own, which the command inherits.
    // No byte of input comes until the command has one more.
    while filters(&child.id().to_string()) == filters("self") {
        assert!(Instant::now() < deadline, "no filter");
        std::thread::sleep(Duration::from_millis(5));
    }
    drop(child.stdin.take());
    let out = child.wait_with_output().unwrap();
    assert_eq!(out.status.code(), Some(0), "{}", stderr(&out));
}

/// Makes `command` run as on a kernel with no Landlock: a filter, which the
/// program and its children inherit, gives `ENOSYS` for a new rule set.
fn without_landlock(command: &mut Command) -> &mut Command {
    let insn = |code: u32, jf, k| libc::sock_filter {
        code: code as u16,
        jt: 0,
        jf,
        k,
    };
    let mut filter = [
        // The number of the call.
        insn(libc::BPF_LD | libc::BPF_W | libc::BPF_ABS, 0, 0),
        insn(
            libc::BPF_JMP | libc::BPF_JEQ | libc::BPF_K,
            1,
            libc::SYS_landlock_create_ruleset as u32,
        ),
        insn(
            libc::BPF_RET | libc::BPF_K,
            0,
            libc::SECCOMP_RET_ERRNO | libc::ENOSYS as u32,
        ),
        insn(libc::BPF_RET | libc::BPF_K, 0, libc::SECCOMP_RET_ALLOW),
    ];
    // SAFETY: the closure calls `prctl` alone, which is async-signal-safe, and
    // the kernel reads the filter that the closure owns.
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
        })
    }
}

#[test]
fn a_kernel_that_cannot_confine_fails_the_start() {
    let dir = Dir::new("kernel");
    let file = dir.join("log");
    fs::write(dir.join("input"), "a line\n").unwrap();
    let release = fs::read_to_string("/proc/sys/kernel/osrelease").unwrap();
    let expected = format!(
        "sealab-tether log: this kernel, {}, cannot confine the process: \
         sealab needs Linux 6.12 or later (Landlock: the kernel has none: ",
        release.trim_end()
    );
    let mut command = Command::new(env!("CARGO_BIN_EXE_sealab-tether"));
    command
        .args(["log", "--keep", "4096"])
        .arg(&file)
        .stdin(File::open(dir.join("input")).unwrap());
    let out = without_landlock(&mut command).output().unwrap();
    assert_eq!(out.status.code(), Some(1), "{}", stderr(&out));
    let text = stderr(&out);
    assert!(text.starts_with(&expected), "{text}");
    assert_eq!(text.lines().count(), 1, "{text}");
    assert_eq!(fs::read(&file).unwrap_or_default(), b"");
    // A file that does not open has its own line, before that of the kernel.
    let mut command = Command::new(env!("CARGO_BIN_EXE_sealab-tether"));
    command
        .args(["log", "--keep", "4096"])
        .arg(dir.join("no/log"))
        .stdin(Stdio::null());
    let out = without_landlock(&mut command).output().unwrap();
    assert_eq!(out.status.code(), Some(1), "{}", stderr(&out));
    let text = stderr(&out);
    let lines: Vec<&str> = text.lines().collect();
    assert_eq!(lines.len(), 2, "{text}");
    assert!(lines[0].contains("No such file or directory"), "{text}");
    assert!(lines[1].starts_with(&expected), "{text}");
    let mut command = Command::new(env!("CARGO_BIN_EXE_sealab-tether"));
    command.args(["log", "--check"]).arg(&dir.0);
    let out = without_landlock(&mut command).output().unwrap();
    assert_eq!(out.status.code(), Some(1), "{}", stderr(&out));
    let text = stderr(&out);
    assert!(text.starts_with(&expected), "{text}");
    assert_eq!(text.lines().count(), 1, "{text}");
}

/// The largest size that the file system of `file` gives it.
fn largest(file: &File) -> u64 {
    let (mut fits, mut over) = (0, 1 << 63);
    while over - fits > 1 {
        let middle = fits + (over - fits) / 2;
        match file.set_len(middle) {
            Ok(()) => fits = middle,
            Err(_) => over = middle,
        }
    }
    fits
}

#[test]
fn at_the_largest_size_of_a_file_the_command_reads_on() {
    let mut limit = libc::rlimit {
        rlim_cur: 0,
        rlim_max: 0,
    };
    // SAFETY: the kernel writes one `rlimit` at `limit`.
    assert_eq!(
        unsafe { libc::getrlimit(libc::RLIMIT_FSIZE, &mut limit) },
        0
    );
    // Past this limit the kernel sends a signal, which ends the test.
    if limit.rlim_cur != libc::RLIM_INFINITY {
        eprintln!("skip: this process has a limit on the size of a file");
        return;
    }
    // The file system of the build, and not `/tmp`, which is often in memory.
    let path = Path::new(env!("CARGO_TARGET_TMPDIR"))
        .join(format!("sealab-tether-log-{}-largest", std::process::id()));
    let mut file = OpenOptions::new()
        .append(true)
        .create_new(true)
        .open(&path)
        .unwrap();
    let largest = largest(&file);
    file.set_len(largest).unwrap();
    if file.write_all(b"x").is_ok() {
        fs::remove_file(&path).unwrap();
        eprintln!("skip: this file system appends past {largest} bytes");
        return;
    }
    let room = 100_000;
    file.set_len(largest - room).unwrap();
    // `log` asserts that the command takes each byte, and exits 0.
    let out = log(KEEP, &path, &bytes(20 * KEEP, 9));
    let size = fs::metadata(&path).unwrap().len();
    fs::remove_file(&path).unwrap();
    let text = stderr(&out);
    assert_eq!(text.lines().count(), 1, "{text}");
    assert!(text.contains("cannot write"), "{text}");
    assert_eq!(size, largest, "{text}");
}

/// The reading end of a FIFO, which blocks neither at its open nor at a read.
fn reader(fifo: &Path) -> File {
    OpenOptions::new()
        .read(true)
        .custom_flags(libc::O_NONBLOCK)
        .open(fifo)
        .unwrap()
}

/// Reads until `expected` is there, with a bound.
fn reads(reader: &mut File, expected: &[u8]) {
    let deadline = Instant::now() + Duration::from_secs(10);
    let mut got: Vec<u8> = Vec::new();
    let mut piece = [0; 64];
    while got.len() < expected.len() {
        assert!(Instant::now() < deadline, "no {expected:?} in {got:?}");
        match reader.read(&mut piece) {
            Ok(n) if n > 0 => got.extend(&piece[..n]),
            _ => std::thread::sleep(Duration::from_millis(5)),
        }
    }
    assert_eq!(got, expected);
}

/// Waits until the FIFO has no reader, with a bound. The child of another test
/// gets each descriptor of this process at its start, and holds it until its
/// exec, so a reader can stay past its drop here.
fn no_reader(fifo: &Path) {
    let deadline = Instant::now() + Duration::from_secs(10);
    let mut options = OpenOptions::new();
    options.write(true).custom_flags(libc::O_NONBLOCK);
    // An open for writing, which does not wait, succeeds while a reader is.
    while options.open(fifo).is_ok() {
        assert!(Instant::now() < deadline, "a reader stays");
        std::thread::sleep(Duration::from_millis(5));
    }
}

/// The next line of `said`, which holds no bytes yet, with a bound.
fn line(said: &mut BufReader<ChildStderr>) -> String {
    let mut ready = libc::pollfd {
        fd: said.get_ref().as_raw_fd(),
        events: libc::POLLIN,
        revents: 0,
    };
    // SAFETY: the kernel reads and writes the one `pollfd` at `ready`.
    let count = unsafe { libc::poll(&mut ready, 1, 10_000) };
    assert_eq!(count, 1, "no line");
    let mut line = String::new();
    said.read_line(&mut line).unwrap();
    line
}

/// A FIFO with no reader refuses a write, and takes the next one when a reader
/// is there again.
#[test]
fn a_write_after_a_failed_one_is_tried_again() {
    let dir = Dir::new("again");
    let fifo = dir.join("fifo");
    let made = Command::new("mkfifo").arg(&fifo).status().unwrap();
    assert!(made.success());
    let mut first = reader(&fifo);
    let mut child = start(KEEP, &fifo);
    let mut stdin = child.stdin.take().unwrap();
    let mut said = BufReader::new(child.stderr.take().unwrap());
    stdin.write_all(b"first").unwrap();
    reads(&mut first, b"first");
    drop(first);
    no_reader(&fifo);
    stdin.write_all(b"lost!").unwrap();
    let line = line(&mut said);
    assert!(line.contains("Broken pipe"), "{line}");
    let mut second = reader(&fifo);
    stdin.write_all(b"third").unwrap();
    reads(&mut second, b"third");
    drop(stdin);
    assert_eq!(child.wait().unwrap().code(), Some(0));
}

fn check(dir: &Path) -> Output {
    Command::new(env!("CARGO_BIN_EXE_sealab-tether"))
        .args(["log", "--check"])
        .arg(dir)
        .output()
        .unwrap()
}

#[test]
fn check_tries_a_directory_and_leaves_it_as_it_was() {
    let dir = Dir::new("check");
    let out = check(&dir.0);
    assert_eq!(out.status.code(), Some(0), "{}", stderr(&out));
    assert_eq!((out.stdout.len(), out.stderr.len()), (0, 0));
    assert_eq!(fs::read_dir(&dir.0).unwrap().count(), 0);
    fs::write(dir.join("file"), "").unwrap();
    for path in [dir.join("file"), dir.join("absent")] {
        let out = check(&path);
        assert_eq!(out.status.code(), Some(1), "{}", stderr(&out));
        let text = stderr(&out);
        assert!(
            text.starts_with("sealab-tether log: cannot make a file in "),
            "{text}"
        );
    }
}

#[test]
fn a_wrong_argument_is_a_wrong_usage() {
    let dir = Dir::new("usage");
    let file = dir.join("log");
    let file = file.to_str().unwrap();
    for args in [
        &[][..],
        &[file],
        &["--keep"],
        &["--keep", "4096"],
        &["--keep", "4096", file, "x"],
        &["--keep", "", file],
        &["--keep", "x", file],
        &["--keep", "64k", file],
        &["--keep", "-1", file],
        &["--keep", "+4096", file],
        &["--keep", "4095", file],
        &["--keep", "1073741825", file],
        &["--keep", "18446744073709551616", file],
        &["--check"],
        &["--check", file, "x"],
    ] {
        let out = Command::new(env!("CARGO_BIN_EXE_sealab-tether"))
            .arg("log")
            .args(args)
            .stdin(Stdio::null())
            .output()
            .unwrap();
        assert_eq!(out.status.code(), Some(2), "{args:?}");
        let text = stderr(&out);
        assert!(
            text.starts_with("sealab-tether: \"sealab-tether log"),
            "{args:?}: {text}"
        );
    }
    assert!(!Path::new(file).exists());
    // Each bound is a BYTES.
    for keep in [4096, 1 << 30] {
        log(keep, Path::new(file), b"x");
    }
}
