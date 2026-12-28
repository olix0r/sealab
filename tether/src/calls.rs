//! A task's calls through the tether: one socket for each name that the task's
//! realm holds: docs/reference/host.md, "The sockets of a task's calls".
//!
//! The Linker makes each socket, and hands the tether its listening end. With
//! `SEALAB_TETHER_LINKER`, the tether connects to the Linker at that path at
//! its start, before the runtime, and takes the ends there. While the task
//! runs, the Linker hands it the end of a name that comes, and says when a
//! name goes. To each Linker the tether says first each name that it holds.
//! For a Linker of another version it closes each listening end, and ends
//! each connection that waits for a Linker.
//! With
//! `SEALAB_TETHER_CALLS`, it listens at that path, in a directory that no task
//! mounts: a later Linker connects there, and so does the Linker of a start
//! that found none, while the tether tries its own connect again. To a later
//! Linker it gives a copy of each open connection. At a connection of the task the tether asks the Linker with
//! the name, takes one open connection back, and copies bytes both ways. It
//! reads no byte of a call. After its start it connects to nothing, and it
//! makes no socket.
//!
//! For an attached task, the Linker of the start also hands the tether the
//! connection to the caller, before the start ends.
//!
//! The tether waits in no send, and ends no connection of a Linker for one
//! that does not go. What it has not said stands in the state of its names and
//! connections, at most one record for each, and goes when the line takes it.
//!
//! The wait of the start is in `Plan::start`. All after it runs in the seat's
//! one thread, from the seat's `poll`.

#![forbid(unsafe_code)]

use crate::sys;
use crate::wire::{FromLinker, ToLinker, CALLS_VERSION, MAX_CALL_NAME, MAX_EARLY};
use std::io;
use std::os::fd::{AsFd, AsRawFd, BorrowedFd, OwnedFd};
use std::path::{Path, PathBuf};
use std::time::{Duration, Instant};

/// How long a new connection of the task waits for the connection that the
/// Linker gives, and how long a start waits for the sockets.
const LINKER_WAIT: Duration = Duration::from_secs(10);

/// The time between two tries of a start to connect to its Linker.
const CONNECT_PAUSE: Duration = Duration::from_millis(100);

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
    name: String,
    task: OwnedFd,
    /// The connection that the Linker gave.
    far: Option<OwnedFd>,
    /// The Linker that knows of this connection, by its count: it has the
    /// `Open` or the `Have` of it.
    told: u32,
    /// When the task opened the connection.
    since: Instant,
    up: Half,
    down: Half,
}

/// The socket of one name.
struct Name {
    name: String,
    listener: OwnedFd,
    /// The Linker that knows that the tether holds it.
    told: u32,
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
    linker: Option<OwnedFd>,
    /// The Linker has said its version.
    greeted: bool,
    /// A Linker has given each socket of the start.
    ready: bool,
    /// Counts the connections to a Linker, from 1 for the first. What no Linker
    /// knows of holds 0.
    linkers: u32,
    /// The Linker that has the `Start` or the `Kept` of this tether.
    told_end: u32,
    /// A record waits for the line to take it.
    full: bool,
    names: Vec<Name>,
    conns: Vec<Conn>,
    next: u32,
    slots: Vec<Slot>,
    /// The connection to the caller of an attached task, and what the Linker
    /// read from it, until the seat takes them.
    caller: Option<(OwnedFd, Vec<u8>)>,
}

/// The variables of the calls: both, or neither.
pub struct Plan {
    control: OwnedFd,
    linker: PathBuf,
}

/// Binds the control socket, before the confinement. `None` is a task with no
/// calls.
pub fn plan() -> Result<Option<Plan>, String> {
    let control = std::env::var_os("SEALAB_TETHER_CALLS");
    let linker = std::env::var_os("SEALAB_TETHER_LINKER");
    let (control, linker) = match (control, linker) {
        (None, None) => return Ok(None),
        (Some(control), Some(linker)) => (control, linker),
        _ => return Err("SEALAB_TETHER_CALLS and SEALAB_TETHER_LINKER are not both set".into()),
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
        linker: linker.into(),
    }))
}

impl Plan {
    /// Takes the listening end of each socket from a Linker, so that each
    /// socket is in place before the task runs. Call it before the runtime.
    /// With no Linker at its path, it tries to connect again, and takes one
    /// that connects to the control socket. With `handed`, the Linker must
    /// also give the connection to the caller.
    pub fn start(self, handed: bool) -> Result<Calls, String> {
        let mut calls = Calls {
            control: self.control,
            linker: None,
            greeted: false,
            ready: false,
            linkers: 0,
            told_end: 0,
            full: false,
            names: Vec::new(),
            conns: Vec::new(),
            next: 1,
            slots: Vec::new(),
            caller: None,
        };
        let until = Instant::now() + LINKER_WAIT;
        while !calls.ready {
            // No Linker listens yet, or the one that did has gone.
            if calls.linker.is_none() {
                if let Ok(linker) = sys::connect_unix(&self.linker, libc::SOCK_SEQPACKET) {
                    calls.join(linker);
                }
            }
            let mut left = until.saturating_duration_since(Instant::now());
            if left.is_zero() {
                let wait = LINKER_WAIT.as_secs();
                return Err(format!(
                    "no Linker gave the sockets of the task's calls within {wait} s"
                ));
            }
            if calls.linker.is_none() {
                left = left.min(CONNECT_PAUSE);
            }
            let linker = calls.linker.as_ref().map(AsFd::as_fd);
            let [linker, control] =
                sys::wait_readable([linker, Some(calls.control.as_fd())], Some(left))
                    .map_err(|error| format!("cannot wait for a Linker: {error}"))?;
            if linker {
                calls.hear();
            }
            if control {
                calls.meet();
            }
        }
        if handed && calls.caller.is_none() {
            return Err("the Linker gave no connection to the caller".to_string());
        }
        Ok(calls)
    }
}

impl Calls {
    /// The connection to the caller, and the first bytes of its frames.
    pub fn take_caller(&mut self) -> Option<(OwnedFd, Vec<u8>)> {
        self.caller.take()
    }

    /// Tells the Linker that the start failed, after what the caller got.
    pub fn failed(&mut self, said: u8) {
        if let Some(linker) = &self.linker {
            let record = ToLinker::Failed { said }.encode();
            let _ = sys::send_now_with(linker.as_fd(), &record, &[]);
        }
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
            let room = if self.full { libc::POLLOUT } else { 0 };
            add(linker, libc::POLLIN | room, Slot::Linker);
        }
        if self.conns.len() < MAX_CONNS {
            for (at, name) in self.names.iter().enumerate() {
                add(&name.listener, libc::POLLIN, Slot::Name(at));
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

    /// The time until which a connection waits for the Linker, when one does.
    pub fn deadline(&self) -> Option<Instant> {
        let waiting = self.conns.iter().filter(|conn| conn.far.is_none());
        waiting.map(|conn| conn.since + LINKER_WAIT).min()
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
        self.tell();
    }

    /// Ends each connection that has waited too long for the Linker.
    pub fn expire(&mut self, now: Instant) {
        self.conns
            .retain(|conn| conn.far.is_some() || now < conn.since + LINKER_WAIT);
    }

    /// Takes a Linker that connects. It takes the place of one before.
    fn meet(&mut self) {
        match sys::accept(self.control.as_fd()) {
            Ok(Some(linker)) => self.join(linker),
            Ok(None) => {}
            Err(error) => say(&format!("cannot accept the Linker: {error}")),
        }
    }

    /// Takes the connection `linker`, to a Linker that knows nothing.
    fn join(&mut self, linker: OwnedFd) {
        self.lose();
        self.linker = Some(linker);
        self.linkers += 1;
    }

    fn lose(&mut self) {
        self.linker = None;
        self.greeted = false;
        self.full = false;
    }

    /// Reads the records of the Linker.
    fn hear(&mut self) {
        // The longest record is a name or a `Caller`.
        let mut buf = [0u8; 8 + MAX_CALL_NAME + MAX_EARLY];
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
                Ok(FromLinker::Version { version }) if version == CALLS_VERSION => {
                    self.greeted = true;
                    self.tell();
                }
                // A Linker of another version learns this one, and leaves the
                // tether. The tether holds no socket after it, so that the
                // task calls by `sealab.sock` and waits for no Linker.
                Ok(FromLinker::Version { .. }) => {
                    let version = ToLinker::Version {
                        version: CALLS_VERSION,
                    };
                    let _ = sys::send_now_with(linker.as_fd(), &version.encode(), &[]);
                    say("the Linker speaks another version");
                    self.names.clear();
                    self.conns.retain(|conn| conn.far.is_some());
                    return self.lose();
                }
                Ok(FromLinker::Name { name }) if self.greeted && passed.len() == 1 => {
                    if let Some(listener) = passed.pop() {
                        self.hold(name, listener);
                    }
                }
                Ok(FromLinker::Done) if self.greeted => self.ready = true,
                Ok(FromLinker::Caller { input })
                    if self.greeted && !self.ready && passed.len() == 1 =>
                {
                    self.caller = passed.pop().map(|caller| (caller, input));
                }
                Ok(FromLinker::Gone { name }) if self.greeted => self.release(&name),
                Ok(FromLinker::Conn { id }) if self.greeted && passed.len() == 1 => {
                    let conn = self.conns.iter_mut().find(|conn| conn.id == id);
                    match conn.filter(|conn| conn.far.is_none()) {
                        Some(conn) => conn.far = passed.pop(),
                        // The connection of the task has ended. The Linker's
                        // copy holds this one open until a shutdown.
                        None => {
                            if let Some(far) = passed.pop() {
                                sys::shutdown(far.as_fd(), libc::SHUT_RDWR);
                            }
                        }
                    }
                }
                _ => {
                    say("the Linker sent a record that the tether does not take");
                    return self.lose();
                }
            }
        }
    }

    /// Holds the listening end of the socket of `name`. A newer end takes the
    /// place of one before: a Linker that takes over a start makes each socket
    /// anew, and the file leads to the newest.
    fn hold(&mut self, name: String, listener: OwnedFd) {
        // The Linker that gives it knows of it.
        let told = self.linkers;
        if let Some(held) = self.names.iter_mut().find(|held| held.name == name) {
            held.listener = listener;
            held.told = told;
        } else if self.names.len() < MAX_NAMES {
            self.names.push(Name {
                name,
                listener,
                told,
            });
        }
    }

    /// Closes the listening end of the socket of `name`, and each connection
    /// that waits for the Linker. The Linker ends each one that it handed.
    fn release(&mut self, name: &str) {
        self.names.retain(|held| held.name != name);
        self.conns
            .retain(|conn| conn.name != name || conn.far.is_some());
    }

    /// Accepts one connection of the task to the name at `at`.
    fn take(&mut self, at: usize) {
        if self.conns.len() >= MAX_CONNS {
            return;
        }
        // A record of the Linker in the same turn can have taken a name.
        let Some(Name { name, listener, .. }) = self.names.get(at) else {
            return;
        };
        match sys::accept(listener.as_fd()) {
            Ok(Some(task)) => {
                self.conns.push(Conn {
                    id: self.next,
                    name: name.clone(),
                    task,
                    far: None,
                    told: 0,
                    since: Instant::now(),
                    up: Half::default(),
                    down: Half::default(),
                });
                self.next = self.next.wrapping_add(1);
            }
            Ok(None) => {}
            Err(error) => say(&format!("cannot accept a connection of the task: {error}")),
        }
    }

    /// Sends a Linker that has said its version what it does not know of, as
    /// far as the line takes it: each name, a copy of each open connection,
    /// the end of those or the request for the sockets of a start, and each
    /// connection that waits.
    fn tell(&mut self) {
        self.full = false;
        if !self.greeted {
            return;
        }
        let Some(linker) = &self.linker else {
            return;
        };
        let linkers = self.linkers;
        // A record that does not go stays untold. A connection that is broken
        // is one that `hear` finds ended.
        let mut send = |record: ToLinker, pass: &[BorrowedFd<'_>]| {
            let sent = sys::send_now_with(linker.as_fd(), &record.encode(), pass);
            if let Err(error) = &sent {
                self.full = error.kind() == io::ErrorKind::WouldBlock;
            }
            sent.is_ok()
        };
        for held in self.names.iter_mut().filter(|held| held.told != linkers) {
            let name = held.name.clone();
            if !send(ToLinker::Held { name }, &[]) {
                return;
            }
            held.told = linkers;
        }
        for conn in self.conns.iter_mut().filter(|conn| conn.told != linkers) {
            let Some(far) = &conn.far else {
                continue;
            };
            let (id, name) = (conn.id, conn.name.clone());
            if !send(ToLinker::Have { id, name }, &[far.as_fd()]) {
                return;
            }
            conn.told = linkers;
        }
        if self.told_end != linkers {
            // Before the sockets have come, the task has no connection.
            let record = if self.ready {
                ToLinker::Kept
            } else {
                ToLinker::Start
            };
            if !send(record, &[]) {
                return;
            }
            self.told_end = linkers;
        }
        for conn in self.conns.iter_mut().filter(|conn| conn.told != linkers) {
            let (id, name) = (conn.id, conn.name.clone());
            if !send(ToLinker::Open { id, name }, &[]) {
                return;
            }
            conn.told = linkers;
        }
    }
}

fn say(what: &str) {
    crate::seat::say(what);
}
