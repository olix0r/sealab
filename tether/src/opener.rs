//! The opener: it holds the set, decides each opening, and connects each
//! socket of the host. It passes the two sockets of an opening to the mover
//! and keeps neither. It reads no byte of a connection: it calls no `read`
//! and no `recv` on a socket of an opening.
//!
//! It holds the claimed ports. It accepts each connection of a peer and
//! checks the peer before any byte. It takes each datagram of a claimed UDP
//! socket with its source, and carries the first datagram of a flow from one
//! socket to another without a look at it.

#![forbid(unsafe_code)]

use crate::allow::{Allowance, Place, Proto, Set};
use crate::claim;
use crate::confine::{self, Who};
use crate::decide::{
    admit, decide, keeps, lookup, maps_name, plain, shown_peer, Hello, Lookup, Opening, Transport,
    Verdict, Why, World, HOST_V4, HOST_V6, OWN_V4, OWN_V6,
};
use crate::dns;
use crate::facts::Facts;
use crate::join::{prepare, reset};
use crate::limits::{openings, MAX_CONNECTIONS, OPENER_HELLO_WAIT, OPENER_IN_WAIT};
use crate::name::Name;
use crate::netlink::Routes;
use crate::pool::Pool;
use crate::resolver;
use crate::sys;
use crate::wire::{Chan, Down, FromMover, Move, Packet, ToMover, Up, MAX_DATAGRAM};
use serde_json::Value;
use socket2::{Domain, Protocol, SockAddr, SockRef, Socket, Type};
use std::collections::{BTreeMap, HashMap, VecDeque};
use std::io::{self, Write};
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr, TcpListener, TcpStream};
use std::os::fd::{AsFd, OwnedFd};
use std::sync::atomic::{AtomicBool, AtomicU32, AtomicU64, AtomicUsize, Ordering};
use std::sync::mpsc::{self, Receiver, RecvTimeoutError, Sender, SyncSender};
use std::sync::{Arc, Mutex, MutexGuard};
use std::thread;
use std::time::{Duration, Instant};

/// How long the gate has to pass the task's socket after the opener's `Go`.
const SOCKET_WAIT: Duration = Duration::from_secs(5);
/// How long a host of the outside has to accept a connection.
const CONNECT_WAIT: Duration = Duration::from_secs(10);

/// How long the gate has to pass its socket of a peer's UDP flow.
const IN_FLOW_WAIT: Duration = Duration::from_secs(5);
/// How often the opener drops the datagrams of strangers that wait on the
/// ports of its flows, and ends what waited too long for the gate.
const SWEEP_EACH: Duration = Duration::from_secs(2);
/// The most datagrams of strangers that one sweep drops at one port.
const MAX_DROPPED: usize = 64;
/// More datagrams than a claimed socket holds when the opener gets it. The
/// smallest one takes several hundred bytes of the socket's buffer, which is
/// some hundred thousand bytes long.
const MAX_EARLY: usize = 4096;
/// The most events that wait for the thread of the flows. The reader of the
/// gate's records never waits for that thread: with a full queue it drops
/// the datagram, and notes the number of a flow that it drops.
pub const MAX_EVENTS: usize = 1024;
/// The most flows above the bound of openings, between the order that ends
/// an old flow and the mover's report of its end.
pub const OVER: usize = 32;
/// How long a new flow waits for the mover's report of such an end.
const EVICT_WAIT: Duration = Duration::from_millis(200);

/// The most records of the gate that wait for the thread of one opening. An
/// opening takes a hello and a socket. A gate that sends more is wrong: the
/// record is dropped, and a socket that came with it closes.
const MAX_LATER: usize = 2;

/// The most questions at one time. A gate that asks for more gets refusals.
pub const MAX_QUESTIONS: usize = 256;
/// The time that one question of a task has in all.
const QUESTION_TIME: Duration = Duration::from_secs(5);
/// The longest wait for one lookup. A question that shares an exchange waits
/// this long for the first asker, which has `QUESTION_TIME`.
pub const LOOKUP_WAIT: Duration = QUESTION_TIME.saturating_add(Duration::from_millis(500));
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
    /// The gate has no socket of the tether's namespace for a peer.
    NoSock,
}

type Fields = Vec<(&'static str, Value)>;
/// The threads that wait for the answer to one question.
type Waiters = Vec<Sender<Option<Answered>>>;

/// Who opens: the task, or a peer at a claimed port. The number is the
/// place in each pair of `Counts`.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Side {
    Out = 0,
    In = 1,
}

/// The counts under the bound of openings, for each side.
#[derive(Default)]
struct Counts {
    /// The openings: each `Slot` that lives.
    openings: [usize; 2],
    /// The flows that the mover holds. The mover may report the end of a
    /// flow before the opener has counted its start, so a count may stand
    /// below zero for a moment.
    flows: [i64; 2],
    /// The orders to end a flow that the mover has not answered yet.
    ordered: [i64; 2],
}

/// What the bound says to one more opening.
enum Room {
    Free(Slot),
    /// The opening replaces a flow: the mover gets the order to end one.
    Replaces(Slot),
    /// The mover has so many orders that one more flow waits for an answer.
    Wait,
    /// The bound is reached, and the mover has no flow to end.
    Full,
}

/// The place of one opening under the bound. An opening takes its place
/// when the opener first hears of it, and keeps it until its close: while a
/// thread decides and connects it, and while the mover holds it. One lock
/// guards each count, so no opening stands outside the bound at any moment.
struct Slot {
    counts: Arc<Mutex<Counts>>,
    side: Side,
}

impl Drop for Slot {
    fn drop(&mut self) {
        lock(&self.counts).openings[self.side as usize] -= 1;
    }
}

/// An opening that the mover holds: the fields of its `close`, and its start.
struct Moving {
    fields: Fields,
    started: Instant,
    /// True for a UDP flow: the thread of the flows learns of its end.
    flow: bool,
    /// The place of the opening, which is free again at its close.
    slot: Slot,
}

/// A peer's flow that waits for the gate's socket: the host's socket of
/// the flow, the request, the fields of its facts, its start and its place.
struct Waiting {
    host: Socket,
    request: u32,
    fields: Fields,
    started: Instant,
    slot: Slot,
}

/// What the thread of the flows acts on. One thread holds each UDP flow, so
/// each event meets the state that the events before it left.
enum Event {
    /// The gate is gone: the thread of the flows ends.
    Over,
    /// The task sends the first datagram of a flow. The gate's socket of the
    /// flow came with the gate's record.
    Out {
        id: u32,
        from: SocketAddr,
        to: SocketAddr,
        data: Vec<u8>,
        inner: Option<OwnedFd>,
    },
    /// One more datagram of the gate's flow `id`.
    Stray { id: u32, data: Vec<u8> },
    /// A datagram came to the claimed port `port`, from `peer`, at the
    /// address `at` of the host.
    In {
        port: u16,
        peer: SocketAddr,
        at: Option<SocketAddr>,
        data: Vec<u8>,
    },
    /// The gate's answer to request `id`: its socket of a peer's flow, or
    /// none.
    InAnswer { id: u32, inner: Option<OwnedFd> },
    /// The mover closed a flow, which stands in `Opener::closed`.
    Closed,
}

/// The port of the host from which each flow of one local port of the task
/// leaves, for one family.
struct HostPort {
    /// The unconnected socket of the port. It keeps the port while a flow
    /// lives, and takes what no flow's socket takes: the datagrams of
    /// strangers. For a claimed port it is the claimed socket.
    wild: Arc<Socket>,
    port: u16,
    flows: usize,
    claimed: bool,
}

/// One UDP flow: a local port of the task and one far end.
struct Flow {
    /// The task's port and the family: the key of the flow's port of the host.
    key: (u16, bool),
    /// The task's end and the far end, as the tether's namespace names them.
    task: SocketAddr,
    shown: SocketAddr,
    /// The far end, as the host names it.
    far: SocketAddr,
    /// True when a `host` allowance gives the flow: its far end is on the host.
    at_host: bool,
    /// True when the mover has the order to end the flow.
    ended: bool,
    /// The gate's number of the flow, when the task opened it.
    gate: Option<u32>,
    /// Set while a peer's flow waits for the gate's socket.
    waiting: Option<Waiting>,
}

/// What the decision gave a new flow of the task: its far end, the allowance,
/// the name, and its place under the bound.
struct Decided {
    far: SocketAddr,
    allowance: usize,
    name: Option<Name>,
    slot: Slot,
}

/// What the check gave a new flow of a peer: the allowance, the peer as the
/// task sees it, whether the peer is on the host, and the flow's place.
struct Admitted {
    allowance: usize,
    shown: SocketAddr,
    on_host: bool,
    slot: Slot,
}

/// The flows, which one thread holds. Each map is ordered: a map with a
/// hash that a thread makes after the confinement asks the kernel for a
/// random key, and the opener's list has no such call.
#[derive(Default)]
struct Flows {
    ports: BTreeMap<(u16, bool), HostPort>,
    by_opening: BTreeMap<u64, Flow>,
    by_gate: BTreeMap<u32, u64>,
    /// By the task's port and the far end as the host names it.
    by_far: BTreeMap<(u16, SocketAddr), u64>,
    /// By the task's port and the far end as the tether's namespace names it.
    by_shown: BTreeMap<(u16, SocketAddr), u64>,
    /// The requests to the gate that wait for its socket.
    waiting: BTreeMap<u32, u64>,
}

/// What the resolver says of one question: the code, the life, the addresses.
type Answered = (u8, u32, Vec<IpAddr>);

pub struct Opener {
    set: Set,
    gate: Arc<Chan>,
    /// The most openings at one time. Peers hold the half of them at most.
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
    /// The names and types that a thread asks the nameservers for at this
    /// moment, each with the threads that wait for the same answer.
    asking: Mutex<HashMap<(Name, u16), Waiters>>,
    mover: Chan,
    facts: Facts,
    /// `None` when the kernel gave no netlink socket: each address then
    /// counts as one that the host holds.
    routes: Option<Routes>,
    names: Mutex<Names>,
    /// The openings that wait for the gate, by the gate's number.
    connections: Mutex<HashMap<u32, SyncSender<Later>>>,
    /// The connections of peers that wait for the gate, by the opener's
    /// number of the request.
    inbound: Mutex<HashMap<u32, SyncSender<Later>>>,
    next_request: AtomicU32,
    /// The claimed TCP listeners with their ports, until `serve` starts a
    /// thread for each.
    listeners: Mutex<Vec<(u16, Arc<TcpListener>)>>,
    /// The claimed UDP sockets, by port and family.
    claimed: HashMap<(u16, bool), Arc<Socket>>,
    /// The addresses of the host at the start of the opener, for the filter
    /// of a claimed UDP port that admits peers on the host.
    hosts: Vec<IpAddr>,
    /// The number of the interface by which a datagram of the host arrives.
    lo: u32,
    /// Set when the gate is gone: each thread that waits on a socket ends.
    over: AtomicBool,
    /// The events for the thread of the flows, and the other end of that
    /// queue until `serve` starts the thread.
    events: SyncSender<Event>,
    evented: Mutex<Option<Receiver<Event>>>,
    /// The flows that the mover closed, for the thread of the flows. It
    /// forgets them before its next event. A close does not go through the
    /// queue of events: a datagram of the task that stands before it there
    /// would go on the closed flow.
    closed: Mutex<Vec<u64>>,
    /// The gate's numbers of the flows whose first record found the queue of
    /// events full. The thread of the flows tells the gate that each is over.
    lost: Mutex<Vec<u32>>,
    /// The openings and the flows of each side.
    counts: Arc<Mutex<Counts>>,
    /// The openings that the mover holds, by the opener's own number. A gate
    /// that repeats a number changes no fact of another opening.
    moving: Mutex<HashMap<u64, Moving>>,
    next_opening: AtomicU64,
    /// The threads that decide and open connections and answer questions.
    /// One stays for the next connection, which then costs no new thread.
    pool: Arc<Pool>,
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
    fn host_holds(&self, addr: IpAddr, towards: Option<(Transport, u16)>) -> bool {
        let towards = towards.map(|(transport, port)| match transport {
            Transport::Tcp => (libc::IPPROTO_TCP as u8, port),
            Transport::Udp => (libc::IPPROTO_UDP as u8, port),
        });
        let held = self
            .0
            .routes
            .as_ref()
            .map(|routes| routes.host_holds(addr, towards));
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
        let (events, evented) = mpsc::sync_channel(MAX_EVENTS);
        Opener {
            set,
            gate,
            most: MAX_CONNECTIONS,
            queue,
            queued: Mutex::new(Some(queued)),
            resolver,
            nameservers,
            waiting: Mutex::default(),
            asking: Mutex::default(),
            mover,
            facts,
            routes: Routes::open().ok(),
            names: Mutex::default(),
            connections: Mutex::default(),
            inbound: Mutex::default(),
            next_request: AtomicU32::new(1),
            listeners: Mutex::default(),
            claimed: HashMap::new(),
            hosts: Vec::new(),
            lo: sys::LOOPBACK,
            over: AtomicBool::new(false),
            events,
            evented: Mutex::new(Some(evented)),
            closed: Mutex::default(),
            lost: Mutex::default(),
            counts: Arc::default(),
            moving: Mutex::default(),
            next_opening: AtomicU64::new(1),
            pool: Pool::new(256 * 1024),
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

    /// The answer of the host's nameservers for a name and a type. Equal
    /// questions that wait at one time share one exchange: the first asks,
    /// and each other takes its answer. A task that asks one question many
    /// times then opens no socket for each: each socket has a port and an
    /// id of its own, and a forged answer needs to match one of them alone.
    /// One call takes `QUESTION_TIME` at most.
    fn lookup(&self, name: &Name, qtype: u16) -> Option<Answered> {
        let key = (name.clone(), qtype);
        let shared = {
            let mut asking = lock(&self.asking);
            match asking.get_mut(&key) {
                Some(others) => {
                    let (sender, answer) = mpsc::channel();
                    others.push(sender);
                    Some(answer)
                }
                None => {
                    asking.insert(key.clone(), Vec::new());
                    None
                }
            }
        };
        if let Some(answer) = shared {
            // The first tells each other at its end.
            return answer.recv_timeout(LOOKUP_WAIT).ok().flatten();
        }
        let answer = self.exchange(name, qtype);
        for other in lock(&self.asking).remove(&key).unwrap_or_default() {
            let _ = other.send(answer.clone());
        }
        answer
    }

    /// Asks each nameserver in turn, twice, until one answers that the name
    /// has addresses or that it does not exist. Each exchange has a socket of
    /// its own, and so a port of its own. The exchanges of two threads share
    /// nothing but the socket to the resolver: a nameserver that is silent
    /// for one name stops no other name. One call takes `QUESTION_TIME` at most.
    fn exchange(&self, name: &Name, qtype: u16) -> Option<Answered> {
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

    /// Asks the resolver for a name that `allowance` permits. It keeps each
    /// address that `keeps` passes, and adds them to the name map. A name that
    /// does not exist has none, whatever records the answer holds. It gives the
    /// code of the answer, its life, and the addresses.
    fn ask(&self, name: &Name, qtype: u16, allowance: usize) -> (u8, u32, Vec<IpAddr>) {
        let answer = self.lookup(name, qtype);
        let Some((rcode, ttl, given)) = answer else {
            return (dns::SERVFAIL, 0, Vec::new());
        };
        let v6 = qtype == dns::AAAA;
        let addrs: Vec<IpAddr> = given
            .iter()
            .copied()
            .filter(|a| rcode == dns::NOERROR && a.is_ipv6() == v6)
            .filter(|a| keeps(&self.set, *a, &Live(self)))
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
        self.facts.limited("resolve", &fields);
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
                self.facts.limited(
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
                self.facts.limited(
                    "resolve",
                    &[
                        ("name", name.as_str().into()),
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
    ///
    /// `task` is the task's socket, when it came with the gate's first
    /// record. The opener reads no byte of it, and closes it with a refusal.
    fn connection(
        &self,
        id: u32,
        addr: IpAddr,
        port: u16,
        later: Receiver<Later>,
        slot: Slot,
        task: Option<OwnedFd>,
    ) {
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
            verdict = match later.recv_timeout(OPENER_HELLO_WAIT) {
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
                self.facts.limited("refuse", &fields);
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
        // The gate closes its copy of the socket at this word. A gate that
        // could not pass the socket with its first record passes it now.
        let _ = self.gate.send(&Down::Go { id }.encode());
        let fd = task.or_else(|| match later.recv_timeout(SOCKET_WAIT) {
            Ok(Later::Sock(fd)) => Some(fd),
            _ => None,
        });
        let Some(fd) = fd.filter(|fd| is_ip(fd, Type::STREAM)) else {
            return close(fields, "the gate passed no socket".to_string());
        };
        let task = TcpStream::from(fd);
        let far = match dial(SocketAddr::new(to, port), &world) {
            Ok(far) => far,
            Err(error) => {
                // A far host that is down looks like one that refuses: a reset.
                reset(task);
                return close(fields, said_of(&error));
            }
        };
        prepare(&task);
        prepare(&far);
        let opening = self.next_opening.fetch_add(1, Ordering::Relaxed);
        // The mover's close finds the opening, however soon it comes.
        lock(&self.moving).insert(
            opening,
            Moving {
                fields,
                started,
                flow: false,
                slot,
            },
        );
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

    /// Takes the sockets that `sealab-tether` claimed: a listener for each TCP port,
    /// and a socket for each UDP port, of each family. The opener calls this
    /// once, before it serves.
    ///
    /// A claimed UDP socket gets `SO_REUSEPORT` here, after its bind: each
    /// flow of the port has a connected socket of the same port, and the
    /// kernel lets a socket share a port only when both have the option.
    /// The claim itself was bound without it, so no second task shares it.
    ///
    /// Another machine can write an address of the host as the source of a
    /// datagram. So a port with `from host` gets a filter of the kernel that
    /// drops a source of the host unless the datagram arrived by loopback.
    pub fn claim(&mut self, sockets: Vec<Socket>) -> io::Result<()> {
        for v6 in [false, true] {
            let of_family = |host: &IpAddr| host.is_ipv6() == v6;
            self.hosts.extend(
                sys::host_addresses()?
                    .into_iter()
                    .filter(of_family)
                    .take(sys::MAX_HOSTS),
            );
        }
        for socket in sockets {
            let (proto, addr) = claim::read(&socket)?;
            if proto != Proto::Udp {
                lock(&self.listeners).push((addr.port(), Arc::new(socket.into())));
                continue;
            }
            let (level, with_dst) = if addr.is_ipv6() {
                (sys::SOL_IPV6, sys::IPV6_RECVORIGDSTADDR)
            } else {
                (sys::SOL_IP, sys::IP_RECVORIGDSTADDR)
            };
            // Each datagram comes with the address of the host that it
            // reached: the flow's socket answers from that address.
            sys::set_int(socket.as_fd(), level, with_dst, 1)?;
            if self.admits_the_host(addr.port()) {
                sys::hosts_by(socket.as_fd(), &self.hosts, addr.is_ipv6(), self.lo)?;
                // What came before the filter goes: its queue is shorter
                // than this count.
                for _ in 0..MAX_EARLY {
                    if let Ok(None) = sys::drop_datagram(socket.as_fd()) {
                        break;
                    }
                }
            }
            socket.set_reuse_port(true)?;
            self.claimed
                .insert((addr.port(), addr.is_ipv6()), Arc::new(socket));
        }
        Ok(())
    }

    /// True when an `in udp` allowance of this port names the host.
    fn admits_the_host(&self, port: u16) -> bool {
        self.set.0.iter().any(|allowance| {
            matches!(allowance, Allowance::In { proto: Proto::Udp, port: claimed, from: Place::Host }
                if *claimed == port)
        })
    }

    /// The place of one more opening, when the bound has room for it. An
    /// opening that `replaces` takes the place of a flow of its own side at
    /// the bound, and of no flow of the other side: the task ends no flow of
    /// a peer, and a peer ends no flow of the task. The openings of the peers
    /// above their half wait for the mover, and take no place of the half of
    /// the task. They do count against the places above the bound.
    fn take(&self, side: Side, replaces: bool) -> Room {
        let mut counts = lock(&self.counts);
        let at = side as usize;
        let all: usize = counts.openings.iter().sum();
        let half = self.most.div_ceil(2);
        let (own, charged) = match side {
            Side::Out => {
                let peers = counts.openings[Side::In as usize].min(half);
                (self.most, counts.openings[at] + peers)
            }
            Side::In => (half, all),
        };
        let slot = |counts: &mut Counts| {
            counts.openings[at] += 1;
            Slot {
                counts: Arc::clone(&self.counts),
                side,
            }
        };
        if charged < self.most && counts.openings[at] < own {
            return Room::Free(slot(&mut counts));
        }
        if !replaces || counts.flows[at] <= counts.ordered[at] {
            return Room::Full;
        }
        // Each opening above the bound stands for one order that the mover
        // has not answered yet.
        if all < self.most + OVER && counts.openings[at] < own + OVER {
            counts.ordered[at] += 1;
            return Room::Replaces(slot(&mut counts));
        }
        Room::Wait
    }

    /// Tells the mover to end the flow of this side that rests longest. The
    /// mover answers each such order.
    fn evict(&self, side: Side) -> io::Result<()> {
        let inward = side == Side::In;
        self.mover.send(&ToMover::Evict { inward }.encode())
    }

    /// The place of one more connection of the task. At the bound, it
    /// replaces the flow of the task that has rested longest, as a new flow
    /// does: a task whose flows rest still connects. With no flow to end,
    /// there is no place, and the connection is reset.
    fn slot_for_a_connection(&self) -> Option<Slot> {
        match self.take(Side::Out, true) {
            Room::Free(slot) => Some(slot),
            Room::Replaces(slot) => self.evict(Side::Out).ok().map(|()| slot),
            Room::Wait | Room::Full => None,
        }
    }

    /// The fact of a packet that the table refused. The table
    /// refuses what goes to a port, or by a protocol, that no allowance
    /// names, and `by` says that no decision of the opener stands behind
    /// the fact. A protocol with no port gives no member `port`.
    fn refused_by_table(&self, addr: IpAddr, packet: Packet) {
        let (proto, port) = match packet {
            Packet::Tcp(port) => ("tcp", Some(port)),
            Packet::Udp(port) => ("udp", Some(port)),
            Packet::Other => ("other", None),
        };
        let mut fields: Vec<(&str, Value)> = vec![
            ("dir", "out".into()),
            ("proto", proto.into()),
            ("addr", plain(addr).to_string().into()),
        ];
        if let Some(port) = port {
            fields.push(("port", port.into()));
        }
        fields.push(("why", Why::NoAllowance.text().into()));
        fields.push(("by", "table".into()));
        self.facts.limited("refuse", &fields);
    }

    /// The fact of a refusal that concerns a peer or a flow.
    fn refuse(&self, dir: &str, proto: &str, addr: IpAddr, port: u16, why: &str) {
        self.facts.limited(
            "refuse",
            &[
                ("dir", dir.into()),
                ("proto", proto.into()),
                ("addr", plain(addr).to_string().into()),
                ("port", port.into()),
                ("why", why.into()),
            ],
        );
    }

    /// Admits a peer at a claimed port, or says why not. It gives the place
    /// of the allowance, the address under which the task sees the peer, and
    /// whether the peer is on the host.
    fn admits(
        &self,
        transport: Transport,
        port: u16,
        peer: IpAddr,
    ) -> Result<(usize, IpAddr, bool), &'static str> {
        let world = Live(self);
        let allowance =
            admit(&self.set, transport, port, peer, &world).ok_or(Why::NoAllowance.text())?;
        let on_host = matches!(
            self.set.0.get(allowance),
            Some(Allowance::In {
                from: Place::Host,
                ..
            })
        );
        // The filter of the claimed socket holds the addresses of the start.
        // Of a source that the host got later, nothing says that the
        // datagram came by loopback.
        let filtered = peer.is_loopback() || self.hosts.contains(&peer);
        if on_host && transport == Transport::Udp && !filtered {
            return Err("late-address");
        }
        let shown = shown_peer(peer, on_host).ok_or("peer-address")?;
        Ok((allowance, shown, on_host))
    }

    /// Accepts each connection of a claimed port, and checks its peer. A
    /// stranger gets a reset before the opener reads a byte, and so does a
    /// peer over the bound of openings.
    fn accepts(self: &Arc<Self>, port: u16, listener: &TcpListener) {
        loop {
            let Ok((far, peer)) = listener.accept() else {
                if self.over.load(Ordering::SeqCst) {
                    return;
                }
                // No descriptor is free. One frees when an opening closes.
                thread::sleep(Duration::from_millis(50));
                continue;
            };
            let (allowance, shown, _) = match self.admits(Transport::Tcp, port, peer.ip()) {
                Ok(admitted) => admitted,
                Err(why) => {
                    reset(far);
                    self.refuse("in", "tcp", peer.ip(), port, why);
                    continue;
                }
            };
            let id = self.next_request.fetch_add(1, Ordering::Relaxed);
            let (sender, later) = mpsc::sync_channel(MAX_LATER);
            // A connection of a peer replaces nothing.
            let Room::Free(slot) = self.take(Side::In, false) else {
                reset(far);
                self.refuse("in", "tcp", peer.ip(), port, "full");
                continue;
            };
            lock(&self.inbound).insert(id, sender);
            let me = Arc::clone(self);
            let shown = SocketAddr::new(shown, peer.port());
            let started = thread::Builder::new()
                .stack_size(256 * 1024)
                .spawn(move || {
                    me.inbound(id, port, far, peer, shown, allowance, later, slot);
                    lock(&me.inbound).remove(&id);
                });
            // With no thread for it, the peer's socket closed with the closure.
            if started.is_err() {
                lock(&self.inbound).remove(&id);
            }
        }
    }

    /// Opens one connection of an admitted peer: the gate connects to the
    /// task as that peer, and the mover gets both sockets.
    #[allow(clippy::too_many_arguments)]
    fn inbound(
        &self,
        id: u32,
        port: u16,
        far: TcpStream,
        peer: SocketAddr,
        shown: SocketAddr,
        allowance: usize,
        later: Receiver<Later>,
        slot: Slot,
    ) {
        let mut fields: Fields = vec![
            ("dir", "in".into()),
            ("proto", "tcp".into()),
            ("addr", plain(peer.ip()).to_string().into()),
            ("port", port.into()),
            ("allowance", self.allowance(allowance)),
        ];
        self.facts.write("open", &fields);
        fields.retain(|(key, _)| *key != "allowance");
        let started = Instant::now();
        let close = |mut fields: Fields, error: &str| {
            fields.extend([
                ("up", 0.into()),
                ("down", 0.into()),
                ("error", error.into()),
                ("ms", (started.elapsed().as_millis() as u64).into()),
            ]);
            self.facts.write("close", &fields);
        };
        let request = Down::InTcp {
            id,
            peer: shown,
            port,
        };
        let _ = self.gate.send(&request.encode());
        let fd = match later.recv_timeout(OPENER_IN_WAIT) {
            Ok(Later::Sock(fd)) if is_ip(&fd, Type::STREAM) => Some(fd),
            _ => None,
        };
        let Some(fd) = fd else {
            // A task that does not listen looks to the peer as a port that
            // refuses after the connection: a reset.
            reset(far);
            return close(fields, "the task accepts no connection");
        };
        let task = TcpStream::from(fd);
        prepare(&task);
        prepare(&far);
        let _ = socket2::SockRef::from(&far).set_tcp_user_timeout(Some(FAR_WAIT));
        let opening = self.next_opening.fetch_add(1, Ordering::Relaxed);
        lock(&self.moving).insert(
            opening,
            Moving {
                fields,
                started,
                flow: false,
                slot,
            },
        );
        let passed = self
            .mover
            .send_with(&Move { id: opening }.encode(), &[task.as_fd(), far.as_fd()]);
        if passed.is_err() {
            reset(far);
            if let Some(moving) = lock(&self.moving).remove(&opening) {
                close(moving.fields, "the mover took no socket");
            }
        }
    }

    /// Reads each datagram of a claimed UDP socket, with its source and with
    /// the address of the host that it reached. The thread of the flows
    /// checks the source.
    fn datagrams(&self, port: u16, socket: &Socket) {
        let mut buf = vec![0u8; MAX_DATAGRAM];
        loop {
            let Ok((len, Some(peer), at)) = sys::recv_with_dst(socket.as_fd(), &mut buf) else {
                if self.over.load(Ordering::SeqCst) {
                    return;
                }
                thread::sleep(Duration::from_millis(1));
                continue;
            };
            let event = Event::In {
                port,
                peer: SocketAddr::new(plain(peer.ip()), peer.port()),
                at,
                data: buf[..len].to_vec(),
            };
            if self.events.send(event).is_err() {
                return;
            }
        }
    }

    /// The place of one more flow. At the bound of openings, a new flow
    /// replaces the one of its own side that has rested longest: the mover
    /// ends that one, and its report follows. A burst of new flows waits
    /// here for the mover, for a bounded time. With no flow to end, nothing
    /// waits.
    fn room(&self, side: Side) -> Option<Slot> {
        let deadline = Instant::now() + EVICT_WAIT;
        loop {
            match self.take(side, true) {
                Room::Free(slot) => return Some(slot),
                Room::Replaces(slot) => return self.evict(side).ok().map(|()| slot),
                Room::Full => return None,
                Room::Wait if Instant::now() >= deadline => return None,
                Room::Wait => thread::sleep(Duration::from_millis(1)),
            }
        }
    }

    /// Hands the two sockets of a flow to the mover, and keeps neither.
    /// `by_task` says who sent the first datagram, which moved already.
    fn move_flow(
        &self,
        opening: u64,
        by_task: bool,
        inner: OwnedFd,
        host: Socket,
        fields: Fields,
        slot: Slot,
    ) -> bool {
        let started = Instant::now();
        let side = slot.side as usize;
        lock(&self.moving).insert(
            opening,
            Moving {
                fields,
                started,
                flow: true,
                slot,
            },
        );
        let passed = self.mover.send_with(
            &ToMover::Flow {
                id: opening,
                by_task,
            }
            .encode(),
            &[inner.as_fd(), host.as_fd()],
        );
        if passed.is_err() {
            if let Some(mut moving) = lock(&self.moving).remove(&opening) {
                moving.fields.extend([
                    ("up", 0.into()),
                    ("down", 0.into()),
                    ("error", "the mover took no socket".into()),
                    ("ms", 0.into()),
                ]);
                self.facts.flow("close", &moving.fields);
            }
        } else {
            // The mover has the flow now: an order that follows can end it.
            lock(&self.counts).flows[side] += 1;
        }
        passed.is_ok()
    }

    /// The fact of the close of a flow whose connected socket carries nothing.
    fn no_flow(&self, mut fields: Fields, error: &io::Error) {
        fields.extend([
            ("up", 0.into()),
            ("down", 0.into()),
            ("error", said_of(error).into()),
            ("ms", 0.into()),
        ]);
        self.facts.flow("close", &fields);
    }

    /// Forgets a flow, and frees its port of the host with its last flow.
    fn forget(&self, flows: &mut Flows, opening: u64) -> Option<Flow> {
        let flow = flows.by_opening.remove(&opening)?;
        flows.by_far.remove(&(flow.key.0, flow.far));
        flows.by_shown.remove(&(flow.key.0, flow.shown));
        if let Some(waiting) = &flow.waiting {
            flows.waiting.remove(&waiting.request);
        }
        if let Some(port) = flows.ports.get_mut(&flow.key) {
            port.flows = port.flows.saturating_sub(1);
            if port.flows == 0 && !port.claimed {
                flows.ports.remove(&flow.key);
            }
        }
        // The gate learns of the end last: its next datagram of this pair
        // starts a flow, and finds the state of this one gone.
        if let Some(id) = flow.gate {
            flows.by_gate.remove(&id);
            let _ = self
                .gate
                .send(&Down::FlowEnd { id, refused: false }.encode());
        }
        Some(flow)
    }

    /// The task's first datagram of a flow: decides the flow as it decides a
    /// TCP connection, and opens it.
    fn flow_out(
        &self,
        flows: &mut Flows,
        id: u32,
        from: SocketAddr,
        to: SocketAddr,
        data: &[u8],
        inner: OwnedFd,
    ) {
        let end = |refused: bool| {
            let _ = self.gate.send(&Down::FlowEnd { id, refused }.encode());
        };
        // A flow of this pair lives: a peer opened it, and this datagram is
        // the task's answer. The flow's own sockets take the next one.
        if let Some(flow) = flows
            .by_shown
            .get(&(from.port(), to))
            .and_then(|opening| flows.by_opening.get(opening))
        {
            if let Some(port) = flows.ports.get(&flow.key) {
                let _ = sys::send_datagram(port.wild.as_fd(), data, Some(flow.far));
            }
            return end(false);
        }
        let opening = Opening {
            transport: Transport::Udp,
            addr: to.ip(),
            port: to.port(),
        };
        let asked = plain(to.ip());
        let world = Live(self);
        let refuse = |why: &str| {
            self.refuse("out", "udp", asked, to.port(), why);
            end(true);
        };
        let (far, allowance, name) = match decide(&self.set, &opening, None, &world) {
            Verdict::Open {
                to: far,
                allowance,
                name,
                ..
            } => (SocketAddr::new(far, to.port()), allowance, name),
            Verdict::Refuse(why) => return refuse(why.text()),
            Verdict::NeedHello => return refuse(Why::NoAllowance.text()),
        };
        let Some(slot) = self.room(Side::Out) else {
            return refuse("full");
        };
        let decided = Decided {
            far,
            allowance,
            name,
            slot,
        };
        self.open_flow(flows, id, (from, to), data, inner, decided);
    }

    /// Opens a flow of the task that the decision permits, from `from` to
    /// `to` as the tether's namespace names them, and sends its first datagram.
    fn open_flow(
        &self,
        flows: &mut Flows,
        id: u32,
        (from, to): (SocketAddr, SocketAddr),
        data: &[u8],
        inner: OwnedFd,
        decided: Decided,
    ) {
        let Decided {
            far,
            allowance,
            name,
            slot,
        } = decided;
        let asked = plain(to.ip());
        let end = |refused: bool| {
            let _ = self.gate.send(&Down::FlowEnd { id, refused }.encode());
        };
        // Each flow of one local port of the task leaves from one port of
        // the host: the claimed port of that number, or the port that the
        // first flow of the task's port got.
        let key = (from.port(), far.is_ipv6());
        let host = host_port(flows, &self.claimed, key)
            .and_then(|port| flow_socket(unspecified(far.is_ipv6(), port), far, None));
        let Ok(host) = host else {
            release(flows, key);
            self.refuse("out", "udp", asked, to.port(), "no-socket");
            return end(true);
        };
        let mut fields: Fields = vec![
            ("dir", "out".into()),
            ("proto", "udp".into()),
            ("addr", far.ip().to_string().into()),
            ("port", far.port().into()),
        ];
        if let Some(name) = &name {
            fields.push(("name", name.as_str().into()));
        }
        if far.ip() != asked {
            fields.push(("asked", asked.to_string().into()));
        }
        fields.push(("allowance", self.allowance(allowance)));
        self.facts.flow("open", &fields);
        fields.retain(|(key, _)| *key != "allowance" && *key != "asked");
        // The host may have taken the far end since the decision. The gate
        // then drops the next datagrams of the pair, as after a refusal.
        if let Err(error) = off_the_host((&host).into(), Transport::Udp, far, &Live(self)) {
            release(flows, key);
            self.no_flow(fields, &error);
            return end(true);
        }
        // The first datagram, from the socket that carries the flow. The
        // opener looks at no byte of it.
        let _ = sys::send_datagram(host.as_fd(), data, None);
        let number = self.next_opening.fetch_add(1, Ordering::Relaxed);
        if !self.move_flow(number, true, inner, host, fields, slot) {
            release(flows, key);
            return end(false);
        }
        if let Some(port) = flows.ports.get_mut(&key) {
            port.flows += 1;
        }
        flows.by_gate.insert(id, number);
        flows.by_far.insert((from.port(), far), number);
        flows.by_shown.insert((from.port(), to), number);
        flows.by_opening.insert(
            number,
            Flow {
                key,
                task: from,
                shown: to,
                far,
                at_host: far.ip().is_loopback(),
                ended: false,
                gate: Some(id),
                waiting: None,
            },
        );
    }

    /// A datagram at a claimed port. From a peer of a flow that lives, it
    /// goes to the task. From an admitted peer, it starts a flow: the host's
    /// side is a connected socket of the claimed port, and the gate makes
    /// the socket of the tether's namespace. From a stranger, it is dropped.
    fn flow_in(
        &self,
        flows: &mut Flows,
        port: u16,
        peer: SocketAddr,
        at: Option<SocketAddr>,
        data: Vec<u8>,
    ) {
        if let Some(flow) = flows
            .by_far
            .get(&(port, peer))
            .and_then(|opening| flows.by_opening.get(opening))
        {
            let say = Down::Say {
                from: flow.shown,
                to: flow.task,
                data,
            };
            let _ = self.gate.send(&say.encode());
            return;
        }
        let refuse = |why: &str| self.refuse("in", "udp", peer.ip(), port, why);
        let (allowance, shown, on_host) = match self.admits(Transport::Udp, port, peer.ip()) {
            Ok(admitted) => admitted,
            Err(why) => return refuse(why),
        };
        // A socket that connects to port 0 stays unconnected: it takes the
        // datagrams of any source, and no answer of the task leaves it.
        if peer.port() == 0 {
            return refuse("peer-address");
        }
        // Each peer of the host shows as one address, so two of them with
        // one source port are one peer to the task: the answer to one would
        // go to the other. The one whose flow lives stays.
        let shown = SocketAddr::new(shown, peer.port());
        if flows.by_shown.contains_key(&(port, shown)) {
            return refuse("peer-taken");
        }
        let Some(slot) = self.room(Side::In) else {
            return refuse("full");
        };
        let admitted = Admitted {
            allowance,
            shown,
            on_host,
            slot,
        };
        self.open_peer(flows, port, (peer, at), data, admitted);
    }

    /// Opens the flow of an admitted peer, which wrote to the address `at` of
    /// the host, and asks the gate for its socket of the flow.
    fn open_peer(
        &self,
        flows: &mut Flows,
        port: u16,
        (peer, at): (SocketAddr, Option<SocketAddr>),
        data: Vec<u8>,
        admitted: Admitted,
    ) {
        let Admitted {
            allowance,
            shown,
            on_host,
            slot,
        } = admitted;
        let v6 = peer.is_ipv6();
        let key = (port, v6);
        // The flow answers from the address of the host that the peer wrote.
        let local = at
            .map(|at| SocketAddr::new(plain(at.ip()), port))
            .filter(|at| at.is_ipv6() == v6)
            .unwrap_or(unspecified(v6, port));
        // The socket of a peer on the host takes what arrives by loopback.
        let by = on_host.then_some(self.lo);
        let host = host_port(flows, &self.claimed, key).and_then(|_| flow_socket(local, peer, by));
        let Ok(host) = host else {
            release(flows, key);
            return self.refuse("in", "udp", peer.ip(), port, "no-socket");
        };
        let task = SocketAddr::new(
            match v6 {
                true => OWN_V6.into(),
                false => OWN_V4.into(),
            },
            port,
        );
        let mut fields: Fields = vec![
            ("dir", "in".into()),
            ("proto", "udp".into()),
            ("addr", peer.ip().to_string().into()),
            ("port", port.into()),
            ("allowance", self.allowance(allowance)),
        ];
        self.facts.flow("open", &fields);
        fields.retain(|(key, _)| *key != "allowance");
        // The host may have taken the peer's address since the check of the
        // peer, and the task's answers would end at the host. A peer that
        // `from host` admits is on the host.
        if !on_host {
            let checked = off_the_host((&host).into(), Transport::Udp, peer, &Live(self));
            if let Err(error) = checked {
                release(flows, key);
                return self.no_flow(fields, &error);
            }
        }
        let number = self.next_opening.fetch_add(1, Ordering::Relaxed);
        let request = self.next_request.fetch_add(1, Ordering::Relaxed);
        if let Some(port) = flows.ports.get_mut(&key) {
            port.flows += 1;
        }
        flows.waiting.insert(request, number);
        flows.by_far.insert((port, peer), number);
        flows.by_shown.insert((port, shown), number);
        flows.by_opening.insert(
            number,
            Flow {
                key,
                task,
                shown,
                far: peer,
                at_host: on_host,
                ended: false,
                gate: None,
                waiting: Some(Waiting {
                    host,
                    request,
                    fields,
                    started: Instant::now(),
                    slot,
                }),
            },
        );
        // The first datagram travels with the request, and the gate sends
        // it from its socket of the flow.
        let request = Down::InUdp {
            id: request,
            peer: shown,
            port,
            data,
        };
        let _ = self.gate.send(&request.encode());
    }

    /// Ends a peer's flow that never got its socket of the gate.
    fn give_up(&self, flows: &mut Flows, opening: u64, error: &str) {
        let Some(flow) = self.forget(flows, opening) else {
            return;
        };
        if let Some(mut waiting) = flow.waiting {
            waiting.fields.extend([
                ("up", 0.into()),
                ("down", 0.into()),
                ("error", error.into()),
                ("ms", (waiting.started.elapsed().as_millis() as u64).into()),
            ]);
            self.facts.flow("close", &waiting.fields);
        }
    }

    /// Acts on one event of the flows.
    fn event(&self, flows: &mut Flows, event: Event) {
        let closed = std::mem::take(&mut *lock(&self.closed));
        for opening in closed {
            self.forget(flows, opening);
        }
        match event {
            // The loop of the thread takes this one.
            Event::Over => {}
            Event::Out {
                id,
                from,
                to,
                data,
                inner,
            } => match inner.filter(|fd| is_ip(fd, Type::DGRAM)) {
                Some(inner) => self.flow_out(flows, id, from, to, &data, inner),
                // A flow with no socket of the gate moves nothing.
                None => {
                    let _ = self
                        .gate
                        .send(&Down::FlowEnd { id, refused: false }.encode());
                }
            },
            Event::Stray { id, data } => {
                let flow = flows
                    .by_gate
                    .get(&id)
                    .and_then(|opening| flows.by_opening.get(opening));
                match flow.and_then(|flow| Some((flows.ports.get(&flow.key)?, flow.far))) {
                    // The unconnected socket of the flow's port sends it,
                    // so it leaves from the port of the flow.
                    Some((port, far)) => {
                        let _ = sys::send_datagram(port.wild.as_fd(), &data, Some(far));
                    }
                    // The flow is over, and the gate learns it. The task's
                    // next datagram starts a new one.
                    None => {
                        let _ = self
                            .gate
                            .send(&Down::FlowEnd { id, refused: false }.encode());
                    }
                }
            }
            Event::In {
                port,
                peer,
                at,
                data,
            } => self.flow_in(flows, port, peer, at, data),
            Event::InAnswer { id, inner } => {
                let Some(opening) = flows.waiting.remove(&id) else {
                    return;
                };
                let waiting = flows
                    .by_opening
                    .get_mut(&opening)
                    .and_then(|flow| flow.waiting.take());
                let Some(waiting) = waiting else {
                    return;
                };
                let moved = match inner.filter(|fd| is_ip(fd, Type::DGRAM)) {
                    Some(inner) => self.move_flow(
                        opening,
                        false,
                        inner,
                        waiting.host,
                        waiting.fields,
                        waiting.slot,
                    ),
                    None => {
                        // The fields return for the fact of the close.
                        if let Some(flow) = flows.by_opening.get_mut(&opening) {
                            flow.waiting = Some(waiting);
                        }
                        return self.give_up(flows, opening, "the gate gives no socket");
                    }
                };
                if !moved {
                    self.forget(flows, opening);
                }
            }
            Event::Closed => {}
        }
    }

    /// Drops the datagrams that wait on the unconnected socket of each port
    /// of a flow: a stranger sent them, and no flow takes them. The opener
    /// reads the source of each, and no byte of its payload. It also ends
    /// each flow of a peer that waited too long for the gate, and each flow
    /// whose far end the host holds now.
    fn sweep(&self, flows: &mut Flows) {
        for port in flows.ports.values().filter(|port| !port.claimed) {
            for _ in 0..MAX_DROPPED {
                match sys::drop_datagram(port.wild.as_fd()) {
                    Ok(Some(from)) => self.refuse("in", "udp", from.ip(), port.port, "no-flow"),
                    Ok(None) => break,
                    Err(_) => {}
                }
            }
        }
        let late: Vec<u64> = flows
            .by_opening
            .iter()
            .filter(|(_, flow)| {
                flow.waiting
                    .as_ref()
                    .is_some_and(|waiting| waiting.started.elapsed() >= IN_FLOW_WAIT)
            })
            .map(|(opening, _)| *opening)
            .collect();
        for opening in late {
            self.give_up(flows, opening, "the gate passed no socket");
        }
        // A flow has no limit of age, and the host may have taken its far
        // end since the decision: the flow would then end at the host.
        let world = Live(self);
        let taken: Vec<u64> = flows
            .by_opening
            .iter()
            .filter(|(_, flow)| !flow.at_host && !flow.ended)
            .filter(|(_, flow)| {
                world.host_holds(flow.far.ip(), Some((Transport::Udp, flow.far.port())))
            })
            .map(|(opening, _)| *opening)
            .collect();
        for opening in taken {
            self.end_at_the_host(flows, opening);
        }
    }

    /// Ends a flow whose far end is an address of the host now.
    fn end_at_the_host(&self, flows: &mut Flows, opening: u64) {
        let Some(flow) = flows.by_opening.get_mut(&opening) else {
            return;
        };
        if flow.waiting.is_some() {
            return self.give_up(flows, opening, AT_THE_HOST);
        }
        flow.ended = true;
        if let Some(moving) = lock(&self.moving).get_mut(&opening) {
            moving.fields.push(("error", AT_THE_HOST.into()));
        }
        let _ = self.mover.send(&ToMover::End { id: opening }.encode());
    }

    /// The thread of the flows: it acts on each event in its order.
    fn flows(&self, events: Receiver<Event>) {
        let mut flows = Flows::default();
        for (key, socket) in &self.claimed {
            flows.ports.insert(
                *key,
                HostPort {
                    wild: Arc::clone(socket),
                    port: key.0,
                    flows: 0,
                    claimed: true,
                },
            );
        }
        let mut swept = Instant::now();
        loop {
            match events.recv_timeout(SWEEP_EACH) {
                Ok(Event::Over) => return,
                Ok(event) => self.event(&mut flows, event),
                Err(RecvTimeoutError::Timeout) => {}
                Err(RecvTimeoutError::Disconnected) => return,
            }
            // The gate forgets each pair, and the task's next datagram asks
            // again. The lock is free before the first send, which can wait.
            let lost = std::mem::take(&mut *lock(&self.lost));
            for id in lost {
                let over = Down::FlowEnd { id, refused: false };
                let _ = self.gate.send(&over.encode());
            }
            if swept.elapsed() >= SWEEP_EACH {
                self.sweep(&mut flows);
                swept = Instant::now();
            }
        }
    }

    /// Counts the mover's answer to one order. A mover that answers more than
    /// it was asked changes nothing.
    fn answered(&self, side: usize) {
        let mut counts = lock(&self.counts);
        counts.ordered[side] = (counts.ordered[side] - 1).max(0);
    }

    /// Writes the fact of each close that the mover reports, until the mover
    /// is gone. A report for no opening of this opener changes nothing.
    pub fn closes(&self) -> io::Result<()> {
        while let Some((bytes, _)) = self.mover.recv()? {
            let moved = match FromMover::decode(&bytes) {
                Ok(FromMover::Moved(moved)) => moved,
                Ok(FromMover::NoFlow { inward }) => {
                    self.answered(inward as usize);
                    continue;
                }
                Err(_) => continue,
            };
            let Some(Moving {
                mut fields,
                started,
                flow,
                slot,
            }) = lock(&self.moving).remove(&moved.id)
            else {
                continue;
            };
            let side = slot.side as usize;
            if flow {
                lock(&self.counts).flows[side] -= 1;
            }
            if moved.replaced {
                self.answered(side);
            }
            drop(slot);
            // This thread waits for no other: the mover waits for it. The
            // event wakes the thread of the flows. A full queue needs none.
            if flow {
                lock(&self.closed).push(moved.id);
                let _ = self.events.try_send(Event::Closed);
            }
            fields.extend([("up", moved.up.into()), ("down", moved.down.into())]);
            if moved.reset {
                fields.push(("reset", true.into()));
            }
            fields.push(("ms", (started.elapsed().as_millis() as u64).into()));
            match flow {
                true => self.facts.flow("close", &fields),
                false => self.facts.write("close", &fields),
            }
        }
        Ok(())
    }

    /// Reads the gate's records until the gate is gone, and then ends the
    /// threads that wait for a peer, a flow or the resolver.
    pub fn serve(self: &Arc<Self>) -> io::Result<()> {
        let served = self.read_gate();
        self.end();
        served
    }

    /// Wakes the threads of `read_gate` that last as long as the opener. Each
    /// holds the opener, so none ends by the drop of a sender. The thread that
    /// sends to the gate ends when the opener is dropped, and a thread of one
    /// opening ends at the time limit of its wait.
    fn end(&self) {
        self.over.store(true, Ordering::SeqCst);
        for (_, listener) in lock(&self.listeners).iter() {
            sys::wake(listener);
        }
        for socket in self.claimed.values() {
            sys::wake(socket);
        }
        // The reading direction alone: an end of the socket would end the
        // resolver's process before this one.
        sys::wake(&self.resolver);
        let _ = self.events.send(Event::Over);
    }

    fn read_gate(self: &Arc<Self>) -> io::Result<()> {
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
        if let Some(events) = lock(&self.evented).take() {
            let me = Arc::clone(self);
            thread::Builder::new().spawn(move || me.flows(events))?;
            for (port, listener) in lock(&self.listeners).iter() {
                let (me, port, listener) = (Arc::clone(self), *port, Arc::clone(listener));
                thread::Builder::new().spawn(move || me.accepts(port, &listener))?;
            }
            for ((port, _), socket) in &self.claimed {
                let (me, port, socket) = (Arc::clone(self), *port, Arc::clone(socket));
                thread::Builder::new().spawn(move || me.datagrams(port, &socket))?;
            }
        }
        let mut buf = Vec::new();
        while let Some((len, passed)) = self.gate.recv_big(&mut buf)? {
            // A record that does not decode comes from a gate that is wrong. A
            // descriptor that came with it closes here.
            let Ok(record) = Up::decode(&buf[..len]) else {
                continue;
            };
            match record {
                Up::Tcp { id, addr, port } => {
                    let (sender, later) = mpsc::sync_channel(MAX_LATER);
                    let slot = {
                        let mut connections = lock(&self.connections);
                        // The number of an opening that still waits for the
                        // gate. A second opening under it would take the
                        // place of the first in the map, and the bound
                        // would count the two as one. No answer follows:
                        // each answer names the number, and so the first.
                        if connections.contains_key(&id) {
                            continue;
                        }
                        let slot = self.slot_for_a_connection();
                        if slot.is_some() {
                            connections.insert(id, sender);
                        }
                        slot
                    };
                    let me = Arc::clone(self);
                    let task = passed.into_iter().next();
                    let started = slot.is_some_and(|slot| {
                        self.pool
                            .run(Box::new(move || {
                                me.connection(id, addr, port, later, slot, task);
                                lock(&me.connections).remove(&id);
                            }))
                            .is_ok()
                    });
                    if !started {
                        lock(&self.connections).remove(&id);
                        let refuse = Down::Refuse { id, alert: false };
                        let _ = self.queue.try_send(refuse.encode());
                    }
                }
                Up::Hello { id, hello } => {
                    if let Some(sender) = lock(&self.connections).get(&id) {
                        let _ = sender.try_send(Later::Hello(hello));
                    }
                }
                Up::Sock { id } => {
                    let fd = passed.into_iter().next();
                    if let (Some(sender), Some(fd)) = (lock(&self.connections).get(&id), fd) {
                        let _ = sender.try_send(Later::Sock(fd));
                    }
                }
                // The reader waits for no thread: with a full queue, the
                // datagram is lost, and a socket that came with it closes.
                // The gate keeps the pair of the flow until a word of the
                // opener, so the number goes to the thread of the flows.
                //
                // This cannot lock up. The gate's threads wait in their sends
                // until this reader reads, and this reader waits for no send
                // and no queue: it holds the lock of `lost` for one push. The
                // thread of the flows sends the word, and waits until the
                // gate's reader reads. That reader waits for no send either.
                Up::Flow { id, from, to, data } => {
                    let event = Event::Out {
                        id,
                        from,
                        to,
                        data,
                        inner: passed.into_iter().next(),
                    };
                    if self.events.try_send(event).is_err() {
                        let mut lost = lock(&self.lost);
                        // The gate has no more pairs than this. A gate that
                        // sends more is wrong, and keeps its pairs for a time.
                        if lost.len() < MAX_CONNECTIONS {
                            lost.push(id);
                        }
                    }
                }
                Up::Datagram { id, data } => {
                    let _ = self.events.try_send(Event::Stray { id, data });
                }
                Up::InSock { id } | Up::InNone { id } => {
                    let inner = passed.into_iter().next();
                    match lock(&self.inbound).get(&id) {
                        Some(sender) => {
                            let _ = sender.try_send(match inner {
                                Some(fd) => Later::Sock(fd),
                                None => Later::NoSock,
                            });
                        }
                        None => {
                            let _ = self.events.try_send(Event::InAnswer { id, inner });
                        }
                    }
                }
                Up::Refused { addr, packet } => self.refused_by_table(addr, packet),
                Up::Ask { id, qtype, name } => {
                    let me = Arc::clone(self);
                    let busy = self.questions.fetch_add(1, Ordering::SeqCst) >= MAX_QUESTIONS;
                    let started = !busy
                        && self
                            .pool
                            .run(Box::new(move || {
                                me.question(id, qtype, name);
                                me.questions.fetch_sub(1, Ordering::SeqCst);
                            }))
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

/// True when `fd` is an IP socket of this type. A wrong gate may pass any
/// descriptor. The mover would read a closed stream, in the place of the
/// socket of a flow, as empty datagrams without end.
fn is_ip(fd: &OwnedFd, kind: Type) -> bool {
    let socket = socket2::SockRef::from(fd);
    socket.r#type().is_ok_and(|found| found == kind)
        && socket
            .local_addr()
            .is_ok_and(|addr| addr.as_socket().is_some())
}

/// The address of no interface, at `port`: a socket bound to it takes the
/// port on each address of the host.
fn unspecified(v6: bool, port: u16) -> SocketAddr {
    match v6 {
        true => SocketAddr::from((Ipv6Addr::UNSPECIFIED, port)),
        false => SocketAddr::from((Ipv4Addr::UNSPECIFIED, port)),
    }
}

/// The port of the host for the flows of one local port of the task, in one
/// family. The first flow makes it: an unconnected socket, bound to a port
/// that the kernel chooses.
///
/// The socket is bound with no `SO_REUSEPORT`, so the kernel chooses a port
/// that no other socket holds: with the option, it may choose a port that
/// another task's opener shares, since one user owns both. The option
/// follows the bind, for the connected sockets of the flows.
fn host_port(
    flows: &mut Flows,
    claimed: &HashMap<(u16, bool), Arc<Socket>>,
    key: (u16, bool),
) -> io::Result<u16> {
    if let Some(port) = flows.ports.get(&key) {
        return Ok(port.port);
    }
    // A claimed port of a family that the host lacks has no socket.
    if claimed.keys().any(|(port, _)| *port == key.0) {
        return Err(io::ErrorKind::AddrNotAvailable.into());
    }
    let any = unspecified(key.1, 0);
    let wild = Socket::new(Domain::for_address(any), Type::DGRAM, Some(Protocol::UDP))?;
    if key.1 {
        wild.set_only_v6(true)?;
    }
    wild.bind(&any.into())?;
    wild.set_reuse_port(true)?;
    let port = wild
        .local_addr()?
        .as_socket()
        .map(|addr| addr.port())
        .ok_or(io::ErrorKind::AddrNotAvailable)?;
    flows.ports.insert(
        key,
        HostPort {
            wild: Arc::new(wild),
            port,
            flows: 0,
            claimed: false,
        },
    );
    Ok(port)
}

/// Frees a port of the host that got no flow.
fn release(flows: &mut Flows, key: (u16, bool)) {
    if flows
        .ports
        .get(&key)
        .is_some_and(|port| port.flows == 0 && !port.claimed)
    {
        flows.ports.remove(&key);
    }
}

/// The host's socket of one flow: bound to the port of the flow, and
/// connected to its far end, so the kernel gives it the datagrams of that
/// far end alone. `SO_REUSEPORT` is on the opener's own sockets of one port
/// of one task, and on no other socket.
///
/// Between the bind and the connect, the socket is one more unconnected
/// socket of its port, and the kernel gives it datagrams of any source. The
/// mover reads the socket and checks no source. So the socket gets a filter
/// of the kernel before its bind, which passes the far end alone. A
/// datagram of another source that the kernel gives the socket in that
/// moment is lost: no other socket of the port gets it. With `by`, the
/// filter also drops what did not arrive by this interface.
fn flow_socket(local: SocketAddr, far: SocketAddr, by: Option<u32>) -> io::Result<Socket> {
    let socket = Socket::new(Domain::for_address(far), Type::DGRAM, Some(Protocol::UDP))?;
    if far.is_ipv6() {
        socket.set_only_v6(true)?;
    }
    sys::only_from(socket.as_fd(), far, by)?;
    socket.set_reuse_port(true)?;
    socket.bind(&local.into())?;
    socket.connect(&far.into())?;
    Ok(socket)
}

/// How long a far side may take no byte that waits for it, and confirm none.
/// The kernel then ends the connection, and the pair ends with it. Without
/// this limit, a far side that reads nothing holds a pair for as long as it
/// likes after the task ended its direction in good order.
const FAR_WAIT: Duration = Duration::from_secs(600);

/// The error of a connection that ended at the host itself.
const AT_THE_HOST: &str = "the connection ends at the host";

/// The text of an error of a connected socket, for the fact of its close.
fn said_of(error: &io::Error) -> String {
    match error.get_ref() {
        Some(inner) if inner.to_string() == AT_THE_HOST => AT_THE_HOST.to_string(),
        _ => error.kind().to_string(),
    }
}

/// The rule of each connected socket of an opening, before a byte moves: an
/// error says that `socket`, which the opener connected to `to`, ends at the
/// host itself.
///
/// The decision asks the kernel before the connect, and the host can take the
/// address in between. Two things tell that. The two ends have one address:
/// the kernel chose the destination as its own source. Or the kernel's route
/// says that the host holds the address: with several addresses, the source
/// can be another one of the host.
///
/// The host's loopback is no error: a `host` allowance alone gives it.
fn off_the_host(
    socket: SockRef<'_>,
    transport: Transport,
    to: SocketAddr,
    world: &dyn World,
) -> io::Result<()> {
    if plain(to.ip()).is_loopback() {
        return Ok(());
    }
    let ip = |addr: SockAddr| addr.as_socket().map(|addr| plain(addr.ip()));
    let one_address = ip(socket.local_addr()?) == ip(socket.peer_addr()?);
    if one_address || world.host_holds(to.ip(), Some((transport, to.port()))) {
        return Err(io::Error::other(AT_THE_HOST));
    }
    Ok(())
}

/// Connects a TCP socket of the host. The connect blocks, and ends with an
/// error after `CONNECT_WAIT`: the kernel bounds a blocking connect by the
/// socket's limit of time for a send.
///
/// A connection that ends at the host is an error: see `off_the_host`.
fn dial(to: SocketAddr, world: &dyn World) -> io::Result<TcpStream> {
    let socket = Socket::new(Domain::for_address(to), Type::STREAM, Some(Protocol::TCP))?;
    socket.set_write_timeout(Some(CONNECT_WAIT))?;
    match socket.connect(&to.into()) {
        Ok(()) => {
            let stream: TcpStream = socket.into();
            if let Err(error) = off_the_host((&stream).into(), Transport::Tcp, to, world) {
                reset(stream);
                return Err(error);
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

/// The process: `sealab-tether opener SET NAMESERVER... GATE RESOLVER MOVER READY
/// FACTS CLAIMED...`. A nameserver is an address with a port, and each word
/// from the first number on is a descriptor. `CLAIMED` is each socket of a
/// claimed port.
pub fn main(args: &[String], confined: bool) -> Result<(), String> {
    let set =
        Set::parse(args.first().ok_or("the opener takes a set")?).map_err(|e| e.to_string())?;
    let first_fd = args
        .iter()
        .position(|word| word.parse::<i32>().is_ok())
        .filter(|first| *first >= 1 && args.len() - first >= 5)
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
    let mut claimed = Vec::new();
    for at in 6..=args.len() - first_fd {
        claimed.push(Socket::from(fd(at)?));
    }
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
    opener
        .claim(claimed)
        .map_err(|e| format!("a claimed socket: {e}"))?;
    if opener.most < MAX_CONNECTIONS {
        eprintln!(
            "sealab-tether opener: the hard limit of open descriptors is {limit}: a task has at most {} openings at one time, and not {MAX_CONNECTIONS}",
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
    use crate::decide::tests::Model;
    use crate::decide::{HOST_NAME, OLD_HOST_NAME};
    use crate::facts::FLOW_BURST;
    use crate::flow::Limits;
    use crate::join::tests::pair;
    use crate::resolver::tests::Nameserver;
    use std::io::Read;
    use std::net::{TcpListener, UdpSocket};

    /// An opener, a mover and a resolver in threads, with a scripted nameserver behind.
    /// The test holds the gate's end, and reads the facts from a file.
    pub struct Bench {
        /// The gate's end of the socket to the opener, until a gate takes it.
        pub gate: Option<Chan>,
        facts: std::path::PathBuf,
        opener: Arc<Opener>,
        _nameserver: Option<Nameserver>,
    }

    pub fn bench(set: &str, tag: &str) -> Bench {
        bench_at(
            set,
            tag,
            resolver::tests::nameserver(resolver::tests::script),
        )
    }

    /// A bench with this nameserver behind.
    pub fn bench_at(set: &str, tag: &str, nameserver: Nameserver) -> Bench {
        bench_with(set, tag, nameserver, Limits::default(), Vec::new(), None)
    }

    /// A bench for flows and peers: the mover ends a flow after `limits`,
    /// the opener holds the sockets of `claimed`, and at most `most` openings.
    fn bench_flows(
        set: &str,
        tag: &str,
        limits: Limits,
        claimed: Vec<Socket>,
        most: Option<usize>,
    ) -> Bench {
        let nameserver = resolver::tests::nameserver(resolver::tests::script);
        bench_with(set, tag, nameserver, limits, claimed, most)
    }

    /// A bench whose thread of the flows takes no event until the test calls
    /// the function that comes with it. The queue of events fills meanwhile.
    pub fn bench_stalled(set: &str, tag: &str, claimed: Vec<Socket>) -> (Bench, impl FnOnce()) {
        let nameserver = resolver::tests::nameserver(resolver::tests::script);
        let (mut bench, opener) =
            bench_made(set, tag, nameserver.0, Limits::default(), claimed, None);
        bench._nameserver = Some(nameserver);
        // `serve` starts no thread for the flows and the claimed ports when
        // it finds no queue.
        let events = lock(&opener.evented).take().unwrap();
        for ((port, _), socket) in &opener.claimed {
            let (me, port, socket) = (Arc::clone(&opener), *port, Arc::clone(socket));
            thread::spawn(move || me.datagrams(port, &socket));
        }
        let me = Arc::clone(&opener);
        thread::spawn(move || opener.serve());
        (bench, move || {
            thread::spawn(move || me.flows(events));
        })
    }

    fn bench_with(
        set: &str,
        tag: &str,
        nameserver: Nameserver,
        limits: Limits,
        claimed: Vec<Socket>,
        most: Option<usize>,
    ) -> Bench {
        let (mut bench, opener) = bench_made(set, tag, nameserver.0, limits, claimed, most);
        bench._nameserver = Some(nameserver);
        thread::spawn(move || opener.serve());
        bench
    }

    /// A bench whose opener does not serve yet.
    fn bench_made(
        set: &str,
        tag: &str,
        nameserver: SocketAddr,
        limits: Limits,
        claimed: Vec<Socket>,
        most: Option<usize>,
    ) -> (Bench, Arc<Opener>) {
        let facts = std::env::temp_dir().join(format!(
            "sealab-tether-test-{}-{tag}.facts",
            std::process::id()
        ));
        let file = std::fs::File::create(&facts).unwrap();
        let (gate, opener_side) = Chan::pair().unwrap();
        let (to_resolver, resolver_side) = Chan::pair().unwrap();
        let (to_mover, mover_side) = Chan::pair().unwrap();
        thread::spawn(move || resolver::serve(resolver_side));
        thread::spawn(move || crate::mover::serve_with(mover_side, limits));
        let mut opener = Opener::new(
            Set::parse(set).unwrap(),
            opener_side,
            to_resolver,
            vec![nameserver],
            to_mover,
            Facts::new(file),
        );
        opener.claim(claimed).unwrap();
        if let Some(most) = most {
            opener.most = most;
        }
        let opener = Arc::new(opener);
        let me = Arc::clone(&opener);
        thread::spawn(move || me.closes());
        let bench = Bench {
            gate: Some(gate),
            facts,
            opener: Arc::clone(&opener),
            _nameserver: None,
        };
        (bench, opener)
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

        /// Sends a record with one socket, as the gate does.
        fn send_with(&self, up: Up, socket: &Socket) {
            self.chan()
                .send_with(&up.encode(), &[socket.as_fd()])
                .unwrap();
        }

        /// The next record of the opener, which may carry a datagram,
        /// within 20 seconds.
        fn recv_big(&self) -> Down {
            socket2::SockRef::from(self.chan())
                .set_read_timeout(Some(Duration::from_secs(20)))
                .unwrap();
            let mut buf = Vec::new();
            let (len, _) = self
                .chan()
                .recv_big(&mut buf)
                .expect("no record of the opener")
                .unwrap();
            Down::decode(&buf[..len]).unwrap()
        }

        /// True when the opener sends no record for a short time.
        fn silent(&self) -> bool {
            socket2::SockRef::from(self.chan())
                .set_read_timeout(Some(Duration::from_millis(300)))
                .unwrap();
            self.chan().recv_big(&mut Vec::new()).is_err()
        }

        /// The facts with this `ev`, once `count` of them stand.
        fn facts_of(&self, ev: &str, count: usize) -> Vec<Value> {
            for _ in 0..1000 {
                let text = std::fs::read_to_string(&self.facts).unwrap();
                let facts: Vec<Value> = whole_lines(&text)
                    .map(|line| serde_json::from_str::<Value>(line).unwrap())
                    .filter(|fact| fact["ev"] == ev)
                    .collect();
                if facts.len() >= count {
                    return facts;
                }
                thread::sleep(Duration::from_millis(10));
            }
            panic!("no {count} facts {ev}");
        }

        /// The facts so far, once one with this `ev` is among them.
        pub fn facts(&self, ev: &str) -> Vec<Value> {
            for _ in 0..400 {
                let text = std::fs::read_to_string(&self.facts).unwrap();
                let facts: Vec<Value> = whole_lines(&text)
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
        /// Ends each thread of the bench, and of a gate that it serves.
        fn drop(&mut self) {
            let _ = std::fs::remove_file(&self.facts);
            let opener = &self.opener;
            for chan in [&*opener.gate, &opener.mover, &opener.resolver] {
                let _ = SockRef::from(chan).shutdown(std::net::Shutdown::Both);
            }
            if !thread::panicking() {
                alone(opener);
            }
        }
    }

    fn name(text: &str) -> Name {
        Name::parse(text).unwrap()
    }

    /// Waits for the threads that hold `held` to end.
    #[track_caller]
    pub fn alone<T>(held: &Arc<T>) {
        for _ in 0..1000 {
            if Arc::strong_count(held) == 1 {
                return;
            }
            thread::sleep(Duration::from_millis(10));
        }
        panic!("{} threads do not end", Arc::strong_count(held) - 1);
    }

    #[test]
    fn serve_ends_each_thread_of_the_opener_with_the_gate() {
        let (set, sockets, _, _) =
            claimed(|port, _| format!("in tcp {port} from host; in udp {port} from host"));
        let (gate, opener_side) = Chan::pair().unwrap();
        let (to_resolver, _resolver) = Chan::pair().unwrap();
        let (to_mover, _mover) = Chan::pair().unwrap();
        let mut opener = Opener::new(
            Set::parse(&set).unwrap(),
            opener_side,
            to_resolver,
            vec!["127.0.0.1:53".parse().unwrap()],
            to_mover,
            Facts::new(std::fs::File::create("/dev/null").unwrap()),
        );
        opener.claim(sockets).unwrap();
        let opener = Arc::new(opener);
        let me = Arc::clone(&opener);
        let served = thread::spawn(move || me.serve());
        drop(gate);
        served.join().unwrap().unwrap();
        alone(&opener);
        // The thread that sends to the gate ends with the opener.
        let to_gate = Arc::clone(&opener.gate);
        drop(opener);
        alone(&to_gate);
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
            "out tcp to 0.0.0.0/0:1-65535; out tls to public:443; out tcp to host:1-65535",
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
                let error = dial(listener.local_addr().unwrap(), &Model).unwrap_err();
                assert_eq!(error.to_string(), AT_THE_HOST);
            }
            Err(_) => eprintln!("skip: this host routes no IPv4"),
        }
        // The host's loopback is the one address where both ends are the host's.
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let far = dial(listener.local_addr().unwrap(), &Model).unwrap();
        assert_eq!(
            socket2::SockRef::from(&far).tcp_user_timeout().unwrap(),
            Some(FAR_WAIT)
        );
    }

    #[test]
    fn a_connected_socket_ends_at_the_host_by_its_own_address_or_by_the_kernels_word() {
        /// A host that holds each address, or none.
        struct Holds(bool);
        impl World for Holds {
            fn host_holds(&self, _: IpAddr, _: Option<(Transport, u16)>) -> bool {
                self.0
            }
            fn names_of(&self, _: IpAddr) -> Vec<Name> {
                Vec::new()
            }
            fn mapped(&self, _: &Name) -> Vec<IpAddr> {
                Vec::new()
            }
            fn resolve(&self, _: &Name, _: bool) -> Vec<IpAddr> {
                Vec::new()
            }
        }
        // The kernel connects a socket for 0.0.0.0 to the host itself, so
        // this address stands for one that became the host's.
        let any = |port: u16| SocketAddr::from(([0, 0, 0, 0], port));
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        for holds in [false, true] {
            let error = dial(any(port), &Holds(holds)).unwrap_err();
            assert_eq!(error.to_string(), AT_THE_HOST);
            assert!(dial(listener.local_addr().unwrap(), &Holds(holds)).is_ok());
        }
        // The host may choose another of its addresses as the source. The
        // two ends then differ, and the kernel's route tells.
        let (_far, port) = far_side();
        let ends = |local: &str, to: SocketAddr, holds: bool| {
            let socket = UdpSocket::bind(local).unwrap();
            socket.connect(("127.0.0.1", port)).unwrap();
            let checked = off_the_host((&socket).into(), Transport::Udp, to, &Holds(holds));
            checked.map_err(|error| error.to_string())
        };
        let refused = Err(AT_THE_HOST.to_string());
        let public = SocketAddr::from(([198, 41, 0, 4], port));
        assert_eq!(ends("127.0.0.1:0", public, false), refused);
        assert_eq!(ends("127.0.0.2:0", public, false), Ok(()));
        assert_eq!(ends("127.0.0.2:0", public, true), refused);
        let loopback = SocketAddr::from(([127, 0, 0, 1], port));
        assert_eq!(ends("127.0.0.1:0", loopback, true), Ok(()));
    }

    /// An opener with no thread, for a test that acts in the place of the
    /// thread of the flows. It gives the gate's end and the mover's end.
    fn still(set: &str, tag: &str) -> (Opener, Chan, Chan, std::path::PathBuf) {
        let (gate, opener_side) = Chan::pair().unwrap();
        let (to_resolver, _resolver) = Chan::pair().unwrap();
        let (to_mover, mover) = Chan::pair().unwrap();
        for chan in [&gate, &mover] {
            socket2::SockRef::from(chan)
                .set_read_timeout(Some(Duration::from_secs(5)))
                .unwrap();
        }
        let facts =
            std::env::temp_dir().join(format!("sealab-tether-test-{}-{tag}", std::process::id()));
        let opener = Opener::new(
            Set::parse(set).unwrap(),
            opener_side,
            to_resolver,
            vec!["127.0.0.1:53".parse().unwrap()],
            to_mover,
            Facts::new(std::fs::File::create(&facts).unwrap()),
        );
        (opener, gate, mover, facts)
    }

    #[test]
    fn a_datagram_after_the_close_of_a_flow_is_decided_anew() {
        let (far, port) = far_side();
        let set = format!("out udp to host:{port}");
        let (opener, _gate, mover, facts) = still(&set, "after-close");
        let opener = Arc::new(opener);
        let me = Arc::clone(&opener);
        thread::spawn(move || me.closes());
        let mut flows = Flows::default();
        let first = |id, data: &[u8]| {
            let (_task, inner) = crate::flow::tests::pair();
            Event::Out {
                id,
                from: task_at(5000),
                to: host_at(port),
                data: data.to_vec(),
                inner: Some(inner.into()),
            }
        };
        opener.event(&mut flows, first(1, b"one"));
        let mut buf = [0u8; 16];
        assert_eq!(far.recv(&mut buf).unwrap(), 3);
        // The mover reports the close of the flow.
        let moved = crate::wire::Moved {
            id: 1,
            up: 0,
            down: 0,
            reset: false,
            replaced: false,
        };
        mover.send(&moved.encode()).unwrap();
        let count = |ev: &str| {
            let text = std::fs::read_to_string(&facts).unwrap();
            let member = format!("\"ev\":\"{ev}\"");
            whole_lines(&text)
                .filter(|line| line.contains(&member))
                .count()
        };
        for _ in 0..500 {
            if count("close") == 1 {
                break;
            }
            thread::sleep(Duration::from_millis(10));
        }
        assert_eq!(count("close"), 1);
        // The task's next datagram reaches the thread of the flows before
        // the event of the close does: two threads of the opener send them.
        opener.event(&mut flows, first(2, b"two"));
        assert_eq!(far.recv(&mut buf).unwrap(), 3);
        assert_eq!(count("open"), 2, "it went on the closed flow");
        let _ = std::fs::remove_file(&facts);
    }

    #[test]
    fn a_peer_with_port_0_gets_no_flow() {
        let (opener, gate, _mover, facts) = still("in udp 5000 from host", "port-0");
        let mut flows = Flows::default();
        let knock = Event::In {
            port: 5000,
            peer: SocketAddr::from(([127, 0, 0, 1], 0)),
            at: None,
            data: b"knock".to_vec(),
        };
        opener.event(&mut flows, knock);
        assert!(flows.by_opening.is_empty(), "the peer has a flow");
        let text = std::fs::read_to_string(&facts).unwrap();
        let _ = std::fs::remove_file(&facts);
        let refused: Value = serde_json::from_str(text.lines().next().unwrap()).unwrap();
        assert_eq!(
            (&refused["ev"], &refused["why"], &refused["dir"]),
            (&"refuse".into(), &"peer-address".into(), &"in".into())
        );
        // No request for a socket reaches the gate.
        socket2::SockRef::from(&gate)
            .set_read_timeout(Some(Duration::from_millis(300)))
            .unwrap();
        assert!(gate.recv_big(&mut Vec::new()).is_err());
    }

    #[test]
    fn a_flow_that_ends_at_the_host_sends_no_datagram() {
        let (opener, gate, mover, facts) = still("out udp to public:1-65535", "flow-at-host");
        let (at_host, port) = far_side();
        let mut flows = Flows::default();
        // The decision gave a public address, and the kernel now connects
        // the flow to the host itself, as it does for 0.0.0.0.
        let to = SocketAddr::from(([198, 41, 0, 4], port));
        let decided = Decided {
            far: SocketAddr::from(([0, 0, 0, 0], port)),
            allowance: 0,
            name: None,
            slot: opener.room(Side::Out).unwrap(),
        };
        let (_task, inner) = crate::flow::tests::pair();
        let pair = (task_at(5000), to);
        opener.open_flow(&mut flows, 1, pair, b"first", inner.into(), decided);
        at_host
            .set_read_timeout(Some(Duration::from_millis(300)))
            .unwrap();
        assert!(at_host.recv(&mut [0u8; 8]).is_err(), "the host got it");
        // The gate drops the next datagrams of the pair, as after a refusal.
        let word = Down::decode(&gate.recv().unwrap().unwrap().0).unwrap();
        let refused = true;
        assert_eq!(word, Down::FlowEnd { id: 1, refused });
        // Nothing stays: no flow, no port, no place, no order to the mover.
        assert!(flows.by_opening.is_empty() && flows.ports.is_empty());
        assert_eq!(lock(&opener.counts).openings, [0, 0]);
        socket2::SockRef::from(&mover)
            .set_nonblocking(true)
            .unwrap();
        assert!(mover.recv().is_err());
        // The facts are those of a TCP connection that ends at the host.
        ends_at_the_host(facts);
    }

    #[test]
    fn a_flow_of_a_peer_whose_address_the_host_took_reaches_no_task() {
        let (opener, gate, _mover, facts) = still("in udp 9 from public", "peer-at-host");
        let (_at_host, port) = far_side();
        let claimed = claim::tests::free_port();
        let mut flows = Flows::default();
        // The peer had a public address at its check, and the kernel now
        // connects the flow to the host itself.
        let admitted = Admitted {
            allowance: 0,
            shown: SocketAddr::from(([198, 41, 0, 4], port)),
            on_host: false,
            slot: opener.room(Side::In).unwrap(),
        };
        let peer = SocketAddr::from(([0, 0, 0, 0], port));
        opener.open_peer(
            &mut flows,
            claimed,
            (peer, None),
            b"first".to_vec(),
            admitted,
        );
        socket2::SockRef::from(&gate).set_nonblocking(true).unwrap();
        assert!(gate.recv().is_err(), "the gate gets the datagram");
        assert!(flows.by_opening.is_empty() && flows.ports.is_empty());
        assert_eq!(lock(&opener.counts).openings, [0, 0]);
        ends_at_the_host(facts);
    }

    /// The whole lines of `text`. A reader of a file that grows can meet the
    /// first part of a line alone: the kernel shows a write page by page.
    fn whole_lines(text: &str) -> std::str::Lines<'_> {
        text[..text.rfind('\n').map_or(0, |end| end + 1)].lines()
    }

    /// Holds that the file has the `open` and the `close` of one flow that
    /// ended at the host, and removes it.
    fn ends_at_the_host(facts: std::path::PathBuf) {
        let text = std::fs::read_to_string(&facts).unwrap();
        let _ = std::fs::remove_file(facts);
        let said: Vec<Value> = text
            .lines()
            .map(|line| serde_json::from_str(line).unwrap())
            .collect();
        assert_eq!(said.len(), 2, "{text}");
        assert_eq!(
            (&said[0]["ev"], &said[1]["ev"]),
            (&"open".into(), &"close".into())
        );
        let close = &said[1];
        assert_eq!(
            (
                &close["error"],
                &close["up"],
                &close["down"],
                &close["proto"]
            ),
            (&AT_THE_HOST.into(), &0.into(), &0.into(), &"udp".into())
        );
    }

    #[test]
    fn tcp_to_port_53_is_refused_under_each_port() {
        let bench = bench(
            "out tcp to 8.8.8.8:1-65535; out tcp to host:1-65535",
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
            &format!("out tls to host:{port}; out tls to ok.test:443"),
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
        let bench = bench("out tls to ok.test:443; out tcp to www.test:22", "names");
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
            "out tcp to ok.test:5432; out tcp to 10.0.0.0/8:5432",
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

    /// A nameserver that gives `rcode` and these addresses for each name, the
    /// family of the question alone.
    fn gives(rcode: u8, addrs: Vec<IpAddr>) -> Nameserver {
        use crate::dns::tests::{answer, record};
        resolver::tests::nameserver(move |question, query| {
            let records: Vec<Vec<u8>> = addrs
                .iter()
                .map(|addr| match addr {
                    IpAddr::V4(a) => (dns::A, a.octets().to_vec()),
                    IpAddr::V6(a) => (dns::AAAA, a.octets().to_vec()),
                })
                .filter(|(kind, _)| *kind == question.qtype)
                .map(|(kind, data)| record(&[0xc0, 12], kind, 60, &data))
                .collect();
            vec![answer(query, rcode, &records)]
        })
    }

    fn addresses(texts: &[&str]) -> Vec<IpAddr> {
        texts.iter().map(|text| text.parse().unwrap()).collect()
    }

    /// The addresses that the opener gives the task for `ok.test`.
    fn given(bench: &Bench, id: u32, qtype: u16) -> Vec<IpAddr> {
        bench.send(Up::Ask {
            id,
            qtype,
            name: name("ok.test"),
        });
        match bench.recv() {
            Down::Answer { addrs, .. } => addrs,
            other => panic!("{other:?}"),
        }
    }

    #[test]
    fn an_answer_holds_no_address_that_each_connection_refuses() {
        let mut all = addresses(&[
            "93.184.216.34",
            "127.0.0.1",
            "0.0.0.0",
            "224.0.0.1",
            "10.255.255.1",
            "10.0.0.7",
            "::1",
            "fd00:7261::1",
            "::ffff:93.184.216.34",
            "::ffff:10.0.0.7",
        ]);
        // An address of an interface of this host, which no prefix reaches.
        match std::net::UdpSocket::bind("0.0.0.0:0")
            .and_then(|socket| socket.connect("192.0.2.1:9").and(socket.local_addr()))
        {
            Ok(own) => all.insert(1, own.ip()),
            Err(_) => eprintln!("skip: this host routes no IPv4"),
        }
        let bench = bench_at(
            "out tls to ok.test:443; out tcp to 0.0.0.0/0:80; out tcp to [::]/0:80",
            "answer-refused",
            gives(dns::NOERROR, all.clone()),
        );
        assert_eq!(
            given(&bench, 1, dns::A),
            addresses(&["93.184.216.34", "10.0.0.7"])
        );
        assert_eq!(given(&bench, 2, dns::AAAA), addresses(&[]));
        // A prefix with port 53 alone opens nothing.
        let bench = bench_at(
            "out tls to ok.test:443; out tcp to 10.0.0.0/8:53",
            "answer-53",
            gives(dns::NOERROR, addresses(&["93.184.216.34", "10.0.0.7"])),
        );
        assert_eq!(given(&bench, 1, dns::A), addresses(&["93.184.216.34"]));
    }

    #[test]
    fn no_address_of_a_name_that_does_not_exist_is_kept() {
        let bench = bench_at(
            "out tcp to ok.test:22",
            "nxdomain",
            gives(dns::NXDOMAIN, addresses(&["93.184.216.34"])),
        );
        assert_eq!(given(&bench, 1, dns::A), addresses(&[]));
        let fact = bench.facts("resolve").pop().unwrap();
        assert_eq!(fact["addrs"], Value::from(Vec::<String>::new()), "{fact}");
        // The name map holds nothing for the name.
        bench.send(Up::Tcp {
            id: 2,
            addr: "93.184.216.34".parse().unwrap(),
            port: 22,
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
    fn the_name_of_the_host_needs_a_host_allowance() {
        let ask = |bench: &Bench, id, of, qtype| {
            bench.send(Up::Ask {
                id,
                qtype,
                name: name(of),
            });
            bench.recv()
        };
        for (of, tag) in [(HOST_NAME, "host-name"), (OLD_HOST_NAME, "old-host-name")] {
            let with = bench("out tcp to host:3000", tag);
            assert_eq!(
                ask(&with, 1, of, dns::A),
                Down::Answer {
                    id: 1,
                    rcode: 0,
                    ttl: HOST_TTL,
                    addrs: vec![HOST_V4.into()]
                }
            );
            assert_eq!(
                ask(&with, 2, of, dns::AAAA),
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
                (&of.into(), &"out tcp to host:3000".into())
            );
            // `public` permits each lookup of the nameserver, and this name is no such lookup.
            let without = bench(
                "out tcp to public:3000; out tls to *.rasta.internal:443; out tls to *.sealab.internal:443",
                &format!("no-{tag}"),
            );
            assert_eq!(
                ask(&without, 1, of, dns::A),
                Down::Answer {
                    id: 1,
                    rcode: dns::NXDOMAIN,
                    ttl: 0,
                    addrs: vec![]
                }
            );
            assert_eq!(without.facts("refuse-name").len(), 1);
        }
    }

    #[test]
    fn the_facts_of_lookups_have_a_rate_of_their_own() {
        // The opener answers the name of the host itself: a task gets such
        // an answer with one datagram, as it gets a refusal.
        let bench = bench("out tcp to host:1", "resolve-rate");
        const QUESTIONS: u32 = 2000;
        for id in 0..QUESTIONS {
            ask(&bench, id, HOST_NAME);
            assert!(matches!(bench.recv(), Down::Answer { rcode: 0, .. }));
        }
        // The lookups take nothing from the rate of refusals: the next one
        // is a fact.
        ask(&bench, QUESTIONS, "example.com");
        assert_eq!(
            bench.recv(),
            Down::Answer {
                id: QUESTIONS,
                rcode: dns::NXDOMAIN,
                ttl: 0,
                addrs: vec![]
            }
        );
        // An opening has no rate.
        bench.send(Up::Tcp {
            id: 1,
            addr: HOST_V4.into(),
            port: 1,
        });
        let facts = bench.facts("open");
        let resolved = facts.iter().filter(|fact| fact["ev"] == "resolve").count();
        assert!((50..100).contains(&resolved), "{resolved} facts of lookups");
        assert!(facts.iter().any(|fact| fact["ev"] == "refuse-name"));
        assert!(facts.iter().all(|fact| fact["why"] != "left-out"));
        let left_out: u64 = facts
            .iter()
            .filter(|fact| fact["of"] == "resolve")
            .map(|fact| fact["count"].as_u64().unwrap())
            .sum();
        assert_eq!(resolved as u64 + left_out, QUESTIONS as u64);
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
    fn equal_questions_that_wait_at_one_time_share_one_exchange() {
        let asked = Arc::new(Mutex::new(Vec::new()));
        let seen = Arc::clone(&asked);
        // A nameserver that takes its time: each question waits meanwhile.
        let server = resolver::tests::nameserver_from(move |from, question, query| {
            lock(&seen).push((from.port(), question.qtype));
            thread::sleep(Duration::from_millis(300));
            resolver::tests::script(question, query)
        });
        let bench = bench_at("out tls to ok.test:443", "shared", server);
        const EQUAL: u32 = 60;
        for id in 0..EQUAL {
            ask(&bench, id, "ok.test");
        }
        // Another type of the same name is another question.
        bench.send(Up::Ask {
            id: EQUAL,
            qtype: dns::AAAA,
            name: name("ok.test"),
        });
        let mut answered = Vec::new();
        for _ in 0..=EQUAL {
            let Down::Answer {
                id, rcode, addrs, ..
            } = bench.recv()
            else {
                panic!("no answer");
            };
            assert_eq!(rcode, 0);
            assert_eq!(addrs.is_empty(), id == EQUAL, "{id}");
            answered.push(id);
        }
        answered.sort();
        assert_eq!(answered, (0..=EQUAL).collect::<Vec<_>>());
        // One socket, and so one port and one id, for the forger to match.
        let first = lock(&asked).clone();
        let of_a = first.iter().filter(|(_, qtype)| *qtype == dns::A).count();
        assert_eq!((of_a, first.len()), (1, 2), "{first:?}");
        // A question after the answer is a new exchange, from a new port.
        ask(&bench, 1000, "ok.test");
        assert!(matches!(
            bench.recv(),
            Down::Answer {
                id: 1000,
                rcode: 0,
                ..
            }
        ));
        let all = lock(&asked).clone();
        assert_eq!(all.len(), 3);
        assert!(first.iter().all(|(port, _)| *port != all[2].0), "{all:?}");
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
            "out tls to silent.test:443; out tls to ok.test:443",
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
        // The test holds most places for questions. The few that stay are
        // enough to fill the socket, and cost the process few threads.
        let held = MAX_QUESTIONS - 16;
        bench.opener.questions.fetch_add(held, Ordering::SeqCst);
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
    fn a_gate_that_repeats_a_number_gets_one_opening_for_it() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        let set = format!("out tcp to host:{port}");
        let bench = bench_flows(&set, "repeat", Limits::default(), Vec::new(), Some(2));
        let tcp = |id: u32| {
            bench.send(Up::Tcp {
                id,
                addr: HOST_V4.into(),
                port,
            })
        };
        // One number, a hundred times: one opening, which waits for its
        // socket. The map of the openings holds each number once, so a
        // repeated number must count once against the bound.
        for _ in 0..100 {
            tcp(7);
        }
        // A second number is the second opening, and the bound is two.
        tcp(8);
        tcp(9);
        tcp(10);
        let (mut go, mut refused) = (Vec::new(), Vec::new());
        socket2::SockRef::from(bench.chan())
            .set_read_timeout(Some(Duration::from_secs(1)))
            .unwrap();
        while let Ok(Some((bytes, _))) = bench.chan().recv() {
            match Down::decode(&bytes).unwrap() {
                Down::Go { id } => go.push(id),
                Down::Refuse { id, .. } => refused.push(id),
                other => panic!("{other:?}"),
            }
        }
        go.sort();
        refused.sort();
        assert_eq!((go, refused), (vec![7, 8], vec![9, 10]));
    }

    #[test]
    fn a_socket_that_comes_with_the_first_record_opens_with_no_second_record() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        let bench = bench(&format!("out tcp to host:{port}"), "with-first");
        let (mut task, accepted) = crate::join::tests::pair();
        let first = Up::Tcp {
            id: 5,
            addr: HOST_V4.into(),
            port,
        };
        bench
            .chan()
            .send_with(&first.encode(), &[accepted.as_fd()])
            .unwrap();
        // The gate hears `Go`, closes its copy, and sends no socket.
        assert_eq!(bench.recv(), Down::Go { id: 5 });
        drop(accepted);
        let (mut far, _) = listener.accept().unwrap();
        task.write_all(b"ping").unwrap();
        let mut bytes = [0u8; 4];
        far.read_exact(&mut bytes).unwrap();
        assert_eq!(&bytes, b"ping");
        // A refusal closes the opener's copy: the task reads the end when
        // the gate's copy is closed too.
        let (mut task, accepted) = crate::join::tests::pair();
        let refused = Up::Tcp {
            id: 6,
            addr: HOST_V4.into(),
            port: port.wrapping_add(1),
        };
        bench
            .chan()
            .send_with(&refused.encode(), &[accepted.as_fd()])
            .unwrap();
        assert!(matches!(bench.recv(), Down::Refuse { id: 6, .. }));
        drop(accepted);
        assert_eq!(task.read(&mut bytes).unwrap(), 0);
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
    /// A UDP socket of the host's loopback that a test reads, with its port.
    fn far_side() -> (UdpSocket, u16) {
        let socket = UdpSocket::bind("127.0.0.1:0").unwrap();
        socket
            .set_read_timeout(Some(Duration::from_secs(20)))
            .unwrap();
        let port = socket.local_addr().unwrap().port();
        (socket, port)
    }

    /// The task's address, and the address that stands for the host.
    fn task_at(port: u16) -> SocketAddr {
        SocketAddr::from((OWN_V4, port))
    }

    fn host_at(port: u16) -> SocketAddr {
        SocketAddr::from((HOST_V4, port))
    }

    /// Starts a flow of the task as the gate does: the request, the first
    /// datagram, and the gate's socket. It gives the task's end.
    fn start_flow(bench: &Bench, id: u32, from: u16, to: SocketAddr, data: &[u8]) -> UdpSocket {
        let (task, inner) = crate::flow::tests::pair();
        let record = Up::Flow {
            id,
            from: task_at(from),
            to,
            data: data.to_vec(),
        };
        bench.send_with(record, &inner);
        task
    }

    fn limits(idle: u64, idle_both: u64) -> Limits {
        Limits {
            idle: Duration::from_millis(idle),
            idle_both: Duration::from_millis(idle_both),
            look: Duration::from_millis(50),
        }
    }

    #[test]
    fn each_flow_of_one_port_of_the_task_leaves_from_one_port_of_the_host() {
        let ((one, port_one), (two, port_two)) = (far_side(), far_side());
        let bench = bench_flows(
            &format!("out udp to host:{port_one}; out udp to host:{port_two}"),
            "udp-out",
            limits(1_500, 60_000),
            Vec::new(),
            None,
        );
        let mut buf = [0u8; 64];
        // The first datagram travels with the request, and the opener sends it.
        let task = start_flow(&bench, 1, 5000, host_at(port_one), b"one");
        let (len, source) = one.recv_from(&mut buf).unwrap();
        assert_eq!(
            (&buf[..len], source.ip().is_loopback()),
            (&b"one"[..], true)
        );
        // Each way through the mover, three datagrams.
        for round in 0..3u8 {
            one.send_to(&[b'a', round], source).unwrap();
            assert_eq!(task.recv(&mut buf).unwrap(), 2);
            assert_eq!(buf[..2], [b'a', round]);
            task.send(&[b'b', round]).unwrap();
            assert_eq!(one.recv_from(&mut buf).unwrap(), (2, source));
            assert_eq!(buf[..2], [b'b', round]);
        }
        // A second destination from the same port of the task: the same
        // port of the host, and each far side reaches its own flow.
        let second = start_flow(&bench, 2, 5000, host_at(port_two), b"two");
        let (_, source_two) = two.recv_from(&mut buf).unwrap();
        assert_eq!(source_two.port(), source.port());
        two.send_to(b"from two", source_two).unwrap();
        one.send_to(b"from one", source).unwrap();
        assert_eq!(second.recv(&mut buf).unwrap(), 8);
        assert_eq!(&buf[..8], b"from two");
        assert_eq!(task.recv(&mut buf).unwrap(), 8);
        assert_eq!(&buf[..8], b"from one");
        // Another port of the task: another port of the host.
        let _third = start_flow(&bench, 3, 5001, host_at(port_one), b"three");
        let (_, source_three) = one.recv_from(&mut buf).unwrap();
        assert_ne!(source_three.port(), source.port());
        // A datagram of a known flow that reached the gate: the opener
        // sends it from the port of the flow.
        bench.send(Up::Datagram {
            id: 1,
            data: b"stray".to_vec(),
        });
        assert_eq!(one.recv_from(&mut buf).unwrap(), (5, source));
        // The facts of an opening, and no record to the gate so far.
        let opens = bench.facts_of("open", 3);
        let allowance = format!("out udp to host:{port_one}");
        for (key, value) in [
            ("dir", Value::from("out")),
            ("proto", "udp".into()),
            ("addr", "127.0.0.1".into()),
            ("asked", "10.255.255.1".into()),
            ("port", port_one.into()),
            ("allowance", allowance.as_str().into()),
        ] {
            assert_eq!(opens[0][key], value, "{key}");
        }
        assert!(bench.silent());
        // The third flow rests with one side that has sent, and ends: the
        // gate learns it, and the fact of the close counts the bytes each
        // way. The flows on which both sides have sent live on.
        assert_eq!(
            bench.recv_big(),
            Down::FlowEnd {
                id: 3,
                refused: false
            }
        );
        let close = &bench.facts_of("close", 1)[0];
        assert_eq!(
            (
                &close["proto"],
                &close["up"],
                &close["down"],
                &close["port"]
            ),
            (&"udp".into(), &0.into(), &0.into(), &port_one.into())
        );
        assert!(close.get("reset").is_none());
        // Its port of the host is free again: a stranger's bind passes.
        assert!(UdpSocket::bind(("0.0.0.0", source_three.port())).is_ok());
        assert!(UdpSocket::bind(("0.0.0.0", source.port())).is_err());
    }

    #[test]
    fn a_flow_that_a_flood_of_a_peer_displaces_ends_at_the_gate() {
        let (far, far_port) = far_side();
        let (set, sockets, port, _) = claimed(|port, _| {
            format!("in udp {port} from 192.0.2.0/24; out udp to host:{far_port}")
        });
        let (bench, release) = bench_stalled(&set, "peer-flood", sockets);
        // A stranger fills the queue of events. The pauses are for the
        // thread that reads the claimed port.
        let stranger = UdpSocket::bind("127.0.0.1:0").unwrap();
        for at in 0..4 * MAX_EVENTS {
            stranger.send_to(b"flood", ("127.0.0.1", port)).unwrap();
            if at % 50 == 0 {
                thread::sleep(Duration::from_millis(2));
            }
        }
        let _lost = start_flow(&bench, 1, 5000, host_at(far_port), b"lost");
        // The reader itself writes this fact, after the record before it.
        bench.send(Up::Refused {
            addr: "192.0.2.1".parse().unwrap(),
            packet: Packet::Other,
        });
        bench.facts_of("refuse", 1);
        release();
        let (id, refused) = (1, false);
        assert_eq!(bench.recv_big(), Down::FlowEnd { id, refused });
        // The task's next datagram asks again, and opens the flow. What is
        // left of the flood can displace that one too, and the opener says
        // so each time.
        far.set_read_timeout(Some(Duration::from_millis(500)))
            .unwrap();
        let mut buf = [0u8; 8];
        let opened = (2..200).any(|id| {
            let _task = start_flow(&bench, id, 5000, host_at(far_port), b"again");
            let opened = far.recv(&mut buf).is_ok();
            if !opened {
                assert_eq!(bench.recv_big(), Down::FlowEnd { id, refused });
            }
            opened
        });
        assert!(opened && buf.starts_with(b"again"));
    }

    #[test]
    fn a_living_flow_whose_pair_the_gate_forgot_stays_one_flow() {
        let (far, port) = far_side();
        let bench = bench(&format!("out udp to host:{port}"), "forgot");
        let task = start_flow(&bench, 1, 5000, host_at(port), b"one");
        let mut buf = [0u8; 8];
        let (_, source) = far.recv_from(&mut buf).unwrap();
        // The gate has no pair, and a datagram reached it: a first record.
        let _second = start_flow(&bench, 2, 5000, host_at(port), b"two");
        let (len, again) = far.recv_from(&mut buf).unwrap();
        assert_eq!((&buf[..len], again), (&b"two"[..], source));
        let (id, refused) = (2, false);
        assert_eq!(bench.recv_big(), Down::FlowEnd { id, refused });
        // The first socket of the flow carries on.
        task.send(b"three").unwrap();
        let (len, again) = far.recv_from(&mut buf).unwrap();
        assert_eq!((&buf[..len], again), (&b"three"[..], source));
        assert_eq!(bench.facts_of("open", 1).len(), 1);
    }

    #[test]
    fn a_flow_outside_the_set_is_refused() {
        let (far, port) = far_side();
        let bench = bench_flows(
            &format!("out udp to host:{port}; out udp to 192.0.2.0/24:4433; out tcp to host:9"),
            "udp-refuse",
            Limits::default(),
            Vec::new(),
            None,
        );
        for (id, to, why) in [
            (1, host_at(port + 1), "host-address"),
            (2, "203.0.113.9:4433".parse().unwrap(), "no-allowance"),
            (3, SocketAddr::from(([127, 0, 0, 1], port)), "never-address"),
            (4, host_at(53), "dns-port"),
            // A `tcp` allowance gives no datagram.
            (5, host_at(9), "host-address"),
        ] {
            let _task = start_flow(&bench, id, 5000, to, b"x");
            assert_eq!(bench.recv_big(), Down::FlowEnd { id, refused: true });
            let refusals = bench.facts_of("refuse", id as usize);
            let refusal = &refusals[id as usize - 1];
            assert_eq!(
                (&refusal["dir"], &refusal["proto"], &refusal["why"]),
                (&"out".into(), &"udp".into(), &why.into()),
                "{to}"
            );
            assert_eq!(refusal["port"], to.port());
        }
        // A record with no socket of the gate, and a datagram of no flow:
        // the gate learns that the flow is over.
        bench.send(Up::Flow {
            id: 6,
            from: task_at(5000),
            to: host_at(port),
            data: Vec::new(),
        });
        assert_eq!(
            bench.recv_big(),
            Down::FlowEnd {
                id: 6,
                refused: false
            }
        );
        bench.send(Up::Datagram {
            id: 77,
            data: b"late".to_vec(),
        });
        assert_eq!(
            bench.recv_big(),
            Down::FlowEnd {
                id: 77,
                refused: false
            }
        );
        // No datagram reached the far side.
        far.set_read_timeout(Some(Duration::from_millis(200)))
            .unwrap();
        assert!(far.recv_from(&mut [0u8; 8]).is_err());
    }

    #[test]
    fn at_the_bound_a_new_flow_replaces_the_one_that_rests_longest() {
        let (far, port) = far_side();
        let bench = bench_flows(
            &format!("out udp to host:{port}"),
            "udp-bound",
            Limits::default(),
            Vec::new(),
            Some(2),
        );
        let mut buf = [0u8; 8];
        let first = start_flow(&bench, 1, 5001, host_at(port), b"1");
        far.recv_from(&mut buf).unwrap();
        let second = start_flow(&bench, 2, 5002, host_at(port), b"2");
        let (_, second_source) = far.recv_from(&mut buf).unwrap();
        // A datagram that arrives is counted. This one shows that the second
        // flow runs, and the wait sets its rest apart from that of the first.
        far.send_to(b"s", second_source).unwrap();
        assert_eq!(second.recv(&mut buf).unwrap(), 1);
        thread::sleep(Duration::from_millis(100));
        // The first flow moves a datagram, so the second rests longest.
        first.send(b"x").unwrap();
        let (_, first_source) = far.recv_from(&mut buf).unwrap();
        bench.facts_of("open", 2);
        // The third flow opens, and the second ends for it.
        let third = start_flow(&bench, 3, 5003, host_at(port), b"3");
        assert_eq!(far.recv_from(&mut buf).unwrap().0, 1);
        assert_eq!(
            bench.recv_big(),
            Down::FlowEnd {
                id: 2,
                refused: false
            }
        );
        bench.facts_of("close", 1);
        // The first and the third move on. The second moves nothing.
        far.send_to(b"y", first_source).unwrap();
        assert_eq!(first.recv(&mut buf).unwrap(), 1);
        third.send(b"z").unwrap();
        assert_eq!(far.recv_from(&mut buf).unwrap().0, 1);
        far.send_to(b"n", second_source).unwrap();
        second
            .set_read_timeout(Some(Duration::from_millis(200)))
            .unwrap();
        assert!(second.recv(&mut buf).is_err());
    }

    /// The sockets of the claims of a set, and a port that was free for them.
    fn claimed(set: impl Fn(u16, u16) -> String) -> (String, Vec<Socket>, u16, u16) {
        for _ in 0..20 {
            let (port, other) = (claim::tests::free_port(), claim::tests::free_port());
            let text = set(port, other);
            if let Ok(claims) = claim::claim(&Set::parse(&text).unwrap()) {
                return (text, claims.0, port, other);
            }
        }
        panic!("no port is free");
    }

    /// How a connection to this port of the host fails. The reset may come
    /// before the `connect` of this thread returns, and shows there then.
    fn refused_at(port: u16) -> io::ErrorKind {
        let connected = TcpStream::connect(("127.0.0.1", port));
        let read = connected.and_then(|mut peer| {
            peer.set_read_timeout(Some(Duration::from_secs(5)))?;
            peer.read(&mut [0u8; 1])
        });
        read.expect_err("the peer reads").kind()
    }

    #[test]
    fn a_peer_of_the_host_connects_and_a_stranger_is_reset() {
        let (set, sockets, port, other) = claimed(|port, other| {
            format!("in tcp {port} from host; in tcp {other} from 192.0.2.0/24")
        });
        let bench = bench_flows(&set, "tcp-in", Limits::default(), sockets, None);
        // An admitted peer: the gate gets the peer as the task sees it, the
        // address that stands for the host, and the claimed port.
        let mut peer = TcpStream::connect(("127.0.0.1", port)).unwrap();
        peer.set_read_timeout(Some(Duration::from_secs(20)))
            .unwrap();
        let Down::InTcp {
            id,
            peer: shown,
            port: at,
        } = bench.recv_big()
        else {
            panic!("no request for the peer");
        };
        assert_eq!(
            (shown, at),
            (host_at(peer.local_addr().unwrap().port()), port)
        );
        let (mut task, inner) = pair();
        bench.send_with(Up::InSock { id }, &Socket::from(inner));
        peer.write_all(b"hello").unwrap();
        let mut buf = [0u8; 5];
        task.read_exact(&mut buf).unwrap();
        task.write_all(b"world!").unwrap();
        drop(task);
        let mut rest = Vec::new();
        peer.read_to_end(&mut rest).unwrap();
        assert_eq!((&buf[..], &rest[..]), (&b"hello"[..], &b"world!"[..]));
        drop(peer);
        let open = &bench.facts_of("open", 1)[0];
        let allowance = format!("in tcp {port} from host");
        for (key, value) in [
            ("dir", Value::from("in")),
            ("proto", "tcp".into()),
            ("addr", "127.0.0.1".into()),
            ("port", port.into()),
            ("allowance", allowance.as_str().into()),
        ] {
            assert_eq!(open[key], value, "{key}");
        }
        let close = &bench.facts_of("close", 1)[0];
        assert_eq!(
            (&close["dir"], &close["up"], &close["down"]),
            (&"in".into(), &6.into(), &5.into())
        );
        // A stranger: the same peer at the port that admits another prefix
        // alone. A reset, a fact, and no request to the gate.
        assert_eq!(refused_at(other), io::ErrorKind::ConnectionReset);
        let refusal = &bench.facts_of("refuse", 1)[0];
        for (key, value) in [
            ("dir", Value::from("in")),
            ("proto", "tcp".into()),
            ("addr", "127.0.0.1".into()),
            ("port", other.into()),
            ("why", "no-allowance".into()),
        ] {
            assert_eq!(refusal[key], value, "{key}");
        }
        assert!(bench.silent());
        // A task that does not listen: the peer gets a reset.
        let mut peer = TcpStream::connect(("127.0.0.1", port)).unwrap();
        peer.set_read_timeout(Some(Duration::from_secs(20)))
            .unwrap();
        let Down::InTcp { id, .. } = bench.recv_big() else {
            panic!("no request for the peer");
        };
        bench.send(Up::InNone { id });
        assert_eq!(
            peer.read(&mut buf).unwrap_err().kind(),
            io::ErrorKind::ConnectionReset
        );
        let close = &bench.facts_of("close", 2)[1];
        assert_eq!(close["error"], "the task accepts no connection");
        // A second claim of the port fails while this opener holds it.
        assert!(claim::claim(&Set::parse(&set).unwrap()).is_err());
    }

    #[test]
    fn a_datagram_of_an_admitted_peer_starts_a_flow_and_the_answer_leaves_from_the_claimed_port() {
        let (far, far_port) = far_side();
        let (set, sockets, port, other) = claimed(|port, other| {
            format!(
                "in udp {port} from host; in udp {other} from 192.0.2.0/24; out udp to host:{far_port}"
            )
        });
        let bench = bench_flows(&set, "udp-in", Limits::default(), sockets, None);
        let (peer, peer_port) = far_side();
        let mut buf = [0u8; 64];
        // The first datagram travels with the request to the gate.
        peer.send_to(b"knock", ("127.0.0.1", port)).unwrap();
        let Down::InUdp {
            id,
            peer: shown,
            port: at,
            data,
        } = bench.recv_big()
        else {
            panic!("no request for the peer");
        };
        assert_eq!(
            (shown, at, &data[..]),
            (host_at(peer_port), port, &b"knock"[..])
        );
        // A datagram of the peer that comes before the flow has its socket
        // of the gate waits in the host's socket of the flow.
        peer.send_to(b"again", ("127.0.0.1", port)).unwrap();
        let (task, inner) = crate::flow::tests::pair();
        bench.send_with(Up::InSock { id }, &inner);
        assert_eq!(task.recv(&mut buf).unwrap(), 5);
        // The task's answer comes back from the claimed port.
        task.send(b"who").unwrap();
        let (len, source) = peer.recv_from(&mut buf).unwrap();
        assert_eq!(
            (&buf[..len], source),
            (&b"who"[..], SocketAddr::from(([127, 0, 0, 1], port)))
        );
        // The next datagram of the peer reaches the flow, and the task.
        peer.send_to(b"friend", ("127.0.0.1", port)).unwrap();
        assert_eq!(task.recv(&mut buf).unwrap(), 6);
        let open = &bench.facts_of("open", 1)[0];
        let allowance = format!("in udp {port} from host");
        for (key, value) in [
            ("dir", Value::from("in")),
            ("proto", "udp".into()),
            ("addr", "127.0.0.1".into()),
            ("port", port.into()),
            ("allowance", allowance.as_str().into()),
        ] {
            assert_eq!(open[key], value, "{key}");
        }
        // A stranger: a fact, and no request to the gate.
        peer.send_to(b"knock", ("127.0.0.1", other)).unwrap();
        let refusal = &bench.facts_of("refuse", 1)[0];
        for (key, value) in [
            ("dir", Value::from("in")),
            ("proto", "udp".into()),
            ("port", other.into()),
            ("why", "no-allowance".into()),
        ] {
            assert_eq!(refusal[key], value, "{key}");
        }
        assert!(bench.silent());
        // The task's own datagram from the claimed port, to a peer that an
        // `out udp` allowance permits: it leaves from the claimed port.
        let own = start_flow(&bench, 9, port, host_at(far_port), b"own");
        let (len, source) = far.recv_from(&mut buf).unwrap();
        assert_eq!((&buf[..len], source.port()), (&b"own"[..], port));
        far.send_to(b"back", source).unwrap();
        assert_eq!(own.recv(&mut buf).unwrap(), 4);
        // A second task that claims the port does not start, while the
        // claimed socket shares its port with the sockets of two flows.
        let error = claim::claim(&Set::parse(&set).unwrap())
            .err()
            .expect("a second claim passes");
        assert!(error.contains(&format!("port {port} ")), "{error}");
    }

    #[test]
    fn a_peer_whose_flow_gets_no_socket_of_the_gate_is_forgotten() {
        let (set, sockets, port, _) = claimed(|port, _| format!("in udp {port} from host"));
        let bench = bench_flows(&set, "udp-in-none", Limits::default(), sockets, None);
        let (peer, _) = far_side();
        peer.send_to(b"knock", ("127.0.0.1", port)).unwrap();
        let Down::InUdp { id, .. } = bench.recv_big() else {
            panic!("no request for the peer");
        };
        bench.send(Up::InNone { id });
        let close = &bench.facts_of("close", 1)[0];
        assert_eq!(close["error"], "the gate gives no socket");
        // The peer's next datagram starts anew.
        peer.send_to(b"knock", ("127.0.0.1", port)).unwrap();
        assert!(matches!(bench.recv_big(), Down::InUdp { id: next, .. } if next != id));
    }

    #[test]
    fn a_datagram_of_a_known_peer_at_the_claimed_socket_goes_to_the_task() {
        // The claimed socket holds a second datagram of a peer before the
        // flow of that peer has its own socket. The thread of the flows
        // meets both in their order: the first starts the flow, and the
        // second goes to the gate, which says it to the task.
        let (set, sockets, port, _) = claimed(|port, _| format!("in udp {port} from host"));
        let (gate, opener_side) = Chan::pair().unwrap();
        let (to_resolver, _resolver) = Chan::pair().unwrap();
        let (to_mover, _mover) = Chan::pair().unwrap();
        let facts =
            std::env::temp_dir().join(format!("sealab-tether-test-{}-say", std::process::id()));
        let mut opener = Opener::new(
            Set::parse(&set).unwrap(),
            opener_side,
            to_resolver,
            vec!["127.0.0.1:53".parse().unwrap()],
            to_mover,
            Facts::new(std::fs::File::create(&facts).unwrap()),
        );
        opener.claim(sockets).unwrap();
        let mut flows = Flows::default();
        for (key, socket) in &opener.claimed {
            flows.ports.insert(
                *key,
                HostPort {
                    wild: Arc::clone(socket),
                    port: key.0,
                    flows: 0,
                    claimed: true,
                },
            );
        }
        let peer: SocketAddr = "127.0.0.1:40000".parse().unwrap();
        for data in [&b"first"[..], b"second"] {
            let event = Event::In {
                port,
                peer,
                at: Some(SocketAddr::from(([127, 0, 0, 1], port))),
                data: data.to_vec(),
            };
            opener.event(&mut flows, event);
        }
        let next = || Down::decode(&gate.recv().unwrap().unwrap().0).unwrap();
        assert!(matches!(next(), Down::InUdp { data, .. } if data == b"first"));
        assert_eq!(
            next(),
            Down::Say {
                from: host_at(40000),
                to: task_at(port),
                data: b"second".to_vec()
            }
        );
        // The task's own datagram to that peer, while the flow lives, is its
        // answer: it leaves from the claimed port, and under no `out` allowance.
        let reader = UdpSocket::bind(peer).unwrap();
        reader
            .set_read_timeout(Some(Duration::from_secs(20)))
            .unwrap();
        let (_task, inner) = crate::flow::tests::pair();
        opener.flow_out(
            &mut flows,
            5,
            task_at(port),
            host_at(40000),
            b"answer",
            inner.into(),
        );
        let mut buf = [0u8; 8];
        let (len, source) = reader.recv_from(&mut buf).unwrap();
        assert_eq!((&buf[..len], source.port()), (&b"answer"[..], port));
        assert_eq!(
            next(),
            Down::FlowEnd {
                id: 5,
                refused: false
            }
        );
        assert_eq!((flows.by_opening.len(), flows.waiting.len()), (1, 1));
        let _ = std::fs::remove_file(facts);
    }

    /// Sends a datagram of `peer` to the claimed port, and answers the
    /// opener's request with a socket, as the gate does. It gives the task's end.
    fn peer_flow(bench: &Bench, peer: &UdpSocket, port: u16) -> UdpSocket {
        peer.send_to(b"knock", ("127.0.0.1", port)).unwrap();
        loop {
            match bench.recv_big() {
                Down::InUdp { id, .. } => {
                    let (task, inner) = crate::flow::tests::pair();
                    bench.send_with(Up::InSock { id }, &inner);
                    return task;
                }
                // The end of a flow that this one replaces.
                Down::FlowEnd { .. } => {}
                other => panic!("{other:?}"),
            }
        }
    }

    #[test]
    fn idle_peers_leave_the_task_half_of_its_bound() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let out = listener.local_addr().unwrap().port();
        let (set, sockets, port, _) =
            claimed(|port, _| format!("in tcp {port} from host; out tcp to host:{out}"));
        let bench = bench_flows(&set, "in-half", Limits::default(), sockets, Some(4));
        // Two idle peers hold the half of the bound. The third is reset.
        let mut idle = Vec::new();
        let mut waiting = Vec::new();
        for _ in 0..2 {
            idle.push(TcpStream::connect(("127.0.0.1", port)).unwrap());
            let Down::InTcp { id, .. } = bench.recv_big() else {
                panic!("no request for the peer");
            };
            waiting.push(id);
        }
        assert_eq!(refused_at(port), io::ErrorKind::ConnectionReset);
        let refusal = &bench.facts_of("refuse", 1)[0];
        assert_eq!(
            (&refusal["dir"], &refusal["proto"], &refusal["why"]),
            (&"in".into(), &"tcp".into(), &"full".into())
        );
        // The task's own two connections still open.
        for id in [1, 2] {
            bench.send(Up::Tcp {
                id,
                addr: HOST_V4.into(),
                port: out,
            });
            assert_eq!(bench.recv_big(), Down::Go { id });
        }
        // No gate connects to the task for the idle peers.
        for id in waiting {
            bench.send(Up::InNone { id });
        }
    }

    #[test]
    fn peers_above_their_half_take_no_place_of_the_task() {
        // No thread of this opener takes an opening, and no report of the
        // mover comes: the test holds the counts where a busy host has them.
        let (bench, _) = bench_made(
            "out udp to host:9",
            "in-above",
            "127.0.0.1:9".parse().unwrap(),
            Limits::default(),
            Vec::new(),
            Some(4),
        );
        let opener = &bench.opener;
        let mut held = Vec::new();
        for _ in 0..2 {
            let Room::Free(slot) = opener.take(Side::In, true) else {
                panic!("no place for a peer");
            };
            held.push(slot);
        }
        // The flows of the two peers live, and two new peers replace them.
        lock(&opener.counts).flows[Side::In as usize] = 2;
        for _ in 0..2 {
            let Room::Replaces(slot) = opener.take(Side::In, true) else {
                panic!("a peer replaces no peer");
            };
            held.push(slot);
        }
        // The task has no flow to replace, and it has its half.
        for _ in 0..2 {
            let Room::Free(slot) = opener.take(Side::Out, true) else {
                panic!("the peers took a place of the task");
            };
            held.push(slot);
        }
        assert!(matches!(opener.take(Side::Out, true), Room::Full));
    }

    #[test]
    fn a_new_peer_replaces_a_peer_and_no_flow_of_the_task() {
        let (far, far_port) = far_side();
        let (set, sockets, port, _) =
            claimed(|port, _| format!("in udp {port} from host; out udp to host:{far_port}"));
        let bench = bench_flows(&set, "in-replaces", Limits::default(), sockets, Some(4));
        let mut buf = [0u8; 16];
        // The task's flow rests longest of all.
        let own = start_flow(&bench, 1, 5000, host_at(far_port), b"own");
        let (_, source) = far.recv_from(&mut buf).unwrap();
        bench.facts_of("open", 1);
        let peers: Vec<(UdpSocket, UdpSocket)> = (0..6)
            .map(|_| {
                thread::sleep(Duration::from_millis(30));
                let peer = far_side().0;
                let task = peer_flow(&bench, &peer, port);
                (peer, task)
            })
            .collect();
        // Two peers live, four ended, and the task's flow is none of them.
        let closes = bench.facts_of("close", 4);
        assert_eq!(closes.len(), 4);
        assert!(
            closes.iter().all(|close| close["dir"] == "in"),
            "{closes:?}"
        );
        far.send_to(b"back", source).unwrap();
        assert_eq!(own.recv(&mut buf).unwrap(), 4);
        // The peers that came last are those that live.
        for (peer, task) in &peers[4..] {
            task.send(b"hello").unwrap();
            assert_eq!(peer.recv(&mut buf).unwrap(), 5);
        }
    }

    #[test]
    fn many_peers_leave_the_facts_of_a_flow_of_the_task() {
        let (far, far_port) = far_side();
        let (set, sockets, port, _) =
            claimed(|port, _| format!("in udp {port} from host; out udp to host:{far_port}"));
        // At a low bound each new peer replaces one, and few sockets are open.
        let bench = bench_flows(&set, "in-many", Limits::default(), sockets, Some(20));
        // With no refill, what the peers take from a rate stays taken, at any
        // speed of the machine.
        bench.opener.facts.stop_the_refill_of_flows();
        // The facts of the flows of the peers so far.
        let of_peers = || {
            let text = std::fs::read_to_string(&bench.facts).unwrap();
            whole_lines(&text)
                .map(|line| serde_json::from_str::<Value>(line).unwrap())
                .filter(|fact| fact["dir"] == "in")
                .filter(|fact| fact["ev"] == "open" || fact["ev"] == "close")
                .count()
        };
        // A record comes at once. The wait is what a peer with none costs.
        socket2::SockRef::from(bench.chan())
            .set_read_timeout(Some(Duration::from_millis(100)))
            .unwrap();
        // Each peer keeps its socket. The kernel can give the port of a closed
        // one to the next peer, whose datagram then goes on the flow that
        // lives, and no record comes.
        let mut peers = Vec::new();
        // The peers knock until the facts hold all that their rate permits.
        while of_peers() < FLOW_BURST as usize {
            assert!(peers.len() < 1000, "{} facts of peers", of_peers());
            let peer = far_side().0;
            peer.send_to(b"knock", ("127.0.0.1", port)).unwrap();
            // The opener refuses a peer at the bound while each flow already
            // waits for its end: no record comes then, and the next peer
            // follows.
            let mut buf = Vec::new();
            while let Ok(Some((len, _))) = bench.chan().recv_big(&mut buf) {
                if let Down::InUdp { id, .. } = Down::decode(&buf[..len]).unwrap() {
                    let (_task, inner) = crate::flow::tests::pair();
                    bench.send_with(Up::InSock { id }, &inner);
                    break;
                }
            }
            peers.push(peer);
        }
        let _own = start_flow(&bench, 1, 5000, host_at(far_port), b"own");
        // The fact of a flow stands before its first datagram leaves.
        far.recv_from(&mut [0u8; 8])
            .expect("the flow of the task did not open");
        assert!(
            bench
                .facts_of("open", 1)
                .iter()
                .any(|open| open["dir"] == "out" && open["port"] == far_port),
            "no fact names the flow of the task"
        );
    }

    #[test]
    fn a_flow_of_the_task_replaces_no_peer() {
        let (far, far_port) = far_side();
        let (set, sockets, port, _) =
            claimed(|port, _| format!("in udp {port} from host; out udp to host:{far_port}"));
        let bench = bench_flows(&set, "out-replaces", Limits::default(), sockets, Some(2));
        let mut buf = [0u8; 16];
        // The peer's flow rests longest of all.
        let peer = far_side().0;
        let task = peer_flow(&bench, &peer, port);
        thread::sleep(Duration::from_millis(50));
        for id in 1..=4 {
            let _own = start_flow(&bench, id, 5000 + id as u16, host_at(far_port), b"own");
            assert_eq!(far.recv_from(&mut buf).unwrap().0, 3);
            thread::sleep(Duration::from_millis(30));
        }
        let closes = bench.facts_of("close", 3);
        assert!(
            closes.iter().all(|close| close["dir"] == "out"),
            "{closes:?}"
        );
        task.send(b"hello").unwrap();
        assert_eq!(peer.recv(&mut buf).unwrap(), 5);
    }

    #[test]
    fn a_flow_that_can_replace_none_is_refused_at_once() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let out = listener.local_addr().unwrap().port();
        let (set, sockets, port, _) = claimed(|port, _| {
            format!("in udp {port} from host; out tcp to host:{out}; out udp to host:{out}")
        });
        let bench = bench_flows(&set, "no-wait", Limits::default(), sockets, Some(4));
        // A peer's flow waits for the gate, so the mover holds no flow.
        let peer = far_side().0;
        peer.send_to(b"knock", ("127.0.0.1", port)).unwrap();
        assert!(matches!(bench.recv_big(), Down::InUdp { .. }));
        // Connections fill the bound, and what stands above it.
        for id in 1..=60 {
            bench.send(Up::Tcp {
                id,
                addr: HOST_V4.into(),
                port: out,
            });
        }
        for _ in 1..=60 {
            assert!(matches!(
                bench.recv_big(),
                Down::Go { .. } | Down::Refuse { .. }
            ));
        }
        let started = Instant::now();
        let mut flows = Vec::new();
        for id in 101..=105 {
            flows.push(start_flow(&bench, id, 5000, host_at(out), b"x"));
            assert_eq!(bench.recv_big(), Down::FlowEnd { id, refused: true });
        }
        let took = started.elapsed();
        assert!(took < Duration::from_millis(400), "{took:?} for 5 flows");
    }

    #[test]
    fn records_that_an_opening_does_not_take_are_dropped_with_their_sockets() {
        // A listener that accepts nothing and whose queue is full: the
        // opener's connect waits, and the opening reads no record.
        let listener = Socket::new(Domain::IPV4, Type::STREAM, None).unwrap();
        listener
            .bind(&SocketAddr::from(([127, 0, 0, 1], 0)).into())
            .unwrap();
        listener.listen(0).unwrap();
        let at = listener.local_addr().unwrap().as_socket().unwrap();
        let _full = TcpStream::connect(at).unwrap();
        let bench = bench(&format!("out tcp to host:{}", at.port()), "later");
        bench.send(Up::Tcp {
            id: 1,
            addr: HOST_V4.into(),
            port: at.port(),
        });
        assert_eq!(bench.recv(), Down::Go { id: 1 });
        let mut tasks = Vec::new();
        for _ in 0..40 {
            let (task, passed) = pair();
            bench.pass(1, passed);
            tasks.push(task);
        }
        let mut closed = 0;
        for task in &mut tasks {
            task.set_read_timeout(Some(Duration::from_millis(50)))
                .unwrap();
            closed += matches!(task.read(&mut [0u8; 1]), Ok(0)) as usize;
        }
        // The opening holds one socket, and two records wait for it.
        assert!(closed >= 37, "{closed} of 40 sockets closed");
        // The connect that waits ends with the listener: the kernel's next
        // try of it meets a reset.
        drop(listener);
    }

    #[test]
    fn a_passed_socket_of_another_type_moves_nothing() {
        let (far, far_port) = far_side();
        let (set, sockets, port, _) = claimed(|port, _| {
            format!(
                "in udp {port} from host; out udp to host:{far_port}; out tcp to host:{far_port}"
            )
        });
        let bench = bench_flows(&set, "type", Limits::default(), sockets, None);
        // A closed stream reads as empty datagrams without end.
        let (gone, stream) = pair();
        drop(gone);
        let stream = Socket::from(stream);
        let record = Up::Flow {
            id: 1,
            from: task_at(5000),
            to: host_at(far_port),
            data: b"x".to_vec(),
        };
        bench.send_with(record, &stream);
        assert_eq!(
            bench.recv_big(),
            Down::FlowEnd {
                id: 1,
                refused: false
            }
        );
        // The same for the flow of a peer.
        let peer = far_side().0;
        peer.send_to(b"knock", ("127.0.0.1", port)).unwrap();
        let Down::InUdp { id, .. } = bench.recv_big() else {
            panic!("no request for the peer");
        };
        bench.send_with(Up::InSock { id }, &stream);
        let close = &bench.facts_of("close", 1)[0];
        assert_eq!(close["error"], "the gate gives no socket");
        far.set_read_timeout(Some(Duration::from_millis(200)))
            .unwrap();
        assert!(far.recv_from(&mut [0u8; 8]).is_err());
        // A connection takes a stream alone.
        let (_task, datagrams) = crate::flow::tests::pair();
        let record = Up::Tcp {
            id: 2,
            addr: HOST_V4.into(),
            port: far_port,
        };
        bench.send_with(record, &datagrams);
        assert_eq!(bench.recv_big(), Down::Go { id: 2 });
        let close = &bench.facts_of("close", 2)[1];
        assert_eq!(close["error"], "the gate passed no socket");
    }

    #[test]
    fn a_flood_of_strangers_takes_no_fact_from_a_refusal_of_the_task() {
        let (set, sockets, port, _) = claimed(|port, _| format!("in tcp {port} from 192.0.2.0/24"));
        let bench = bench_flows(&set, "stranger-rate", Limits::default(), sockets, None);
        // Four times what a rate permits at once.
        for _ in 0..200 {
            assert_eq!(refused_at(port), io::ErrorKind::ConnectionReset);
        }
        bench.send(Up::Tcp {
            id: 1,
            addr: HOST_V4.into(),
            port: 1,
        });
        // The opener writes the fact before it answers the gate.
        assert_eq!(
            bench.recv(),
            Down::Refuse {
                id: 1,
                alert: false
            }
        );
        let facts = bench.facts("refuse");
        assert!(
            facts
                .iter()
                .any(|fact| fact["dir"] == "out" && fact["port"] == 1),
            "no fact of the task's refusal: {:?}",
            facts.last()
        );
    }

    #[test]
    fn a_second_host_peer_with_the_port_of_a_living_one_is_refused() {
        let (set, sockets, port, _) = claimed(|port, _| format!("in udp {port} from host"));
        let bench = bench_flows(&set, "same-port", Limits::default(), sockets, None);
        let (first, peer_port) = far_side();
        let task = peer_flow(&bench, &first, port);
        // The task sees both as 10.255.255.1 with one port.
        let second = UdpSocket::bind(("127.0.0.2", peer_port)).unwrap();
        second.send_to(b"mine", ("127.0.0.1", port)).unwrap();
        let refusal = &bench.facts_of("refuse", 1)[0];
        for (key, value) in [
            ("dir", Value::from("in")),
            ("proto", "udp".into()),
            ("addr", "127.0.0.2".into()),
            ("port", port.into()),
            ("why", "peer-taken".into()),
        ] {
            assert_eq!(refusal[key], value, "{key}");
        }
        assert!(bench.silent());
        // The task's answer still goes to the first.
        task.send(b"yours").unwrap();
        let mut buf = [0u8; 8];
        assert_eq!(first.recv(&mut buf).unwrap(), 5);
    }

    #[test]
    #[ignore = "needs an IPv4 route"]
    fn a_flow_ends_when_its_far_end_becomes_an_address_of_the_host() {
        // The sweep asks for the route of each flow again. In this test the
        // answer changes with the netlink socket: with none, each address
        // counts as one that the host holds.
        let (gate, opener_side) = Chan::pair().unwrap();
        let (to_resolver, _resolver) = Chan::pair().unwrap();
        let (to_mover, mover) = Chan::pair().unwrap();
        let facts =
            std::env::temp_dir().join(format!("sealab-tether-test-{}-route", std::process::id()));
        let (_at_host, host_port) = far_side();
        let mut opener = Opener::new(
            Set::parse(&format!(
                "out udp to 192.0.2.0/24:4433; out udp to host:{host_port}"
            ))
            .unwrap(),
            opener_side,
            to_resolver,
            vec!["127.0.0.1:53".parse().unwrap()],
            to_mover,
            Facts::new(std::fs::File::create(&facts).unwrap()),
        );
        socket2::SockRef::from(&mover)
            .set_read_timeout(Some(Duration::from_secs(5)))
            .unwrap();
        let mut flows = Flows::default();
        let far = "192.0.2.7:4433".parse().unwrap();
        for (id, to) in [(1, far), (2, host_at(host_port))] {
            let (_task, inner) = crate::flow::tests::pair();
            opener.flow_out(&mut flows, id, task_at(5000), to, b"x", inner.into());
        }
        if flows.by_opening.len() < 2 {
            let _ = std::fs::remove_file(facts);
            eprintln!("skip: no route to 192.0.2.7 here");
            return;
        }
        let order = |chan: &Chan| ToMover::decode(&chan.recv().unwrap().unwrap().0).unwrap();
        assert!(matches!(order(&mover), ToMover::Flow { id: 1, .. }));
        assert!(matches!(order(&mover), ToMover::Flow { id: 2, .. }));
        // The far end is no address of the host, and each flow lives.
        opener.sweep(&mut flows);
        opener.routes = None;
        // Now it is one. The flow ends by one order, and the flow that a
        // `host` allowance gives lives on.
        opener.sweep(&mut flows);
        opener.sweep(&mut flows);
        assert_eq!(order(&mover), ToMover::End { id: 1 });
        mover.send(b"done").unwrap();
        assert_eq!(opener.mover.recv().unwrap().unwrap().0, b"done");
        socket2::SockRef::from(&mover)
            .set_nonblocking(true)
            .unwrap();
        assert!(mover.recv().is_err(), "a second order");
        let fields = &lock(&opener.moving)[&1].fields;
        assert!(fields.contains(&("error", AT_THE_HOST.into())));
        drop(gate);
        let _ = std::fs::remove_file(facts);
    }

    #[test]
    fn from_host_admits_what_arrives_by_loopback_alone() {
        // The host sends to an address of its own that is no loopback
        // address, where it has one. The datagram arrives by `lo`.
        let hosts = sys::host_addresses().unwrap();
        let own: Vec<IpAddr> = hosts
            .into_iter()
            .filter(|host| UdpSocket::bind((*host, 0)).is_ok())
            .collect();
        for (lo, passes) in [(sys::LOOPBACK, true), (4_000_000, false)] {
            // In the second round no interface is `lo` to the opener, so
            // each datagram counts as one from another machine.
            let (set, sockets, port, _) = claimed(|port, _| format!("in udp {port} from host"));
            let (gate, opener_side) = Chan::pair().unwrap();
            let (to_resolver, _resolver) = Chan::pair().unwrap();
            let (to_mover, _mover) = Chan::pair().unwrap();
            let mut opener = Opener::new(
                Set::parse(&set).unwrap(),
                opener_side,
                to_resolver,
                vec!["127.0.0.1:53".parse().unwrap()],
                to_mover,
                Facts::new(std::fs::File::create("/dev/null").unwrap()),
            );
            opener.lo = lo;
            // A datagram that came before the filter goes.
            let early = UdpSocket::bind("127.0.0.1:0").unwrap();
            early.send_to(b"early", ("127.0.0.1", port)).unwrap();
            opener.claim(sockets).unwrap();
            let opener = Arc::new(opener);
            let me = Arc::clone(&opener);
            thread::spawn(move || me.serve());
            socket2::SockRef::from(&gate)
                .set_read_timeout(Some(Duration::from_millis(match passes {
                    true => 20_000,
                    false => 300,
                })))
                .unwrap();
            let mut buf = Vec::new();
            for host in &own {
                let peer = UdpSocket::bind((*host, 0)).unwrap();
                peer.send_to(b"knock", (*host, port)).unwrap();
                match gate.recv_big(&mut buf) {
                    Ok(Some((len, _))) => {
                        let request = Down::decode(&buf[..len]).unwrap();
                        let Down::InUdp {
                            peer: shown, data, ..
                        } = request
                        else {
                            panic!("{request:?}");
                        };
                        assert!(passes, "{host} passes");
                        assert_eq!(shown.port(), peer.local_addr().unwrap().port());
                        assert_eq!(data, b"knock");
                    }
                    _ => assert!(!passes, "{host} is refused"),
                }
            }
        }
    }

    #[test]
    fn a_new_socket_of_a_flow_holds_no_datagram_of_a_stranger() {
        // The port of a task's flows, as `host_port` makes it, and a
        // stranger that sends to it without a rest.
        let mut flows = Flows::default();
        let port = host_port(&mut flows, &HashMap::new(), (5000, false)).unwrap();
        let (_far, far_port) = far_side();
        let far = SocketAddr::from(([127, 0, 0, 1], far_port));
        let stop = Arc::new(std::sync::atomic::AtomicBool::new(false));
        let stopped = Arc::clone(&stop);
        // The kernel chooses among the sockets of a port by the source, so
        // the stranger sends from many ports.
        let stranger = thread::spawn(move || {
            let from: Vec<UdpSocket> = (0..16)
                .map(|_| UdpSocket::bind("127.0.0.1:0").unwrap())
                .collect();
            while !stopped.load(Ordering::SeqCst) {
                for stranger in &from {
                    let _ = stranger.send_to(b"evil", ("127.0.0.1", port));
                }
            }
        });
        thread::sleep(Duration::from_millis(50));
        // Between its bind and its connect, the kernel gives a new socket
        // of the port the datagrams of each source. None stays in it.
        let mut held = 0;
        for _ in 0..3000 {
            let socket = flow_socket(unspecified(false, port), far, None).unwrap();
            if let Ok(Some(_)) = sys::recv_from_now(socket.as_fd(), &mut [0u8; 8]) {
                held += 1;
            }
        }
        stop.store(true, Ordering::SeqCst);
        stranger.join().unwrap();
        assert_eq!(held, 0, "of 3000 new sockets");
    }

    #[test]
    fn a_stranger_that_floods_a_claimed_port_reaches_no_flow_of_the_task() {
        // The task sends from its claimed port to 24 far ends, one flow
        // each, while a stranger that no allowance admits floods the port.
        let fars: Vec<(UdpSocket, u16)> = (0..24).map(|_| far_side()).collect();
        let out: Vec<String> = fars
            .iter()
            .map(|(_, port)| format!("out udp to host:{port}"))
            .collect();
        let (set, sockets, port, _) =
            claimed(|port, _| format!("in udp {port} from 192.0.2.0/24; {}", out.join("; ")));
        let bench = bench_flows(&set, "udp-flood", Limits::default(), sockets, None);
        let stop = Arc::new(std::sync::atomic::AtomicBool::new(false));
        let stopped = Arc::clone(&stop);
        let stranger = thread::spawn(move || {
            let from: Vec<UdpSocket> = (0..16)
                .map(|_| UdpSocket::bind("127.0.0.1:0").unwrap())
                .collect();
            while !stopped.load(Ordering::SeqCst) {
                for stranger in &from {
                    let _ = stranger.send_to(b"evil", ("127.0.0.1", port));
                }
                thread::yield_now();
            }
        });
        thread::sleep(Duration::from_millis(50));
        let mut buf = [0u8; 8];
        let mut tasks = Vec::new();
        for (id, (far, far_port)) in fars.iter().enumerate() {
            let task = start_flow(&bench, id as u32 + 1, port, host_at(*far_port), b"first");
            let (len, source) = far.recv_from(&mut buf).unwrap();
            assert_eq!((&buf[..len], source.port()), (&b"first"[..], port));
            far.send_to(b"good", source).unwrap();
            tasks.push(task);
        }
        // Each flow gives the task its far end's datagram, and no other.
        for task in &tasks {
            assert_eq!(task.recv(&mut buf).unwrap(), 4);
            assert_eq!(&buf[..4], b"good");
            task.set_read_timeout(Some(Duration::from_millis(50)))
                .unwrap();
            let more = task.recv(&mut buf);
            assert!(more.is_err(), "the task reads {:?}", &buf[..more.unwrap()]);
        }
        stop.store(true, Ordering::SeqCst);
        stranger.join().unwrap();
    }

    #[test]
    fn a_stranger_at_the_port_of_a_flow_reaches_no_task() {
        let (far, port) = far_side();
        let bench = bench_flows(
            &format!("out udp to host:{port}"),
            "udp-stranger",
            Limits::default(),
            Vec::new(),
            None,
        );
        let mut buf = [0u8; 8];
        let task = start_flow(&bench, 1, 5000, host_at(port), b"1");
        let (_, source) = far.recv_from(&mut buf).unwrap();
        // A peer that the task did not send to, at the port of the flow.
        let (stranger, _) = far_side();
        stranger.send_to(b"hi", source).unwrap();
        task.set_read_timeout(Some(Duration::from_millis(300)))
            .unwrap();
        assert!(task.recv(&mut buf).is_err());
        // The opener drops it, and the fact names the stranger and the port.
        let refusal = &bench.facts_of("refuse", 1)[0];
        for (key, value) in [
            ("dir", Value::from("in")),
            ("proto", "udp".into()),
            ("addr", "127.0.0.1".into()),
            ("port", source.port().into()),
            ("why", "no-flow".into()),
        ] {
            assert_eq!(refusal[key], value, "{key}");
        }
    }
    #[test]
    fn a_refusal_of_the_table_is_a_fact_under_the_rate() {
        let bench = bench("out tls to public:443", "table");
        for (addr, packet) in [
            ("1.1.1.1", Packet::Tcp(22)),
            ("::ffff:9.9.9.9", Packet::Udp(123)),
            ("2001:db8::7", Packet::Other),
        ] {
            bench.send(Up::Refused {
                addr: addr.parse().unwrap(),
                packet,
            });
        }
        bench.facts_of("refuse", 3);
        let text = std::fs::read_to_string(&bench.facts).unwrap();
        let lines: Vec<&str> = text.lines().collect();
        // The members stand in this order after the time.
        let rest = "\"why\":\"no-allowance\",\"by\":\"table\"}";
        for (line, members) in [
            (
                lines[0],
                "\"ev\":\"refuse\",\"dir\":\"out\",\"proto\":\"tcp\",\"addr\":\"1.1.1.1\",\"port\":22,",
            ),
            (
                lines[1],
                "\"dir\":\"out\",\"proto\":\"udp\",\"addr\":\"9.9.9.9\",\"port\":123,",
            ),
            // A protocol with no port has no member `port`.
            (
                lines[2],
                "\"dir\":\"out\",\"proto\":\"other\",\"addr\":\"2001:db8::7\",",
            ),
        ] {
            assert!(line.ends_with(&format!("{members}{rest}")), "{line}");
        }
        // More refusals than the rate permits: a fact counts those left out.
        for port in 0..1000 {
            bench.send(Up::Refused {
                addr: "1.1.1.1".parse().unwrap(),
                packet: Packet::Tcp(port),
            });
        }
        // The rate permits one more after a moment, and the count stands before it.
        thread::sleep(Duration::from_millis(400));
        bench.send(Up::Refused {
            addr: "1.1.1.1".parse().unwrap(),
            packet: Packet::Tcp(65535),
        });
        let mut facts = Vec::new();
        for _ in 0..400 {
            facts = bench.facts_of("refuse", 4);
            if facts.iter().any(|fact| fact["port"] == 65535) {
                break;
            }
            thread::sleep(Duration::from_millis(10));
        }
        let written = facts.iter().filter(|fact| fact["by"] == "table").count();
        let left_out: Vec<u64> = facts
            .iter()
            .filter(|fact| fact["why"] == "left-out")
            .map(|fact| fact["count"].as_u64().unwrap())
            .collect();
        assert!((50..=150).contains(&written), "{written}");
        assert_eq!(left_out.len(), 1, "{left_out:?}");
        assert_eq!(written as u64 + left_out[0], 1004);
    }
}
