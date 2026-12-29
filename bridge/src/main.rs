//! sealab-bridge joins a unix socket of one host to a unix socket of another,
//! over iroh, for one peer.

mod bridge;
mod connect;
#[cfg(test)]
mod connect_tests;
mod key;
mod seqpacket;
#[cfg(test)]
mod tests;
mod udp;

use std::{
    net::{IpAddr, Ipv4Addr, SocketAddr},
    path::PathBuf,
};

use iroh::{PublicKey, RelayUrl, address_lookup::N0_DNS_PKARR_RELAY_PROD};
use tokio::signal::unix::{SignalKind, signal};

use bridge::{Bridge, Config, Net};

pub type Error = Box<dyn std::error::Error + Send + Sync>;

/// The text with a space for each control character. A text of the peer, such
/// as the reason of its close, goes through this before it goes to the log or
/// to a caller.
pub fn plain(text: &str) -> String {
    text.chars()
        .map(|c| if c.is_control() { ' ' } else { c })
        .collect()
}

/// One line of the log. The text can hold a text of the peer, and a line feed
/// in it must start no line of its own.
pub fn line(text: &str) -> String {
    format!("sealab-bridge: {}", plain(text))
}

#[macro_export]
macro_rules! log {
    ($($t:tt)*) => { eprintln!("{}", $crate::line(&format!($($t)*))) };
}

const USAGE: &str = "usage: sealab-bridge key --key FILE
       sealab-bridge --key FILE --peer KEY [--listen SOCKET] [--serve SOCKET]
                     [--connect SOCKET] [--port PORT] [--addr IP]
                     [--peer-addr IP:PORT] [--relay URL] [--lookup]

sealab-bridge key prints the public key of FILE, and makes FILE if it is missing.

  --key FILE           the secret key, made at the first start with mode 0600;
                       a file that the group or others can use is refused
  --peer KEY           the one public key that is admitted and dialled; required
  --listen SOCKET      listen on the unix socket SOCKET, with mode 0666, and copy
                       each connection to a new stream to the peer
  --serve SOCKET       take the deliveries of sealab.olix0r.net/connect/v1 on
                       the socket SOCKET, of the type SOCK_SEQPACKET with mode
                       0666, and carry each connection to the peer
  --connect SOCKET     copy each stream of the peer to a new connection of the
                       unix socket SOCKET; for a connection of the --serve of
                       the peer, ask the Linker at SOCKET for it
  --port PORT          the local UDP port (default: one that the system picks)
  --addr IP            the local address of the UDP socket (default 0.0.0.0)
  --peer-addr IP:PORT  where the peer accepts; with it the bridge dials
  --relay URL          use the relay URL, which the peer names too; with it the
                       bridge dials, and the relay learns both keys and addresses
  --lookup             publish the key, the relay and the own addresses to n0's
                       lookup service, and ask it for the peer's; with it the
                       bridge dials

At least one of --listen, --serve and --connect is required. One link carries
all, and at least 256 calls of --listen or connections of --serve at once in
each direction: one above the limit of the link waits until enough others end,
or, for --serve, until the Linker ends the delivery.
With neither --relay nor --lookup the bridge uses no relay, no lookup service,
no port mapping and no DNS: it tells no address of its host, and it sends UDP
to --peer-addr and to an address that a datagram came from, and to nothing else.
With --relay or --lookup it tells the peer the addresses of its UDP socket,
which with the default --addr are the addresses of the interfaces of the host:
it sends UDP to --peer-addr, to the addresses that the peer names, and, before
it closes the connection of another key, to addresses that this key names.
It resolves names with the DNS of its task alone.
A link ends after 5 s with nothing from the peer; a keep-alive goes each 1 s.
A bridge that dials waits 1 s after a link ends or a dial fails and dials again.
It doubles the wait each time, to at most 30 s, until a link stays up for 30 s.
With no link, a caller of --listen gets HTTP 503 with a sealab error,
unavailable, and a delivery of --serve gets the refusal unavailable.";

/// What the command line asks for.
#[derive(Debug)]
pub enum Command {
    Help,
    Key {
        key: PathBuf,
    },
    Run {
        key: PathBuf,
        peer: PublicKey,
        listen: Option<PathBuf>,
        serve: Option<PathBuf>,
        connect: Option<PathBuf>,
        net: Net,
    },
}

pub fn parse(args: impl IntoIterator<Item = String>) -> Result<Command, Error> {
    let mut it = args.into_iter().peekable();
    let only_key = it.next_if(|a| a == "key").is_some();
    let (mut key, mut peer, mut listen, mut serve, mut connect) = (None, None, None, None, None);
    let mut net = Net {
        addr: IpAddr::V4(Ipv4Addr::UNSPECIFIED),
        port: 0,
        peer_addr: None,
        relay: None,
        lookup: None,
    };
    while let Some(flag) = it.next() {
        let mut value = || it.next().ok_or(format!("{flag} takes a value"));
        let bad = |e: &dyn std::fmt::Display| format!("{flag}: {e}");
        match flag.as_str() {
            "-h" | "--help" => return Ok(Command::Help),
            "--key" => key = Some(PathBuf::from(value()?)),
            _ if only_key => return Err(format!("unknown argument {flag} of key").into()),
            "--peer" => peer = Some(value()?.parse::<PublicKey>().map_err(|e| bad(&e))?),
            "--listen" => listen = Some(PathBuf::from(value()?)),
            "--serve" => serve = Some(PathBuf::from(value()?)),
            "--connect" => connect = Some(PathBuf::from(value()?)),
            "--port" => net.port = value()?.parse().map_err(|e| bad(&e))?,
            "--addr" => net.addr = value()?.parse().map_err(|e| bad(&e))?,
            "--peer-addr" => {
                net.peer_addr = Some(value()?.parse::<SocketAddr>().map_err(|e| bad(&e))?)
            }
            "--relay" => net.relay = Some(value()?.parse::<RelayUrl>().map_err(|e| bad(&e))?),
            "--lookup" => net.lookup = Some(N0_DNS_PKARR_RELAY_PROD.into()),
            _ => return Err(format!("unknown argument {flag}").into()),
        }
    }
    let key = key.ok_or("--key FILE is required")?;
    if only_key {
        return Ok(Command::Key { key });
    }
    let peer = peer.ok_or("--peer KEY is required")?;
    if listen.is_none() && serve.is_none() && connect.is_none() {
        return Err("at least one of --listen, --serve and --connect is required".into());
    }
    if net
        .peer_addr
        .is_some_and(|p| p.is_ipv4() != net.addr.is_ipv4())
    {
        return Err("--peer-addr and --addr are not both IPv4 or both IPv6".into());
    }
    Ok(Command::Run {
        key,
        peer,
        listen,
        serve,
        connect,
        net,
    })
}

async fn run() -> Result<(), Error> {
    let command = parse(std::env::args().skip(1)).unwrap_or_else(|e| {
        log!("{e}");
        eprintln!("{USAGE}");
        std::process::exit(1)
    });
    match command {
        Command::Help => println!("{USAGE}"),
        Command::Key { key } => println!("{}", key::load(&key)?.public()),
        Command::Run {
            key,
            peer,
            listen,
            serve,
            connect,
            net,
        } => {
            let key = key::load(&key)?;
            log!("the public key is {}", key.public());
            let bridge = Bridge::start(Config {
                key,
                peer,
                listen,
                serve,
                connect,
                net,
            })
            .await?;
            let mut term = signal(SignalKind::terminate())?;
            tokio::select! {
                _ = term.recv() => {}
                _ = tokio::signal::ctrl_c() => {}
            }
            // The close tells the peer, which else waits for the idle timeout.
            bridge.close().await;
        }
    }
    Ok(())
}

#[tokio::main]
async fn main() {
    if let Err(e) = run().await {
        log!("{e}");
        std::process::exit(1);
    }
}
