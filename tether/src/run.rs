//! `run`: the one process of a task. It starts the task's command, keeps both
//! streams of the task in two files, and ends as the task ends, after the last
//! byte.
//!
//! The command starts the task, returns, and leaves in the pidfile the pid of
//! the process that watches the task. `run` adopts that process, which ends
//! with the task's status, and after which no process of the task is left. No
//! word of the command has a meaning here.
//!
//! The file of standard output keeps the first bytes, and the file of standard
//! error the last ones, as `log` does. The size of each counts the bytes, but
//! for the file of standard output after a failed write.
//!
//! A status of `run` is always a status of the command or of the task. A fault
//! of `run` itself is a SIGKILL to itself, after one line on standard error.
//!
//! `run` reads bytes that a task chose, outside every container. It confines
//! itself once it has said `READY=1`, as `confine` says. Before that, it reads
//! the pipes too: a command that says more than a pipe holds would not return.

#![forbid(unsafe_code)]

use crate::confine::{self, Who};
use crate::log::{self, Tail, CHUNK};
use crate::{fail, sys, up};
use std::ffi::OsString;
use std::fs::{self, File, OpenOptions};
use std::io::{self, PipeReader, Read, Write};
use std::os::fd::{AsFd, OwnedFd};
use std::os::unix::fs::MetadataExt;
use std::os::unix::process::ExitStatusExt;
use std::path::Path;
use std::process::{Command, ExitStatus};
use std::time::{Duration, Instant};

/// How long both pipes have to end after the task's process, and how long
/// `run` reads them after a command that failed.
const PIPES_WAIT: Duration = Duration::from_secs(2);

const USAGE: &str = "\"sealab-tether run\" takes --stdout FILE --stdout-keep BYTES \
     --stderr FILE --stderr-keep BYTES --pidfile FILE -- COMMAND...";

/// What the line asks for.
struct Line<'a> {
    stdout: &'a Path,
    stdout_keep: u64,
    stderr: &'a Path,
    stderr_keep: u64,
    pidfile: &'a Path,
    program: &'a OsString,
    args: &'a [OsString],
}

fn parse(args: &[OsString]) -> Result<Line<'_>, String> {
    let [a, stdout, b, stdout_keep, c, stderr, d, stderr_keep, e, pidfile, f, program, args @ ..] =
        args
    else {
        return Err(USAGE.to_string());
    };
    let options = [
        "--stdout",
        "--stdout-keep",
        "--stderr",
        "--stderr-keep",
        "--pidfile",
        "--",
    ];
    if [a, b, c, d, e, f] != options {
        return Err(USAGE.to_string());
    }
    let keep = |option: &str, text: &OsString| {
        text.to_str().and_then(log::bytes).ok_or_else(|| {
            format!(
                "\"sealab-tether run {option}\" takes a whole number of bytes from {} to {}, not \"{}\"",
                log::KEEP.start(),
                log::KEEP.end(),
                text.to_string_lossy()
            )
        })
    };
    Ok(Line {
        stdout: Path::new(stdout),
        stdout_keep: keep("--stdout-keep", stdout_keep)?,
        stderr: Path::new(stderr),
        stderr_keep: keep("--stderr-keep", stderr_keep)?,
        pidfile: Path::new(pidfile),
        program,
        args,
    })
}

/// A file that takes writes, and whose size can be set.
trait Sink: Write {
    fn resize(&mut self, size: u64) -> io::Result<()>;
}

impl Sink for File {
    fn resize(&mut self, size: u64) -> io::Result<()> {
        self.set_len(size)
    }
}

/// The file of standard output: the first bytes of the stream, up to `bound`,
/// and then the count of them all as its size, if no write has failed.
struct Head<F> {
    file: F,
    bound: u64,
    count: u64,
    /// The file is a regular file. No other has a size to set.
    regular: bool,
    /// A write failed, so the file takes no byte more.
    failed: bool,
    said: bool,
    what: String,
}

impl<F: Sink> Head<F> {
    fn new(file: F, path: &Path, bound: u64, regular: bool) -> Head<F> {
        Head {
            file,
            bound,
            count: 0,
            regular,
            failed: false,
            said: false,
            what: format!("cannot write {}, which keeps no byte more", path.display()),
        }
    }

    fn take(&mut self, bytes: &[u8], errors: &mut impl Write) {
        let room = self.bound.saturating_sub(self.count);
        self.count += bytes.len() as u64;
        let kept = &bytes[..bytes.len().min(room as usize)];
        if !self.failed && !kept.is_empty() {
            if let Err(error) = self.file.write_all(kept) {
                self.failed = true;
                log::say(errors, "run", &mut self.said, &self.what, &error);
            }
        }
        // The size tells a reader of the bytes past the bound. After a failed
        // write it would give NUL bytes that read as kept.
        if self.regular && !self.failed && self.count > self.bound {
            if let Err(error) = self.file.resize(self.count) {
                log::say(errors, "run", &mut self.said, &self.what, &error);
            }
        }
    }
}

/// The two streams of the task, from their pipes to their files, and the
/// signals that come meanwhile.
struct Streams {
    /// Standard output and standard error. A pipe that has ended is absent.
    pipes: [Option<PipeReader>; 2],
    result: Head<File>,
    log: Tail,
    signals: File,
    /// A SIGTERM has come.
    stop: bool,
    chunk: Vec<u8>,
}

impl Streams {
    /// Waits for `limit` at most, or with no bound, and takes what has come.
    /// `true` says that a pipe gave bytes or its end.
    fn pass(&mut self, limit: Option<Duration>) -> Result<bool, String> {
        let [result, log] = &self.pipes;
        let fds = [
            result.as_ref().map(|pipe| pipe.as_fd()),
            log.as_ref().map(|pipe| pipe.as_fd()),
            Some(self.signals.as_fd()),
        ];
        let [result, log, signal] =
            sys::wait_readable(fds, limit).map_err(|error| format!("cannot wait: {error}"))?;
        if signal {
            // One `struct signalfd_siginfo`, which starts with the number.
            let mut info = [0; 128];
            self.signals
                .read_exact(&mut info)
                .map_err(|error| format!("cannot read a signal: {error}"))?;
            let number = u32::from_ne_bytes([info[0], info[1], info[2], info[3]]);
            self.stop |= number == sys::SIGTERM as u32;
        }
        for (at, ready) in [result, log].into_iter().enumerate() {
            let Some(pipe) = self.pipes[at].as_mut().filter(|_| ready) else {
                continue;
            };
            let length = match pipe.read(&mut self.chunk) {
                Ok(length) => length,
                Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
                Err(error) => return Err(format!("cannot read a pipe: {error}")),
            };
            let bytes = &self.chunk[..length];
            match (length, at) {
                (0, _) => self.pipes[at] = None,
                (_, 0) => self.result.take(bytes, &mut io::stderr()),
                _ => self.log.take(bytes, &mut io::stderr()),
            }
        }
        Ok(result || log)
    }

    fn ended(&self) -> bool {
        self.pipes.iter().all(Option::is_none)
    }
}

/// Reads the pid that the command left.
fn watched(pidfile: &Path) -> Result<u32, String> {
    let name = pidfile.display();
    let text = fs::read_to_string(pidfile)
        .map_err(|error| format!("cannot read the pidfile {name}: {error}"))?;
    text.trim()
        .parse::<i32>()
        .ok()
        // 0 and below name groups of processes.
        .filter(|pid| *pid > 0)
        .map(|pid| pid as u32)
        .ok_or_else(|| format!("the pidfile {name} holds no pid"))
}

/// The status of an exit, and a fault for any other end.
fn exit_status(what: &str, status: ExitStatus) -> Result<i32, String> {
    status
        .code()
        .ok_or_else(|| format!("{what} ended by {status}"))
}

/// Starts the command, and gives the status with which `run` exits. An error
/// is a fault of `run`, or a task that has no status.
fn run(line: &Line<'_>, stdout: File, stderr: File) -> Result<i32, String> {
    let step = |name: &'static str| move |error: io::Error| format!("cannot {name}: {error}");
    let meta = stdout.metadata().map_err(step("read the file of standard output"))?;
    let bound = line.stdout_keep.next_multiple_of(meta.blksize());
    let (result, result_end) = io::pipe().map_err(step("make a pipe"))?;
    let (log, log_end) = io::pipe().map_err(step("make a pipe"))?;
    sys::adopt_orphans().map_err(step("adopt the task's processes"))?;
    let (signals, mask): (OwnedFd, _) = sys::take_signals().map_err(step("take the signals"))?;
    let mut streams = Streams {
        pipes: [Some(result), Some(log)],
        result: Head::new(stdout, line.stdout, bound, meta.is_file()),
        log: Tail::new(
            "run",
            Ok(stderr),
            line.stderr,
            line.stderr_keep,
            sys::punch_hole,
            &mut io::stderr(),
        ),
        signals: File::from(signals),
        stop: false,
        chunk: vec![0; CHUNK],
    };
    let socket = std::env::var_os("NOTIFY_SOCKET");

    let mut command = Command::new(line.program);
    command
        .args(line.args)
        .stdout(result_end)
        .stderr(log_end)
        .env_remove("NOTIFY_SOCKET");
    sys::hold_back_in_child(&mut command, mask);
    let mut child = command.spawn().map_err(step("start the command"))?;
    // It holds the ends of writing of both pipes.
    drop(command);
    let mut told = false;
    let status = loop {
        if let Some(status) = child.try_wait().map_err(step("wait for the command"))? {
            break status;
        }
        streams.pass(None)?;
        if streams.stop && !told {
            sys::kill(child.id(), sys::SIGTERM);
            told = true;
        }
    };
    if !status.success() {
        let deadline = Instant::now() + PIPES_WAIT;
        while streams.pass(Some(Duration::ZERO))? && Instant::now() < deadline {}
        // A command that a signal ended counts as 128 and the signal's number.
        let signal = status.signal().unwrap_or_default();
        return Ok(status.code().unwrap_or(128 + signal));
    }

    let task = watched(line.pidfile)?;
    // A stop that came while the command ran is for the task too, and at once.
    let mut stopped = streams.stop;
    if stopped {
        sys::kill(task, sys::SIGTERM);
    }
    if let Some(socket) = socket {
        up::notify(&socket)
            .map_err(|e| format!("NOTIFY_SOCKET \"{}\": {e}", socket.to_string_lossy()))?;
    }
    confine::confine(Who::Run(task), &[], false)?;

    let wait = step("wait for the task's process");
    let mut status = None;
    let mut deadline = None;
    loop {
        if status.is_none() {
            // The task's process by its number first: a number that names no
            // child is a fault at once, whatever other children there are.
            let mut ended = sys::ended_child(Some(task)).map_err(wait)?;
            // Each other orphan that has ended.
            while ended.is_none() {
                match sys::ended_child(None).map_err(wait)? {
                    Some((pid, end)) if pid == task => ended = Some((pid, end)),
                    Some(_) => {}
                    None => break,
                }
            }
            if let Some((_, end)) = ended {
                status = Some(end);
                deadline = Some(Instant::now() + PIPES_WAIT);
            }
        }
        if let Some(status) = status {
            if streams.ended() {
                return exit_status("the task's process", status);
            }
        } else if streams.stop && !stopped {
            sys::kill(task, sys::SIGTERM);
            stopped = true;
        }
        let limit = deadline.map(|at: Instant| at.saturating_duration_since(Instant::now()));
        if limit == Some(Duration::ZERO) {
            return Err(format!(
                "a pipe did not end within {} seconds of the task's process",
                PIPES_WAIT.as_secs()
            ));
        }
        streams.pass(limit)?;
    }
}

/// `sealab-tether run`.
pub fn main(args: &[OsString]) -> i32 {
    let line = parse(args).unwrap_or_else(|what| fail(&what));
    let open = |path: &Path| {
        log::open(&mut OpenOptions::new(), path).unwrap_or_else(|error| {
            fail(&format!(
                "\"sealab-tether run\" cannot open {}: {error}",
                path.display()
            ))
        })
    };
    let (stdout, stderr) = (open(line.stdout), open(line.stderr));
    // A kernel that cannot confine starts no task.
    if let Err(what) = confine::supported() {
        let _ = writeln!(io::stderr(), "sealab-tether run: {what}");
        return 1;
    }
    // Before the confinement, whose filter has no `getpid`.
    let own = std::process::id();
    run(&line, stdout, stderr).unwrap_or_else(|what| {
        let _ = writeln!(io::stderr(), "sealab-tether run: {what}");
        sys::kill(own, sys::SIGKILL);
        // The signal has ended the process before this.
        std::process::abort()
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    /// A file in memory, whose second write fails, as on a full disk.
    #[derive(Default)]
    struct Full {
        writes: u32,
        data: Vec<u8>,
        size: u64,
    }

    impl Write for Full {
        fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
            self.writes += 1;
            if self.writes == 2 {
                return Err(io::Error::from_raw_os_error(libc::ENOSPC));
            }
            self.data.extend(bytes);
            Ok(bytes.len())
        }

        fn flush(&mut self) -> io::Result<()> {
            Ok(())
        }
    }

    impl Sink for Full {
        fn resize(&mut self, size: u64) -> io::Result<()> {
            self.size = size;
            Ok(())
        }
    }

    /// A size past the written bytes would read as NUL bytes that were kept.
    #[test]
    fn after_a_failed_write_the_result_takes_no_byte_and_no_size() {
        // The bound is within the bytes, so a whole result would have the count.
        let mut head = Head::new(Full::default(), Path::new("result"), 8, true);
        let mut errors = Vec::new();
        for bytes in [b"first", b"lost!", b"third"] {
            head.take(bytes, &mut errors);
        }
        assert_eq!(head.file.data, b"first");
        assert_eq!(head.file.size, 0, "the size is set");
        let said = String::from_utf8(errors).unwrap();
        assert_eq!(said.lines().count(), 1, "{said}");
        assert!(said.contains("No space left on device"), "{said}");
    }
}
