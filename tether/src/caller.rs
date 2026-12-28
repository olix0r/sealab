//! The connection of an attached task to its caller, as the seat holds it: the
//! bytes of both streams go out in frames, and the frames of standard input go
//! into the task's pipe.
//!
//! A frame is one byte of kind, four bytes of length with the high byte first,
//! and the payload.
//!
//! No call here waits. The connection and the input pipe do not block, so the
//! loop of the seat still takes a signal while a receiver is full.

#![forbid(unsafe_code)]

use crate::log::CHUNK;
use crate::sys;
use std::ffi::OsStr;
use std::fs::File;
use std::io::{self, PipeReader, PipeWriter, Read, Write};
use std::os::fd::{AsFd, BorrowedFd, OwnedFd};
use std::os::unix::net::UnixStream;

/// The kinds of the frames of the two streams, and of standard input.
pub const STDOUT: u8 = 1;
pub const STDERR: u8 = 2;
pub const STDIN: u8 = 5;

/// The most bytes of a frame of standard input.
pub const MOST: u32 = 1 << 20;

/// The bytes of a kind and a length.
const HEADER: usize = 5;

/// Where the read of the frames stands.
#[derive(Default)]
struct Frames {
    header: [u8; HEADER],
    /// The bytes of the header that have come.
    have: usize,
    /// The bytes of the payload that have not come.
    left: u32,
}

impl Frames {
    /// Puts the input that `bytes` hold into `input`, and sets `over` at the
    /// empty frame. `false` says that a frame cannot be read.
    fn take(&mut self, mut bytes: &[u8], input: &mut Vec<u8>, over: &mut bool) -> bool {
        while !bytes.is_empty() {
            if self.left > 0 {
                let length = bytes.len().min(self.left as usize);
                input.extend_from_slice(&bytes[..length]);
                self.left -= length as u32;
                bytes = &bytes[length..];
                continue;
            }
            let length = bytes.len().min(HEADER - self.have);
            self.header[self.have..self.have + length].copy_from_slice(&bytes[..length]);
            self.have += length;
            bytes = &bytes[length..];
            if self.have == HEADER {
                self.have = 0;
                let [kind, length @ ..] = self.header;
                self.left = u32::from_be_bytes(length);
                if kind != STDIN || self.left > MOST {
                    return false;
                }
                *over |= self.left == 0;
            }
        }
        true
    }
}

pub struct Caller {
    /// Absent once the connection has ended, or the tether has dropped it.
    connection: Option<File>,
    /// The frames that the connection has not taken, from `sent` on.
    out: Vec<u8>,
    sent: usize,
    /// The pipe that is the task's standard input, until its end.
    pipe: Option<PipeWriter>,
    /// The input that the pipe has not taken, from `written` on.
    input: Vec<u8>,
    written: usize,
    /// The empty frame of standard input has come.
    over: bool,
    frames: Frames,
    chunk: Vec<u8>,
}

impl Caller {
    /// Connects to the socket at `path`, and gives the task's end of the pipe
    /// of standard input.
    pub fn connect(path: &OsStr) -> io::Result<(Caller, PipeReader)> {
        let connection = UnixStream::connect(path)?;
        connection.set_nonblocking(true)?;
        let (input, pipe) = io::pipe()?;
        sys::set_nonblocking(pipe.as_fd())?;
        let caller = Caller {
            // A plain descriptor: the filter has `read` and `write`, and the
            // standard library sends on a `UnixStream` with another call.
            connection: Some(File::from(OwnedFd::from(connection))),
            out: Vec::with_capacity(2 * (HEADER + CHUNK)),
            sent: 0,
            pipe: Some(pipe),
            input: Vec::with_capacity(CHUNK),
            written: 0,
            over: false,
            frames: Frames::default(),
            chunk: vec![0; CHUNK],
        };
        Ok((caller, input))
    }

    /// The connection has not taken each frame, so the pipes of the streams
    /// wait.
    pub fn full(&self) -> bool {
        self.sent < self.out.len()
    }

    /// Adds one frame of a stream. An empty one says that the stream has ended.
    pub fn queue(&mut self, kind: u8, bytes: &[u8]) {
        if self.connection.is_some() {
            self.out.push(kind);
            self.out
                .extend_from_slice(&(bytes.len() as u32).to_be_bytes());
            self.out.extend_from_slice(bytes);
        }
    }

    /// Ends the connection, and drops the frames that it has not taken. The
    /// pipe of standard input stays as it is: an end of it would tell the task
    /// that its input is whole.
    pub fn drop_connection(&mut self) {
        self.connection = None;
        self.out.clear();
        self.sent = 0;
    }

    /// The connection has ended, or the tether has dropped it.
    pub fn lost(&self) -> bool {
        self.connection.is_none()
    }

    /// What `sys::wait` watches: the connection, and the input pipe. An end of
    /// the connection wakes it with no event asked for.
    pub fn watch(&self) -> [(Option<BorrowedFd<'_>>, i16); 2] {
        let pending = self.written < self.input.len();
        let mut events = 0;
        if !pending {
            events |= libc::POLLIN;
        }
        if self.full() {
            events |= libc::POLLOUT;
        }
        [
            (self.connection.as_ref().map(AsFd::as_fd), events),
            (
                self.pipe.as_ref().filter(|_| pending).map(AsFd::as_fd),
                libc::POLLOUT,
            ),
        ]
    }

    /// Moves what can move now. `connection` is what the wait saw of the
    /// connection.
    pub fn serve(&mut self, connection: i16) {
        self.send();
        if self.written < self.input.len() {
            // No read sees the end while the task takes no input.
            if connection & (libc::POLLHUP | libc::POLLERR) != 0 {
                self.drop_connection();
            }
        } else if connection & (libc::POLLIN | libc::POLLHUP | libc::POLLERR) != 0 {
            self.receive();
        }
        self.feed();
    }

    /// Writes the frames until the connection takes no more.
    pub fn send(&mut self) {
        while self.full() {
            let Some(connection) = &mut self.connection else {
                return;
            };
            match connection.write(&self.out[self.sent..]) {
                Ok(length) => self.sent += length,
                Err(error) if error.kind() == io::ErrorKind::WouldBlock => return,
                Err(error) if error.kind() == io::ErrorKind::Interrupted => {}
                Err(_) => return self.drop_connection(),
            }
        }
        self.out.clear();
        self.sent = 0;
    }

    fn receive(&mut self) {
        let Some(connection) = &mut self.connection else {
            return;
        };
        match connection.read(&mut self.chunk) {
            Ok(0) => self.drop_connection(),
            Ok(length) => {
                self.input.clear();
                self.written = 0;
                let bytes = &self.chunk[..length];
                if !self.frames.take(bytes, &mut self.input, &mut self.over) {
                    self.drop_connection();
                }
            }
            Err(error)
                if matches!(
                    error.kind(),
                    io::ErrorKind::WouldBlock | io::ErrorKind::Interrupted
                ) => {}
            Err(_) => self.drop_connection(),
        }
    }

    /// Writes the input until the pipe takes no more, and closes the pipe after
    /// the last byte of a whole input.
    fn feed(&mut self) {
        while self.written < self.input.len() {
            let Some(pipe) = &mut self.pipe else { break };
            match pipe.write(&self.input[self.written..]) {
                Ok(length) => self.written += length,
                Err(error) if error.kind() == io::ErrorKind::WouldBlock => return,
                Err(error) if error.kind() == io::ErrorKind::Interrupted => {}
                // The task reads no more of it.
                Err(_) => self.pipe = None,
            }
        }
        // With no pipe, the input has nowhere to go.
        self.input.clear();
        self.written = 0;
        if self.over {
            self.pipe = None;
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The reads cut the frames anywhere.
    #[test]
    fn frames_are_the_same_however_the_reads_cut_them() {
        let bytes = b"\x05\0\0\0\x03one\x05\0\0\0\x03two\x05\0\0\0\0";
        for size in 1..=bytes.len() {
            let mut frames = Frames::default();
            let (mut input, mut over) = (Vec::new(), false);
            for read in bytes.chunks(size) {
                assert!(!over);
                assert!(frames.take(read, &mut input, &mut over));
            }
            assert_eq!(input, b"onetwo", "{size}");
            assert!(over, "{size}");
        }
    }

    #[test]
    fn a_frame_of_input_holds_1_mib_at_most() {
        let read = |length: u32| {
            let header = [[STDIN].as_slice(), &length.to_be_bytes()].concat();
            Frames::default().take(&header, &mut Vec::new(), &mut false)
        };
        assert!(read(MOST));
        assert!(!read(MOST + 1));
    }
}
