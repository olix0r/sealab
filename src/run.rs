//! `rasta run`: one container in an island.

#![forbid(unsafe_code)]

use crate::allow::{Allowance, Proto, Set};
use crate::decide::{HOST_NAME, HOST_V4};
use crate::island::Families;
use crate::resolver;
use crate::sys::{self, Pass};
use crate::wire::Chan;
use std::ffi::{OsStr, OsString};
use std::io::{self, Read};
use std::net::{IpAddr, SocketAddr};
use std::os::fd::{AsFd, OwnedFd};
use std::os::unix::process::{CommandExt, ExitStatusExt};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, ExitStatus, Stdio};
use std::sync::mpsc::{self, Receiver, Sender};
use std::thread;
use std::time::{Duration, Instant};

/// The exit status for a text or a command that `rasta` refuses.
pub const USAGE: i32 = 2;
/// The exit status when the start fails, or a process of rasta ends before podman.
pub const FAILED: i32 = 3;

/// How long the processes have to report, and podman to end after one of them ends.
const START_WAIT: Duration = Duration::from_secs(10);
const END_WAIT: Duration = Duration::from_secs(10);

/// The first word of a process's command line: whether it confines itself.
pub const CONFINE: &str = "confine";
pub const NO_CONFINE: &str = "no-confine";

/// The variable that marks the second execution, under `podman unshare`.
const UNSHARED: &str = "RASTA_UNSHARED";

#[derive(Debug, PartialEq, Eq)]
pub struct Run {
    pub set: Set,
    pub facts: Option<PathBuf>,
    pub nameservers: Vec<IpAddr>,
    /// False under `--no-confine`: no process confines itself. For debugging.
    pub confine: bool,
    /// `podman run ARG...`, as the caller wrote it.
    pub command: Vec<OsString>,
}

/// Reads the arguments after `run`. An error is one line for standard error.
pub fn parse(args: &[OsString]) -> Result<Run, String> {
    let mut run = Run {
        set: Set::default(),
        facts: None,
        nameservers: Vec::new(),
        confine: true,
        command: Vec::new(),
    };
    let mut at = 0;
    loop {
        let option = args
            .get(at)
            .ok_or("a command follows \"--\": rasta run [--allow A]... -- podman run ARG...")?;
        at += 1;
        if option == "--" {
            break;
        }
        if option == "--no-confine" {
            run.confine = false;
            continue;
        }
        let name = option.to_str().unwrap_or("");
        if !["--allow", "--facts", "--nameserver"].contains(&name) {
            return Err(format!(
                "\"{}\" is no option of \"rasta run\"",
                option.to_string_lossy()
            ));
        }
        let value = args.get(at).ok_or(format!("a value follows \"{name}\""))?;
        at += 1;
        match name {
            "--facts" => run.facts = Some(PathBuf::from(value)),
            "--allow" => {
                let text = value.to_str().ok_or("an allowance is text in UTF-8")?;
                // One option holds one allowance.
                run.set.add(text).map_err(|e| e.to_string())?;
            }
            _ => {
                let addr = value.to_str().and_then(|text| text.parse().ok());
                run.nameservers.push(addr.ok_or(format!(
                    "\"{}\" is no address of a nameserver",
                    value.to_string_lossy()
                ))?);
            }
        }
    }
    run.command = args[at..].to_vec();
    let is_podman = run
        .command
        .first()
        .is_some_and(|program| Path::new(program).file_name() == Some(OsStr::new("podman")));
    if !is_podman || run.command.get(1).map(OsString::as_os_str) != Some(OsStr::new("run")) {
        return Err("the command is not \"podman run\"".to_string());
    }
    // The island is the container's network. A second statement of a network,
    // anywhere in the command, could replace it.
    for arg in &run.command[2..] {
        let text = arg.to_string_lossy();
        if ["--network", "--net"].iter().any(|option| {
            text == *option
                || text
                    .strip_prefix(option)
                    .is_some_and(|rest| rest.starts_with('='))
        }) {
            return Err(format!("the command names a network: \"{text}\""));
        }
    }
    for allowance in &run.set.0 {
        let enforced = match allowance {
            Allowance::Out(out) => out.proto != Proto::Udp,
            Allowance::In { .. } => false,
        };
        if !enforced {
            return Err(format!(
                "this slice does not enforce \"{allowance}\": it enforces out tcp and out tls"
            ));
        }
    }
    Ok(run)
}

/// The arguments of podman: the island as the network, the gate as the
/// nameserver, and the name of the address that stands for the host.
fn podman_args(gate_pid: u32, command: &[OsString]) -> Vec<OsString> {
    let mut args: Vec<OsString> = vec![
        "run".into(),
        format!("--network=ns:/proc/{gate_pid}/ns/net").into(),
        format!("--dns={HOST_V4}").into(),
        "--dns-search=.".into(),
        format!("--add-host={HOST_NAME}:{HOST_V4}").into(),
    ];
    args.extend(command[2..].iter().cloned());
    args
}

/// The five processes of a run, in the order of their start.
const RESOLVER: usize = 0;
const MOVER: usize = 1;
const OPENER: usize = 2;
const GATE: usize = 3;
const PODMAN: usize = 4;
const WHO: [&str; 5] = [
    "the resolver",
    "the mover",
    "the opener",
    "the gate",
    "podman",
];
/// The processes of rasta: each but podman.
const OURS: [usize; 4] = [RESOLVER, MOVER, OPENER, GATE];

enum Event {
    Ready(usize),
    Gone(usize, Option<ExitStatus>),
}

/// The processes that run, by their pids.
struct Running {
    pids: [Option<u32>; 5],
    events: Sender<Event>,
}

impl Running {
    /// Watches one child from a thread of its own.
    fn watch(&mut self, who: usize, mut child: Child) {
        self.pids[who] = Some(child.id());
        let events = self.events.clone();
        thread::spawn(move || {
            let status = child.wait().ok();
            let _ = events.send(Event::Gone(who, status));
        });
    }

    fn signal(&self, who: usize, signal: i32) {
        if let Some(pid) = self.pids[who] {
            sys::kill(pid, signal);
        }
    }

    /// Ends each process of rasta. None holds state that an orderly end would save.
    fn end_processes(&mut self) {
        for who in OURS {
            self.signal(who, sys::SIGKILL);
            self.pids[who] = None;
        }
    }
}

/// Starts one process with its descriptors. The numbers follow `args` on its
/// command line, after the word that says whether it confines itself.
fn process(name: &str, confine: bool, args: &[String], fds: &[&OwnedFd]) -> io::Result<Child> {
    let borrowed: Vec<_> = fds.iter().map(|fd| fd.as_fd()).collect();
    let pass = Pass::new(&borrowed)?;
    let mut command = Command::new(std::env::current_exe()?);
    // A process of rasta reads no standard input and writes no standard
    // output. It keeps standard error for its last words.
    command
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .arg(name)
        .arg(if confine { CONFINE } else { NO_CONFINE })
        .args(args)
        .args(pass.numbers().iter().map(|n| n.to_string()));
    #[cfg(feature = "misbehave")]
    if std::env::var(crate::misbehave::WHO).is_ok_and(|who| who == name) {
        return misbehaving(command, pass);
    }
    pass.spawn(&mut command)
}

/// Starts the process that misbehaves, with one more descriptor: the file
/// for its lines, or standard error.
#[cfg(feature = "misbehave")]
fn misbehaving(mut command: Command, pass: Pass) -> io::Result<Child> {
    use crate::misbehave::{FD, OUT};
    let out: OwnedFd = match std::env::var_os(OUT) {
        Some(path) => std::fs::OpenOptions::new()
            .create(true)
            .append(true)
            .open(path)?
            .into(),
        None => io::stderr().as_fd().try_clone_to_owned()?,
    };
    let extra = Pass::new(&[out.as_fd()])?;
    command.env(FD, extra.numbers()[0].to_string());
    pass.spawn_with(extra, &mut command)
}

fn status_code(status: Option<ExitStatus>) -> i32 {
    match status {
        Some(status) => status
            .code()
            .or(status.signal().map(|signal| 128 + signal))
            .unwrap_or(FAILED),
        None => FAILED,
    }
}

/// Names the process to blame for an end. When one process fails, its peers end
/// in good order a moment later, or a moment before: the one that failed is the cause.
fn first_failure(inbox: &Receiver<Event>, who: usize, status: Option<ExitStatus>) -> usize {
    if !status.is_some_and(|status| status.success()) {
        return who;
    }
    let deadline = Instant::now() + Duration::from_millis(300);
    while let Ok(event) = inbox.recv_timeout(deadline.saturating_duration_since(Instant::now())) {
        match event {
            Event::Gone(other, status) if !status.is_some_and(|status| status.success()) => {
                return other
            }
            _ => {}
        }
    }
    who
}

/// Runs the processes of rasta and podman. It gives the exit status of the whole.
fn supervise(run: &Run) -> Result<i32, String> {
    let nameservers: Vec<IpAddr> = if run.nameservers.is_empty() {
        let text = std::fs::read_to_string("/etc/resolv.conf")
            .map_err(|e| format!("/etc/resolv.conf: {e}"))?;
        resolver::nameservers(&text)
    } else {
        run.nameservers.clone()
    };
    if nameservers.is_empty() {
        return Err("the host names no nameserver: give one with --nameserver".to_string());
    }
    let facts: OwnedFd = match &run.facts {
        Some(path) => std::fs::OpenOptions::new()
            .create(true)
            .append(true)
            .open(path)
            .map_err(|e| format!("{}: {e}", path.display()))?
            .into(),
        None => io::stderr()
            .as_fd()
            .try_clone_to_owned()
            .map_err(|e| e.to_string())?,
    };
    let os = |e: io::Error| e.to_string();
    // Each socket and each pipe exists before the first process starts.
    let pair = || -> Result<(OwnedFd, OwnedFd), String> {
        let (a, b) = Chan::pair().map_err(os)?;
        Ok((a.into_fd(), b.into_fd()))
    };
    let (gate_end, opener_gate_end) = pair()?;
    let (opener_resolver_end, resolver_end) = pair()?;
    let (opener_mover_end, mover_end) = pair()?;
    let mut ready_readers = Vec::new();
    let mut ready_writers: Vec<OwnedFd> = Vec::new();
    for _ in OURS {
        let (reader, writer) = io::pipe().map_err(os)?;
        ready_readers.push(reader);
        ready_writers.push(writer.into());
    }
    let set = run.set.to_string();
    let servers: Vec<String> = nameservers
        .iter()
        .map(|addr| SocketAddr::new(*addr, 53).to_string())
        .collect();

    let (events, inbox) = mpsc::channel();
    let mut running = Running {
        pids: [None; 5],
        events,
    };
    // This thread starts each process, and lives as long as each: a process
    // asks the kernel to kill it when the thread that made it ends.
    let started = (|| -> io::Result<()> {
        running.watch(
            RESOLVER,
            process(
                "resolver",
                run.confine,
                &servers,
                &[&resolver_end, &ready_writers[RESOLVER]],
            )?,
        );
        running.watch(
            MOVER,
            process(
                "mover",
                run.confine,
                &[],
                &[&mover_end, &ready_writers[MOVER]],
            )?,
        );
        running.watch(
            OPENER,
            process(
                "opener",
                run.confine,
                std::slice::from_ref(&set),
                &[
                    &opener_gate_end,
                    &opener_resolver_end,
                    &opener_mover_end,
                    &ready_writers[OPENER],
                    &facts,
                ],
            )?,
        );
        running.watch(
            GATE,
            process(
                "gate",
                run.confine,
                &[set.clone(), Families::of_host().text()],
                &[&gate_end, &ready_writers[GATE]],
            )?,
        );
        Ok(())
    })();
    // The processes hold their ends now. This process keeps none, so the end
    // of a process is the end of its sockets.
    drop((
        gate_end,
        opener_gate_end,
        opener_resolver_end,
        resolver_end,
        opener_mover_end,
        mover_end,
        ready_writers,
        facts,
    ));
    if let Err(error) = started {
        running.end_processes();
        return Err(format!("a process does not start: {error}"));
    }
    for (who, mut reader) in ready_readers.into_iter().enumerate() {
        let events = running.events.clone();
        thread::spawn(move || {
            if matches!(reader.read(&mut [0u8; 1]), Ok(1)) {
                let _ = events.send(Event::Ready(who));
            }
        });
    }
    let deadline = Instant::now() + START_WAIT;
    let mut ready = [false; 4];
    while ready != [true; 4] {
        match inbox.recv_timeout(deadline.saturating_duration_since(Instant::now())) {
            Ok(Event::Ready(who)) => ready[who] = true,
            Ok(Event::Gone(who, status)) => {
                let who = first_failure(&inbox, who, status);
                running.end_processes();
                return Err(format!("{} ends before the start is whole", WHO[who]));
            }
            Err(_) => {
                running.end_processes();
                return Err("a process does not report in time".to_string());
            }
        }
    }
    let gate_pid = running.pids[GATE].unwrap_or(0);
    let mut podman = Command::new(&run.command[0]);
    podman.args(podman_args(gate_pid, &run.command));
    match podman.spawn() {
        Ok(child) => running.watch(PODMAN, child),
        Err(error) => {
            running.end_processes();
            return Err(format!("podman does not start: {error}"));
        }
    }
    loop {
        match inbox.recv() {
            Ok(Event::Gone(PODMAN, status)) => {
                running.end_processes();
                return Ok(status_code(status));
            }
            Ok(Event::Gone(who, status)) => {
                let who = first_failure(&inbox, who, status);
                if who == PODMAN {
                    running.end_processes();
                    return Ok(FAILED);
                }
                // The task has no network now. Podman passes the signal to the container.
                eprintln!("rasta: {} ends; the container ends with it", WHO[who]);
                running.signal(PODMAN, sys::SIGTERM);
                let deadline = Instant::now() + END_WAIT;
                loop {
                    match inbox.recv_timeout(deadline.saturating_duration_since(Instant::now())) {
                        Ok(Event::Gone(PODMAN, _)) => break,
                        Ok(_) => {}
                        Err(_) => {
                            running.signal(PODMAN, sys::SIGKILL);
                            break;
                        }
                    }
                }
                running.end_processes();
                return Ok(FAILED);
            }
            Ok(Event::Ready(_)) => {}
            Err(_) => return Ok(FAILED),
        }
    }
}

/// The command `rasta run`. It gives the exit status.
pub fn main(args: &[OsString]) -> i32 {
    let run = match parse(args) {
        Ok(run) => run,
        Err(error) => {
            eprintln!("rasta: {error}");
            return USAGE;
        }
    };
    // Root of podman's user namespace owns the island, and podman joins it.
    if sys::euid() != 0 {
        if std::env::var_os(UNSHARED).is_some() {
            eprintln!("rasta: \"podman unshare\" does not make this process root of podman's user namespace");
            return FAILED;
        }
        let error = match std::env::current_exe() {
            Ok(exe) => Command::new(&run.command[0])
                .arg("unshare")
                .arg(exe)
                .arg("run")
                .args(args)
                .env(UNSHARED, "1")
                .exec(),
            Err(error) => error,
        };
        eprintln!("rasta: \"podman unshare\" does not start: {error}");
        return FAILED;
    }
    match supervise(&run) {
        Ok(code) => code,
        Err(error) => {
            eprintln!("rasta: {error}");
            FAILED
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn args(text: &[&str]) -> Vec<OsString> {
        text.iter().map(OsString::from).collect()
    }

    #[test]
    fn reads_a_command() {
        let run = parse(&args(&[
            "--allow",
            "out tls to a.example:443",
            "--allow",
            "out tcp to host:22",
            "--facts",
            "f.jsonl",
            "--allow",
            "out tls to public:8443",
            "--nameserver",
            "127.0.0.53",
            "--nameserver",
            "2001:4860:4860::8888",
            "--",
            "/usr/bin/podman",
            "run",
            "--rm",
            "--name",
            "x",
            "image",
            "--",
            "curl",
            "--allow",
            "--",
            "--facts",
        ]))
        .unwrap();
        assert_eq!(
            run.set.to_string(),
            "out tls to a.example:443\nout tcp to host:22\nout tls to public:8443"
        );
        assert_eq!(run.facts, Some(PathBuf::from("f.jsonl")));
        assert_eq!(run.nameservers.len(), 2);
        assert_eq!(run.command.len(), 11);
        let bare = parse(&args(&["--", "podman", "run", "image"])).unwrap();
        assert_eq!(
            (bare.set, bare.facts, bare.nameservers.len(), bare.confine),
            (Set::default(), None, 0, true)
        );
        let open = parse(&args(&["--no-confine", "--", "podman", "run", "image"])).unwrap();
        assert!(!open.confine);
        // After "--", the words are podman's.
        let kept = parse(&args(&["--", "podman", "run", "image", "--no-confine"])).unwrap();
        assert!(kept.confine);
    }

    #[test]
    fn refuses() {
        for (bad, why) in [
            (&["--", "docker", "run", "image"][..], "not \"podman run\""),
            (&["--", "podman", "exec", "x", "sh"], "not \"podman run\""),
            (
                &["--", "podman", "--root", "/x", "run", "image"],
                "not \"podman run\"",
            ),
            (&["--", "podman"], "not \"podman run\""),
            (&["--", "podman-evil", "run"], "not \"podman run\""),
            (&["--"], "not \"podman run\""),
            (&[], "a command follows"),
            (
                &["--allow", "out tls to public:443"],
                "a command follows",
            ),
            (&["--allow"], "a value follows"),
            (&["podman", "run", "image"], "no option"),
            (
                &[
                    "--allow=out tls to public:443",
                    "--",
                    "podman",
                    "run",
                    "image",
                ],
                "no option",
            ),
            (
                &["--", "podman", "run", "--network=host", "image"],
                "names a network",
            ),
            (
                &["--", "podman", "run", "--network", "host", "image"],
                "names a network",
            ),
            (
                &["--", "podman", "run", "--net=host", "image"],
                "names a network",
            ),
            (
                &["--", "podman", "run", "--rm", "--net", "host", "image"],
                "names a network",
            ),
            (
                &["--", "podman", "run", "image", "sh", "--network=none"],
                "names a network",
            ),
            (
                &[
                    "--allow",
                    "out tls to public:443",
                    "--allow",
                    "out ftp to public:21",
                    "--",
                    "podman",
                    "run",
                    "image",
                ],
                "allowance 2: \"out ftp to public:21\": no protocol \"ftp\"",
            ),
            (
                &[
                    "--allow",
                    "out tls to public:443\nout tcp to host:22",
                    "--",
                    "podman",
                    "run",
                    "image",
                ],
                "one text holds one allowance. Write each alone: \"out tls to public:443\", \"out tcp to host:22\"",
            ),
            (
                &[
                    "--allow",
                    "out https to example.com",
                    "--",
                    "podman",
                    "run",
                    "image",
                ],
                "allowance 1: \"out https to example.com\": no protocol \"https\". Write: out tls to example.com:443",
            ),
            (
                &[
                    "--allow",
                    "out tls to public:443",
                    "--allow",
                    "out udp to public:53",
                    "--",
                    "podman",
                    "run",
                    "image",
                ],
                "does not enforce \"out udp to public:53\"",
            ),
            (
                &[
                    "--allow",
                    "in tcp 8080 from host",
                    "--",
                    "podman",
                    "run",
                    "image",
                ],
                "does not enforce \"in tcp 8080 from host\"",
            ),
            (
                &[
                    "--nameserver",
                    "dns.example",
                    "--",
                    "podman",
                    "run",
                    "image",
                ],
                "no address of a nameserver",
            ),
        ] {
            let error = parse(&args(bad)).expect_err(&bad.join(" "));
            assert!(error.contains(why), "{bad:?}: {error}");
            assert!(!error.contains('\n'));
        }
        // An option that only starts like a network is none.
        assert!(parse(&args(&[
            "--",
            "podman",
            "run",
            "--network-alias-like",
            "--netx",
            "image"
        ]))
        .is_ok());
    }

    #[test]
    fn podman_gets_the_island_and_the_name_of_the_host() {
        let got = podman_args(42, &args(&["podman", "run", "--rm", "image", "sh"]));
        assert_eq!(
            got,
            args(&[
                "run",
                "--network=ns:/proc/42/ns/net",
                "--dns=10.255.255.1",
                "--dns-search=.",
                "--add-host=host.rasta.internal:10.255.255.1",
                "--rm",
                "image",
                "sh"
            ])
        );
    }

    #[test]
    fn exit_statuses() {
        assert_eq!(status_code(Some(ExitStatus::from_raw(7 << 8))), 7);
        assert_eq!(status_code(Some(ExitStatus::from_raw(0))), 0);
        assert_eq!(status_code(Some(ExitStatus::from_raw(9))), 137);
        assert_eq!(status_code(None), FAILED);
    }
}
