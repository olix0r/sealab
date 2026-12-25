//! `rasta up`: one island, at a file that the caller names.
//!
//! It starts no container and knows none. The caller gives the file to its
//! container runtime as a network namespace, and ends the container when
//! `rasta up` ends.

#![forbid(unsafe_code)]

use crate::claim;
use crate::processes::{self, Event, Plan, Running, Stop, FAILED, GATE, USAGE, WHO};
use crate::sys;
use std::ffi::{OsStr, OsString};
use std::fs::File;
use std::io::{self, Write};
use std::os::fd::AsFd;
use std::os::linux::net::SocketAddrExt;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::{MetadataExt, OpenOptionsExt};
use std::os::unix::net::{SocketAddr, UnixDatagram};
use std::path::{Path, PathBuf};
use std::time::Duration;

const FORM: &str = "rasta up [--allow A]... [--facts FILE] --at PATH";

/// What the name of the lock of a `PATH` has after the name of `PATH`.
const LOCK: &str = ".lock";

/// How long the reader of `NOTIFY_SOCKET` has to make room for one message.
const NOTIFY_WAIT: Duration = Duration::from_secs(5);

#[derive(Debug, PartialEq, Eq)]
pub struct Up {
    plan: Plan,
    /// The file that the island is bound to.
    at: PathBuf,
}

/// Reads the arguments after `up`. An error is one line for standard error.
fn parse(args: &[OsString]) -> Result<Up, String> {
    let mut plan = Plan::default();
    let mut at = None;
    let mut words = args.iter();
    while let Some(option) = words.next() {
        let name = option.to_str().unwrap_or("");
        if !["--allow", "--facts", "--at"].contains(&name) {
            return Err(format!(
                "\"{}\" is no option of \"rasta up\": {FORM}",
                option.to_string_lossy()
            ));
        }
        let value = words
            .next()
            .ok_or_else(|| format!("a value follows \"{name}\""))?;
        match name {
            "--allow" => plan.allow(value)?,
            "--facts" => plan.facts = Some(PathBuf::from(value)),
            _ if at.is_some() => return Err("\"--at\" names two files".to_string()),
            _ => at = Some(PathBuf::from(value)),
        }
    }
    let at = at.ok_or_else(|| format!("\"--at PATH\" names the file of the island: {FORM}"))?;
    let shown = at.display();
    if !at.is_absolute() {
        return Err(format!("\"--at {shown}\": the path is not absolute"));
    }
    let text = at.as_os_str().as_bytes();
    if at.file_name().is_none() || text.ends_with(b"/") || text.ends_with(b"/.") {
        return Err(format!("\"--at {shown}\": the path names no file"));
    }
    // The island there would replace the lock of another path.
    if text.ends_with(LOCK.as_bytes()) {
        return Err(format!(
            "\"--at {shown}\": a name that ends in \"{LOCK}\" is that of a lock"
        ));
    }
    Ok(Up { plan, at })
}

/// The lock of one `PATH`: the file `PATH.lock`, which one living `rasta up`
/// holds. The kernel frees the lock of one that it kills, and the file stays
/// for the next one to take. No process of rasta gets the descriptor.
struct Lock {
    path: PathBuf,
    file: File,
}

impl Lock {
    /// Takes the lock of `at`. It waits for no other holder.
    fn take(at: &Path) -> Result<Lock, String> {
        let mut path = at.as_os_str().to_os_string();
        path.push(LOCK);
        let path = PathBuf::from(path);
        let shown = path.display();
        let failed = |e: io::Error| format!("{shown}: {e}");
        loop {
            let file = std::fs::OpenOptions::new()
                .write(true)
                .create(true)
                .truncate(false)
                .mode(0o600)
                .custom_flags(libc::O_NOFOLLOW | libc::O_CLOEXEC | libc::O_NONBLOCK)
                .open(&path)
                .map_err(failed)?;
            // The end removes the file, so it is one that rasta can have made.
            let found = file.metadata().map_err(failed)?;
            if !found.is_file() || found.len() != 0 || found.uid() != sys::euid() {
                return Err(format!(
                    "{shown} exists, and is no empty file of the user of \"rasta up\""
                ));
            }
            if !sys::lock(file.as_fd()).map_err(failed)? {
                return Err(format!(
                    "another \"rasta up\" holds {}: it has locked {shown}",
                    at.display()
                ));
            }
            // Between the open and the lock, a holder can end and remove the
            // file. The next one then makes and locks another.
            if names(&path, &file).map_err(failed)? {
                return Ok(Lock { path, file });
            }
        }
    }
}

impl Drop for Lock {
    /// Removes the file, and then frees the lock. A file that somebody else
    /// put at the path stays.
    fn drop(&mut self) {
        if names(&self.path, &self.file).unwrap_or(false) {
            let _ = std::fs::remove_file(&self.path);
        }
    }
}

/// True when `path` is this open file.
fn names(path: &Path, file: &File) -> io::Result<bool> {
    let held = file.metadata()?;
    match std::fs::symlink_metadata(path) {
        Ok(found) => Ok((found.dev(), found.ino()) == (held.dev(), held.ino())),
        Err(error) if error.kind() == io::ErrorKind::NotFound => Ok(false),
        Err(error) => Err(error),
    }
}

/// Makes `path` free. It takes away a mount of a network namespace, which a
/// `rasta up` that the kernel killed leaves, and an empty file of this
/// process's own user, which stands below such a mount. The mount is gone
/// with the mount namespace that held it, and the file is then alone.
/// Anything else stays as it is, and is an error.
fn clear(path: &Path) -> Result<(), String> {
    let shown = path.display();
    let failed = |e: io::Error| format!("{shown}: {e}");
    let refused = || {
        format!("{shown} exists, and \"rasta up\" replaces a mount of a network namespace or an empty file of its own user alone")
    };
    loop {
        match std::fs::symlink_metadata(path) {
            Err(error) if error.kind() == io::ErrorKind::NotFound => return Ok(()),
            Err(error) => return Err(failed(error)),
            // The file of a namespace is a regular file too.
            Ok(found) if !found.is_file() => return Err(refused()),
            Ok(_) => {}
        }
        let file = std::fs::OpenOptions::new()
            .read(true)
            .custom_flags(libc::O_NOFOLLOW | libc::O_NONBLOCK)
            .open(path)
            .map_err(failed)?;
        if sys::is_net_namespace(file.as_fd()).map_err(failed)? {
            sys::unbind(path).map_err(failed)?;
            continue;
        }
        let found = file.metadata().map_err(failed)?;
        if !found.is_file() || found.len() != 0 || found.uid() != sys::euid() {
            return Err(refused());
        }
        return std::fs::remove_file(path).map_err(failed);
    }
}

/// Binds the network namespace of the process `gate` to `path`, at a new
/// file. `made` says that the file is this process's own.
fn bind(gate: u32, path: &Path, made: &mut bool) -> io::Result<()> {
    std::fs::OpenOptions::new()
        .write(true)
        .create_new(true)
        .mode(0o600)
        .open(path)?;
    *made = true;
    sys::bind(Path::new(&format!("/proc/{gate}/ns/net")), path)
}

/// Sends `READY=1` to the socket that `NOTIFY_SOCKET` names: by a path, or by
/// an abstract name after `@`.
fn notify(socket: &OsStr) -> io::Result<()> {
    let address = match socket.as_bytes() {
        [b'@', name @ ..] => SocketAddr::from_abstract_name(name)?,
        [b'/', ..] => SocketAddr::from_pathname(socket)?,
        _ => {
            return Err(io::Error::new(
                io::ErrorKind::InvalidInput,
                "it names no path and no abstract socket",
            ))
        }
    };
    let sender = UnixDatagram::unbound()?;
    sender.set_write_timeout(Some(NOTIFY_WAIT))?;
    sender.send_to_addr(b"READY=1", &address)?;
    Ok(())
}

/// Tells the caller that the island stands. The line on standard output
/// comes last, so it says that the message arrived too.
fn ready() -> Result<(), String> {
    if let Some(socket) = std::env::var_os("NOTIFY_SOCKET") {
        notify(&socket)
            .map_err(|e| format!("NOTIFY_SOCKET \"{}\": {e}", socket.to_string_lossy()))?;
    }
    let mut out = io::stdout();
    out.write_all(b"ready\n")
        .and_then(|()| out.flush())
        .map_err(|e| format!("standard output: {e}"))
}

/// Waits for the end. A signal is a good end. The end of a process of rasta
/// is an error, and the caller says it when the other processes are gone: a
/// write to standard error can block.
fn hold(running: &mut Running) -> Result<(), String> {
    loop {
        match running.inbox.recv() {
            Ok(Event::Signal) => return Ok(()),
            Ok(Event::Gone(who)) => {
                let Some(status) = running.reap(who) else {
                    continue;
                };
                let who = running.first_failure(who, status);
                return Err(format!("{} ends; the island ends with it", WHO[who]));
            }
            Ok(Event::Ready(_)) => {}
            Err(_) => return Err("no thread watches the processes".to_string()),
        }
    }
}

/// Makes the island and holds it until the end. When it returns, no process,
/// no claimed port, no `PATH` and no lock is left. An error is the reason of
/// the end.
fn supervise(up: &Up) -> Result<(), String> {
    // This thread holds the signals back before it makes any other, so one
    // thread alone takes them. A signal that the caller ignores, such as
    // `SIGINT` of a job in the background of a shell, ends the island too:
    // the kernel keeps a signal that is held back, ignored or not.
    let ends = vec![sys::SIGTERM, sys::SIGINT, sys::SIGQUIT, sys::SIGHUP];
    sys::block_signals(&ends).map_err(|e| format!("the signals: {e}"))?;
    let mut running = Running::new();
    running.take_signals(ends);
    let directory = up.at.parent().unwrap_or(Path::new("/"));
    if !directory.is_dir() {
        return Err(format!("{} is no directory", directory.display()));
    }
    // From here to the return, `PATH` is this process's alone.
    let _lock = Lock::take(&up.at)?;
    // The claim comes before any process: a port in use ends the start, and
    // the file at `PATH` is as it was.
    let claims = claim::claim(&up.plan.set)?;
    // What a killed `rasta up` left goes now: a start that fails later
    // leaves no file.
    clear(&up.at)?;
    let mut made = false;
    let started = processes::start(&up.plan, &mut running, &claims).and_then(|()| {
        bind(running.pid(GATE), &up.at, &mut made)
            .map_err(|e| format!("{}: {e}", up.at.display()))?;
        ready()?;
        Ok(())
    });
    // The opener holds the claimed sockets now.
    drop(claims);
    let ended = match started {
        Ok(()) => hold(&mut running),
        Err(Stop::Signal) => Ok(()),
        Err(Stop::Fault(error)) => Err(error),
    };
    running.end_processes();
    let cleared = if made { clear(&up.at) } else { Ok(()) };
    match (ended, cleared) {
        (Err(reason), Err(error)) => Err(format!("{reason}; {error}")),
        (ended, cleared) => ended.and(cleared),
    }
}

/// The command `rasta up`. It gives the exit status.
pub fn main(args: &[OsString]) -> i32 {
    let up = match parse(args) {
        Ok(up) => up,
        Err(error) => {
            processes::say_last(&error);
            return USAGE;
        }
    };
    // Root of the container's user namespace owns the island. Root that is
    // root above too can be root of the host, and a process of rasta that is
    // captured then has the host's uid 0.
    if sys::euid() != 0 || processes::root_above() {
        processes::say_last("\"rasta up\" runs as root of a user namespace whose root is a plain user above: start it by \"podman unshare rasta up\", as a plain user");
        return USAGE;
    }
    match supervise(&up) {
        Ok(()) => 0,
        Err(error) => {
            processes::say_last(&error);
            FAILED
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::processes::tests::sleepers;
    use crate::processes::{ALL, MOVER};
    use std::os::fd::AsRawFd;
    use std::os::unix::fs::symlink;
    use std::thread;

    fn args(text: &[&str]) -> Vec<OsString> {
        text.iter().map(OsString::from).collect()
    }

    /// A new directory of one test.
    fn dir(tag: &str) -> PathBuf {
        let dir = std::env::temp_dir().join(format!("rasta-test-{}-up-{tag}", std::process::id()));
        let _ = std::fs::remove_dir_all(&dir);
        std::fs::create_dir_all(&dir).unwrap();
        dir
    }

    #[test]
    fn reads_a_command() {
        let up = parse(&args(&[
            "--allow",
            "out tls to a.example:443, out tcp to host:22",
            "--at",
            "/run/x/island",
            "--facts",
            "f.jsonl",
            "--allow",
            "in tcp 8080 from host",
        ]))
        .unwrap();
        assert_eq!(
            up.plan.set.to_string(),
            "out tls to a.example:443, out tcp to host:22, in tcp 8080 from host"
        );
        assert_eq!(up.plan.facts, Some(PathBuf::from("f.jsonl")));
        assert_eq!(up.at, Path::new("/run/x/island"));
        // With no allowance, the set is empty.
        let bare = parse(&args(&["--at", "/x"])).unwrap();
        assert_eq!(bare.plan, Plan::default());
    }

    #[test]
    fn refuses_a_command_with_one_line() {
        for (bad, why) in [
            (&[][..], "--at PATH"),
            (&["--allow", "out tls to public:443"], "--at PATH"),
            (&["--at"], "a value follows \"--at\""),
            (&["--at", "/x", "--allow"], "a value follows \"--allow\""),
            (&["--at", "/x", "--at", "/y"], "two files"),
            (&["--at", "island"], "not absolute"),
            (&["--at", "./island"], "not absolute"),
            (&["--at", ""], "not absolute"),
            (&["--at", "/"], "names no file"),
            (&["--at", "/run/"], "names no file"),
            (&["--at", "/run/."], "names no file"),
            (&["--at", "/run/.."], "names no file"),
            (&["--at", "/run/island.lock"], "that of a lock"),
            (&["--at=/x"], "no option of \"rasta up\""),
            (&["--at", "/x", "--no-confine"], "no option of \"rasta up\""),
            (&["--at", "/x", "--", "podman"], "no option of \"rasta up\""),
            (
                &["--at", "/x", "--allow", "out https to example.com"],
                "Write: out tls to example.com:443",
            ),
        ] {
            let error = parse(&args(bad)).expect_err(&bad.join(" "));
            assert!(error.contains(why), "{bad:?}: {error}");
            assert!(!error.contains('\n'));
        }
    }

    #[test]
    fn a_path_has_one_holder_and_its_end_removes_the_lock() {
        let dir = dir("lock");
        let (at, path) = (dir.join("island"), dir.join("island.lock"));
        let lock = Lock::take(&at).unwrap();
        let error = Lock::take(&at).err().expect("two holders");
        assert!(error.contains("another \"rasta up\" holds"), "{error}");
        assert!(!error.contains('\n') && path.exists());
        // The path itself is not touched, and no program that this process
        // starts gets the descriptor.
        assert!(!at.exists());
        let info = format!("/proc/self/fdinfo/{}", lock.file.as_raw_fd());
        let info = std::fs::read_to_string(info).unwrap();
        let flags = info.lines().find_map(|line| line.strip_prefix("flags:"));
        let flags = i32::from_str_radix(flags.unwrap().trim(), 8).unwrap();
        assert_eq!(flags & libc::O_CLOEXEC, libc::O_CLOEXEC);
        drop(lock);
        assert!(!path.exists());
        // A lock whose file is another's by now leaves that one alone.
        let lock = Lock::take(&at).unwrap();
        std::fs::remove_file(&path).unwrap();
        let next = Lock::take(&at).unwrap();
        drop(lock);
        assert!(path.exists() && Lock::take(&at).is_err());
        drop(next);
        assert!(!path.exists());
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn many_that_take_and_free_one_lock_never_hold_it_together() {
        use std::sync::atomic::{AtomicU32, Ordering};
        let dir = dir("race");
        let at = dir.join("island");
        let (holders, taken) = (AtomicU32::new(0), AtomicU32::new(0));
        thread::scope(|scope| {
            for _ in 0..4 {
                scope.spawn(|| {
                    for _ in 0..2000 {
                        if let Ok(lock) = Lock::take(&at) {
                            assert_eq!(holders.fetch_add(1, Ordering::SeqCst), 0);
                            taken.fetch_add(1, Ordering::SeqCst);
                            holders.fetch_sub(1, Ordering::SeqCst);
                            drop(lock);
                        }
                    }
                });
            }
        });
        assert!(taken.into_inner() > 0);
        assert!(!dir.join("island.lock").exists());
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn a_lock_file_that_rasta_did_not_make_is_refused_and_stays() {
        let dir = dir("lock-refuse");
        let (at, path) = (dir.join("island"), dir.join("island.lock"));
        std::fs::write(&path, "content").unwrap();
        assert!(Lock::take(&at).is_err());
        assert_eq!(std::fs::read_to_string(&path).unwrap(), "content");
        std::fs::remove_file(&path).unwrap();
        let empty = dir.join("empty");
        std::fs::write(&empty, "").unwrap();
        symlink(&empty, &path).unwrap();
        assert!(Lock::take(&at).is_err());
        assert_eq!(std::fs::read_link(&path).unwrap(), empty);
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn a_free_path_and_an_empty_file_are_cleared() {
        let dir = dir("clear");
        let path = dir.join("island");
        assert_eq!(clear(&path), Ok(()));
        std::fs::write(&path, "").unwrap();
        assert_eq!(clear(&path), Ok(()));
        assert!(!path.exists());
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn what_is_not_an_island_is_refused_and_stays() {
        let dir = dir("refuse");
        let path = dir.join("island");
        let refused = |path: &Path| {
            let error = clear(path).expect_err("no refusal");
            assert!(error.contains("replaces"), "{error}");
            assert!(!error.contains('\n'));
        };
        std::fs::write(&path, "content").unwrap();
        refused(&path);
        assert_eq!(std::fs::read_to_string(&path).unwrap(), "content");
        // A symbolic link, to nothing, to an empty file and to an island.
        let empty = dir.join("empty");
        std::fs::write(&empty, "").unwrap();
        for to in [
            Path::new("/nowhere/x"),
            &empty,
            Path::new("/proc/self/ns/net"),
        ] {
            let link = dir.join("link");
            symlink(to, &link).unwrap();
            refused(&link);
            assert_eq!(std::fs::read_link(&link).unwrap(), to);
            std::fs::remove_file(&link).unwrap();
        }
        assert!(empty.exists());
        let below = dir.join("directory");
        std::fs::create_dir(&below).unwrap();
        refused(&below);
        assert!(below.is_dir());
        let socket = dir.join("socket");
        let _held = UnixDatagram::bind(&socket).unwrap();
        refused(&socket);
        refused(Path::new("/dev/null"));
        let _ = std::fs::remove_dir_all(dir);
    }

    #[test]
    fn an_empty_file_of_another_user_stays() {
        // The kernel's own file is empty by its size, and here it has the
        // owner of the host's root.
        let path = Path::new("/proc/version");
        if std::fs::metadata(path).unwrap().uid() == sys::euid() {
            eprintln!("skip: the host's root runs this test");
            return;
        }
        assert!(clear(path).unwrap_err().contains("replaces"));
    }

    #[test]
    fn the_message_arrives_at_a_path_and_at_an_abstract_name() {
        let dir = dir("notify");
        let path = dir.join("notify");
        let name = format!("rasta-test-{}", std::process::id());
        let abstracted = SocketAddr::from_abstract_name(&name).unwrap();
        for (reader, socket) in [
            (UnixDatagram::bind(&path), path.clone().into_os_string()),
            (
                UnixDatagram::bind_addr(&abstracted),
                OsString::from(format!("@{name}")),
            ),
        ] {
            let reader = reader.unwrap();
            reader
                .set_read_timeout(Some(Duration::from_secs(5)))
                .unwrap();
            notify(&socket).unwrap();
            let mut buf = [0u8; 64];
            let len = reader.recv(&mut buf).unwrap();
            assert_eq!(&buf[..len], b"READY=1");
        }
        let _ = std::fs::remove_dir_all(dir);
        // The reader is gone, and what names no socket.
        for bad in [
            path.as_os_str(),
            OsStr::new(&format!("@{name}")),
            OsStr::new("notify"),
            OsStr::new(""),
            OsStr::new("vsock:2:1234"),
        ] {
            assert!(notify(bad).is_err(), "{bad:?}");
        }
    }

    #[test]
    fn a_signal_ends_the_island_with_status_0() {
        let mut running = sleepers();
        let events = running.events.clone();
        thread::spawn(move || {
            thread::sleep(Duration::from_millis(100));
            let _ = events.send(Event::Signal);
        });
        assert_eq!(hold(&mut running), Ok(()));
        running.end_processes();
        assert!(running.children.iter().all(Option::is_none));
    }

    #[test]
    fn a_process_that_ends_by_itself_is_the_reason_of_the_end() {
        let mut running = sleepers();
        let mover = running.pid(MOVER);
        thread::spawn(move || {
            thread::sleep(Duration::from_millis(100));
            sys::kill(mover, sys::SIGKILL);
        });
        let reason = hold(&mut running).unwrap_err();
        assert_eq!(reason, "the mover ends; the island ends with it");
        assert!(running.children[MOVER].is_none());
        for who in ALL {
            assert!(who == MOVER || running.children[who].is_some());
        }
        running.end_processes();
    }
}
