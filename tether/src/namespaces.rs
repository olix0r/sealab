//! The two namespaces and the pair: the texts for `ip` and `nft`, and the
//! gate's sockets.

#![forbid(unsafe_code)]

use crate::allow::{Ports, Proto, Set};
use crate::decide::{HOST_V4, HOST_V6};
use crate::sys;
use socket2::{Domain, Protocol, Socket, Type};
use std::fmt::Write as _;
use std::io::{self, Write as _};
use std::net::{Ipv4Addr, Ipv6Addr, SocketAddr, TcpListener, UdpSocket};
use std::os::fd::{AsFd, AsRawFd, BorrowedFd};
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

/// The port of the gate's TCP listeners, and of its UDP sockets.
pub const TCP_PORT: u16 = 15001;
pub const UDP_PORT: u16 = 15002;

/// The task's addresses, on its end of the pair.
const OWN_V4: std::net::Ipv4Addr = crate::decide::OWN_V4;
const OWN_V6: std::net::Ipv6Addr = crate::decide::OWN_V6;

/// The two ends of the pair: the one of the tether's namespace, and the one
/// that the task holds.
const TETHER_END: &str = "task0";
const TASK_END: &str = "eth0";

/// The families that the host routes. The task's namespace has a default
/// route for each, and for no other: a program then learns at once that a
/// family leads nowhere.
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

/// The lines for `ip -batch -` in the tether's namespace: the pair, whose
/// one end goes to the namespace at the file `task`, and all of IPv4.
///
/// The tether's end holds the addresses that stand for the host, so the
/// task finds its nameserver and its router there. The namespace has no
/// default route: nothing leaves it but to the task. The rule and the route
/// of table 100 deliver a packet that `tproxy` marks to a socket of the gate.
///
/// `nodad` gives an address of IPv6 at once. Without it the kernel holds the
/// address back while it looks for a second holder, and a first connection
/// of the task fails.
pub fn tether_batch(task: &Path) -> String {
    format!(
        "link set lo up\n\
         link add {TETHER_END} type veth peer name {TASK_END}\n\
         link set {TASK_END} netns {}\n\
         addr add {HOST_V4}/32 dev {TETHER_END}\n\
         addr add {HOST_V6}/128 dev {TETHER_END} nodad\n\
         link set {TETHER_END} up\n\
         route add {OWN_V4}/32 dev {TETHER_END}\n\
         rule add fwmark 1 lookup 100\n\
         route add local 0.0.0.0/0 dev lo table 100\n",
        task.display()
    )
}

/// The lines for `ip -6 -batch -` in the tether's namespace. A line of a
/// batch takes no option of its own, so the family is an option of the
/// whole batch.
pub fn tether6_batch() -> String {
    format!(
        "route add {OWN_V6}/128 dev {TETHER_END}\n\
         rule add fwmark 1 lookup 100\n\
         route add local ::/0 dev lo table 100\n"
    )
}

/// The lines for `ip -batch -` in the task's namespace: its end of the
/// pair, and all of IPv4. The address that stands for the host has a route
/// under each set of families, for the nameserver.
pub fn task_batch(families: Families) -> String {
    format!(
        "link set lo up\n\
         addr add {OWN_V4}/32 dev {TASK_END}\n\
         addr add {OWN_V6}/128 dev {TASK_END} nodad\n\
         link set {TASK_END} up\n\
         route add {HOST_V4}/32 dev {TASK_END}\n\
         {}",
        if families.v4 {
            format!("route add default via {HOST_V4} dev {TASK_END}\n")
        } else {
            String::new()
        }
    )
}

/// The lines for `ip -6 -batch -` in the task's namespace.
pub fn task6_batch(families: Families) -> String {
    format!(
        "route add {HOST_V6}/128 dev {TASK_END}\n\
         {}",
        if families.v6 {
            format!("route add default via {HOST_V6} dev {TASK_END}\n")
        } else {
            String::new()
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

/// The two lines that refuse the packets of `matching` with `verdict`, with
/// the fact of each for the gate.
///
/// The first line logs the headers of a packet to the group of the gate's
/// log socket, under a rate, and gives no verdict. The second refuses each
/// packet. `limit` is a match: one line with both would refuse no packet
/// over the rate. A task makes a refused packet for nothing, so the rate
/// bounds what the gate reads.
fn refused(matching: &str, verdict: &str) -> String {
    let group = crate::refused::GROUP;
    format!(
        "    {matching} limit rate 100/second burst 200 packets log group {group}\n\
         \x20   {matching} counter {verdict}\n"
    )
}

/// The lines of the chain `refuse` for one protocol.
///
/// The first line lets each packet pass that leaves a claimed port: the
/// task's answer to a peer goes to the peer's port, which no `out`
/// allowance names. Such a packet is handed over as each other one. The
/// answer finds the gate's socket of that peer, and a packet that answers
/// no peer finds the gate's listener, and the opener decides it.
///
/// The second line refuses at once what goes to a port that no `out`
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
    lines.push_str(&refused(&matching, reject));
    lines
}

/// The text for `nft -f -`, in the tether's namespace.
///
/// Both chains of the hook `prerouting` act on what arrives on each
/// interface but `lo`. The pair is the one such interface that this program
/// makes. The chains must not name it. It is believed, and not tried, that a
/// container with `NET_ADMIN` can put an interface of its own into this
/// namespace, by the number that the kernel gives the pair's far namespace,
/// and a packet from there meets the same rules. `refuse` runs first. It is no wall: it lets a
/// program learn at once that a port is outside every allowance, and it
/// logs the packet for the gate, which tells the opener. `pre` hands each
/// packet that is left to the gate. `last` drops what would pass through
/// the namespace, which forwards nothing.
///
/// `refuse` cannot tell a packet of a process from a packet of the task's
/// kernel: the pair carries no word of the sender. So the lines before the
/// refusals take out what a kernel sends by itself, and that has no fact.
/// The neighbour messages of IPv6 pass to the kernel of this namespace,
/// which answers them: without them the task finds no router. A packet with
/// another source than the task's address is dropped: it is a forged one, or
/// a message of the task's kernel from a link-local address. An ICMP error
/// is dropped: the task's kernel sends one for a peer's datagram to a port
/// with no socket.
///
/// A refused datagram gets an ICMP error, and each other protocol is
/// dropped. No chain can fail the task's send: the packet has left the
/// task's namespace when a rule sees it.
///
/// `pre` gives a packet to an established socket of its two ends before it
/// looks for a listener. That serves a connection that the gate opens for a
/// peer: the gate's socket is transparent and bound to the peer's address,
/// the task's answer goes to that address, and `tproxy` finds the socket.
/// The same holds for a datagram and the socket of its flow. The mark leads
/// the packet to the route of table 100, which delivers it here, whatever
/// its destination.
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
        "reject with icmpx type admin-prohibited",
        &udp_ports(set),
        &[crate::decide::DNS_PORT],
        &claimed(Proto::Udp),
    );
    let refuse_other = refused("meta l4proto != { tcp, udp }", "drop");
    let hand = |family: &str, l4: &str, to: &str| {
        format!("    iifname != \"lo\" meta nfproto {family} meta l4proto {l4} tproxy {to} meta mark set 1 accept\n")
    };
    let pre = [
        hand("ipv4", "tcp", &format!("ip to 127.0.0.1:{TCP_PORT}")),
        hand("ipv6", "tcp", &format!("ip6 to [::1]:{TCP_PORT}")),
        hand("ipv4", "udp", &format!("ip to 127.0.0.1:{UDP_PORT}")),
        hand("ipv6", "udp", &format!("ip6 to [::1]:{UDP_PORT}")),
    ]
    .concat();
    format!(
        "table inet tether {{\n\
         \x20 chain refuse {{\n\
         \x20   type filter hook prerouting priority -160;\n\
         \x20   iifname \"lo\" accept\n\
         \x20   icmpv6 type {{ nd-neighbor-solicit, nd-neighbor-advert }} accept\n\
         \x20   ip saddr != {OWN_V4} counter drop\n\
         \x20   ip6 saddr != {OWN_V6} counter drop\n\
         \x20   icmp type {{ destination-unreachable, time-exceeded, parameter-problem }} counter drop\n\
         \x20   icmpv6 type {{ destination-unreachable, packet-too-big, time-exceeded, parameter-problem }} counter drop\n\
         {refuse_tcp}\
         {refuse_udp}\
         {refuse_other}\
         \x20 }}\n\
         \x20 chain pre {{\n\
         \x20   type filter hook prerouting priority mangle;\n\
         {pre}\
         \x20 }}\n\
         \x20 chain last {{\n\
         \x20   type filter hook forward priority 0;\n\
         \x20   counter drop\n\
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

/// Writes one setting of the network namespace of this thread.
fn set(name: &str, value: &str) -> io::Result<()> {
    let path = format!("/proc/sys/net/{name}");
    std::fs::write(&path, value).map_err(|e| io::Error::new(e.kind(), format!("{path}: {e}")))
}

/// Writes 0 to one setting of the network namespace of this thread, and
/// reads that the kernel holds it.
fn zero(name: &str) -> io::Result<()> {
    set(name, "0")?;
    let path = format!("/proc/sys/net/{name}");
    match std::fs::read_to_string(&path)?.trim() {
        "0" => Ok(()),
        found => Err(io::Error::other(format!("{path} is {found}, and not 0"))),
    }
}

/// Makes the task's side in the network namespace of this thread, which
/// holds the task's end of the pair.
fn make_task(families: Families) -> io::Result<()> {
    feed("ip", &["-batch", "-"], &task_batch(families))?;
    feed("ip", &["-6", "-batch", "-"], &task6_batch(families))?;
    // The supervisor gives the container no capability, so the namespace
    // lets a process with none bind each port: a task serves a claimed port
    // below 1024. The one setting holds for both families.
    set("ipv4/ip_unprivileged_port_start", "0")?;
    // A process of group 0 of the container makes a ping socket, as under
    // podman's default for a container's own network namespace. The task has
    // no `CAP_NET_RAW`, so without this its ping fails before a packet
    // exists. With it, the table drops the echo request and logs it, and a
    // fact states the attempt.
    set("ipv4/ping_group_range", "0 0")
}

/// Runs `work` in the network namespace `away`, on this thread, and comes back
/// to `home`. A thread of its own would be simpler and is wrong: the kernel
/// still counts a thread for a moment after its join, and the gate confines
/// itself only with one thread.
fn visit(
    enter: impl Fn(BorrowedFd<'_>) -> io::Result<()>,
    away: BorrowedFd<'_>,
    home: BorrowedFd<'_>,
    work: impl FnOnce() -> io::Result<()>,
) -> io::Result<()> {
    enter(away)?;
    let done = work();
    done.and(enter(home))
}

/// Makes the two sides in the network namespace of this process, which
/// becomes the tether's namespace, and in the namespace of the open file
/// `task`, which becomes the task's. The table stands before the pair does.
pub fn make(set_of: &Set, families: Families, task: BorrowedFd<'_>) -> io::Result<()> {
    feed("nft", &["-f", "-"], &nft_text(set_of))?;
    // The tether's end gets its link-local address at once. While the
    // kernel looks for a second holder of that address, this namespace can
    // ask for no neighbour of IPv6, and a first peer of the task waits.
    set("ipv6/conf/default/dad_transmits", "0")?;
    // `ip` opens the task's namespace by this process's descriptor.
    let file = format!("/proc/{}/fd/{}", std::process::id(), task.as_raw_fd());
    feed("ip", &["-batch", "-"], &tether_batch(Path::new(&file)))?;
    feed("ip", &["-6", "-batch", "-"], &tether6_batch())?;
    // The namespace forwards nothing. A new namespace takes these settings
    // of IPv4 from the host, which often forwards.
    zero("ipv4/ip_forward")?;
    zero("ipv6/conf/all/forwarding")?;
    // With 1, the kernel looks up the source of a packet that `tproxy`
    // marked in table 100, finds a local route, and drops the packet as a
    // martian. The kernel takes the greater of the two values, and a new
    // namespace takes both from the host. IPv6 has no such check of the
    // source, and no such setting.
    zero("ipv4/conf/all/src_valid_mark")?;
    zero(&format!("ipv4/conf/{TETHER_END}/src_valid_mark"))?;
    // The gate answers a DNS question from port 53 of the address that the
    // task asked. It keeps `CAP_NET_ADMIN` alone, so the namespace lets a
    // process with no capability bind each port.
    set("ipv4/ip_unprivileged_port_start", "0")?;
    let tether = std::fs::File::open("/proc/thread-self/ns/net")?;
    visit(sys::enter_net, task, tether.as_fd(), || make_task(families))
}

/// The gate's sockets in the tether's namespace.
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

    #[test]
    fn a_visit_to_the_tasks_namespace_stays_on_one_thread_and_comes_back() {
        let [away, home] = [(); 2].map(|()| std::fs::File::open("/dev/null").unwrap());
        // Each step: the descriptor that it enters, or none for the work.
        let steps = std::sync::Mutex::new(Vec::new());
        let step = |net| {
            let on = std::thread::current().id();
            steps.lock().unwrap().push((net, on));
        };
        let enter = |net: BorrowedFd<'_>| {
            step(Some(net.as_raw_fd()));
            Ok(())
        };
        let failed = visit(enter, away.as_fd(), home.as_fd(), || {
            step(None);
            Err(io::Error::other("the work fails"))
        });
        assert_eq!(failed.unwrap_err().to_string(), "the work fails");
        let here = std::thread::current().id();
        assert_eq!(
            *steps.lock().unwrap(),
            [Some(away.as_raw_fd()), None, Some(home.as_raw_fd())].map(|net| (net, here))
        );

        // A gate that cannot come back must not go on.
        let stuck = |net: BorrowedFd<'_>| match net.as_raw_fd() == home.as_raw_fd() {
            true => Err(io::Error::other("no way back")),
            false => Ok(()),
        };
        let error = visit(stuck, away.as_fd(), home.as_fd(), || Ok(())).unwrap_err();
        assert_eq!(error.to_string(), "no way back");
    }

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
            .position(|line| line.starts_with("icmpv6 type { destination-unreachable"))
            .unwrap();
        let last = lines
            .iter()
            .position(|line| *line == "meta l4proto != { tcp, udp } counter drop")
            .unwrap();
        lines[first + 1..last]
            .iter()
            .filter(|line| !line.contains("log group"))
            .map(|l| l.to_string())
            .collect()
    }

    #[test]
    fn each_refusal_has_a_line_that_logs_the_same_packets_under_a_rate() {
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
                // rate is refused, and not logged.
                let refuses = |line: &str| {
                    line.contains(" counter reject") || line.ends_with("{ tcp, udp } counter drop")
                };
                let Some((matching, _)) = line.split_once(" counter ").filter(|_| refuses(line))
                else {
                    let next = lines.get(at + 1).is_some_and(|next| refuses(next));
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
             \x20   meta l4proto != { tcp, udp } counter drop\n"
        ));
    }

    #[test]
    fn a_udp_port_passes_the_chain_refuse_when_an_allowance_names_it() {
        // With no `udp` allowance, each datagram but a lookup gets an ICMP
        // error, administratively prohibited: UDP to port 443 too, whatever
        // `tls` gives.
        assert_eq!(
            refuse_chain("out tls to public:443"),
            [
                "meta l4proto tcp tcp dport != { 443 } counter reject with tcp reset",
                "meta l4proto udp udp dport != { 53 } counter reject with icmpx type admin-prohibited",
            ]
        );
        assert_eq!(
            refuse_chain("out udp to 203.0.113.7:4433; out udp to public:443; out udp to host:5000-5010; out udp to a.example:5011"),
            [
                "meta l4proto tcp counter reject with tcp reset",
                "meta l4proto udp udp dport != { 53, 443, 4433, 5000-5011 } counter reject with icmpx type admin-prohibited",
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
                "meta l4proto udp udp dport != { 1-100 } counter reject with icmpx type admin-prohibited",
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
                "meta l4proto udp udp dport != { 53 } counter reject with icmpx type admin-prohibited",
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
    fn the_table_acts_on_what_arrives_on_each_interface_but_lo() {
        let text = nft_text(&Set::parse("out tls to public:443; in tcp 8080 from host").unwrap());
        assert_eq!(
            text,
            "table inet tether {\n\
             \x20 chain refuse {\n\
             \x20   type filter hook prerouting priority -160;\n\
             \x20   iifname \"lo\" accept\n\
             \x20   icmpv6 type { nd-neighbor-solicit, nd-neighbor-advert } accept\n\
             \x20   ip saddr != 10.255.255.2 counter drop\n\
             \x20   ip6 saddr != fd00:7261::2 counter drop\n\
             \x20   icmp type { destination-unreachable, time-exceeded, parameter-problem } counter drop\n\
             \x20   icmpv6 type { destination-unreachable, packet-too-big, time-exceeded, parameter-problem } counter drop\n\
             \x20   meta l4proto tcp tcp sport { 8080 } accept\n\
             \x20   meta l4proto tcp tcp dport != { 443 } limit rate 100/second burst 200 packets log group 5\n\
             \x20   meta l4proto tcp tcp dport != { 443 } counter reject with tcp reset\n\
             \x20   meta l4proto udp udp dport != { 53 } limit rate 100/second burst 200 packets log group 5\n\
             \x20   meta l4proto udp udp dport != { 53 } counter reject with icmpx type admin-prohibited\n\
             \x20   meta l4proto != { tcp, udp } limit rate 100/second burst 200 packets log group 5\n\
             \x20   meta l4proto != { tcp, udp } counter drop\n\
             \x20 }\n\
             \x20 chain pre {\n\
             \x20   type filter hook prerouting priority mangle;\n\
             \x20   iifname != \"lo\" meta nfproto ipv4 meta l4proto tcp tproxy ip to 127.0.0.1:15001 meta mark set 1 accept\n\
             \x20   iifname != \"lo\" meta nfproto ipv6 meta l4proto tcp tproxy ip6 to [::1]:15001 meta mark set 1 accept\n\
             \x20   iifname != \"lo\" meta nfproto ipv4 meta l4proto udp tproxy ip to 127.0.0.1:15002 meta mark set 1 accept\n\
             \x20   iifname != \"lo\" meta nfproto ipv6 meta l4proto udp tproxy ip6 to [::1]:15002 meta mark set 1 accept\n\
             \x20 }\n\
             \x20 chain last {\n\
             \x20   type filter hook forward priority 0;\n\
             \x20   counter drop\n\
             \x20 }\n\
             }\n"
        );
        // No chain acts where the tether's namespace sends: the gate's
        // sockets answer the task there.
        assert!(!text.contains("hook output") && !text.contains("hook postrouting"));
    }

    #[test]
    fn the_pair_joins_the_two_namespaces() {
        let both = Families { v4: true, v6: true };
        // The tether's end holds the addresses that stand for the host.
        assert_eq!(
            tether_batch(Path::new("/proc/7/fd/9")),
            "link set lo up\nlink add task0 type veth peer name eth0\nlink set eth0 netns /proc/7/fd/9\n\
             addr add 10.255.255.1/32 dev task0\naddr add fd00:7261::1/128 dev task0 nodad\nlink set task0 up\n\
             route add 10.255.255.2/32 dev task0\nrule add fwmark 1 lookup 100\nroute add local 0.0.0.0/0 dev lo table 100\n"
        );
        assert_eq!(
            tether6_batch(),
            "route add fd00:7261::2/128 dev task0\nrule add fwmark 1 lookup 100\nroute add local ::/0 dev lo table 100\n"
        );
        // The tether's namespace has no default route: no packet leaves it
        // but to the task.
        assert!(
            !tether_batch(Path::new("/x")).contains("default")
                && !tether6_batch().contains("default")
        );
        assert_eq!(
            task_batch(both),
            "link set lo up\naddr add 10.255.255.2/32 dev eth0\naddr add fd00:7261::2/128 dev eth0 nodad\nlink set eth0 up\n\
             route add 10.255.255.1/32 dev eth0\nroute add default via 10.255.255.1 dev eth0\n"
        );
        assert_eq!(
            task6_batch(both),
            "route add fd00:7261::1/128 dev eth0\nroute add default via fd00:7261::1 dev eth0\n"
        );
        // The task's namespace holds no rule and no second table.
        assert!(!task_batch(both).contains("rule") && !task6_batch(both).contains("table"));
        let none = Families {
            v4: false,
            v6: false,
        };
        assert!(!task_batch(none).contains("default") && !task6_batch(none).contains("default"));
        // The nameserver has a route with no family of the host.
        assert!(task_batch(none).contains("route add 10.255.255.1/32 dev eth0\n"));
        assert!(task6_batch(none).contains("route add fd00:7261::1/128 dev eth0\n"));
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
