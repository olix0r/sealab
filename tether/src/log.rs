//! `log`: the end of a stream, in one file of a bounded size.
//!
//! The file only grows, and its size is the count of the bytes that it took.
//! The command frees the whole blocks before the last BYTES bytes, so those
//! stand at their own places, and `SEEK_DATA` from 0 finds where they start. A
//! reader needs no index. A log that renames or truncates its file has a moment
//! in which it can lose the end of a stream, so this one does neither.
//!
//! The writer of the stream must not stop for its log: a write that fails drops
//! its bytes, and the command reads on.
//!
//! The command reads bytes that a task chose, outside every container. So it
//! opens its file, and then confines itself before it reads the first byte, as
//! `confine` says. It opens no file after that: a file that does not open stays
//! closed. The command then says so once, reads its input to the end and drops
//! it, so the writer of the stream does not stop.

#![forbid(unsafe_code)]

use crate::confine::{self, Who};
use crate::{fail, sys};
use std::ffi::OsString;
use std::fs::{self, File, OpenOptions};
use std::io::{self, Read, Seek, SeekFrom, Write};
use std::os::fd::{AsFd, BorrowedFd};
use std::os::unix::fs::{MetadataExt, OpenOptionsExt};
use std::path::Path;
use std::process::{Command, Stdio};

/// The least and the most that `--keep` takes.
pub const KEEP: std::ops::RangeInclusive<u64> = 4096..=1 << 30;

/// The most bytes of one read, and so of one write.
pub const CHUNK: usize = 64 * 1024;

/// The least that one free gives back.
const FREE: u64 = 64 * 1024;

/// What frees blocks: `sys::punch_hole`, or what a test puts in its place.
pub type Punch = fn(BorrowedFd<'_>, u64, u64) -> io::Result<()>;

/// The file of one log.
struct Log {
    file: File,
    keep: u64,
    punch: Punch,
    /// The block size of the file system.
    block: u64,
    /// The file is a regular file. No other has a size or blocks to free.
    regular: bool,
    /// No data of the file lies below this place.
    freed: u64,
    /// The last free failed, so the file takes nothing more once it holds twice
    /// `keep` bytes of data.
    stuck: bool,
}

impl Log {
    fn new(file: File, keep: u64, punch: Punch) -> io::Result<Log> {
        let meta = file.metadata()?;
        // A file of an earlier run has its hole already. A file that knows no
        // `SEEK_DATA` counts as data from its start.
        let freed = match sys::seek_data(file.as_fd(), 0) {
            Ok(at) => at,
            Err(error) if error.raw_os_error() == Some(libc::ENXIO) => meta.len(),
            Err(_) => 0,
        };
        Ok(Log {
            file,
            keep,
            punch,
            block: meta.blksize(),
            regular: meta.is_file(),
            freed,
            stuck: false,
        })
    }

    /// The size of the file. `lseek` gives it: the filter has no `stat`.
    fn size(&self) -> io::Result<u64> {
        if !self.regular {
            return Ok(0);
        }
        (&self.file).seek(SeekFrom::End(0))
    }

    fn append(&mut self, mut bytes: &[u8]) -> io::Result<()> {
        if self.stuck {
            let data = self.size()?.saturating_sub(self.freed);
            let room = (2 * self.keep).saturating_sub(data);
            bytes = &bytes[..bytes.len().min(room as usize)];
        }
        self.file.write_all(bytes)
    }

    /// Frees the blocks before the last `keep` bytes, once they hold `FREE`
    /// bytes or more.
    fn trim(&mut self) -> io::Result<()> {
        let end = self.size()?.saturating_sub(self.keep) / self.block * self.block;
        if end < self.freed + FREE {
            return Ok(());
        }
        let punched = (self.punch)(self.file.as_fd(), self.freed, end - self.freed);
        self.stuck = punched.is_err();
        punched?;
        self.freed = end;
        Ok(())
    }
}

/// Opens a file for appending, and makes it for its owner alone.
pub fn open(options: &mut OpenOptions, path: &Path) -> io::Result<File> {
    options.append(true).mode(0o600).open(path)
}

/// Says on standard error what failed, the first time alone. In the seat,
/// standard error holds the task's bytes too, and each line of the tether begins
/// with `sealab: `.
pub fn say(
    errors: &mut impl Write,
    command: &str,
    said: &mut bool,
    what: &str,
    error: &io::Error,
) {
    if !std::mem::replace(said, true) {
        let who = match command {
            "seat" => "sealab: ".to_string(),
            _ => format!("sealab-tether {command}: "),
        };
        // One write, so that no other writer cuts the line. A reader of the
        // message that is gone is no error of the command.
        let _ = errors.write_all(format!("{who}{what}: {error}\n").as_bytes());
    }
}

/// A stream that goes into a file which keeps its end, for `log`, `run` and the
/// seat.
pub struct Tail {
    /// The command whose name each message has.
    command: &'static str,
    /// Absent when the file did not open, so the bytes are dropped.
    log: Option<Log>,
    /// A failed write, and a failed free, have each been said.
    lost: bool,
    held: bool,
    write: String,
    free: String,
}

impl Tail {
    /// `file` is what the open of `path` gave.
    pub fn new(
        command: &'static str,
        file: io::Result<File>,
        path: &Path,
        keep: u64,
        punch: Punch,
        errors: &mut impl Write,
    ) -> Tail {
        let write = format!("cannot write {}, and drops what it cannot", path.display());
        let free = format!(
            "cannot free blocks of {}, which takes nothing more once it holds {} bytes of data",
            path.display(),
            2 * keep
        );
        let mut lost = false;
        let log = file
            .and_then(|file| Log::new(file, keep, punch))
            .map_err(|error| say(errors, command, &mut lost, &write, &error))
            .ok();
        Tail {
            command,
            log,
            lost,
            held: false,
            write,
            free,
        }
    }

    pub fn trim(&mut self, errors: &mut impl Write) {
        if let Some(Err(error)) = self.log.as_mut().map(Log::trim) {
            say(errors, self.command, &mut self.held, &self.free, &error);
        }
    }

    pub fn take(&mut self, bytes: &[u8], errors: &mut impl Write) {
        let Some(log) = &mut self.log else { return };
        if let Err(error) = log.append(bytes) {
            say(errors, self.command, &mut self.lost, &self.write, &error);
        }
        // A write that failed for a full disk leaves blocks to free.
        self.trim(errors);
    }
}

/// Appends `input` to the file at `path` until its end. `confine` runs between
/// the open of the file and the first read.
fn keep(
    mut input: impl Read,
    path: &Path,
    keep: u64,
    punch: Punch,
    confine: impl FnOnce() -> Result<(), String>,
    mut errors: impl Write,
) -> Result<(), String> {
    let file = open(OpenOptions::new().create(true), path);
    let mut tail = Tail::new("log", file, path, keep, punch, &mut errors);
    confine()?;
    // Before the first append: a file of an earlier run can be full, and only a
    // free that fails tells.
    tail.trim(&mut errors);
    let mut chunk = vec![0; CHUNK];
    loop {
        let length = match input.read(&mut chunk) {
            Ok(0) => return Ok(()),
            Ok(length) => length,
            Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
            Err(error) => return Err(format!("cannot read standard input: {error}")),
        };
        tail.take(&chunk[..length], &mut errors);
    }
}

/// Fails when the kernel cannot give the confinement. A run of `log --keep`
/// over no input confines itself, so this process stays as it is.
fn confines() -> Result<(), String> {
    let step = |error: io::Error| format!("cannot try the confinement: {error}");
    let out = Command::new(std::env::current_exe().map_err(step)?)
        .args(["log", "--keep", &KEEP.start().to_string(), "/dev/null"])
        .stdin(Stdio::null())
        .output()
        .map_err(step)?;
    if out.status.success() {
        return Ok(());
    }
    let said = String::from_utf8_lossy(&out.stderr);
    Err(match said.trim_end().strip_prefix("sealab-tether log: ") {
        Some(what) => what.to_string(),
        // The kernel killed it, so it says nothing.
        None => format!("cannot try the confinement: {}", out.status),
    })
}

/// Makes a file in `dir`, does to it what `keep` does to a log, and removes it.
/// An error names the step.
fn check(dir: &Path, punch: Punch) -> Result<(), (String, io::Error)> {
    let path = dir.join(format!(".sealab-tether-log-check-{}", std::process::id()));
    let step = |name: &str| {
        let name = format!("cannot {name} {}", dir.display());
        move |error| (name, error)
    };
    let file = open(OpenOptions::new().create_new(true), &path).map_err(step("make a file in"))?;
    let tried = try_file(&file, punch).map_err(|(name, error)| step(name)(error));
    let removed = fs::remove_file(&path).map_err(step("remove the file in"));
    tried.and(removed)
}

fn try_file(mut file: &File, punch: Punch) -> Result<(), (&'static str, io::Error)> {
    let step = |name| move |error| (name, error);
    let block = file.metadata().map_err(step("read a file in"))?.blksize();
    // Two parts, of whole blocks each: one to free, and one to keep.
    let part = block.max(FREE);
    let bytes = vec![b'x'; 2 * part as usize];
    file.write_all(&bytes)
        .map_err(step("append to a file in"))?;
    punch(file.as_fd(), 0, part).map_err(step("free blocks of a file in"))?;
    let seek = step("find the first kept byte of a file in");
    let first = sys::seek_data(file.as_fd(), 0).map_err(seek)?;
    let size = file.metadata().map_err(seek)?.len();
    if (first, size) != (part, 2 * part) {
        let wrong = format!(
            "the data starts at {first} of {size} bytes, not at {part} of {}",
            2 * part
        );
        return Err(seek(io::Error::other(wrong)));
    }
    Ok(())
}

/// A `BYTES` of the line: digits alone, within `KEEP`.
pub fn bytes(text: &str) -> Option<u64> {
    Some(text)
        // `parse` alone takes a sign.
        .filter(|text| text.bytes().all(|b| b.is_ascii_digit()))
        .and_then(|text| text.parse().ok())
        .filter(|bytes| KEEP.contains(bytes))
}

/// `sealab-tether log`.
pub fn main(args: &[OsString]) -> i32 {
    let words: Vec<Option<&str>> = args.iter().map(|arg| arg.to_str()).collect();
    let ended = match words[..] {
        [Some("--keep"), text, _] => {
            let Some(bytes) = text.and_then(bytes) else {
                fail(&format!(
                    "\"sealab-tether log --keep\" takes a whole number of bytes from {} to {}, not \"{}\"",
                    KEEP.start(),
                    KEEP.end(),
                    args[1].to_string_lossy()
                ));
            };
            let input = io::stdin().lock();
            keep(
                input,
                Path::new(&args[2]),
                bytes,
                sys::punch_hole,
                || confine::confine(Who::Log, &[], false),
                io::stderr(),
            )
        }
        [Some("--check"), _] => confines().and_then(|()| {
            check(Path::new(&args[1]), sys::punch_hole)
                .map_err(|(what, error)| format!("{what}: {error}"))
        }),
        _ => fail("\"sealab-tether log\" takes --keep BYTES FILE, or --check DIR"),
    };
    match ended {
        Ok(()) => 0,
        Err(what) => {
            let _ = writeln!(io::stderr(), "sealab-tether log: {what}");
            1
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::path::PathBuf;
    use std::sync::atomic::{AtomicBool, Ordering};

    const BYTES: u64 = 4096;

    /// A file system that frees no block.
    fn refuses(_: BorrowedFd<'_>, _: u64, _: u64) -> io::Result<()> {
        Err(io::Error::from_raw_os_error(libc::EOPNOTSUPP))
    }

    fn path(test: &str) -> PathBuf {
        let name = format!("sealab-tether-log-unit-{}-{test}", std::process::id());
        std::env::temp_dir().join(name)
    }

    /// Runs `keep` with no free of blocks, and gives what it says.
    fn without_free(path: &Path, bytes: u64) -> String {
        let input = vec![b'x'; 10 * CHUNK];
        let mut errors = Vec::new();
        keep(&input[..], path, bytes, refuses, || Ok(()), &mut errors).unwrap();
        String::from_utf8(errors).unwrap()
    }

    #[test]
    fn with_no_free_of_blocks_the_file_stops_at_twice_the_bytes() {
        let path = path("stops");
        let size = || fs::metadata(&path).unwrap().len();
        let said = without_free(&path, BYTES);
        // The first free is due after two reads, which are more than the bound.
        assert_eq!(size(), 2 * CHUNK as u64);
        assert_eq!(said.lines().count(), 1, "{said}");
        assert!(said.contains("cannot free blocks"), "{said}");
        let stops = "which takes nothing more once it holds 8192 bytes of data";
        assert!(said.contains(stops), "{said}");
        // Here the bound falls within a read.
        fs::remove_file(&path).unwrap();
        without_free(&path, 100_000);
        assert_eq!(size(), 200_000);
        // A hole that an earlier run left is no data.
        File::create(&path).unwrap().set_len(1 << 20).unwrap();
        without_free(&path, BYTES);
        assert_eq!(size(), (1 << 20) + 2 * CHUNK as u64);
        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn with_no_free_of_blocks_a_later_run_appends_nothing_to_a_full_file() {
        let path = path("later");
        let size = || fs::metadata(&path).unwrap().len();
        without_free(&path, BYTES);
        let full = size();
        let said = without_free(&path, BYTES);
        assert_eq!(size(), full);
        assert_eq!(said.lines().count(), 1, "{said}");
        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn a_failed_free_is_tried_again_as_the_input_goes_on() {
        static FAILED: AtomicBool = AtomicBool::new(false);
        fn fails_once(file: BorrowedFd<'_>, at: u64, length: u64) -> io::Result<()> {
            if FAILED.swap(true, Ordering::Relaxed) {
                sys::punch_hole(file, at, length)
            } else {
                refuses(file, at, length)
            }
        }
        // The first free is due before the file holds twice this, so a file
        // whose free is not tried again stops there.
        let keep_bytes = 100_000;
        let path = path("retries");
        // No two reads of this input are alike.
        let input: Vec<u8> = (0..10 * CHUNK).map(|i| (i % 251) as u8).collect();
        let mut errors = Vec::new();
        keep(
            &input[..],
            &path,
            keep_bytes,
            fails_once,
            || Ok(()),
            &mut errors,
        )
        .unwrap();
        let said = String::from_utf8(errors).unwrap();
        let text = fs::read(&path).unwrap();
        fs::remove_file(&path).unwrap();
        assert!(text.len() as u64 > 2 * keep_bytes, "{}", text.len());
        let end = keep_bytes as usize;
        assert!(
            text[text.len() - end..] == input[input.len() - end..],
            "the last bytes differ"
        );
        assert_eq!(said.lines().count(), 1, "{said}");
        assert!(said.contains("cannot free blocks"), "{said}");
    }

    /// What `check` with `punch` says of a directory, which it leaves empty.
    fn refusal(test: &str, punch: Punch) -> (String, PathBuf) {
        let dir = path(test);
        fs::create_dir(&dir).unwrap();
        let (step, _) = check(&dir, punch).unwrap_err();
        // It removes an empty directory alone.
        fs::remove_dir(&dir).unwrap();
        (step, dir)
    }

    #[test]
    fn check_refuses_a_file_system_that_fails_a_free() {
        let (step, dir) = refusal("fails", refuses);
        let expected = format!("cannot free blocks of a file in {}", dir.display());
        assert_eq!(step, expected);
    }

    #[test]
    fn check_refuses_a_file_system_whose_free_keeps_the_data() {
        let (step, dir) = refusal("keeps", |_, _, _| Ok(()));
        let expected = format!(
            "cannot find the first kept byte of a file in {}",
            dir.display()
        );
        assert_eq!(step, expected);
    }
}
