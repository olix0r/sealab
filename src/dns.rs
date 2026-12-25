//! A small codec for DNS over UDP (RFC 1035): the question of a task, the
//! answer to it, the question to the host's nameserver and its answer.

#![forbid(unsafe_code)]

use crate::name::Name;
use std::net::IpAddr;

pub const A: u16 = 1;
pub const CNAME: u16 = 5;
pub const AAAA: u16 = 28;
const OPT: u16 = 41;
const IN: u16 = 1;

pub const NOERROR: u8 = 0;
pub const FORMERR: u8 = 1;
pub const SERVFAIL: u8 = 2;
pub const NXDOMAIN: u8 = 3;

/// The most addresses in one answer. With them an answer stays under 512 bytes.
pub const MAX_ADDRS: usize = 8;

/// The largest answer that the resolver reads, and the size that its question states.
pub const MAX_ANSWER: usize = 1232;

/// One question of a task.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Question {
    pub id: u16,
    /// The task's wish for recursion. The answer repeats it.
    pub rd: bool,
    pub qtype: u16,
    /// The name in canonical form. `None` when the name has no such form, or the class is not IN.
    pub name: Option<Name>,
    /// The question as the task wrote it. The answer repeats it, case and all.
    raw: Vec<u8>,
}

/// A datagram that is no question.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum NoQuestion {
    /// Answer nothing: no header, or an answer.
    Drop,
    /// Answer "format error" to this id.
    Format(u16),
}

fn u16_at(buf: &[u8], at: usize) -> Option<u16> {
    let bytes = buf.get(at..at.checked_add(2)?)?;
    Some(u16::from_be_bytes([bytes[0], bytes[1]]))
}

/// Reads a question with one name and no compression.
pub fn parse_question(buf: &[u8]) -> Result<Question, NoQuestion> {
    let (Some(id), Some(flags), Some(count)) = (u16_at(buf, 0), u16_at(buf, 2), u16_at(buf, 4))
    else {
        return Err(NoQuestion::Drop);
    };
    if buf.len() < 12 || flags & 0x8000 != 0 {
        return Err(NoQuestion::Drop);
    }
    let bad = Err(NoQuestion::Format(id));
    if flags & 0x7800 != 0 || count != 1 {
        return bad;
    }
    let mut at = 12;
    let mut text: Vec<u8> = Vec::new();
    let mut plain = true;
    loop {
        let Some(len) = buf.get(at).map(|b| *b as usize) else {
            return bad;
        };
        at += 1;
        if len == 0 {
            break;
        }
        let Some(label) = buf.get(at..at + len).filter(|_| len < 64) else {
            return bad;
        };
        at += len;
        if at - 12 > 254 {
            return bad;
        }
        // A dot inside a label is no separator of labels.
        plain &= !label.contains(&b'.');
        if !text.is_empty() {
            text.push(b'.');
        }
        text.extend_from_slice(label);
    }
    let (Some(qtype), Some(class)) = (u16_at(buf, at), u16_at(buf, at + 2)) else {
        return bad;
    };
    let name = if plain && class == IN {
        Name::from_bytes(&text)
    } else {
        None
    };
    Ok(Question {
        id,
        rd: flags & 0x0100 != 0,
        qtype,
        name,
        raw: buf[12..at + 4].to_vec(),
    })
}

fn header(id: u16, flags: u16, questions: u16, answers: u16, additional: u16) -> Vec<u8> {
    let mut out = Vec::with_capacity(512);
    for field in [id, flags, questions, answers, 0, additional] {
        out.extend_from_slice(&field.to_be_bytes());
    }
    out
}

/// The answer to a task. It holds the addresses of the question's family alone.
pub fn encode_reply(q: &Question, rcode: u8, ttl: u32, addrs: &[IpAddr]) -> Vec<u8> {
    let mut records: Vec<u8> = Vec::new();
    let mut count = 0u16;
    for addr in addrs {
        let (kind, data): (u16, Vec<u8>) = match addr {
            IpAddr::V4(a) => (A, a.octets().to_vec()),
            IpAddr::V6(a) => (AAAA, a.octets().to_vec()),
        };
        if kind != q.qtype || count as usize == MAX_ADDRS || rcode != NOERROR {
            continue;
        }
        count += 1;
        // The owner is a pointer to the name of the question, at byte 12.
        records.extend_from_slice(&[0xc0, 12]);
        records.extend_from_slice(&kind.to_be_bytes());
        records.extend_from_slice(&IN.to_be_bytes());
        records.extend_from_slice(&ttl.to_be_bytes());
        records.extend_from_slice(&(data.len() as u16).to_be_bytes());
        records.extend_from_slice(&data);
    }
    let flags = 0x8080 | if q.rd { 0x0100 } else { 0 } | (rcode & 15) as u16;
    let mut out = header(q.id, flags, 1, count, 0);
    out.extend_from_slice(&q.raw);
    out.extend_from_slice(&records);
    out
}

/// The answer to a datagram with a header and no question that parses.
pub fn encode_format_error(id: u16) -> Vec<u8> {
    header(id, 0x8080 | FORMERR as u16, 0, 0, 0)
}

/// A name in wire form and lower case: each label after its length.
fn wire(name: &Name) -> Vec<u8> {
    let mut out = Vec::with_capacity(name.as_str().len() + 2);
    for label in name.labels() {
        out.push(label.len() as u8);
        out.extend_from_slice(label.as_bytes());
    }
    out.push(0);
    out
}

/// The question to the host's nameserver, with an OPT record that states
/// `MAX_ANSWER`. Each bit of `case` sets the case of one letter of the name:
/// a nameserver repeats the question as written, and a forger who has not
/// seen the question must guess each bit.
pub fn encode_query(id: u16, name: &Name, qtype: u16, case: &[u8]) -> Vec<u8> {
    let mut out = header(id, 0x0100, 1, 0, 1);
    let mut letters = 0;
    for byte in wire(name) {
        // A length of a label is at most 63, and so is no letter.
        if byte.is_ascii_lowercase() {
            let upper = case
                .get(letters / 8)
                .is_some_and(|bits| bits >> (letters % 8) & 1 == 1);
            letters += 1;
            out.push(if upper {
                byte.to_ascii_uppercase()
            } else {
                byte
            });
        } else {
            out.push(byte);
        }
    }
    out.extend_from_slice(&qtype.to_be_bytes());
    out.extend_from_slice(&IN.to_be_bytes());
    out.push(0);
    out.extend_from_slice(&OPT.to_be_bytes());
    out.extend_from_slice(&(MAX_ANSWER as u16).to_be_bytes());
    out.extend_from_slice(&[0; 6]);
    out
}

/// What the nameserver says about one name and one type.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Answer {
    pub rcode: u8,
    /// The shortest life among the records that lead to the addresses.
    pub ttl: u32,
    pub addrs: Vec<IpAddr>,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum BadAnswer {
    /// Not the answer to this question: another id, name, case or type.
    NotOurs,
    /// The nameserver cut the answer short.
    Truncated,
    /// A length lies, or a pointer leads nowhere.
    Malformed,
}

/// Reads a name with compression (RFC 1035, section 4.1.4). It gives the name in
/// lower-case wire form, and the place after the name in the message.
/// Each pointer leads to an earlier byte, so the walk ends.
fn read_name(buf: &[u8], start: usize) -> Option<(Vec<u8>, usize)> {
    let mut out = Vec::new();
    let mut at = start;
    let mut after = None;
    let mut limit = start;
    loop {
        let len = *buf.get(at)? as usize;
        match len & 0xc0 {
            0 => {
                let label = buf.get(at + 1..at + 1 + len)?;
                out.push(len as u8);
                out.extend(label.iter().map(u8::to_ascii_lowercase));
                at += 1 + len;
                if out.len() > 255 {
                    return None;
                }
                if len == 0 {
                    return Some((out, after.unwrap_or(at)));
                }
            }
            0xc0 => {
                let to = (len & 0x3f) << 8 | *buf.get(at + 1)? as usize;
                if to >= limit {
                    return None;
                }
                after = after.or(Some(at + 2));
                limit = to;
                at = to;
            }
            _ => return None,
        }
    }
}

/// Reads the answer to `query`, which `encode_query` made. The answer has the
/// id of the query, and its question byte for byte: the name in the same
/// case, the type and the class. It follows a chain of CNAME records inside
/// the answer, and gives the addresses at its end.
pub fn parse_answer(buf: &[u8], query: &[u8]) -> Result<Answer, BadAnswer> {
    let bad = BadAnswer::Malformed;
    if buf.len() < 12 {
        return Err(bad);
    }
    let flags = u16_at(buf, 2).ok_or(bad)?;
    if buf[..2] != query[..2] || flags & 0x8000 == 0 || flags & 0x7800 != 0 {
        return Err(BadAnswer::NotOurs);
    }
    if u16_at(buf, 4) != Some(1) {
        return Err(bad);
    }
    // The question of a query has no pointer, so its name ends at its first zero.
    let end = 12 + query[12..].iter().position(|byte| *byte == 0).ok_or(bad)? + 5;
    let question = query.get(12..end).ok_or(bad)?;
    let (asked, mut at) = read_name(buf, 12).ok_or(bad)?;
    if buf.get(12..end) != Some(question) || at + 4 != end {
        return Err(BadAnswer::NotOurs);
    }
    let qtype = u16_at(query, at).ok_or(bad)?;
    at += 4;
    if flags & 0x0200 != 0 {
        return Err(BadAnswer::Truncated);
    }
    let rcode = (flags & 15) as u8;
    let count = u16_at(buf, 6).ok_or(bad)?;
    // Owner, type, life, and the place and length of the data.
    let mut records: Vec<(Vec<u8>, u16, u32, usize, usize)> = Vec::new();
    for _ in 0..count {
        let (owner, next) = read_name(buf, at).ok_or(bad)?;
        let kind = u16_at(buf, next).ok_or(bad)?;
        let class = u16_at(buf, next + 2).ok_or(bad)?;
        let ttl = (u16_at(buf, next + 4).ok_or(bad)? as u32) << 16
            | u16_at(buf, next + 6).ok_or(bad)? as u32;
        let len = u16_at(buf, next + 8).ok_or(bad)? as usize;
        let data = next + 10;
        if data + len > buf.len() {
            return Err(bad);
        }
        at = data + len;
        if class == IN {
            records.push((owner, kind, ttl, data, len));
        }
    }
    let mut owner = asked;
    let mut ttl = u32::MAX;
    // Each step uses one CNAME record and removes it, so a loop of names ends.
    while let Some(i) = records.iter().position(|r| r.1 == CNAME && r.0 == owner) {
        let (_, _, life, data, len) = records.swap_remove(i);
        let (target, end) = read_name(buf, data).ok_or(bad)?;
        if end != data + len {
            return Err(bad);
        }
        owner = target;
        ttl = ttl.min(life);
    }
    let mut addrs = Vec::new();
    for (_, _, life, data, len) in records.iter().filter(|r| r.1 == qtype && r.0 == owner) {
        let bytes = &buf[*data..*data + *len];
        let addr = match qtype {
            A => IpAddr::from(<[u8; 4]>::try_from(bytes).map_err(|_| bad)?),
            AAAA => IpAddr::from(<[u8; 16]>::try_from(bytes).map_err(|_| bad)?),
            _ => continue,
        };
        ttl = ttl.min(*life);
        if !addrs.contains(&addr) {
            addrs.push(addr);
        }
    }
    Ok(Answer {
        rcode,
        ttl: if addrs.is_empty() { 0 } else { ttl },
        addrs,
    })
}

#[cfg(test)]
pub mod tests {
    use super::*;

    fn name(text: &str) -> Name {
        Name::parse(text).unwrap()
    }

    /// A question as a stub resolver writes it.
    pub fn question(id: u16, text: &[&[u8]], qtype: u16) -> Vec<u8> {
        let mut q = header(id, 0x0100, 1, 0, 0);
        for label in text {
            q.push(label.len() as u8);
            q.extend_from_slice(label);
        }
        q.push(0);
        q.extend_from_slice(&qtype.to_be_bytes());
        q.extend_from_slice(&IN.to_be_bytes());
        q
    }

    /// One record of an answer.
    pub fn record(owner: &[u8], kind: u16, ttl: u32, data: &[u8]) -> Vec<u8> {
        let mut r = owner.to_vec();
        r.extend_from_slice(&kind.to_be_bytes());
        r.extend_from_slice(&IN.to_be_bytes());
        r.extend_from_slice(&ttl.to_be_bytes());
        r.extend_from_slice(&(data.len() as u16).to_be_bytes());
        r.extend_from_slice(data);
        r
    }

    /// An answer of a nameserver to `query`, with these records.
    pub fn answer(query: &[u8], rcode: u8, records: &[Vec<u8>]) -> Vec<u8> {
        let end = 12 + query[12..].iter().position(|b| *b == 0).unwrap() + 5;
        let mut a = query[..end].to_vec();
        a[2] = 0x81;
        a[3] = 0x80 | rcode;
        a[6..8].copy_from_slice(&(records.len() as u16).to_be_bytes());
        a[10..12].copy_from_slice(&[0, 0]);
        for r in records {
            a.extend_from_slice(r);
        }
        a
    }

    #[test]
    fn question_of_a_task() {
        let raw = question(0x1234, &[b"wWw", b"Example", b"COM"], A);
        let q = parse_question(&raw).unwrap();
        assert_eq!((q.id, q.rd, q.qtype), (0x1234, true, A));
        assert_eq!(q.name, Some(name("www.example.com")));
        // The answer repeats the question as written, and points at it.
        let reply = encode_reply(
            &q,
            NOERROR,
            60,
            &[
                "1.2.3.4".parse().unwrap(),
                "::1".parse().unwrap(),
                "5.6.7.8".parse().unwrap(),
            ],
        );
        assert_eq!(
            &reply[..12],
            &[0x12, 0x34, 0x81, 0x80, 0, 1, 0, 2, 0, 0, 0, 0]
        );
        assert_eq!(&reply[12..raw.len()], &raw[12..]);
        let parsed = parse_answer(&reply, &raw).unwrap();
        assert_eq!(
            parsed,
            Answer {
                rcode: 0,
                ttl: 60,
                addrs: vec!["1.2.3.4".parse().unwrap(), "5.6.7.8".parse().unwrap()]
            }
        );
        // An error carries no record.
        let refused = encode_reply(&q, NXDOMAIN, 60, &["1.2.3.4".parse().unwrap()]);
        assert_eq!(refused.len(), raw.len());
        assert_eq!(refused[3] & 15, NXDOMAIN);
        // An answer with the most addresses stays under 512 bytes, for a name of full length.
        let long: Vec<&[u8]> = vec![&[b'a'; 63], &[b'b'; 63], &[b'c'; 63], &[b'd'; 61]];
        let q = parse_question(&question(1, &long, AAAA)).unwrap();
        assert_eq!(q.name.as_ref().unwrap().as_str().len(), 253);
        let many: Vec<IpAddr> = (0..40u16)
            .map(|i| IpAddr::from([0x2606, 0, 0, 0, 0, 0, 0, i]))
            .collect();
        let reply = encode_reply(&q, NOERROR, 1, &many);
        assert!(reply.len() <= 512, "{}", reply.len());
        assert_eq!(
            parse_answer(
                &reply,
                &encode_query(1, q.name.as_ref().unwrap(), AAAA, &[])
            )
            .unwrap()
            .addrs
            .len(),
            MAX_ADDRS
        );
    }

    #[test]
    fn questions_with_no_canonical_name() {
        for labels in [
            &[&b"a.b"[..], b"example"][..],
            &[b"b\xc3\xbccher", b"example"],
            &[b"a b", b"c"],
            &[],
        ] {
            let q = parse_question(&question(7, labels, A)).unwrap();
            assert_eq!(q.name, None, "{labels:?}");
            assert_eq!(encode_reply(&q, NXDOMAIN, 0, &[])[3] & 15, NXDOMAIN);
        }
        let mut chaos = question(7, &[b"version", b"bind"], 16);
        let at = chaos.len() - 1;
        chaos[at] = 3;
        assert_eq!(parse_question(&chaos).unwrap().name, None);
    }

    #[test]
    fn hostile_questions() {
        let good = question(9, &[b"a", b"example"], A);
        assert!(parse_question(&good).is_ok());
        for cut in 0..good.len() {
            let want = if cut < 12 {
                NoQuestion::Drop
            } else {
                NoQuestion::Format(9)
            };
            assert_eq!(parse_question(&good[..cut]), Err(want), "{cut}");
        }
        // Bytes after the question, such as an OPT record, are not read.
        assert!(parse_question(&[good.clone(), vec![0xff; 30]].concat()).is_ok());
        let mut answer = good.clone();
        answer[2] |= 0x80;
        assert_eq!(parse_question(&answer), Err(NoQuestion::Drop));
        let mut status = good.clone();
        status[2] |= 0x10;
        assert_eq!(parse_question(&status), Err(NoQuestion::Format(9)));
        for count in [0u8, 2] {
            let mut bad = good.clone();
            bad[5] = count;
            assert_eq!(parse_question(&bad), Err(NoQuestion::Format(9)));
        }
        // A pointer in the name, a label of 64, a length beyond the end, a name too long.
        let mut pointer = good.clone();
        pointer[12] = 0xc0;
        assert_eq!(parse_question(&pointer), Err(NoQuestion::Format(9)));
        let mut long_label = good.clone();
        long_label[12] = 64;
        long_label.extend([b'a'; 80]);
        assert_eq!(parse_question(&long_label), Err(NoQuestion::Format(9)));
        let mut lie = good.clone();
        lie[12] = 63;
        assert_eq!(parse_question(&lie), Err(NoQuestion::Format(9)));
        let labels: Vec<&[u8]> = vec![&[b'a'; 63]; 5];
        assert_eq!(
            parse_question(&question(9, &labels, A)),
            Err(NoQuestion::Format(9))
        );
        let mut noise = 0x9e3779b97f4a7c15u64;
        for len in 0..600 {
            let bytes: Vec<u8> = (0..len)
                .map(|_| {
                    noise = noise
                        .wrapping_mul(6364136223846793005)
                        .wrapping_add(1442695040888963407);
                    (noise >> 56) as u8
                })
                .collect();
            let _ = parse_question(&bytes);
            let _ = parse_answer(&bytes, &encode_query(0, &name("a.example"), A, &[]));
        }
    }

    #[test]
    fn query_and_answer() {
        let n = name("www.example.com");
        let query = encode_query(0xbeef, &n, A, &[]);
        // A nameserver reads the query as a question.
        let q = parse_question(&query).unwrap();
        assert_eq!(
            (q.id, q.rd, q.qtype, q.name),
            (0xbeef, true, A, Some(n.clone()))
        );
        let own = &[0xc0, 12][..];
        let a = answer(
            &query,
            0,
            &[
                record(own, A, 300, &[93, 184, 216, 34]),
                record(own, A, 200, &[93, 184, 216, 35]),
                record(own, A, 400, &[93, 184, 216, 34]),
            ],
        );
        let parsed = parse_answer(&a, &encode_query(0xbeef, &n, A, &[])).unwrap();
        assert_eq!(
            parsed,
            Answer {
                rcode: 0,
                ttl: 200,
                addrs: vec![
                    "93.184.216.34".parse().unwrap(),
                    "93.184.216.35".parse().unwrap()
                ]
            }
        );
        // Another id, another name, another type, a question: not ours.
        assert_eq!(
            parse_answer(&a, &encode_query(0xbeee, &n, A, &[])),
            Err(BadAnswer::NotOurs)
        );
        assert_eq!(
            parse_answer(&a, &encode_query(0xbeef, &name("www.example.org"), A, &[])),
            Err(BadAnswer::NotOurs)
        );
        assert_eq!(
            parse_answer(&a, &encode_query(0xbeef, &n, AAAA, &[])),
            Err(BadAnswer::NotOurs)
        );
        assert_eq!(
            parse_answer(&query, &encode_query(0xbeef, &n, A, &[])),
            Err(BadAnswer::NotOurs)
        );
        // The answer has the name in the case of the question, letter by letter.
        let mut upper = a.clone();
        upper[13..16].make_ascii_uppercase();
        assert_eq!(parse_answer(&upper, &query), Err(BadAnswer::NotOurs));
        let cased = encode_query(0xbeef, &n, A, &[0b101, 0x10]);
        assert_eq!(&cased[12..29], b"\x03WwW\x07example\x03coM\x00");
        assert_eq!(parse_answer(&a, &cased), Err(BadAnswer::NotOurs));
        let in_case = answer(
            &cased,
            0,
            &[record(&[0xc0, 12], A, 60, &[93, 184, 216, 34])],
        );
        assert_eq!(parse_answer(&in_case, &cased).unwrap().addrs.len(), 1);
        assert_eq!(parse_answer(&in_case, &query), Err(BadAnswer::NotOurs));
        let mut cut = a.clone();
        cut[2] |= 2;
        assert_eq!(
            parse_answer(&cut, &encode_query(0xbeef, &n, A, &[])),
            Err(BadAnswer::Truncated)
        );
        let gone = answer(&query, NXDOMAIN, &[]);
        assert_eq!(
            parse_answer(&gone, &encode_query(0xbeef, &n, A, &[])),
            Ok(Answer {
                rcode: NXDOMAIN,
                ttl: 0,
                addrs: vec![]
            })
        );
    }

    #[test]
    fn a_chain_of_cnames() {
        let n = name("www.example.com");
        let query = encode_query(5, &n, AAAA, &[]);
        let own = &[0xc0, 12][..];
        // www.example.com -> edge.cdn.test -> a.edge.cdn.test, records out of order.
        let edge = b"\x04edge\x03cdn\x04test\x00";
        let a_edge = b"\x01a\x04EDGE\x03cdn\x04test\x00";
        let v6 = "2606:2800:220:1::1"
            .parse::<std::net::Ipv6Addr>()
            .unwrap()
            .octets();
        let records = [
            record(a_edge, AAAA, 30, &v6),
            record(edge, CNAME, 20, a_edge),
            record(own, CNAME, 500, edge),
            // A record of another owner and one of another type do not count.
            record(b"\x05other\x04test\x00", AAAA, 1, &[0; 16]),
            record(a_edge, A, 1, &[1, 2, 3, 4]),
        ];
        let parsed = parse_answer(&answer(&query, 0, &records), &query).unwrap();
        assert_eq!(
            parsed,
            Answer {
                rcode: 0,
                ttl: 20,
                addrs: vec![IpAddr::from(v6)]
            }
        );
        // A chain with no address at its end, and a loop of two names.
        let dangling = parse_answer(&answer(&query, 0, &records[1..3]), &query).unwrap();
        assert!(dangling.addrs.is_empty());
        let round = [
            record(own, CNAME, 5, edge),
            record(edge, CNAME, 5, b"\x03www\x07example\x03com\x00"),
        ];
        assert!(parse_answer(&answer(&query, 0, &round), &query)
            .unwrap()
            .addrs
            .is_empty());
    }

    #[test]
    fn hostile_answers() {
        let n = name("a.example");
        let query = encode_query(5, &n, A, &[]);
        let own = &[0xc0, 12][..];
        let good = answer(&query, 0, &[record(own, A, 9, &[1, 2, 3, 4])]);
        assert!(parse_answer(&good, &encode_query(5, &n, A, &[])).is_ok());
        for cut in 0..good.len() {
            assert!(
                parse_answer(&good[..cut], &encode_query(5, &n, A, &[])).is_err(),
                "{cut}"
            );
        }
        // The count says more records than the message holds.
        let mut more = good.clone();
        more[7] = 200;
        assert_eq!(
            parse_answer(&more, &encode_query(5, &n, A, &[])),
            Err(BadAnswer::Malformed)
        );
        // An address of the wrong length.
        let short = answer(&query, 0, &[record(own, A, 9, &[1, 2, 3])]);
        assert_eq!(
            parse_answer(&short, &encode_query(5, &n, A, &[])),
            Err(BadAnswer::Malformed)
        );
        // The length of the data runs beyond the end.
        let mut lie = good.clone();
        let at = lie.len() - 5;
        lie[at] = 200;
        assert_eq!(
            parse_answer(&lie, &encode_query(5, &n, A, &[])),
            Err(BadAnswer::Malformed)
        );
        // A pointer to itself, a pointer forward, two pointers in a ring, a reserved label type.
        let at = good.len() - 16;
        assert_eq!(&good[at..at + 2], own);
        for owner in [[0xc0, at as u8], [0xc0, 0xff], [0x80, 12], [0x40, 12]] {
            let mut bad = good.clone();
            bad[at..at + 2].copy_from_slice(&owner);
            assert_eq!(
                parse_answer(&bad, &encode_query(5, &n, A, &[])),
                Err(BadAnswer::Malformed),
                "{owner:?}"
            );
        }
        // A CNAME whose data is longer than its name, and one that points at itself.
        let junk = answer(&query, 0, &[record(own, CNAME, 9, b"\x01b\x00\x00")]);
        assert_eq!(
            parse_answer(&junk, &encode_query(5, &n, A, &[])),
            Err(BadAnswer::Malformed)
        );
        let ring = answer(
            &query,
            0,
            &[record(own, CNAME, 9, own), record(own, CNAME, 9, own)],
        );
        assert!(parse_answer(&ring, &encode_query(5, &n, A, &[]))
            .unwrap()
            .addrs
            .is_empty());
        // A name of labels that never ends, by a chain of pointers that go back.
        let mut deep = good[..query.len() - 11].to_vec();
        deep[7] = 1;
        let start = deep.len();
        for i in 0..2000usize {
            let to = if i == 0 { 12 } else { start + (i - 1) * 4 };
            deep.extend_from_slice(&[1, b'x', 0xc0 | (to >> 8) as u8, to as u8]);
        }
        let _ = parse_answer(&deep, &encode_query(5, &n, A, &[]));
        assert!(read_name(&deep, deep.len() - 4).is_none());
    }
}
