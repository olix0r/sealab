//! The two streams of a task, from their pipes to their two files, and the
//! task's process. The seat keeps both.
//!
//! The file of standard output keeps the first bytes, and the file of standard
//! error the last ones, as `log` says. The size of each counts the bytes, but
//! for the file of standard output after a failed write.

#![forbid(unsafe_code)]

use crate::caller::{self, Caller};
use crate::log::{self, Tail, CHUNK};
use crate::{seat, sys};
use std::fs::{self, File};
use std::io::{self, PipeReader, PipeWriter, Read, Write};
use std::os::fd::{AsFd, BorrowedFd, OwnedFd};
use std::os::unix::fs::MetadataExt;
use std::path::Path;
use std::process::ExitStatus;
use std::time::{Duration, Instant};

/// How long both pipes have to end after the task's process, and how long
/// `drain` reads them after a start that failed.
pub const PIPES_WAIT: Duration = Duration::from_secs(2);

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
    /// Why the file does not hold the result, when a write of it failed.
    fn cut(&self) -> Option<&'static str> {
        self.failed
            .then_some("the result is cut: a write of it failed")
    }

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
                log::say(errors, &mut self.said, &self.what, &error);
            }
        }
        // The size tells a reader of the bytes past the bound. After a failed
        // write it would give NUL bytes that read as kept.
        if self.regular && !self.failed && self.count > self.bound {
            if let Err(error) = self.file.resize(self.count) {
                log::say(errors, &mut self.said, &self.what, &error);
            }
        }
    }
}

/// The two streams of the task, from their pipes to their files, and the
/// signals that come meanwhile. The seat adds the facts of the task's network,
/// and the client of an attached task.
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
    /// Takes each byte of both pipes after its file, for an attached task.
    pub caller: Option<Caller>,
    signals: File,
    /// A SIGTERM has come.
    pub stop: bool,
    chunk: Vec<u8>,
}

impl Streams {
    /// Why the file of standard output does not hold the result, when a write
    /// of it failed, as on a full disk. The task ran on, and its status says
    /// nothing of the file, so the seat fails in place of a whole end.
    pub fn cut(&self) -> Option<&'static str> {
        self.result.cut()
    }

    /// Makes the two pipes of a task, and gives their ends of writing. Each
    /// stream is its file, the path of it and the bytes to keep.
    pub fn new(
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
        let mut tail = Tail::new(
            stderr,
            stderr_path,
            stderr_keep,
            sys::punch_hole,
            &mut io::stderr(),
        );
        // Before the first append: the file may hold bytes past its bound, and
        // only a free that fails tells the tail to stop there.
        tail.trim(&mut io::stderr());
        let streams = Streams {
            pipes: [Some(result), Some(log), None],
            result: Head::new(file, path, bound, meta.is_file()),
            log: tail,
            facts: None,
            words: None,
            caller: None,
            signals: File::from(signals),
            stop: false,
            chunk: vec![0; CHUNK],
        };
        Ok((streams, result_end, log_end))
    }

    /// The caller has not taken each byte, so neither pipe of the task is read.
    pub fn full(&self) -> bool {
        self.caller.as_ref().is_some_and(Caller::full)
    }

    /// Waits for `limit` at most, or with no bound, and takes what has come.
    /// `true` says that a pipe gave bytes or its end.
    pub fn pass(&mut self, limit: Option<Duration>) -> Result<bool, String> {
        let full = self.full();
        let [result, log, facts] = &self.pipes;
        let [connection, input] = self
            .caller
            .as_ref()
            .map_or([(None, 0), (None, 0)], Caller::watch);
        fn read(pipe: Option<BorrowedFd<'_>>) -> (Option<BorrowedFd<'_>>, i16) {
            (pipe, libc::POLLIN)
        }
        let fds = [
            read(result.as_ref().filter(|_| !full).map(|pipe| pipe.as_fd())),
            read(log.as_ref().filter(|_| !full).map(|pipe| pipe.as_fd())),
            read(facts.as_ref().map(|pipe| pipe.as_fd())),
            read(Some(self.signals.as_fd())),
            connection,
            input,
        ];
        let seen = sys::wait(fds, limit).map_err(|error| format!("cannot wait: {error}"))?;
        let [result, log, facts, signal] = [0, 1, 2, 3].map(|at| seen[at] != 0);
        let connection = seen[4];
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
            if let (Some(caller), Some(kind)) =
                (&mut self.caller, [caller::STDOUT, caller::STDERR].get(at))
            {
                // The file takes the bytes below, before the send of `serve`.
                caller.queue(*kind, bytes);
            }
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
        if let Some(caller) = &mut self.caller {
            caller.serve(connection);
        }
        Ok(result || log || facts)
    }

    /// Takes what the pipes hold now, and waits for no end of theirs. The
    /// connection of an attached task gets what they hold, unless its receiver
    /// is still behind after `PIPES_WAIT`: a full receiver would hold the pipes.
    pub fn drain(&mut self) -> Result<(), String> {
        let mut deadline = Instant::now() + PIPES_WAIT;
        loop {
            // A pass that starts full reads neither pipe of the task, so its
            // `false` does not say that they are empty, also when it leaves
            // room.
            let full = self.full();
            // A full receiver gets the time that is left.
            let limit = match full {
                true => deadline.saturating_duration_since(Instant::now()),
                false => Duration::ZERO,
            };
            let more = self.pass(Some(limit))?;
            if Instant::now() >= deadline {
                if !self.full() {
                    if !full {
                        break;
                    }
                    continue;
                }
                // What the pipes hold then goes to the files alone.
                self.caller.iter_mut().for_each(Caller::drop_connection);
                deadline = Instant::now() + PIPES_WAIT;
            } else if !more && !full && !self.full() {
                break;
            }
        }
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
        assert!(head.cut().is_some(), "the result reads as whole");
        let said = String::from_utf8(errors).unwrap();
        assert_eq!(said.lines().count(), 1, "{said}");
        assert!(said.contains("No space left on device"), "{said}");
    }
}
