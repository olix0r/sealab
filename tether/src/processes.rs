//! The four processes of sealab-tether, and the parent that starts them, watches
//! them and ends them.

#![forbid(unsafe_code)]

use crate::allow::Set;
use crate::claim::Claims;
use crate::namespaces::Families;
use crate::resolver;
use crate::seat::var;
use crate::sys::{self, Pass};
use crate::wire::Chan;
use std::ffi::OsStr;
use std::io::{self, Read};
use std::net::SocketAddr;
use std::os::fd::{AsFd, OwnedFd};
use std::os::unix::fs::{FileTypeExt, OpenOptionsExt};
use std::os::unix::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::{Child, Command, ExitStatus, Stdio};
use std::sync::mpsc::{self, Receiver, Sender};
use std::thread;
use std::time::{Duration, Instant};

/// The exit status for a text or a command that `sealab-tether` refuses.
pub const USAGE: i32 = 2;
/// The exit status when the start fails, or a process of sealab-tether ends by itself.
pub const FAILED: i32 = 3;

/// How long the processes have to report.
const START_WAIT: Duration = Duration::from_secs(10);

/// How long the opener has to end by itself after the gate.
const OPENER_WAIT: Duration = Duration::from_millis(500);

/// How long the last words of the processes have to reach the caller, and
/// then the reason of the end. A caller that never reads its end of standard
/// error blocks each write, and holds the end no longer than this.
const WORDS_WAIT: Duration = Duration::from_secs(1);

/// Writes `line` to `to`, and waits for `WORDS_WAIT` at most. The thread of a
/// write that blocks ends with this process. A closed terminal takes no line,
/// and that is no error here. `eprintln` panics there.
fn write_last(line: String, mut to: impl io::Write + Send + 'static) {
    let (done, written) = mpsc::channel::<()>();
    let write = thread::Builder::new().spawn(move || {
        let _ = to.write_all(line.as_bytes());
        drop(done);
    });
    if write.is_ok() {
        let _ = written.recv_timeout(WORDS_WAIT);
    }
}

/// Says on standard error why `sealab-tether up` ends, as its last act.
pub fn say_last(reason: &str) {
    write_last(format!("sealab-tether: {reason}\n"), io::stderr());
}

/// What the caller asks of one `sealab-tether up`.
#[derive(Debug, Default, PartialEq, Eq)]
pub struct Plan {
    pub set: Set,
    pub facts: Option<PathBuf>,
}

impl Plan {
    /// Reads the value of one `--allow`. One option holds a set, and several
    /// options add up.
    pub fn allow(&mut self, value: &OsStr) -> Result<(), String> {
        let text = value.to_str().ok_or("an allowance is text in UTF-8")?;
        self.set.extend(text).map_err(|e| e.to_string())
    }
}

/// The first word of a process's command line: whether it confines itself.
/// `sealab-tether up` confines each. A test alone starts one that does not.
pub const CONFINE: &str = "confine";
pub const NO_CONFINE: &str = "no-confine";

/// True unless this text of a `uid_map` maps user 0 to another user of the
/// namespace above. A map that says nothing of user 0 counts as true.
fn maps_root_to_root(map: &str) -> bool {
    let above = map.lines().find_map(|line| {
        let mut fields = line
            .split_whitespace()
            .map(|field| field.parse::<u32>().ok());
        match [fields.next()??, fields.next()??, fields.next()??] {
            [0, above, count] if count > 0 => Some(above),
            _ => None,
        }
    });
    matches!(above, None | Some(0))
}

/// True when user 0 of this process's user namespace is user 0 of the one
/// above. So it is in the first namespace of the host, and in one that the
/// host's root made for itself: there, root owns each file of the host's root.
/// A map that does not read counts as that.
pub fn root_above() -> bool {
    std::fs::read_to_string("/proc/self/uid_map").map_or(true, |map| maps_root_to_root(&map))
}

/// The four processes of sealab-tether, in the order of their start.
pub const RESOLVER: usize = 0;
pub const MOVER: usize = 1;
pub const OPENER: usize = 2;
pub const GATE: usize = 3;
pub const WHO: [&str; 4] = ["the resolver", "the mover", "the opener", "the gate"];
/// The name of each process, as its command line and its lines have it.
const NAMES: [&str; 4] = ["resolver", "mover", "opener", "gate"];
pub const ALL: [usize; 4] = [RESOLVER, MOVER, OPENER, GATE];

pub enum Event {
    /// The process has confined itself.
    Ready(usize),
    /// The process has ended, and nothing has waited for it yet.
    Gone(usize),
    /// A signal asks `sealab-tether` to end.
    Signal,
    /// The caller has the word that the task's namespace stands, or an error
    /// says why not.
    Told(Result<(), String>),
}

/// The processes that run. A process is here from its start until its one
/// `wait`. In between, the kernel keeps its number for it, so a signal by
/// that number reaches this process or none.
pub struct Running {
    pub children: [Option<Child>; 4],
    pub events: Sender<Event>,
    pub inbox: Receiver<Event>,
    /// For each thread that copies the standard error of a process of sealab-tether,
    /// a channel that closes when the thread ends.
    relays: Vec<Receiver<()>>,
}

fn failed(status: Option<ExitStatus>) -> bool {
    !status.is_some_and(|status| status.success())
}

impl Running {
    pub fn new() -> Running {
        let (events, inbox) = mpsc::channel();
        Running {
            children: [None, None, None, None],
            events,
            inbox,
            relays: Vec::new(),
        }
    }

    /// Takes each of `signals` from a thread of its own. The process holds
    /// them back: see `sys::block_signals`.
    pub fn take_signals(&self, signals: Vec<i32>) {
        let events = self.events.clone();
        thread::spawn(move || {
            while sys::wait_signal(&signals).is_ok() {
                if events.send(Event::Signal).is_err() {
                    return;
                }
            }
        });
    }

    /// The number of a process that runs.
    #[cfg(test)]
    pub fn pid(&self, who: usize) -> u32 {
        self.children[who].as_ref().map_or(0, Child::id)
    }

    /// Watches one child from a thread of its own. The thread sees the end
    /// and leaves the status: `reap` takes it.
    pub fn watch(&mut self, who: usize, mut child: Child) {
        let pid = child.id();
        if let Some(said) = child.stderr.take() {
            self.copy(NAMES[who], said, io::stderr());
        }
        self.children[who] = Some(child);
        let events = self.events.clone();
        thread::spawn(move || {
            sys::wait_exit(pid);
            let _ = events.send(Event::Gone(who));
        });
    }

    /// Copies the standard error of the process `name` to `to`, from a thread
    /// of its own.
    fn copy(
        &mut self,
        name: &'static str,
        from: impl Read + Send + 'static,
        to: impl io::Write + Send + 'static,
    ) {
        let (done, copied) = mpsc::channel::<()>();
        let copy = thread::Builder::new().spawn(move || {
            relay(name, from, to);
            drop(done);
        });
        // With no thread, the pipe closed, and the process writes to nothing.
        if copy.is_ok() {
            self.relays.push(copied);
        }
    }

    /// Waits for a process that has ended, and forgets it. `None` says that
    /// no such process is left.
    pub fn reap(&mut self, who: usize) -> Option<Option<ExitStatus>> {
        let mut child = self.children[who].take()?;
        Some(child.wait().ok())
    }

    pub fn signal(&self, who: usize, signal: i32) {
        if let Some(child) = &self.children[who] {
            sys::kill(child.id(), signal);
        }
    }

    /// Ends each process of sealab-tether. The gate ends first: the opener then ends
    /// by itself, after its last fact, which counts what its rates left out
    /// until then.
    pub fn end_processes(&mut self) {
        self.signal(GATE, sys::SIGKILL);
        self.reap(GATE);
        self.wait_gone(OPENER, OPENER_WAIT);
        for who in ALL {
            self.signal(who, sys::SIGKILL);
            self.reap(who);
        }
        // Each process is gone, and the copies end with the last words of
        // each, unless the caller reads none of them.
        let deadline = Instant::now() + WORDS_WAIT;
        for copied in self.relays.drain(..) {
            let _ = copied.recv_timeout(deadline.saturating_duration_since(Instant::now()));
        }
    }

    /// Names the process to blame for an end. When one process fails, its
    /// peers end in good order a moment later, or a moment before: the one
    /// that failed is the cause.
    pub fn first_failure(&mut self, who: usize, status: Option<ExitStatus>) -> usize {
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
    pub fn wait_gone(&mut self, who: usize, limit: Duration) {
        let deadline = Instant::now() + limit;
        while self.children[who].is_some() {
            match self
                .inbox
                .recv_timeout(deadline.saturating_duration_since(Instant::now()))
            {
                Ok(Event::Gone(other)) => {
                    self.reap(other);
                }
                Ok(Event::Ready(_) | Event::Signal | Event::Told(_)) => {}
                Err(_) => return,
            }
        }
    }
}

/// The most bytes of the text of `var::FOR`.
pub const TEXT_MOST: usize = 128;

/// The row of one process in a process list: the text of `var::FOR`, then the
/// part of the tether that the process is. The seat has no part. Anybody can set
/// that variable, so a text that is not printable ASCII of `TEXT_MOST` bytes at
/// most is left out. No code reads a row.
fn row(text: Option<&OsStr>, part: Option<&str>) -> String {
    let shown = text.and_then(OsStr::to_str).filter(|text| {
        !text.is_empty()
            && text.len() <= TEXT_MOST
            && text.bytes().all(|byte| (b' '..=b'~').contains(&byte))
    });
    let mut row = "sealab-tether".to_string();
    if let Some(text) = shown {
        row = format!("{row} {text}");
    }
    if let Some(part) = part {
        row = format!("{row}: {part}");
    }
    row
}

/// Shows the row of this process in place of its arguments, as `sys::set_row`
/// says.
pub fn show_row(part: Option<&str>) {
    sys::set_row(row(std::env::var_os(var::FOR).as_deref(), part).as_bytes());
}

/// Starts one process with its descriptors. The numbers follow `args` on its
/// command line, after the word that says whether it confines itself.
fn process(name: &str, args: &[String], fds: &[&OwnedFd]) -> io::Result<Child> {
    let text = std::env::var_os(var::FOR);
    process_of(&std::env::current_exe()?, text.as_deref(), name, args, fds)
}

/// Starts `program` as one process of sealab-tether. Its `argv[0]` is its row,
/// with the text of `var::FOR`: the process shows it in place of its
/// arguments.
fn process_of(
    program: &Path,
    text: Option<&OsStr>,
    name: &str,
    args: &[String],
    fds: &[&OwnedFd],
) -> io::Result<Child> {
    let borrowed: Vec<_> = fds.iter().map(|fd| fd.as_fd()).collect();
    let pass = Pass::new(&borrowed)?;
    let mut command = Command::new(program);
    // A process of sealab-tether reads no standard input and writes no standard
    // output. Its standard error is a pipe to `sealab-tether`, for its last words:
    // the caller's own standard error is often a terminal, and a captured
    // process would read it and write to it.
    command
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::piped())
        .arg0(row(text, Some(name)))
        .arg(name)
        .arg(CONFINE)
        .args(args)
        .args(pass.numbers().iter().map(|n| n.to_string()));
    // The caller's environment holds its secrets, and no process of sealab-tether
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

/// The most bytes of one line, and the most lines, that `sealab-tether` copies from
/// the standard error of one of its processes.
const LINE_MOST: usize = 512;
const LINES_MOST: usize = 100;

/// Copies the standard error of the process `name` to `to`, line by line,
/// until the process closes it. Each line starts with `sealab-tether NAME: `: the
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
            let named = format!("sealab-tether {name}: ");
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
        let text = format!("sealab-tether {name}: {left_out} lines more are left out\n");
        let _ = to.write_all(text.as_bytes());
    }
}

/// The descriptor on which the opener writes the facts: the file of
/// `--facts`, open for append. With no file, the facts go nowhere: the
/// standard error of `sealab-tether` is for its own lines.
///
/// The open waits for nothing: it runs on the thread that acts on a signal.
/// The descriptor then blocks, so the opener waits for a reader that is slow.
fn facts_to(file: Option<&Path>) -> Result<OwnedFd, String> {
    match file {
        Some(path) => std::fs::OpenOptions::new()
            .create(true)
            .append(true)
            .custom_flags(libc::O_NONBLOCK)
            .open(path)
            .map(OwnedFd::from)
            .and_then(|file| sys::set_blocking(file.as_fd()).map(|()| file))
            .map_err(|e| {
                let fifo = std::fs::metadata(path).is_ok_and(|of| of.file_type().is_fifo());
                match e.raw_os_error() {
                    Some(libc::ENXIO) if fifo => {
                        format!("{}: this FIFO has no reader", path.display())
                    }
                    _ => format!("{}: {e}", path.display()),
                }
            }),
        None => std::fs::OpenOptions::new()
            .write(true)
            .open("/dev/null")
            .map(OwnedFd::from)
            .map_err(|e| format!("/dev/null: {e}")),
    }
}

/// Why a start is not whole.
pub enum Stop {
    /// A signal asked for the end.
    Signal,
    Fault(String),
}

impl From<String> for Stop {
    fn from(error: String) -> Stop {
        Stop::Fault(error)
    }
}

/// Starts the four processes of sealab-tether, and waits until each has confined
/// itself. After an error, some of them may run: `end_processes` ends them.
/// It gives the task's namespace, which it makes for the gate: the gate joins
/// it to its own, and the caller binds it to a file.
pub fn start(plan: &Plan, running: &mut Running, claims: &Claims) -> Result<OwnedFd, Stop> {
    let text = std::fs::read_to_string("/etc/resolv.conf")
        .map_err(|e| format!("/etc/resolv.conf: {e}"))?;
    let nameservers = resolver::nameservers(&text);
    if nameservers.is_empty() {
        return Err(Stop::Fault("the host names no nameserver".to_string()));
    }
    let os = |e: io::Error| e.to_string();
    let facts = facts_to(plan.facts.as_deref())?;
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
    for _ in ALL {
        let (reader, writer) = io::pipe().map_err(os)?;
        ready_readers.push(reader);
        ready_writers.push(writer.into());
    }
    let set = plan.set.to_string();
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
    let started = (|| -> io::Result<OwnedFd> {
        running.watch(
            RESOLVER,
            process("resolver", &[], &[&resolver_end, &ready_writers[RESOLVER]])?,
        );
        running.watch(
            MOVER,
            process("mover", &[], &[&mover_end, &ready_writers[MOVER]])?,
        );
        running.watch(
            OPENER,
            process(
                "opener",
                &[std::slice::from_ref(&set), &servers].concat(),
                &opener_fds,
            )?,
        );
        // No thread of this process stays in the task's namespace: the
        // descriptor alone holds it.
        let task = sys::new_net()
            .map_err(|e| io::Error::new(e.kind(), format!("the task's network namespace: {e}")))?;
        running.watch(
            GATE,
            process(
                "gate",
                &[set.clone(), Families::of_host().text()],
                &[&gate_end, &ready_writers[GATE], &task],
            )?,
        );
        Ok(task)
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
    let task = started.map_err(|error| format!("a process does not start: {error}"))?;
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
                return Err(Stop::Fault(format!(
                    "{} ends before the start is whole",
                    WHO[who]
                )));
            }
            Ok(Event::Signal) => return Err(Stop::Signal),
            // Nobody gets the word before the start is whole.
            Ok(Event::Told(_)) => {}
            Err(_) => {
                return Err(Stop::Fault("a process does not report in time".to_string()));
            }
        }
    }
    Ok(task)
}

#[cfg(test)]
pub mod tests {
    use super::*;

    /// Four processes that sleep, in the places of the processes of sealab-tether.
    pub fn sleepers() -> Running {
        let mut running = Running::new();
        for who in ALL {
            running.watch(who, Command::new("sleep").arg("60").spawn().unwrap());
        }
        running
    }

    #[test]
    fn root_is_root_above_when_user_0_maps_to_user_0() {
        for map in [
            // The first namespace of the host.
            "         0          0 4294967295\n",
            "0 0 4294967295",
            // `unshare -Ur` by the host's root, and other maps that keep it.
            "         0          0          1\n",
            "         0          0      65536\n",
            "         1     100000      65536\n         0          0          1\n",
            // A map that says nothing of user 0.
            "         1          1 4294967294\n",
            "         0          0          0\n",
            "",
            "not a map",
            "0 x 1",
        ] {
            assert!(maps_root_to_root(map), "{map:?}");
        }
        // Root of podman's namespace, of `unshare -Ur` by a plain user, and
        // of a container with a range of its own.
        for map in [
            "         0       1000          1\n         1     100000      65536\n",
            "         0       1007          1\n",
            "         0     100000      65536\n",
            "         1     100000      65536\n         0       1000          1\n",
        ] {
            assert!(!maps_root_to_root(map), "{map:?}");
        }
    }

    #[test]
    fn without_a_file_the_facts_go_nowhere() {
        use std::os::unix::fs::MetadataExt;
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
        let path = std::env::temp_dir().join(format!(
            "sealab-tether-test-{}-facts-to",
            std::process::id()
        ));
        std::fs::write(&path, "kept\n").unwrap();
        let file = std::fs::File::from(facts_to(Some(&path)).unwrap());
        io::Write::write_all(&mut &file, b"fact\n").unwrap();
        assert_eq!(std::fs::read_to_string(&path).unwrap(), "kept\nfact\n");
        let _ = std::fs::remove_file(path);
    }

    /// The flags of an open descriptor, as `open` takes them.
    fn flags(fd: &OwnedFd) -> i32 {
        use std::os::fd::AsRawFd;
        let info = std::fs::read_to_string(format!("/proc/self/fdinfo/{}", fd.as_raw_fd()));
        let info = info.unwrap();
        let line = info.lines().find_map(|line| line.strip_prefix("flags:"));
        i32::from_str_radix(line.unwrap().trim(), 8).unwrap()
    }

    #[test]
    fn a_fifo_takes_the_facts_when_it_has_a_reader_and_blocks_no_start() {
        let path =
            std::env::temp_dir().join(format!("sealab-tether-test-{}-fifo", std::process::id()));
        let _ = std::fs::remove_file(&path);
        assert!(Command::new("mkfifo")
            .arg(&path)
            .status()
            .unwrap()
            .success());
        let (done, opened) = mpsc::channel();
        let of = path.clone();
        thread::spawn(move || done.send(facts_to(Some(&of))));
        let error = opened
            .recv_timeout(Duration::from_secs(5))
            .expect("the open waits for a reader")
            .expect_err("a FIFO with no reader opens");
        assert!(error.contains("no reader"), "{error}");
        assert!(error.contains(path.to_str().unwrap()) && !error.contains('\n'));
        // With a reader, the open gives a descriptor whose writes wait.
        let mut reader = std::fs::OpenOptions::new()
            .read(true)
            .custom_flags(libc::O_NONBLOCK)
            .open(&path)
            .unwrap();
        let writer = facts_to(Some(&path)).unwrap();
        assert_eq!(flags(&writer) & libc::O_NONBLOCK, 0);
        io::Write::write_all(&mut std::fs::File::from(writer), b"fact\n").unwrap();
        let mut got = [0u8; 16];
        assert_eq!(reader.read(&mut got).unwrap(), 5);
        let _ = std::fs::remove_file(&path);
        // A file takes facts in the same mode, and keeps its append.
        let file = facts_to(Some(&path)).unwrap();
        assert_eq!(flags(&file) & libc::O_NONBLOCK, 0);
        assert_eq!(flags(&file) & libc::O_APPEND, libc::O_APPEND);
        let _ = std::fs::remove_file(path);
    }

    /// A program in the place of a process of sealab-tether. It writes each variable
    /// that it exports to the file `env.NAME` beside it, and one line to its
    /// standard error. It uses no program but the shell.
    fn fake_process(tag: &str) -> (PathBuf, PathBuf) {
        let dir = std::env::temp_dir().join(format!(
            "sealab-tether-test-{}-process-{tag}",
            std::process::id()
        ));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        let script =
            "#!/bin/sh\nexport -p >\"${0%/*}/env.$1\"\necho \"the last words of $1\" >&2\n";
        let program = dir.join("sealab-tether");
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
        // The test has a variable of the caller, as each caller of sealab-tether has.
        assert!(std::env::var_os("PATH").is_some());
        for name in ["gate", "mover"] {
            // Another test forks at this moment, and its child holds the
            // new file open for a moment: the kernel then refuses to run it.
            let mut child = loop {
                match process_of(&program, None, name, &[], &[]) {
                    Err(error) if error.kind() == io::ErrorKind::ExecutableFileBusy => {
                        thread::sleep(Duration::from_millis(10));
                    }
                    started => break started.unwrap(),
                }
            };
            // Standard error is a pipe of sealab-tether, and not that of the caller.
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

    /// The row that `process_of` gives a process as its `argv[0]`, with the
    /// text of `var::FOR`, without the name of the process. The program is the
    /// shell, so the name is the script that it runs, which writes lines until
    /// its pipe is full or closed. A first byte says that it runs, so its
    /// command line is there to read. The name ends in `sh`: a shell of busybox,
    /// as in the sandbox of Nix, runs what the last part of its `argv[0]` names.
    fn argv0(text: Option<&str>) -> String {
        let dir = format!("sealab-tether-test-{}-argv0", std::process::id());
        let dir = std::env::temp_dir().join(dir);
        std::fs::create_dir_all(&dir).unwrap();
        let script = dir.join("sh");
        std::fs::write(&script, "while echo >&2; do :; done\n").unwrap();
        let name = script.to_str().unwrap();
        let mut child =
            process_of(Path::new("/bin/sh"), text.map(OsStr::new), name, &[], &[]).unwrap();
        let mut said = child.stderr.take().unwrap();
        said.read_exact(&mut [0]).unwrap();
        let line = std::fs::read(format!("/proc/{}/cmdline", child.id())).unwrap();
        let _ = child.kill();
        let _ = child.wait();
        let first = line.split(|byte| *byte == 0).next().unwrap();
        let first = String::from_utf8(first.to_vec()).unwrap();
        let row = first.strip_suffix(&format!(": {name}"));
        let row = row.unwrap_or_else(|| panic!("no name in {first:?}"));
        let _ = std::fs::remove_dir_all(&dir);
        row.to_string()
    }

    #[test]
    fn the_command_line_of_a_process_says_what_it_serves() {
        let long = "x".repeat(TEXT_MOST);
        for text in ["svc/git git", "a \"b\" 'c' \\d 100% %h $e", long.as_str()] {
            assert_eq!(argv0(Some(text)), format!("sealab-tether {text}"));
        }
        // With no text, or one that is not printable and short, the name alone.
        let longer = "x".repeat(TEXT_MOST + 1);
        for text in [
            None,
            Some(""),
            Some("a\nb"),
            Some("a\x1b[2J"),
            Some("a\x7f"),
            Some("é"),
            Some(longer.as_str()),
        ] {
            assert_eq!(argv0(text), "sealab-tether", "{text:?}");
        }
    }

    #[test]
    fn the_last_words_of_a_process_have_its_name_and_two_bounds() {
        let copied = |said: &[u8]| {
            let mut out = Vec::new();
            relay("gate", said, &mut out);
            String::from_utf8(out).unwrap()
        };
        assert_eq!(
            copied(b"the namespaces: no nft\nsealab-tether gate: second\n\nno end"),
            "sealab-tether gate: the namespaces: no nft\nsealab-tether gate: second\nsealab-tether gate: no end\n"
        );
        assert_eq!(copied(b""), "");
        // No line starts as a fact does, and a terminal gets no byte to act
        // on: no escape, no carriage return, and no byte above ASCII.
        assert_eq!(
            copied(b"{\"ev\":\"open\"}\nx\r{\"ev\":\"open\"}\n\x1b[2J\xff\n"),
            "sealab-tether gate: {\"ev\":\"open\"}\nsealab-tether gate: x\\x0d{\"ev\":\"open\"}\nsealab-tether gate: \\x1b[2J\\xff\n"
        );
        // 512 bytes of a line, and the count of the others.
        let long = [vec![b'a'; 600], b"\nnext\n".to_vec()].concat();
        assert_eq!(
            copied(&long),
            format!(
                "sealab-tether gate: {} (88 bytes more are left out)\nsealab-tether gate: next\n",
                "a".repeat(512)
            )
        );
        // 100 lines of a process, and the count of the others.
        let many = "line\n".repeat(250);
        let out = copied(many.as_bytes());
        assert_eq!(out.lines().count(), 101);
        assert_eq!(
            out.lines().last(),
            Some("sealab-tether gate: 150 lines more are left out")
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

    /// A writer that blocks until the test ends, as a full pipe does.
    struct Full(Receiver<()>);

    impl io::Write for Full {
        fn write(&mut self, _: &[u8]) -> io::Result<usize> {
            let _ = self.0.recv();
            Err(io::ErrorKind::BrokenPipe.into())
        }
        fn flush(&mut self) -> io::Result<()> {
            Ok(())
        }
    }

    #[test]
    fn an_end_waits_a_bounded_time_for_a_caller_that_reads_nothing() {
        let mut running = sleepers();
        let mut held = Vec::new();
        for name in NAMES {
            let (hold, full) = mpsc::channel();
            held.push(hold);
            running.copy(name, &b"last words\n"[..], Full(full));
        }
        let (hold, full) = mpsc::channel();
        held.push(hold);
        let (done, ended) = mpsc::channel();
        thread::spawn(move || {
            running.end_processes();
            assert!(running.children.iter().all(Option::is_none));
            write_last("the reason\n".to_string(), Full(full));
            let _ = done.send(());
        });
        // One bound for all copies, one for the reason, and a slow machine.
        assert_eq!(ended.recv_timeout(Duration::from_secs(10)), Ok(()));
        drop(held);
    }

    #[test]
    fn an_end_waits_for_the_last_words_of_each_process() {
        #[derive(Clone)]
        struct Slow(std::sync::Arc<std::sync::Mutex<Vec<u8>>>);
        impl io::Write for Slow {
            fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
                thread::sleep(Duration::from_millis(100));
                self.0.lock().unwrap().extend(bytes);
                Ok(bytes.len())
            }
            fn flush(&mut self) -> io::Result<()> {
                Ok(())
            }
        }
        let slow = Slow(Default::default());
        let mut running = Running::new();
        running.copy("gate", &b"last words\n"[..], slow.clone());
        running.end_processes();
        write_last("the reason\n".to_string(), slow.clone());
        let got = slow.0.lock().unwrap().clone();
        assert_eq!(got, b"sealab-tether gate: last words\nthe reason\n");
    }

    #[test]
    fn the_reference_states_the_most_threads_of_each_process() {
        use crate::{limits, opener, resolver};
        let file = concat!(env!("CARGO_MANIFEST_DIR"), "/docs/reference.md");
        let text = std::fs::read_to_string(file).unwrap();
        let openings = limits::MAX_CONNECTIONS;
        // The threads that live as long as the process, and then the bound of
        // each kind that comes and goes.
        for (name, most) in [
            // `obey`, the sends, the log, two `accept`, two `datagrams`, the
            // strays and the sweep; a look and a connect for a peer.
            ("gate", 9 + 2 * openings),
            // `serve`, `closes`, the sends, `answers` and `flows`; the pool,
            // and the connections of peers.
            (
                "opener",
                5 + openings + opener::MAX_QUESTIONS + openings.div_ceil(2),
            ),
            // `serve`; two for a connection, from a pool; one for a flow.
            ("mover", 1 + 2 * openings + openings + opener::OVER),
            ("resolver", 1 + resolver::MAX_QUESTIONS),
            // The first thread and that of the signals; for each process the
            // wait, the copy of its last words and the read of its report.
            ("`sealab-tether up`", 2 + 3 * ALL.len()),
        ] {
            let shown = match most {
                0..=999 => most.to_string(),
                _ => format!("{},{:03}", most / 1000, most % 1000),
            };
            let row = format!("| {name} | {shown}");
            assert!(text.contains(&row), "the reference lacks: {row}");
        }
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
}
