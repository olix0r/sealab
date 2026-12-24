//! The decision: one function over the set, for each opening of a task.

#![forbid(unsafe_code)]

use crate::allow::{is_public, Allowance, Dest, Proto, Set, Source};
use crate::name::Name;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};

/// The addresses that stand for the host in the island. No interface holds them.
pub const HOST_V4: Ipv4Addr = Ipv4Addr::new(10, 255, 255, 1);
pub const HOST_V6: Ipv6Addr = Ipv6Addr::new(0xfd00, 0x7261, 0, 0, 0, 0, 0, 1);

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Transport {
    Tcp,
    /// No piece asks for UDP in this slice. The decision holds it, so that
    /// `within` has one meaning for the whole grammar.
    #[allow(dead_code)]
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
    NoAddress,
    NameMismatch,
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
            Why::NoAddress => "no-address",
            Why::NameMismatch => "name-mismatch",
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Verdict {
    /// An allowance can pass this opening, and it needs the ClientHello first.
    NeedHello,
    /// Connect to `to`. `rule` is the place of the allowance in the set.
    Open {
        to: IpAddr,
        rule: usize,
        tls: bool,
        name: Option<Name>,
    },
    Refuse(Why),
}

/// What the decision knows beyond the set.
pub trait World {
    /// True when the host holds this address at this moment.
    fn host_holds(&self, addr: IpAddr) -> bool;
    /// The names for which the record of names holds this address.
    fn names_of(&self, addr: IpAddr) -> Vec<Name>;
    /// The addresses that the record of names holds for this name.
    fn recorded(&self, name: &Name) -> Vec<IpAddr>;
    /// A fresh answer of the resolver, in one family.
    fn resolve(&self, name: &Name, v6: bool) -> Vec<IpAddr>;
}

/// The address without the form `::ffff:a.b.c.d`, which the kernel routes as IPv4.
pub fn plain(addr: IpAddr) -> IpAddr {
    addr.to_canonical()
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
    /// The stand-in of the host. The opener connects to this loopback address.
    Host(IpAddr),
    /// An address that the host holds.
    Held,
    Other,
}

/// Decides one opening. `hello` is `None` until the gate has read the first bytes.
///
/// An allowance that passes the task's own address comes first. Only when none
/// does, a `tls` allowance by name sends the connection to an address of that name.
pub fn decide(set: &Set, opening: &Opening, hello: Option<&Hello>, world: &dyn World) -> Verdict {
    let addr = plain(opening.addr);
    let good = |a: &IpAddr| is_public(*a) && !never(*a) && !world.host_holds(*a);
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
    } else if world.host_holds(addr) {
        (Class::Held, Why::HostAddress)
    } else {
        (Class::Other, Why::NoAllowance)
    };
    let mut need_hello = false;
    let mut by_name: Option<(usize, &Name)> = None;
    let mut names_of_addr: Option<Vec<Name>> = None;

    for (rule, allowance) in set.0.iter().enumerate() {
        for out in allowance.outs() {
            let proto_fits = match opening.transport {
                Transport::Udp => out.proto == Proto::Udp,
                Transport::Tcp => out.proto != Proto::Udp,
            };
            if !proto_fits || !out.ports.contains(opening.port) {
                continue;
            }
            // `Some(to)` is a fixed address. `None` is a destination by name.
            let to = match (&class, &out.dest) {
                (Class::Host(loopback), Dest::Host(None)) => Some(*loopback),
                (Class::Held, Dest::Host(Some(stated))) if plain(*stated) == addr => Some(addr),
                (Class::Other, Dest::Public) if is_public(addr) => Some(addr),
                (Class::Other, Dest::Public) => {
                    why = why.max(Why::NotPublic);
                    continue;
                }
                (Class::Other, Dest::Prefix(prefix)) if prefix.contains(addr) => Some(addr),
                (Class::Other, Dest::Name(_) | Dest::Wild(_)) => None,
                _ => continue,
            };
            if out.proto != Proto::Tls {
                if let Some(to) = to {
                    return Verdict::Open {
                        to,
                        rule,
                        tls: false,
                        name: None,
                    };
                }
                if good(&addr) {
                    let names = names_of_addr.get_or_insert_with(|| world.names_of(addr));
                    if let Some(name) = names.iter().find(|name| out.dest.names(name)) {
                        return Verdict::Open {
                            to: addr,
                            rule,
                            tls: false,
                            name: Some(name.clone()),
                        };
                    }
                }
                continue;
            }
            let found = match hello {
                None => {
                    need_hello = true;
                    continue;
                }
                Some(Hello::Absent) => {
                    why = why.max(Why::NoHello);
                    continue;
                }
                Some(Hello::NoName) => None,
                Some(Hello::Name(name)) => Some(name),
            };
            if let Some(to) = to {
                return Verdict::Open {
                    to,
                    rule,
                    tls: true,
                    name: found.cloned(),
                };
            }
            let Some(name) = found else {
                why = why.max(Why::NoName);
                continue;
            };
            if !out.dest.names(name) {
                why = why.max(Why::NameMismatch);
                continue;
            }
            if good(&addr) && world.recorded(name).contains(&addr) {
                return Verdict::Open {
                    to: addr,
                    rule,
                    tls: true,
                    name: Some(name.clone()),
                };
            }
            by_name = by_name.or(Some((rule, name)));
        }
    }
    if need_hello {
        return Verdict::NeedHello;
    }
    if let Some((rule, name)) = by_name {
        let same_family = |a: &IpAddr| a.is_ipv6() == addr.is_ipv6();
        let known = world
            .recorded(name)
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
                rule,
                tls: true,
                name: Some(name.clone()),
            },
            None => Verdict::Refuse(Why::NoAddress),
        };
    }
    Verdict::Refuse(why)
}

/// The place of the first allowance that needs this name from DNS.
pub fn needs_name(set: &Set, name: &Name) -> Option<usize> {
    set.0.iter().position(|allowance| {
        allowance
            .outs()
            .iter()
            .any(|out| out.dest == Dest::Public || out.dest.names(name))
    })
}

/// True when an allowance states a destination by name, so the record of names has a reader.
pub fn records_name(set: &Set, name: &Name) -> bool {
    set.0
        .iter()
        .any(|allowance| allowance.outs().iter().any(|out| out.dest.names(name)))
}

/// The place of the `in` allowance that admits this peer at this port of the host.
/// No piece accepts in this slice: the tests of `within` call this.
#[allow(dead_code)]
pub fn admit(set: &Set, transport: Transport, host_port: u16, peer: IpAddr) -> Option<usize> {
    let peer = plain(peer);
    set.0.iter().position(|allowance| match allowance {
        Allowance::In {
            proto,
            port,
            at,
            from,
        } => {
            let proto_fits = match transport {
                Transport::Tcp => *proto == Proto::Tcp,
                Transport::Udp => *proto == Proto::Udp,
            };
            proto_fits
                && at.unwrap_or(*port) == host_port
                && match from {
                    Source::Any => true,
                    Source::Host => peer.is_loopback(),
                    Source::Prefix(prefix) => prefix.contains(peer),
                }
        }
        _ => false,
    })
}

#[cfg(test)]
pub mod tests {
    use super::*;

    /// A fixed world: two addresses of the host, and three names.
    pub struct Model;

    fn ip(text: &str) -> IpAddr {
        text.parse().unwrap()
    }

    fn name(text: &str) -> Name {
        Name::parse(text).unwrap()
    }

    const NAMES: &[(&str, &[&str])] = &[
        ("a.example", &["1.1.1.1", "2606:4700::1111"]),
        // One address that the host holds, and one that is not public: the
        // decision trusts no record.
        ("b.a.example", &["8.8.8.8", "198.41.0.4", "10.0.0.5"]),
        ("c.test", &["9.9.9.9"]),
    ];
    const HELD: &[&str] = &["192.168.1.10", "198.41.0.4", "2606:4700::99"];

    impl World for Model {
        fn host_holds(&self, addr: IpAddr) -> bool {
            HELD.iter().any(|held| ip(held) == addr)
        }
        fn names_of(&self, addr: IpAddr) -> Vec<Name> {
            NAMES
                .iter()
                .filter(|(_, addrs)| addrs.iter().any(|a| ip(a) == addr))
                .map(|(n, _)| name(n))
                .collect()
        }
        fn recorded(&self, wanted: &Name) -> Vec<IpAddr> {
            NAMES
                .iter()
                .filter(|(n, _)| name(n) == *wanted)
                .flat_map(|(_, addrs)| addrs.iter().map(|a| ip(a)))
                .collect()
        }
        fn resolve(&self, wanted: &Name, v6: bool) -> Vec<IpAddr> {
            self.recorded(wanted)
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

    fn run(set: &str, opening: Opening, hello: Hello) -> Result<(IpAddr, Option<String>), Why> {
        match verdict(&Set::parse(set).unwrap(), &opening, &hello) {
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
            assert!(run("", tcp(addr, 443), sni("a.example")).is_err());
            assert!(run("in tcp 443", tcp(addr, 443), sni("a.example")).is_err());
        }
    }

    #[test]
    fn https_to_public() {
        let set = "out https";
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
    fn never_addresses_pass_no_allowance() {
        let set = "out tcp to 0.0.0.0/0:*; out tcp to ::/0:*; out tcp to host:*; out tcp to host@127.0.0.1:*";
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
        assert_eq!(
            run("out tcp to host:22", tcp("192.168.1.10", 22), Hello::Absent),
            Err(Why::HostAddress)
        );
        assert_eq!(
            run(
                "out tls to host:443",
                tcp("10.255.255.1", 443),
                Hello::Absent
            ),
            Err(Why::NoHello)
        );
        assert_eq!(
            run(
                "out tls to host:443",
                tcp("10.255.255.1", 443),
                Hello::NoName
            ),
            Ok((ip("127.0.0.1"), None))
        );
        for set in [
            "out tcp to 10.0.0.0/8:22",
            "out tcp to 0.0.0.0/0:22",
            "out tcp to public:22",
            "out tcp to host@192.168.1.10:22",
        ] {
            assert_eq!(
                run(set, tcp("10.255.255.1", 22), Hello::Absent),
                Err(Why::HostAddress),
                "{set}"
            );
        }
        let held = "out tcp to host@192.168.1.10:22";
        assert_eq!(
            run(held, tcp("192.168.1.10", 22), Hello::Absent),
            Ok((ip("192.168.1.10"), None))
        );
        for set in [
            "out tcp to 192.168.0.0/16:22",
            "out tcp to host:22",
            "out tcp to host@192.168.1.11:22",
        ] {
            assert_eq!(
                run(set, tcp("192.168.1.10", 22), Hello::Absent),
                Err(Why::HostAddress),
                "{set}"
            );
        }
        // An address that the host does not hold is no address of the host.
        assert!(run(
            "out tcp to host@192.168.1.11:22",
            tcp("192.168.1.11", 22),
            Hello::Absent
        )
        .is_err());
    }

    #[test]
    fn tls_by_name() {
        let set = "out https to a.example";
        let open = |addr: &str| Ok((ip(addr), Some("a.example".to_string())));
        assert_eq!(
            run(set, tcp("1.1.1.1", 443), sni("a.example")),
            open("1.1.1.1")
        );
        // The task's address is not one of the name: the connection goes to the name.
        assert_eq!(
            run(set, tcp("9.9.9.9", 443), sni("a.example")),
            open("1.1.1.1")
        );
        assert_eq!(
            run(set, tcp("10.0.0.5", 443), sni("a.example")),
            open("1.1.1.1")
        );
        assert_eq!(
            run(set, tcp("2606:4700::7", 443), sni("a.example")),
            open("2606:4700::1111")
        );
        assert_eq!(
            run(set, tcp("1.1.1.1", 443), sni("c.test")),
            Err(Why::NameMismatch)
        );
        assert_eq!(
            run(set, tcp("1.1.1.1", 443), sni("b.a.example")),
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
            run(set, tcp("10.255.255.1", 443), sni("a.example")),
            Err(Why::HostAddress)
        );
        assert_eq!(
            run(set, tcp("127.0.0.1", 443), sni("a.example")),
            Err(Why::NeverAddress)
        );
        // The record holds an address of the host and a private one. Neither opens.
        let wild = "out tls to *.a.example:443";
        assert_eq!(
            run(wild, tcp("198.41.0.4", 443), sni("b.a.example")),
            Err(Why::HostAddress)
        );
        assert_eq!(
            run(wild, tcp("10.0.0.5", 443), sni("b.a.example")),
            Ok((ip("8.8.8.8"), Some("b.a.example".into())))
        );
        assert_eq!(
            run(wild, tcp("8.8.8.8", 443), sni("a.example")),
            Err(Why::NameMismatch)
        );
        assert_eq!(
            run(wild, tcp("2606:4700::7", 443), sni("b.a.example")),
            Err(Why::NoAddress)
        );
        // An allowance for the task's own address comes before one by name.
        let both = "out https to a.example; out tls to 9.9.9.9:443";
        assert_eq!(
            run(both, tcp("9.9.9.9", 443), sni("a.example")),
            open("9.9.9.9")
        );
    }

    #[test]
    fn tcp_by_name_needs_the_record() {
        let set = "out tcp to a.example:22; out tcp to *.a.example:22";
        assert_eq!(
            run(set, tcp("1.1.1.1", 22), Hello::Absent),
            Ok((ip("1.1.1.1"), Some("a.example".into())))
        );
        assert_eq!(
            run(set, tcp("8.8.8.8", 22), Hello::Absent),
            Ok((ip("8.8.8.8"), Some("b.a.example".into())))
        );
        assert_eq!(
            run(set, tcp("9.9.9.9", 22), Hello::Absent),
            Err(Why::NoAllowance)
        );
        assert_eq!(
            run(set, tcp("10.0.0.5", 22), Hello::Absent),
            Err(Why::NoAllowance)
        );
        assert_eq!(
            run(set, tcp("198.41.0.4", 22), Hello::Absent),
            Err(Why::HostAddress)
        );
    }

    #[test]
    fn names_that_the_set_needs() {
        let set = |t| Set::parse(t).unwrap();
        assert_eq!(needs_name(&set(""), &name("a.example")), None);
        assert_eq!(
            needs_name(
                &set("in tcp 80; out tcp to 1.1.1.1:80; out tcp to host:80"),
                &name("a.example")
            ),
            None
        );
        assert_eq!(
            needs_name(&set("in tcp 80; out https"), &name("a.example")),
            Some(1)
        );
        assert_eq!(
            needs_name(&set("out https to a.example"), &name("a.example")),
            Some(0)
        );
        assert_eq!(
            needs_name(&set("out https to a.example"), &name("b.a.example")),
            None
        );
        assert_eq!(
            needs_name(&set("out tcp to *.a.example:22"), &name("b.a.example")),
            Some(0)
        );
        assert!(!records_name(&set("out https"), &name("a.example")));
        assert!(records_name(
            &set("out https to a.example"),
            &name("a.example")
        ));
    }

    #[test]
    fn ingress() {
        let set =
            Set::parse("in tcp 8080 at 80 from 192.0.2.0/24; in udp 4433; in tcp 22 from host")
                .unwrap();
        assert_eq!(admit(&set, Transport::Tcp, 80, ip("192.0.2.9")), Some(0));
        assert_eq!(admit(&set, Transport::Tcp, 8080, ip("192.0.2.9")), None);
        assert_eq!(admit(&set, Transport::Tcp, 80, ip("192.0.3.9")), None);
        assert_eq!(
            admit(&set, Transport::Udp, 4433, ip("2606:4700::1")),
            Some(1)
        );
        assert_eq!(admit(&set, Transport::Tcp, 4433, ip("2606:4700::1")), None);
        assert_eq!(admit(&set, Transport::Tcp, 22, ip("127.0.0.1")), Some(2));
        assert_eq!(admit(&set, Transport::Tcp, 22, ip("192.0.2.9")), None);
    }

    /// When A is within B, each opening that A permits, B permits.
    ///
    /// An opening is the address that the opener connects to. A `tls` allowance by
    /// name can send a connection to another address than the task's, so the
    /// question to B is the same connection to the address that A reached.
    #[test]
    fn within_is_sound_over_a_small_universe() {
        const POOL: &[&str] = &[
            "out https",
            "out https to a.example",
            "out https to a.example,c.test",
            "out tls to *.example:443",
            "out tls to *.a.example:1-443",
            "out tls to public:*",
            "out tls to 1.1.1.1:443",
            "out tls to host:443",
            "out tcp to public:443",
            "out tcp to public:22-443",
            "out tcp to a.example:22",
            "out tcp to *.example:*",
            "out tcp to c.test:443",
            "out tcp to 1.0.0.0/8:22",
            "out tcp to 1.1.1.1:22",
            "out tcp to 10.0.0.0/8:*",
            "out tcp to 0.0.0.0/0:443",
            "out tcp to 2606:4700::/32:443",
            "out tcp to ::/0:22",
            "out tcp to host:22",
            "out tcp to host:*",
            "out tcp to host@192.168.1.10:22",
            "out tcp to host@198.41.0.4:*",
            "out udp to public:443",
            "out udp to 1.1.1.1:*",
            "out udp to a.example:443",
            "out udp to host:22",
            "in tcp 443",
            "in tcp 443 from host",
            "in tcp 443 from 1.0.0.0/8",
            "in tcp 22 at 443 from 1.1.1.1",
            "in udp 443 from 10.0.0.0/8",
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
            "2606:4700::1111",
            "2606:4700::99",
            "2001:db8::7",
            "::1",
        ];
        const PORTS: &[u16] = &[22, 23, 443, 444];
        let hellos = [
            sni("a.example"),
            sni("b.a.example"),
            sni("c.test"),
            sni("x.test"),
            Hello::NoName,
            Hello::Absent,
        ];
        let pool: Vec<Set> = POOL.iter().map(|text| Set::parse(text).unwrap()).collect();
        let mut sets = pool.clone();
        for (i, a) in pool.iter().enumerate() {
            for b in &pool[i + 1..] {
                sets.push(Set([a.0.clone(), b.0.clone()].concat()));
            }
        }
        let (mut pairs, mut opened, mut refused) = (0u32, 0u32, 0u32);
        let mut check = |a: &Set, b: &Set| {
            if !a.within(b) {
                return;
            }
            pairs += 1;
            for transport in [Transport::Tcp, Transport::Udp] {
                for addr in ADDRS {
                    for port in PORTS {
                        let opening = Opening {
                            transport,
                            addr: ip(addr),
                            port: *port,
                        };
                        assert!(
                            admit(a, transport, *port, ip(addr)).is_none()
                                || admit(b, transport, *port, ip(addr)).is_some(),
                            "{a:?} admits {opening:?}, and {b:?} does not"
                        );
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
                                other => panic!("{a:?} opens {opening:?} {hello:?} to {to}; {b:?} gives {other:?}"),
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
    }
}
