//! The two ends of a bridge: the endpoint of iroh, the one link to the peer,
//! the deliveries of the socket of --serve and the streams of the peer.

use std::{
    io,
    net::{IpAddr, SocketAddr},
    os::unix::fs::{FileTypeExt, PermissionsExt},
    path::{Path, PathBuf},
    sync::{Arc, Mutex},
    time::{Duration, Instant},
};

use iroh::{
    Endpoint, EndpointAddr, PublicKey, RelayMode, RelayUrl, SecretKey, TransportAddr,
    address_lookup::{AddrFilter, PkarrPublisher, PkarrResolver},
    dns::{DnsResolver, FallbackMode},
    endpoint::{
        Connection, PortmapperConfig, QuicTransportConfig, RecvStream, SendStream, presets,
    },
};
use tokio::{sync::watch, task::JoinSet};

use crate::{Error, connect, log, seqpacket::Socket, udp};

const ALPN: &[u8] = b"sealab-bridge/0";
/// A peer that died sends no close: its link ends after this long with nothing
/// from it. Until then, each new stream goes into the dead link.
const IDLE_TIMEOUT: Duration = Duration::from_secs(5);
/// Well below IDLE_TIMEOUT, so that a quiet link stays up.
const KEEP_ALIVE: Duration = Duration::from_secs(1);
const DIAL_TIMEOUT: Duration = Duration::from_secs(10);
/// The wait before the next dial: BACKOFF_MIN at first, twice as long after
/// each dial, at most BACKOFF_MAX, and BACKOFF_MIN again after a link that
/// stayed up for BACKOFF_MAX. The help states these numbers.
const BACKOFF_MIN: Duration = Duration::from_secs(1);
const BACKOFF_MAX: Duration = Duration::from_secs(30);
/// The streams that the peer may hold open at once, which are the connections
/// of --serve of one direction at once. The link carries at least 256. noq
/// counts up to 1/8 of this limit as open after those streams have ended, so
/// the limit is above 256 by that part: with a limit of 256, a connection waits
/// with no answer while fewer than 256 are open.
pub(crate) const MAX_CALLS: u32 = 293;
const _: () = assert!(MAX_CALLS - MAX_CALLS / 8 >= 256);
/// The least time between two lines of the log for refused keys.
const REFUSED_EVERY: Duration = Duration::from_secs(60);
/// The mode that the Linker demands of the socket of a served name.
const SOCKET_MODE: u32 = 0o666;

/// How the bridge reaches its peer, and what it tells others on the way.
#[derive(Debug, Clone, PartialEq)]
pub struct Net {
    pub addr: IpAddr,
    pub port: u16,
    pub peer_addr: Option<SocketAddr>,
    pub relay: Option<RelayUrl>,
    /// The URL of the lookup service, a relay of pkarr.
    pub lookup: Option<String>,
}

impl Net {
    /// Whether the bridge sends to its peer alone: it names no relay and no
    /// lookup service. It then owns its UDP socket (`udp.rs`), and else iroh
    /// does, which finds a direct path beside a relay.
    fn alone(&self) -> bool {
        self.relay.is_none() && self.lookup.is_none()
    }

    /// Where to dial the peer, or None for a bridge that only accepts.
    /// Without --lookup, iroh sends the first packet of a dial to these
    /// addresses alone.
    pub fn dial_addr(&self, peer: PublicKey) -> Option<EndpointAddr> {
        let direct = self.peer_addr.map(|addr| match self.alone() {
            true => TransportAddr::Custom(udp::addr(addr)),
            false => TransportAddr::Ip(addr),
        });
        let relay = self.relay.clone().map(TransportAddr::Relay);
        let addr = EndpointAddr::from_parts(peer, direct.into_iter().chain(relay));
        (self.lookup.is_some() || !addr.addrs.is_empty()).then_some(addr)
    }

    /// The endpoint of iroh, and its UDP port. The builder starts with no
    /// relay and no lookup service; the options add them.
    async fn bind(&self, key: SecretKey) -> Result<(Endpoint, u16), Error> {
        let local = SocketAddr::new(self.addr, self.port);
        let mut builder = Endpoint::builder(presets::Minimal)
            .portmapper_config(PortmapperConfig::Disabled)
            .clear_ip_transports();
        let mut port = None;
        if self.alone() {
            let udp =
                udp::Udp::bind(local).map_err(|e| format!("bind the UDP address {local}: {e}"))?;
            port = Some(udp.port()?);
            builder = builder.add_custom_transport(Arc::new(udp));
        } else {
            // iroh's default resolver asks public resolvers when the DNS of
            // the task fails. This one asks the DNS of the task alone.
            let dns = DnsResolver::builder()
                .with_system_defaults()
                .with_fallback_mode(FallbackMode::Never)
                .build();
            builder = builder.bind_addr(local)?.dns_resolver(dns);
        }
        if let Some(url) = &self.relay {
            builder = builder.relay_mode(RelayMode::custom([url.clone()]));
        }
        if let Some(url) = &self.lookup {
            // The publisher's default filter keeps the URL of the relay
            // alone, and --lookup then publishes no address of the socket.
            builder = builder
                .address_lookup(
                    PkarrPublisher::builder(url.parse()?).addr_filter(AddrFilter::unfiltered()),
                )
                .address_lookup(PkarrResolver::builder(url.parse()?));
        }
        // The bridge uses bidirectional streams alone, so the peer gets no
        // other way to send.
        let transport = QuicTransportConfig::builder()
            .max_idle_timeout(Some(IDLE_TIMEOUT.try_into()?))
            .keep_alive_interval(KEEP_ALIVE)
            .default_path_max_idle_timeout(IDLE_TIMEOUT)
            .default_path_keep_alive_interval(KEEP_ALIVE)
            .max_concurrent_bidi_streams(MAX_CALLS.into())
            .max_concurrent_uni_streams(0u32.into())
            .datagram_receive_buffer_size(None)
            .build();
        let endpoint = builder
            .transport_config(transport)
            .secret_key(key)
            .alpns(vec![ALPN.to_vec()])
            .bind()
            .await?;
        let port = port.or(endpoint.bound_sockets().first().map(SocketAddr::port));
        Ok((endpoint, port.ok_or("the endpoint has no UDP socket")?))
    }
}

pub struct Config {
    pub key: SecretKey,
    pub peer: PublicKey,
    pub serve: Option<PathBuf>,
    pub connect: Option<PathBuf>,
    pub net: Net,
}

/// The open connections of the peer, the newest last. The link is the newest:
/// a stream to the peer opens on it. Two ends that dial each other hold two
/// connections, and either can end alone. Keep the older ones: with the
/// newest alone, its end leaves no link while an older connection is open,
/// and the dial loop, which serves that connection, dials no other.
struct Links {
    open: Vec<Connection>,
    /// Why no link is up, for the answer to a caller.
    down: String,
}

/// The lines of the log for the keys that the bridge refuses. Whoever reaches
/// the UDP port makes keys at will: a line for each refusal fills the log,
/// and a record for each key fills the memory. So this holds one time and one
/// count for all keys.
#[derive(Default)]
pub struct Refused {
    said: Option<Instant>,
    unsaid: u64,
}

impl Refused {
    /// The line for a connection of the key at the time `now`, or none
    /// within REFUSED_EVERY of the last line.
    pub fn line(&mut self, key: PublicKey, now: Instant) -> Option<String> {
        if self
            .said
            .is_some_and(|said| now.duration_since(said) < REFUSED_EVERY)
        {
            self.unsaid += 1;
            return None;
        }
        self.said = Some(now);
        Some(match std::mem::take(&mut self.unsaid) {
            0 => format!("refused the key {key}"),
            unsaid => format!("refused the key {key}, and {unsaid} more since the last such line"),
        })
    }
}

struct Shared {
    peer: PublicKey,
    connect: Option<PathBuf>,
    refused_wait: Duration,
    links: watch::Sender<Links>,
    refused: Mutex<Refused>,
    /// The last line of a failure that repeats with each dial or each stream.
    /// A line that equals it is not logged again, so that neither an outage
    /// nor the peer fills the log.
    said: Mutex<String>,
}

pub struct Bridge {
    pub endpoint: Endpoint,
    /// The UDP port.
    #[cfg(test)]
    pub port: u16,
    #[cfg(test)]
    shared: Arc<Shared>,
    tasks: JoinSet<()>,
}

impl Bridge {
    pub async fn start(config: Config) -> Result<Bridge, Error> {
        Bridge::start_with(config, connect::REFUSED_WAIT).await
    }

    /// `start`, with the longest wait after a refusal of a delivery. A test
    /// gives a wait that does not end while the test runs.
    pub async fn start_with(config: Config, refused_wait: Duration) -> Result<Bridge, Error> {
        // The socket is made first: a start that cannot listen sends nothing.
        let server = config.serve.as_deref().map(serve).transpose()?;
        let (endpoint, _port) = config.net.bind(config.key).await?;
        let shared = Arc::new(Shared {
            peer: config.peer,
            connect: config.connect,
            refused_wait,
            links: watch::Sender::new(Links {
                open: Vec::new(),
                down: "the peer has not connected".into(),
            }),
            refused: Mutex::default(),
            said: Mutex::default(),
        });
        let mut tasks = JoinSet::new();
        tasks.spawn(shared.clone().accept(endpoint.clone()));
        if let Some(addr) = config.net.dial_addr(config.peer) {
            tasks.spawn(shared.clone().dial(endpoint.clone(), addr));
        }
        if let Some(server) = server {
            tasks.spawn(shared.clone().serve_deliveries(server));
        }
        Ok(Bridge {
            endpoint,
            #[cfg(test)]
            port: _port,
            #[cfg(test)]
            shared,
            tasks,
        })
    }

    /// Returns when a link is up.
    #[cfg(test)]
    pub async fn up(&self) {
        let mut links = self.shared.links.subscribe();
        let _ = links.wait_for(|l| !l.open.is_empty()).await;
    }

    pub async fn close(mut self) {
        self.tasks.shutdown().await;
        self.endpoint.close().await;
    }
}

impl Shared {
    /// Logs a line of a failure, unless it was the last such line.
    fn say(&self, line: String) {
        let mut said = self.said.lock().unwrap_or_else(|e| e.into_inner());
        if *said != line {
            log!("{line}");
            *said = line;
        }
    }

    /// Admits the connections of the one peer. A connection of another key is
    /// closed before a stream of it is accepted, so no byte of it is read and
    /// no socket is touched.
    async fn accept(self: Arc<Self>, endpoint: Endpoint) {
        while let Some(incoming) = endpoint.accept().await {
            let shared = self.clone();
            tokio::spawn(async move {
                // A handshake that fails proves no key: it is not logged, so
                // that a stranger writes nothing to the log.
                let Ok(conn) = incoming.await else { return };
                let caller = conn.remote_id();
                if caller != shared.peer {
                    let line = shared
                        .refused
                        .lock()
                        .unwrap_or_else(|e| e.into_inner())
                        .line(caller, Instant::now());
                    if let Some(line) = line {
                        log!("{line}");
                    }
                    conn.close(1u32.into(), b"not the peer");
                    return;
                }
                shared.serve_link(conn).await;
            });
        }
    }

    /// Keeps a link up while no other is: dials, serves the link, and waits
    /// before the next dial.
    async fn dial(self: Arc<Self>, endpoint: Endpoint, addr: EndpointAddr) {
        let mut links = self.links.subscribe();
        let mut wait = BACKOFF_MIN;
        loop {
            if links.wait_for(|l| l.open.is_empty()).await.is_err() {
                return;
            }
            let start = Instant::now();
            // connect dials the key of addr, and the handshake proves it.
            let dialled = match tokio::time::timeout(
                DIAL_TIMEOUT,
                endpoint.connect(addr.clone(), ALPN),
            )
            .await
            {
                Ok(Ok(conn)) => Ok(conn),
                Ok(Err(e)) => Err(format!("the dial failed: {e}")),
                Err(_) => Err(format!("the dial got no answer in {DIAL_TIMEOUT:?}")),
            };
            match dialled {
                Ok(conn) => self.clone().serve_link(conn).await,
                Err(reason) => {
                    self.say(format!("link down: {reason}"));
                    self.links.send_if_modified(|l| {
                        let down = l.open.is_empty();
                        if down {
                            l.down = reason;
                        }
                        down
                    });
                }
            }
            if start.elapsed() >= BACKOFF_MAX {
                wait = BACKOFF_MIN;
            }
            tokio::time::sleep(wait).await;
            wait = (wait * 2).min(BACKOFF_MAX);
        }
    }

    /// Makes a proven connection of the peer the link, and takes each of its
    /// streams until the connection ends.
    async fn serve_link(self: Arc<Self>, conn: Connection) {
        // The link takes deliveries before the log says that it is up, so a
        // delivery that follows the line finds the link.
        self.links.send_modify(|l| l.open.push(conn.clone()));
        log!("link up: {}", path(&conn));
        let reason = loop {
            match conn.accept_bi().await {
                Ok((send, recv)) => drop(tokio::spawn(self.clone().inbound(send, recv))),
                Err(e) => break e.to_string(),
            }
        };
        *self.said.lock().unwrap_or_else(|e| e.into_inner()) = String::new();
        log!("link down: {reason}");
        // The other connections stay: the peer that starts again connects
        // before its old connection has ended here.
        self.links.send_modify(|l| {
            l.open.retain(|c| c.stable_id() != conn.stable_id());
            l.down = reason;
        });
    }

    /// One stream of the peer: a connection of connect/v1, which the Linker at
    /// --connect gets as an ask. A stream that does not start with the byte
    /// CONNECT is reset, and reaches no socket.
    async fn inbound(self: Arc<Self>, mut send: SendStream, mut recv: RecvStream) {
        let mut first = [0];
        let read = match recv.read(&mut first).await {
            Ok(read) => read.unwrap_or(0),
            Err(_) => return drop(send.reset(1u32.into())),
        };
        if first[..read] == [connect::CONNECT] {
            return connect::lend(self.connect.as_deref(), send, recv).await;
        }
        self.say(format!(
            "refused a stream of the peer that does not start with the byte {}: the peer runs a \
             sealab-bridge of another version",
            connect::CONNECT
        ));
        let _ = send.reset(2u32.into());
        let _ = recv.stop(2u32.into());
    }

    /// Takes the deliveries of the socket of --serve.
    async fn serve_deliveries(self: Arc<Self>, server: Socket) {
        loop {
            match server.accept().await {
                Ok(delivery) => {
                    let shared = self.clone();
                    tokio::spawn(async move {
                        if let Err(line) =
                            connect::deliver(delivery, shared.open(), shared.refused_wait).await
                        {
                            shared.say(line);
                        }
                    });
                }
                Err(e) => {
                    self.say(format!("accept on the socket of --serve: {e}"));
                    tokio::time::sleep(Duration::from_secs(1)).await;
                }
            }
        }
    }

    /// A new stream of the link, or why there is none. It waits for no dial:
    /// with no link the caller gets its answer at once.
    async fn open(&self) -> Result<(SendStream, RecvStream), String> {
        let (open, down) = {
            let links = self.links.borrow();
            (links.open.clone(), links.down.clone())
        };
        // A connection that has ended gives no stream, and it is in the list
        // until serve_link has seen its end: the next older one is then the link.
        let mut stream = Err(down);
        for conn in open.iter().rev() {
            stream = conn
                .open_bi()
                .await
                .map_err(|e| format!("the link gave no stream: {e}"));
            if stream.is_ok() {
                break;
            }
        }
        stream
    }
}

/// The selected path of a connection, direct or relay.
fn path(conn: &Connection) -> String {
    let paths = conn.paths();
    let Some(path) = paths
        .iter()
        .find(|p| p.is_selected())
        .or(paths.iter().next())
    else {
        return "no path".into();
    };
    match path.remote_addr() {
        TransportAddr::Ip(addr) => format!("direct {addr}"),
        TransportAddr::Relay(url) => format!("relay {url}"),
        TransportAddr::Custom(addr) => match udp::socket_addr(addr) {
            Some(addr) => format!("direct {addr}"),
            None => format!("{addr:?}"),
        },
        other => format!("{other:?}"),
    }
}

/// Binds the socket of --serve under another name and renames it into place,
/// so that no Linker meets it before it has its mode.
fn serve(path: &Path) -> Result<Socket, Error> {
    let name = path.display();
    match std::fs::symlink_metadata(path) {
        Ok(m) if !m.file_type().is_socket() => {
            return Err(format!("{name} exists and is no socket").into());
        }
        _ => {}
    }
    let file = path.file_name().ok_or(format!("{name} has no file name"))?;
    let pending = path.with_file_name(format!(".{}.pending", file.to_string_lossy()));
    let made = (|| -> io::Result<Socket> {
        let _ = std::fs::remove_file(&pending);
        let listener = Socket::listen(&pending)?;
        std::fs::set_permissions(&pending, std::fs::Permissions::from_mode(SOCKET_MODE))?;
        std::fs::rename(&pending, path)?;
        Ok(listener)
    })();
    made.map_err(|e| format!("listen on {name}: {e}").into())
}
