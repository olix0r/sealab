//! A task's calls through the tether: one socket for each name that the task's
//! realm holds: docs/notes/calls-proto.md.
//!
//! With `SEALAB_TETHER_CALLS`, the tether listens at that path, in a directory
//! that no task mounts, and the Linker connects there. With
//! `SEALAB_TETHER_CALL_DIR`, the tether holds `NAME.sock` in that directory,
//! which the task mounts, for each name that the Linker gives. At a connection
//! of the task it asks the Linker with the name, takes one open connection
//! back, and copies bytes both ways. It reads no byte of a call and opens no
//! connection.
//!
//! All runs in the seat's one thread, from the seat's `poll`.

#![forbid(unsafe_code)]

use crate::sys;
use crate::wire::{FromLinker, ToLinker, CALLS_VERSION, MAX_CALL_NAME};
use std::ffi::CString;
use std::fs::{File, OpenOptions};
use std::io;
use std::os::fd::{AsFd, AsRawFd, OwnedFd, RawFd};
use std::os::unix::fs::OpenOptionsExt;
use std::path::Path;
use std::time::{Duration, Instant};

/// How long a new connection of the task waits while no Linker is connected.
const LINKER_WAIT: Duration = Duration::from_secs(10);

/// The most connections of the task at once. Above it, the tether accepts no
/// more, and they wait in the queue of their socket.
const MAX_CONNS: usize = 512;

/// The most names that the tether holds.
const MAX_NAMES: usize = 256;

/// The buffer of one direction of one connection, while it holds bytes.
const BUFFER: usize = 64 * 1024;

/// One direction of a connection, from one socket to the other.
#[derive(Default)]
struct Half {
    buf: Vec<u8>,
    /// The bytes of `buf` that have gone.
    sent: usize,
    /// The source has ended.
    eof: bool,
    /// The destination has learned of the end.
    shut: bool,
}

impl Half {
    /// The events that this direction waits for: of its source, and of its
    /// destination.
    fn wants(&self) -> (i16, i16) {
        match () {
            () if self.shut => (0, 0),
            () if self.sent < self.buf.len() => (0, libc::POLLOUT),
            () if !self.eof => (libc::POLLIN, 0),
            () => (0, 0),
        }
    }

    /// Takes what `from` has and gives it to `to`, as far as neither waits.
    fn copy(&mut self, from: &OwnedFd, to: &OwnedFd, readable: bool, writable: bool) {
        if self.shut {
            return;
        }
        if readable && !self.eof && self.sent == self.buf.len() {
            self.buf.resize(BUFFER, 0);
            self.sent = 0;
            let length = match sys::recv_now(from.as_fd(), &mut self.buf) {
                Ok(length) => {
                    self.eof = length == 0;
                    length
                }
                Err(error) if error.kind() == io::ErrorKind::WouldBlock => 0,
                Err(_) => {
                    self.eof = true;
                    0
                }
            };
            self.buf.truncate(length);
        }
        if self.sent < self.buf.len() && (writable || readable) {
            match sys::send_now(to.as_fd(), &self.buf[self.sent..]) {
                Ok(length) => self.sent += length,
                Err(error) if error.kind() == io::ErrorKind::WouldBlock => {}
                // The destination takes no more: the source learns of it.
                Err(_) => {
                    self.buf.clear();
                    self.sent = 0;
                    self.eof = true;
                    self.shut = true;
                    sys::shutdown(from.as_fd(), libc::SHUT_RD);
                    return;
                }
            }
        }
        if self.sent == self.buf.len() {
            // An idle connection holds no buffer.
            self.buf = Vec::new();
            self.sent = 0;
            if self.eof {
                sys::shutdown(to.as_fd(), libc::SHUT_WR);
                self.shut = true;
            }
        }
    }
}

struct Conn {
    id: u32,
    /// The place of the name in `Calls::names`.
    name: usize,
    task: OwnedFd,
    /// The connection that the Linker gave.
    far: Option<OwnedFd>,
    /// The Linker that has been asked, by its count.
    asked: u32,
    /// Since when no Linker has been there for this connection.
    alone: Instant,
    up: Half,
    down: Half,
}

/// What a descriptor of the `poll` is.
#[derive(Clone, Copy)]
enum Slot {
    Control,
    Linker,
    Name(usize),
    Task(usize),
    Far(usize),
}

pub struct Calls {
    control: OwnedFd,
    /// The task's directory of sockets, as the working directory of the
    /// process: a socket binds there with a relative path.
    dir: File,
    linker: Option<OwnedFd>,
    /// The Linker has said its version.
    greeted: bool,
    /// Counts the Linkers.
    linkers: u32,
    names: Vec<(String, OwnedFd)>,
    conns: Vec<Conn>,
    next: u32,
    slots: Vec<Slot>,
}

/// The variables of the calls: both, or neither.
pub struct Plan {
    control: OwnedFd,
    dir: std::path::PathBuf,
}

/// Binds the control socket, before the confinement. `None` is a task with no
/// calls.
pub fn plan() -> Result<Option<Plan>, String> {
    let control = std::env::var_os("SEALAB_TETHER_CALLS");
    let dir = std::env::var_os("SEALAB_TETHER_CALL_DIR");
    let (control, dir) = match (control, dir) {
        (None, None) => return Ok(None),
        (Some(control), Some(dir)) => (control, dir),
        _ => return Err("SEALAB_TETHER_CALLS and SEALAB_TETHER_CALL_DIR are not both set".into()),
    };
    let path = Path::new(&control);
    let fail = |what: &str, error: io::Error| format!("cannot {what} {}: {error}", path.display());
    match std::fs::remove_file(path) {
        Err(error) if error.kind() != io::ErrorKind::NotFound => return Err(fail("remove", error)),
        _ => {}
    }
    let control =
        sys::listen_unix(path, libc::SOCK_SEQPACKET).map_err(|error| fail("listen at", error))?;
    Ok(Some(Plan {
        control,
        dir: dir.into(),
    }))
}

impl Plan {
    /// Enters the task's directory of sockets. Call it after the runtime has
    /// the task: the working directory of the process changes.
    pub fn enter(self) -> Result<Calls, String> {
        let fail = |error: io::Error| format!("cannot enter {}: {error}", self.dir.display());
        let dir = OpenOptions::new()
            .read(true)
            .custom_flags(libc::O_PATH | libc::O_DIRECTORY)
            .open(&self.dir)
            .map_err(fail)?;
        std::env::set_current_dir(&self.dir).map_err(fail)?;
        // Each socket below gets its mode as it is. The runtime has started by
        // now, so it and the task keep the umask of the tether's start.
        sys::no_umask();
        Ok(Calls {
            control: self.control,
            dir,
            linker: None,
            greeted: false,
            linkers: 0,
            names: Vec::new(),
            conns: Vec::new(),
            next: 1,
            slots: Vec::new(),
        })
    }
}

impl Calls {
    /// The directory of the sockets, for the rule of Landlock.
    pub fn dir(&self) -> RawFd {
        self.dir.as_raw_fd()
    }

    /// Adds to `fds` each descriptor that the calls wait for.
    pub fn watch(&mut self, fds: &mut Vec<libc::pollfd>) {
        self.slots.clear();
        let slots = &mut self.slots;
        let mut add = |fd: &OwnedFd, events: i16, slot: Slot| {
            // A descriptor that waits for nothing stays out: `poll` reports
            // its hangup all the same, and would spin.
            if events != 0 {
                fds.push(libc::pollfd {
                    fd: fd.as_raw_fd(),
                    events,
                    revents: 0,
                });
                slots.push(slot);
            }
        };
        add(&self.control, libc::POLLIN, Slot::Control);
        if let Some(linker) = &self.linker {
            add(linker, libc::POLLIN, Slot::Linker);
        }
        if self.conns.len() < MAX_CONNS {
            for (at, (_, listener)) in self.names.iter().enumerate() {
                add(listener, libc::POLLIN, Slot::Name(at));
            }
        }
        for (at, conn) in self.conns.iter().enumerate() {
            let Some(far) = &conn.far else {
                continue;
            };
            let (up_from, up_to) = conn.up.wants();
            let (down_from, down_to) = conn.down.wants();
            add(&conn.task, up_from | down_to, Slot::Task(at));
            add(far, down_from | up_to, Slot::Far(at));
        }
    }

    /// The time until which a connection waits for a Linker, when one does.
    pub fn deadline(&self) -> Option<Instant> {
        if self.greeted {
            return None;
        }
        let waiting = self.conns.iter().filter(|conn| conn.far.is_none());
        waiting.map(|conn| conn.alone + LINKER_WAIT).min()
    }

    /// Takes what has come, by the events of the descriptors that `watch`
    /// added.
    pub fn serve(&mut self, seen: &[libc::pollfd]) {
        let slots = std::mem::take(&mut self.slots);
        let mut events = vec![(0i16, 0i16); self.conns.len()];
        let mut accepts = Vec::new();
        let (mut control, mut linker) = (false, false);
        for (slot, fd) in slots.iter().zip(seen) {
            if fd.revents == 0 {
                continue;
            }
            match *slot {
                Slot::Control => control = true,
                Slot::Linker => linker = true,
                Slot::Name(at) => accepts.push(at),
                Slot::Task(at) => events[at].0 = fd.revents,
                Slot::Far(at) => events[at].1 = fd.revents,
            }
        }
        self.slots = slots;
        // The connections first: what follows changes the list.
        const READ: i16 = libc::POLLIN | libc::POLLHUP | libc::POLLERR;
        const WRITE: i16 = libc::POLLOUT | libc::POLLERR;
        for (conn, (task, far_seen)) in self.conns.iter_mut().zip(events) {
            let Some(far) = &conn.far else {
                continue;
            };
            if task | far_seen == 0 {
                continue;
            }
            conn.up
                .copy(&conn.task, far, task & READ != 0, far_seen & WRITE != 0);
            conn.down
                .copy(far, &conn.task, far_seen & READ != 0, task & WRITE != 0);
        }
        self.conns.retain(|conn| !(conn.up.shut && conn.down.shut));
        if linker {
            self.hear();
        }
        if control {
            self.meet();
        }
        for at in accepts {
            self.take(at);
        }
        self.ask();
    }

    /// Ends each connection that has waited too long for a Linker.
    pub fn expire(&mut self, now: Instant) {
        if !self.greeted {
            self.conns
                .retain(|conn| conn.far.is_some() || now < conn.alone + LINKER_WAIT);
        }
    }

    /// Takes a Linker that connects. It takes the place of one before.
    fn meet(&mut self) {
        match sys::accept(self.control.as_fd()) {
            Ok(Some(linker)) => {
                self.lose();
                self.linker = Some(linker);
                self.linkers += 1;
            }
            Ok(None) => {}
            Err(error) => say(&format!("cannot accept the Linker: {error}")),
        }
    }

    fn lose(&mut self) {
        if self.linker.take().is_some() && self.greeted {
            let now = Instant::now();
            for conn in &mut self.conns {
                conn.alone = now;
            }
        }
        self.greeted = false;
    }

    /// Reads the records of the Linker.
    fn hear(&mut self) {
        let mut buf = [0u8; 8 + MAX_CALL_NAME];
        while let Some(linker) = &self.linker {
            let (length, mut passed) = match sys::recv_record_now(linker.as_fd(), &mut buf) {
                Ok(record) => record,
                Err(error) if error.kind() == io::ErrorKind::WouldBlock => return,
                Err(_) => return self.lose(),
            };
            if length == 0 {
                return self.lose();
            }
            match FromLinker::decode(&buf[..length]) {
                Ok(FromLinker::Version { version }) if version == CALLS_VERSION => self.greet(),
                Ok(FromLinker::Name { name }) if self.greeted => self.hold(name),
                Ok(FromLinker::Conn { id }) if self.greeted && passed.len() == 1 => {
                    let conn = self.conns.iter_mut().find(|conn| conn.id == id);
                    if let Some(conn) = conn.filter(|conn| conn.far.is_none()) {
                        conn.far = passed.pop();
                    }
                }
                _ => {
                    say("the Linker sent a record that the tether does not take");
                    return self.lose();
                }
            }
        }
    }

    /// Hands a Linker that has said its version a copy of each open
    /// connection.
    fn greet(&mut self) {
        self.greeted = true;
        let Some(linker) = &self.linker else {
            return;
        };
        for conn in &self.conns {
            if let Some(far) = &conn.far {
                let record = ToLinker::Have {
                    id: conn.id,
                    name: self.names[conn.name].0.clone(),
                };
                if sys::send_now_with(linker.as_fd(), &record.encode(), &[far.as_fd()]).is_err() {
                    return self.lose();
                }
            }
        }
    }

    /// Holds `name.sock`, with the directories of a name below another.
    fn hold(&mut self, name: String) {
        if self.names.iter().any(|(held, _)| *held == name) || self.names.len() >= MAX_NAMES {
            return;
        }
        let parents = name.match_indices('/').map(|(at, _)| &name[..at]);
        let made = parents
            .map(|parent| CString::new(parent).map_err(io::Error::other))
            .try_for_each(|parent| sys::mkdir_at(self.dir.as_fd(), &parent?))
            .and_then(|()| sys::listen_unix(Path::new(&format!("{name}.sock")), libc::SOCK_STREAM));
        match made {
            Ok(listener) => self.names.push((name, listener)),
            Err(error) => say(&format!("cannot hold the socket of {name}: {error}")),
        }
    }

    /// Accepts one connection of the task to the name at `at`.
    fn take(&mut self, at: usize) {
        if self.conns.len() >= MAX_CONNS {
            return;
        }
        match sys::accept(self.names[at].1.as_fd()) {
            Ok(Some(task)) => {
                self.conns.push(Conn {
                    id: self.next,
                    name: at,
                    task,
                    far: None,
                    asked: 0,
                    alone: Instant::now(),
                    up: Half::default(),
                    down: Half::default(),
                });
                self.next = self.next.wrapping_add(1);
            }
            Ok(None) => {}
            Err(error) => say(&format!("cannot accept a connection of the task: {error}")),
        }
    }

    /// Asks the Linker for each connection that it has not been asked for.
    fn ask(&mut self) {
        if !self.greeted {
            return;
        }
        let Some(linker) = &self.linker else {
            return;
        };
        for conn in &mut self.conns {
            if conn.far.is_none() && conn.asked != self.linkers {
                let record = ToLinker::Open {
                    id: conn.id,
                    name: self.names[conn.name].0.clone(),
                };
                if sys::send_now_with(linker.as_fd(), &record.encode(), &[]).is_err() {
                    return self.lose();
                }
                conn.asked = self.linkers;
            }
        }
    }
}

fn say(what: &str) {
    crate::seat::say(what);
}
