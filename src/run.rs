//! `rasta run`: one container in an island.

#![forbid(unsafe_code)]

use crate::allow::Set;
use crate::claim::{self, Claims};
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
use std::thread;
use std::time::{Duration, Instant};

/// Writes one line to standard error. A closed terminal takes no line, and
/// the end of a run goes on without it: `eprintln` would panic there.
macro_rules! say {
    ($($words:tt)*) => {{
        let _ = io::Write::write_fmt(
            &mut io::stderr(),
            format_args!("{}\n", format_args!($($words)*)),
        );
    }};
}

/// The exit status for a text or a command that `rasta` refuses.
pub const USAGE: i32 = 2;
/// The exit status when the start fails, or a process of rasta ends before podman.
pub const FAILED: i32 = 3;

/// How long the processes have to report.
const START_WAIT: Duration = Duration::from_secs(10);
/// The seconds that `podman rm` gives the container's first process after
/// its signal to stop. A first process that ignores the signal lives this
/// long after `rasta` begins to end.
const STOP_SECONDS: &str = "2";
/// How long the podman client has to end by itself once its container is
/// gone. A client that ends by itself restores the caller's terminal.
const CLIENT_WAIT: Duration = Duration::from_secs(1);
/// How often the outer `rasta` looks for the number of the inner one while
/// a signal waits for it, and how long before the signal goes to
/// `podman unshare` instead.
const INNER_LOOK: Duration = Duration::from_millis(50);
const INNER_WAIT: Duration = Duration::from_secs(2);
/// How long the inner `rasta` has to end by itself once `podman unshare` is
/// gone. A signal to the whole process group can end that one first.
const INNER_END: Duration = Duration::from_secs(3);
/// How long the opener has to end by itself after the gate.
const OPENER_WAIT: Duration = Duration::from_millis(500);
/// How long the outer `rasta` waits for the id of a container whose podman
/// client lives after the inner one is gone.
const ID_WAIT: Duration = Duration::from_secs(10);
/// How long `podman rm` has to remove the container.
const REMOVE_WAIT: Duration = Duration::from_secs(30);

/// The first word of a process's command line: whether it confines itself.
pub const CONFINE: &str = "confine";
pub const NO_CONFINE: &str = "no-confine";

/// The variable that marks the second execution, under `podman unshare`. Its
/// value is the process number of the first execution.
const UNSHARED: &str = "RASTA_UNSHARED";

/// The process number of the outer `rasta`, in the inner one.
fn outer() -> Option<u32> {
    std::env::var(UNSHARED).ok()?.parse().ok()
}

/// The file in which the inner `rasta` writes its process number for the
/// outer one, whose number is `outer`.
fn inner_file(dir: &Path, outer: u32) -> PathBuf {
    dir.join(format!("run-{outer}"))
}

/// The parent and the start time of a process, from the text of its
/// `/proc/PID/stat`. The name of the program stands in brackets and may
/// hold any byte, so the fields count from the last bracket.
fn parent_and_start(stat: &str) -> Option<(u32, u64)> {
    let fields: Vec<&str> = stat.rsplit_once(')')?.1.split_whitespace().collect();
    Some((fields.get(1)?.parse().ok()?, fields.get(19)?.parse().ok()?))
}

fn stat_of(pid: u32) -> Option<(u32, u64)> {
    parent_and_start(&std::fs::read_to_string(format!("/proc/{pid}/stat")).ok()?)
}

/// The start time of a process that runs. A process that has ended is not
/// one, also while its parent has not waited for it.
fn runs_since(pid: u32) -> Option<u64> {
    let stat = std::fs::read_to_string(format!("/proc/{pid}/stat")).ok()?;
    let state = stat.rsplit_once(')')?.1.trim_start();
    match state.starts_with(['Z', 'X']) {
        true => None,
        false => Some(parent_and_start(&stat)?.1),
    }
}

/// The process number that `file` holds.
fn number_in(file: &Path) -> Option<u32> {
    std::fs::read_to_string(file).ok()?.trim().parse().ok()
}

/// The process number in `file`, when that process descends from this one.
/// A number that the kernel gave to another process since is no such number.
fn inner_of(file: &Path) -> Option<u32> {
    let inner = number_in(file)?;
    let (own, mut at) = (std::process::id(), inner);
    // `podman unshare` stands between the two, as one process or as two.
    for _ in 0..16 {
        at = stat_of(at)?.0;
        if at == own {
            return Some(inner);
        }
    }
    None
}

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
                // One option holds a set, and several options add up.
                run.set.extend(text).map_err(|e| e.to_string())?;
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
    Ok(run)
}

/// The capabilities that reach the island from a container. The island
/// belongs to podman's user namespace, and so do a container's capabilities:
/// `NET_ADMIN` changes the island's table, `NET_RAW` forges a source, and
/// `SYS_ADMIN` enters a namespace.
const CAPABILITIES: [&str; 4] = ["NET_ADMIN", "NET_RAW", "SYS_ADMIN", "ALL"];

/// The capabilities that `--cap-add` may name: those of podman's default
/// set. A container has them unless the host's configuration drops them, so
/// they give a task nothing that a plain `podman run` lacks.
const MAY_ADD: [&str; 11] = [
    "CHOWN",
    "DAC_OVERRIDE",
    "FOWNER",
    "FSETID",
    "KILL",
    "NET_BIND_SERVICE",
    "SETFCAP",
    "SETGID",
    "SETPCAP",
    "SETUID",
    "SYS_CHROOT",
];

/// The most open descriptors that a task gets, whatever the host permits.
const TASK_NOFILE: u64 = 65_536;

/// The limit of open descriptors that a task gets, soft and hard, where
/// `hard` is the hard limit of `rasta` itself.
///
/// The kernel counts the descriptors that wait in unix sockets for each
/// user, and refuses a pass when the count is above the sender's own limit.
/// A task holds descriptors in flight up to its limit, and each process of
/// rasta has the uid of the task. With a quarter of their limit, one task
/// stops no pass of rasta, and neither do three.
fn task_nofile(hard: u64) -> u64 {
    TASK_NOFILE.min(hard / 4)
}

/// True when this text of a `uid_map` is the identity map of the whole
/// range: the process is in the first user namespace of the host.
fn whole_range(map: &str) -> bool {
    let mut lines = map.lines();
    let fields: Vec<&str> = lines.next().unwrap_or("").split_whitespace().collect();
    fields == ["0", "0", "4294967295"] && lines.next().is_none()
}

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
    // A task with no seccomp filter opens a socket beside the island.
    if let Some(refusal) = crate::profile::refusal(words) {
        return Some(refusal);
    }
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
            let names: Vec<String> = list
                .split(',')
                .map(|capability| {
                    let upper = capability.trim().to_ascii_uppercase();
                    upper.strip_prefix("CAP_").unwrap_or(&upper).to_string()
                })
                .collect();
            if let Some(name) = names
                .iter()
                .find(|name| CAPABILITIES.contains(&name.as_str()))
            {
                return Some(format!(
                    "the command adds the capability {name}, which reaches the island: \"{}\"",
                    shown("--cap-add")
                ));
            }
            // `rasta` knows what each capability of its list gives a task,
            // and of no other: `SYS_PTRACE` reads the processes of rasta
            // where the pid namespace shows them.
            if let Some(name) = names.iter().find(|name| !MAY_ADD.contains(&name.as_str())) {
                return Some(format!(
                    "the command adds the capability \"{name}\", and rasta permits these alone: {}: \"{}\"",
                    MAY_ADD.join(", "),
                    shown("--cap-add")
                ));
            }
        }
        // The task's limit is rasta's own choice: see `task_nofile`.
        if matches!(value(words, at, "--ulimit"), Some(limit) if {
            let limit = limit.to_ascii_lowercase();
            limit == "host" || limit.starts_with("nofile")
        }) {
            return Some(format!(
                "rasta sets the limit of open descriptors of the container: \"{}\"",
                shown("--ulimit")
            ));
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
        // In the pid namespace of the host or of another container, the
        // container's root sees processes of the host's user, has their
        // uid, and signals them.
        if matches!(value(words, at, "--pid"), Some(kind) if kind != "private") {
            return Some(format!(
                "the command gives the container a pid namespace that is not its own: \"{}\"",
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
/// host's configuration gives one to each container. It has a pid namespace
/// of its own, also where the host's configuration says otherwise, and
/// `nofile` as its limit of open descriptors.
fn podman_args(island: &Path, cidfile: &Path, nofile: u64, command: &[OsString]) -> Vec<OsString> {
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
        "--pid=private".into(),
        format!("--ulimit=nofile={nofile}:{nofile}").into(),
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
    /// The file with the number of this process, for the outer `rasta`.
    inner: Option<PathBuf>,
}

impl Files {
    /// The files of the run whose inner `rasta` has the number `pid`.
    fn of(dir: &Path, pid: u32) -> Files {
        Files {
            island: dir.join(format!("island-{pid}")),
            cidfile: dir.join(format!("container-{pid}")),
            bound: false,
            inner: None,
        }
    }

    /// Writes the number of this process where the outer `rasta` reads it.
    fn name_inner(&mut self, dir: &Path, outer: u32) -> io::Result<()> {
        let file = inner_file(dir, outer);
        std::fs::write(&file, format!("{}\n", std::process::id()))?;
        self.inner = Some(file);
        Ok(())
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
        if let Some(inner) = &self.inner {
            let _ = std::fs::remove_file(inner);
        }
    }
}

/// The id that podman wrote for the container, when it has written one.
fn container_id(cidfile: &Path) -> Option<String> {
    let text = std::fs::read_to_string(cidfile).ok()?;
    let id = text.trim();
    let whole = !id.is_empty() && id.len() <= 64 && id.bytes().all(|b| b.is_ascii_hexdigit());
    whole.then(|| id.to_string())
}

/// Removes the container itself, running or not, and gives its id when it is
/// gone. The podman client is not the container: a container whose client is
/// gone runs on. Podman signals the first process to stop, and kills it
/// after `STOP_SECONDS` when it ignores the signal.
fn remove_container(podman: &OsStr, cidfile: &Path) -> Option<String> {
    let id = container_id(cidfile)?;
    let mut removal = Command::new(podman);
    removal
        .args(["rm", "--force", "--ignore", "--time", STOP_SECONDS])
        .arg(&id)
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        // A terminal signals each process of its foreground group, such as
        // at a second Ctrl-\. In a group of its own, the removal ends its work.
        .process_group(0);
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
        say!("rasta: podman does not remove the container {id}");
        return None;
    }
    Some(id)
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
/// The name of each process, as its command line and its lines have it.
const NAMES: [&str; 5] = ["resolver", "mover", "opener", "gate", "podman"];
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
    /// The threads that copy the standard error of the processes of rasta.
    relays: Vec<thread::JoinHandle<()>>,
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
            relays: Vec::new(),
        }
    }

    /// Watches one child from a thread of its own. The thread sees the end
    /// and leaves the status: `reap` takes it.
    fn watch(&mut self, who: usize, mut child: Child) {
        let pid = child.id();
        // A process of rasta has a pipe as standard error, and podman has
        // the caller's own.
        if let Some(said) = child.stderr.take() {
            let copy = thread::Builder::new().spawn(move || relay(NAMES[who], said, io::stderr()));
            // With no thread, the pipe closed, and the process writes to nothing.
            self.relays.extend(copy.ok());
        }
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
        // Each process is gone, and so is each writer of each pipe: the
        // copies end with the last words of each.
        for copy in self.relays.drain(..) {
            let _ = copy.join();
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
    /// signal changes nothing: the end is under way, and each wait of it
    /// has a bound.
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
                Ok(Event::Ready(_) | Event::Signal(_) | Event::Orphan) => {}
                Err(_) => return,
            }
        }
    }
}

/// Starts one process with its descriptors. The numbers follow `args` on its
/// command line, after the word that says whether it confines itself.
fn process(name: &str, confine: bool, args: &[String], fds: &[&OwnedFd]) -> io::Result<Child> {
    process_of(&std::env::current_exe()?, name, confine, args, fds)
}

/// Starts `program` as one process of rasta.
fn process_of(
    program: &Path,
    name: &str,
    confine: bool,
    args: &[String],
    fds: &[&OwnedFd],
) -> io::Result<Child> {
    let borrowed: Vec<_> = fds.iter().map(|fd| fd.as_fd()).collect();
    let pass = Pass::new(&borrowed)?;
    let mut command = Command::new(program);
    // A process of rasta reads no standard input and writes no standard
    // output. Its standard error is a pipe to `rasta`, for its last words:
    // the caller's own standard error is often a terminal, and a captured
    // process would read it and write to it.
    command
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::piped())
        .arg(name)
        .arg(if confine { CONFINE } else { NO_CONFINE })
        .args(args)
        .args(pass.numbers().iter().map(|n| n.to_string()));
    // The caller's environment holds its secrets, and no process of rasta
    // reads a variable. The gate alone runs programs, `ip` and `nft`, and
    // gets the path to them.
    command.env_clear();
    if name == "gate" {
        if let Some(path) = std::env::var_os("PATH") {
            command.env("PATH", path);
        }
    }
    #[cfg(feature = "misbehave")]
    {
        // The build that misbehaves keeps the variables that steer it.
        command.envs(
            std::env::vars_os()
                .filter(|(key, _)| key.to_string_lossy().starts_with(crate::misbehave::WHO)),
        );
        if std::env::var(crate::misbehave::WHO).is_ok_and(|who| who == name) {
            return misbehaving(command, pass);
        }
    }
    pass.spawn(&mut command)
}

/// Starts the process that misbehaves. With a file for its lines, it gets
/// one more descriptor. Without, its lines go to its standard error.
#[cfg(feature = "misbehave")]
fn misbehaving(mut command: Command, pass: Pass) -> io::Result<Child> {
    use crate::misbehave::{FD, OUT};
    let Some(path) = std::env::var_os(OUT) else {
        return pass.spawn(&mut command);
    };
    let out: OwnedFd = std::fs::OpenOptions::new()
        .create(true)
        .append(true)
        .open(path)?
        .into();
    let extra = Pass::new(&[out.as_fd()])?;
    command.env(FD, extra.numbers()[0].to_string());
    pass.spawn_with(extra, &mut command)
}

/// The most bytes of one line, and the most lines, that `rasta` copies from
/// the standard error of one of its processes.
const LINE_MOST: usize = 512;
const LINES_MOST: usize = 100;

/// Copies the standard error of the process `name` to `to`, line by line,
/// until the process closes it. Each line starts with `rasta NAME: `: the
/// copy writes that before a line that lacks it. So no line of a process
/// starts as a fact does.
/// A byte that is no printable ASCII is written as `\xNN`: a terminal acts
/// on no byte of a process. The copy reads on beyond its bounds, so a
/// process never waits for it, and its last line counts what it left out.
fn relay(name: &str, mut from: impl Read, mut to: impl io::Write) {
    let mut lines = 0usize;
    let mut left_out = 0u64;
    // The start of the line that is being read, and the bytes of it beyond the bound.
    let mut line: Vec<u8> = Vec::with_capacity(LINE_MOST);
    let mut beyond = 0u64;
    let mut end_line = |line: &mut Vec<u8>, beyond: &mut u64| {
        if line.is_empty() && *beyond == 0 {
            return;
        }
        if lines == LINES_MOST {
            left_out += 1;
        } else {
            lines += 1;
            let named = format!("rasta {name}: ");
            let mut text = match line.starts_with(named.as_bytes()) {
                true => String::new(),
                false => named,
            };
            for byte in line.iter() {
                match byte {
                    b' '..=b'~' => text.push(*byte as char),
                    _ => text.push_str(&format!("\\x{byte:02x}")),
                }
            }
            if *beyond > 0 {
                text.push_str(&format!(" ({beyond} bytes more are left out)"));
            }
            text.push('\n');
            let _ = to.write_all(text.as_bytes());
        }
        line.clear();
        *beyond = 0;
    };
    let mut buf = [0u8; 4096];
    loop {
        let len = match from.read(&mut buf) {
            Ok(0) => break,
            Ok(len) => len,
            Err(error) if error.kind() == io::ErrorKind::Interrupted => continue,
            Err(_) => break,
        };
        for byte in &buf[..len] {
            if *byte == b'\n' {
                end_line(&mut line, &mut beyond);
            } else if line.len() < LINE_MOST {
                line.push(*byte);
            } else {
                beyond += 1;
            }
        }
    }
    end_line(&mut line, &mut beyond);
    if left_out > 0 {
        let text = format!("rasta {name}: {left_out} lines more are left out\n");
        let _ = to.write_all(text.as_bytes());
    }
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

/// The descriptor on which the opener writes the facts: the file of
/// `--facts`, open for append. With no file, the facts go nowhere: the
/// standard error of `rasta` is the container's, and a task writes there.
fn facts_to(file: Option<&Path>) -> Result<OwnedFd, String> {
    match file {
        Some(path) => std::fs::OpenOptions::new()
            .create(true)
            .append(true)
            .open(path)
            .map(OwnedFd::from)
            .map_err(|e| format!("{}: {e}", path.display())),
        None => std::fs::OpenOptions::new()
            .write(true)
            .open("/dev/null")
            .map(OwnedFd::from)
            .map_err(|e| format!("/dev/null: {e}")),
    }
}

/// Starts the four processes of rasta, and waits until each has reported.
fn start(run: &Run, running: &mut Running, claims: &Claims) -> Result<(), String> {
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
    let facts = facts_to(run.facts.as_deref())?;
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

    // The opener inherits each claimed socket, after its five descriptors.
    // It reads from each socket what it is.
    let claimed: Vec<OwnedFd> = claims
        .0
        .iter()
        .map(|socket| socket.as_fd().try_clone_to_owned())
        .collect::<io::Result<_>>()
        .map_err(os)?;
    let mut opener_fds = vec![
        &opener_gate_end,
        &opener_resolver_end,
        &opener_mover_end,
        &ready_writers[OPENER],
        &facts,
    ];
    opener_fds.extend(&claimed);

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
                &opener_fds,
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
        claimed,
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
/// In each case the container is gone when this returns.
fn tend(running: &mut Running, command: &[OsString], files: &Files) -> i32 {
    let mut podman = Command::new(&command[0]);
    // An error of the question leaves the lowest limit that a host has.
    let nofile = task_nofile(sys::nofile().map_or(1024, |(_, hard)| hard));
    podman.args(podman_args(&files.island, &files.cidfile, nofile, command));
    // `rasta` holds its signals back, and podman must take them.
    sys::no_signal_held(&mut podman);
    // The container's output is the caller's, untouched.
    match podman.spawn() {
        Ok(child) => running.watch(PODMAN, child),
        Err(error) => {
            say!("rasta: podman does not start: {error}");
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
                    say!("rasta: {} ends; the container ends with it", WHO[who]);
                }
                break (FAILED, false);
            }
            Ok(Event::Signal(signal)) => {
                say!("rasta: signal {signal}; the container ends");
                break (128 + signal, false);
            }
            Ok(Event::Orphan) => {
                say!("rasta: the process that started rasta is gone; the container ends");
                break (FAILED, false);
            }
            Ok(Event::Ready(_)) => {}
            Err(_) => break (FAILED, false),
        }
    };
    let mut removed = None;
    if !ended {
        // The client lives. Podman removes the container by its id, and
        // the client then ends by itself and restores the caller's
        // terminal. A client that does not is killed.
        running.signal(PODMAN, sys::SIGTERM);
        removed = remove_container(&command[0], &files.cidfile);
        running.wait_gone(PODMAN, CLIENT_WAIT);
        running.signal(PODMAN, sys::SIGKILL);
        running.reap(PODMAN);
    }
    // The client is gone now, and writes no id any more. The container may
    // run on: after a detach by the client's keys, after a kill of the
    // client, or when the client wrote its id after the removal above. So
    // the removal by id follows the end of the client in each case. It is
    // also the second try, and the last, after a removal that failed.
    if container_id(&files.cidfile) != removed {
        remove_container(&command[0], &files.cidfile);
    }
    code
}

/// What the outer `rasta` waits for.
enum Outer {
    Signal(i32),
    /// `podman unshare` has ended. The inner `rasta` may live on for a time.
    Gone,
}

/// Passes each signal to the inner `rasta`, whose number is in `file`, and
/// waits for the end of `child`, which is `podman unshare`. Podman passes
/// no signal on, so a signal to it would leave the inner `rasta`, the
/// container, the claimed ports and the island behind for a time.
///
/// The inner `rasta` ends when the container is removed, its processes are
/// gone and the island's file is unbound, and `podman unshare` ends after it.
/// A `podman unshare` that ends first leaves the inner one to `after_inner`.
fn pass_signals(mut child: Child, file: &Path, inbox: &Receiver<Outer>) -> i32 {
    let mut waiting: Vec<i32> = Vec::new();
    let mut since = Instant::now();
    loop {
        let limit = match waiting.is_empty() {
            true => Duration::from_secs(3600),
            false => INNER_LOOK,
        };
        match inbox.recv_timeout(limit) {
            Ok(Outer::Signal(signal)) => {
                if waiting.is_empty() {
                    since = Instant::now();
                }
                waiting.push(signal);
            }
            Ok(Outer::Gone) | Err(mpsc::RecvTimeoutError::Disconnected) => break,
            Err(mpsc::RecvTimeoutError::Timeout) => {}
        }
        if waiting.is_empty() {
            continue;
        }
        // The inner `rasta` writes its number when it starts. Before that,
        // the signal waits; with no number in time, podman gets it.
        let to = inner_of(file).or((since.elapsed() >= INNER_WAIT).then(|| child.id()));
        if let Some(to) = to {
            for signal in waiting.drain(..) {
                sys::kill(to, signal);
            }
        }
    }
    status_code(child.wait().ok())
}

/// True while a podman client runs that writes the container's id to
/// `cidfile`: the path stands in its command line.
fn client_lives(cidfile: &Path) -> bool {
    let word = [b"--cidfile=", cidfile.as_os_str().as_encoded_bytes()].concat();
    let Ok(processes) = std::fs::read_dir("/proc") else {
        return false;
    };
    processes.flatten().any(|process| {
        std::fs::read(process.path().join("cmdline"))
            .is_ok_and(|line| line.split(|byte| *byte == 0).any(|said| said == word))
    })
}

/// Ends what an inner `rasta` left that is gone without its cleanup, such
/// as after a `SIGKILL`, or that does not end: the container, the island's
/// file and the file of the profile. `inner` is the number that it had. Its
/// four processes and the claimed ports go with it.
///
/// The podman client may live on, and write the container's id a moment
/// later. Podman bound the island in its own mount namespace, and the
/// kernel ends that bind when this process removes the file.
fn clean_after(podman: &OsStr, dir: &Path, inner: u32) {
    let files = Files::of(dir, inner);
    let since = Instant::now();
    while container_id(&files.cidfile).is_none()
        && client_lives(&files.cidfile)
        && since.elapsed() < ID_WAIT
    {
        thread::sleep(INNER_LOOK);
    }
    remove_container(podman, &files.cidfile);
    // The client then ends by itself, and restores the caller's terminal.
    let since = Instant::now();
    while client_lives(&files.cidfile) && since.elapsed() < CLIENT_WAIT {
        thread::sleep(INNER_LOOK);
    }
    let _ = std::fs::remove_file(crate::profile::path(dir, inner));
}

/// Ends the run after `podman unshare` is gone, where `file` holds the number
/// of the inner `rasta`. The inner one may live, and its cleanup is then
/// under way: this waits until it is gone, for `INNER_END` at most.
fn after_inner(podman: &OsStr, dir: &Path, file: &Path) {
    let inner = number_in(file);
    let since = Instant::now();
    // The start time tells the inner `rasta` from a later process that got
    // its number.
    let born = inner.and_then(runs_since);
    let lives = || born.is_some() && inner.and_then(runs_since) == born;
    while lives() && since.elapsed() < INNER_END {
        thread::sleep(INNER_LOOK);
    }
    // The inner `rasta` removes this file with the last of its run. A file
    // that is still there says that its cleanup is not done.
    if let Some(inner) = number_in(file) {
        match lives() {
            true => say!("rasta: the inner process does not end; the container ends"),
            false => {
                say!("rasta: the inner process ended without its cleanup; the container ends");
            }
        }
        clean_after(podman, dir, inner);
    }
    let _ = std::fs::remove_file(file);
}

/// The first execution, as a plain user: it starts `rasta run` again under
/// `podman unshare`, as root of podman's user namespace, and stays as its
/// parent. It gives the exit status of the whole.
fn run_unshared(podman: &OsStr, args: &[OsString]) -> Result<i32, String> {
    let dir = runtime_dir()?;
    let file = inner_file(&dir, std::process::id());
    // A run that the kernel killed left its file, and this run has its number.
    let _ = std::fs::remove_file(&file);
    let exe = std::env::current_exe().map_err(|e| e.to_string())?;
    let (events, inbox) = mpsc::channel();
    // This thread holds the signals back before it makes any other, so one
    // thread alone takes them.
    let ends = end_signals();
    sys::block_signals(&ends).map_err(|e| format!("the signals: {e}"))?;
    let mut command = Command::new(podman);
    command
        .arg("unshare")
        .arg(exe)
        .arg("run")
        .args(args)
        .env(UNSHARED, std::process::id().to_string());
    sys::no_signal_held(&mut command);
    let child = command
        .spawn()
        .map_err(|e| format!("\"podman unshare\" does not start: {e}"))?;
    let (signals, pid) = (events.clone(), child.id());
    thread::spawn(move || {
        while let Ok(signal) = sys::wait_signal(&ends) {
            if signals.send(Outer::Signal(signal)).is_err() {
                return;
            }
        }
    });
    thread::spawn(move || {
        sys::wait_exit(pid);
        let _ = events.send(Outer::Gone);
    });
    let code = pass_signals(child, &file, &inbox);
    after_inner(podman, &dir, &file);
    Ok(code)
}

/// The signals that end a run in good order. A closed terminal sends
/// `SIGHUP` to both processes of `rasta run`, and Ctrl-\ sends `SIGQUIT`. A
/// caller that runs `rasta` under `nohup` asks it to outlive the terminal,
/// so a `SIGHUP` that this process ignores at its start stays ignored.
fn end_signals() -> Vec<i32> {
    let mut signals = vec![sys::SIGTERM, sys::SIGINT, sys::SIGQUIT];
    if !sys::ignores(sys::SIGHUP) {
        signals.push(sys::SIGHUP);
    }
    signals
}

/// Runs the processes of rasta and podman. It gives the exit status of the whole.
fn supervise(run: &Run) -> Result<i32, String> {
    let dir = runtime_dir()?;
    // The task's seccomp profile is a file of this run. A machine with no
    // profile ends the start here.
    let profile = crate::profile::File::write(&dir)?;
    let command = profile.command(&run.command);
    let mut files = Files::of(&dir, std::process::id());
    let mut running = Running::new();
    // This thread holds the signals back before it makes any other, so one
    // thread alone takes them. Each child starts with no signal held back.
    let ends = end_signals();
    sys::block_signals(&ends).map_err(|e| format!("the signals: {e}"))?;
    let events = running.events.clone();
    thread::spawn(move || {
        while let Ok(signal) = sys::wait_signal(&ends) {
            if events.send(Event::Signal(signal)).is_err() {
                return;
            }
        }
    });
    // Under `podman unshare`, the outer `rasta` passes each signal on, and
    // needs the number of this process for it. A signal that kills the outer
    // one passes nothing: its end is the end of the caller's hold on this
    // run. The start time tells the outer process from a later one that
    // got its number.
    if let Some(outer) = outer() {
        files
            .name_inner(&dir, outer)
            .map_err(|e| format!("{}: {e}", inner_file(&dir, outer).display()))?;
        let (events, born) = (running.events.clone(), stat_of(outer));
        thread::spawn(move || {
            while born.is_some() && stat_of(outer) == born {
                thread::sleep(Duration::from_millis(250));
            }
            let _ = events.send(Event::Orphan);
        });
    }
    // The claim comes before any process: a port in use ends the start.
    let claims = claim::claim(&run.set)?;
    let started = start(run, &mut running, &claims).and_then(|()| {
        let gate = running.children[GATE].as_ref().map_or(0, Child::id);
        files
            .bind(gate)
            .map_err(|e| format!("{}: {e}", files.island.display()))
    });
    // The opener holds the claimed sockets now.
    drop(claims);
    let code = started.map(|()| tend(&mut running, &command, &files));
    running.end_processes();
    code
}

/// The command `rasta run`. It gives the exit status.
pub fn main(args: &[OsString]) -> i32 {
    let run = match parse(args) {
        Ok(run) => run,
        Err(error) => {
            say!("rasta: {error}");
            return USAGE;
        }
    };
    // As root of the host, the gate's capability is the host's own, and so
    // is the root of the container. A map that does not read counts as that.
    let map = std::fs::read_to_string("/proc/self/uid_map");
    if map.map_or(true, |map| whole_range(&map)) && sys::euid() == 0 {
        say!("rasta: rasta runs no container as root of the host: run it as a plain user, with rootless podman");
        return USAGE;
    }
    // Root of podman's user namespace owns the island, and podman joins it.
    if sys::euid() != 0 {
        if std::env::var_os(UNSHARED).is_some() {
            say!("rasta: \"podman unshare\" does not make this process root of podman's user namespace");
            return FAILED;
        }
        return match run_unshared(&run.command[0], args) {
            Ok(code) => code,
            Err(error) => {
                say!("rasta: {error}");
                FAILED
            }
        };
    }
    match supervise(&run) {
        Ok(code) => code,
        Err(error) => {
            say!("rasta: {error}");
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
            "out tls to a.example:443, out tcp to host:22, out tls to public:8443"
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
            16_384,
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
                "--pid=private",
                "--ulimit=nofile=16384:16384",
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
            &["--cap-add=CHOWN", "--cap-add=sys_admin", "image"],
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
        // A capability of the short list passes, and so does a drop.
        for words in [
            &["--cap-add=CHOWN", "image"][..],
            &["--cap-add", "kill,net_bind_service", "image"],
            &["--cap-add=CAP_SETUID,Cap_SetGid, setpcap", "image"],
            &[
                "--cap-add=DAC_OVERRIDE,FOWNER,FSETID,SETFCAP,SYS_CHROOT",
                "image",
            ],
            &["--cap-drop=all", "image"],
            &["--cap-drop", "NET_ADMIN", "image"],
        ] {
            assert_eq!(refused(words), None, "{words:?}");
        }
        // Each other capability is refused: `SYS_PTRACE` reads a process of
        // the host's user under a foreign pid namespace, and a name that
        // podman does not know is none of the list.
        for words in [
            &["--cap-add=SYS_PTRACE", "image"][..],
            &["--cap-add", "chown,sys_ptrace", "image"],
            &["--cap-add=CAP_SYS_MODULE", "image"],
            &["--cap-add=BPF", "image"],
            &["--cap-add=MKNOD", "image"],
            &["--cap-add=NET_ADMINISTRATOR", "image"],
            &["--cap-add=", "image"],
        ] {
            let error = refused(words).unwrap_or_else(|| panic!("{words:?} passes"));
            assert!(
                error.contains("capability") && error.contains("CHOWN, DAC_OVERRIDE"),
                "{words:?}: {error}"
            );
        }
    }

    #[test]
    fn refuses_each_pid_namespace_but_a_private_one() {
        for words in [
            &["--pid=host", "image"][..],
            &["--pid", "host", "image"],
            &["--pid=ns:/proc/1/ns/pid", "image"],
            &["--pid", "container:other", "image"],
            &["--pid=HOST", "image"],
            &["--pid=", "image"],
            &["--pid"],
        ] {
            let error = refused(words).unwrap_or_else(|| panic!("{words:?} passes"));
            assert!(error.contains("pid namespace"), "{words:?}: {error}");
        }
        assert_eq!(refused(&["--pid=private", "image"]), None);
        assert_eq!(refused(&["--pid", "private", "image"]), None);
        assert_eq!(refused(&["--pids-limit=100", "image"]), None);
    }

    #[test]
    fn the_limit_of_descriptors_of_a_task_is_rasta_s_own_choice() {
        // A quarter of the hard limit of rasta, and 65,536 at most.
        assert_eq!(task_nofile(524_288), 65_536);
        assert_eq!(task_nofile(1_048_576), 65_536);
        assert_eq!(task_nofile(262_144), 65_536);
        assert_eq!(task_nofile(65_536), 16_384);
        assert_eq!(task_nofile(4096), 1024);
        assert_eq!(task_nofile(1024), 256);
        assert_eq!(task_nofile(u64::MAX), 65_536);
        for words in [
            &["--ulimit", "nofile=1048576:1048576", "image"][..],
            &["--ulimit=nofile=1024", "image"],
            &["--ulimit=NOFILE=1024:2048", "image"],
            &["--ulimit", "host", "image"],
            &["--ulimit=host", "image"],
        ] {
            let error = refused(words).unwrap_or_else(|| panic!("{words:?} passes"));
            assert!(error.contains("limit of open descriptors"), "{error}");
        }
        assert_eq!(refused(&["--ulimit", "nproc=100:100", "image"]), None);
        assert_eq!(refused(&["--ulimit=core=0", "image"]), None);
    }

    #[test]
    fn the_root_of_the_host_is_the_identity_map_of_the_whole_range() {
        assert!(whole_range("         0          0 4294967295\n"));
        assert!(whole_range("0 0 4294967295"));
        // Root of a user namespace: of podman's, of a container, of a part.
        for map in [
            "         0       1000          1\n         1     100000      65536\n",
            "         0       1007          1\n",
            "         0          0      65536\n",
            "         0          0 4294967295\n         0          0          1\n",
            "         1          1 4294967294\n",
            "",
            "not a map",
        ] {
            assert!(!whole_range(map), "{map:?}");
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
    /// `rm` it adds its arguments to the file `log`, and does what the file
    /// `rm` says, when there is one.
    fn fake_podman(tag: &str, does: &str) -> (PathBuf, Vec<OsString>, Files) {
        let dir =
            std::env::temp_dir().join(format!("rasta-test-{}-podman-{tag}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        let script = "#!/bin/sh\ndir=$(dirname \"$0\")\ncase \"$1\" in\nrun)\n  for arg in \"$@\"; do\n    case \"$arg\" in --cidfile=*) cid=\"${arg#--cidfile=}\"; echo 0123456789abcdef >\"$cid\" ;; esac\n  done\n  echo \"$*\" >>\"$dir/log\"\n  . \"$dir/does\"\n  ;;\n*)\n  echo \"$*\" >>\"$dir/log\"\n  if [ -e \"$dir/rm\" ]; then . \"$dir/rm\"; fi\n  ;;\nesac\n";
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
        // Another test forks at this moment, and its child holds the new
        // file open until it runs its own program: the kernel refuses to
        // run a file that is open for a write.
        thread::sleep(Duration::from_millis(30));
        let command = vec![podman.into_os_string(), "run".into(), "image".into()];
        let files = Files {
            island: dir.join("island"),
            cidfile: dir.join("container"),
            bound: false,
            inner: None,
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

    const REMOVAL: &str = "rm --force --ignore --time 2 0123456789abcdef\n";

    #[test]
    fn the_container_is_removed_by_its_id_when_podman_ends() {
        let (dir, command, files) = fake_podman("ends", "exit 7");
        let mut running = sleepers();
        assert_eq!(tend(&mut running, &command, &files), 7);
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
        let code = tend(&mut running, &command, &files);
        killer.join().unwrap();
        assert_eq!(code, FAILED);
        let took = started.elapsed();
        // The removal by id comes at once, and the client has a moment
        // to end by itself before its kill.
        assert!(
            took >= Duration::from_millis(300) + CLIENT_WAIT && took < Duration::from_secs(10),
            "{took:?}"
        );
        assert_eq!(log(&dir).matches(REMOVAL).count(), 1, "{}", log(&dir));
        // The client is killed and waited for, and so is the mover.
        assert!(running.children[PODMAN].is_none() && running.children[MOVER].is_none());
        running.end_processes();
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn a_container_whose_id_comes_late_is_removed_after_the_client_is_gone() {
        // The client has written no id when the signal comes, and writes
        // one before it ends: it made the container in between.
        let (dir, command, files) = fake_podman(
            "late",
            "rm -f \"$cid\"\ntrap 'sleep 0.2; echo 0123456789abcdef >\"$cid\"' TERM\nsleep 20 &\nwait\nsleep 20",
        );
        let mut running = sleepers();
        let events = running.events.clone();
        thread::spawn(move || {
            thread::sleep(Duration::from_millis(300));
            let _ = events.send(Event::Signal(sys::SIGTERM));
        });
        let code = tend(&mut running, &command, &files);
        assert_eq!(code, 128 + sys::SIGTERM);
        // No removal before the id, and one after the end of the client.
        assert_eq!(log(&dir).matches(REMOVAL).count(), 1, "{}", log(&dir));
        assert!(log(&dir).ends_with(REMOVAL));
        assert!(running.children[PODMAN].is_none());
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
        let code = tend(&mut running, &command, &files);
        assert_eq!(code, 128 + sys::SIGTERM);
        // The client ends at the signal, and the container is removed once.
        assert!(started.elapsed() < Duration::from_secs(5));
        assert_eq!(log(&dir).matches(REMOVAL).count(), 1, "{}", log(&dir));
        running.end_processes();
        let _ = std::fs::remove_dir_all(dir);
    }

    /// Ends a run by a signal, with a podman whose `rm` does `rm`, and gives
    /// the directory of the run.
    fn ended_by_a_signal(tag: &str, rm: &str) -> PathBuf {
        let (dir, command, files) = fake_podman(tag, "exec sleep 20");
        std::fs::write(dir.join("rm"), rm).unwrap();
        let mut running = sleepers();
        let events = running.events.clone();
        thread::spawn(move || {
            thread::sleep(Duration::from_millis(300));
            let _ = events.send(Event::Signal(sys::SIGQUIT));
        });
        assert_eq!(tend(&mut running, &command, &files), 128 + sys::SIGQUIT);
        running.end_processes();
        dir
    }

    #[test]
    fn a_signal_of_the_terminal_does_not_reach_the_removal() {
        // A terminal signals the process group in its foreground, which is
        // that of `rasta`.
        let dir = ended_by_a_signal("group", "cat /proc/$$/stat >\"$dir/stat\"");
        let stat = std::fs::read_to_string(dir.join("stat")).unwrap();
        let pid = stat.split(' ').next().unwrap();
        let group = stat.rsplit_once(')').unwrap().1.split_whitespace().nth(2);
        assert_eq!(group, Some(pid), "{stat}");
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn a_removal_that_fails_is_tried_once_more() {
        let once = "if [ ! -e \"$dir/failed\" ]; then : >\"$dir/failed\"; kill -TERM $$; fi";
        let dir = ended_by_a_signal("again", once);
        assert_eq!(log(&dir).matches(REMOVAL).count(), 2, "{}", log(&dir));
        let _ = std::fs::remove_dir_all(dir);
        // Two tries are the most.
        let dir = ended_by_a_signal("never", "exit 1");
        assert_eq!(log(&dir).matches(REMOVAL).count(), 2, "{}", log(&dir));
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn without_a_file_the_facts_go_nowhere() {
        use std::os::unix::fs::{FileTypeExt, MetadataExt};
        // The opener writes each fact with success, and no reader gets one.
        let nowhere = std::fs::File::from(facts_to(None).unwrap());
        io::Write::write_all(&mut &nowhere, b"{\"ev\":\"open\"}\n").unwrap();
        let (found, null) = (
            nowhere.metadata().unwrap(),
            std::fs::metadata("/dev/null").unwrap(),
        );
        assert!(found.file_type().is_char_device());
        assert_eq!(found.rdev(), null.rdev());
        // With a file, the facts add to it.
        let path = std::env::temp_dir().join(format!("rasta-test-{}-facts-to", std::process::id()));
        std::fs::write(&path, "kept\n").unwrap();
        let file = std::fs::File::from(facts_to(Some(&path)).unwrap());
        io::Write::write_all(&mut &file, b"fact\n").unwrap();
        assert_eq!(std::fs::read_to_string(&path).unwrap(), "kept\nfact\n");
        let _ = std::fs::remove_file(path);
    }

    #[test]
    fn the_container_keeps_the_standard_error_of_rasta() {
        // Podman inherits the standard error of `rasta`: a line that looks
        // like a fact passes as the container wrote it, and through no pipe.
        let (dir, command, files) = fake_podman(
            "stderr",
            "readlink /proc/self/fd/2 >\"$dir/stderr\"\nexit 0",
        );
        let mut running = sleepers();
        assert_eq!(tend(&mut running, &command, &files), 0);
        let theirs = std::fs::read_to_string(dir.join("stderr")).unwrap();
        let ours = std::fs::read_link("/proc/self/fd/2").unwrap();
        assert_eq!(theirs.trim_end(), ours.to_string_lossy());
        running.end_processes();
        let _ = std::fs::remove_dir_all(dir);
    }

    /// A program in the place of a process of rasta. It writes each variable
    /// that it exports to the file `env.NAME` beside it, and one line to its
    /// standard error. It uses no program but the shell.
    fn fake_process(tag: &str) -> (PathBuf, PathBuf) {
        let dir =
            std::env::temp_dir().join(format!("rasta-test-{}-process-{tag}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        let script =
            "#!/bin/sh\nexport -p >\"${0%/*}/env.$1\"\necho \"the last words of $1\" >&2\n";
        let program = dir.join("rasta");
        std::fs::OpenOptions::new()
            .write(true)
            .create(true)
            .truncate(true)
            .mode(0o700)
            .open(&program)
            .and_then(|mut file| io::Write::write_all(&mut file, script.as_bytes()))
            .unwrap();
        (dir, program)
    }

    #[test]
    fn a_process_gets_a_pipe_as_standard_error_and_an_empty_environment() {
        let (dir, program) = fake_process("walls");
        // The test has a variable of the caller, as each caller of rasta has.
        assert!(std::env::var_os("PATH").is_some());
        for name in ["gate", "mover"] {
            // Another test forks at this moment, and its child holds the
            // new file open for a moment: the kernel then refuses to run it.
            let mut child = loop {
                match process_of(&program, name, true, &[], &[]) {
                    Err(error) if error.kind() == io::ErrorKind::ExecutableFileBusy => {
                        thread::sleep(Duration::from_millis(10));
                    }
                    started => break started.unwrap(),
                }
            };
            // Standard error is a pipe of rasta, and not that of the caller.
            let mut said = String::new();
            child
                .stderr
                .take()
                .expect("standard error is no pipe")
                .read_to_string(&mut said)
                .unwrap();
            assert_eq!(said, format!("the last words of {name}\n"));
            assert!(child.wait().unwrap().success());
            let exported = std::fs::read_to_string(dir.join(format!("env.{name}"))).unwrap();
            // A shell exports what it makes itself, and nothing of the caller.
            for line in exported.lines() {
                let made = ["PWD", "OLDPWD", "SHLVL", "_"]
                    .iter()
                    .any(|own| line.contains(&format!(" {own}=")) || line.ends_with(own));
                let path = name == "gate" && line.contains(" PATH=");
                assert!(made || path, "{name} holds: {line}");
            }
            // The gate runs `ip` and `nft`, and gets the path for them.
            assert_eq!(exported.contains(" PATH="), name == "gate", "{exported}");
        }
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn the_last_words_of_a_process_have_its_name_and_two_bounds() {
        let copied = |said: &[u8]| {
            let mut out = Vec::new();
            relay("gate", said, &mut out);
            String::from_utf8(out).unwrap()
        };
        assert_eq!(
            copied(b"the island: no nft\nrasta gate: second\n\nno end"),
            "rasta gate: the island: no nft\nrasta gate: second\nrasta gate: no end\n"
        );
        assert_eq!(copied(b""), "");
        // No line starts as a fact does, and a terminal gets no byte to act
        // on: no escape, no carriage return, and no byte above ASCII.
        assert_eq!(
            copied(b"{\"ev\":\"open\"}\nx\r{\"ev\":\"open\"}\n\x1b[2J\xff\n"),
            "rasta gate: {\"ev\":\"open\"}\nrasta gate: x\\x0d{\"ev\":\"open\"}\nrasta gate: \\x1b[2J\\xff\n"
        );
        // 512 bytes of a line, and the count of the others.
        let long = [vec![b'a'; 600], b"\nnext\n".to_vec()].concat();
        assert_eq!(
            copied(&long),
            format!(
                "rasta gate: {} (88 bytes more are left out)\nrasta gate: next\n",
                "a".repeat(512)
            )
        );
        // 100 lines of a process, and the count of the others.
        let many = "line\n".repeat(250);
        let out = copied(many.as_bytes());
        assert_eq!(out.lines().count(), 101);
        assert_eq!(
            out.lines().last(),
            Some("rasta gate: 150 lines more are left out")
        );
        // A line with no end and no bound costs no memory: its bytes are counted.
        let endless = vec![b'z'; 3 << 20];
        let out = copied(&endless);
        assert!(
            out.ends_with(&format!(" ({} bytes more are left out)\n", (3 << 20) - 512)),
            "{}",
            &out[out.len() - 60..]
        );
    }

    #[test]
    fn the_outer_rasta_passes_a_signal_to_the_inner_one_and_waits_for_it() {
        let dir = std::env::temp_dir().join(format!("rasta-test-{}-outer", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        let file = inner_file(&dir, std::process::id());
        // In the place of `podman unshare`: a shell that passes no signal on. In the place of the inner `rasta`: its child,
        // which writes its number late, and at the signal takes a moment for
        // its end, as the removal of a container does.
        let inner = format!(
            "sleep 0.3; echo $$ >{file}; trap 'sleep 0.3; rm {file}; exit 42' TERM; sleep 30 & wait",
            file = file.display()
        );
        let child = Command::new("sh")
            .arg("-c")
            .arg("trap : TERM; sh -c \"$0\"; exit $?")
            .arg(inner)
            .spawn()
            .unwrap();
        let (events, inbox) = mpsc::channel();
        let pid = child.id();
        let ends = events.clone();
        thread::spawn(move || {
            sys::wait_exit(pid);
            let _ = ends.send(Outer::Gone);
        });
        // The signal comes before the inner one has written its number.
        events.send(Outer::Signal(sys::SIGTERM)).unwrap();
        let started = Instant::now();
        assert_eq!(pass_signals(child, &file, &inbox), 42);
        let took = started.elapsed();
        assert!(
            took >= Duration::from_millis(600) && took < Duration::from_secs(5),
            "{took:?}"
        );
        assert!(!file.exists());
        // A number of a process that does not descend from this one is no
        // number of an inner `rasta`, and neither is a text that is none.
        for text in ["1\n", "0", "", "x", "4194305"] {
            std::fs::write(&file, text).unwrap();
            assert_eq!(inner_of(&file), None, "{text:?}");
        }
        let mut own = Command::new("sleep").arg("30").spawn().unwrap();
        std::fs::write(&file, own.id().to_string()).unwrap();
        assert_eq!(inner_of(&file), Some(own.id()));
        let _ = own.kill();
        let _ = own.wait();
        // The fields of a process whose name holds brackets and spaces.
        let stat = "77 (a b) c)) S 5 77 77 0 -1 4194560 1 0 0 0 0 0 0 0 20 0 1 0 123456 9 9 9";
        assert_eq!(parent_and_start(stat), Some((5, 123_456)));
        assert_eq!(parent_and_start("77 (sh"), None);
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn a_closed_terminal_and_a_quit_end_a_run() {
        let ends = end_signals();
        for signal in [sys::SIGTERM, sys::SIGINT, sys::SIGQUIT] {
            assert!(ends.contains(&signal), "{signal}");
        }
        // Under `nohup`, a closed terminal ends no run.
        assert_eq!(ends.contains(&sys::SIGHUP), !sys::ignores(sys::SIGHUP));
        // The kernel ignores no `SIGKILL`, and a Rust program ignores `SIGPIPE`.
        assert!(sys::ignores(libc::SIGPIPE) && !sys::ignores(sys::SIGKILL));
    }

    #[test]
    fn the_outer_rasta_ends_what_a_killed_inner_one_left() {
        // The client of the container lives, and writes the id late.
        let does = "rm \"$cid\"; sleep 0.4; echo 0123456789abcdef >\"$cid\"; exec sleep 0.6";
        let (dir, command, _files) = fake_podman("left", does);
        let inner = 4_194_304;
        let files = Files::of(&dir, inner);
        let profile = crate::profile::path(&dir, inner);
        for file in [&files.island, &profile] {
            std::fs::write(file, "left").unwrap();
        }
        assert!(!client_lives(&files.cidfile));
        let args = podman_args(&files.island, &files.cidfile, 1024, &command);
        let mut client = Command::new(&command[0]).args(args).spawn().unwrap();
        while !client_lives(&files.cidfile) {
            thread::sleep(Duration::from_millis(5));
        }
        clean_after(&command[0], &dir, inner);
        client.wait().unwrap();
        assert_eq!(log(&dir).matches(REMOVAL).count(), 1, "{}", log(&dir));
        for file in [&files.island, &files.cidfile, &profile] {
            assert!(!file.exists(), "{}", file.display());
        }
        // With no client and no id, nothing waits and no container is removed.
        let started = Instant::now();
        clean_after(&command[0], &dir, inner);
        assert!(started.elapsed() < Duration::from_secs(2));
        assert_eq!(log(&dir).matches(REMOVAL).count(), 1);
        let _ = std::fs::remove_dir_all(dir);
    }

    /// An inner `rasta` that outlives `podman unshare`: a shell that does
    /// `does`, with its number in the file of a run and an id in the file of
    /// its container.
    fn inner_that(tag: &str, does: &str) -> (PathBuf, OsString, PathBuf, Child) {
        let (dir, command, _files) = fake_podman(tag, "exit 0");
        let file = inner_file(&dir, std::process::id());
        let script = format!("read -r go; {does}").replace("FILE", &file.display().to_string());
        let mut inner = Command::new("sh")
            .arg("-c")
            .arg(script)
            .stdin(Stdio::piped())
            .spawn()
            .unwrap();
        std::fs::write(&file, format!("{}\n", inner.id())).unwrap();
        let cidfile = dir.join(format!("container-{}", inner.id()));
        std::fs::write(cidfile, "0123456789abcdef").unwrap();
        // Its work starts when its input closes.
        drop(inner.stdin.take());
        (dir, command[0].clone(), file, inner)
    }

    #[test]
    fn the_outer_rasta_leaves_the_cleanup_to_an_inner_one_that_lives() {
        // The inner one ends its run in good order, a moment after
        // `podman unshare` is gone, and lives on for a moment after that.
        let (dir, podman, file, mut inner) = inner_that("lives", "sleep 0.5; rm FILE; sleep 0.3");
        let started = Instant::now();
        after_inner(&podman, &dir, &file);
        let took = started.elapsed();
        assert_eq!(log(&dir), "", "the outer rasta removes the container too");
        // The claimed ports are free when the inner one is gone.
        assert!(
            took >= Duration::from_millis(700) && took < Duration::from_secs(3),
            "{took:?}"
        );
        inner.wait().unwrap();
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn the_outer_rasta_waits_for_an_inner_one_within_a_bound() {
        // An inner one that never ends has 3 seconds.
        let (dir, podman, file, mut inner) = inner_that("stuck", "exec sleep 30");
        let started = Instant::now();
        after_inner(&podman, &dir, &file);
        let took = started.elapsed();
        assert!(
            took >= Duration::from_secs(3) && took < Duration::from_secs(6),
            "{took:?}"
        );
        assert_eq!(log(&dir), REMOVAL);
        assert!(!file.exists());
        inner.kill().unwrap();
        inner.wait().unwrap();
        let _ = std::fs::remove_dir_all(dir);
        // One that is dead has no wait, also before its parent waits for it.
        let (dir, podman, file, mut inner) = inner_that("dead", "exec sleep 30");
        inner.kill().unwrap();
        sys::wait_exit(inner.id());
        let started = Instant::now();
        after_inner(&podman, &dir, &file);
        assert!(started.elapsed() < Duration::from_secs(2));
        assert_eq!(log(&dir), REMOVAL);
        inner.wait().unwrap();
        let _ = std::fs::remove_dir_all(dir);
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

    #[test]
    fn refuses_a_command_that_takes_the_seccomp_filter_away() {
        assert!(refused(&["--security-opt", "seccomp=unconfined", "image"])
            .is_some_and(|refusal| refusal.contains("seccomp=unconfined")));
        assert!(refused(&["--seccomp-policy=image", "image"]).is_some());
        assert_eq!(
            refused(&["--security-opt", "seccomp=/p.json", "image"]),
            None
        );
        assert_eq!(refused(&["--security-opt=label=disable", "image"]), None);
        // The whole command line, with exit 2 for the caller.
        let error = parse(&args(&[
            "--",
            "podman",
            "run",
            "--security-opt=seccomp=unconfined",
            "image",
        ]))
        .unwrap_err();
        assert!(error.contains("seccomp=unconfined"), "{error}");
    }

    #[test]
    fn podman_gets_the_profile_before_the_words_of_the_caller() {
        let dir =
            std::env::temp_dir().join(format!("rasta-test-{}-run-profile", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let command = args(&["podman", "run", "--rm", "image", "sh"]);
        let profile = crate::profile::File::write(&dir).unwrap();
        let got = podman_args(
            Path::new("/island"),
            Path::new("/container"),
            1024,
            &profile.command(&command),
        );
        let option = format!(
            "--security-opt=seccomp={}/seccomp-{}.json",
            dir.display(),
            std::process::id()
        );
        let at = got
            .iter()
            .position(|word| *word == *option)
            .expect("no profile");
        assert_eq!(got[at + 1..], args(&["--rm", "image", "sh"]));
        assert_eq!(got[0], "run");
        drop(profile);
        std::fs::remove_dir(&dir).unwrap();
    }
}
