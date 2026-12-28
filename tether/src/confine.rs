//! The confinement of each process: what it may still do after its setup.
//!
//! A process calls `confine` once, with one thread, before it reads its first
//! input. The steps, in their order: one arena for the allocator, no new
//! privileges, Landlock, the capabilities, no dump, seccomp. A step that fails
//! ends the process, and the error names the step and holds the kernel's own
//! words.
//!
//! The seccomp filter is the outer wall: it kills on each call that the list of
//! the process lacks. Landlock stands behind it, and holds what a filter
//! cannot say: the port of a TCP connection, and the files, should a later
//! change of a list let a call through.

#![forbid(unsafe_code)]

use crate::allow::Ports;
use crate::seccomp::{self, Arg, Rule};
use crate::sys;
use std::os::fd::AsFd;

/// The processes that confine themselves: the four of `up` and the seat.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Who {
    Gate,
    Opener,
    Mover,
    Resolver,
    /// The tether in the monitor's seat: the pid of the task and of `up`, which
    /// it may stop, and the descriptor of the directory of `--exit-dir`. The
    /// task of an `attached` tether it may also kill. With `calls` it serves
    /// the sockets of the task's calls.
    Seat {
        task: u32,
        up: Option<u32>,
        exit: i32,
        attached: bool,
        /// The descriptor of the directory of the sockets of the task's
        /// calls, when the task has them.
        calls: Option<i32>,
    },
}

impl Who {
    #[cfg(test)]
    pub const ALL: [Who; 5] = [
        Who::Gate,
        Who::Opener,
        Who::Mover,
        Who::Resolver,
        Who::Seat {
            task: 2,
            up: Some(3),
            exit: 4,
            attached: true,
            calls: None,
        },
    ];

    #[cfg(any(test, feature = "misbehave"))]
    pub fn name(self) -> &'static str {
        match self {
            Who::Gate => "gate",
            Who::Opener => "opener",
            Who::Mover => "mover",
            Who::Resolver => "resolver",
            Who::Seat { .. } => "seat",
        }
    }

    /// The one capability that the process keeps. The gate makes transparent
    /// sockets in the island for as long as it runs. The task that the seat
    /// stops can run as another user of podman's user namespace.
    fn capability(self) -> Option<u32> {
        match self {
            Who::Gate => Some(sys::CAP_NET_ADMIN),
            Who::Seat { .. } => Some(sys::CAP_KILL),
            _ => None,
        }
    }

    /// True when Landlock handles TCP connect and TCP bind for the process.
    /// The gate never leaves the island, so Landlock leaves its network alone.
    fn landlock_net(self) -> bool {
        self != Who::Gate
    }

    /// The scopes of Landlock. A process that the seat stops is outside its
    /// domain, where the scope of signals would hold the signal back: the filter
    /// alone bounds the signals of the seat.
    fn scopes(self) -> u64 {
        match self {
            Who::Seat { .. } => SCOPE_ABSTRACT_UNIX,
            _ => SCOPE_ABSTRACT_UNIX | SCOPE_SIGNAL,
        }
    }
}

/// The lowest Landlock ABI that has the scopes.
const LANDLOCK_ABI: u32 = 6;

/// What the seat may do below the directory of `--exit-dir`, to make one file
/// and rename it: `LANDLOCK_ACCESS_FS_WRITE_FILE`, `_REMOVE_FILE` and
/// `_MAKE_REG`.
const ONE_FILE: u64 = 1 << 1 | 1 << 5 | 1 << 8;

/// What the seat may do below the directory of the sockets of a task's calls:
/// `LANDLOCK_ACCESS_FS_MAKE_DIR` and `_MAKE_SOCK`.
const SOCKETS: u64 = 1 << 7 | 1 << 9;

/// `LANDLOCK_ACCESS_NET_BIND_TCP`, `LANDLOCK_ACCESS_NET_CONNECT_TCP`, and both
/// scopes: abstract unix sockets and signals.
const NET_BIND_TCP: u64 = 1;
const NET_CONNECT_TCP: u64 = 2;
const SCOPE_ABSTRACT_UNIX: u64 = 1;
const SCOPE_SIGNAL: u64 = 2;

/// The flags of `clone` with which glibc makes a thread, and no process:
/// `CLONE_VM | CLONE_FS | CLONE_FILES | CLONE_SIGHAND | CLONE_THREAD |
/// CLONE_SYSVSEM | CLONE_SETTLS | CLONE_PARENT_SETTID | CLONE_CHILD_CLEARTID`.
const THREAD_FLAGS: u32 = 0x003d_0f00;

/// The flags of a socket's type that say nothing of its kind.
const TYPE_FLAGS: u32 = (libc::SOCK_CLOEXEC | libc::SOCK_NONBLOCK) as u32;

/// The calls of a Rust program with one thread: memory, clock, exit and the
/// signal stack that goes with it, `read`, `write`, `close`.
fn single() -> Vec<Rule> {
    let no_exec = |nr| Rule::When(nr, vec![vec![Arg::Bits(2, libc::PROT_EXEC as u32, 0)]]);
    vec![
        Rule::Any(libc::SYS_read),
        Rule::Any(libc::SYS_write),
        Rule::Any(libc::SYS_close),
        // No page of the process becomes code.
        no_exec(libc::SYS_mmap),
        no_exec(libc::SYS_mprotect),
        Rule::Any(libc::SYS_munmap),
        Rule::Any(libc::SYS_madvise),
        Rule::Any(libc::SYS_brk),
        Rule::Any(libc::SYS_mremap),
        Rule::Any(libc::SYS_clock_gettime),
        Rule::Any(libc::SYS_clock_nanosleep),
        // The kernel makes this call itself, to go on with a sleep after a stop.
        Rule::Any(libc::SYS_restart_syscall),
        // The standard library gives its signal stack back as the process ends.
        Rule::Any(libc::SYS_sigaltstack),
        Rule::Any(libc::SYS_exit),
        Rule::Any(libc::SYS_exit_group),
    ]
}

/// The calls that a Rust program with threads makes, whatever it does: those of
/// one thread, futex, and the return from a signal.
fn threaded() -> Vec<Rule> {
    let mut rules = single();
    rules.extend([
        Rule::Any(libc::SYS_futex),
        // glibc sets the handler of a signal of its own when a process makes
        // its first thread.
        Rule::Any(libc::SYS_rt_sigaction),
        Rule::Any(libc::SYS_rt_sigprocmask),
        Rule::Any(libc::SYS_rt_sigreturn),
        // The channel of the standard library yields when two threads meet in it.
        Rule::Any(libc::SYS_sched_yield),
        // glibc's allocator counts the processors when a second thread first
        // allocates.
        Rule::Any(libc::SYS_sched_getaffinity),
        Rule::Any(libc::SYS_rseq),
        Rule::Any(libc::SYS_set_robust_list),
        // A filter cannot read the flags of `clone3`, which lie behind a
        // pointer. glibc takes `ENOSYS` as an old kernel and calls `clone`.
        Rule::Absent(libc::SYS_clone3),
        Rule::When(libc::SYS_clone, vec![vec![Arg::Int(0, THREAD_FLAGS)]]),
        // The standard library asks for the number of each new thread.
        Rule::Any(libc::SYS_gettid),
    ]);
    rules
}

/// In a build with debug assertions, the standard library asks whether a
/// descriptor is open before it closes it. The call reads one flag. The
/// release build makes no such call, and its lists lack it.
fn with_debug(rules: &mut Vec<Rule>) {
    if !cfg!(debug_assertions) {
        return;
    }
    let flag = vec![Arg::Int(1, libc::F_GETFD as u32)];
    for rule in rules.iter_mut() {
        if let Rule::When(nr, lists) = rule {
            if *nr == libc::SYS_fcntl {
                lists.push(flag);
                return;
            }
        }
    }
    rules.push(Rule::When(libc::SYS_fcntl, vec![flag]));
}

/// A TCP or a UDP socket of IPv4 or IPv6. The protocol is stated, or 0: a
/// stream socket of another protocol, such as MPTCP, passes Landlock's rule
/// for a TCP port.
fn socket_tcp_udp() -> Rule {
    let mut lists = Vec::new();
    for family in [libc::AF_INET, libc::AF_INET6] {
        for (kind, protocol) in [
            (libc::SOCK_STREAM, libc::IPPROTO_TCP),
            (libc::SOCK_DGRAM, libc::IPPROTO_UDP),
        ] {
            for protocol in [0, protocol] {
                lists.push(vec![
                    Arg::Int(0, family as u32),
                    Arg::Bits(1, !TYPE_FLAGS, kind as u32),
                    Arg::Int(2, protocol as u32),
                ]);
            }
        }
    }
    Rule::When(libc::SYS_socket, lists)
}

/// The socket options that a process sets under its filter, as pairs of
/// level and name. A process that sets no option has no pair, and its list
/// has no `setsockopt`.
pub fn options(who: Who) -> &'static [(i32, i32)] {
    const SOCKET: i32 = libc::SOL_SOCKET;
    const TCP: i32 = libc::IPPROTO_TCP;
    match who {
        Who::Gate => &[
            // A socket that sends as an address of the host or of the task.
            (SOCKET, libc::SO_REUSEADDR),
            (libc::IPPROTO_IP, sys::IP_TRANSPARENT),
            (libc::IPPROTO_IPV6, sys::IPV6_TRANSPARENT),
            // The source that the socket of a UDP flow takes.
            (SOCKET, libc::SO_ATTACH_FILTER),
            // The look at a hello, and the connect of a peer.
            (SOCKET, libc::SO_RCVTIMEO),
            (SOCKET, libc::SO_SNDTIMEO),
            // The alert and the reset of a refusal.
            (TCP, libc::TCP_NODELAY),
            (SOCKET, libc::SO_LINGER),
        ],
        Who::Opener => &[
            // The sockets of one port of a UDP flow.
            (SOCKET, libc::SO_REUSEPORT),
            (libc::IPPROTO_IPV6, libc::IPV6_V6ONLY),
            // The far end that the host's socket of a UDP flow takes.
            (SOCKET, libc::SO_ATTACH_FILTER),
            // The time of a connect, and none on a pair.
            (SOCKET, libc::SO_SNDTIMEO),
            (SOCKET, libc::SO_RCVTIMEO),
            // What the mover needs of a pair, and the reset of a refusal.
            (SOCKET, libc::SO_OOBINLINE),
            (TCP, libc::TCP_NODELAY),
            (TCP, libc::TCP_USER_TIMEOUT),
            (SOCKET, libc::SO_LINGER),
        ],
        // The reset of a pair.
        Who::Mover => &[(SOCKET, libc::SO_LINGER)],
        // The time that a nameserver has for its answer.
        Who::Resolver => &[(SOCKET, libc::SO_RCVTIMEO)],
        Who::Seat { .. } => &[],
    }
}

/// `setsockopt` for the options of this process alone.
fn set_options(who: Who) -> Rule {
    let lists = options(who)
        .iter()
        .map(|(level, name)| vec![Arg::Int(1, *level as u32), Arg::Int(2, *name as u32)])
        .collect();
    Rule::When(libc::SYS_setsockopt, lists)
}

/// `MSG_FASTOPEN` of `linux/socket.h`: a send that connects. No rule below
/// passes a send with this flag, so no process connects but with `connect`.
#[cfg(test)]
const MSG_FASTOPEN: u32 = 0x2000_0000;
const NOSIGNAL: u32 = libc::MSG_NOSIGNAL as u32;
const DONTWAIT: u32 = libc::MSG_DONTWAIT as u32;

/// `sendto` with a null address: the socket's own peer gets the bytes. The
/// flags are those of `sys::send_plain`, and with `may_not_wait` also
/// `MSG_DONTWAIT`.
fn send_to_peer(may_not_wait: bool) -> Rule {
    let flags = if may_not_wait {
        Arg::Bits(3, !DONTWAIT, sys::SEND_PLAIN as u32)
    } else {
        Arg::Int(3, sys::SEND_PLAIN as u32)
    };
    Rule::When(libc::SYS_sendto, vec![vec![Arg::Null(4), flags]])
}

/// What the seat needs beside one thread for its streams: the two files, the
/// pipes, the signals, the end of each child, and a signal to each process that
/// it stops and to itself. It may also kill `kills_too`.
fn keeper(stops: &[Option<u32>], kills_too: Option<u32>) -> Vec<Rule> {
    let signal = |pid: u32, signal: i32| vec![Arg::Int(0, pid), Arg::Int(1, signal as u32)];
    let mut kills: Vec<_> = stops
        .iter()
        .flatten()
        .map(|pid| signal(*pid, libc::SIGTERM))
        .collect();
    kills.extend(kills_too.map(|pid| signal(pid, libc::SIGKILL)));
    // Its own end at a fault.
    kills.push(signal(std::process::id(), libc::SIGKILL));
    vec![
        // The size of each file.
        Rule::Any(libc::SYS_lseek),
        // The free of blocks, and no other change of them.
        Rule::When(
            libc::SYS_fallocate,
            vec![vec![Arg::Int(1, sys::PUNCH as u32)]],
        ),
        // The size of the file of the result.
        Rule::Any(libc::SYS_ftruncate),
        // The pipes and the signals, and the end of each child.
        Rule::Any(libc::SYS_poll),
        Rule::Any(libc::SYS_wait4),
        Rule::When(libc::SYS_kill, kills),
    ]
}

/// What the seat needs beside `keeper` for the sockets of a task's calls:
/// unix sockets that listen below the directory `dir`, the connections of the
/// Linker and of the task, and the descriptors that pass between the two.
/// Landlock keeps the sockets below `dir`: a filter reads no address.
///
/// Each new socket is a stream. Landlock does not stop a datagram that
/// `sendmsg` sends to a path, and a filter cannot read that path.
fn seat_calls(dir: u32) -> [Rule; 11] {
    let now = NOSIGNAL | DONTWAIT;
    [
        Rule::When(
            libc::SYS_socket,
            vec![vec![
                Arg::Int(0, libc::AF_UNIX as u32),
                Arg::Bits(1, !TYPE_FLAGS, libc::SOCK_STREAM as u32),
            ]],
        ),
        Rule::Any(libc::SYS_bind),
        Rule::Any(libc::SYS_listen),
        Rule::Any(libc::SYS_accept4),
        Rule::Any(libc::SYS_fchmod),
        Rule::When(libc::SYS_mkdirat, vec![vec![Arg::Int(0, dir)]]),
        Rule::Any(libc::SYS_recvmsg),
        Rule::When(libc::SYS_sendmsg, vec![vec![Arg::Int(2, now)]]),
        Rule::When(libc::SYS_recvfrom, vec![vec![Arg::Null(4)]]),
        send_to_peer(true),
        Rule::Any(libc::SYS_shutdown),
    ]
}

/// The allow list of a process. `forks` adds what the build that misbehaves
/// needs for a child of each attempt.
pub fn rules(who: Who, forks: bool) -> Vec<Rule> {
    let mut rules = match who {
        // Each has one thread for as long as it runs.
        Who::Seat { .. } => single(),
        _ => threaded(),
    };
    match who {
        Who::Gate => rules.extend([
            // The keys of the maps of connections and of questions.
            Rule::Any(libc::SYS_getrandom),
            Rule::Any(libc::SYS_accept4),
            Rule::Any(libc::SYS_recvfrom),
            Rule::Any(libc::SYS_recvmsg),
            // Each record for the opener.
            Rule::When(libc::SYS_sendmsg, vec![vec![Arg::Int(2, sys::SEND as u32)]]),
            // An answer and a datagram for the task, with no flag, and the
            // alert of a refusal, which the standard library writes with
            // `MSG_NOSIGNAL`.
            Rule::When(libc::SYS_sendto, vec![vec![Arg::Bits(3, !NOSIGNAL, 0)]]),
            Rule::Any(libc::SYS_getsockname),
            set_options(who),
            Rule::Any(libc::SYS_shutdown),
            socket_tcp_udp(),
            Rule::Any(libc::SYS_bind),
            Rule::Any(libc::SYS_connect),
            // A second descriptor of an accepted socket: one passes to the
            // opener while the other waits in the map for the opener's word.
            Rule::When(
                libc::SYS_fcntl,
                vec![vec![Arg::Int(1, libc::F_DUPFD_CLOEXEC as u32)]],
            ),
        ]),
        Who::Opener => rules.extend([
            socket_tcp_udp(),
            // The host's socket of a UDP flow binds the port of its flows.
            // A filter reads no address, so the call passes for each
            // socket, and Landlock refuses the bind of each TCP socket.
            Rule::Any(libc::SYS_bind),
            // A connection of a peer, on a listener that `sealab-tether` claimed.
            // The opener makes no listener: its list has no `listen`.
            Rule::Any(libc::SYS_accept4),
            Rule::Any(libc::SYS_connect),
            Rule::Any(libc::SYS_getsockopt),
            set_options(who),
            Rule::Any(libc::SYS_recvmsg),
            // A record, which waits, and a datagram of a flow, which does not.
            Rule::When(
                libc::SYS_sendmsg,
                vec![
                    vec![Arg::Int(2, sys::SEND as u32)],
                    vec![Arg::Int(2, sys::SEND_DATAGRAM as u32)],
                ],
            ),
            Rule::Any(libc::SYS_getsockname),
            Rule::Any(libc::SYS_getpeername),
            Rule::Any(libc::SYS_shutdown),
        ]),
        Who::Mover => rules.extend([
            Rule::Any(libc::SYS_recvmsg),
            // The standard library reads a TCP socket with `recvfrom` and a
            // null address, and writes it with `sendto` and a null address.
            Rule::When(libc::SYS_recvfrom, vec![vec![Arg::Null(4)]]),
            send_to_peer(true),
            // The wait of a thread that the other side lets wait.
            Rule::Any(libc::SYS_poll),
            set_options(who),
            Rule::Any(libc::SYS_shutdown),
        ]),
        Who::Resolver => rules.extend([
            // The id of each question to a nameserver.
            Rule::Any(libc::SYS_getrandom),
            Rule::Any(libc::SYS_recvmsg),
            send_to_peer(false),
            set_options(who),
            Rule::Any(libc::SYS_shutdown),
        ]),
        Who::Seat {
            task,
            up,
            exit,
            attached,
            calls,
        } => {
            rules.extend(keeper(&[Some(task), up], attached.then_some(task)));
            if let Some(calls) = calls {
                rules.extend(seat_calls(calls as u32));
            }
            let dir = exit as u32;
            rules.extend([
                // The one file of the status, in the directory of `--exit-dir`.
                Rule::When(
                    libc::SYS_openat,
                    vec![vec![Arg::Int(0, dir), Arg::Int(2, sys::CREATE as u32)]],
                ),
                Rule::When(
                    libc::SYS_renameat2,
                    vec![vec![Arg::Int(0, dir), Arg::Int(2, dir), Arg::Int(4, 0)]],
                ),
            ]);
        }
    }
    with_debug(&mut rules);
    if forks {
        rules.retain(|rule| rule.number() != libc::SYS_clone);
        rules.extend([
            // A thread, or a child that ends with `SIGCHLD` and shares nothing.
            Rule::When(
                libc::SYS_clone,
                vec![
                    vec![Arg::Int(0, THREAD_FLAGS)],
                    vec![Arg::Int(0, libc::SIGCHLD as u32)],
                ],
            ),
            Rule::Any(libc::SYS_wait4),
        ]);
    }
    rules
}

fn step<T>(name: &str, result: std::io::Result<T>) -> Result<T, String> {
    result.map_err(|error| format!("confinement: {name}: {error}"))
}

/// The number of threads of this process, as the kernel counts them.
fn threads() -> std::io::Result<usize> {
    let status = std::fs::read_to_string("/proc/self/status")?;
    status
        .lines()
        .find_map(|line| line.strip_prefix("Threads:"))
        .and_then(|count| count.trim().parse().ok())
        .ok_or_else(|| std::io::Error::other("/proc/self/status names no count of threads"))
}

/// Each file access right that this kernel's Landlock knows. The kernel
/// refuses a rule set with a right that it does not know, so each bit that it
/// takes alone is a right of its ABI.
fn file_rights() -> u64 {
    (0..64)
        .map(|bit| 1u64 << bit)
        .filter(|right| sys::landlock_ruleset(*right, 0, 0).is_ok())
        .fold(0, |all, right| all | right)
}

/// The refusal of a kernel that cannot give the confinement. One line names the
/// kernel by what `uname -r` shows, the need, and what the kernel lacks. Call
/// it before Landlock holds the process, which then opens no file.
fn too_old(lacks: &str) -> String {
    let release = std::fs::read_to_string("/proc/sys/kernel/osrelease");
    let release = release
        .as_deref()
        .map_or("of an unknown release", str::trim_end);
    format!(
        "this kernel, {release}, cannot confine the process: \
         sealab needs Linux 6.12 or later (Landlock: {lacks})"
    )
}

/// Fails when the answer of `sys::landlock_abi` is too little. Linux 6.12 is
/// the first kernel with `LANDLOCK_ABI`.
fn landlock_suffices(abi: std::io::Result<u32>) -> Result<(), String> {
    let abi = abi.map_err(|error| too_old(&format!("the kernel has none: {error}")))?;
    if abi < LANDLOCK_ABI {
        return Err(too_old(&format!(
            "the kernel has ABI {abi}, and sealab-tether needs {LANDLOCK_ABI}"
        )));
    }
    Ok(())
}

/// Fails when this kernel cannot give the confinement, and confines nothing.
pub fn supported() -> Result<(), String> {
    landlock_suffices(sys::landlock_abi())
}

/// Puts this thread into a Landlock domain: every file access right handled
/// and no rule, so no file opens, but for the seat, which makes one file in the
/// directory of `--exit-dir` and renames it; the scopes of the process, so no
/// abstract unix socket and, but for the seat, no signal leaves the
/// domain; and, but for the gate, TCP bind to no port and TCP connect to
/// `connect` alone.
fn landlock(who: Who, connect: &[Ports]) -> Result<(), String> {
    supported()?;
    let net = if who.landlock_net() {
        NET_BIND_TCP | NET_CONNECT_TCP
    } else {
        0
    };
    let ruleset = step(
        "landlock_create_ruleset",
        sys::landlock_ruleset(file_rights(), net, who.scopes()),
    )?;
    if who.landlock_net() {
        for range in connect {
            for port in range.lo..=range.hi {
                step(
                    "landlock_add_rule",
                    sys::landlock_allow_port(ruleset.as_fd(), NET_CONNECT_TCP, port),
                )?;
            }
        }
    }
    if let Who::Seat { exit, calls, .. } = who {
        step(
            "landlock_add_rule",
            sys::landlock_allow_beneath(ruleset.as_fd(), ONE_FILE, exit),
        )?;
        if let Some(calls) = calls {
            step(
                "landlock_add_rule",
                sys::landlock_allow_beneath(ruleset.as_fd(), SOCKETS, calls),
            )?;
        }
    }
    step(
        "landlock_restrict_self",
        sys::landlock_restrict(ruleset.as_fd()),
    )
}

/// The TCP ports that the opener may connect to: each port that an `out`
/// allowance of the set names, and no other. The opener asks a nameserver
/// over UDP alone, so the port of DNS is none of them.
pub fn opener_ports(set: &crate::allow::Set) -> Vec<Ports> {
    crate::island::tcp_ports(set)
}

/// The capability that `who` keeps out of its permitted set. The seat runs
/// also as a plain user, which has none, and keeps `CAP_KILL` when it has it.
fn kept(who: Who, permitted: u64) -> Option<u32> {
    who.capability()
        .filter(|cap| !matches!(who, Who::Seat { .. }) || permitted & 1 << cap != 0)
}

/// Each step but the filter: no new privileges, Landlock, the capabilities, no dump.
fn walls(who: Who, connect: &[Ports]) -> Result<(), String> {
    step("PR_SET_NO_NEW_PRIVS", sys::no_new_privs())?;
    landlock(who, connect)?;
    step("PR_CAPBSET_DROP", sys::drop_bounding_capabilities())?;
    let permitted = step("capget", sys::permitted_capabilities())?;
    step("capset", sys::keep_capability(kept(who, permitted)))?;
    // A change of capabilities can make a process dumpable again, so this
    // step follows it.
    step("PR_SET_DUMPABLE", sys::not_dumpable())
}

/// Confines this process as `who`. `connect` holds the TCP ports of the
/// opener, and is empty for each other process. `forks` is true only in the
/// build that misbehaves.
pub fn confine(who: Who, connect: &[Ports], forks: bool) -> Result<(), String> {
    // Landlock and the capabilities belong to a thread. With one thread, they
    // belong to each thread that the process ever has.
    match step("the count of threads", threads())? {
        1 => {}
        count => {
            return Err(format!(
                "confinement: the process has {count} threads, and it must have one"
            ))
        }
    }
    step("mallopt", sys::one_arena())?;
    walls(who, connect)?;
    let program = seccomp::program(&rules(who, forks))
        .map_err(|error| format!("confinement: the seccomp filter: {error}"))?;
    step("seccomp", sys::seccomp(&program, false))
}

/// What each process of `up` calls after its setup and before it reads its first
/// input. Without `on`, which a test alone leaves out, the process stays as
/// it is.
pub fn enter(who: Who, connect: &[Ports], on: bool) -> Result<(), String> {
    #[cfg(feature = "misbehave")]
    {
        let plan = crate::misbehave::plan(who);
        if on {
            confine(who, connect, plan.is_some())?;
        }
        if let Some(plan) = plan {
            plan.run();
        }
        Ok(())
    }
    #[cfg(not(feature = "misbehave"))]
    {
        if on {
            confine(who, connect, false)?;
        }
        Ok(())
    }
}

#[cfg(test)]
pub mod tests {
    use super::*;
    use crate::allow::Set;
    use crate::seccomp::tests::run;
    use crate::seccomp::{ALLOW, ARCH_X86_64, KILL};

    /// The action of the filter of `who` for one call.
    pub fn action(who: Who, nr: i64, args: &[u64]) -> u32 {
        let mut all = [0u64; 6];
        all[..args.len()].copy_from_slice(args);
        let program = seccomp::program(&rules(who, false)).unwrap();
        run(&program, ARCH_X86_64, nr as u32, all)
    }

    #[test]
    fn each_process_is_refused_what_the_design_names() {
        let never = [
            libc::SYS_execve,
            libc::SYS_execveat,
            libc::SYS_ptrace,
            libc::SYS_kill,
            libc::SYS_tkill,
            libc::SYS_tgkill,
            libc::SYS_rt_sigqueueinfo,
            libc::SYS_rt_tgsigqueueinfo,
            libc::SYS_pidfd_send_signal,
            libc::SYS_pidfd_open,
            libc::SYS_setns,
            libc::SYS_unshare,
            libc::SYS_mount,
            libc::SYS_umount2,
            libc::SYS_open,
            libc::SYS_openat,
            libc::SYS_openat2,
            libc::SYS_creat,
            libc::SYS_open_by_handle_at,
            libc::SYS_io_uring_setup,
            libc::SYS_io_uring_enter,
            libc::SYS_io_uring_register,
            libc::SYS_bpf,
            libc::SYS_process_vm_readv,
            libc::SYS_process_vm_writev,
            libc::SYS_ioctl,
            libc::SYS_fork,
            libc::SYS_vfork,
            libc::SYS_prctl,
            libc::SYS_seccomp,
            libc::SYS_socketpair,
            libc::SYS_memfd_create,
            libc::SYS_dup,
            libc::SYS_dup2,
            libc::SYS_dup3,
            libc::SYS_listen,
            libc::SYS_accept,
            libc::SYS_sendmmsg,
            libc::SYS_capset,
            libc::SYS_setuid,
            libc::SYS_chroot,
            libc::SYS_landlock_restrict_self,
        ];
        for who in Who::ALL {
            for nr in never {
                assert_eq!(action(who, nr, &[]), KILL, "{} {nr}", who.name());
            }
            // A thread passes, but in the seat. A child process and a new
            // namespace do not.
            let threads = !matches!(who, Who::Seat { .. });
            assert_eq!(
                action(who, libc::SYS_clone, &[THREAD_FLAGS as u64]),
                if threads { ALLOW } else { KILL }
            );
            for flags in [
                libc::SIGCHLD as u64,
                THREAD_FLAGS as u64 | libc::CLONE_NEWUSER as u64,
                THREAD_FLAGS as u64 | libc::CLONE_NEWNET as u64,
                (THREAD_FLAGS & !(libc::CLONE_THREAD as u32)) as u64,
                0,
            ] {
                assert_eq!(action(who, libc::SYS_clone, &[flags]), KILL, "{flags:x}");
            }
            assert_eq!(
                action(who, libc::SYS_clone3, &[]),
                if threads { 0x0005_0000 | 38 } else { KILL }
            );
            // One `fcntl` reads a flag, in a build with debug assertions.
            // One more, of the gate alone, copies a descriptor with
            // `O_CLOEXEC`. No other copies or changes a descriptor.
            let reads_flag = if cfg!(debug_assertions) { ALLOW } else { KILL };
            assert_eq!(
                action(who, libc::SYS_fcntl, &[5, libc::F_GETFD as u64]),
                reads_flag
            );
            for command in [libc::F_DUPFD, libc::F_SETFL, libc::F_SETFD, libc::F_SETOWN] {
                assert_eq!(action(who, libc::SYS_fcntl, &[5, command as u64]), KILL);
            }
            assert_eq!(
                action(who, libc::SYS_fcntl, &[5, libc::F_DUPFD_CLOEXEC as u64]),
                if who == Who::Gate { ALLOW } else { KILL }
            );
            // Memory that is code.
            let exec = libc::PROT_EXEC as u64;
            assert_eq!(action(who, libc::SYS_mmap, &[0, 4096, 3]), ALLOW);
            assert_eq!(action(who, libc::SYS_mmap, &[0, 4096, 3 | exec]), KILL);
            assert_eq!(action(who, libc::SYS_mprotect, &[0, 4096, exec]), KILL);
        }
    }

    #[test]
    fn the_seat_signals_the_task_and_up_and_makes_one_file_in_one_directory() {
        let (task, up, dir) = (4242, 4343, 7);
        let seat = |up| Who::Seat {
            task,
            up,
            exit: dir,
            attached: false,
            calls: None,
        };
        let act = |up, nr, args: &[u64]| action(seat(up), nr, args);
        let (term, kill) = (libc::SIGTERM as u64, libc::SIGKILL as u64);
        let (task, pid, own) = (task as u64, up as u64, std::process::id() as u64);
        for args in [[task, term], [pid, term], [own, kill]] {
            assert_eq!(act(Some(up), libc::SYS_kill, &args), ALLOW, "{args:?}");
        }
        for args in [[task, kill], [pid, kill], [own, term], [1, term]] {
            assert_eq!(act(Some(up), libc::SYS_kill, &args), KILL, "{args:?}");
        }
        // The seat of an attached task kills that task too, and no other.
        let attached = Who::Seat {
            task: task as u32,
            up: Some(up),
            exit: dir,
            attached: true,
            calls: None,
        };
        let (of_task, of_up) = ([task, kill], [pid, kill]);
        assert_eq!(action(attached, libc::SYS_kill, &of_task), ALLOW);
        assert_eq!(action(attached, libc::SYS_kill, &of_up), KILL);
        // A free of blocks, and no other change of them.
        let punch = (libc::FALLOC_FL_PUNCH_HOLE | libc::FALLOC_FL_KEEP_SIZE) as u64;
        assert_eq!(act(None, libc::SYS_fallocate, &[3, punch]), ALLOW);
        assert_eq!(act(None, libc::SYS_fallocate, &[3, 0]), KILL);
        // With no network, and so no `up`.
        assert_eq!(act(None, libc::SYS_kill, &[pid, term]), KILL);
        let (dir, create) = (dir as u64, sys::CREATE as u64);
        let open = |args: &[u64]| act(None, libc::SYS_openat, args);
        assert_eq!(open(&[dir, 1, create]), ALLOW);
        assert_eq!(open(&[dir + 1, 1, create]), KILL);
        assert_eq!(open(&[dir, 1, libc::O_RDONLY as u64]), KILL);
        let rename = |args: &[u64]| act(None, libc::SYS_renameat2, args);
        assert_eq!(rename(&[dir, 1, dir, 1, 0]), ALLOW);
        assert_eq!(rename(&[dir + 1, 1, dir, 1, 0]), KILL);
        assert_eq!(rename(&[dir, 1, dir + 1, 1, 0]), KILL);
        assert_eq!(rename(&[dir, 1, dir, 1, 2]), KILL);
    }

    /// The variable that makes the test below a child in the walls of the seat:
    /// the directory of `--exit-dir`.
    const BENEATH: &str = "TETHER_TEST_BENEATH";

    /// The seccomp filter kills before Landlock answers, so this test runs a
    /// child with each step but the filter.
    #[test]
    fn landlock_lets_the_seat_write_in_the_exit_directory_alone() {
        use std::io::ErrorKind::PermissionDenied;
        if let Ok(dir) = std::env::var(BENEATH) {
            let dir = std::path::PathBuf::from(dir);
            let exits = std::fs::File::open(dir.join("exits")).unwrap();
            let who = Who::Seat {
                task: 2,
                up: None,
                exit: std::os::fd::AsRawFd::as_raw_fd(&exits),
                attached: false,
                calls: None,
            };
            walls(who, &[]).unwrap();
            sys::create_at(exits.as_fd(), c".id").unwrap();
            sys::rename_at(exits.as_fd(), c".id", c"id").unwrap();
            for (what, result) in [
                ("read", std::fs::File::open("/etc/passwd").map(drop)),
                (
                    "create beside",
                    std::fs::File::create(dir.join("other")).map(drop),
                ),
                (
                    "read in it",
                    std::fs::File::open(dir.join("exits/id")).map(drop),
                ),
            ] {
                assert_eq!(result.unwrap_err().kind(), PermissionDenied, "{what}");
            }
            eprintln!("beneath the walls: done");
            std::process::exit(0);
        }
        let name = format!("sealab-tether-beneath-{}", std::process::id());
        let dir = std::env::temp_dir().join(name);
        std::fs::create_dir_all(dir.join("exits")).unwrap();
        let out = std::process::Command::new(std::env::current_exe().unwrap())
            .args([
                "--exact",
                "confine::tests::landlock_lets_the_seat_write_in_the_exit_directory_alone",
                "--nocapture",
                "--test-threads=1",
            ])
            .env(BENEATH, &dir)
            .output()
            .unwrap();
        let made = dir.join("exits/id").is_file();
        std::fs::remove_dir_all(&dir).unwrap();
        let said = String::from_utf8_lossy(&out.stderr);
        assert_eq!(out.status.code(), Some(0), "{said}");
        // The child ran this test, and no other end gave the status.
        assert!(said.contains("beneath the walls: done"), "{said}");
        assert!(made);
    }

    /// A task of another user in podman's user namespace gets a signal of a
    /// process with `CAP_KILL` alone.
    #[test]
    fn the_seat_keeps_the_capability_to_signal_a_task_when_it_has_it() {
        let seat = Who::Seat {
            task: 2,
            up: None,
            exit: 4,
            attached: false,
            calls: None,
        };
        let held = 1 << sys::CAP_KILL | 1 << sys::CAP_NET_ADMIN;
        assert_eq!(kept(seat, held), Some(sys::CAP_KILL));
        // A plain user has none to keep.
        assert_eq!(kept(seat, 0), None);
        // The gate needs its own, and its start fails without it.
        assert_eq!(kept(Who::Gate, 0), Some(sys::CAP_NET_ADMIN));
    }

    #[test]
    fn a_seat_with_calls_makes_a_stream_socket_of_unix_alone() {
        let seat = Who::Seat {
            task: 100,
            up: None,
            exit: 4,
            attached: false,
            calls: Some(5),
        };
        let unix = libc::AF_UNIX as u64;
        for kind in 0..=15 {
            for flags in [0, TYPE_FLAGS as u64] {
                let expected = match kind == libc::SOCK_STREAM as u64 {
                    true => ALLOW,
                    false => KILL,
                };
                let args = [unix, kind | flags, 0];
                assert_eq!(action(seat, libc::SYS_socket, &args), expected, "{args:?}");
            }
        }
        let inet = [libc::AF_INET as u64, libc::SOCK_STREAM as u64, 0];
        assert_eq!(action(seat, libc::SYS_socket, &inet), KILL);
    }

    #[test]
    fn sockets_by_process() {
        let (inet, inet6) = (libc::AF_INET as u64, libc::AF_INET6 as u64);
        let (stream, dgram) = (libc::SOCK_STREAM as u64, libc::SOCK_DGRAM as u64);
        let cloexec = libc::SOCK_CLOEXEC as u64;
        let socket = |who, args: &[u64]| action(who, libc::SYS_socket, args);
        // The mover and the resolver make no socket and name no address.
        for who in [Who::Mover, Who::Resolver] {
            assert_eq!(socket(who, &[inet, stream, 0]), KILL);
            assert_eq!(socket(who, &[libc::AF_UNIX as u64, stream, 0]), KILL);
            for nr in [
                libc::SYS_connect,
                libc::SYS_bind,
                libc::SYS_sendmsg,
                libc::SYS_accept4,
                libc::SYS_getsockopt,
            ] {
                assert_eq!(action(who, nr, &[]), KILL, "{nr}");
            }
            let nosignal = NOSIGNAL as u64;
            let send = |flags: u64| action(who, libc::SYS_sendto, &[5, 1, 1, flags, 0, 0]);
            assert_eq!(send(nosignal), ALLOW);
            assert_eq!(send(0), KILL);
            assert_eq!(send(nosignal | MSG_FASTOPEN as u64), KILL);
            assert_eq!(send(nosignal | libc::MSG_OOB as u64), KILL);
            assert_eq!(
                send(nosignal | DONTWAIT as u64),
                if who == Who::Mover { ALLOW } else { KILL }
            );
            assert_eq!(
                action(who, libc::SYS_sendto, &[5, 1, 1, nosignal, 4096, 16]),
                KILL
            );
            assert_eq!(action(who, libc::SYS_recvmsg, &[]), ALLOW);
            assert_eq!(
                action(who, libc::SYS_recvfrom, &[5, 1, 1, 0, 4096, 4096]),
                KILL
            );
        }
        assert_eq!(
            action(Who::Mover, libc::SYS_recvfrom, &[5, 1, 1, 0, 0, 0]),
            ALLOW
        );
        assert_eq!(
            action(Who::Resolver, libc::SYS_recvfrom, &[5, 1, 1, 0, 0, 0]),
            KILL
        );
        let option = |who, name: i32| {
            action(
                who,
                libc::SYS_setsockopt,
                &[5, libc::SOL_SOCKET as u64, name as u64],
            )
        };
        assert_eq!(option(Who::Mover, libc::SO_LINGER), ALLOW);
        assert_eq!(option(Who::Mover, libc::SO_RCVTIMEO), KILL);
        assert_eq!(option(Who::Mover, libc::SO_BINDTODEVICE), KILL);
        assert_eq!(option(Who::Resolver, libc::SO_RCVTIMEO), ALLOW);
        assert_eq!(option(Who::Resolver, libc::SO_LINGER), KILL);
        let tcp_option = &[5, libc::IPPROTO_TCP as u64, libc::SO_LINGER as u64];
        assert_eq!(action(Who::Mover, libc::SYS_setsockopt, tcp_option), KILL);
        // The opener: TCP and UDP of both families, and no other socket.
        for family in [inet, inet6] {
            assert_eq!(socket(Who::Opener, &[family, stream | cloexec, 0]), ALLOW);
            assert_eq!(socket(Who::Opener, &[family, stream, 6]), ALLOW);
            assert_eq!(socket(Who::Opener, &[family, dgram, 17]), ALLOW);
            assert_eq!(socket(Who::Opener, &[family, dgram | cloexec, 0]), ALLOW);
            // MPTCP, SCTP, a ping socket, a raw socket.
            assert_eq!(socket(Who::Opener, &[family, stream, 262]), KILL);
            assert_eq!(socket(Who::Opener, &[family, stream, 132]), KILL);
            assert_eq!(socket(Who::Opener, &[family, dgram, 1]), KILL);
            assert_eq!(socket(Who::Opener, &[family, dgram, 6]), KILL);
            assert_eq!(
                socket(Who::Opener, &[family, libc::SOCK_RAW as u64, 6]),
                KILL
            );
        }
        for who in [Who::Opener, Who::Gate] {
            for (family, kind, protocol) in [
                (libc::AF_UNIX, libc::SOCK_STREAM, 0),
                (libc::AF_VSOCK, libc::SOCK_STREAM, 0),
                (libc::AF_PACKET, libc::SOCK_RAW, 0),
                (libc::AF_NETLINK, libc::SOCK_RAW, libc::NETLINK_NETFILTER),
                (libc::AF_NETLINK, libc::SOCK_RAW, libc::NETLINK_ROUTE),
            ] {
                let args = [family as u64, kind as u64, protocol as u64];
                assert_eq!(socket(who, &args), KILL, "{} {args:?}", who.name());
            }
        }
        // The opener binds the port of a UDP flow and accepts on a claimed
        // listener. It makes no listener, and names no address in a send
        // but through `sendmsg`.
        assert_eq!(action(Who::Opener, libc::SYS_bind, &[]), ALLOW);
        assert_eq!(action(Who::Opener, libc::SYS_accept4, &[]), ALLOW);
        assert_eq!(action(Who::Opener, libc::SYS_sendto, &[]), KILL);
        assert_eq!(action(Who::Opener, libc::SYS_listen, &[]), KILL);
        assert_eq!(action(Who::Opener, libc::SYS_poll, &[]), KILL);
        assert_eq!(action(Who::Gate, libc::SYS_bind, &[]), ALLOW);
    }

    #[test]
    fn no_send_connects_and_each_option_is_one_of_the_process() {
        let (nosignal, dontwait) = (NOSIGNAL as u64, DONTWAIT as u64);
        let fastopen = MSG_FASTOPEN as u64;
        // The flags of a send: the values that the process uses, and no other.
        let send = |who, nr, at: usize, flags: u64| {
            let mut args = [5, 1, 1, 0, 0, 0];
            args[at] = flags;
            action(who, nr, &args)
        };
        for (who, nr, at, pass) in [
            (Who::Gate, libc::SYS_sendmsg, 2, &[nosignal][..]),
            (Who::Gate, libc::SYS_sendto, 3, &[0, nosignal]),
            (
                Who::Opener,
                libc::SYS_sendmsg,
                2,
                &[nosignal, nosignal | dontwait],
            ),
            (
                Who::Mover,
                libc::SYS_sendto,
                3,
                &[nosignal, nosignal | dontwait],
            ),
            (Who::Resolver, libc::SYS_sendto, 3, &[nosignal]),
        ] {
            for flags in [0, nosignal, dontwait, nosignal | dontwait] {
                let expected = if pass.contains(&flags) { ALLOW } else { KILL };
                assert_eq!(
                    send(who, nr, at, flags),
                    expected,
                    "{} {flags:#x}",
                    who.name()
                );
                let with = flags | fastopen;
                assert_eq!(send(who, nr, at, with), KILL, "{} {with:#x}", who.name());
            }
        }
        // The options: each pair of the process passes, and no pair of
        // another process, no other level, no other name.
        let option = |who, level: i32, name: i32| {
            action(who, libc::SYS_setsockopt, &[5, level as u64, name as u64])
        };
        for who in Who::ALL {
            for other in Who::ALL {
                for (level, name) in options(other) {
                    let expected = if options(who).contains(&(*level, *name)) {
                        ALLOW
                    } else {
                        KILL
                    };
                    assert_eq!(option(who, *level, *name), expected, "{}", who.name());
                }
            }
            for (level, name) in [
                (libc::SOL_SOCKET, libc::SO_BINDTODEVICE),
                (libc::SOL_SOCKET, libc::SO_MARK),
                (libc::SOL_SOCKET, libc::SO_ATTACH_BPF),
                (libc::IPPROTO_IP, libc::IP_TOS),
                (libc::IPPROTO_IP, libc::IP_HDRINCL),
                (libc::IPPROTO_IPV6, libc::IPV6_RECVPKTINFO),
                (libc::IPPROTO_TCP, libc::TCP_FASTOPEN_CONNECT),
                (libc::IPPROTO_TCP, libc::TCP_REPAIR),
                (libc::IPPROTO_TCP, libc::TCP_ULP),
                (libc::SOL_UDP, libc::UDP_SEGMENT),
            ] {
                assert_eq!(option(who, level, name), KILL, "{} {name}", who.name());
            }
        }
        // The gate: TCP and UDP of both families, as the opener.
        for family in [libc::AF_INET as u64, libc::AF_INET6 as u64] {
            let (stream, dgram) = (libc::SOCK_STREAM as u64, libc::SOCK_DGRAM as u64);
            let socket = |args: &[u64]| action(Who::Gate, libc::SYS_socket, args);
            let cloexec = libc::SOCK_CLOEXEC as u64;
            assert_eq!(socket(&[family, stream | cloexec, 0]), ALLOW);
            assert_eq!(socket(&[family, stream, 6]), ALLOW);
            assert_eq!(socket(&[family, dgram | cloexec, 0]), ALLOW);
            assert_eq!(socket(&[family, dgram, 17]), ALLOW);
            // MPTCP, SCTP, a ping socket, a raw socket.
            assert_eq!(socket(&[family, stream, 262]), KILL);
            assert_eq!(socket(&[family, stream, 132]), KILL);
            assert_eq!(socket(&[family, dgram, 1]), KILL);
            assert_eq!(socket(&[family, libc::SOCK_RAW as u64, 6]), KILL);
            assert_eq!(socket(&[family, libc::SOCK_SEQPACKET as u64, 132]), KILL);
            // Protocol 0 is the first one of the type, and SCTP for
            // `SOCK_SEQPACKET`: a stream and a datagram alone pass with it.
            for who in [Who::Gate, Who::Opener] {
                for kind in 0..=15 {
                    for flags in [0, cloexec, TYPE_FLAGS as u64] {
                        let args = [family, kind | flags, 0];
                        let expected = match [stream, dgram].contains(&kind) {
                            true => ALLOW,
                            false => KILL,
                        };
                        assert_eq!(action(who, libc::SYS_socket, &args), expected, "{args:?}");
                    }
                }
            }
        }
    }

    #[test]
    fn the_build_that_misbehaves_adds_a_child_and_its_wait_alone() {
        // The seat does not misbehave.
        for who in Who::ALL
            .into_iter()
            .filter(|who| !matches!(who, Who::Seat { .. }))
        {
            let (plain, forks) = (rules(who, false), rules(who, true));
            let added: Vec<i64> = forks
                .iter()
                .map(Rule::number)
                .filter(|nr| !plain.iter().any(|rule| rule.number() == *nr))
                .collect();
            assert_eq!(added, [libc::SYS_wait4]);
            let program = seccomp::program(&forks).unwrap();
            let clone = |flags: u64| {
                run(
                    &program,
                    ARCH_X86_64,
                    libc::SYS_clone as u32,
                    [flags, 0, 0, 0, 0, 0],
                )
            };
            assert_eq!(clone(libc::SIGCHLD as u64), ALLOW);
            assert_eq!(clone(THREAD_FLAGS as u64), ALLOW);
            assert_eq!(clone((libc::SIGCHLD | libc::CLONE_NEWNET) as u64), KILL);
        }
    }

    #[test]
    fn the_opener_connects_to_the_ports_of_the_set_alone() {
        let ports = |set: &str| -> Vec<(u16, u16)> {
            opener_ports(&Set::parse(set).unwrap())
                .iter()
                .map(|range| (range.lo, range.hi))
                .collect()
        };
        // No port under the empty set, and no port of DNS: the opener
        // asks no nameserver over TCP.
        assert_eq!(ports(""), []);
        assert_eq!(ports("out udp to public:53; in tcp 53 from host"), []);
        assert_eq!(
            ports("out tls to public:443; out tcp to host:8000-8002"),
            [(443, 443), (8000, 8002)]
        );
        assert_eq!(ports("out tcp to public:1-65535"), [(1, 65535)]);
        assert_eq!(ports("out tcp to public:50-60"), [(50, 60)]);
    }

    /// The variable that makes the test below a child behind the walls: the
    /// pid of the test, its TCP port, its other TCP port, and the name of its
    /// abstract unix socket.
    const BEHIND: &str = "TETHER_TEST_WALLS";

    /// What the child finds behind Landlock, with no seccomp filter before it:
    /// one line for each thing that is not as the design says.
    fn behind_the_walls(text: &str) -> Vec<String> {
        use std::io::ErrorKind::PermissionDenied;
        use std::os::linux::net::SocketAddrExt;
        let fields: Vec<&str> = text.split(',').collect();
        let (parent, allowed, other): (u32, u16, u16) = (
            fields[0].parse().unwrap(),
            fields[1].parse().unwrap(),
            fields[2].parse().unwrap(),
        );
        let ports = [Ports {
            lo: allowed,
            hi: allowed,
        }];
        // A UDP socket from before the walls, as the resolver holds one.
        let udp = std::net::UdpSocket::bind("127.0.0.1:0").unwrap();
        if let Err(error) = walls(Who::Opener, &ports) {
            return vec![error];
        }
        let mut wrong = Vec::new();
        let mut refused = |what: &str, result: std::io::Result<()>| match result {
            Err(error) if error.kind() == PermissionDenied => {}
            other => wrong.push(format!("{what}: {other:?}")),
        };
        refused("open", std::fs::File::open("/etc/passwd").map(drop));
        refused("list", std::fs::read_dir("/").map(drop));
        refused(
            "create",
            std::fs::File::create(std::env::temp_dir().join("sealab-tether-walls")).map(drop),
        );
        refused(
            "execute",
            // The program of this test is a file that is there for certain.
            std::process::Command::new(std::env::current_exe().unwrap())
                .arg("--list")
                .stdout(std::process::Stdio::null())
                .status()
                .map(drop),
        );
        refused("signal", sys::may_signal(parent));
        refused(
            "abstract unix socket",
            std::os::unix::net::SocketAddr::from_abstract_name(fields[3])
                .and_then(|addr| std::os::unix::net::UnixStream::connect_addr(&addr))
                .map(drop),
        );
        refused(
            "TCP connect to a port outside the set",
            std::net::TcpStream::connect(("127.0.0.1", other)).map(drop),
        );
        refused(
            "TCP bind",
            std::net::TcpListener::bind("127.0.0.1:0").map(drop),
        );
        let mut passes = |what: &str, result: std::io::Result<()>| {
            if let Err(error) = result {
                wrong.push(format!("{what}: {error}"));
            }
        };
        passes(
            "TCP connect to the port of the set",
            std::net::TcpStream::connect(("127.0.0.1", allowed)).map(drop),
        );
        // Landlock says nothing of UDP: the filter alone bounds it.
        passes("UDP", udp.send_to(b"x", ("127.0.0.1", other)).map(drop));
        passes(
            "a new UDP socket",
            std::net::UdpSocket::bind("127.0.0.1:0").map(drop),
        );
        wrong
    }

    #[test]
    fn a_kernel_with_an_old_landlock_is_named_with_the_need() {
        let release = std::fs::read_to_string("/proc/sys/kernel/osrelease").unwrap();
        let said = landlock_suffices(Ok(LANDLOCK_ABI - 1)).unwrap_err();
        let expected = format!(
            "this kernel, {}, cannot confine the process: sealab needs Linux 6.12 or later \
             (Landlock: the kernel has ABI 5, and sealab-tether needs 6)",
            release.trim_end()
        );
        assert_eq!(said, expected);
        assert_eq!(landlock_suffices(Ok(LANDLOCK_ABI)), Ok(()));
    }

    /// The seccomp filter kills before Landlock answers, so no other test
    /// shows what Landlock holds. This one runs a child with each step but
    /// the filter.
    #[test]
    fn landlock_holds_files_signals_and_tcp_ports() {
        use std::os::linux::net::SocketAddrExt;
        if let Ok(text) = std::env::var(BEHIND) {
            let wrong = behind_the_walls(&text);
            for line in &wrong {
                eprintln!("{line}");
            }
            eprintln!("behind the walls: {} wrong", wrong.len());
            std::process::exit(wrong.len().min(100) as i32);
        }
        let allowed = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let other = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
        let name = format!("sealab-tether-walls-{}", std::process::id());
        let addr = std::os::unix::net::SocketAddr::from_abstract_name(&name).unwrap();
        let _unix = std::os::unix::net::UnixListener::bind_addr(&addr).unwrap();
        let out = std::process::Command::new(std::env::current_exe().unwrap())
            .args([
                "--exact",
                "confine::tests::landlock_holds_files_signals_and_tcp_ports",
                "--nocapture",
                "--test-threads=1",
            ])
            .env(
                BEHIND,
                format!(
                    "{},{},{},{name}",
                    std::process::id(),
                    allowed.local_addr().unwrap().port(),
                    other.local_addr().unwrap().port()
                ),
            )
            .output()
            .unwrap();
        let said = String::from_utf8_lossy(&out.stderr);
        assert_eq!(out.status.code(), Some(0), "{said}");
        // The child ran this test, and no other end gave the status.
        assert!(said.contains("behind the walls: 0 wrong"), "{said}");
    }

    #[test]
    fn a_kernel_with_this_landlock_gives_each_file_right() {
        // ABI 6 has sixteen file access rights. A later ABI has no fewer.
        let abi = sys::landlock_abi().unwrap();
        assert!(abi >= LANDLOCK_ABI, "{abi}");
        let rights = file_rights();
        assert_eq!(rights & 0xffff, 0xffff, "{rights:x}");
    }

    #[test]
    fn a_process_with_more_than_one_thread_is_not_confined() {
        // The test harness has threads. The first step refuses, and changes nothing.
        let error = confine(Who::Mover, &[], false).unwrap_err();
        assert!(
            error.starts_with("confinement: the process has "),
            "{error}"
        );
        assert!(std::fs::File::open("/proc/self/status").is_ok());
    }

    /// The name of each call that a list holds.
    fn name(nr: i64) -> &'static str {
        const NAMES: [(i64, &str); 49] = [
            (libc::SYS_read, "read"),
            (libc::SYS_write, "write"),
            (libc::SYS_close, "close"),
            (libc::SYS_futex, "futex"),
            (libc::SYS_mmap, "mmap"),
            (libc::SYS_mprotect, "mprotect"),
            (libc::SYS_munmap, "munmap"),
            (libc::SYS_madvise, "madvise"),
            (libc::SYS_brk, "brk"),
            (libc::SYS_mremap, "mremap"),
            (libc::SYS_rt_sigaction, "rt_sigaction"),
            (libc::SYS_rt_sigprocmask, "rt_sigprocmask"),
            (libc::SYS_rt_sigreturn, "rt_sigreturn"),
            (libc::SYS_sigaltstack, "sigaltstack"),
            (libc::SYS_clock_gettime, "clock_gettime"),
            (libc::SYS_clock_nanosleep, "clock_nanosleep"),
            (libc::SYS_restart_syscall, "restart_syscall"),
            (libc::SYS_sched_yield, "sched_yield"),
            (libc::SYS_sched_getaffinity, "sched_getaffinity"),
            (libc::SYS_getrandom, "getrandom"),
            (libc::SYS_rseq, "rseq"),
            (libc::SYS_set_robust_list, "set_robust_list"),
            (libc::SYS_clone3, "clone3"),
            (libc::SYS_clone, "clone"),
            (libc::SYS_gettid, "gettid"),
            (libc::SYS_exit, "exit"),
            (libc::SYS_exit_group, "exit_group"),
            (libc::SYS_fcntl, "fcntl"),
            (libc::SYS_accept4, "accept4"),
            (libc::SYS_recvfrom, "recvfrom"),
            (libc::SYS_recvmsg, "recvmsg"),
            (libc::SYS_sendmsg, "sendmsg"),
            (libc::SYS_sendto, "sendto"),
            (libc::SYS_getsockname, "getsockname"),
            (libc::SYS_getpeername, "getpeername"),
            (libc::SYS_getsockopt, "getsockopt"),
            (libc::SYS_setsockopt, "setsockopt"),
            (libc::SYS_shutdown, "shutdown"),
            (libc::SYS_socket, "socket"),
            (libc::SYS_bind, "bind"),
            (libc::SYS_connect, "connect"),
            (libc::SYS_wait4, "wait4"),
            (libc::SYS_poll, "poll"),
            (libc::SYS_lseek, "lseek"),
            (libc::SYS_fallocate, "fallocate"),
            (libc::SYS_ftruncate, "ftruncate"),
            (libc::SYS_kill, "kill"),
            (libc::SYS_openat, "openat"),
            (libc::SYS_renameat2, "renameat2"),
        ];
        NAMES
            .iter()
            .find(|(number, _)| *number == nr)
            .map(|(_, name)| *name)
            .unwrap_or("a call with no name here")
    }

    /// The whole list of each process, by name. A change of a list is a
    /// change of this test. A call with `?` passes with some arguments alone,
    /// and `clone3` fails with `ENOSYS`.
    #[test]
    fn the_lists() {
        let list = |who| -> String {
            let mut names: Vec<String> = rules(who, false)
                .iter()
                // The gate's own `fcntl` is in its list. The one of a build
                // with debug assertions is checked below.
                .filter(|rule| rule.number() != libc::SYS_fcntl || who == Who::Gate)
                .map(|rule| match rule {
                    Rule::Any(nr) => name(*nr).to_string(),
                    Rule::When(nr, _) => format!("{}?", name(*nr)),
                    Rule::Absent(nr) => format!("{}=ENOSYS", name(*nr)),
                })
                .collect();
            names.sort();
            names.join(" ")
        };
        let plain = "brk clock_gettime clock_nanosleep clone3=ENOSYS clone? close exit \
                     exit_group futex gettid madvise mmap? mprotect? mremap munmap read \
                     restart_syscall rseq rt_sigaction rt_sigprocmask rt_sigreturn \
                     sched_getaffinity sched_yield set_robust_list sigaltstack write";
        let with = |more: &str| {
            let mut names: Vec<&str> = plain.split_whitespace().chain(more.split(' ')).collect();
            names.sort();
            names.join(" ")
        };
        assert_eq!(
            list(Who::Gate),
            with("accept4 bind connect fcntl? getrandom getsockname recvfrom recvmsg sendmsg? sendto? setsockopt? shutdown socket?")
        );
        assert_eq!(
            list(Who::Opener),
            with("accept4 bind connect getpeername getsockname getsockopt recvmsg sendmsg? setsockopt? shutdown socket?")
        );
        assert_eq!(
            list(Who::Mover),
            with("poll recvfrom? recvmsg sendto? setsockopt? shutdown")
        );
        assert_eq!(
            list(Who::Resolver),
            with("getrandom recvmsg sendto? setsockopt? shutdown")
        );
        // The seat has one thread, so its list does not build on `plain`.
        assert_eq!(
            list(Who::ALL[4]),
            "brk clock_gettime clock_nanosleep close exit exit_group fallocate? ftruncate kill? \
             lseek madvise mmap? mprotect? mremap munmap openat? poll read renameat2? \
             restart_syscall sigaltstack wait4 write"
        );
        // The one call more in a build with debug assertions.
        let fcntl = rules(Who::Mover, false)
            .iter()
            .any(|rule| rule.number() == libc::SYS_fcntl);
        assert_eq!(fcntl, cfg!(debug_assertions));
    }
}
