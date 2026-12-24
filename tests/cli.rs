//! The commands of the binary, as a caller sees them: output and exit status.

use std::process::{Command, Output};

fn rasta(args: &[&str]) -> Output {
    Command::new(env!("CARGO_BIN_EXE_rasta"))
        .args(args)
        .output()
        .unwrap()
}

fn status(args: &[&str]) -> i32 {
    rasta(args).status.code().unwrap()
}

#[test]
fn check_prints_the_canonical_text() {
    let out = rasta(&[
        "check",
        "--allow",
        "out https to API.example.com.; in udp 4433",
        "--allow",
        "out tcp to 192.0.2.7/32:22",
    ]);
    assert_eq!(out.status.code(), Some(0));
    assert_eq!(
        String::from_utf8(out.stdout).unwrap(),
        "out https to api.example.com\nin udp 4433\nout tcp to 192.0.2.7:22\n"
    );
    let empty = rasta(&["check"]);
    assert_eq!((empty.status.code(), empty.stdout.len()), (Some(0), 0));
}

#[test]
fn check_names_the_place_of_an_error() {
    let out = rasta(&[
        "check",
        "--allow",
        "out https",
        "--allow",
        "out https; out tcp to public:0",
    ]);
    assert_eq!(out.status.code(), Some(2));
    assert!(out.stdout.is_empty());
    let error = String::from_utf8(out.stderr).unwrap();
    assert_eq!(error.lines().count(), 1, "{error}");
    assert!(
        error.contains("allowance 3, word 4 \"public:0\""),
        "{error}"
    );
    assert_eq!(status(&["check", "--allow"]), 2);
    assert_eq!(status(&["check", "out https"]), 2);
    assert_eq!(status(&["nothing"]), 2);
    assert_eq!(status(&[]), 2);
}

#[test]
fn within_says_yes_or_no() {
    // RFC 0001: "out https to api.example.com is within out https".
    assert_eq!(
        status(&[
            "within",
            "--set",
            "out https to api.example.com",
            "--of",
            "out https"
        ]),
        0
    );
    assert_eq!(
        status(&[
            "within",
            "--set",
            "out https",
            "--of",
            "out https to api.example.com"
        ]),
        1
    );
    // RFC 0002: https within tls within tcp; a set is within the union that holds it.
    assert_eq!(
        status(&[
            "within",
            "--set",
            "out https",
            "--of",
            "out tcp to public:*"
        ]),
        0
    );
    assert_eq!(
        status(&[
            "within",
            "--set",
            "out tcp to public:443",
            "--of",
            "out https"
        ]),
        1
    );
    assert_eq!(
        status(&[
            "within",
            "--of",
            "out https; in udp 4433",
            "--set",
            "in udp 4433"
        ]),
        0
    );
    assert_eq!(
        status(&[
            "within",
            "--set",
            "out tcp to host:22",
            "--of",
            "out tcp to public:*"
        ]),
        1
    );
    assert_eq!(status(&["within", "--set", "", "--of", ""]), 0);
    assert_eq!(
        status(&["within", "--set", "out htps", "--of", "out https"]),
        2
    );
    assert_eq!(status(&["within", "--set", "out https"]), 2);
    assert_eq!(
        status(&["within", "--set", "out https", "--set", "out https"]),
        2
    );
    assert_eq!(status(&["within", "out https", "out https"]), 2);
}

#[test]
fn run_refuses_before_it_starts_anything() {
    for (args, why) in [
        (
            &["run", "--", "docker", "run", "image"][..],
            "not \"podman run\"",
        ),
        (
            &["run", "--", "podman", "run", "--network=host", "image"],
            "names a network",
        ),
        (
            &["run", "--", "podman", "run", "--net", "host", "image"],
            "names a network",
        ),
        (
            &[
                "run",
                "--allow",
                "out udp to 192.0.2.7:4433",
                "--",
                "podman",
                "run",
                "image",
            ],
            "does not enforce \"out udp to 192.0.2.7:4433\"",
        ),
        (
            &[
                "run",
                "--allow",
                "out https; in tcp 8080",
                "--",
                "podman",
                "run",
                "image",
            ],
            "does not enforce \"in tcp 8080\"",
        ),
        (
            &[
                "run",
                "--allow",
                "out https to",
                "--",
                "podman",
                "run",
                "image",
            ],
            "allowance 1, word 4",
        ),
    ] {
        let out = rasta(args);
        let error = String::from_utf8(out.stderr).unwrap();
        assert_eq!(out.status.code(), Some(2), "{args:?}: {error}");
        assert!(
            error.contains(why) && error.lines().count() == 1,
            "{args:?}: {error}"
        );
    }
}
