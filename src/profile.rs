//! The task's seccomp profile: what `rasta run` gives podman in each run,
//! before each word of the command.
//!
//! The island holds IP traffic alone. A socket of another family passes
//! beside it: two containers with no network exchange bytes over `AF_VSOCK`
//! under podman's default profile. So the profile of a task holds three
//! things. A socket has the family `AF_UNIX`, `AF_INET`, `AF_INET6` or
//! `AF_NETLINK`. No call makes a user namespace, in which the task would
//! hold each capability over a network namespace of its own. No call reaches
//! `io_uring`, which makes a socket with no check of seccomp.
//!
//! # The origin of `task-seccomp.json`
//!
//! The file is derived from `seccomp.json` of containers/common
//! (<https://github.com/containers/common>, `pkg/seccomp/seccomp.json`),
//! which has the Apache License 2.0. The file `NOTICE` states this for the
//! whole program. It is that file as podman resolves it for a container with
//! no capability, for x86_64 and aarch64, with these changes:
//!
//! - `socket` and `socketpair` succeed for `AF_UNIX`, `AF_INET`, `AF_INET6`
//!   and `AF_NETLINK` alone. Each other family gets `EAFNOSUPPORT`. That
//!   takes one rule for each number below 16: libseccomp takes one
//!   comparison of an argument in a rule, and the default takes no second
//!   errno.
//! - An `AF_INET` or `AF_INET6` socket has protocol 0, 1, 6, 17 or 58: the
//!   default of its type, ICMP, TCP, UDP or ICMPv6. Each other protocol gets
//!   `EPROTONOSUPPORT`: the kernel's code for SCTP, SMC or MPTCP is of no use
//!   in an island that carries TCP and UDP alone. The rules that refuse cover
//!   the other numbers with one masked comparison for each range, since
//!   libseccomp takes one comparison of an argument in a rule. They compare
//!   all 64 bits, so a number that the kernel would cut to a permitted one
//!   is refused too.
//! - `socketcall` is not there, and the profile names the 64-bit
//!   architecture of the host alone, so the filter ends a thread that makes
//!   a 32-bit or an x32 call. `socketcall` hides the family of a socket
//!   behind a pointer, where no filter reads it.
//! - `unshare` and `clone` with `CLONE_NEWUSER` get `EPERM`. The flags of
//!   each are argument 0 on both architectures. `clone3` passes its flags
//!   behind a pointer, so it is out and gets `ENOSYS`, at which a C library
//!   takes `clone`.
//! - `setns` is allowed alone. The resolved default names it in a rule that
//!   allows and in a rule that gives `EPERM`.
//! - `io_uring_setup`, `io_uring_enter` and `io_uring_register` stay out, as
//!   in the origin.
//! - `keyctl` gets `EPERM`. The user keyring belongs to a uid and a user
//!   namespace, and the containers of one user of the host share both: a
//!   task links a keyring with a name of its choice into it, and another
//!   task reads the name. `add_key` and `request_key` stay out, as in the
//!   origin.
//!
//! The file has no member `architectures`: `text` adds it for the host.

#![forbid(unsafe_code)]

use serde_json::Value;
use std::ffi::OsString;
use std::io::Write;
use std::os::unix::fs::OpenOptionsExt;
use std::path::{Path, PathBuf};

const PROFILE: &str = include_str!("task-seccomp.json");

/// The name that libseccomp has for a machine, as `std::env::consts::ARCH`
/// names it. The profile's rules read arguments by their place, and the
/// places are checked for these two machines alone.
pub fn architecture(machine: &str) -> Result<&'static str, String> {
    match machine {
        "x86_64" => Ok("SCMP_ARCH_X86_64"),
        "aarch64" => Ok("SCMP_ARCH_AARCH64"),
        _ => Err(format!(
            "rasta has a seccomp profile for a task on x86_64 and on aarch64, and this machine is \"{machine}\""
        )),
    }
}

/// The profile for a machine, as podman reads it.
pub fn text(machine: &str) -> Result<String, String> {
    let architecture = architecture(machine)?;
    let mut profile: Value =
        serde_json::from_str(PROFILE).map_err(|e| format!("the seccomp profile: {e}"))?;
    profile["architectures"] = vec![architecture].into();
    Ok(profile.to_string())
}

/// What the command says of the container's seccomp profile: the value of
/// each `--security-opt seccomp=VALUE`, in both spellings of an option.
/// Podman reads `:` for `=` in the value too. A word with no value gives
/// the empty text.
fn named(words: &[String]) -> Vec<&str> {
    let mut values = Vec::new();
    for (at, word) in words.iter().enumerate() {
        let said = match word.strip_prefix("--security-opt") {
            Some("") => words.get(at + 1).map(String::as_str),
            Some(rest) => rest.strip_prefix('='),
            None => None,
        };
        match said.map(|said| said.split_once(['=', ':']).unwrap_or((said, ""))) {
            Some(("seccomp", value)) => values.push(value),
            _ => {}
        }
    }
    values
}

/// Why `rasta` refuses what the command says of seccomp, when it does. The
/// words are those after `podman run`.
pub fn refusal(words: &[String]) -> Option<String> {
    if named(words).contains(&"unconfined") {
        return Some(
            "the command takes the seccomp filter from the container, and a socket of another family than IP passes beside the island: \"seccomp=unconfined\"".to_string(),
        );
    }
    // What podman does with an empty name is not rasta's to guess.
    if named(words).contains(&"") {
        return Some(
            "the command's seccomp profile names no file: \"--security-opt seccomp=\"".to_string(),
        );
    }
    for (at, word) in words.iter().enumerate() {
        let policy = match word.strip_prefix("--seccomp-policy") {
            Some("") => words.get(at + 1).map(String::as_str),
            Some(rest) => rest.strip_prefix('='),
            None => None,
        };
        // Under the policy `image`, the image names the profile, and the
        // profile of `--security-opt` counts for nothing.
        if policy.is_some_and(|policy| policy != "default") {
            return Some(format!(
                "the command lets the image name the seccomp profile: \"--seccomp-policy {}\"",
                policy.unwrap_or_default()
            ));
        }
    }
    None
}

/// The path of the profile of the run whose inner `rasta` has the number `pid`.
pub fn path(dir: &Path, pid: u32) -> PathBuf {
    dir.join(format!("seccomp-{pid}.json"))
}

/// The file of the profile for one run. It is gone when the run ends.
pub struct File(PathBuf);

impl File {
    /// Writes the profile of this host to a file of this run in `dir`.
    pub fn write(dir: &Path) -> Result<File, String> {
        let text = text(std::env::consts::ARCH)?;
        let path = path(dir, std::process::id());
        // A run that the kernel killed left its file, and this run has its number.
        let _ = std::fs::remove_file(&path);
        std::fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .mode(0o600)
            .open(&path)
            .and_then(|mut file| file.write_all(text.as_bytes()))
            .map_err(|e| format!("{}: {e}", path.display()))?;
        Ok(File(path))
    }

    /// The command `podman run ARG...` with the option that gives podman
    /// the file, before each word of the caller.
    ///
    /// The option stands there in each run. Podman takes the last profile
    /// among its options, so a profile that the command names there
    /// replaces this one. `rasta` cannot tell where podman's options end
    /// and the task's own command begins. A word behind the image that
    /// reads as a profile is the task's argument: podman takes no profile
    /// from it, and this one stands.
    pub fn command(&self, command: &[OsString]) -> Vec<OsString> {
        let mut with = command.to_vec();
        let mut option = OsString::from("--security-opt=seccomp=");
        option.push(&self.0);
        with.insert(2.min(with.len()), option);
        with
    }
}

impl Drop for File {
    fn drop(&mut self) {
        let _ = std::fs::remove_file(&self.0);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const ALLOW: (&str, u64) = ("SCMP_ACT_ALLOW", 0);
    const EPERM: (&str, u64) = ("SCMP_ACT_ERRNO", 1);
    const EINVAL: (&str, u64) = ("SCMP_ACT_ERRNO", 22);
    const ENOSYS: (&str, u64) = ("SCMP_ACT_ERRNO", 38);
    const EPROTONOSUPPORT: (&str, u64) = ("SCMP_ACT_ERRNO", 93);
    const EAFNOSUPPORT: (&str, u64) = ("SCMP_ACT_ERRNO", 97);
    const CLONE_NEWUSER: u64 = 0x1000_0000;

    fn profile() -> Value {
        serde_json::from_str(&text("x86_64").unwrap()).unwrap()
    }

    /// What the profile does with one call: the action and the errno of
    /// each rule that holds, or of the default. Two rules that hold with
    /// two outcomes are a fault of the profile, since libseccomp gives no
    /// order to rules.
    fn outcome(profile: &Value, name: &str, args: &[u64]) -> (String, u64) {
        let arg = |at: u64| args.get(at as usize).copied().unwrap_or(0);
        let mut found: Vec<(String, u64)> = Vec::new();
        for rule in profile["syscalls"].as_array().unwrap() {
            if !rule["names"].as_array().unwrap().iter().any(|n| n == name) {
                continue;
            }
            let holds = rule["args"].as_array().is_none_or(|conditions| {
                conditions.iter().all(|c| {
                    let have = arg(c["index"].as_u64().unwrap());
                    let value = c["value"].as_u64().unwrap();
                    match c["op"].as_str().unwrap() {
                        "SCMP_CMP_EQ" => have == value,
                        "SCMP_CMP_NE" => have != value,
                        "SCMP_CMP_GT" => have > value,
                        "SCMP_CMP_MASKED_EQ" => have & value == c["valueTwo"].as_u64().unwrap(),
                        other => panic!("the test knows no {other}"),
                    }
                })
            });
            if holds {
                let action = rule["action"].as_str().unwrap().to_string();
                found.push((action, rule["errnoRet"].as_u64().unwrap_or(0)));
            }
        }
        found.dedup();
        assert!(found.len() <= 1, "{name} {args:?}: {found:?}");
        found.pop().unwrap_or((
            profile["defaultAction"].as_str().unwrap().to_string(),
            profile["defaultErrnoRet"].as_u64().unwrap(),
        ))
    }

    fn does(name: &str, args: &[u64]) -> (String, u64) {
        outcome(&profile(), name, args)
    }

    fn is(outcome: (String, u64), want: (&str, u64)) -> bool {
        (outcome.0.as_str(), outcome.1) == want
    }

    #[test]
    fn a_socket_has_one_of_four_families() {
        let profile = profile();
        let families = [
            libc::AF_UNIX,
            libc::AF_INET,
            libc::AF_INET6,
            libc::AF_NETLINK,
        ];
        let mut tried: Vec<u64> = (0..=64).collect();
        // A family that the kernel cuts to a permitted one is no permitted family.
        tried.extend([255, 0xffff, 0xffff_ffff, 0x1_0000_0002, u64::MAX]);
        for family in tried {
            let permitted = families.iter().any(|f| *f as u64 == family);
            for call in ["socket", "socketpair"] {
                for kind in [libc::SOCK_STREAM, libc::SOCK_DGRAM, libc::SOCK_RAW] {
                    let got = outcome(&profile, call, &[family, kind as u64, 0]);
                    let want = if permitted { ALLOW } else { EAFNOSUPPORT };
                    assert!(is(got.clone(), want), "{call} {family}: {got:?}");
                }
            }
        }
        assert!(is(
            does("socket", &[libc::AF_VSOCK as u64, 1, 0]),
            EAFNOSUPPORT
        ));
        assert_eq!(libc::AF_VSOCK, 40);
        // The audit socket of netlink, as in the origin.
        assert!(is(does("socket", &[16, 3, 9]), EINVAL));
        assert!(is(does("socket", &[16, 3, 0]), ALLOW));
        // No call names a family behind a pointer.
        assert!(is(does("socketcall", &[1, 0]), ENOSYS));
    }

    #[test]
    fn an_ip_socket_has_one_of_five_protocols() {
        let profile = profile();
        // The default of the type, ICMP, TCP, UDP and ICMPv6.
        let protocols = [0u64, 1, 6, 17, 58];
        let mut tried: Vec<u64> = (0..=300).collect();
        // SCTP, SMC and MPTCP, and numbers that the kernel cuts to a permitted one.
        assert!([132, 256, 262].iter().all(|other| tried.contains(other)));
        tried.extend([0xffff, 0xffff_ffff, 0x1_0000_0000, 0x1_0000_0006, u64::MAX]);
        for family in [libc::AF_INET as u64, libc::AF_INET6 as u64] {
            for protocol in &tried {
                let want = match protocols.contains(protocol) {
                    true => ALLOW,
                    false => EPROTONOSUPPORT,
                };
                for call in ["socket", "socketpair"] {
                    for kind in [libc::SOCK_STREAM, libc::SOCK_DGRAM, libc::SOCK_RAW] {
                        let got = outcome(&profile, call, &[family, kind as u64, *protocol]);
                        assert!(is(got.clone(), want), "{call} {family} {protocol}: {got:?}");
                    }
                }
            }
        }
        assert_eq!(libc::EPROTONOSUPPORT, 93);
        // A unix socket has no such rule.
        assert!(is(does("socket", &[1, 1, 262]), ALLOW));
    }

    #[test]
    fn no_call_reaches_a_keyring() {
        // The user keyring belongs to a uid and a user namespace, and the
        // containers of one user of the host share both.
        for args in [&[0u64, 0, 0][..], &[1, 0], &[8, 0xffff_fffc], &[u64::MAX]] {
            assert!(is(does("keyctl", args), EPERM), "{args:?}");
        }
        for call in ["add_key", "request_key"] {
            assert!(is(does(call, &[0, 0, 0]), ENOSYS), "{call}");
        }
    }

    #[test]
    fn no_call_makes_a_user_namespace_or_a_ring() {
        for call in ["unshare", "clone"] {
            assert!(is(does(call, &[CLONE_NEWUSER]), EPERM), "{call}");
            assert!(is(
                does(call, &[CLONE_NEWUSER | libc::CLONE_NEWNET as u64]),
                EPERM
            ));
            assert!(is(does(call, &[u64::MAX]), EPERM));
            // A thread, a child, and another namespace pass.
            assert!(is(does(call, &[0x003d_0f00]), ALLOW), "{call}");
            assert!(is(does(call, &[libc::SIGCHLD as u64]), ALLOW));
            assert!(is(does(call, &[libc::CLONE_NEWNS as u64]), ALLOW));
        }
        for call in [
            "clone3",
            "io_uring_setup",
            "io_uring_enter",
            "io_uring_register",
        ] {
            assert!(is(does(call, &[0, 0, 0]), ENOSYS), "{call}");
        }
    }

    #[test]
    fn each_call_has_one_outcome_and_plain_work_passes() {
        let profile = profile();
        let mut names: Vec<&str> = profile["syscalls"]
            .as_array()
            .unwrap()
            .iter()
            .flat_map(|rule| rule["names"].as_array().unwrap())
            .map(|name| name.as_str().unwrap())
            .collect();
        names.sort_unstable();
        names.dedup();
        assert!(names.len() > 400, "{}", names.len());
        // `outcome` fails when two rules hold with two outcomes.
        let values = [
            0,
            1,
            2,
            8,
            9,
            10,
            16,
            17,
            40,
            CLONE_NEWUSER,
            0x20008,
            0xffff_ffff,
            u64::MAX,
        ];
        for name in &names {
            for first in values {
                for third in [0, 9, 17] {
                    outcome(&profile, name, &[first, 1, third]);
                }
            }
        }
        for call in [
            "read",
            "write",
            "openat",
            "execve",
            "mmap",
            "connect",
            "bind",
            "listen",
            "accept4",
            "sendto",
            "recvfrom",
            "sendmsg",
            "recvmsg",
            "setsockopt",
            "epoll_wait",
            "futex",
            "fork",
            "vfork",
            "wait4",
            "setuid",
            "setgid",
            "chown",
            "getrandom",
            "statx",
        ] {
            assert!(names.contains(&call), "{call}");
            assert!(is(does(call, &[3, 0, 0]), ALLOW), "{call}");
        }
    }

    #[test]
    fn the_profile_names_the_architecture_of_the_host_alone() {
        for (machine, name) in [
            ("x86_64", "SCMP_ARCH_X86_64"),
            ("aarch64", "SCMP_ARCH_AARCH64"),
        ] {
            assert_eq!(architecture(machine), Ok(name));
            let profile: Value = serde_json::from_str(&text(machine).unwrap()).unwrap();
            assert_eq!(profile["architectures"], serde_json::json!([name]));
            assert!(profile.get("archMap").is_none());
            assert_eq!(profile["defaultAction"], "SCMP_ACT_ERRNO");
            assert_eq!(profile["defaultErrnoRet"], 38);
            assert_eq!(profile["syscalls"].as_array().unwrap().len(), 65);
        }
        // The embedded file names none: podman takes one of the two members.
        let embedded: Value = serde_json::from_str(PROFILE).unwrap();
        assert!(embedded.get("architectures").is_none());
        for machine in ["riscv64", "x86", "arm", ""] {
            let error = text(machine).unwrap_err();
            assert!(error.contains("x86_64") && !error.contains('\n'), "{error}");
        }
        assert!(architecture(std::env::consts::ARCH).is_ok());
    }

    fn words(text: &[&str]) -> Vec<String> {
        text.iter().map(|word| word.to_string()).collect()
    }

    #[test]
    fn a_command_without_a_filter_is_refused() {
        for command in [
            &["--security-opt", "seccomp=unconfined", "image"][..],
            &["--security-opt=seccomp=unconfined", "image"],
            &["--security-opt", "seccomp:unconfined", "image"],
            &["--security-opt=seccomp:unconfined", "image"],
            // A profile of the command's own does not excuse a second word.
            &[
                "--security-opt",
                "seccomp=/p.json",
                "--security-opt",
                "seccomp=unconfined",
                "i",
            ],
        ] {
            let refusal = refusal(&words(command)).expect("no refusal");
            assert!(refusal.contains("unconfined"), "{refusal}");
        }
        // The image names the profile under this policy, and the task made the image.
        for command in [
            &["--seccomp-policy", "image", "image"][..],
            &["--seccomp-policy=image", "image"],
            &["--seccomp-policy=other", "image"],
        ] {
            let refusal = refusal(&words(command)).expect("no refusal");
            assert!(refusal.contains("--seccomp-policy"), "{refusal}");
        }
        for command in [
            &["image", "true"][..],
            &["--security-opt", "seccomp=/home/me/p.json", "image"],
            &["--security-opt=seccomp=p.json", "image"],
            &["--security-opt", "label=disable", "image"],
            &["--security-opt", "no-new-privileges", "image"],
            &["--seccomp-policy=default", "image"],
            &["--seccomp-policy", "default", "image"],
        ] {
            assert_eq!(refusal(&words(command)), None, "{command:?}");
        }
    }

    #[test]
    fn each_command_gets_the_file_before_its_own_words() {
        let dir = std::env::temp_dir().join(format!("rasta-test-{}-profile", std::process::id()));
        std::fs::create_dir_all(&dir).unwrap();
        let command = |words: &[&str]| -> Vec<OsString> {
            ["podman", "run"]
                .iter()
                .chain(words)
                .map(OsString::from)
                .collect()
        };
        let path = dir.join(format!("seccomp-{}.json", std::process::id()));
        let mut option = OsString::from("--security-opt=seccomp=");
        option.push(&path);
        // A file that a killed run left is no obstacle.
        std::fs::write(&path, "left").unwrap();
        for words in [
            &["--security-opt", "label=disable", "image", "sh"][..],
            // A profile among podman's options follows rasta's, and podman
            // takes the last.
            &["--security-opt", "seccomp=/p.json", "image"],
            &["--security-opt=seccomp:/p.json", "image"],
            // A word of the task's own command is no option of podman, and
            // takes nothing away.
            &["image", "tool", "--security-opt", "seccomp=x"],
            &["image", "tool", "--security-opt=seccomp=x"],
        ] {
            let own = command(words);
            let file = File::write(&dir).unwrap();
            let written = std::fs::read_to_string(&path).unwrap();
            assert!(written == text(std::env::consts::ARCH).unwrap());
            use std::os::unix::fs::PermissionsExt;
            let mode = std::fs::metadata(&path).unwrap().permissions().mode();
            assert_eq!(mode & 0o777, 0o600);
            let with = file.command(&own);
            assert_eq!(with[..2], own[..2]);
            assert_eq!(with[2], option, "{words:?}");
            assert_eq!(with[3..], own[2..]);
            // The file ends with the run.
            drop(file);
            assert_eq!(std::fs::read_dir(&dir).unwrap().count(), 0);
        }
        std::fs::remove_dir(&dir).unwrap();
    }

    #[test]
    fn a_profile_with_no_name_is_refused() {
        for command in [
            &["--security-opt", "seccomp=", "image"][..],
            &["--security-opt=seccomp=", "image"],
            &["--security-opt", "seccomp:", "image"],
            &["--security-opt=seccomp", "image"],
            &["--security-opt", "seccomp", "image"],
            &["image", "tool", "--security-opt", "seccomp="],
        ] {
            let refusal = refusal(&words(command)).expect("no refusal");
            assert!(refusal.contains("names no file"), "{refusal}");
        }
    }
}
