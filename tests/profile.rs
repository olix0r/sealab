//! The seccomp profile of a container behind `rasta up`, as podman reads it:
//! `examples/podman/seccomp.json`.
//!
//! The island holds IP traffic alone. A socket of another family passes
//! beside it: two containers with no network exchange bytes over `AF_VSOCK`
//! under podman's default profile. So the profile holds three things. A
//! socket has the family `AF_UNIX`, `AF_INET`, `AF_INET6` or `AF_NETLINK`. No
//! call makes a user namespace, in which the task would hold each capability
//! over a network namespace of its own. No call reaches `io_uring`, which
//! makes a socket with no check of seccomp.
//!
//! # The origin of the file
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
//! - `socketcall` is not there: it hides the family of a socket behind a
//!   pointer, where no filter reads it.
//! - `archMap` has x86_64 and aarch64, and no architecture below either.
//!   Podman takes the entry of its host alone, so the filter ends a thread
//!   that makes a 32-bit or an x32 call. The rules read arguments by their
//!   place, and the places are checked for these two machines alone.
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

use serde_json::Value;

const ALLOW: (&str, u64) = ("SCMP_ACT_ALLOW", 0);
const EPERM: (&str, u64) = ("SCMP_ACT_ERRNO", 1);
const EINVAL: (&str, u64) = ("SCMP_ACT_ERRNO", 22);
const ENOSYS: (&str, u64) = ("SCMP_ACT_ERRNO", 38);
const EPROTONOSUPPORT: (&str, u64) = ("SCMP_ACT_ERRNO", 93);
const EAFNOSUPPORT: (&str, u64) = ("SCMP_ACT_ERRNO", 97);
const CLONE_NEWUSER: u64 = 0x1000_0000;

/// The file, as it is in the repository.
fn profile() -> Value {
    let file = concat!(env!("CARGO_MANIFEST_DIR"), "/examples/podman/seccomp.json");
    serde_json::from_str(&std::fs::read_to_string(file).unwrap()).unwrap()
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

/// The architectures that podman gives the runtime on a host: those of the
/// entry of `archMap` for that host, and the ones below it.
fn architectures(profile: &Value, host: &str) -> Vec<String> {
    let entries = profile["archMap"].as_array().expect("no archMap");
    let mut found = entries.iter().filter(|entry| entry["architecture"] == host);
    let entry = found.next().unwrap_or_else(|| panic!("no entry of {host}"));
    assert!(found.next().is_none(), "two entries of {host}");
    let below = entry["subArchitectures"].as_array().unwrap();
    std::iter::once(&entry["architecture"])
        .chain(below)
        .map(|name| name.as_str().unwrap().to_string())
        .collect()
}

#[test]
fn each_host_gets_its_own_64_bit_architecture_alone() {
    let profile = profile();
    for host in ["SCMP_ARCH_X86_64", "SCMP_ARCH_AARCH64"] {
        assert_eq!(architectures(&profile, host), [host]);
    }
    assert_eq!(profile["archMap"].as_array().unwrap().len(), 2);
    // Podman refuses a profile that has both members.
    assert!(profile.get("architectures").is_none());
}

#[test]
fn a_call_that_no_rule_names_fails_and_each_rule_holds_on_each_host() {
    let profile = profile();
    assert_eq!(profile["defaultAction"], "SCMP_ACT_ERRNO");
    assert_eq!(profile["defaultErrnoRet"], 38);
    let rules = profile["syscalls"].as_array().unwrap();
    assert_eq!(rules.len(), 65);
    // With `includes` or `excludes`, a rule depends on the capabilities or
    // the architecture, and `outcome` reads neither.
    for rule in rules {
        for key in rule.as_object().unwrap().keys() {
            assert!(
                ["names", "action", "errnoRet", "args"].contains(&key.as_str()),
                "{key}"
            );
        }
    }
}
