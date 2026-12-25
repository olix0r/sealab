//! The resolver: it asks the host's nameserver, and reads its answers.

#![forbid(unsafe_code)]

use crate::confine::{self, Who};
use crate::dns::{self, Answer, BadAnswer};
use crate::name::Name;
use crate::sys;
use crate::wire::{Chan, Down, Up};
use std::io::{self, Write};
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr, UdpSocket};
use std::os::fd::AsFd;
use std::time::{Duration, Instant};

/// How long one nameserver has for one answer.
const PATIENCE: Duration = Duration::from_secs(2);

/// One connected socket for each nameserver. The kernel drops a datagram from
/// any other source. A nameserver that no route reaches gets no socket.
pub fn connect(nameservers: &[SocketAddr]) -> Vec<UdpSocket> {
    nameservers
        .iter()
        .filter_map(|server| {
            let any: IpAddr = if server.is_ipv6() {
                Ipv6Addr::UNSPECIFIED.into()
            } else {
                Ipv4Addr::UNSPECIFIED.into()
            };
            let socket = UdpSocket::bind((any, 0)).ok()?;
            socket.connect(server).ok()?;
            Some(socket)
        })
        .collect()
}

/// Asks each nameserver in turn, twice, with a new random id for each question.
fn ask(servers: &[UdpSocket], name: &Name, qtype: u16) -> Answer {
    let mut buf = [0u8; 4096];
    for server in servers.iter().chain(servers) {
        let Ok(id) = sys::random_u16() else { continue };
        if server.send(&dns::encode_query(id, name, qtype)).is_err() {
            continue;
        }
        let deadline = Instant::now() + PATIENCE;
        loop {
            let left = deadline.saturating_duration_since(Instant::now());
            if left.is_zero() || server.set_read_timeout(Some(left)).is_err() {
                break;
            }
            // `recvmsg`: the filter of this process has no other call that receives.
            let Ok((len, _)) = sys::recv(server.as_fd(), &mut buf) else {
                break;
            };
            match dns::parse_answer(&buf[..len], id, name, qtype) {
                Ok(answer) if answer.rcode == dns::NOERROR || answer.rcode == dns::NXDOMAIN => {
                    return answer
                }
                // The nameserver fails, or cuts its answer short: the next one may not.
                Ok(_) | Err(BadAnswer::Truncated) => break,
                // A late answer to an earlier question, or bytes that are no
                // answer. The answer to this question may follow.
                Err(BadAnswer::NotOurs | BadAnswer::Malformed) => continue,
            }
        }
    }
    Answer {
        rcode: dns::SERVFAIL,
        ttl: 0,
        addrs: Vec::new(),
    }
}

/// Answers each question of the opener until the opener is gone.
pub fn serve(chan: &Chan, servers: &[UdpSocket]) -> io::Result<()> {
    while let Some((bytes, _)) = chan.recv()? {
        let Ok(Up::Ask { id, qtype, name }) = Up::decode(&bytes) else {
            continue;
        };
        let answer = ask(servers, &name, qtype);
        chan.send_plain(
            &Down::Answer {
                id,
                rcode: answer.rcode,
                ttl: answer.ttl,
                addrs: answer.addrs,
            }
            .encode(),
        )?;
    }
    Ok(())
}

/// The process: `rasta resolver NAMESERVER... OPENER READY`. Its sockets to
/// the nameservers are connected before it confines itself.
pub fn main(args: &[String], confined: bool) -> Result<(), String> {
    let Some(first_fd) = args.len().checked_sub(2) else {
        return Err("the resolver takes two descriptors".to_string());
    };
    let fd = |at: usize| -> Result<_, String> {
        let number = args
            .get(at)
            .and_then(|text| text.parse().ok())
            .ok_or("the resolver takes two descriptors")?;
        sys::inherited(number).map_err(|e| format!("descriptor {number}: {e}"))
    };
    let chan = Chan::from_fd(fd(first_fd)?);
    let mut ready = std::fs::File::from(fd(first_fd + 1)?);
    sys::die_with_parent().map_err(|e| e.to_string())?;
    let mut nameservers = Vec::new();
    for text in &args[..first_fd] {
        nameservers.push(
            text.parse::<SocketAddr>()
                .map_err(|_| format!("\"{text}\" is no address and port"))?,
        );
    }
    let servers = connect(&nameservers);
    if servers.is_empty() {
        return Err("no nameserver of the host is in reach".to_string());
    }
    confine::enter(Who::Resolver, &[], confined)?;
    ready.write_all(b"r").map_err(|e| e.to_string())?;
    drop(ready);
    serve(&chan, &servers).map_err(|e| e.to_string())
}

/// The nameservers of a `resolv.conf`. A line with a scope, or with no address, is none.
pub fn nameservers(resolv_conf: &str) -> Vec<IpAddr> {
    resolv_conf
        .lines()
        .filter_map(|line| {
            let mut words = line.split_whitespace();
            match (words.next(), words.next()) {
                (Some("nameserver"), Some(addr)) => addr.parse().ok(),
                _ => None,
            }
        })
        .collect()
}

#[cfg(test)]
pub mod tests {
    use super::*;
    use crate::dns::tests::{answer, record};
    use std::thread;

    #[test]
    fn nameservers_of_a_file() {
        let text = "# made by a manager\nsearch example.com\nnameserver 127.0.0.53\n nameserver\t2001:4860:4860::8888 # v6\nnameserver fe80::1%eth0\nnameserver\nnameserver not-an-address\noptions edns0\nnameserver 9.9.9.9";
        let want: Vec<IpAddr> = ["127.0.0.53", "2001:4860:4860::8888", "9.9.9.9"]
            .iter()
            .map(|a| a.parse().unwrap())
            .collect();
        assert_eq!(nameservers(text), want);
        assert!(nameservers("").is_empty());
        assert!(nameservers(&"nameserver ".repeat(10_000)).is_empty());
        assert!(nameservers("nameserver \u{0}\n\u{feff}nameserver 1.1.1.1").is_empty());
    }

    /// A nameserver on loopback that answers each question with `script`.
    pub fn nameserver(
        script: impl Fn(&dns::Question, &[u8]) -> Vec<Vec<u8>> + Send + 'static,
    ) -> SocketAddr {
        let socket = UdpSocket::bind("127.0.0.1:0").unwrap();
        let addr = socket.local_addr().unwrap();
        thread::spawn(move || {
            let mut buf = [0u8; 2048];
            while let Ok((len, from)) = socket.recv_from(&mut buf) {
                let query = &buf[..len];
                let question = dns::parse_question(query).unwrap();
                for reply in script(&question, query) {
                    socket.send_to(&reply, from).unwrap();
                }
            }
        });
        addr
    }

    /// The addresses of `ok.test`, a chain for `www.test`, and no other name.
    pub fn script(question: &dns::Question, query: &[u8]) -> Vec<Vec<u8>> {
        let own = &[0xc0, 12][..];
        let name = question.name.as_ref().map(Name::as_str);
        match (name, question.qtype) {
            (Some("ok.test"), dns::A) => vec![answer(
                query,
                0,
                &[
                    record(own, dns::A, 60, &[93, 184, 216, 34]),
                    record(own, dns::A, 60, &[10, 0, 0, 7]),
                ],
            )],
            (Some("ok.test"), dns::AAAA) => vec![answer(query, 0, &[])],
            (Some("www.test"), dns::A) => {
                let edge = b"\x04edge\x04test\x00";
                vec![answer(
                    query,
                    0,
                    &[
                        record(own, dns::CNAME, 60, edge),
                        record(edge, dns::A, 30, &[93, 184, 216, 35]),
                    ],
                )]
            }
            _ => vec![answer(query, dns::NXDOMAIN, &[])],
        }
    }

    fn name(text: &str) -> Name {
        Name::parse(text).unwrap()
    }

    #[test]
    fn asks_and_reads() {
        let servers = connect(&[nameserver(script)]);
        let got = ask(&servers, &name("ok.test"), dns::A);
        assert_eq!(
            got,
            Answer {
                rcode: 0,
                ttl: 60,
                addrs: vec![
                    "93.184.216.34".parse().unwrap(),
                    "10.0.0.7".parse().unwrap()
                ]
            }
        );
        assert_eq!(
            ask(&servers, &name("www.test"), dns::A).addrs,
            vec!["93.184.216.35".parse::<IpAddr>().unwrap()]
        );
        assert_eq!(ask(&servers, &name("no.test"), dns::A).rcode, dns::NXDOMAIN);
    }

    #[test]
    fn a_forged_answer_does_not_pass() {
        // Before the true answer: one with another id, one for another name, and noise.
        let server = nameserver(|question, query| {
            let own = &[0xc0, 12][..];
            let mut other_id = answer(query, 0, &[record(own, dns::A, 60, &[6, 6, 6, 6])]);
            other_id[1] ^= 1;
            let other_name = answer(
                &dns::encode_query(question.id, &Name::parse("evil.test").unwrap(), dns::A),
                0,
                &[record(own, dns::A, 60, &[6, 6, 6, 6])],
            );
            vec![
                other_id,
                other_name,
                vec![0xff; 5],
                answer(query, 0, &[record(own, dns::A, 60, &[93, 184, 216, 34])]),
            ]
        });
        let got = ask(&connect(&[server]), &name("ok.test"), dns::A);
        assert_eq!(got.addrs, vec!["93.184.216.34".parse::<IpAddr>().unwrap()]);
    }

    #[test]
    fn a_dead_nameserver_gives_way_to_the_next() {
        let dead = UdpSocket::bind("127.0.0.1:0")
            .unwrap()
            .local_addr()
            .unwrap();
        let servers = connect(&[dead, nameserver(script)]);
        assert_eq!(servers.len(), 2);
        assert_eq!(ask(&servers, &name("ok.test"), dns::A).addrs.len(), 2);
        // A nameserver that answers with a failure, and none after it.
        let failing = nameserver(|_, query| vec![answer(query, dns::SERVFAIL, &[])]);
        assert_eq!(
            ask(&connect(&[failing]), &name("ok.test"), dns::A).rcode,
            dns::SERVFAIL
        );
    }

    #[test]
    fn serves_the_opener() {
        let (opener, resolver) = Chan::pair().unwrap();
        let servers = connect(&[nameserver(script)]);
        let served = thread::spawn(move || serve(&resolver, &servers));
        opener.send(b"no record").unwrap();
        opener
            .send(
                &Up::Ask {
                    id: 7,
                    qtype: dns::A,
                    name: name("www.test"),
                }
                .encode(),
            )
            .unwrap();
        let (bytes, _) = opener.recv().unwrap().unwrap();
        assert_eq!(
            Down::decode(&bytes),
            Ok(Down::Answer {
                id: 7,
                rcode: 0,
                ttl: 30,
                addrs: vec!["93.184.216.35".parse().unwrap()]
            })
        );
        drop(opener);
        served.join().unwrap().unwrap();
    }
}
