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
use std::os::unix::fs::{DirBuilderExt, OpenOptionsExt};
use std::os::unix::process::{CommandExt, ExitStatusExt};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, ExitStatus, Stdio};
use std::sync::mpsc::{self, Receiver, Sender};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant};

/// The exit status for a text or a command that `rasta` refuses.
pub const USAGE: i32 = 2;
/// The exit status when the start fails, or a process of rasta ends before podman.
pub const FAILED: i32 = 3;

/// How long the processes have to report.
const START_WAIT: Duration = Duration::from_secs(10);
/// How long the container has to end after `SIGTERM`. After it, `rasta`
/// removes the container, whatever its first process does with signals.
const END_WAIT: Duration = Duration::from_secs(10);
/// How long the copies to standard error have to end after the run.
const RELAY_WAIT: Duration = Duration::from_secs(1);
/// How long the opener has to end by itself after the gate.
const OPENER_WAIT: Duration = Duration::from_millis(500);
/// How long `podman rm` has to remove the container.
const REMOVE_WAIT: Duration = Duration::from_secs(30);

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
    let words: Vec<String> = run.command[2..]
        .iter()
        .map(|word| word.to_string_lossy().into_owned())
        .collect();
    if let Some(refusal) = refusal(&words) {
        return Err(refusal);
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

/// The capabilities that reach the island from a container. The island
/// belongs to podman's user namespace, and so do a container's capabilities:
/// `NET_ADMIN` changes the island's table, `NET_RAW` forges a source, and
/// `SYS_ADMIN` enters a namespace.
const CAPABILITIES: [&str; 4] = ["NET_ADMIN", "NET_RAW", "SYS_ADMIN", "ALL"];

/// The value of `option` at place `at` of the command, in both spellings
/// that podman takes: `--option=VALUE`, and `--option VALUE`.
fn value<'a>(words: &'a [String], at: usize, option: &str) -> Option<&'a str> {
    let word = &words[at];
    if word == option {
        return Some(words.get(at + 1).map_or("", String::as_str));
    }
    word.strip_prefix(option)?.strip_prefix('=')
}

/// True when a word of short options holds `d`. Of the short options of
/// `podman run`, `i`, `t`, `P` and `q` take no value, and a word may join
/// them. After each other letter, the rest of the word is a value.
fn detaches(word: &str) -> bool {
    let Some(letters) = word.strip_prefix('-') else {
        return false;
    };
    for letter in letters.chars() {
        match letter {
            'd' => return true,
            'i' | 't' | 'P' | 'q' => {}
            _ => return false,
        }
    }
    false
}

/// Why `rasta` refuses the command, when it does. The words are those after
/// `podman run`.
///
/// `rasta` cannot tell the value of an option from the image, so it cannot
/// tell where podman's options end. It reads each word as an option of
/// podman: a word of the task's own command that reads as a refused option is
/// refused too.
fn refusal(words: &[String]) -> Option<String> {
    for (at, word) in words.iter().enumerate() {
        let is = |option: &str| value(words, at, option).is_some();
        // The option as the caller wrote it, with its value.
        let shown = |option: &str| match value(words, at, option) {
            Some(value) if word == option && !value.is_empty() => format!("{word} {value}"),
            _ => word.clone(),
        };
        // The island is the container's network. A second statement of a
        // network could replace it.
        for option in ["--network", "--net"] {
            if is(option) {
                return Some(format!("the command names a network: \"{word}\""));
            }
        }
        if is("--privileged") {
            return Some(format!(
                "the command gives the container each capability over the island: \"{word}\""
            ));
        }
        if let Some(list) = value(words, at, "--cap-add") {
            for capability in list.split(',') {
                let upper = capability.trim().to_ascii_uppercase();
                let name = upper.strip_prefix("CAP_").unwrap_or(&upper);
                if CAPABILITIES.contains(&name) {
                    return Some(format!(
                        "the command adds the capability {name}, which reaches the island: \"{}\"",
                        shown("--cap-add")
                    ));
                }
            }
        }
        // A container that outlives `rasta` has no supervisor, and a later
        // start of it would join a network that `rasta` no longer holds.
        if detaches(word) || is("--detach") {
            return Some(format!(
                "the command detaches the container, which would outlive rasta: \"{word}\". A word of the task's own command counts too: write it inside sh -c"
            ));
        }
        for option in ["--restart", "--pod", "--pod-id-file"] {
            if is(option) {
                return Some(format!(
                    "the container would outlive rasta: \"{}\"",
                    shown(option)
                ));
            }
        }
        if matches!(value(words, at, "--rm"), Some(keep) if word != "--rm" && keep != "true") {
            return Some(format!("the container would outlive rasta: \"{word}\""));
        }
        if value(words, at, "--pid") == Some("host") {
            return Some(format!(
                "the command shows the container each process of the host: \"{}\"",
                shown("--pid")
            ));
        }
        // The island belongs to podman's user namespace, and the container's
        // root holds no capability there. Another user namespace for the
        // container changes who owns what.
        if matches!(value(words, at, "--userns"), Some(kind) if !kind.is_empty() && kind != "host")
        {
            return Some(format!(
                "the command changes the user namespace of the container: \"{}\"",
                shown("--userns")
            ));
        }
        for option in ["--uidmap", "--gidmap", "--subuidname", "--subgidname"] {
            if is(option) {
                return Some(format!(
                    "the command changes the user namespace of the container: \"{}\"",
                    shown(option)
                ));
            }
        }
        if is("--cidfile") {
            return Some(format!(
                "rasta keeps the file of the container's id, and removes the container by it: \"{}\"",
                shown("--cidfile")
            ));
        }
    }
    None
}

/// The arguments of podman: the island as the network, the gate as the
/// nameserver, and the name of the address that stands for the host. The
/// container is removed at its end, it writes its id where `rasta` reads it,
/// and it lacks each capability that reaches the island, also where the
/// host's configuration gives one to each container.
fn podman_args(island: &Path, cidfile: &Path, command: &[OsString]) -> Vec<OsString> {
    let mut network = OsString::from("--network=ns:");
    network.push(island);
    let mut id = OsString::from("--cidfile=");
    id.push(cidfile);
    let mut args: Vec<OsString> = vec![
        "run".into(),
        network,
        format!("--dns={HOST_V4}").into(),
        "--dns-search=.".into(),
        format!("--add-host={HOST_NAME}:{HOST_V4}").into(),
        "--rm".into(),
        id,
        "--cap-drop=NET_ADMIN,NET_RAW,SYS_ADMIN".into(),
    ];
    args.extend(command[2..].iter().cloned());
    args
}

/// The directory of the files of rasta's own. It is the caller's alone.
fn runtime_dir() -> Result<PathBuf, String> {
    let base = std::env::var_os("XDG_RUNTIME_DIR")
        .map(PathBuf::from)
        .filter(|path| path.is_absolute())
        .ok_or("XDG_RUNTIME_DIR names no directory, and rasta keeps the island's file there")?;
    let dir = base.join("rasta");
    std::fs::DirBuilder::new()
        .recursive(true)
        .mode(0o700)
        .create(&dir)
        .map_err(|e| format!("{}: {e}", dir.display()))?;
    Ok(dir)
}

/// The two files of one run: the file that the island is bound to, and the
/// file where podman writes the container's id.
///
/// Podman stores the path of the container's network. A path below `/proc`
/// names a process number, which the kernel gives to another process later.
/// The island's file is rasta's own, and it is gone when the run ends.
struct Files {
    island: PathBuf,
    cidfile: PathBuf,
    bound: bool,
}

impl Files {
    fn new(dir: &Path) -> Files {
        let pid = std::process::id();
        Files {
            island: dir.join(format!("island-{pid}")),
            cidfile: dir.join(format!("container-{pid}")),
            bound: false,
        }
    }

    /// Binds the network namespace of the gate to the island's file.
    fn bind(&mut self, gate: u32) -> io::Result<()> {
        // A run that the kernel killed left its files, and this run has its number.
        let _ = sys::unbind(&self.island);
        let _ = std::fs::remove_file(&self.island);
        let _ = std::fs::remove_file(&self.cidfile);
        std::fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .mode(0o600)
            .open(&self.island)?;
        sys::bind(Path::new(&format!("/proc/{gate}/ns/net")), &self.island)?;
        self.bound = true;
        Ok(())
    }
}

impl Drop for Files {
    fn drop(&mut self) {
        if self.bound {
            let _ = sys::unbind(&self.island);
        }
        let _ = std::fs::remove_file(&self.island);
        let _ = std::fs::remove_file(&self.cidfile);
    }
}

/// The id that podman wrote for the container, when it has written one.
fn container_id(cidfile: &Path) -> Option<String> {
    let text = std::fs::read_to_string(cidfile).ok()?;
    let id = text.trim();
    let whole = !id.is_empty() && id.len() <= 64 && id.bytes().all(|b| b.is_ascii_hexdigit());
    whole.then(|| id.to_string())
}

/// Removes the container itself, running or not. The podman client is not
/// the container: a container whose client is gone runs on. `--time 0` ends
/// a first process that ignores `SIGTERM`.
fn remove_container(podman: &OsStr, cidfile: &Path) {
    let Some(id) = container_id(cidfile) else {
        return;
    };
    let mut removal = Command::new(podman);
    removal
        .args(["rm", "--force", "--ignore", "--time", "0"])
        .arg(&id)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null());
    sys::no_signal_held(&mut removal);
    let removal = removal.spawn();
    let removed = removal.and_then(|mut child| {
        let deadline = Instant::now() + REMOVE_WAIT;
        loop {
            if let Some(status) = child.try_wait()? {
                return Ok(status.success());
            }
            if Instant::now() >= deadline {
                let _ = child.kill();
                let _ = child.wait();
                return Ok(false);
            }
            thread::sleep(Duration::from_millis(20));
        }
    });
    if !matches!(removed, Ok(true)) {
        eprintln!("rasta: podman does not remove the container {id}");
    }
}

/// What `rasta` writes to its own standard error for the container and for
/// the opener, when no file takes the facts.
///
/// The container never holds the descriptor of the facts: podman's standard
/// error is a pipe of its own, and so is the opener's descriptor for facts.
/// `rasta` copies both to its standard error, and keeps one rule: a line that
/// starts with `{` is a fact of the opener. A line of the container that
/// starts so gets one space before it, and a fact starts a new line when the
/// container's last line has no end yet. So a task writes no false fact, and
/// hides no true one.
struct Errors<W: io::Write> {
    to: W,
    /// True when the last byte of the container was no end of a line.
    mid_line: bool,
}

impl<W: io::Write> Errors<W> {
    /// Copies bytes of the container's standard error.
    fn container(&mut self, bytes: &[u8]) {
        let mut out = Vec::with_capacity(bytes.len() + 8);
        for byte in bytes {
            if !self.mid_line && *byte == b'{' {
                out.push(b' ');
            }
            out.push(*byte);
            self.mid_line = *byte != b'\n';
        }
        // A reader that is gone ends neither the container nor the copy.
        let _ = self.to.write_all(&out);
    }

    /// Copies whole lines of facts.
    fn facts(&mut self, lines: &[u8]) {
        if lines.is_empty() {
            return;
        }
        let mut out = Vec::with_capacity(lines.len() + 1);
        if self.mid_line {
            out.push(b'\n');
        }
        out.extend_from_slice(lines);
        self.mid_line = false;
        let _ = self.to.write_all(&out);
    }
}

/// The two threads that copy to the standard error of `rasta`.
struct Relay {
    errors: Arc<Mutex<Errors<std::fs::File>>>,
    done: Sender<()>,
    finished: Receiver<()>,
    threads: usize,
}

impl Relay {
    fn new() -> io::Result<Relay> {
        let to = std::fs::File::from(io::stderr().as_fd().try_clone_to_owned()?);
        let (done, finished) = mpsc::channel();
        Ok(Relay {
            errors: Arc::new(Mutex::new(Errors {
                to,
                mid_line: false,
            })),
            done,
            finished,
            threads: 0,
        })
    }

    /// Copies from `reader` until its end. With `facts`, it copies whole
    /// lines alone: the opener writes each fact with one call, and a read may
    /// still end inside a later one.
    fn copy(&mut self, mut reader: impl Read + Send + 'static, facts: bool) {
        let (errors, done) = (Arc::clone(&self.errors), self.done.clone());
        self.threads += 1;
        thread::spawn(move || {
            let mut buf = vec![0u8; 64 * 1024];
            let mut held = 0;
            loop {
                let len = match reader.read(&mut buf[held..]) {
                    Ok(0) => break,
                    Ok(len) => len,
                    Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
                    Err(_) => break,
                };
                let filled = held + len;
                let mut errors = errors
                    .lock()
                    .unwrap_or_else(|poisoned| poisoned.into_inner());
                if !facts {
                    errors.container(&buf[..filled]);
                    continue;
                }
                // No fact is as long as the buffer. Bytes that fill it with
                // no end of a line are no fact, and are dropped.
                let whole = match buf[..filled].iter().rposition(|byte| *byte == b'\n') {
                    Some(end) => end + 1,
                    None if filled == buf.len() => filled,
                    None => 0,
                };
                if buf[..whole].ends_with(b"\n") {
                    errors.facts(&buf[..whole]);
                }
                buf.copy_within(whole..filled, 0);
                held = filled - whole;
            }
            let _ = done.send(());
        });
    }

    /// Waits until both copies have ended, for `limit` at most. A process
    /// that podman left behind may hold the container's standard error open.
    fn finish(self, limit: Duration) {
        let deadline = Instant::now() + limit;
        for _ in 0..self.threads {
            let left = deadline.saturating_duration_since(Instant::now());
            if self.finished.recv_timeout(left).is_err() {
                return;
            }
        }
    }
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
    /// The process has ended, and nothing has waited for it yet.
    Gone(usize),
    /// A signal that asks `rasta` to end.
    Signal(i32),
    /// The process that started `rasta` is gone.
    Orphan,
}

/// The processes that run. A process is here from its start until its one
/// `wait`. In between, the kernel keeps its number for it, so a signal by
/// that number reaches this process or none.
struct Running {
    children: [Option<Child>; 5],
    events: Sender<Event>,
    inbox: Receiver<Event>,
}

fn failed(status: Option<ExitStatus>) -> bool {
    !status.is_some_and(|status| status.success())
}

impl Running {
    fn new() -> Running {
        let (events, inbox) = mpsc::channel();
        Running {
            children: [None, None, None, None, None],
            events,
            inbox,
        }
    }

    /// Watches one child from a thread of its own. The thread sees the end
    /// and leaves the status: `reap` takes it.
    fn watch(&mut self, who: usize, child: Child) {
        let pid = child.id();
        self.children[who] = Some(child);
        let events = self.events.clone();
        thread::spawn(move || {
            sys::wait_exit(pid);
            let _ = events.send(Event::Gone(who));
        });
    }

    /// Waits for a process that has ended, and forgets it. `None` says that
    /// no such process is left.
    fn reap(&mut self, who: usize) -> Option<Option<ExitStatus>> {
        let mut child = self.children[who].take()?;
        Some(child.wait().ok())
    }

    fn signal(&self, who: usize, signal: i32) {
        if let Some(child) = &self.children[who] {
            sys::kill(child.id(), signal);
        }
    }

    /// Ends each process of rasta. The gate ends first: the opener then ends
    /// by itself, after its last fact, which counts the refusals that its
    /// rate left out.
    fn end_processes(&mut self) {
        self.signal(GATE, sys::SIGKILL);
        self.reap(GATE);
        self.wait_gone(OPENER, OPENER_WAIT);
        for who in OURS {
            self.signal(who, sys::SIGKILL);
            self.reap(who);
        }
    }

    /// Names the process to blame for an end. When one process fails, its
    /// peers end in good order a moment later, or a moment before: the one
    /// that failed is the cause.
    fn first_failure(&mut self, who: usize, status: Option<ExitStatus>) -> usize {
        if failed(status) {
            return who;
        }
        let deadline = Instant::now() + Duration::from_millis(300);
        while let Ok(event) = self
            .inbox
            .recv_timeout(deadline.saturating_duration_since(Instant::now()))
        {
            if let Event::Gone(other) = event {
                if self.reap(other).is_some_and(failed) {
                    return other;
                }
            }
        }
        who
    }

    /// Waits until the process has ended, for `limit` at most. A second
    /// signal ends the wait.
    fn wait_gone(&mut self, who: usize, limit: Duration) {
        let deadline = Instant::now() + limit;
        while self.children[who].is_some() {
            match self
                .inbox
                .recv_timeout(deadline.saturating_duration_since(Instant::now()))
            {
                Ok(Event::Gone(other)) => {
                    self.reap(other);
                }
                Ok(Event::Ready(_)) => {}
                Ok(Event::Signal(_) | Event::Orphan) | Err(_) => return,
            }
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

/// Starts the four processes of rasta, and waits until each has reported.
/// With no file for the facts, `relay` copies them to standard error.
fn start(run: &Run, running: &mut Running, relay: Option<&mut Relay>) -> Result<(), String> {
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
    let os = |e: io::Error| e.to_string();
    let facts: OwnedFd = match (&run.facts, relay) {
        (Some(path), _) => std::fs::OpenOptions::new()
            .create(true)
            .append(true)
            .open(path)
            .map_err(|e| format!("{}: {e}", path.display()))?
            .into(),
        (None, Some(relay)) => {
            let (reader, writer) = io::pipe().map_err(os)?;
            relay.copy(reader, true);
            writer.into()
        }
        // With no file and no copy, the facts go nowhere.
        (None, None) => std::fs::File::open("/dev/null").map_err(os)?.into(),
    };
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

    // This thread starts each process, and lives as long as each: a process
    // asks the kernel to kill it when the thread that made it ends.
    let started = (|| -> io::Result<()> {
        running.watch(
            RESOLVER,
            process(
                "resolver",
                run.confine,
                &[],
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
                &[std::slice::from_ref(&set), &servers].concat(),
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
    started.map_err(|error| format!("a process does not start: {error}"))?;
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
        match running
            .inbox
            .recv_timeout(deadline.saturating_duration_since(Instant::now()))
        {
            Ok(Event::Ready(who)) => ready[who] = true,
            Ok(Event::Gone(who)) => {
                let Some(status) = running.reap(who) else {
                    continue;
                };
                let who = running.first_failure(who, status);
                return Err(format!("{} ends before the start is whole", WHO[who]));
            }
            Ok(Event::Signal(signal)) => {
                return Err(format!("signal {signal} ends the start"));
            }
            Ok(Event::Orphan) => {
                return Err("the process that started rasta is gone".to_string());
            }
            Err(_) => return Err("a process does not report in time".to_string()),
        }
    }
    Ok(())
}

/// Runs podman until the container ends, or until `rasta` must end it: when
/// a process of rasta ends, when a signal asks, or when the caller is gone.
/// In each case the container is gone when this returns. `grace` is the time
/// that the container has after `SIGTERM`.
fn tend(
    running: &mut Running,
    command: &[OsString],
    files: &Files,
    grace: Duration,
    relay: Option<&mut Relay>,
) -> i32 {
    let mut podman = Command::new(&command[0]);
    podman.args(podman_args(&files.island, &files.cidfile, command));
    // `rasta` holds its signals back, and podman must take them.
    sys::no_signal_held(&mut podman);
    // The facts go to the standard error of `rasta`, so the container gets
    // a pipe in its place.
    if relay.is_some() {
        podman.stderr(Stdio::piped());
    }
    match podman.spawn() {
        Ok(mut child) => {
            if let (Some(relay), Some(stderr)) = (relay, child.stderr.take()) {
                relay.copy(stderr, false);
            }
            running.watch(PODMAN, child)
        }
        Err(error) => {
            eprintln!("rasta: podman does not start: {error}");
            return FAILED;
        }
    }
    let (code, ended) = loop {
        match running.inbox.recv() {
            Ok(Event::Gone(who)) => {
                let Some(status) = running.reap(who) else {
                    continue;
                };
                if who == PODMAN {
                    break (status_code(status), true);
                }
                let who = running.first_failure(who, status);
                if who != PODMAN {
                    // The task has no network now.
                    eprintln!("rasta: {} ends; the container ends with it", WHO[who]);
                }
                break (FAILED, false);
            }
            Ok(Event::Signal(signal)) => {
                eprintln!("rasta: signal {signal}; the container ends");
                break (128 + signal, false);
            }
            Ok(Event::Orphan) => {
                eprintln!("rasta: the process that started rasta is gone; the container ends");
                break (FAILED, false);
            }
            Ok(Event::Ready(_)) => {}
            Err(_) => break (FAILED, false),
        }
    };
    if !ended {
        // Podman passes the signal to the container's first process.
        running.signal(PODMAN, sys::SIGTERM);
        running.wait_gone(PODMAN, grace);
    }
    // The client may be gone while the container runs on: after a detach by
    // its keys, or after a kill of the client. The container is removed by
    // its id in each case.
    remove_container(&command[0], &files.cidfile);
    running.signal(PODMAN, sys::SIGKILL);
    running.reap(PODMAN);
    code
}

/// The signals that end a run in good order.
const END_SIGNALS: [i32; 2] = [sys::SIGTERM, sys::SIGINT];

/// Runs the processes of rasta and podman. It gives the exit status of the whole.
fn supervise(run: &Run) -> Result<i32, String> {
    let mut files = Files::new(&runtime_dir()?);
    let mut running = Running::new();
    // This thread holds the signals back before it makes any other, so one
    // thread alone takes them. Each child starts with no signal held back.
    sys::block_signals(&END_SIGNALS).map_err(|e| format!("the signals: {e}"))?;
    let events = running.events.clone();
    thread::spawn(move || {
        while let Ok(signal) = sys::wait_signal(&END_SIGNALS) {
            if events.send(Event::Signal(signal)).is_err() {
                return;
            }
        }
    });
    // Under `podman unshare`, the parent is podman's own process, and it
    // passes no signal on. Its end is the end of the caller's hold on this run.
    if std::env::var_os(UNSHARED).is_some() {
        let (events, parent) = (running.events.clone(), sys::parent());
        thread::spawn(move || {
            while sys::parent() == parent {
                thread::sleep(Duration::from_millis(250));
            }
            let _ = events.send(Event::Orphan);
        });
    }
    let mut relay = match run.facts {
        Some(_) => None,
        None => Some(Relay::new().map_err(|e| format!("standard error: {e}"))?),
    };
    let started = start(run, &mut running, relay.as_mut()).and_then(|()| {
        let gate = running.children[GATE].as_ref().map_or(0, Child::id);
        files
            .bind(gate)
            .map_err(|e| format!("{}: {e}", files.island.display()))
    });
    let code = started.map(|()| tend(&mut running, &run.command, &files, END_WAIT, relay.as_mut()));
    running.end_processes();
    if let Some(relay) = relay {
        relay.finish(RELAY_WAIT);
    }
    code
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
        let got = podman_args(
            Path::new("/run/user/1000/rasta/island-42"),
            Path::new("/run/user/1000/rasta/container-42"),
            &args(&["podman", "run", "--rm", "image", "sh"]),
        );
        assert_eq!(
            got,
            args(&[
                "run",
                "--network=ns:/run/user/1000/rasta/island-42",
                "--dns=10.255.255.1",
                "--dns-search=.",
                "--add-host=host.rasta.internal:10.255.255.1",
                "--rm",
                "--cidfile=/run/user/1000/rasta/container-42",
                "--cap-drop=NET_ADMIN,NET_RAW,SYS_ADMIN",
                "--rm",
                "image",
                "sh"
            ])
        );
        // The network is no path below `/proc`: a process number passes on.
        assert!(!got[1].to_string_lossy().contains("/proc/"));
    }

    /// What `rasta` says to `podman run WORDS`.
    fn refused(words: &[&str]) -> Option<String> {
        let mut all = vec!["--", "podman", "run"];
        all.extend_from_slice(words);
        let error = parse(&args(&all)).err();
        assert!(error.as_ref().is_none_or(|error| !error.contains('\n')));
        error
    }

    #[test]
    fn refuses_a_capability_over_the_island() {
        for words in [
            &["--privileged", "image"][..],
            &["--privileged=true", "image"],
            &["--cap-add=NET_ADMIN", "image"],
            &["--cap-add", "NET_ADMIN", "image"],
            &["--cap-add=net_admin", "image"],
            &["--cap-add", "net_raw", "image"],
            &["--cap-add=CAP_NET_RAW", "image"],
            &["--cap-add=cap_sys_admin", "image"],
            &["--cap-add", "Cap_Net_Admin", "image"],
            &["--cap-add=all", "image"],
            &["--cap-add", "ALL", "image"],
            &["--cap-add=CHOWN,NET_ADMIN", "image"],
            &["--cap-add", "chown,cap_net_raw,kill", "image"],
            &["--cap-add=SYS_PTRACE", "--cap-add=sys_admin", "image"],
            &["--rm", "-it", "--cap-add=NET_RAW", "image", "sh"],
        ] {
            let error = refused(words).unwrap_or_else(|| panic!("{words:?} passes"));
            assert!(
                error.contains("capability") && error.contains("the island"),
                "{words:?}: {error}"
            );
        }
        assert_eq!(
            refused(&["--cap-add", "chown,cap_net_raw", "image"]).unwrap(),
            "the command adds the capability NET_RAW, which reaches the island: \"--cap-add chown,cap_net_raw\""
        );
        // A capability that reaches no island passes, and so does a drop.
        for words in [
            &["--cap-add=CHOWN", "image"][..],
            &["--cap-add", "sys_ptrace,net_bind_service", "image"],
            &["--cap-drop=all", "image"],
            &["--cap-drop", "NET_ADMIN", "image"],
            &["--cap-add=NET_ADMINISTRATOR", "image"],
        ] {
            assert_eq!(refused(words), None, "{words:?}");
        }
    }

    #[test]
    fn refuses_a_container_that_outlives_it() {
        for words in [
            &["-d", "image"][..],
            &["--detach", "image"],
            &["--detach=true", "image"],
            &["-dit", "image"],
            &["-itd", "image"],
            &["-td", "image"],
            &["--rm", "-Pd", "image"],
            &["--restart=always", "image"],
            &["--restart", "on-failure:3", "image"],
            &["--restart", "unless-stopped", "image"],
            &["--pod", "p", "image"],
            &["--pod=new:p", "image"],
            &["--pod-id-file", "f", "image"],
            &["--rm=false", "image"],
        ] {
            let error = refused(words).unwrap_or_else(|| panic!("{words:?} passes"));
            assert!(error.contains("outlive rasta"), "{words:?}: {error}");
        }
        for words in [&["--pid=host", "image"][..], &["--pid", "host", "image"]] {
            let error = refused(words).unwrap_or_else(|| panic!("{words:?} passes"));
            assert!(error.contains("each process of the host"), "{error}");
        }
        for words in [
            &["--userns=keep-id", "image"][..],
            &["--userns", "auto", "image"],
            &["--userns=keep-id:uid=1000", "image"],
            &["--userns=ns:/proc/1/ns/user", "image"],
            &["--userns=nomap", "image"],
            &["--uidmap", "0:1:1000", "image"],
            &["--gidmap=0:1:1000", "image"],
            &["--subuidname", "u", "image"],
            &["--subgidname=u", "image"],
        ] {
            let error = refused(words).unwrap_or_else(|| panic!("{words:?} passes"));
            assert!(error.contains("user namespace"), "{words:?}: {error}");
        }
        let error = refused(&["--cidfile", "/tmp/id", "image"]).unwrap();
        assert!(error.contains("--cidfile /tmp/id"), "{error}");
        // What changes nothing of this passes. In a word of short options, the
        // letters after one that takes a value are its value.
        for words in [
            &["--rm", "image"][..],
            &["--rm=true", "image"],
            &["-it", "image"],
            &["-ti", "--name", "x", "image"],
            &["-e", "d=1", "image"],
            &["-ed=1", "image"],
            &["-w/d", "image"],
            &["-udaemon", "image"],
            &["--pid=private", "image"],
            &["--userns=host", "image"],
            &["--userns", "", "image"],
            &["--detach-keys=ctrl-x", "image"],
            &["--restart-policy-like", "image"],
            &["--podman", "image"],
            &["image", "sh", "-c", "ls -d /tmp; base64 -d </dev/null"],
        ] {
            assert_eq!(refused(words), None, "{words:?}");
        }
        // `rasta` cannot tell where podman's options end.
        assert!(refused(&["image", "ls", "-d"]).unwrap().contains("sh -c"));
    }

    /// A program named `podman` for the tests of `tend`. As `run` it writes an
    /// id where `--cidfile` says, and then does what the file `does` says. As
    /// `rm` it adds its arguments to the file `log`.
    fn fake_podman(tag: &str, does: &str) -> (PathBuf, Vec<OsString>, Files) {
        let dir =
            std::env::temp_dir().join(format!("rasta-test-{}-podman-{tag}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        let script = "#!/bin/sh\ndir=$(dirname \"$0\")\ncase \"$1\" in\nrun)\n  for arg in \"$@\"; do\n    case \"$arg\" in --cidfile=*) echo 0123456789abcdef >\"${arg#--cidfile=}\" ;; esac\n  done\n  echo \"$*\" >>\"$dir/log\"\n  . \"$dir/does\"\n  ;;\n*) echo \"$*\" >>\"$dir/log\" ;;\nesac\n";
        std::fs::write(dir.join("does"), does).unwrap();
        let podman = dir.join("podman");
        std::fs::OpenOptions::new()
            .write(true)
            .create(true)
            .truncate(true)
            .mode(0o700)
            .open(&podman)
            .and_then(|mut file| io::Write::write_all(&mut file, script.as_bytes()))
            .unwrap();
        let command = vec![podman.into_os_string(), "run".into(), "image".into()];
        let files = Files {
            island: dir.join("island"),
            cidfile: dir.join("container"),
            bound: false,
        };
        (dir, command, files)
    }

    /// Four processes that sleep, in the places of the processes of rasta.
    fn sleepers() -> Running {
        let mut running = Running::new();
        for who in OURS {
            running.watch(who, Command::new("sleep").arg("60").spawn().unwrap());
        }
        running
    }

    fn log(dir: &Path) -> String {
        std::fs::read_to_string(dir.join("log")).unwrap_or_default()
    }

    const REMOVAL: &str = "rm --force --ignore --time 0 0123456789abcdef\n";

    #[test]
    fn the_container_is_removed_by_its_id_when_podman_ends() {
        let (dir, command, files) = fake_podman("ends", "exit 7");
        let mut running = sleepers();
        assert_eq!(tend(&mut running, &command, &files, END_WAIT, None), 7);
        let log = log(&dir);
        assert!(log.starts_with("run --network=ns:"), "{log}");
        assert!(log.ends_with(REMOVAL), "{log}");
        assert!(running.children[PODMAN].is_none());
        running.end_processes();
        assert!(running.children.iter().all(Option::is_none));
        drop(files);
        assert!(!dir.join("container").exists());
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn a_container_that_ignores_sigterm_ends_when_a_process_of_rasta_ends() {
        // The client and the container's first process ignore `SIGTERM`.
        let (dir, command, files) = fake_podman("deaf", "trap '' TERM\nsleep 20");
        let mut running = sleepers();
        let mover = running.children[MOVER].as_ref().unwrap().id();
        let killer = thread::spawn(move || {
            thread::sleep(Duration::from_millis(300));
            sys::kill(mover, sys::SIGKILL);
        });
        let started = Instant::now();
        let code = tend(
            &mut running,
            &command,
            &files,
            Duration::from_millis(500),
            None,
        );
        killer.join().unwrap();
        assert_eq!(code, FAILED);
        let took = started.elapsed();
        assert!(
            took >= Duration::from_millis(800) && took < Duration::from_secs(10),
            "{took:?}"
        );
        assert!(log(&dir).ends_with(REMOVAL), "{}", log(&dir));
        // The client is killed and waited for, and so is the mover.
        assert!(running.children[PODMAN].is_none() && running.children[MOVER].is_none());
        running.end_processes();
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn a_signal_ends_the_container() {
        let (dir, command, files) = fake_podman("signal", "exec sleep 20");
        let mut running = sleepers();
        let events = running.events.clone();
        thread::spawn(move || {
            thread::sleep(Duration::from_millis(300));
            let _ = events.send(Event::Signal(sys::SIGTERM));
        });
        let started = Instant::now();
        let code = tend(&mut running, &command, &files, END_WAIT, None);
        assert_eq!(code, 128 + sys::SIGTERM);
        // The client ends at the signal, so no time of grace passes.
        assert!(started.elapsed() < Duration::from_secs(5));
        assert!(log(&dir).ends_with(REMOVAL), "{}", log(&dir));
        running.end_processes();
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn the_container_writes_no_fact_on_the_standard_error_of_rasta() {
        let mut errors = Errors {
            to: Vec::new(),
            mid_line: false,
        };
        let fact = b"{\"t\":\"2026-12-25T00:00:00.000Z\",\"ev\":\"refuse\"}\n";
        let forged = b"{\"t\":\"2026-12-25T00:00:00.000Z\",\"ev\":\"open\"}\n";
        errors.container(b"warning: x\n");
        errors.container(forged);
        errors.facts(fact);
        // A line with no end, a fact, and then a forged line in two parts.
        errors.container(b"progress 50%");
        errors.facts(fact);
        errors.container(b"\n{\"t\":");
        errors.container(b"\"x\"}\n\n{}");
        errors.facts(fact);
        errors.facts(b"");
        let text = String::from_utf8(errors.to).unwrap();
        let facts: Vec<&str> = text.lines().filter(|line| line.starts_with('{')).collect();
        assert_eq!(facts, [std::str::from_utf8(fact).unwrap().trim_end(); 3]);
        assert_eq!(
            text,
            format!(
                "warning: x\n {forged}{fact}progress 50%\n{fact}\n {{\"t\":\"x\"}}\n\n {{}}\n{fact}",
                forged = std::str::from_utf8(forged).unwrap(),
                fact = std::str::from_utf8(fact).unwrap()
            )
        );
    }

    #[test]
    fn the_copies_end_with_their_pipes() {
        let mut relay = Relay::new().unwrap();
        let (to, kept) = io::pipe().unwrap();
        // The test reads what the relay writes in place of standard error.
        relay.errors.lock().unwrap().to = std::fs::File::from(OwnedFd::from(kept));
        let (facts_reader, mut facts) = io::pipe().unwrap();
        let (container_reader, mut container) = io::pipe().unwrap();
        relay.copy(facts_reader, true);
        relay.copy(container_reader, false);
        io::Write::write_all(&mut container, b"{\"ev\":\"open\"}").unwrap();
        thread::sleep(Duration::from_millis(100));
        // Two facts in one write, and the start of a third that never ends.
        io::Write::write_all(&mut facts, b"{\"ev\":\"a\"}\n{\"ev\":\"b\"}\n{\"ev").unwrap();
        thread::sleep(Duration::from_millis(100));
        drop((facts, container));
        relay.errors.lock().unwrap().mid_line = false;
        let started = Instant::now();
        relay.finish(Duration::from_secs(10));
        assert!(started.elapsed() < Duration::from_secs(5));
        let mut text = String::new();
        let mut to = to;
        to.read_to_string(&mut text).unwrap_or_default();
        assert_eq!(text, " {\"ev\":\"open\"}\n{\"ev\":\"a\"}\n{\"ev\":\"b\"}\n");
    }

    #[test]
    fn a_signal_goes_to_no_process_that_is_waited_for() {
        let mut running = Running::new();
        running.watch(RESOLVER, Command::new("true").spawn().unwrap());
        let pid = running.children[RESOLVER].as_ref().unwrap().id();
        assert!(matches!(
            running.inbox.recv_timeout(Duration::from_secs(10)),
            Ok(Event::Gone(RESOLVER))
        ));
        // The process has ended and nothing has waited for it: the kernel
        // keeps its number, and a signal to it reaches nothing else.
        assert!(sys::may_signal(pid).is_ok());
        running.signal(RESOLVER, sys::SIGKILL);
        assert!(matches!(running.reap(RESOLVER), Some(Some(status)) if status.success()));
        // After the wait the number is free, and `Running` has forgotten it.
        assert!(sys::may_signal(pid).is_err());
        assert!(running.children[RESOLVER].is_none());
        assert!(running.reap(RESOLVER).is_none());
        running.end_processes();
    }

    #[test]
    fn the_id_of_a_container_is_hex_alone() {
        let dir = std::env::temp_dir().join(format!("rasta-test-{}-cid", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let file = dir.join("id");
        assert_eq!(container_id(&file), None);
        for (text, want) in [
            ("0123abcdef\n", Some("0123abcdef")),
            ("", None),
            ("--all", None),
            ("abc def", None),
            (&"a".repeat(65), None),
        ] {
            std::fs::write(&file, text).unwrap();
            assert_eq!(container_id(&file).as_deref(), want, "{text:?}");
        }
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn exit_statuses() {
        assert_eq!(status_code(Some(ExitStatus::from_raw(7 << 8))), 7);
        assert_eq!(status_code(Some(ExitStatus::from_raw(0))), 0);
        assert_eq!(status_code(Some(ExitStatus::from_raw(9))), 137);
        assert_eq!(status_code(None), FAILED);
    }
}
