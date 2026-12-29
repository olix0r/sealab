//! The records between the processes, and the socket that carries them.
//!
//! A record is one packet of a `SOCK_SEQPACKET` socket. Each has a fixed form,
//! and a record with a wrong length or a field out of range is no record.

#![forbid(unsafe_code)]

use crate::decide::Hello;
use crate::name::Name;
use crate::sys;
use socket2::{Domain, Socket, Type};
use std::io;
use std::net::{IpAddr, SocketAddr};
use std::os::fd::{AsFd, BorrowedFd, OwnedFd};

/// The longest record with no datagram: an answer with `MAX_ADDRS` addresses.
pub const MAX: usize = 10 + 1 + 17 * MAX_ADDRS;
/// The longest datagram: what one UDP datagram of IPv4 holds at most.
pub const MAX_DATAGRAM: usize = 65_535;
/// The longest record: the fields of a flow, and its first datagram.
pub const BIG: usize = 64 + MAX_DATAGRAM;
/// The most addresses in one answer between two processes.
pub const MAX_ADDRS: usize = 32;

/// What the gate keeps of a packet that the island's table refused, beside
/// its destination address: the protocol, and the destination port when the
/// protocol has one.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Packet {
    Tcp(u16),
    Udp(u16),
    /// Another protocol, or a packet whose port the gate did not read.
    Other,
}

/// A record toward the host: from the gate to the opener, and from the opener to the resolver.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Up {
    /// The task opens a TCP connection to this destination.
    Tcp { id: u32, addr: IpAddr, port: u16 },
    /// What the gate found in the first bytes of connection `id`.
    Hello { id: u32, hello: Hello },
    /// The accepted socket of connection `id` comes with this record.
    Sock { id: u32 },
    /// A question for the addresses of a name.
    Ask { id: u32, qtype: u16, name: Name },
    /// The task sends its first datagram from `from` to `to`. The island's
    /// socket of the flow comes with this record, and `data` is the datagram.
    Flow {
        id: u32,
        from: SocketAddr,
        to: SocketAddr,
        data: Vec<u8>,
    },
    /// One more datagram of flow `id`, which reached the gate and not the
    /// socket of the flow.
    Datagram { id: u32, data: Vec<u8> },
    /// The island's socket for the opener's request `id` comes with this record.
    InSock { id: u32 },
    /// The gate has no socket for the opener's request `id`: the task does
    /// not listen, or the island binds no such peer.
    InNone { id: u32 },
    /// The island's table refused a packet of the task to `addr`. The record
    /// belongs to no request, and the place of its number holds 0.
    Refused { addr: IpAddr, packet: Packet },
}

/// A record toward the task: from the opener to the gate, and from the resolver to the opener.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Down {
    NeedHello {
        id: u32,
    },
    Go {
        id: u32,
    },
    /// Reset connection `id`, after the alert `unrecognized_name` when `alert` is set.
    Refuse {
        id: u32,
        alert: bool,
    },
    Answer {
        id: u32,
        rcode: u8,
        ttl: u32,
        addrs: Vec<IpAddr>,
    },
    /// Flow `id` of the gate is over: the opener refused it, or it ended.
    FlowEnd {
        id: u32,
        refused: bool,
    },
    /// A peer connected to the claimed TCP port `port`. The gate connects to
    /// the task at that port from `peer`, and passes the socket.
    InTcp {
        id: u32,
        peer: SocketAddr,
        port: u16,
    },
    /// A peer sent `data` to the claimed UDP port `port`. The gate makes the
    /// island's socket of the flow, sends the datagram from it, and passes it.
    InUdp {
        id: u32,
        peer: SocketAddr,
        port: u16,
        data: Vec<u8>,
    },
    /// One datagram for the task, from `from` to `to`, of a flow whose
    /// socket the gate holds no more.
    Say {
        from: SocketAddr,
        to: SocketAddr,
        data: Vec<u8>,
    },
}

/// A record from the opener to the mover. The two sockets of opening `id`
/// come with it: the island's first, the host's second.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Move {
    pub id: u64,
}

/// Each record from the opener to the mover.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum ToMover {
    /// The two TCP sockets of an opening.
    Pair(Move),
    /// The two connected UDP sockets of flow `id` come with this record: the
    /// island's first, the host's second. The first datagram of the flow
    /// moved before this record: the task sent it, or else a peer.
    Flow { id: u64, by_task: bool },
    /// The task is at its bound of openings: end the flow that has moved no
    /// datagram for the longest time, among those that a peer opened
    /// (`inward`) or among those that the task opened. The mover answers
    /// each such record: with the close of that flow, or with `NoFlow`.
    Evict { inward: bool },
    /// End flow `id`.
    End { id: u64 },
}

impl ToMover {
    pub fn encode(&self) -> Vec<u8> {
        match self {
            ToMover::Pair(pair) => pair.encode(),
            ToMover::Flow { id, by_task } => {
                let mut out = vec![if *by_task { 3 } else { 5 }];
                out.extend_from_slice(&id.to_be_bytes());
                out
            }
            ToMover::Evict { inward } => vec![4, *inward as u8],
            ToMover::End { id } => [&[6][..], &id.to_be_bytes()].concat(),
        }
    }

    pub fn decode(bytes: &[u8]) -> Result<ToMover, BadRecord> {
        let mut r = Reader(bytes);
        let record = match r.u8()? {
            1 => ToMover::Pair(Move { id: r.u64()? }),
            kind @ (3 | 5) => ToMover::Flow {
                id: r.u64()?,
                by_task: kind == 3,
            },
            4 => ToMover::Evict { inward: r.bool()? },
            6 => ToMover::End { id: r.u64()? },
            _ => return Err(BadRecord),
        };
        r.end(record)
    }
}

/// A record from the mover to the opener: opening `id` is closed.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Moved {
    pub id: u64,
    /// Bytes from the task to the far side, and from the far side to the task.
    pub up: u64,
    pub down: u64,
    /// True for a reset, false for an end of both directions.
    pub reset: bool,
    /// True for a flow that ended by a `ToMover::Evict`.
    pub replaced: bool,
}

/// Each record from the mover to the opener.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum FromMover {
    Moved(Moved),
    /// The answer to a `ToMover::Evict` that found no flow to end.
    NoFlow {
        inward: bool,
    },
}

impl FromMover {
    pub fn encode(&self) -> Vec<u8> {
        match self {
            FromMover::Moved(moved) => moved.encode(),
            FromMover::NoFlow { inward } => vec![3, *inward as u8],
        }
    }

    pub fn decode(bytes: &[u8]) -> Result<FromMover, BadRecord> {
        let mut r = Reader(bytes);
        match r.u8()? {
            3 => {
                let inward = r.bool()?;
                r.end(FromMover::NoFlow { inward })
            }
            _ => Moved::decode(bytes).map(FromMover::Moved),
        }
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct BadRecord;

struct Reader<'a>(&'a [u8]);

impl<'a> Reader<'a> {
    fn take(&mut self, count: usize) -> Result<&'a [u8], BadRecord> {
        if count > self.0.len() {
            return Err(BadRecord);
        }
        let (head, rest) = self.0.split_at(count);
        self.0 = rest;
        Ok(head)
    }

    fn u8(&mut self) -> Result<u8, BadRecord> {
        Ok(self.take(1)?[0])
    }

    fn bool(&mut self) -> Result<bool, BadRecord> {
        match self.u8()? {
            0 => Ok(false),
            1 => Ok(true),
            _ => Err(BadRecord),
        }
    }

    fn u16(&mut self) -> Result<u16, BadRecord> {
        let b = self.take(2)?;
        Ok(u16::from_be_bytes([b[0], b[1]]))
    }

    fn u32(&mut self) -> Result<u32, BadRecord> {
        let b = self.take(4)?;
        Ok(u32::from_be_bytes([b[0], b[1], b[2], b[3]]))
    }

    fn u64(&mut self) -> Result<u64, BadRecord> {
        let b = self.take(8)?;
        let mut bytes = [0u8; 8];
        bytes.copy_from_slice(b);
        Ok(u64::from_be_bytes(bytes))
    }

    fn addr(&mut self) -> Result<IpAddr, BadRecord> {
        match self.u8()? {
            4 => <[u8; 4]>::try_from(self.take(4)?)
                .map(IpAddr::from)
                .map_err(|_| BadRecord),
            6 => <[u8; 16]>::try_from(self.take(16)?)
                .map(IpAddr::from)
                .map_err(|_| BadRecord),
            _ => Err(BadRecord),
        }
    }

    fn sock(&mut self) -> Result<SocketAddr, BadRecord> {
        Ok(SocketAddr::new(self.addr()?, self.u16()?))
    }

    /// A string of a delivery, of `least` to `most` bytes.
    fn string(&mut self, least: usize, most: usize) -> Result<Vec<u8>, BadRecord> {
        let len = self.u16()? as usize;
        if !(least..=most).contains(&len) {
            return Err(BadRecord);
        }
        Ok(self.take(len)?.to_vec())
    }

    /// Each byte that is left: a datagram, of any content.
    fn data(&mut self) -> Result<Vec<u8>, BadRecord> {
        if self.0.len() > MAX_DATAGRAM {
            return Err(BadRecord);
        }
        Ok(std::mem::take(&mut self.0).to_vec())
    }

    /// A name in canonical form. Another form of the same name is no record.
    fn name(&mut self) -> Result<Name, BadRecord> {
        let len = self.u8()? as usize;
        let bytes = self.take(len)?;
        Name::from_bytes(bytes)
            .filter(|name| name.as_str().as_bytes() == bytes)
            .ok_or(BadRecord)
    }

    fn end<T>(&self, record: T) -> Result<T, BadRecord> {
        if self.0.is_empty() {
            Ok(record)
        } else {
            Err(BadRecord)
        }
    }
}

fn put_addr(out: &mut Vec<u8>, addr: &IpAddr) {
    match addr {
        IpAddr::V4(a) => {
            out.push(4);
            out.extend_from_slice(&a.octets());
        }
        IpAddr::V6(a) => {
            out.push(6);
            out.extend_from_slice(&a.octets());
        }
    }
}

fn put_sock(out: &mut Vec<u8>, addr: &SocketAddr) {
    put_addr(out, &addr.ip());
    out.extend_from_slice(&addr.port().to_be_bytes());
}

fn put_name(out: &mut Vec<u8>, name: &Name) {
    // A name is at most 253 bytes, so its length is one byte.
    out.push(name.as_str().len() as u8);
    out.extend_from_slice(name.as_str().as_bytes());
}

impl Up {
    pub fn encode(&self) -> Vec<u8> {
        let mut out = Vec::with_capacity(32);
        match self {
            Up::Tcp { id, addr, port } => {
                out.push(1);
                out.extend_from_slice(&id.to_be_bytes());
                put_addr(&mut out, addr);
                out.extend_from_slice(&port.to_be_bytes());
            }
            Up::Hello { id, hello } => {
                out.push(2);
                out.extend_from_slice(&id.to_be_bytes());
                match hello {
                    Hello::Name(name) => {
                        out.push(0);
                        put_name(&mut out, name);
                    }
                    Hello::NoName => out.push(1),
                    Hello::Absent => out.push(2),
                    Hello::Encrypted(None) => out.push(3),
                    Hello::Encrypted(Some(name)) => {
                        out.push(4);
                        put_name(&mut out, name);
                    }
                }
            }
            Up::Sock { id } => {
                out.push(3);
                out.extend_from_slice(&id.to_be_bytes());
            }
            Up::Ask { id, qtype, name } => {
                out.push(4);
                out.extend_from_slice(&id.to_be_bytes());
                out.extend_from_slice(&qtype.to_be_bytes());
                put_name(&mut out, name);
            }
            Up::Flow { id, from, to, data } => {
                out.push(5);
                out.extend_from_slice(&id.to_be_bytes());
                put_sock(&mut out, from);
                put_sock(&mut out, to);
                out.extend_from_slice(data);
            }
            Up::Datagram { id, data } => {
                out.push(6);
                out.extend_from_slice(&id.to_be_bytes());
                out.extend_from_slice(data);
            }
            Up::InSock { id } => {
                out.push(7);
                out.extend_from_slice(&id.to_be_bytes());
            }
            Up::InNone { id } => {
                out.push(8);
                out.extend_from_slice(&id.to_be_bytes());
            }
            Up::Refused { addr, packet } => {
                out.push(9);
                out.extend_from_slice(&0u32.to_be_bytes());
                let (kind, port) = match packet {
                    Packet::Other => (0, None),
                    Packet::Tcp(port) => (1, Some(port)),
                    Packet::Udp(port) => (2, Some(port)),
                };
                out.push(kind);
                put_addr(&mut out, addr);
                if let Some(port) = port {
                    out.extend_from_slice(&port.to_be_bytes());
                }
            }
        }
        out
    }

    pub fn decode(bytes: &[u8]) -> Result<Up, BadRecord> {
        let mut r = Reader(bytes);
        let kind = r.u8()?;
        let id = r.u32()?;
        let record = match kind {
            1 => Up::Tcp {
                id,
                addr: r.addr()?,
                port: r.u16()?,
            },
            2 => Up::Hello {
                id,
                hello: match r.u8()? {
                    0 => Hello::Name(r.name()?),
                    1 => Hello::NoName,
                    2 => Hello::Absent,
                    3 => Hello::Encrypted(None),
                    4 => Hello::Encrypted(Some(r.name()?)),
                    _ => return Err(BadRecord),
                },
            },
            3 => Up::Sock { id },
            4 => Up::Ask {
                id,
                qtype: r.u16()?,
                name: r.name()?,
            },
            5 => Up::Flow {
                id,
                from: r.sock()?,
                to: r.sock()?,
                data: r.data()?,
            },
            6 => Up::Datagram {
                id,
                data: r.data()?,
            },
            7 => Up::InSock { id },
            8 => Up::InNone { id },
            9 if id == 0 => {
                let kind = r.u8()?;
                let addr = r.addr()?;
                let packet = match kind {
                    0 => Packet::Other,
                    1 => Packet::Tcp(r.u16()?),
                    2 => Packet::Udp(r.u16()?),
                    _ => return Err(BadRecord),
                };
                Up::Refused { addr, packet }
            }
            _ => return Err(BadRecord),
        };
        r.end(record)
    }
}

impl Down {
    /// An answer keeps its first `MAX_ADDRS` addresses.
    pub fn encode(&self) -> Vec<u8> {
        let mut out = Vec::with_capacity(32);
        match self {
            Down::NeedHello { id } => {
                out.push(1);
                out.extend_from_slice(&id.to_be_bytes());
            }
            Down::Go { id } => {
                out.push(2);
                out.extend_from_slice(&id.to_be_bytes());
            }
            Down::Refuse { id, alert } => {
                out.push(3);
                out.extend_from_slice(&id.to_be_bytes());
                out.push(*alert as u8);
            }
            Down::Answer {
                id,
                rcode,
                ttl,
                addrs,
            } => {
                out.push(4);
                out.extend_from_slice(&id.to_be_bytes());
                out.push(*rcode);
                out.extend_from_slice(&ttl.to_be_bytes());
                let addrs = &addrs[..addrs.len().min(MAX_ADDRS)];
                out.push(addrs.len() as u8);
                for addr in addrs {
                    put_addr(&mut out, addr);
                }
            }
            Down::FlowEnd { id, refused } => {
                out.push(5);
                out.extend_from_slice(&id.to_be_bytes());
                out.push(*refused as u8);
            }
            Down::InTcp { id, peer, port } => {
                out.push(6);
                out.extend_from_slice(&id.to_be_bytes());
                put_sock(&mut out, peer);
                out.extend_from_slice(&port.to_be_bytes());
            }
            Down::InUdp {
                id,
                peer,
                port,
                data,
            } => {
                out.push(7);
                out.extend_from_slice(&id.to_be_bytes());
                put_sock(&mut out, peer);
                out.extend_from_slice(&port.to_be_bytes());
                out.extend_from_slice(data);
            }
            Down::Say { from, to, data } => {
                out.push(8);
                // A datagram of no request: the place of the number holds 0.
                out.extend_from_slice(&0u32.to_be_bytes());
                put_sock(&mut out, from);
                put_sock(&mut out, to);
                out.extend_from_slice(data);
            }
        }
        out
    }

    pub fn decode(bytes: &[u8]) -> Result<Down, BadRecord> {
        let mut r = Reader(bytes);
        let kind = r.u8()?;
        let id = r.u32()?;
        let record = match kind {
            1 => Down::NeedHello { id },
            2 => Down::Go { id },
            3 => Down::Refuse {
                id,
                alert: match r.u8()? {
                    0 => false,
                    1 => true,
                    _ => return Err(BadRecord),
                },
            },
            4 => {
                let rcode = r.u8()?;
                let ttl = r.u32()?;
                let count = r.u8()? as usize;
                if rcode > 15 || count > MAX_ADDRS {
                    return Err(BadRecord);
                }
                let mut addrs = Vec::with_capacity(count);
                for _ in 0..count {
                    addrs.push(r.addr()?);
                }
                Down::Answer {
                    id,
                    rcode,
                    ttl,
                    addrs,
                }
            }
            5 => Down::FlowEnd {
                id,
                refused: match r.u8()? {
                    0 => false,
                    1 => true,
                    _ => return Err(BadRecord),
                },
            },
            6 => Down::InTcp {
                id,
                peer: r.sock()?,
                port: r.u16()?,
            },
            7 => Down::InUdp {
                id,
                peer: r.sock()?,
                port: r.u16()?,
                data: r.data()?,
            },
            8 if id == 0 => Down::Say {
                from: r.sock()?,
                to: r.sock()?,
                data: r.data()?,
            },
            _ => return Err(BadRecord),
        };
        r.end(record)
    }
}

impl Move {
    pub fn encode(&self) -> Vec<u8> {
        let mut out = vec![1];
        out.extend_from_slice(&self.id.to_be_bytes());
        out
    }

    #[cfg(test)]
    pub fn decode(bytes: &[u8]) -> Result<Move, BadRecord> {
        let mut r = Reader(bytes);
        if r.u8()? != 1 {
            return Err(BadRecord);
        }
        let record = Move { id: r.u64()? };
        r.end(record)
    }
}

impl Moved {
    pub fn encode(&self) -> Vec<u8> {
        let mut out = vec![2];
        for field in [self.id, self.up, self.down] {
            out.extend_from_slice(&field.to_be_bytes());
        }
        out.extend([self.reset as u8, self.replaced as u8]);
        out
    }

    pub fn decode(bytes: &[u8]) -> Result<Moved, BadRecord> {
        let mut r = Reader(bytes);
        if r.u8()? != 2 {
            return Err(BadRecord);
        }
        let (id, up, down) = (r.u64()?, r.u64()?, r.u64()?);
        let (reset, replaced) = (r.bool()?, r.bool()?);
        r.end(Moved {
            id,
            up,
            down,
            reset,
            replaced,
        })
    }
}

/// The version of the records between the tether and the Linker that hands it
/// the caller of an attached task. The two speak one version.
pub const HANDED_VERSION: u32 = 1;

/// The most bytes of input in a `Caller`: more than the Linker has read past
/// one request.
pub const MAX_EARLY: usize = 8 * 1024;

/// A record from the Linker to the tether, on the connection of a start.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum FromLinker {
    /// The first record of a connection.
    Version { version: u32 },
    /// Each descriptor of a `Start` has come.
    Done,
    /// The connection to the caller of an attached task comes with this record,
    /// before the `Done`. `input` is what the Linker has read from it: the
    /// first bytes of the frames of the caller.
    Caller { input: Vec<u8> },
}

/// A record from the tether to the Linker.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum ToLinker {
    /// The tether is at its start, and asks for the caller.
    Start,
    /// The tether speaks `version`, and not the one that the Linker said.
    Version { version: u32 },
    /// The start failed, and the caller has each frame that the tether queued.
    /// `said` is what those were: `Caller` in `caller`.
    Failed { said: u8 },
}

impl FromLinker {
    pub fn decode(bytes: &[u8]) -> Result<FromLinker, BadRecord> {
        let mut r = Reader(bytes);
        match r.u8()? {
            1 => {
                let version = r.u32()?;
                r.end(FromLinker::Version { version })
            }
            4 => r.end(FromLinker::Done),
            6 if r.0.len() <= MAX_EARLY => Ok(FromLinker::Caller {
                input: r.0.to_vec(),
            }),
            _ => Err(BadRecord),
        }
    }
}

impl ToLinker {
    pub fn encode(&self) -> Vec<u8> {
        match self {
            ToLinker::Start => vec![3],
            ToLinker::Version { version } => [&[6][..], &version.to_be_bytes()].concat(),
            ToLinker::Failed { said } => vec![7, *said],
        }
    }
}

/// The most bytes of a `CONNECT` of `sealab.olix0r.net/connect/v1`.
pub const CONNECT_MOST: usize = 11454;

/// The message of the Linker after the `101`.
pub const SWITCHED: u8 = 4;

/// What the tether uses of a `CONNECT`, the message of a delivery.
#[derive(Debug, PartialEq, Eq)]
pub struct Connect {
    pub name: Vec<u8>,
    pub rest: Vec<u8>,
    /// What the Linker has read from the client after the head.
    pub early: Vec<u8>,
}

impl Connect {
    /// A message that is cut, breaks a bound or has a byte past its last field
    /// is no `CONNECT`.
    pub fn decode(bytes: &[u8]) -> Result<Connect, BadRecord> {
        let mut r = Reader(bytes);
        if r.u8()? != 1 {
            return Err(BadRecord);
        }
        // The id and the trace.
        r.take(16 + 55)?;
        r.bool()?;
        r.string(1, 1024)?;
        let name = r.string(1, 107)?;
        let rest = r.string(0, 1024)?;
        r.string(0, 1024)?;
        let early = r.string(0, MAX_EARLY)?;
        r.end(Connect { name, rest, early })
    }
}

/// `ACCEPT` for a connection of frames that runs the task `id`.
pub fn accept_record(id: &str) -> Vec<u8> {
    [&[2, 3][..], &string(id)].concat()
}

/// `REFUSE` with a code of the protocol's table.
pub fn refuse_record(code: &str, message: &str) -> Vec<u8> {
    [&[3][..], &string(code), &string(message)].concat()
}

/// A string of the protocol: two bytes of length, and the bytes.
fn string(text: &str) -> Vec<u8> {
    [&(text.len() as u16).to_be_bytes(), text.as_bytes()].concat()
}

/// One end of a socket of records between two processes.
pub struct Chan(OwnedFd);

impl Chan {
    /// Two joined ends. Each process gets one end before it starts.
    pub fn pair() -> io::Result<(Chan, Chan)> {
        let (a, b) = Socket::pair(Domain::UNIX, Type::SEQPACKET, None)?;
        Ok((Chan(a.into()), Chan(b.into())))
    }

    pub fn from_fd(fd: OwnedFd) -> Chan {
        Chan(fd)
    }

    pub fn into_fd(self) -> OwnedFd {
        self.0
    }

    pub fn send(&self, record: &[u8]) -> io::Result<()> {
        sys::send(self.0.as_fd(), record, &[])
    }

    /// Sends a record, and with it one descriptor or two.
    pub fn send_with(&self, record: &[u8], pass: &[BorrowedFd<'_>]) -> io::Result<()> {
        sys::send(self.0.as_fd(), record, pass)
    }

    /// Sends a record with `sendto` in place of `sendmsg`. The mover and the
    /// resolver pass no descriptor, and their filters refuse `sendmsg`.
    pub fn send_plain(&self, record: &[u8]) -> io::Result<()> {
        sys::send_plain(self.0.as_fd(), record)
    }

    /// Reads one record into `buf`. A peer that closed while a record waited
    /// for it is a peer that is gone: the kernel reports "connection reset"
    /// once for it, before the records that the peer sent, and then the end.
    /// So that report is no error, and the read goes on.
    fn read(&self, buf: &mut [u8]) -> io::Result<(usize, Vec<OwnedFd>)> {
        match sys::recv(self.0.as_fd(), buf) {
            Err(error) if error.kind() == io::ErrorKind::ConnectionReset => {
                sys::recv(self.0.as_fd(), buf)
            }
            other => other,
        }
    }

    /// The next record, and each descriptor that came with it. `None` is the
    /// end: the peer is gone.
    pub fn recv(&self) -> io::Result<Option<(Vec<u8>, Vec<OwnedFd>)>> {
        let mut buf = [0u8; MAX];
        let (len, fds) = self.read(&mut buf)?;
        if len == 0 {
            return Ok(None);
        }
        Ok(Some((buf[..len].to_vec(), fds)))
    }

    /// The next record of a socket whose records carry datagrams. `buf` is
    /// the reader's own, and `BIG` bytes hold each record.
    pub fn recv_big(&self, buf: &mut Vec<u8>) -> io::Result<Option<(usize, Vec<OwnedFd>)>> {
        buf.resize(BIG, 0);
        let (len, fds) = self.read(buf)?;
        if len == 0 {
            return Ok(None);
        }
        Ok(Some((len, fds)))
    }
}

impl AsFd for Chan {
    fn as_fd(&self) -> BorrowedFd<'_> {
        self.0.as_fd()
    }
}

#[cfg(test)]
mod tests {
    #[test]
    fn a_connect_has_each_string_within_its_bound() {
        // The caller, the name, the rest, the label and the early bytes.
        let record = |lengths: [usize; 5]| {
            let mut record = vec![1];
            record.extend([0; 16 + 55 + 1]);
            for length in lengths {
                record.extend((length as u16).to_be_bytes());
                record.extend(vec![b'a'; length]);
            }
            record
        };
        let most = [1024, 107, 1024, 1024, MAX_EARLY];
        assert_eq!(record(most).len(), CONNECT_MOST);
        assert!(Connect::decode(&record(most)).is_ok());
        assert!(Connect::decode(&record([1, 1, 0, 0, 0])).is_ok());
        for at in 0..5 {
            let mut over = most;
            over[at] += 1;
            assert_eq!(Connect::decode(&record(over)), Err(BadRecord), "{at}");
        }
        // The caller and the name are not empty.
        assert_eq!(Connect::decode(&record([0, 1, 0, 0, 0])), Err(BadRecord));
        assert_eq!(Connect::decode(&record([1, 0, 0, 0, 0])), Err(BadRecord));
    }

    use super::*;

    #[test]
    fn a_peer_that_ends_with_a_record_unread_is_an_end() {
        // The kernel reports "connection reset" to a reader whose peer
        // closed while a record waited for that peer.
        let (a, b) = Chan::pair().unwrap();
        a.send(b"unread").unwrap();
        b.send(b"last").unwrap();
        drop(b);
        // The record that the peer sent before its end still arrives.
        assert_eq!(a.recv().unwrap().unwrap().0, b"last");
        assert!(matches!(a.recv(), Ok(None)));
        let (a, b) = Chan::pair().unwrap();
        a.send(b"unread").unwrap();
        drop(b);
        assert!(matches!(a.recv_big(&mut Vec::new()), Ok(None)));
        // A record that is too long stays an error.
        let (a, b) = Chan::pair().unwrap();
        b.send(&vec![0u8; MAX + 1]).unwrap();
        assert!(a.recv().is_err());
    }

    fn name(text: &str) -> Name {
        Name::parse(text).unwrap()
    }

    fn ups() -> Vec<Up> {
        vec![
            Up::Tcp {
                id: 1,
                addr: "203.0.113.9".parse().unwrap(),
                port: 443,
            },
            Up::Tcp {
                id: u32::MAX,
                addr: "2001:db8::7".parse().unwrap(),
                port: 65535,
            },
            Up::Hello {
                id: 2,
                hello: Hello::Name(name("api.example.com")),
            },
            Up::Hello {
                id: 2,
                hello: Hello::Name(name(&["a".repeat(63).as_str(); 4].join(".")[..253])),
            },
            Up::Hello {
                id: 3,
                hello: Hello::NoName,
            },
            Up::Hello {
                id: 4,
                hello: Hello::Absent,
            },
            Up::Hello {
                id: 4,
                hello: Hello::Encrypted(None),
            },
            Up::Hello {
                id: 4,
                hello: Hello::Encrypted(Some(name("api.example.com"))),
            },
            Up::Sock { id: 5 },
            Up::Ask {
                id: 6,
                qtype: 28,
                name: name("example.com"),
            },
            Up::InSock { id: 7 },
            Up::InNone { id: 8 },
            Up::Refused {
                addr: "1.1.1.1".parse().unwrap(),
                packet: Packet::Tcp(22),
            },
            Up::Refused {
                addr: "2001:db8::7".parse().unwrap(),
                packet: Packet::Udp(65535),
            },
            Up::Refused {
                addr: "9.9.9.9".parse().unwrap(),
                packet: Packet::Other,
            },
        ]
    }

    #[test]
    fn a_refused_packet_has_a_port_when_its_protocol_has_one() {
        let refused = |rest: &[u8]| Up::decode(&[&[9u8, 0, 0, 0, 0][..], rest].concat());
        assert_eq!(
            refused(&[1, 4, 1, 1, 1, 1, 0, 22]),
            Ok(Up::Refused {
                addr: "1.1.1.1".parse().unwrap(),
                packet: Packet::Tcp(22)
            })
        );
        assert!(refused(&[0, 4, 1, 1, 1, 1]).is_ok());
        // A port with no protocol for it, a protocol that is none, and a
        // number of a request, which a refusal lacks.
        assert_eq!(refused(&[0, 4, 1, 1, 1, 1, 0, 22]), Err(BadRecord));
        assert_eq!(refused(&[3, 4, 1, 1, 1, 1, 0, 22]), Err(BadRecord));
        assert_eq!(refused(&[1, 4, 1, 1, 1, 1]), Err(BadRecord));
        assert_eq!(
            Up::decode(&[9, 0, 0, 0, 1, 1, 4, 1, 1, 1, 1, 0, 22]),
            Err(BadRecord)
        );
    }

    fn downs() -> Vec<Down> {
        vec![
            Down::NeedHello { id: 1 },
            Down::Go { id: 2 },
            Down::Refuse {
                id: 3,
                alert: false,
            },
            Down::Refuse { id: 3, alert: true },
            Down::Answer {
                id: 4,
                rcode: 3,
                ttl: 0,
                addrs: vec![],
            },
            Down::Answer {
                id: 5,
                rcode: 0,
                ttl: 300,
                addrs: vec!["1.2.3.4".parse().unwrap(), "2606:4700::1".parse().unwrap()],
            },
            Down::Answer {
                id: 6,
                rcode: 0,
                ttl: u32::MAX,
                addrs: vec!["2606:4700::1".parse().unwrap(); MAX_ADDRS],
            },
            Down::FlowEnd {
                id: 7,
                refused: true,
            },
            Down::FlowEnd {
                id: 7,
                refused: false,
            },
            Down::InTcp {
                id: 8,
                peer: "10.255.255.1:40000".parse().unwrap(),
                port: 8080,
            },
            Down::InTcp {
                id: 8,
                peer: "[2001:db8::99]:40000".parse().unwrap(),
                port: 65535,
            },
        ]
    }

    fn sock(text: &str) -> SocketAddr {
        text.parse().unwrap()
    }

    /// The records that carry a datagram: the last field is each byte that is left.
    fn with_data(data: Vec<u8>) -> (Vec<Up>, Vec<Down>) {
        (
            vec![
                Up::Flow {
                    id: 7,
                    from: sock("10.255.255.2:40000"),
                    to: sock("[2001:db8::7]:4433"),
                    data: data.clone(),
                },
                Up::Datagram {
                    id: 8,
                    data: data.clone(),
                },
            ],
            vec![
                Down::InUdp {
                    id: 9,
                    peer: sock("[fd00:7261::1]:5000"),
                    port: 4433,
                    data: data.clone(),
                },
                Down::Say {
                    from: sock("203.0.113.7:4433"),
                    to: sock("10.255.255.2:4433"),
                    data,
                },
            ],
        )
    }

    #[test]
    fn a_record_carries_a_datagram_of_any_content_and_length() {
        for data in [
            Vec::new(),
            vec![0],
            b"\x05\x00\x00\x00\x01".to_vec(),
            vec![0xa5; MAX_DATAGRAM],
        ] {
            let (ups, downs) = with_data(data);
            for up in ups {
                let bytes = up.encode();
                assert!(bytes.len() <= BIG);
                assert_eq!(Up::decode(&bytes), Ok(up));
            }
            for down in downs {
                let bytes = down.encode();
                assert!(bytes.len() <= BIG);
                assert_eq!(Down::decode(&bytes), Ok(down));
            }
        }
        // A datagram that is longer than any datagram is no record, and a
        // record that is cut inside its fields is none.
        let (ups, downs) = with_data(vec![1; MAX_DATAGRAM + 1]);
        assert!(ups.iter().all(|up| Up::decode(&up.encode()).is_err()));
        assert!(downs
            .iter()
            .all(|down| Down::decode(&down.encode()).is_err()));
        let (ups, downs) = with_data(Vec::new());
        for bytes in ups.iter().map(Up::encode) {
            for cut in 0..bytes.len() {
                assert_eq!(Up::decode(&bytes[..cut]), Err(BadRecord));
            }
        }
        for bytes in downs.iter().map(Down::encode) {
            for cut in 0..bytes.len() {
                assert_eq!(Down::decode(&bytes[..cut]), Err(BadRecord));
            }
        }
        // A datagram of no request has the number 0.
        let mut say = downs[1].encode();
        say[4] = 1;
        assert_eq!(Down::decode(&say), Err(BadRecord));
        // The longest record crosses the socket whole.
        let (a, b) = Chan::pair().unwrap();
        let (ups, _) = with_data(vec![0x5a; MAX_DATAGRAM]);
        a.send(&ups[0].encode()).unwrap();
        let mut buf = Vec::new();
        let (len, fds) = b.recv_big(&mut buf).unwrap().unwrap();
        assert_eq!(
            (Up::decode(&buf[..len]).as_ref(), fds.len()),
            (Ok(&ups[0]), 0)
        );
        drop(a);
        assert!(b.recv_big(&mut buf).unwrap().is_none());
    }

    #[test]
    fn the_mover_reads_a_pair_a_flow_and_an_order_to_end_one() {
        for record in [
            ToMover::Pair(Move { id: 1 << 40 }),
            ToMover::Flow {
                id: 9,
                by_task: true,
            },
            ToMover::Flow {
                id: 9,
                by_task: false,
            },
            ToMover::Evict { inward: false },
            ToMover::Evict { inward: true },
            ToMover::End { id: 1 << 40 },
        ] {
            let bytes = record.encode();
            assert_eq!(ToMover::decode(&bytes), Ok(record));
            for cut in 0..bytes.len() {
                assert_eq!(ToMover::decode(&bytes[..cut]), Err(BadRecord));
            }
            assert_eq!(ToMover::decode(&[bytes, vec![0]].concat()), Err(BadRecord));
        }
        assert_eq!(
            ToMover::decode(&[2, 0, 0, 0, 0, 0, 0, 0, 1]),
            Err(BadRecord)
        );
    }

    #[test]
    fn each_record_decodes_to_itself() {
        for up in ups() {
            let bytes = up.encode();
            assert!(bytes.len() <= MAX);
            assert_eq!(Up::decode(&bytes), Ok(up));
        }
        for down in downs() {
            let bytes = down.encode();
            assert!(bytes.len() <= MAX, "{}", bytes.len());
            assert_eq!(Down::decode(&bytes), Ok(down));
        }
        // A record without a name is at most 64 bytes, as RFC 0002 states.
        assert!(
            Up::Tcp {
                id: 1,
                addr: "2001:db8::7".parse().unwrap(),
                port: 1
            }
            .encode()
            .len()
                <= 64
        );
        let many = Down::Answer {
            id: 1,
            rcode: 0,
            ttl: 1,
            addrs: vec!["1.2.3.4".parse().unwrap(); 100],
        };
        assert!(
            matches!(Down::decode(&many.encode()), Ok(Down::Answer { addrs, .. }) if addrs.len() == MAX_ADDRS)
        );
    }

    #[test]
    fn a_cut_or_longer_record_is_no_record() {
        for bytes in ups().iter().map(Up::encode) {
            for cut in 0..bytes.len() {
                assert_eq!(Up::decode(&bytes[..cut]), Err(BadRecord), "{bytes:?} {cut}");
            }
            assert_eq!(
                Up::decode(&[bytes.clone(), vec![0]].concat()),
                Err(BadRecord)
            );
        }
        for bytes in downs().iter().map(Down::encode) {
            for cut in 0..bytes.len() {
                assert_eq!(
                    Down::decode(&bytes[..cut]),
                    Err(BadRecord),
                    "{bytes:?} {cut}"
                );
            }
            assert_eq!(
                Down::decode(&[bytes.clone(), vec![0]].concat()),
                Err(BadRecord)
            );
        }
    }

    #[test]
    fn the_records_of_the_mover_have_one_form() {
        let moved = Moved {
            id: 7,
            up: 1,
            down: 2,
            reset: false,
            replaced: false,
        };
        for bytes in [Move { id: 7 }.encode(), moved.encode()] {
            for cut in 0..bytes.len() {
                assert_eq!(Move::decode(&bytes[..cut]), Err(BadRecord));
                assert_eq!(Moved::decode(&bytes[..cut]), Err(BadRecord));
            }
            let longer = [bytes.clone(), vec![0]].concat();
            assert_eq!(Move::decode(&longer), Err(BadRecord));
            assert_eq!(Moved::decode(&longer), Err(BadRecord));
        }
        for record in [
            FromMover::Moved(moved),
            FromMover::NoFlow { inward: false },
            FromMover::NoFlow { inward: true },
        ] {
            let bytes = record.encode();
            assert_eq!(FromMover::decode(&bytes), Ok(record));
            for cut in 0..bytes.len() {
                assert_eq!(FromMover::decode(&bytes[..cut]), Err(BadRecord));
            }
            let longer = [bytes, vec![0]].concat();
            assert_eq!(FromMover::decode(&longer), Err(BadRecord));
        }
        assert_eq!(FromMover::decode(&[3, 2]), Err(BadRecord));
        assert_eq!(ToMover::decode(&[4, 2]), Err(BadRecord));
        // Each record is no record of the other kind, and a reset is 0 or 1.
        assert_eq!(Move::decode(&moved.encode()), Err(BadRecord));
        assert_eq!(Moved::decode(&Move { id: 7 }.encode()), Err(BadRecord));
        let mut bytes = moved.encode();
        *bytes.last_mut().unwrap() = 2;
        assert_eq!(Moved::decode(&bytes), Err(BadRecord));
    }

    #[test]
    fn fields_out_of_range() {
        let ask = |text: &[u8]| [&[4u8, 0, 0, 0, 1, 0, 1, text.len() as u8][..], text].concat();
        assert!(Up::decode(&ask(b"a.example")).is_ok());
        // A name that is not in canonical form, a length that lies, a family that is none.
        for text in [
            &b"A.example"[..],
            b"a.example.",
            b"a..example",
            b"",
            b"1.2.3.4",
            b"a b",
            b"\xff",
        ] {
            assert_eq!(Up::decode(&ask(text)), Err(BadRecord), "{text:?}");
        }
        let mut lie = ask(b"a.example");
        lie[7] = 200;
        assert_eq!(Up::decode(&lie), Err(BadRecord));
        assert_eq!(
            Up::decode(&[1, 0, 0, 0, 1, 5, 1, 2, 3, 4, 0, 80]),
            Err(BadRecord)
        );
        assert_eq!(
            Up::decode(&[1, 0, 0, 0, 1, 6, 1, 2, 3, 4, 0, 80]),
            Err(BadRecord)
        );
        assert_eq!(Up::decode(&[2, 0, 0, 0, 1, 5]), Err(BadRecord));
        assert_eq!(Up::decode(&[9, 0, 0, 0, 1]), Err(BadRecord));
        assert_eq!(Down::decode(&[5, 0, 0, 0, 1, 2]), Err(BadRecord));
        assert_eq!(Down::decode(&[3, 0, 0, 0, 1, 2]), Err(BadRecord));
        assert_eq!(
            Down::decode(&[4, 0, 0, 0, 1, 16, 0, 0, 0, 0, 0]),
            Err(BadRecord)
        );
        assert_eq!(
            Down::decode(&[4, 0, 0, 0, 1, 0, 0, 0, 0, 0, 33]),
            Err(BadRecord)
        );
        assert_eq!(
            Down::decode(&[4, 0, 0, 0, 1, 0, 0, 0, 0, 0, 2, 4, 1, 2, 3, 4]),
            Err(BadRecord)
        );
        assert_eq!(Down::decode(&[0, 0, 0, 0, 1]), Err(BadRecord));
        let mut noise = 1u64;
        for len in 0..400 {
            let bytes: Vec<u8> = (0..len)
                .map(|_| {
                    noise = noise
                        .wrapping_mul(6364136223846793005)
                        .wrapping_add(1442695040888963407);
                    (noise >> 59) as u8
                })
                .collect();
            let _ = Up::decode(&bytes);
            let _ = Down::decode(&bytes);
        }
    }

    #[test]
    fn records_cross_a_socket() {
        let (a, b) = Chan::pair().unwrap();
        let (c, _d) = Chan::pair().unwrap();
        for up in ups() {
            a.send(&up.encode()).unwrap();
        }
        a.send_with(&Up::Sock { id: 9 }.encode(), &[c.as_fd()])
            .unwrap();
        for up in ups() {
            let (bytes, fds) = b.recv().unwrap().unwrap();
            assert_eq!((Up::decode(&bytes), fds.len()), (Ok(up), 0));
        }
        let (bytes, fds) = b.recv().unwrap().unwrap();
        assert_eq!((Up::decode(&bytes), fds.len()), (Ok(Up::Sock { id: 9 }), 1));
        // The records of the mover: two sockets one way, and a close the other way.
        a.send_with(&Move { id: 1 << 40 }.encode(), &[c.as_fd(), c.as_fd()])
            .unwrap();
        let (bytes, fds) = b.recv().unwrap().unwrap();
        assert_eq!(
            (Move::decode(&bytes), fds.len()),
            (Ok(Move { id: 1 << 40 }), 2)
        );
        let moved = Moved {
            id: 1 << 40,
            up: 5,
            down: u64::MAX,
            reset: true,
            replaced: false,
        };
        b.send_plain(&moved.encode()).unwrap();
        let (bytes, fds) = a.recv().unwrap().unwrap();
        assert_eq!((Moved::decode(&bytes), fds.len()), (Ok(moved), 0));
        drop(a);
        assert!(b.recv().unwrap().is_none());
    }
}
