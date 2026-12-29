//! What the tests of the seat use.

use socket2::{Domain, SockAddr, Socket, Type};
use std::fs::{self, File};
use std::io;
use std::os::fd::AsRawFd;
use std::os::unix::fs::MetadataExt;
use std::os::unix::net::UnixStream;
use std::os::unix::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::Duration;

pub const KEEP: usize = 64 * 1024;
/// The least that one free gives back.
const FREE: u64 = 64 * 1024;

/// A directory of one test, which goes with it.
pub struct Dir(pub PathBuf);

impl Dir {
    pub fn new(test: &str) -> Dir {
        let path =
            std::env::temp_dir().join(format!("sealab-tether-{}-{test}", std::process::id()));
        fs::create_dir(&path).unwrap();
        Dir(path)
    }

    pub fn join(&self, name: &str) -> PathBuf {
        self.0.join(name)
    }
}

impl Drop for Dir {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

/// `length` bytes of every value, in an order with no short period.
pub fn bytes(length: usize, seed: u64) -> Vec<u8> {
    let mut state = seed;
    (0..length)
        .map(|_| {
            state = state.wrapping_mul(6364136223846793005).wrapping_add(1);
            (state >> 56) as u8
        })
        .collect()
}

/// The first byte of data of the file.
pub fn first_data(file: &Path) -> u64 {
    let file = File::open(file).unwrap();
    // SAFETY: the call takes no pointer.
    let at = unsafe { libc::lseek(file.as_raw_fd(), 0, libc::SEEK_DATA) };
    u64::try_from(at).unwrap()
}

/// The file holds the last `KEEP` bytes of `all`, and takes no more room than
/// its bound.
pub fn holds_the_end(file: &Path, all: &[u8]) {
    let text = fs::read(file).unwrap();
    assert_eq!(text.len(), all.len());
    assert!(
        text[text.len() - KEEP..] == all[all.len() - KEEP..],
        "the last bytes differ"
    );
    let meta = fs::metadata(file).unwrap();
    let block = meta.blksize();
    let cut = (all.len() - KEEP) as u64;
    let first = first_data(file);
    assert!(first <= cut, "{first} is past {cut}");
    assert!(first + FREE + block >= cut, "{first} is far below {cut}");
    assert!(meta.blocks() * 512 <= KEEP as u64 + FREE + block);
}

/// The count of the seccomp filters of a process.
pub fn filters(process: &str) -> u32 {
    let status = fs::read_to_string(format!("/proc/{process}/status")).unwrap();
    let count = status
        .lines()
        .find_map(|line| line.strip_prefix("Seccomp_filters:"));
    count.unwrap().trim().parse().unwrap()
}

/// Makes `command` run as on a kernel with no Landlock: a filter, which the
/// program and its children inherit, gives `ENOSYS` for a new rule set.
pub fn without_landlock(command: &mut Command) -> &mut Command {
    let insn = |code: u32, jf, k| libc::sock_filter {
        code: code as u16,
        jt: 0,
        jf,
        k,
    };
    let mut filter = [
        // The number of the call.
        insn(libc::BPF_LD | libc::BPF_W | libc::BPF_ABS, 0, 0),
        insn(
            libc::BPF_JMP | libc::BPF_JEQ | libc::BPF_K,
            1,
            libc::SYS_landlock_create_ruleset as u32,
        ),
        insn(
            libc::BPF_RET | libc::BPF_K,
            0,
            libc::SECCOMP_RET_ERRNO | libc::ENOSYS as u32,
        ),
        insn(libc::BPF_RET | libc::BPF_K, 0, libc::SECCOMP_RET_ALLOW),
    ];
    // SAFETY: the closure calls `prctl` alone, which is async-signal-safe, and
    // the kernel reads the filter that the closure owns.
    unsafe {
        command.pre_exec(move || {
            let program = libc::sock_fprog {
                len: filter.len() as u16,
                filter: filter.as_mut_ptr(),
            };
            if libc::prctl(libc::PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != 0
                || libc::prctl(libc::PR_SET_SECCOMP, libc::SECCOMP_MODE_FILTER, &program) != 0
            {
                return Err(std::io::Error::last_os_error());
            }
            Ok(())
        })
    }
}

/// Calls again while a signal interrupts. The kernel does not restart a socket
/// call that has a timeout, so a signal that arrives during one makes it fail
/// with `EINTR`. Under load the tests of the seat met that failure. Which signal
/// it was is not known; a `SIGCHLD` of a child that a test starts is likely.
pub fn uninterrupted<T>(mut call: impl FnMut() -> io::Result<T>) -> io::Result<T> {
    loop {
        match call() {
            Err(error) if error.kind() == io::ErrorKind::Interrupted => {}
            done => return done,
        }
    }
}

pub fn record_socket() -> Socket {
    Socket::new(Domain::UNIX, Type::SEQPACKET, None).unwrap()
}

/// Sends one record with each descriptor of `fds`, of which there are two at
/// most.
fn send_passing(socket: i32, bytes: &[u8], fds: &[i32]) {
    let mut control = [0u64; 16];
    let mut iov = libc::iovec {
        iov_base: bytes.as_ptr() as *mut _,
        iov_len: bytes.len(),
    };
    // SAFETY: `msghdr` is plain data, and all zero is a valid value of it.
    let mut message: libc::msghdr = unsafe { std::mem::zeroed() };
    message.msg_iov = &mut iov;
    message.msg_iovlen = 1;
    message.msg_control = control.as_mut_ptr().cast();
    let size = 4 * fds.len() as u32;
    // SAFETY: `control` is larger than the space of two descriptors, so the
    // header and its data lie inside it.
    unsafe {
        message.msg_controllen = libc::CMSG_SPACE(size) as _;
        let header = libc::CMSG_FIRSTHDR(&message);
        (*header).cmsg_level = libc::SOL_SOCKET;
        (*header).cmsg_type = libc::SCM_RIGHTS;
        (*header).cmsg_len = libc::CMSG_LEN(size) as _;
        for (at, fd) in fds.iter().enumerate() {
            libc::CMSG_DATA(header)
                .cast::<libc::c_int>()
                .add(at)
                .write_unaligned(*fd);
        }
        if fds.is_empty() {
            message.msg_control = std::ptr::null_mut();
            message.msg_controllen = 0;
        }
        assert!(libc::sendmsg(socket, &message, 0) >= 0);
    }
}

/// The number under which the tether of a served task gets its listening socket:
/// above each number that this process has open.
const SERVE_AT: i32 = 900;

/// The id of a served task.
pub const TASK_ID: &str = "k3v9x2ma";

/// The test in the place of the Runner, which binds the task's socket, and of
/// the Linker, which delivers on it, as `docs/reference/connect.md` says.
pub struct Bound {
    /// Open until the tether has inherited it.
    _listener: Socket,
    path: PathBuf,
}

/// One delivery, at the Linker's end.
pub struct Delivery(pub Socket);

/// A `CONNECT` as the page lays it out.
pub fn connect_record(name: &str, rest: &str, early: &[u8]) -> Vec<u8> {
    let trace = b"00-4bf92f3577b34da6a3ce929d0e0e4736-b7ad6b7169203331-01";
    let mut record = vec![1];
    record.extend([7; 16]);
    record.extend(trace);
    record.push(0);
    for text in [
        b"/k3v9x2ma".as_slice(),
        name.as_bytes(),
        rest.as_bytes(),
        b"",
        early,
    ] {
        record.extend((text.len() as u16).to_be_bytes());
        record.extend(text);
    }
    record
}

impl Bound {
    /// Binds the task's socket at `path`, and gives `command` the variables and
    /// the descriptor of a served task.
    pub fn new(path: PathBuf, command: &mut Command) -> Bound {
        let socket = record_socket();
        socket.bind(&SockAddr::unix(&path).unwrap()).unwrap();
        socket.listen(8).unwrap();
        let fd = socket.as_raw_fd();
        command
            .env("SEALAB_TETHER_SERVE", SERVE_AT.to_string())
            .env("SEALAB_TETHER_TASK", TASK_ID);
        // SAFETY: the closure calls `dup2` alone, which is async-signal-safe.
        unsafe {
            command.pre_exec(move || {
                if libc::dup2(fd, SERVE_AT) < 0 {
                    return Err(io::Error::last_os_error());
                }
                Ok(())
            });
        }
        Bound {
            _listener: socket,
            path,
        }
    }

    /// Connects, and sends `record` with one end of a new connection. It gives
    /// the delivery and the client's end.
    pub fn deliver(&self, record: &[u8]) -> (Delivery, UnixStream) {
        let (given, client) = UnixStream::pair().unwrap();
        (self.send(record, &[given.as_raw_fd()]), client)
    }

    /// Connects, and sends `record` with each descriptor of `fds`.
    pub fn send(&self, record: &[u8], fds: &[i32]) -> Delivery {
        let socket = record_socket();
        socket
            .connect(&SockAddr::unix(&self.path).unwrap())
            .unwrap();
        socket
            .set_read_timeout(Some(Duration::from_secs(20)))
            .unwrap();
        send_passing(socket.as_raw_fd(), record, fds);
        Delivery(socket)
    }
}

impl Delivery {
    /// The next message of the tether, or nothing at the end of the delivery.
    pub fn answer(&self) -> Vec<u8> {
        let mut bytes = [0; 8192];
        // SAFETY: the kernel writes at most `bytes.len()` bytes of `bytes`.
        let got = uninterrupted(|| {
            let length = unsafe {
                libc::recv(
                    self.0.as_raw_fd(),
                    bytes.as_mut_ptr().cast(),
                    bytes.len(),
                    0,
                )
            };
            usize::try_from(length).map_err(|_| io::Error::last_os_error())
        });
        bytes[..got.expect("no answer")].to_vec()
    }

    pub fn accepted(&self) {
        let id = TASK_ID.as_bytes();
        let expected = [&[2, 3, 0, id.len() as u8][..], id].concat();
        assert_eq!(self.answer(), expected);
    }

    pub fn switched(&self) {
        self.0.send(&[4]).unwrap();
    }
}
