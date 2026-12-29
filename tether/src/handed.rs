//! The start of an attached task whose Linker hands the tether the connection
//! to the caller: `SEALAB_TETHER_CALLER` is the path of `SEALAB_TETHER_LINKER`.
//!
//! The tether connects to the Linker at that path at its start, before the
//! runtime, and takes the connection there, with what the Linker has read from
//! it. While no Linker listens at the path, and after one that goes before the
//! end of the start, the tether tries its connect again, for `LINKER_WAIT` in
//! all.
//!
//! After the start the tether reads nothing from the Linker, and says nothing
//! to it. A start that fails says to the Linker what the caller got.

#![forbid(unsafe_code)]

use crate::seat::say;
use crate::sys;
use crate::wire::{FromLinker, ToLinker, HANDED_VERSION, MAX_EARLY};
use std::ffi::OsStr;
use std::io;
use std::os::fd::{AsFd, OwnedFd};
use std::path::Path;
use std::time::{Duration, Instant};

/// How long a start waits for its Linker.
const LINKER_WAIT: Duration = Duration::from_secs(10);

/// The time between two tries to connect.
const CONNECT_PAUSE: Duration = Duration::from_millis(100);

/// The connection to the Linker of the start. The tether holds it until it
/// exits, so its end tells the Linker that the tether has gone.
pub struct Linker(OwnedFd);

/// What a start takes: the Linker, the connection to the caller, and the first
/// bytes of the caller's frames.
pub struct Handed {
    pub linker: Linker,
    pub caller: OwnedFd,
    pub early: Vec<u8>,
}

/// One connection to a Linker.
struct Line {
    linker: OwnedFd,
    /// The Linker has said its version.
    greeted: bool,
}

/// What one record of the Linker leaves to do.
enum Next {
    Wait,
    Done,
    Leave,
}

/// Takes the connection to the caller from the Linker at `path`.
pub fn take(path: &OsStr) -> Result<Handed, String> {
    let until = Instant::now() + LINKER_WAIT;
    let mut line: Option<Line> = None;
    // A Linker that goes after this record leaves the connection to the caller
    // with the tether.
    let mut caller = None;
    loop {
        if line.is_none() {
            line = sys::connect_unix(Path::new(path), libc::SOCK_SEQPACKET)
                .ok()
                .map(|linker| Line {
                    linker,
                    greeted: false,
                });
        }
        let mut left = until.saturating_duration_since(Instant::now());
        if left.is_zero() {
            let wait = LINKER_WAIT.as_secs();
            return Err(format!(
                "no Linker handed the tether the caller within {wait} s"
            ));
        }
        if line.is_none() {
            left = left.min(CONNECT_PAUSE);
        }
        let fd = line.as_ref().map(|line| line.linker.as_fd());
        let [ready] = sys::wait_readable([fd], Some(left))
            .map_err(|error| format!("cannot wait for a Linker: {error}"))?;
        let Some(open) = line.as_mut().filter(|_| ready) else {
            continue;
        };
        match open.hear(&mut caller) {
            Next::Wait => {}
            Next::Leave => line = None,
            Next::Done => {
                let (caller, early) =
                    caller.ok_or("the Linker gave no connection to the caller")?;
                let linker = Linker(line.expect("a Linker said it").linker);
                return Ok(Handed {
                    linker,
                    caller,
                    early,
                });
            }
        }
    }
}

impl Line {
    /// Reads the one record that waits.
    fn hear(&mut self, caller: &mut Option<(OwnedFd, Vec<u8>)>) -> Next {
        // The longest record is a `Caller`.
        let mut buf = [0u8; 1 + MAX_EARLY];
        let (length, mut passed) = match sys::recv(self.linker.as_fd(), &mut buf) {
            Ok((0, _)) | Err(_) => return Next::Leave,
            Ok(record) => record,
        };
        match FromLinker::decode(&buf[..length]) {
            Ok(FromLinker::Version { version }) if version == HANDED_VERSION => {
                self.greeted = true;
                self.say_to_linker(ToLinker::Start)
            }
            // A Linker of another version learns this one.
            Ok(FromLinker::Version { .. }) => {
                let version = HANDED_VERSION;
                self.say_to_linker(ToLinker::Version { version });
                say("the Linker speaks another version");
                Next::Leave
            }
            Ok(FromLinker::Caller { input }) if self.greeted && passed.len() == 1 => {
                *caller = passed.pop().map(|fd| (fd, input));
                Next::Wait
            }
            Ok(FromLinker::Done) if self.greeted => Next::Done,
            _ => {
                say("the Linker sent a record that the tether does not take");
                Next::Leave
            }
        }
    }

    fn say_to_linker(&self, record: ToLinker) -> Next {
        match send(&self.linker, record) {
            Ok(()) => Next::Wait,
            Err(_) => Next::Leave,
        }
    }
}

impl Linker {
    /// Tells the Linker that the start failed, after what the caller got.
    pub fn failed(&self, said: u8) {
        let _ = send(&self.0, ToLinker::Failed { said });
    }
}

fn send(linker: &OwnedFd, record: ToLinker) -> io::Result<()> {
    sys::send(linker.as_fd(), &record.encode(), &[])
}
