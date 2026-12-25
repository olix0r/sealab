//! The question "does the host's kernel hold this address", over one netlink
//! socket.
//!
//! The opener makes the socket before it confines itself, and makes no other
//! after. Each question asks the kernel for its route to one address
//! (`RTM_GETROUTE`). The kernel holds an address by an interface, or by a
//! route of the type `local` with no interface address behind it: a list of
//! interface addresses misses the second kind. The kernel alone writes the
//! bytes that this module reads.

#![forbid(unsafe_code)]

use crate::sys;
use socket2::{Domain, Protocol, Socket, Type};
use std::io;
use std::net::IpAddr;
use std::os::fd::{AsFd, OwnedFd};
use std::sync::Mutex;

/// `RTM_NEWROUTE`, `RTM_GETROUTE` and `NLMSG_ERROR` of `linux/rtnetlink.h`
/// and `linux/netlink.h`.
const RTM_NEWROUTE: u16 = 24;
const RTM_GETROUTE: u16 = 26;
const NLMSG_ERROR: u16 = 2;
/// `NLM_F_REQUEST`.
const REQUEST: u16 = 1;
/// `RTA_DST`, `RTA_IP_PROTO` and `RTA_DPORT` of `linux/rtnetlink.h`.
const RTA_DST: u16 = 1;
const RTA_IP_PROTO: u16 = 27;
const RTA_DPORT: u16 = 29;
/// The types of a route with which the kernel takes a packet for itself, or
/// for more than one host: `RTN_LOCAL`, `RTN_BROADCAST`, `RTN_ANYCAST` and
/// `RTN_MULTICAST`.
const HELD: [u8; 4] = [2, 3, 4, 5];
/// The length of `struct nlmsghdr`, of `struct rtmsg` and of `struct rtattr`,
/// and the place of `rtm_type` in `struct rtmsg`.
const HEADER: usize = 16;
const RTMSG: usize = 12;
const ATTR: usize = 4;
const RTM_TYPE: usize = 7;
/// The errors with which the kernel says that it has no route: `ENETUNREACH`
/// and `EHOSTUNREACH`.
const NO_ROUTE: [i32; 2] = [101, 113];
/// More than the kernel writes for one route.
const BUF: usize = 4096;
/// The most answers to earlier questions that one question skips.
const MAX_SKIPPED: usize = 16;

/// The netlink socket, and the number of the last question.
pub struct Routes(Mutex<(OwnedFd, u32)>);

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

/// The request for the route to one address. With `towards`, a protocol of
/// IP and a port, the kernel answers for a packet of that protocol to that
/// port: a rule of the host may send such a packet to a route of its own,
/// as `ip rule add dport 22 lookup local` does.
fn request(seq: u32, addr: IpAddr, towards: Option<(u8, u16)>) -> Vec<u8> {
    let (family, octets): (u8, Vec<u8>) = match addr {
        IpAddr::V4(a) => (libc::AF_INET as u8, a.octets().to_vec()),
        IpAddr::V6(a) => (libc::AF_INET6 as u8, a.octets().to_vec()),
    };
    // Each of the two attributes has four bytes of header and four of
    // value: one byte or two, and zeros up to the alignment.
    let more = if towards.is_some() { 2 * (ATTR + 4) } else { 0 };
    let len = HEADER + RTMSG + ATTR + octets.len() + more;
    let mut out = Vec::with_capacity(len);
    out.extend_from_slice(&(len as u32).to_ne_bytes());
    out.extend_from_slice(&RTM_GETROUTE.to_ne_bytes());
    out.extend_from_slice(&REQUEST.to_ne_bytes());
    out.extend_from_slice(&seq.to_ne_bytes());
    out.extend_from_slice(&0u32.to_ne_bytes());
    // `struct rtmsg`: the family, the length of the destination in bits, and zeros.
    out.extend_from_slice(&[family, (octets.len() * 8) as u8]);
    out.extend_from_slice(&[0u8; RTMSG - 2]);
    out.extend_from_slice(&((ATTR + octets.len()) as u16).to_ne_bytes());
    out.extend_from_slice(&RTA_DST.to_ne_bytes());
    out.extend_from_slice(&octets);
    if let Some((protocol, port)) = towards {
        out.extend_from_slice(&((ATTR + 1) as u16).to_ne_bytes());
        out.extend_from_slice(&RTA_IP_PROTO.to_ne_bytes());
        out.extend_from_slice(&[protocol, 0, 0, 0]);
        out.extend_from_slice(&((ATTR + 2) as u16).to_ne_bytes());
        out.extend_from_slice(&RTA_DPORT.to_ne_bytes());
        // The port is in the order of the network.
        out.extend_from_slice(&port.to_be_bytes());
        out.extend_from_slice(&[0, 0]);
    }
    out
}

/// Reads the answer to question `seq` in one packet. `None` says that the
/// packet holds no message of this question.
fn read(packet: &[u8], seq: u32) -> io::Result<Option<bool>> {
    let mut rest = packet;
    while !rest.is_empty() {
        let len = u32_at(rest, 0).ok_or_else(|| bad("a netlink message is cut"))? as usize;
        let message = match rest.get(..len) {
            Some(message) if len >= HEADER => message,
            _ => return Err(bad("a netlink message has a false length")),
        };
        if u32_at(message, 8) == Some(seq) {
            return match u16_at(message, 4) {
                Some(RTM_NEWROUTE) => {
                    let kind = message
                        .get(HEADER + RTM_TYPE)
                        .ok_or_else(|| bad("a route is cut"))?;
                    Ok(Some(HELD.contains(kind)))
                }
                Some(NLMSG_ERROR) => {
                    let error = u32_at(message, HEADER).ok_or_else(|| bad("an error is cut"))?;
                    // The kernel writes the error as a negative number.
                    match (error as i32).checked_neg() {
                        Some(error) if NO_ROUTE.contains(&error) => Ok(Some(false)),
                        Some(error) => Err(io::Error::from_raw_os_error(error)),
                        None => Err(bad("an error has no number")),
                    }
                }
                _ => Err(bad("the kernel answers with no route")),
            };
        }
        rest = rest.get(aligned(len)..).unwrap_or_default();
    }
    Ok(None)
}

impl Routes {
    /// Makes the socket and binds it. The kernel lists a netlink socket in
    /// `/proc/net/netlink` once it is bound, and binds an unbound one at its
    /// first send alone. With the bind here, the list names each netlink
    /// socket of the opener from its start, before any question.
    pub fn open() -> io::Result<Routes> {
        let socket: OwnedFd = Socket::new(
            Domain::from(libc::AF_NETLINK),
            Type::RAW,
            Some(Protocol::from(libc::NETLINK_ROUTE)),
        )?
        .into();
        sys::bind_netlink(socket.as_fd())?;
        Ok(Routes(Mutex::new((socket, 0))))
    }

    /// True when the kernel of this network namespace takes a packet for
    /// `addr` itself at this moment: its route has the type local, anycast,
    /// broadcast or multicast. An address with no route is not the host's.
    /// `towards` is the protocol of IP and the port of the packet in question.
    pub fn host_holds(&self, addr: IpAddr, towards: Option<(u8, u16)>) -> io::Result<bool> {
        // One question at a time: the answer is the next packet of the socket.
        let mut guard = self
            .0
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner());
        guard.1 = guard.1.wrapping_add(1);
        let (socket, seq) = (guard.0.as_fd(), guard.1);
        sys::send(socket, &request(seq, addr.to_canonical(), towards), &[])?;
        let mut buf = vec![0u8; BUF];
        // An answer to a question that an error cut short may still wait.
        for _ in 0..MAX_SKIPPED {
            let (len, _) = sys::recv(socket, &mut buf)?;
            if len == 0 {
                return Err(bad("the netlink socket ends"));
            }
            if let Some(held) = read(&buf[..len], seq)? {
                return Ok(held);
            }
        }
        Err(bad("the kernel gives no answer to this question"))
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn ip(text: &str) -> IpAddr {
        text.parse().unwrap()
    }

    #[test]
    fn the_kernel_holds_an_address_by_a_route_alone() {
        let routes = Routes::open().unwrap();
        // No interface holds 127.0.0.2: the route `local 127.0.0.0/8` does.
        // A list of interface addresses names 127.0.0.1 alone.
        for held in ["127.0.0.1", "127.0.0.2", "127.200.1.1", "::ffff:127.0.0.2"] {
            for _ in 0..3 {
                assert!(routes.host_holds(ip(held), None).unwrap(), "{held}");
            }
            // The kernel takes the question for a packet of TCP and of UDP
            // to a port, and answers it as it routes such a packet.
            for towards in [(6, 22), (17, 4433), (6, 65535)] {
                assert!(
                    routes.host_holds(ip(held), Some(towards)).unwrap(),
                    "{held} {towards:?}"
                );
            }
        }
        // Broadcast is no address of one far host.
        assert!(routes.host_holds(ip("127.255.255.255"), None).unwrap());
        // The limited broadcast and multicast leave by an interface. A host
        // with loopback alone has no route for them, as for each far address.
        let own = std::net::UdpSocket::bind("0.0.0.0:0")
            .and_then(|socket| socket.connect("192.0.2.1:9").and(socket.local_addr()));
        if own.is_ok() {
            for held in ["255.255.255.255", "224.0.0.1"] {
                assert!(routes.host_holds(ip(held), None).unwrap(), "{held}");
            }
        } else {
            eprintln!("skip: no route leaves this host, so none is of broadcast or multicast");
        }
        // An address of the outside: a route that leaves, or no route at all.
        for far in ["192.0.2.1", "1.1.1.1", "2001:db8::7"] {
            assert!(!routes.host_holds(ip(far), None).unwrap(), "{far}");
            assert!(
                !routes.host_holds(ip(far), Some((6, 443))).unwrap(),
                "{far}"
            );
            assert!(
                !routes.host_holds(ip(far), Some((17, 443))).unwrap(),
                "{far}"
            );
        }
        // An address of an interface, when the host routes IPv4.
        if let Ok(own) = own {
            assert!(routes.host_holds(own.ip(), Some((6, 22))).unwrap(), "{own}");
        }
        if std::net::UdpSocket::bind("[::1]:0").is_ok() {
            assert!(routes.host_holds(ip("::1"), None).unwrap());
            assert!(routes.host_holds(ip("::1"), Some((6, 22))).unwrap());
        }
    }

    #[test]
    fn the_kernel_lists_the_new_socket() {
        use std::os::fd::AsRawFd;
        use std::os::unix::fs::MetadataExt;
        let routes = Routes::open().unwrap();
        let number = routes.0.lock().unwrap().0.as_raw_fd();
        let inode = std::fs::metadata(format!("/proc/self/fd/{number}"))
            .unwrap()
            .ino();
        // The table has a head line, and the inode is the last word of a line.
        let table = std::fs::read_to_string("/proc/net/netlink").unwrap();
        let listed = table
            .lines()
            .skip(1)
            .filter_map(|line| line.split_whitespace().last()?.parse::<u64>().ok())
            .any(|listed| listed == inode);
        assert!(listed, "inode {inode} is not in:\n{table}");
    }

    fn message(kind: u16, seq: u32, body: &[u8]) -> Vec<u8> {
        let mut out = ((HEADER + body.len()) as u32).to_ne_bytes().to_vec();
        out.extend_from_slice(&kind.to_ne_bytes());
        out.extend_from_slice(&0u16.to_ne_bytes());
        out.extend_from_slice(&seq.to_ne_bytes());
        out.extend_from_slice(&0u32.to_ne_bytes());
        out.extend_from_slice(body);
        out.resize(aligned(out.len()), 0);
        out
    }

    fn route(kind: u8) -> Vec<u8> {
        let mut body = vec![0u8; RTMSG];
        body[RTM_TYPE] = kind;
        body
    }

    #[test]
    fn the_type_of_the_route_decides() {
        // `RTN_UNICAST`, and the types that say "no way": none is the host's.
        for kind in [1u8, 6, 7, 8, 9] {
            let packet = message(RTM_NEWROUTE, 7, &route(kind));
            assert_eq!(read(&packet, 7).unwrap(), Some(false), "{kind}");
        }
        for kind in HELD {
            let packet = message(RTM_NEWROUTE, 7, &route(kind));
            assert_eq!(read(&packet, 7).unwrap(), Some(true), "{kind}");
        }
        // The answer to another question is skipped, and the next one read.
        let mut packet = message(RTM_NEWROUTE, 6, &route(1));
        assert_eq!(read(&packet, 7).unwrap(), None);
        packet.extend(message(RTM_NEWROUTE, 7, &route(2)));
        assert_eq!(read(&packet, 7).unwrap(), Some(true));
        // No route is no address of the host. Each other error is an error.
        let error = |number: i32| {
            let mut body = (-number).to_ne_bytes().to_vec();
            body.extend_from_slice(&[0u8; HEADER]);
            message(NLMSG_ERROR, 7, &body)
        };
        assert_eq!(read(&error(101), 7).unwrap(), Some(false));
        assert_eq!(read(&error(113), 7).unwrap(), Some(false));
        assert_eq!(read(&error(1), 7).unwrap_err().raw_os_error(), Some(1));
        assert!(read(&error(0), 7).is_err());
        assert!(read(&message(3, 7, &[0; 4]), 7).is_err());
    }

    #[test]
    fn the_request_has_the_form_of_the_kernel() {
        let v4 = request(9, ip("203.0.113.9"), None);
        assert_eq!(v4.len(), 36);
        assert_eq!(u32_at(&v4, 0), Some(36));
        assert_eq!((u16_at(&v4, 4), u16_at(&v4, 6)), (Some(26), Some(1)));
        assert_eq!(u32_at(&v4, 8), Some(9));
        assert_eq!(&v4[16..18], &[2, 32]);
        assert_eq!((u16_at(&v4, 28), u16_at(&v4, 30)), (Some(8), Some(1)));
        assert_eq!(&v4[32..], &[203, 0, 113, 9]);
        let v6 = request(9, ip("2001:db8::7"), None);
        assert_eq!((v6.len(), &v6[16..18]), (48, &[10u8, 128][..]));
        // The protocol and the port follow the address, each in an
        // attribute of its own: `RTA_IP_PROTO` and `RTA_DPORT`.
        let tcp = request(9, ip("203.0.113.9"), Some((6, 22)));
        assert_eq!((tcp.len(), u32_at(&tcp, 0)), (52, Some(52)));
        assert_eq!(&tcp[..4], &52u32.to_ne_bytes());
        assert_eq!(&tcp[4..36], &v4[4..]);
        assert_eq!((u16_at(&tcp, 36), u16_at(&tcp, 38)), (Some(5), Some(27)));
        assert_eq!(&tcp[40..44], &[6, 0, 0, 0]);
        assert_eq!((u16_at(&tcp, 44), u16_at(&tcp, 46)), (Some(6), Some(29)));
        assert_eq!(&tcp[48..], &[0, 22, 0, 0]);
        let udp = request(9, ip("2001:db8::7"), Some((17, 4433)));
        assert_eq!(
            (udp.len(), udp[52], &udp[60..62]),
            (64, 17, &[0x11u8, 0x51][..])
        );
    }

    #[test]
    fn false_lengths_are_errors_and_no_panic() {
        let whole = message(RTM_NEWROUTE, 1, &route(2));
        for cut in 1..whole.len() {
            assert!(read(&whole[..cut], 1).is_err(), "{cut}");
        }
        let mut short = whole.clone();
        short[..4].copy_from_slice(&3u32.to_ne_bytes());
        assert!(read(&short, 1).is_err());
        // A route that ends before its type, and an error with no number.
        assert!(read(&message(RTM_NEWROUTE, 1, &[0u8; 4]), 1).is_err());
        assert!(read(&message(NLMSG_ERROR, 1, &[0u8; 2]), 1).is_err());
        assert_eq!(read(&[], 1).unwrap(), None);
    }
}
