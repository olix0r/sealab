//! A unix socket of the type `SOCK_SEQPACKET`, which the standard library and
//! tokio lack. One packet is one message of a delivery.

use std::{
    io, mem,
    os::{
        fd::{AsRawFd, FromRawFd, OwnedFd},
        unix::ffi::OsStrExt,
    },
    path::Path,
};

use tokio::io::{Interest, unix::AsyncFd};

/// The control data of one packet, in words so that it has the alignment of a
/// header. It holds many more descriptors than a packet may carry: a packet
/// with more sets MSG_CTRUNC, and the kernel closes the rest.
const CONTROL_WORDS: usize = 32;

#[derive(Debug)]
pub struct Socket(AsyncFd<OwnedFd>);

/// One packet.
pub struct Packet {
    /// The length of the message in the buffer. Zero is the end.
    pub len: usize,
    /// The buffer or the control data was too small for the packet.
    pub cut: bool,
    pub fds: Vec<OwnedFd>,
}

/// A new socket, closed at exec, that does not block.
fn socket() -> io::Result<OwnedFd> {
    let kind = libc::SOCK_SEQPACKET | libc::SOCK_CLOEXEC | libc::SOCK_NONBLOCK;
    // SAFETY: socket takes no pointer.
    let fd = check(unsafe { libc::socket(libc::AF_UNIX, kind, 0) })?;
    // SAFETY: the descriptor is new and has no other owner.
    Ok(unsafe { OwnedFd::from_raw_fd(fd) })
}

fn check<T: PartialOrd + Default>(result: T) -> io::Result<T> {
    if result < T::default() {
        return Err(io::Error::last_os_error());
    }
    Ok(result)
}

fn address(path: &Path) -> io::Result<libc::sockaddr_un> {
    // SAFETY: a sockaddr_un of zeros is a valid value.
    let mut address: libc::sockaddr_un = unsafe { mem::zeroed() };
    address.sun_family = libc::AF_UNIX as libc::sa_family_t;
    let bytes = path.as_os_str().as_bytes();
    // The last byte stays zero.
    if bytes.len() >= address.sun_path.len() || bytes.contains(&0) {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "the path is no path of a unix socket",
        ));
    }
    for (to, from) in address.sun_path.iter_mut().zip(bytes) {
        *to = *from as libc::c_char;
    }
    Ok(address)
}

const ADDRESS_LEN: libc::socklen_t = mem::size_of::<libc::sockaddr_un>() as libc::socklen_t;

/// The bound of the queue of connections that wait for accept. It is not
/// libc::SOMAXCONN: that is 128 with musl, of which the static build of the flake
/// is made, and a Linker that hands 256 connections at once then gets EAGAIN. The kernel cuts
/// the bound to net.core.somaxconn, which is 4096 by default.
const BACKLOG: libc::c_int = 4096;

impl Socket {
    fn new(fd: OwnedFd) -> io::Result<Socket> {
        // SAFETY: the AsyncFd owns the descriptor, which stays open and the
        // same until the drop of the AsyncFd.
        Ok(Socket(unsafe { AsyncFd::register(fd) }?))
    }

    /// Binds a socket at the path, and listens on it.
    pub fn listen(path: &Path) -> io::Result<Socket> {
        let (fd, address) = (socket()?, address(path)?);
        // SAFETY: the pointer and ADDRESS_LEN are those of address.
        check(unsafe { libc::bind(fd.as_raw_fd(), (&raw const address).cast(), ADDRESS_LEN) })?;
        // SAFETY: listen takes no pointer.
        check(unsafe { libc::listen(fd.as_raw_fd(), BACKLOG) })?;
        Socket::new(fd)
    }

    /// Connects to the socket at the path, as a Linker does.
    #[cfg(test)]
    pub fn connect(path: &Path) -> io::Result<Socket> {
        let (fd, address) = (socket()?, address(path)?);
        // SAFETY: the pointer and ADDRESS_LEN are those of address.
        check(unsafe { libc::connect(fd.as_raw_fd(), (&raw const address).cast(), ADDRESS_LEN) })?;
        Socket::new(fd)
    }

    pub async fn accept(&self) -> io::Result<Socket> {
        let accept = |fd: &OwnedFd| {
            let flags = libc::SOCK_CLOEXEC | libc::SOCK_NONBLOCK;
            // SAFETY: the null pointers ask for no address.
            let conn = check(unsafe {
                libc::accept4(
                    fd.as_raw_fd(),
                    std::ptr::null_mut(),
                    std::ptr::null_mut(),
                    flags,
                )
            })?;
            // SAFETY: the descriptor is new and has no other owner.
            Ok(unsafe { OwnedFd::from_raw_fd(conn) })
        };
        let conn = self.0.async_io(Interest::READABLE, accept).await?;
        Socket::new(conn)
    }

    /// Reads one packet, with its descriptors.
    pub async fn recv(&self, buf: &mut [u8]) -> io::Result<Packet> {
        self.0
            .async_io(Interest::READABLE, |fd| recv(fd, buf))
            .await
    }

    /// Sends one packet.
    pub async fn send(&self, message: &[u8]) -> io::Result<()> {
        let send = |fd: &OwnedFd| {
            // SAFETY: the pointer and the length are those of message.
            check(unsafe {
                libc::send(
                    fd.as_raw_fd(),
                    message.as_ptr().cast(),
                    message.len(),
                    libc::MSG_NOSIGNAL,
                )
            })?;
            Ok(())
        };
        self.0.async_io(Interest::WRITABLE, send).await
    }

    #[cfg(test)]
    pub fn as_raw_fd(&self) -> std::os::fd::RawFd {
        self.0.get_ref().as_raw_fd()
    }
}

fn recv(fd: &OwnedFd, buf: &mut [u8]) -> io::Result<Packet> {
    let mut control = [0u64; CONTROL_WORDS];
    let mut iov = libc::iovec {
        iov_base: buf.as_mut_ptr().cast(),
        iov_len: buf.len(),
    };
    // SAFETY: a msghdr of zeros is a valid value.
    let mut header: libc::msghdr = unsafe { mem::zeroed() };
    header.msg_iov = &mut iov;
    header.msg_iovlen = 1;
    header.msg_control = control.as_mut_ptr().cast();
    header.msg_controllen = mem::size_of_val(&control) as _;
    // SAFETY: header names buf and control, which live through the call.
    let len = check(unsafe { libc::recvmsg(fd.as_raw_fd(), &mut header, libc::MSG_CMSG_CLOEXEC) })?;
    let mut fds = Vec::new();
    // SAFETY: the macros walk the control data that the kernel wrote, and
    // each descriptor of SCM_RIGHTS is new and has no other owner.
    unsafe {
        let mut part = libc::CMSG_FIRSTHDR(&header);
        while !part.is_null() {
            if (*part).cmsg_level == libc::SOL_SOCKET && (*part).cmsg_type == libc::SCM_RIGHTS {
                let data = libc::CMSG_DATA(part).cast::<libc::c_int>();
                let bytes = (*part).cmsg_len as usize - libc::CMSG_LEN(0) as usize;
                for i in 0..bytes / mem::size_of::<libc::c_int>() {
                    fds.push(OwnedFd::from_raw_fd(data.add(i).read_unaligned()));
                }
            }
            part = libc::CMSG_NXTHDR(&header, part);
        }
    }
    let cut = header.msg_flags & (libc::MSG_TRUNC | libc::MSG_CTRUNC) != 0;
    Ok(Packet {
        len: len as usize,
        cut,
        fds,
    })
}
