//! The side of connect/v1 of two bridges, between a stand-in for the Linker of
//! the borrowing host and a stand-in for the Linker of the lending host, each
//! written to the page of the protocol.

use std::{
    net::SocketAddr,
    os::{
        fd::{AsRawFd, OwnedFd, RawFd},
        unix::fs::PermissionsExt,
    },
    path::{Path, PathBuf},
    time::Duration,
};

use iroh::SecretKey;
use serde_json::{Value, json};
use tokio::{
    io::{AsyncReadExt, AsyncWriteExt},
    net::{UnixListener, UnixStream},
};

use crate::{
    bridge::{Bridge, Config, MAX_CALLS},
    connect::REFUSED_WAIT,
    seqpacket::Socket,
    tests::{LOOPBACK, addr_of, dir, net, run, stock},
};

const TRACE: &str = "00-4bf92f3577b34da6a3ce929d0e0e4736-b7ad6b7169203331-01";
pub(crate) const CALLER: &str = "/k3v9x2ma/p07dq4ze";

/// The result of the future, which must come within 20 s.
pub(crate) async fn soon<T>(what: &str, future: impl Future<Output = T>) -> T {
    let result = tokio::time::timeout(Duration::from_secs(20), future).await;
    result.unwrap_or_else(|_| panic!("no {what} in 20 s"))
}

/// Two bridges with a link: a has --serve and dials, and b has --connect.
struct Pair {
    a: Bridge,
    b: Bridge,
    serve: PathBuf,
    linker: UnixListener,
}

async fn start(
    key: SecretKey,
    peer: &SecretKey,
    serve: Option<PathBuf>,
    connect: Option<PathBuf>,
    to: Option<SocketAddr>,
    refused_wait: Duration,
) -> Bridge {
    let config = Config {
        key,
        peer: peer.public(),
        serve,
        connect,
        net: net(0, to),
    };
    Bridge::start_with(config, refused_wait).await.unwrap()
}

/// With `connect` false, the far bridge has no --connect. `refused_wait` is
/// that of both bridges.
async fn pair_of(connect: bool, refused_wait: Duration) -> Pair {
    let (dir_a, dir_b) = (dir(), dir());
    let (key_a, key_b) = (SecretKey::generate(), SecretKey::generate());
    let linker = UnixListener::bind(dir_b.join("sealab.sock")).unwrap();
    let b = start(
        key_b.clone(),
        &key_a,
        None,
        connect.then(|| dir_b.join("sealab.sock")),
        None,
        refused_wait,
    )
    .await;
    let serve = dir_a.join("serve.sock");
    let a = start(
        key_a,
        &key_b,
        Some(serve.clone()),
        None,
        Some(SocketAddr::new(LOOPBACK, b.port)),
        refused_wait,
    )
    .await;
    soon("link", async { tokio::join!(a.up(), b.up()) }).await;
    Pair {
        a,
        b,
        serve,
        linker,
    }
}

async fn pair() -> Pair {
    pair_of(true, REFUSED_WAIT).await
}

impl Pair {
    async fn close(self) {
        self.a.close().await;
        self.b.close().await;
    }
}

pub(crate) fn string(out: &mut Vec<u8>, s: &[u8]) {
    out.extend((s.len() as u16).to_be_bytes());
    out.extend(s);
}

/// A CONNECT of the layout of the page.
pub(crate) fn connect_message(caller: &str, rest: &str, early: &[u8]) -> Vec<u8> {
    let mut m = vec![1];
    m.extend([7; 16]);
    m.extend(TRACE.as_bytes());
    m.push(0);
    for s in [caller, "apple", rest, ""] {
        string(&mut m, s.as_bytes());
    }
    string(&mut m, early);
    m
}

fn send_with_fds(socket: &Socket, message: &[u8], fds: &[RawFd]) {
    let mut control = [0u64; 8];
    let mut iov = libc::iovec {
        iov_base: message.as_ptr() as *mut _,
        iov_len: message.len(),
    };
    // SAFETY: the header names message and control, which live through the call.
    unsafe {
        let mut header: libc::msghdr = std::mem::zeroed();
        header.msg_iov = &mut iov;
        header.msg_iovlen = 1;
        if !fds.is_empty() {
            let size = std::mem::size_of_val(fds) as u32;
            header.msg_control = control.as_mut_ptr().cast();
            header.msg_controllen = libc::CMSG_SPACE(size) as _;
            let part = libc::CMSG_FIRSTHDR(&header);
            (*part).cmsg_level = libc::SOL_SOCKET;
            (*part).cmsg_type = libc::SCM_RIGHTS;
            (*part).cmsg_len = libc::CMSG_LEN(size) as _;
            std::ptr::copy_nonoverlapping(fds.as_ptr(), libc::CMSG_DATA(part).cast(), fds.len());
        }
        let sent = libc::sendmsg(socket.as_raw_fd(), &header, 0);
        assert_eq!(
            sent,
            message.len() as isize,
            "{}",
            std::io::Error::last_os_error()
        );
    }
}

/// What the Linker of the borrowing host does with a client: it delivers one
/// end of a stream pair. This gives the delivery and the client's end.
pub(crate) async fn delivery(serve: &Path, message: &[u8]) -> (Socket, UnixStream) {
    let (client, given) = std::os::unix::net::UnixStream::pair().unwrap();
    client.set_nonblocking(true).unwrap();
    let socket = Socket::connect(serve).unwrap();
    send_with_fds(&socket, message, &[OwnedFd::from(given).as_raw_fd()]);
    (socket, UnixStream::from_std(client).unwrap())
}

/// The next message of a delivery, or nothing at its end.
pub(crate) async fn message(delivery: &Socket) -> Vec<u8> {
    let mut buf = vec![0; 8192];
    let packet = soon("message", delivery.recv(&mut buf)).await;
    buf.truncate(packet.map(|p| p.len).unwrap_or(0));
    buf
}

pub(crate) fn refusal(code: &str, message: &str) -> Vec<u8> {
    let mut m = vec![3];
    string(&mut m, code.as_bytes());
    string(&mut m, message.as_bytes());
    m
}

/// The code of a REFUSE.
fn code(message: &[u8]) -> String {
    assert_eq!(message.first(), Some(&3), "no REFUSE: {message:?}");
    let len = u16::from_be_bytes([message[1], message[2]]) as usize;
    String::from_utf8(message[3..3 + len].to_vec()).unwrap()
}

/// The client of a refused delivery stays open while the delivery does.
async fn stays_open(client: &mut UnixStream) {
    let early = tokio::time::timeout(Duration::from_millis(300), client.read_u8()).await;
    assert!(early.is_err(), "the client of a refusal ended: {early:?}");
}

/// A head of HTTP, with its empty line, read byte by byte: nothing after it
/// is taken.
pub(crate) async fn head(conn: &mut UnixStream) -> String {
    let mut head = Vec::new();
    while !head.ends_with(b"\r\n\r\n") {
        head.push(
            soon("head", conn.read_u8())
                .await
                .expect("the end before the head"),
        );
    }
    String::from_utf8(head).unwrap()
}

/// The next ask at the far Linker.
async fn ask(linker: &UnixListener) -> (UnixStream, String) {
    let (mut conn, _) = soon("ask", linker.accept()).await.unwrap();
    let head = head(&mut conn).await;
    (conn, head)
}

pub(crate) async fn switch(conn: &mut UnixStream, headers: &str) {
    let answer = format!(
        "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: sealab-connect/1\r\n{headers}\r\n"
    );
    conn.write_all(answer.as_bytes()).await.unwrap();
}

async fn refuse(mut conn: UnixStream, status: &str, code: &str, message: &str) {
    let body = json!({"code": code, "message": message}).to_string();
    let answer = format!(
        "HTTP/1.1 {status}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
        body.len()
    );
    conn.write_all(answer.as_bytes()).await.unwrap();
}

async fn read(conn: &mut UnixStream, len: usize) -> Vec<u8> {
    let mut bytes = vec![0; len];
    soon("bytes", conn.read_exact(&mut bytes))
        .await
        .expect("the end before the bytes");
    bytes
}

async fn to_end(conn: &mut UnixStream) -> Vec<u8> {
    let mut bytes = Vec::new();
    let _ = soon("end", conn.read_to_end(&mut bytes)).await;
    bytes
}

#[tokio::test(flavor = "multi_thread")]
async fn a_delivery_reaches_the_far_linker_as_an_ask_and_the_bytes_cross_both_ways() {
    let p = pair().await;
    let mode = std::fs::metadata(&p.serve).unwrap().permissions().mode() & 0o777;
    assert_eq!(mode, 0o666, "the mode of the socket of --serve");

    let (delivery, mut client) =
        delivery(&p.serve, &connect_message(CALLER, "/cider", b"early,")).await;
    client.write_all(b"then more").await.unwrap();
    let (mut conn, got) = ask(&p.linker).await;
    let want = format!(
        "GET /cider HTTP/1.1\r\nHost: sealab\r\nConnection: Upgrade\r\nUpgrade: sealab-connect/1\r\nTraceparent: {TRACE}\r\nSealab-Caller-Label: {CALLER}\r\n\r\n"
    );
    assert_eq!(got, want);
    // The server can read the client's bytes before the switch.
    assert_eq!(read(&mut conn, 15).await, b"early,then more");
    // The bytes of the server come with the head.
    switch(&mut conn, "Sealab-Wire: h2c\r\n").await;
    conn.write_all(b"from the server").await.unwrap();

    assert_eq!(
        message(&delivery).await,
        [2, 1, 0, 0],
        "ACCEPT h2c with no task"
    );
    // Nothing reaches the client before SWITCHED.
    let early = tokio::time::timeout(Duration::from_millis(300), client.read_u8()).await;
    assert!(early.is_err(), "a byte before SWITCHED: {early:?}");
    delivery.send(&[4]).await.unwrap();
    assert_eq!(
        message(&delivery).await,
        b"",
        "the delivery ends after SWITCHED"
    );

    assert_eq!(read(&mut client, 15).await, b"from the server");
    client.write_all(b"later").await.unwrap();
    assert_eq!(read(&mut conn, 5).await, b"later");
    // Each half close passes on.
    client.shutdown().await.unwrap();
    assert_eq!(to_end(&mut conn).await, b"");
    conn.write_all(b"last").await.unwrap();
    drop(conn);
    assert_eq!(to_end(&mut client).await, b"last");
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn the_wire_and_the_task_id_of_the_far_answer_reach_the_accept() {
    let p = pair().await;
    for (headers, want) in [
        (
            "Sealab-Wire: frames\r\nTask-Id: a1b2c3d4\r\n",
            &b"\x02\x03\x00\x08a1b2c3d4"[..],
        ),
        ("sealab-wire: http/1.1\r\n", b"\x02\x02\x00\x00"),
    ] {
        let (delivery, _client) =
            delivery(&p.serve, &connect_message(CALLER, "/sys/task/Run", b"")).await;
        let (mut conn, _) = ask(&p.linker).await;
        switch(&mut conn, headers).await;
        assert_eq!(message(&delivery).await, want, "{headers:?}");
    }
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_refusal_of_the_far_linker_reaches_the_delivery() {
    let p = pair().await;
    let (delivery, mut client) = delivery(&p.serve, &connect_message(CALLER, "/cider", b"")).await;
    let (conn, _) = ask(&p.linker).await;
    refuse(
        conn,
        "409 Conflict",
        "already_exists",
        "the label \"x\" is taken",
    )
    .await;
    assert_eq!(
        message(&delivery).await,
        refusal("already_exists", "the label \"x\" is taken")
    );
    // The Linker answers the client on its own descriptor, and then ends the
    // delivery.
    stays_open(&mut client).await;
    drop(delivery);
    assert_eq!(to_end(&mut client).await, b"");
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_delivery_with_no_link_is_refused_as_unavailable() {
    let serve = dir().join("serve.sock");
    let a = start(
        SecretKey::generate(),
        &SecretKey::generate(),
        Some(serve.clone()),
        None,
        None,
        REFUSED_WAIT,
    )
    .await;
    let (delivery, mut client) = delivery(&serve, &connect_message(CALLER, "/cider", b"")).await;
    let want = refusal(
        "unavailable",
        "the bridge has no link to its peer: the peer has not connected",
    );
    assert_eq!(message(&delivery).await, want);
    stays_open(&mut client).await;
    // A Linker that does not end the delivery keeps the client open to a
    // bound alone.
    assert_eq!(to_end(&mut client).await, b"");
    a.close().await;
}

/// A peer that is no bridge of this protocol: each case is what it sends on
/// the stream before it ends it.
#[tokio::test(flavor = "multi_thread")]
async fn bytes_of_the_far_end_that_are_no_answer_give_a_refusal() {
    let serve = dir().join("serve.sock");
    let (key_a, key_b) = (SecretKey::generate(), SecretKey::generate());
    let a = start(key_a, &key_b, Some(serve.clone()), None, None, REFUSED_WAIT).await;
    let peer = stock(key_b, None).await;
    let link = peer.connect(addr_of(&a), b"sealab-bridge/0").await.unwrap();
    soon("link", a.up()).await;
    let cases: [(&[u8], &str); 5] = [
        (b"HTTP/1.1 400 Bad Request\r\n\r\n", "internal"),
        (b"\x02\x04\x00\x00", "internal"),
        (b"\x02\x03\x00\x02A!", "internal"),
        (b"\x03\x00\x06teapot\x00\x02no", "internal"),
        (b"", "unavailable"),
    ];
    for (bytes, want) in cases {
        let (delivery, _client) = delivery(&serve, &connect_message(CALLER, "/cider", b"")).await;
        let (mut send, _recv) = soon("stream", link.accept_bi()).await.unwrap();
        send.write_all(bytes).await.unwrap();
        send.finish().unwrap();
        assert_eq!(code(&message(&delivery).await), want, "{bytes:?}");
    }
    peer.close().await;
    a.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_far_bridge_with_no_connect_refuses_the_delivery() {
    let p = pair_of(false, REFUSED_WAIT).await;
    let (delivery, _client) = delivery(&p.serve, &connect_message(CALLER, "/cider", b"")).await;
    assert_eq!(
        message(&delivery).await,
        refusal("unavailable", "the far bridge has no --connect")
    );
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_delivery_that_ends_with_no_switched_closes_both_connections() {
    let p = pair().await;
    let (delivery, mut client) = delivery(&p.serve, &connect_message(CALLER, "/cider", b"")).await;
    let (mut conn, _) = ask(&p.linker).await;
    switch(&mut conn, "Sealab-Wire: h2c\r\n").await;
    conn.write_all(b"kept back").await.unwrap();
    assert_eq!(message(&delivery).await, [2, 1, 0, 0]);
    drop(delivery);
    assert_eq!(
        to_end(&mut client).await,
        b"",
        "the client's connection closes, with no byte"
    );
    to_end(&mut conn).await;
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_delivery_that_ends_before_the_answer_ends_the_far_ask() {
    let p = pair().await;
    let (delivery, _client) = delivery(&p.serve, &connect_message(CALLER, "/cider", b"")).await;
    let (mut conn, _) = ask(&p.linker).await;
    drop(delivery);
    assert_eq!(to_end(&mut conn).await, b"");
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_delivery_that_breaks_the_page_is_closed_and_asks_nothing() {
    let p = pair().await;
    let good = connect_message(CALLER, "/cider", b"");
    let mut trailing = good.clone();
    trailing.push(0);
    let mut speaker = good.clone();
    speaker[72] = 2;
    let mut unknown = good.clone();
    unknown[0] = 9;
    let long = connect_message(CALLER, &format!("/{}", "r".repeat(1024)), b"");
    let early = connect_message(CALLER, "/cider", &[0; 8193]);
    let pipe = std::os::unix::net::UnixStream::pair().unwrap();
    let fd = pipe.0.as_raw_fd();
    let cases: [(&str, &[u8], Vec<RawFd>); 9] = [
        ("a byte after the last field", &trailing, vec![fd]),
        ("a cut message", &good[..good.len() - 1], vec![fd]),
        ("a speaker of 2", &speaker, vec![fd]),
        ("an unknown type", &unknown, vec![fd]),
        ("a rest above its bound", &long, vec![fd]),
        ("an early above its bound", &early, vec![fd]),
        (
            "an empty caller",
            &connect_message("", "/cider", b""),
            vec![fd],
        ),
        ("no descriptor", &good, vec![]),
        ("two descriptors", &good, vec![fd, fd]),
    ];
    for (name, bytes, fds) in cases {
        let socket = Socket::connect(&p.serve).unwrap();
        send_with_fds(&socket, bytes, &fds);
        assert_eq!(message(&socket).await, b"", "{name} got an answer");
    }
    let asked = tokio::time::timeout(Duration::from_millis(500), p.linker.accept()).await;
    assert!(asked.is_err(), "a broken delivery reached the far Linker");
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_rest_or_a_caller_that_breaks_the_ask_asks_nothing() {
    let p = pair().await;
    for (caller, rest) in [
        (CALLER, "/cider HTTP/1.1\r\nX: y"),
        (CALLER, "/cider\r\nX: y"),
        (CALLER, "cider"),
        (CALLER, "/cider/../sys/task"),
        (CALLER, "/cider//Press"),
        (CALLER, "/cider%2f"),
        (CALLER, "/cider?x"),
        ("/a\r\nX: y", "/cider"),
    ] {
        let (delivery, _client) = delivery(&p.serve, &connect_message(caller, rest, b"")).await;
        assert_eq!(
            code(&message(&delivery).await),
            "invalid_argument",
            "{caller:?} {rest:?}"
        );
    }
    let asked = tokio::time::timeout(Duration::from_millis(500), p.linker.accept()).await;
    assert!(asked.is_err(), "the far Linker got an ask");
    p.close().await;
}

/// Answers the call of `/sys/service` that the far bridge makes: the ask, and
/// then one request of HTTP/1.1 with the answer in chunks.
async fn service(linker: &UnixListener, endpoint: &str, input: Value, answer: Value) {
    let (mut conn, got) = ask(linker).await;
    assert!(got.starts_with("GET /sys/service HTTP/1.1\r\n"), "{got}");
    switch(&mut conn, "Sealab-Wire: h2c\r\n").await;
    let request = head(&mut conn).await;
    assert!(
        request.starts_with(&format!("POST /{endpoint} HTTP/1.1\r\n")),
        "{request}"
    );
    let length = request
        .lines()
        .find_map(|l| l.strip_prefix("Content-Length: "))
        .unwrap();
    let body = read(&mut conn, length.parse().unwrap()).await;
    assert_eq!(serde_json::from_slice::<Value>(&body).unwrap(), input);
    let answer = answer.to_string();
    let (first, second) = answer.split_at(answer.len() / 2);
    let chunked = format!(
        "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n{:x}\r\n{first}\r\n{:x}\r\n{second}\r\n0\r\n\r\n",
        first.len(),
        second.len()
    );
    conn.write_all(chunked.as_bytes()).await.unwrap();
}

/// The set that a client of the delivery reads with `GET /`.
async fn set(delivery: &Socket, mut client: UnixStream) -> Value {
    assert_eq!(
        message(delivery).await,
        [2, 2, 0, 0],
        "ACCEPT http/1.1 with no task"
    );
    delivery.send(&[4]).await.unwrap();
    let mut answers = Vec::new();
    // Twice on one connection: a client reuses it.
    for request in ["", "GET / HTTP/1.1\r\nHost: sealab\r\n\r\n"] {
        client.write_all(request.as_bytes()).await.unwrap();
        let answer = head(&mut client).await;
        assert!(answer.starts_with("HTTP/1.1 200 "), "{answer}");
        let length = answer
            .lines()
            .find_map(|l| l.strip_prefix("Content-Length: "))
            .unwrap();
        let body = read(&mut client, length.parse().unwrap()).await;
        answers.push(serde_json::from_slice::<Value>(&body).unwrap());
    }
    assert_eq!(answers[0], answers[1]);
    client
        .write_all(b"POST /Press HTTP/1.1\r\nContent-Length: 2\r\n\r\n{}")
        .await
        .unwrap();
    let answer = String::from_utf8(to_end(&mut client).await).unwrap();
    assert!(
        answer.starts_with("HTTP/1.1 404 ") && answer.contains("\"not_found\""),
        "{answer}"
    );
    answers.pop().unwrap()
}

#[tokio::test(flavor = "multi_thread")]
async fn an_empty_rest_is_the_set_of_what_the_far_realm_holds() {
    let p = pair().await;
    // The client's first request is in early: the far bridge holds it until
    // the set is there.
    let early = b"GET / HTTP/1.1\r\nHost: sealab\r\n\r\n";
    let (delivery, client) = delivery(&p.serve, &connect_message(CALLER, "", early)).await;
    let list = json!({"realm": {}, "services": [
        {"service": "/cider", "protocol": "example.com/cider/v1", "description": "presses", "endpoints": []},
        {"service": "/model/anthropic", "endpoints": []},
        {"service": "/model/openai", "endpoints": []},
        {"service": "/peers", "set": true},
        {"service": "/sys/service", "endpoints": []},
        {"service": "/gone", "error": {"code": "unavailable", "message": "gone"}},
    ]});
    service(&p.linker, "List", json!({}), list).await;
    let want = json!({"entries": [
        {"service": "cider", "protocol": "example.com/cider/v1"},
        {"service": "gone", "error": {"code": "unavailable", "message": "gone"}},
        {"service": "model", "set": true},
        {"service": "peers", "set": true},
        {"service": "sys", "set": true},
    ]});
    assert_eq!(set(&delivery, client).await, want);
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_rest_that_names_a_set_of_the_far_realm_is_that_set() {
    let p = pair().await;
    let (delivery, client) = delivery(
        &p.serve,
        &connect_message(CALLER, "/model", b"GET / HTTP/1.1\r\n\r\n"),
    )
    .await;
    let (conn, got) = ask(&p.linker).await;
    assert!(got.starts_with("GET /model HTTP/1.1\r\n"), "{got}");
    refuse(conn, "404 Not Found", "not_found", "a set").await;
    let described = json!({"entries": [
        {"service": "/model/anthropic", "protocol": "anthropic.com/messages/v1", "server": true},
        {"service": "/model/more", "set": true},
    ]});
    service(
        &p.linker,
        "Describe",
        json!({"service": "/model"}),
        described,
    )
    .await;
    let want = json!({"entries": [
        {"service": "anthropic", "protocol": "anthropic.com/messages/v1"},
        {"service": "more", "set": true},
    ]});
    assert_eq!(set(&delivery, client).await, want);
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_far_not_found_stands_when_describe_gives_no_set() {
    let p = pair().await;
    // The answer of Describe is a description, or the far realm has no
    // /sys/service.
    for held in [true, false] {
        for rest in ["/nothing", ""] {
            if held && rest.is_empty() {
                continue;
            }
            let (delivery, _client) = delivery(&p.serve, &connect_message(CALLER, rest, b"")).await;
            if !rest.is_empty() {
                let (conn, _) = ask(&p.linker).await;
                refuse(conn, "404 Not Found", "not_found", "no such name").await;
            }
            if held {
                service(
                    &p.linker,
                    "Describe",
                    json!({"service": rest}),
                    json!({"service": rest, "endpoints": []}),
                )
                .await;
            } else {
                let (conn, got) = ask(&p.linker).await;
                assert!(got.starts_with("GET /sys/service "), "{got}");
                refuse(conn, "404 Not Found", "not_found", "no /sys/service").await;
            }
            let why = if rest.is_empty() {
                "no /sys/service"
            } else {
                "no such name"
            };
            assert_eq!(
                message(&delivery).await,
                refusal("not_found", why),
                "{held} {rest:?}"
            );
        }
    }
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_set_answers_a_request_that_the_client_sends_after_the_connect() {
    let p = pair().await;
    let (delivery, mut client) = delivery(&p.serve, &connect_message(CALLER, "/model", b"")).await;
    let (mut conn, _) = ask(&p.linker).await;
    let request = b"GET / HTTP/1.1\r\nHost: sealab\r\n\r\n";
    client.write_all(request).await.unwrap();
    assert_eq!(read(&mut conn, request.len()).await, request);
    refuse(conn, "404 Not Found", "not_found", "a set").await;
    let described = json!({"entries": [{"service": "/model/more", "set": true}]});
    service(
        &p.linker,
        "Describe",
        json!({"service": "/model"}),
        described,
    )
    .await;
    let want = json!({"entries": [{"service": "more", "set": true}]});
    assert_eq!(set(&delivery, client).await, want);
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_client_that_ends_its_write_side_before_the_answer_gets_the_answer() {
    let p = pair().await;
    let (delivery, mut client) = delivery(&p.serve, &connect_message(CALLER, "/cider", b"")).await;
    client.write_all(b"all of it").await.unwrap();
    client.shutdown().await.unwrap();
    let (mut conn, _) = ask(&p.linker).await;
    assert_eq!(to_end(&mut conn).await, b"all of it");
    switch(&mut conn, "Sealab-Wire: h2c\r\n").await;
    conn.write_all(b"the answer").await.unwrap();
    drop(conn);
    assert_eq!(message(&delivery).await, [2, 1, 0, 0]);
    delivery.send(&[4]).await.unwrap();
    assert_eq!(to_end(&mut client).await, b"the answer");
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_far_linker_that_is_down_refuses_the_delivery_as_unavailable() {
    let Pair {
        a,
        b,
        serve,
        linker,
    } = pair().await;
    // The file of the socket stays, and nothing listens on it.
    drop(linker);
    for rest in ["/cider", ""] {
        let (delivery, _client) = delivery(&serve, &connect_message(CALLER, rest, b"")).await;
        assert_eq!(code(&message(&delivery).await), "unavailable", "{rest:?}");
    }
    a.close().await;
    b.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_trace_that_breaks_the_ask_is_left_out_of_it() {
    let p = pair().await;
    let mut message = connect_message(CALLER, "/cider", b"");
    let mut trace = *b"00-\r\nX: y";
    let at = 1 + 16;
    message[at..at + trace.len()].swap_with_slice(&mut trace);
    let (_delivery, _client) = delivery(&p.serve, &message).await;
    let (_conn, got) = ask(&p.linker).await;
    let want = format!(
        "GET /cider HTTP/1.1\r\nHost: sealab\r\nConnection: Upgrade\r\nUpgrade: sealab-connect/1\r\nSealab-Caller-Label: {CALLER}\r\n\r\n"
    );
    assert_eq!(got, want);
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn the_link_carries_256_connections_of_serve_at_once() {
    let p = pair().await;
    let mut open = Vec::new();
    for i in 0..256 {
        let (delivery, client) = delivery(&p.serve, &connect_message(CALLER, "/cider", b"")).await;
        let (mut conn, _) = ask(&p.linker).await;
        switch(&mut conn, "Sealab-Wire: h2c\r\n").await;
        assert_eq!(message(&delivery).await, [2, 1, 0, 0], "connection {i}");
        delivery.send(&[4]).await.unwrap();
        open.push((client, conn));
    }
    for (client, conn) in &mut open {
        client.write_all(b"to").await.unwrap();
        assert_eq!(read(conn, 2).await, b"to");
        conn.write_all(b"fro").await.unwrap();
        assert_eq!(read(client, 3).await, b"fro");
    }
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn one_link_carries_serve_in_both_directions() {
    let (dir_a, dir_b) = (dir(), dir());
    let (key_a, key_b) = (SecretKey::generate(), SecretKey::generate());
    let linker_a = UnixListener::bind(dir_a.join("sealab.sock")).unwrap();
    let linker_b = UnixListener::bind(dir_b.join("sealab.sock")).unwrap();
    let all = |dir: &Path, key: &SecretKey, peer: &SecretKey, to| Config {
        key: key.clone(),
        peer: peer.public(),
        serve: Some(dir.join("serve.sock")),
        connect: Some(dir.join("sealab.sock")),
        net: net(0, to),
    };
    let b = Bridge::start(all(&dir_b, &key_b, &key_a, None))
        .await
        .unwrap();
    // Only a dials, so both directions use one link.
    let to_b = Some(SocketAddr::new(LOOPBACK, b.port));
    let a = Bridge::start(all(&dir_a, &key_a, &key_b, to_b))
        .await
        .unwrap();
    soon("link", async { tokio::join!(a.up(), b.up()) }).await;

    for (from, far) in [(&dir_a, &linker_b), (&dir_b, &linker_a)] {
        let serve = from.join("serve.sock");
        let (delivery, _client) = delivery(&serve, &connect_message(CALLER, "/cider", b"")).await;
        let (mut conn, got) = ask(far).await;
        assert!(got.starts_with("GET /cider HTTP/1.1\r\n"), "{got}");
        switch(&mut conn, "Sealab-Wire: h2c\r\n").await;
        assert_eq!(message(&delivery).await, [2, 1, 0, 0]);
    }
    a.close().await;
    b.close().await;
}

#[test]
fn the_command_line_takes_serve_as_the_one_socket() {
    let peer = SecretKey::generate().public().to_string();
    let command = run(&["--key", "k", "--peer", &peer, "--serve", "s"]);
    assert!(
        matches!(
            command,
            Ok(crate::Command::Run {
                serve: Some(_),
                connect: None,
                ..
            })
        ),
        "{command:?}"
    );
}

#[tokio::test(flavor = "multi_thread")]
async fn a_delivery_above_the_limit_of_the_link_waits_until_others_end_or_it_ends() {
    let p = pair().await;
    let limit = MAX_CALLS as usize;
    let cider = connect_message(CALLER, "/cider", b"");
    let mut open = Vec::new();
    for _ in 0..limit {
        let held = delivery(&p.serve, &cider).await;
        open.push((held, ask(&p.linker).await.0));
    }
    let no_ask = async |what| {
        let asked = tokio::time::timeout(Duration::from_secs(1), p.linker.accept()).await;
        assert!(asked.is_err(), "{what} reached the far Linker");
    };

    let (above, mut client) = delivery(&p.serve, &cider).await;
    no_ask("a delivery above the limit").await;
    drop(above);
    assert_eq!(to_end(&mut client).await, b"");

    let _waiting = delivery(&p.serve, &connect_message(CALLER, "/waiting", b"")).await;
    no_ask("the next delivery above the limit").await;
    // More than the eighth of the limit that noq counts as open after its end.
    open.truncate(limit - limit / 4);
    let (_conn, got) = ask(&p.linker).await;
    assert!(got.starts_with("GET /waiting HTTP/1.1\r\n"), "{got}");
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_refused_connection_that_waits_holds_no_stream_of_the_link() {
    // No wait after a refusal ends while the test runs: a stream that the
    // bridge holds through its wait does not come back, at any speed of the
    // machine.
    let p = pair_of(true, Duration::from_secs(3600)).await;
    let cider = connect_message(CALLER, "/cider", b"");
    let mut kept = Vec::new();
    for _ in 0..MAX_CALLS {
        let (delivery, client) = delivery(&p.serve, &cider).await;
        let (conn, _) = ask(&p.linker).await;
        refuse(conn, "409 Conflict", "already_exists", "taken").await;
        assert_eq!(code(&message(&delivery).await), "already_exists");
        kept.push((delivery, client));
    }
    let _next = delivery(&p.serve, &cider).await;
    ask(&p.linker).await;
    p.close().await;
}

#[tokio::test(flavor = "multi_thread")]
async fn a_server_that_stops_reading_still_answers() {
    let p = pair().await;
    let (delivery, mut client) = delivery(&p.serve, &connect_message(CALLER, "/cider", b"")).await;
    let (mut conn, _) = ask(&p.linker).await;
    switch(&mut conn, "Sealab-Wire: h2c\r\n").await;
    assert_eq!(message(&delivery).await, [2, 1, 0, 0]);
    delivery.send(&[4]).await.unwrap();
    // SAFETY: shutdown takes no pointer.
    let shut = unsafe { libc::shutdown(conn.as_raw_fd(), libc::SHUT_RD) };
    assert_eq!(shut, 0, "{}", std::io::Error::last_os_error());

    soon("write", client.write_all(&[7; 100_000]))
        .await
        .unwrap();
    // The write of the far bridge fails before the answer comes.
    tokio::time::sleep(Duration::from_millis(500)).await;
    let _ = conn.write_all(b"the answer").await;
    drop(conn);
    assert_eq!(to_end(&mut client).await, b"the answer");
    p.close().await;
}
