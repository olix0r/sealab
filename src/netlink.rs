//! The list of the host's addresses, over one netlink socket.
//!
//! The opener makes the socket before it confines itself, and makes no other
//! after. Each question is one dump of the kernel's route netlink. The kernel
//! alone writes the bytes that this module reads.

#![forbid(unsafe_code)]

use crate::sys;
use socket2::{Domain, Protocol, Socket, Type};
use std::io;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};
use std::os::fd::{AsFd, OwnedFd};
use std::sync::Mutex;

/// `RTM_NEWADDR`, `RTM_GETADDR`, `NLMSG_ERROR` and `NLMSG_DONE` of
/// `linux/rtnetlink.h` and `linux/netlink.h`.
const RTM_NEWADDR: u16 = 20;
const RTM_GETADDR: u16 = 22;
const NLMSG_ERROR: u16 = 2;
const NLMSG_DONE: u16 = 3;
/// `NLM_F_REQUEST | NLM_F_ROOT | NLM_F_MATCH`: a dump of each address.
const DUMP: u16 = 0x301;
/// `IFA_ADDRESS` and `IFA_LOCAL` of `linux/if_addr.h`.
const IFA_ADDRESS: u16 = 1;
const IFA_LOCAL: u16 = 2;
/// The length of `struct nlmsghdr`, of `struct ifaddrmsg` and of `struct rtattr`.
const HEADER: usize = 16;
const IFADDRMSG: usize = 8;
const ATTR: usize = 4;
/// The kernel writes no longer part of a dump at one time.
const BUF: usize = 32 * 1024;

/// The netlink socket, and the number of the last question.
pub struct Addresses(Mutex<(OwnedFd, u32)>);

fn bad(what: &str) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, what.to_string())
}

fn u16_at(bytes: &[u8], at: usize) -> Option<u16> {
    Some(u16::from_ne_bytes(bytes.get(at..at + 2)?.try_into().ok()?))
}

fn u32_at(bytes: &[u8], at: usize) -> Option<u32> {
    Some(u32::from_ne_bytes(bytes.get(at..at + 4)?.try_into().ok()?))
}

/// A length, rounded up to the alignment of netlink.
fn aligned(len: usize) -> usize {
    (len + 3) & !3
}

/// The request for a dump of each address of each family.
fn request(seq: u32) -> Vec<u8> {
    let mut out = Vec::with_capacity(HEADER + IFADDRMSG);
    out.extend_from_slice(&((HEADER + IFADDRMSG) as u32).to_ne_bytes());
    out.extend_from_slice(&RTM_GETADDR.to_ne_bytes());
    out.extend_from_slice(&DUMP.to_ne_bytes());
    out.extend_from_slice(&seq.to_ne_bytes());
    out.extend_from_slice(&0u32.to_ne_bytes());
    // `struct ifaddrmsg` with the family `AF_UNSPEC`: all zero.
    out.extend_from_slice(&[0u8; IFADDRMSG]);
    out
}

/// The address that one `RTM_NEWADDR` holds: the local address when the
/// message has one, as for a link between two points, and else the address.
fn address(body: &[u8]) -> Option<IpAddr> {
    let mut attrs = body.get(IFADDRMSG..)?;
    let (mut local, mut addr) = (None, None);
    while attrs.len() >= ATTR {
        let len = u16_at(attrs, 0)? as usize;
        let kind = u16_at(attrs, 2)?;
        let value = attrs.get(ATTR..len)?;
        let found = match value.len() {
            4 => Some(IpAddr::V4(Ipv4Addr::from(<[u8; 4]>::try_from(value).ok()?))),
            16 => Some(IpAddr::V6(Ipv6Addr::from(
                <[u8; 16]>::try_from(value).ok()?,
            ))),
            _ => None,
        };
        match kind {
            IFA_LOCAL => local = found,
            IFA_ADDRESS => addr = found,
            _ => {}
        }
        attrs = attrs.get(aligned(len)..).unwrap_or_default();
    }
    local.or(addr)
}

/// Reads the messages of one packet of a dump into `out`. It gives true when
/// the dump is whole. A message of another question is skipped.
fn read(packet: &[u8], seq: u32, out: &mut Vec<IpAddr>) -> io::Result<bool> {
    let mut rest = packet;
    while !rest.is_empty() {
        let len = u32_at(rest, 0).ok_or_else(|| bad("a netlink message is cut"))? as usize;
        let message = match rest.get(..len) {
            Some(message) if len >= HEADER => message,
            _ => return Err(bad("a netlink message has a false length")),
        };
        let kind = u16_at(message, 4).unwrap_or(0);
        if u32_at(message, 8) == Some(seq) {
            match kind {
                NLMSG_DONE => return Ok(true),
                NLMSG_ERROR => return Err(bad("the kernel refuses the list of addresses")),
                RTM_NEWADDR => out.extend(address(&message[HEADER..])),
                _ => {}
            }
        }
        rest = rest.get(aligned(len)..).unwrap_or_default();
    }
    Ok(false)
}

impl Addresses {
    /// Makes the socket. The kernel gives it an address at the first question.
    pub fn open() -> io::Result<Addresses> {
        let socket = Socket::new(
            Domain::from(libc::AF_NETLINK),
            Type::RAW,
            Some(Protocol::from(libc::NETLINK_ROUTE)),
        )?;
        Ok(Addresses(Mutex::new((socket.into(), 0))))
    }

    /// Each address that an interface of this network namespace holds at this moment.
    pub fn held(&self) -> io::Result<Vec<IpAddr>> {
        // One question at a time: the answer is the next packets of the socket.
        let mut guard = self
            .0
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        guard.1 = guard.1.wrapping_add(1);
        let (socket, seq) = (guard.0.as_fd(), guard.1);
        sys::send(socket, &request(seq), &[])?;
        let mut out = Vec::new();
        let mut buf = vec![0u8; BUF];
        loop {
            let (len, _) = sys::recv(socket, &mut buf)?;
            if len == 0 {
                return Err(bad("the netlink socket ends"));
            }
            if read(&buf[..len], seq, &mut out)? {
                return Ok(out);
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_host_holds_its_loopback() {
        let addresses = Addresses::open().unwrap();
        for _ in 0..3 {
            let held = addresses.held().unwrap();
            assert!(held.contains(&"127.0.0.1".parse().unwrap()), "{held:?}");
        }
    }

    fn message(kind: u16, seq: u32, body: &[u8]) -> Vec<u8> {
        let mut out = ((HEADER + body.len()) as u32).to_ne_bytes().to_vec();
        out.extend_from_slice(&kind.to_ne_bytes());
        out.extend_from_slice(&2u16.to_ne_bytes());
        out.extend_from_slice(&seq.to_ne_bytes());
        out.extend_from_slice(&0u32.to_ne_bytes());
        out.extend_from_slice(body);
        out.resize(aligned(out.len()), 0);
        out
    }

    fn attr(kind: u16, value: &[u8]) -> Vec<u8> {
        let mut out = ((ATTR + value.len()) as u16).to_ne_bytes().to_vec();
        out.extend_from_slice(&kind.to_ne_bytes());
        out.extend_from_slice(value);
        out.resize(aligned(out.len()), 0);
        out
    }

    #[test]
    fn a_dump_gives_the_local_address_of_each_message() {
        let mut v4 = vec![0u8; IFADDRMSG];
        // A link between two points: the address is the peer's, the local one is the host's.
        v4.extend(attr(IFA_ADDRESS, &[10, 0, 0, 2]));
        v4.extend(attr(IFA_LOCAL, &[10, 0, 0, 1]));
        v4.extend(attr(3, b"tun0\0"));
        let mut v6 = vec![0u8; IFADDRMSG];
        v6.extend(attr(6, &[0u8; 16]));
        v6.extend(attr(IFA_ADDRESS, &Ipv6Addr::LOCALHOST.octets()));
        let mut packet = message(RTM_NEWADDR, 7, &v4);
        packet.extend(message(RTM_NEWADDR, 6, &v4));
        packet.extend(message(RTM_NEWADDR, 7, &v6));
        let mut out = Vec::new();
        assert!(!read(&packet, 7, &mut out).unwrap());
        assert_eq!(
            out,
            [
                "10.0.0.1".parse::<IpAddr>().unwrap(),
                "::1".parse().unwrap()
            ]
        );
        assert!(read(&message(NLMSG_DONE, 7, &[0; 4]), 7, &mut out).unwrap());
        // The end of another question is no end of this one.
        assert!(!read(&message(NLMSG_DONE, 6, &[0; 4]), 7, &mut out).unwrap());
        assert!(read(&message(NLMSG_ERROR, 7, &[0; 20]), 7, &mut out).is_err());
    }

    #[test]
    fn false_lengths_are_errors_and_no_panic() {
        let mut out = Vec::new();
        let whole = message(RTM_NEWADDR, 1, &[0u8; IFADDRMSG]);
        for cut in 1..whole.len() {
            assert!(read(&whole[..cut], 1, &mut out).is_err(), "{cut}");
        }
        let mut short = whole.clone();
        short[..4].copy_from_slice(&3u32.to_ne_bytes());
        assert!(read(&short, 1, &mut out).is_err());
        // An attribute that claims more than the message holds, or less than its header.
        for len in [0u16, 3, 400] {
            let mut body = vec![0u8; IFADDRMSG];
            body.extend_from_slice(&len.to_ne_bytes());
            body.extend_from_slice(&IFA_LOCAL.to_ne_bytes());
            body.extend_from_slice(&[1, 2, 3, 4]);
            assert_eq!(address(&body), None, "{len}");
        }
        assert!(out.is_empty());
    }
}
