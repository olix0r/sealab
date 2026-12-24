//! The allowances of RFC 0002: parse, canonical print, union and `within`.

#![forbid(unsafe_code)]

use crate::name::Name;
use std::fmt;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr};

/// A block of addresses. `bits` holds the address at the low end of the word.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct Prefix {
    bits: u128,
    len: u8,
    v6: bool,
}

fn bits_of(addr: IpAddr) -> (u128, bool) {
    match addr {
        IpAddr::V4(a) => (u32::from(a) as u128, false),
        IpAddr::V6(a) => (u128::from(a), true),
    }
}

impl Prefix {
    const fn v4(a: u8, b: u8, c: u8, d: u8, len: u8) -> Prefix {
        Prefix {
            bits: u32::from_be_bytes([a, b, c, d]) as u128,
            len,
            v6: false,
        }
    }

    const fn v6(first: u16, second: u16, third: u16, len: u8) -> Prefix {
        Prefix {
            bits: (first as u128) << 112 | (second as u128) << 96 | (third as u128) << 80,
            len,
            v6: true,
        }
    }

    fn width(&self) -> u8 {
        if self.v6 {
            128
        } else {
            32
        }
    }

    /// The count of bits below the prefix.
    fn free(&self) -> u32 {
        (self.width() - self.len) as u32
    }

    fn head(&self, bits: u128, free: u32) -> u128 {
        bits.checked_shr(free).unwrap_or(0)
    }

    pub fn of(addr: IpAddr) -> Prefix {
        let (bits, v6) = bits_of(addr);
        Prefix {
            bits,
            len: if v6 { 128 } else { 32 },
            v6,
        }
    }

    pub fn parse(text: &str) -> Result<Prefix, &'static str> {
        let (addr, len) = match text.split_once('/') {
            Some((addr, len)) => (addr, Some(len)),
            None => (text, None),
        };
        let addr: IpAddr = addr.parse().map_err(|_| "this is no address")?;
        let mut prefix = Prefix::of(addr);
        if let Some(len) = len {
            if len.is_empty() || len.len() > 3 || !len.bytes().all(|b| b.is_ascii_digit()) {
                return Err("this is no length of a prefix");
            }
            let len: u8 = len.parse().map_err(|_| "this is no length of a prefix")?;
            if len > prefix.width() {
                return Err("the length is longer than the address");
            }
            prefix.len = len;
            let free = prefix.free();
            if prefix
                .head(prefix.bits, free)
                .checked_shl(free)
                .unwrap_or(0)
                != prefix.bits
            {
                return Err("the address has bits beyond the length");
            }
        }
        Ok(prefix)
    }

    pub fn contains(&self, addr: IpAddr) -> bool {
        let (bits, v6) = bits_of(addr);
        v6 == self.v6 && self.head(bits, self.free()) == self.head(self.bits, self.free())
    }

    /// True when each address of this prefix is an address of `of`.
    pub fn within(&self, of: &Prefix) -> bool {
        self.v6 == of.v6
            && self.len >= of.len
            && self.head(self.bits, of.free()) == of.head(of.bits, of.free())
    }

    /// True when the two prefixes share an address.
    pub fn meets(&self, other: &Prefix) -> bool {
        self.within(other) || other.within(self)
    }
}

impl fmt::Display for Prefix {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        if self.v6 {
            write!(f, "{}", Ipv6Addr::from(self.bits))?;
        } else {
            write!(f, "{}", Ipv4Addr::from(self.bits as u32))?;
        }
        if self.len != self.width() {
            write!(f, "/{}", self.len)?;
        }
        Ok(())
    }
}

/// The fixed table of RFC 0002: an address in none of these ranges is `public`.
pub const NOT_PUBLIC: &[Prefix] = &[
    // RFC 791, section 3.2: "this network".
    Prefix::v4(0, 0, 0, 0, 8),
    // RFC 1918: private.
    Prefix::v4(10, 0, 0, 0, 8),
    // RFC 6598: shared address space of a carrier's NAT.
    Prefix::v4(100, 64, 0, 0, 10),
    // RFC 1122, section 3.2.1.3: loopback.
    Prefix::v4(127, 0, 0, 0, 8),
    // RFC 3927: link-local.
    Prefix::v4(169, 254, 0, 0, 16),
    // RFC 1918: private.
    Prefix::v4(172, 16, 0, 0, 12),
    // RFC 6890: IETF protocol assignments.
    Prefix::v4(192, 0, 0, 0, 24),
    // RFC 5737: documentation, TEST-NET-1.
    Prefix::v4(192, 0, 2, 0, 24),
    // RFC 7526: the former anycast of 6to4 relays.
    Prefix::v4(192, 88, 99, 0, 24),
    // RFC 1918: private.
    Prefix::v4(192, 168, 0, 0, 16),
    // RFC 2544: benchmarks.
    Prefix::v4(198, 18, 0, 0, 15),
    // RFC 5737: documentation, TEST-NET-2.
    Prefix::v4(198, 51, 100, 0, 24),
    // RFC 5737: documentation, TEST-NET-3.
    Prefix::v4(203, 0, 113, 0, 24),
    // RFC 5771: multicast.
    Prefix::v4(224, 0, 0, 0, 4),
    // RFC 1112, section 4: reserved; RFC 919: the limited broadcast address.
    Prefix::v4(240, 0, 0, 0, 4),
    // The IANA IPv6 address space: 2000::/3 alone is global unicast. The three ranges
    // below are the rest. They hold ::, ::1, the forms ::a.b.c.d and ::ffff:a.b.c.d
    // (RFC 4291), 64:ff9b::/96 (RFC 6052), 64:ff9b:1::/48 (RFC 8215), 100::/64
    // (RFC 6666), 5f00::/16 (RFC 9602), fc00::/7 (RFC 4193), fe80::/10 (RFC 4291),
    // fec0::/10 (RFC 3879) and ff00::/8 (RFC 4291).
    Prefix::v6(0x0000, 0, 0, 3),
    Prefix::v6(0x4000, 0, 0, 2),
    Prefix::v6(0x8000, 0, 0, 1),
    // RFC 2928: IETF protocol assignments. It holds Teredo, 2001::/32 (RFC 4380),
    // which carries an IPv4 address.
    Prefix::v6(0x2001, 0, 0, 23),
    // RFC 3849: documentation.
    Prefix::v6(0x2001, 0x0db8, 0, 32),
    // RFC 3056: 6to4, which carries an IPv4 address.
    Prefix::v6(0x2002, 0, 0, 16),
    // RFC 9637: documentation.
    Prefix::v6(0x3fff, 0, 0, 20),
];

/// True when `addr` is in no range of the table.
pub fn is_public(addr: IpAddr) -> bool {
    !NOT_PUBLIC.iter().any(|range| range.contains(addr))
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum Proto {
    Tcp,
    Udp,
    Tls,
}

impl Proto {
    fn text(self) -> &'static str {
        match self {
            Proto::Tcp => "tcp",
            Proto::Udp => "udp",
            Proto::Tls => "tls",
        }
    }

    /// `tls` is within `tcp`, and each protocol is within itself.
    fn within(self, of: Proto) -> bool {
        self == of || (self == Proto::Tls && of == Proto::Tcp)
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub enum Dest {
    Public,
    Prefix(Prefix),
    Name(Name),
    /// `*.NAME`: each name with one or more labels before NAME.
    Wild(Name),
    /// The host's loopback, or the stated address of the host.
    Host(Option<IpAddr>),
}

impl Dest {
    fn parse(text: &str) -> Result<Dest, &'static str> {
        if text == "public" {
            return Ok(Dest::Public);
        }
        if text == "host" {
            return Ok(Dest::Host(None));
        }
        if let Some(addr) = text.strip_prefix("host@") {
            let addr: IpAddr = addr.parse().map_err(|_| "an address follows \"host@\"")?;
            return Ok(Dest::Host(Some(addr)));
        }
        if let Some(name) = text.strip_prefix("*.") {
            return Name::parse(name).map(Dest::Wild).ok_or("this is no name");
        }
        if text.contains('/') || text.contains(':') || text.parse::<IpAddr>().is_ok() {
            return Prefix::parse(text).map(Dest::Prefix);
        }
        match Name::parse(text) {
            // Printed, such a name would read as the word.
            Some(name) if ["public", "host"].contains(&name.as_str()) => {
                Err("\"public\" and \"host\" are words of the grammar, in lower case")
            }
            Some(name) => Ok(Dest::Name(name)),
            None => Err("this is no destination: public, a prefix, a name, *.NAME or host"),
        }
    }

    /// True when the name is one that this destination states.
    pub fn names(&self, name: &Name) -> bool {
        match self {
            Dest::Name(n) => n == name,
            Dest::Wild(above) => name.is_under(above),
            _ => false,
        }
    }

    fn within(&self, of: &Dest) -> bool {
        match (self, of) {
            (Dest::Public, Dest::Public) => true,
            (Dest::Prefix(p), Dest::Prefix(q)) => p.within(q),
            (Dest::Prefix(p), Dest::Public) => !NOT_PUBLIC.iter().any(|range| range.meets(p)),
            (Dest::Name(n), Dest::Name(m)) => n == m,
            (Dest::Name(n), Dest::Wild(above)) => n.is_under(above),
            (Dest::Wild(a), Dest::Wild(b)) => a == b || a.is_under(b),
            (Dest::Name(_) | Dest::Wild(_), Dest::Public) => true,
            (Dest::Host(a), Dest::Host(b)) => a == b,
            _ => false,
        }
    }
}

impl fmt::Display for Dest {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Dest::Public => f.write_str("public"),
            Dest::Prefix(p) => write!(f, "{p}"),
            Dest::Name(n) => write!(f, "{n}"),
            Dest::Wild(n) => write!(f, "*.{n}"),
            Dest::Host(None) => f.write_str("host"),
            Dest::Host(Some(addr)) => write!(f, "host@{addr}"),
        }
    }
}

/// A range of ports, both ends included. No range holds port 0.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub struct Ports {
    pub lo: u16,
    pub hi: u16,
}

impl Ports {
    pub const ALL: Ports = Ports { lo: 1, hi: 65535 };

    pub const fn one(port: u16) -> Ports {
        Ports { lo: port, hi: port }
    }

    fn parse(text: &str) -> Result<Ports, &'static str> {
        if text == "*" {
            return Ok(Ports::ALL);
        }
        match text.split_once('-') {
            None => port(text).map(Ports::one),
            Some((lo, hi)) => {
                let (lo, hi) = (port(lo)?, port(hi)?);
                if lo > hi {
                    return Err("the range of ports ends before it starts");
                }
                Ok(Ports { lo, hi })
            }
        }
    }

    pub fn contains(&self, port: u16) -> bool {
        self.lo <= port && port <= self.hi
    }

    fn within(&self, of: &Ports) -> bool {
        of.lo <= self.lo && self.hi <= of.hi
    }
}

impl fmt::Display for Ports {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        if *self == Ports::ALL {
            f.write_str("*")
        } else if self.lo == self.hi {
            write!(f, "{}", self.lo)
        } else {
            write!(f, "{}-{}", self.lo, self.hi)
        }
    }
}

fn port(text: &str) -> Result<u16, &'static str> {
    const WHAT: &str = "a port is a number from 1 to 65535";
    if text.is_empty() || text.len() > 5 || !text.bytes().all(|b| b.is_ascii_digit()) {
        return Err(WHAT);
    }
    match text.parse::<u16>() {
        Ok(port) if port != 0 => Ok(port),
        _ => Err(WHAT),
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub enum Source {
    Any,
    Host,
    Prefix(Prefix),
}

impl Source {
    fn within(&self, of: &Source) -> bool {
        match (self, of) {
            (_, Source::Any) => true,
            (Source::Host, Source::Host) => true,
            (Source::Prefix(p), Source::Prefix(q)) => p.within(q),
            _ => false,
        }
    }
}

/// One `out` allowance in its plain form. `out https` is one or more of these.
#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub struct Out {
    pub proto: Proto,
    pub dest: Dest,
    pub ports: Ports,
}

impl Out {
    fn within(&self, of: &Out) -> bool {
        self.proto.within(of.proto) && self.ports.within(&of.ports) && self.dest.within(&of.dest)
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub enum Allowance {
    /// `out https`, to `public` when the list is empty.
    Https(Vec<Name>),
    Out(Out),
    /// `port` is the task's port. `at` is the port of the host when it differs.
    In {
        proto: Proto,
        port: u16,
        at: Option<u16>,
        from: Source,
    },
}

impl Allowance {
    /// The plain `out` allowances that this allowance stands for.
    pub fn outs(&self) -> Vec<Out> {
        let https = |dest| Out {
            proto: Proto::Tls,
            dest,
            ports: Ports::one(443),
        };
        match self {
            Allowance::Https(names) if names.is_empty() => vec![https(Dest::Public)],
            Allowance::Https(names) => names.iter().cloned().map(Dest::Name).map(https).collect(),
            Allowance::Out(out) => vec![out.clone()],
            Allowance::In { .. } => Vec::new(),
        }
    }

    fn within(&self, of: &Set) -> bool {
        match self {
            Allowance::In {
                proto,
                port,
                at,
                from,
            } => of.0.iter().any(|b| match b {
                Allowance::In {
                    proto: p,
                    port: q,
                    at: a,
                    from: f,
                } => {
                    proto == p
                        && port == q
                        && at.unwrap_or(*port) == a.unwrap_or(*q)
                        && from.within(f)
                }
                _ => false,
            }),
            _ => self
                .outs()
                .iter()
                .all(|a| of.0.iter().flat_map(Allowance::outs).any(|b| a.within(&b))),
        }
    }
}

impl fmt::Display for Allowance {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Allowance::Https(names) => {
                f.write_str("out https")?;
                for (i, name) in names.iter().enumerate() {
                    write!(f, "{}{name}", if i == 0 { " to " } else { "," })?;
                }
                Ok(())
            }
            Allowance::Out(out) => {
                write!(f, "out {} to {}:{}", out.proto.text(), out.dest, out.ports)
            }
            Allowance::In {
                proto,
                port,
                at,
                from,
            } => {
                write!(f, "in {} {port}", proto.text())?;
                if let Some(at) = at {
                    write!(f, " at {at}")?;
                }
                match from {
                    Source::Any => Ok(()),
                    Source::Host => f.write_str(" from host"),
                    Source::Prefix(p) => write!(f, " from {p}"),
                }
            }
        }
    }
}

/// A set of allowances. Its meaning is their union.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Set(pub Vec<Allowance>);

/// Where a text fails, and why. Both counts start at 1.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ParseError {
    pub allowance: usize,
    pub word: usize,
    pub text: String,
    pub why: &'static str,
}

impl fmt::Display for ParseError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let text: String = self
            .text
            .chars()
            .take(80)
            .flat_map(char::escape_default)
            .collect();
        write!(
            f,
            "allowance {}, word {} \"{}\": {}",
            self.allowance, self.word, text, self.why
        )
    }
}

/// The words of one allowance, with the place of the next one.
struct Words<'a> {
    words: Vec<&'a str>,
    next: usize,
}

type Fail = (usize, &'static str);

impl<'a> Words<'a> {
    fn take(&mut self, why: &'static str) -> Result<&'a str, Fail> {
        let word = self.words.get(self.next).copied().ok_or((self.next, why))?;
        self.next += 1;
        Ok(word)
    }

    fn peek(&self) -> Option<&'a str> {
        self.words.get(self.next).copied()
    }

    /// Reads the word that `take` gave last with `read`.
    fn last<T>(&self, read: impl FnOnce(&'a str) -> Result<T, &'static str>) -> Result<T, Fail> {
        let at = self.next.saturating_sub(1);
        read(self.words.get(at).copied().unwrap_or("")).map_err(|why| (at, why))
    }

    fn end(&self) -> Result<(), Fail> {
        match self.peek() {
            None => Ok(()),
            Some(_) => Err((self.next, "the allowance ends before this word")),
        }
    }
}

fn allowance(w: &mut Words<'_>) -> Result<Allowance, Fail> {
    match w.take("an allowance starts with \"out\" or \"in\"")? {
        "out" => {
            let proto = match w.take("a protocol follows \"out\": https, tcp, udp or tls")? {
                "https" => {
                    if w.peek().is_none() {
                        return Ok(Allowance::Https(Vec::new()));
                    }
                    w.take("")?;
                    w.last(|word| {
                        if word == "to" {
                            Ok(())
                        } else {
                            Err("\"to\" follows \"https\"")
                        }
                    })?;
                    w.take("one or more names follow \"to\"")?;
                    let names = w.last(|list| {
                        list.split(',')
                            .map(|name| {
                                Name::parse(name)
                                    .ok_or("\"out https to\" takes names with \",\" between them")
                            })
                            .collect::<Result<Vec<Name>, _>>()
                    })?;
                    w.end()?;
                    return Ok(Allowance::Https(names));
                }
                "tcp" => Proto::Tcp,
                "udp" => Proto::Udp,
                "tls" => Proto::Tls,
                _ => return w.last(|_| Err("a protocol follows \"out\": https, tcp, udp or tls")),
            };
            w.take("\"to\" follows the protocol")?;
            w.last(|word| {
                if word == "to" {
                    Ok(())
                } else {
                    Err("\"to\" follows the protocol")
                }
            })?;
            w.take("a destination and its ports follow \"to\"")?;
            let (dest, ports) = w.last(|word| {
                // The ports follow the last colon, so an IPv6 address needs no brackets.
                let (dest, ports) = word
                    .rsplit_once(':')
                    .ok_or("the ports follow the destination after \":\"")?;
                Ok((Dest::parse(dest)?, Ports::parse(ports)?))
            })?;
            w.end()?;
            Ok(Allowance::Out(Out { proto, dest, ports }))
        }
        "in" => {
            let proto = match w.take("a protocol follows \"in\": tcp or udp")? {
                "tcp" => Proto::Tcp,
                "udp" => Proto::Udp,
                _ => return w.last(|_| Err("a protocol follows \"in\": tcp or udp")),
            };
            w.take("a port follows the protocol")?;
            let task_port = w.last(port)?;
            let mut at = None;
            if w.peek() == Some("at") {
                w.take("")?;
                w.take("a port follows \"at\"")?;
                at = Some(w.last(port)?).filter(|at| *at != task_port);
            }
            let mut from = Source::Any;
            if w.peek() == Some("from") {
                w.take("")?;
                w.take("a source follows \"from\": any, host or a prefix")?;
                from = w.last(|word| match word {
                    "any" => Ok(Source::Any),
                    "host" => Ok(Source::Host),
                    prefix => Prefix::parse(prefix).map(Source::Prefix),
                })?;
            }
            w.end()?;
            Ok(Allowance::In {
                proto,
                port: task_port,
                at,
                from,
            })
        }
        _ => w.last(|_| Err("an allowance starts with \"out\" or \"in\"")),
    }
}

impl Set {
    /// Parses one text. An empty text is the empty set.
    pub fn parse(text: &str) -> Result<Set, ParseError> {
        let mut set = Set::default();
        set.add(text)?;
        Ok(set)
    }

    /// Adds the allowances of `text`: union is one text after the other.
    pub fn add(&mut self, text: &str) -> Result<(), ParseError> {
        for part in text.split([';', '\n']) {
            let mut words = Words {
                words: part.split_whitespace().collect(),
                next: 0,
            };
            if words.words.is_empty() {
                continue;
            }
            match allowance(&mut words) {
                Ok(allowance) => self.0.push(allowance),
                Err((at, why)) => {
                    return Err(ParseError {
                        allowance: self.0.len() + 1,
                        word: at + 1,
                        text: words.words.get(at).copied().unwrap_or("").to_string(),
                        why,
                    })
                }
            }
        }
        Ok(())
    }

    /// True when each allowance of this set is within one allowance of `of`.
    /// Sound and not complete: it reads the two sets alone.
    pub fn within(&self, of: &Set) -> bool {
        self.0.iter().all(|a| a.within(of))
    }
}

/// The canonical text: one allowance on each line.
impl fmt::Display for Set {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        for allowance in &self.0 {
            writeln!(f, "{allowance}")?;
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn canon(text: &str) -> String {
        Set::parse(text)
            .unwrap_or_else(|e| panic!("{text:?}: {e}"))
            .to_string()
    }

    fn within(a: &str, b: &str) -> bool {
        Set::parse(a).unwrap().within(&Set::parse(b).unwrap())
    }

    /// Each allowance that RFC 0001 and RFC 0002 write in the grammar of RFC 0002.
    const EXAMPLES: &[&str] = &[
        "out https",
        "out https to api.example.com",
        "out tcp to 192.0.2.7:22",
        "out udp to 192.0.2.7:4433",
        "in udp 4433",
        "in tcp 8080",
        "in tcp 8080 from 192.0.2.0/24",
    ];

    #[test]
    fn examples_of_the_rfcs_are_their_own_canonical_text() {
        for text in EXAMPLES {
            assert_eq!(canon(text), format!("{text}\n"));
        }
        assert_eq!(canon(&EXAMPLES.join(";")), EXAMPLES.join("\n") + "\n");
    }

    #[test]
    fn rfc_0001_writes_two_forms_that_the_grammar_lacks() {
        // RFC 0002 writes the first as "out tcp to host:22", and a bundle is a set
        // that a supervisor names.
        assert!(Set::parse("out host:22").is_err());
        assert!(Set::parse("iroh-relay").is_err());
        assert_eq!(canon("out tcp to host:22"), "out tcp to host:22\n");
    }

    #[test]
    fn print_of_parse_is_a_fixed_point() {
        for (text, want) in [
            ("  OUT https", None),
            (
                "out https to A.example.COM.,b.example",
                Some("out https to a.example.com,b.example\n"),
            ),
            (
                "out tls to *.Example.com:443",
                Some("out tls to *.example.com:443\n"),
            ),
            ("out tcp to public:*", Some("out tcp to public:*\n")),
            ("out tcp to public:1-65535", Some("out tcp to public:*\n")),
            (
                "out tcp to 10.0.0.0/8:8000-8100",
                Some("out tcp to 10.0.0.0/8:8000-8100\n"),
            ),
            (
                "out tcp to 192.0.2.7/32:22-22",
                Some("out tcp to 192.0.2.7:22\n"),
            ),
            (
                "out udp to 2001:DB8::/32:53",
                Some("out udp to 2001:db8::/32:53\n"),
            ),
            (
                "out tcp to 2001:db8::1:22",
                Some("out tcp to 2001:db8::1:22\n"),
            ),
            (
                "out tcp to host@192.168.1.10:5432",
                Some("out tcp to host@192.168.1.10:5432\n"),
            ),
            (
                "out tcp to host@fe80::1:22",
                Some("out tcp to host@fe80::1:22\n"),
            ),
            ("in tcp 8080 at 8080 from any", Some("in tcp 8080\n")),
            (
                "in tcp 8080 at 80 from host",
                Some("in tcp 8080 at 80 from host\n"),
            ),
            (
                "in udp 4433 from 2001:db8::/32",
                Some("in udp 4433 from 2001:db8::/32\n"),
            ),
            (
                "out https;;\n out   https\tto a.example ;",
                Some("out https\nout https to a.example\n"),
            ),
            ("", Some("")),
            (" ;\n; ", Some("")),
        ] {
            match (Set::parse(text), want) {
                (Ok(set), Some(want)) => {
                    assert_eq!(set.to_string(), want, "{text:?}");
                    assert_eq!(canon(want), want, "{text:?}");
                    assert_eq!(Set::parse(want).unwrap(), set);
                }
                (Err(_), None) => {}
                (got, want) => panic!("{text:?}: {got:?}, want {want:?}"),
            }
        }
    }

    #[test]
    fn errors_name_the_place() {
        for (text, allowance, word) in [
            ("out", 1, 2),
            ("out https; out ftp to public:21", 2, 2),
            ("out https to", 1, 4),
            ("out https from a.example", 1, 3),
            ("out https to a.example,", 1, 4),
            ("out https to *.example.com", 1, 4),
            ("out https to a.example b.example", 1, 5),
            ("out tcp public:22", 1, 3),
            ("out tcp to public", 1, 4),
            ("out tcp to public:0", 1, 4),
            ("out tcp to public:65536", 1, 4),
            ("out tcp to public:99999999999999999999", 1, 4),
            ("out tcp to public:5-4", 1, 4),
            ("out tcp to public:+5", 1, 4),
            ("out tcp to :22", 1, 4),
            ("out tcp to 10.0.0.1/8:22", 1, 4),
            ("out tcp to 10.0.0.0/33:22", 1, 4),
            ("out tcp to 10.0.0.0/+8:22", 1, 4),
            ("out tcp to 300.0.0.1:22", 1, 4),
            ("out tcp to [2001:db8::1]:22", 1, 4),
            ("out tcp to host@:22", 1, 4),
            ("out tcp to HOST:22", 1, 4),
            ("out tls to Public.:443", 1, 4),
            ("out tcp to host@example.com:22", 1, 4),
            ("out tcp to public:22 x", 1, 5),
            ("out https\nin tcp", 2, 3),
            ("in tls 443", 1, 2),
            ("in tcp 8080 from", 1, 5),
            ("in tcp 8080 from public", 1, 5),
            ("in tcp 8080 from host at 80", 1, 6),
            ("in tcp 8080 at", 1, 5),
            ("inn tcp 8080", 1, 1),
            ("\u{0}", 1, 1),
        ] {
            let e = Set::parse(text).expect_err(text);
            assert_eq!((e.allowance, e.word), (allowance, word), "{text:?}: {e}");
            assert!(!e.to_string().contains('\n'));
        }
    }

    #[test]
    fn hostile_texts_do_not_panic() {
        let long = "out https to ".to_string() + &"a.".repeat(100_000);
        let _ = Set::parse(&long);
        let _ = Set::parse(&"out tcp to ".repeat(10_000));
        let _ = Set::parse(&";".repeat(100_000));
        let _ = Set::parse("out tcp to \u{202e}:\u{1F600}");
        let _ = Set::parse("out tcp to ::/129:1");
        let _ = Set::parse("out tcp to ::/0:1").unwrap();
        let _ = Set::parse("out tcp to 0.0.0.0/0:1").unwrap();
    }

    #[test]
    fn prefixes() {
        let p = |t| Prefix::parse(t).unwrap();
        let a = |t: &str| t.parse::<IpAddr>().unwrap();
        assert!(p("10.0.0.0/8").contains(a("10.255.255.1")));
        assert!(!p("10.0.0.0/8").contains(a("11.0.0.0")));
        assert!(!p("0.0.0.0/0").contains(a("::1")));
        assert!(p("0.0.0.0/0").contains(a("255.255.255.255")));
        assert!(p("::/0").contains(a("ffff::1")));
        assert!(p("192.0.2.7").contains(a("192.0.2.7")));
        assert!(!p("192.0.2.7").contains(a("192.0.2.6")));
        assert!(p("10.1.0.0/16").within(&p("10.0.0.0/8")));
        assert!(!p("10.0.0.0/8").within(&p("10.1.0.0/16")));
        assert!(!p("::/0").within(&p("0.0.0.0/0")));
        assert!(p("8.0.0.0/7").meets(&p("9.1.0.0/16")));
        assert!(!p("8.0.0.0/8").meets(&p("9.0.0.0/8")));
    }

    #[test]
    fn the_table_of_public() {
        let a = |t: &str| t.parse::<IpAddr>().unwrap();
        for public in [
            "1.1.1.1",
            "8.8.8.8",
            "93.184.216.34",
            "100.63.255.255",
            "2606:4700::1111",
            "2a00:1450::5",
        ] {
            assert!(is_public(a(public)), "{public}");
        }
        for not in [
            "0.1.2.3",
            "10.255.255.1",
            "100.64.0.1",
            "127.0.0.1",
            "169.254.169.254",
            "172.31.0.1",
            "192.0.0.8",
            "192.0.2.7",
            "192.88.99.1",
            "192.168.1.1",
            "198.19.0.1",
            "198.51.100.1",
            "203.0.113.9",
            "224.0.0.251",
            "255.255.255.255",
            "::",
            "::1",
            "::ffff:1.1.1.1",
            "::1.1.1.1",
            "64:ff9b::101:101",
            "64:ff9b:1::1",
            "100::1",
            "2001::1",
            "2001:db8::7",
            "2002:101:101::1",
            "3fff::1",
            "5f00::1",
            "fc00::1",
            "fd00:7261::1",
            "fe80::1",
            "fec0::1",
            "ff02::1",
        ] {
            assert!(!is_public(a(not)), "{not}");
        }
    }

    #[test]
    fn within_by_the_rfcs() {
        // RFC 0001, "Allowances, by example".
        assert!(within("out https to api.example.com", "out https"));
        assert!(!within("out https", "out https to api.example.com"));
        // RFC 0002, "Allowances": https within tls within tcp.
        assert!(within("out https", "out tls to public:443"));
        assert!(within("out tls to public:443", "out https"));
        assert!(within("out https", "out tcp to public:*"));
        assert!(!within("out tcp to public:443", "out https"));
        assert!(!within("out https", "out udp to public:443"));
        // A range of ports within a range.
        assert!(within(
            "out tcp to public:80-90",
            "out tcp to public:1-1024"
        ));
        assert!(!within(
            "out tcp to public:80-2000",
            "out tcp to public:1-1024"
        ));
        // It refuses a range that only two ranges of B cover together.
        assert!(!within(
            "out tcp to public:80-90",
            "out tcp to public:80-85; out tcp to public:86-90"
        ));
        // A prefix within a prefix, or within public when it meets no range of the table.
        assert!(within(
            "out tcp to 10.1.0.0/16:22",
            "out tcp to 10.0.0.0/8:22"
        ));
        assert!(!within(
            "out tcp to 10.0.0.0/8:22",
            "out tcp to 10.1.0.0/16:22"
        ));
        assert!(within("out tcp to 1.1.1.1:443", "out tcp to public:443"));
        assert!(!within("out tcp to 192.0.2.7:22", "out tcp to public:22"));
        assert!(!within("out tcp to 0.0.0.0/0:22", "out tcp to public:22"));
        assert!(!within("out tcp to 2000::/3:22", "out tcp to public:22"));
        assert!(within(
            "out tcp to 2606:4700::/32:22",
            "out tcp to public:22"
        ));
        assert!(!within("out tcp to public:22", "out tcp to 0.0.0.0/0:22"));
        // A name within itself, within a "*." name above it, or within public.
        assert!(within(
            "out tls to a.example.com:443",
            "out tls to a.example.com:443"
        ));
        assert!(within(
            "out tls to a.example.com:443",
            "out tls to *.example.com:443"
        ));
        assert!(within(
            "out tls to *.a.example.com:443",
            "out tls to *.example.com:443"
        ));
        assert!(!within(
            "out tls to example.com:443",
            "out tls to *.example.com:443"
        ));
        assert!(!within(
            "out tls to *.example.com:443",
            "out tls to example.com:443"
        ));
        assert!(within(
            "out tcp to *.example.com:22",
            "out tcp to public:22"
        ));
        assert!(!within(
            "out tcp to example.com:22",
            "out tcp to 0.0.0.0/0:22"
        ));
        // host within the same host.
        assert!(within("out tcp to host:22", "out tcp to host:1-1024"));
        assert!(!within("out tcp to host:22", "out tcp to public:22"));
        assert!(!within("out tcp to host:22", "out tcp to 127.0.0.0/8:22"));
        assert!(!within(
            "out tcp to host@192.168.1.10:22",
            "out tcp to host:22"
        ));
        assert!(within(
            "out tcp to host@192.168.1.10:22",
            "out tcp to host@192.168.1.10:22"
        ));
        // The same direction.
        assert!(!within("in tcp 443", "out tcp to public:443"));
        assert!(within(
            "in tcp 8080 from 192.0.2.0/25",
            "in tcp 8080 from 192.0.2.0/24"
        ));
        assert!(within("in tcp 8080 from host", "in tcp 8080"));
        assert!(!within("in tcp 8080", "in tcp 8080 from host"));
        assert!(!within("in tcp 8080", "in udp 8080"));
        assert!(!within("in tcp 8080 at 80", "in tcp 8080"));
        assert!(within("in tcp 8080 at 8080", "in tcp 8080"));
        // Each allowance of A, and a list of names one by one.
        assert!(within(
            "out https to a.example,b.example",
            "out https to b.example; out https to a.example"
        ));
        assert!(!within(
            "out https to a.example,c.example",
            "out https to b.example; out https to a.example"
        ));
        assert!(within("", "out https"));
        assert!(within("", ""));
        assert!(!within("out https", ""));
        assert!(within(
            "out https; in udp 4433",
            "in udp 4433; out tcp to public:*"
        ));
    }
}
