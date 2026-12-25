//! The opener: it holds the set, decides each opening, and connects each
//! socket of the host. It passes the two sockets of an opening to the mover
//! and keeps neither. It reads no byte of a connection: it calls no `read`
//! and no `recv` on a socket of an opening.

#![forbid(unsafe_code)]

use crate::allow::Set;
use crate::confine::{self, Who};
use crate::decide::{
    decide, keeps, lookup, maps_name, plain, Hello, Lookup, Opening, Transport, Verdict, Why,
    World, HOST_NAME, HOST_V4, HOST_V6,
};
use crate::dns;
use crate::facts::Facts;
use crate::join::{prepare, reset};
use crate::name::Name;
use crate::netlink::Routes;
use crate::resolver;
use crate::sys;
use crate::wire::{Chan, Down, Move, Moved, Up};
use serde_json::Value;
use socket2::{Domain, Protocol, Socket, Type};
use std::collections::{HashMap, VecDeque};
use std::io::{self, Write};
use std::net::{IpAddr, SocketAddr, TcpStream};
use std::os::fd::{AsFd, OwnedFd};
use std::sync::atomic::{AtomicU32, AtomicU64, AtomicUsize, Ordering};
use std::sync::mpsc::{self, Receiver, Sender, SyncSender};
use std::sync::{Arc, Mutex, MutexGuard};
use std::thread;
use std::time::{Duration, Instant};

/// How long the gate has for the hello, and then for the socket.
const HELLO_WAIT: Duration = Duration::from_secs(15);
const SOCKET_WAIT: Duration = Duration::from_secs(5);
/// How long a host of the outside has to accept a connection.
const CONNECT_WAIT: Duration = Duration::from_secs(10);

/// The most openings between the gate's record and the mover's close, and the
/// most questions at one time. A gate that asks for more gets refusals.
const MAX_CONNECTIONS: usize = 4096;
const MAX_QUESTIONS: usize = 256;
/// The descriptors of a process beside those of its openings: its own
/// sockets, and one socket for each question that waits.
const SPARE: u64 = MAX_QUESTIONS as u64 + 64;

/// The most openings at one time that a process with this limit of open
/// descriptors holds. An opening costs the mover two descriptors, and the
/// opener two until the mover has them.
pub fn openings(limit: u64) -> usize {
    MAX_CONNECTIONS.min((limit.saturating_sub(SPARE) / 2) as usize)
}
/// The time that one question of a task has in all.
const QUESTION_TIME: Duration = Duration::from_secs(5);
/// The most refusals and answers of the reader that wait for their send.
const MAX_QUEUED: usize = 4096;

/// The life, in seconds, of the answer for the name of the host. The answer is fixed.
const HOST_TTL: u32 = 60;

/// The name map: what the resolver gave for each name that an allowance
/// states, for the life of the task. It keeps the last addresses of a name.
#[derive(Default)]
struct Names {
    by_name: HashMap<Name, VecDeque<IpAddr>>,
    order: VecDeque<Name>,
}

impl Names {
    const MAX_NAMES: usize = 4096;
    const MAX_ADDRS: usize = 64;

    fn add(&mut self, name: &Name, addrs: &[IpAddr]) {
        if !self.by_name.contains_key(name) {
            if self.order.len() == Names::MAX_NAMES {
                if let Some(oldest) = self.order.pop_front() {
                    self.by_name.remove(&oldest);
                }
            }
            self.order.push_back(name.clone());
        }
        let known = self.by_name.entry(name.clone()).or_default();
        for addr in addrs {
            if !known.contains(addr) {
                if known.len() == Names::MAX_ADDRS {
                    known.pop_front();
                }
                known.push_back(*addr);
            }
        }
    }
}

/// What the gate sends for one connection after its first record.
enum Later {
    Hello(Hello),
    Sock(OwnedFd),
}

/// An opening that the mover holds: the fields of its `close`, and its start.
struct Moving {
    fields: Vec<(&'static str, Value)>,
    started: Instant,
}

/// What the resolver says of one question: the code, the life, the addresses.
type Answered = (u8, u32, Vec<IpAddr>);

pub struct Opener {
    set: Set,
    gate: Arc<Chan>,
    /// The most openings at one time.
    pub most: usize,
    /// The records of the reader of the gate's records, for the thread that
    /// sends them. The reader never waits for a send: the gate may wait for
    /// this reader at the same moment. With a full queue it drops the record.
    queue: SyncSender<Vec<u8>>,
    /// The other end of the queue, until `serve` starts the thread. The
    /// process has one thread until it is confined.
    queued: Mutex<Option<Receiver<Vec<u8>>>>,
    resolver: Chan,
    /// The host's nameservers, in the order of their use.
    nameservers: Vec<SocketAddr>,
    /// The questions that wait for the resolver, by the opener's number.
    waiting: Mutex<HashMap<u32, Sender<Answered>>>,
    mover: Chan,
    facts: Facts,
    /// `None` when the kernel gave no netlink socket: each address then
    /// counts as one that the host holds.
    routes: Option<Routes>,
    names: Mutex<Names>,
    /// The openings that wait for the gate, by the gate's number.
    connections: Mutex<HashMap<u32, Sender<Later>>>,
    /// The openings that the mover holds, by the opener's own number. A gate
    /// that repeats a number changes no fact of another opening.
    moving: Mutex<HashMap<u64, Moving>>,
    next_opening: AtomicU64,
    questions: AtomicUsize,
    next_question: AtomicU32,
}

fn lock<T>(mutex: &Mutex<T>) -> MutexGuard<'_, T> {
    mutex
        .lock()
        .unwrap_or_else(|poisoned| poisoned.into_inner())
}

/// The world of the decision, as the opener sees it at this moment.
struct Live<'a>(&'a Opener);

impl World for Live<'_> {
    /// The kernel's route to the address, at this moment. An error of the
    /// question counts as "the host holds it".
    fn host_holds(&self, addr: IpAddr) -> bool {
        let held = self.0.routes.as_ref().map(|routes| routes.host_holds(addr));
        !matches!(held, Some(Ok(false)))
    }

    fn names_of(&self, addr: IpAddr) -> Vec<Name> {
        let names = lock(&self.0.names);
        names
            .by_name
            .iter()
            .filter(|(_, addrs)| addrs.contains(&addr))
            .map(|(name, _)| name.clone())
            .collect()
    }

    fn mapped(&self, name: &Name) -> Vec<IpAddr> {
        lock(&self.0.names)
            .by_name
            .get(name)
            .map(|addrs| addrs.iter().copied().collect())
            .unwrap_or_default()
    }

    fn resolve(&self, name: &Name, v6: bool) -> Vec<IpAddr> {
        match lookup(&self.0.set, name) {
            Lookup::Ask(allowance) => {
                let qtype = if v6 { dns::AAAA } else { dns::A };
                self.0.ask(name, qtype, allowance).2
            }
            _ => Vec::new(),
        }
    }
}

impl Opener {
    pub fn new(
        set: Set,
        gate: Chan,
        resolver: Chan,
        nameservers: Vec<SocketAddr>,
        mover: Chan,
        facts: Facts,
    ) -> Opener {
        let gate = Arc::new(gate);
        let (queue, queued) = mpsc::sync_channel::<Vec<u8>>(MAX_QUEUED);
        Opener {
            set,
            gate,
            most: MAX_CONNECTIONS,
            queue,
            queued: Mutex::new(Some(queued)),
            resolver,
            nameservers,
            waiting: Mutex::default(),
            mover,
            facts,
            routes: Routes::open().ok(),
            names: Mutex::default(),
            connections: Mutex::default(),
            moving: Mutex::default(),
            next_opening: AtomicU64::new(1),
            questions: AtomicUsize::new(0),
            next_question: AtomicU32::new(1),
        }
    }

    /// The normal text of the allowance at this place of the set.
    fn allowance(&self, at: usize) -> Value {
        self.set
            .0
            .get(at)
            .map_or(Value::Null, |allowance| allowance.to_string().into())
    }

    /// Asks each nameserver in turn, twice, until one answers that the name
    /// has addresses or that it does not exist. Each question has a socket of
    /// its own, and so a port of its own. The questions of two threads share
    /// nothing but the socket to the resolver: a nameserver that is silent
    /// for one name stops no other name. One call takes `QUESTION_TIME` at most.
    fn lookup(&self, name: &Name, qtype: u16) -> Option<Answered> {
        let deadline = Instant::now() + QUESTION_TIME;
        for nameserver in self.nameservers.iter().chain(&self.nameservers) {
            let left = deadline.saturating_duration_since(Instant::now());
            if left.is_zero() {
                break;
            }
            let Ok(socket) = resolver::socket_to(*nameserver) else {
                continue;
            };
            let id = self.next_question.fetch_add(1, Ordering::Relaxed);
            let (sender, answer) = mpsc::channel();
            lock(&self.waiting).insert(id, sender);
            let ask = Up::Ask {
                id,
                qtype,
                name: name.clone(),
            };
            let sent = self.resolver.send_with(&ask.encode(), &[socket.as_fd()]);
            drop(socket);
            // The resolver answers each question within `PATIENCE`.
            let wait = left.min(resolver::PATIENCE + Duration::from_millis(500));
            let got = sent.ok().and_then(|()| answer.recv_timeout(wait).ok());
            lock(&self.waiting).remove(&id);
            match got {
                Some((rcode, ttl, addrs)) if rcode == dns::NOERROR || rcode == dns::NXDOMAIN => {
                    return Some((rcode, ttl, addrs));
                }
                // No answer, or a failure: the next nameserver may know.
                _ => {}
            }
        }
        None
    }

    /// Gives each answer of the resolver to the question that waits for it.
    fn answers(&self) {
        while let Ok(Some((bytes, _))) = self.resolver.recv() {
            if let Ok(Down::Answer {
                id,
                rcode,
                ttl,
                addrs,
            }) = Down::decode(&bytes)
            {
                if let Some(sender) = lock(&self.waiting).remove(&id) {
                    let _ = sender.send((rcode, ttl, addrs));
                }
            }
        }
    }

    /// Asks the resolver for a name that `allowance` permits. It keeps a public
    /// address, and another address when a prefix of the set holds it, and adds
    /// them to the name map. It gives the code of the answer, its life, and the addresses.
    fn ask(&self, name: &Name, qtype: u16, allowance: usize) -> (u8, u32, Vec<IpAddr>) {
        let answer = self.lookup(name, qtype);
        let Some((rcode, ttl, given)) = answer else {
            return (dns::SERVFAIL, 0, Vec::new());
        };
        let v6 = qtype == dns::AAAA;
        let addrs: Vec<IpAddr> = given
            .iter()
            .copied()
            .filter(|a| a.is_ipv6() == v6 && keeps(&self.set, *a))
            .collect();
        if maps_name(&self.set, name) && !addrs.is_empty() {
            lock(&self.names).add(name, &addrs);
        }
        let mut fields: Vec<(&str, Value)> = vec![
            ("name", name.as_str().into()),
            ("type", if v6 { "AAAA" } else { "A" }.into()),
            (
                "addrs",
                addrs
                    .iter()
                    .map(IpAddr::to_string)
                    .collect::<Vec<_>>()
                    .into(),
            ),
        ];
        if given.len() != addrs.len() {
            fields.push(("dropped", (given.len() - addrs.len()).into()));
        }
        if rcode != dns::NOERROR {
            fields.push(("rcode", rcode.into()));
        }
        fields.push(("allowance", self.allowance(allowance)));
        self.facts.write("resolve", &fields);
        (rcode, ttl, addrs)
    }

    /// Answers one DNS question of the task.
    fn question(&self, id: u32, qtype: u16, name: Name) {
        let answer = |rcode, ttl, addrs| {
            Down::Answer {
                id,
                rcode,
                ttl,
                addrs,
            }
            .encode()
        };
        let reply = match lookup(&self.set, &name) {
            Lookup::Refuse => {
                self.facts.refusal(
                    "refuse-name",
                    &[
                        ("name", name.as_str().into()),
                        ("why", Why::NoAllowance.text().into()),
                    ],
                );
                answer(dns::NXDOMAIN, 0, Vec::new())
            }
            // HTTPS, SVCB and each other type: the name stands, and it has no such record.
            _ if qtype != dns::A && qtype != dns::AAAA => answer(dns::NOERROR, 0, Vec::new()),
            Lookup::Host(allowance) => {
                let addr: IpAddr = if qtype == dns::A {
                    HOST_V4.into()
                } else {
                    HOST_V6.into()
                };
                self.facts.write(
                    "resolve",
                    &[
                        ("name", HOST_NAME.into()),
                        ("type", if qtype == dns::A { "A" } else { "AAAA" }.into()),
                        ("addrs", vec![addr.to_string()].into()),
                        ("allowance", self.allowance(allowance)),
                    ],
                );
                answer(dns::NOERROR, HOST_TTL, vec![addr])
            }
            Lookup::Ask(allowance) => {
                let (rcode, ttl, addrs) = self.ask(&name, qtype, allowance);
                answer(rcode, ttl, addrs)
            }
        };
        let _ = self.gate.send(&reply);
    }

    /// Decides one connection, opens it, and passes its two sockets to the mover.
    fn connection(&self, id: u32, addr: IpAddr, port: u16, later: Receiver<Later>) {
        let opening = Opening {
            transport: Transport::Tcp,
            addr,
            port,
        };
        let world = Live(self);
        let mut hello = None;
        let mut verdict = decide(&self.set, &opening, None, &world);
        if verdict == Verdict::NeedHello {
            let _ = self.gate.send(&Down::NeedHello { id }.encode());
            verdict = match later.recv_timeout(HELLO_WAIT) {
                Ok(Later::Hello(found)) => {
                    let second = decide(&self.set, &opening, Some(&found), &world);
                    hello = Some(found);
                    second
                }
                _ => Verdict::Refuse(Why::NoHello),
            };
        }
        let asked = plain(addr);
        let mut fields: Vec<(&str, Value)> = vec![("dir", "out".into())];
        let to = match verdict {
            Verdict::Open {
                to,
                allowance,
                tls,
                name,
            } => {
                fields.push(("proto", if tls { "tls" } else { "tcp" }.into()));
                fields.push(("addr", to.to_string().into()));
                fields.push(("port", port.into()));
                if let Some(name) = &name {
                    fields.push(("name", name.as_str().into()));
                }
                if to != asked {
                    fields.push(("asked", asked.to_string().into()));
                }
                fields.push(("allowance", self.allowance(allowance)));
                to
            }
            refused => {
                let why = match refused {
                    Verdict::Refuse(why) => why,
                    _ => Why::NoHello,
                };
                let said = match &hello {
                    Some(Hello::Name(name)) => Some(name),
                    _ => None,
                };
                let is_tls = matches!(hello, Some(Hello::Name(_) | Hello::NoName));
                fields.push(("proto", if is_tls { "tls" } else { "tcp" }.into()));
                fields.push(("addr", asked.to_string().into()));
                fields.push(("port", port.into()));
                if let Some(name) = said {
                    fields.push(("name", name.as_str().into()));
                }
                fields.push(("why", why.text().into()));
                self.facts.refusal("refuse", &fields);
                let _ = self.gate.send(
                    &Down::Refuse {
                        id,
                        alert: why == Why::NameMismatch,
                    }
                    .encode(),
                );
                return;
            }
        };
        self.facts.write("open", &fields);
        fields.retain(|(key, _)| *key != "allowance" && *key != "asked");
        let started = Instant::now();
        // An opening that never reaches the mover closes here, with no byte moved.
        let close = |mut fields: Vec<(&'static str, Value)>, error: String| {
            fields.extend([
                ("up", 0.into()),
                ("down", 0.into()),
                ("error", error.into()),
                ("ms", (started.elapsed().as_millis() as u64).into()),
            ]);
            self.facts.write("close", &fields);
        };
        let _ = self.gate.send(&Down::Go { id }.encode());
        let Ok(Later::Sock(fd)) = later.recv_timeout(SOCKET_WAIT) else {
            return close(fields, "the gate passed no socket".to_string());
        };
        let task = TcpStream::from(fd);
        let far = match dial(SocketAddr::new(to, port)) {
            Ok(far) => far,
            Err(error) => {
                // A far host that is down looks like one that refuses: a reset.
                reset(task);
                let text = match error.get_ref() {
                    Some(inner) if inner.to_string() == AT_THE_HOST => AT_THE_HOST.to_string(),
                    _ => error.kind().to_string(),
                };
                return close(fields, text);
            }
        };
        // The decision asked the kernel before the connect, and the connect
        // took time. An address that became the host's since then is refused
        // now: the kernel holds it by an interface or by a local route.
        if !to.is_loopback() && world.host_holds(to) {
            reset(far);
            reset(task);
            return close(fields, AT_THE_HOST.to_string());
        }
        prepare(&task);
        prepare(&far);
        let opening = self.next_opening.fetch_add(1, Ordering::Relaxed);
        // The mover's close finds the opening, however soon it comes.
        lock(&self.moving).insert(opening, Moving { fields, started });
        let passed = self
            .mover
            .send_with(&Move { id: opening }.encode(), &[task.as_fd(), far.as_fd()]);
        if passed.is_err() {
            reset(task);
            if let Some(moving) = lock(&self.moving).remove(&opening) {
                close(moving.fields, "the mover took no socket".to_string());
            }
        }
        // The opener's copies of both sockets close here. The mover holds the pair.
    }

    /// Writes the fact of each close that the mover reports, until the mover
    /// is gone. A report for no opening of this opener changes nothing.
    pub fn closes(&self) -> io::Result<()> {
        while let Some((bytes, _)) = self.mover.recv()? {
            let Ok(moved) = Moved::decode(&bytes) else {
                continue;
            };
            let Some(Moving {
                mut fields,
                started,
            }) = lock(&self.moving).remove(&moved.id)
            else {
                continue;
            };
            fields.extend([("up", moved.up.into()), ("down", moved.down.into())]);
            if moved.reset {
                fields.push(("reset", true.into()));
            }
            fields.push(("ms", (started.elapsed().as_millis() as u64).into()));
            self.facts.write("close", &fields);
        }
        Ok(())
    }

    /// Reads the gate's records until the gate is gone.
    pub fn serve(self: &Arc<Self>) -> io::Result<()> {
        if let Some(queued) = lock(&self.queued).take() {
            let gate = Arc::clone(&self.gate);
            thread::Builder::new().spawn(move || {
                for record in queued {
                    let _ = gate.send(&record);
                }
            })?;
            let me = Arc::clone(self);
            thread::Builder::new().spawn(move || me.answers())?;
        }
        while let Some((bytes, passed)) = self.gate.recv()? {
            // A record that does not decode comes from a gate that is wrong. A
            // descriptor that came with it closes here.
            let Ok(record) = Up::decode(&bytes) else {
                continue;
            };
            match record {
                Up::Tcp { id, addr, port } => {
                    let (sender, later) = mpsc::channel();
                    let full = {
                        let mut connections = lock(&self.connections);
                        let full = connections.len() + lock(&self.moving).len() >= self.most;
                        if !full {
                            connections.insert(id, sender);
                        }
                        full
                    };
                    let me = Arc::clone(self);
                    let started = !full
                        && thread::Builder::new()
                            .stack_size(256 * 1024)
                            .spawn(move || {
                                me.connection(id, addr, port, later);
                                lock(&me.connections).remove(&id);
                            })
                            .is_ok();
                    if !started {
                        lock(&self.connections).remove(&id);
                        let refuse = Down::Refuse { id, alert: false };
                        let _ = self.queue.try_send(refuse.encode());
                    }
                }
                Up::Hello { id, hello } => {
                    if let Some(sender) = lock(&self.connections).get(&id) {
                        let _ = sender.send(Later::Hello(hello));
                    }
                }
                Up::Sock { id } => {
                    let fd = passed.into_iter().next();
                    if let (Some(sender), Some(fd)) = (lock(&self.connections).get(&id), fd) {
                        let _ = sender.send(Later::Sock(fd));
                    }
                }
                Up::Ask { id, qtype, name } => {
                    let me = Arc::clone(self);
                    let busy = self.questions.fetch_add(1, Ordering::SeqCst) >= MAX_QUESTIONS;
                    let started = !busy
                        && thread::Builder::new()
                            .stack_size(256 * 1024)
                            .spawn(move || {
                                me.question(id, qtype, name);
                                me.questions.fetch_sub(1, Ordering::SeqCst);
                            })
                            .is_ok();
                    if !started {
                        self.questions.fetch_sub(1, Ordering::SeqCst);
                        let busy = Down::Answer {
                            id,
                            rcode: dns::SERVFAIL,
                            ttl: 0,
                            addrs: Vec::new(),
                        };
                        let _ = self.queue.try_send(busy.encode());
                    }
                }
            }
        }
        Ok(())
    }
}

/// How long a far side may take no byte that waits for it, and confirm none.
/// The kernel then ends the connection, and the pair ends with it. Without
/// this limit, a far side that reads nothing holds a pair for as long as it
/// likes after the task ended its direction in good order.
const FAR_WAIT: Duration = Duration::from_secs(600);

/// The error of a connection that ended at the host itself.
const AT_THE_HOST: &str = "the connection ends at the host";

/// Connects a TCP socket of the host. The connect blocks, and ends with an
/// error after `CONNECT_WAIT`: the kernel bounds a blocking connect by the
/// socket's limit of time for a send.
///
/// A connection whose two ends have one address ended at the host: the kernel
/// chose the destination as its own source. That is an error for each
/// destination but the host's loopback, which a `host` allowance alone gives.
fn dial(to: SocketAddr) -> io::Result<TcpStream> {
    let socket = Socket::new(Domain::for_address(to), Type::STREAM, Some(Protocol::TCP))?;
    socket.set_write_timeout(Some(CONNECT_WAIT))?;
    match socket.connect(&to.into()) {
        Ok(()) => {
            let stream: TcpStream = socket.into();
            let (local, peer) = (stream.local_addr()?.ip(), stream.peer_addr()?.ip());
            if !plain(to.ip()).is_loopback() && plain(local) == plain(peer) {
                reset(stream);
                return Err(io::Error::other(AT_THE_HOST));
            }
            // The mover's filter permits no such option, so the opener sets it.
            let _ = socket2::SockRef::from(&stream).set_tcp_user_timeout(Some(FAR_WAIT));
            Ok(stream)
        }
        // The kernel's word for a blocking connect that ran out of time.
        Err(error) if error.raw_os_error() == Some(libc::EINPROGRESS) => {
            Err(io::ErrorKind::TimedOut.into())
        }
        Err(error) => Err(error),
    }
}

/// The process: `rasta opener SET NAMESERVER... GATE RESOLVER MOVER READY FACTS`.
pub fn main(args: &[String], confined: bool) -> Result<(), String> {
    let set =
        Set::parse(args.first().ok_or("the opener takes a set")?).map_err(|e| e.to_string())?;
    let first_fd = args
        .len()
        .checked_sub(5)
        .filter(|first| *first >= 1)
        .ok_or("the opener takes five descriptors")?;
    let fd = |at: usize| -> Result<_, String> {
        let number = args
            .get(first_fd + at - 1)
            .and_then(|text| text.parse().ok())
            .ok_or("the opener takes five descriptors")?;
        sys::inherited(number).map_err(|e| format!("descriptor {number}: {e}"))
    };
    let (gate, resolver, mover) = (
        Chan::from_fd(fd(1)?),
        Chan::from_fd(fd(2)?),
        Chan::from_fd(fd(3)?),
    );
    let mut ready = std::fs::File::from(fd(4)?);
    let facts = Facts::new(std::fs::File::from(fd(5)?));
    sys::die_with_parent().map_err(|e| e.to_string())?;
    let mut nameservers = Vec::new();
    for text in &args[1..first_fd] {
        let nameserver = text
            .parse::<SocketAddr>()
            .map_err(|_| format!("\"{text}\" is no address and port"))?;
        // A nameserver that no route reaches gets no question.
        if resolver::socket_to(nameserver).is_ok() {
            nameservers.push(nameserver);
        }
    }
    if nameservers.is_empty() {
        return Err("no nameserver of the host is in reach".to_string());
    }
    let ports = confine::opener_ports(&set);
    let limit = sys::raise_nofile().map_err(|e| format!("the limit of descriptors: {e}"))?;
    let mut opener = Opener::new(set, gate, resolver, nameservers, mover, facts);
    opener.most = openings(limit);
    if opener.most < MAX_CONNECTIONS {
        eprintln!(
            "rasta opener: the hard limit of open descriptors is {limit}: a task has at most {} openings at one time, and not {MAX_CONNECTIONS}",
            opener.most
        );
    }
    let opener = Arc::new(opener);
    if opener.routes.is_none() {
        return Err("the kernel gives no netlink socket for the host's addresses".to_string());
    }
    confine::enter(Who::Opener, &ports, confined)?;
    ready.write_all(b"o").map_err(|e| e.to_string())?;
    drop(ready);
    let me = Arc::clone(&opener);
    thread::Builder::new()
        .spawn(move || {
            // With no mover, no opening moves a byte. The opener ends in good
            // order, as a process does whose peer is gone: the run then
            // blames the mover, which failed first.
            let _ = me.closes();
            me.facts.end();
            std::process::exit(0);
        })
        .map_err(|e| e.to_string())?;
    let served = opener.serve();
    opener.facts.end();
    served.map_err(|e| e.to_string())
}

#[cfg(test)]
pub mod tests {
    use super::*;
    use crate::join::tests::pair;
    use std::io::Read;
    use std::net::TcpListener;

    /// An opener, a mover and a resolver in threads, with a scripted nameserver behind.
    /// The test holds the gate's end, and reads the facts from a file.
    pub struct Bench {
        /// The gate's end of the socket to the opener, until a gate takes it.
        pub gate: Option<Chan>,
        facts: std::path::PathBuf,
    }

    pub fn bench(set: &str, tag: &str) -> Bench {
        bench_at(
            set,
            tag,
            resolver::tests::nameserver(resolver::tests::script),
        )
    }

    /// A bench with this nameserver behind.
    pub fn bench_at(set: &str, tag: &str, nameserver: SocketAddr) -> Bench {
        let facts =
            std::env::temp_dir().join(format!("rasta-test-{}-{tag}.facts", std::process::id()));
        let file = std::fs::File::create(&facts).unwrap();
        let (gate, opener_side) = Chan::pair().unwrap();
        let (to_resolver, resolver_side) = Chan::pair().unwrap();
        let (to_mover, mover_side) = Chan::pair().unwrap();
        thread::spawn(move || resolver::serve(resolver_side));
        thread::spawn(move || crate::mover::serve(mover_side));
        let opener = Arc::new(Opener::new(
            Set::parse(set).unwrap(),
            opener_side,
            to_resolver,
            vec![nameserver],
            to_mover,
            Facts::new(file),
        ));
        let me = Arc::clone(&opener);
        thread::spawn(move || me.closes());
        thread::spawn(move || opener.serve());
        Bench {
            gate: Some(gate),
            facts,
        }
    }

    impl Bench {
        fn chan(&self) -> &Chan {
            self.gate.as_ref().unwrap()
        }

        pub fn send(&self, up: Up) {
            self.chan().send(&up.encode()).unwrap();
        }

        /// Sends the record `Sock` with the socket, as the gate does after a `Go`.
        pub fn pass(&self, id: u32, socket: TcpStream) {
            self.chan()
                .send_with(&Up::Sock { id }.encode(), &[socket.as_fd()])
                .unwrap();
        }

        pub fn recv(&self) -> Down {
            Down::decode(&self.chan().recv().unwrap().unwrap().0).unwrap()
        }

        /// The facts so far, once one with this `ev` is among them.
        pub fn facts(&self, ev: &str) -> Vec<Value> {
            for _ in 0..400 {
                let text = std::fs::read_to_string(&self.facts).unwrap();
                let facts: Vec<Value> = text
                    .lines()
                    .map(|line| serde_json::from_str(line).unwrap())
                    .collect();
                if facts.iter().any(|fact| fact["ev"] == ev) {
                    return facts;
                }
                thread::sleep(Duration::from_millis(10));
            }
            panic!("no fact {ev}");
        }
    }

    impl Drop for Bench {
        fn drop(&mut self) {
            let _ = std::fs::remove_file(&self.facts);
        }
    }

    fn name(text: &str) -> Name {
        Name::parse(text).unwrap()
    }

    #[test]
    fn a_connection_to_the_host_by_its_allowance() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        let bench = bench(&format!("out tcp to host:{port}"), "host");
        bench.send(Up::Tcp {
            id: 1,
            addr: HOST_V4.into(),
            port,
        });
        assert_eq!(bench.recv(), Down::Go { id: 1 });
        let (mut task, accepted) = pair();
        bench.pass(1, accepted);
        let (mut far, _) = listener.accept().unwrap();
        task.write_all(b"hello").unwrap();
        let mut buf = [0u8; 5];
        far.read_exact(&mut buf).unwrap();
        far.write_all(b"world!").unwrap();
        drop(far);
        let mut rest = Vec::new();
        task.read_to_end(&mut rest).unwrap();
        assert_eq!((&buf[..], &rest[..]), (&b"hello"[..], &b"world!"[..]));
        drop(task);
        let facts = bench.facts("close");
        let allowance = format!("out tcp to host:{port}");
        assert_eq!(facts[0]["ev"], "open");
        assert_eq!(
            (
                &facts[0]["addr"],
                &facts[0]["asked"],
                &facts[0]["allowance"]
            ),
            (
                &"127.0.0.1".into(),
                &"10.255.255.1".into(),
                &allowance.as_str().into()
            )
        );
        assert!(facts[0].get("rule").is_none());
        assert_eq!(
            (&facts[0]["dir"], &facts[0]["proto"], &facts[0]["port"]),
            (&"out".into(), &"tcp".into(), &port.into())
        );
        assert_eq!(
            (&facts[1]["ev"], &facts[1]["up"], &facts[1]["down"]),
            (&"close".into(), &5.into(), &6.into())
        );
        // Another port of the host has no allowance.
        bench.send(Up::Tcp {
            id: 2,
            addr: HOST_V4.into(),
            port: 1,
        });
        assert_eq!(
            bench.recv(),
            Down::Refuse {
                id: 2,
                alert: false
            }
        );
        let refused = bench.facts("refuse").pop().unwrap();
        assert_eq!(
            (&refused["why"], &refused["addr"]),
            (&"host-address".into(), &"10.255.255.1".into())
        );
    }

    #[test]
    fn loopback_is_refused_whatever_the_record_says() {
        let bench = bench(
            "out tcp to 0.0.0.0/0:1-65535\nout tls to public:443\nout tcp to host:1-65535",
            "loopback",
        );
        for (id, addr) in [
            "127.0.0.1",
            "127.0.0.53",
            "0.0.0.0",
            "::1",
            "224.0.0.1",
            "255.255.255.255",
            "::ffff:127.0.0.1",
        ]
        .iter()
        .enumerate()
        {
            bench.send(Up::Tcp {
                id: id as u32,
                addr: addr.parse().unwrap(),
                port: 15001,
            });
            assert_eq!(
                bench.recv(),
                Down::Refuse {
                    id: id as u32,
                    alert: false
                },
                "{addr}"
            );
        }
        assert!(bench
            .facts("refuse")
            .iter()
            .all(|fact| fact["why"] == "never-address"));
    }

    #[test]
    fn a_connection_that_ends_at_the_host_is_no_opening() {
        // An address of an interface of this host: the kernel connects it
        // from the same address.
        let own = std::net::UdpSocket::bind("0.0.0.0:0")
            .and_then(|socket| socket.connect("192.0.2.1:9").and(socket.local_addr()));
        match own {
            Ok(own) => {
                let listener = TcpListener::bind((own.ip(), 0)).unwrap();
                let error = dial(listener.local_addr().unwrap()).unwrap_err();
                assert_eq!(error.to_string(), AT_THE_HOST);
            }
            Err(_) => eprintln!("skip: this host routes no IPv4"),
        }
        // The host's loopback is the one address where both ends are the host's.
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let far = dial(listener.local_addr().unwrap()).unwrap();
        assert_eq!(
            socket2::SockRef::from(&far).tcp_user_timeout().unwrap(),
            Some(FAR_WAIT)
        );
    }

    #[test]
    fn tcp_to_port_53_is_refused_under_each_port() {
        let bench = bench(
            "out tcp to 8.8.8.8:1-65535\nout tcp to host:1-65535",
            "port-53",
        );
        for (id, addr) in [(1, "8.8.8.8".parse().unwrap()), (2, HOST_V4.into())] {
            bench.send(Up::Tcp { id, addr, port: 53 });
            assert_eq!(bench.recv(), Down::Refuse { id, alert: false });
        }
        let refused = bench.facts("refuse");
        assert!(refused.iter().all(|fact| fact["why"] == "dns-port"));
    }

    #[test]
    fn tls_needs_the_hello() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        let bench = bench(
            &format!("out tls to host:{port}\nout tls to ok.test:443"),
            "tls",
        );
        // Bytes that are no ClientHello: refused, with no alert.
        bench.send(Up::Tcp {
            id: 1,
            addr: HOST_V4.into(),
            port,
        });
        assert_eq!(bench.recv(), Down::NeedHello { id: 1 });
        bench.send(Up::Hello {
            id: 1,
            hello: Hello::Absent,
        });
        assert_eq!(
            bench.recv(),
            Down::Refuse {
                id: 1,
                alert: false
            }
        );
        // A ClientHello: open, and the fact holds its name.
        bench.send(Up::Tcp {
            id: 2,
            addr: HOST_V4.into(),
            port,
        });
        assert_eq!(bench.recv(), Down::NeedHello { id: 2 });
        bench.send(Up::Hello {
            id: 2,
            hello: Hello::Name(name("any.test")),
        });
        assert_eq!(bench.recv(), Down::Go { id: 2 });
        let (task, accepted) = pair();
        bench.pass(2, accepted);
        let (far, _) = listener.accept().unwrap();
        reset(far);
        let mut task = task;
        assert_eq!(
            task.read(&mut [0u8; 1]).unwrap_err().kind(),
            io::ErrorKind::ConnectionReset
        );
        let facts = bench.facts("close");
        let open = facts.iter().find(|fact| fact["ev"] == "open").unwrap();
        assert_eq!(
            (&open["proto"], &open["name"]),
            (&"tls".into(), &"any.test".into())
        );
        // The far side's reset lands in the copy loop, or already in the connect.
        let close = facts.last().unwrap();
        assert!(
            close["reset"] == true || close["error"].is_string(),
            "{close}"
        );
        // A name that no allowance names: refused, with the alert.
        bench.send(Up::Tcp {
            id: 3,
            addr: "93.184.216.34".parse().unwrap(),
            port: 443,
        });
        assert_eq!(bench.recv(), Down::NeedHello { id: 3 });
        bench.send(Up::Hello {
            id: 3,
            hello: Hello::Name(name("other.test")),
        });
        assert_eq!(bench.recv(), Down::Refuse { id: 3, alert: true });
        let refused = bench.facts("refuse").pop().unwrap();
        assert_eq!(
            (&refused["why"], &refused["name"], &refused["proto"]),
            (&"name-mismatch".into(), &"other.test".into(), &"tls".into())
        );
        // A port that no allowance names needs no hello.
        bench.send(Up::Tcp {
            id: 4,
            addr: "93.184.216.34".parse().unwrap(),
            port: 22,
        });
        assert_eq!(
            bench.recv(),
            Down::Refuse {
                id: 4,
                alert: false
            }
        );
    }

    #[test]
    fn names_pass_by_the_set() {
        let bench = bench("out tls to ok.test:443\nout tcp to www.test:22", "names");
        let ask = |id, qtype, text: &str| {
            bench.send(Up::Ask {
                id,
                qtype,
                name: name(text),
            });
            bench.recv()
        };
        // A name that no allowance needs.
        assert_eq!(
            ask(1, dns::A, "other.test"),
            Down::Answer {
                id: 1,
                rcode: dns::NXDOMAIN,
                ttl: 0,
                addrs: vec![]
            }
        );
        // The nameserver gives one public address and one private. The private one is dropped.
        assert_eq!(
            ask(2, dns::A, "ok.test"),
            Down::Answer {
                id: 2,
                rcode: 0,
                ttl: 60,
                addrs: vec!["93.184.216.34".parse().unwrap()]
            }
        );
        assert_eq!(
            ask(3, dns::AAAA, "ok.test"),
            Down::Answer {
                id: 3,
                rcode: 0,
                ttl: 0,
                addrs: vec![]
            }
        );
        // Type HTTPS: an empty answer and no error, with no question to the nameserver.
        assert_eq!(
            ask(4, 65, "ok.test"),
            Down::Answer {
                id: 4,
                rcode: 0,
                ttl: 0,
                addrs: vec![]
            }
        );
        let facts = bench.facts("resolve");
        assert_eq!(
            (&facts[0]["ev"], &facts[0]["name"]),
            (&"refuse-name".into(), &"other.test".into())
        );
        assert_eq!(
            (&facts[1]["ev"], &facts[1]["name"], &facts[1]["dropped"]),
            (&"resolve".into(), &"ok.test".into(), &1.into())
        );
        assert_eq!(facts[1]["addrs"], Value::from(vec!["93.184.216.34"]));
        assert_eq!(facts[1]["allowance"], "out tls to ok.test:443");
        assert_eq!(
            facts.iter().filter(|fact| fact["ev"] == "resolve").count(),
            2
        );
        // `tcp` to a name: the address passes only after the name map holds it.
        bench.send(Up::Tcp {
            id: 5,
            addr: "93.184.216.35".parse().unwrap(),
            port: 22,
        });
        assert_eq!(
            bench.recv(),
            Down::Refuse {
                id: 5,
                alert: false
            }
        );
        assert!(
            matches!(ask(6, dns::A, "www.test"), Down::Answer { rcode: 0, addrs, .. } if addrs.len() == 1)
        );
        bench.send(Up::Tcp {
            id: 7,
            addr: "93.184.216.35".parse().unwrap(),
            port: 22,
        });
        assert_eq!(bench.recv(), Down::Go { id: 7 });
        let opened = bench.facts("open").pop().unwrap();
        assert_eq!(
            (&opened["name"], &opened["addr"]),
            (&"www.test".into(), &"93.184.216.35".into())
        );
    }

    #[test]
    fn an_answer_keeps_a_private_address_that_a_prefix_holds() {
        let bench = bench(
            "out tcp to ok.test:5432\nout tcp to 10.0.0.0/8:5432",
            "private",
        );
        bench.send(Up::Ask {
            id: 1,
            qtype: dns::A,
            name: name("ok.test"),
        });
        assert_eq!(
            bench.recv(),
            Down::Answer {
                id: 1,
                rcode: 0,
                ttl: 60,
                addrs: vec![
                    "93.184.216.34".parse().unwrap(),
                    "10.0.0.7".parse().unwrap()
                ]
            }
        );
        let fact = bench.facts("resolve").pop().unwrap();
        assert!(fact.get("dropped").is_none(), "{fact}");
        // The prefix permits the opening, and the name permits the lookup alone.
        bench.send(Up::Tcp {
            id: 2,
            addr: "10.0.0.7".parse().unwrap(),
            port: 5432,
        });
        assert_eq!(bench.recv(), Down::Go { id: 2 });
        let open = bench.facts("open").pop().unwrap();
        assert_eq!(open["allowance"], "out tcp to 10.0.0.0/8:5432");
    }

    #[test]
    fn the_name_of_the_host_needs_a_host_allowance() {
        let ask = |bench: &Bench, id, qtype| {
            bench.send(Up::Ask {
                id,
                qtype,
                name: name(HOST_NAME),
            });
            bench.recv()
        };
        let with = bench("out tcp to host:3000", "host-name");
        assert_eq!(
            ask(&with, 1, dns::A),
            Down::Answer {
                id: 1,
                rcode: 0,
                ttl: HOST_TTL,
                addrs: vec![HOST_V4.into()]
            }
        );
        assert_eq!(
            ask(&with, 2, dns::AAAA),
            Down::Answer {
                id: 2,
                rcode: 0,
                ttl: HOST_TTL,
                addrs: vec![HOST_V6.into()]
            }
        );
        let fact = with.facts("resolve").remove(0);
        assert_eq!(
            (&fact["name"], &fact["allowance"]),
            (&HOST_NAME.into(), &"out tcp to host:3000".into())
        );
        // `public` permits each lookup of the nameserver, and this name is no such lookup.
        let without = bench(
            "out tcp to public:3000\nout tls to *.rasta.internal:443",
            "no-host-name",
        );
        assert_eq!(
            ask(&without, 1, dns::A),
            Down::Answer {
                id: 1,
                rcode: dns::NXDOMAIN,
                ttl: 0,
                addrs: vec![]
            }
        );
        assert_eq!(without.facts("refuse-name").len(), 1);
    }

    /// Asks for `text` under the number `id`.
    fn ask(bench: &Bench, id: u32, text: &str) {
        bench.send(Up::Ask {
            id,
            qtype: dns::A,
            name: name(text),
        });
    }

    #[test]
    fn each_question_leaves_from_a_new_port() {
        let ports = Arc::new(Mutex::new(Vec::new()));
        let seen = Arc::clone(&ports);
        let server = resolver::tests::nameserver_from(move |from, question, query| {
            lock(&seen).push(from.port());
            resolver::tests::script(question, query)
        });
        let bench = bench_at("out tls to ok.test:443", "ports", server);
        for id in 0..5 {
            ask(&bench, id, "ok.test");
            assert!(matches!(bench.recv(), Down::Answer { rcode: 0, .. }));
        }
        let mut ports = lock(&ports).clone();
        assert_eq!(ports.len(), 5);
        ports.sort();
        ports.dedup();
        assert_eq!(ports.len(), 5, "{ports:?}");
    }

    #[test]
    fn a_silent_zone_stops_no_other_name() {
        let server = resolver::tests::nameserver(|question, query| {
            match question.name.as_ref().map(Name::as_str) {
                Some("silent.test") => Vec::new(),
                _ => resolver::tests::script(question, query),
            }
        });
        let bench = bench_at(
            "out tls to silent.test:443\nout tls to ok.test:443",
            "silent",
            server,
        );
        for id in 0..4 {
            ask(&bench, id, "silent.test");
        }
        let started = Instant::now();
        ask(&bench, 9, "ok.test");
        assert!(matches!(
            bench.recv(),
            Down::Answer {
                id: 9,
                rcode: 0,
                ..
            }
        ));
        assert!(started.elapsed() < Duration::from_secs(1));
        // A question with no answer ends in the time of one question.
        for _ in 0..4 {
            let Down::Answer { rcode, .. } = bench.recv() else {
                panic!("no answer");
            };
            assert_eq!(rcode, dns::SERVFAIL);
        }
        assert!(started.elapsed() < QUESTION_TIME + Duration::from_secs(1));
    }

    #[test]
    fn an_answer_in_another_case_is_no_answer() {
        // The nameserver answers each question with its name in lower case,
        // as a forger does who has not seen the question.
        let server = resolver::tests::nameserver(|question, query| {
            let mut lower = query.to_vec();
            lower[12..].make_ascii_lowercase();
            resolver::tests::script(question, &lower)
        });
        let bench = bench_at("out tls to *.www.test:443", "case", server);
        // A long name: no chance worth the word that each letter is lower.
        ask(
            &bench,
            1,
            "a-long-name-with-many-letters.of-the-alphabet.www.test",
        );
        let Down::Answer { rcode, addrs, .. } = bench.recv() else {
            panic!("no answer");
        };
        assert_eq!((rcode, addrs), (dns::SERVFAIL, Vec::new()));
    }

    #[test]
    fn the_opener_reads_on_while_the_gate_reads_nothing() {
        // Each name asks the nameserver. The gate floods questions and reads
        // no answer: the answers fill the socket, and the opener's threads
        // for questions wait in their sends. The reader answers "busy" to
        // each further question, and must not wait with them.
        let bench = bench("out tls to public:443", "flood");
        let chan = bench.chan();
        socket2::SockRef::from(chan)
            .set_write_timeout(Some(Duration::from_secs(10)))
            .unwrap();
        for id in 0..20_000u32 {
            let ask = Up::Ask {
                id,
                qtype: dns::A,
                name: name("flood.test"),
            };
            let sent = chan.send(&ask.encode());
            assert!(sent.is_ok(), "the opener reads no more at record {id}");
        }
        // The opener still serves: it answers an opening after the flood.
        socket2::SockRef::from(chan)
            .set_read_timeout(Some(Duration::from_secs(20)))
            .unwrap();
        bench.send(Up::Tcp {
            id: 77_777,
            addr: "127.0.0.1".parse().unwrap(),
            port: 9,
        });
        loop {
            match bench.recv() {
                Down::Refuse { id: 77_777, .. } => break,
                Down::Answer { .. } => {}
                other => panic!("{other:?}"),
            }
        }
    }

    #[test]
    fn the_limit_of_descriptors_bounds_the_openings() {
        assert_eq!(openings(524_288), 4096);
        assert_eq!(openings(8512), 4096);
        assert_eq!(openings(8510), 4095);
        assert_eq!(openings(1024), 352);
        assert_eq!(openings(320), 0);
        assert_eq!(openings(0), 0);
    }

    #[test]
    fn a_wrong_gate_gets_nothing() {
        let bench = bench("out tcp to host:1", "wrong");
        bench.chan().send(b"\xff\xff\xff").unwrap();
        bench.send(Up::Sock { id: 77 });
        bench.send(Up::Hello {
            id: 78,
            hello: Hello::NoName,
        });
        // A `go` with no socket after it ends in a `close`, and the opener lives on.
        bench.send(Up::Tcp {
            id: 1,
            addr: HOST_V4.into(),
            port: 1,
        });
        assert_eq!(bench.recv(), Down::Go { id: 1 });
        bench.send(Up::Tcp {
            id: 2,
            addr: HOST_V4.into(),
            port: 2,
        });
        assert_eq!(
            bench.recv(),
            Down::Refuse {
                id: 2,
                alert: false
            }
        );
    }

    #[test]
    fn the_record_of_names_is_bounded() {
        let mut names = Names::default();
        let addr = |i: u32| IpAddr::from(i.to_be_bytes());
        for i in 0..(Names::MAX_NAMES as u32 + 10) {
            names.add(&name(&format!("n{i}.test")), &[addr(i)]);
        }
        assert_eq!(
            (names.by_name.len(), names.order.len()),
            (Names::MAX_NAMES, Names::MAX_NAMES)
        );
        assert!(!names.by_name.contains_key(&name("n9.test")));
        let many: Vec<IpAddr> = (0..100).map(addr).collect();
        names.add(&name("n10.test"), &many);
        names.add(&name("n10.test"), &many);
        let known = &names.by_name[&name("n10.test")];
        assert_eq!(known.len(), Names::MAX_ADDRS);
        assert!(known.contains(&addr(99)) && !known.contains(&addr(10)));
    }
}
