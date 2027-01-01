//! The commands of the binary, as a caller sees them: output and exit status.

use std::io::Write;
use std::os::fd::OwnedFd;
use std::os::unix::net::UnixStream;
use std::os::unix::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Output, Stdio};
use std::time::{Duration, Instant};

fn tether(args: &[&str]) -> Output {
    Command::new(env!("CARGO_BIN_EXE_sealab-tether"))
        .args(args)
        .output()
        .unwrap()
}

/// Waits for the end of `up`, with a bound. One that lives longer is killed,
/// and is a failure.
fn ends_within(mut up: Child, seconds: u64) -> Output {
    let deadline = Instant::now() + Duration::from_secs(seconds);
    while up.try_wait().unwrap().is_none() {
        if Instant::now() > deadline {
            up.kill().unwrap();
            up.wait().unwrap();
            panic!("sealab-tether up lives after {seconds} seconds");
        }
        std::thread::sleep(Duration::from_millis(5));
    }
    up.wait_with_output().unwrap()
}

fn status(args: &[&str]) -> i32 {
    tether(args).status.code().unwrap()
}

fn stdout(out: &Output) -> String {
    String::from_utf8(out.stdout.clone()).unwrap()
}

fn stderr(out: &Output) -> String {
    String::from_utf8(out.stderr.clone()).unwrap()
}

/// `sealab-tether within` over two sets, one allowance in each text.
fn within(set: &[&str], of: &[&str]) -> Output {
    let mut args = vec!["within"];
    for text in set {
        args.extend(["--set", text]);
    }
    for text in of {
        args.extend(["--of", text]);
    }
    tether(&args)
}

#[test]
fn check_prints_the_normal_text() {
    let out = tether(&[
        "check",
        "--allow",
        "out tls to api.example.com:443",
        "--allow",
        "in udp 4433 from 203.0.113.0/24",
        "--allow",
        "out tcp to 192.0.2.7/32:22-22",
        "--allow",
        "out tcp to [2001:0db8::7]/128:1-65535",
    ]);
    assert_eq!(out.status.code(), Some(0), "{}", stderr(&out));
    // One line, with `; ` between two allowances.
    let line = "out tls to api.example.com:443; in udp 4433 from 203.0.113.0/24; out tcp to 192.0.2.7:22; out tcp to [2001:db8::7]:1-65535\n";
    assert_eq!(stdout(&out), line);
    // The printed line is a set, and a request with the same print.
    assert_eq!(
        stdout(&tether(&["check", "--allow", line.trim_end()])),
        line
    );
    assert_eq!(stdout(&tether(&["check", "--allow", line])), line);
    // One option holds a set, with a semicolon between two
    // allowances, and several options add up.
    let out = tether(&[
        "check",
        "--allow",
        "out tls to api.example.com:443; in udp 4433 from 203.0.113.0/24",
        "--allow",
        "",
        "--allow",
        "out tcp to 192.0.2.7:22; out tcp to [2001:db8::7]:1-65535;\n",
    ]);
    assert_eq!(stdout(&out), line);
    // The empty set prints nothing.
    for empty in [tether(&["check"]), tether(&["check", "--allow", ""])] {
        assert_eq!((empty.status.code(), empty.stdout.len()), (Some(0), 0));
    }
    // A fault names the place of its allowance in the whole.
    let out = tether(&[
        "check",
        "--allow",
        "out tls to public:443; out tcp to host:22",
        "--allow",
        "out tcp to host:23; out ftp to host:21",
    ]);
    assert_eq!(out.status.code(), Some(2));
    assert!(
        stderr(&out).starts_with("sealab-tether: allowance 4: \"out ftp to host:21\": "),
        "{}",
        stderr(&out)
    );
}

#[test]
fn check_warns_of_an_allowance_to_port_53_alone() {
    let set = "out udp to public:53; out tls to dns.example.com:53; out tcp to public:443";
    let out = tether(&["check", "--allow", set]);
    assert_eq!(out.status.code(), Some(0));
    assert_eq!(stdout(&out), format!("{set}\n"));
    let said = stderr(&out);
    let lines: Vec<&str> = said.lines().collect();
    assert_eq!(lines.len(), 2, "{said}");
    for (line, allowance) in lines.iter().zip(set.split("; ")) {
        assert!(
            line.starts_with(&format!(
                "sealab-tether: warning: \"{allowance}\" opens no connection: "
            )),
            "{line}"
        );
    }
    // A standard error that takes no line changes neither.
    let full = std::fs::File::create("/dev/full").unwrap();
    let out = Command::new(env!("CARGO_BIN_EXE_sealab-tether"))
        .args(["check", "--allow", set])
        .stderr(full)
        .output()
        .unwrap();
    assert_eq!(out.status.code(), Some(0));
    assert_eq!(stdout(&out), format!("{set}\n"));
    // A range opens its other ports, and a claim of port 53 is another thing.
    for silent in [
        "out udp to public:1-65535",
        "out udp to 1.1.1.1:5353",
        "in udp 53 from host",
    ] {
        let out = tether(&["check", "--allow", silent]);
        assert_eq!(
            (out.status.code(), stderr(&out).as_str()),
            (Some(0), ""),
            "{silent}"
        );
    }
}

#[test]
fn check_refuses_a_second_text_for_one_meaning() {
    for text in [
        "out tls to Example.com:443",
        "out tls to example.com.:443",
        "out tcp to 192.0.2.7/24:22",
        "out tcp to 2001:db8::7:22",
        "out tcp to [::ffff:192.0.2.7]:22",
        "out tcp to db:5432",
        "out tcp to public:0",
        "out tcp to public:90-80",
        "out https",
        "out tcp to public:*",
        "in tcp 8080",
        "in tcp 8080 from any",
        "in tcp 8080 at 80 from host",
        "out tcp to host@192.168.1.5:22",
        "out tls to a.example,b.example:443",
        "out tls to a.example:443, out tls to b.example:443",
        "out tls to a.example:443\nout tls to b.example:443",
        ", out tls to a.example:443",
        "; out tls to b.example:443",
        "out tcp to 127.0.0.1:5432",
        ";",
    ] {
        let out = tether(&["check", "--allow", text]);
        assert_eq!(out.status.code(), Some(2), "{text:?}");
        assert!(out.stdout.is_empty(), "{text:?}");
        let error = stderr(&out);
        assert!(
            error.starts_with("sealab-tether: allowance 1: \""),
            "{error}"
        );
        assert_eq!(error.lines().count(), 1, "{error}");
    }
}

#[test]
fn an_error_names_the_place_and_the_text_that_works() {
    // The two examples of RFC 0003, "Where the texts stand".
    let out = tether(&[
        "check",
        "--allow",
        "out tls to public:443",
        "--allow",
        "out https to example.com",
    ]);
    assert_eq!(out.status.code(), Some(2));
    assert!(out.stdout.is_empty());
    assert_eq!(
        stderr(&out),
        "sealab-tether: allowance 2: \"out https to example.com\": no protocol \"https\". Write: out tls to example.com:443\n"
    );
    let out = tether(&["check", "--allow", "out tcp to localhost:5432"]);
    assert_eq!(
        stderr(&out),
        "sealab-tether: allowance 1: \"out tcp to localhost:5432\": \"localhost\" is the task itself. For the host, write: out tcp to host:5432\n"
    );
    // Each repair is a request that `check` takes, and prints as it stands.
    for text in [
        "out http to example.com",
        "https://api.example.com/v1/messages",
        "out tcp to ::1:5432",
        "in tcp 8080 from any",
        "out udp to public:*",
        "in tcp 8080",
    ] {
        let error = stderr(&tether(&["check", "--allow", text]));
        let repair = error.trim_end().rsplit_once("rite: ").unwrap().1;
        let out = tether(&["check", "--allow", repair]);
        assert_eq!(stdout(&out), format!("{repair}\n"), "{text:?}: {error}");
    }
    assert_eq!(status(&["check", "--allow"]), 2);
    assert_eq!(status(&["check", "out tls to public:443"]), 2);
    assert_eq!(status(&["nothing"]), 2);
    assert_eq!(status(&[]), 2);
}

#[test]
fn within_says_yes_no_or_that_it_cannot_read() {
    let lent = ["out tls to public:443", "in udp 4433 from public"];
    for (set, of, want) in [
        (&["out tls to api.example.com:443"][..], &lent[..], 0),
        (&lent[..], &["out tls to api.example.com:443"][..], 1),
        (&lent[..], &lent[..], 0),
        (&["in udp 4433 from public"], &lent[..], 0),
        (
            &["out tls to public:443"],
            &["out tcp to public:1-65535"],
            0,
        ),
        (&["out tcp to public:443"], &["out tls to public:443"], 1),
        (&["out tcp to host:22"], &["out tcp to public:1-65535"], 1),
        (
            &["out tcp to 192.0.2.7:22"],
            &["out tcp to 192.0.2.0/24:22"],
            0,
        ),
        (&[], &[], 0),
        (&[], &lent[..], 0),
        (&lent[..], &[], 1),
        // A text outside the forms, on either side.
        (&["out https to api.example.com"], &lent[..], 2),
        (&["out tls to api.example.com:443"], &["out https"], 2),
        (
            &["out tls to api.example.com:443"],
            &["out tcp to public:*"],
            2,
        ),
        (&["in tcp 8080"], &["in tcp 8080 from 192.0.2.0/24"], 2),
        (
            &["in tcp 8080 at 9000 from host"],
            &["in tcp 8080 from host"],
            2,
        ),
        (
            &["out tcp to [::ffff:192.168.1.0]/120:22"],
            &["out tcp to [::]/0:22"],
            2,
        ),
        (&["out tcp to host:3000"], &["out tcp to 127.0.0.1:3000"], 2),
        (&[" "], &lent[..], 0),
        // A set in one option, on either side.
        (
            &["out tls to a.example:443; in udp 4433 from public"],
            &["in udp 4433 from public; out tls to public:443"],
            0,
        ),
        (
            &["out tls to a.example:443; out tcp to host:22"],
            &["out tls to public:443; in udp 4433 from public"],
            1,
        ),
        (&[""], &lent[..], 0),
        (&["out tls to a.example:443;"], &lent[..], 0),
        (&["out tls to a.example:443;;"], &lent[..], 2),
    ] {
        let out = within(set, of);
        assert_eq!(
            out.status.code(),
            Some(want),
            "{set:?} within {of:?}: {}",
            stderr(&out)
        );
        assert!(out.stdout.is_empty());
        assert_eq!(stderr(&out).lines().count(), (want != 0) as usize);
    }
    // The third example of RFC 0003, "Where the texts stand".
    let out = within(&["out tcp to 192.0.2.7:22"], &["out tls to public:443"]);
    assert_eq!(
        stderr(&out),
        "sealab-tether: \"out tcp to 192.0.2.7:22\" is not within the lent set: \"out tls to public:443\"\n"
    );
    let out = within(&["out tls to public:443", "out tcp to host:22"], &[]);
    assert_eq!(
        stderr(&out),
        "sealab-tether: \"out tls to public:443\" is not within the lent set, which is empty\n"
    );
    let out = within(&["out htps to example.com:443"], &lent);
    assert_eq!(
        stderr(&out),
        "sealab-tether: --set: allowance 1: \"out htps to example.com:443\": no protocol \"htps\": \"out\" takes tcp, udp or tls\n"
    );
    assert_eq!(status(&["within", "--set"]), 2);
    assert_eq!(status(&["within", "out tls to public:443"]), 2);
    assert_eq!(status(&["within", "--allow", "out tls to public:443"]), 2);
}

#[test]
fn ranges_prints_the_list_of_ranges() {
    let out = tether(&["ranges"]);
    assert_eq!(out.status.code(), Some(0));
    let text = stdout(&out);
    let lines: Vec<&str> = text.lines().collect();
    // The list of RFC 0003, in its order: IPv4, IPv6, and each IPv6 range
    // that holds an IPv4 address.
    assert_eq!(
        lines,
        [
            "0.0.0.0/8",
            "10.0.0.0/8",
            "100.64.0.0/10",
            "127.0.0.0/8",
            "169.254.0.0/16",
            "172.16.0.0/12",
            "192.0.0.0/24",
            "192.0.2.0/24",
            "192.168.0.0/16",
            "198.18.0.0/15",
            "198.51.100.0/24",
            "203.0.113.0/24",
            "224.0.0.0/3",
            "[::]/96",
            "[100::]/64",
            "[2001:db8::]/32",
            "[fc00::]/7",
            "[fe80::]/10",
            "[fec0::]/10",
            "[ff00::]/8",
            "[::ffff:0:0]/96",
            "[::ffff:0:0:0]/96",
            "[64:ff9b::]/96",
            "[64:ff9b:1::]/48",
            "[2001::]/32",
            "[2002::]/16",
        ]
    );
    assert_eq!(status(&["ranges", "x"]), 2);
}

/// A line of `/proc/self/status`, such as `Uid`.
fn own_status(key: &str) -> String {
    let status = std::fs::read_to_string("/proc/self/status").unwrap();
    let line = status.lines().find(|line| line.starts_with(key)).unwrap();
    line.split_whitespace().nth(1).unwrap().to_string()
}

#[test]
fn up_refuses_a_command_with_the_status_of_a_wrong_usage() {
    for (args, why) in [
        (&["up"][..], "sealab-tether: \"--at PATH\" names the file of the task's network namespace: sealab-tether up [--allow A]... [--facts FILE] --at PATH"),
        (&["up", "--at", "net"], "sealab-tether: \"--at net\": the path is not absolute"),
        (
            &["up", "--at", "/x", "--allow", "out https to example.com"],
            "sealab-tether: allowance 1: \"out https to example.com\": no protocol \"https\". Write: out tls to example.com:443",
        ),
    ] {
        let out = tether(args);
        assert_eq!(out.status.code(), Some(2), "{args:?}");
        assert_eq!(stderr(&out), format!("{why}\n"), "{args:?}");
        assert!(out.stdout.is_empty());
    }
}

/// `sealab-tether up` at a new directory, with `PATH` in it.
fn up_in(tag: &str, args: &[&str], prepare: impl FnOnce(&Path)) -> (Output, PathBuf) {
    let dir = std::env::temp_dir().join(format!(
        "sealab-tether-test-{}-cli-{tag}",
        std::process::id()
    ));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).unwrap();
    let path = dir.join("net");
    prepare(&path);
    let out = Command::new(env!("CARGO_BIN_EXE_sealab-tether"))
        .args(["up", "--at", path.to_str().unwrap()])
        .args(args)
        .env("SEALAB_TETHER_FOR", served(tag))
        .output()
        .unwrap();
    (out, path)
}

/// A text of `SEALAB_TETHER_FOR` for the `up` of one test. Each of its
/// processes has it in its row, so a process that is left shows it.
fn served(tag: &str) -> String {
    format!("cli-{tag}-{}", std::process::id())
}

#[test]
fn up_runs_as_root_of_a_user_namespace_alone() {
    if own_status("Uid") == "0" {
        eprintln!("skip: root runs this test");
        return;
    }
    let (out, path) = up_in("plain", &[], |path| std::fs::write(path, "").unwrap());
    assert_eq!(out.status.code(), Some(2));
    assert!(stderr(&out).contains("podman unshare"), "{}", stderr(&out));
    assert_eq!(stderr(&out).lines().count(), 1);
    // It touches nothing.
    assert!(path.exists() && out.stdout.is_empty());
    let _ = std::fs::remove_dir_all(path.parent().unwrap());
}

/// True when this test is root of a user namespace whose root is a plain
/// user above, as `sealab-tether up` asks.
fn root_below() -> bool {
    let map = std::fs::read_to_string("/proc/self/uid_map").unwrap();
    let first: Vec<&str> = map.split_whitespace().take(2).collect();
    own_status("Uid") == "0" && first[0] == "0" && first[1] != "0"
}

#[test]
#[ignore = "needs root of a user namespace"]
fn up_refuses_a_path_that_holds_something_and_leaves_it() {
    if !root_below() {
        eprintln!("skip: this test needs root of a user namespace");
        return;
    }
    let (out, path) = up_in("content", &[], |path| {
        std::fs::write(path, "content").unwrap()
    });
    assert_eq!(out.status.code(), Some(3));
    assert_eq!(stderr(&out).lines().count(), 1, "{}", stderr(&out));
    assert_eq!(std::fs::read_to_string(&path).unwrap(), "content");
    let _ = std::fs::remove_dir_all(path.parent().unwrap());
    // The directory is gone now.
    let out = tether(&["up", "--at", path.to_str().unwrap()]);
    assert_eq!(out.status.code(), Some(3));
    assert!(stderr(&out).contains("is no directory"), "{}", stderr(&out));
}

#[test]
#[ignore = "needs root of a user namespace"]
fn a_start_that_fails_leaves_no_path_no_port_and_no_process() {
    if !root_below() {
        eprintln!("skip: this test needs root of a user namespace");
        return;
    }
    // A claimed port that is in use ends the start before any process.
    let held = std::net::TcpListener::bind("0.0.0.0:0").unwrap();
    let port = held.local_addr().unwrap().port();
    let claim = format!("in tcp {port} from host");
    let (out, path) = up_in("claim", &["--allow", &claim], |path| {
        std::fs::write(path, "").unwrap();
    });
    assert_eq!(out.status.code(), Some(3));
    assert!(stderr(&out).contains(&format!("port {port} of the host (tcp) is in use")));
    // The claim comes before the namespaces, so the file at the path stays.
    assert!(path.exists() && out.stdout.is_empty());
    assert!(!lock_of(&path).exists());
    let _ = std::fs::remove_dir_all(path.parent().unwrap());
    if own_status("CapEff") != "0000000000000000" {
        eprintln!("skip: this test may make a namespace");
        return;
    }
    // Without a capability, `up` makes no namespace for the task, after the
    // claim and after the start of three of the four. The port is not one that this test held:
    // a child that another test forks holds a closed listener for a moment.
    let first = 20_000 + std::process::id() as u16 % 10_000;
    let (port, out, path) = (first..first + 20)
        .find_map(|port| {
            let claim = format!("in tcp {port} from host");
            let (out, path) = up_in("gate", &["--allow", &claim], |_| {});
            (!stderr(&out).contains("is in use")).then_some((port, out, path))
        })
        .expect("no port is free");
    let said = stderr(&out);
    assert_eq!(out.status.code(), Some(3), "{said}");
    assert!(
        said.contains("sealab-tether: a process does not start: the task's network namespace: "),
        "{said}"
    );
    assert!(!path.exists() && !lock_of(&path).exists() && out.stdout.is_empty());
    std::net::TcpListener::bind(("0.0.0.0", port)).unwrap();
    for process in std::fs::read_dir("/proc").unwrap().flatten() {
        let line = std::fs::read(process.path().join("cmdline")).unwrap_or_default();
        let line = String::from_utf8_lossy(&line).into_owned();
        assert!(!line.contains(&served("gate")), "{line}");
    }
    let _ = std::fs::remove_dir_all(path.parent().unwrap());
}

#[test]
#[ignore = "needs root of a user namespace"]
fn a_fifo_with_no_reader_ends_the_start_with_one_line() {
    if !root_below() {
        eprintln!("skip: this test needs root of a user namespace");
        return;
    }
    let dir = std::env::temp_dir().join(format!(
        "sealab-tether-test-{}-cli-fifo",
        std::process::id()
    ));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).unwrap();
    let (fifo, path) = (dir.join("fifo"), dir.join("net"));
    assert!(Command::new("mkfifo")
        .arg(&fifo)
        .status()
        .unwrap()
        .success());
    let up = Command::new(env!("CARGO_BIN_EXE_sealab-tether"))
        .args(["up", "--at", path.to_str().unwrap(), "--facts"])
        .arg(&fifo)
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .unwrap();
    let out = ends_within(up, 10);
    assert_eq!(out.status.code(), Some(3));
    let said = stderr(&out);
    assert!(said.contains("no reader"), "{said}");
    assert_eq!(said.lines().count(), 1, "{said}");
    assert!(!path.exists() && out.stdout.is_empty());
    let _ = std::fs::remove_dir_all(dir);
}

#[test]
#[ignore = "needs root of a user namespace with no capability"]
fn a_start_that_fails_ends_when_nobody_reads_standard_error() {
    if !root_below() || own_status("CapEff") != "0000000000000000" {
        eprintln!("skip: this test needs root of a user namespace with no capability");
        return;
    }
    let dir = std::env::temp_dir().join(format!(
        "sealab-tether-test-{}-cli-full",
        std::process::id()
    ));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).unwrap();
    let path = dir.join("net");
    let (reader, full) = full_socket();
    // Without a capability, `up` makes no namespace for the task: it says so
    // and ends.
    let up = Command::new(env!("CARGO_BIN_EXE_sealab-tether"))
        .args(["up", "--at", path.to_str().unwrap()])
        .stdout(Stdio::piped())
        .stderr(full)
        .spawn()
        .unwrap();
    let out = ends_within(up, 10);
    assert_eq!(out.status.code(), Some(3));
    assert!(!path.exists() && out.stdout.is_empty());
    drop(reader);
    let _ = std::fs::remove_dir_all(dir);
}

/// The file that a `sealab-tether up` at `path` locks.
fn lock_of(path: &Path) -> PathBuf {
    PathBuf::from(format!("{}.lock", path.display()))
}

#[test]
#[ignore = "needs root of a user namespace"]
fn a_path_that_another_up_holds_is_refused_and_nothing_changes() {
    if !root_below() {
        eprintln!("skip: this test needs root of a user namespace");
        return;
    }
    let mut held = None;
    let (out, path) = up_in("held", &[], |path| {
        std::fs::write(path, "").unwrap();
        let lock = std::fs::File::create(lock_of(path)).unwrap();
        lock.try_lock().unwrap();
        held = Some(lock);
    });
    let said = stderr(&out);
    assert_eq!(out.status.code(), Some(3), "{said}");
    assert!(
        said.contains("another \"sealab-tether up\" holds"),
        "{said}"
    );
    assert_eq!(said.lines().count(), 1, "{said}");
    assert!(path.exists() && lock_of(&path).exists() && out.stdout.is_empty());
    drop(held);
    let _ = std::fs::remove_dir_all(path.parent().unwrap());
}

#[test]
#[ignore = "needs root of a user namespace with no capability"]
fn a_lock_file_that_nobody_holds_is_taken_and_goes_at_the_end() {
    if !root_below() || own_status("CapEff") != "0000000000000000" {
        eprintln!("skip: this test needs root of a user namespace with no capability");
        return;
    }
    // A `sealab-tether up` that the kernel killed leaves both files.
    let (out, path) = up_in("stale", &[], |path| {
        std::fs::write(path, "").unwrap();
        std::fs::write(lock_of(path), "").unwrap();
    });
    let said = stderr(&out);
    assert!(said.contains("the task's network namespace: "), "{said}");
    assert!(!path.exists() && !lock_of(&path).exists());
    let _ = std::fs::remove_dir_all(path.parent().unwrap());
}

#[test]
#[ignore = "needs root of a user namespace with no capability"]
fn a_signal_at_any_moment_of_a_start_leaves_nothing() {
    if !root_below() || own_status("CapEff") != "0000000000000000" {
        eprintln!("skip: this test needs root of a user namespace with no capability");
        return;
    }
    let dir = std::env::temp_dir().join(format!(
        "sealab-tether-test-{}-cli-moments",
        std::process::id()
    ));
    let _ = std::fs::remove_dir_all(&dir);
    std::fs::create_dir_all(&dir).unwrap();
    let path = dir.join("net");
    let port = 10_000 + std::process::id() as u16 % 10_000;
    let claim = format!("in tcp {port} from host");
    for moment in 0..20 {
        let up = Command::new(env!("CARGO_BIN_EXE_sealab-tether"))
            .args(["up", "--at", path.to_str().unwrap(), "--allow", &claim])
            .env("SEALAB_TETHER_FOR", served("moments"))
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .spawn()
            .unwrap();
        std::thread::sleep(Duration::from_micros(500 * moment));
        // The child has not been waited for, so the number is its own.
        let _ = Command::new("sh")
            .args(["-c", "kill -TERM \"$1\"", "sh", &up.id().to_string()])
            .stderr(Stdio::null())
            .status()
            .unwrap();
        ends_within(up, 10);
        let left: Vec<_> = std::fs::read_dir(&dir).unwrap().flatten().collect();
        assert!(left.is_empty(), "moment {moment}: {left:?}");
        for process in std::fs::read_dir("/proc").unwrap().flatten() {
            let line = std::fs::read(process.path().join("cmdline")).unwrap_or_default();
            let line = String::from_utf8_lossy(&line).into_owned();
            // A process that has not written its row yet has the set in its
            // arguments, and one that has, the text of the test.
            let left = line.contains(&claim) || line.contains(&served("moments"));
            assert!(!left, "moment {moment}: {line}");
        }
        std::net::TcpListener::bind(("0.0.0.0", port)).unwrap();
    }
    let _ = std::fs::remove_dir_all(dir);
}

#[test]
fn a_process_of_a_run_is_no_command_of_a_caller() {
    // Each of the four takes the word of its confinement first, and then its descriptors.
    for process in ["gate", "opener", "mover", "resolver"] {
        let out = tether(&[process]);
        assert_eq!(out.status.code(), Some(2), "{process}");
        assert!(stderr(&out).contains("\"sealab-tether up\" starts this process"));
        let out = tether(&[process, "64", "65"]);
        assert_eq!(out.status.code(), Some(2), "{process}");
    }
    // With the word and no descriptor, the process ends before it confines itself.
    let out = tether(&["mover", "confine"]);
    assert_eq!(out.status.code(), Some(3));
    assert_eq!(
        stderr(&out),
        "sealab-tether mover: the mover takes two descriptors\n"
    );
    let out = tether(&["mover", "no-confine", "3999", "3998"]);
    assert_eq!(out.status.code(), Some(3));
    assert!(stderr(&out).starts_with("sealab-tether mover: descriptor 3999: "));
}

/// A socket that takes no byte more, and whose reader never reads: the reader,
/// and the end that writes.
fn full_socket() -> (UnixStream, OwnedFd) {
    let (reader, mut full) = UnixStream::pair().unwrap();
    full.set_nonblocking(true).unwrap();
    while full.write(&[b'x'; 4096]).is_ok() {}
    while full.write(b"x").is_ok() {}
    full.set_nonblocking(false).unwrap();
    (reader, OwnedFd::from(full))
}

/// Starts `command` with a standard error that takes no byte, so it stays at
/// its first words, and waits until its command line is `row`, with a zero in
/// place of its first space, and then zeros in all the room of its arguments.
/// The kernel's name of the process is `sealab-tether`, and `exe` still names
/// the binary.
fn shows(command: &mut Command, room: usize, row: &[u8]) {
    let (_reader, full) = full_socket();
    let mut child = command.stderr(full).spawn().unwrap();
    let proc = PathBuf::from(format!("/proc/{}", child.id()));
    let mut expected = row.to_vec();
    if let Some(space) = expected.iter().position(|byte| *byte == b' ') {
        expected[space] = 0;
    }
    expected.resize(room, 0);
    let deadline = Instant::now() + Duration::from_secs(10);
    let mut line = Vec::new();
    while line != expected && child.try_wait().unwrap().is_none() && Instant::now() < deadline {
        // A process that ends has an empty command line.
        let now = std::fs::read(proc.join("cmdline")).unwrap_or_default();
        if !now.is_empty() {
            line = now;
        }
        std::thread::sleep(Duration::from_millis(5));
    }
    let exe = std::fs::read_link(proc.join("exe"));
    let comm = std::fs::read_to_string(proc.join("comm"));
    let _ = child.kill();
    child.wait().unwrap();
    assert_eq!(
        String::from_utf8_lossy(&line),
        String::from_utf8_lossy(&expected)
    );
    let binary = std::fs::canonicalize(env!("CARGO_BIN_EXE_sealab-tether")).unwrap();
    assert_eq!(exe.unwrap(), binary);
    assert_eq!(comm.unwrap(), "sealab-tether\n");
}

/// A link to the binary in `dir` with another file name, as the Runner runs a
/// file with the version in its name: the kernel names a process by that name.
fn renamed(tag: &str) -> PathBuf {
    let link =
        std::env::temp_dir().join(format!("sealab-tether-test-{}-{tag}", std::process::id()));
    let _ = std::fs::remove_file(&link);
    std::os::unix::fs::symlink(env!("CARGO_BIN_EXE_sealab-tether"), &link).unwrap();
    link
}

/// The bytes that the arguments of `command` take in the memory of its process.
fn room(arg0: &str, command: &Command) -> usize {
    let args = command.get_args().map(|arg| arg.len() + 1);
    arg0.len() + 1 + args.sum::<usize>()
}

#[test]
fn up_shows_its_rules_in_its_row() {
    const RULES: &str = "out tls to index.crates.io:443; out tls to static.crates.io:443";
    let long = "x".repeat(200);
    let most = "y".repeat(128);
    let program = renamed("row-up");
    for (arg0, text, rules, row) in [
        (
            None,
            Some("sealab/arb driver"),
            Some(RULES),
            format!("sealab-tether sealab/arb driver: network: {RULES}"),
        ),
        (
            None,
            None,
            Some(RULES),
            format!("sealab-tether: network: {RULES}"),
        ),
        (
            None,
            Some(long.as_str()),
            Some(RULES),
            format!("sealab-tether: network: {RULES}"),
        ),
        (
            None,
            Some("a\nb"),
            Some(RULES),
            format!("sealab-tether: network: {RULES}"),
        ),
        (
            None,
            Some("sealab/arb driver"),
            None,
            "sealab-tether sealab/arb driver: network:".to_string(),
        ),
        // Short arguments: the row is cut to their memory.
        (
            Some("x"),
            Some(most.as_str()),
            Some(RULES),
            format!("sealab-tether {most}: network: {RULES}"),
        ),
    ] {
        let arg0 = arg0.unwrap_or(env!("CARGO_BIN_EXE_sealab-tether"));
        let mut command = Command::new(&program);
        command.arg0(arg0).arg("up");
        if let Some(rules) = rules {
            command.args(["--allow", rules]);
        }
        // No such directory: `up` starts nothing, and says so.
        command
            .args(["--at", "/nonexistent/sealab-tether-test/net"])
            .stdout(Stdio::null());
        match text {
            Some(text) => command.env("SEALAB_TETHER_FOR", text),
            None => command.env_remove("SEALAB_TETHER_FOR"),
        };
        let room = room(arg0, &command);
        shows(
            &mut command,
            room,
            &row.as_bytes()[..row.len().min(room - 1)],
        );
    }
    let _ = std::fs::remove_file(program);
}

#[test]
fn each_of_the_four_shows_the_row_that_it_got_and_no_argument() {
    let program = renamed("row-four");
    for name in ["gate", "opener", "mover", "resolver"] {
        let row = format!("sealab-tether sealab/arb driver: {name}");
        let mut command = Command::new(&program);
        // With no descriptor, the process says so and ends.
        command.arg0(&row).args([name, "confine"]);
        let room = room(&row, &command);
        shows(&mut command, room, row.as_bytes());
    }
    let _ = std::fs::remove_file(program);
}
