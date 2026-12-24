//! The records between the pieces, and the socket that carries them.
//!
//! A record is one packet of a `SOCK_SEQPACKET` socket. Each has a fixed form,
//! and a record with a wrong length or a field out of range is no record.

#![forbid(unsafe_code)]

use crate::decide::Hello;
use crate::name::Name;
use crate::sys;
use socket2::{Domain, Socket, Type};
use std::io;
use std::net::IpAddr;
use std::os::fd::{AsFd, BorrowedFd, OwnedFd};

/// The longest record: an answer with `MAX_ADDRS` addresses.
pub const MAX: usize = 10 + 1 + 17 * MAX_ADDRS;
/// The most addresses in one answer between two pieces.
pub const MAX_ADDRS: usize = 32;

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

    fn u16(&mut self) -> Result<u16, BadRecord> {
        let b = self.take(2)?;
        Ok(u16::from_be_bytes([b[0], b[1]]))
    }

    fn u32(&mut self) -> Result<u32, BadRecord> {
        let b = self.take(4)?;
        Ok(u32::from_be_bytes([b[0], b[1], b[2], b[3]]))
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
                    _ => return Err(BadRecord),
                },
            },
            3 => Up::Sock { id },
            4 => Up::Ask {
                id,
                qtype: r.u16()?,
                name: r.name()?,
            },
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
            _ => return Err(BadRecord),
        };
        r.end(record)
    }
}

/// One end of a socket of records between two pieces.
pub struct Chan(OwnedFd);

impl Chan {
    /// Two joined ends. Each piece gets one end before it starts.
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
        sys::send(self.0.as_fd(), record, None)
    }

    pub fn send_with(&self, record: &[u8], pass: BorrowedFd<'_>) -> io::Result<()> {
        sys::send(self.0.as_fd(), record, Some(pass))
    }

    /// The next record, and the descriptor that came with it. `None` is the end:
    /// the peer is gone.
    pub fn recv(&self) -> io::Result<Option<(Vec<u8>, Option<OwnedFd>)>> {
        let mut buf = [0u8; MAX];
        let (len, fd) = sys::recv(self.0.as_fd(), &mut buf)?;
        if len == 0 {
            return Ok(None);
        }
        Ok(Some((buf[..len].to_vec(), fd)))
    }
}

impl AsFd for Chan {
    fn as_fd(&self) -> BorrowedFd<'_> {
        self.0.as_fd()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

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
            Up::Sock { id: 5 },
            Up::Ask {
                id: 6,
                qtype: 28,
                name: name("example.com"),
            },
        ]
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
        ]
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
        assert_eq!(Up::decode(&[2, 0, 0, 0, 1, 3]), Err(BadRecord));
        assert_eq!(Up::decode(&[9, 0, 0, 0, 1]), Err(BadRecord));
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
        a.send_with(&Up::Sock { id: 9 }.encode(), c.as_fd())
            .unwrap();
        for up in ups() {
            let (bytes, fd) = b.recv().unwrap().unwrap();
            assert_eq!((Up::decode(&bytes), fd.is_none()), (Ok(up), true));
        }
        let (bytes, fd) = b.recv().unwrap().unwrap();
        assert_eq!(
            (Up::decode(&bytes), fd.is_some()),
            (Ok(Up::Sock { id: 9 }), true)
        );
        drop(a);
        assert!(b.recv().unwrap().is_none());
    }
}
