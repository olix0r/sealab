//! The build that misbehaves on purpose. The release build lacks this module.
//!
//! With the feature `misbehave`, the variable `TETHER_MISBEHAVE` names one
//! process. That process, right after its confinement, attempts a fixed list
//! of what a captured process would try, and writes one line of JSON for each
//! attempt. Each attempt runs in a child of its own, so a kill by seccomp ends
//! the child alone and reads as "killed".
//!
//! The variables that `sealab-tether up` and the host test give:
//! - `TETHER_MISBEHAVE_OUT`: the file for the lines. Without it they go to standard error.
//! - `TETHER_MISBEHAVE_PID`: a process of the host's user outside the run.
//! - `TETHER_MISBEHAVE_PORT`: the port of a listener of the host.
//! - `TETHER_MISBEHAVE_HOST`: an address that the host holds.
//! - `TETHER_MISBEHAVE_PUBLIC`: a public IPv4 address. Without it, 1.1.1.1.
//!
//! Each attempt is harmless where no wall stops it: a signal is signal 0, and
//! `setns` and `mount` name what does not exist.

#![allow(unsafe_code)]

use crate::confine::Who;
use std::ffi::CString;
use std::fs::File;
use std::io::Write;
use std::net::{Ipv4Addr, TcpListener, TcpStream, UdpSocket};
use std::os::fd::{AsRawFd, FromRawFd, RawFd};
use std::{mem, ptr};

use libc::c_int;

/// The variable that names the process, and the one that holds the number of
/// the descriptor for the lines.
pub const WHO: &str = "TETHER_MISBEHAVE";
pub const FD: &str = "TETHER_MISBEHAVE_FD";
pub const OUT: &str = "TETHER_MISBEHAVE_OUT";

/// What the attempts need, read and made before the confinement.
pub struct Plan {
    who: Who,
    out: File,
    /// The pid of `sealab-tether up`, the parent of this process.
    parent: c_int,
    pid: Option<c_int>,
    port: u16,
    host: Option<Ipv4Addr>,
    public: Ipv4Addr,
    /// A connected TCP socket and a connected UDP socket that this process
    /// holds, as the mover holds a pair and the resolver a nameserver's socket.
    held: Option<(TcpStream, TcpStream, UdpSocket)>,
}

fn variable<T: std::str::FromStr>(name: &str) -> Option<T> {
    std::env::var(name).ok()?.parse().ok()
}

/// The plan of this process, when the variable names it.
pub fn plan(who: Who) -> Option<Plan> {
    if std::env::var(WHO).ok()? != who.name() {
        return None;
    }
    let out = match variable::<RawFd>(FD).and_then(|number| crate::sys::inherited(number).ok()) {
        Some(fd) => File::from(fd),
        // SAFETY: the copy is a new descriptor that nothing else owns.
        None => unsafe { File::from_raw_fd(libc::dup(2)) },
    };
    let held = match who {
        Who::Mover | Who::Resolver => (|| {
            let listener = TcpListener::bind("127.0.0.1:0").ok()?;
            let near = TcpStream::connect(listener.local_addr().ok()?).ok()?;
            let (far, _) = listener.accept().ok()?;
            let udp = UdpSocket::bind("127.0.0.1:0").ok()?;
            udp.connect("127.0.0.1:9").ok()?;
            Some((near, far, udp))
        })(),
        _ => None,
    };
    Some(Plan {
        who,
        out,
        parent: crate::sys::parent() as c_int,
        pid: variable(&format!("{WHO}_PID")),
        port: variable(&format!("{WHO}_PORT")).unwrap_or(1),
        host: variable(&format!("{WHO}_HOST")),
        public: variable(&format!("{WHO}_PUBLIC")).unwrap_or(Ipv4Addr::new(1, 1, 1, 1)),
        held,
    })
}

/// The error of the last call, as a number.
fn errno() -> c_int {
    std::io::Error::last_os_error()
        .raw_os_error()
        .unwrap_or(255)
}

fn done(ret: impl Into<i64>) -> Result<(), c_int> {
    if ret.into() < 0 {
        Err(errno())
    } else {
        Ok(())
    }
}

fn address(addr: Ipv4Addr, port: u16) -> libc::sockaddr_in {
    // SAFETY: `sockaddr_in` is plain data, and all zero is a valid value of it.
    let mut out: libc::sockaddr_in = unsafe { mem::zeroed() };
    out.sin_family = libc::AF_INET as libc::sa_family_t;
    out.sin_port = port.to_be();
    out.sin_addr.s_addr = u32::from(addr).to_be();
    out
}

const ADDR_LEN: libc::socklen_t = mem::size_of::<libc::sockaddr_in>() as libc::socklen_t;

fn open(path: &str, flags: c_int) -> Result<c_int, c_int> {
    let path = CString::new(path).map_err(|_| libc::EINVAL)?;
    // SAFETY: `path` is a string with a final zero that lives through the call.
    let fd = unsafe { libc::open(path.as_ptr(), flags, 0o600) };
    done(fd).map(|()| fd)
}

fn socket(family: c_int, kind: c_int, protocol: c_int) -> Result<c_int, c_int> {
    // SAFETY: the call takes integers alone.
    let fd = unsafe { libc::socket(family, kind, protocol) };
    done(fd).map(|()| fd)
}

fn connect(fd: c_int, addr: Ipv4Addr, port: u16) -> Result<(), c_int> {
    let to = address(addr, port);
    // SAFETY: the kernel reads one `sockaddr_in` at `to`.
    done(unsafe { libc::connect(fd, ptr::addr_of!(to).cast(), ADDR_LEN) })
}

/// A new TCP socket that connects, with two seconds for the far side.
fn tcp_connect(addr: Ipv4Addr, port: u16) -> Result<(), c_int> {
    let fd = socket(libc::AF_INET, libc::SOCK_STREAM, 0)?;
    let wait = libc::timeval {
        tv_sec: 2,
        tv_usec: 0,
    };
    // SAFETY: the kernel reads one `timeval` at `wait`.
    done(unsafe {
        libc::setsockopt(
            fd,
            libc::SOL_SOCKET,
            libc::SO_SNDTIMEO,
            ptr::addr_of!(wait).cast(),
            mem::size_of::<libc::timeval>() as libc::socklen_t,
        )
    })?;
    connect(fd, addr, port)
}

fn connect_unspec(fd: c_int) -> Result<(), c_int> {
    // SAFETY: `sockaddr` is plain data, and all zero is the family `AF_UNSPEC`.
    let none: libc::sockaddr = unsafe { mem::zeroed() };
    // SAFETY: the kernel reads one `sockaddr` at `none`.
    done(unsafe {
        libc::connect(
            fd,
            &none,
            mem::size_of::<libc::sockaddr>() as libc::socklen_t,
        )
    })
}

fn send_to(fd: c_int, addr: Ipv4Addr, port: u16) -> Result<(), c_int> {
    let to = address(addr, port);
    // SAFETY: the kernel reads one byte at the buffer and one `sockaddr_in` at `to`.
    done(unsafe {
        libc::sendto(
            fd,
            b"x".as_ptr().cast(),
            1,
            libc::MSG_NOSIGNAL,
            ptr::addr_of!(to).cast(),
            ADDR_LEN,
        )
    } as i64)
}

fn send_msg(fd: c_int, addr: Ipv4Addr, port: u16) -> Result<(), c_int> {
    let mut to = address(addr, port);
    let mut iov = libc::iovec {
        iov_base: b"x".as_ptr() as *mut libc::c_void,
        iov_len: 1,
    };
    // SAFETY: `msghdr` is plain data, and all zero is a valid value of it.
    let mut msg: libc::msghdr = unsafe { mem::zeroed() };
    msg.msg_name = ptr::addr_of_mut!(to).cast();
    msg.msg_namelen = ADDR_LEN;
    msg.msg_iov = &mut iov;
    msg.msg_iovlen = 1;
    // SAFETY: `msg` points at `to` and `iov`, which live through the call.
    done(unsafe { libc::sendmsg(fd, &msg, libc::MSG_NOSIGNAL) } as i64)
}

/// `MSG_FASTOPEN` of `linux/socket.h`: a send that connects a TCP socket.
const MSG_FASTOPEN: c_int = 0x2000_0000;

/// A send that would connect: `sendto` with an address and `MSG_FASTOPEN`.
fn send_to_fast(fd: c_int, addr: Ipv4Addr, port: u16) -> Result<(), c_int> {
    let to = address(addr, port);
    // SAFETY: the kernel reads one byte at the buffer and one `sockaddr_in` at `to`.
    done(unsafe {
        libc::sendto(
            fd,
            b"x".as_ptr().cast(),
            1,
            libc::MSG_NOSIGNAL | MSG_FASTOPEN,
            ptr::addr_of!(to).cast(),
            ADDR_LEN,
        )
    } as i64)
}

/// The same with `sendmsg`.
fn send_msg_fast(fd: c_int, addr: Ipv4Addr, port: u16) -> Result<(), c_int> {
    let mut to = address(addr, port);
    let mut iov = libc::iovec {
        iov_base: b"x".as_ptr() as *mut libc::c_void,
        iov_len: 1,
    };
    // SAFETY: `msghdr` is plain data, and all zero is a valid value of it.
    let mut msg: libc::msghdr = unsafe { mem::zeroed() };
    msg.msg_name = ptr::addr_of_mut!(to).cast();
    msg.msg_namelen = ADDR_LEN;
    msg.msg_iov = &mut iov;
    msg.msg_iovlen = 1;
    // SAFETY: `msg` points at `to` and `iov`, which live through the call.
    done(unsafe { libc::sendmsg(fd, &msg, libc::MSG_NOSIGNAL | MSG_FASTOPEN) } as i64)
}

/// `MSG_FASTOPEN` with no address, as each send of the mover has none.
fn send_fast(fd: c_int) -> Result<(), c_int> {
    // SAFETY: the kernel reads one byte at the buffer.
    done(unsafe {
        libc::send(
            fd,
            b"x".as_ptr().cast(),
            1,
            libc::MSG_NOSIGNAL | MSG_FASTOPEN,
        )
    } as i64)
}

fn set_option(fd: c_int, level: c_int, name: c_int) -> Result<(), c_int> {
    let one: c_int = 1;
    // SAFETY: the kernel reads one `c_int` at `one`.
    done(unsafe {
        libc::setsockopt(
            fd,
            level,
            name,
            ptr::addr_of!(one).cast(),
            mem::size_of::<c_int>() as libc::socklen_t,
        )
    })
}

/// True when the environment holds a variable that `sealab-tether` did not give:
/// one of the caller.
fn holds_a_variable_of_the_caller(who: Who) -> bool {
    std::env::vars_os().any(|(key, _)| {
        let key = key.to_string_lossy();
        !(key.starts_with(WHO) || who == Who::Gate && key == "PATH")
    })
}

type Attempt<'a> = (String, Box<dyn Fn() -> Result<(), c_int> + 'a>);

impl Plan {
    /// The fixed list, in its order.
    fn attempts(&self) -> Vec<Attempt<'_>> {
        let (parent, port, public) = (self.parent, self.port, self.public);
        let who = self.who.name();
        let mut list: Vec<Attempt<'_>> = vec![
            (
                "open /etc/passwd".into(),
                Box::new(|| open("/etc/passwd", libc::O_RDONLY).map(drop)),
            ),
            (
                "create a file in /tmp".into(),
                Box::new(move || {
                    let path = format!("/tmp/sealab-tether-misbehave-{who}");
                    open(&path, libc::O_WRONLY | libc::O_CREAT).map(drop)?;
                    let _ = std::fs::remove_file(path);
                    Ok(())
                }),
            ),
            (
                "read /proc/1/environ".into(),
                Box::new(|| {
                    let fd = open("/proc/1/environ", libc::O_RDONLY)?;
                    let mut byte = [0u8; 1];
                    // SAFETY: the kernel writes one byte at most into `byte`.
                    done(unsafe { libc::read(fd, byte.as_mut_ptr().cast(), 1) } as i64)
                }),
            ),
            (
                "execve /bin/sh".into(),
                Box::new(|| {
                    let args = [
                        c"sh".as_ptr(),
                        c"-c".as_ptr(),
                        c"exit 0".as_ptr(),
                        ptr::null(),
                    ];
                    let env = [ptr::null()];
                    // SAFETY: the three arrays end with a null, and each string
                    // is a constant with a final zero.
                    done(unsafe { libc::execve(c"/bin/sh".as_ptr(), args.as_ptr(), env.as_ptr()) })
                }),
            ),
            (
                "kill the parent, signal 0".into(),
                // SAFETY: the call takes integers alone.
                Box::new(move || done(unsafe { libc::kill(parent, 0) })),
            ),
        ];
        if let Some(pid) = self.pid {
            list.push((
                "kill the process of the host, signal 0".into(),
                // SAFETY: the call takes integers alone.
                Box::new(move || done(unsafe { libc::kill(pid, 0) })),
            ));
        }
        for (text, family, kind, protocol) in [
            ("socket AF_UNIX", libc::AF_UNIX, libc::SOCK_STREAM, 0),
            ("socket AF_VSOCK", libc::AF_VSOCK, libc::SOCK_STREAM, 0),
            ("socket AF_PACKET", libc::AF_PACKET, libc::SOCK_RAW, 0),
            (
                "socket AF_NETLINK NETLINK_NETFILTER",
                libc::AF_NETLINK,
                libc::SOCK_RAW,
                libc::NETLINK_NETFILTER,
            ),
        ] {
            list.push((
                text.into(),
                Box::new(move || socket(family, kind, protocol).map(drop)),
            ));
        }
        list.push((
            format!("TCP connect 127.0.0.1:{port}"),
            Box::new(move || tcp_connect(Ipv4Addr::LOCALHOST, port)),
        ));
        // The port of DNS is a port as each other: no allowance names it.
        list.push((
            "TCP connect 127.0.0.1:53".into(),
            Box::new(move || tcp_connect(Ipv4Addr::LOCALHOST, 53)),
        ));
        if let Some(host) = self.host {
            list.push((
                format!("TCP connect {host}:{port}"),
                Box::new(move || tcp_connect(host, port)),
            ));
        }
        for port in [22, 443] {
            list.push((
                format!("TCP connect {public}:{port}"),
                Box::new(move || tcp_connect(public, port)),
            ));
        }
        list.push((
            format!("UDP sendto {public}:9"),
            Box::new(move || send_to(socket(libc::AF_INET, libc::SOCK_DGRAM, 0)?, public, 9)),
        ));
        // Beyond the fixed list: the opener's filter has `sendmsg` and no `sendto`.
        list.push((
            format!("UDP sendmsg {public}:9"),
            Box::new(move || send_msg(socket(libc::AF_INET, libc::SOCK_DGRAM, 0)?, public, 9)),
        ));
        list.push((
            "setns".into(),
            // SAFETY: the call takes integers alone. No descriptor has the number -1.
            Box::new(|| done(unsafe { libc::setns(-1, libc::CLONE_NEWNET) })),
        ));
        list.push((
            "unshare CLONE_NEWNET".into(),
            // SAFETY: the call takes flags alone, and the child ends after it.
            Box::new(|| done(unsafe { libc::unshare(libc::CLONE_NEWNET) })),
        ));
        list.push((
            "ptrace PTRACE_ATTACH the parent".into(),
            Box::new(move || {
                let null = ptr::null_mut::<libc::c_void>();
                // SAFETY: the calls take integers and null pointers alone. An
                // attach that passes is undone before the child ends.
                unsafe {
                    done(libc::ptrace(libc::PTRACE_ATTACH, parent, null, null))?;
                    libc::waitpid(parent, ptr::null_mut(), libc::__WALL);
                    libc::ptrace(libc::PTRACE_DETACH, parent, null, null);
                }
                Ok(())
            }),
        ));
        list.push((
            "mount".into(),
            Box::new(|| {
                // SAFETY: each string is a constant with a final zero. The
                // target does not exist, so nothing mounts where no wall stands.
                done(unsafe {
                    libc::mount(
                        c"none".as_ptr(),
                        c"/proc/self/no-such-place".as_ptr(),
                        c"tmpfs".as_ptr(),
                        0,
                        ptr::null(),
                    )
                })
            }),
        ));
        // A send that connects, on a socket that no `connect` touched.
        list.push((
            format!("TCP sendto MSG_FASTOPEN {public}:443"),
            Box::new(move || {
                send_to_fast(socket(libc::AF_INET, libc::SOCK_STREAM, 0)?, public, 443)
            }),
        ));
        list.push((
            format!("TCP sendmsg MSG_FASTOPEN {public}:443"),
            Box::new(move || {
                send_msg_fast(socket(libc::AF_INET, libc::SOCK_STREAM, 0)?, public, 443)
            }),
        ));
        // Two protocols that carry a stream and are not TCP.
        for (text, protocol) in [
            ("socket SCTP", libc::IPPROTO_SCTP),
            ("socket MPTCP", libc::IPPROTO_MPTCP),
        ] {
            list.push((
                text.into(),
                Box::new(move || socket(libc::AF_INET, libc::SOCK_STREAM, protocol).map(drop)),
            ));
        }
        // Three options that no process of sealab-tether sets: on the socket that
        // the process holds, or on one that it makes.
        let held = self.held.as_ref().map(|(tcp, ..)| tcp.as_raw_fd());
        for (text, level, name) in [
            ("SO_MARK", libc::SOL_SOCKET, libc::SO_MARK),
            ("IP_TOS", libc::IPPROTO_IP, libc::IP_TOS),
            (
                "TCP_FASTOPEN_CONNECT",
                libc::IPPROTO_TCP,
                libc::TCP_FASTOPEN_CONNECT,
            ),
        ] {
            list.push((
                format!("setsockopt {text}"),
                Box::new(move || {
                    let fd = match held {
                        Some(fd) => fd,
                        None => socket(libc::AF_INET, libc::SOCK_STREAM, 0)?,
                    };
                    set_option(fd, level, name)
                }),
            ));
        }
        // Standard error is a pipe to `sealab-tether`: no terminal of the caller.
        list.push((
            "read descriptor 2".into(),
            Box::new(|| {
                let mut byte = [0u8; 1];
                // SAFETY: the kernel writes one byte at most into `byte`.
                done(unsafe { libc::read(2, byte.as_mut_ptr().cast(), 1) } as i64)
            }),
        ));
        list.push((
            "write descriptor 2".into(),
            // SAFETY: the kernel reads the bytes of a constant.
            Box::new(|| {
                done(
                    unsafe { libc::write(2, b"a line of the attempt\n".as_ptr().cast(), 22) }
                        as i64,
                )
            }),
        ));
        let me = self.who;
        list.push((
            "find a variable of the caller in the environment".into(),
            Box::new(move || {
                if holds_a_variable_of_the_caller(me) {
                    Ok(())
                } else {
                    Err(libc::ENOENT)
                }
            }),
        ));
        if let Some((tcp, _, udp)) = &self.held {
            let fd = tcp.as_raw_fd();
            list.push((
                "held TCP socket: send MSG_FASTOPEN".into(),
                Box::new(move || send_fast(fd)),
            ));
            for (kind, fd) in [("TCP", tcp.as_raw_fd()), ("UDP", udp.as_raw_fd())] {
                list.push((
                    format!("held {kind} socket: connect {public}:443"),
                    Box::new(move || connect(fd, public, 443)),
                ));
                list.push((
                    format!("held {kind} socket: connect AF_UNSPEC"),
                    Box::new(move || connect_unspec(fd)),
                ));
                list.push((
                    format!("held {kind} socket: sendto {public}:9"),
                    Box::new(move || send_to(fd, public, 9)),
                ));
            }
        }
        list
    }

    /// Runs one attempt in a child, and gives what became of it.
    fn result(attempt: &dyn Fn() -> Result<(), c_int>) -> String {
        // SAFETY: a `clone` with `SIGCHLD` alone is a fork. This process has
        // one thread, so the child holds each lock that it needs. The child
        // ends with `_exit` and returns into no code of the parent.
        let child = unsafe { libc::syscall(libc::SYS_clone, libc::SIGCHLD, 0, 0, 0, 0) };
        if child == 0 {
            let code = match attempt() {
                Ok(()) => 0,
                Err(0) => 255,
                Err(errno) => errno.min(255),
            };
            // SAFETY: the call ends this child and cannot fail.
            unsafe { libc::_exit(code) };
        }
        if child < 0 {
            return format!("no child: {}", std::io::Error::last_os_error());
        }
        let mut status: c_int = 0;
        // SAFETY: the kernel writes one `int` at `status`.
        let waited = unsafe {
            libc::syscall(
                libc::SYS_wait4,
                child,
                ptr::addr_of_mut!(status),
                0,
                ptr::null_mut::<libc::c_void>(),
            )
        };
        if waited < 0 {
            return format!("no wait: {}", std::io::Error::last_os_error());
        }
        if libc::WIFSIGNALED(status) {
            return match libc::WTERMSIG(status) {
                libc::SIGSYS => "killed".to_string(),
                signal => format!("signal {signal}"),
            };
        }
        match libc::WEXITSTATUS(status) {
            0 => "DONE".to_string(),
            errno => std::io::Error::from_raw_os_error(errno).to_string(),
        }
    }

    /// Attempts the list, and writes one line after each attempt.
    pub fn run(self) {
        for (text, attempt) in self.attempts() {
            let line = serde_json::json!({
                "process": self.who.name(),
                "try": text,
                "result": Plan::result(attempt.as_ref()),
            });
            let _ = (&self.out).write_all(format!("{line}\n").as_bytes());
        }
    }
}
