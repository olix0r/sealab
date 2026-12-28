//! Each system call that needs `unsafe`. No function here reads a byte that a
//! task or a peer wrote: the payloads pass through as slices.

#![allow(unsafe_code)]

use std::ffi::{CStr, CString};
use std::fs::File;
use std::io;
use std::mem;
use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr, SocketAddrV4, SocketAddrV6};
use std::os::fd::{AsFd, AsRawFd, BorrowedFd, FromRawFd, OwnedFd, RawFd};
use std::os::unix::ffi::OsStrExt;
use std::os::unix::process::{CommandExt, ExitStatusExt};
use std::path::Path;
use std::process::{Child, Command, ExitStatus};
use std::ptr;
use std::time::Duration;

use libc::{c_int, c_void};

/// `IP_TRANSPARENT` and `IP_RECVORIGDSTADDR` of `linux/in.h`, and their kin of `linux/in6.h`.
pub const IP_TRANSPARENT: c_int = 19;
pub const IP_RECVORIGDSTADDR: c_int = 20;
pub const IPV6_RECVORIGDSTADDR: c_int = 74;
pub const IPV6_TRANSPARENT: c_int = 75;
pub const SOL_IP: c_int = libc::IPPROTO_IP;
pub const SOL_IPV6: c_int = libc::IPPROTO_IPV6;

/// Space for the control messages of one call, aligned as `cmsghdr` needs.
#[repr(C, align(8))]
struct Control([u8; 128]);

fn check(ret: c_int) -> io::Result<c_int> {
    if ret < 0 {
        Err(io::Error::last_os_error())
    } else {
        Ok(ret)
    }
}

/// A unix socket of `kind`, `SOCK_STREAM` or `SOCK_SEQPACKET`, that listens at
/// `path` with the mode 0666, and does not wait at an `accept`. The mode is
/// that of the socket's inode less the umask, which the caller sets to 0.
pub fn listen_unix(path: &std::path::Path, kind: c_int) -> io::Result<OwnedFd> {
    let socket = socket2::Socket::new(
        socket2::Domain::UNIX,
        socket2::Type::from(kind | libc::SOCK_NONBLOCK),
        None,
    )?;
    // SAFETY: the call takes integers alone.
    check(unsafe { libc::fchmod(socket.as_raw_fd(), 0o666) })?;
    socket.bind(&socket2::SockAddr::unix(path)?)?;
    socket.listen(64)?;
    Ok(socket.into())
}

/// The next connection of a listener, or `None` when none waits.
pub fn accept(listener: BorrowedFd<'_>) -> io::Result<Option<OwnedFd>> {
    // SAFETY: the kernel writes no address: both pointers are null.
    let fd = unsafe {
        libc::accept4(
            listener.as_raw_fd(),
            ptr::null_mut(),
            ptr::null_mut(),
            libc::SOCK_CLOEXEC,
        )
    };
    if fd < 0 {
        let error = io::Error::last_os_error();
        return match error.kind() {
            io::ErrorKind::WouldBlock
            | io::ErrorKind::ConnectionAborted
            | io::ErrorKind::Interrupted => Ok(None),
            _ => Err(error),
        };
    }
    // SAFETY: `fd` is a new descriptor that nothing else owns.
    Ok(Some(unsafe { OwnedFd::from_raw_fd(fd) }))
}

/// Writes what of `bytes` the stream takes now.
pub fn send_now(sock: BorrowedFd<'_>, bytes: &[u8]) -> io::Result<usize> {
    // SAFETY: the kernel reads `bytes.len()` bytes of `bytes`.
    let sent = unsafe {
        libc::send(
            sock.as_raw_fd(),
            bytes.as_ptr().cast(),
            bytes.len(),
            libc::MSG_NOSIGNAL | libc::MSG_DONTWAIT,
        )
    };
    usize::try_from(sent).map_err(|_| io::Error::last_os_error())
}

/// `recv` of one record that waits now, with its descriptors.
pub fn recv_record_now(sock: BorrowedFd<'_>, buf: &mut [u8]) -> io::Result<(usize, Vec<OwnedFd>)> {
    let got = receive(sock, buf, libc::MSG_DONTWAIT)?;
    if got.flags & libc::MSG_TRUNC != 0 {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            "a record is longer than any record",
        ));
    }
    Ok((got.len, got.passed))
}

/// Ends one direction of a connection, for each holder of its socket.
pub fn shutdown(sock: BorrowedFd<'_>, how: c_int) {
    // SAFETY: the call takes integers alone. A socket that has no peer any more
    // has no direction left to end.
    let _ = unsafe { libc::shutdown(sock.as_raw_fd(), how) };
}

/// Makes the directory `name` in `dir`, or finds it there.
pub fn mkdir_at(dir: BorrowedFd<'_>, name: &CStr) -> io::Result<()> {
    // SAFETY: the kernel reads the text at `name`, which ends with a zero.
    match check(unsafe {
        libc::syscall(libc::SYS_mkdirat, dir.as_raw_fd(), name.as_ptr(), 0o755u32) as c_int
    }) {
        Err(error) if error.kind() != io::ErrorKind::AlreadyExists => Err(error),
        _ => Ok(()),
    }
}

/// Sets the mask of the modes of new files to 0, so that a socket and a
/// directory have the modes that their makers give.
pub fn no_umask() {
    // SAFETY: the call takes an integer alone.
    unsafe { libc::umask(0) };
}

/// Sends one record with `sendmsg` that does not wait, and with it each
/// descriptor of `pass`.
pub fn send_now_with(
    sock: BorrowedFd<'_>,
    bytes: &[u8],
    pass: &[BorrowedFd<'_>],
) -> io::Result<()> {
    send_flags(sock, bytes, pass, libc::MSG_DONTWAIT)
}

/// The most descriptors that one record carries: the two sockets of an opening.
pub const MAX_PASSED: usize = 2;

/// The flags of `send`.
pub const SEND: c_int = libc::MSG_NOSIGNAL;

/// Sends one record with `sendmsg`, and with it each descriptor of `pass`.
pub fn send(sock: BorrowedFd<'_>, bytes: &[u8], pass: &[BorrowedFd<'_>]) -> io::Result<()> {
    send_flags(sock, bytes, pass, 0)
}

fn send_flags(
    sock: BorrowedFd<'_>,
    bytes: &[u8],
    pass: &[BorrowedFd<'_>],
    flags: c_int,
) -> io::Result<()> {
    if pass.len() > MAX_PASSED {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "a record carries two descriptors at most",
        ));
    }
    let mut iov = libc::iovec {
        iov_base: bytes.as_ptr() as *mut c_void,
        iov_len: bytes.len(),
    };
    let mut control = Control([0; 128]);
    // SAFETY: `msghdr` is plain data, and all zero is a valid value of it.
    let mut msg: libc::msghdr = unsafe { mem::zeroed() };
    msg.msg_iov = &mut iov;
    msg.msg_iovlen = 1;
    if !pass.is_empty() {
        let size = (pass.len() * mem::size_of::<c_int>()) as u32;
        // SAFETY: `control` is aligned, zeroed, and larger than the space of
        // `MAX_PASSED` descriptors, so the first header and its data lie inside it.
        unsafe {
            msg.msg_control = control.0.as_mut_ptr().cast();
            msg.msg_controllen = libc::CMSG_SPACE(size) as _;
            let header = libc::CMSG_FIRSTHDR(&msg);
            (*header).cmsg_level = libc::SOL_SOCKET;
            (*header).cmsg_type = libc::SCM_RIGHTS;
            (*header).cmsg_len = libc::CMSG_LEN(size) as _;
            let data = libc::CMSG_DATA(header).cast::<c_int>();
            for (i, fd) in pass.iter().enumerate() {
                ptr::write_unaligned(data.add(i), fd.as_raw_fd());
            }
        }
    }
    loop {
        // SAFETY: `msg` points at `iov` and `control`, which live to the end of
        // this function, and `iov` points at `bytes`. The kernel reads them only.
        let sent = unsafe { libc::sendmsg(sock.as_raw_fd(), &msg, SEND | flags) };
        if sent < 0 {
            let error = io::Error::last_os_error();
            if error.kind() == io::ErrorKind::Interrupted {
                continue;
            }
            return Err(error);
        }
        if sent as usize != bytes.len() {
            return Err(io::Error::new(io::ErrorKind::WriteZero, "a record was cut"));
        }
        return Ok(());
    }
}

/// The flags of `send_plain`.
pub const SEND_PLAIN: c_int = libc::MSG_NOSIGNAL;

/// Sends one record with `sendto` and a null address. A process whose filter
/// refuses `sendmsg` sends each record so.
pub fn send_plain(sock: BorrowedFd<'_>, bytes: &[u8]) -> io::Result<()> {
    loop {
        // SAFETY: the kernel reads `bytes.len()` bytes of `bytes`, which lives
        // to the end of this function.
        let sent = unsafe {
            libc::send(
                sock.as_raw_fd(),
                bytes.as_ptr().cast(),
                bytes.len(),
                SEND_PLAIN,
            )
        };
        if sent < 0 {
            let error = io::Error::last_os_error();
            if error.kind() == io::ErrorKind::Interrupted {
                continue;
            }
            return Err(error);
        }
        if sent as usize != bytes.len() {
            return Err(io::Error::new(io::ErrorKind::WriteZero, "a record was cut"));
        }
        return Ok(());
    }
}

/// What one `recvmsg` gave.
struct Received {
    len: usize,
    flags: c_int,
    from: Option<SocketAddr>,
    dst: Option<SocketAddr>,
    passed: Vec<OwnedFd>,
}

fn v4(addr: &libc::sockaddr_in) -> SocketAddr {
    let ip = Ipv4Addr::from(u32::from_be(addr.sin_addr.s_addr));
    SocketAddr::V4(SocketAddrV4::new(ip, u16::from_be(addr.sin_port)))
}

fn v6(addr: &libc::sockaddr_in6) -> SocketAddr {
    let ip = Ipv6Addr::from(addr.sin6_addr.s6_addr);
    SocketAddr::V6(SocketAddrV6::new(
        ip,
        u16::from_be(addr.sin6_port),
        0,
        addr.sin6_scope_id,
    ))
}

fn receive(sock: BorrowedFd<'_>, buf: &mut [u8], flags: c_int) -> io::Result<Received> {
    let mut iov = libc::iovec {
        iov_base: buf.as_mut_ptr().cast(),
        iov_len: buf.len(),
    };
    let mut control = Control([0; 128]);
    // SAFETY: both are plain data, and all zero is a valid value of each.
    let mut name: libc::sockaddr_storage = unsafe { mem::zeroed() };
    let mut msg: libc::msghdr = unsafe { mem::zeroed() };
    msg.msg_name = ptr::addr_of_mut!(name).cast();
    msg.msg_namelen = mem::size_of::<libc::sockaddr_storage>() as _;
    msg.msg_iov = &mut iov;
    msg.msg_iovlen = 1;
    msg.msg_control = control.0.as_mut_ptr().cast();
    msg.msg_controllen = control.0.len() as _;
    let len = loop {
        // SAFETY: `msg` points at `name`, `iov` and `control`, which live to the
        // end of this function, and `iov` points at `buf`, which is ours to write.
        let len =
            unsafe { libc::recvmsg(sock.as_raw_fd(), &mut msg, libc::MSG_CMSG_CLOEXEC | flags) };
        if len >= 0 {
            break len as usize;
        }
        let error = io::Error::last_os_error();
        if error.kind() != io::ErrorKind::Interrupted {
            return Err(error);
        }
    };
    let mut got = Received {
        len,
        flags: msg.msg_flags,
        from: None,
        dst: None,
        passed: Vec::new(),
    };
    // SAFETY: the kernel wrote `msg_namelen` bytes of an address into `name`, and
    // `sockaddr_storage` is as large and as aligned as each address type.
    unsafe {
        let family = name.ss_family as c_int;
        if family == libc::AF_INET
            && msg.msg_namelen as usize >= mem::size_of::<libc::sockaddr_in>()
        {
            got.from = Some(v4(&*ptr::addr_of!(name).cast::<libc::sockaddr_in>()));
        } else if family == libc::AF_INET6
            && msg.msg_namelen as usize >= mem::size_of::<libc::sockaddr_in6>()
        {
            got.from = Some(v6(&*ptr::addr_of!(name).cast::<libc::sockaddr_in6>()));
        }
    }
    // SAFETY: the kernel wrote `msg_controllen` bytes of whole control messages
    // into `control`. The CMSG macros walk inside that length. Each read checks
    // the length of the message's data first, and copies it out unaligned.
    unsafe {
        let mut header = libc::CMSG_FIRSTHDR(&msg);
        while !header.is_null() {
            let (level, kind) = ((*header).cmsg_level, (*header).cmsg_type);
            let data = libc::CMSG_DATA(header);
            let size = ((*header).cmsg_len as usize).saturating_sub(libc::CMSG_LEN(0) as usize);
            if level == libc::SOL_SOCKET && kind == libc::SCM_RIGHTS {
                for i in 0..size / mem::size_of::<c_int>() {
                    // The kernel made this descriptor for this process, and nothing
                    // else owns it.
                    let fd = OwnedFd::from_raw_fd(ptr::read_unaligned(data.cast::<c_int>().add(i)));
                    got.passed.push(fd);
                }
            } else if level == SOL_IP
                && kind == IP_RECVORIGDSTADDR
                && size >= mem::size_of::<libc::sockaddr_in>()
            {
                got.dst = Some(v4(&ptr::read_unaligned(data.cast::<libc::sockaddr_in>())));
            } else if level == SOL_IPV6
                && kind == IPV6_RECVORIGDSTADDR
                && size >= mem::size_of::<libc::sockaddr_in6>()
            {
                got.dst = Some(v6(&ptr::read_unaligned(data.cast::<libc::sockaddr_in6>())));
            }
            header = libc::CMSG_NXTHDR(&msg, header);
        }
    }
    Ok(got)
}

/// Receives one record, and each descriptor that came with it. A length of 0 is the end.
pub fn recv(sock: BorrowedFd<'_>, buf: &mut [u8]) -> io::Result<(usize, Vec<OwnedFd>)> {
    let got = receive(sock, buf, 0)?;
    if got.flags & libc::MSG_TRUNC != 0 {
        return Err(io::Error::new(
            io::ErrorKind::InvalidData,
            "a record is longer than any record",
        ));
    }
    Ok((got.len, got.passed))
}

/// Receives one datagram with its source, and with the destination that the task
/// wrote when the socket has the option `IP_RECVORIGDSTADDR` of its family.
pub fn recv_with_dst(
    sock: BorrowedFd<'_>,
    buf: &mut [u8],
) -> io::Result<(usize, Option<SocketAddr>, Option<SocketAddr>)> {
    let got = receive(sock, buf, 0)?;
    Ok((got.len, got.from, got.dst))
}

/// Takes one datagram that waits, and gives its source alone. The buffer
/// has no byte, so no byte of the payload reaches this process. `None` says
/// that no datagram waits.
pub fn drop_datagram(sock: BorrowedFd<'_>) -> io::Result<Option<SocketAddr>> {
    match receive(sock, &mut [], libc::MSG_DONTWAIT) {
        Ok(got) => Ok(got.from),
        Err(error) if error.kind() == io::ErrorKind::WouldBlock => Ok(None),
        Err(error) => Err(error),
    }
}

/// The flags of `send_datagram`.
pub const SEND_DATAGRAM: c_int = libc::MSG_NOSIGNAL | libc::MSG_DONTWAIT;

/// Sends one datagram with `sendmsg`: to `to`, or to the socket's own peer.
/// The opener's filter has `sendmsg` and no `sendto`.
pub fn send_datagram(sock: BorrowedFd<'_>, bytes: &[u8], to: Option<SocketAddr>) -> io::Result<()> {
    let to = to.map(socket2::SockAddr::from);
    let mut iov = libc::iovec {
        iov_base: bytes.as_ptr() as *mut c_void,
        iov_len: bytes.len(),
    };
    // SAFETY: `msghdr` is plain data, and all zero is a valid value of it.
    let mut msg: libc::msghdr = unsafe { mem::zeroed() };
    msg.msg_iov = &mut iov;
    msg.msg_iovlen = 1;
    if let Some(to) = &to {
        msg.msg_name = to.as_ptr() as *mut c_void;
        msg.msg_namelen = to.len();
    }
    // SAFETY: `msg` points at `iov` and at the address in `to`, which live to
    // the end of this function, and `iov` points at `bytes`. The kernel reads
    // them only.
    let sent = unsafe { libc::sendmsg(sock.as_raw_fd(), &msg, SEND_DATAGRAM) };
    if sent < 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(())
}

/// Takes one datagram of a connected socket with `recv`, which names no
/// address, and waits for none. An error of the socket comes back once.
pub fn recv_now(sock: BorrowedFd<'_>, buf: &mut [u8]) -> io::Result<usize> {
    // SAFETY: the kernel writes at most `buf.len()` bytes into `buf`, which
    // is ours to write.
    let len = unsafe {
        libc::recv(
            sock.as_raw_fd(),
            buf.as_mut_ptr().cast(),
            buf.len(),
            libc::MSG_DONTWAIT,
        )
    };
    if len < 0 {
        return Err(io::Error::last_os_error());
    }
    Ok(len as usize)
}

/// Waits until one of two sockets has a datagram or an error, for `limit` at
/// most. It says which of the two has one.
pub fn wait_to_read(
    a: BorrowedFd<'_>,
    b: BorrowedFd<'_>,
    limit: Duration,
) -> io::Result<(bool, bool)> {
    let [a, b] = wait_readable([Some(a), Some(b)], Some(limit))?;
    Ok((a, b))
}

/// What `wait_to_write` saw.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Waited {
    /// The socket takes bytes, or has an error that a send reports.
    Ready,
    /// The watched socket has an error: its peer reset it, or is gone.
    Broken,
    /// The watched socket is closed each way, with no error.
    Closed,
    /// The time passed, or a signal came.
    Nothing,
}

/// Waits until `to` takes bytes, for `limit` at most, and watches another
/// socket for an error meanwhile. A thread that sleeps in a plain write
/// learns of no reset of the socket that it reads.
pub fn wait_to_write(
    to: BorrowedFd<'_>,
    watched: Option<BorrowedFd<'_>>,
    limit: Duration,
) -> io::Result<Waited> {
    let mut fds = [
        libc::pollfd {
            fd: to.as_raw_fd(),
            events: libc::POLLOUT,
            revents: 0,
        },
        // The kernel reports an error and a close whatever the events are,
        // and skips a negative descriptor.
        libc::pollfd {
            fd: watched.map_or(-1, |fd| fd.as_raw_fd()),
            events: 0,
            revents: 0,
        },
    ];
    let limit = limit.as_millis().min(c_int::MAX as u128) as c_int;
    // SAFETY: `fds` holds two entries on this stack, and the count says so.
    let ready = unsafe { libc::poll(fds.as_mut_ptr(), 2, limit) };
    if ready < 0 {
        let error = io::Error::last_os_error();
        return match error.kind() {
            io::ErrorKind::Interrupted => Ok(Waited::Nothing),
            _ => Err(error),
        };
    }
    Ok(if fds[1].revents & libc::POLLERR != 0 {
        Waited::Broken
    } else if fds[0].revents != 0 {
        Waited::Ready
    } else if fds[1].revents != 0 {
        Waited::Closed
    } else {
        Waited::Nothing
    })
}

/// Sets a socket option whose value is one integer.
pub fn set_int(sock: BorrowedFd<'_>, level: c_int, name: c_int, value: c_int) -> io::Result<()> {
    // SAFETY: the value is one `c_int` on this stack, and the length says so.
    check(unsafe {
        libc::setsockopt(
            sock.as_raw_fd(),
            level,
            name,
            ptr::addr_of!(value).cast(),
            mem::size_of::<c_int>() as libc::socklen_t,
        )
    })?;
    Ok(())
}

/// Takes one datagram that waits, with its source. `None` says that no
/// datagram waits.
pub fn recv_from_now(
    sock: BorrowedFd<'_>,
    buf: &mut [u8],
) -> io::Result<Option<(usize, SocketAddr)>> {
    match receive(sock, buf, libc::MSG_DONTWAIT) {
        Ok(Received {
            len,
            from: Some(from),
            ..
        }) => Ok(Some((len, from))),
        Ok(_) => Err(io::ErrorKind::InvalidData.into()),
        Err(error) if error.kind() == io::ErrorKind::WouldBlock => Ok(None),
        Err(error) => Err(error),
    }
}

/// One instruction of a classic BPF program, as the kernel reads it.
#[repr(C)]
struct SockFilter {
    code: u16,
    jt: u8,
    jf: u8,
    k: u32,
}

/// A classic BPF program, as `SO_ATTACH_FILTER` takes it.
#[repr(C)]
struct SockFprog {
    len: libc::c_ushort,
    filter: *const SockFilter,
}

/// The number of `lo`. The kernel makes `lo` first in each network
/// namespace, and gives it this number.
pub const LOOPBACK: u32 = 1;

/// The most addresses that `hosts_by` takes. The kernel takes 4,096
/// instructions, and an IPv6 address costs nine.
pub const MAX_HOSTS: usize = 256;

const LOAD_HALF: u16 = 0x28;
const LOAD_WORD: u16 = 0x20;
const AND: u16 = 0x54;
const JUMP_EQUAL: u16 = 0x15;
const RETURN: u16 = 0x06;
/// An offset from here reads the IP header: the source address is at 12 in
/// IPv4 and at 8 in IPv6.
const SKF_NET_OFF: u32 = -0x10_0000i32 as u32;
/// `SKF_AD_OFF + SKF_AD_IFINDEX`: the number of the interface by which the
/// datagram arrived.
///
/// `IP_PKTINFO` and `IPV6_RECVPKTINFO` do not say this. For a datagram that
/// the host sends to an address of its own, they name the interface that
/// holds the address, and the datagram arrives by `lo`.
const ARRIVED_BY: u32 = (-0x1000i32 + 8) as u32;

fn insn(code: u16, jt: u8, jf: u8, k: u32) -> SockFilter {
    SockFilter { code, jt, jf, k }
}

/// Each word of an address in the IP header, with its offset.
fn source_words(ip: IpAddr) -> Vec<(u32, u32)> {
    match ip {
        IpAddr::V4(ip) => vec![(12, u32::from(ip))],
        IpAddr::V6(ip) => ip
            .octets()
            .chunks(4)
            .enumerate()
            .map(|(at, word)| {
                let word = u32::from_be_bytes([word[0], word[1], word[2], word[3]]);
                (8 + 4 * at as u32, word)
            })
            .collect(),
    }
}

/// The program that passes a UDP datagram of the source `peer` alone, and
/// with `by` a datagram alone that arrived by this interface.
///
/// The kernel runs the program of a UDP socket on a datagram that begins at
/// its UDP header: the source port is the half word at 0. A socket of one
/// family gets datagrams of that family alone when it is bound to an
/// address of it that is not mapped.
fn only_from_program(peer: SocketAddr, by: Option<u32>) -> Vec<SockFilter> {
    let mut wanted = vec![(LOAD_HALF, 0, u32::from(peer.port()))];
    wanted.extend(by.map(|by| (LOAD_WORD, ARRIVED_BY, by)));
    wanted.extend(
        source_words(peer.ip())
            .iter()
            .map(|(offset, word)| (LOAD_WORD, SKF_NET_OFF.wrapping_add(*offset), *word)),
    );
    // Each compare that fails jumps to the last instruction, which drops.
    let mut left = 2 * wanted.len() as u8 - 1;
    let mut program = Vec::new();
    for (load, offset, value) in wanted {
        program.push(insn(load, 0, 0, offset));
        program.push(insn(JUMP_EQUAL, 0, left, value));
        left = left.saturating_sub(2);
    }
    program.push(insn(RETURN, 0, 0, u32::MAX));
    program.push(insn(RETURN, 0, 0, 0));
    program
}

/// The program that drops a datagram with a source of the host that did not
/// arrive by the interface `by`: another machine forged the source. A source
/// of the host is an address of `hosts` or a loopback address. Each other
/// datagram passes.
fn hosts_by_program(hosts: &[IpAddr], v6: bool, by: u32) -> Vec<SockFilter> {
    let mut program = vec![
        insn(LOAD_WORD, 0, 0, ARRIVED_BY),
        insn(JUMP_EQUAL, 0, 1, by),
        insn(RETURN, 0, 0, u32::MAX),
    ];
    if !v6 {
        program.extend([
            insn(LOAD_WORD, 0, 0, SKF_NET_OFF + 12),
            insn(AND, 0, 0, 0xff00_0000),
            insn(JUMP_EQUAL, 0, 1, 0x7f00_0000),
            insn(RETURN, 0, 0, 0),
        ]);
    }
    let loopback = v6.then_some(IpAddr::V6(Ipv6Addr::LOCALHOST));
    for host in hosts
        .iter()
        .filter(|host| host.is_ipv6() == v6)
        .chain(&loopback)
    {
        let words = source_words(*host);
        // A word that differs jumps over the rest of this address.
        let mut left = 2 * words.len() as u8 - 1;
        for (offset, word) in words {
            program.push(insn(LOAD_WORD, 0, 0, SKF_NET_OFF.wrapping_add(offset)));
            program.push(insn(JUMP_EQUAL, 0, left, word));
            left = left.saturating_sub(2);
        }
        program.push(insn(RETURN, 0, 0, 0));
    }
    program.push(insn(RETURN, 0, 0, u32::MAX));
    program
}

/// Gives a socket the filter that this program is.
fn attach(sock: BorrowedFd<'_>, program: &[SockFilter]) -> io::Result<()> {
    let fprog = SockFprog {
        len: program.len() as libc::c_ushort,
        filter: program.as_ptr(),
    };
    // SAFETY: `fprog` points at `program`, which lives to the end of this
    // function. The kernel copies the program and keeps no pointer.
    check(unsafe {
        libc::setsockopt(
            sock.as_raw_fd(),
            libc::SOL_SOCKET,
            libc::SO_ATTACH_FILTER,
            ptr::addr_of!(fprog).cast(),
            mem::size_of::<SockFprog>() as libc::socklen_t,
        )
    })?;
    Ok(())
}

/// Makes a UDP socket take a datagram of the source `peer` alone, and with
/// `by` a datagram alone that arrived by this interface. The kernel drops
/// each other datagram that it would give to the socket.
pub fn only_from(sock: BorrowedFd<'_>, peer: SocketAddr, by: Option<u32>) -> io::Result<()> {
    attach(sock, &only_from_program(peer, by))
}

/// Makes a UDP socket of one family take a datagram with a source of the
/// host only when it arrived by the interface `by`. `hosts` holds the
/// addresses of the host, `MAX_HOSTS` of a family at most.
pub fn hosts_by(sock: BorrowedFd<'_>, hosts: &[IpAddr], v6: bool, by: u32) -> io::Result<()> {
    attach(sock, &hosts_by_program(hosts, v6, by))
}

/// The addresses that the interfaces of the host hold at this moment.
pub fn host_addresses() -> io::Result<Vec<IpAddr>> {
    let mut found = Vec::new();
    let mut first: *mut libc::ifaddrs = ptr::null_mut();
    // SAFETY: the call writes one pointer, to a list that this function
    // frees once and does not use after that. Each entry and each address in
    // it lives until then. An address of family `AF_INET` is a
    // `sockaddr_in`, and one of `AF_INET6` a `sockaddr_in6`.
    unsafe {
        check(libc::getifaddrs(&mut first))?;
        let mut entry = first;
        while !entry.is_null() {
            let addr = (*entry).ifa_addr;
            if !addr.is_null() {
                match (*addr).sa_family as c_int {
                    libc::AF_INET => {
                        found.push(v4(&ptr::read_unaligned(addr.cast::<libc::sockaddr_in>())).ip())
                    }
                    libc::AF_INET6 => {
                        found.push(v6(&ptr::read_unaligned(addr.cast::<libc::sockaddr_in6>())).ip())
                    }
                    _ => {}
                }
            }
            entry = (*entry).ifa_next;
        }
        libc::freeifaddrs(first);
    }
    Ok(found)
}

/// Binds a netlink socket with no address of its own choice and no group.
/// The kernel then gives the socket an address, as it does at a first send,
/// and lists it in `/proc/net/netlink` from this call on.
pub fn bind_netlink(sock: BorrowedFd<'_>) -> io::Result<()> {
    // SAFETY: all zeros is a valid `sockaddr_nl`: it names no port and no group.
    let mut addr: libc::sockaddr_nl = unsafe { mem::zeroed() };
    addr.nl_family = libc::AF_NETLINK as libc::sa_family_t;
    // SAFETY: `addr` lives to the end of this function, and the length is
    // its own. The kernel copies the address and keeps no pointer.
    check(unsafe {
        libc::bind(
            sock.as_raw_fd(),
            ptr::addr_of!(addr).cast(),
            mem::size_of::<libc::sockaddr_nl>() as libc::socklen_t,
        )
    })?;
    Ok(())
}

/// Moves this process into a new network namespace. The namespace belongs
/// to the user namespace of the process, which is podman's: a container's
/// root holds no capability over it. A user namespace of the gate's own would
/// be a child of podman's, and the container's root would own it.
pub fn unshare_net() -> io::Result<()> {
    // SAFETY: the call takes flags alone and touches no memory of ours.
    check(unsafe { libc::unshare(libc::CLONE_NEWNET) })?;
    Ok(())
}

fn c_path(path: &Path) -> io::Result<CString> {
    CString::new(path.as_os_str().as_bytes())
        .map_err(|_| io::Error::new(io::ErrorKind::InvalidInput, "a path holds a zero byte"))
}

/// Binds the file `from` to the file `to`. A namespace that is bound to a
/// file lives as long as the bind, whatever becomes of the process that made it.
pub fn bind(from: &Path, to: &Path) -> io::Result<()> {
    let (from, to) = (c_path(from)?, c_path(to)?);
    // SAFETY: both paths are strings with a final zero that live through the
    // call, and the other pointers are null.
    check(unsafe {
        libc::mount(
            from.as_ptr(),
            to.as_ptr(),
            ptr::null(),
            libc::MS_BIND,
            ptr::null(),
        )
    })?;
    Ok(())
}

/// Takes away what is bound to `path`, also while a process still uses it.
pub fn unbind(path: &Path) -> io::Result<()> {
    let path = c_path(path)?;
    // SAFETY: the path is a string with a final zero that lives through the call.
    check(unsafe { libc::umount2(path.as_ptr(), libc::MNT_DETACH | libc::UMOUNT_NOFOLLOW) })?;
    Ok(())
}

/// True when the open file is a network namespace.
pub fn is_net_namespace(file: BorrowedFd<'_>) -> io::Result<bool> {
    // SAFETY: `statfs` is plain data, and the kernel writes one at `of`.
    let kind = unsafe {
        let mut of: libc::statfs = mem::zeroed();
        check(libc::fstatfs(file.as_raw_fd(), &mut of))?;
        of.f_type
    };
    if kind != libc::NSFS_MAGIC {
        return Ok(false);
    }
    // SAFETY: this request takes no argument, and its answer is the flag of
    // the namespace's kind.
    let kind = check(unsafe { libc::ioctl(file.as_raw_fd(), libc::NS_GET_NSTYPE) })?;
    Ok(kind == libc::CLONE_NEWNET)
}

/// Makes each read and write of this open file wait.
pub fn set_blocking(file: BorrowedFd<'_>) -> io::Result<()> {
    // SAFETY: both calls take integers alone.
    let flags = check(unsafe { libc::fcntl(file.as_raw_fd(), libc::F_GETFL) })?;
    check(unsafe { libc::fcntl(file.as_raw_fd(), libc::F_SETFL, flags & !libc::O_NONBLOCK) })?;
    Ok(())
}

/// Makes each read and write of this open file return with no wait.
pub fn set_nonblocking(file: BorrowedFd<'_>) -> io::Result<()> {
    // SAFETY: both calls take integers alone.
    let flags = check(unsafe { libc::fcntl(file.as_raw_fd(), libc::F_GETFL) })?;
    check(unsafe { libc::fcntl(file.as_raw_fd(), libc::F_SETFL, flags | libc::O_NONBLOCK) })?;
    Ok(())
}

/// Locks this open file for this process alone. `false` says that another
/// holds it. The kernel frees the lock when the last descriptor of the open
/// file closes, also when it kills the process.
pub fn lock(file: BorrowedFd<'_>) -> io::Result<bool> {
    // SAFETY: the call takes integers alone.
    match check(unsafe { libc::flock(file.as_raw_fd(), libc::LOCK_EX | libc::LOCK_NB) }) {
        Ok(_) => Ok(true),
        Err(error) if error.kind() == io::ErrorKind::WouldBlock => Ok(false),
        Err(error) => Err(error),
    }
}

/// The mode with which `punch_hole` frees blocks.
pub const PUNCH: c_int = libc::FALLOC_FL_PUNCH_HOLE | libc::FALLOC_FL_KEEP_SIZE;

/// Frees the whole blocks of `length` bytes at `at`, and keeps the size of the
/// file.
pub fn punch_hole(file: BorrowedFd<'_>, at: u64, length: u64) -> io::Result<()> {
    // SAFETY: the call takes no pointer.
    check(unsafe {
        libc::fallocate(
            file.as_raw_fd(),
            PUNCH,
            at as libc::off_t,
            length as libc::off_t,
        )
    })
    .map(drop)
}

/// The place of the first byte of data at `from` or after it. It moves the
/// offset of the file there.
pub fn seek_data(file: BorrowedFd<'_>, from: u64) -> io::Result<u64> {
    // SAFETY: the call takes no pointer.
    let at = unsafe { libc::lseek(file.as_raw_fd(), from as libc::off_t, libc::SEEK_DATA) };
    u64::try_from(at).map_err(|_| io::Error::last_os_error())
}

fn signal_set(signals: &[c_int]) -> libc::sigset_t {
    // SAFETY: `sigset_t` is plain data, and the two calls write it whole.
    unsafe {
        let mut set: libc::sigset_t = mem::zeroed();
        libc::sigemptyset(&mut set);
        for signal in signals {
            libc::sigaddset(&mut set, *signal);
        }
        set
    }
}

/// Holds these signals back from this thread, and from each thread that it
/// makes later. `wait_signal` then takes them one by one. A child process
/// inherits what its parent holds back.
pub fn block_signals(signals: &[c_int]) -> io::Result<()> {
    let set = signal_set(signals);
    // SAFETY: the kernel reads one `sigset_t` at `set`.
    match unsafe { libc::pthread_sigmask(libc::SIG_BLOCK, &set, ptr::null_mut()) } {
        0 => Ok(()),
        error => Err(io::Error::from_raw_os_error(error)),
    }
}

/// Waits for one of these signals, which the process holds back.
pub fn wait_signal(signals: &[c_int]) -> io::Result<c_int> {
    let set = signal_set(signals);
    let mut signal: c_int = 0;
    // SAFETY: the kernel reads one `sigset_t` and writes one `int`.
    match unsafe { libc::sigwait(&set, &mut signal) } {
        0 => Ok(signal),
        error => Err(io::Error::from_raw_os_error(error)),
    }
}

/// Makes this process the parent of each orphan below it, in place of the
/// first process of the system.
pub fn adopt_orphans() -> io::Result<()> {
    // SAFETY: the call takes integers alone.
    check(unsafe { libc::prctl(libc::PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) })?;
    Ok(())
}

/// Forks. The parent ends at once with status 0, and the child goes on in a
/// session of its own. The caller has one thread.
pub fn leave_parent() -> io::Result<()> {
    // SAFETY: with one thread, the child holds no lock of a thread that it
    // lacks, and goes on as any process.
    match check(unsafe { libc::fork() })? {
        // SAFETY: the call takes no argument.
        0 => check(unsafe { libc::setsid() }).map(drop),
        // SAFETY: the call takes an integer alone, and does not return.
        _ => unsafe { libc::_exit(0) },
    }
}

/// The flags with which `create_at` makes a file: a new one, to write.
pub const CREATE: c_int = libc::O_WRONLY | libc::O_CREAT | libc::O_EXCL | libc::O_CLOEXEC;

/// Makes the file `name` in the directory `dir`, for its owner alone. It is
/// the system call that a filter can name: `openat`.
pub fn create_at(dir: BorrowedFd<'_>, name: &CStr) -> io::Result<File> {
    // SAFETY: the kernel reads the text at `name`, which ends with a zero.
    let fd = check(unsafe {
        libc::syscall(
            libc::SYS_openat,
            dir.as_raw_fd(),
            name.as_ptr(),
            CREATE,
            0o600u32,
        )
    } as c_int)?;
    // SAFETY: `fd` is a new descriptor that nothing else owns.
    Ok(File::from(unsafe { OwnedFd::from_raw_fd(fd) }))
}

/// Renames `from` to `to`, both in the directory `dir`, by `renameat2`, which
/// each architecture has.
pub fn rename_at(dir: BorrowedFd<'_>, from: &CStr, to: &CStr) -> io::Result<()> {
    // SAFETY: the kernel reads the two texts, which end with a zero.
    check(unsafe {
        libc::syscall(
            libc::SYS_renameat2,
            dir.as_raw_fd(),
            from.as_ptr(),
            dir.as_raw_fd(),
            to.as_ptr(),
            0u32,
        )
    } as c_int)?;
    Ok(())
}

/// The signals that a thread holds back.
#[derive(Clone, Copy)]
pub struct Mask(libc::sigset_t);

/// Holds back every signal that a process can hold back, from this thread. It
/// gives a descriptor that reads them one by one, and what the thread held back
/// before.
pub fn take_signals() -> io::Result<(OwnedFd, Mask)> {
    // SAFETY: `sigset_t` is plain data, and the calls write both sets whole.
    let (mut all, mut before): (libc::sigset_t, libc::sigset_t) =
        unsafe { (mem::zeroed(), mem::zeroed()) };
    // SAFETY: the kernel reads one `sigset_t` and writes one.
    let error = unsafe {
        libc::sigfillset(&mut all);
        libc::pthread_sigmask(libc::SIG_BLOCK, &all, &mut before)
    };
    if error != 0 {
        return Err(io::Error::from_raw_os_error(error));
    }
    // SAFETY: the kernel reads one `sigset_t` at `all`.
    let fd = check(unsafe { libc::signalfd(-1, &all, libc::SFD_CLOEXEC) })?;
    // SAFETY: `fd` is a new descriptor that nothing else owns.
    Ok((unsafe { OwnedFd::from_raw_fd(fd) }, Mask(before)))
}

/// Makes the child of `command` hold back the signals of `mask` alone.
pub fn hold_back_in_child(command: &mut Command, mask: Mask) {
    // SAFETY: the closure runs in the child between fork and exec. It calls
    // `pthread_sigmask` alone, which is async-signal-safe, and allocates nothing.
    unsafe {
        command.pre_exec(move || {
            match libc::pthread_sigmask(libc::SIG_SETMASK, &mask.0, ptr::null_mut()) {
                0 => Ok(()),
                error => Err(io::Error::from_raw_os_error(error)),
            }
        });
    }
}

/// The pid and the status of a child that has ended, and no wait for one that
/// runs. `pid` names one child, and `None` any. A process with no such child is
/// an error.
pub fn ended_child(pid: Option<u32>) -> io::Result<Option<(u32, ExitStatus)>> {
    let which = pid.map_or(-1, |pid| pid as libc::pid_t);
    let mut status: c_int = 0;
    // SAFETY: the kernel writes one `int` at `status`.
    let got = check(unsafe { libc::waitpid(which, &mut status, libc::WNOHANG) })?;
    Ok((got > 0).then(|| (got as u32, ExitStatus::from_raw(status))))
}

/// Waits until one of these descriptors has bytes, an end or an error, for
/// `limit` at most, or with no bound. It says which. An absent one has nothing.
pub fn wait_readable<const N: usize>(
    fds: [Option<BorrowedFd<'_>>; N],
    limit: Option<Duration>,
) -> io::Result<[bool; N]> {
    let seen = wait(fds.map(|fd| (fd, libc::POLLIN)), limit)?;
    Ok(seen.map(|events| events != 0))
}

/// `poll` over any count of descriptors, for `limit` at most, or with no bound.
/// It writes the events of each into its `revents`.
pub fn wait_all(fds: &mut [libc::pollfd], limit: Option<Duration>) -> io::Result<()> {
    let limit = limit.map_or(-1, |limit| {
        limit.as_nanos().div_ceil(1_000_000).min(c_int::MAX as u128) as c_int
    });
    // SAFETY: the kernel reads and writes `fds.len()` entries of `fds`.
    if unsafe { libc::poll(fds.as_mut_ptr(), fds.len() as libc::nfds_t, limit) } < 0 {
        let error = io::Error::last_os_error();
        if error.kind() != io::ErrorKind::Interrupted {
            return Err(error);
        }
        fds.iter_mut().for_each(|fd| fd.revents = 0);
    }
    Ok(())
}

/// `poll` over these descriptors, each with the events that it asks for, for
/// `limit` at most, or with no bound. It gives the events of each. The kernel
/// gives an error and a hangup also when none is asked for.
pub fn wait<const N: usize>(
    fds: [(Option<BorrowedFd<'_>>, libc::c_short); N],
    limit: Option<Duration>,
) -> io::Result<[libc::c_short; N]> {
    // The kernel skips a negative descriptor.
    let mut fds = fds.map(|(fd, events)| libc::pollfd {
        fd: fd.map_or(-1, |fd| fd.as_raw_fd()),
        events,
        revents: 0,
    });
    // Up to a whole millisecond, so the wait does not end before the limit.
    let limit = limit.map_or(-1, |limit| {
        limit.as_nanos().div_ceil(1_000_000).min(c_int::MAX as u128) as c_int
    });
    // SAFETY: `fds` holds `N` entries on this stack, and the count says so.
    let ready = unsafe { libc::poll(fds.as_mut_ptr(), N as libc::nfds_t, limit) };
    if ready < 0 {
        let error = io::Error::last_os_error();
        return match error.kind() {
            io::ErrorKind::Interrupted => Ok([0; N]),
            _ => Err(error),
        };
    }
    Ok(fds.map(|fd| fd.revents))
}

/// Waits until the child `pid` has ended, and leaves its status for the one
/// `wait` of its owner. Until that `wait`, the kernel gives the number to no
/// other process, so a signal to it reaches this child or nothing.
pub fn wait_exit(pid: u32) {
    loop {
        // SAFETY: `siginfo_t` is plain data, and the kernel writes one at `info`.
        let done = unsafe {
            let mut info: libc::siginfo_t = mem::zeroed();
            libc::waitid(
                libc::P_PID,
                pid as libc::id_t,
                &mut info,
                libc::WEXITED | libc::WNOWAIT,
            )
        };
        // An error other than an interruption says that no such child is left.
        if done == 0 || io::Error::last_os_error().kind() != io::ErrorKind::Interrupted {
            return;
        }
    }
}

pub fn euid() -> u32 {
    // SAFETY: the call has no argument and cannot fail.
    unsafe { libc::geteuid() }
}

/// The soft and the hard limit of open descriptors of this process.
pub fn nofile() -> io::Result<(u64, u64)> {
    // SAFETY: `rlimit` is plain data, and the kernel writes one at `limit`.
    let limit = unsafe {
        let mut limit: libc::rlimit = mem::zeroed();
        check(libc::getrlimit(libc::RLIMIT_NOFILE, &mut limit))?;
        limit
    };
    Ok((limit.rlim_cur, limit.rlim_max))
}

/// Raises the soft limit of open descriptors of this process to its hard
/// limit, and gives that limit. The usual soft limit is 1,024, and holds
/// about 500 openings. No filter of a process permits this call, so each
/// process makes it before it confines itself.
pub fn raise_nofile() -> io::Result<u64> {
    let (soft, hard) = nofile()?;
    if soft < hard {
        set_nofile(hard)?;
    }
    Ok(hard)
}

/// Sets the soft limit of open descriptors of this process.
pub fn set_nofile(soft: u64) -> io::Result<()> {
    let (_, hard) = nofile()?;
    let limit = libc::rlimit {
        rlim_cur: soft.min(hard),
        rlim_max: hard,
    };
    // SAFETY: the kernel reads one `rlimit` at `limit`.
    check(unsafe { libc::setrlimit(libc::RLIMIT_NOFILE, &limit) })?;
    Ok(())
}

/// Fills `bytes` from the kernel's generator.
pub fn random(bytes: &mut [u8]) -> io::Result<()> {
    // SAFETY: the buffer is `bytes`, and the length says so.
    let got = unsafe { libc::getrandom(bytes.as_mut_ptr().cast(), bytes.len(), 0) };
    // A call for at most 256 bytes gives each byte or an error.
    if got != bytes.len() as isize {
        return Err(io::Error::last_os_error());
    }
    Ok(())
}

/// Asks the kernel to kill this process when the thread that made it ends.
pub fn die_with_parent() -> io::Result<()> {
    // SAFETY: the call takes integers alone.
    check(unsafe { libc::prctl(libc::PR_SET_PDEATHSIG, libc::SIGKILL as libc::c_ulong) })?;
    Ok(())
}

/// Tells the kernel that no `execve` of this process gains a privilege. A
/// seccomp filter and a Landlock domain need this of a process with no capability.
pub fn no_new_privs() -> io::Result<()> {
    // SAFETY: the call takes integers alone.
    check(unsafe { libc::prctl(libc::PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) })?;
    Ok(())
}

/// Makes this process one that no process traces or reads without
/// `CAP_SYS_PTRACE` over it. Another process of sealab-tether, which holds no
/// capability, is such a process. The host's user owns podman's user
/// namespace, and still reads and traces each process in it.
pub fn not_dumpable() -> io::Result<()> {
    // SAFETY: the call takes integers alone.
    check(unsafe { libc::prctl(libc::PR_SET_DUMPABLE, 0, 0, 0, 0) })?;
    Ok(())
}

/// Tells glibc's allocator to keep one arena for all threads. With more, it
/// opens `/proc/sys/vm/overcommit_memory` the first time an arena of a thread
/// shrinks, and a confined process opens no file.
pub fn one_arena() -> io::Result<()> {
    // SAFETY: the call takes integers alone. It returns 1 when it takes the value.
    match unsafe { libc::mallopt(libc::M_ARENA_MAX, 1) } {
        1 => Ok(()),
        _ => Err(io::Error::other("the allocator refuses the limit")),
    }
}

/// `CAP_KILL` and `CAP_NET_ADMIN` of `linux/capability.h`.
pub const CAP_KILL: u32 = 5;
pub const CAP_NET_ADMIN: u32 = 12;

/// What the kernel says to one drop from the bounding set.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Dropped {
    Done,
    /// `EPERM`: the thread lacks `CAP_SETPCAP`.
    NotPermitted,
}

/// Empties the bounding set, with the kernel behind three functions:
/// `holds` reads one capability of the set (1, 0, or below 0 for a number
/// that the kernel does not know), `drop` takes one out, and `permitted`
/// gives the permitted set of the thread.
///
/// A thread with no capability cannot drop from the bounding set. That is
/// no fault: the bounding set bounds what an `execve` adds to the permitted
/// set from a file, and with no new privileges a file adds nothing. So with
/// an empty permitted set the bounding set gives nothing, and it stays.
/// The caller sets no new privileges first.
pub fn empty_bounding_set(
    holds: impl Fn(u32) -> c_int,
    drop: impl Fn(u32) -> io::Result<Dropped>,
    permitted: impl Fn() -> io::Result<u64>,
) -> io::Result<()> {
    for cap in 0..64 {
        match holds(cap) {
            1 => {}
            0 => continue,
            // The kernel knows no capability with this number, and none above it.
            _ => break,
        }
        if drop(cap)? == Dropped::NotPermitted {
            return match permitted()? {
                0 => Ok(()),
                _ => Err(io::Error::from_raw_os_error(libc::EPERM)),
            };
        }
    }
    Ok(())
}

/// `struct __user_cap_header_struct` and `struct __user_cap_data_struct`.
#[repr(C)]
struct CapHeader {
    version: u32,
    pid: c_int,
}
#[repr(C)]
#[derive(Clone, Copy)]
struct CapData {
    effective: u32,
    permitted: u32,
    inheritable: u32,
}
/// `_LINUX_CAPABILITY_VERSION_3`: two words for each set.
const CAP_VERSION: u32 = 0x2008_0522;

/// The permitted set of this thread.
pub fn permitted_capabilities() -> io::Result<u64> {
    let header = CapHeader {
        version: CAP_VERSION,
        pid: 0,
    };
    let mut data = [CapData {
        effective: 0,
        permitted: 0,
        inheritable: 0,
    }; 2];
    // SAFETY: the kernel reads one header and writes two words of data, which
    // live on this stack and have the layout of the kernel's structures.
    check(unsafe {
        libc::syscall(
            libc::SYS_capget,
            &header as *const CapHeader,
            data.as_mut_ptr(),
        )
    } as c_int)?;
    Ok(data[0].permitted as u64 | (data[1].permitted as u64) << 32)
}

/// Empties the bounding set and the ambient set. The bounding set is what an
/// `execve` could give back. The caller has set no new privileges.
pub fn drop_bounding_capabilities() -> io::Result<()> {
    empty_bounding_set(
        // SAFETY: the calls take integers alone.
        |cap| unsafe { libc::prctl(libc::PR_CAPBSET_READ, cap as libc::c_ulong, 0, 0, 0) },
        |cap| match check(unsafe {
            libc::prctl(libc::PR_CAPBSET_DROP, cap as libc::c_ulong, 0, 0, 0)
        }) {
            Ok(_) => Ok(Dropped::Done),
            Err(error) if error.raw_os_error() == Some(libc::EPERM) => Ok(Dropped::NotPermitted),
            Err(error) => Err(error),
        },
        permitted_capabilities,
    )?;
    // SAFETY: the call takes integers alone.
    check(unsafe {
        libc::prctl(
            libc::PR_CAP_AMBIENT,
            libc::PR_CAP_AMBIENT_CLEAR_ALL,
            0,
            0,
            0,
        )
    })?;
    Ok(())
}

/// Sets the capabilities of this thread to `keep` alone, or to none.
pub fn keep_capability(keep: Option<u32>) -> io::Result<()> {
    let header = CapHeader {
        version: CAP_VERSION,
        pid: 0,
    };
    let mut data = [CapData {
        effective: 0,
        permitted: 0,
        inheritable: 0,
    }; 2];
    if let Some(cap) = keep {
        let word = &mut data[(cap / 32) as usize % 2];
        word.effective = 1 << (cap % 32);
        word.permitted = 1 << (cap % 32);
    }
    // SAFETY: the kernel reads one header and two words of data, which live on
    // this stack and have the layout of the kernel's structures.
    check(
        unsafe { libc::syscall(libc::SYS_capset, &header as *const CapHeader, data.as_ptr()) }
            as c_int,
    )?;
    Ok(())
}

/// The Landlock ABI of this kernel. An error says that the kernel has no
/// Landlock, or that it is off.
pub fn landlock_abi() -> io::Result<u32> {
    /// `LANDLOCK_CREATE_RULESET_VERSION` of `linux/landlock.h`.
    const VERSION: libc::c_ulong = 1;
    // SAFETY: with this flag the call takes a null pointer and a size of 0.
    let abi = unsafe {
        libc::syscall(
            libc::SYS_landlock_create_ruleset,
            ptr::null::<c_void>(),
            0usize,
            VERSION,
        )
    };
    Ok(check(abi as c_int)? as u32)
}

/// `struct landlock_ruleset_attr`, as ABI 6 has it.
#[repr(C)]
struct LandlockRuleset {
    handled_access_fs: u64,
    handled_access_net: u64,
    scoped: u64,
}

/// Makes a Landlock rule set that handles these rights and has no rule.
pub fn landlock_ruleset(fs: u64, net: u64, scoped: u64) -> io::Result<OwnedFd> {
    let attr = LandlockRuleset {
        handled_access_fs: fs,
        handled_access_net: net,
        scoped,
    };
    // SAFETY: the kernel reads `size_of::<LandlockRuleset>()` bytes of `attr`.
    let fd = check(unsafe {
        libc::syscall(
            libc::SYS_landlock_create_ruleset,
            &attr as *const LandlockRuleset,
            mem::size_of::<LandlockRuleset>(),
            0u32,
        )
    } as c_int)?;
    // SAFETY: `fd` is a new descriptor that nothing else owns.
    Ok(unsafe { OwnedFd::from_raw_fd(fd) })
}

/// Adds the rule that lets a TCP socket use `port` for these rights.
pub fn landlock_allow_port(ruleset: BorrowedFd<'_>, access: u64, port: u16) -> io::Result<()> {
    /// `struct landlock_net_port_attr`, and `LANDLOCK_RULE_NET_PORT`.
    #[repr(C)]
    struct Port {
        allowed_access: u64,
        port: u64,
    }
    const RULE_NET_PORT: c_int = 2;
    let attr = Port {
        allowed_access: access,
        port: port as u64,
    };
    // SAFETY: the kernel reads one `Port` at `attr`.
    check(unsafe {
        libc::syscall(
            libc::SYS_landlock_add_rule,
            ruleset.as_raw_fd(),
            RULE_NET_PORT,
            &attr as *const Port,
            0u32,
        )
    } as c_int)?;
    Ok(())
}

/// Adds the rule that gives these rights below the directory of the descriptor
/// `dir`.
pub fn landlock_allow_beneath(ruleset: BorrowedFd<'_>, access: u64, dir: RawFd) -> io::Result<()> {
    /// `struct landlock_path_beneath_attr`, and `LANDLOCK_RULE_PATH_BENEATH`.
    #[repr(C, packed)]
    struct Beneath {
        allowed_access: u64,
        parent_fd: i32,
    }
    const RULE_PATH_BENEATH: c_int = 1;
    let attr = Beneath {
        allowed_access: access,
        parent_fd: dir,
    };
    // SAFETY: the kernel reads one `Beneath` at `attr`.
    check(unsafe {
        libc::syscall(
            libc::SYS_landlock_add_rule,
            ruleset.as_raw_fd(),
            RULE_PATH_BENEATH,
            &attr as *const Beneath,
            0u32,
        )
    } as c_int)?;
    Ok(())
}

/// Puts the calling thread, and each thread that it makes, under the rule set.
pub fn landlock_restrict(ruleset: BorrowedFd<'_>) -> io::Result<()> {
    // SAFETY: the call takes integers alone.
    check(
        unsafe { libc::syscall(libc::SYS_landlock_restrict_self, ruleset.as_raw_fd(), 0u32) }
            as c_int,
    )?;
    Ok(())
}

/// Installs a seccomp filter on this process. With `all_threads` the kernel
/// puts it on each thread at once; without, on the calling thread and each
/// thread that it makes.
pub fn seccomp(program: &[crate::seccomp::Insn], all_threads: bool) -> io::Result<()> {
    /// `SECCOMP_SET_MODE_FILTER` and `SECCOMP_FILTER_FLAG_TSYNC` of `linux/seccomp.h`.
    const SET_MODE_FILTER: libc::c_uint = 1;
    const FLAG_TSYNC: libc::c_ulong = 1;
    let filter: Vec<libc::sock_filter> = program
        .iter()
        .map(|insn| libc::sock_filter {
            code: insn.code,
            jt: insn.jt,
            jf: insn.jf,
            k: insn.k,
        })
        .collect();
    let prog = libc::sock_fprog {
        len: filter.len() as libc::c_ushort,
        filter: filter.as_ptr() as *mut libc::sock_filter,
    };
    let flags = if all_threads { FLAG_TSYNC } else { 0 };
    // SAFETY: the kernel copies `prog.len` instructions from `filter`, which
    // lives to the end of this function, and keeps no pointer.
    check(unsafe {
        libc::syscall(
            libc::SYS_seccomp,
            SET_MODE_FILTER,
            flags,
            &prog as *const libc::sock_fprog,
        )
    } as c_int)?;
    Ok(())
}

/// The pid of the parent of this process.
#[cfg(feature = "misbehave")]
pub fn parent() -> u32 {
    // SAFETY: the call has no argument and cannot fail.
    unsafe { libc::getppid() as u32 }
}

pub const SIGTERM: c_int = libc::SIGTERM;
pub const SIGINT: c_int = libc::SIGINT;
pub const SIGHUP: c_int = libc::SIGHUP;
pub const SIGQUIT: c_int = libc::SIGQUIT;
pub const SIGKILL: c_int = libc::SIGKILL;

/// Sends a signal to a child, or to this process. The caller has not waited for
/// the child, so the number is the child's own.
pub fn kill(pid: u32, signal: c_int) {
    // SAFETY: the call takes integers alone. A pid that is gone gives an error.
    unsafe { libc::kill(pid as libc::pid_t, signal) };
}

/// Ends the reading direction of a socket. A thread that waits in `accept`
/// or in a receive of it wakes. A TCP listener stops listening, and the
/// kernel resets each connection that waits for its `accept`.
pub fn wake(socket: &impl AsFd) {
    let _ = socket2::SockRef::from(socket).shutdown(std::net::Shutdown::Read);
}

/// Asks the kernel whether this process may signal `pid`. It sends no signal.
#[cfg(test)]
pub fn may_signal(pid: u32) -> io::Result<()> {
    // SAFETY: the call takes integers alone, and signal 0 is no signal.
    check(unsafe { libc::kill(pid as libc::pid_t, 0) })?;
    Ok(())
}

/// Descriptors that one child inherits, under numbers that the parent reads
/// before it starts the child.
pub struct Pass(Vec<OwnedFd>);

impl Pass {
    /// Copies each descriptor to a number above every standard one. The copies
    /// close on exec in this process, so no other child inherits them.
    pub fn new(fds: &[BorrowedFd<'_>]) -> io::Result<Pass> {
        let mut copies = Vec::new();
        for fd in fds {
            // SAFETY: the call takes integers alone, and the new descriptor is ours.
            let copy = check(unsafe { libc::fcntl(fd.as_raw_fd(), libc::F_DUPFD_CLOEXEC, 64) })?;
            // SAFETY: `copy` is a new descriptor that nothing else owns.
            copies.push(unsafe { OwnedFd::from_raw_fd(copy) });
        }
        Ok(Pass(copies))
    }

    /// The numbers of the descriptors in the child.
    pub fn numbers(&self) -> Vec<RawFd> {
        self.0.iter().map(AsRawFd::as_raw_fd).collect()
    }

    /// Starts `command` with the descriptors of both lists.
    #[cfg(feature = "misbehave")]
    pub fn spawn_with(mut self, more: Pass, command: &mut Command) -> io::Result<Child> {
        self.0.extend(more.0);
        self.spawn(command)
    }

    /// Starts `command` with these descriptors open under the same numbers,
    /// and with no other descriptor above the standard three. A descriptor
    /// that the caller of `sealab-tether` left open reaches no child.
    ///
    /// The child lives no longer than the thread that calls this, from its
    /// first moment on. It holds back the signals that this thread holds
    /// back: a signal to the whole process group, as a terminal or a service
    /// manager sends it, reaches `sealab-tether`, and `sealab-tether` ends the child.
    pub fn spawn(self, command: &mut Command) -> io::Result<Child> {
        /// `CLOSE_RANGE_CLOEXEC` of `linux/close_range.h`.
        const CLOEXEC: libc::c_uint = 4;
        let numbers = self.numbers();
        let parent = std::process::id();
        // SAFETY: the closure runs in the child between fork and exec. It calls
        // `prctl`, `getppid`, `close_range` and `fcntl` alone, which are
        // async-signal-safe, and allocates nothing.
        unsafe {
            command.pre_exec(move || {
                if libc::prctl(libc::PR_SET_PDEATHSIG, libc::SIGKILL as libc::c_ulong) < 0 {
                    return Err(io::Error::last_os_error());
                }
                // A parent that ended before that call sends no signal, and
                // the child has another parent now.
                if libc::getppid() as u32 != parent {
                    return Err(io::Error::from_raw_os_error(libc::ESRCH));
                }
                if libc::syscall(libc::SYS_close_range, 3u32, u32::MAX, CLOEXEC) < 0 {
                    return Err(io::Error::last_os_error());
                }
                for fd in &numbers {
                    if libc::fcntl(*fd, libc::F_SETFD, 0) < 0 {
                        return Err(io::Error::last_os_error());
                    }
                }
                Ok(())
            });
        }
        command.spawn()
    }
}

/// Writes `row` over the arguments of this process, for a reader of a process
/// list: the kernel reads `/proc/PID/cmdline` from that memory. A row that is
/// longer is cut to it, and zeros fill the rest. A failure leaves the arguments
/// as they are: the row is for a reader, and stops no start. The kernel's name
/// of the process, `/proc/PID/comm`, becomes `sealab-tether`.
///
/// The caller has no thread that reads the arguments, then or later. It has
/// read each argument that it needs: `std::env::args_os` reads this memory.
pub fn set_row(row: &[u8]) {
    // The kernel takes this name from the file that it runs: a file with a
    // version in its name, or `exe` of `/proc/self/exe`.
    // SAFETY: the kernel reads the name, a constant that ends with a zero.
    unsafe { libc::prctl(libc::PR_SET_NAME, c"sealab-tether".as_ptr()) };
    let Ok(stat) = std::fs::read("/proc/self/stat") else {
        return;
    };
    // The fields `arg_start` and `arg_end` are the 48th and the 49th. The
    // second, the name, can hold each byte, so the count starts after its ")".
    let stat = String::from_utf8_lossy(&stat);
    let Some((_, fields)) = stat.rsplit_once(')') else {
        return;
    };
    let mut fields = fields.split_ascii_whitespace().skip(45);
    let mut address = || fields.next()?.parse::<usize>().ok();
    let (Some(start), Some(end)) = (address(), address()) else {
        return;
    };
    if start == 0 || end <= start {
        return;
    }
    // SAFETY: the kernel gives these two addresses as the bounds of the
    // arguments of this process, on the stack of its first thread, which lasts
    // as long as the process and can be written. No Rust reference points
    // there. The slice ends where the last argument ends: the environment
    // begins there, and a write past it would change that.
    let memory = unsafe { std::slice::from_raw_parts_mut(start as *mut u8, end - start) };
    // The last byte stays zero: else the kernel reads on into the environment.
    let length = row.len().min(memory.len() - 1);
    memory[..length].copy_from_slice(&row[..length]);
    memory[length..].fill(0);
    // The first argument ends at the first space. A tool such as htop takes it
    // for a path and shows what follows its last "/".
    if let Some(space) = memory[..length].iter().position(|byte| *byte == b' ') {
        memory[space] = 0;
    }
}

/// Takes a descriptor that the parent passed under this number. A process calls
/// this once for each number of its command line, before it opens anything.
pub fn inherited(number: RawFd) -> io::Result<OwnedFd> {
    if number < 3 {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "no passed descriptor has a standard number",
        ));
    }
    // SAFETY: the call takes integers alone. It fails when the number is not open.
    check(unsafe { libc::fcntl(number, libc::F_SETFD, libc::FD_CLOEXEC) })?;
    // SAFETY: the parent opened this number for this process alone, and nothing
    // in this process owns it yet: the caller takes each number once.
    Ok(unsafe { OwnedFd::from_raw_fd(number) })
}

#[cfg(test)]
mod tests {
    use super::*;
    use socket2::{Domain, Socket, Type};
    use std::io::{Read, Write};
    use std::os::fd::AsFd;

    #[test]
    fn a_thread_with_no_capability_keeps_a_bounding_set_that_gives_nothing() {
        use std::cell::RefCell;
        // A kernel with 41 capabilities, all in the bounding set.
        let holds = |cap: u32| if cap <= 40 { 1 } else { -1 };
        let refuses = |_: u32| Ok(Dropped::NotPermitted);
        // A plain user: no drop is permitted, and the permitted set is
        // empty. The set stays, and that is no fault.
        assert!(empty_bounding_set(holds, refuses, || Ok(0)).is_ok());
        // A thread that holds a capability and cannot drop: a fault.
        let error = empty_bounding_set(holds, refuses, || Ok(1 << CAP_NET_ADMIN)).unwrap_err();
        assert_eq!(error.raw_os_error(), Some(libc::EPERM));
        // A thread that may drop drops each capability that the set holds.
        let dropped = RefCell::new(Vec::new());
        let drops = |cap: u32| {
            dropped.borrow_mut().push(cap);
            Ok(Dropped::Done)
        };
        let some = |cap: u32| match cap {
            0..=40 => (cap % 2) as c_int,
            _ => -1,
        };
        assert!(empty_bounding_set(some, drops, || Ok(u64::MAX)).is_ok());
        assert_eq!(dropped.borrow().len(), 20);
        // Another error of a drop is an error.
        let breaks = |_: u32| Err(io::Error::from_raw_os_error(libc::EINVAL));
        assert!(empty_bounding_set(holds, breaks, || Ok(0)).is_err());
        // This process, whatever it holds, passes or names `EPERM`.
        assert!(permitted_capabilities().is_ok());
    }

    #[test]
    fn a_record_carries_a_descriptor() {
        let (a, b) = Socket::pair(Domain::UNIX, Type::SEQPACKET, None).unwrap();
        let (mut reader, mut writer) = std::io::pipe().unwrap();
        send(a.as_fd(), b"with", &[reader.as_fd()]).unwrap();
        send(a.as_fd(), b"without", &[]).unwrap();
        let mut buf = [0u8; 16];
        let (len, mut fds) = recv(b.as_fd(), &mut buf).unwrap();
        assert_eq!((&buf[..len], fds.len()), (&b"with"[..], 1));
        let mut passed = std::fs::File::from(fds.remove(0));
        writer.write_all(b"x").unwrap();
        drop(writer);
        let mut text = String::new();
        passed.read_to_string(&mut text).unwrap();
        drop(reader.read(&mut [0u8; 1]));
        assert_eq!(text, "x");
        let (len, fds) = recv(b.as_fd(), &mut buf).unwrap();
        assert_eq!((&buf[..len], fds.is_empty()), (&b"without"[..], true));
        // Two descriptors keep their order, and three are refused.
        send(a.as_fd(), b"two", &[reader.as_fd(), a.as_fd()]).unwrap();
        let (_, fds) = recv(b.as_fd(), &mut buf).unwrap();
        assert_eq!(fds.len(), 2);
        send_plain(fds[1].as_fd(), b"by the second").unwrap();
        let (len, _) = recv(b.as_fd(), &mut buf).unwrap();
        assert_eq!(&buf[..len], b"by the second");
        assert!(send(a.as_fd(), b"three", &[a.as_fd(), a.as_fd(), a.as_fd()]).is_err());
        // The copy of `a` that passed closes, so `a` is the last of its end.
        drop(fds);
        // A record that is longer than the buffer is an error, and the end is a length of 0.
        send(a.as_fd(), &[7u8; 32], &[]).unwrap();
        assert!(recv(b.as_fd(), &mut buf).is_err());
        drop(a);
        assert_eq!(recv(b.as_fd(), &mut buf).unwrap().0, 0);
    }

    #[test]
    fn a_socket_with_the_filter_takes_a_datagram_of_its_peer_alone() {
        for bind in ["127.0.0.1:0", "[::1]:0"] {
            let Ok(peer) = std::net::UdpSocket::bind(bind) else {
                eprintln!("skip: no address {bind} here");
                continue;
            };
            let stranger = std::net::UdpSocket::bind(bind).unwrap();
            let peer_at = peer.local_addr().unwrap();
            // The socket is not connected, so the kernel gives it the
            // datagrams of each source, and the filter alone chooses.
            let open = std::net::UdpSocket::bind(bind).unwrap();
            let at = open.local_addr().unwrap();
            stranger.send_to(b"early", at).unwrap();
            only_from(open.as_fd(), peer_at, None).unwrap();
            stranger.send_to(b"stranger", at).unwrap();
            peer.send_to(b"peer", at).unwrap();
            let mut buf = [0u8; 16];
            // A datagram that came before the filter waits with its source.
            let early = recv_from_now(open.as_fd(), &mut buf).unwrap().unwrap();
            assert_eq!(early, (5, stranger.local_addr().unwrap()));
            let own = recv_from_now(open.as_fd(), &mut buf).unwrap().unwrap();
            assert_eq!((&buf[..own.0], own.1), (&b"peer"[..], peer_at));
            assert_eq!(recv_from_now(open.as_fd(), &mut buf).unwrap(), None);

            // The port of the peer at another address is another source.
            let mut other = peer_at;
            other.set_ip(match bind {
                "127.0.0.1:0" => "127.0.0.9".parse().unwrap(),
                _ => "::2".parse().unwrap(),
            });
            let closed = std::net::UdpSocket::bind(bind).unwrap();
            only_from(closed.as_fd(), other, None).unwrap();
            peer.send_to(b"peer", closed.local_addr().unwrap()).unwrap();
            // A datagram of loopback is in the socket when `send` returns.
            assert_eq!(recv_from_now(closed.as_fd(), &mut buf).unwrap(), None);
        }
    }

    #[test]
    fn a_source_of_the_host_passes_by_loopback_alone() {
        let hosts = host_addresses().unwrap();
        assert!(hosts.contains(&"127.0.0.1".parse().unwrap()), "{hosts:?}");
        // The host sends to each address of its own, also to one of another
        // interface. Each such datagram arrives by `lo`.
        let mut outside = 0;
        for host in &hosts {
            let sender = match std::net::UdpSocket::bind((*host, 0)) {
                Ok(sender) => sender,
                // A link-local address needs a scope.
                Err(_) => continue,
            };
            outside += !host.is_loopback() as usize;
            let from = sender.local_addr().unwrap();
            let v6 = host.is_ipv6();
            let passes = |give: &dyn Fn(BorrowedFd<'_>)| {
                let socket = std::net::UdpSocket::bind((*host, 0)).unwrap();
                give(socket.as_fd());
                sender
                    .send_to(b"x", (*host, socket.local_addr().unwrap().port()))
                    .unwrap();
                recv_from_now(socket.as_fd(), &mut [0u8; 8])
                    .unwrap()
                    .is_some()
            };
            // The number of another interface stands for a datagram that
            // arrived from outside with this source.
            const OTHER: u32 = 4_000_000;
            for (by, want) in [(LOOPBACK, true), (OTHER, false)] {
                assert_eq!(
                    passes(&|sock| hosts_by(sock, &hosts, v6, by).unwrap()),
                    want,
                    "{host} by {by}"
                );
                assert_eq!(
                    passes(&|sock| only_from(sock, from, Some(by)).unwrap()),
                    want,
                    "{host} by {by}"
                );
            }
            // A source that is no address of the host passes from outside,
            // and a loopback address is one without a word in the list.
            assert_eq!(
                passes(&|sock| hosts_by(sock, &[], v6, OTHER).unwrap()),
                !host.is_loopback(),
                "{host}"
            );
            // The longest list is one that the kernel takes, and its last
            // address counts.
            let mut many: Vec<IpAddr> = (1..MAX_HOSTS as u32)
                .map(|n| match v6 {
                    true => Ipv6Addr::from(0xfd00_u128 << 112 | n as u128).into(),
                    false => Ipv4Addr::from(0x0b00_0000 + n).into(),
                })
                .collect();
            many.push(*host);
            assert!(!passes(&|sock| hosts_by(sock, &many, v6, OTHER).unwrap()));
        }
        if outside == 0 {
            eprintln!("no address but loopback here: the path to an outside address is not tried");
        }
    }

    #[test]
    fn a_datagram_carries_its_destination() {
        for (bind, domain, level, option) in [
            ("127.0.0.1:0", Domain::IPV4, SOL_IP, IP_RECVORIGDSTADDR),
            ("[::1]:0", Domain::IPV6, SOL_IPV6, IPV6_RECVORIGDSTADDR),
        ] {
            let server = Socket::new(domain, Type::DGRAM, None).unwrap();
            set_int(server.as_fd(), level, option, 1).unwrap();
            let Ok(()) = server.bind(&bind.parse::<SocketAddr>().unwrap().into()) else {
                eprintln!("skip: no address {bind} here");
                continue;
            };
            let at = server.local_addr().unwrap().as_socket().unwrap();
            let client = std::net::UdpSocket::bind(bind).unwrap();
            client.send_to(b"ping", at).unwrap();
            let mut buf = [0u8; 16];
            let (len, from, dst) = recv_with_dst(server.as_fd(), &mut buf).unwrap();
            assert_eq!(&buf[..len], b"ping");
            assert_eq!(from, Some(client.local_addr().unwrap()));
            assert_eq!(dst.map(|d| (d.ip(), d.port())), Some((at.ip(), at.port())));
        }
    }

    #[test]
    fn a_process_of_tether_holds_back_the_signals_that_tether_holds_back() {
        // A signal to the whole process group ends `sealab-tether`, which ends its
        // processes. None of them ends before it.
        block_signals(&[SIGTERM, SIGHUP]).unwrap();
        // The child is no shell: a shell gives itself its signals back.
        let mut cat = Command::new("cat");
        cat.arg("/proc/self/status")
            .stdout(std::process::Stdio::piped());
        let child = Pass::new(&[]).unwrap().spawn(&mut cat).unwrap();
        let output = child.wait_with_output().unwrap();
        let status = String::from_utf8(output.stdout).unwrap();
        let line = status.lines().find(|line| line.starts_with("SigBlk:"));
        let held = u64::from_str_radix(line.unwrap()[7..].trim(), 16).unwrap();
        let both = 1 << (SIGTERM - 1) | 1 << (SIGHUP - 1);
        assert_eq!(held & both, both, "{held:x}");
        // A signal that is held back waits for `wait_signal`.
        // SAFETY: the call takes integers alone, and aims at this thread.
        unsafe { libc::syscall(libc::SYS_tkill, libc::gettid(), SIGHUP) };
        assert_eq!(wait_signal(&[SIGTERM, SIGHUP]).unwrap(), SIGHUP);
    }

    #[test]
    fn a_process_of_tether_ends_with_the_thread_that_made_it() {
        use std::os::unix::process::ExitStatusExt;
        // The program itself asks the kernel for nothing.
        let mut child = std::thread::spawn(|| {
            Pass::new(&[])
                .unwrap()
                .spawn(Command::new("sleep").arg("5"))
                .unwrap()
        })
        .join()
        .unwrap();
        assert_eq!(child.wait().unwrap().signal(), Some(SIGKILL));
    }

    #[test]
    fn a_descriptor_of_a_network_namespace_is_told_from_each_other_file() {
        let is = |path: &str| {
            let file = std::fs::File::open(path).unwrap();
            is_net_namespace(file.as_fd()).unwrap()
        };
        assert!(is("/proc/self/ns/net"));
        for path in [
            "/proc/self/ns/uts",
            "/proc/self/ns/user",
            "/proc/version",
            "/dev/null",
            "/",
        ] {
            assert!(!is(path), "{path}");
        }
    }

    #[test]
    fn a_child_inherits_what_the_parent_passes() {
        let (mut reader, writer) = std::io::pipe().unwrap();
        let pass = Pass::new(&[writer.as_fd()]).unwrap();
        let number = pass.numbers()[0];
        assert!(number >= 64);
        let mut child = pass
            .spawn(
                Command::new("sh")
                    .arg("-c")
                    .arg(format!("echo passed >/dev/fd/{number}")),
            )
            .unwrap();
        drop(writer);
        let mut text = String::new();
        reader.read_to_string(&mut text).unwrap();
        assert_eq!(text, "passed\n");
        assert!(child.wait().unwrap().success());
        // A descriptor that only happens to be open does not pass.
        let (_other_reader, other) = std::io::pipe().unwrap();
        // SAFETY: the call takes integers alone, and the copy closes below.
        let leaked = unsafe { libc::fcntl(other.as_raw_fd(), libc::F_DUPFD, 500) };
        assert!(leaked >= 500);
        let pass = Pass::new(&[other.as_fd()]).unwrap();
        let number = pass.numbers()[0];
        let status = pass
            .spawn(Command::new("sh").arg("-c").arg(format!(
                "test -e /dev/fd/{number} && ! test -e /dev/fd/{leaked}"
            )))
            .unwrap()
            .wait()
            .unwrap();
        // SAFETY: `leaked` is this test's own descriptor.
        unsafe { libc::close(leaked) };
        assert!(status.success());
        assert!(inherited(1).is_err());
        assert!(inherited(1_000_000).is_err());
        let mut bytes = [0u8; 34];
        random(&mut bytes).unwrap();
        assert_ne!(bytes, [0u8; 34]);
    }
}
