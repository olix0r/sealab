//! A walker over the first bytes of a TCP connection. It finds the server name
//! of a TLS ClientHello (RFC 8446, section 4.1.2; RFC 6066, section 3).

#![forbid(unsafe_code)]

use crate::name::Name;

/// The extension `encrypted_client_hello`. It can hold a second ClientHello
/// with a server name of its own, which only the server can read.
const ENCRYPTED_CLIENT_HELLO: usize = 0xfe0d;

/// The gate looks at no more than this many first bytes.
pub const MAX: usize = 16 * 1024;

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Found {
    /// A whole ClientHello with this server name.
    Name(Name),
    /// A whole ClientHello with no server name.
    NoName,
    /// A whole ClientHello with `encrypted_client_hello`, and with the server
    /// name that stands in the open, when it has one.
    Encrypted(Option<Name>),
    /// These bytes start no ClientHello that the walker accepts.
    NotHello,
    /// A ClientHello may follow from more bytes.
    More,
}

struct Reader<'a>(&'a [u8]);

impl<'a> Reader<'a> {
    fn take(&mut self, count: usize) -> Option<&'a [u8]> {
        if count > self.0.len() {
            return None;
        }
        let (head, rest) = self.0.split_at(count);
        self.0 = rest;
        Some(head)
    }

    fn u8(&mut self) -> Option<usize> {
        self.take(1).map(|b| b[0] as usize)
    }

    fn u16(&mut self) -> Option<usize> {
        self.take(2).map(|b| (b[0] as usize) << 8 | b[1] as usize)
    }

    fn is_empty(&self) -> bool {
        self.0.is_empty()
    }
}

/// Walks the records of `bytes`. A ClientHello may span more than one record.
pub fn find(bytes: &[u8]) -> Found {
    let bytes = &bytes[..bytes.len().min(MAX)];
    let mut handshake: Vec<u8> = Vec::new();
    let mut rest = bytes;
    loop {
        if handshake.first().is_some_and(|kind| *kind != 1) {
            return Found::NotHello;
        }
        if let [_, a, b, c, body @ ..] = handshake.as_slice() {
            let len = (*a as usize) << 16 | (*b as usize) << 8 | *c as usize;
            if len + 4 > MAX {
                return Found::NotHello;
            }
            if let Some(body) = body.get(..len) {
                return walk(body).unwrap_or(Found::NotHello);
            }
        }
        // The next record: type handshake, version 3.x, and a length.
        let head = &rest[..rest.len().min(5)];
        if head.first().is_some_and(|kind| *kind != 22)
            || head.get(1).is_some_and(|major| *major != 3)
        {
            return Found::NotHello;
        }
        let [_, _, _, hi, lo] = head else {
            return Found::More;
        };
        let len = (*hi as usize) << 8 | *lo as usize;
        if len == 0 || len > 16384 {
            return Found::NotHello;
        }
        let Some(payload) = rest.get(5..5 + len) else {
            return Found::More;
        };
        handshake.extend_from_slice(payload);
        rest = &rest[5 + len..];
    }
}

/// Walks the body of a ClientHello. `None` is a length that lies.
fn walk(body: &[u8]) -> Option<Found> {
    let mut r = Reader(body);
    r.take(2 + 32)?;
    let session = r.u8()?;
    if session > 32 {
        return None;
    }
    r.take(session)?;
    let suites = r.u16()?;
    if suites < 2 || suites % 2 != 0 {
        return None;
    }
    r.take(suites)?;
    let compressions = r.u8()?;
    if compressions < 1 {
        return None;
    }
    r.take(compressions)?;
    if r.is_empty() {
        return Some(Found::NoName);
    }
    let len = r.u16()?;
    let mut extensions = Reader(r.take(len)?);
    if !r.is_empty() {
        return None;
    }
    let mut found = None;
    let mut encrypted = false;
    while !extensions.is_empty() {
        let kind = extensions.u16()?;
        let len = extensions.u16()?;
        let data = extensions.take(len)?;
        if kind == 0 {
            if found.is_some() {
                return None;
            }
            found = Some(server_name(data)?);
        }
        encrypted |= kind == ENCRYPTED_CLIENT_HELLO;
    }
    Some(match found {
        name if encrypted => Found::Encrypted(name),
        Some(name) => Found::Name(name),
        None => Found::NoName,
    })
}

/// Reads the extension `server_name`: a list with one name of type `host_name`.
///
/// RFC 6066 gives the name no final dot. `Name::from_bytes` takes one away, as
/// a DNS question needs. The far side reads the bytes of the task and not the
/// `Name`, and can take such a name for another one. So it is no name here.
fn server_name(data: &[u8]) -> Option<Name> {
    let mut r = Reader(data);
    let len = r.u16()?;
    let mut list = Reader(r.take(len)?);
    if !r.is_empty() {
        return None;
    }
    let mut found = None;
    while !list.is_empty() {
        let kind = list.u8()?;
        let len = list.u16()?;
        let name = list.take(len)?;
        if kind == 0 {
            if found.is_some() {
                return None;
            }
            if name.ends_with(b".") {
                return None;
            }
            found = Some(Name::from_bytes(name)?);
        }
    }
    found
}

#[cfg(test)]
pub mod tests {
    use super::*;

    fn len16(body: &[u8]) -> Vec<u8> {
        [&(body.len() as u16).to_be_bytes()[..], body].concat()
    }

    pub fn sni_extension(name: &[u8]) -> Vec<u8> {
        let entry = [&[0u8][..], &len16(name)].concat();
        [&[0u8, 0][..], &len16(&len16(&entry))].concat()
    }

    /// The body of a ClientHello with these extensions, or with no extension block.
    pub fn body(extensions: Option<&[u8]>) -> Vec<u8> {
        let mut b = vec![3, 3];
        b.extend([7u8; 32]);
        b.push(4);
        b.extend([9u8; 4]);
        b.extend(len16(&[0x13, 0x01, 0x13, 0x02]));
        b.extend([1, 0]);
        if let Some(extensions) = extensions {
            b.extend(len16(extensions));
        }
        b
    }

    fn handshake(body: &[u8]) -> Vec<u8> {
        let len = (body.len() as u32).to_be_bytes();
        [&[1u8, len[1], len[2], len[3]][..], body].concat()
    }

    fn record(payload: &[u8]) -> Vec<u8> {
        [&[22u8, 3, 1][..], &len16(payload)].concat()
    }

    /// One record with a ClientHello that names `name`, among other extensions.
    pub fn hello(name: &str) -> Vec<u8> {
        let padding = [&[0u8, 21][..], &len16(&[0; 40])].concat();
        let versions = [&[0u8, 43][..], &len16(&[2, 3, 4])].concat();
        let extensions = [padding, sni_extension(name.as_bytes()), versions].concat();
        record(&handshake(&body(Some(&extensions))))
    }

    /// A ClientHello with `encrypted_client_hello`, and with `name` in the open.
    pub fn ech_hello(name: Option<&str>) -> Vec<u8> {
        let ech = [&[0xfeu8, 0x0d][..], &len16(&[0; 40])].concat();
        let named = name.map_or_else(Vec::new, |name| sni_extension(name.as_bytes()));
        record(&handshake(&body(Some(&[ech, named].concat()))))
    }

    fn name(text: &str) -> Found {
        Found::Name(Name::parse(text).unwrap())
    }

    #[test]
    fn finds_the_name() {
        assert_eq!(find(&hello("api.example.com")), name("api.example.com"));
        assert_eq!(find(&hello("API.Example.COM")), name("api.example.com"));
        // Bytes after the hello are not the walker's.
        assert_eq!(
            find(&[hello("a.example"), vec![23, 3, 3, 0, 1, 0]].concat()),
            name("a.example")
        );
    }

    #[test]
    fn no_name() {
        assert_eq!(find(&record(&handshake(&body(None)))), Found::NoName);
        assert_eq!(find(&record(&handshake(&body(Some(&[]))))), Found::NoName);
        let other = [&[0u8, 43][..], &len16(&[2, 3, 4])].concat();
        assert_eq!(
            find(&record(&handshake(&body(Some(&other))))),
            Found::NoName
        );
    }

    #[test]
    fn each_prefix_needs_more() {
        let whole = hello("a.example");
        for cut in 0..whole.len() {
            assert_eq!(find(&whole[..cut]), Found::More, "{cut}");
        }
    }

    #[test]
    fn a_hello_over_several_records() {
        let message = handshake(&body(Some(&sni_extension(b"a.example"))));
        for cut in 1..message.len() {
            let two = [record(&message[..cut]), record(&message[cut..])].concat();
            assert_eq!(find(&two), name("a.example"), "{cut}");
            assert_eq!(find(&two[..two.len() - 1]), Found::More, "{cut}");
        }
        let bytes: Vec<u8> = message.iter().flat_map(|b| record(&[*b])).collect();
        assert_eq!(find(&bytes), name("a.example"));
    }

    #[test]
    fn not_a_hello() {
        for bytes in [
            &b"GET / HTTP/1.1\r\nHost: a.example\r\n\r\n"[..],
            b"SSH-2.0-OpenSSH_9.9\r\n",
            b"\x16",
            b"\x17\x03\x03\x00\x01\x00",
            b"\x16\x02\x00\x00\x01\x00",
            b"\x16\x03\x01\x00\x00",
            b"\x16\x03\x01\x40\x01",
            b"\x16\x03\x01\xff\xff",
            // A ServerHello.
            b"\x16\x03\x03\x00\x04\x02\x00\x00\x00",
            // A handshake that claims more than the walker reads.
            b"\x16\x03\x03\x00\x04\x01\x00\x40\x00",
            b"\x16\x03\x03\x00\x04\x01\xff\xff\xff",
        ] {
            let found = find(bytes);
            assert!(
                found == Found::NotHello || (bytes.len() == 1 && found == Found::More),
                "{bytes:?}: {found:?}"
            );
        }
        assert_eq!(find(b"\x16"), Found::More);
        assert_eq!(find(b"G"), Found::NotHello);
    }

    #[test]
    fn lengths_that_lie() {
        let good = sni_extension(b"a.example");
        // Each length field of the name extension, one too long and one too short.
        for at in [3usize, 5, 8] {
            for delta in [1i8, -1] {
                let mut bad = good.clone();
                bad[at] = bad[at].wrapping_add_signed(delta);
                assert_eq!(
                    find(&record(&handshake(&body(Some(&bad))))),
                    Found::NotHello,
                    "{at} {delta}"
                );
            }
        }
        // The block of extensions is shorter or longer than its length says.
        let mut b = body(Some(&good));
        let at = b.len() - good.len() - 1;
        b[at] += 1;
        assert_eq!(find(&record(&handshake(&b))), Found::NotHello);
        b[at] -= 2;
        assert_eq!(find(&record(&handshake(&b))), Found::NotHello);
        // Two name extensions, two names, a bad name, an empty list.
        let twice = [good.clone(), good.clone()].concat();
        assert_eq!(
            find(&record(&handshake(&body(Some(&twice))))),
            Found::NotHello
        );
        let entry = [&[0u8][..], &len16(b"a.example")].concat();
        let two_names = [
            &[0u8, 0][..],
            &len16(&len16(&[entry.clone(), entry].concat())),
        ]
        .concat();
        assert_eq!(
            find(&record(&handshake(&body(Some(&two_names))))),
            Found::NotHello
        );
        for bad in [
            &b"a..example"[..],
            b"",
            b"1.2.3.4",
            b"a.example\0",
            // A final dot, which an allowance's text and a DNS question treat
            // by rules of their own.
            b"a.example.",
            b"a.example..",
            b".",
            b"b\xc3\xbccher.example",
        ] {
            assert_eq!(
                find(&record(&handshake(&body(Some(&sni_extension(bad)))))),
                Found::NotHello,
                "{bad:?}"
            );
        }
        let empty = [&[0u8, 0][..], &len16(&len16(&[]))].concat();
        assert_eq!(
            find(&record(&handshake(&body(Some(&empty))))),
            Found::NotHello
        );
        // The body ends inside each fixed part.
        let whole = body(Some(&good));
        for cut in 0..whole.len() - good.len() - 2 {
            assert_eq!(
                find(&record(&handshake(&whole[..cut]))),
                Found::NotHello,
                "{cut}"
            );
        }
        // Bytes after the extensions, inside the handshake.
        let trailing = [whole.clone(), vec![0]].concat();
        assert_eq!(find(&record(&handshake(&trailing))), Found::NotHello);
    }

    #[test]
    fn oversized_and_noise() {
        // A hello that ends beyond the limit is no hello, before its end arrives.
        let big = [&[0u8, 21][..], &len16(&vec![0; 16400])].concat();
        let extensions = [big, sni_extension(b"a.example")].concat();
        let message = handshake(&body(Some(&extensions)));
        let bytes: Vec<u8> = message.chunks(4000).flat_map(record).collect();
        assert!(bytes.len() > MAX);
        assert_eq!(find(&bytes), Found::NotHello);
        assert_eq!(find(&bytes[..4005]), Found::NotHello);
        // The largest hello that the walker reads fills the limit.
        let fill = MAX - 4 - body(Some(&[])).len() - sni_extension(b"a.example").len() - 4 - 5 * 5;
        let big = [&[0u8, 21][..], &len16(&vec![0; fill])].concat();
        let message = handshake(&body(Some(&[big, sni_extension(b"a.example")].concat())));
        let bytes: Vec<u8> = message.chunks(4000).flat_map(record).collect();
        assert_eq!(bytes.len(), MAX);
        assert_eq!(find(&bytes), name("a.example"));
        assert_eq!(find(&bytes[..MAX - 1]), Found::More);
        assert_eq!(find(&vec![22u8; 100_000]), Found::NotHello);
        // No input panics: each byte of a good hello changed to each of a few values.
        let good = hello("a.example");
        for at in 0..good.len() {
            for value in [0u8, 1, 0x7f, 0x80, 0xff] {
                let mut bad = good.clone();
                bad[at] = value;
                let _ = find(&bad);
            }
        }
        let mut seed = 0x2545f4914f6cdd1du64;
        for _ in 0..2000 {
            let bytes: Vec<u8> = (0..300)
                .map(|_| {
                    seed ^= seed << 13;
                    seed ^= seed >> 7;
                    seed ^= seed << 17;
                    seed as u8
                })
                .collect();
            let _ = find(&bytes);
            let _ = find(&[&[22u8, 3, 3, 1, 0, 1, 0, 0, 252][..], &bytes].concat());
        }
    }

    /// A ClientHello that OpenSSL writes, when the image holds `openssl`.
    #[test]
    fn a_hello_of_openssl() {
        use std::io::Read;
        use std::process::{Command, Stdio};
        let listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let port = listener.local_addr().unwrap().port();
        let child = Command::new("openssl")
            .args([
                "s_client",
                "-connect",
                &format!("127.0.0.1:{port}"),
                "-servername",
                "OpenSSL.Example.com",
            ])
            .stdin(Stdio::piped())
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn();
        let Ok(mut child) = child else {
            eprintln!("skip: no openssl in this image");
            return;
        };
        let (mut stream, _) = listener.accept().unwrap();
        stream
            .set_read_timeout(Some(std::time::Duration::from_secs(10)))
            .unwrap();
        let mut bytes = Vec::new();
        let mut buf = [0u8; 4096];
        let found = loop {
            match find(&bytes) {
                Found::More => {}
                found => break found,
            }
            let n = stream.read(&mut buf).unwrap();
            assert!(n > 0, "openssl ends before its hello is whole");
            // Each prefix that the network gives is a prefix that the walker bears.
            bytes.extend_from_slice(&buf[..n]);
        };
        drop(stream);
        let _ = child.kill();
        let _ = child.wait();
        assert_eq!(found, name("openssl.example.com"));
    }
}
