//! The protocol sealab.olix0r.net/connect/v1 on both hosts. The bridge of the
//! borrowing host is a server: it takes deliveries of its Linker. The bridge
//! of the lending host is a client of its own Linker.
//!
//! The link between the two is no part of the protocol. Each connection is one
//! stream. The borrowing bridge starts it with the byte CONNECT and the
//! strings `rest`, `caller`, `trace` and `early`, and then sends the client's
//! bytes. The lending bridge answers with an ACCEPT or a REFUSE, as a server
//! sends it on a delivery, and then sends the server's bytes. A string is two
//! bytes of length and then that many bytes.

use std::{
    collections::BTreeMap,
    io::{self, Cursor},
    os::fd::OwnedFd,
    path::Path,
    time::Duration,
};

use iroh::endpoint::{RecvStream, SendStream};
use serde_json::{Map, Value, json};
use tokio::{
    io::{AsyncRead, AsyncReadExt, AsyncWrite, AsyncWriteExt},
    net::UnixStream,
};

use crate::seqpacket::Socket;

/// The types of the messages. CONNECT is also the first byte of each stream of
/// the link, so that a later form of the stream can start with another byte.
pub const CONNECT: u8 = 1;
const ACCEPT: u8 = 2;
const REFUSE: u8 = 3;
const SWITCHED: u8 = 4;
/// The values of `Sealab-Wire`, at the place of their byte of ACCEPT minus 1.
const WIRES: [&str; 3] = ["h2c", "http/1.1", "frames"];
const HTTP_1: u8 = 2;
const CODES: [&str; 5] = [
    "invalid_argument",
    "not_found",
    "already_exists",
    "internal",
    "unavailable",
];

const MAX_CONNECT: usize = 11454;
const MAX_REST: usize = 1024;
const MAX_CALLER: usize = 1024;
const MAX_NAME: usize = 107;
const MAX_LABEL: usize = 1024;
const MAX_EARLY: usize = 8192;
const TRACE: usize = 55;
const MAX_MESSAGE: usize = 4096;
/// The head of a request or of an answer.
const MAX_HEAD: usize = 8 << 10;
/// The body of an answer of `/sys/service`, which holds up to 256
/// descriptions.
const MAX_BODY: usize = 16 << 20;
/// The bytes of the client that the lending bridge keeps beside those that it
/// sends to its Linker, for a set that it serves after a refusal.
const MAX_KEPT: usize = 64 << 10;

/// How long at most the bridge keeps the client of a delivery that it refused,
/// for the Linker to end the delivery.
pub const REFUSED_WAIT: Duration = Duration::from_secs(2);

/// Returns when the Linker ends a refused delivery, or after `wait`. The
/// caller holds the client until then: the Linker answers the client on a
/// descriptor of its own, and under gVisor a close here shuts the connection
/// down for the Linker too.
async fn refused(delivery: &Socket, wait: Duration) {
    let _ = tokio::time::timeout(wait, delivery.recv(&mut [0])).await;
}

/// Why a connection ended before its end: a line for the log, or nothing for
/// an end that a client or the peer made.
type Cut = Option<String>;

#[derive(Debug, PartialEq)]
enum Answer {
    Accept { wire: u8, task: String },
    Refuse { code: &'static str, message: String },
}

impl Answer {
    /// A REFUSE. A code outside the table of the protocol is `internal`, and
    /// the message is cut at its bound.
    fn refuse(code: &str, message: impl Into<String>) -> Answer {
        let mut message: String = message.into();
        let mut end = message.len().min(MAX_MESSAGE);
        while !message.is_char_boundary(end) {
            end -= 1;
        }
        message.truncate(end);
        let code = CODES.into_iter().find(|c| *c == code).unwrap_or("internal");
        Answer::Refuse { code, message }
    }

    fn encode(&self) -> Vec<u8> {
        let mut out = Vec::new();
        match self {
            Answer::Accept { wire, task } => {
                out.extend([ACCEPT, *wire]);
                string(&mut out, task.as_bytes());
            }
            Answer::Refuse { code, message } => {
                out.push(REFUSE);
                string(&mut out, code.as_bytes());
                string(&mut out, message.as_bytes());
            }
        }
        out
    }

    /// Reads the answer of the lending bridge. The error has the kind
    /// InvalidData for bytes that are no answer.
    async fn read(from: &mut (impl AsyncRead + Unpin)) -> io::Result<Answer> {
        let invalid = || io::Error::from(io::ErrorKind::InvalidData);
        match from.read_u8().await? {
            ACCEPT => {
                let wire = from.read_u8().await?;
                let task = text(read_string(from, 32).await?)?;
                if !(1..=WIRES.len()).contains(&usize::from(wire))
                    || !(task.is_empty() || is_id(&task))
                {
                    return Err(invalid());
                }
                Ok(Answer::Accept { wire, task })
            }
            REFUSE => {
                let code = text(read_string(from, 32).await?)?;
                let message = text(read_string(from, MAX_MESSAGE).await?)?;
                Ok(Answer::refuse(&code, message))
            }
            _ => Err(invalid()),
        }
    }
}

fn is_id(task: &str) -> bool {
    (1..=32).contains(&task.len())
        && task
            .bytes()
            .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit())
}

fn text(bytes: Vec<u8>) -> io::Result<String> {
    String::from_utf8(bytes).map_err(|_| io::ErrorKind::InvalidData.into())
}

fn string(out: &mut Vec<u8>, s: &[u8]) {
    // Each string here is within its bound, which is far below 64 KiB.
    out.extend((s.len() as u16).to_be_bytes());
    out.extend(s);
}

async fn read_string(from: &mut (impl AsyncRead + Unpin), max: usize) -> io::Result<Vec<u8>> {
    let len = usize::from(from.read_u16().await?);
    if len > max {
        return Err(io::ErrorKind::InvalidData.into());
    }
    let mut s = vec![0; len];
    from.read_exact(&mut s).await?;
    Ok(s)
}

/// What the bridges pass of a CONNECT.
struct Ask<'a> {
    rest: &'a [u8],
    caller: &'a [u8],
    trace: &'a [u8],
    early: &'a [u8],
}

/// The fields of a CONNECT, or nothing for one that is cut or breaks a bound.
fn parse(message: &[u8]) -> Option<Ask<'_>> {
    fn take<'a>(from: &mut &'a [u8], len: usize) -> Option<&'a [u8]> {
        let (part, after) = from.split_at_checked(len)?;
        *from = after;
        Some(part)
    }
    fn field<'a>(from: &mut &'a [u8], max: usize) -> Option<&'a [u8]> {
        let len = take(from, 2)?;
        let len = usize::from(u16::from_be_bytes([len[0], len[1]]));
        take(from, len).filter(|s| s.len() <= max)
    }
    let mut from = message;
    take(&mut from, 1 + 16)?;
    let trace = take(&mut from, TRACE)?;
    let speaker = take(&mut from, 1)?[0];
    let caller = field(&mut from, MAX_CALLER).filter(|s| !s.is_empty())?;
    field(&mut from, MAX_NAME).filter(|s| !s.is_empty())?;
    let rest = field(&mut from, MAX_REST)?;
    field(&mut from, MAX_LABEL)?;
    let early = field(&mut from, MAX_EARLY)?;
    (speaker <= 1 && from.is_empty()).then_some(Ask {
        rest,
        caller,
        trace,
        early,
    })
}

/// Copies to the end, and passes the end on. An error of the read is a cut. An
/// error of the write means that the reader left: the other direction can
/// still have an answer for this end, so it is no cut. `kept` gets each byte,
/// up to MAX_KEPT.
async fn forward(
    from: &mut (impl AsyncRead + Unpin),
    to: &mut (impl AsyncWrite + Unpin),
    mut kept: Option<&mut Vec<u8>>,
) -> Result<(), Cut> {
    let mut buf = vec![0; 16 << 10];
    loop {
        let n = from.read(&mut buf).await.map_err(|_| None)?;
        if n == 0 {
            let _ = to.shutdown().await;
            return Ok(());
        }
        if let Some(kept) = kept.as_deref_mut().filter(|k| k.len() < MAX_KEPT) {
            kept.extend(&buf[..n]);
        }
        if to.write_all(&buf[..n]).await.is_err() {
            return Ok(());
        }
    }
}

/// One delivery of the Linker of the borrowing host. `open` gives a new stream
/// of the link, or why there is none. `wait` bounds the wait after a refusal.
pub async fn deliver(
    delivery: Socket,
    open: impl Future<Output = Result<(SendStream, RecvStream), String>>,
    wait: Duration,
) -> Result<(), String> {
    let mut buf = vec![0; MAX_CONNECT];
    let packet = delivery
        .recv(&mut buf)
        .await
        .map_err(|e| format!("read a delivery: {e}"))?;
    let message = &buf[..packet.len.min(buf.len())];
    match message.first() {
        None => return Ok(()),
        Some(&CONNECT) => {}
        Some(kind) => return Err(format!("closed a delivery with the unknown type {kind}")),
    }
    let ask = parse(message).filter(|_| !packet.cut);
    let ask = ask.ok_or("closed a delivery whose CONNECT is cut or breaks a bound")?;
    let [fd] = <[OwnedFd; 1]>::try_from(packet.fds).map_err(|fds| {
        format!(
            "closed a delivery with {} descriptors in the place of one",
            fds.len()
        )
    })?;
    let client = std::os::unix::net::UnixStream::from(fd);
    let client = client
        .set_nonblocking(true)
        .and_then(|()| UnixStream::from_std(client));
    let mut client = client.map_err(|e| format!("take the client of a delivery: {e}"))?;

    // The Linker closes a delivery that it no longer wants, and then no
    // answer and no stream is of use.
    let mut none = [0];
    let stream = tokio::select! {
        stream = open => stream,
        _ = delivery.recv(&mut none) => return Ok(()),
    };
    let (mut send, mut recv) = match stream {
        Ok(stream) => stream,
        Err(reason) => {
            let why = format!(
                "the bridge has no link to its peer: {}",
                crate::plain(&reason)
            );
            let _ = delivery
                .send(&Answer::refuse("unavailable", why).encode())
                .await;
            refused(&delivery, wait).await;
            return Ok(());
        }
    };
    let mut header = vec![CONNECT];
    for field in [ask.rest, ask.caller, ask.trace, ask.early] {
        string(&mut header, field);
    }
    let (mut from, mut to) = client.split();
    let mut refusal = None;
    let up = async {
        send.write_all(&header).await.map_err(|_| None)?;
        forward(&mut from, &mut send, None).await
    };
    let down = async {
        let answer = tokio::select! {
            answer = Answer::read(&mut recv) => answer,
            _ = delivery.recv(&mut none) => return Err(None),
        };
        let answer = answer.unwrap_or_else(|e| match e.kind() {
            io::ErrorKind::InvalidData => {
                Answer::refuse("internal", "the far bridge gave no answer of connect/v1")
            }
            _ => Answer::refuse(
                "unavailable",
                "the link ended before the far bridge answered",
            ),
        });
        delivery.send(&answer.encode()).await.map_err(|_| None)?;
        if matches!(answer, Answer::Refuse { .. }) {
            // The wait comes when the stream has ended: a refused connection
            // holds no stream of the link.
            refusal = Some(delivery);
            return Err(None);
        }
        let mut kind = [0];
        match delivery.recv(&mut kind).await {
            Ok(packet) if !packet.cut && packet.len == 1 && kind[0] == SWITCHED => {}
            Ok(packet) if packet.len > 0 => {
                return Err(Some(format!(
                    "closed a delivery with the unknown type {}",
                    kind[0]
                )));
            }
            _ => return Err(None),
        }
        drop(delivery);
        forward(&mut recv, &mut to, None).await
    };
    let ended = tokio::try_join!(up, down);
    if let Err(cut) = ended {
        let _ = send.reset(1u32.into());
        let _ = recv.stop(1u32.into());
        if let Some(delivery) = refusal {
            refused(&delivery, wait).await;
        }
        if let Some(line) = cut {
            return Err(line);
        }
    }
    Ok(())
}

/// The request of the borrowing bridge, after its byte CONNECT.
struct Request {
    rest: String,
    caller: String,
    trace: String,
    early: Vec<u8>,
}

impl Request {
    async fn read(from: &mut RecvStream) -> io::Result<Request> {
        Ok(Request {
            rest: text(read_string(from, MAX_REST).await?)?,
            caller: text(read_string(from, MAX_CALLER).await?)?,
            trace: text(read_string(from, TRACE).await?)?,
            early: read_string(from, MAX_EARLY).await?,
        })
    }

    /// Whether the rest and the caller can stand in the head of an ask: the
    /// peer must add no header and no request to it.
    fn fits(&self) -> bool {
        let part = |p: &str| {
            !matches!(p, "" | "." | "..")
                && p.bytes()
                    .all(|b| b.is_ascii_graphic() && b != b'%' && b != b'?')
        };
        let rest = self.rest.is_empty()
            || self
                .rest
                .strip_prefix('/')
                .is_some_and(|r| r.split('/').all(part));
        rest && !self.caller.is_empty() && printable(&self.caller)
    }

    /// The head of an ask of the lending Linker.
    fn ask(&self, path: &str) -> String {
        let trace = match self.trace.len() == TRACE && printable(&self.trace) {
            true => format!("Traceparent: {}\r\n", self.trace),
            false => String::new(),
        };
        format!(
            "GET {path} HTTP/1.1\r\nHost: sealab\r\nConnection: Upgrade\r\nUpgrade: sealab-connect/1\r\n{trace}Sealab-Caller-Label: {}\r\n\r\n",
            self.caller
        )
    }
}

fn printable(s: &str) -> bool {
    s.bytes().all(|b| (b' '..=b'~').contains(&b))
}

/// One connection that the borrowing bridge sends, after its byte CONNECT, to
/// the Linker whose socket is `socket`.
pub async fn lend(socket: Option<&Path>, mut send: SendStream, mut recv: RecvStream) {
    let Ok(request) = Request::read(&mut recv).await else {
        let _ = send.reset(1u32.into());
        return;
    };
    let Some(socket) = socket else {
        return reply(
            send,
            Answer::refuse("unavailable", "the far bridge has no --connect"),
        )
        .await;
    };
    if !request.fits() {
        let why = "the far bridge cannot ask for this rest or this caller";
        return reply(send, Answer::refuse("invalid_argument", why)).await;
    }
    let mut kept = request.early.clone();
    if request.rest.is_empty() {
        return match list(socket, &request).await {
            Ok(set) => serve_set(set, kept, recv, send).await,
            Err(refusal) => reply(send, refusal).await,
        };
    }
    match ask(socket, &request, &mut kept, &mut recv, &mut send).await {
        Ok(None) => {}
        Ok(Some(refusal)) => {
            if matches!(
                refusal,
                Answer::Refuse {
                    code: "not_found",
                    ..
                }
            ) && let Some(set) = describe(socket, &request).await
            {
                return serve_set(set, kept, recv, send).await;
            }
            reply(send, refusal).await;
        }
        Err(_) => {
            let _ = send.reset(1u32.into());
            let _ = recv.stop(1u32.into());
        }
    }
}

async fn reply(mut send: SendStream, answer: Answer) {
    let _ = send.write_all(&answer.encode()).await;
    let _ = send.finish();
}

/// Asks the Linker for the rest, and copies both ways after its `101`. The
/// client's bytes go to the Linker at once: the Linker of `/sys/task/Run`
/// reads some before it answers. Gives the refusal of the Linker, or nothing
/// for a connection that ended.
async fn ask(
    socket: &Path,
    request: &Request,
    kept: &mut Vec<u8>,
    recv: &mut RecvStream,
    send: &mut SendStream,
) -> Result<Option<Answer>, Cut> {
    let linker = match UnixStream::connect(socket).await {
        Ok(linker) => linker,
        Err(e) => return Ok(Some(unreached(socket, e))),
    };
    let (mut from, mut to) = linker.into_split();
    // A write that fails leaves the answer to read.
    let _ = to.write_all(request.ask(&request.rest).as_bytes()).await;
    let _ = to.write_all(kept).await;
    let up = forward(recv, &mut to, Some(kept));
    tokio::pin!(up);
    let mut up_ended = false;
    let mut after = Vec::new();
    let head = {
        let head = read_head(&mut from, &mut after);
        tokio::pin!(head);
        loop {
            tokio::select! {
                head = &mut head => break head,
                ended = &mut up, if !up_ended => {
                    ended?;
                    up_ended = true;
                }
                _ = send.stopped() => return Err(None),
            }
        }
    };
    let Ok(head) = head else {
        return Ok(Some(Answer::refuse(
            "unavailable",
            "the far Linker ended the ask with no answer",
        )));
    };
    if status(&head) != 101 {
        return Ok(Some(refusal(&head, &mut from, &mut after).await));
    }
    let wire =
        header(&head, "Sealab-Wire").and_then(|w| WIRES.iter().position(|known| *known == w));
    let Some(wire) = wire else {
        return Ok(Some(Answer::refuse(
            "internal",
            "the far Linker named no wire that the bridge knows",
        )));
    };
    let task = header(&head, "Task-Id")
        .filter(|t| is_id(t))
        .unwrap_or_default();
    let accept = Answer::Accept {
        wire: wire as u8 + 1,
        task: task.into(),
    };
    let down = async {
        send.write_all(&accept.encode()).await.map_err(|_| None)?;
        send.write_all(&after).await.map_err(|_| None)?;
        forward(&mut from, send, None).await
    };
    let up = async {
        match up_ended {
            true => Ok(()),
            false => up.await,
        }
    };
    tokio::try_join!(up, down)?;
    Ok(None)
}

fn unreached(socket: &Path, e: io::Error) -> Answer {
    Answer::refuse(
        "unavailable",
        format!("the far bridge: connect to {}: {e}", socket.display()),
    )
}

/// Reads to the end of a head of HTTP, and leaves what follows it in `buf`.
async fn read_head(from: &mut (impl AsyncRead + Unpin), buf: &mut Vec<u8>) -> io::Result<String> {
    loop {
        if let Some(at) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
            return text(buf.drain(..at + 4).collect());
        }
        more(from, buf, MAX_HEAD).await?;
    }
}

/// Reads more bytes to `buf`, which holds at most `max` before the read.
async fn more(
    from: &mut (impl AsyncRead + Unpin),
    buf: &mut Vec<u8>,
    max: usize,
) -> io::Result<()> {
    let mut piece = [0; 4096];
    if buf.len() > max {
        return Err(io::ErrorKind::InvalidData.into());
    }
    let n = from.read(&mut piece).await?;
    if n == 0 {
        return Err(io::ErrorKind::UnexpectedEof.into());
    }
    buf.extend(&piece[..n]);
    Ok(())
}

fn status(head: &str) -> u16 {
    head.split(' ')
        .nth(1)
        .and_then(|s| s.parse().ok())
        .unwrap_or(0)
}

fn header<'a>(head: &'a str, name: &str) -> Option<&'a str> {
    let fields = head.lines().skip(1).filter_map(|line| line.split_once(':'));
    fields
        .into_iter()
        .find(|(n, _)| n.eq_ignore_ascii_case(name))
        .map(|(_, v)| v.trim())
}

/// The body of the answer with the head, of at most MAX_BODY bytes.
async fn body(
    head: &str,
    from: &mut (impl AsyncRead + Unpin),
    buf: &mut Vec<u8>,
) -> io::Result<Vec<u8>> {
    let invalid = || io::Error::from(io::ErrorKind::InvalidData);
    if header(head, "Transfer-Encoding").is_some_and(|t| t.eq_ignore_ascii_case("chunked")) {
        let mut body = Vec::new();
        loop {
            let end = loop {
                match buf.windows(2).position(|w| w == b"\r\n") {
                    Some(at) => break at,
                    None => more(from, buf, MAX_HEAD).await?,
                }
            };
            let size = str::from_utf8(&buf[..end])
                .ok()
                .and_then(|l| l.split(';').next());
            let size = size
                .and_then(|s| usize::from_str_radix(s.trim(), 16).ok())
                .ok_or_else(invalid)?;
            buf.drain(..end + 2);
            if size == 0 {
                return Ok(body);
            }
            if size > MAX_BODY - body.len() {
                return Err(invalid());
            }
            while buf.len() < size + 2 {
                more(from, buf, size + 2).await?;
            }
            body.extend(buf.drain(..size));
            buf.drain(..2);
        }
    }
    let length = header(head, "Content-Length")
        .map(|l| l.parse::<usize>().map_err(|_| invalid()))
        .transpose()?;
    if length.is_some_and(|l| l > MAX_BODY) {
        return Err(invalid());
    }
    while length.is_none_or(|l| buf.len() < l) {
        match more(from, buf, MAX_BODY).await {
            Err(e) if e.kind() == io::ErrorKind::UnexpectedEof && length.is_none() => break,
            read => read?,
        }
    }
    buf.truncate(length.unwrap_or(buf.len()));
    Ok(std::mem::take(buf))
}

/// The REFUSE for an answer of the Linker that is a refusal.
async fn refusal(head: &str, from: &mut (impl AsyncRead + Unpin), buf: &mut Vec<u8>) -> Answer {
    let value: Option<Value> = body(head, from, buf)
        .await
        .ok()
        .and_then(|b| serde_json::from_slice(&b).ok());
    let member = |name| {
        value
            .as_ref()
            .and_then(|v| v.get(name))
            .and_then(Value::as_str)
    };
    match (member("code"), member("message")) {
        (Some(code), message) => Answer::refuse(code, message.unwrap_or_default()),
        _ => Answer::refuse(
            "internal",
            format!("the far Linker answered {} with no refusal", status(head)),
        ),
    }
}

/// Calls an endpoint of `/sys/service` of the lending realm, on a connection
/// of its own.
async fn service(
    socket: &Path,
    request: &Request,
    endpoint: &str,
    input: Value,
) -> Result<Value, Answer> {
    let broken = |e: io::Error| {
        Answer::refuse(
            "unavailable",
            format!("the far bridge: call /sys/service/{endpoint}: {e}"),
        )
    };
    let mut conn = UnixStream::connect(socket)
        .await
        .map_err(|e| unreached(socket, e))?;
    let mut buf = Vec::new();
    conn.write_all(request.ask("/sys/service").as_bytes())
        .await
        .map_err(broken)?;
    let head = read_head(&mut conn, &mut buf).await.map_err(broken)?;
    if status(&head) != 101 {
        return Err(refusal(&head, &mut conn, &mut buf).await);
    }
    let input = input.to_string();
    let call = format!(
        "POST /{endpoint} HTTP/1.1\r\nHost: sealab\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{input}",
        input.len()
    );
    conn.write_all(call.as_bytes()).await.map_err(broken)?;
    let head = read_head(&mut conn, &mut buf).await.map_err(broken)?;
    if status(&head) != 200 {
        return Err(refusal(&head, &mut conn, &mut buf).await);
    }
    let answer = body(&head, &mut conn, &mut buf).await.map_err(broken)?;
    serde_json::from_slice(&answer).map_err(|e| broken(e.into()))
}

/// The members of an entry of `from` that an entry of a set keeps.
fn entry(from: &Value, members: &[&str]) -> Map<String, Value> {
    let kept = members
        .iter()
        .filter_map(|m| Some((m.to_string(), from.get(m)?.clone())));
    kept.collect()
}

fn set_of(entries: impl IntoIterator<Item = (String, Map<String, Value>)>) -> String {
    let entries = entries.into_iter().map(|(name, mut entry)| {
        entry.insert("service".into(), name.into());
        Value::Object(entry)
    });
    json!({"entries": entries.collect::<Vec<_>>()}).to_string()
}

/// The set of everything that the lending realm holds: one entry for each
/// first part of the paths of `List`.
async fn list(socket: &Path, request: &Request) -> Result<String, Answer> {
    let list = service(socket, request, "List", json!({})).await?;
    let mut set = BTreeMap::<String, Map<String, Value>>::new();
    for held in list
        .get("services")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
    {
        let Some(path) = held
            .get("service")
            .and_then(Value::as_str)
            .and_then(|p| p.strip_prefix('/'))
        else {
            continue;
        };
        let (name, below) = match path.split_once('/') {
            Some((name, _)) => (name, true),
            None => (path, held.get("set") == Some(&Value::Bool(true))),
        };
        let entry_of_name = set.entry(name.into()).or_default();
        if below {
            *entry_of_name = Map::from_iter([("set".into(), true.into())]);
        } else if !entry_of_name.contains_key("set") {
            *entry_of_name = entry(held, &["protocol", "error"]);
        }
    }
    Ok(set_of(set))
}

/// The set that the rest names in the lending realm, or nothing when `Describe`
/// gives no set.
async fn describe(socket: &Path, request: &Request) -> Option<String> {
    let answer = service(
        socket,
        request,
        "Describe",
        json!({"service": request.rest}),
    )
    .await
    .ok()?;
    let entries = answer.get("entries")?.as_array()?;
    Some(set_of(entries.iter().filter_map(|held| {
        let name = held.get("service")?.as_str()?.rsplit('/').next()?;
        Some((name.into(), entry(held, &["protocol", "set", "error"])))
    })))
}

/// Accepts the connection with `http/1.1`, and answers `GET /` on it with the
/// set. `kept` is what the client sent so far.
async fn serve_set(set: String, kept: Vec<u8>, recv: RecvStream, mut send: SendStream) {
    let accept = Answer::Accept {
        wire: HTTP_1,
        task: String::new(),
    };
    if send.write_all(&accept.encode()).await.is_err() {
        return;
    }
    let mut from = AsyncReadExt::chain(Cursor::new(kept), recv);
    let mut buf = Vec::new();
    while let Ok(head) = read_head(&mut from, &mut buf).await {
        let found = head.starts_with("GET / HTTP/1.");
        let (status, close, body) = match found {
            true => ("200 OK", "", set.as_str()),
            false => (
                "404 Not Found",
                "Connection: close\r\n",
                r#"{"code":"not_found","message":"not found"}"#,
            ),
        };
        let answer = format!(
            "HTTP/1.1 {status}\r\nContent-Type: application/json\r\nContent-Length: {}\r\n{close}\r\n{body}",
            body.len()
        );
        if send.write_all(answer.as_bytes()).await.is_err() || !found {
            break;
        }
    }
    let _ = send.finish();
}
