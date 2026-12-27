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
use crate::{fail, seat, sys, up};
use std::ffi::OsString;
use std::fs::{self, File, OpenOptions};
use std::io::{self, PipeReader, PipeWriter, Read, Write};
use std::os::fd::{AsFd, OwnedFd};
use std::os::unix::fs::MetadataExt;
use std::os::unix::process::ExitStatusExt;
use std::path::Path;
use std::process::{Command, ExitStatus};
use std::time::{Duration, Instant};

/// How long both pipes have to end after the task's process, and how long
/// `drain` reads them after a start that failed.
pub const PIPES_WAIT: Duration = Duration::from_secs(2);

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
    /// The command whose name each message has.
    command: &'static str,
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
    fn new(command: &'static str, file: F, path: &Path, bound: u64, regular: bool) -> Head<F> {
        Head {
            command,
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
                log::say(errors, self.command, &mut self.said, &self.what, &error);
            }
        }
        // The size tells a reader of the bytes past the bound. After a failed
        // write it would give NUL bytes that read as kept.
        if self.regular && !self.failed && self.count > self.bound {
            if let Err(error) = self.file.resize(self.count) {
                log::say(errors, self.command, &mut self.said, &self.what, &error);
            }
        }
    }
}

/// The two streams of the task, from their pipes to their files, and the
/// signals that come meanwhile. The seat adds the facts of the task's network.
pub struct Streams {
    /// Standard output, standard error and the facts. A pipe that has ended, or
    /// that was never there, is absent.
    pub pipes: [Option<PipeReader>; 3],
    result: Head<File>,
    pub log: Tail,
    /// Takes what the third pipe gives.
    pub facts: Option<seat::Facts>,
    /// The last bytes of standard error, while the seat asks for them.
    pub words: Option<Vec<u8>>,
    signals: File,
    /// A SIGTERM has come.
    pub stop: bool,
    chunk: Vec<u8>,
}

impl Streams {
    /// Makes the two pipes of a task, and gives their ends of writing. Each
    /// stream is its file, the path of it and the bytes to keep. `command`
    /// names the caller in each message.
    pub fn new(
        command: &'static str,
        stdout: (File, &Path, u64),
        stderr: (File, &Path, u64),
        signals: OwnedFd,
    ) -> io::Result<(Streams, PipeWriter, PipeWriter)> {
        let (file, path, keep) = stdout;
        let meta = file.metadata()?;
        let bound = keep.next_multiple_of(meta.blksize());
        let (result, result_end) = io::pipe()?;
        let (log, log_end) = io::pipe()?;
        let (stderr, stderr_path, stderr_keep) = stderr;
        let streams = Streams {
            pipes: [Some(result), Some(log), None],
            result: Head::new(command, file, path, bound, meta.is_file()),
            log: Tail::new(
                command,
                Ok(stderr),
                stderr_path,
                stderr_keep,
                sys::punch_hole,
                &mut io::stderr(),
            ),
            facts: None,
            words: None,
            signals: File::from(signals),
            stop: false,
            chunk: vec![0; CHUNK],
        };
        Ok((streams, result_end, log_end))
    }

    /// Waits for `limit` at most, or with no bound, and takes what has come.
    /// `true` says that a pipe gave bytes or its end.
    pub fn pass(&mut self, limit: Option<Duration>) -> Result<bool, String> {
        let [result, log, facts] = &self.pipes;
        let fds = [
            result.as_ref().map(|pipe| pipe.as_fd()),
            log.as_ref().map(|pipe| pipe.as_fd()),
            facts.as_ref().map(|pipe| pipe.as_fd()),
            Some(self.signals.as_fd()),
        ];
        let [result, log, facts, signal] =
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
        for (at, ready) in [result, log, facts].into_iter().enumerate() {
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
                (_, 1) => {
                    self.log.take(bytes, &mut io::stderr());
                    if let Some(words) = &mut self.words {
                        words.extend_from_slice(bytes);
                        words.drain(..words.len().saturating_sub(seat::SAID));
                    }
                }
                _ => {
                    if let Some(facts) = &mut self.facts {
                        facts.take(bytes, &mut io::stderr());
                    }
                }
            }
        }
        Ok(result || log || facts)
    }

    /// Takes what the pipes hold now, and waits for no end of theirs.
    pub fn drain(&mut self) -> Result<(), String> {
        let deadline = Instant::now() + PIPES_WAIT;
        while self.pass(Some(Duration::ZERO))? && Instant::now() < deadline {}
        Ok(())
    }

    /// Both pipes of the task have ended.
    pub fn ended(&self) -> bool {
        self.pipes[..2].iter().all(Option::is_none)
    }
}

/// Reads the pid that the command left.
pub fn watched(pidfile: &Path) -> Result<u32, String> {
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

/// The end of the task's process, when it has ended. Each other child that
/// has ended is reaped on the way, and `other` learns its pid.
pub fn reap(task: u32, mut other: impl FnMut(u32)) -> io::Result<Option<ExitStatus>> {
    // The task's process by its number first: a number that names no child is
    // a fault at once, whatever other children there are.
    let mut ended = sys::ended_child(Some(task))?;
    // Each other orphan that has ended.
    while ended.is_none() {
        match sys::ended_child(None)? {
            Some((pid, end)) if pid == task => ended = Some((pid, end)),
            Some((pid, _)) => other(pid),
            None => break,
        }
    }
    Ok(ended.map(|(_, end)| end))
}

/// Starts the command, and gives the status with which `run` exits. An error
/// is a fault of `run`, or a task that has no status.
fn run(line: &Line<'_>, stdout: File, stderr: File) -> Result<i32, String> {
    let step = |name: &'static str| move |error: io::Error| format!("cannot {name}: {error}");
    sys::adopt_orphans().map_err(step("adopt the task's processes"))?;
    let (signals, mask): (OwnedFd, _) = sys::take_signals().map_err(step("take the signals"))?;
    let (mut streams, result_end, log_end) = Streams::new(
        "run",
        (stdout, line.stdout, line.stdout_keep),
        (stderr, line.stderr, line.stderr_keep),
        signals,
    )
    .map_err(step("make the two streams"))?;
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
        streams.drain()?;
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
            if let Some(end) = reap(task, |_| {}).map_err(wait)? {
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
        let mut head = Head::new("run", Full::default(), Path::new("result"), 8, true);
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
