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

fn stdout(out: &Output) -> String {
    String::from_utf8(out.stdout.clone()).unwrap()
}

fn stderr(out: &Output) -> String {
    String::from_utf8(out.stderr.clone()).unwrap()
}

/// `rasta within` over two sets, one allowance in each text.
fn within(set: &[&str], of: &[&str]) -> Output {
    let mut args = vec!["within"];
    for text in set {
        args.extend(["--set", text]);
    }
    for text in of {
        args.extend(["--of", text]);
    }
    rasta(&args)
}

#[test]
fn check_prints_the_normal_text() {
    let out = rasta(&[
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
    // One line, with `, ` between two allowances.
    let line = "out tls to api.example.com:443, in udp 4433 from 203.0.113.0/24, out tcp to 192.0.2.7:22, out tcp to [2001:db8::7]:1-65535\n";
    assert_eq!(stdout(&out), line);
    // The printed line is a set, and a request with the same print.
    assert_eq!(stdout(&rasta(&["check", "--allow", line.trim_end()])), line);
    assert_eq!(stdout(&rasta(&["check", "--allow", line])), line);
    // One option holds a set, with a comma or a newline between two
    // allowances, and several options add up.
    let out = rasta(&[
        "check",
        "--allow",
        "out tls to api.example.com:443,in udp 4433 from 203.0.113.0/24",
        "--allow",
        "",
        "--allow",
        "out tcp to 192.0.2.7:22\nout tcp to [2001:db8::7]:1-65535\n",
    ]);
    assert_eq!(stdout(&out), line);
    // The empty set prints nothing.
    for empty in [rasta(&["check"]), rasta(&["check", "--allow", ""])] {
        assert_eq!((empty.status.code(), empty.stdout.len()), (Some(0), 0));
    }
    // A fault names the place of its allowance in the whole.
    let out = rasta(&[
        "check",
        "--allow",
        "out tls to public:443, out tcp to host:22",
        "--allow",
        "out tcp to host:23, out ftp to host:21",
    ]);
    assert_eq!(out.status.code(), Some(2));
    assert!(
        stderr(&out).starts_with("rasta: allowance 4: \"out ftp to host:21\": "),
        "{}",
        stderr(&out)
    );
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
        "out tls to a.example:443; out tls to b.example:443",
        ",out tls to a.example:443",
        "\nout tls to b.example:443",
        "out tcp to 127.0.0.1:5432",
        " ",
    ] {
        let out = rasta(&["check", "--allow", text]);
        assert_eq!(out.status.code(), Some(2), "{text:?}");
        assert!(out.stdout.is_empty(), "{text:?}");
        let error = stderr(&out);
        assert!(error.starts_with("rasta: allowance 1: \""), "{error}");
        assert_eq!(error.lines().count(), 1, "{error}");
    }
}

#[test]
fn an_error_names_the_place_and_the_text_that_works() {
    // The two examples of RFC 0003, "Where the texts stand".
    let out = rasta(&[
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
        "rasta: allowance 2: \"out https to example.com\": no protocol \"https\". Write: out tls to example.com:443\n"
    );
    let out = rasta(&["check", "--allow", "out tcp to localhost:5432"]);
    assert_eq!(
        stderr(&out),
        "rasta: allowance 1: \"out tcp to localhost:5432\": \"localhost\" is the task itself. For the host, write: out tcp to host:5432\n"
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
        let error = stderr(&rasta(&["check", "--allow", text]));
        let repair = error.trim_end().rsplit_once("rite: ").unwrap().1;
        let out = rasta(&["check", "--allow", repair]);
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
        (&[" "], &lent[..], 2),
        // A set in one option, on either side.
        (
            &["out tls to a.example:443, in udp 4433 from public"],
            &["in udp 4433 from public\nout tls to public:443"],
            0,
        ),
        (
            &["out tls to a.example:443, out tcp to host:22"],
            &["out tls to public:443, in udp 4433 from public"],
            1,
        ),
        (&[""], &lent[..], 0),
        (&["out tls to a.example:443,"], &lent[..], 2),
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
        "rasta: \"out tcp to 192.0.2.7:22\" is not within the lent set: \"out tls to public:443\"\n"
    );
    let out = within(&["out tls to public:443", "out tcp to host:22"], &[]);
    assert_eq!(
        stderr(&out),
        "rasta: \"out tls to public:443\" is not within the lent set, which is empty\n"
    );
    let out = within(&["out htps to example.com:443"], &lent);
    assert_eq!(
        stderr(&out),
        "rasta: --set: allowance 1: \"out htps to example.com:443\": no protocol \"htps\": \"out\" takes tcp, udp or tls\n"
    );
    assert_eq!(status(&["within", "--set"]), 2);
    assert_eq!(status(&["within", "out tls to public:443"]), 2);
    assert_eq!(status(&["within", "--allow", "out tls to public:443"]), 2);
}

#[test]
fn ranges_prints_the_list_of_ranges() {
    let out = rasta(&["ranges"]);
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

#[test]
fn run_refuses_before_it_starts_anything() {
    for (args, why) in [
        (
            &["run", "--", "docker", "run", "image"][..],
            "rasta: the command is not \"podman run\"",
        ),
        (
            &["run", "--", "podman", "run", "--network=host", "image"],
            "rasta: the command names a network: \"--network=host\"",
        ),
        (
            &["run", "--", "podman", "run", "--net", "host", "image"],
            "rasta: the command names a network: \"--net\"",
        ),
        (
            &["run", "--", "podman", "run", "--privileged", "image"],
            "rasta: the command gives the container each capability over the island: \"--privileged\"",
        ),
        (
            &["run", "--", "podman", "run", "--cap-add", "net_admin", "image"],
            "rasta: the command adds the capability NET_ADMIN, which reaches the island: \"--cap-add net_admin\"",
        ),
        (
            &["run", "--", "podman", "run", "--cap-add=chown,CAP_NET_RAW", "image"],
            "rasta: the command adds the capability NET_RAW, which reaches the island: \"--cap-add=chown,CAP_NET_RAW\"",
        ),
        (
            &["run", "--", "podman", "run", "--restart=always", "image"],
            "rasta: the container would outlive rasta: \"--restart=always\"",
        ),
        (
            &["run", "--", "podman", "run", "-d", "image"],
            "rasta: the command detaches the container, which would outlive rasta: \"-d\". A word of the task's own command counts too: write it inside sh -c",
        ),
        (
            &["run", "--", "podman", "run", "--pod", "p", "image"],
            "rasta: the container would outlive rasta: \"--pod p\"",
        ),
        (
            &["run", "--", "podman", "run", "--pid=host", "image"],
            "rasta: the command gives the container a pid namespace that is not its own: \"--pid=host\"",
        ),
        (
            &["run", "--", "podman", "run", "--userns=keep-id", "image"],
            "rasta: the command changes the user namespace of the container: \"--userns=keep-id\"",
        ),
        (
            &[
                "run",
                "--allow",
                "out https to example.com",
                "--",
                "podman",
                "run",
                "image",
            ],
            "rasta: allowance 1: \"out https to example.com\": no protocol \"https\". Write: out tls to example.com:443",
        ),
        (
            &[
                "run",
                "--allow",
                "out tcp to host:3000",
                "--allow",
                "out tcp to localhost:5432",
                "--",
                "podman",
                "run",
                "image",
            ],
            "rasta: allowance 2: \"out tcp to localhost:5432\": \"localhost\" is the task itself. For the host, write: out tcp to host:5432",
        ),
    ] {
        let out = rasta(args);
        assert_eq!(out.status.code(), Some(2), "{args:?}");
        assert_eq!(stderr(&out), format!("{why}\n"), "{args:?}");
    }
}

#[test]
fn run_refuses_a_task_with_no_seccomp_filter() {
    for (words, line) in [
        (
            &["--security-opt", "seccomp=unconfined", "image"][..],
            "rasta: the command takes the seccomp filter from the container, and a socket of another family than IP passes beside the island: \"seccomp=unconfined\"\n",
        ),
        (
            &["--security-opt=seccomp:unconfined", "image"],
            "rasta: the command takes the seccomp filter from the container, and a socket of another family than IP passes beside the island: \"seccomp=unconfined\"\n",
        ),
        (
            &["--seccomp-policy=image", "image"],
            "rasta: the command lets the image name the seccomp profile: \"--seccomp-policy image\"\n",
        ),
    ] {
        let out = rasta(&[&["run", "--", "podman", "run"][..], words].concat());
        assert_eq!(out.status.code(), Some(2), "{words:?}");
        assert_eq!(stderr(&out), line);
    }
}

#[test]
fn a_process_of_a_run_is_no_command_of_a_caller() {
    // Each of the four takes the word of its confinement first, and then its descriptors.
    for process in ["gate", "opener", "mover", "resolver"] {
        let out = rasta(&[process]);
        assert_eq!(out.status.code(), Some(2), "{process}");
        assert!(stderr(&out).contains("\"rasta run\" starts this process"));
        let out = rasta(&[process, "64", "65"]);
        assert_eq!(out.status.code(), Some(2), "{process}");
    }
    // With the word and no descriptor, the process ends before it confines itself.
    let out = rasta(&["mover", "confine"]);
    assert_eq!(out.status.code(), Some(3));
    assert_eq!(
        stderr(&out),
        "rasta mover: the mover takes two descriptors\n"
    );
    let out = rasta(&["mover", "no-confine", "3999", "3998"]);
    assert_eq!(out.status.code(), Some(3));
    assert!(stderr(&out).starts_with("rasta mover: descriptor 3999: "));
}
