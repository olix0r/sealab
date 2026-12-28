//! The end of a stream, in one file of a bounded size.
//!
//! The file only grows, and its size is the count of the bytes that it took.
//! `Tail` frees the whole blocks before the last `keep` bytes, so those stand at
//! their own places, and `SEEK_DATA` from 0 finds where they start. A reader
//! needs no index. A log that renames or truncates its file has a moment in
//! which it can lose the end of a stream, so this one does neither.
//!
//! The writer of the stream must not stop for its log: a write that fails drops
//! its bytes, and the next ones are tried again.

#![forbid(unsafe_code)]

use crate::sys;
use std::fs::{File, OpenOptions};
use std::io::{self, Seek, SeekFrom, Write};
use std::os::fd::{AsFd, BorrowedFd};
use std::os::unix::fs::MetadataExt;
use std::path::Path;

/// The least and the most bytes that a file keeps.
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

/// Opens a file for appending. It makes no file: the path must exist.
pub fn open(path: &Path) -> io::Result<File> {
    OpenOptions::new().append(true).open(path)
}

/// Says on standard error what failed, the first time alone. Standard error
/// holds the task's bytes too, and each line of the tether begins with
/// `sealab: `.
pub fn say(errors: &mut impl Write, said: &mut bool, what: &str, error: &io::Error) {
    if !std::mem::replace(said, true) {
        // One write, so that no other writer cuts the line. A reader of the
        // message that is gone is no error of the tether.
        let _ = errors.write_all(format!("sealab: {what}: {error}\n").as_bytes());
    }
}

/// A stream that goes into a file which keeps its end.
pub struct Tail {
    /// Absent when the file cannot be read, so the bytes are dropped.
    log: Option<Log>,
    /// A failed write, and a failed free, have each been said.
    lost: bool,
    held: bool,
    write: String,
    free: String,
}

impl Tail {
    /// `file` is the open file of `path`.
    pub fn new(file: File, path: &Path, keep: u64, punch: Punch, errors: &mut impl Write) -> Tail {
        let write = format!("cannot write {}, and drops what it cannot", path.display());
        let free = format!(
            "cannot free blocks of {}, which takes nothing more once it holds {} bytes of data",
            path.display(),
            2 * keep
        );
        let mut lost = false;
        let log = Log::new(file, keep, punch)
            .map_err(|error| say(errors, &mut lost, &write, &error))
            .ok();
        Tail {
            log,
            lost,
            held: false,
            write,
            free,
        }
    }

    pub fn trim(&mut self, errors: &mut impl Write) {
        if let Some(Err(error)) = self.log.as_mut().map(Log::trim) {
            say(errors, &mut self.held, &self.free, &error);
        }
    }

    pub fn take(&mut self, bytes: &[u8], errors: &mut impl Write) {
        let Some(log) = &mut self.log else { return };
        if let Err(error) = log.append(bytes) {
            say(errors, &mut self.lost, &self.write, &error);
        }
        // A write that failed for a full disk leaves blocks to free.
        self.trim(errors);
    }
}

/// A count of bytes to keep: digits alone, within `KEEP`.
pub fn bytes(text: &str) -> Option<u64> {
    Some(text)
        // `parse` alone takes a sign.
        .filter(|text| text.bytes().all(|b| b.is_ascii_digit()))
        .and_then(|text| text.parse().ok())
        .filter(|bytes| KEEP.contains(bytes))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;
    use std::io::Read;
    use std::os::unix::fs::OpenOptionsExt;
    use std::path::PathBuf;
    use std::process::Command;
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

    /// Takes `input` in reads of `CHUNK` into the file at `path`, and gives what
    /// the tail says.
    fn take(path: &Path, bytes: u64, punch: Punch, input: &[u8]) -> String {
        OpenOptions::new()
            .append(true)
            .create(true)
            .open(path)
            .unwrap();
        let file = open(path).unwrap();
        let mut errors = Vec::new();
        let mut tail = Tail::new(file, path, bytes, punch, &mut errors);
        for read in input.chunks(CHUNK) {
            tail.take(read, &mut errors);
        }
        String::from_utf8(errors).unwrap()
    }

    #[test]
    fn with_no_free_of_blocks_the_file_stops_at_twice_the_bytes() {
        let path = path("stops");
        let size = || fs::metadata(&path).unwrap().len();
        let input = vec![b'x'; 10 * CHUNK];
        let said = take(&path, BYTES, refuses, &input);
        // The first free is due after two reads, which are more than the bound.
        assert_eq!(size(), 2 * CHUNK as u64);
        assert_eq!(said.lines().count(), 1, "{said}");
        assert!(said.starts_with("sealab: cannot free blocks"), "{said}");
        let stops = "which takes nothing more once it holds 8192 bytes of data";
        assert!(said.contains(stops), "{said}");
        // Here the bound falls within a read.
        fs::remove_file(&path).unwrap();
        take(&path, 100_000, refuses, &input);
        assert_eq!(size(), 200_000);
        // A hole that stands in the file is no data.
        File::create(&path).unwrap().set_len(1 << 20).unwrap();
        take(&path, BYTES, refuses, &input);
        assert_eq!(size(), (1 << 20) + 2 * CHUNK as u64);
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
        let said = take(&path, keep_bytes, fails_once, &input);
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

    /// A FIFO with no reader refuses a write, and takes the next one when a
    /// reader is there again.
    #[test]
    fn a_write_after_a_failed_one_is_tried_again() {
        let path = path("again");
        let made = Command::new("mkfifo").arg(&path).status().unwrap();
        assert!(made.success());
        let reader = || {
            OpenOptions::new()
                .read(true)
                .custom_flags(libc::O_NONBLOCK)
                .open(&path)
                .unwrap()
        };
        let reads = |reader: &mut File| {
            let mut got = [0; 16];
            let length = reader.read(&mut got).unwrap();
            got[..length].to_vec()
        };
        let mut first = reader();
        let file = open(&path).unwrap();
        let mut errors = Vec::new();
        let mut tail = Tail::new(file, &path, BYTES, sys::punch_hole, &mut errors);
        tail.take(b"first", &mut errors);
        assert_eq!(reads(&mut first), b"first");
        drop(first);
        // A child of another test holds each descriptor until its exec, so the
        // first reader can stay past its drop.
        while errors.is_empty() {
            tail.take(b"lost!", &mut errors);
            std::thread::sleep(std::time::Duration::from_millis(5));
        }
        let mut second = reader();
        tail.take(b"third", &mut errors);
        let got = reads(&mut second);
        fs::remove_file(&path).unwrap();
        assert!(got.ends_with(b"third"), "{got:?}");
        let said = String::from_utf8(errors).unwrap();
        assert!(said.contains("Broken pipe"), "{said}");
        assert_eq!(said.lines().count(), 1, "{said}");
    }
}
