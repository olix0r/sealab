//! Two ends in one process, over the loopback, with unix sockets.

use std::{
    net::{IpAddr, Ipv4Addr, SocketAddr},
    os::unix::fs::PermissionsExt,
    path::{Path, PathBuf},
    sync::{
        Arc,
        atomic::{AtomicUsize, Ordering},
    },
    time::{Duration, Instant},
};

use iroh::{Endpoint, EndpointAddr, SecretKey, TransportAddr, endpoint::presets};
use tokio::{
    io::{AsyncReadExt, AsyncWriteExt},
    net::{TcpListener, TcpStream, UdpSocket, UnixListener, UnixStream},
};

use crate::{
    Command,
    bridge::{Bridge, Config, Net, Refused},
    connect_tests::{CALLER, connect_message, delivery, head, message, refusal, string, switch},
    key, parse, udp,
};

pub(crate) const LOOPBACK: IpAddr = IpAddr::V4(Ipv4Addr::LOCALHOST);
/// The bytes of a streamed answer, after the request that it repeats.
const ANSWER: usize = 8 << 20;

/// A new empty directory, with a short path: the path of a unix socket holds
/// at most 107 bytes.
pub(crate) fn dir() -> PathBuf {
    static N: AtomicUsize = AtomicUsize::new(0);
    let n = N.fetch_add(1, Ordering::Relaxed);
    let dir = std::env::temp_dir().join(format!("sealab-bridge-{}-{n}", std::process::id()));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir(&dir).unwrap();
    dir
}

pub(crate) fn net(port: u16, peer_addr: Option<SocketAddr>) -> Net {
    Net {
        addr: LOOPBACK,
        port,
        peer_addr,
        relay: None,
        lookup: None,
    }
}

/// The byte at place i of the answer of a server with the mark.
fn pattern(mark: u8, i: usize) -> u8 {
    mark ^ (i as u8) ^ ((i >> 11) as u8)
}

/// The Linker of a lending host, on a unix socket, that switches each ask. It
/// reads a request to its end, and answers with the request and then ANSWER
/// bytes of its mark's pattern, in pieces. It counts its connections.
fn server(path: &Path, mark: u8) -> Arc<AtomicUsize> {
    let listener = UnixListener::bind(path).unwrap();
    let count = Arc::new(AtomicUsize::new(0));
    let seen = count.clone();
    tokio::spawn(async move {
        loop {
            let (mut conn, _) = listener.accept().await.unwrap();
            seen.fetch_add(1, Ordering::SeqCst);
            tokio::spawn(async move {
                take_ask(&mut conn).await;
                let mut request = Vec::new();
                conn.read_to_end(&mut request).await.unwrap();
                conn.write_all(&request).await.unwrap();
                let body: Vec<u8> = (0..ANSWER).map(|i| pattern(mark, i)).collect();
                for piece in body.chunks(100_000) {
                    conn.write_all(piece).await.unwrap();
                }
            });
        }
    });
    count
}

/// Reads the head of an ask, and switches the connection.
async fn take_ask(conn: &mut UnixStream) {
    head(conn).await;
    switch(conn, "Sealab-Wire: h2c\r\n").await;
}

/// Delivers a connection to the socket of --serve, sends the request on it,
/// ends its direction, and reads the answer to its end. The error is the
/// REFUSE of the delivery, or nothing for a delivery that ends with no answer.
async fn call(socket: &Path, request: &[u8]) -> Result<Vec<u8>, Vec<u8>> {
    let (delivery, client) = delivery(socket, &connect_message(CALLER, "/cider", b"")).await;
    let (mut from, mut to) = client.into_split();
    let send = async {
        if to.write_all(request).await.is_ok() {
            let _ = to.shutdown().await;
        }
    };
    let receive = async {
        let answer = message(&delivery).await;
        if answer.first() != Some(&2) {
            return Err(answer);
        }
        let _ = delivery.send(&[4]).await;
        let mut answer = Vec::new();
        let _ = from.read_to_end(&mut answer).await;
        Ok(answer)
    };
    tokio::join!(send, receive).1
}

/// The REFUSE of a call with no link, up to the reason.
fn no_link(refused: &[u8]) -> bool {
    let mut code = vec![3];
    string(&mut code, b"unavailable");
    let message = refused.strip_prefix(&code[..]).and_then(|m| m.get(2..));
    message.is_some_and(|m| m.starts_with(b"the bridge has no link to its peer: "))
}

/// Calls through the socket, and checks the whole answer of the server with the mark.
async fn check(socket: &Path, request: &[u8], mark: u8) {
    let answer = call(socket, request).await.expect("a refusal");
    assert_eq!(
        answer.len(),
        request.len() + ANSWER,
        "the length of the answer"
    );
    assert!(
        answer.starts_with(request),
        "the answer does not start with its own request"
    );
    let wrong = answer[request.len()..]
        .iter()
        .enumerate()
        .find(|(i, b)| **b != pattern(mark, *i));
    assert_eq!(wrong, None, "a byte of the answer differs");
}

/// One end: it serves DIR/serve.sock, and asks at DIR/server.sock.
async fn end(dir: &Path, key: SecretKey, peer: &SecretKey, net: Net) -> Bridge {
    Bridge::start(Config {
        key,
        peer: peer.public(),
        serve: Some(dir.join("serve.sock")),
        connect: Some(dir.join("server.sock")),
        net,
    })
    .await
    .unwrap()
}

fn port(bridge: &Bridge) -> u16 {
    bridge.port
}

/// Two ends with a link: b accepts, and a dials it.
struct Pair {
    a: Bridge,
    b: Bridge,
    dir_a: PathBuf,
    dir_b: PathBuf,
}

async fn pair() -> Pair {
    let (dir_a, dir_b) = (dir(), dir());
    let (key_a, key_b) = (SecretKey::generate(), SecretKey::generate());
    let b = end(&dir_b, key_b.clone(), &key_a, net(0, None)).await;
    let to_b = SocketAddr::new(LOOPBACK, port(&b));
    let a = end(&dir_a, key_a, &key_b, net(0, Some(to_b))).await;
    tokio::time::timeout(Duration::from_secs(20), async {
        tokio::join!(a.up(), b.up())
    })
    .await
    .expect("no link in 20 s");
    Pair { a, b, dir_a, dir_b }
}

#[tokio::test(flavor = "multi_thread")]
async fn a_call_and_a_streamed_answer_cross_both_ways() {
    let p = pair().await;
    let at_a = server(&p.dir_a.join("server.sock"), 0xa5);
    let at_b = server(&p.dir_b.join("server.sock"), 0x3c);
    let (to_b, to_a) = (p.dir_a.join("serve.sock"), p.dir_b.join("serve.sock"));

    check(&to_b, b"POST /one/Call HTTP/1.1\r\n\r\n{}", 0x3c).await;
    check(&to_a, b"POST /other/Call HTTP/1.1\r\n\r\n{}", 0xa5).await;
    assert_eq!(
        (at_a.load(Ordering::SeqCst), at_b.load(Ordering::SeqCst)),
        (1, 1)
    );

    // Calls at once, both ways: each reads its own stream, whole.
    let big = vec![7u8; 3 << 20];
    tokio::join!(
        check(&to_b, b"first", 0x3c),
        check(&to_a, b"second", 0xa5),
        check(&to_b, &big, 0x3c),
        check(&to_b, b"fourth", 0x3c),
        check(&to_a, &big, 0xa5),
    );
    assert_eq!(
        (at_a.load(Ordering::SeqCst), at_b.load(Ordering::SeqCst)),
        (3, 4)
    );

    let mode = std::fs::metadata(&to_b).unwrap().permissions().mode() & 0o777;
    assert_eq!(mode, 0o666, "the mode of the socket of --serve");
    p.a.close().await;
    p.b.close().await;
}

/// An endpoint of stock iroh with the key. With an address, it tells that
/// address to its peers as its own.
pub(crate) async fn stock(key: SecretKey, external: Option<SocketAddr>) -> Endpoint {
    let mut builder = Endpoint::builder(presets::Minimal)
        .clear_ip_transports()
        .bind_addr(SocketAddr::new(LOOPBACK, 0))
        .unwrap()
        .secret_key(key);
    if let Some(addr) = external {
        builder = builder.external_addr(addr);
    }
    builder.bind().await.unwrap()
}

/// A stock endpoint with a key that no bridge names.
async fn third(external: Option<SocketAddr>) -> Endpoint {
    stock(SecretKey::generate(), external).await
}

/// Where a stock endpoint dials the bridge.
pub(crate) fn addr_of(bridge: &Bridge) -> EndpointAddr {
    let addr = SocketAddr::new(LOOPBACK, port(bridge));
    EndpointAddr::from_parts(bridge.endpoint.id(), [TransportAddr::Ip(addr)])
}

#[tokio::test(flavor = "multi_thread")]
async fn a_third_key_aims_no_datagram_of_a_bridge() {
    let p = pair().await;
    let victim = UdpSocket::bind((LOOPBACK, 0)).await.unwrap();
    let third = third(Some(victim.local_addr().unwrap())).await;
    for _ in 0..40 {
        for bridge in [&p.a, &p.b] {
            if let Ok(conn) = third.connect(addr_of(bridge), b"sealab-bridge/0").await {
                let _ = tokio::time::timeout(Duration::from_secs(10), conn.closed()).await;
            }
        }
    }
    tokio::time::sleep(Duration::from_secs(1)).await;
    let mut from = Vec::new();
    while let Ok((_, addr)) = victim.try_recv_from(&mut [0; 2048]) {
        from.push(addr.port());
    }
    let ports = (port(&p.a), port(&p.b));
    assert!(
        from.is_empty(),
        "{} datagrams reached the address that the third key named, from the ports {from:?}; the bridges have the ports {ports:?}",
        from.len()
    );
    third.close().await;
    p.a.close().await;
    p.b.close().await;
}

/// The Linker of a lending host that switches each ask. It answers a call that
/// starts with `s` at once, and no other call before it holds `calls` such
/// calls at once.
fn holder(path: &Path, calls: usize) {
    let listener = UnixListener::bind(path).unwrap();
    let held = Arc::new(tokio::sync::watch::Sender::new(0));
    tokio::spawn(async move {
        loop {
            let (mut conn, _) = listener.accept().await.unwrap();
            let held = held.clone();
            tokio::spawn(async move {
                take_ask(&mut conn).await;
                if conn.read_u8().await.unwrap() == b's' {
                    conn.write_all(b"short").await.unwrap();
                    return;
                }
                held.send_modify(|n| *n += 1);
                held.subscribe().wait_for(|n| *n >= calls).await.unwrap();
                conn.write_all(b"held").await.unwrap();
            });
        }
    });
}

#[tokio::test(flavor = "multi_thread")]
async fn the_link_carries_256_calls_at_once() {
    const CALLS: usize = 256;
    let p = pair().await;
    holder(&p.dir_b.join("server.sock"), CALLS);
    let to_b = p.dir_a.join("serve.sock");
    let calls = (0..CALLS).map(|_| {
        let to_b = to_b.clone();
        tokio::spawn(async move { call(&to_b, b"x").await })
    });
    let calls: Vec<_> = calls.collect();
    for (i, answer) in calls.into_iter().enumerate() {
        let answer = tokio::time::timeout(Duration::from_secs(20), answer).await;
        let answer = answer
            .unwrap_or_else(|_| panic!("call {i} of {CALLS} at once got no answer in 20 s"))
            .unwrap();
        assert_eq!(answer, Ok(b"held".to_vec()), "call {i}");
    }
    p.a.close().await;
    p.b.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_call_gets_its_answer_while_fewer_than_256_calls_are_open() {
    const CALLS: usize = 256;
    const FIRST: usize = 250;
    let p = pair().await;
    holder(&p.dir_b.join("server.sock"), CALLS);
    let to_b = p.dir_a.join("serve.sock");
    let hold = || {
        let to_b = to_b.clone();
        tokio::spawn(async move { call(&to_b, b"x").await })
    };
    let mut held: Vec<_> = (0..FIRST).map(|_| hold()).collect();
    // Calls that end, one after the other, beside the calls that stay open:
    // the link must not count the ended calls against the open ones.
    for i in 0..100 {
        let answer = tokio::time::timeout(Duration::from_secs(8), call(&to_b, b"s")).await;
        let answer = answer.unwrap_or_else(|_| {
            panic!("short call {i} got no answer in 8 s beside {FIRST} open calls")
        });
        assert_eq!(answer, Ok(b"short".to_vec()), "short call {i}");
    }
    // After them, the link still takes open calls up to 256.
    held.extend((FIRST..CALLS).map(|_| hold()));
    for (i, answer) in held.into_iter().enumerate() {
        let answer = tokio::time::timeout(Duration::from_secs(20), answer).await;
        let answer = answer
            .unwrap_or_else(|_| panic!("call {i} of {CALLS} at once got no answer in 20 s"))
            .unwrap();
        assert_eq!(answer, Ok(b"held".to_vec()), "call {i}");
    }
    p.a.close().await;
    p.b.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_stream_of_the_peer_that_starts_with_no_byte_1_is_reset() {
    let dir_b = dir();
    let (key_a, key_b) = (SecretKey::generate(), SecretKey::generate());
    let b = end(&dir_b, key_b, &key_a, net(0, None)).await;
    let at_b = server(&dir_b.join("server.sock"), 0x3c);
    let a = stock(key_a, None).await;
    let link = a.connect(addr_of(&b), b"sealab-bridge/0").await.unwrap();
    // A request of HTTP, another byte, and a stream that ends with no byte.
    for bytes in [&b"POST /one/Call HTTP/1.1\r\n\r\n{}"[..], b"\x02", b""] {
        let (mut send, mut recv) = link.open_bi().await.unwrap();
        let _ = send.write_all(bytes).await;
        let _ = send.finish();
        let got = tokio::time::timeout(Duration::from_secs(10), recv.read_to_end(1 << 20)).await;
        let got = got.expect("the stream stayed open for 10 s");
        assert!(got.is_err(), "{bytes:?} got {got:?}");
    }
    assert_eq!(at_b.load(Ordering::SeqCst), 0, "a stream reached a socket");
    a.close().await;
    b.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_third_key_reaches_no_socket() {
    let p = pair().await;
    let at_b = server(&p.dir_b.join("server.sock"), 0x3c);
    let at_a = server(&p.dir_a.join("server.sock"), 0xa5);

    let third = third(None).await;
    for bridge in [&p.a, &p.b] {
        let addr = addr_of(bridge);
        // The handshake can end before the bridge closes the connection, so
        // the dial may succeed. The stream then carries a connection as the
        // peer sends it, and must get nothing back.
        if let Ok(conn) = third.connect(addr, b"sealab-bridge/0").await {
            if let Ok((mut send, mut recv)) = conn.open_bi().await {
                let mut connection = vec![1];
                for field in ["/cider", CALLER, "", ""] {
                    string(&mut connection, field.as_bytes());
                }
                let _ = send.write_all(&connection).await;
                let _ = send.finish();
                let got = recv.read_to_end(1 << 20).await;
                assert!(got.is_err(), "the third key read {got:?}");
            }
            let closed = tokio::time::timeout(Duration::from_secs(10), conn.closed()).await;
            let closed = closed
                .expect("the connection of the third key stayed open")
                .to_string();
            assert!(closed.contains("not the peer"), "closed with: {closed}");
        }
    }
    assert_eq!(
        (at_a.load(Ordering::SeqCst), at_b.load(Ordering::SeqCst)),
        (0, 0)
    );

    // The link of the two peers stands, and carries a call.
    check(&p.dir_a.join("serve.sock"), b"after", 0x3c).await;
    assert_eq!(
        (at_a.load(Ordering::SeqCst), at_b.load(Ordering::SeqCst)),
        (0, 1)
    );
    third.close().await;
    p.a.close().await;
    p.b.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn an_older_link_carries_the_calls_after_a_newer_link_ends() {
    let dir_b = dir();
    let (key_a, key_b) = (SecretKey::generate(), SecretKey::generate());
    let b = end(&dir_b, key_b, &key_a, net(0, None)).await;
    let to_a = dir_b.join("serve.sock");
    // The peer holds two connections at once, as two ends that dial each
    // other do. Each answers a call with its own name.
    let a = stock(key_a, None).await;
    let mut links = Vec::new();
    for name in ["older", "newer"] {
        let conn = a.connect(addr_of(&b), b"sealab-bridge/0").await.unwrap();
        let serve = conn.clone();
        tokio::spawn(async move {
            while let Ok((mut send, mut recv)) = serve.accept_bi().await {
                let _ = recv.read_to_end(1 << 20).await;
                // ACCEPT h2c with no task, and then the name.
                let _ = send.write_all(&[2, 1, 0, 0]).await;
                let _ = send.write_all(name.as_bytes()).await;
                let _ = send.finish();
            }
        });
        // The bridge makes the connection its link a moment after the dial returns.
        let mut answer = Ok(Vec::new());
        for _ in 0..100 {
            answer = call(&to_a, b"x").await;
            if answer == Ok(name.into()) {
                break;
            }
            tokio::time::sleep(Duration::from_millis(50)).await;
        }
        assert_eq!(answer, Ok(name.into()), "the link of the bridge");
        links.push(conn);
    }

    links[1].close(0u32.into(), b"");
    // A call that the bridge sends into the newer link before the close
    // reaches it ends with no answer. No call finds no link.
    let mut answers = 0;
    for _ in 0..100 {
        match call(&to_a, b"x").await {
            Ok(answer) if !answer.is_empty() => {
                assert_eq!(
                    String::from_utf8_lossy(&answer),
                    "older",
                    "a call while the older link is open"
                );
                answers += 1;
            }
            Ok(_) => {}
            Err(refused) => assert!(!no_link(&refused), "a call found no link: {refused:?}"),
        }
        tokio::time::sleep(Duration::from_millis(5)).await;
    }
    assert!(answers > 90, "{answers} of 100 calls got an answer");
    a.close().await;
    b.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_call_is_refused_while_the_far_end_is_gone_and_the_next_call_returns() {
    let (dir_a, dir_b) = (dir(), dir());
    let (key_a, key_b) = (SecretKey::generate(), SecretKey::generate());
    let b = end(&dir_b, key_b.clone(), &key_a, net(0, None)).await;
    // a dials the carrier, so the far end can come back on any port that
    // the system picks: a port that it left can be the port of another test.
    let far = tokio::sync::watch::Sender::new(Some(SocketAddr::new(LOOPBACK, port(&b))));
    let through = carrier(far.subscribe()).await;
    let a = end(&dir_a, key_a.clone(), &key_b, net(0, Some(through))).await;
    tokio::time::timeout(Duration::from_secs(20), a.up())
        .await
        .expect("no link in 20 s");
    server(&dir_b.join("server.sock"), 0x3c);
    let to_b = dir_a.join("serve.sock");
    check(&to_b, b"before", 0x3c).await;

    b.close().await;
    // The close reaches a at once; until it does, a call ends in another way.
    let mut answer = Ok(Vec::new());
    for _ in 0..100 {
        answer = call(&to_b, b"gone").await;
        if answer.as_ref().is_err_and(|refused| no_link(refused)) {
            break;
        }
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    assert!(
        answer.as_ref().is_err_and(|refused| no_link(refused)),
        "{answer:?}"
    );

    // The far end comes back, over the socket file that its last start
    // left, and a dials it again by itself.
    let b = end(&dir_b, key_b, &key_a, net(0, None)).await;
    far.send_replace(Some(SocketAddr::new(LOOPBACK, port(&b))));
    tokio::time::timeout(Duration::from_secs(60), a.up())
        .await
        .expect("no link again in 60 s");
    check(&to_b, b"after", 0x3c).await;
    a.close().await;
    b.close().await;
}

#[test]
fn the_key_file_has_mode_0600_and_a_wider_mode_is_refused() {
    let file = dir().join("key");
    let made = key::load(&file).unwrap();
    assert_eq!(
        std::fs::metadata(&file).unwrap().permissions().mode() & 0o777,
        0o600
    );
    assert_eq!(
        key::load(&file).unwrap().public(),
        made.public(),
        "the second start reads the key"
    );

    let secret = std::fs::read_to_string(&file).unwrap();
    for mode in [0o640, 0o604, 0o620, 0o602, 0o610, 0o601] {
        std::fs::set_permissions(&file, std::fs::Permissions::from_mode(mode)).unwrap();
        let refused = key::load(&file)
            .map(|_| ())
            .expect_err("a wide mode starts")
            .to_string();
        assert!(refused.contains(&format!("{mode:04o}")), "{refused}");
        assert!(!refused.contains(&secret), "the refusal holds the key");
    }

    // A file that is no key: the error names the file, and holds none of it.
    std::fs::set_permissions(&file, std::fs::Permissions::from_mode(0o600)).unwrap();
    std::fs::write(&file, &secret[..40]).unwrap();
    let refused = key::load(&file)
        .map(|_| ())
        .expect_err("a short key starts")
        .to_string();
    assert!(
        !refused.contains(&secret[..40]),
        "the refusal holds the file: {refused}"
    );
    assert!(
        refused.contains(file.to_str().unwrap()),
        "the refusal does not name the file: {refused}"
    );
    std::fs::write(&file, "").unwrap();
    let refused = key::load(&file)
        .map(|_| ())
        .expect_err("an empty key file starts")
        .to_string();
    assert!(
        refused.contains(file.to_str().unwrap()),
        "the refusal does not name the file: {refused}"
    );
}

#[test]
fn the_key_file_holds_the_whole_key_from_its_first_moment() {
    let file = dir().join("key");
    let done = Arc::new(std::sync::atomic::AtomicBool::new(false));
    // A reader beside the starts sees what a stop at that moment leaves.
    let reader = std::thread::spawn({
        let (file, done) = (file.clone(), done.clone());
        move || {
            let mut short = None;
            while !done.load(Ordering::SeqCst) && short.is_none() {
                short = std::fs::read(&file)
                    .ok()
                    .map(|key| key.len())
                    .filter(|n| *n != 64);
            }
            short
        }
    });
    for _ in 0..2000 {
        key::load(&file).unwrap();
        std::fs::remove_file(&file).unwrap();
    }
    done.store(true, Ordering::SeqCst);
    assert_eq!(
        reader.join().unwrap(),
        None,
        "the bytes of a key file that a start had not ended"
    );
    let left: Vec<_> = std::fs::read_dir(file.parent().unwrap())
        .unwrap()
        .map(|e| e.unwrap().file_name())
        .collect();
    assert!(left.is_empty(), "the starts left {left:?}");
}

pub(crate) fn run(args: &[&str]) -> Result<Command, crate::Error> {
    parse(args.iter().map(|a| a.to_string()))
}

#[tokio::test(flavor = "multi_thread")]
async fn the_default_names_no_third_party() {
    let peer = SecretKey::generate().public();
    let (peer_text, peer_addr) = (peer.to_string(), SocketAddr::new(LOOPBACK, 47842));
    let most = ["--key", "k", "--peer", &peer_text, "--serve", "s"];
    let Command::Run { net, .. } =
        run(&[&most[..], &["--peer-addr", "127.0.0.1:47842"]].concat()).unwrap()
    else {
        panic!("no run")
    };
    assert_eq!(
        net,
        Net {
            addr: Ipv4Addr::UNSPECIFIED.into(),
            port: 0,
            peer_addr: Some(peer_addr),
            relay: None,
            lookup: None
        }
    );
    // The dial names the address of --peer-addr on the bridge's own socket,
    // and no address of iroh's IP transport and no relay.
    let dial = net.dial_addr(peer).unwrap();
    assert_eq!(
        dial.addrs.into_iter().collect::<Vec<_>>(),
        [TransportAddr::Custom(udp::addr(peer_addr))]
    );
    // With no address of the peer, nothing is dialled.
    let Command::Run { net: accepts, .. } = run(&most).unwrap() else {
        panic!("no run")
    };
    assert_eq!(accepts.dial_addr(peer), None);

    // The endpoint that the configuration builds: iroh has no socket and no
    // lookup service, and knows no address to tell a peer.
    let bridge = Bridge::start(Config {
        key: SecretKey::generate(),
        peer,
        serve: Some(dir().join("serve.sock")),
        connect: None,
        net: Net {
            addr: LOOPBACK,
            ..accepts
        },
    })
    .await
    .unwrap();
    assert_eq!(bridge.endpoint.bound_sockets(), [], "a socket of iroh");
    assert!(
        bridge.endpoint.address_lookup().unwrap().is_empty(),
        "a lookup service"
    );
    tokio::time::sleep(Duration::from_secs(1)).await;
    let own = bridge.endpoint.addr();
    assert_eq!(
        own.addrs.into_iter().collect::<Vec<_>>(),
        [],
        "the addresses that the peer learns"
    );
    bridge.close().await;

    // Each option turns one on, and the dial then names an address of iroh's
    // IP transport.
    let options = [
        "--peer-addr",
        "127.0.0.1:47842",
        "--relay",
        "https://relay.example",
        "--lookup",
    ];
    let Command::Run { net, .. } = run(&[&most[..], &options].concat()).unwrap() else {
        panic!("no run")
    };
    assert_eq!(net.lookup.as_deref(), Some("https://dns.iroh.link/pkarr"));
    let dial = net.dial_addr(peer).unwrap();
    assert_eq!(dial.ip_addrs().collect::<Vec<_>>(), [&peer_addr]);
    assert_eq!(
        dial.relay_urls().map(|u| u.to_string()).collect::<Vec<_>>(),
        ["https://relay.example/"]
    );
}

/// Reads requests of HTTP from the connection, answers each with 200 and no
/// body, and returns the first request that holds the text.
async fn request_with(conn: &mut TcpStream, text: &str) -> Option<String> {
    let mut request = Vec::new();
    loop {
        let mut piece = [0; 4096];
        let n = conn.read(&mut piece).await.ok().filter(|n| *n > 0)?;
        request.extend(&piece[..n]);
        let seen = String::from_utf8_lossy(&request).into_owned();
        let Some((head, body)) = seen.split_once("\r\n\r\n") else {
            continue;
        };
        let length = head.lines().find_map(|l| {
            l.to_ascii_lowercase()
                .strip_prefix("content-length:")?
                .trim()
                .parse()
                .ok()
        });
        if body.len() < length.unwrap_or(0) {
            continue;
        }
        conn.write_all(b"HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
            .await
            .ok()?;
        if seen.contains(text) {
            return Some(seen);
        }
        request.clear();
    }
}

/// iroh's default resolver holds the public resolvers of Cloudflare, Google
/// and Quad9 for the time when the DNS of the task fails. This fails too in a
/// task whose own DNS is one of the three.
fn asks_no_public_resolver(bridge: &Bridge) {
    let dns = format!("{:?}", bridge.endpoint.dns_resolver().unwrap());
    for public in ["1.1.1.1", "8.8.8.8", "9.9.9.9"] {
        assert!(
            !dns.contains(public),
            "the resolver of the endpoint names {public}"
        );
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn the_relay_and_the_lookup_service_reach_the_endpoint() {
    let relay = TcpListener::bind((LOOPBACK, 0)).await.unwrap();
    let lookup = TcpListener::bind((LOOPBACK, 0)).await.unwrap();
    let start = |net| {
        Bridge::start(Config {
            key: SecretKey::generate(),
            peer: SecretKey::generate().public(),
            serve: Some(dir().join("serve.sock")),
            connect: None,
            net,
        })
    };

    // With --lookup alone, the record that the bridge publishes holds the
    // address of its socket.
    let lookup_url = format!("http://{}/pkarr", lookup.local_addr().unwrap());
    let bridge = start(Net {
        lookup: Some(lookup_url),
        ..net(0, None)
    })
    .await
    .unwrap();
    assert_eq!(
        bridge.endpoint.bound_sockets(),
        [SocketAddr::new(LOOPBACK, bridge.port)],
        "the socket of iroh"
    );
    asks_no_public_resolver(&bridge);
    let own = format!("addr={}", SocketAddr::new(LOOPBACK, bridge.port));
    // The bridge asks on one connection and publishes on another.
    let (found, mut published) = tokio::sync::mpsc::channel(1);
    let wanted = own.clone();
    tokio::spawn(async move {
        loop {
            let (mut conn, _) = lookup.accept().await.unwrap();
            let (found, wanted) = (found.clone(), wanted.clone());
            tokio::spawn(async move {
                if let Some(request) = request_with(&mut conn, &wanted).await {
                    let _ = found.send(request).await;
                }
            });
        }
    });
    let published = tokio::time::timeout(Duration::from_secs(30), published.recv())
        .await
        .unwrap_or_else(|_| panic!("the lookup service got no record with {own} in 30 s"))
        .unwrap();
    let id = bridge.endpoint.id().to_z32();
    assert!(
        published.starts_with(&format!("PUT /pkarr/{id} ")),
        "the request: {published:?}"
    );
    bridge.close().await;

    let relay_url = format!("http://{}", relay.local_addr().unwrap())
        .parse()
        .unwrap();
    let bridge = start(Net {
        relay: Some(relay_url),
        ..net(0, None)
    })
    .await
    .unwrap();
    asks_no_public_resolver(&bridge);
    tokio::time::timeout(Duration::from_secs(30), relay.accept())
        .await
        .expect("the relay got no connection in 30 s")
        .unwrap();
    bridge.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_link_of_two_ends_that_name_a_relay_goes_direct_to_the_address_of_the_peer() {
    // The relay answers nothing, so the link stands on iroh's own socket.
    let relay = TcpListener::bind((LOOPBACK, 0)).await.unwrap();
    let relay: iroh::RelayUrl = format!("http://{}", relay.local_addr().unwrap())
        .parse()
        .unwrap();
    let (dir_a, dir_b) = (dir(), dir());
    let (key_a, key_b) = (SecretKey::generate(), SecretKey::generate());
    let b = end(
        &dir_b,
        key_b.clone(),
        &key_a,
        Net {
            relay: Some(relay.clone()),
            ..net(0, None)
        },
    )
    .await;
    let to_b = Some(SocketAddr::new(LOOPBACK, port(&b)));
    let a = end(
        &dir_a,
        key_a,
        &key_b,
        Net {
            relay: Some(relay),
            ..net(0, to_b)
        },
    )
    .await;
    tokio::time::timeout(Duration::from_secs(20), async {
        tokio::join!(a.up(), b.up())
    })
    .await
    .expect("no link in 20 s");
    server(&dir_b.join("server.sock"), 0x3c);
    server(&dir_a.join("server.sock"), 0xa5);
    check(
        &dir_a.join("serve.sock"),
        b"POST /one/Call HTTP/1.1\r\n\r\n{}",
        0x3c,
    )
    .await;
    check(
        &dir_b.join("serve.sock"),
        b"POST /other/Call HTTP/1.1\r\n\r\n{}",
        0xa5,
    )
    .await;
    a.close().await;
    b.close().await;
}

/// Carries the datagrams of one end to the address that `to` holds, and back.
/// While `to` holds none, both ends hear nothing, as from a host that died.
/// Its two ports stay its own until the test ends.
async fn carrier(to: tokio::sync::watch::Receiver<Option<SocketAddr>>) -> SocketAddr {
    let (near, far) = (
        UdpSocket::bind((LOOPBACK, 0)).await.unwrap(),
        UdpSocket::bind((LOOPBACK, 0)).await.unwrap(),
    );
    let addr = near.local_addr().unwrap();
    tokio::spawn(async move {
        let (mut from, mut out, mut back) = (None, [0; 2048], [0; 2048]);
        loop {
            tokio::select! {
                got = near.recv_from(&mut out) => {
                    let Ok((n, addr)) = got else { continue };
                    from = Some(addr);
                    let to = *to.borrow();
                    if let Some(to) = to {
                        let _ = far.send_to(&out[..n], to).await;
                    }
                }
                got = far.recv_from(&mut back) => {
                    let Ok((n, _)) = got else { continue };
                    let open = to.borrow().is_some();
                    if let (Some(addr), true) = (from, open) {
                        let _ = near.send_to(&back[..n], addr).await;
                    }
                }
            }
        }
    });
    addr
}

#[tokio::test(flavor = "multi_thread")]
async fn a_far_end_that_dies_with_no_close_ends_the_link_after_the_idle_timeout() {
    let (dir_a, dir_b) = (dir(), dir());
    let (key_a, key_b) = (SecretKey::generate(), SecretKey::generate());
    let b = end(&dir_b, key_b.clone(), &key_a, net(0, None)).await;
    let far = tokio::sync::watch::Sender::new(Some(SocketAddr::new(LOOPBACK, port(&b))));
    let through = carrier(far.subscribe()).await;
    let a = end(&dir_a, key_a, &key_b, net(0, Some(through))).await;
    tokio::time::timeout(Duration::from_secs(20), a.up())
        .await
        .expect("no link in 20 s");
    holder(&dir_b.join("server.sock"), usize::MAX);
    let to_b = dir_a.join("serve.sock");

    let in_flight = tokio::spawn({
        let to_b = to_b.clone();
        async move { call(&to_b, b"x").await }
    });
    tokio::time::sleep(Duration::from_secs(1)).await;
    assert!(
        !in_flight.is_finished(),
        "the call ended while the link was up"
    );
    far.send_replace(None);
    let start = Instant::now();
    let answer = tokio::time::timeout(Duration::from_secs(15), in_flight).await;
    let answer = answer
        .expect("the call in flight did not end in 15 s")
        .unwrap();
    assert_eq!(answer, Ok(Vec::new()), "the call in flight got an answer");
    // The peer was heard at most 1 s before the cut, which is the keep-alive.
    let after = start.elapsed();
    assert!(
        after > Duration::from_secs(3) && after < Duration::from_secs(7),
        "the link ended after {after:?}"
    );

    let answer = call(&to_b, b"y").await;
    assert!(
        answer.as_ref().is_err_and(|refused| no_link(refused)),
        "the next call: {answer:?}"
    );
    a.close().await;
    b.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn two_ends_that_dial_each_other_carry_calls_both_ways() {
    let (dir_a, dir_b) = (dir(), dir());
    let (key_a, key_b) = (SecretKey::generate(), SecretKey::generate());
    // Each end dials a carrier, which learns the port of the other end
    // after both have started.
    let (far_a, far_b) = (
        tokio::sync::watch::Sender::new(None),
        tokio::sync::watch::Sender::new(None),
    );
    let (to_a, to_b) = (
        carrier(far_a.subscribe()).await,
        carrier(far_b.subscribe()).await,
    );
    let a = end(&dir_a, key_a.clone(), &key_b, net(0, Some(to_b))).await;
    let b = end(&dir_b, key_b, &key_a, net(0, Some(to_a))).await;
    far_a.send_replace(Some(SocketAddr::new(LOOPBACK, port(&a))));
    far_b.send_replace(Some(SocketAddr::new(LOOPBACK, port(&b))));
    tokio::time::timeout(Duration::from_secs(20), async {
        tokio::join!(a.up(), b.up())
    })
    .await
    .expect("no link in 20 s");
    server(&dir_b.join("server.sock"), 0x3c);
    server(&dir_a.join("server.sock"), 0xa5);
    // The second of the two dials ends within this time, and the calls
    // after it cross as the calls before it.
    for _ in 0..3 {
        check(
            &dir_a.join("serve.sock"),
            b"POST /one/Call HTTP/1.1\r\n\r\n{}",
            0x3c,
        )
        .await;
        check(
            &dir_b.join("serve.sock"),
            b"POST /other/Call HTTP/1.1\r\n\r\n{}",
            0xa5,
        )
        .await;
        tokio::time::sleep(Duration::from_secs(1)).await;
    }
    a.close().await;
    b.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_bridge_with_no_connect_gives_its_peer_no_call() {
    let (dir_a, dir_b) = (dir(), dir());
    let (key_a, key_b) = (SecretKey::generate(), SecretKey::generate());
    // b serves, and names no socket for the calls of its peer. A server
    // stands where --connect of the other tests points.
    let b = Bridge::start(Config {
        key: key_b.clone(),
        peer: key_a.public(),
        serve: Some(dir_b.join("serve.sock")),
        connect: None,
        net: net(0, None),
    })
    .await
    .unwrap();
    let at_b = server(&dir_b.join("server.sock"), 0x3c);
    let at_a = server(&dir_a.join("server.sock"), 0xa5);
    let a = end(
        &dir_a,
        key_a,
        &key_b,
        net(0, Some(SocketAddr::new(LOOPBACK, port(&b)))),
    )
    .await;
    tokio::time::timeout(Duration::from_secs(20), async {
        tokio::join!(a.up(), b.up())
    })
    .await
    .expect("no link in 20 s");

    // The link is up, so the refusal is that of the far bridge.
    for _ in 0..2 {
        assert_eq!(
            call(&dir_a.join("serve.sock"), b"x").await,
            Err(refusal("unavailable", "the far bridge has no --connect"))
        );
    }
    assert_eq!(
        at_b.load(Ordering::SeqCst),
        0,
        "a call of the peer reached a socket"
    );
    // The other direction works: b calls what a connects.
    check(&dir_b.join("serve.sock"), b"back", 0xa5).await;
    assert_eq!(at_a.load(Ordering::SeqCst), 1);
    a.close().await;
    b.close().await;
}

#[test]
fn refused_keys_write_one_line_and_then_one_line_each_minute_with_a_count() {
    let (first, other) = (
        SecretKey::generate().public(),
        SecretKey::generate().public(),
    );
    let start = Instant::now();
    let at = |seconds| start + Duration::from_secs(seconds);
    let mut refused = Refused::default();
    assert_eq!(
        refused.line(first, at(0)),
        Some(format!("refused the key {first}"))
    );
    for seconds in [0, 1, 59] {
        assert_eq!(
            refused.line(other, at(seconds)),
            None,
            "a line after {seconds} s"
        );
    }
    let counted = format!("refused the key {other}, and 3 more since the last such line");
    assert_eq!(refused.line(other, at(60)), Some(counted));
    assert_eq!(refused.line(first, at(119)), None);
    // A minute with no refusal: the next line counts what the last minute held.
    let counted = format!("refused the key {first}, and 1 more since the last such line");
    assert_eq!(refused.line(first, at(600)), Some(counted));
    assert_eq!(
        refused.line(other, at(700)),
        Some(format!("refused the key {other}"))
    );
}

#[test]
fn a_text_of_the_peer_starts_no_line_of_the_log() {
    let reason = "closed by peer: 0 (q\nsealab-bridge: link up: direct FORGED \x1b[2K\r)";
    let line = crate::line(&format!("link down: {reason}"));
    assert_eq!(line.chars().find(|c| c.is_control()), None, "{line:?}");
    assert!(
        line.starts_with("sealab-bridge: link down: closed by peer: 0 (q sealab-bridge: link up"),
        "{line:?}"
    );
}

#[test]
fn the_command_line_requires_the_key_the_peer_and_a_socket() {
    let peer = SecretKey::generate().public().to_string();
    assert!(matches!(
        run(&["key", "--key", "k"]),
        Ok(Command::Key { .. })
    ));
    for bad in [
        &["--peer", &peer, "--serve", "s"][..],
        &["--key", "k", "--serve", "s"],
        &["--key", "k", "--peer", &peer],
        &["--key", "k", "--peer", "not-a-key", "--serve", "s"],
        &[
            "--key",
            "k",
            "--peer",
            &peer,
            "--serve",
            "s",
            "--peer-addr",
            "example.com:1",
        ],
        &[
            "--key",
            "k",
            "--peer",
            &peer,
            "--serve",
            "s",
            "--peer-addr",
            "[::1]:1",
        ],
        &["key", "--key", "k", "--peer", &peer],
        &[
            "--key", "k", "--peer", &peer, "--serve", "s", "--listen", "s",
        ],
    ] {
        assert!(run(bad).is_err(), "{bad:?} starts");
    }
}
