//! rasta: a default-deny network for a rootless container.
//!
//! One binary. `check`, `within`, `ranges` and `run` are its commands. `gate`, `opener`
//! and `resolver` are the pieces that `run` starts, each as this binary again.
//!
//! `unsafe` stands in the module `sys` alone. Each other module forbids it.

#![deny(unsafe_code)]

mod allow;
mod decide;
mod dns;
mod facts;
mod gate;
mod hello;
mod island;
mod join;
mod name;
mod opener;
mod resolver;
mod run;
mod sys;
mod wire;

use allow::Set;
use std::ffi::OsString;
use std::io::Write;
use std::process::exit;

const USAGE: &str = "\
rasta check [--allow A]...
rasta within [--set A]... [--of B]...
rasta ranges
rasta run [--allow A]... [--facts FILE] [--nameserver ADDR]... -- podman run ARG...";

fn fail(message: &str) -> ! {
    eprintln!("rasta: {message}");
    exit(run::USAGE)
}

/// Reads pairs of an option and its value into one set for each option. One
/// option holds one allowance, and an option that is absent gives the empty set.
fn sets<const N: usize>(command: &str, options: [&str; N], args: &[OsString]) -> [Set; N] {
    let mut sets: [Set; N] = std::array::from_fn(|_| Set::default());
    for pair in args.chunks(2) {
        let at = options.iter().position(|option| pair[0] == *option);
        let (Some(at), Some(text)) = (at, pair.get(1).and_then(|text| text.to_str())) else {
            fail(&format!(
                "\"rasta {command}\" takes {} with one allowance after each",
                options.join(" and ")
            ));
        };
        if let Err(error) = sets[at].add(text) {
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
                        eprintln!("rasta: \"{outside}\" is not within the lent set, which is empty")
                    }
                    false => eprintln!(
                        "rasta: \"{outside}\" is not within the lent set: {}",
                        lent.join(", ")
                    ),
                }
                exit(1);
            }
        }
        "ranges" => {
            if !rest.is_empty() {
                fail("\"rasta ranges\" takes no argument");
            }
            let lines: Vec<String> = allow::RANGES
                .iter()
                .map(|range| format!("{range}\n"))
                .collect();
            print(&lines.concat());
        }
        "run" => exit(run::main(rest)),
        "gate" | "opener" | "resolver" => {
            let texts: Vec<String> = rest
                .iter()
                .map(|arg| arg.to_string_lossy().into_owned())
                .collect();
            let ended = match command {
                "gate" => gate::main(&texts),
                "opener" => opener::main(&texts),
                _ => resolver::main(&texts),
            };
            if let Err(error) = ended {
                eprintln!("rasta {command}: {error}");
                exit(run::FAILED);
            }
        }
        _ => {
            eprintln!("{USAGE}");
            exit(run::USAGE);
        }
    }
}
