//! The claim: `sealab-tether` binds each port of the host that an `in` allowance
//! names, before any process starts. A port in use ends the start, so two
//! tasks never share a claim.
//!
//! A claim is bound with no `SO_REUSEPORT`. The kernel lets a second socket
//! share a port only when both sockets have the option and one user owns
//! both. Two tasks of one host user have one owner, so the bind of a claim
//! without the option is what refuses the second task. The opener sets the
//! option on a claimed UDP socket after the bind, for its own flow sockets.

#![forbid(unsafe_code)]

use crate::allow::{Allowance, Proto, Set};
use socket2::{Domain, Protocol, Socket, Type};
use std::io;
use std::net::{Ipv4Addr, Ipv6Addr, SocketAddr};

/// How many connections wait for the opener's `accept` at one port.
const BACKLOG: i32 = 1024;

/// The sockets of the claims of a set: for each claimed port, a socket for
/// IPv4, and one for IPv6 where the host has IPv6. A TCP socket listens.
#[derive(Default)]
pub struct Claims(pub Vec<Socket>);

/// The ports that the set claims, each once: two `in` allowances for one
/// port and one protocol are one claim.
pub fn ports(set: &Set) -> Vec<(Proto, u16)> {
    let mut ports = Vec::new();
    for allowance in &set.0 {
        if let Allowance::In { proto, port, .. } = allowance {
            if !ports.contains(&(*proto, *port)) {
                ports.push((*proto, *port));
            }
        }
    }
    ports
}

/// Binds one socket of a claim. `Ok(None)` says that the host has no such
/// family.
fn bind(proto: Proto, addr: SocketAddr) -> io::Result<Option<Socket>> {
    let (kind, protocol) = match proto {
        Proto::Udp => (Type::DGRAM, Protocol::UDP),
        _ => (Type::STREAM, Protocol::TCP),
    };
    let socket = match Socket::new(Domain::for_address(addr), kind, Some(protocol)) {
        Ok(socket) => socket,
        Err(error) if addr.is_ipv6() && error.raw_os_error() == Some(libc::EAFNOSUPPORT) => {
            return Ok(None)
        }
        Err(error) => return Err(error),
    };
    if addr.is_ipv6() {
        socket.set_only_v6(true)?;
    }
    if proto != Proto::Udp {
        // A listener that ended a moment ago holds no port against this one.
        // The option still refuses a second listener. For UDP it would admit
        // a second socket, so a UDP claim has no option at all.
        socket.set_reuse_address(true)?;
    }
    match socket.bind(&addr.into()) {
        Ok(()) => {}
        // A host with IPv6 off still makes the socket, and binds no address.
        Err(error) if addr.is_ipv6() && error.raw_os_error() == Some(libc::EADDRNOTAVAIL) => {
            return Ok(None)
        }
        Err(error) => return Err(error),
    }
    if proto != Proto::Udp {
        socket.listen(BACKLOG)?;
    }
    Ok(Some(socket))
}

/// Why a port is not claimed, as one line.
fn refusal(proto: Proto, port: u16, error: &io::Error) -> String {
    let what = format!("port {port} of the host ({})", proto.text());
    match error.raw_os_error() {
        Some(libc::EADDRINUSE) => format!(
            "{what} is in use: another task or another program holds it, and a claim is for one task alone"
        ),
        Some(libc::EACCES) => format!(
            "{what} is below the host's ip_unprivileged_port_start: it needs a step by root, and sealab-tether gives none"
        ),
        _ => format!("{what} is not claimed: {error}"),
    }
}

/// Claims each port of the set on each address of the host. The error names
/// the port.
pub fn claim(set: &Set) -> Result<Claims, String> {
    let mut claims = Claims::default();
    for (proto, port) in ports(set) {
        for addr in [
            SocketAddr::from((Ipv4Addr::UNSPECIFIED, port)),
            SocketAddr::from((Ipv6Addr::UNSPECIFIED, port)),
        ] {
            match bind(proto, addr) {
                Ok(Some(socket)) => claims.0.push(socket),
                Ok(None) => {}
                Err(error) => return Err(refusal(proto, port, &error)),
            }
        }
    }
    Ok(claims)
}

/// What an inherited socket of a claim is: its protocol and its address.
/// The opener reads this from each socket that `sealab-tether` passed.
pub fn read(socket: &Socket) -> io::Result<(Proto, SocketAddr)> {
    let proto = if socket.r#type()? == Type::DGRAM {
        Proto::Udp
    } else {
        Proto::Tcp
    };
    let addr = socket
        .local_addr()?
        .as_socket()
        .ok_or_else(|| io::Error::other("a claimed socket has no address"))?;
    Ok((proto, addr))
}

#[cfg(test)]
pub mod tests {
    use super::*;
    use std::net::{TcpListener, TcpStream, UdpSocket};
    use std::time::{Duration, Instant};

    fn set(text: &str) -> Set {
        Set::parse(text).unwrap()
    }

    /// A port that no socket holds at this moment, for both protocols.
    pub fn free_port() -> u16 {
        loop {
            let tcp = TcpListener::bind("0.0.0.0:0").unwrap();
            let port = tcp.local_addr().unwrap().port();
            if UdpSocket::bind(("0.0.0.0", port)).is_ok() {
                return port;
            }
        }
    }

    /// Runs `take` until it passes, and gives what it binds. Other tests of
    /// this binary start processes, and a child holds a copy of each open
    /// socket until its `exec`. So a port can stay in use for a moment after
    /// the drop of its socket.
    fn released<T, E: std::fmt::Debug>(mut take: impl FnMut() -> Result<T, E>) -> T {
        let end = Instant::now() + Duration::from_secs(5);
        loop {
            match take() {
                Ok(taken) => return taken,
                Err(error) => assert!(Instant::now() < end, "{error:?}"),
            }
            std::thread::sleep(Duration::from_millis(1));
        }
    }

    #[test]
    fn two_allowances_for_one_port_are_one_claim() {
        assert_eq!(
            ports(&set(
                "in tcp 8080 from host; out tls to public:443; in tcp 8080 from 192.0.2.0/24; in udp 8080 from public; in tcp 22 from host"
            )),
            [(Proto::Tcp, 8080), (Proto::Udp, 8080), (Proto::Tcp, 22)]
        );
        assert!(ports(&set("out udp to public:4433")).is_empty());
    }

    #[test]
    fn a_claim_holds_each_address_of_the_host() {
        let port = free_port();
        let text =
            format!("in tcp {port} from host; in udp {port} from host; in tcp {port} from public");
        let claims = released(|| claim(&set(&text)));
        // One claim for each protocol, on one address of each family.
        assert!(claims.0.len() == 2 || claims.0.len() == 4);
        let mut found = Vec::new();
        for socket in &claims.0 {
            let (proto, addr) = read(socket).unwrap();
            assert_eq!(addr.port(), port);
            assert!(addr.ip().is_unspecified());
            // No claim has the option that lets a second socket share its port.
            assert!(!socket.reuse_port().unwrap());
            assert!(!found.contains(&(proto, addr.is_ipv6())));
            found.push((proto, addr.is_ipv6()));
        }
        assert!(found.contains(&(Proto::Tcp, false)) && found.contains(&(Proto::Udp, false)));
        // The listener takes a connection on the host's loopback.
        assert!(TcpStream::connect(("127.0.0.1", port)).is_ok());
    }

    #[test]
    fn a_second_claim_of_a_port_fails_and_the_error_names_the_port() {
        let port = free_port();
        for text in [
            format!("in tcp {port} from host"),
            format!("in udp {port} from public"),
        ] {
            let first = released(|| claim(&set(&text)));
            let error = claim(&set(&text)).err().expect("a second claim passes");
            assert!(error.contains(&format!("port {port} ")), "{error}");
            assert!(error.contains("in use"), "{error}");
            // The other protocol of the same number is another port.
            drop(first);
            released(|| claim(&set(&text)));
        }
        // A program of the host that holds the port refuses the claim too,
        // on one address of the host alone.
        let held = released(|| UdpSocket::bind(("127.0.0.1", port)));
        assert!(claim(&set(&format!("in udp {port} from host"))).is_err());
        drop(held);
        let held = released(|| TcpListener::bind(("127.0.0.1", port)));
        assert!(claim(&set(&format!("in tcp {port} from host"))).is_err());
        drop(held);
    }

    #[test]
    fn a_second_claim_fails_while_the_opener_shares_the_port_with_its_flows() {
        // The opener sets `SO_REUSEPORT` on the claimed UDP socket, and on a
        // connected socket for each flow. One user owns the sockets of each
        // task, so the option alone would let a second task in. The claim is
        // bound without the option, and that bind fails.
        let port = free_port();
        let text = format!("in udp {port} from host");
        let first = released(|| claim(&set(&text)));
        let peer = UdpSocket::bind("127.0.0.1:0").unwrap();
        for claimed in &first.0 {
            claimed.set_reuse_port(true).unwrap();
        }
        let flow = Socket::new(Domain::IPV4, Type::DGRAM, Some(Protocol::UDP)).unwrap();
        flow.set_reuse_port(true).unwrap();
        flow.bind(&SocketAddr::from((Ipv4Addr::LOCALHOST, port)).into())
            .unwrap();
        flow.connect(&peer.local_addr().unwrap().into()).unwrap();
        let error = claim(&set(&text)).err().expect("a second claim passes");
        assert!(error.contains("in use"), "{error}");
        // A stranger's datagram reaches the claimed socket, and the peer's
        // datagram reaches the flow socket of that peer.
        let stranger = UdpSocket::bind("127.0.0.1:0").unwrap();
        stranger.send_to(b"new", ("127.0.0.1", port)).unwrap();
        peer.send_to(b"known", ("127.0.0.1", port)).unwrap();
        let mut buf = [std::mem::MaybeUninit::new(0u8); 16];
        flow.set_read_timeout(Some(std::time::Duration::from_secs(5)))
            .unwrap();
        assert_eq!(flow.recv(&mut buf).unwrap(), 5);
        let claimed = &first.0[0];
        claimed
            .set_read_timeout(Some(std::time::Duration::from_secs(5)))
            .unwrap();
        let (len, from) = claimed.recv_from(&mut buf).unwrap();
        assert_eq!(
            (len, from.as_socket().unwrap()),
            (3, stranger.local_addr().unwrap())
        );
    }
}
