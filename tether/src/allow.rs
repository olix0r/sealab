//! The allowances of RFC 0003: the two forms, the normal text, the errors
//! that repair, union and `within`.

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

/// An address and a length as a text states them, before any rule of the language.
struct Stated {
    addr: IpAddr,
    len: u8,
    brackets: bool,
}

fn stated(text: &str) -> Option<Stated> {
    let (addr, len) = match text.rsplit_once('/') {
        Some((addr, len)) => (addr, Some(len)),
        None => (text, None),
    };
    let inner = addr.strip_prefix('[').and_then(|a| a.strip_suffix(']'));
    let addr: IpAddr = inner.unwrap_or(addr).parse().ok()?;
    if inner.is_some() && addr.is_ipv4() {
        return None;
    }
    let width = if addr.is_ipv6() { 128 } else { 32 };
    let len = match len {
        None => width,
        Some(len) => {
            let plain = !len.is_empty()
                && len.len() <= 3
                && len.bytes().all(|b| b.is_ascii_digit())
                && (len == "0" || !len.starts_with('0'));
            len.parse::<u8>()
                .ok()
                .filter(|len| plain && *len <= width)?
        }
    };
    Some(Stated {
        addr,
        len,
        brackets: inner.is_some(),
    })
}

impl Prefix {
    const fn v4(a: u8, b: u8, c: u8, d: u8, len: u8) -> Prefix {
        Prefix {
            bits: u32::from_be_bytes([a, b, c, d]) as u128,
            len,
            v6: false,
        }
    }

    /// An IPv6 prefix by its first three groups of 16 bits.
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

    /// The count of bits below the length.
    fn free(&self) -> u32 {
        (self.width() - self.len) as u32
    }

    fn head(&self, bits: u128, free: u32) -> u128 {
        bits.checked_shr(free).unwrap_or(0)
    }

    /// The prefix of this length that holds the address.
    fn around(addr: IpAddr, len: u8) -> Prefix {
        let (bits, v6) = bits_of(addr);
        let mut prefix = Prefix { bits, len, v6 };
        let free = prefix.free();
        prefix.bits = prefix.head(bits, free).checked_shl(free).unwrap_or(0);
        prefix
    }

    /// Reads a prefix as RFC 0003 writes it.
    pub fn parse(text: &str) -> Result<Prefix, String> {
        let Some(stated) = stated(text) else {
            return Err(format!("\"{text}\" is no prefix"));
        };
        if stated.addr.is_ipv6() && !stated.brackets {
            return Err("an IPv6 address stands in brackets".to_string());
        }
        let prefix = Prefix::around(stated.addr, stated.len);
        if prefix.bits != bits_of(stated.addr).0 {
            return Err(format!("\"{text}\" has bits below its length"));
        }
        if prefix.holds_v4() {
            return Err("an IPv6 range that holds an IPv4 address is refused".to_string());
        }
        Ok(prefix)
    }

    /// True when the prefix matches `addr`: it contains the address, and the
    /// address holds no IPv4 address. A prefix that is wider than a range of
    /// `V4_IN_V6` still leaves that range out: the IPv4 prefix states it.
    pub fn admits(&self, addr: IpAddr) -> bool {
        self.contains(addr) && !holds_v4(addr)
    }

    fn contains(&self, addr: IpAddr) -> bool {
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

    /// True when the prefix lies in an IPv6 range that holds an IPv4 address.
    fn holds_v4(&self) -> bool {
        V4_IN_V6.iter().any(|range| self.within(range))
    }

    /// True when each address of the prefix is the task's own loopback.
    fn is_loopback(&self) -> bool {
        self.within(&LOOPBACK_V4) || *self == LOOPBACK_V6
    }
}

impl fmt::Display for Prefix {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        if self.v6 {
            let addr = Ipv6Addr::from(self.bits);
            match addr.segments() {
                // The standard library writes this form with dots. The
                // language writes each IPv6 address in groups of 16 bits.
                [0, 0, 0, 0, 0, 0xffff, high, low] => write!(f, "[::ffff:{high:x}:{low:x}]")?,
                _ => write!(f, "[{addr}]")?,
            }
        } else {
            write!(f, "{}", Ipv4Addr::from(self.bits as u32))?;
        }
        if self.len != self.width() {
            write!(f, "/{}", self.len)?;
        }
        Ok(())
    }
}

const LOOPBACK_V4: Prefix = Prefix::v4(127, 0, 0, 0, 8);
const LOOPBACK_V6: Prefix = Prefix {
    bits: 1,
    len: 128,
    v6: true,
};

/// The list of ranges of RFC 0003: an address in none of them is `public`.
pub const RANGES: &[Prefix] = &[
    Prefix::v4(0, 0, 0, 0, 8),
    Prefix::v4(10, 0, 0, 0, 8),
    Prefix::v4(100, 64, 0, 0, 10),
    Prefix::v4(127, 0, 0, 0, 8),
    Prefix::v4(169, 254, 0, 0, 16),
    Prefix::v4(172, 16, 0, 0, 12),
    Prefix::v4(192, 0, 0, 0, 24),
    Prefix::v4(192, 0, 2, 0, 24),
    Prefix::v4(192, 168, 0, 0, 16),
    Prefix::v4(198, 18, 0, 0, 15),
    Prefix::v4(198, 51, 100, 0, 24),
    Prefix::v4(203, 0, 113, 0, 24),
    Prefix::v4(224, 0, 0, 0, 3),
    // The unspecified address, loopback, and the old form `::a.b.c.d`.
    Prefix::v6(0, 0, 0, 96),
    Prefix::v6(0x0100, 0, 0, 64),
    Prefix::v6(0x2001, 0x0db8, 0, 32),
    Prefix::v6(0xfc00, 0, 0, 7),
    Prefix::v6(0xfe80, 0, 0, 10),
    // The old site-local range. A user network of QEMU gives it to its host.
    Prefix::v6(0xfec0, 0, 0, 10),
    Prefix::v6(0xff00, 0, 0, 8),
    V4_IN_V6[0],
    V4_IN_V6[1],
    V4_IN_V6[2],
    V4_IN_V6[3],
    V4_IN_V6[4],
    V4_IN_V6[5],
];

/// Each IPv6 range that holds an IPv4 address. A translator, or the kernel
/// itself, sends a packet for such an address to the IPv4 address in it.
const V4_IN_V6: [Prefix; 6] = [
    // RFC 4291, section 2.5.5.2: the form `::ffff:a.b.c.d`.
    Prefix {
        bits: 0xffff << 32,
        len: 96,
        v6: true,
    },
    // RFC 7915: the form `::ffff:0:a.b.c.d` of SIIT.
    Prefix {
        bits: 0xffff << 48,
        len: 96,
        v6: true,
    },
    // RFC 6052: the translation of NAT64.
    Prefix::v6(0x0064, 0xff9b, 0, 96),
    // RFC 8215: the translation of a local NAT64.
    Prefix::v6(0x0064, 0xff9b, 0x0001, 48),
    // RFC 4380: Teredo.
    Prefix::v6(0x2001, 0, 0, 32),
    // RFC 3056: 6to4.
    Prefix::v6(0x2002, 0, 0, 16),
];

/// True when `addr` lies in an IPv6 range that holds an IPv4 address.
fn holds_v4(addr: IpAddr) -> bool {
    V4_IN_V6.iter().any(|range| range.contains(addr))
}

/// True when `addr` is in no range of the list.
pub fn is_public(addr: IpAddr) -> bool {
    !RANGES.iter().any(|range| range.contains(addr))
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum Proto {
    Tcp,
    Udp,
    Tls,
}

impl Proto {
    pub fn text(self) -> &'static str {
        match self {
            Proto::Tcp => "tcp",
            Proto::Udp => "udp",
            Proto::Tls => "tls",
        }
    }

    /// Each protocol is within itself, and `tls` is within `tcp`.
    fn within(self, of: Proto) -> bool {
        self == of || (self == Proto::Tls && of == Proto::Tcp)
    }
}

/// A kind of address: the end of an `in` allowance, and one end of an `out` allowance.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum Place {
    Public,
    Host,
    Prefix(Prefix),
}

impl Place {
    fn parse(text: &str) -> Result<Place, String> {
        match text {
            "public" => Ok(Place::Public),
            "host" => Ok(Place::Host),
            _ => {
                let prefix = Prefix::parse(text)?;
                if prefix.is_loopback() {
                    return Err(format!("\"{text}\" is the task itself"));
                }
                Ok(Place::Prefix(prefix))
            }
        }
    }

    fn within(&self, of: &Place) -> bool {
        match (self, of) {
            (Place::Public, Place::Public) | (Place::Host, Place::Host) => true,
            (Place::Prefix(p), Place::Prefix(q)) => p.within(q),
            (Place::Prefix(p), Place::Public) => !RANGES.iter().any(|range| range.meets(p)),
            _ => false,
        }
    }
}

impl fmt::Display for Place {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Place::Public => f.write_str("public"),
            Place::Host => f.write_str("host"),
            Place::Prefix(p) => write!(f, "{p}"),
        }
    }
}

/// The other end of an `out` allowance.
#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub enum End {
    Name(Name),
    /// `*.NAME`: each name below NAME, at any depth.
    Below(Name),
    Place(Place),
}

/// True when the text has the shape of an address or a prefix, right or wrong.
fn like_address(text: &str) -> bool {
    text.contains([':', '/', '[']) || text.parse::<Ipv4Addr>().is_ok()
}

impl End {
    fn parse(text: &str) -> Result<End, String> {
        if text == "public" || text == "host" || like_address(text) {
            return Place::parse(text).map(End::Place);
        }
        // No nameserver of the outside knows these names, so no opening follows from them.
        if NAMES_OF_THE_HOST.contains(&text) {
            return Err(format!("\"{text}\" is no name of the language"));
        }
        let name = match text.strip_prefix("*.") {
            Some(above) => Name::stated(above).map(End::Below),
            None => Name::stated(text).map(End::Name),
        };
        name.ok_or_else(|| {
            if text.trim_start_matches("*.").contains('.') {
                format!("\"{text}\" is no name")
            } else {
                format!("\"{text}\" is no name: a name holds a dot")
            }
        })
    }

    /// True when the allowance states this name.
    pub fn names(&self, name: &Name) -> bool {
        match self {
            End::Name(n) => n == name,
            End::Below(above) => name.is_under(above),
            End::Place(_) => false,
        }
    }

    fn within(&self, of: &End) -> bool {
        match (self, of) {
            (End::Name(n), End::Name(m)) => n == m,
            (End::Name(n), End::Below(above)) => n.is_under(above),
            (End::Below(a), End::Below(b)) => a == b || a.is_under(b),
            (End::Name(_) | End::Below(_), End::Place(Place::Public)) => true,
            (End::Place(p), End::Place(q)) => p.within(q),
            _ => false,
        }
    }
}

impl fmt::Display for End {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            End::Name(n) => write!(f, "{n}"),
            End::Below(n) => write!(f, "*.{n}"),
            End::Place(p) => write!(f, "{p}"),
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

    fn parse(text: &str) -> Result<Ports, String> {
        match text.split_once('-') {
            None => port(text).map(|port| Ports { lo: port, hi: port }),
            Some((lo, hi)) => {
                let (lo, hi) = (port(lo)?, port(hi)?);
                if lo > hi {
                    return Err("a range states the low port first".to_string());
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
        if self.lo == self.hi {
            write!(f, "{}", self.lo)
        } else {
            write!(f, "{}-{}", self.lo, self.hi)
        }
    }
}

fn port(text: &str) -> Result<u16, String> {
    let plain = !text.is_empty()
        && text.len() <= 5
        && text.bytes().all(|b| b.is_ascii_digit())
        && !text.starts_with('0');
    match text.parse::<u16>() {
        Ok(port) if plain => Ok(port),
        _ => Err(format!(
            "\"{text}\" is no port: a port is a number from 1 to 65535"
        )),
    }
}

/// An `out` allowance: the task opens.
#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub struct Out {
    pub proto: Proto,
    pub to: End,
    pub ports: Ports,
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub enum Allowance {
    Out(Out),
    /// A peer opens. `port` is a port of the host, and the task listens on the same number.
    In {
        proto: Proto,
        port: u16,
        from: Place,
    },
}

impl Allowance {
    /// The four rules of RFC 0003, "Union and within".
    fn within(&self, of: &Allowance) -> bool {
        match (self, of) {
            (Allowance::Out(a), Allowance::Out(b)) => {
                a.proto.within(b.proto) && a.ports.within(&b.ports) && a.to.within(&b.to)
            }
            (
                Allowance::In { proto, port, from },
                Allowance::In {
                    proto: p,
                    port: q,
                    from: f,
                },
            ) => proto == p && port == q && from.within(f),
            _ => false,
        }
    }
}

/// The normal text.
impl fmt::Display for Allowance {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Allowance::Out(out) => {
                write!(f, "out {} to {}:{}", out.proto.text(), out.to, out.ports)
            }
            Allowance::In { proto, port, from } => {
                write!(f, "in {} {port} from {from}", proto.text())
            }
        }
    }
}

/// Splits the word after `to` into the end and the ports. The ports follow the
/// last colon, and a colon inside brackets is part of an address.
fn split_end(word: &str) -> Option<(&str, &str)> {
    let after = word.find(']').map_or(0, |at| at + 1);
    let colon = after + word[after..].rfind(':')?;
    Some((&word[..colon], &word[colon + 1..]))
}

/// Reads one allowance by the forms of RFC 0003, and by nothing else.
fn strict(text: &str) -> Result<Allowance, String> {
    const START: &str = "an allowance starts with \"out\" or \"in\"";
    if text.is_empty() {
        return Err(START.to_string());
    }
    if text.bytes().any(|b| b.is_ascii_uppercase()) {
        return Err("the language is lower case".to_string());
    }
    let words: Vec<&str> = text.split(' ').collect();
    if words
        .iter()
        .any(|word| word.is_empty() || word.contains(char::is_whitespace))
    {
        return Err("one space stands between two words".to_string());
    }
    let after = |at: usize| match words.get(at + 1) {
        None => Ok(()),
        Some(_) => Err(format!("the allowance ends after \"{}\"", words[at])),
    };
    match words[0] {
        "out" => {
            let proto = match words.get(1).copied() {
                Some("tcp") => Proto::Tcp,
                Some("udp") => Proto::Udp,
                Some("tls") => Proto::Tls,
                Some(word) => {
                    return Err(format!(
                        "no protocol \"{word}\": \"out\" takes tcp, udp or tls"
                    ))
                }
                None => return Err("a protocol follows \"out\": tcp, udp or tls".to_string()),
            };
            if words.get(2) != Some(&"to") {
                return Err("\"to\" follows the protocol".to_string());
            }
            let word = words
                .get(3)
                .ok_or("the other end and its ports follow \"to\"")?;
            after(3)?;
            let (end, ports) =
                split_end(word).ok_or("the ports follow the other end after \":\"")?;
            Ok(Allowance::Out(Out {
                proto,
                to: End::parse(end)?,
                ports: Ports::parse(ports)?,
            }))
        }
        "in" => {
            let proto = match words.get(1).copied() {
                Some("tcp") => Proto::Tcp,
                Some("udp") => Proto::Udp,
                Some(word) => {
                    return Err(format!("no protocol \"{word}\": \"in\" takes tcp or udp"))
                }
                None => return Err("a protocol follows \"in\": tcp or udp".to_string()),
            };
            let port = port(words.get(2).ok_or("a port follows the protocol")?)?;
            const FROM: &str = "\"from\" and a place follow the port: public, host or a prefix";
            if words.get(3) != Some(&"from") {
                return Err(FROM.to_string());
            }
            let place = words.get(4).ok_or(FROM)?;
            after(4)?;
            if !["public", "host"].contains(place) && !like_address(place) {
                return Err(format!(
                    "\"{place}\" is no place: a peer is public, host or a prefix"
                ));
            }
            Ok(Allowance::In {
                proto,
                port,
                from: Place::parse(place)?,
            })
        }
        _ => Err(START.to_string()),
    }
}

/// One step from a text that an agent writes from habit towards a text of the
/// language: why the text fails, and the texts to try in its place.
struct Step {
    why: String,
    /// The words before the repair, when "Write" says too little.
    lead: Option<&'static str>,
    /// Empty when `sealab-tether` knows the fault and no text that works.
    texts: Vec<String>,
}

impl Step {
    fn one(why: impl Into<String>, text: String) -> Option<Step> {
        Some(Step {
            why: why.into(),
            lead: None,
            texts: vec![text],
        })
    }

    fn none(why: impl Into<String>) -> Option<Step> {
        Some(Step {
            why: why.into(),
            lead: None,
            texts: Vec::new(),
        })
    }
}

/// A protocol above TCP that an agent names, with the protocol and the port that it means.
fn habit(word: &str) -> Option<(&'static str, u16)> {
    match word {
        "https" | "wss" => Some(("tls", 443)),
        "http" | "ws" => Some(("tcp", 80)),
        "ssh" => Some(("tcp", 22)),
        _ => None,
    }
}

/// The names by which other tools reach the host from a container.
const NAMES_OF_THE_HOST: [&str; 4] = [
    "host.containers.internal",
    "host.docker.internal",
    crate::decide::HOST_NAME,
    crate::decide::OLD_HOST_NAME,
];

/// Splits a word into an end and ports as a habit writes them: the ports may
/// hold `*` and commas, and an IPv6 address may lack its brackets.
fn loose_split(word: &str) -> Option<(&str, &str)> {
    let (end, ports) = split_end(word)?;
    let ports_like = !ports.is_empty()
        && ports
            .bytes()
            .all(|b| b.is_ascii_digit() || b"*,-".contains(&b));
    let end_like = end
        .split(',')
        .all(|end| !end.is_empty() && (!end.contains(':') || stated(end).is_some()));
    (ports_like && end_like).then_some((end, ports))
}

/// A URL in place of an allowance.
fn url_step(word: &str) -> Option<Step> {
    const WHY: &str = "a URL is no allowance";
    let (scheme, rest) = word.split_once("://")?;
    let authority = rest.split(['/', '?', '#']).next().unwrap_or("");
    let authority = authority.rsplit_once('@').map_or(authority, |(_, a)| a);
    let (end, ports) = match loose_split(authority) {
        Some((end, ports)) => (end, Some(ports)),
        None => (authority, None),
    };
    let (proto, ports) = match (scheme, habit(scheme), ports) {
        ("tcp" | "udp" | "tls", _, Some(ports)) => (scheme, ports.to_string()),
        (_, Some((proto, _)), Some(ports)) => (proto, ports.to_string()),
        (_, Some((proto, port)), None) => (proto, port.to_string()),
        _ => return Step::none(WHY),
    };
    if end.is_empty() {
        return Step::none(WHY);
    }
    Step::one(WHY, format!("out {proto} to {end}:{ports}"))
}

/// A step for the other end of `out`, or for the place of `in`: the fault, the
/// words before the repair, and the end to try.
fn end_step(end: &str, peer: bool) -> Option<(String, Option<&'static str>, Option<String>)> {
    let to_host = if peer {
        "For a peer on the host, write"
    } else {
        "For the host, write"
    };
    if end == "any" || end == "*" {
        return Some((
            format!("no place \"{end}\""),
            Some("For each public address, write"),
            Some("public".to_string()),
        ));
    }
    if end == "localhost" {
        return Some((
            "\"localhost\" is the task itself".to_string(),
            Some(to_host),
            Some("host".to_string()),
        ));
    }
    if NAMES_OF_THE_HOST.contains(&end) {
        return Some((
            format!("\"{end}\" is no name of the language"),
            Some(to_host),
            Some("host".to_string()),
        ));
    }
    if end.starts_with("host@") {
        return Some((
            "no form \"host@\": \"host\" is the host's loopback, and no text reaches another address of the host".to_string(),
            None,
            None,
        ));
    }
    if let Some(stated) = stated(end) {
        let prefix = Prefix::around(stated.addr, stated.len);
        if prefix.is_loopback() {
            return Some((
                format!("\"{end}\" is the task itself"),
                Some(to_host),
                Some("host".to_string()),
            ));
        }
        if stated.addr.is_ipv6() && !stated.brackets {
            let (addr, len) = end.split_once('/').unwrap_or((end, ""));
            let slash = if len.is_empty() { "" } else { "/" };
            return Some((
                "an IPv6 address stands in brackets".to_string(),
                None,
                Some(format!("[{addr}]{slash}{len}")),
            ));
        }
        if prefix.holds_v4() {
            // Of these forms, the kernel routes `::ffff:a.b.c.d` alone as IPv4.
            let plain = match stated.addr.to_canonical() {
                IpAddr::V4(v4) if stated.len >= 96 && prefix.within(&V4_IN_V6[0]) => {
                    Some(Prefix::around(IpAddr::V4(v4), stated.len - 96).to_string())
                }
                _ => None,
            };
            return Some((
                "an IPv6 range that holds an IPv4 address is refused".to_string(),
                None,
                plain,
            ));
        }
        if prefix.bits != bits_of(stated.addr).0 {
            return Some((
                format!("\"{end}\" has bits below its length"),
                Some("For the whole prefix, write"),
                Some(prefix.to_string()),
            ));
        }
        return None;
    }
    match end.strip_suffix('.') {
        Some(name) if !peer && !name.is_empty() => Some((
            "a name has no final dot".to_string(),
            None,
            Some(name.to_string()),
        )),
        _ => None,
    }
}

fn out_step(words: &[&str]) -> Option<Step> {
    let proto = *words.get(1)?;
    if let Some((real, port)) = habit(proto) {
        let why = format!("no protocol \"{proto}\"");
        let end = match &words[2..] {
            [] => format!("public:{port}"),
            ["to", end] if loose_split(end).is_some() => end.to_string(),
            ["to", end] => format!("{end}:{port}"),
            _ => return Step::none(why),
        };
        return Step::one(why, format!("out {real} to {end}"));
    }
    if !["tcp", "udp", "tls"].contains(&proto) {
        return None;
    }
    if words.len() == 3 && words[2] != "to" {
        return Step::one(
            "\"to\" follows the protocol",
            format!("out {proto} to {}", words[2]),
        );
    }
    if words.len() != 4 || words[2] != "to" {
        return None;
    }
    let Some((end, ports)) = loose_split(words[3]) else {
        // "HTTPS" is `tls` to port 443, and no other protocol has a port of its own.
        return match proto {
            "tls" if !words[3].contains(':') || stated(words[3]).is_some() => Step::one(
                "the ports follow the other end after \":\"",
                format!("out tls to {}:443", words[3]),
            ),
            _ => None,
        };
    };
    let with = |end: &str, ports: &str| format!("out {proto} to {end}:{ports}");
    if end.contains(',') || ports.contains(',') {
        const WHY: &str = "one allowance holds one end and one range of ports";
        if end
            .split(',')
            .count()
            .saturating_mul(ports.split(',').count())
            > MOST
        {
            return Step::none(WHY);
        }
        let mut texts = Vec::new();
        for end in end.split(',') {
            for ports in ports.split(',') {
                texts.push(with(end, ports));
            }
        }
        return Some(Step {
            why: WHY.to_string(),
            lead: None,
            texts,
        });
    }
    if ports == "*" {
        return Step::one(
            "no word \"*\": a range of ports states both ends",
            with(end, "1-65535"),
        );
    }
    if let Some((lo, hi)) = ports.split_once('-') {
        if matches!((port(lo), port(hi)), (Ok(lo), Ok(hi)) if lo > hi) {
            return Step::one(
                "a range states the low port first",
                with(end, &format!("{hi}-{lo}")),
            );
        }
    }
    let (why, lead, end) = end_step(end, false)?;
    Some(Step {
        why,
        lead,
        texts: end.iter().map(|end| with(end, ports)).collect(),
    })
}

fn in_step(words: &[&str]) -> Option<Step> {
    let (proto, port) = (*words.get(1)?, *words.get(2)?);
    if !["tcp", "udp"].contains(&proto) {
        return None;
    }
    if words.get(3) == Some(&"at") {
        return Step::none("no word \"at\": the task listens on the port that the set claims");
    }
    if words.len() == 3 {
        return Some(Step {
            why: "\"from\" and a place follow the port: public, host or a prefix".to_string(),
            lead: Some("For a peer on the host, write"),
            texts: vec![format!("in {proto} {port} from host")],
        });
    }
    if words.len() != 5 || words[3] != "from" {
        return None;
    }
    let (why, lead, end) = end_step(words[4], true)?;
    Some(Step {
        why,
        lead,
        texts: end
            .iter()
            .map(|end| format!("in {proto} {port} from {end}"))
            .collect(),
    })
}

/// The most texts of one repair.
const MOST: usize = 64;

/// The allowances of a text that has another sign than a semicolon between
/// them: a comma, a line end or a space. Each starts at "in" or "out" with a
/// word after it, or at a URL, which can stand in place of a whole one. A
/// comma between two ends or two ports stays where it is.
fn several(text: &str) -> Vec<String> {
    let direction = |word: &str| ["in", "out"].iter().any(|w| word.eq_ignore_ascii_case(w));
    let mut texts: Vec<String> = Vec::new();
    let mut words = text.split_whitespace().peekable();
    let mut before = "";
    while let Some(word) = words.next() {
        let pieces = word.split(',').count();
        for (at, piece) in word.split(',').enumerate() {
            let starts = match direction(piece) {
                true => at + 1 == pieces && words.peek().is_some(),
                false => piece.contains("://") && !["to", "from"].contains(&before),
            };
            before = piece;
            match texts.last_mut() {
                None => texts.push(piece.to_string()),
                Some(last) if starts => {
                    last.truncate(last.trim_end_matches(',').len());
                    texts.push(piece.to_string());
                }
                Some(last) => {
                    last.push(if at == 0 { ' ' } else { ',' });
                    last.push_str(piece);
                }
            }
        }
    }
    // A text that starts as no allowance has a fault of its own.
    let first = texts
        .first()
        .map_or("", |first| first.split(' ').next().unwrap_or(""));
    match direction(first) || first.contains("://") {
        true => texts,
        false => vec![text.to_string()],
    }
}

fn step(text: &str) -> Option<Step> {
    let texts = several(text);
    if texts.len() > 1 {
        return Some(Step {
            why: "a semicolon stands between two allowances".to_string(),
            lead: None,
            texts,
        });
    }
    if let Some(word) = text.split_whitespace().find(|word| word.contains("://")) {
        return url_step(word);
    }
    let bare = text.trim_end_matches([',', ' ']);
    if text.ends_with(',') && !bare.is_empty() {
        return Step::one("no comma ends an allowance", bare.to_string());
    }
    let tidy = text.split_whitespace().collect::<Vec<_>>().join(" ");
    if tidy.is_empty() {
        return None;
    }
    if tidy != text {
        return Step::one("one space stands between two words", tidy);
    }
    if text.bytes().any(|b| b.is_ascii_uppercase()) {
        return Step::one("the language is lower case", text.to_ascii_lowercase());
    }
    let words: Vec<&str> = text.split(' ').collect();
    match words[0] {
        "out" => out_step(&words),
        "in" => in_step(&words),
        _ => None,
    }
}

/// Why a text is no allowance, and the text that works when `sealab-tether` knows it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Fault {
    pub why: String,
    /// A whole sentence without its full stop, such as "Write: out tcp to host:22".
    pub repair: Option<String>,
}

/// Follows the steps from a text that failed. The fault is that of the first
/// step. A repair exists only when each text at the end is of the language.
fn diagnose(text: &str, strict_why: String) -> Fault {
    const ROUNDS: usize = 8;
    let (mut why, mut lead) = (None, None);
    let mut texts = vec![text.to_string()];
    let mut dead = false;
    for _ in 0..ROUNDS {
        let mut next = Vec::new();
        let mut moved = false;
        for text in &texts {
            if strict(text).is_ok() {
                next.push(text.clone());
                continue;
            }
            match step(text) {
                Some(step) => {
                    moved = true;
                    dead |= step.texts.is_empty();
                    why.get_or_insert(step.why);
                    lead = step.lead.or(lead);
                    next.extend(step.texts);
                }
                None => dead = true,
            }
        }
        texts = next;
        if dead || !moved || texts.len() > MOST {
            break;
        }
    }
    dead |= texts.len() > MOST;
    let mut normal: Vec<String> = Vec::new();
    for text in &texts {
        match strict(text) {
            Ok(allowance) if !dead => {
                let text = allowance.to_string();
                if !normal.contains(&text) {
                    normal.push(text);
                }
            }
            _ => {
                normal.clear();
                break;
            }
        }
    }
    let repair = match normal.as_slice() {
        [] => None,
        [one] => Some(format!("{}: {one}", lead.unwrap_or("Write"))),
        // A set on one line: the text works as it stands.
        many => Some(format!("Write: {}", many.join("; "))),
    };
    Fault {
        why: why.unwrap_or(strict_why),
        repair,
    }
}

impl Allowance {
    /// Reads one allowance. A text outside the forms is refused, with its repair.
    pub fn parse(text: &str) -> Result<Allowance, Fault> {
        strict(text).map_err(|why| diagnose(text, why))
    }
}

/// The white space that is free around an allowance.
const BLANK: [char; 4] = [' ', '\t', '\r', '\n'];

/// A set of allowances. Its meaning is their union.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Set(pub Vec<Allowance>);

/// A text that is no allowance, with its place in the set. The count starts at 1.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ParseError {
    pub allowance: usize,
    pub text: String,
    pub fault: Fault,
}

impl fmt::Display for ParseError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        let text: String = self
            .text
            .chars()
            .take(120)
            .flat_map(char::escape_default)
            .collect();
        write!(
            f,
            "allowance {}: \"{}\": {}",
            self.allowance, text, self.fault.why
        )?;
        match &self.fault.repair {
            Some(repair) => write!(f, ". {repair}"),
            None => Ok(()),
        }
    }
}

impl Set {
    /// Reads a set: a semicolon separates two allowances, and one may end the
    /// last. White space, a line end among it, is free before and after each
    /// allowance. A text of white space alone is the empty set.
    pub fn parse(text: &str) -> Result<Set, ParseError> {
        let mut set = Set::default();
        set.extend(text)?;
        Ok(set)
    }

    /// Adds the allowances of a text that holds a set: union is one set
    /// after the other. A fault names the place of its allowance in the
    /// whole, and a text with a fault adds nothing.
    pub fn extend(&mut self, text: &str) -> Result<(), ParseError> {
        let text = text.trim_matches(BLANK);
        if text.is_empty() {
            return Ok(());
        }
        let mut added = Vec::new();
        for part in text.strip_suffix(';').unwrap_or(text).split(';') {
            let part = part.trim_matches(BLANK);
            match Allowance::parse(part) {
                Ok(allowance) => added.push(allowance),
                Err(fault) => {
                    return Err(ParseError {
                        allowance: self.0.len() + added.len() + 1,
                        text: part.to_string(),
                        fault,
                    })
                }
            }
        }
        self.0.extend(added);
        Ok(())
    }

    /// Adds one allowance.
    #[cfg(test)]
    pub fn add(&mut self, text: &str) -> Result<(), ParseError> {
        match Allowance::parse(text) {
            Ok(allowance) => {
                self.0.push(allowance);
                Ok(())
            }
            Err(fault) => Err(ParseError {
                allowance: self.0.len() + 1,
                text: text.to_string(),
                fault,
            }),
        }
    }

    /// The `out` allowances, each with its place in the set.
    pub fn outs(&self) -> impl Iterator<Item = (usize, &Out)> {
        self.0
            .iter()
            .enumerate()
            .filter_map(|(at, allowance)| match allowance {
                Allowance::Out(out) => Some((at, out)),
                Allowance::In { .. } => None,
            })
    }

    /// The first allowance of this set that is within no allowance of `of`.
    /// The check is sound and not complete: it reads the two sets alone.
    pub fn outside(&self, of: &Set) -> Option<&Allowance> {
        self.0.iter().find(|a| !of.0.iter().any(|b| a.within(b)))
    }

    /// True when each allowance of this set is within one allowance of `of`.
    pub fn within(&self, of: &Set) -> bool {
        self.outside(of).is_none()
    }
}

/// The text of a set: one line, each allowance in its normal text, and
/// `; ` between two.
impl fmt::Display for Set {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        for (at, allowance) in self.0.iter().enumerate() {
            write!(f, "{}{allowance}", if at == 0 { "" } else { "; " })?;
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn normal(text: &str) -> String {
        Allowance::parse(text)
            .unwrap_or_else(|fault| panic!("{text:?}: {fault:?}"))
            .to_string()
    }

    fn set(texts: &[&str]) -> Set {
        let mut set = Set::default();
        for text in texts {
            set.add(text)
                .unwrap_or_else(|error| panic!("{text:?}: {error}"));
        }
        set
    }

    /// The fault of a text as an error prints it, after the text.
    fn fault(text: &str) -> String {
        let fault = Allowance::parse(text).expect_err(text);
        match fault.repair {
            Some(repair) => format!("{}. {repair}", fault.why),
            None => fault.why,
        }
    }

    /// The allowances of RFC 0003, "Summary" and "Where the texts stand".
    const OF_THE_RFC: &[&str] = &[
        "out tls to api.example.com:443",
        "out tls to *.example.org:443",
        "out tls to public:443",
        "out tcp to 192.0.2.7:22",
        "out tcp to host:3000",
        "out udp to 203.0.113.7:4433",
        "in tcp 8080 from 192.168.1.0/24",
        "in udp 4433 from public",
        "in tcp 8080 from host",
    ];

    /// The 16 cases of the report on the cases, each as a set of the language.
    const CASES: &[&[&str]] = &[
        &["out tls to api.anthropic.com:443"],
        &[
            "out tls to index.crates.io:443",
            "out tls to static.crates.io:443",
        ],
        &[
            "out tls to pypi.org:443",
            "out tls to files.pythonhosted.org:443",
        ],
        &["out tcp to deb.debian.org:80"],
        &["out tls to github.com:443"],
        &["out tcp to 192.168.1.20:22"],
        &["out tcp to host:3000"],
        &["in tcp 8080 from 192.168.1.0/24"],
        &["out tls to relay.example.net:443"],
        &[
            "out tls to relay.example.net:443",
            "out udp to 203.0.113.7:4433",
        ],
        &[
            "out tls to relay.example.net:443",
            "out udp to public:1-65535",
        ],
        &[
            "out tls to discord.com:443",
            "out tls to gateway.discord.gg:443",
        ],
        // A private address by name takes two allowances.
        &[
            "out tcp to db.corp.example:5432",
            "out tcp to 10.0.5.12:5432",
        ],
        &["out udp to time.cloudflare.com:123"],
        &["out tcp to public:1-65535", "out udp to public:1-65535"],
        &["out tls to a.example:443", "out tls to b.example:443"],
    ];

    #[test]
    fn a_semicolon_separates_two_allowances() {
        let two = set(&[
            "out tls to relay.example.net:443",
            "in udp 4433 from public",
        ]);
        // The first is the example of RFC 0003, "Where the texts stand".
        for text in [
            "out tls to relay.example.net:443; in udp 4433 from public",
            "out tls to relay.example.net:443;in udp 4433 from public",
            "out tls to relay.example.net:443 ; in udp 4433 from public",
            "out tls to relay.example.net:443; in udp 4433 from public;",
            "out tls to relay.example.net:443; in udp 4433 from public ; \n",
            "out tls to relay.example.net:443\n; in udp 4433 from public",
            "\n  out tls to relay.example.net:443;\r\n\n\tin udp 4433 from public;\n",
        ] {
            assert_eq!(Set::parse(text).as_ref(), Ok(&two), "{text:?}");
        }
        // A set prints on one line, and its print is a text of the same set.
        assert_eq!(
            two.to_string(),
            "out tls to relay.example.net:443; in udp 4433 from public"
        );
        for empty in ["", " ", "\n", " \t\r\n"] {
            assert_eq!(Set::parse(empty).unwrap(), Set::default(), "{empty:?}");
        }
        // No allowance between two semicolons is empty.
        for (text, allowance) in [
            (";", 1),
            ("out tcp to host:22;;", 2),
            ("out tcp to host:22; ;", 2),
            ("; out tcp to host:22", 1),
            ("out tcp to host:22;;out tcp to host:23", 2),
            (
                "out tcp to host:22; out tcp to host:23; out ftp to host:24",
                3,
            ),
        ] {
            let error = Set::parse(text).expect_err(text);
            assert_eq!(error.allowance, allowance, "{text:?}: {error}");
        }
        // Union: a second text adds to the first, and its faults count on.
        let mut union = Set::parse("out tcp to host:22").unwrap();
        union
            .extend("out tcp to host:23; out tcp to host:24")
            .unwrap();
        assert_eq!(union.0.len(), 3);
        let error = union
            .extend("out tcp to host:25; out ftp to host:21")
            .unwrap_err();
        assert_eq!((error.allowance, union.0.len()), (5, 3));
        union.extend("").unwrap();
        assert_eq!(union.0.len(), 3);
    }

    #[test]
    fn another_sign_between_two_allowances_is_refused_with_the_text_that_works() {
        for text in [
            "out tls to a.example:443, in tcp 80 from host",
            "out tls to a.example:443,in tcp 80 from host",
            "out tls to a.example:443 , in tcp 80 from host,",
            "out tls to a.example:443\nin tcp 80 from host",
            "out tls to a.example:443,\n  in tcp 80 from host\n",
            "out tls to a.example:443 in tcp 80 from host",
            "OUT HTTPS to a.example, IN tcp 80 from host",
        ] {
            let error = Set::parse(text).expect_err(text).to_string();
            let end = ": a semicolon stands between two allowances. Write: out tls to a.example:443; in tcp 80 from host";
            assert!(error.starts_with("allowance 1: "), "{error}");
            assert!(error.ends_with(end), "{text:?}: {error}");
            let works = error.split_once("Write: ").unwrap().1;
            assert_eq!(Set::parse(works).unwrap().to_string(), works);
        }
        // Beside a semicolon, the fault is of the part that holds the comma.
        let error = Set::parse("out tcp to host:1; out tcp to host:2, out tcp to host:3")
            .unwrap_err()
            .to_string();
        assert!(error.starts_with("allowance 2: "), "{error}");
        assert!(
            error.ends_with("Write: out tcp to host:2; out tcp to host:3"),
            "{error}"
        );
        // No text works for a part of another language, and the sign is named.
        let error = Set::parse("out tcp to host:1, out ftp to host:2").unwrap_err();
        assert_eq!(error.fault.why, "a semicolon stands between two allowances");
        assert_eq!(error.fault.repair, None);
        // Each part has its own repair, and none is dropped.
        for (text, works) in [
            (
                "out tcp to host:22\nhttps://x.example",
                "out tcp to host:22; out tls to x.example:443",
            ),
            (
                "https://a.example, https://b.example",
                "out tls to a.example:443; out tls to b.example:443",
            ),
            (
                "out tcp to https://a.example/x,y",
                "out tls to a.example:443",
            ),
        ] {
            let error = Set::parse(text).expect_err(text).to_string();
            assert!(
                error.ends_with(&format!("Write: {works}")),
                "{text:?}: {error}"
            );
        }
        let many = |n: usize| {
            let part = |port| format!("OUT tcp to host:{port}");
            Set::parse(&(1..=n).map(part).collect::<Vec<_>>().join(", ")).unwrap_err()
        };
        assert_eq!(many(64).fault.repair.unwrap().matches("; ").count(), 63);
        assert_eq!(many(65).fault.repair, None);
        // "in" or "out" in another place is no second allowance.
        for text in [
            "in tcp 80 from out",
            "out tcp to in",
            "out tcp to host:1 in",
            "allow out tcp to host:22",
        ] {
            let error = Set::parse(text).expect_err(text).to_string();
            assert!(!error.contains("semicolon"), "{error}");
        }
        // A comma that ends one allowance, and a line end inside one.
        for text in ["out tcp to host:22,", "out tcp to\n  host:22"] {
            let error = Set::parse(text).expect_err(text).to_string();
            assert!(error.ends_with("Write: out tcp to host:22"), "{error}");
        }
    }

    #[test]
    fn a_text_of_the_language_is_its_own_normal_text() {
        let cases = CASES.iter().flat_map(|case| case.iter());
        for text in OF_THE_RFC.iter().chain(cases).chain(&[
            "out tcp to [2001:db8::7]:22",
            "out udp to [2001:db8::]/32:53",
            "out tcp to 10.0.0.0/8:8000-8100",
            "out tcp to 0.0.0.0/0:1-65535",
            "out tcp to [::]/0:22",
            "out tls to 192.0.2.7:8443",
            "out tls to host:443",
            "out tls to xn--bcher-kva.example:443",
            "out tcp to *.a-b.example:1",
            "in udp 4433 from [2001:db8::]/32",
            "in tcp 1 from 203.0.113.7",
        ]) {
            assert_eq!(normal(text), *text);
        }
        let all = set(OF_THE_RFC);
        assert_eq!(all.to_string(), OF_THE_RFC.join("; "));
        assert_eq!(Set::parse(&all.to_string()).unwrap(), all);
        assert_eq!(Set::parse("").unwrap(), Set::default());
        assert_eq!(Set::default().to_string(), "");
    }

    #[test]
    fn one_meaning_has_one_text() {
        // The forms give these texts, and each has a shorter text of the same meaning.
        for (text, want) in [
            ("out tcp to 192.0.2.7/32:22-22", "out tcp to 192.0.2.7:22"),
            (
                "out tcp to [2001:0db8:0:0::1]/128:22",
                "out tcp to [2001:db8::1]:22",
            ),
            (
                "in tcp 80 from [2001:db8:0::]/32",
                "in tcp 80 from [2001:db8::]/32",
            ),
        ] {
            assert_eq!(normal(text), want);
            assert_eq!(normal(want), want);
        }
        // Each of these is refused, and the fault says the text that works.
        for (text, want) in [
            (
                "out tls to Example.com:443",
                "the language is lower case. Write: out tls to example.com:443",
            ),
            (
                "OUT TLS TO example.com:443",
                "the language is lower case. Write: out tls to example.com:443",
            ),
            (
                "out tcp to [2001:DB8::1]:22",
                "the language is lower case. Write: out tcp to [2001:db8::1]:22",
            ),
            (
                "out tls to example.com.:443",
                "a name has no final dot. Write: out tls to example.com:443",
            ),
            (
                "out tcp to 192.0.2.7/24:22",
                "\"192.0.2.7/24\" has bits below its length. For the whole prefix, write: out tcp to 192.0.2.0/24:22",
            ),
            (
                "in tcp 80 from [2001:db8::1]/32",
                "\"[2001:db8::1]/32\" has bits below its length. For the whole prefix, write: in tcp 80 from [2001:db8::]/32",
            ),
            (
                "out tcp to 2001:db8::7:22",
                "an IPv6 address stands in brackets. Write: out tcp to [2001:db8::7]:22",
            ),
            (
                "out tcp to 2001:db8::/32:22",
                "an IPv6 address stands in brackets. Write: out tcp to [2001:db8::]/32:22",
            ),
            (
                "in tcp 80 from 2001:db8::/32",
                "an IPv6 address stands in brackets. Write: in tcp 80 from [2001:db8::]/32",
            ),
            (
                "out tcp to [::ffff:192.168.1.5]:22",
                "an IPv6 range that holds an IPv4 address is refused. Write: out tcp to 192.168.1.5:22",
            ),
            (
                "out tcp to [::ffff:192.168.1.0]/120:22",
                "an IPv6 range that holds an IPv4 address is refused. Write: out tcp to 192.168.1.0/24:22",
            ),
            (
                "out tcp to [::ffff:0:0]/96:22",
                "an IPv6 range that holds an IPv4 address is refused. Write: out tcp to 0.0.0.0/0:22",
            ),
            (
                "out tcp to [64:ff9b::101:101]:22",
                "an IPv6 range that holds an IPv4 address is refused",
            ),
            (
                "out tcp to [64:ff9b:1::]/48:22",
                "an IPv6 range that holds an IPv4 address is refused",
            ),
            (
                "out tcp to [2002:c000:204::]/48:22",
                "an IPv6 range that holds an IPv4 address is refused",
            ),
            (
                "out tcp to [2001::1]:22",
                "an IPv6 range that holds an IPv4 address is refused",
            ),
            (
                "out tcp to [::ffff:0:10.0.0.5]:22",
                "an IPv6 range that holds an IPv4 address is refused",
            ),
            (
                "out tcp to [::ffff:0:0:0]/96:22",
                "an IPv6 range that holds an IPv4 address is refused",
            ),
            (
                "out tcp to db:5432",
                "\"db\" is no name: a name holds a dot",
            ),
            (
                "out tcp to *.com:443",
                "\"*.com\" is no name: a name holds a dot",
            ),
            (
                "out tcp to public:0",
                "\"0\" is no port: a port is a number from 1 to 65535",
            ),
            (
                "in tcp 0 from public",
                "\"0\" is no port: a port is a number from 1 to 65535",
            ),
            (
                "out tcp to public:022",
                "\"022\" is no port: a port is a number from 1 to 65535",
            ),
            (
                "out tcp to public:65536",
                "\"65536\" is no port: a port is a number from 1 to 65535",
            ),
            (
                "out tcp to public:5-4",
                "a range states the low port first. Write: out tcp to public:4-5",
            ),
            (
                "out  tls to\texample.com:443 ",
                "one space stands between two words. Write: out tls to example.com:443",
            ),
        ] {
            assert_eq!(fault(text), want, "{text:?}");
        }
    }

    #[test]
    fn the_older_grammar_is_refused_with_the_text_that_works() {
        for (text, want) in [
            // RFC 0003, "Where the texts stand".
            (
                "out https to example.com",
                "no protocol \"https\". Write: out tls to example.com:443",
            ),
            (
                "out tcp to localhost:5432",
                "\"localhost\" is the task itself. For the host, write: out tcp to host:5432",
            ),
            // `https` and `http`.
            (
                "out https",
                "no protocol \"https\". Write: out tls to public:443",
            ),
            (
                "out https to *.example.com",
                "no protocol \"https\". Write: out tls to *.example.com:443",
            ),
            (
                "out https to example.com:8443",
                "no protocol \"https\". Write: out tls to example.com:8443",
            ),
            (
                "out https to index.crates.io,static.crates.io",
                "no protocol \"https\". Write: out tls to index.crates.io:443; out tls to static.crates.io:443",
            ),
            (
                "out http to example.com",
                "no protocol \"http\". Write: out tcp to example.com:80",
            ),
            (
                "out ssh to github.com",
                "no protocol \"ssh\". Write: out tcp to github.com:22",
            ),
            (
                "out https to localhost",
                "no protocol \"https\". For the host, write: out tls to host:443",
            ),
            // A URL.
            (
                "https://api.example.com/v1/messages",
                "a URL is no allowance. Write: out tls to api.example.com:443",
            ),
            (
                "http://deb.debian.org/debian",
                "a URL is no allowance. Write: out tcp to deb.debian.org:80",
            ),
            (
                "wss://gateway.discord.gg",
                "a URL is no allowance. Write: out tls to gateway.discord.gg:443",
            ),
            (
                "tcp://192.168.1.20:22",
                "a URL is no allowance. Write: out tcp to 192.168.1.20:22",
            ),
            (
                "https://[2001:db8::1]:8443/x?y#z",
                "a URL is no allowance. Write: out tls to [2001:db8::1]:8443",
            ),
            (
                "http://user@localhost:3000/",
                "a URL is no allowance. For the host, write: out tcp to host:3000",
            ),
            (
                "out tls to https://example.com",
                "a URL is no allowance. Write: out tls to example.com:443",
            ),
            ("tcp://:8080?from=192.168.1.0/24", "a URL is no allowance"),
            ("ftp://example.com", "a URL is no allowance"),
            // The task's own loopback, and the names of the host in other tools.
            (
                "out tcp to 127.0.0.1:5432",
                "\"127.0.0.1\" is the task itself. For the host, write: out tcp to host:5432",
            ),
            (
                "out tcp to 127.0.0.0/8:5432",
                "\"127.0.0.0/8\" is the task itself. For the host, write: out tcp to host:5432",
            ),
            (
                "out tcp to ::1:5432",
                "\"::1\" is the task itself. For the host, write: out tcp to host:5432",
            ),
            (
                "out tcp to [::1]:5432",
                "\"[::1]\" is the task itself. For the host, write: out tcp to host:5432",
            ),
            (
                "out tcp to host.containers.internal:5432",
                "\"host.containers.internal\" is no name of the language. For the host, write: out tcp to host:5432",
            ),
            (
                "out tcp to host.sealab.internal:5432",
                "\"host.sealab.internal\" is no name of the language. For the host, write: out tcp to host:5432",
            ),
            (
                "out tcp to host.rasta.internal:5432",
                "\"host.rasta.internal\" is no name of the language. For the host, write: out tcp to host:5432",
            ),
            (
                "in tcp 8080 from localhost",
                "\"localhost\" is the task itself. For a peer on the host, write: in tcp 8080 from host",
            ),
            (
                "in tcp 8080 from 127.0.0.1",
                "\"127.0.0.1\" is the task itself. For a peer on the host, write: in tcp 8080 from host",
            ),
            // `any` and `*`.
            (
                "in tcp 8080 from any",
                "no place \"any\". For each public address, write: in tcp 8080 from public",
            ),
            (
                "out tcp to any:22",
                "no place \"any\". For each public address, write: out tcp to public:22",
            ),
            (
                "out tcp to *:443",
                "no place \"*\". For each public address, write: out tcp to public:443",
            ),
            (
                "out udp to public:*",
                "no word \"*\": a range of ports states both ends. Write: out udp to public:1-65535",
            ),
            // A list with commas, and a line for each allowance.
            (
                "out tcp to a.example,b.example:443",
                "one allowance holds one end and one range of ports. Write: out tcp to a.example:443; out tcp to b.example:443",
            ),
            (
                "out tcp to example.com:80,443",
                "one allowance holds one end and one range of ports. Write: out tcp to example.com:80; out tcp to example.com:443",
            ),
            (
                "out https to relay.example.net\nout udp to public:*",
                "a semicolon stands between two allowances. Write: out tls to relay.example.net:443; out udp to public:1-65535",
            ),
            // A missing `from`, and `at`.
            (
                "in tcp 8080",
                "\"from\" and a place follow the port: public, host or a prefix. For a peer on the host, write: in tcp 8080 from host",
            ),
            (
                "in udp 4433",
                "\"from\" and a place follow the port: public, host or a prefix. For a peer on the host, write: in udp 4433 from host",
            ),
            (
                "in tcp 8080 at 80",
                "no word \"at\": the task listens on the port that the set claims",
            ),
            (
                "in tcp 8080 at 80 from host",
                "no word \"at\": the task listens on the port that the set claims",
            ),
            (
                "out tcp to host@192.168.1.5:22",
                "no form \"host@\": \"host\" is the host's loopback, and no text reaches another address of the host",
            ),
            // Parts that the forms require.
            (
                "out tls to example.com",
                "the ports follow the other end after \":\". Write: out tls to example.com:443",
            ),
            (
                "out tcp to example.com",
                "the ports follow the other end after \":\"",
            ),
            (
                "out tcp public:22",
                "\"to\" follows the protocol. Write: out tcp to public:22",
            ),
            (
                "out host:22",
                "no protocol \"host:22\": \"out\" takes tcp, udp or tls",
            ),
            ("out", "a protocol follows \"out\": tcp, udp or tls"),
            ("out tcp", "\"to\" follows the protocol"),
            ("out tcp to", "the other end and its ports follow \"to\""),
            (
                "out tls to a.example:443 b.example:443",
                "the allowance ends after \"a.example:443\"",
            ),
            ("in", "a protocol follows \"in\": tcp or udp"),
            (
                "in tls 443 from public",
                "no protocol \"tls\": \"in\" takes tcp or udp",
            ),
            ("in tcp", "a port follows the protocol"),
            (
                "in tcp 8080 from",
                "\"from\" and a place follow the port: public, host or a prefix",
            ),
            (
                "in tcp 8080 from lan",
                "\"lan\" is no place: a peer is public, host or a prefix",
            ),
            (
                "in tcp 8080 from example.com",
                "\"example.com\" is no place: a peer is public, host or a prefix",
            ),
            (
                "in tcp 8080 from host x",
                "the allowance ends after \"host\"",
            ),
            (
                "in tcp 8080-8090 from host",
                "\"8080-8090\" is no port: a port is a number from 1 to 65535",
            ),
            ("iroh-relay", "an allowance starts with \"out\" or \"in\""),
            ("", "an allowance starts with \"out\" or \"in\""),
            (
                "out tcp to 300.0.0.1:22",
                "\"300.0.0.1\" is no name",
            ),
            (
                "out tcp to bücher.example:443",
                "\"bücher.example\" is no name",
            ),
            (
                "out tcp to _dmarc.example.com:443",
                "\"_dmarc.example.com\" is no name",
            ),
            ("out tcp to 10.0.0.0/33:22", "\"10.0.0.0/33\" is no prefix"),
            ("out tcp to 10.0.0.0/08:22", "\"10.0.0.0/08\" is no prefix"),
            ("out tcp to [10.0.0.1]:22", "\"[10.0.0.1]\" is no prefix"),
            ("out tcp to :22", "\"\" is no name: a name holds a dot"),
            ("out tcp to public:", "\"\" is no port: a port is a number from 1 to 65535"),
        ] {
            assert_eq!(fault(text), want, "{text:?}");
        }
    }

    #[test]
    fn each_repair_is_a_text_of_the_language() {
        for text in [
            "out https",
            "OUT HTTPS TO A.Example.,B.Example.:8443",
            "https://LOCALHOST:3000/x",
            " in  tcp 8080 from ANY",
            "out tls to *:*",
            "out tcp to ::ffff:10.0.0.1:65535-1",
            "out tcp to a.example,10.0.0.1/8,2001:db8::1,localhost:80,443",
        ] {
            let repair = Allowance::parse(text)
                .expect_err(text)
                .repair
                .unwrap_or_else(|| panic!("{text:?} has no repair"));
            let (_, texts) = repair.split_once(": ").unwrap();
            for part in texts.split("; ") {
                let part = part.trim_matches('"');
                assert_eq!(normal(part), part, "{text:?}: {repair}");
            }
        }
        assert_eq!(
            fault("out tcp to ::ffff:10.0.0.1:65535-1"),
            "a range states the low port first. Write: out tcp to 10.0.0.1:1-65535"
        );
    }

    #[test]
    fn an_error_names_the_place_and_the_text() {
        // The first two examples of RFC 0003, "Where the texts stand".
        let mut some = set(&["out tls to public:443"]);
        assert_eq!(
            some.add("out https to example.com").unwrap_err().to_string(),
            "allowance 2: \"out https to example.com\": no protocol \"https\". Write: out tls to example.com:443"
        );
        assert_eq!(
            Set::default()
                .add("out tcp to localhost:5432")
                .unwrap_err()
                .to_string(),
            "allowance 1: \"out tcp to localhost:5432\": \"localhost\" is the task itself. For the host, write: out tcp to host:5432"
        );
        // A set is refused whole, and the error is one line.
        for (text, allowance) in [
            ("out tls to public:443;\nout ftp to public:21", 2),
            ("out tls to public:443\nout tcp to host:22", 1),
            ("out tls to public:443;\n;\nout tcp to host:22", 2),
        ] {
            let error = Set::parse(text).expect_err(text);
            assert_eq!(error.allowance, allowance, "{text:?}: {error}");
            assert!(!error.to_string().contains('\n'), "{error}");
        }
        assert_eq!(some.0.len(), 1);
    }

    #[test]
    fn hostile_texts_do_not_panic() {
        let long = "out tls to ".to_string() + &"a.".repeat(100_000) + ":443";
        let error = Set::parse(&long).unwrap_err().to_string();
        assert!(error.len() < 400, "{}", error.len());
        for text in [
            "out tcp to ".repeat(10_000),
            ";".repeat(100_000),
            ",".repeat(10_000),
            format!("out tcp to {}:1", ",".repeat(10_000)),
            format!("out tcp to a.example:{}", "1,".repeat(10_000)),
            format!(
                "out tcp to a.example{}:{}1",
                ",b.example".repeat(20_000),
                "1,".repeat(20_000)
            ),
            "out tcp to host:1, ".repeat(20_000),
            "out tcp to \u{202e}:\u{1F600}".to_string(),
            "out tcp to [::]/129:1".to_string(),
            "out tcp to ]:[:1".to_string(),
            "out tcp to [:1".to_string(),
            "out tcp to ]:1".to_string(),
            "out tcp to é]:1".to_string(),
            "://".to_string(),
            "x://@:/".to_string(),
            "https://".to_string(),
            "out https to".to_string(),
            "out https to :".to_string(),
            "\u{0}".to_string(),
        ] {
            assert!(Allowance::parse(&text).is_err(), "{text:?}");
        }
    }

    #[test]
    fn prefixes() {
        let p = |t| Prefix::parse(t).unwrap();
        let a = |t: &str| t.parse::<IpAddr>().unwrap();
        assert!(p("10.0.0.0/8").contains(a("10.255.255.1")));
        assert!(!p("10.0.0.0/8").contains(a("11.0.0.0")));
        assert!(!p("0.0.0.0/0").contains(a("::1")));
        assert!(p("0.0.0.0/0").contains(a("255.255.255.255")));
        assert!(p("[::]/0").contains(a("ffff::1")));
        assert!(p("192.0.2.7").contains(a("192.0.2.7")));
        assert!(!p("192.0.2.7").contains(a("192.0.2.6")));
        assert!(p("10.1.0.0/16").within(&p("10.0.0.0/8")));
        assert!(!p("10.0.0.0/8").within(&p("10.1.0.0/16")));
        assert!(!p("[::]/0").within(&p("0.0.0.0/0")));
        assert!(p("8.0.0.0/7").meets(&p("9.1.0.0/16")));
        assert!(!p("8.0.0.0/8").meets(&p("9.0.0.0/8")));
        assert_eq!(p("[2001:db8::]/32").to_string(), "[2001:db8::]/32");
        assert_eq!(p("[::]/127").to_string(), "[::]/127");
        // A prefix that is wider than a range that holds an IPv4 address reads.
        // The decision keeps the addresses of that range out of it.
        for wide in [
            "[64:ff9b::]/95",
            "[64:ff9b::]/64",
            "[::]/0",
            "[::ffff:0:0:0]/95",
        ] {
            assert_eq!(p(wide).to_string(), wide);
        }
        assert!(holds_v4("64:ff9b::a00:5".parse().unwrap()));
        assert!(holds_v4("::ffff:0:10.0.0.5".parse().unwrap()));
        assert!(holds_v4("2002:a00:5::1".parse().unwrap()));
        assert!(!holds_v4("::1.2.3.4".parse().unwrap()));
        assert!(!holds_v4("2001:db8::1".parse().unwrap()));
        assert!(!holds_v4("10.0.0.5".parse().unwrap()));
    }

    #[test]
    fn the_list_of_ranges() {
        // The three lines of RFC 0003: IPv4, IPv6, and each IPv6 range that
        // holds an IPv4 address.
        let printed: Vec<String> = RANGES.iter().map(Prefix::to_string).collect();
        assert_eq!(
            printed,
            [
                "0.0.0.0/8",
                "10.0.0.0/8",
                "100.64.0.0/10",
                "127.0.0.0/8",
                "169.254.0.0/16",
                "172.16.0.0/12",
                "192.0.0.0/24",
                "192.0.2.0/24",
                "192.168.0.0/16",
                "198.18.0.0/15",
                "198.51.100.0/24",
                "203.0.113.0/24",
                "224.0.0.0/3",
                "[::]/96",
                "[100::]/64",
                "[2001:db8::]/32",
                "[fc00::]/7",
                "[fe80::]/10",
                "[fec0::]/10",
                "[ff00::]/8",
                "[::ffff:0:0]/96",
                "[::ffff:0:0:0]/96",
                "[64:ff9b::]/96",
                "[64:ff9b:1::]/48",
                "[2001::]/32",
                "[2002::]/16",
            ]
        );
        assert_eq!(printed[20..], V4_IN_V6.map(|range| range.to_string()));
        let a = |t: &str| t.parse::<IpAddr>().unwrap();
        for public in [
            "1.1.1.1",
            "8.8.8.8",
            "93.184.216.34",
            "100.63.255.255",
            "192.0.1.7",
            "198.51.101.1",
            "203.0.114.9",
            "223.255.255.255",
            "2606:4700::1111",
            "2a00:1450::5",
            "64:ff9a::1",
            "2001:db9::7",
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
            "192.168.1.1",
            "198.19.0.1",
            "198.51.100.1",
            "203.0.113.9",
            "224.0.0.251",
            "240.0.0.1",
            "255.255.255.255",
            "::",
            "::1",
            "::ffff:1.1.1.1",
            "::ffff:0:10.0.0.5",
            "::1.1.1.1",
            "100::1",
            "2001:db8::7",
            "fec0::2",
            "64:ff9b::101:101",
            "64:ff9b:1::1",
            "2001::1",
            "2002:101:101::1",
            "fc00::1",
            "fd00:7261::1",
            "fe80::1",
            "ff02::1",
        ] {
            assert!(!is_public(a(not)), "{not}");
        }
    }

    #[derive(Debug, PartialEq, Eq)]
    enum Said {
        Yes,
        No,
        /// One of the two texts is outside the forms.
        Unread,
    }
    use Said::{No, Unread, Yes};

    fn within(a: &[&str], b: &[&str]) -> Said {
        let read = |texts: &[&str]| {
            let mut set = Set::default();
            texts.iter().try_for_each(|text| set.add(text)).map(|_| set)
        };
        match (read(a), read(b)) {
            (Ok(a), Ok(b)) if a.within(&b) => Yes,
            (Ok(_), Ok(_)) => No,
            _ => Unread,
        }
    }

    #[test]
    fn within_by_the_four_rules() {
        for (a, b, want) in [
            // Rule 1: the direction is the same.
            ("in tcp 443 from public", "out tcp to public:443", No),
            ("out tcp to public:443", "in tcp 443 from public", No),
            // Rule 2: the protocol is the same, or `tls` within `tcp`.
            ("out tls to public:443", "out tcp to public:443", Yes),
            ("out tcp to public:443", "out tls to public:443", No),
            ("out tls to public:443", "out udp to public:443", No),
            ("out udp to public:443", "out tcp to public:443", No),
            ("in tcp 8080 from host", "in udp 8080 from host", No),
            // Rule 3: ports within ports, and for `in` the same port.
            ("out tcp to public:80-90", "out tcp to public:1-1024", Yes),
            ("out tcp to public:80-2000", "out tcp to public:1-1024", No),
            ("out tcp to public:443", "out tcp to public:443", Yes),
            ("out tcp to public:443", "out tcp to public:444", No),
            ("in tcp 8080 from host", "in tcp 8081 from host", No),
            // Rule 4: a name.
            (
                "out tls to a.example.com:443",
                "out tls to a.example.com:443",
                Yes,
            ),
            (
                "out tls to a.example.com:443",
                "out tls to b.example.com:443",
                No,
            ),
            (
                "out tls to a.example.com:443",
                "out tls to *.example.com:443",
                Yes,
            ),
            (
                "out tls to b.a.example.com:443",
                "out tls to *.example.com:443",
                Yes,
            ),
            (
                "out tls to example.com:443",
                "out tls to *.example.com:443",
                No,
            ),
            (
                "out tls to badexample.com:443",
                "out tls to *.example.com:443",
                No,
            ),
            ("out tls to a.example.com:443", "out tls to public:443", Yes),
            ("out tcp to a.example.com:22", "out tcp to 0.0.0.0/0:22", No),
            ("out tcp to a.example.com:22", "out tcp to host:22", No),
            // Rule 4: a `*.` name.
            (
                "out tls to *.example.com:443",
                "out tls to *.example.com:443",
                Yes,
            ),
            (
                "out tls to *.a.example.com:443",
                "out tls to *.example.com:443",
                Yes,
            ),
            (
                "out tls to *.example.com:443",
                "out tls to *.a.example.com:443",
                No,
            ),
            (
                "out tls to *.example.com:443",
                "out tls to example.com:443",
                No,
            ),
            ("out tcp to *.example.com:22", "out tcp to public:22", Yes),
            // Rule 4: a prefix.
            ("out tcp to 10.1.0.0/16:22", "out tcp to 10.0.0.0/8:22", Yes),
            ("out tcp to 10.0.0.0/8:22", "out tcp to 10.1.0.0/16:22", No),
            ("out tcp to 192.0.2.7:22", "out tcp to 192.0.2.0/24:22", Yes),
            ("out tcp to 1.1.1.1:443", "out tcp to public:443", Yes),
            ("out tcp to 192.168.1.20:22", "out tcp to public:22", No),
            ("out tcp to 0.0.0.0/0:22", "out tcp to public:22", No),
            ("out tcp to 8.0.0.0/7:22", "out tcp to public:22", Yes),
            ("out tcp to 8.0.0.0/6:22", "out tcp to public:22", No),
            ("out tcp to [2000::]/3:22", "out tcp to public:22", No),
            (
                "out tcp to [2606:4700::]/32:22",
                "out tcp to public:22",
                Yes,
            ),
            (
                "out tcp to [2606:4700::]/32:22",
                "out tcp to [::]/0:22",
                Yes,
            ),
            ("out tcp to 1.1.1.1:22", "out tcp to [::]/0:22", No),
            ("out tcp to 1.1.1.1:22", "out tcp to one.one.one.one:22", No),
            (
                "in tcp 8080 from 192.0.2.0/25",
                "in tcp 8080 from 192.0.2.0/24",
                Yes,
            ),
            (
                "in tcp 8080 from 192.0.2.0/24",
                "in tcp 8080 from 192.0.2.0/25",
                No,
            ),
            ("in tcp 8080 from 1.1.1.1", "in tcp 8080 from public", Yes),
            ("in tcp 8080 from 10.0.0.0/8", "in tcp 8080 from public", No),
            // Rule 4: `public` and `host`.
            ("out tcp to public:22", "out tcp to public:22", Yes),
            ("out tcp to public:22", "out tcp to 0.0.0.0/0:22", No),
            ("out tcp to public:22", "out tcp to *.example.com:22", No),
            ("out tcp to host:22", "out tcp to host:1-1024", Yes),
            ("out tcp to host:22", "out tcp to public:22", No),
            ("out tcp to host:22", "out tcp to 10.0.0.0/8:22", No),
            ("out tcp to host:22", "out tcp to 0.0.0.0/0:22", No),
            ("out tcp to 10.255.255.1:22", "out tcp to host:22", No),
            ("in tcp 8080 from public", "in tcp 8080 from public", Yes),
            ("in tcp 8080 from host", "in tcp 8080 from host", Yes),
            ("in tcp 8080 from host", "in tcp 8080 from public", No),
            ("in tcp 8080 from public", "in tcp 8080 from host", No),
            ("in tcp 8080 from host", "in tcp 8080 from 0.0.0.0/0", No),
            ("in tcp 8080 from public", "in tcp 8080 from 0.0.0.0/0", No),
            // RFC 0003, "Where the texts stand".
            ("out tcp to 192.0.2.7:22", "out tls to public:443", No),
        ] {
            assert_eq!(within(&[a], &[b]), want, "{a:?} within {b:?}");
        }
    }

    #[test]
    fn within_reads_each_allowance_of_a_against_one_of_b() {
        let web = ["out tls to public:443", "in udp 4433 from public"];
        assert_eq!(within(&[], &[]), Yes);
        assert_eq!(within(&[], &web), Yes);
        assert_eq!(within(&web, &[]), No);
        assert_eq!(within(&web, &web), Yes);
        assert_eq!(within(&web[1..], &web), Yes);
        assert_eq!(
            within(
                &web,
                &["in udp 4433 from public", "out tcp to public:1-65535"]
            ),
            Yes
        );
        assert_eq!(within(&web, &web[..1]), No);
        // It is not complete: two allowances of B cover this range only together.
        assert_eq!(
            within(
                &["out tcp to public:80-90"],
                &["out tcp to public:80-85", "out tcp to public:86-90"]
            ),
            No
        );
        for case in CASES {
            assert_eq!(within(case, case), Yes, "{case:?}");
        }
    }

    /// The pairs of the two reports on the older grammar. A text of that
    /// grammar is not read, and its text in the language follows it.
    #[test]
    fn within_on_the_pairs_of_the_reports() {
        for (a, b, want) in [
            // The report on the cases, form A.
            (
                &["out https to a.example,b.example"][..],
                &["out https to a.example", "out https to b.example"][..],
                Unread,
            ),
            (
                &["out tls to a.example:443", "out tls to b.example:443"],
                &["out tls to b.example:443", "out tls to a.example:443"],
                Yes,
            ),
            (&["out tls to api.example.com:443"], &["out https"], Unread),
            (
                &["out tls to api.example.com:443"],
                &["out tls to public:443"],
                Yes,
            ),
            (
                &["in tcp 8080 from host"],
                &["in tcp 8080 from any"],
                Unread,
            ),
            (&["in tcp 8080 from host"], &["in tcp 8080 from public"], No),
            // Form B.
            (&["tcp://192.168.1.20:22"], &["tcp://*:22"], Unread),
            (
                &["out tcp to 192.168.1.20:22"],
                &["out tcp to public:22"],
                No,
            ),
            (
                &["out tcp to host:3000"],
                &["out tcp to 127.0.0.1:3000"],
                Unread,
            ),
            (&["udp://*:443"], &["https://*"], Unread),
            (&["out udp to public:443"], &["out tls to public:443"], No),
            // Form C.
            (
                &["out tcp to public:1-100"],
                &["out tcp to public:1-50", "out tcp to public:51-100"],
                No,
            ),
            (
                &["out tls to example.com:443"],
                &["out tls to *.example.com:443"],
                No,
            ),
            (
                &["out tls to example.com:443/v1"],
                &["out tls to example.com:443"],
                Unread,
            ),
            // Case 16: a parent holds public HTTPS, and lends two names.
            (
                &["out tls to a.example:443", "out tls to b.example:443"],
                &["out tls to public:443"],
                Yes,
            ),
            (
                &["out tls to public:443"],
                &["out tls to a.example:443", "out tls to b.example:443"],
                No,
            ),
            // The attack on the meaning: "the rule says yes, the meaning says no".
            (&["in tcp 8080 at 9000"], &["in tcp 8080"], Unread),
            (&["in tcp 8080"], &["in tcp 8080 from 192.0.2.0/24"], Unread),
            (
                &["out tcp to example.com:22"],
                &["out tcp to public:22"],
                Yes,
            ),
            (
                &["out tcp to [::ffff:192.168.1.0]/120:22"],
                &["out tcp to [::]/0:22"],
                Unread,
            ),
            (
                &["out tcp to ::ffff:192.168.1.0/120:22"],
                &["out tcp to ::/0:22"],
                Unread,
            ),
            (
                &["in tcp 8080 from 192.0.2.0/24"],
                &["in tcp 8080 from 198.51.100.0/24"],
                No,
            ),
            // "The meaning says yes, the rule says no".
            (&["out tls to example.com:443"], &["out https"], Unread),
            (
                &["out https to a.example, b.example"],
                &["out https to a.example; out https to b.example"],
                Unread,
            ),
            (
                &["out https to Example.com"],
                &["out https to example.com"],
                Unread,
            ),
            (
                &["out tls to Example.com:443"],
                &["out tls to example.com:443"],
                Unread,
            ),
            (
                &["out tls to *.a.example.com:443"],
                &["out tls to *.example.com:443"],
                Yes,
            ),
            (
                &["in tcp 80 from 192.0.2.0/24"],
                &["in tcp 80 from any"],
                Unread,
            ),
            // The list of ranges of RFC 0003 holds each range of documentation.
            (
                &["in tcp 80 from 192.0.2.0/24"],
                &["in tcp 80 from public"],
                No,
            ),
            (
                &["in tcp 80 from 192.0.1.0/24"],
                &["in tcp 80 from public"],
                Yes,
            ),
            (
                &["in tcp 80 from 192.168.1.0/24"],
                &["in tcp 80 from public"],
                No,
            ),
            (
                &["out tcp to host@127.0.0.1:22"],
                &["out tcp to host:22"],
                Unread,
            ),
            (
                &["out udp to public:1-65535"],
                &["out udp to public:*"],
                Unread,
            ),
            (
                &["out udp to public:1-65535"],
                &["out udp to public:1-65535"],
                Yes,
            ),
            (
                &["out tcp to 192.0.2.7:1-100"],
                &["out tcp to 192.0.2.7:1-50", "out tcp to 192.0.2.7:51-100"],
                No,
            ),
            (
                &["out tcp to public:22"],
                &["out tcp to 0.0.0.0/0:22", "out tcp to [::]/0:22"],
                No,
            ),
            // The smallest core of that report: `https` within `tcp`.
            (
                &["out tls to example.com:443"],
                &["out tcp to example.com:1-65535"],
                Yes,
            ),
        ] {
            assert_eq!(within(a, b), want, "{a:?} within {b:?}");
        }
    }
}
