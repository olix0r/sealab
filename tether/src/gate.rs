//! The gate: the process in the island. It takes what the kernel hands over,
//! reads the first bytes of a connection and the task's DNS questions, and
//! asks the opener. It reads the log of the island's table, and tells the
//! opener each packet that the table refused. It holds no socket of the host
//! and no allowance.

#![forbid(unsafe_code)]

use crate::allow::Set;
use crate::confine::{self, Who};
use crate::decide::Hello;
use crate::dns::{self, NoQuestion, Question};
use crate::hello::{self, Found};
use crate::island::{self, Families, Listeners};
use crate::join::reset;
use crate::limits::{
    openings, GATE_CONNECTION_AGE, GATE_HELLO_WAIT, GATE_IN_WAIT, GATE_QUESTION_AGE,
    MAX_CONNECTIONS,
};
use crate::refused::Log;
use crate::sys;
use crate::wire::{Chan, Down, Up, MAX_DATAGRAM};
use socket2::{Domain, Socket, Type};
use std::collections::HashMap;
use std::io::{self, Write};
use std::net::{IpAddr, SocketAddr, TcpListener, TcpStream};
use std::os::fd::{AsFd, OwnedFd};
use std::sync::atomic::{AtomicBool, AtomicU32, AtomicUsize, Ordering};
use std::sync::mpsc::{self, Receiver, RecvTimeoutError, SyncSender, TrySendError};
use std::sync::{Arc, Mutex, MutexGuard};
use std::thread;
use std::time::{Duration, Instant};

/// The most looks for a ClientHello within `GATE_HELLO_WAIT`. Each look reads
/// all bytes that wait, so the count bounds the work that one connection costs
/// the gate.
const MAX_LOOKS: u32 = 40;
/// The longest nap between two looks.
const LONGEST_NAP: Duration = Duration::from_millis(250);

/// The most records that wait for the thread that sends to the opener. The
/// reader of the opener's records never waits for a send: with a full queue,
/// it drops the record and resets the connection.
const MAX_QUEUED: usize = 4096;

const SWEEP_EACH: Duration = Duration::from_secs(5);

/// How long the gate drops the datagrams of a flow that the opener refused.
/// After it, a datagram of the task asks the opener again.
const REFUSED_FOR: Duration = Duration::from_secs(5);
/// How long the gate keeps a pair that the opener did not refuse. The opener
/// says when a flow is over, and when it lost the record of one. That word can
/// be lost too, so each pair also ends by its age, and no datagram makes it
/// younger: no pair stays with no flow behind it for longer than this and one
/// sweep.
///
/// A flow outlives its pair with no harm. The socket of the flow takes its
/// datagrams, and the gate sees none. One that the gate sees starts the pair
/// anew: the opener finds the flow alive, sends the datagram on it, and ends
/// the new pair.
const PAIR_AGE: Duration = Duration::from_secs(30);
/// The most datagrams that the gate reads from the new socket of a flow.
const MAX_EARLY: usize = 1024;
/// The most datagrams of the task that wait for a flow of their own after
/// the socket of a peer's flow took them. One more is a datagram lost.
const MAX_STRAYS: usize = 1024;

/// A datagram with its source.
type Early = (SocketAddr, Vec<u8>);
/// A datagram of the task that the listener did not get: source,
/// destination and bytes.
type Stray = (SocketAddr, SocketAddr, Vec<u8>);

/// The TLS alert `unrecognized_name`, fatal, in one record (RFC 6066, section 3).
const ALERT: [u8; 7] = [21, 3, 3, 0, 2, 2, 112];

/// A question of the task that waits for the opener's answer.
struct Asked {
    question: Question,
    from: SocketAddr,
    to: SocketAddr,
    since: Instant,
}

/// A connection of the task that waits for the opener's word. Its place in
/// the map stays taken while a thread looks at its first bytes, so a word of
/// the opener that comes in that time finds it.
enum Held {
    /// The gate's copy of the socket, since when it waits, and whether the
    /// opener holds the socket too: it passed with the first record.
    Waiting(TcpStream, Instant, bool),
    /// A thread holds the socket and looks for the hello.
    Looking(Instant, bool),
    /// The opener refused the connection while a thread looked. The thread
    /// resets the socket when its look ends.
    Refused { alert: bool },
}

/// A UDP flow of the task that the gate handed to the opener: the pair of
/// the task's source and the destination.
struct Flow {
    id: u32,
    /// Since when the gate has the pair.
    since: Instant,
    /// The moment at which the opener refused the flow.
    refused: Option<Instant>,
}

/// The flows by their pair, and the pair of each flow by its number.
#[derive(Default)]
struct Flows {
    by_pair: HashMap<(SocketAddr, SocketAddr), Flow>,
    by_id: HashMap<u32, (SocketAddr, SocketAddr)>,
}

/// A record for the thread that sends to the opener.
enum Queued {
    Record(Up),
    /// The accepted socket of this connection passes with its record.
    Sock(u32, TcpStream),
    /// The island's socket for the opener's request passes with its record.
    In(u32, OwnedFd),
}

pub struct Gate {
    opener: Arc<Chan>,
    /// The most connections, and the most questions, that wait for the opener
    /// at one time. A task that opens more gets a reset, or no answer.
    most: usize,
    queue: SyncSender<Queued>,
    /// The datagrams that the socket of a peer's flow took from the listener.
    strays: SyncSender<Stray>,
    strayed: Mutex<Option<Receiver<Stray>>>,
    /// Set when the opener is gone: each thread that waits on a socket ends.
    over: AtomicBool,
    /// Held while a thread makes the flow of one datagram, so two threads
    /// make no two flows for one pair.
    making: Mutex<()>,
    /// The port whose datagrams are DNS questions.
    dns_port: u16,
    /// False only in a test, which has no capability for a transparent socket.
    transparent: bool,
    next: AtomicU32,
    connections: Mutex<HashMap<u32, Held>>,
    questions: Mutex<HashMap<u32, Asked>>,
    flows: Mutex<Flows>,
    /// The connections of peers that wait for the task's `accept`.
    connecting: AtomicUsize,
    /// The task's addresses. Another address only in a test, which has no island.
    task_v4: IpAddr,
    task_v6: IpAddr,
}

fn lock<T>(mutex: &Mutex<T>) -> MutexGuard<'_, T> {
    mutex
        .lock()
        .unwrap_or_else(|poisoned| poisoned.into_inner())
}

/// Looks at the first bytes of a connection without consuming them.
pub fn read_hello(stream: &TcpStream) -> Hello {
    let (found, _) = look(stream);
    // The limit of time belongs to the look, not to the socket: the opener
    // gets the socket next, and a connection may rest as long as it likes.
    let _ = stream.set_read_timeout(None);
    found
}

/// Gives what the first bytes are, and the count of its looks.
fn look(stream: &TcpStream) -> (Hello, u32) {
    let deadline = Instant::now() + GATE_HELLO_WAIT;
    let mut buf = vec![0u8; hello::MAX];
    let mut seen = 0;
    let mut nap = Duration::from_millis(1);
    for looks in 1..=MAX_LOOKS {
        let left = deadline.saturating_duration_since(Instant::now());
        if left.is_zero() || stream.set_read_timeout(Some(left)).is_err() {
            return (Hello::Absent, looks);
        }
        let len = match stream.peek(&mut buf) {
            Ok(len) if len > 0 => len,
            _ => return (Hello::Absent, looks),
        };
        if len != seen {
            match hello::find(&buf[..len]) {
                Found::Name(name) => return (Hello::Name(name), looks),
                Found::NoName => return (Hello::NoName, looks),
                Found::Encrypted(name) => return (Hello::Encrypted(name), looks),
                Found::NotHello => return (Hello::Absent, looks),
                Found::More if len == buf.len() => return (Hello::Absent, looks),
                Found::More => {}
            }
        }
        seen = len;
        // A peek returns at once while bytes wait, so the gate naps before
        // the next look. The nap grows and never shrinks: a task that sends
        // its hello byte by byte gets no look for each byte. A hello comes in
        // one or two segments, and the first naps are short.
        thread::sleep(nap.min(left));
        nap = (nap * 2).min(LONGEST_NAP);
    }
    (Hello::Absent, MAX_LOOKS)
}

/// Sends each queued record to the opener. A socket that does not pass is
/// reset, and the thread goes on: the fault is that connection's alone. The
/// kernel refuses a pass when the user of this process has too many
/// descriptors in flight, and a task can make that so.
fn send_queued(opener: &Chan, queue: Receiver<Queued>) {
    for queued in queue {
        match queued {
            Queued::Record(up) => {
                let _ = opener.send(&up.encode());
            }
            Queued::Sock(id, stream) => {
                let passed = opener.send_with(&Up::Sock { id }.encode(), &[stream.as_fd()]);
                // The socket passed to the opener, and this copy closes.
                if passed.is_err() {
                    reset(stream);
                }
            }
            Queued::In(id, socket) => {
                // A socket that does not pass closes here, and the opener's
                // request ends with its limit of time.
                let _ = opener.send_with(&Up::InSock { id }.encode(), &[socket.as_fd()]);
            }
        }
    }
}

impl Gate {
    pub fn new(opener: Chan) -> Gate {
        let opener = Arc::new(opener);
        let (queue, queued) = mpsc::sync_channel(MAX_QUEUED);
        let sender = Arc::clone(&opener);
        // With no thread, the queue has no reader: each record is dropped,
        // and each connection reset.
        let _ = thread::Builder::new().spawn(move || send_queued(&sender, queued));
        let (strays, strayed) = mpsc::sync_channel(MAX_STRAYS);
        Gate {
            opener,
            most: MAX_CONNECTIONS,
            queue,
            strays,
            strayed: Mutex::new(Some(strayed)),
            over: AtomicBool::new(false),
            making: Mutex::default(),
            dns_port: 53,
            transparent: true,
            next: AtomicU32::new(1),
            connections: Mutex::default(),
            questions: Mutex::default(),
            flows: Mutex::default(),
            connecting: AtomicUsize::new(0),
            task_v4: crate::decide::OWN_V4.into(),
            task_v6: crate::decide::OWN_V6.into(),
        }
    }

    /// A socket of the island that sends as `from`: transparent, and bound
    /// to that address, which no interface of the island holds. A second
    /// socket may bind the address of a first: a flow that ended a moment
    /// ago, or the socket of one answer.
    fn socket_as(&self, kind: Type, from: SocketAddr) -> io::Result<Socket> {
        let socket = Socket::new(Domain::for_address(from), kind, None)?;
        socket.set_reuse_address(true)?;
        if self.transparent {
            let (level, option) = if from.is_ipv6() {
                (sys::SOL_IPV6, sys::IPV6_TRANSPARENT)
            } else {
                (sys::SOL_IP, sys::IP_TRANSPARENT)
            };
            sys::set_int(socket.as_fd(), level, option, 1)?;
        }
        socket.bind(&from.into())?;
        Ok(socket)
    }

    /// Makes the socket of a UDP flow: it sends as `own`, and takes the
    /// datagrams of `peer` alone. Each socket of a flow comes from here.
    ///
    /// From its `bind` to the end of its `connect`, the kernel may give the
    /// socket a datagram of another source to `own`. The filter drops each
    /// one that comes after the `connect`, when the kernel gives it none
    /// more anyway. The datagrams that came before wait in the socket, and
    /// this function reads them out: the process that gets the socket reads
    /// no datagram of a stranger as one of the flow.
    fn flow_socket(&self, own: SocketAddr, peer: SocketAddr) -> io::Result<(Socket, Vec<Early>)> {
        let socket = self.socket_as(Type::DGRAM, own)?;
        socket.connect(&peer.into())?;
        sys::only_from(socket.as_fd(), peer, None)?;
        let mut early = Vec::new();
        let mut buf = vec![0u8; MAX_DATAGRAM];
        while early.len() < MAX_EARLY {
            match sys::recv_from_now(socket.as_fd(), &mut buf) {
                Ok(Some((len, from))) => early.push((from, buf[..len].to_vec())),
                Ok(None) => break,
                // An error that a datagram of the socket left, as a port of
                // the task with no socket. The read took it.
                Err(_) => {}
            }
        }
        Ok((socket, early))
    }

    /// The task's address of the family of `peer`, at `port`.
    fn task_at(&self, peer: SocketAddr, port: u16) -> SocketAddr {
        match peer {
            SocketAddr::V4(_) => SocketAddr::new(self.task_v4, port),
            SocketAddr::V6(_) => SocketAddr::new(self.task_v6, port),
        }
    }

    /// Sends a record from a thread that may wait: one that accepts, reads
    /// datagrams or looks at a hello. The opener reads on in each case.
    fn send(&self, up: Up) -> io::Result<()> {
        self.opener.send(&up.encode())
    }

    /// Accepts each connection that the kernel hands over. The accepted socket's
    /// own address is the destination that the task wrote.
    fn accept(&self, listener: &TcpListener) {
        loop {
            let stream = match listener.accept() {
                Ok((stream, _)) => stream,
                Err(_) => {
                    if self.over.load(Ordering::SeqCst) {
                        return;
                    }
                    // No descriptor is free. One frees when a connection passes on.
                    thread::sleep(Duration::from_millis(50));
                    continue;
                }
            };
            let Ok(dst) = stream.local_addr() else {
                continue;
            };
            let id = self.next.fetch_add(1, Ordering::Relaxed);
            // A second descriptor of the socket, for the pass: the first
            // one goes into the map, where a word of the opener finds it.
            let passes = stream.try_clone().ok();
            {
                let mut connections = lock(&self.connections);
                if connections.len() >= self.most {
                    drop(connections);
                    reset(stream);
                    continue;
                }
                connections.insert(id, Held::Waiting(stream, Instant::now(), passes.is_some()));
            }
            let record = Up::Tcp {
                id,
                addr: dst.ip(),
                port: dst.port(),
            }
            .encode();
            // The socket passes with the first record, so the opener waits
            // for no second one. The gate keeps its copy for the look at a
            // hello and for the alert of a refusal, until the opener's word.
            let passed =
                passes.is_some_and(|copy| self.opener.send_with(&record, &[copy.as_fd()]).is_ok());
            if passed {
                continue;
            }
            // The kernel refuses a pass when the user of this process has
            // too many descriptors in flight. The record goes alone, and
            // the socket follows the opener's `Go`.
            if let Some(Held::Waiting(_, _, with) | Held::Looking(_, with)) =
                lock(&self.connections).get_mut(&id)
            {
                *with = false;
            }
            if self.opener.send(&record).is_err() {
                return;
            }
        }
    }

    /// Answers a question from a transparent socket bound to the address that
    /// the task asked, so the task's connected socket takes the answer.
    fn answer(&self, from: SocketAddr, to: SocketAddr, bytes: &[u8]) -> io::Result<()> {
        let socket = self.socket_as(Type::DGRAM, from)?;
        socket.send_to(bytes, &to.into())?;
        Ok(())
    }

    /// Hands one datagram of the task to the opener: with a new socket of
    /// the island for the first of a flow, and with the flow's number for a
    /// later one that the socket of the flow did not take.
    ///
    /// The socket of a flow is bound to the destination and connected to the
    /// task's source. The kernel gives it each later datagram of the flow,
    /// and the task reads the destination as the source of each answer.
    ///
    /// The new socket may hold datagrams that the listener would have got.
    /// Each one of another source goes the way of a datagram of the
    /// listener, and each one of the flow follows the flow's first record.
    fn flow(&self, from: SocketAddr, to: SocketAddr, data: &[u8]) {
        let _one = lock(&self.making);
        let mut waiting = std::collections::VecDeque::from([(from, to, data.to_vec())]);
        // Each datagram is read once, so the work ends: a socket gives at
        // most `MAX_EARLY`, and those start no flow twice at one time.
        while let Some((from, to, data)) = waiting.pop_front() {
            for (source, data) in self.flow_of_one(from, to, data) {
                if waiting.len() < MAX_STRAYS {
                    waiting.push_back((source, to, data));
                }
            }
        }
    }

    /// Hands one datagram to the opener, and gives the datagrams of other
    /// sources that the new socket of its flow held.
    fn flow_of_one(&self, from: SocketAddr, to: SocketAddr, data: Vec<u8>) -> Vec<Early> {
        let known = {
            let mut flows = lock(&self.flows);
            match flows.by_pair.get(&(from, to)) {
                Some(Flow {
                    id, refused: None, ..
                }) => Some(Some(*id)),
                Some(Flow {
                    refused: Some(when),
                    ..
                }) if when.elapsed() < REFUSED_FOR => Some(None),
                Some(Flow { id, .. }) => {
                    let id = *id;
                    flows.by_pair.remove(&(from, to));
                    flows.by_id.remove(&id);
                    None
                }
                None => None,
            }
        };
        match known {
            Some(Some(id)) => {
                let _ = self.send(Up::Datagram { id, data });
                return Vec::new();
            }
            // The opener refused this flow a moment ago.
            Some(None) => return Vec::new(),
            None => {}
        }
        // A socket that the island does not give is a datagram lost.
        let Ok((socket, early)) = self.flow_socket(to, from) else {
            return Vec::new();
        };
        let (own, strays): (Vec<Early>, Vec<Early>) =
            early.into_iter().partition(|(source, _)| *source == from);
        let id = self.next.fetch_add(1, Ordering::Relaxed);
        {
            let mut flows = lock(&self.flows);
            if flows.by_pair.len() >= self.most {
                return strays;
            }
            let flow = Flow {
                id,
                since: Instant::now(),
                refused: None,
            };
            flows.by_pair.insert((from, to), flow);
            flows.by_id.insert(id, (from, to));
        }
        let record = Up::Flow { id, from, to, data };
        // The opener holds the socket now, and this copy closes. A socket
        // that does not pass is a datagram lost: the next one asks again.
        if self
            .opener
            .send_with(&record.encode(), &[socket.as_fd()])
            .is_err()
        {
            let mut flows = lock(&self.flows);
            flows.by_pair.remove(&(from, to));
            flows.by_id.remove(&id);
            return strays;
        }
        for (_, data) in own {
            let _ = self.send(Up::Datagram { id, data });
        }
        strays
    }

    /// Connects to the task as a peer of the host, and hands the socket to
    /// the opener. The socket is bound to the peer's address, so the task's
    /// `accept` shows the true peer. A task that does not listen refuses
    /// the connection, and the opener resets the peer.
    fn connect_in(&self, id: u32, peer: SocketAddr, port: u16) {
        let connected = self.socket_as(Type::STREAM, peer).and_then(|socket| {
            // The kernel bounds a blocking connect by this limit.
            socket.set_write_timeout(Some(GATE_IN_WAIT))?;
            socket.connect(&self.task_at(peer, port).into())?;
            socket.set_write_timeout(None)?;
            Ok(socket)
        });
        let _ = match connected {
            Ok(socket) => self
                .opener
                .send_with(&Up::InSock { id }.encode(), &[socket.as_fd()]),
            Err(_) => self.send(Up::InNone { id }),
        };
    }

    /// Reads each datagram that the kernel hands over. One to the DNS port is a
    /// question, whatever its address. Each other datagram belongs to a flow.
    fn datagrams(&self, socket: &Socket) {
        let mut buf = vec![0u8; MAX_DATAGRAM];
        loop {
            let Ok((len, Some(from), Some(to))) = sys::recv_with_dst(socket.as_fd(), &mut buf)
            else {
                if self.over.load(Ordering::SeqCst) {
                    return;
                }
                thread::sleep(Duration::from_millis(1));
                continue;
            };
            if to.port() != self.dns_port {
                self.flow(from, to, &buf[..len]);
                continue;
            }
            let question = match dns::parse_question(&buf[..len]) {
                Ok(question) => question,
                Err(NoQuestion::Drop) => continue,
                Err(NoQuestion::Format(id)) => {
                    let _ = self.answer(to, from, &dns::encode_format_error(id));
                    continue;
                }
            };
            // A name with no canonical form is a name that no allowance needs.
            let Some(name) = question.name.clone() else {
                let _ = self.answer(
                    to,
                    from,
                    &dns::encode_reply(&question, dns::NXDOMAIN, 0, &[]),
                );
                continue;
            };
            let id = self.next.fetch_add(1, Ordering::Relaxed);
            let qtype = question.qtype;
            {
                let mut questions = lock(&self.questions);
                if questions.len() >= self.most {
                    continue;
                }
                let since = Instant::now();
                questions.insert(
                    id,
                    Asked {
                        question,
                        from,
                        to,
                        since,
                    },
                );
            }
            if self.send(Up::Ask { id, qtype, name }).is_err() {
                return;
            }
        }
    }

    /// Ends a refused connection: the alert when the opener asks for it, and a reset.
    fn refuse(mut stream: TcpStream, alert: bool) {
        if alert {
            let _ = stream.set_nodelay(true);
            let _ = stream.write_all(&ALERT);
        }
        reset(stream);
    }

    /// Looks at the first bytes of connection `id`, and tells the opener.
    fn look(&self, id: u32, stream: TcpStream) {
        let found = read_hello(&stream);
        let refused = {
            let mut connections = lock(&self.connections);
            match connections.remove(&id) {
                Some(Held::Looking(_, passed)) => {
                    connections.insert(id, Held::Waiting(stream, Instant::now(), passed));
                    None
                }
                // The opener refused in the meantime, or the entry grew old.
                Some(Held::Refused { alert }) => Some((stream, alert)),
                Some(other @ Held::Waiting(..)) => {
                    connections.insert(id, other);
                    Some((stream, false))
                }
                None => Some((stream, false)),
            }
        };
        match refused {
            Some((stream, alert)) => Gate::refuse(stream, alert),
            None => {
                let _ = self.send(Up::Hello { id, hello: found });
            }
        }
    }

    /// Does what one record of the opener says. It waits for no send: the
    /// opener may wait for this reader at the same moment.
    fn obey(self: &Arc<Self>, record: Down) {
        match record {
            Down::NeedHello { id } => {
                let stream = {
                    let mut connections = lock(&self.connections);
                    match connections.remove(&id) {
                        Some(Held::Waiting(stream, _, passed)) => {
                            connections.insert(id, Held::Looking(Instant::now(), passed));
                            stream
                        }
                        Some(other) => {
                            connections.insert(id, other);
                            return;
                        }
                        None => return,
                    }
                };
                let me = Arc::clone(self);
                let looker = thread::Builder::new()
                    .stack_size(128 * 1024)
                    .spawn(move || me.look(id, stream));
                if looker.is_err() {
                    // The socket closed with the thread that never ran.
                    lock(&self.connections).remove(&id);
                    let absent = Up::Hello {
                        id,
                        hello: Hello::Absent,
                    };
                    let _ = self.queue.try_send(Queued::Record(absent));
                }
            }
            Down::Go { id } => {
                let stream = {
                    let mut connections = lock(&self.connections);
                    match connections.remove(&id) {
                        // The opener holds the socket, and this copy closes.
                        Some(Held::Waiting(_, _, true)) => return,
                        Some(Held::Waiting(stream, _, false)) => stream,
                        Some(other) => {
                            connections.insert(id, other);
                            return;
                        }
                        None => return,
                    }
                };
                // With a full queue the socket comes back, and is reset.
                if let Err(TrySendError::Full(Queued::Sock(_, stream)))
                | Err(TrySendError::Disconnected(Queued::Sock(_, stream))) =
                    self.queue.try_send(Queued::Sock(id, stream))
                {
                    reset(stream);
                }
            }
            Down::Refuse { id, alert } => {
                let stream = {
                    let mut connections = lock(&self.connections);
                    match connections.remove(&id) {
                        Some(Held::Waiting(stream, _, _)) => stream,
                        Some(Held::Looking(..)) => {
                            connections.insert(id, Held::Refused { alert });
                            return;
                        }
                        Some(other) => {
                            connections.insert(id, other);
                            return;
                        }
                        None => return,
                    }
                };
                Gate::refuse(stream, alert);
            }
            Down::Answer {
                id,
                rcode,
                ttl,
                addrs,
            } => {
                if let Some(asked) = lock(&self.questions).remove(&id) {
                    let reply = dns::encode_reply(&asked.question, rcode, ttl, &addrs);
                    let _ = self.answer(asked.to, asked.from, &reply);
                }
            }
            Down::FlowEnd { id, refused } => {
                let mut flows = lock(&self.flows);
                let Some(pair) = flows.by_id.get(&id).copied() else {
                    return;
                };
                if refused {
                    if let Some(flow) = flows.by_pair.get_mut(&pair) {
                        flow.refused = Some(Instant::now());
                    }
                } else {
                    flows.by_pair.remove(&pair);
                    flows.by_id.remove(&id);
                }
            }
            Down::InTcp { id, peer, port } => {
                let none = || {
                    let _ = self.queue.try_send(Queued::Record(Up::InNone { id }));
                };
                if self.connecting.fetch_add(1, Ordering::SeqCst) >= self.most {
                    self.connecting.fetch_sub(1, Ordering::SeqCst);
                    return none();
                }
                let me = Arc::clone(self);
                let connector = thread::Builder::new()
                    .stack_size(128 * 1024)
                    .spawn(move || {
                        me.connect_in(id, peer, port);
                        me.connecting.fetch_sub(1, Ordering::SeqCst);
                    });
                if connector.is_err() {
                    self.connecting.fetch_sub(1, Ordering::SeqCst);
                    none();
                }
            }
            Down::InUdp {
                id,
                peer,
                port,
                data,
            } => {
                // No call here waits: a UDP socket connects and sends at
                // once, and a full queue of strays drops one.
                let task = self.task_at(peer, port);
                let made = self.flow_socket(peer, task).map(|(socket, early)| {
                    // The task sent each of these to the peer before the
                    // flow's first datagram reached it: each is a datagram
                    // that the listener would have got, to the peer.
                    for (source, data) in early {
                        let _ = self.strays.try_send((source, peer, data));
                    }
                    // The first datagram of the flow. A task that holds no
                    // socket at the port answers with an error that the
                    // flow's next send reports, and the flow lives on.
                    let _ = socket.send(&data);
                    socket
                });
                let queued = match made {
                    Ok(socket) => Queued::In(id, socket.into()),
                    Err(_) => Queued::Record(Up::InNone { id }),
                };
                let _ = self.queue.try_send(queued);
            }
            Down::Say { from, to, data } => {
                let _ = self.answer(from, to, &data);
            }
        }
    }

    /// Ends each connection and each question that waited too long for the
    /// opener's word, and each pair of a flow after its time.
    fn sweep(&self, now: Instant) {
        let mut old = Vec::new();
        {
            let mut connections = lock(&self.connections);
            let aged =
                |since: &Instant| now.saturating_duration_since(*since) >= GATE_CONNECTION_AGE;
            let ids: Vec<u32> = connections
                .iter()
                .filter(|(_, held)| match held {
                    Held::Waiting(_, since, _) | Held::Looking(since, _) => aged(since),
                    Held::Refused { .. } => false,
                })
                .map(|(id, _)| *id)
                .collect();
            for id in ids {
                match connections.remove(&id) {
                    Some(Held::Waiting(stream, _, _)) => old.push(stream),
                    // The thread that looks resets the socket at its end.
                    Some(Held::Looking(..)) => {
                        connections.insert(id, Held::Refused { alert: false });
                    }
                    _ => {}
                }
            }
        }
        old.into_iter().for_each(reset);
        lock(&self.questions)
            .retain(|_, asked| now.saturating_duration_since(asked.since) < GATE_QUESTION_AGE);
        let mut flows = lock(&self.flows);
        let Flows { by_pair, by_id } = &mut *flows;
        by_pair.retain(|_, flow| {
            let keep = match flow.refused {
                Some(when) => now.saturating_duration_since(when) < REFUSED_FOR,
                None => now.saturating_duration_since(flow.since) < PAIR_AGE,
            };
            if !keep {
                by_id.remove(&flow.id);
            }
            keep
        });
    }

    /// Starts the thread that reads the log of the island's table, and tells
    /// the opener each refused packet of the task. The thread never waits
    /// for the opener: with a full queue, the refusal is dropped. The rate of
    /// the table's log bounds what the thread reads.
    pub fn refusals(self: &Arc<Self>, log: Log) -> io::Result<()> {
        let me = Arc::clone(self);
        thread::Builder::new().spawn(move || {
            while let Ok(refused) = log.read() {
                for (addr, packet) in refused {
                    let record = Up::Refused { addr, packet };
                    let _ = me.queue.try_send(Queued::Record(record));
                }
            }
        })?;
        Ok(())
    }

    /// Serves the island until the opener is gone, and then ends the threads
    /// of the island's sockets and of the sweep.
    pub fn serve(self: &Arc<Self>, listeners: Listeners) -> io::Result<()> {
        let tcp: Vec<_> = listeners.tcp.into_iter().map(Arc::new).collect();
        let udp: Vec<_> = listeners.udp.into_iter().map(Arc::new).collect();
        // The drop of `_sweeping` ends the thread of the sweep at once.
        let (_sweeping, swept) = mpsc::channel::<()>();
        let served = self.read_opener(&tcp, &udp, swept);
        self.over.store(true, Ordering::SeqCst);
        tcp.iter().for_each(sys::wake);
        udp.iter().for_each(sys::wake);
        served
    }

    /// Starts the threads of the island's sockets, and reads the opener's
    /// records until the opener is gone.
    fn read_opener(
        self: &Arc<Self>,
        tcp: &[Arc<TcpListener>],
        udp: &[Arc<Socket>],
        swept: Receiver<()>,
    ) -> io::Result<()> {
        for listener in tcp {
            let (me, listener) = (Arc::clone(self), Arc::clone(listener));
            thread::Builder::new().spawn(move || me.accept(&listener))?;
        }
        for socket in udp {
            let (me, socket) = (Arc::clone(self), Arc::clone(socket));
            thread::Builder::new().spawn(move || me.datagrams(&socket))?;
        }
        if let Some(strayed) = lock(&self.strayed).take() {
            // This thread holds no gate while it waits: the queue's sender
            // goes with the last holder, and the thread ends.
            let gate = Arc::downgrade(self);
            thread::Builder::new().spawn(move || {
                for (from, to, data) in strayed {
                    let Some(me) = gate.upgrade() else { return };
                    me.flow(from, to, &data);
                }
            })?;
        }
        let me = Arc::clone(self);
        thread::Builder::new().spawn(move || {
            while swept.recv_timeout(SWEEP_EACH) == Err(RecvTimeoutError::Timeout) {
                me.sweep(Instant::now());
            }
        })?;
        let mut buf = Vec::new();
        while let Some((len, _)) = self.opener.recv_big(&mut buf)? {
            if let Ok(record) = Down::decode(&buf[..len]) {
                self.obey(record);
            }
        }
        Ok(())
    }
}

/// The process: `sealab-tether gate SET FAMILIES OPENER READY`.
pub fn main(args: &[String], confined: bool) -> Result<(), String> {
    let set = Set::parse(args.first().ok_or("the gate takes a set")?).map_err(|e| e.to_string())?;
    let families = args
        .get(1)
        .and_then(|text| Families::parse(text))
        .ok_or("the gate takes the families of the host")?;
    let fd = |at: usize| -> Result<_, String> {
        let number = args
            .get(at)
            .and_then(|text| text.parse().ok())
            .ok_or("the gate takes two descriptors")?;
        sys::inherited(number).map_err(|e| format!("descriptor {number}: {e}"))
    };
    let opener = Chan::from_fd(fd(2)?);
    let mut ready = std::fs::File::from(fd(3)?);
    sys::die_with_parent().map_err(|e| e.to_string())?;
    // The island: a new network namespace in podman's user namespace. The
    // gate makes no user namespace of its own.
    sys::unshare_net().map_err(|e| format!("the island's namespace: {e}"))?;
    island::make(&set, families).map_err(|e| format!("the island: {e}"))?;
    let listeners = island::listeners().map_err(|e| format!("the island's sockets: {e}"))?;
    // The socket of the table's log. The gate's filter permits no socket of
    // netlink, so this one is made here, and its thread starts behind the walls.
    let log = Log::open().map_err(|e| format!("the log of the island's table: {e}"))?;
    // A connection that waits costs one descriptor. The opener says what the
    // bound is when the limit lowers it.
    let limit = sys::raise_nofile().map_err(|e| format!("the limit of descriptors: {e}"))?;
    confine::enter(Who::Gate, &[], confined)?;
    ready.write_all(b"g").map_err(|e| e.to_string())?;
    drop(ready);
    let mut gate = Gate::new(opener);
    gate.most = openings(limit);
    let gate = Arc::new(gate);
    gate.refusals(log).map_err(|e| e.to_string())?;
    gate.serve(listeners).map_err(|e| e.to_string())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::hello::tests::hello;
    use crate::name::Name;
    use crate::opener::tests::bench;
    use std::io::Read;
    use std::net::UdpSocket;

    fn pair() -> (TcpStream, TcpStream) {
        crate::join::tests::pair()
    }

    #[test]
    fn the_hello_arrives_in_two_parts_and_stays_in_the_socket() {
        let (mut task, accepted) = pair();
        let bytes = hello("api.example.com");
        let (first, second) = bytes.split_at(20);
        let (first, second) = (first.to_vec(), second.to_vec());
        let writer = thread::spawn(move || {
            task.write_all(&first).unwrap();
            thread::sleep(Duration::from_millis(60));
            task.write_all(&second).unwrap();
            task
        });
        assert_eq!(
            read_hello(&accepted),
            Hello::Name(Name::parse("api.example.com").unwrap())
        );
        let _task = writer.join().unwrap();
        assert_eq!(accepted.read_timeout().unwrap(), None);
        // The look consumed nothing: whoever holds the socket next reads every byte.
        let mut again = vec![0u8; bytes.len()];
        (&accepted).read_exact(&mut again).unwrap();
        assert_eq!(again, bytes);
    }

    #[test]
    fn bytes_that_are_no_hello() {
        let (mut task, accepted) = pair();
        task.write_all(b"GET / HTTP/1.1\r\n\r\n").unwrap();
        assert_eq!(read_hello(&accepted), Hello::Absent);
        // An end before any byte, and an end inside the hello.
        let (task, accepted) = pair();
        drop(task);
        assert_eq!(read_hello(&accepted), Hello::Absent);
        // More than the limit, with no end of a hello in it.
        let (mut task, accepted) = pair();
        let mut flood = vec![22u8, 3, 1, 0x40, 0, 1, 0, 0x3f, 0xfc];
        flood.resize(hello::MAX + 100, 0);
        let writer = thread::spawn(move || {
            let _ = task.write_all(&flood);
            task
        });
        assert_eq!(read_hello(&accepted), Hello::Absent);
        drop(writer.join().unwrap());
    }

    #[test]
    fn a_rule_by_name_refuses_an_encrypted_hello() {
        use crate::allow::Set;
        use crate::decide::{decide, tests::Model, Opening, Transport, Verdict};
        let opening = Opening {
            transport: Transport::Tcp,
            addr: "1.1.1.1".parse().unwrap(),
            port: 443,
        };
        for named in [Some("a.ex.test"), None] {
            let (mut task, accepted) = pair();
            task.write_all(&crate::hello::tests::ech_hello(named))
                .unwrap();
            let found = read_hello(&accepted);
            let says =
                |set: &str| decide(&Set::parse(set).unwrap(), &opening, Some(&found), &Model);
            for set in ["out tls to a.ex.test:443", "out tls to *.ex.test:443"] {
                let verdict = says(set);
                assert!(
                    matches!(verdict, Verdict::Refuse(why) if why.text() == "encrypted-hello"),
                    "{set} {named:?}: {verdict:?}"
                );
            }
            // `tcp` to a name checks the address alone, also beside the `tls` rule.
            for set in [
                "out tcp to a.ex.test:443",
                "out tls to a.ex.test:443; out tcp to a.ex.test:443",
            ] {
                let verdict = says(set);
                assert!(
                    matches!(verdict, Verdict::Open { .. }),
                    "{set} {named:?}: {verdict:?}"
                );
            }
            // A rule that states no name does not look at it.
            for set in ["out tls to public:443", "out tls to 1.1.1.0/24:443"] {
                let verdict = says(set);
                assert!(
                    matches!(&verdict, Verdict::Open { name, .. }
                        if name.as_ref().map(|n| n.as_str()) == named),
                    "{set} {named:?}: {verdict:?}"
                );
            }
        }
    }

    /// A gate over plain sockets of loopback, with a true opener and resolver behind.
    fn gate(set: &str, tag: &str) -> (crate::opener::tests::Bench, SocketAddr, SocketAddr) {
        let mut bench = bench(set, tag);
        let tcp = TcpListener::bind("127.0.0.1:0").unwrap();
        let udp = Socket::new(Domain::IPV4, Type::DGRAM, None).unwrap();
        udp.set_reuse_address(true).unwrap();
        sys::set_int(udp.as_fd(), sys::SOL_IP, sys::IP_RECVORIGDSTADDR, 1).unwrap();
        udp.bind(&"127.0.0.1:0".parse::<SocketAddr>().unwrap().into())
            .unwrap();
        let (tcp_at, udp_at) = (
            tcp.local_addr().unwrap(),
            udp.local_addr().unwrap().as_socket().unwrap(),
        );
        let mut gate = Gate::new(bench.gate.take().unwrap());
        gate.dns_port = udp_at.port();
        gate.transparent = false;
        let gate = Arc::new(gate);
        thread::spawn(move || {
            gate.serve(Listeners {
                tcp: vec![tcp],
                udp: vec![udp],
            })
        });
        (bench, tcp_at, udp_at)
    }

    #[test]
    fn serve_ends_each_thread_of_the_gate_with_the_opener() {
        let (opener, gate_end) = Chan::pair().unwrap();
        let gate = Arc::new(Gate::new(gate_end));
        let listeners = Listeners {
            tcp: vec![TcpListener::bind("127.0.0.1:0").unwrap()],
            udp: vec![Socket::from(UdpSocket::bind("127.0.0.1:0").unwrap())],
        };
        let me = Arc::clone(&gate);
        let served = thread::spawn(move || me.serve(listeners));
        drop(opener);
        served.join().unwrap().unwrap();
        crate::opener::tests::alone(&gate);
        // The thread that sends to the opener ends with the gate.
        let to_opener = Arc::clone(&gate.opener);
        drop(gate);
        crate::opener::tests::alone(&to_opener);
    }

    #[test]
    fn a_connection_to_loopback_gets_a_reset() {
        // The listener's own address is loopback here, as it is for a task that
        // connects to the gate's port. The opener refuses it under any set.
        let (bench, tcp, _) = gate(
            "out tcp to 0.0.0.0/0:1-65535; out tcp to host:1-65535",
            "gate-reset",
        );
        let mut task = TcpStream::connect(tcp).unwrap();
        task.set_read_timeout(Some(Duration::from_secs(20)))
            .unwrap();
        assert_eq!(
            task.read(&mut [0u8; 1]).unwrap_err().kind(),
            io::ErrorKind::ConnectionReset
        );
        let refused = bench.facts("refuse").pop().unwrap();
        assert_eq!(
            (&refused["why"], &refused["port"]),
            (&"never-address".into(), &tcp.port().into())
        );
    }

    #[test]
    fn questions_get_answers_from_the_address_that_the_task_asked() {
        let (bench, _, udp) = gate("out tls to ok.test:443", "gate-dns");
        let task = UdpSocket::bind("127.0.0.1:0").unwrap();
        task.set_read_timeout(Some(Duration::from_millis(250)))
            .unwrap();
        // A connected socket takes an answer only from the address that it asked.
        task.connect(udp).unwrap();
        // Without a transparent socket, the answering socket shares the gate's
        // port for a moment and can take the next question. In the island the
        // kernel hands each question to the gate's socket, so only this test asks again.
        let exchange = |query: &[u8]| {
            for _ in 0..80 {
                task.send(query).unwrap();
                let mut buf = [0u8; 512];
                if let Ok(len) = task.recv(&mut buf) {
                    return buf[..len].to_vec();
                }
            }
            panic!("no answer");
        };
        let ask = |id: u16, labels: &[&[u8]], qtype: u16| {
            exchange(&dns::tests::question(id, labels, qtype))
        };
        let asked = dns::tests::question(0x1111, &[b"OK", b"test"], dns::A);
        let reply = exchange(&asked);
        assert_eq!(&reply[12..20], b"\x02OK\x04test");
        let parsed = dns::parse_answer(&reply, &asked).unwrap();
        assert_eq!(
            parsed.addrs,
            vec!["93.184.216.34".parse::<std::net::IpAddr>().unwrap()]
        );
        // Another name, a name with no canonical form, another type, and noise.
        assert_eq!(
            ask(0x2222, &[b"other", b"test"], dns::A)[3] & 15,
            dns::NXDOMAIN
        );
        assert_eq!(
            ask(0x3333, &[b"o k", b"test"], dns::A)[3] & 15,
            dns::NXDOMAIN
        );
        let https = ask(0x4444, &[b"ok", b"test"], 65);
        assert_eq!((https[3] & 15, &https[6..8]), (dns::NOERROR, &[0u8, 0][..]));
        let noise = exchange(&[0x55, 0x55, 1, 0, 0, 9, 0, 0, 0, 0, 0, 0, 3]);
        assert_eq!(noise, dns::encode_format_error(0x5555));
        let facts = bench.facts("refuse-name");
        assert!(facts
            .iter()
            .any(|fact| fact["ev"] == "resolve" && fact["name"] == "ok.test"));
        assert!(facts
            .iter()
            .any(|fact| fact["ev"] == "refuse-name" && fact["name"] == "other.test"));
    }

    /// The variable that makes the test below serve as a gate: the numbers of
    /// its three descriptors, and the port of DNS.
    const AS_GATE: &str = "TETHER_TEST_GATE";

    /// The gate's own code, in a process that a test starts for it.
    fn serve_as_gate() -> ! {
        let text = std::env::var(AS_GATE).unwrap();
        let numbers: Vec<i32> = text.split(',').map(|n| n.parse().unwrap()).collect();
        let opener = Chan::from_fd(sys::inherited(numbers[0]).unwrap());
        let tcp = TcpListener::from(sys::inherited(numbers[1]).unwrap());
        let udp = Socket::from(sys::inherited(numbers[2]).unwrap());
        // A fifth number is a soft limit of descriptors, and no filter.
        match numbers.get(4) {
            Some(limit) => sys::set_nofile(*limit as u64).unwrap(),
            None => {
                let rules = confine::rules(Who::Gate, false);
                let program = crate::seccomp::program(&rules).unwrap();
                sys::one_arena().unwrap();
                sys::no_new_privs().unwrap();
                // The test harness has threads of its own. The filter holds each.
                sys::seccomp(&program, true).unwrap();
            }
        }
        let mut gate = Gate::new(opener);
        gate.dns_port = numbers[3] as u16;
        gate.transparent = false;
        // The task of a test stands on loopback.
        gate.task_v4 = std::net::Ipv4Addr::LOCALHOST.into();
        let served = Arc::new(gate).serve(Listeners {
            tcp: vec![tcp],
            udp: vec![udp],
        });
        std::process::exit(if served.is_ok() { 0 } else { 1 });
    }

    /// A gate in a process of its own, over plain sockets of loopback: under
    /// the gate's seccomp filter, or with `limit` as its soft limit of
    /// descriptors and no filter.
    fn gate_child(
        test: &str,
        limit: Option<usize>,
    ) -> (Chan, SocketAddr, SocketAddr, std::process::Child) {
        gate_child_with(test, limit, None)
    }

    /// As `gate_child`. With `dns_port`, that port is the port of DNS, and a
    /// datagram to the gate's own port belongs to a flow.
    fn gate_child_with(
        test: &str,
        limit: Option<usize>,
        dns_port: Option<u16>,
    ) -> (Chan, SocketAddr, SocketAddr, std::process::Child) {
        let (opener, gate_end) = Chan::pair().unwrap();
        let tcp = TcpListener::bind("127.0.0.1:0").unwrap();
        let udp = Socket::new(Domain::IPV4, Type::DGRAM, None).unwrap();
        udp.set_reuse_address(true).unwrap();
        sys::set_int(udp.as_fd(), sys::SOL_IP, sys::IP_RECVORIGDSTADDR, 1).unwrap();
        udp.bind(&"127.0.0.1:0".parse::<SocketAddr>().unwrap().into())
            .unwrap();
        let (tcp_at, udp_at) = (
            tcp.local_addr().unwrap(),
            udp.local_addr().unwrap().as_socket().unwrap(),
        );
        let pass = sys::Pass::new(&[gate_end.as_fd(), tcp.as_fd(), udp.as_fd()]).unwrap();
        let numbers = pass.numbers();
        let child = pass
            .spawn(
                std::process::Command::new(std::env::current_exe().unwrap())
                    .args(["--exact", test, "--nocapture", "--test-threads=1"])
                    .stdout(std::process::Stdio::null())
                    .env(
                        AS_GATE,
                        format!(
                            "{},{},{},{}{}",
                            numbers[0],
                            numbers[1],
                            numbers[2],
                            dns_port.unwrap_or(udp_at.port()),
                            limit.map(|limit| format!(",{limit}")).unwrap_or_default()
                        ),
                    ),
            )
            .unwrap();
        drop((gate_end, tcp, udp));
        (opener, tcp_at, udp_at, child)
    }

    /// A gate in a thread, over a plain listener of loopback, with the test in
    /// the place of the opener.
    fn gate_alone() -> (Chan, SocketAddr) {
        let (opener, gate_end) = Chan::pair().unwrap();
        let tcp = TcpListener::bind("127.0.0.1:0").unwrap();
        let at = tcp.local_addr().unwrap();
        let mut gate = Gate::new(gate_end);
        gate.transparent = false;
        let gate = Arc::new(gate);
        thread::spawn(move || {
            gate.serve(Listeners {
                tcp: vec![tcp],
                udp: vec![],
            })
        });
        (opener, at)
    }

    fn up(opener: &Chan) -> Up {
        Up::decode(&opener.recv().unwrap().expect("the gate is gone").0).unwrap()
    }

    #[test]
    fn the_gate_tells_the_opener_each_packet_that_the_table_refused() {
        use crate::refused::tests::{message, ports, v4};
        use crate::wire::Packet;
        let (opener, gate_end) = Chan::pair().unwrap();
        let gate = Arc::new(Gate::new(gate_end));
        // A socket of datagrams stands for the log socket of the kernel.
        let (kernel, log) = Socket::pair(Domain::UNIX, Type::DGRAM, None).unwrap();
        // The kernel's log has no end. This one ends the thread that reads it
        // when it rests, with an error.
        log.set_read_timeout(Some(Duration::from_secs(2))).unwrap();
        gate.refusals(crate::refused::Log::of(log.into())).unwrap();
        let tcp = v4(6, [1, 1, 1, 1], 0, 0, &ports(22));
        let udp = v4(17, [9, 9, 9, 9], 0, 0, &ports(123));
        let ping = v4(1, [8, 8, 8, 8], 0, 0, &[8, 0, 0, 0, 0, 1, 0, 1]);
        kernel.send(&message(libc::AF_INET, true, &tcp)).unwrap();
        // The kernel's own packet, and bytes that are no message.
        kernel.send(&message(libc::AF_INET, false, &ping)).unwrap();
        kernel.send(&[7u8; 40]).unwrap();
        kernel.send(&message(libc::AF_INET, true, &udp)).unwrap();
        kernel.send(&message(libc::AF_INET, true, &ping)).unwrap();
        for (addr, packet) in [
            ("1.1.1.1", Packet::Tcp(22)),
            ("9.9.9.9", Packet::Udp(123)),
            ("8.8.8.8", Packet::Other),
        ] {
            let addr = addr.parse().unwrap();
            assert_eq!(up(&opener), Up::Refused { addr, packet });
        }
        crate::opener::tests::alone(&gate);
    }

    #[test]
    fn a_hello_byte_by_byte_gets_a_bounded_count_of_looks() {
        let (mut task, accepted) = pair();
        let bytes = hello("api.example.com");
        let writer = thread::spawn(move || {
            // One byte each 3 ms, and never the last one.
            for byte in &bytes[..bytes.len() - 1] {
                if task.write_all(&[*byte]).is_err() {
                    break;
                }
                thread::sleep(Duration::from_millis(3));
            }
            task
        });
        let started = Instant::now();
        let (found, looks) = look(&accepted);
        assert_eq!(found, Hello::Absent);
        assert!(looks <= MAX_LOOKS, "{looks}");
        assert!(started.elapsed() <= GATE_HELLO_WAIT + Duration::from_secs(1));
        drop(writer.join().unwrap());
    }

    #[test]
    fn a_refusal_during_the_look_leaves_no_connection() {
        let (opener, at) = gate_alone();
        let mut task = TcpStream::connect(at).unwrap();
        task.set_read_timeout(Some(Duration::from_secs(5))).unwrap();
        let Up::Tcp { id, .. } = up(&opener) else {
            panic!("no record of the connection");
        };
        // The opener asks for the hello, and refuses before the look ends.
        opener.send(&Down::NeedHello { id }.encode()).unwrap();
        thread::sleep(Duration::from_millis(100));
        opener
            .send(&Down::Refuse { id, alert: false }.encode())
            .unwrap();
        thread::sleep(Duration::from_millis(100));
        // The look ends with these bytes. The connection is reset then, and
        // holds no place and no descriptor of the gate.
        task.write_all(b"GET / HTTP/1.1\r\n\r\n").unwrap();
        let end = task.read(&mut [0u8; 1]);
        assert!(
            matches!(&end, Err(error) if error.kind() == io::ErrorKind::ConnectionReset),
            "{end:?}"
        );
    }

    #[test]
    fn a_connection_with_no_word_of_the_opener_ends() {
        let (opener, gate_end) = Chan::pair().unwrap();
        let gate = Gate::new(gate_end);
        let (mut task, accepted) = pair();
        let (_other, looked_at) = pair();
        let now = Instant::now();
        lock(&gate.connections).insert(1, Held::Waiting(accepted, now, true));
        lock(&gate.connections).insert(2, Held::Looking(now, true));
        lock(&gate.connections)
            .insert(3, Held::Waiting(looked_at, now + GATE_CONNECTION_AGE, true));
        let question = dns::parse_question(&dns::tests::question(1, &[b"a", b"test"], dns::A));
        let from: SocketAddr = "127.0.0.1:9".parse().unwrap();
        lock(&gate.questions).insert(
            4,
            Asked {
                question: question.unwrap(),
                from,
                to: from,
                since: now,
            },
        );
        gate.sweep(now + GATE_QUESTION_AGE - Duration::from_secs(1));
        assert_eq!(lock(&gate.connections).len(), 3);
        assert_eq!(lock(&gate.questions).len(), 1);
        gate.sweep(now + GATE_CONNECTION_AGE);
        // The old connection is reset, the look ends in a reset, and the
        // young connection stays.
        assert!(lock(&gate.questions).is_empty());
        let connections = lock(&gate.connections);
        assert!(!connections.contains_key(&1));
        assert!(matches!(
            connections.get(&2),
            Some(Held::Refused { alert: false })
        ));
        assert!(matches!(connections.get(&3), Some(Held::Waiting(..))));
        assert_eq!(
            task.read(&mut [0u8; 1]).unwrap_err().kind(),
            io::ErrorKind::ConnectionReset
        );
        drop(opener);
    }

    #[test]
    fn the_gate_reads_on_while_the_opener_reads_nothing() {
        let (opener, at) = gate_alone();
        // A small socket: a few records fill it.
        let small = socket2::SockRef::from(&opener);
        small.set_recv_buffer_size(4096).unwrap();
        small.set_send_buffer_size(4096).unwrap();
        small
            .set_write_timeout(Some(Duration::from_secs(10)))
            .unwrap();
        small
            .set_read_timeout(Some(Duration::from_secs(20)))
            .unwrap();
        const MANY: usize = 300;
        let mut tasks = Vec::new();
        let mut ids = Vec::new();
        let mut sockets = Vec::new();
        for _ in 0..MANY {
            let task = TcpStream::connect(at).unwrap();
            task.set_read_timeout(Some(Duration::from_secs(20)))
                .unwrap();
            tasks.push(task);
            // The socket comes with the record.
            let (record, fds) = up_big(&opener);
            let Up::Tcp { id, .. } = record else {
                panic!("no record of the connection");
            };
            assert_eq!(fds.len(), 1);
            ids.push(id);
            sockets.extend(fds);
        }
        // More connections, whose records the opener does not read: they
        // fill the socket, and the thread that accepts waits in its send.
        let unread: Vec<TcpStream> = (0..100).map(|_| TcpStream::connect(at).unwrap()).collect();
        thread::sleep(Duration::from_millis(100));
        // The gate must still read each "go".
        for id in &ids {
            let sent = opener.send(&Down::Go { id: *id }.encode());
            assert!(sent.is_ok(), "the gate reads no more at connection {id}");
        }
        // The gate then closes its copy of each socket: with the copies of
        // this test closed too, each task reads the end.
        drop(sockets);
        for mut task in tasks {
            assert_eq!(task.read(&mut [0u8; 1]).unwrap(), 0);
        }
        drop(unread);
    }

    /// The kernel counts the descriptors in flight of one user, and refuses
    /// a pass beyond the sender's limit of descriptors. A task that holds
    /// many in flight makes the gate's pass fail. The gate then resets that
    /// one connection and serves on.
    #[test]
    fn the_gate_lives_when_a_socket_does_not_pass() {
        if std::env::var(AS_GATE).is_ok() {
            serve_as_gate();
        }
        // A process with `CAP_SYS_RESOURCE` or `CAP_SYS_ADMIN` has no such limit.
        let status = std::fs::read_to_string("/proc/self/status").unwrap();
        let caps = status
            .lines()
            .find_map(|line| line.strip_prefix("CapEff:"))
            .and_then(|caps| u64::from_str_radix(caps.trim(), 16).ok())
            .unwrap();
        if caps & (1 << 24 | 1 << 21) != 0 {
            eprintln!("skip: this process has a capability that lifts the limit");
            return;
        }
        const LIMIT: usize = 64;
        let (opener, tcp_at, _, mut child) = gate_child(
            "gate::tests::the_gate_lives_when_a_socket_does_not_pass",
            Some(LIMIT),
        );
        let connect = || {
            let task = TcpStream::connect(tcp_at).unwrap();
            task.set_read_timeout(Some(Duration::from_secs(20)))
                .unwrap();
            let Up::Tcp { id, .. } = up(&opener) else {
                panic!("no record of the connection");
            };
            (task, id)
        };
        // As a task does: more descriptors in flight than the gate's limit,
        // over a socket that nothing reads.
        let (a, b) = Socket::pair(Domain::UNIX, Type::DGRAM, None).unwrap();
        for _ in 0..LIMIT * 2 {
            sys::send(a.as_fd(), b"x", &[a.as_fd()]).unwrap();
        }
        let (mut task, id) = connect();
        opener.send(&Down::Go { id }.encode()).unwrap();
        assert_eq!(
            task.read(&mut [0u8; 1]).unwrap_err().kind(),
            io::ErrorKind::ConnectionReset
        );
        // The descriptors land, and the gate passes a socket again.
        drop((a, b));
        socket2::SockRef::from(&opener)
            .set_read_timeout(Some(Duration::from_secs(2)))
            .unwrap();
        let mut passed = false;
        // Another test may hold descriptors in flight at one moment.
        for _ in 0..20 {
            let _task = TcpStream::connect(tcp_at).unwrap();
            let (record, fds) = up_big(&opener);
            let Up::Tcp { id, .. } = record else {
                panic!("no record of the connection");
            };
            opener.send(&Down::Go { id }.encode()).unwrap();
            // The socket comes with the first record again.
            if fds.len() == 1 {
                passed = true;
                break;
            }
            // Without, it follows the `Go`, or the connection is reset.
            thread::sleep(Duration::from_millis(100));
            while let Ok(Some(_)) = opener.recv() {}
        }
        assert!(passed, "the gate passes no socket after the failure");
        assert!(child.try_wait().unwrap().is_none(), "the gate ended");
        drop(opener);
        assert_eq!(child.wait().unwrap().code(), Some(0));
    }

    /// The gate needs the island, so no test here starts `sealab-tether gate`. This
    /// test runs the gate's own code in a process of its own, over plain
    /// sockets of loopback, under the gate's seccomp filter in the kernel. The
    /// test itself stands in the place of the opener and of the task.
    #[test]
    fn the_gate_serves_under_its_filter() {
        if std::env::var(AS_GATE).is_ok() {
            serve_as_gate();
        }
        let (opener, tcp_at, udp_at, mut child) =
            gate_child("gate::tests::the_gate_serves_under_its_filter", None);
        let up = || Up::decode(&opener.recv().unwrap().expect("the gate is gone").0).unwrap();
        let connect = || {
            let task = TcpStream::connect(tcp_at).unwrap();
            task.set_read_timeout(Some(Duration::from_secs(20)))
                .unwrap();
            let Up::Tcp { id, addr, port } = up() else {
                panic!("no record of the connection");
            };
            assert_eq!((addr, port), (tcp_at.ip(), tcp_at.port()));
            (task, id)
        };
        // A hello in two parts, a refusal with the alert, and a reset.
        let (mut task, id) = connect();
        opener.send(&Down::NeedHello { id }.encode()).unwrap();
        let bytes = hello("api.example.com");
        let (first, second) = bytes.split_at(20);
        task.write_all(first).unwrap();
        thread::sleep(Duration::from_millis(60));
        task.write_all(second).unwrap();
        assert_eq!(
            up(),
            Up::Hello {
                id,
                hello: Hello::Name(Name::parse("api.example.com").unwrap())
            }
        );
        opener
            .send(&Down::Refuse { id, alert: true }.encode())
            .unwrap();
        let mut alert = [0u8; 7];
        task.read_exact(&mut alert).unwrap();
        assert_eq!(alert, ALERT);
        assert!(task.read(&mut alert).is_err());
        // The accepted socket passes to the opener with the first record,
        // and each byte of the task is in it. After a go, the opener's
        // copy is the only one: its close is the end that the task reads.
        let mut task = TcpStream::connect(tcp_at).unwrap();
        task.set_read_timeout(Some(Duration::from_secs(20)))
            .unwrap();
        let (record, mut fds) = up_big(&opener);
        let Up::Tcp { id, .. } = record else {
            panic!("no record of the connection");
        };
        task.write_all(b"first bytes").unwrap();
        opener.send(&Down::Go { id }.encode()).unwrap();
        let mut passed = TcpStream::from(fds.remove(0));
        let mut buf = [0u8; 11];
        passed.read_exact(&mut buf).unwrap();
        assert_eq!(&buf, b"first bytes");
        drop(passed);
        assert_eq!(task.read(&mut buf).unwrap(), 0);
        // A refusal with no alert.
        let (mut task, id) = connect();
        opener
            .send(&Down::Refuse { id, alert: false }.encode())
            .unwrap();
        assert_eq!(
            task.read(&mut alert).unwrap_err().kind(),
            io::ErrorKind::ConnectionReset
        );
        // A question, and its answer from a socket that the gate makes for it.
        let task = UdpSocket::bind("127.0.0.1:0").unwrap();
        task.set_read_timeout(Some(Duration::from_millis(250)))
            .unwrap();
        task.connect(udp_at).unwrap();
        let query = dns::tests::question(0x1111, &[b"ok", b"test"], dns::A);
        let mut answered = false;
        // Without a transparent socket, the answering socket can take the next
        // question, so this test asks again, as the test above does.
        for _ in 0..80 {
            task.send(&query).unwrap();
            let Up::Ask { id, qtype, name } = up() else {
                panic!("no record of the question");
            };
            assert_eq!((qtype, name.as_str()), (dns::A, "ok.test"));
            opener
                .send(
                    &Down::Answer {
                        id,
                        rcode: 0,
                        ttl: 60,
                        addrs: vec!["93.184.216.34".parse().unwrap()],
                    }
                    .encode(),
                )
                .unwrap();
            let mut buf = [0u8; 512];
            if let Ok(len) = task.recv(&mut buf) {
                let name = Name::parse("ok.test").unwrap();
                let parsed =
                    dns::parse_answer(&buf[..len], &dns::encode_query(0x1111, &name, dns::A, &[]))
                        .unwrap();
                assert_eq!(parsed.addrs.len(), 1);
                answered = true;
                break;
            }
        }
        assert!(answered);
        // The gate lives to this point, and ends in good order with its opener.
        assert!(child.try_wait().unwrap().is_none());
        drop(opener);
        let status = child.wait().unwrap();
        assert_eq!(status.code(), Some(0), "{status}");
    }
    /// The next record of the gate, with what it carries, within 20 seconds.
    fn up_big(opener: &Chan) -> (Up, Vec<OwnedFd>) {
        socket2::SockRef::from(opener)
            .set_read_timeout(Some(Duration::from_secs(20)))
            .unwrap();
        let mut buf = Vec::new();
        let (len, fds) = opener
            .recv_big(&mut buf)
            .expect("no record of the gate")
            .expect("the gate is gone");
        (Up::decode(&buf[..len]).unwrap(), fds)
    }

    /// True when the gate sends no record for a short time.
    fn silent(opener: &Chan) -> bool {
        socket2::SockRef::from(opener)
            .set_read_timeout(Some(Duration::from_millis(300)))
            .unwrap();
        let mut buf = Vec::new();
        opener.recv_big(&mut buf).is_err()
    }

    /// An address of loopback with a port that no socket holds at this moment.
    fn free_at(ip: &str) -> SocketAddr {
        UdpSocket::bind((ip, 0)).unwrap().local_addr().unwrap()
    }

    fn datagram(socket: &Socket) -> Vec<u8> {
        socket
            .set_read_timeout(Some(Duration::from_secs(20)))
            .unwrap();
        let mut buf = vec![0u8; 2048];
        let len = sys::recv_with_dst(socket.as_fd(), &mut buf).unwrap().0;
        buf.truncate(len);
        buf
    }

    /// What the test below needs of loopback and does not find, with no gate:
    /// the calls of the gate on plain sockets.
    fn loopback_lacks() -> Option<&'static str> {
        for ip in ["127.0.0.2", "127.0.0.3"] {
            if UdpSocket::bind((ip, 0)).is_err() {
                return Some("holds 127.0.0.1 alone");
            }
        }
        let shared = |at: SocketAddr| -> io::Result<Socket> {
            let socket = Socket::new(Domain::IPV4, Type::DGRAM, None)?;
            socket.set_reuse_address(true)?;
            sys::set_int(socket.as_fd(), sys::SOL_IP, sys::IP_RECVORIGDSTADDR, 1)?;
            socket.bind(&at.into())?;
            socket.set_read_timeout(Some(Duration::from_secs(5)))?;
            Ok(socket)
        };
        let Ok(listener) = shared("127.0.0.1:0".parse().unwrap()) else {
            return Some("gives no UDP socket");
        };
        let at = listener.local_addr().unwrap().as_socket().unwrap();
        let task = UdpSocket::bind("127.0.0.1:0").unwrap();
        let mut buf = vec![0u8; MAX_DATAGRAM];
        // A datagram comes with its source and its destination.
        for size in [3, 60_000] {
            if task.send_to(&vec![0u8; size], at).is_err() {
                return Some("carries no datagram of 60,000 bytes");
            }
            match sys::recv_with_dst(listener.as_fd(), &mut buf) {
                Ok((len, Some(_), Some(to))) if len == size && to == at => {}
                Ok((len, ..)) if len == size => return Some("names no destination of a datagram"),
                _ => return Some("carries no datagram of 60,000 bytes"),
            }
        }
        // A second socket shares the address, and connects to the task.
        let flow = shared(at).and_then(|flow| {
            flow.connect(&task.local_addr()?.into())?;
            sys::only_from(flow.as_fd(), task.local_addr()?, None)?;
            Ok(flow)
        });
        let Ok(flow) = flow else {
            return Some("gives no second socket at one address");
        };
        if task.send_to(b"two", at).is_err()
            || flow
                .recv(&mut [std::mem::MaybeUninit::new(0u8); 8])
                .is_err()
        {
            return Some("gives a datagram to no connected socket");
        }
        None
    }

    /// Returns when the gate obeyed each record that the test sent: the gate
    /// obeys in order, and answers a peer that the island cannot bind.
    fn obeyed(opener: &Chan, id: u32) {
        let request = Down::InTcp {
            id,
            peer: "192.0.2.1:40000".parse().unwrap(),
            port: 1,
        };
        opener.send(&request.encode()).unwrap();
        assert_eq!(up_big(opener).0, Up::InNone { id });
    }

    /// The gate's own code under its filter, with the test in the place of
    /// the opener and of the task: a flow of the task, a peer's connection,
    /// and a peer's flow. Without an island, loopback stands for each
    /// address, and `127.0.0.2` and `127.0.0.3` for the peers.
    #[test]
    fn the_gate_makes_a_socket_for_each_flow_and_each_peer_under_its_filter() {
        if std::env::var(AS_GATE).is_ok() {
            serve_as_gate();
        }
        if let Some(lack) = loopback_lacks() {
            eprintln!("skip: the loopback of this host {lack}");
            return;
        }
        let (opener, _, udp_at, mut child) = gate_child_with(
            "gate::tests::the_gate_makes_a_socket_for_each_flow_and_each_peer_under_its_filter",
            None,
            Some(1),
        );
        let task = UdpSocket::bind("127.0.0.1:0").unwrap();
        task.set_read_timeout(Some(Duration::from_secs(20)))
            .unwrap();
        let task_at = task.local_addr().unwrap();
        let mut buf = [0u8; 64];

        // The first datagram of a flow: the request, the datagram, and a
        // socket that is bound to the destination and connected to the task.
        task.send_to(b"one", udp_at).unwrap();
        let (record, mut fds) = up_big(&opener);
        let Up::Flow { id, from, to, data } = record else {
            panic!("no record of the flow: {record:?}");
        };
        assert_eq!((from, to, &data[..]), (task_at, udp_at, &b"one"[..]));
        let flow = Socket::from(fds.remove(0));
        assert_eq!(flow.local_addr().unwrap().as_socket(), Some(udp_at));
        assert_eq!(flow.peer_addr().unwrap().as_socket(), Some(task_at));
        // The task reads the address that it sent to as the source of the answer.
        flow.send(b"answer").unwrap();
        assert_eq!(task.recv_from(&mut buf).unwrap(), (6, udp_at));
        // The kernel gives the next datagram of the flow to its socket, and
        // the gate sees none of it.
        task.send_to(b"two", udp_at).unwrap();
        assert_eq!(datagram(&flow), b"two");
        assert!(silent(&opener));
        // A datagram of a known flow that still reaches the gate goes to
        // the opener with the flow's number. Here the flow's socket is gone.
        drop(flow);
        task.send_to(b"three", udp_at).unwrap();
        assert_eq!(
            up_big(&opener).0,
            Up::Datagram {
                id,
                data: b"three".to_vec()
            }
        );
        // A flow that the opener refused: the gate drops its datagrams, and
        // asks no more for a time.
        opener
            .send(&Down::FlowEnd { id, refused: true }.encode())
            .unwrap();
        obeyed(&opener, 60);
        task.send_to(b"four", udp_at).unwrap();
        assert!(silent(&opener));
        // A flow that ended: the next datagram of the pair starts a new one.
        opener
            .send(&Down::FlowEnd { id, refused: false }.encode())
            .unwrap();
        obeyed(&opener, 61);
        task.send_to(b"five", udp_at).unwrap();
        let (record, fds) = up_big(&opener);
        assert!(
            matches!(&record, Up::Flow { id: new, data, .. } if *new != id && data == b"five"),
            "{record:?}"
        );
        assert_eq!(fds.len(), 1);
        drop(fds);
        // The longest datagram that loopback carries whole passes as it is.
        let other = UdpSocket::bind("127.0.0.1:0").unwrap();
        let big = vec![0x3cu8; 60_000];
        other.send_to(&big, udp_at).unwrap();
        let (record, _fds) = up_big(&opener);
        assert!(matches!(&record, Up::Flow { data, .. } if *data == big));

        // A peer's connection: the task's `accept` shows the peer's address
        // and port, and the socket passes to the opener.
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        let peer = free_at("127.0.0.2");
        opener
            .send(&Down::InTcp { id: 70, peer, port }.encode())
            .unwrap();
        let (mut accepted, seen) = listener.accept().unwrap();
        assert_eq!(seen, peer);
        let (record, mut fds) = up_big(&opener);
        assert_eq!(record, Up::InSock { id: 70 });
        let mut passed = TcpStream::from(fds.remove(0));
        passed.write_all(b"from the peer").unwrap();
        let mut bytes = [0u8; 13];
        accepted.read_exact(&mut bytes).unwrap();
        assert_eq!(&bytes, b"from the peer");
        accepted.write_all(b"from the task").unwrap();
        passed.read_exact(&mut bytes).unwrap();
        assert_eq!(&bytes, b"from the task");
        // A task that does not listen: no socket.
        drop(listener);
        let request = Down::InTcp {
            id: 71,
            peer: free_at("127.0.0.2"),
            port,
        };
        opener.send(&request.encode()).unwrap();
        assert_eq!(up_big(&opener).0, Up::InNone { id: 71 });
        // A peer that the island cannot bind: no socket.
        let request = Down::InTcp {
            id: 72,
            peer: "192.0.2.1:40000".parse().unwrap(),
            port,
        };
        opener.send(&request.encode()).unwrap();
        assert_eq!(up_big(&opener).0, Up::InNone { id: 72 });

        // A peer's flow: the first datagram reaches the task from the peer's
        // address, and the task's answer reaches the socket of the flow.
        let peer = free_at("127.0.0.3");
        let request = Down::InUdp {
            id: 73,
            peer,
            port: task_at.port(),
            data: b"knock".to_vec(),
        };
        opener.send(&request.encode()).unwrap();
        assert_eq!(task.recv_from(&mut buf).unwrap(), (5, peer));
        let (record, mut fds) = up_big(&opener);
        assert_eq!(record, Up::InSock { id: 73 });
        let flow = Socket::from(fds.remove(0));
        task.send_to(b"who", peer).unwrap();
        assert_eq!(datagram(&flow), b"who");
        // One datagram for the task, of a flow whose socket the gate holds
        // no more.
        let say = Down::Say {
            from: peer,
            to: task_at,
            data: b"late".to_vec(),
        };
        opener.send(&say.encode()).unwrap();
        assert_eq!(task.recv_from(&mut buf).unwrap(), (4, peer));

        assert!(child.try_wait().unwrap().is_none());
        drop(opener);
        let status = child.wait().unwrap();
        assert_eq!(status.code(), Some(0), "{status}");
    }

    /// Without an island the socket of a new flow shares the address of the
    /// listener, and takes each datagram to it from its `bind` to its
    /// `connect`. In the island the kernel gives it one in a shorter time.
    #[test]
    fn a_datagram_that_the_socket_of_another_flow_took_starts_its_own_flow() {
        let (opener, gate_end) = Chan::pair().unwrap();
        let udp = Socket::new(Domain::IPV4, Type::DGRAM, None).unwrap();
        udp.set_reuse_address(true).unwrap();
        sys::set_int(udp.as_fd(), sys::SOL_IP, sys::IP_RECVORIGDSTADDR, 1).unwrap();
        udp.bind(&"127.0.0.1:0".parse::<SocketAddr>().unwrap().into())
            .unwrap();
        let udp_at = udp.local_addr().unwrap().as_socket().unwrap();
        let mut gate = Gate::new(gate_end);
        gate.dns_port = 1;
        gate.transparent = false;
        let gate = Arc::new(gate);
        thread::spawn(move || {
            gate.serve(Listeners {
                tcp: vec![],
                udp: vec![udp],
            })
        });
        // Four threads send at one time, each from 40 sockets: the buffer of
        // the listener holds 160 short datagrams.
        let senders: Vec<_> = (0..4)
            .map(|_| {
                thread::spawn(move || {
                    let tasks: Vec<UdpSocket> = (0..40)
                        .map(|_| UdpSocket::bind("127.0.0.1:0").unwrap())
                        .collect();
                    for task in &tasks {
                        task.send_to(b"first", udp_at).unwrap();
                    }
                    tasks
                })
            })
            .collect();
        let tasks: Vec<UdpSocket> = senders
            .into_iter()
            .flat_map(|sender| sender.join().unwrap())
            .collect();
        let mut sources = std::collections::HashSet::new();
        let mut held = Vec::new();
        while sources.len() < tasks.len() {
            socket2::SockRef::from(&opener)
                .set_read_timeout(Some(Duration::from_secs(5)))
                .unwrap();
            let mut buf = Vec::new();
            let Ok(Some((len, fds))) = opener.recv_big(&mut buf) else {
                break;
            };
            if let Ok(Up::Flow { from, data, .. }) = Up::decode(&buf[..len]) {
                assert_eq!(data, b"first");
                sources.insert(from);
                // No socket of a flow holds a datagram of another source.
                let socket = Socket::from(fds.into_iter().next().unwrap());
                let mut one = [0u8; 8];
                assert_eq!(
                    sys::recv_from_now(socket.as_fd(), &mut one).unwrap(),
                    None,
                    "the socket of {from}"
                );
                held.push(socket);
            }
        }
        assert_eq!(sources.len(), tasks.len(), "flows of 160 sources");
    }

    #[test]
    fn a_refused_flow_asks_again_after_a_time_and_the_flows_have_a_bound() {
        let (opener, gate_end) = Chan::pair().unwrap();
        let mut gate = Gate::new(gate_end);
        gate.transparent = false;
        gate.most = 2;
        let pair = |port: u16| -> (SocketAddr, SocketAddr) {
            (
                SocketAddr::from(([127, 0, 0, 1], port)),
                free_at("127.0.0.1"),
            )
        };
        let now = Instant::now();
        let ((from, to), other) = (pair(1001), pair(1002));
        {
            let mut flows = lock(&gate.flows);
            flows.by_pair.insert(
                (from, to),
                Flow {
                    id: 1,
                    since: now,
                    refused: Some(now),
                },
            );
            flows.by_id.insert(1, (from, to));
            flows.by_pair.insert(
                other,
                Flow {
                    id: 2,
                    since: now,
                    refused: None,
                },
            );
            flows.by_id.insert(2, other);
        }
        // The sweep keeps a flow that lives, and a refusal that is young.
        gate.sweep(now + REFUSED_FOR - Duration::from_secs(1));
        assert_eq!(lock(&gate.flows).by_pair.len(), 2);
        gate.sweep(now + REFUSED_FOR);
        let flows = lock(&gate.flows);
        assert_eq!(
            (
                flows.by_pair.len(),
                flows.by_id.len(),
                flows.by_id.contains_key(&2)
            ),
            (1, 1, true)
        );
        drop(flows);
        // At the bound, a new flow is a datagram lost.
        let third = pair(1003);
        gate.flow(third.0, third.1, b"x");
        let fourth = pair(1004);
        gate.flow(fourth.0, fourth.1, b"y");
        assert_eq!(lock(&gate.flows).by_pair.len(), 2);
        assert!(matches!(up_big(&opener).0, Up::Flow { data, .. } if data == b"x"));
        assert!(silent(&opener));
    }

    /// Passes each record between a gate and an opener. The gate of a test
    /// binds an address of loopback for the far end of a flow, which no
    /// allowance reaches. The opener reads the address of the host there.
    /// An end of the opener is an end of the gate's records.
    fn between(gate: Chan, opener: Chan) {
        let (gate, opener) = (Arc::new(gate), Arc::new(opener));
        let (up, down) = (Arc::clone(&opener), Arc::clone(&gate));
        thread::spawn(move || {
            let mut buf = Vec::new();
            while let Ok(Some((len, fds))) = gate.recv_big(&mut buf) {
                let mut record = Up::decode(&buf[..len]).unwrap();
                if let Up::Flow { to, .. } = &mut record {
                    to.set_ip(crate::decide::HOST_V4.into());
                }
                let fds: Vec<_> = fds.iter().map(|fd| fd.as_fd()).collect();
                up.send_with(&record.encode(), &fds).unwrap();
            }
        });
        thread::spawn(move || {
            let mut buf = Vec::new();
            while let Ok(Some((len, _))) = opener.recv_big(&mut buf) {
                down.send(&buf[..len]).unwrap();
            }
            let _ = socket2::SockRef::from(&*down).shutdown(std::net::Shutdown::Both);
        });
    }

    #[test]
    fn a_flow_that_the_opener_loses_leaves_the_gate() {
        let far = UdpSocket::bind("127.0.0.1:0").unwrap();
        far.set_read_timeout(Some(Duration::from_secs(20))).unwrap();
        let port = far.local_addr().unwrap().port();
        let set = format!("out udp to host:{port}");
        let (mut bench, release) = crate::opener::tests::bench_stalled(&set, "lost-flows", vec![]);
        let (opener, gate_end) = Chan::pair().unwrap();
        between(opener, bench.gate.take().unwrap());
        const LOST: usize = 64;
        let most = crate::opener::MAX_EVENTS + LOST;
        let mut gate = Gate::new(gate_end);
        gate.transparent = false;
        gate.most = most;
        let gate = Arc::new(gate);
        let me = Arc::clone(&gate);
        thread::spawn(move || {
            me.serve(Listeners {
                tcp: vec![],
                udp: vec![],
            })
        });
        let pairs = || {
            let flows = lock(&gate.flows);
            assert_eq!(flows.by_pair.len(), flows.by_id.len());
            flows.by_pair.len()
        };
        let task = |port: usize| SocketAddr::from(([127, 0, 0, 1], port as u16));
        // The task floods. No allowance names the port of these flows, so
        // the opener refuses each one that it does not lose.
        let refused = free_at("127.0.0.2");
        for at in 0..most {
            gate.flow(task(10_000 + at), refused, b"flood");
        }
        assert_eq!(pairs(), most);
        // At the bound, no new flow starts.
        let to = SocketAddr::from(([127, 0, 0, 2], port));
        gate.flow(task(9000), to, b"early");
        assert_eq!(pairs(), most);
        // The reader of the opener writes this fact itself, so it has read
        // each record before.
        let packet = crate::wire::Packet::Other;
        let addr = "192.0.2.1".parse().unwrap();
        gate.send(Up::Refused { addr, packet }).unwrap();
        bench.facts("refuse");
        // The opener acts on what its queue held. Each other pair leaves the
        // gate, and a new flow opens in the place of one.
        release();
        let no_word = || {
            let flows = lock(&gate.flows);
            let waits = |flow: &&Flow| flow.refused.is_none();
            flows.by_pair.values().filter(waits).count()
        };
        let until = Instant::now() + Duration::from_secs(10);
        while no_word() > 0 && Instant::now() < until {
            thread::sleep(Duration::from_millis(10));
        }
        assert_eq!(no_word(), 0, "pairs stay with no flow behind them");
        assert!(pairs() <= most - LOST);
        gate.flow(task(9000), to, b"late");
        let mut buf = [0u8; 8];
        let len = far.recv(&mut buf).expect("no new flow opens");
        assert_eq!(&buf[..len], b"late");
        // The refused pairs follow after their time, and the flow lives.
        gate.sweep(Instant::now() + REFUSED_FOR);
        assert_eq!(pairs(), 1);
        assert_eq!(bench.facts("open").pop().unwrap()["ev"], "open");
    }

    #[test]
    fn a_pair_with_no_word_of_the_opener_leaves_the_gate_after_a_time() {
        // The opener reads each record and says nothing: its word is lost.
        let (opener, gate_end) = Chan::pair().unwrap();
        let mut gate = Gate::new(gate_end);
        gate.transparent = false;
        let from = SocketAddr::from(([127, 0, 0, 1], 1001));
        let to = free_at("127.0.0.1");
        gate.flow(from, to, b"one");
        let (Up::Flow { id: first, .. }, _) = up_big(&opener) else {
            panic!("no flow");
        };
        // A task that sends on keeps no pair at the gate.
        gate.flow(from, to, b"two");
        assert!(matches!(up_big(&opener).0, Up::Datagram { id, .. } if id == first));
        let now = Instant::now();
        gate.sweep(now + PAIR_AGE - Duration::from_secs(1));
        assert_eq!(lock(&gate.flows).by_pair.len(), 1);
        gate.sweep(now + PAIR_AGE);
        {
            let flows = lock(&gate.flows);
            assert_eq!((flows.by_pair.len(), flows.by_id.len()), (0, 0));
        }
        // The next datagram of the pair asks the opener again.
        gate.flow(from, to, b"three");
        assert!(matches!(up_big(&opener).0, Up::Flow { id, .. } if id != first));
    }
}
