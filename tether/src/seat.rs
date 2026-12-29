//! The seat of podman's monitor: the parent of a task and of its network.
//!
//! `podman --conmon sealab-tether run --detach` starts the tether where it
//! would start `conmon`, with the monitor's line, whose first word is
//! `--api-version`, and two pipes by number. The tether that stays is the
//! parent of the task's first process, holds the task's streams as pipes of its
//! own, and starts the task's network as its child. What the line does not say
//! comes in variables of the unit.
//!
//! With `SEALAB_TETHER_CALLER` the task is attached. The tether connects to the
//! socket at that path, sends each byte of both streams there after its file,
//! and gives the task the input that comes back, as `caller` says. When that
//! path is the path of `SEALAB_TETHER_LINKER`, the Linker hands the tether the
//! connection on the connection of its start, and the tether also sends the
//! task's status there.
//!
//! With `SEALAB_TETHER_SERVE` the task is attached too, and the other two
//! variables count for nothing. The variable holds the number of a listening
//! socket that the tether inherits, and `serve` takes the client's connection
//! from the delivery on it.
//!
//! It keeps the two files as `streams` says. A status of the
//! tether is the task's status, or 1 for a start that failed, or 2 for a line
//! that it cannot read. A fault while the task runs is a SIGKILL to itself.
//!
//! Its standard error is the unit's, which is the file of the task's standard
//! error, open for appending. So the tether's own words are there, and those of
//! `up`, beside the task's bytes. Each line of the tether begins with
//! `sealab: `.
//!
//! It confines itself after it has given podman the task's pid, as `confine`
//! says. It starts no program after the runtime.

#![forbid(unsafe_code)]

use crate::caller::Caller;
use crate::confine::{self, Who};
use crate::handed;
use crate::log::{self, Tail, CHUNK};
use crate::streams::{self, Streams, PIPES_WAIT};
use crate::{processes, serve, sys, up};
use std::ffi::{CString, OsStr, OsString};
use std::fs::{self, File, OpenOptions};
use std::io::{self, PipeReader, Read, Seek, SeekFrom, Write};
use std::os::fd::{AsFd, AsRawFd, OwnedFd, RawFd};
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::os::unix::fs::OpenOptionsExt;
use std::os::unix::net::UnixDatagram;
use std::os::unix::process::{CommandExt, ExitStatusExt};
use std::path::{Path, PathBuf};
use std::process::{Command, ExitStatus, Stdio};
use std::time::{Duration, Instant};

/// What `--version` says. The first line has the form of `conmon`'s. It is
/// believed that podman takes no monitor without it, or with a version that is
/// too old, and reads no further. `sealab host install` asks for the other
/// two lines: the second says that the tether connects to the caller of an
/// attached task, and the third that it takes a caller that the Linker hands
/// it.
pub const VERSION: &str =
    "conmon version 2.1.13\ncaller: SEALAB_TETHER_CALLER\nhanded: SEALAB_TETHER_LINKER\n";

/// The names of the variables that say what the line does not: the table of
/// "What the seat does" in `docs/reference.md`, which a test holds to this
/// block.
pub mod var {
    macro_rules! block {
        ($($(#[$doc:meta])* $name:ident = $text:literal;)*) => {
            $($(#[$doc])* pub const $name: &str = $text;)*
            /// Each name of the block.
            #[cfg(test)]
            pub const ALL: &[&str] = &[$($name),*];
        };
    }

    block! {
        STDOUT = "SEALAB_TETHER_STDOUT";
        STDOUT_KEEP = "SEALAB_TETHER_STDOUT_KEEP";
        STDERR = "SEALAB_TETHER_STDERR";
        STDERR_KEEP = "SEALAB_TETHER_STDERR_KEEP";
        NOTIFY = "SEALAB_TETHER_NOTIFY";
        ALLOW = "SEALAB_TETHER_ALLOW";
        AT = "SEALAB_TETHER_AT";
        FACTS = "SEALAB_TETHER_FACTS";
        FACTS_KEEP = "SEALAB_TETHER_FACTS_KEEP";
        CALLER = "SEALAB_TETHER_CALLER";
        LINKER = "SEALAB_TETHER_LINKER";
        SERVE = "SEALAB_TETHER_SERVE";
        /// The id of a served task, which the tether gives in `ACCEPT`.
        TASK = "SEALAB_TETHER_TASK";
        /// What the island serves, such as the realm and the name of its task,
        /// for a reader of a process list.
        FOR = "SEALAB_TETHER_FOR";
    }
}

/// How long the facts have to end after the task.
const NETWORK_WAIT: Duration = Duration::from_secs(5);

/// How long a task has after the end of its caller's connection, from the
/// SIGTERM to the SIGKILL. Process 1 of a task ignores a SIGTERM that it has no
/// handler for.
const LEFT_WAIT: Duration = Duration::from_secs(10);

/// How long a full receiver has after the task, when a SIGTERM has come.
const STOP_WAIT: Duration = Duration::from_secs(2);

/// What the tether says of a network that ends under a task.
const LOST: &str = "the network of this task ended, so the task ends";

/// The most bytes of the runtime's words that the message of a failed start
/// holds.
pub const SAID: usize = 4096;

/// The monitor's options that take a value, by `conmon --help` of 2.1.13: the
/// short name, when there is one, and the long one.
const VALUE: [(&str, &str); 26] = [
    ("", "--api-version"),
    ("-b", "--bundle"),
    ("-c", "--cid"),
    ("-P", "--conmon-pidfile"),
    ("-p", "--container-pidfile"),
    ("-u", "--cuuid"),
    ("", "--exit-command"),
    ("", "--exit-command-arg"),
    ("", "--exit-delay"),
    ("", "--exit-dir"),
    ("", "--log-level"),
    ("-l", "--log-path"),
    ("", "--log-size-max"),
    ("", "--log-global-size-max"),
    ("", "--log-tag"),
    ("-n", "--name"),
    ("-r", "--runtime"),
    ("", "--runtime-arg"),
    ("", "--runtime-opt"),
    ("", "--sdnotify-socket"),
    ("", "--socket-dir-path"),
    ("-T", "--timeout"),
    ("", "--persist-dir"),
    ("", "--exec-process-spec"),
    ("", "--seccomp-notify-socket"),
    ("", "--seccomp-notify-plugins"),
];

/// What the tether uses of the monitor's line.
#[derive(Debug, Default)]
struct Line {
    id: OsString,
    runtime: OsString,
    bundle: OsString,
    pidfile: PathBuf,
    exit_dir: PathBuf,
    conmon_pidfile: PathBuf,
    systemd_cgroup: bool,
    runtime_args: Vec<OsString>,
}

fn parse(args: &[OsString]) -> Result<Line, String> {
    let mut line = Line::default();
    let mut words = args.iter();
    while let Some(word) = words.next() {
        let bytes = word.as_bytes();
        let joined = bytes
            .starts_with(b"--")
            .then(|| bytes.iter().position(|byte| *byte == b'='))
            .flatten();
        let name = &bytes[..joined.unwrap_or(bytes.len())];
        if name == b"-s" || name == b"--systemd-cgroup" {
            line.systemd_cgroup = true;
            continue;
        }
        let Some((_, long)) = VALUE.iter().find(|(short, long)| {
            name == long.as_bytes() || (!short.is_empty() && name == short.as_bytes())
        }) else {
            continue;
        };
        let value = match joined {
            Some(at) => OsStr::from_bytes(&bytes[at + 1..]),
            None => words
                .next()
                .ok_or_else(|| format!("\"sealab-tether {long}\" takes a value"))?,
        }
        .to_os_string();
        match *long {
            "--api-version" if value != "1" => {
                return Err(format!(
                    "sealab-tether takes --api-version 1, not \"{}\"",
                    value.to_string_lossy()
                ));
            }
            "--exec-process-spec" => {
                return Err("sealab-tether is no monitor of \"podman exec\"".to_string());
            }
            "--cid" => line.id = value,
            "--runtime" => line.runtime = value,
            "--bundle" => line.bundle = value,
            "--container-pidfile" => line.pidfile = value.into(),
            "--exit-dir" => line.exit_dir = value.into(),
            "--conmon-pidfile" => line.conmon_pidfile = value.into(),
            "--runtime-arg" => line.runtime_args.push(value),
            _ => {}
        }
    }
    for (name, value) in [
        ("--cid", line.id.as_os_str()),
        ("--runtime", &line.runtime),
        ("--bundle", &line.bundle),
        ("--container-pidfile", line.pidfile.as_os_str()),
        ("--exit-dir", line.exit_dir.as_os_str()),
        ("--conmon-pidfile", line.conmon_pidfile.as_os_str()),
    ] {
        if value.is_empty() {
            return Err(format!("the monitor's line has no {name}"));
        }
    }
    Ok(line)
}

/// The number that the variable `name` holds.
fn pipe_number(name: &str) -> Result<RawFd, String> {
    std::env::var(name)
        .ok()
        .and_then(|number| number.parse().ok())
        .ok_or_else(|| format!("{name} holds no number of a descriptor"))
}

/// Takes the start pipe and the sync pipe of podman. It refuses one number for
/// both before it takes the second, so each number has one owner.
fn pipes() -> Result<(OwnedFd, OwnedFd), String> {
    let take = |name, number| {
        sys::inherited(number).map_err(|error| format!("{name} is {number}: {error}"))
    };
    let ready = pipe_number("_OCI_STARTPIPE")?;
    let ready_fd = take("_OCI_STARTPIPE", ready)?;
    let sync = pipe_number("_OCI_SYNCPIPE")?;
    if sync == ready {
        return Err(format!(
            "_OCI_STARTPIPE and _OCI_SYNCPIPE hold the same descriptor {ready}"
        ));
    }
    let sync_fd = take("_OCI_SYNCPIPE", sync)?;
    Ok((ready_fd, sync_fd))
}

/// Takes the listening socket of a served task, when `SEALAB_TETHER_SERVE`
/// names one. `taken` holds the descriptors that have an owner.
fn listener(taken: [RawFd; 2]) -> Result<Option<OwnedFd>, String> {
    let name = var::SERVE;
    if std::env::var_os(name).is_none() {
        return Ok(None);
    }
    let number = pipe_number(name)?;
    if taken.contains(&number) {
        return Err(format!("{name} holds the descriptor {number} of a pipe"));
    }
    sys::inherited(number)
        .map(Some)
        .map_err(|error| format!("{name} is {number}: {error}"))
}

/// The id of a served task, in the form that the protocol takes.
fn task_id() -> Result<String, String> {
    let id = variable(var::TASK)?;
    let id = id.to_str().filter(|id| {
        (1..=32).contains(&id.len())
            && id
                .bytes()
                .all(|byte| byte.is_ascii_lowercase() || byte.is_ascii_digit())
    });
    id.map(str::to_string)
        .ok_or_else(|| format!("{} holds no id of a task", var::TASK))
}

/// The last bytes of the file of standard error, one frame of them at most.
fn log_end() -> Vec<u8> {
    let read = || -> io::Result<Vec<u8>> {
        let mut file = File::open(std::env::var_os(var::STDERR).unwrap_or_default())?;
        let size = file.metadata()?.len();
        file.seek(SeekFrom::Start(size.saturating_sub(CHUNK as u64)))?;
        let mut bytes = Vec::new();
        file.take(CHUNK as u64).read_to_end(&mut bytes)?;
        Ok(bytes)
    };
    read().unwrap_or_default()
}

/// The line `ready` in the bytes of `up`, however the reads cut it.
#[derive(Default)]
struct Ready {
    /// The bytes of the line that have come, and `None` within another line.
    at: Option<usize>,
    seen: bool,
}

impl Ready {
    const LINE: &'static [u8] = b"ready\n";

    fn take(&mut self, bytes: &[u8]) {
        for byte in bytes {
            if self.seen {
                return;
            }
            self.at = match self.at {
                Some(at) if *byte == Ready::LINE[at] => {
                    self.seen = at + 1 == Ready::LINE.len();
                    Some(at + 1)
                }
                _ => (*byte == b'\n').then_some(0),
            };
        }
    }
}

/// The facts of the task's network: the file that keeps their end, and whether
/// `up` has said that the network stands.
pub struct Facts {
    file: Tail,
    ready: Ready,
}

impl Facts {
    pub fn take(&mut self, bytes: &[u8], errors: &mut impl Write) {
        self.file.take(bytes, errors);
        self.ready.take(bytes);
    }
}

/// The variables of a task with tethers.
struct Network {
    allow: OsString,
    at: OsString,
    facts: PathBuf,
    facts_keep: u64,
}

fn variable(name: &str) -> Result<OsString, String> {
    std::env::var_os(name).ok_or_else(|| format!("{name} is not set"))
}

fn keep(name: &str) -> Result<u64, String> {
    let text = variable(name)?;
    text.to_str().and_then(log::bytes).ok_or_else(|| {
        format!(
            "{name} takes a whole number of bytes from {} to {}, not \"{}\"",
            log::KEEP.start(),
            log::KEEP.end(),
            text.to_string_lossy()
        )
    })
}

fn open(path: &Path) -> Result<File, String> {
    log::open(path).map_err(|error| format!("cannot open {}: {error}", path.display()))
}

/// The variables of the network: all four, or none.
fn network() -> Result<Option<Network>, String> {
    let names = [var::ALLOW, var::AT, var::FACTS, var::FACTS_KEEP];
    if names.iter().all(|name| std::env::var_os(name).is_none()) {
        return Ok(None);
    }
    let [allow, at, facts, facts_keep] = names;
    Ok(Some(Network {
        allow: variable(allow)?,
        at: variable(at)?,
        facts: variable(facts)?.into(),
        facts_keep: keep(facts_keep)?,
    }))
}

/// What a start has made, which a failed start takes back and speaks of.
#[derive(Default)]
struct Start {
    streams: Option<Streams>,
    /// `up`, while this process has not reaped it.
    up: Option<u32>,
    /// The Linker that handed the tether the caller.
    linker: Option<handed::Linker>,
    /// The listening socket of a served task, until its delivery.
    serve: Option<OwnedFd>,
}

/// The path of the Linker that hands the tether the connection to the caller,
/// when one does.
fn handed_by() -> Option<OsString> {
    let caller = std::env::var_os(var::CALLER)?;
    (Some(&caller) == std::env::var_os(var::LINKER).as_ref()).then_some(caller)
}

/// Connects to the caller of an attached task, and gives the task's end of the
/// pipe of its standard input. A task with no caller is not attached, and a
/// handed caller comes later.
fn attach() -> Result<Option<(Caller, PipeReader)>, String> {
    let Some(path) = std::env::var_os(var::CALLER).filter(|_| handed_by().is_none()) else {
        return Ok(None);
    };
    Caller::connect(&path).map(Some).map_err(|error| {
        let path = path.to_string_lossy();
        format!("cannot connect to the caller at \"{path}\": {error}")
    })
}

/// A task that podman knows of.
struct Started {
    task: u32,
    exit_dir: File,
}

/// Says one line of the tether's own on its standard error, in one write, so
/// that no other writer of the file cuts it.
pub fn say(what: &str) {
    let _ = io::stderr().write_all(format!("sealab: {what}\n").as_bytes());
}

/// Ends a line that the tether cannot read.
fn fail(what: &str) -> ! {
    say(what);
    std::process::exit(processes::USAGE)
}

/// Tells systemd that this process is the unit's main process and that the unit
/// is ready, and waits until systemd has taken that, as `sd_notify_barrier`
/// does: systemd closes the descriptor of a `BARRIER=1` when it has read each
/// message before it.
fn tell_systemd(socket: &OsStr) -> io::Result<()> {
    let sender = UnixDatagram::unbound()?;
    sender.connect_addr(&up::address(socket)?)?;
    let main = format!("MAINPID={}\nREADY=1", std::process::id());
    sys::send(sender.as_fd(), main.as_bytes(), &[])?;
    let (barrier, end) = io::pipe()?;
    sys::send(sender.as_fd(), b"BARRIER=1", &[end.as_fd()])?;
    // systemd holds the one end of writing now.
    drop(end);
    while !sys::wait_readable([Some(barrier.as_fd())], None)?[0] {}
    Ok(())
}

fn step(name: &'static str) -> impl Fn(io::Error) -> String {
    move |error| format!("cannot {name}: {error}")
}

/// True when `up` has ended, which reaps it.
fn reap_up(up: &mut Option<u32>) -> Result<bool, String> {
    if let Some(pid) = *up {
        if sys::ended_child(Some(pid))
            .map_err(step("wait for the network"))?
            .is_some()
        {
            *up = None;
            return Ok(true);
        }
    }
    Ok(false)
}

/// The command that is `up`: the tether itself.
fn up_command() -> Command {
    // A test puts a script in the place of `up`. No release build has the seam.
    #[cfg(debug_assertions)]
    if let Some(script) = std::env::var_os("SEALAB_TETHER_TEST_UP") {
        let mut command = Command::new("/bin/sh");
        command.arg(script);
        return command;
    }
    let mut command = Command::new("/proc/self/exe");
    command.arg0("sealab-tether");
    command
}

/// Starts `up`, whose facts come by the third pipe, and waits until it says
/// that the network stands.
fn start_network(network: &Network, start: &mut Start, mask: sys::Mask) -> Result<(), String> {
    let file = open(&network.facts)?;
    let (facts, facts_end) = io::pipe().map_err(step("make a pipe"))?;
    let streams = start.streams.as_mut().expect("the streams are made");
    streams.pipes[2] = Some(facts);
    streams.facts = Some(Facts {
        file: Tail::new(
            file,
            &network.facts,
            network.facts_keep,
            sys::punch_hole,
            &mut io::stderr(),
        ),
        ready: Ready {
            at: Some(0),
            seen: false,
        },
    });
    let mut command = up_command();
    command
        .arg("up")
        .arg("--allow")
        .arg(&network.allow)
        .args(["--facts", "/dev/stdout", "--at"])
        .arg(&network.at)
        .stdin(Stdio::null())
        .stdout(facts_end)
        // systemd hears of this unit from the tether alone.
        .env_remove("NOTIFY_SOCKET");
    sys::hold_back_in_child(&mut command, mask);
    start.up = Some(command.spawn().map_err(step("start the network"))?.id());
    // It holds the ends of writing that this process gave.
    drop(command);
    while !streams.facts.as_ref().is_some_and(|facts| facts.ready.seen) {
        // An `up` with no pipe says no `ready`, however long it runs.
        if reap_up(&mut start.up)? || streams.pipes[2].is_none() {
            return Err("the network ended before it was ready".to_string());
        }
        streams.pass(None)?;
    }
    Ok(())
}

/// Steps 3 to 8 of the start. An error is a failed start.
fn begin(line: &Line, start: &mut Start, sync: &mut File) -> Result<Started, String> {
    sys::adopt_orphans().map_err(step("adopt the task's processes"))?;
    let (signals, mask) = sys::take_signals().map_err(step("take the signals"))?;
    // The file gives the pid to a caller that can signal it at once, so the
    // signals are held back before it.
    fs::write(&line.conmon_pidfile, std::process::id().to_string()).map_err(|error| {
        let name = line.conmon_pidfile.display();
        format!("cannot write the pidfile {name}: {error}")
    })?;

    let stderr_path = PathBuf::from(variable(var::STDERR)?);
    let stderr = open(&stderr_path)?;
    let stderr_keep = keep(var::STDERR_KEEP)?;
    let stdout_path = PathBuf::from(variable(var::STDOUT)?);
    let stdout = open(&stdout_path)?;
    let stdout_keep = keep(var::STDOUT_KEEP)?;
    let network = network()?;
    let notify = variable(var::NOTIFY)?;
    // A kernel that cannot confine starts no task.
    confine::supported()?;
    let exit_dir = OpenOptions::new()
        .read(true)
        .custom_flags(libc::O_PATH | libc::O_DIRECTORY)
        .open(&line.exit_dir)
        .map_err(|error| format!("cannot open {}: {error}", line.exit_dir.display()))?;
    // A tether that ended within its write left this, and the end makes the file
    // anew. The rename of the end replaces the file of the status itself.
    let left = line.exit_dir.join(part(&line.id));
    match fs::remove_file(&left) {
        Err(error) if error.kind() != io::ErrorKind::NotFound => {
            return Err(format!("cannot remove {}: {error}", left.display()));
        }
        _ => {}
    }
    let (mut streams, result_end, log_end) = Streams::new(
        (stdout, &stdout_path, stdout_keep),
        (stderr, &stderr_path, stderr_keep),
        signals,
    )
    .map_err(step("make the two streams"))?;
    let mut input = None;
    let serving = start.serve.is_some();
    let attached = if serving { None } else { attach()? };
    if let Some((caller, pipe)) = attached {
        streams.caller = Some(caller);
        input = Some(pipe);
    }
    start.streams = Some(streams);
    // A handed caller is in place before the task runs.
    if let Some(path) = handed_by().filter(|_| !serving) {
        let handed = handed::take(&path)?;
        start.linker = Some(handed.linker);
        let (caller, pipe) =
            Caller::handed(handed.caller, &handed.early).map_err(step("take the caller"))?;
        start.streams.as_mut().expect("the streams are made").caller = Some(caller);
        input = Some(pipe);
    }
    // So is a served client, before the runtime: each failure from here
    // reaches it as frames.
    if let Some(listener) = start.serve.take() {
        let (client, early) = serve::take(listener, &task_id()?)?;
        let (caller, pipe) = Caller::served(client, &early).map_err(step("take the client"))?;
        start.streams.as_mut().expect("the streams are made").caller = Some(caller);
        input = Some(pipe);
    }

    if let Some(network) = &network {
        start_network(network, start, mask)?;
    }

    let mut command = Command::new(&line.runtime);
    if line.systemd_cgroup {
        command.arg("--systemd-cgroup");
    }
    command
        .args(&line.runtime_args)
        .args(["create", "--bundle"])
        .arg(&line.bundle)
        .arg("--pid-file")
        .arg(&line.pidfile)
        .arg(&line.id)
        .stdout(result_end)
        .stderr(log_end);
    // With no caller, the task has the standard input of the tether.
    if let Some(input) = input {
        command.stdin(input);
    }
    sys::hold_back_in_child(&mut command, mask);
    // The runtime alone holds the pipe of standard error until the task runs.
    let streams = start.streams.as_mut().expect("the streams are made");
    streams.words = Some(Vec::new());
    let mut runtime = command.spawn().map_err(step("start the runtime"))?;
    // It holds the ends of writing of both pipes, and the task's end of its
    // input.
    drop(command);
    let status = loop {
        if let Some(status) = runtime.try_wait().map_err(step("wait for the runtime"))? {
            break status;
        }
        streams.pass(None)?;
    };
    if !status.success() {
        streams.drain()?;
        return Err(format!("the runtime failed: {status}"));
    }
    streams.words = None;

    let task = streams::watched(&line.pidfile)?;
    if reap_up(&mut start.up)? {
        return Err(LOST.to_string());
    }
    // After each step that can fail: systemd holds the unit as started from here.
    // And before podman has the task, which can end at once.
    tell_systemd(&notify).map_err(|error| {
        let socket = notify.to_string_lossy();
        format!("cannot tell systemd at \"{socket}\": {error}")
    })?;
    writeln!(sync, "{}", serde_json::json!({ "data": task })).map_err(step("tell podman"))?;
    streams.caller.iter_mut().for_each(Caller::started);
    Ok(Started { task, exit_dir })
}

/// Says why there is no task, and tells podman.
fn refuse(start: &mut Start, sync: &mut File, what: &str) {
    let mut message = what.to_string();
    if let Some(streams) = &mut start.streams {
        // What the pipes hold comes before the reason.
        let _ = streams.drain();
        let said = streams.caller.as_ref().and_then(Caller::said);
        if let Some((linker, said)) = start.linker.as_ref().zip(said) {
            linker.failed(said);
        }
        // The words of a runtime that failed. The file of standard error has
        // them, so the tether's line does not. It is believed that podman takes
        // its own status from them, such as 126 and 127.
        let words = streams.words.take().unwrap_or_default();
        let words = String::from_utf8_lossy(&words);
        if !words.trim_end().is_empty() {
            message = format!("{what}: {}", words.trim_end());
        }
    }
    say(what);
    // Only the tether writes to a served client. The log has its line now.
    let caller = start.streams.as_mut().and_then(|s| s.caller.as_mut());
    if let Some(caller) = caller.filter(|caller| caller.is_served()) {
        caller.fail_start(&log_end(), PIPES_WAIT);
    }
    let _ = writeln!(
        sync,
        "{}",
        serde_json::json!({ "data": -1, "message": message })
    );
    if let Some(up) = start.up {
        sys::kill(up, sys::SIGTERM);
    }
}

/// The name under which the end writes the status, before its rename.
fn part(id: &OsStr) -> OsString {
    let mut part = OsString::from(".");
    part.push(id);
    part
}

/// Step 9 and the end. It gives the status with which the tether exits. An
/// error is a fault of the tether.
fn hold(
    line: &Line,
    started: Started,
    streams: &mut Streams,
    mut up: Option<u32>,
) -> Result<i32, String> {
    let Started { task, exit_dir } = started;
    let who = Who::Seat {
        task,
        up,
        exit: exit_dir.as_raw_fd(),
        attached: streams.caller.is_some(),
    };
    confine::confine(who, &[], false)?;

    let wait = step("wait for the task's process");
    let mut status = None;
    let mut stopped = false;
    let mut killed = false;
    // When the SIGKILL of a task whose caller has left is due.
    let mut kill_at = None;
    let mut task_end = None;
    let mut pipes_bound = None;
    let mut facts_bound = None;
    let status = loop {
        // The connection of an attached task has ended.
        let lost = streams.caller.as_ref().is_some_and(Caller::lost);
        // The next moment at which the tether acts with nothing to wake it.
        let mut next = None;
        if status.is_none() {
            let had_network = up.is_some();
            status = streams::reap(task, |pid| {
                if up == Some(pid) {
                    up = None;
                }
            })
            .map_err(&wait)?;
            if status.is_some() {
                task_end = Some(Instant::now());
                pipes_bound = Some(Instant::now() + PIPES_WAIT);
            } else if had_network && up.is_none() {
                streams.drain()?;
                return Err(LOST.to_string());
            } else {
                if (streams.stop || lost) && !stopped {
                    sys::kill(task, sys::SIGTERM);
                    stopped = true;
                    if !streams.stop {
                        say("the call ended; the task is stopped");
                    }
                }
                if lost && !killed {
                    let at = *kill_at.get_or_insert_with(|| Instant::now() + LEFT_WAIT);
                    if Instant::now() < at {
                        next = Some(at);
                    } else {
                        sys::kill(task, sys::SIGKILL);
                        killed = true;
                    }
                }
            }
        }
        if let Some(status) = status {
            reap_up(&mut up)?;
            // A stop does not wait for a receiver that does not take the rest.
            let caller = streams.caller.as_mut().filter(|caller| !caller.lost());
            if let Some((caller, end)) = caller.zip(task_end).filter(|_| streams.stop) {
                if end.elapsed() < STOP_WAIT {
                    next = Some(end + STOP_WAIT);
                } else {
                    caller.drop_connection();
                }
            }
            // The network stands until both pipes have ended.
            let bound = if !streams.ended() {
                // A pipe that the tether does not read cannot end.
                let late = "a pipe did not end within 2 seconds of the task's process";
                pipes_bound.filter(|_| !streams.full()).map(|at| (at, late))
            } else {
                let bound = *facts_bound.get_or_insert_with(|| {
                    if let Some(up) = up {
                        sys::kill(up, sys::SIGTERM);
                    }
                    Instant::now() + NETWORK_WAIT
                });
                if up.is_some() || streams.pipes[2].is_some() {
                    let late = "the facts of the network did not end within 5 seconds";
                    Some((bound, late))
                } else if !streams.full() {
                    // A handed caller gets the status after both streams.
                    let told = status_frame(status, streams.stop);
                    let caller = streams.caller.as_mut();
                    if caller.is_some_and(|caller| caller.queue_status(&told)) {
                        continue;
                    }
                    break status;
                } else {
                    None
                }
            };
            if let Some((at, late)) = bound {
                if at <= Instant::now() {
                    return Err(late.to_string());
                }
                next = Some(next.map_or(at, |next: Instant| next.min(at)));
            }
        }
        let full = streams.full();
        streams.pass(next.map(|at| at.saturating_duration_since(Instant::now())))?;
        // The time for the pipes to end starts anew after a wait for the
        // receiver.
        if full && status.is_some() {
            pipes_bound = Some(Instant::now() + PIPES_WAIT);
        }
    };

    // Other writers append to the file of standard error, and a task that says
    // nothing there trims none of their bytes.
    streams.log.trim(&mut io::stderr());
    let status = code(status);
    let name = |name: Vec<u8>| CString::new(name).map_err(|_| "the id holds a zero".to_string());
    let id = line.id.as_bytes();
    let part = name(part(&line.id).into_vec())?;
    let whole = name(id.to_vec())?;
    sys::create_at(exit_dir.as_fd(), &part)
        .and_then(|mut file| file.write_all(status.to_string().as_bytes()))
        .and_then(|()| sys::rename_at(exit_dir.as_fd(), &part, &whole))
        .map_err(step("write the status"))?;
    Ok(status)
}

/// The task's exit status, as the unit's status says it.
fn code(status: ExitStatus) -> i32 {
    status
        .code()
        .unwrap_or_else(|| 128 + status.signal().unwrap_or(0))
}

/// The status frame's payload: the state by the words of the Runner, and the
/// exit status. `stopped` says that a stop ended the task.
fn status_frame(status: ExitStatus, stopped: bool) -> Vec<u8> {
    let code = code(status);
    let state = match () {
        () if stopped => "stopped",
        () if code == 0 => "exited",
        () => "failed",
    };
    serde_json::json!({ "state": state, "exit_code": code })
        .to_string()
        .into_bytes()
}

/// The tether in the monitor's seat. `args` is the whole line.
pub fn main(args: &[OsString]) -> i32 {
    let line = parse(args).unwrap_or_else(|what| fail(&what));
    // Each argument is read, and no thread runs yet.
    processes::show_row(None);
    let (ready, sync) = pipes().unwrap_or_else(|what| fail(&what));
    let numbers = [ready.as_raw_fd(), sync.as_raw_fd()];
    let serve = listener(numbers).unwrap_or_else(|what| fail(&what));
    let mut sync = File::from(sync);
    // podman sends one byte when it has placed this process. Then the first
    // process ends, and the one that stays goes on.
    let left = File::from(ready)
        .read_exact(&mut [0])
        .map_err(step("read the start pipe"))
        .and_then(|()| sys::leave_parent().map_err(step("leave the first process")));
    if let Err(what) = left {
        say(&what);
        return 1;
    }

    let mut start = Start {
        serve,
        ..Start::default()
    };
    let started = match begin(&line, &mut start, &mut sync) {
        Ok(started) => started,
        Err(what) => {
            refuse(&mut start, &mut sync, &what);
            return 1;
        }
    };
    drop(sync);
    let mut streams = start.streams.expect("a task has streams");
    // Before the confinement, whose filter has no `getpid`.
    let own = std::process::id();
    hold(&line, started, &mut streams, start.up).unwrap_or_else(|what| {
        say(&what);
        let caller = streams.caller.as_mut();
        if let Some(caller) = caller.filter(|caller| caller.is_served()) {
            caller.fault(&what, PIPES_WAIT);
        }
        sys::kill(own, sys::SIGKILL);
        // The signal has ended the process before this.
        std::process::abort()
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::BTreeSet;

    fn reference() -> String {
        let file = concat!(env!("CARGO_MANIFEST_DIR"), "/docs/reference.md");
        fs::read_to_string(file).unwrap()
    }

    #[test]
    fn the_reference_has_the_variables_of_the_seat_and_no_other() {
        let text = reference();
        let section = text.split_once("\n## What the seat does\n").unwrap().1;
        let section = section.split("\n#").next().unwrap();
        // The names in backticks in the first column.
        let table: BTreeSet<&str> = section
            .lines()
            .filter(|line| line.starts_with("| `"))
            .flat_map(|row| row.split('|').nth(1).unwrap().split('`').skip(1).step_by(2))
            .collect();
        assert_eq!(table, var::ALL.iter().copied().collect());
    }

    #[test]
    fn the_reference_states_the_numbers_and_the_lines_of_the_seat() {
        use crate::caller::{MOST, STDERR, STDIN, STDOUT};
        use crate::processes::TEXT_MOST;
        let text = reference();
        let (least, most) = (log::KEEP.start(), log::KEEP.end());
        let ready = std::str::from_utf8(Ready::LINE).unwrap();
        let ready = ready.strip_suffix('\n').unwrap();
        let lines: Vec<&str> = VERSION.lines().collect();
        let (last, first) = lines.split_last().unwrap();
        let version = format!("{}` and `{last}", first.join("`, `"));
        assert_eq!(MOST % (1 << 20), 0, "the reference states whole MiB");
        let input = MOST >> 20;
        for part in [
            format!("A bound is a whole number of bytes from {least} to {most}."),
            format!("| {STDOUT} | the tether | bytes of standard output,"),
            format!("| {STDERR} | the tether | bytes of standard error,"),
            format!("| {STDIN} | the caller | bytes of standard input, at most {input} MiB;"),
            format!("printable ASCII of at most {TEXT_MOST} bytes"),
            format!("waits for the line `{ready}`."),
            format!("prints three lines, `{version}`."),
        ] {
            assert!(text.contains(&part), "the reference lacks: {part}");
        }
    }

    #[test]
    fn the_version_names_the_variable_of_a_handed_caller() {
        let line = format!("handed: {}", var::LINKER);
        assert!(VERSION.lines().any(|l| l == line), "{VERSION:?}");
    }

    #[test]
    fn ready_is_a_whole_line_however_the_reads_cut_it() {
        let seen = |reads: &[&str]| {
            let mut ready = Ready {
                at: Some(0),
                seen: false,
            };
            for read in reads {
                ready.take(read.as_bytes());
            }
            ready.seen
        };
        assert!(seen(&["ready\n"]));
        assert!(seen(&["{}\n", "rea", "dy", "\n{}\n"]));
        assert!(!seen(&["ready"]));
        assert!(!seen(&["not ready\n"]));
        assert!(!seen(&["readyx\n"]));
    }
}
