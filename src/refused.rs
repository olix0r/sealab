//! The log of the island's table: what the gate learns of a packet that the
//! chain `refuse` rejects.
//!
//! A rule `log group 5` of the table gives each logged packet to the socket
//! of nfnetlink_log that binds the group (the trial T11). The gate opens that
//! socket before it confines itself, and makes no other after: its seccomp
//! list permits no socket of netlink.
//!
//! The kernel writes the frame of each message, and a task writes the bytes
//! of the packet inside. The reader bounds each length, and keeps four things
//! of a message: the family, the protocol, the destination address and the
//! destination port.

#![forbid(unsafe_code)]

use crate::sys;
use crate::wire::Packet;
use socket2::{Domain, Protocol, Socket, Type};
use std::io;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};
use std::os::fd::{AsFd, OwnedFd};

/// The group that the rules of the chain `refuse` log to.
pub const GROUP: u16 = 5;
/// The bytes of each packet that the kernel copies: the longest IPv4 header
/// and the ports behind it, or the IPv6 header, two short extension headers
/// and the ports.
const COPIED: usize = 64;

/// `NFNL_SUBSYS_ULOG << 8` with `NFULNL_MSG_PACKET` and with
/// `NFULNL_MSG_CONFIG`, of `linux/netfilter/nfnetlink.h` and
/// `linux/netfilter/nfnetlink_log.h`.
const MSG_PACKET: u16 = 4 << 8;
const MSG_CONFIG: u16 = (4 << 8) | 1;
/// `NLMSG_ERROR`, and `NLM_F_REQUEST | NLM_F_ACK`.
const NLMSG_ERROR: u16 = 2;
const REQUEST_ACK: u16 = 5;
/// `NFULA_CFG_CMD` with `NFULNL_CFG_CMD_BIND`, `NFULA_CFG_MODE` with
/// `NFULNL_COPY_PACKET`, and `NFULA_CFG_QTHRESH`.
const CFG_CMD: u16 = 1;
const CMD_BIND: u8 = 1;
const CFG_MODE: u16 = 2;
const COPY_PACKET: u8 = 2;
const CFG_QTHRESH: u16 = 5;
/// `NFULA_PAYLOAD` and `NFULA_UID`.
const PAYLOAD: u16 = 9;
const UID: u16 = 11;
/// The bits of the type of an attribute that say how to read it, and not
/// what it is: `NLA_F_NESTED | NLA_F_NET_BYTEORDER`.
const TYPE_FLAGS: u16 = 0xc000;
/// The length of `struct nlmsghdr`, of `struct nfgenmsg` and of `struct nlattr`.
const HEADER: usize = 16;
const GENMSG: usize = 4;
const ATTR: usize = 4;
/// More than the kernel writes for one packet with `COPIED` bytes.
const BUF: usize = 4096;
/// The most messages that the reader takes from one datagram, and the most
/// attributes from one message. With a threshold of 1 the kernel writes one
/// message, with fewer than 20 attributes.
const MAX_MESSAGES: usize = 16;
const MAX_ATTRS: usize = 32;
/// The most extension headers of IPv6 that the reader steps over. No more fit
/// in `COPIED` bytes before a port.
const MAX_EXTENSIONS: usize = 2;
/// `ENOBUFS`: the socket lost messages, because the reader was slow.
const ENOBUFS: i32 = 105;

const TCP: u8 = 6;
const UDP: u8 = 17;

fn u16_ne(bytes: &[u8], at: usize) -> Option<u16> {
    Some(u16::from_ne_bytes(bytes.get(at..at + 2)?.try_into().ok()?))
}

fn u32_ne(bytes: &[u8], at: usize) -> Option<u32> {
    Some(u32::from_ne_bytes(bytes.get(at..at + 4)?.try_into().ok()?))
}

fn u16_be(bytes: &[u8], at: usize) -> Option<u16> {
    Some(u16::from_be_bytes(bytes.get(at..at + 2)?.try_into().ok()?))
}

/// A length, rounded up to the alignment of netlink.
fn aligned(len: usize) -> usize {
    (len + 3) & !3
}

/// A message that sets one attribute of the group's configuration.
fn config(seq: u32, kind: u16, data: &[u8]) -> Vec<u8> {
    let attr = ATTR + data.len();
    let len = HEADER + GENMSG + aligned(attr);
    let mut out = Vec::with_capacity(len);
    out.extend_from_slice(&(len as u32).to_ne_bytes());
    out.extend_from_slice(&MSG_CONFIG.to_ne_bytes());
    out.extend_from_slice(&REQUEST_ACK.to_ne_bytes());
    out.extend_from_slice(&seq.to_ne_bytes());
    out.extend_from_slice(&0u32.to_ne_bytes());
    // `struct nfgenmsg`: no family, version 0, and the group. One group
    // holds the packets of both families.
    out.extend_from_slice(&[0, 0]);
    out.extend_from_slice(&GROUP.to_be_bytes());
    out.extend_from_slice(&(attr as u16).to_ne_bytes());
    out.extend_from_slice(&kind.to_ne_bytes());
    out.extend_from_slice(data);
    out.resize(len, 0);
    out
}

/// The three messages that bind the group: the bind, the copy of the first
/// `COPIED` bytes of each packet, and a threshold of 1. Without the
/// threshold, the kernel holds a message until 100 packets wait or one
/// second passes.
fn configs() -> [Vec<u8>; 3] {
    // `struct nfulnl_msg_config_mode`: the range, the mode, and one byte of padding.
    let mut mode = (COPIED as u32).to_be_bytes().to_vec();
    mode.extend_from_slice(&[COPY_PACKET, 0]);
    [
        config(1, CFG_CMD, &[CMD_BIND]),
        config(2, CFG_MODE, &mode),
        config(3, CFG_QTHRESH, &1u32.to_be_bytes()),
    ]
}

/// Reads the kernel's answer to message `seq`: an error message with the
/// number 0 says yes.
fn acked(answer: &[u8], seq: u32) -> io::Result<()> {
    let bad = |what: &str| io::Error::new(io::ErrorKind::InvalidData, what.to_string());
    if u16_ne(answer, 4) != Some(NLMSG_ERROR) || u32_ne(answer, 8) != Some(seq) {
        return Err(bad("the kernel gives no answer to the configuration"));
    }
    let error = u32_ne(answer, HEADER).ok_or_else(|| bad("the kernel's answer is cut"))? as i32;
    match error.checked_neg() {
        Some(0) => Ok(()),
        // The kernel writes the error as a negative number.
        Some(error) => Err(io::Error::from_raw_os_error(error)),
        None => Err(bad("the kernel's answer has no number")),
    }
}

/// The destination of one packet, and its protocol and port. `family` is
/// the family that the kernel names for the packet, and `packet` starts at
/// the IP header. `None` is a packet that is no whole header of that family.
fn destination(family: u8, packet: &[u8]) -> Option<(IpAddr, Packet)> {
    let packet = &packet[..packet.len().min(COPIED)];
    let version = packet.first()? >> 4;
    // The place of the transport header, and its protocol when it is there.
    let (addr, protocol, at): (IpAddr, Option<u8>, usize) = match (i32::from(family), version) {
        (libc::AF_INET, 4) => {
            let header = usize::from(packet[0] & 0xf) * 4;
            if !(20..=60).contains(&header) {
                return None;
            }
            let addr: [u8; 4] = packet.get(16..20)?.try_into().ok()?;
            // A later fragment holds no transport header.
            let first = u16_be(packet, 6)? & 0x1fff == 0;
            (
                Ipv4Addr::from(addr).into(),
                first.then_some(packet[9]),
                header,
            )
        }
        (libc::AF_INET6, 6) => {
            let addr: [u8; 16] = packet.get(24..40)?.try_into().ok()?;
            let (mut next, mut at) = (Some(packet[6]), 40);
            for _ in 0..MAX_EXTENSIONS {
                let size = match next {
                    // Hop-by-hop options, a routing header, destination options.
                    Some(0 | 43 | 60) => packet.get(at + 1).map(|len| (usize::from(*len) + 1) * 8),
                    // A fragment header. A later fragment holds no transport header.
                    Some(44) => u16_be(packet, at + 2)
                        .filter(|offset| offset & 0xfff8 == 0)
                        .map(|_| 8),
                    _ => break,
                };
                next = size.and_then(|_| packet.get(at).copied());
                at += size.unwrap_or(0);
            }
            (Ipv6Addr::from(addr).into(), next, at)
        }
        _ => return None,
    };
    let port = u16_be(packet, at + 2);
    let packet = match (protocol, port) {
        (Some(TCP), Some(port)) => Packet::Tcp(port),
        (Some(UDP), Some(port)) => Packet::Udp(port),
        _ => Packet::Other,
    };
    Some((addr, packet))
}

/// The refused packets of processes in one datagram of the log socket.
///
/// The kernel names the user of the socket that sent a packet (`NFULA_UID`).
/// A packet with no such user is the kernel's own, such as a router
/// solicitation on the dummy interface, and gives no refusal: a fact states
/// what a task did.
pub fn refusals(datagram: &[u8]) -> Vec<(IpAddr, Packet)> {
    let mut found = Vec::new();
    let mut rest = datagram;
    for _ in 0..MAX_MESSAGES {
        let Some(len) = u32_ne(rest, 0).map(|len| len as usize) else {
            break;
        };
        let Some(message) = rest.get(..len).filter(|_| len >= HEADER + GENMSG) else {
            break;
        };
        rest = rest.get(aligned(len)..).unwrap_or_default();
        if u16_ne(message, 4) != Some(MSG_PACKET) || u16_be(message, HEADER + 2) != Some(GROUP) {
            continue;
        }
        let family = message[HEADER];
        let (mut payload, mut of_a_process) = (None, false);
        let mut attrs = &message[HEADER + GENMSG..];
        for _ in 0..MAX_ATTRS {
            let (Some(len), Some(kind)) = (u16_ne(attrs, 0), u16_ne(attrs, 2)) else {
                break;
            };
            let len = usize::from(len);
            let Some(data) = attrs.get(ATTR..len) else {
                break;
            };
            match kind & !TYPE_FLAGS {
                PAYLOAD => payload = Some(data),
                UID => of_a_process = true,
                _ => {}
            }
            attrs = attrs.get(aligned(len)..).unwrap_or_default();
        }
        if let (Some(payload), true) = (payload, of_a_process) {
            found.extend(destination(family, payload));
        }
    }
    found
}

/// The socket of the log group.
pub struct Log(OwnedFd);

impl Log {
    /// Opens the socket in the network namespace of this process and binds
    /// the group. The kernel asks for `CAP_NET_ADMIN` over that namespace.
    pub fn open() -> io::Result<Log> {
        let socket = Socket::new(
            Domain::from(libc::AF_NETLINK),
            Type::RAW,
            Some(Protocol::from(libc::NETLINK_NETFILTER)),
        )?;
        let mut answer = [0u8; BUF];
        for (seq, message) in (1..).zip(configs()) {
            sys::send(socket.as_fd(), &message, &[])?;
            let (len, _) = sys::recv(socket.as_fd(), &mut answer)?;
            acked(&answer[..len], seq)?;
        }
        Ok(Log(socket.into()))
    }

    /// Waits for the next datagram, and gives its refusals. A datagram that
    /// is longer than any message of the kernel gives none, and so does the
    /// kernel's word that the socket lost messages. An error is the end of
    /// the socket.
    pub fn read(&self) -> io::Result<Vec<(IpAddr, Packet)>> {
        let mut buf = [0u8; BUF];
        match sys::recv(self.0.as_fd(), &mut buf) {
            Ok((len, _)) => Ok(refusals(&buf[..len])),
            Err(error)
                if error.raw_os_error() == Some(ENOBUFS)
                    || matches!(
                        error.kind(),
                        io::ErrorKind::InvalidData | io::ErrorKind::Interrupted
                    ) =>
            {
                Ok(Vec::new())
            }
            Err(error) => Err(error),
        }
    }

    /// A socket that stands for the log socket in a test.
    #[cfg(test)]
    pub fn of(fd: OwnedFd) -> Log {
        Log(fd)
    }
}

#[cfg(test)]
pub mod tests {
    use super::*;

    fn attr(kind: u16, data: &[u8]) -> Vec<u8> {
        let mut out = ((ATTR + data.len()) as u16).to_ne_bytes().to_vec();
        out.extend_from_slice(&kind.to_ne_bytes());
        out.extend_from_slice(data);
        out.resize(aligned(out.len()), 0);
        out
    }

    /// One message as the kernel writes it for a logged packet: the packet
    /// header, the user when a process sent the packet, and the payload last.
    pub fn message(family: i32, of_a_process: bool, packet: &[u8]) -> Vec<u8> {
        let mut body = vec![family as u8, 0];
        body.extend_from_slice(&GROUP.to_be_bytes());
        // `NFULA_PACKET_HDR`: the protocol of the link, the hook, and padding.
        body.extend(attr(1, &[0x08, 0x00, 3, 0]));
        // `NFULA_PREFIX`, an empty text.
        body.extend(attr(10, &[0]));
        // `NFULA_IFINDEX_OUTDEV`.
        body.extend(attr(5, &2u32.to_be_bytes()));
        if of_a_process {
            body.extend(attr(UID, &1000u32.to_be_bytes()));
            body.extend(attr(14, &1000u32.to_be_bytes()));
        }
        body.extend(attr(PAYLOAD, &packet[..packet.len().min(COPIED)]));
        let mut out = ((HEADER + body.len()) as u32).to_ne_bytes().to_vec();
        out.extend_from_slice(&MSG_PACKET.to_ne_bytes());
        out.extend_from_slice(&[0u8; 10]);
        out.extend(body);
        out
    }

    /// An IPv4 packet with `options` bytes of options, and `rest` behind the header.
    pub fn v4(protocol: u8, to: [u8; 4], options: usize, fragment: u16, rest: &[u8]) -> Vec<u8> {
        let mut out = vec![0x40 | (5 + options / 4) as u8, 0, 0, 60, 0, 0];
        out.extend_from_slice(&fragment.to_be_bytes());
        out.extend_from_slice(&[64, protocol, 0, 0, 10, 255, 255, 2]);
        out.extend_from_slice(&to);
        out.extend(std::iter::repeat_n(1, options));
        out.extend_from_slice(rest);
        out
    }

    fn v6(next: u8, to: Ipv6Addr, rest: &[u8]) -> Vec<u8> {
        let mut out = vec![0x60, 0, 0, 0, 0, 20, next, 64];
        out.extend_from_slice(&Ipv6Addr::LOCALHOST.octets());
        out.extend_from_slice(&to.octets());
        out.extend_from_slice(rest);
        out
    }

    /// The start of a TCP or a UDP header: the two ports, and more.
    pub fn ports(to: u16) -> Vec<u8> {
        let mut out = 40000u16.to_be_bytes().to_vec();
        out.extend_from_slice(&to.to_be_bytes());
        out.extend_from_slice(&[0u8; 16]);
        out
    }

    fn one(family: i32, packet: &[u8]) -> Option<(String, Packet)> {
        let found = refusals(&message(family, true, packet));
        assert!(found.len() <= 1);
        found
            .first()
            .map(|(addr, packet)| (addr.to_string(), *packet))
    }

    const INET: i32 = libc::AF_INET;
    const INET6: i32 = libc::AF_INET6;

    #[test]
    fn the_bind_is_the_message_of_the_trial() {
        // The bytes that `capprobe.py` of the trial T13 sent on the host.
        let mut trial = Vec::new();
        trial.extend_from_slice(&28u32.to_ne_bytes());
        trial.extend_from_slice(&0x0401u16.to_ne_bytes());
        trial.extend_from_slice(&5u16.to_ne_bytes());
        trial.extend_from_slice(&1u32.to_ne_bytes());
        trial.extend_from_slice(&0u32.to_ne_bytes());
        trial.extend_from_slice(&[0, 0, 0, 5]);
        trial.extend_from_slice(&5u16.to_ne_bytes());
        trial.extend_from_slice(&1u16.to_ne_bytes());
        trial.extend_from_slice(&[1, 0, 0, 0]);
        let [bind, mode, threshold] = configs();
        assert_eq!(bind, trial);
        // 64 bytes of each packet, and each packet at once.
        assert_eq!(mode.len(), 32);
        assert_eq!(u16_ne(&mode, 20), Some(10));
        assert_eq!(mode[22..], [2, 0, 0, 0, 0, 64, 2, 0, 0, 0]);
        assert_eq!(threshold.len(), 28);
        assert_eq!(threshold[20..], [8, 0, 5, 0, 0, 0, 0, 1]);
        assert_eq!(
            (u32_ne(&mode, 8), u32_ne(&threshold, 8)),
            (Some(2), Some(3))
        );
    }

    #[test]
    fn the_kernel_says_yes_with_the_number_0() {
        let answer = |seq: u32, error: i32| {
            let mut out = 36u32.to_ne_bytes().to_vec();
            out.extend_from_slice(&NLMSG_ERROR.to_ne_bytes());
            out.extend_from_slice(&0u16.to_ne_bytes());
            out.extend_from_slice(&seq.to_ne_bytes());
            out.extend_from_slice(&0u32.to_ne_bytes());
            out.extend_from_slice(&error.to_ne_bytes());
            out.extend_from_slice(&[0u8; 16]);
            out
        };
        assert!(acked(&answer(2, 0), 2).is_ok());
        assert_eq!(
            acked(&answer(2, -1), 2).unwrap_err().raw_os_error(),
            Some(1)
        );
        assert!(acked(&answer(1, 0), 2).is_err());
        assert!(acked(&answer(2, 0)[..18], 2).is_err());
        assert!(acked(&answer(2, i32::MIN), 2).is_err());
        assert!(acked(&[], 1).is_err());
    }

    #[test]
    fn a_refused_packet_gives_its_destination() {
        assert_eq!(
            one(INET, &v4(TCP, [1, 1, 1, 1], 0, 0, &ports(22))),
            Some(("1.1.1.1".into(), Packet::Tcp(22)))
        );
        assert_eq!(
            one(INET, &v4(UDP, [9, 9, 9, 9], 0, 0, &ports(123))),
            Some(("9.9.9.9".into(), Packet::Udp(123)))
        );
        let far: Ipv6Addr = "2001:db8::7".parse().unwrap();
        assert_eq!(
            one(INET6, &v6(TCP, far, &ports(25))),
            Some(("2001:db8::7".into(), Packet::Tcp(25)))
        );
        assert_eq!(
            one(INET6, &v6(UDP, far, &ports(65535))),
            Some(("2001:db8::7".into(), Packet::Udp(65535)))
        );
        // An echo request, of each family: a protocol with no port.
        assert_eq!(
            one(INET, &v4(1, [8, 8, 8, 8], 0, 0, &[8, 0, 0, 0, 0, 1, 0, 1])),
            Some(("8.8.8.8".into(), Packet::Other))
        );
        assert_eq!(
            one(INET6, &v6(58, far, &[128, 0, 0, 0, 0, 1, 0, 1])),
            Some(("2001:db8::7".into(), Packet::Other))
        );
    }

    #[test]
    fn options_and_extension_headers_stand_before_the_port() {
        // The longest IPv4 header: the ports are the last 4 of the 64 bytes.
        let long = v4(UDP, [9, 9, 9, 9], 40, 0, &ports(123));
        assert_eq!(one(INET, &long), Some(("9.9.9.9".into(), Packet::Udp(123))));
        assert_eq!(
            one(INET, &v4(TCP, [1, 1, 1, 1], 8, 0, &ports(22))),
            Some(("1.1.1.1".into(), Packet::Tcp(22)))
        );
        // A later fragment has no port, and a first fragment has one.
        assert_eq!(
            one(INET, &v4(UDP, [9, 9, 9, 9], 0, 0x2000, &ports(123))),
            Some(("9.9.9.9".into(), Packet::Udp(123)))
        );
        assert_eq!(
            one(INET, &v4(UDP, [9, 9, 9, 9], 0, 185, &ports(123))),
            Some(("9.9.9.9".into(), Packet::Other))
        );
        let far: Ipv6Addr = "2001:db8::7".parse().unwrap();
        let at = Some(("2001:db8::7".to_string(), Packet::Udp(123)));
        // Destination options of 8 bytes, then UDP.
        let options = [&[UDP, 0, 1, 4, 0, 0, 0, 0][..], &ports(123)].concat();
        assert_eq!(one(INET6, &v6(60, far, &options)), at);
        // Hop-by-hop options and a first fragment, then UDP.
        let two = [
            &[44, 0, 1, 4, 0, 0, 0, 0][..],
            &[UDP, 0, 0, 1, 0, 0, 0, 9],
            &ports(123),
        ]
        .concat();
        assert_eq!(one(INET6, &v6(0, far, &two)), at);
        // A routing header before UDP.
        let routed = [&[UDP, 0, 2, 0, 0, 0, 0, 0][..], &ports(123)].concat();
        assert_eq!(one(INET6, &v6(43, far, &routed)), at);
        let other = Some(("2001:db8::7".to_string(), Packet::Other));
        // A later fragment, a header that ends behind the copied bytes, and
        // a third extension header.
        let later = [&[UDP, 0, 0, 8, 0, 0, 0, 9][..], &ports(123)].concat();
        assert_eq!(one(INET6, &v6(44, far, &later)), other);
        let long = [&[UDP, 2][..], &[0u8; 22], &ports(123)].concat();
        assert_eq!(one(INET6, &v6(60, far, &long)), other);
        let three = [&[60, 0, 0, 0, 0, 0, 0, 0][..], &two].concat();
        assert_eq!(one(INET6, &v6(0, far, &three)), other);
    }

    #[test]
    fn what_is_no_packet_of_a_task_gives_no_refusal() {
        let tcp = v4(TCP, [1, 1, 1, 1], 0, 0, &ports(22));
        let far: Ipv6Addr = "ff02::2".parse().unwrap();
        // The kernel's own packet has no user.
        let solicitation = v6(58, far, &[133, 0, 0, 0, 0, 0, 0, 0]);
        assert_eq!(refusals(&message(INET6, false, &solicitation)), []);
        assert_eq!(refusals(&message(INET, false, &tcp)), []);
        // A family that the header does not agree with, and no family of IP.
        assert_eq!(one(INET6, &tcp), None);
        assert_eq!(one(INET, &v6(TCP, far, &ports(22))), None);
        assert_eq!(one(libc::AF_BRIDGE, &tcp), None);
        // A header length below the fixed header, and a cut header.
        let mut short = tcp.clone();
        short[0] = 0x44;
        assert_eq!(one(INET, &short), None);
        assert_eq!(one(INET, &tcp[..19]), None);
        assert_eq!(one(INET6, &v6(TCP, far, &[])[..39]), None);
        assert_eq!(one(INET, &[]), None);
        // A header with no port behind it keeps its address.
        assert_eq!(
            one(INET, &tcp[..22]),
            Some(("1.1.1.1".into(), Packet::Other))
        );
        // Another group, and another type of message.
        let mut group = message(INET, true, &tcp);
        group[HEADER + 3] = 6;
        assert_eq!(refusals(&group), []);
        let mut kind = message(INET, true, &tcp);
        kind[4..6].copy_from_slice(&MSG_CONFIG.to_ne_bytes());
        assert_eq!(refusals(&kind), []);
    }

    #[test]
    fn a_datagram_holds_a_bounded_count_of_messages() {
        let tcp = message(INET, true, &v4(TCP, [1, 1, 1, 1], 0, 0, &ports(22)));
        let udp = message(INET, true, &v4(UDP, [9, 9, 9, 9], 0, 0, &ports(123)));
        let two = refusals(&[tcp.clone(), udp].concat());
        assert_eq!(
            two,
            [
                ("1.1.1.1".parse().unwrap(), Packet::Tcp(22)),
                ("9.9.9.9".parse().unwrap(), Packet::Udp(123))
            ]
        );
        assert_eq!(refusals(&tcp.repeat(100)).len(), MAX_MESSAGES);
        // A message that lies about its length ends the datagram.
        let mut lie = tcp.clone();
        lie[0..4].copy_from_slice(&((tcp.len() + 1) as u32).to_ne_bytes());
        assert_eq!(refusals(&lie), []);
        lie[0..4].copy_from_slice(&3u32.to_ne_bytes());
        assert_eq!(refusals(&[lie, tcp.clone()].concat()), []);
        // An attribute that lies about its length ends its message alone.
        let mut attr = tcp.clone();
        attr[HEADER + GENMSG..HEADER + GENMSG + 2].copy_from_slice(&2u16.to_ne_bytes());
        assert_eq!(refusals(&[attr, tcp].concat()).len(), 1);
    }

    /// A generator of numbers with a fixed start: each run tries the same input.
    struct Random(u64);

    impl Random {
        fn next(&mut self) -> u64 {
            self.0 ^= self.0 << 13;
            self.0 ^= self.0 >> 7;
            self.0 ^= self.0 << 17;
            self.0
        }

        fn below(&mut self, bound: usize) -> usize {
            (self.next() % bound as u64) as usize
        }

        fn bytes(&mut self, len: usize) -> Vec<u8> {
            (0..len).map(|_| self.next() as u8).collect()
        }
    }

    /// What holds for each input: a bounded count, and an address of the
    /// family that the frame names.
    fn sound(datagram: &[u8]) -> usize {
        let found = refusals(datagram);
        assert!(found.len() <= MAX_MESSAGES);
        found.len()
    }

    #[test]
    fn random_and_cut_input_ends_no_reader() {
        let mut random = Random(0x9e37_79b9_7f4a_7c15);
        let far: Ipv6Addr = "2001:db8::7".parse().unwrap();
        let whole = [
            message(INET, true, &v4(TCP, [1, 1, 1, 1], 0, 0, &ports(22))),
            message(INET, true, &v4(UDP, [9, 9, 9, 9], 40, 0, &ports(123))),
            message(INET6, true, &v6(UDP, far, &ports(123))),
            message(
                INET6,
                true,
                &v6(
                    0,
                    far,
                    &[&[UDP, 0, 0, 0, 0, 0, 0, 0][..], &ports(1)].concat(),
                ),
            ),
        ];
        let mut found = 0;
        // Each cut of a true message, alone and before a whole one.
        for message in &whole {
            for cut in 0..message.len() {
                assert_eq!(refusals(&message[..cut]), [], "{cut}");
                found += sound(&[&message[..cut], &whole[0][..]].concat());
            }
        }
        // Bytes with no form at all.
        for _ in 0..20_000 {
            let len = random.below(300);
            found += sound(&random.bytes(len));
        }
        // A true frame around a random packet, of each length that is copied.
        for round in 0..20_000 {
            let family = if round % 2 == 0 { INET } else { INET6 };
            let len = random.below(COPIED + 8);
            let mut packet = random.bytes(len);
            // Half of the packets have the version of their family.
            if round % 4 < 2 && !packet.is_empty() {
                packet[0] = (packet[0] & 0xf) | if family == INET { 0x40 } else { 0x60 };
            }
            if let Some((addr, _)) = destination(family as u8, &packet) {
                assert_eq!(addr.is_ipv4(), family == INET);
                assert!(packet.len() >= if family == INET { 20 } else { 40 });
            }
            found += sound(&message(family, true, &packet));
        }
        // A true message with some bytes changed, and then cut.
        for _ in 0..40_000 {
            let mut bytes = whole[random.below(whole.len())].clone();
            for _ in 0..1 + random.below(4) {
                let at = random.below(bytes.len());
                bytes[at] = random.next() as u8;
            }
            let keep = match random.below(3) {
                0 => random.below(bytes.len() + 1),
                _ => bytes.len(),
            };
            found += sound(&bytes[..keep]);
        }
        // The loop reads true packets too, or it tests nothing.
        assert!(found > 10_000, "{found}");
    }

    #[test]
    fn the_reader_takes_datagrams_until_the_socket_ends() {
        let (kernel, ours) = Socket::pair(Domain::UNIX, Type::DGRAM, None).unwrap();
        let log = Log::of(ours.into());
        let tcp = message(INET, true, &v4(TCP, [1, 1, 1, 1], 0, 0, &ports(22)));
        kernel.send(&tcp).unwrap();
        kernel.send(&[0u8; 3]).unwrap();
        // A datagram that is longer than the buffer.
        kernel.send(&vec![0u8; BUF + 1]).unwrap();
        kernel.send(&tcp).unwrap();
        let read = || log.read().unwrap();
        assert_eq!(read(), [("1.1.1.1".parse().unwrap(), Packet::Tcp(22))]);
        assert_eq!(read(), []);
        assert_eq!(read(), []);
        assert_eq!(read().len(), 1);
    }
}
