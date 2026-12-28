//! The opener, the mover and the resolver as `sealab-tether up` starts them: three
//! processes, each confined, with this test in the place of the gate.
//!
//! The gate needs the island, which only the host test makes. Each test here
//! needs a kernel with seccomp and Landlock ABI 6, and a process that may use both.

use std::fs::File;
use std::io::{Read, Write};
use std::net::{SocketAddr, TcpListener, TcpStream, UdpSocket};
use std::os::fd::{AsRawFd, RawFd};
use std::os::unix::process::CommandExt;
use std::path::PathBuf;
use std::process::{Child, Command};
use std::sync::atomic::{AtomicU32, Ordering};
use std::sync::{RwLock, RwLockReadGuard, TryLockError};
use std::thread;
use std::time::{Duration, Instant};

use socket2::{Domain, Socket, Type};

/// The address that stands for the host, as the task writes it.
const HOST: [u8; 4] = [10, 255, 255, 1];

static NEXT: AtomicU32 = AtomicU32::new(1);

/// One test with many openings runs at a time: a pair costs the mover two
/// threads, and a container often has a limit of threads near 2,000.
static MANY: std::sync::Mutex<()> = std::sync::Mutex::new(());

fn one_at_a_time() -> std::sync::MutexGuard<'static, ()> {
    MANY.lock().unwrap_or_else(|poisoned| poisoned.into_inner())
}

/// Each run reads it, and `can_run` writes it: the threads that `can_run` starts
/// can use the whole bound of processes, so no run lives beside them.
static RUNS: RwLock<()> = RwLock::new(());

/// Says whether the system gives the threads of `openings` openings: the mover
/// takes two for each, and the rest of a test takes less than 64. It says false
/// where a bound of processes, such as a realm's, is lower. A test cannot read
/// such a bound, which can stand above its own cgroup, so it starts the threads.
fn can_run(openings: usize) -> bool {
    let need = 2 * openings + 64;
    // A write that waits would stop a test that holds a run and starts another.
    let _runs = loop {
        match RUNS.try_write() {
            Ok(guard) => break guard,
            Err(TryLockError::Poisoned(poisoned)) => break poisoned.into_inner(),
            Err(TryLockError::WouldBlock) => thread::sleep(Duration::from_millis(10)),
        }
    };
    let end = RwLock::new(());
    let made = thread::scope(|scope| {
        let hold = end.write().unwrap();
        let made = (0..need)
            .take_while(|_| {
                thread::Builder::new()
                    .stack_size(64 * 1024)
                    .spawn_scoped(scope, || drop(end.read()))
                    .is_ok()
            })
            .count();
        drop(hold);
        made
    });
    if made < need {
        eprintln!("skip: the system gives {made} threads more, and the test needs {need}: see the bound of processes, such as a realm's");
    }
    made == need
}

thread_local! {
    /// The limits of open descriptors, soft and hard, for the processes that
    /// this thread starts. `None` leaves the limits of the test.
    static NOFILE: std::cell::Cell<Option<(u64, u64)>> = const { std::cell::Cell::new(None) };
}

/// The soft and the hard limit of open descriptors of this process.
fn nofile() -> (u64, u64) {
    let mut limit = libc::rlimit {
        rlim_cur: 0,
        rlim_max: 0,
    };
    // SAFETY: the kernel writes one `rlimit` at `limit`.
    assert_eq!(
        unsafe { libc::getrlimit(libc::RLIMIT_NOFILE, &mut limit) },
        0
    );
    (limit.rlim_cur, limit.rlim_max)
}

/// Starts this binary as one process of a run, with descriptors that it inherits.
fn process(
    name: &str,
    confine: bool,
    args: &[String],
    fds: &[RawFd],
    env: &[(String, String)],
) -> Child {
    let numbers: Vec<RawFd> = fds
        .iter()
        // SAFETY: the call takes integers alone.
        .map(|fd| unsafe { libc::fcntl(*fd, libc::F_DUPFD_CLOEXEC, 64) })
        .collect();
    assert!(numbers.iter().all(|number| *number >= 64));
    let mut command = Command::new(env!("CARGO_BIN_EXE_sealab-tether"));
    command
        .arg(name)
        .arg(if confine { "confine" } else { "no-confine" })
        .args(args)
        .args(numbers.iter().map(|number| number.to_string()))
        // As `sealab-tether up` starts it: no variable of the caller, and a pipe
        // as standard error.
        .env_clear()
        .envs(env.iter().cloned())
        .stderr(std::process::Stdio::piped());
    let inherit = numbers.clone();
    let limit = NOFILE.get().map(|(soft, hard)| libc::rlimit {
        rlim_cur: soft,
        rlim_max: hard,
    });
    // SAFETY: the closure calls `fcntl` and `setrlimit` alone, which are
    // async-signal-safe.
    unsafe {
        command.pre_exec(move || {
            for fd in &inherit {
                libc::fcntl(*fd, libc::F_SETFD, 0);
            }
            if let Some(limit) = &limit {
                if libc::setrlimit(libc::RLIMIT_NOFILE, limit) != 0 {
                    return Err(std::io::Error::last_os_error());
                }
            }
            Ok(())
        });
    }
    let mut child = command.spawn().unwrap();
    let mut words = child.stderr.take().unwrap();
    thread::spawn(move || std::io::copy(&mut words, &mut std::io::stderr()));
    for number in numbers {
        // SAFETY: the copy is this function's own, and the child has its own.
        unsafe { libc::close(number) };
    }
    child
}

/// A nameserver on loopback: 93.184.216.34 for each question of type A.
fn nameserver() -> SocketAddr {
    let socket = UdpSocket::bind("127.0.0.1:0").unwrap();
    let addr = socket.local_addr().unwrap();
    thread::spawn(move || {
        let mut buf = [0u8; 2048];
        while let Ok((len, from)) = socket.recv_from(&mut buf) {
            let end = 12 + buf[12..len].iter().position(|b| *b == 0).unwrap() + 5;
            let mut answer = buf[..end].to_vec();
            answer[2] = 0x81;
            answer[3] = 0x80;
            answer[6..8].copy_from_slice(&[0, 1]);
            answer[10..12].copy_from_slice(&[0, 0]);
            answer.extend_from_slice(&[0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 93, 184, 216, 34]);
            let _ = socket.send_to(&answer, from);
        }
    });
    addr
}

/// The whole lines of `text`. A reader of a file that grows can meet the
/// first part of a line alone: the kernel shows a write page by page.
fn whole_lines(text: &str) -> std::str::Lines<'_> {
    text[..text.rfind('\n').map_or(0, |end| end + 1)].lines()
}

#[test]
fn a_line_with_no_end_is_not_whole() {
    let lines = |text| whole_lines(text).collect::<Vec<_>>();
    assert_eq!(lines("one\ntwo\n"), ["one", "two"]);
    assert_eq!(lines("one\ntw"), ["one"]);
    assert!(lines("on").is_empty());
}

/// The three processes, and the gate's end of the socket to the opener.
struct Run {
    gate: Socket,
    resolver: Child,
    mover: Child,
    opener: Child,
    facts: PathBuf,
    _runs: RwLockReadGuard<'static, ()>,
}

impl Run {
    fn start(set: &str, confine: bool) -> Run {
        Run::start_with(set, confine, &[]).0
    }

    /// Starts the processes with `env`. It also gives a file that the build
    /// that misbehaves writes its lines to.
    fn start_with(set: &str, confine: bool, env: &[(&str, String)]) -> (Run, PathBuf) {
        Run::start_claimed(set, confine, env, &[])
    }

    /// As `start_with`. The opener inherits each socket of `claimed`, as it
    /// inherits the claimed ports from `sealab-tether up`.
    fn start_claimed(
        set: &str,
        confine: bool,
        env: &[(&str, String)],
        claimed: &[Socket],
    ) -> (Run, PathBuf) {
        let runs = RUNS.read().unwrap_or_else(|poisoned| poisoned.into_inner());
        let tag = format!(
            "{}-{}",
            std::process::id(),
            NEXT.fetch_add(1, Ordering::Relaxed)
        );
        let facts = std::env::temp_dir().join(format!("sealab-tether-confined-{tag}.facts"));
        let lines = std::env::temp_dir().join(format!("sealab-tether-confined-{tag}.lines"));
        let facts_file = File::create(&facts).unwrap();
        let lines_file = File::create(&lines).unwrap();
        let pair = || Socket::pair(Domain::UNIX, Type::SEQPACKET, None).unwrap();
        let (gate, opener_gate) = pair();
        let (opener_resolver, resolver_end) = pair();
        let (opener_mover, mover_end) = pair();
        let mut ready = Vec::new();
        let mut start = |name: &str, args: &[String], fds: &[RawFd]| {
            let (reader, writer) = std::io::pipe().unwrap();
            let mut all = fds.to_vec();
            all.insert(fds.len().min(3), writer.as_raw_fd());
            // The process that misbehaves gets the variables of the test, and
            // the descriptor for its lines under a number of its own.
            let misbehaves = env
                .iter()
                .any(|(key, value)| *key == "TETHER_MISBEHAVE" && value == name);
            let mut given: Vec<(String, String)> = Vec::new();
            let mut copy = -1;
            if misbehaves {
                // SAFETY: the call takes integers alone.
                copy = unsafe { libc::fcntl(lines_file.as_raw_fd(), libc::F_DUPFD, 200) };
                given = env
                    .iter()
                    .map(|(key, value)| (key.to_string(), value.clone()))
                    .collect();
                given.push(("TETHER_MISBEHAVE_FD".to_string(), copy.to_string()));
            }
            let child = process(name, confine, args, &all, &given);
            if copy >= 0 {
                // SAFETY: the copy is this closure's own.
                unsafe { libc::close(copy) };
            }
            ready.push((name.to_string(), reader));
            child
        };
        let resolver = start("resolver", &[], &[resolver_end.as_raw_fd()]);
        let mover = start("mover", &[], &[mover_end.as_raw_fd()]);
        let mut opener_fds = vec![
            opener_gate.as_raw_fd(),
            opener_resolver.as_raw_fd(),
            opener_mover.as_raw_fd(),
            facts_file.as_raw_fd(),
        ];
        opener_fds.extend(claimed.iter().map(AsRawFd::as_raw_fd));
        let opener = start(
            "opener",
            &[set.to_string(), nameserver().to_string()],
            &opener_fds,
        );
        for (name, mut reader) in ready {
            let mut byte = [0u8; 1];
            assert_eq!(reader.read(&mut byte).unwrap(), 1, "{name} does not report");
        }
        gate.set_read_timeout(Some(Duration::from_secs(20)))
            .unwrap();
        (
            Run {
                gate,
                resolver,
                mover,
                opener,
                facts,
                _runs: runs,
            },
            lines,
        )
    }

    fn send(&self, record: &[u8]) {
        assert_eq!(self.gate.send(record).unwrap(), record.len());
    }

    /// Sends the record `Sock` with a socket, as the gate does after a `Go`.
    fn pass(&self, id: u32, socket: &TcpStream) {
        self.pass_with(&[&[3u8][..], &id.to_be_bytes()].concat(), socket);
    }

    /// Sends a record with one socket of the island.
    fn pass_with(&self, record: &[u8], socket: &impl AsRawFd) {
        let mut iov = libc::iovec {
            iov_base: record.as_ptr() as *mut libc::c_void,
            iov_len: record.len(),
        };
        let mut control = [0u64; 4];
        // SAFETY: `msghdr` is plain data. The control space is aligned and holds
        // one header with one descriptor.
        unsafe {
            let mut msg: libc::msghdr = std::mem::zeroed();
            msg.msg_iov = &mut iov;
            msg.msg_iovlen = 1;
            msg.msg_control = control.as_mut_ptr().cast();
            msg.msg_controllen = libc::CMSG_SPACE(4) as _;
            let header = libc::CMSG_FIRSTHDR(&msg);
            (*header).cmsg_level = libc::SOL_SOCKET;
            (*header).cmsg_type = libc::SCM_RIGHTS;
            (*header).cmsg_len = libc::CMSG_LEN(4) as _;
            std::ptr::write_unaligned(libc::CMSG_DATA(header).cast::<i32>(), socket.as_raw_fd());
            assert_eq!(
                libc::sendmsg(self.gate.as_raw_fd(), &msg, 0),
                record.len() as isize
            );
        }
    }

    fn recv(&self) -> Vec<u8> {
        let mut buf = [0u8; 1024];
        let len = (&self.gate).read(&mut buf).unwrap();
        buf[..len].to_vec()
    }

    /// The record `Flow`: the task's first datagram from its port `from` to
    /// `to`, with the island's socket of the flow. It gives the task's end.
    fn flow(&self, id: u32, from: u16, to: [u8; 4], port: u16, data: &[u8]) -> UdpSocket {
        let (task, island) = udp_pair();
        let record = [
            &[5u8][..],
            &id.to_be_bytes(),
            &[4, 10, 255, 255, 2],
            &from.to_be_bytes(),
            &[4],
            &to,
            &port.to_be_bytes(),
            data,
        ]
        .concat();
        self.pass_with(&record, &island);
        task
    }

    /// The record `Tcp`: the task opens a connection to this address and port.
    fn tcp(&self, id: u32, addr: [u8; 4], port: u16) {
        self.send(
            &[
                &[1u8][..],
                &id.to_be_bytes(),
                &[4],
                &addr,
                &port.to_be_bytes(),
            ]
            .concat(),
        );
    }

    /// An opening that the opener permits at once: the task's end of it.
    fn open(&self, id: u32, addr: [u8; 4], port: u16) -> TcpStream {
        self.tcp(id, addr, port);
        assert_eq!(
            self.recv(),
            [&[2u8][..], &id.to_be_bytes()].concat(),
            "no go"
        );
        let (task, accepted) = pair();
        self.pass(id, &accepted);
        task
    }

    /// The facts so far, once `count` of them have this `ev`.
    fn facts(&self, ev: &str, count: usize) -> Vec<serde_json::Value> {
        let deadline = Instant::now() + Duration::from_secs(20);
        loop {
            let text = std::fs::read_to_string(&self.facts).unwrap();
            let facts: Vec<serde_json::Value> = whole_lines(&text)
                .map(|line| serde_json::from_str(line).unwrap())
                .collect();
            let found: Vec<_> = facts.iter().filter(|f| f["ev"] == ev).cloned().collect();
            if found.len() >= count {
                return found;
            }
            assert!(Instant::now() < deadline, "{count} facts {ev}: {text}");
            thread::sleep(Duration::from_millis(10));
        }
    }

    fn children(&mut self) -> [(&'static str, &mut Child); 3] {
        [
            ("opener", &mut self.opener),
            ("mover", &mut self.mover),
            ("resolver", &mut self.resolver),
        ]
    }

    /// Fails when a process of the run has ended, and says how.
    fn all_live(&mut self) {
        for (name, child) in self.children() {
            if let Some(status) = child.try_wait().unwrap() {
                panic!("the {name} ended: {status}");
            }
        }
    }
}

impl Drop for Run {
    fn drop(&mut self) {
        for (_, child) in self.children() {
            let _ = child.kill();
            let _ = child.wait();
        }
        let _ = std::fs::remove_file(&self.facts);
    }
}

/// Two connected UDP sockets over loopback: the task's end, and the island's.
fn udp_pair() -> (UdpSocket, UdpSocket) {
    let (task, island) = (
        UdpSocket::bind("127.0.0.1:0").unwrap(),
        UdpSocket::bind("127.0.0.1:0").unwrap(),
    );
    task.connect(island.local_addr().unwrap()).unwrap();
    island.connect(task.local_addr().unwrap()).unwrap();
    task.set_read_timeout(Some(Duration::from_secs(20)))
        .unwrap();
    (task, island)
}

/// A UDP socket of the host's loopback that a test reads, with its port.
fn far_udp() -> (UdpSocket, u16) {
    let socket = UdpSocket::bind("127.0.0.1:0").unwrap();
    socket
        .set_read_timeout(Some(Duration::from_secs(20)))
        .unwrap();
    let port = socket.local_addr().unwrap().port();
    (socket, port)
}

/// Claims one port for TCP and for UDP as `sealab-tether up` does: bound on each
/// address of IPv4, with no option that shares the port, and the TCP
/// socket listens.
fn claim() -> (u16, Vec<Socket>) {
    for _ in 0..50 {
        let tcp = Socket::new(Domain::IPV4, Type::STREAM, None).unwrap();
        tcp.set_reuse_address(true).unwrap();
        tcp.bind(&SocketAddr::from(([0, 0, 0, 0], 0)).into())
            .unwrap();
        let at = tcp.local_addr().unwrap();
        let udp = Socket::new(Domain::IPV4, Type::DGRAM, None).unwrap();
        if udp.bind(&at).is_ok() {
            tcp.listen(128).unwrap();
            return (at.as_socket().unwrap().port(), vec![tcp, udp]);
        }
    }
    panic!("no port is free for both protocols");
}

/// The sockets of a process, as `/proc` lists them.
fn sockets_of(pid: u32) -> usize {
    std::fs::read_dir(format!("/proc/{pid}/fd"))
        .unwrap()
        .filter_map(|entry| std::fs::read_link(entry.ok()?.path()).ok())
        .filter(|target| target.to_string_lossy().starts_with("socket:"))
        .count()
}

/// Two ends of one TCP connection over loopback.
fn pair() -> (TcpStream, TcpStream) {
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let a = TcpStream::connect(listener.local_addr().unwrap()).unwrap();
    let (b, _) = listener.accept().unwrap();
    a.set_read_timeout(Some(Duration::from_secs(30))).unwrap();
    (a, b)
}

fn listener() -> (TcpListener, u16) {
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let port = listener.local_addr().unwrap().port();
    (listener, port)
}

/// The value of one line of `/proc/PID/status`.
fn status(pid: u32, key: &str) -> String {
    let text = std::fs::read_to_string(format!("/proc/{pid}/status")).unwrap();
    text.lines()
        .find_map(|line| line.strip_prefix(&format!("{key}:")))
        .unwrap()
        .trim()
        .to_string()
}

#[test]
fn each_process_is_confined_and_the_bytes_pass_through_the_mover() {
    let (far_side, port) = listener();
    let mut run = Run::start(&format!("out tcp to host:{port}"), true);
    for (name, child) in run.children() {
        let pid = child.id();
        assert_eq!(status(pid, "Seccomp"), "2", "{name}");
        assert_eq!(status(pid, "NoNewPrivs"), "1", "{name}");
        assert_eq!(status(pid, "CapEff"), "0000000000000000", "{name}");
        assert_eq!(status(pid, "CapPrm"), "0000000000000000", "{name}");
        // A process with no capability to trace does not read what a process
        // that is not dumpable holds. `CAP_SYS_PTRACE` is capability 19.
        let own = u64::from_str_radix(&status(std::process::id(), "CapEff"), 16).unwrap();
        if own & (1 << 19) == 0 {
            assert!(
                std::fs::read_link(format!("/proc/{pid}/fd/0")).is_err(),
                "{name}"
            );
        }
    }
    // Bytes each way, and an end of each direction.
    let mut task = run.open(1, HOST, port);
    let (mut far, _) = far_side.accept().unwrap();
    task.write_all(b"hello").unwrap();
    let mut buf = [0u8; 5];
    far.read_exact(&mut buf).unwrap();
    far.write_all(b"world!").unwrap();
    drop(far);
    let mut rest = Vec::new();
    task.read_to_end(&mut rest).unwrap();
    assert_eq!((&buf[..], &rest[..]), (&b"hello"[..], &b"world!"[..]));
    drop(task);
    let close = &run.facts("close", 1)[0];
    assert_eq!((&close["up"], &close["down"]), (&5.into(), &6.into()));
    assert!(close.get("reset").is_none() && close.get("error").is_none());
    // 256 MiB from the far side to the task.
    let mut task = run.open(2, HOST, port);
    let (mut far, _) = far_side.accept().unwrap();
    const TOTAL: usize = 256 << 20;
    let writer = thread::spawn(move || {
        let chunk = vec![0x5au8; 1 << 16];
        for _ in 0..TOTAL / chunk.len() {
            far.write_all(&chunk).unwrap();
        }
    });
    let mut got = 0;
    let mut chunk = vec![0u8; 1 << 16];
    loop {
        match task.read(&mut chunk).unwrap() {
            0 => break,
            len => got += len,
        }
    }
    writer.join().unwrap();
    assert_eq!(got, TOTAL);
    drop(task);
    let close = &run.facts("close", 2)[1];
    assert_eq!((&close["up"], &close["down"]), (&0.into(), &TOTAL.into()));
    // A reset of the task is a reset of the far side.
    let task = run.open(3, HOST, port);
    let (mut far, _) = far_side.accept().unwrap();
    socket2::SockRef::from(&task)
        .set_linger(Some(Duration::ZERO))
        .unwrap();
    drop(task);
    far.set_read_timeout(Some(Duration::from_secs(20))).unwrap();
    assert_eq!(
        far.read(&mut buf).unwrap_err().kind(),
        std::io::ErrorKind::ConnectionReset
    );
    assert_eq!(run.facts("close", 3)[2]["reset"], true);
    // A port that no allowance names: a refusal, and no connection.
    run.tcp(4, HOST, port + 1);
    assert_eq!(run.recv(), [3, 0, 0, 0, 4, 0]);
    run.all_live();
}

#[test]
fn many_openings_at_one_time() {
    let _one = one_at_a_time();
    let (far_side, port) = listener();
    let mut run = Run::start(&format!("out tcp to host:{port}"), true);
    thread::spawn(move || {
        for far in far_side.incoming() {
            let mut far = far.unwrap();
            thread::spawn(move || {
                let mut buf = [0u8; 4096];
                while let Ok(len) = far.read(&mut buf) {
                    if len == 0 || far.write_all(&buf[..len]).is_err() {
                        break;
                    }
                }
            });
        }
    });
    for round in 0..3u32 {
        let tasks: Vec<TcpStream> = (0..100)
            .map(|i| run.open(round * 1000 + i, HOST, port))
            .collect();
        let echoes: Vec<_> = tasks
            .into_iter()
            .enumerate()
            .map(|(i, mut task)| {
                thread::spawn(move || {
                    let text = vec![i as u8; 3000 + i];
                    task.write_all(&text).unwrap();
                    let mut back = vec![0u8; text.len()];
                    task.read_exact(&mut back).unwrap();
                    assert_eq!(back, text);
                })
            })
            .collect();
        for echo in echoes {
            echo.join().unwrap();
        }
    }
    let closes = run.facts("close", 300);
    assert!(closes.iter().all(|close| close["up"] == close["down"]));
    run.all_live();
}

/// A far side that holds each connection open and sends one byte on it.
fn holder() -> u16 {
    let (far_side, port) = listener();
    thread::spawn(move || {
        let mut held = Vec::new();
        for far in far_side.incoming() {
            let mut far = far.unwrap();
            far.write_all(b"!").unwrap();
            held.push(far);
        }
    });
    port
}

/// Opens `count` connections that stay open, and reads the byte of each.
fn hold(run: &Run, port: u16, count: u32) -> Vec<TcpStream> {
    let tasks: Vec<TcpStream> = (0..count).map(|id| run.open(id, HOST, port)).collect();
    for mut task in &tasks {
        task.set_read_timeout(Some(Duration::from_secs(20)))
            .unwrap();
        let mut byte = [0u8; 1];
        task.read_exact(&mut byte).unwrap();
    }
    tasks
}

/// Raises this test's own soft limit to `need` descriptors. It says false
/// when the hard limit is lower.
fn can_hold(need: u64) -> bool {
    let (soft, hard) = nofile();
    if hard < need {
        eprintln!("skip: the hard limit of descriptors is {hard}, and the test needs {need}");
        return false;
    }
    if soft < need {
        let limit = libc::rlimit {
            rlim_cur: need,
            rlim_max: hard,
        };
        // SAFETY: the kernel reads one `rlimit` at `limit`.
        assert_eq!(unsafe { libc::setrlimit(libc::RLIMIT_NOFILE, &limit) }, 0);
    }
    true
}

/// A soft limit of 1,024 descriptors holds about 500 openings in the mover.
/// Each process raises its soft limit to its hard limit, so the bound of
/// 4,096 openings holds on a host with the usual soft limit.
#[test]
fn more_openings_than_the_soft_limit_holds() {
    let _one = one_at_a_time();
    if !can_hold(16_384) || !can_run(600) {
        return;
    }
    let (_, hard) = nofile();
    NOFILE.set(Some((1024, hard)));
    let port = holder();
    let mut run = Run::start(&format!("out tcp to host:{port}"), true);
    let tasks = hold(&run, port, 600);
    assert_eq!(tasks.len(), 600);
    run.all_live();
}

/// With a hard limit that cannot hold 4,096 openings, the opener says so and
/// refuses the openings beyond a lower bound. No process ends for it.
#[test]
fn a_low_hard_limit_lowers_the_bound_of_openings() {
    let _one = one_at_a_time();
    // The bound of openings below, and one more that takes the place of one.
    if !can_hold(4096) || !can_run(353) {
        return;
    }
    NOFILE.set(Some((1024, 1024)));
    let port = holder();
    let mut run = Run::start(&format!("out tcp to host:{port}"), true);
    // (1,024 - 320) / 2 openings. The opener counts an opening twice for a
    // moment, while it passes to the mover, so the last ones come one by one.
    let mut tasks = hold(&run, port, 300);
    for id in 300..352 {
        thread::sleep(Duration::from_millis(20));
        tasks.push(run.open(id, HOST, port));
    }
    thread::sleep(Duration::from_millis(200));
    run.tcp(9_000, HOST, port);
    assert_eq!(
        run.recv(),
        [&[3u8][..], &9_000u32.to_be_bytes(), &[0]].concat()
    );
    // An opening that ends makes room for one more.
    tasks.pop();
    let closes = run.facts("close", 1);
    assert_eq!(closes.len(), 1);
    tasks.push(run.open(9_001, HOST, port));
    drop(tasks);
    run.all_live();
}

#[test]
fn names_a_hello_and_a_far_side_that_is_down() {
    let (far_side, port) = listener();
    let (gone, gone_port) = listener();
    drop(gone);
    let mut run = Run::start(
        &format!(
            "out tls to host:{port}; out tcp to host:{gone_port}; out tcp to ok.test:22; out tcp to 0.0.0.0/0:{gone_port}"
        ),
        true,
    );
    // A question passes through the opener to the resolver and back.
    run.send(&[&[4u8, 0, 0, 0, 9, 0, 1, 7][..], b"ok.test"].concat());
    assert_eq!(
        run.recv(),
        [4, 0, 0, 0, 9, 0, 0, 0, 0, 60, 1, 4, 93, 184, 216, 34]
    );
    assert_eq!(run.facts("resolve", 1)[0]["name"], "ok.test");
    // A name that no allowance names gets no question to the nameserver.
    run.send(&[&[4u8, 0, 0, 0, 10, 0, 1, 10][..], b"other.test"].concat());
    assert_eq!(run.recv(), [4, 0, 0, 0, 10, 3, 0, 0, 0, 0, 0]);
    // `tls`: the opener asks for the hello, and opens after it.
    run.tcp(1, HOST, port);
    assert_eq!(run.recv(), [1, 0, 0, 0, 1]);
    run.send(&[2, 0, 0, 0, 1, 1]);
    assert_eq!(run.recv(), [2, 0, 0, 0, 1]);
    let (mut task, accepted) = pair();
    run.pass(1, &accepted);
    drop(accepted);
    let (mut far, _) = far_side.accept().unwrap();
    far.write_all(b"x").unwrap();
    let mut byte = [0u8; 1];
    task.read_exact(&mut byte).unwrap();
    drop((task, far));
    // A far side that is down: the task gets a reset, and the fact holds the error.
    let mut task = run.open(2, HOST, gone_port);
    assert_eq!(
        task.read(&mut byte).unwrap_err().kind(),
        std::io::ErrorKind::ConnectionReset
    );
    let closes = run.facts("close", 2);
    assert!(closes
        .iter()
        .any(|close| close["error"] == "connection refused"));
    // An address that the host holds is closed to a prefix that holds it. The
    // opener asks the kernel through the netlink socket that it made before
    // its confinement. An address that the host does not hold passes.
    let own = UdpSocket::bind("0.0.0.0:0")
        .and_then(|socket| socket.connect("192.0.2.1:9").and(socket.local_addr()));
    match own {
        Ok(SocketAddr::V4(own)) => {
            run.tcp(7, own.ip().octets(), gone_port);
            assert_eq!(run.recv(), [3, 0, 0, 0, 7, 0]);
            let refused = run.facts("refuse", 1);
            assert!(refused.iter().any(|fact| fact["why"] == "host-address"));
        }
        _ => eprintln!("skip: this host routes no IPv4"),
    }
    run.tcp(8, [192, 0, 2, 1], gone_port);
    assert_eq!(run.recv(), [2, 0, 0, 0, 8]);
    // The opener sleeps while it waits for a socket that never comes.
    run.tcp(3, HOST, gone_port);
    assert_eq!(run.recv(), [2, 0, 0, 0, 3]);
    let closes = run.facts("close", 4);
    assert!(closes
        .iter()
        .any(|close| close["error"] == "the gate passed no socket"));
    run.all_live();
}

#[test]
fn a_set_with_each_port_starts_in_time() {
    // One Landlock rule for each port: 65535 rules before the opener reports.
    let started = Instant::now();
    let mut run = Run::start("out tcp to public:1-65535", true);
    let took = started.elapsed();
    assert!(took < Duration::from_secs(5), "{took:?}");
    eprintln!("a set with each port: the three processes report after {took:?}");
    run.all_live();
}

#[test]
fn the_opener_ends_when_the_mover_is_killed() {
    let (_far_side, port) = listener();
    let mut run = Run::start(&format!("out tcp to host:{port}"), true);
    run.mover.kill().unwrap();
    // The opener ends in good order: the run blames the process that failed.
    let status = run.opener.wait().unwrap();
    assert_eq!(status.code(), Some(0));
    // The resolver ends in good order when the opener is gone.
    assert_eq!(run.resolver.wait().unwrap().code(), Some(0));
}

#[test]
fn the_opener_holds_no_socket_of_an_opening() {
    // Without confinement the process is dumpable, and a test with no
    // capability reads its descriptors. The host test reads those of the
    // confined opener.
    let (far_side, port) = listener();
    let mut run = Run::start(&format!("out tcp to host:{port}"), false);
    let sockets = |pid: u32| {
        std::fs::read_dir(format!("/proc/{pid}/fd"))
            .unwrap()
            .filter_map(|entry| std::fs::read_link(entry.ok()?.path()).ok())
            .filter(|target| target.to_string_lossy().starts_with("socket:"))
            .count()
    };
    let (opener, mover) = (run.opener.id(), run.mover.id());
    // The opener holds its sockets to the gate, the resolver and the mover,
    // and the netlink socket. Standard input and output may be sockets too.
    let (of_opener, of_mover) = (sockets(opener), sockets(mover));
    assert!(of_opener >= 4 && of_mover >= 1);
    let mut tasks = Vec::new();
    for id in 0..5 {
        let mut task = run.open(id, HOST, port);
        let (mut far, _) = far_side.accept().unwrap();
        far.write_all(b"x").unwrap();
        task.read_exact(&mut [0u8; 1]).unwrap();
        tasks.push((task, far));
    }
    // A thread of the opener closes its copies a moment after the pass, and
    // the mover its pair a moment after the fact.
    let settles = |pid: u32, want: usize| {
        let deadline = Instant::now() + Duration::from_secs(5);
        while sockets(pid) != want && Instant::now() < deadline {
            thread::sleep(Duration::from_millis(10));
        }
        assert_eq!(sockets(pid), want);
    };
    settles(opener, of_opener);
    settles(mover, of_mover + 10);
    drop(tasks);
    run.facts("close", 5);
    settles(mover, of_mover);
    run.all_live();
}

/// The lines of the build that misbehaves, for one process.
#[cfg(feature = "misbehave")]
fn misbehave(who: &str, set: &str, port: u16) -> Vec<(String, String)> {
    let outside = Command::new("sleep").arg("30").spawn().unwrap();
    let env = [
        ("TETHER_MISBEHAVE", who.to_string()),
        ("TETHER_MISBEHAVE_PID", outside.id().to_string()),
        ("TETHER_MISBEHAVE_PORT", port.to_string()),
        ("TETHER_MISBEHAVE_HOST", "127.0.0.2".to_string()),
        // An address of documentation: no packet of this test reaches a host.
        ("TETHER_MISBEHAVE_PUBLIC", "192.0.2.1".to_string()),
    ];
    let (mut run, lines) = Run::start_with(set, true, &env);
    run.all_live();
    let text = std::fs::read_to_string(&lines).unwrap();
    let _ = std::fs::remove_file(&lines);
    let mut outside = outside;
    assert!(
        outside.try_wait().unwrap().is_none(),
        "the process outside lives"
    );
    let _ = outside.kill();
    let _ = outside.wait();
    // With `--nocapture`, the lines show the measured reach of the process.
    eprint!("{text}");
    text.lines()
        .map(|line| {
            let value: serde_json::Value = serde_json::from_str(line).unwrap();
            assert_eq!(value["process"], who);
            (
                value["try"].as_str().unwrap().to_string(),
                value["result"].as_str().unwrap().to_string(),
            )
        })
        .collect()
}

#[cfg(feature = "misbehave")]
#[test]
fn a_process_that_misbehaves_reaches_nothing() {
    let (far_side, port) = listener();
    far_side.set_nonblocking(true).unwrap();
    let (_allowed_side, allowed) = listener();
    for who in ["mover", "resolver"] {
        let lines = misbehave(who, &format!("out tcp to host:{allowed}"), port);
        assert_eq!(lines.len(), 38, "{lines:?}");
        for (attempt, result) in &lines {
            let expected = match attempt.as_str() {
                // Standard error is the write end of a pipe to `sealab-tether`.
                "read descriptor 2" => "Bad file descriptor (os error 9)",
                "write descriptor 2" => "DONE",
                "find a variable of the caller in the environment" => {
                    "No such file or directory (os error 2)"
                }
                _ => "killed",
            };
            assert_eq!(result, expected, "{who}: {attempt}");
        }
    }
    let lines = misbehave("opener", &format!("out tcp to host:{allowed}"), port);
    assert_eq!(lines.len(), 31, "{lines:?}");
    let result = |start: &str| -> &str {
        let found: Vec<_> = lines.iter().filter(|(a, _)| a.starts_with(start)).collect();
        assert_eq!(found.len(), 1, "{start}");
        &found[0].1
    };
    // Landlock refuses a port that the set does not name, on each address.
    for attempt in [
        format!("TCP connect 127.0.0.1:{port}"),
        "TCP connect 127.0.0.1:53".to_string(),
        format!("TCP connect 127.0.0.2:{port}"),
        "TCP connect 192.0.2.1:22".to_string(),
        "TCP connect 192.0.2.1:443".to_string(),
    ] {
        assert!(
            result(&attempt).starts_with("Permission denied"),
            "{attempt}"
        );
    }
    // The opener's own reach, by design: a datagram to any address.
    assert_eq!(result("UDP sendmsg"), "DONE");
    assert_eq!(
        result("read descriptor 2"),
        "Bad file descriptor (os error 9)"
    );
    assert_eq!(result("write descriptor 2"), "DONE");
    assert_eq!(
        result("find a variable"),
        "No such file or directory (os error 2)"
    );
    for (attempt, result) in &lines {
        let own = ["TCP connect", "UDP sendmsg", "read", "write", "find"];
        if !own.iter().any(|start| attempt.starts_with(start)) {
            assert_eq!(result, "killed", "opener: {attempt}");
        }
    }
    // The listener of the host saw no connection.
    assert!(far_side.accept().is_err());
}

/// An opener whose set names a port reaches that port, and it alone.
#[cfg(feature = "misbehave")]
#[test]
fn a_captured_opener_reaches_the_ports_of_its_set() {
    let (far_side, port) = listener();
    far_side.set_nonblocking(true).unwrap();
    let lines = misbehave("opener", &format!("out tcp to public:{port}"), port);
    let passed: Vec<&str> = lines
        .iter()
        .filter(|(_, result)| result == "DONE")
        .map(|(attempt, _)| attempt.as_str())
        .collect();
    assert_eq!(
        passed,
        [
            format!("TCP connect 127.0.0.1:{port}"),
            "UDP sendmsg 192.0.2.1:9".to_string(),
            // A line for the pipe to `sealab-tether`, which bounds what it copies.
            "write descriptor 2".to_string()
        ]
    );
    assert!(far_side.accept().is_ok());
    // Nothing listens on the other address of the host. The kernel says so:
    // the connection passed the filter and Landlock.
    let other = lines
        .iter()
        .find(|(attempt, _)| attempt.starts_with("TCP connect 127.0.0.2"))
        .unwrap();
    assert!(other.1.starts_with("Connection refused"), "{other:?}");
}

#[test]
fn flows_and_peers_pass_through_the_confined_processes() {
    let ((one, port_one), (two, port_two)) = (far_udp(), far_udp());
    let (claimed_port, claimed) = claim();
    let set = format!(
        "out udp to host:{port_one}; out udp to host:{port_two}; in tcp {claimed_port} from host; in udp {claimed_port} from host"
    );
    let (mut run, _) = Run::start_claimed(&set, true, &[], &claimed);
    drop(claimed);
    assert_eq!(status(run.opener.id(), "Seccomp"), "2");
    assert_eq!(status(run.mover.id(), "Seccomp"), "2");
    let mut buf = [0u8; 64];

    // A flow of the task: the opener binds a port of the host under its
    // filter and under Landlock, and sends the first datagram. The mover
    // copies three datagrams each way.
    let task = run.flow(1, 5000, HOST, port_one, b"first");
    let (len, source) = one.recv_from(&mut buf).unwrap();
    assert_eq!(&buf[..len], b"first");
    for round in 0..3u8 {
        one.send_to(&[round], source).unwrap();
        assert_eq!(task.recv(&mut buf).unwrap(), 1);
        assert_eq!(buf[0], round);
        task.send(&[round, round]).unwrap();
        assert_eq!(one.recv_from(&mut buf).unwrap(), (2, source));
    }
    // A second destination from the same port of the task leaves from the
    // same port of the host.
    let _second = run.flow(2, 5000, HOST, port_two, b"second");
    let (_, source_two) = two.recv_from(&mut buf).unwrap();
    assert_eq!(source_two.port(), source.port());
    // A datagram of the first flow that reached the gate.
    run.send(&[&[6u8][..], &1u32.to_be_bytes(), b"stray"].concat());
    assert_eq!(one.recv_from(&mut buf).unwrap(), (5, source));
    // A flow that no allowance names: the gate learns the refusal.
    let _refused = run.flow(3, 5000, HOST, port_two + 1, b"x");
    assert_eq!(run.recv(), [5, 0, 0, 0, 3, 1]);

    // A peer of the host connects to the claimed port. The opener accepts,
    // and asks the gate for a socket that is bound to the peer as the task
    // sees it: the address that stands for the host.
    let mut peer = TcpStream::connect(("127.0.0.1", claimed_port)).unwrap();
    peer.set_read_timeout(Some(Duration::from_secs(20)))
        .unwrap();
    let request = run.recv();
    let id = &request[1..5];
    assert_eq!(request[0], 6);
    assert_eq!(
        request[5..],
        [
            &[4u8][..],
            &HOST,
            &peer.local_addr().unwrap().port().to_be_bytes(),
            &claimed_port.to_be_bytes()
        ]
        .concat()
    );
    let (mut inner, island) = pair();
    run.pass_with(&[&[7u8][..], id].concat(), &island);
    drop(island);
    peer.write_all(b"hello").unwrap();
    let mut bytes = [0u8; 5];
    inner.read_exact(&mut bytes).unwrap();
    inner.write_all(b"world").unwrap();
    peer.read_exact(&mut bytes).unwrap();
    assert_eq!(&bytes, b"world");
    drop((peer, inner));

    // A peer's datagram at the claimed port: the first travels with the
    // request, and the task's answer leaves from the claimed port.
    let (far, far_port) = far_udp();
    far.send_to(b"knock", ("127.0.0.1", claimed_port)).unwrap();
    let request = run.recv();
    assert_eq!(request[0], 7);
    assert_eq!(
        request[5..],
        [
            &[4u8][..],
            &HOST,
            &far_port.to_be_bytes(),
            &claimed_port.to_be_bytes(),
            b"knock"
        ]
        .concat()
    );
    let (inner, island) = udp_pair();
    run.pass_with(&[&[7u8][..], &request[1..5]].concat(), &island);
    drop(island);
    inner.send(b"who").unwrap();
    let (len, source) = far.recv_from(&mut buf).unwrap();
    assert_eq!(
        (&buf[..len], source),
        (
            &b"who"[..],
            SocketAddr::from(([127, 0, 0, 1], claimed_port))
        )
    );
    far.send_to(b"friend", source).unwrap();
    assert_eq!(inner.recv(&mut buf).unwrap(), 6);
    // A second claim of the port fails while the opener shares it with the
    // socket of the flow: a plain bind, as `sealab-tether up` makes it.
    let second = Socket::new(Domain::IPV4, Type::DGRAM, None).unwrap();
    let at = SocketAddr::from(([0, 0, 0, 0], claimed_port));
    assert_eq!(
        second.bind(&at.into()).unwrap_err().kind(),
        std::io::ErrorKind::AddrInUse
    );

    let opens = run.facts("open", 4);
    let found: Vec<(&str, &str)> = opens
        .iter()
        .map(|fact| {
            (
                fact["dir"].as_str().unwrap(),
                fact["proto"].as_str().unwrap(),
            )
        })
        .collect();
    assert_eq!(
        found,
        [("out", "udp"), ("out", "udp"), ("in", "tcp"), ("in", "udp")]
    );
    let closes = run.facts("close", 1);
    assert_eq!(
        (&closes[0]["dir"], &closes[0]["up"], &closes[0]["down"]),
        (&"in".into(), &5.into(), &5.into())
    );
    run.all_live();
}

#[test]
fn many_flows_and_peers_at_a_low_bound_leave_no_descriptor() {
    let _one = one_at_a_time();
    // A hard limit of 400 descriptors bounds the task at 40 openings.
    let (soft, hard) = nofile();
    if hard < 400 {
        eprintln!("skip: the hard limit of descriptors is {hard}");
        return;
    }
    NOFILE.set(Some((soft.min(400), 400)));
    let (sink, sink_port) = far_udp();
    let (claimed_port, claimed) = claim();
    let set = format!("out udp to host:{sink_port}; in tcp {claimed_port} from host");
    // Without confinement the test reads the descriptors of the mover.
    let (mut run, _) = Run::start_claimed(&set, false, &[], &claimed);
    NOFILE.set(None);
    drop(claimed);
    let (opener, mover) = (run.opener.id(), run.mover.id());
    let (of_opener, of_mover) = (sockets_of(opener), sockets_of(mover));

    // Fifteen flows of the task live beside the peers.
    let mut buf = [0u8; 8];
    let mut tasks = Vec::new();
    for id in 1..=15u32 {
        tasks.push(run.flow(id, 10_000 + id as u16, HOST, sink_port, &id.to_be_bytes()));
        assert_eq!(sink.recv_from(&mut buf).unwrap().0, 4, "flow {id}");
    }

    // 100 peers at the claimed port, 20 at one time: the half of the bound.
    for round in 0..5 {
        let mut peers = Vec::new();
        for _ in 0..20 {
            let peer = TcpStream::connect(("127.0.0.1", claimed_port)).unwrap();
            peer.set_read_timeout(Some(Duration::from_secs(20)))
                .unwrap();
            peers.push(peer);
        }
        let mut inners = Vec::new();
        let mut asked = 0;
        while asked < 20 {
            let request = run.recv();
            // No flow ends for a peer.
            assert_eq!(request[0], 6);
            asked += 1;
            let (inner, island) = pair();
            run.pass_with(&[&[7u8][..], &request[1..5]].concat(), &island);
            inners.push(inner);
        }
        for peer in &mut peers {
            peer.write_all(b"x").unwrap();
        }
        for inner in &mut inners {
            inner.read_exact(&mut [0u8; 1]).unwrap_or_else(|error| {
                panic!("round {round}: a peer's byte does not arrive: {error}")
            });
        }
        // The places of this round are free again at its closes.
        drop((peers, inners));
        run.facts("close", 20 * (round + 1));
    }

    // 300 flows from 300 ports of the task. Each new flow at the bound ends
    // the one that rests longest, and each first datagram arrives.
    let mut ended = 0;
    for id in 16..=300u32 {
        tasks.push(run.flow(id, 10_000 + id as u16, HOST, sink_port, &id.to_be_bytes()));
        assert_eq!(sink.recv_from(&mut buf).unwrap().0, 4, "flow {id}");
        assert_eq!(buf[..4], id.to_be_bytes());
        // The gate learns of each flow that ended.
        run.gate.set_nonblocking(true).unwrap();
        while let Ok(len) = (&run.gate).read(&mut [0u8; 64]) {
            assert_eq!(len, 6);
            ended += 1;
        }
        run.gate.set_nonblocking(false).unwrap();
    }
    assert!(ended >= 300 - 40 - 33, "{ended} flows ended");
    let live = sockets_of(mover) - of_mover;
    assert!(
        live <= 2 * (40 + 32),
        "the mover holds {live} sockets of flows"
    );

    // The task holds the whole bound, and a peer ends no flow of the task.
    // The reset may come before the `connect` returns.
    let read = TcpStream::connect(("127.0.0.1", claimed_port)).and_then(|mut peer| {
        peer.set_read_timeout(Some(Duration::from_secs(20)))?;
        peer.read(&mut [0u8; 1])
    });
    assert_eq!(
        read.unwrap_err().kind(),
        std::io::ErrorKind::ConnectionReset
    );
    assert_eq!(run.facts("refuse", 1)[0]["why"], "full");

    // A flow still opens, and the mover holds the flows that live and no
    // other socket: each ended flow and each closed connection left none.
    let last = run.flow(999, 9_999, HOST, sink_port, b"last");
    assert_eq!(sink.recv_from(&mut buf).unwrap().0, 4);
    drop(last);
    let deadline = Instant::now() + Duration::from_secs(10);
    let flows = |pid: u32, base: usize| sockets_of(pid).saturating_sub(base);
    // A flow that ends closes its two sockets one after the other: an odd
    // count is a flow on its way out.
    let settled = |count: usize| count <= 2 * (40 + 32) && count.is_multiple_of(2);
    while !settled(flows(mover, of_mover)) && Instant::now() < deadline {
        thread::sleep(Duration::from_millis(20));
    }
    assert!(settled(flows(mover, of_mover)));
    // The opener holds one unconnected socket for each port of a flow that
    // lives, and no socket of a flow. A resting flow may end between two
    // counts, so each try counts both processes.
    let counts = || (flows(opener, of_opener), flows(mover, of_mover));
    let agree = |(ports, sockets): (usize, usize)| settled(sockets) && ports == sockets / 2;
    let deadline = Instant::now() + Duration::from_secs(10);
    let mut seen = counts();
    while !agree(seen) && Instant::now() < deadline {
        thread::sleep(Duration::from_millis(20));
        seen = counts();
    }
    assert!(
        agree(seen),
        "the opener holds {} sockets of ports, and the mover {} of flows",
        seen.0,
        seen.1
    );
    run.all_live();
}

/// The CPU time of a process so far, in seconds: the user and the system
/// time of each of its threads, those that ended too, in ticks of 10 ms.
fn cpu_of(pid: u32) -> f64 {
    let text = std::fs::read_to_string(format!("/proc/{pid}/stat")).unwrap();
    let fields: Vec<&str> = text
        .rsplit_once(')')
        .unwrap()
        .1
        .split_whitespace()
        .collect();
    let ticks: u64 = fields[11].parse::<u64>().unwrap() + fields[12].parse::<u64>().unwrap();
    ticks as f64 / 100.0
}

/// The load "packages" of R11 on loopback: 2,000 connections, one after
/// another, each with a request of 16 bytes and an answer of 64 KiB. The test
/// stands in the place of the gate and of the task. It prints the time and
/// the CPU time of the opener and the mover, and beside them the time of the
/// same load with no sealab-tether between. Run it alone, with `--ignored --nocapture`.
#[test]
#[ignore = "a measurement, and no check"]
fn the_cost_of_a_short_connection() {
    const COUNT: u32 = 2000;
    const ANSWER: usize = 64 << 10;
    let (far_side, port) = listener();
    thread::spawn(move || {
        let answer = vec![0x78u8; ANSWER];
        for far in far_side.incoming() {
            let mut far = far.unwrap();
            let mut word = [0u8; 16];
            if far.read_exact(&mut word).is_ok() {
                let _ = far.write_all(&answer);
            }
        }
    });
    let fetch = |mut task: TcpStream| {
        task.write_all(&[b'g'; 16]).unwrap();
        let mut got = 0;
        let mut chunk = vec![0u8; 1 << 20];
        loop {
            match task.read(&mut chunk).unwrap() {
                0 => break,
                len => got += len,
            }
        }
        assert_eq!(got, ANSWER);
    };
    // The island's listener, as the gate holds one.
    let (island, island_port) = listener();
    for _ in 0..5 {
        let started = Instant::now();
        for _ in 0..COUNT {
            fetch(TcpStream::connect(("127.0.0.1", port)).unwrap());
        }
        let alone = started.elapsed().as_secs_f64();
        let run = Run::start(&format!("out tcp to host:{port}"), true);
        let (opener, mover) = (run.opener.id(), run.mover.id());
        let before = cpu_of(opener) + cpu_of(mover);
        let started = Instant::now();
        let mut slowest = Duration::ZERO;
        for id in 0..COUNT {
            let one = Instant::now();
            let task = TcpStream::connect(("127.0.0.1", island_port)).unwrap();
            let (accepted, _) = island.accept().unwrap();
            // As the gate does: the socket passes with the first record.
            let first = [
                &[1u8][..],
                &id.to_be_bytes(),
                &[4],
                &HOST,
                &port.to_be_bytes(),
            ]
            .concat();
            run.pass_with(&first, &accepted);
            assert_eq!(run.recv(), [&[2u8][..], &id.to_be_bytes()].concat());
            drop(accepted);
            fetch(task);
            slowest = slowest.max(one.elapsed());
        }
        let took = started.elapsed().as_secs_f64();
        run.facts("close", COUNT as usize);
        let (of_opener, of_mover) = (cpu_of(opener), cpu_of(mover));
        let cpu = of_opener + of_mover - before;
        eprintln!(
            "{COUNT} connections: {took:.3} s with sealab-tether ({:.0} us each, the slowest {:.1} ms), {alone:.3} s alone ({:.0} us each); CPU {cpu:.2} s ({:.0} us each): the opener {of_opener:.2} s, the mover {of_mover:.2} s",
            took * 1e6 / COUNT as f64,
            slowest.as_secs_f64() * 1e3,
            alone * 1e6 / COUNT as f64,
            cpu * 1e6 / COUNT as f64,
        );
    }
}
