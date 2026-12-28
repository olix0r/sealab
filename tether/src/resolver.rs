//! The resolver: it asks the host's nameserver, and reads its answers.

#![forbid(unsafe_code)]

use crate::confine::{self, Who};
use crate::dns::{self, Answer, BadAnswer};
use crate::name::Name;
use crate::sys;
use crate::wire::{Chan, Down, Up};
use socket2::{Domain, Protocol, Socket, Type};
use std::io::{self, Write};
use std::net::{IpAddr, SocketAddr, UdpSocket};
use std::os::fd::{AsFd, OwnedFd};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::Arc;
use std::thread;
use std::time::{Duration, Instant};

/// How long a nameserver has for one answer.
pub const PATIENCE: Duration = Duration::from_secs(2);

/// The most questions that wait for a nameserver at one time. The opener
/// holds fewer. A question beyond this number gets no answer.
pub const MAX_QUESTIONS: usize = 1024;

const FAILED: Answer = Answer {
    rcode: dns::SERVFAIL,
    ttl: 0,
    addrs: Vec::new(),
};

/// Asks the nameserver at the far end of `server` once. The id and the case
/// of each letter of the name are random, and the answer repeats both.
fn ask(server: &UdpSocket, name: &Name, qtype: u16) -> Answer {
    // Two bytes for the id, and one bit for each letter of the longest name.
    let mut random = [0u8; 2 + 32];
    if sys::random(&mut random).is_err() {
        return FAILED;
    }
    let id = u16::from_ne_bytes([random[0], random[1]]);
    let query = dns::encode_query(id, name, qtype, &random[2..]);
    if server.send(&query).is_err() {
        return FAILED;
    }
    let mut buf = [0u8; 4096];
    let deadline = Instant::now() + PATIENCE;
    loop {
        let left = deadline.saturating_duration_since(Instant::now());
        if left.is_zero() || server.set_read_timeout(Some(left)).is_err() {
            return FAILED;
        }
        // `recvmsg`: the filter of this process has no other call that receives.
        let Ok((len, _)) = sys::recv(server.as_fd(), &mut buf) else {
            return FAILED;
        };
        match dns::parse_answer(&buf[..len], &query) {
            Ok(answer) => return answer,
            // The nameserver cuts its answer short.
            Err(BadAnswer::Truncated) => return FAILED,
            // An answer to another question, or bytes that are no answer.
            // The answer to this question may follow.
            Err(BadAnswer::NotOurs | BadAnswer::Malformed) => continue,
        }
    }
}

/// Answers each question of the opener until the opener is gone. A question
/// comes with one socket, which the opener made for it and connected to a
/// nameserver. Each question has a thread, so no question waits for another.
pub fn serve(chan: Chan) -> io::Result<()> {
    let chan = Arc::new(chan);
    let waiting = Arc::new(AtomicUsize::new(0));
    while let Some((bytes, mut passed)) = chan.recv()? {
        let Ok(Up::Ask { id, qtype, name }) = Up::decode(&bytes) else {
            continue;
        };
        if passed.len() != 1 || waiting.fetch_add(1, Ordering::SeqCst) >= MAX_QUESTIONS {
            if passed.len() == 1 {
                waiting.fetch_sub(1, Ordering::SeqCst);
            }
            continue;
        }
        let server = UdpSocket::from(passed.remove(0));
        let (chan, count) = (Arc::clone(&chan), Arc::clone(&waiting));
        let started = thread::Builder::new()
            .stack_size(128 * 1024)
            .spawn(move || {
                let answer = ask(&server, &name, qtype);
                let _ = chan.send_plain(
                    &Down::Answer {
                        id,
                        rcode: answer.rcode,
                        ttl: answer.ttl,
                        addrs: answer.addrs,
                    }
                    .encode(),
                );
                count.fetch_sub(1, Ordering::SeqCst);
            });
        if started.is_err() {
            waiting.fetch_sub(1, Ordering::SeqCst);
        }
    }
    Ok(())
}

/// The process: `sealab-tether resolver OPENER READY`. It makes no socket: each
/// socket to a nameserver comes from the opener.
pub fn main(args: &[String], confined: bool) -> Result<(), String> {
    let fd = |at: usize| -> Result<_, String> {
        let number = args
            .get(at)
            .and_then(|text| text.parse().ok())
            .ok_or("the resolver takes two descriptors")?;
        sys::inherited(number).map_err(|e| format!("descriptor {number}: {e}"))
    };
    let chan = Chan::from_fd(fd(0)?);
    let mut ready = std::fs::File::from(fd(1)?);
    sys::die_with_parent().map_err(|e| e.to_string())?;
    sys::raise_nofile().map_err(|e| format!("the limit of descriptors: {e}"))?;
    confine::enter(Who::Resolver, &[], confined)?;
    ready.write_all(b"r").map_err(|e| e.to_string())?;
    drop(ready);
    serve(chan).map_err(|e| e.to_string())
}

/// A new UDP socket, connected to `nameserver`. The kernel gives it a new
/// port, and drops a datagram from any other source. The opener makes one
/// for each question: the resolver has no call that makes a socket.
pub fn socket_to(nameserver: SocketAddr) -> io::Result<OwnedFd> {
    let socket = Socket::new(
        Domain::for_address(nameserver),
        Type::DGRAM,
        Some(Protocol::UDP),
    )?;
    socket.connect(&nameserver.into())?;
    Ok(socket.into())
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

    /// The thread of a scripted nameserver, which the drop of this ends.
    pub struct Nameserver(pub SocketAddr);

    impl Drop for Nameserver {
        fn drop(&mut self) {
            // A datagram with no byte is no question: it ends the thread.
            let end = UdpSocket::bind("127.0.0.1:0").unwrap();
            end.send_to(&[], self.0).unwrap();
        }
    }

    /// A nameserver on loopback that answers each question with `script`.
    pub fn nameserver(
        script: impl Fn(&dns::Question, &[u8]) -> Vec<Vec<u8>> + Send + 'static,
    ) -> Nameserver {
        nameserver_from(move |_, question, query| script(question, query))
    }

    /// A nameserver whose script also gets the address that asks.
    pub fn nameserver_from(
        script: impl Fn(SocketAddr, &dns::Question, &[u8]) -> Vec<Vec<u8>> + Send + 'static,
    ) -> Nameserver {
        let socket = UdpSocket::bind("127.0.0.1:0").unwrap();
        let addr = socket.local_addr().unwrap();
        thread::spawn(move || {
            let mut buf = [0u8; 2048];
            while let Ok((len @ 1.., from)) = socket.recv_from(&mut buf) {
                let query = &buf[..len];
                let question = dns::parse_question(query).unwrap();
                for reply in script(from, &question, query) {
                    socket.send_to(&reply, from).unwrap();
                }
            }
        });
        Nameserver(addr)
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

    fn asks(server: SocketAddr, text: &str) -> Answer {
        ask(
            &UdpSocket::from(socket_to(server).unwrap()),
            &name(text),
            dns::A,
        )
    }

    #[test]
    fn asks_and_reads() {
        let server = nameserver(script);
        assert_eq!(
            asks(server.0, "ok.test"),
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
            asks(server.0, "www.test").addrs,
            vec!["93.184.216.35".parse::<IpAddr>().unwrap()]
        );
        assert_eq!(asks(server.0, "no.test").rcode, dns::NXDOMAIN);
    }

    #[test]
    fn a_forged_answer_does_not_pass() {
        // Before the true answer: one with another id, one for another name,
        // one with the name in another case, and noise.
        let server = nameserver(|question, query| {
            let own = &[0xc0, 12][..];
            let forged = [record(own, dns::A, 60, &[6, 6, 6, 6])];
            let mut other_id = answer(query, 0, &forged);
            other_id[1] ^= 1;
            let evil = Name::parse("evil.test").unwrap();
            let other_name = answer(
                &dns::encode_query(question.id, &evil, dns::A, &[]),
                0,
                &forged,
            );
            let mut other_case = answer(query, 0, &forged);
            other_case[13] ^= 0x20;
            vec![
                other_id,
                other_name,
                other_case,
                vec![0xff; 5],
                answer(query, 0, &[record(own, dns::A, 60, &[93, 184, 216, 34])]),
            ]
        });
        let got = asks(server.0, "ok.test");
        assert_eq!(got.addrs, vec!["93.184.216.34".parse::<IpAddr>().unwrap()]);
    }

    #[test]
    fn the_case_of_a_question_is_random() {
        let seen = Arc::new(std::sync::Mutex::new(Vec::new()));
        let names = Arc::clone(&seen);
        let server = nameserver(move |question, query| {
            names.lock().unwrap().push(query[12..25].to_vec());
            script(question, query)
        });
        for _ in 0..8 {
            assert_eq!(asks(server.0, "abcdefgh.test").rcode, dns::NXDOMAIN);
        }
        let mut seen = seen.lock().unwrap().clone();
        assert!(seen
            .iter()
            .all(|name| name.eq_ignore_ascii_case(b"\x08abcdefgh\x04tes")));
        seen.sort();
        seen.dedup();
        // Eight questions of twelve random bits each: two are the same once in 600.
        assert!(seen.len() >= 7, "{seen:?}");
    }

    #[test]
    fn a_failing_nameserver_gets_one_question() {
        let count = Arc::new(AtomicUsize::new(0));
        let counts = Arc::clone(&count);
        let failing = nameserver(move |question, query| {
            if question.name.as_ref().map(Name::as_str) != Some("ok.test") {
                return vec![answer(query, dns::NXDOMAIN, &[])];
            }
            counts.fetch_add(1, Ordering::SeqCst);
            vec![answer(query, dns::SERVFAIL, &[])]
        });
        assert_eq!(asks(failing.0, "ok.test").rcode, dns::SERVFAIL);
        // The nameserver reads in order: once it answers this question, it
        // has counted each one before it.
        assert_eq!(asks(failing.0, "no.test").rcode, dns::NXDOMAIN);
        assert_eq!(count.load(Ordering::SeqCst), 1);
    }

    #[test]
    fn serves_the_opener() {
        let (opener, resolver) = Chan::pair().unwrap();
        let server = nameserver(script);
        let served = thread::spawn(move || serve(resolver));
        opener.send(b"no record").unwrap();
        let ask = Up::Ask {
            id: 7,
            qtype: dns::A,
            name: name("www.test"),
        };
        // A question with no socket gets no answer.
        opener.send(&ask.encode()).unwrap();
        let socket = socket_to(server.0).unwrap();
        opener.send_with(&ask.encode(), &[socket.as_fd()]).unwrap();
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
