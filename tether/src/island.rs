//! The island: the texts for `ip` and `nft`, and the gate's sockets.
//!
//! The commands are those of the trial T8, which passed on the host.

#![forbid(unsafe_code)]

use crate::allow::{Ports, Proto, Set};
use crate::decide::{HOST_V4, HOST_V6};
use crate::sys;
use socket2::{Domain, Protocol, Socket, Type};
use std::fmt::Write as _;
use std::io::{self, Write as _};
use std::net::{Ipv4Addr, Ipv6Addr, SocketAddr, TcpListener, UdpSocket};
use std::os::fd::AsFd;
use std::path::PathBuf;
use std::process::{Command, Stdio};

/// The port of the gate's TCP listeners, and of its UDP sockets.
pub const TCP_PORT: u16 = 15001;
pub const UDP_PORT: u16 = 15002;

/// The island's own addresses, on the dummy interface `d0`.
const OWN_V4: std::net::Ipv4Addr = crate::decide::OWN_V4;
const OWN_V6: std::net::Ipv6Addr = crate::decide::OWN_V6;

/// The families that the host routes. The island has a default route for each,
/// and for no other: a program then learns at once that a family leads nowhere.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Families {
    pub v4: bool,
    pub v6: bool,
}

impl Families {
    /// Asks the kernel for a route to one public address of each family. A UDP
    /// socket that connects sends no packet.
    pub fn of_host() -> Families {
        let routes = |local: &str, far: &str| {
            UdpSocket::bind(local)
                .and_then(|socket| socket.connect(far))
                .is_ok()
        };
        Families {
            v4: routes("0.0.0.0:0", "1.1.1.1:53"),
            v6: routes("[::]:0", "[2606:4700:4700::1111]:53"),
        }
    }

    pub fn text(self) -> String {
        format!(
            "{}{}",
            if self.v4 { "4" } else { "" },
            if self.v6 { "6" } else { "" }
        )
    }

    pub fn parse(text: &str) -> Option<Families> {
        match text {
            "" | "4" | "6" | "46" => Some(Families {
                v4: text.contains('4'),
                v6: text.contains('6'),
            }),
            _ => None,
        }
    }
}

/// The lines for `ip -batch -`: the interfaces, and all of IPv4. The address
/// that stands for the host has a route in each island, for the nameserver.
pub fn ip_batch(families: Families) -> String {
    format!(
        "link set lo up\n\
         link add d0 type dummy\n\
         addr add {OWN_V4}/32 dev d0\n\
         addr add {OWN_V6}/128 dev d0\n\
         link set d0 up\n\
         route add {HOST_V4}/32 dev d0\n\
         {}\
         rule add fwmark 1 lookup 100\n\
         route add local 0.0.0.0/0 dev lo table 100\n",
        if families.v4 {
            "route add default dev d0\n"
        } else {
            ""
        }
    )
}

/// The lines for `ip -6 -batch -`. A line of a batch takes no option of its own,
/// so the family is an option of the whole batch.
pub fn ip6_batch(families: Families) -> String {
    format!(
        "route add {HOST_V6}/128 dev d0\n\
         {}\
         rule add fwmark 1 lookup 100\n\
         route add local ::/0 dev lo table 100\n",
        if families.v6 {
            "route add default dev d0\n"
        } else {
            ""
        }
    )
}

/// The ranges of ports that the `out` allowances name for TCP, or for UDP,
/// merged and in order. `tls` is TCP.
fn out_ports(set: &Set, udp: bool) -> Vec<Ports> {
    let mut ranges: Vec<Ports> = set
        .outs()
        .filter(|(_, out)| (out.proto == Proto::Udp) == udp)
        .map(|(_, out)| out.ports)
        .collect();
    ranges.sort_by_key(|range| range.lo);
    let mut merged: Vec<Ports> = Vec::new();
    for range in ranges {
        match merged.last_mut() {
            Some(last) if range.lo as u32 <= last.hi as u32 + 1 => last.hi = last.hi.max(range.hi),
            _ => merged.push(range),
        }
    }
    merged
}

/// The ranges of TCP ports that the `out` allowances name.
pub fn tcp_ports(set: &Set) -> Vec<Ports> {
    out_ports(set, false)
}

/// The ranges of UDP ports that the `out udp` allowances name.
pub fn udp_ports(set: &Set) -> Vec<Ports> {
    out_ports(set, true)
}

/// A list of ports as nftables reads a set.
fn port_list(ports: impl Iterator<Item = Ports>) -> String {
    let mut list = String::new();
    for (i, range) in ports.enumerate() {
        let _ = write!(list, "{}{}", if i == 0 { "" } else { ", " }, range.lo);
        if range.hi != range.lo {
            let _ = write!(list, "-{}", range.hi);
        }
    }
    list
}

/// The two lines that reject the packets of `matching`, with the fact of
/// each for the gate.
///
/// The first line logs the headers of a packet to the group of the gate's
/// log socket, under a rate, and gives no verdict. The second rejects each
/// packet. `limit` is a match: one line with both would reject no packet
/// over the rate. A task makes a refused packet for nothing, so the rate
/// bounds what the gate reads.
fn rejected(matching: &str, reject: &str) -> String {
    let group = crate::refused::GROUP;
    format!(
        "    {matching} limit rate 100/second burst 200 packets log group {group}\n\
         \x20   {matching} counter {reject}\n"
    )
}

/// The lines of the chain `refuse` for one protocol.
///
/// The first line lets each packet pass that leaves a claimed port: the
/// task's answer to a peer goes to the peer's port, which no `out`
/// allowance names. Such a packet is marked and handed over as each other
/// one. The answer finds the gate's socket of that peer, and a packet that
/// answers no peer finds the gate's listener, and the opener decides it.
///
/// The second line rejects at once what goes to a port that no `out`
/// allowance names. `always` holds the ports that pass under each set.
fn refuse_lines(
    l4: &str,
    reject: &str,
    named: &[Ports],
    always: &[u16],
    claimed: &[u16],
) -> String {
    let mut lines = String::new();
    if !claimed.is_empty() {
        let list = port_list(claimed.iter().map(|port| Ports {
            lo: *port,
            hi: *port,
        }));
        let _ = writeln!(
            lines,
            "    meta l4proto {l4} {l4} sport {{ {list} }} accept"
        );
    }
    if named == [Ports::ALL] {
        return lines;
    }
    let mut ports: Vec<Ports> = named.to_vec();
    for port in always {
        if !ports.iter().any(|range| range.contains(*port)) {
            ports.push(Ports {
                lo: *port,
                hi: *port,
            });
        }
    }
    ports.sort_by_key(|range| range.lo);
    let matching = match ports.is_empty() {
        true => format!("meta l4proto {l4}"),
        false => {
            let list = port_list(ports.into_iter());
            format!("meta l4proto {l4} {l4} dport != {{ {list} }}")
        }
    };
    lines.push_str(&rejected(&matching, reject));
    lines
}

/// The text for `nft -f -`.
///
/// `mark_out` marks what the task sends, `pre` hands marked packets to the gate,
/// and `last` drops what would leave. `refuse` is no wall: it lets a program
/// learn at once that a port, or a protocol, is outside every allowance, and
/// it logs the packet for the gate, which tells the opener.
///
/// `pre` serves a connection that the gate opens for a peer too. The gate's
/// socket is transparent and bound to the peer's address. The task's answer
/// goes to that address, which is not the island's: `mark_out` marks it, the
/// route of table 100 turns it back to `lo`, and `tproxy` in `pre` gives a
/// packet to an established transparent socket of its two ends before it
/// looks for the listener. So the answer reaches the gate's socket of that
/// peer, and neither leaves by `d0` nor joins the listener of outward
/// connections. The same holds for a datagram and the socket of its flow.
pub fn nft_text(set: &Set) -> String {
    let claimed = |wanted: Proto| -> Vec<u16> {
        let mut ports: Vec<u16> = crate::claim::ports(set)
            .into_iter()
            .filter(|(proto, _)| *proto == wanted)
            .map(|(_, port)| port)
            .collect();
        ports.sort_unstable();
        ports
    };
    let refuse_tcp = refuse_lines(
        "tcp",
        "reject with tcp reset",
        &tcp_ports(set),
        &[],
        &claimed(Proto::Tcp),
    );
    // A datagram to port 53 is a lookup, under each set.
    let refuse_udp = refuse_lines(
        "udp",
        "reject",
        &udp_ports(set),
        &[crate::decide::DNS_PORT],
        &claimed(Proto::Udp),
    );
    let refuse_other = rejected("meta l4proto != { tcp, udp }", "reject");
    format!(
        "table inet tether {{\n\
         \x20 chain mark_out {{\n\
         \x20   type route hook output priority mangle;\n\
         \x20   fib daddr type local return\n\
         \x20   meta l4proto {{ tcp, udp }} meta mark set 1\n\
         \x20 }}\n\
         \x20 chain pre {{\n\
         \x20   type filter hook prerouting priority mangle;\n\
         \x20   meta mark 1 meta nfproto ipv4 meta l4proto tcp tproxy ip to 127.0.0.1:{TCP_PORT} accept\n\
         \x20   meta mark 1 meta nfproto ipv6 meta l4proto tcp tproxy ip6 to [::1]:{TCP_PORT} accept\n\
         \x20   meta mark 1 meta nfproto ipv4 meta l4proto udp tproxy ip to 127.0.0.1:{UDP_PORT} accept\n\
         \x20   meta mark 1 meta nfproto ipv6 meta l4proto udp tproxy ip6 to [::1]:{UDP_PORT} accept\n\
         \x20 }}\n\
         \x20 chain refuse {{\n\
         \x20   type filter hook output priority -160;\n\
         \x20   fib daddr type local accept\n\
         {refuse_tcp}\
         {refuse_udp}\
         {refuse_other}\
         \x20 }}\n\
         \x20 chain last {{\n\
         \x20   type filter hook postrouting priority 300;\n\
         \x20   oifname != \"lo\" counter drop\n\
         \x20 }}\n\
         }}\n"
    )
}

/// Finds a program in `PATH`, and then where a host keeps the tools of root.
fn program(name: &str) -> io::Result<PathBuf> {
    let path = std::env::var_os("PATH").unwrap_or_default();
    std::env::split_paths(&path)
        .chain(["/usr/sbin", "/sbin", "/usr/bin", "/bin"].map(PathBuf::from))
        .map(|dir| dir.join(name))
        .find(|candidate| candidate.is_file())
        .ok_or_else(|| {
            io::Error::new(
                io::ErrorKind::NotFound,
                format!("the host holds no program \"{name}\""),
            )
        })
}

/// Runs a program of the host with `text` on its standard input.
fn feed(name: &str, args: &[&str], text: &str) -> io::Result<()> {
    let mut child = Command::new(program(name)?)
        .args(args)
        .stdin(Stdio::piped())
        .stdout(Stdio::null())
        .spawn()?;
    if let Some(mut stdin) = child.stdin.take() {
        stdin.write_all(text.as_bytes())?;
    }
    let status = child.wait()?;
    if !status.success() {
        return Err(io::Error::other(format!(
            "\"{name} {}\" fails: {status}",
            args.join(" ")
        )));
    }
    Ok(())
}

/// Makes the island in the network namespace of this process, as `island.sh` does.
pub fn make(set: &Set, families: Families) -> io::Result<()> {
    feed("ip", &["-batch", "-"], &ip_batch(families))?;
    feed("ip", &["-6", "-batch", "-"], &ip6_batch(families))?;
    // A packet that `tproxy` hands over arrives on `lo` with a source of `d0`.
    for interface in ["all", "lo", "d0"] {
        std::fs::write(
            format!("/proc/sys/net/ipv4/conf/{interface}/rp_filter"),
            "0",
        )?;
    }
    // The gate answers a DNS question from port 53 of the address that the
    // task asked. It keeps `CAP_NET_ADMIN` alone, so the island lets a process
    // with no capability bind each port. The one setting holds for both families.
    std::fs::write("/proc/sys/net/ipv4/ip_unprivileged_port_start", "0")?;
    // A process of group 0 of the container makes a ping socket, as under
    // podman's default for a container's own network namespace. The task has
    // no `CAP_NET_RAW`, so without this its ping fails before a packet
    // exists. With it, the table rejects the echo request and logs it, and a
    // fact states the attempt.
    std::fs::write("/proc/sys/net/ipv4/ping_group_range", "0 0")?;
    feed("nft", &["-f", "-"], &nft_text(set))
}

/// The gate's sockets in the island.
pub struct Listeners {
    pub tcp: Vec<TcpListener>,
    pub udp: Vec<Socket>,
}

/// Makes the transparent TCP listener and the transparent UDP socket of each
/// family, as `mk.py` does. A transparent socket takes a packet for any address.
pub fn listeners() -> io::Result<Listeners> {
    let any4 = SocketAddr::from((Ipv4Addr::UNSPECIFIED, 0));
    let any6 = SocketAddr::from((Ipv6Addr::UNSPECIFIED, 0));
    let mut made = Listeners {
        tcp: Vec::new(),
        udp: Vec::new(),
    };
    for (mut addr, transparent, level, with_dst) in [
        (
            any4,
            sys::IP_TRANSPARENT,
            sys::SOL_IP,
            sys::IP_RECVORIGDSTADDR,
        ),
        (
            any6,
            sys::IPV6_TRANSPARENT,
            sys::SOL_IPV6,
            sys::IPV6_RECVORIGDSTADDR,
        ),
    ] {
        let domain = Domain::for_address(addr);
        let tcp = Socket::new(domain, Type::STREAM, Some(Protocol::TCP))?;
        let udp = Socket::new(domain, Type::DGRAM, Some(Protocol::UDP))?;
        for socket in [&tcp, &udp] {
            if addr.is_ipv6() {
                socket.set_only_v6(true)?;
            }
            sys::set_int(socket.as_fd(), level, transparent, 1)?;
        }
        // An accepted socket inherits this, so no urgent byte leaves the stream
        // before the opener holds the socket.
        tcp.set_out_of_band_inline(true)?;
        addr.set_port(TCP_PORT);
        tcp.bind(&addr.into())?;
        // The kernel holds this many connections that the gate has not yet
        // accepted, and drops the SYN of one more, which the task sends again
        // after a second. A task that opens some hundreds at one time fills
        // a short queue. The limit `net.core.somaxconn` of the namespace,
        // 4,096 by default, caps the number.
        tcp.listen(4096)?;
        sys::set_int(udp.as_fd(), level, with_dst, 1)?;
        addr.set_port(UDP_PORT);
        udp.bind(&addr.into())?;
        made.tcp.push(tcp.into());
        made.udp.push(udp);
    }
    Ok(made)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn refuse_line(set: &str) -> String {
        let text = nft_text(&Set::parse(set).unwrap());
        let lines: Vec<&str> = text
            .lines()
            .filter(|line| line.contains("reject with tcp reset"))
            .collect();
        assert!(lines.len() <= 1);
        lines
            .first()
            .map(|line| line.trim().to_string())
            .unwrap_or_default()
    }

    #[test]
    fn the_chain_refuse_follows_the_set() {
        assert_eq!(
            refuse_line(""),
            "meta l4proto tcp counter reject with tcp reset"
        );
        assert_eq!(
            refuse_line("in tcp 80 from public; out udp to public:53"),
            "meta l4proto tcp counter reject with tcp reset"
        );
        assert_eq!(
            refuse_line("out tls to public:443"),
            "meta l4proto tcp tcp dport != { 443 } counter reject with tcp reset"
        );
        assert_eq!(
            refuse_line("out tls to a.example:443; out tcp to host:8000-8100; out tls to public:22; out tcp to 10.0.0.0/8:8101-8200; out tcp to public:8050"),
            "meta l4proto tcp tcp dport != { 22, 443, 8000-8200 } counter reject with tcp reset"
        );
        assert_eq!(
            refuse_line("out tcp to public:1-100; out tcp to public:50-65535"),
            ""
        );
        assert_eq!(
            refuse_line("out tls to public:443; out tcp to public:1-65535"),
            ""
        );
        assert_eq!(
            refuse_line("out tcp to public:65535; out tcp to public:1"),
            "meta l4proto tcp tcp dport != { 1, 65535 } counter reject with tcp reset"
        );
    }

    /// The lines of the chain `refuse`, between its first line and its last.
    fn refuse_chain(set: &str) -> Vec<String> {
        let text = nft_text(&Set::parse(set).unwrap());
        let lines: Vec<&str> = text.lines().map(str::trim).collect();
        let first = lines
            .iter()
            .position(|line| *line == "fib daddr type local accept")
            .unwrap();
        let last = lines
            .iter()
            .position(|line| *line == "meta l4proto != { tcp, udp } counter reject")
            .unwrap();
        lines[first + 1..last]
            .iter()
            .filter(|line| !line.contains("log group"))
            .map(|l| l.to_string())
            .collect()
    }

    #[test]
    fn each_reject_has_a_line_that_logs_the_same_packets_under_a_rate() {
        const LOG: &str = " limit rate 100/second burst 200 packets log group 5";
        for (set, rejects) in [
            ("", 3),
            ("out tls to public:443; out udp to public:4433", 3),
            ("in tcp 8080 from host; in udp 4433 from public", 3),
            ("out tcp to public:1-65535", 2),
            ("out tcp to public:1-65535; out udp to public:1-65535", 1),
        ] {
            let text = nft_text(&Set::parse(set).unwrap());
            let lines: Vec<&str> = text.lines().collect();
            let mut seen = 0;
            for (at, line) in lines.iter().enumerate() {
                // The line of a verdict names no rate: a packet over the
                // rate is rejected, and not logged.
                let Some((matching, _)) = line.split_once(" counter reject") else {
                    let next = lines
                        .get(at + 1)
                        .is_some_and(|next| next.contains("reject"));
                    assert_eq!(line.contains("log group"), next, "{line}");
                    continue;
                };
                assert!(!line.contains("limit") && !line.contains("log"), "{line}");
                assert_eq!(lines[at - 1], format!("{matching}{LOG}"), "{set}");
                seen += 1;
            }
            assert_eq!(seen, rejects, "{set}");
            assert_eq!(text.matches("log group").count(), rejects, "{set}");
        }
        // The whole of two lines.
        let text = nft_text(&Set::parse("out tls to public:443").unwrap());
        assert!(text.contains(
            "    meta l4proto tcp tcp dport != { 443 } limit rate 100/second burst 200 packets log group 5\n\
             \x20   meta l4proto tcp tcp dport != { 443 } counter reject with tcp reset\n"
        ));
        assert!(text.contains(
            "    meta l4proto != { tcp, udp } limit rate 100/second burst 200 packets log group 5\n\
             \x20   meta l4proto != { tcp, udp } counter reject\n"
        ));
    }

    #[test]
    fn a_udp_port_passes_the_chain_refuse_when_an_allowance_names_it() {
        // With no `udp` allowance, each datagram but a lookup is rejected at
        // once: UDP to port 443 too, whatever `tls` gives.
        assert_eq!(
            refuse_chain("out tls to public:443"),
            [
                "meta l4proto tcp tcp dport != { 443 } counter reject with tcp reset",
                "meta l4proto udp udp dport != { 53 } counter reject",
            ]
        );
        assert_eq!(
            refuse_chain("out udp to 203.0.113.7:4433; out udp to public:443; out udp to host:5000-5010; out udp to a.example:5011"),
            [
                "meta l4proto tcp counter reject with tcp reset",
                "meta l4proto udp udp dport != { 53, 443, 4433, 5000-5011 } counter reject",
            ]
        );
        assert_eq!(
            refuse_chain("out udp to public:1-65535"),
            ["meta l4proto tcp counter reject with tcp reset"]
        );
        assert_eq!(
            refuse_chain("out udp to public:1-100"),
            [
                "meta l4proto tcp counter reject with tcp reset",
                "meta l4proto udp udp dport != { 1-100 } counter reject",
            ]
        );
    }

    #[test]
    fn the_answers_of_a_claimed_port_pass_the_chain_refuse() {
        // The task answers a peer at the peer's port, which no allowance
        // names. The line of the claimed ports stands before each reject.
        assert_eq!(
            refuse_chain("in tcp 8080 from host; in tcp 22 from public; in tcp 8080 from 192.0.2.0/24; in udp 4433 from public"),
            [
                "meta l4proto tcp tcp sport { 22, 8080 } accept",
                "meta l4proto tcp counter reject with tcp reset",
                "meta l4proto udp udp sport { 4433 } accept",
                "meta l4proto udp udp dport != { 53 } counter reject",
            ]
        );
        assert_eq!(
            refuse_chain(
                "in udp 4433 from public; out udp to public:1-65535; out tcp to public:1-65535"
            ),
            ["meta l4proto udp udp sport { 4433 } accept"]
        );
    }

    #[test]
    fn the_table_is_that_of_the_trial() {
        let text = nft_text(&Set::parse("out tls to public:443").unwrap());
        for line in [
            "table inet tether {",
            "  chain mark_out {",
            "    type route hook output priority mangle;",
            "    fib daddr type local return",
            "    meta l4proto { tcp, udp } meta mark set 1",
            "    type filter hook prerouting priority mangle;",
            "    meta mark 1 meta nfproto ipv4 meta l4proto tcp tproxy ip to 127.0.0.1:15001 accept",
            "    meta mark 1 meta nfproto ipv6 meta l4proto tcp tproxy ip6 to [::1]:15001 accept",
            "    meta mark 1 meta nfproto ipv4 meta l4proto udp tproxy ip to 127.0.0.1:15002 accept",
            "    meta mark 1 meta nfproto ipv6 meta l4proto udp tproxy ip6 to [::1]:15002 accept",
            "    type filter hook output priority -160;",
            "    fib daddr type local accept",
            "    meta l4proto udp udp dport != { 53 } counter reject",
            "    meta l4proto != { tcp, udp } counter reject",
            "    type filter hook postrouting priority 300;",
            "    oifname != \"lo\" counter drop",
            "}",
        ] {
            assert!(text.lines().any(|have| have == line), "no line {line:?} in\n{text}");
        }
        assert_eq!(text.matches('{').count(), text.matches('}').count());
    }

    #[test]
    fn the_routes_follow_the_host() {
        let both = Families { v4: true, v6: true };
        // The lines of `island.sh`, and a route to the address that stands for the host.
        assert_eq!(
            ip_batch(both),
            "link set lo up\nlink add d0 type dummy\naddr add 10.255.255.2/32 dev d0\naddr add fd00:7261::2/128 dev d0\n\
             link set d0 up\nroute add 10.255.255.1/32 dev d0\nroute add default dev d0\n\
             rule add fwmark 1 lookup 100\nroute add local 0.0.0.0/0 dev lo table 100\n"
        );
        assert_eq!(
            ip6_batch(both),
            "route add fd00:7261::1/128 dev d0\nroute add default dev d0\nrule add fwmark 1 lookup 100\nroute add local ::/0 dev lo table 100\n"
        );
        // The addresses that stand for the host are no addresses of the island.
        assert!(
            !ip_batch(both).contains("addr add 10.255.255.1")
                && !ip_batch(both).contains("addr add fd00:7261::1/")
        );
        let none = Families {
            v4: false,
            v6: false,
        };
        assert!(!ip_batch(none).contains("default") && !ip6_batch(none).contains("default"));
        assert!(ip_batch(none).contains("route add 10.255.255.1/32 dev d0\n"));
        for families in [
            both,
            none,
            Families {
                v4: true,
                v6: false,
            },
            Families {
                v4: false,
                v6: true,
            },
        ] {
            assert_eq!(Families::parse(&families.text()), Some(families));
        }
        assert_eq!(Families::parse("64"), None);
        let _ = Families::of_host();
    }
}
