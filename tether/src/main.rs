//! sealab-tether: a default-deny network for a rootless container.
//!
//! One binary. `check`, `within`, `ranges` and `up` are its commands. podman starts it as its monitor with `--api-version` as the first
//! word, as `seat` says.
//! `gate`, `opener`, `mover` and `resolver` are the processes that `up` starts,
//! each as this binary again.
//!
//! `unsafe` stands in the module `sys` alone. Each other module forbids it. The
//! build that misbehaves on purpose has one more module with `unsafe`,
//! `misbehave`, which the release build lacks.

#![deny(unsafe_code)]

mod allow;
mod caller;
mod claim;
mod confine;
mod decide;
mod dns;
mod facts;
mod flow;
mod gate;
mod handed;
mod hello;
mod island;
mod join;
mod limits;
mod log;
#[cfg(feature = "misbehave")]
mod misbehave;
mod mover;
mod name;
mod netlink;
mod opener;
mod pool;
mod processes;
mod refused;
mod resolver;
mod seat;
mod seccomp;
mod serve;
mod streams;
mod sys;
mod up;
mod wire;

use allow::Set;
use std::ffi::OsString;
use std::io::Write;
use std::os::unix::ffi::OsStrExt;
use std::process::exit;

const USAGE: &str = "\
sealab-tether check [--allow A]...
sealab-tether within [--set A]... [--of B]...
sealab-tether ranges
sealab-tether up [--allow A]... [--facts FILE] --at PATH";

fn fail(message: &str) -> ! {
    eprintln!("sealab-tether: {message}");
    exit(processes::USAGE)
}

/// Reads pairs of an option and its value into one set for each option. One
/// option holds a set, several options add up, and an option that is absent
/// gives the empty set.
fn sets<const N: usize>(command: &str, options: [&str; N], args: &[OsString]) -> [Set; N] {
    let mut sets: [Set; N] = std::array::from_fn(|_| Set::default());
    for pair in args.chunks(2) {
        let at = options.iter().position(|option| pair[0] == *option);
        let (Some(at), Some(text)) = (at, pair.get(1).and_then(|text| text.to_str())) else {
            fail(&format!(
                "\"sealab-tether {command}\" takes {} with a set after each",
                options.join(" and ")
            ));
        };
        if let Err(error) = sets[at].extend(text) {
            // With one option, the place in the set says enough.
            match N {
                1 => fail(&error.to_string()),
                _ => fail(&format!("{}: {error}", options[at])),
            }
        }
    }
    sets
}

/// Writes to standard output. A reader that is gone is no error of the command.
fn print(text: &str) {
    let _ = std::io::stdout().write_all(text.as_bytes());
}

fn main() {
    let args: Vec<OsString> = std::env::args_os().skip(1).collect();
    let command = args
        .first()
        .and_then(|command| command.to_str())
        .unwrap_or("");
    let rest = args.get(1..).unwrap_or_default();
    match command {
        "check" => {
            let [set] = sets("check", ["--allow"], rest);
            for closed in set
                .0
                .iter()
                .filter(|allowance| decide::is_dns_alone(allowance))
            {
                // `eprintln` panics when standard error takes no line.
                let _ = writeln!(
                    std::io::stderr(),
                    "sealab-tether: warning: \"{closed}\" opens no connection: no allowance opens port 53, \
                     where sealab-tether itself answers lookups; it still counts for the lookups that pass"
                );
            }
            if !set.0.is_empty() {
                print(&format!("{set}\n"));
            }
        }
        "within" => {
            let [set, of] = sets("within", ["--set", "--of"], rest);
            if set.within(&of) {
                return;
            }
            if let Some(outside) = set.outside(&of) {
                let lent: Vec<String> = of.0.iter().map(|b| format!("\"{b}\"")).collect();
                match lent.is_empty() {
                    true => {
                        eprintln!(
                            "sealab-tether: \"{outside}\" is not within the lent set, which is empty"
                        )
                    }
                    false => eprintln!(
                        "sealab-tether: \"{outside}\" is not within the lent set: {}",
                        lent.join(", ")
                    ),
                }
                exit(1);
            }
        }
        "ranges" => {
            if !rest.is_empty() {
                fail("\"sealab-tether ranges\" takes no argument");
            }
            let lines: Vec<String> = allow::RANGES
                .iter()
                .map(|range| format!("{range}\n"))
                .collect();
            print(&lines.concat());
        }
        "up" => exit(up::main(rest)),
        "--api-version" => exit(seat::main(&args)),
        // It is believed that podman asks its monitor for its version before it
        // takes it.
        "--version" => print(seat::VERSION),
        "gate" | "opener" | "mover" | "resolver" => {
            let texts: Vec<String> = rest
                .iter()
                .map(|arg| arg.to_string_lossy().into_owned())
                .collect();
            // The first word says whether the process confines itself.
            let (confined, texts) = match texts.split_first() {
                Some((word, texts)) if word == processes::CONFINE => (true, texts),
                Some((word, texts)) if word == processes::NO_CONFINE => (false, texts),
                _ => {
                    eprintln!("sealab-tether {command}: \"sealab-tether up\" starts this process");
                    exit(processes::USAGE);
                }
            };
            // The process has copies of its arguments, and no thread yet. Its
            // `argv[0]` is its row, as `up` made it.
            if let Some(row) = std::env::args_os().next() {
                sys::set_row(row.as_bytes());
            }
            let ended = match command {
                "gate" => gate::main(texts, confined),
                "opener" => opener::main(texts, confined),
                "mover" => mover::main(texts, confined),
                _ => resolver::main(texts, confined),
            };
            if let Err(error) = ended {
                eprintln!("sealab-tether {command}: {error}");
                exit(processes::FAILED);
            }
        }
        _ => {
            eprintln!("{USAGE}");
            exit(processes::USAGE);
        }
    }
}
