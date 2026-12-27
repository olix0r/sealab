//! The decision: one function over the set for each opening of a task, and
//! one for each lookup.

#![forbid(unsafe_code)]

use crate::allow::{holds_v4, is_public, Allowance, End, Place, Proto, Set};
use crate::name::Name;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};

/// The addresses that stand for the host in the island. No interface holds them.
/// A task dials one of them, and the opener connects to the host's loopback.
pub const HOST_V4: Ipv4Addr = Ipv4Addr::new(10, 255, 255, 1);
pub const HOST_V6: Ipv6Addr = Ipv6Addr::new(0xfd00, 0x7261, 0, 0, 0, 0, 0, 1);

/// The name of those addresses. No nameserver gets a question for it.
pub const HOST_NAME: &str = "host.sealab.internal";

/// The older name of those addresses, which has the same answers. Tasks that
/// run dial it.
pub const OLD_HOST_NAME: &str = "host.rasta.internal";

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Transport {
    Tcp,
    Udp,
}

/// What a task asks for: the destination that the island's kernel gave.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Opening {
    pub transport: Transport,
    pub addr: IpAddr,
    pub port: u16,
}

/// What the gate found in the first bytes of a connection.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Hello {
    /// A ClientHello with this server name.
    Name(Name),
    /// A ClientHello with no server name.
    NoName,
    /// A ClientHello with `encrypted_client_hello`, and with the server name
    /// that stands in the open, when it has one. The server may act on another.
    Encrypted(Option<Name>),
    /// The first bytes are no ClientHello.
    Absent,
}

/// Why an opening is refused. A later reason says more than an earlier one.
#[derive(Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub enum Why {
    NoAllowance,
    NotPublic,
    HostAddress,
    NeverAddress,
    NoHello,
    NoName,
    EncryptedHello,
    NoAddress,
    NameMismatch,
    DnsPort,
}

impl Why {
    pub fn text(self) -> &'static str {
        match self {
            Why::NoAllowance => "no-allowance",
            Why::NotPublic => "not-public",
            Why::HostAddress => "host-address",
            Why::NeverAddress => "never-address",
            Why::NoHello => "no-hello",
            Why::NoName => "no-name",
            Why::EncryptedHello => "encrypted-hello",
            Why::NoAddress => "no-address",
            Why::NameMismatch => "name-mismatch",
            Why::DnsPort => "dns-port",
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Verdict {
    /// An allowance can permit this opening, and it needs the ClientHello first.
    NeedHello,
    /// Connect to `to`. `allowance` is the place in the set of the allowance that permits it.
    Open {
        to: IpAddr,
        allowance: usize,
        tls: bool,
        name: Option<Name>,
    },
    Refuse(Why),
}

/// What the decision knows beyond the set.
pub trait World {
    /// True when the host holds this address at this moment. `towards` is
    /// the transport and the port of the opening in question: the host may
    /// route the packets of one port apart.
    fn host_holds(&self, addr: IpAddr, towards: Option<(Transport, u16)>) -> bool;
    /// The names for which the name map holds this address.
    fn names_of(&self, addr: IpAddr) -> Vec<Name>;
    /// The addresses that the name map holds for this name.
    fn mapped(&self, name: &Name) -> Vec<IpAddr>;
    /// A fresh answer of the resolver, in one family.
    fn resolve(&self, name: &Name, v6: bool) -> Vec<IpAddr>;
}

/// The address without the form `::ffff:a.b.c.d`, which the kernel routes as IPv4.
pub fn plain(addr: IpAddr) -> IpAddr {
    addr.to_canonical()
}

/// The port of DNS. A packet to it is a lookup, whatever its address and
/// whatever an allowance says (RFC 0003, "Lookups").
pub const DNS_PORT: u16 = 53;

/// True for an allowance out to port 53 and to no other port. `decide` refuses
/// that port under each allowance, so such an allowance opens no connection.
/// It still counts in `lookup`, which reads no port.
pub fn is_dns_alone(allowance: &Allowance) -> bool {
    matches!(allowance, Allowance::Out(out) if (out.ports.lo, out.ports.hi) == (DNS_PORT, DNS_PORT))
}

/// Loopback, unspecified, multicast and broadcast: no allowance reaches these.
fn never(addr: IpAddr) -> bool {
    match addr {
        IpAddr::V4(a) => {
            a.is_loopback() || a.octets()[0] == 0 || a.is_multicast() || a.is_broadcast()
        }
        IpAddr::V6(a) => a.is_loopback() || a.is_unspecified() || a.is_multicast(),
    }
}

enum Class {
    /// An address that stands for the host. The opener connects to this loopback address.
    Host(IpAddr),
    /// An address that the host holds. No text reaches it.
    Held,
    Other,
}

/// Decides one opening. `hello` is `None` until the gate has read the first bytes.
///
/// An allowance that permits the task's own address comes first. Only when none
/// does, a `tls` allowance to a name sends the connection to an address of that name.
pub fn decide(set: &Set, opening: &Opening, hello: Option<&Hello>, world: &dyn World) -> Verdict {
    // Port 53 is the gate's. An opening to it would be a lookup that no rule
    // of lookups has seen, so no allowance opens it, over TCP or over UDP.
    if opening.port == DNS_PORT {
        return Verdict::Refuse(Why::DnsPort);
    }
    let addr = plain(opening.addr);
    let towards = Some((opening.transport, opening.port));
    let good = |a: &IpAddr| is_public(*a) && !never(*a) && !world.host_holds(*a, towards);
    let (class, mut why) = if addr == IpAddr::V4(HOST_V4) {
        (
            Class::Host(IpAddr::V4(Ipv4Addr::LOCALHOST)),
            Why::HostAddress,
        )
    } else if addr == IpAddr::V6(HOST_V6) {
        (
            Class::Host(IpAddr::V6(Ipv6Addr::LOCALHOST)),
            Why::HostAddress,
        )
    } else if never(addr) {
        return Verdict::Refuse(Why::NeverAddress);
    } else if world.host_holds(addr, towards) {
        (Class::Held, Why::HostAddress)
    } else {
        (Class::Other, Why::NoAllowance)
    };
    let mut need_hello = false;
    let mut by_name: Option<(usize, &Name)> = None;
    let mut names_of_addr: Option<Vec<Name>> = None;

    for (allowance, out) in set.outs() {
        let proto_fits = match opening.transport {
            Transport::Udp => out.proto == Proto::Udp,
            Transport::Tcp => out.proto != Proto::Udp,
        };
        if !proto_fits || !out.ports.contains(opening.port) {
            continue;
        }
        // `Some(to)` is a fixed address. `None` is an end by name.
        let to = match (&class, &out.to) {
            (Class::Host(loopback), End::Place(Place::Host)) => Some(*loopback),
            (Class::Other, End::Place(Place::Public)) if is_public(addr) => Some(addr),
            (Class::Other, End::Place(Place::Public)) => {
                why = why.max(Why::NotPublic);
                continue;
            }
            // A prefix that is wider than a range that holds an IPv4 address
            // still leaves that range out: the IPv4 prefix states it.
            (Class::Other, End::Place(Place::Prefix(prefix)))
                if prefix.contains(addr) && !holds_v4(addr) =>
            {
                Some(addr)
            }
            (Class::Other, End::Name(_) | End::Below(_)) => None,
            _ => continue,
        };
        if out.proto != Proto::Tls {
            if let Some(to) = to {
                return Verdict::Open {
                    to,
                    allowance,
                    tls: false,
                    name: None,
                };
            }
            if good(&addr) {
                let names = names_of_addr.get_or_insert_with(|| world.names_of(addr));
                if let Some(name) = names.iter().find(|name| out.to.names(name)) {
                    return Verdict::Open {
                        to: addr,
                        allowance,
                        tls: false,
                        name: Some(name.clone()),
                    };
                }
            }
            continue;
        }
        let (found, encrypted) = match hello {
            None => {
                need_hello = true;
                continue;
            }
            Some(Hello::Absent) => {
                why = why.max(Why::NoHello);
                continue;
            }
            Some(Hello::NoName) => (None, false),
            Some(Hello::Name(name)) => (Some(name), false),
            Some(Hello::Encrypted(name)) => (name.as_ref(), true),
        };
        // `tls` to a place takes any server name, or none.
        if let Some(to) = to {
            return Verdict::Open {
                to,
                allowance,
                tls: true,
                name: found.cloned(),
            };
        }
        // `tls` to a name needs that name, and no second one that is hidden.
        if encrypted {
            why = why.max(Why::EncryptedHello);
            continue;
        }
        let Some(name) = found else {
            why = why.max(Why::NoName);
            continue;
        };
        if !out.to.names(name) {
            why = why.max(Why::NameMismatch);
            continue;
        }
        if good(&addr) && world.mapped(name).contains(&addr) {
            return Verdict::Open {
                to: addr,
                allowance,
                tls: true,
                name: Some(name.clone()),
            };
        }
        by_name = by_name.or(Some((allowance, name)));
    }
    if need_hello {
        return Verdict::NeedHello;
    }
    if let Some((allowance, name)) = by_name {
        let same_family = |a: &IpAddr| a.is_ipv6() == addr.is_ipv6();
        let known = world
            .mapped(name)
            .into_iter()
            .find(|a| same_family(a) && good(a));
        let fresh = || {
            world
                .resolve(name, addr.is_ipv6())
                .into_iter()
                .find(|a| same_family(a) && good(a))
        };
        return match known.or_else(fresh) {
            Some(to) => Verdict::Open {
                to,
                allowance,
                tls: true,
                name: Some(name.clone()),
            },
            None => Verdict::Refuse(Why::NoAddress),
        };
    }
    Verdict::Refuse(why)
}

/// What the set says to the lookup of a name.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Lookup {
    /// An allowance to a name, to a `*.` name above it or to `public` permits
    /// the lookup. The number is the place of that allowance in the set.
    Ask(usize),
    /// The name is the host's, and the set holds this `host` allowance. The
    /// answer is the address that stands for the host.
    Host(usize),
    Refuse,
}

/// Decides one lookup by RFC 0003, "Lookups". A prefix and `host` permit none.
pub fn lookup(set: &Set, name: &Name) -> Lookup {
    let host = [HOST_NAME, OLD_HOST_NAME].contains(&name.as_str());
    let found = set.outs().find(|(_, out)| match &out.to {
        End::Place(Place::Host) => host,
        End::Place(Place::Public) => !host,
        End::Place(Place::Prefix(_)) => false,
        to => !host && to.names(name),
    });
    match found {
        Some((at, _)) if host => Lookup::Host(at),
        Some((at, _)) => Lookup::Ask(at),
        None => Lookup::Refuse,
    }
}

/// True when an answer keeps this address: one that `decide` can open, so a
/// public one, or one that a prefix of the set holds with a port.
///
/// An address in the form `::ffff:a.b.c.d` is not kept: the connection to it
/// is one to `a.b.c.d`, which the name map would not hold.
pub fn keeps(set: &Set, addr: IpAddr, world: &dyn World) -> bool {
    let stands_for_the_host = addr == IpAddr::V4(HOST_V4) || addr == IpAddr::V6(HOST_V6);
    if addr != plain(addr) || stands_for_the_host || never(addr) || world.host_holds(addr, None) {
        return false;
    }
    is_public(addr)
        || set.0.iter().any(|allowance| {
            matches!(allowance, Allowance::Out(out)
                if matches!(&out.to, End::Place(Place::Prefix(p)) if p.contains(addr) && !holds_v4(addr)))
                && !is_dns_alone(allowance)
        })
}

/// True when an allowance states an end by name, so the name map has a reader.
pub fn maps_name(set: &Set, name: &Name) -> bool {
    set.outs().any(|(_, out)| out.to.names(name))
}

/// The address under which the task sees an admitted peer. A peer on the
/// host shows as the address that stands for the host, never as loopback and
/// never as an address of the host. `None` is a peer that the island cannot
/// show: the island's own address, the address that stands for the host
/// when the peer is not on the host, and an address that is no source.
pub fn shown_peer(peer: IpAddr, on_host: bool) -> Option<IpAddr> {
    let peer = plain(peer);
    if on_host {
        return Some(match peer {
            IpAddr::V4(_) => HOST_V4.into(),
            IpAddr::V6(_) => HOST_V6.into(),
        });
    }
    let own: [IpAddr; 4] = [
        HOST_V4.into(),
        HOST_V6.into(),
        IpAddr::V4(OWN_V4),
        IpAddr::V6(OWN_V6),
    ];
    if never(peer) || own.contains(&peer) {
        return None;
    }
    Some(peer)
}

/// The island's own addresses, which the task holds.
pub const OWN_V4: Ipv4Addr = Ipv4Addr::new(10, 255, 255, 2);
pub const OWN_V6: Ipv6Addr = Ipv6Addr::new(0xfd00, 0x7261, 0, 0, 0, 0, 0, 2);

/// The place of the `in` allowance that admits this peer at this port of the host.
pub fn admit(
    set: &Set,
    transport: Transport,
    port: u16,
    peer: IpAddr,
    world: &dyn World,
) -> Option<usize> {
    let peer = plain(peer);
    let on_host = || peer.is_loopback() || world.host_holds(peer, None);
    set.0.iter().position(|allowance| match allowance {
        Allowance::In {
            proto,
            port: claimed,
            from,
        } => {
            let proto_fits = match transport {
                Transport::Tcp => *proto == Proto::Tcp,
                Transport::Udp => *proto == Proto::Udp,
            };
            proto_fits
                && *claimed == port
                && match from {
                    Place::Host => on_host(),
                    Place::Public => is_public(peer) && !on_host(),
                    Place::Prefix(prefix) => {
                        prefix.contains(peer)
                            && !holds_v4(peer)
                            && !peer.is_unspecified()
                            && !on_host()
                    }
                }
        }
        Allowance::Out(_) => false,
    })
}

#[cfg(test)]
pub mod tests {
    use super::*;

    /// A fixed world: three addresses of the host, and four names.
    pub struct Model;

    fn ip(text: &str) -> IpAddr {
        text.parse().unwrap()
    }

    fn name(text: &str) -> Name {
        Name::parse(text).unwrap()
    }

    /// A set from its text, with a semicolon between two allowances.
    fn set(text: &str) -> Set {
        Set::parse(text).unwrap_or_else(|error| panic!("{error}"))
    }

    const NAMES: &[(&str, &[&str])] = &[
        ("a.ex.test", &["1.1.1.1", "2606:4700::1111"]),
        // One address that the host holds, and one that is not public: the
        // decision trusts no entry of the name map.
        ("b.a.ex.test", &["8.8.8.8", "198.41.0.4", "10.0.0.5"]),
        ("c.test", &["9.9.9.9"]),
        ("db.test", &["10.0.0.5"]),
    ];
    const HELD: &[&str] = &["192.168.1.10", "198.41.0.4", "2606:4700::99"];

    impl World for Model {
        fn host_holds(&self, addr: IpAddr, _towards: Option<(Transport, u16)>) -> bool {
            HELD.iter().any(|held| ip(held) == addr)
        }
        fn names_of(&self, addr: IpAddr) -> Vec<Name> {
            NAMES
                .iter()
                .filter(|(_, addrs)| addrs.iter().any(|a| ip(a) == addr))
                .map(|(n, _)| name(n))
                .collect()
        }
        fn mapped(&self, wanted: &Name) -> Vec<IpAddr> {
            NAMES
                .iter()
                .filter(|(n, _)| name(n) == *wanted)
                .flat_map(|(_, addrs)| addrs.iter().map(|a| ip(a)))
                .collect()
        }
        fn resolve(&self, wanted: &Name, v6: bool) -> Vec<IpAddr> {
            self.mapped(wanted)
                .into_iter()
                .filter(|a| a.is_ipv6() == v6)
                .collect()
        }
    }

    /// The whole exchange: the first decision, and the second with the hello.
    fn verdict(set: &Set, opening: &Opening, hello: &Hello) -> Verdict {
        match decide(set, opening, None, &Model) {
            Verdict::NeedHello => {
                let second = decide(set, opening, Some(hello), &Model);
                assert_ne!(second, Verdict::NeedHello);
                second
            }
            first => first,
        }
    }

    fn tcp(addr: &str, port: u16) -> Opening {
        Opening {
            transport: Transport::Tcp,
            addr: ip(addr),
            port,
        }
    }

    fn run(text: &str, opening: Opening, hello: Hello) -> Result<(IpAddr, Option<String>), Why> {
        match verdict(&set(text), &opening, &hello) {
            Verdict::Open { to, name, .. } => Ok((to, name.map(|n| n.to_string()))),
            Verdict::Refuse(why) => Err(why),
            Verdict::NeedHello => unreachable!(),
        }
    }

    fn sni(text: &str) -> Hello {
        Hello::Name(name(text))
    }

    #[test]
    fn no_allowance_opens_nothing() {
        for addr in [
            "1.1.1.1",
            "10.255.255.1",
            "127.0.0.1",
            "192.168.1.10",
            "10.0.0.5",
        ] {
            assert!(run("", tcp(addr, 443), sni("a.ex.test")).is_err());
            assert!(run("in tcp 443 from public", tcp(addr, 443), sni("a.ex.test")).is_err());
        }
    }

    #[test]
    fn tls_to_public() {
        let set = "out tls to public:443";
        assert_eq!(
            run(set, tcp("1.1.1.1", 443), sni("x.test")),
            Ok((ip("1.1.1.1"), Some("x.test".into())))
        );
        assert_eq!(
            run(set, tcp("1.1.1.1", 443), Hello::NoName),
            Ok((ip("1.1.1.1"), None))
        );
        assert_eq!(
            run(set, tcp("1.1.1.1", 443), Hello::Absent),
            Err(Why::NoHello)
        );
        assert_eq!(
            run(set, tcp("1.1.1.1", 22), sni("x.test")),
            Err(Why::NoAllowance)
        );
        assert_eq!(
            run(set, tcp("10.0.0.5", 443), sni("x.test")),
            Err(Why::NotPublic)
        );
        assert_eq!(
            run(set, tcp("10.255.255.1", 443), sni("x.test")),
            Err(Why::HostAddress)
        );
        assert_eq!(
            run(set, tcp("fd00:7261::1", 443), sni("x.test")),
            Err(Why::HostAddress)
        );
        assert_eq!(
            run(set, tcp("192.168.1.10", 443), sni("x.test")),
            Err(Why::HostAddress)
        );
        assert_eq!(
            run(set, tcp("198.41.0.4", 443), sni("x.test")),
            Err(Why::HostAddress)
        );
        assert_eq!(
            run(set, tcp("127.0.0.1", 443), sni("x.test")),
            Err(Why::NeverAddress)
        );
        assert_eq!(
            run(set, tcp("::ffff:127.0.0.1", 443), sni("x.test")),
            Err(Why::NeverAddress)
        );
        assert_eq!(
            run(set, tcp("::ffff:1.1.1.1", 443), sni("x.test")),
            Ok((ip("1.1.1.1"), Some("x.test".into())))
        );
        let udp = Opening {
            transport: Transport::Udp,
            addr: ip("1.1.1.1"),
            port: 443,
        };
        assert_eq!(run(set, udp, Hello::NoName), Err(Why::NoAllowance));
    }

    #[test]
    fn tls_to_a_place_takes_any_server_name_or_none() {
        for (set, addr, to) in [
            ("out tls to public:8443", "1.1.1.1", "1.1.1.1"),
            ("out tls to 1.1.1.1:8443", "1.1.1.1", "1.1.1.1"),
            ("out tls to 10.0.0.0/8:8443", "10.0.0.5", "10.0.0.5"),
            ("out tls to host:8443", "10.255.255.1", "127.0.0.1"),
            ("out tls to host:8443", "fd00:7261::1", "::1"),
        ] {
            assert_eq!(
                run(set, tcp(addr, 8443), sni("x.test")),
                Ok((ip(to), Some("x.test".into()))),
                "{set}"
            );
            assert_eq!(
                run(set, tcp(addr, 8443), Hello::NoName),
                Ok((ip(to), None)),
                "{set}"
            );
            assert_eq!(
                run(set, tcp(addr, 8443), Hello::Absent),
                Err(Why::NoHello),
                "{set}"
            );
        }
    }

    #[test]
    fn never_addresses_pass_no_allowance() {
        let set =
            "out tcp to 0.0.0.0/0:1-65535; out tcp to [::]/0:1-65535; out tcp to host:1-65535";
        for addr in [
            "127.0.0.1",
            "127.9.9.9",
            "0.0.0.0",
            "0.1.2.3",
            "224.0.0.1",
            "255.255.255.255",
            "::1",
            "::",
            "ff02::1",
        ] {
            assert_eq!(
                run(set, tcp(addr, 80), Hello::Absent),
                Err(Why::NeverAddress),
                "{addr}"
            );
        }
        assert_eq!(
            run(set, tcp("10.0.0.5", 80), Hello::Absent),
            Ok((ip("10.0.0.5"), None))
        );
    }

    #[test]
    fn port_53_opens_under_no_allowance() {
        for text in [
            "out tcp to 8.8.8.8:1-65535",
            "out tcp to 8.8.8.8:53",
            "out tcp to public:53",
            "out tls to public:1-65535",
            "out tcp to host:1-65535",
            "out tcp to a.ex.test:53",
            "out udp to public:1-65535",
            "out udp to 8.8.8.8:53",
        ] {
            for addr in ["8.8.8.8", "1.1.1.1", "10.255.255.1", "fd00:7261::1"] {
                for transport in [Transport::Tcp, Transport::Udp] {
                    let opening = Opening {
                        transport,
                        addr: ip(addr),
                        port: 53,
                    };
                    assert_eq!(
                        run(text, opening, sni("a.ex.test")),
                        Err(Why::DnsPort),
                        "{text} {addr}"
                    );
                }
            }
        }
        // The port beside it opens, and the set still decides each lookup.
        assert_eq!(
            run(
                "out tcp to 8.8.8.8:1-65535",
                tcp("8.8.8.8", 54),
                Hello::Absent
            ),
            Ok((ip("8.8.8.8"), None))
        );
        assert_eq!(
            lookup(&set("out tcp to 8.8.8.8:1-65535"), &name("a.ex.test")),
            Lookup::Refuse
        );
    }

    #[test]
    fn no_prefix_matches_an_ipv6_address_that_holds_an_ipv4_address() {
        // Behind NAT64, `64:ff9b::a00:5` is 10.0.0.5. `::ffff:0:a00:5` is the
        // same address in the form of SIIT.
        for wide in [
            "out tcp to [64:ff9b::]/95:22",
            "out tcp to [64:ff9b::]/64:22",
            "out tcp to [::]/0:22",
            "out tcp to [::ffff:0:0:0]/95:22",
            "out tcp to public:22",
            "out tls to [::]/0:22",
        ] {
            for addr in [
                "64:ff9b::a00:5",
                "64:ff9b:1::a00:5",
                "::ffff:0:10.0.0.5",
                "2002:a00:5::1",
                "2001::a00:5",
            ] {
                let got = run(wide, tcp(addr, 22), Hello::NoName);
                assert!(
                    matches!(got, Err(Why::NoAllowance | Why::NotPublic)),
                    "{wide} {addr}: {got:?}"
                );
                assert!(!keeps(&set(wide), ip(addr), &Model), "{wide} keeps {addr}");
            }
        }
        // The address beside the range still passes its prefix.
        assert_eq!(
            run(
                "out tcp to [64:ff9b::]/95:22",
                tcp("64:ff9b::1:a00:5", 22),
                Hello::Absent
            ),
            Ok((ip("64:ff9b::1:a00:5"), None))
        );
        // The old site-local range and the range of documentation are not public.
        for addr in ["fec0::2", "2001:db8::7", "203.0.113.9"] {
            assert_eq!(
                run("out tcp to public:22", tcp(addr, 22), Hello::Absent),
                Err(Why::NotPublic),
                "{addr}"
            );
        }
        let peers = set("in tcp 25 from [::]/0");
        assert_eq!(
            admit(&peers, Transport::Tcp, 25, ip("2606:4700::1"), &Model),
            Some(0)
        );
        assert_eq!(
            admit(&peers, Transport::Tcp, 25, ip("64:ff9b::a00:5"), &Model),
            None
        );
    }

    #[test]
    fn only_host_leads_to_the_host() {
        assert_eq!(
            run("out tcp to host:22", tcp("10.255.255.1", 22), Hello::Absent),
            Ok((ip("127.0.0.1"), None))
        );
        assert_eq!(
            run("out tcp to host:22", tcp("fd00:7261::1", 22), Hello::Absent),
            Ok((ip("::1"), None))
        );
        assert_eq!(
            run("out tcp to host:22", tcp("10.255.255.1", 23), Hello::Absent),
            Err(Why::HostAddress)
        );
        // A prefix and `public` never match the address that stands for the host.
        for set in [
            "out tcp to 10.0.0.0/8:22",
            "out tcp to 10.255.255.1:22",
            "out tcp to 0.0.0.0/0:22",
            "out tcp to public:22",
            "out tcp to b.a.ex.test:22",
        ] {
            assert_eq!(
                run(set, tcp("10.255.255.1", 22), Hello::Absent),
                Err(Why::HostAddress),
                "{set}"
            );
        }
        // No text reaches an address that the host holds.
        for set in [
            "out tcp to 192.168.0.0/16:22",
            "out tcp to 192.168.1.10:22",
            "out tcp to 0.0.0.0/0:22",
            "out tcp to host:22",
            "out tcp to public:22",
        ] {
            assert_eq!(
                run(set, tcp("192.168.1.10", 22), Hello::Absent),
                Err(Why::HostAddress),
                "{set}"
            );
        }
        assert_eq!(
            run("out tcp to public:22", tcp("198.41.0.4", 22), Hello::Absent),
            Err(Why::HostAddress)
        );
    }

    #[test]
    fn tls_to_a_name_needs_that_name() {
        let set = "out tls to a.ex.test:443";
        let open = |addr: &str| Ok((ip(addr), Some("a.ex.test".to_string())));
        assert_eq!(
            run(set, tcp("1.1.1.1", 443), sni("a.ex.test")),
            open("1.1.1.1")
        );
        // The task's address is not one of the name: the connection goes to the name.
        assert_eq!(
            run(set, tcp("9.9.9.9", 443), sni("a.ex.test")),
            open("1.1.1.1")
        );
        assert_eq!(
            run(set, tcp("10.0.0.5", 443), sni("a.ex.test")),
            open("1.1.1.1")
        );
        assert_eq!(
            run(set, tcp("2606:4700::7", 443), sni("a.ex.test")),
            open("2606:4700::1111")
        );
        assert_eq!(
            run(set, tcp("1.1.1.1", 443), sni("c.test")),
            Err(Why::NameMismatch)
        );
        assert_eq!(
            run(set, tcp("1.1.1.1", 443), sni("b.a.ex.test")),
            Err(Why::NameMismatch)
        );
        assert_eq!(
            run(set, tcp("1.1.1.1", 443), Hello::NoName),
            Err(Why::NoName)
        );
        assert_eq!(
            run(set, tcp("1.1.1.1", 443), Hello::Absent),
            Err(Why::NoHello)
        );
        assert_eq!(
            run(set, tcp("1.1.1.1", 8443), sni("a.ex.test")),
            Err(Why::NoAllowance)
        );
        assert_eq!(
            run(set, tcp("10.255.255.1", 443), sni("a.ex.test")),
            Err(Why::HostAddress)
        );
        assert_eq!(
            run(set, tcp("127.0.0.1", 443), sni("a.ex.test")),
            Err(Why::NeverAddress)
        );
        // `tls` stands on any port.
        assert_eq!(
            run(
                "out tls to a.ex.test:8443",
                tcp("1.1.1.1", 8443),
                sni("a.ex.test")
            ),
            open("1.1.1.1")
        );
        // The name map holds an address of the host and a private one. Neither opens.
        let below = "out tls to *.a.ex.test:443";
        assert_eq!(
            run(below, tcp("198.41.0.4", 443), sni("b.a.ex.test")),
            Err(Why::HostAddress)
        );
        assert_eq!(
            run(below, tcp("10.0.0.5", 443), sni("b.a.ex.test")),
            Ok((ip("8.8.8.8"), Some("b.a.ex.test".into())))
        );
        assert_eq!(
            run(below, tcp("8.8.8.8", 443), sni("a.ex.test")),
            Err(Why::NameMismatch)
        );
        assert_eq!(
            run(below, tcp("2606:4700::7", 443), sni("b.a.ex.test")),
            Err(Why::NoAddress)
        );
        assert_eq!(
            run(
                "out tls to db.test:443",
                tcp("10.0.0.5", 443),
                sni("db.test")
            ),
            Err(Why::NoAddress)
        );
        // An allowance for the task's own address comes before one by name.
        let both = "out tls to a.ex.test:443; out tls to 9.9.9.9:443";
        assert_eq!(
            run(both, tcp("9.9.9.9", 443), sni("a.ex.test")),
            open("9.9.9.9")
        );
    }

    #[test]
    fn tcp_to_a_name_needs_the_name_map() {
        let set = "out tcp to a.ex.test:22; out tcp to *.a.ex.test:22";
        assert_eq!(
            run(set, tcp("1.1.1.1", 22), Hello::Absent),
            Ok((ip("1.1.1.1"), Some("a.ex.test".into())))
        );
        assert_eq!(
            run(set, tcp("8.8.8.8", 22), Hello::Absent),
            Ok((ip("8.8.8.8"), Some("b.a.ex.test".into())))
        );
        assert_eq!(
            run(set, tcp("9.9.9.9", 22), Hello::Absent),
            Err(Why::NoAllowance)
        );
        assert_eq!(
            run(set, tcp("198.41.0.4", 22), Hello::Absent),
            Err(Why::HostAddress)
        );
        // A private address of a name takes two allowances: the name permits
        // the lookup, and the prefix permits the opening.
        assert_eq!(
            run(set, tcp("10.0.0.5", 22), Hello::Absent),
            Err(Why::NoAllowance)
        );
        assert_eq!(
            run(
                "out tcp to db.test:5432",
                tcp("10.0.0.5", 5432),
                Hello::Absent
            ),
            Err(Why::NoAllowance)
        );
        assert_eq!(
            run(
                "out tcp to db.test:5432; out tcp to 10.0.0.0/8:5432",
                tcp("10.0.0.5", 5432),
                Hello::Absent
            ),
            Ok((ip("10.0.0.5"), None))
        );
    }

    #[test]
    fn lookups_by_the_rule() {
        let says = |text: &str, wanted: &str| lookup(&set(text), &name(wanted));
        // A task with no such allowance resolves nothing.
        assert_eq!(says("", "a.ex.test"), Lookup::Refuse);
        assert_eq!(
            says(
                "in tcp 80 from public; out tcp to 1.1.1.1:80; out tcp to 0.0.0.0/0:80; out tcp to host:80",
                "a.ex.test"
            ),
            Lookup::Refuse
        );
        // A name permits itself.
        assert_eq!(
            says("out tls to a.ex.test:443", "a.ex.test"),
            Lookup::Ask(0)
        );
        assert_eq!(
            says("out udp to a.ex.test:443", "a.ex.test"),
            Lookup::Ask(0)
        );
        assert_eq!(
            says("out tls to a.ex.test:443", "b.a.ex.test"),
            Lookup::Refuse
        );
        assert_eq!(says("out tls to a.ex.test:443", "ex.test"), Lookup::Refuse);
        // A `*.` name permits each name below it, and not the name itself.
        let below = "out tcp to host:1; out tcp to *.a.ex.test:22";
        assert_eq!(says(below, "b.a.ex.test"), Lookup::Ask(1));
        assert_eq!(says(below, "c.b.a.ex.test"), Lookup::Ask(1));
        assert_eq!(says(below, "a.ex.test"), Lookup::Refuse);
        assert_eq!(says(below, "xa.ex.test"), Lookup::Refuse);
        assert_eq!(says(below, "test"), Lookup::Refuse);
        // `public` permits each name.
        let public = "in tcp 80 from host; out tls to public:443";
        assert_eq!(says(public, "a.ex.test"), Lookup::Ask(1));
        assert_eq!(says(public, "localhost"), Lookup::Ask(1));
        // The name of the host needs a `host` allowance, and no other text gives it.
        assert_eq!(says(below, HOST_NAME), Lookup::Host(0));
        assert_eq!(says(public, HOST_NAME), Lookup::Refuse);
        assert_eq!(
            says("out tcp to *.sealab.internal:1", HOST_NAME),
            Lookup::Refuse
        );
        assert_eq!(says("in tcp 80 from host", HOST_NAME), Lookup::Refuse);
        // The old name has the same answers.
        assert_eq!(says(below, OLD_HOST_NAME), Lookup::Host(0));
        assert_eq!(says(public, OLD_HOST_NAME), Lookup::Refuse);
        assert_eq!(
            says("out tcp to *.rasta.internal:1", OLD_HOST_NAME),
            Lookup::Refuse
        );
        assert_eq!(says("in tcp 80 from host", OLD_HOST_NAME), Lookup::Refuse);
        assert!(maps_name(&set(below), &name("b.a.ex.test")));
        assert!(!maps_name(&set(public), &name("a.ex.test")));
    }

    #[test]
    fn an_answer_keeps_what_the_set_can_reach() {
        let names = set("out tls to a.ex.test:443");
        assert!(keeps(&names, ip("1.1.1.1"), &Model));
        assert!(keeps(&names, ip("2606:4700::1111"), &Model));
        for addr in ["10.0.0.5", "192.168.1.9", "127.0.0.1", "fd00::1", "::1"] {
            assert!(!keeps(&names, ip(addr), &Model), "{addr}");
        }
        let both = set("out tls to a.ex.test:443; out tcp to 10.0.0.0/8:5432");
        assert!(keeps(&both, ip("10.0.0.5"), &Model));
        assert!(!keeps(&both, ip("::ffff:10.0.0.5"), &Model));
        assert!(!keeps(&both, ip("192.168.1.9"), &Model));
        // A prefix after `from` holds no port of an opening.
        let peer = set("out tls to a.ex.test:443; in tcp 80 from 10.0.0.0/8");
        assert!(!keeps(&peer, ip("10.0.0.5"), &Model));
        // `host` permits no address by name.
        let host = set("out tls to a.ex.test:443; out tcp to host:5432");
        assert!(!keeps(&host, ip("10.255.255.1"), &Model));
    }

    #[test]
    fn ingress() {
        let set =
            set("in tcp 80 from 192.0.2.0/24; in udp 4433 from public; in tcp 22 from host; in tcp 25 from 0.0.0.0/0");
        let admit = |transport, port, peer: &str| admit(&set, transport, port, ip(peer), &Model);
        assert_eq!(admit(Transport::Tcp, 80, "192.0.2.9"), Some(0));
        assert_eq!(admit(Transport::Tcp, 8080, "192.0.2.9"), None);
        assert_eq!(admit(Transport::Tcp, 80, "192.0.3.9"), None);
        assert_eq!(admit(Transport::Udp, 80, "192.0.2.9"), None);
        assert_eq!(admit(Transport::Udp, 4433, "2606:4700::1"), Some(1));
        assert_eq!(admit(Transport::Tcp, 4433, "2606:4700::1"), None);
        // `public` admits no private peer, and no peer that runs on the host.
        assert_eq!(admit(Transport::Udp, 4433, "10.0.0.5"), None);
        assert_eq!(admit(Transport::Udp, 4433, "2606:4700::99"), None);
        // `host` is a peer that runs on the host, from any address of the host.
        assert_eq!(admit(Transport::Tcp, 22, "127.0.0.1"), Some(2));
        assert_eq!(admit(Transport::Tcp, 22, "::1"), Some(2));
        assert_eq!(admit(Transport::Tcp, 22, "192.168.1.10"), Some(2));
        assert_eq!(admit(Transport::Tcp, 22, "192.0.2.9"), None);
        // A prefix admits no address of the host, and not the unspecified address.
        assert_eq!(admit(Transport::Tcp, 25, "10.0.0.5"), Some(3));
        assert_eq!(admit(Transport::Tcp, 25, "192.168.1.10"), None);
        assert_eq!(admit(Transport::Tcp, 25, "127.0.0.1"), None);
        assert_eq!(admit(Transport::Tcp, 25, "0.0.0.0"), None);
    }

    /// When A is within B, each opening and each lookup that A permits, B permits.
    ///
    /// An opening is the address that the opener connects to. A `tls` allowance
    /// to a name can send a connection to another address than the task's, so
    /// the question to B is the same connection to the address that A reached.
    #[test]
    fn within_is_sound_over_a_small_universe() {
        const POOL: &[&str] = &[
            "out tls to public:443",
            "out tls to a.ex.test:443",
            "out tls to c.test:443",
            "out tls to db.test:443",
            "out tls to *.ex.test:443",
            "out tls to *.a.ex.test:1-443",
            "out tls to public:1-65535",
            "out tls to 1.1.1.1:443",
            "out tls to 10.0.0.0/8:443",
            "out tls to host:443",
            "out tcp to public:443",
            "out tcp to public:22-443",
            "out tcp to a.ex.test:22",
            "out tcp to a.ex.test:443",
            "out tcp to *.ex.test:1-65535",
            "out tcp to *.a.ex.test:443",
            "out tcp to c.test:443",
            "out tcp to db.test:22",
            "out tcp to 1.0.0.0/8:22",
            "out tcp to 1.1.1.1:22",
            "out tcp to 10.0.0.0/8:1-65535",
            "out tcp to 10.0.0.5:22",
            "out tcp to 192.168.1.10:22",
            "out tcp to 0.0.0.0/0:443",
            "out tcp to [2606:4700::]/32:443",
            "out tcp to [::]/0:22",
            "out tcp to [64:ff9b::]/95:22",
            "out tcp to host:22",
            "out tcp to host:1-65535",
            "out udp to public:443",
            "out tcp to 8.8.8.8:53",
            "out udp to 1.1.1.1:1-65535",
            "out udp to a.ex.test:443",
            "out udp to host:22",
            "in tcp 443 from public",
            "in tcp 443 from host",
            "in tcp 443 from 1.0.0.0/8",
            "in tcp 443 from 1.1.1.1",
            "in tcp 22 from 1.1.1.1",
            "in tcp 443 from 0.0.0.0/0",
            "in udp 443 from 10.0.0.0/8",
            "in udp 443 from public",
        ];
        const ADDRS: &[&str] = &[
            "1.1.1.1",
            "8.8.8.8",
            "9.9.9.9",
            "10.0.0.5",
            "192.168.1.10",
            "198.41.0.4",
            "10.255.255.1",
            "fd00:7261::1",
            "127.0.0.1",
            "0.0.0.0",
            "2606:4700::1111",
            "2606:4700::99",
            "2001:db8::7",
            "64:ff9b::a00:5",
            "::ffff:0:10.0.0.5",
            "fec0::2",
            "::1",
        ];
        const PORTS: &[u16] = &[22, 23, 53, 443, 444];
        const LOOKED_UP: &[&str] = &[
            "a.ex.test",
            "b.a.ex.test",
            "c.b.a.ex.test",
            "ex.test",
            "test",
            "c.test",
            "db.test",
            "x.test",
            "rasta.internal",
            "sealab.internal",
            HOST_NAME,
            OLD_HOST_NAME,
        ];
        let hellos = [
            sni("a.ex.test"),
            sni("b.a.ex.test"),
            sni("c.test"),
            sni("db.test"),
            sni("x.test"),
            Hello::NoName,
            Hello::Absent,
        ];
        let pool: Vec<Set> = POOL.iter().map(|text| set(text)).collect();
        let mut sets = pool.clone();
        for (i, a) in pool.iter().enumerate() {
            for b in &pool[i + 1..] {
                sets.push(Set([a.0.clone(), b.0.clone()].concat()));
            }
        }
        let (mut pairs, mut opened, mut refused) = (0u32, 0u32, 0u32);
        let (mut asked, mut admitted) = (0u32, 0u32);
        let mut check = |a: &Set, b: &Set| {
            if !a.within(b) {
                return;
            }
            pairs += 1;
            for wanted in LOOKED_UP {
                let wanted = name(wanted);
                match (lookup(a, &wanted), lookup(b, &wanted)) {
                    (Lookup::Refuse, _) => {}
                    (Lookup::Ask(_), Lookup::Ask(_)) | (Lookup::Host(_), Lookup::Host(_)) => {
                        asked += 1
                    }
                    (of_a, of_b) => panic!("{a} gives {of_a:?} for {wanted}; {b} gives {of_b:?}"),
                }
            }
            for addr in ADDRS {
                assert!(
                    !keeps(a, ip(addr), &Model) || keeps(b, ip(addr), &Model),
                    "{a} keeps {addr} in an answer, and {b} does not"
                );
            }
            for transport in [Transport::Tcp, Transport::Udp] {
                for addr in ADDRS {
                    for port in PORTS {
                        let opening = Opening {
                            transport,
                            addr: ip(addr),
                            port: *port,
                        };
                        if admit(a, transport, *port, ip(addr), &Model).is_some() {
                            admitted += 1;
                            assert!(
                                admit(b, transport, *port, ip(addr), &Model).is_some(),
                                "{a} admits {opening:?}, and {b} does not"
                            );
                        }
                        for hello in &hellos {
                            let Verdict::Open { to, .. } = verdict(a, &opening, hello) else {
                                refused += 1;
                                continue;
                            };
                            opened += 1;
                            let host = opening.addr == IpAddr::V4(HOST_V4)
                                || opening.addr == IpAddr::V6(HOST_V6);
                            let again = Opening {
                                addr: if host { opening.addr } else { to },
                                ..opening
                            };
                            match verdict(b, &again, hello) {
                                Verdict::Open { to: also, .. } if also == to => {}
                                other => panic!(
                                    "{a} opens {opening:?} {hello:?} to {to}; {b} gives {other:?}"
                                ),
                            }
                        }
                    }
                }
            }
        };
        for a in &pool {
            for b in &sets {
                check(a, b);
            }
        }
        for a in &sets[pool.len()..] {
            for b in &pool {
                check(a, b);
            }
        }
        // The test is not empty: many pairs are within, and many openings open.
        assert!(pairs > 500, "{pairs}");
        assert!(opened > 10_000 && refused > 10_000, "{opened} {refused}");
        assert!(asked > 500 && admitted > 500, "{asked} {admitted}");
    }
}
