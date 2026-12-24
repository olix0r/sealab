//! rasta: a default-deny network for a rootless container.
//!
//! One binary. `check`, `within` and `run` are its commands. `gate`, `opener`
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
rasta within --set A --of B
rasta run [--allow A]... [--facts FILE] [--nameserver ADDR]... -- podman run ARG...";

fn fail(message: &str) -> ! {
    eprintln!("rasta: {message}");
    exit(run::USAGE)
}

/// Reads pairs of an option and its value into one set for each option.
fn sets<const N: usize>(command: &str, options: [&str; N], args: &[OsString]) -> [Set; N] {
    let mut sets: [Set; N] = std::array::from_fn(|_| Set::default());
    let mut pairs = args.chunks(2);
    for pair in &mut pairs {
        let at = options.iter().position(|option| pair[0] == *option);
        let (Some(at), Some(text)) = (at, pair.get(1).and_then(|text| text.to_str())) else {
            fail(&format!(
                "\"rasta {command}\" takes {} with a text after each",
                options.join(" and ")
            ));
        };
        if let Err(error) = sets[at].add(text) {
            fail(&format!("{}: {error}", options[at]));
        }
    }
    sets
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
            // A reader that is gone is no error of the set.
            let _ = std::io::stdout().write_all(set.to_string().as_bytes());
        }
        "within" => {
            if rest.len() != 4 || rest[0] == rest[2] {
                fail("\"rasta within\" takes --set A --of B");
            }
            let [set, of] = sets("within", ["--set", "--of"], rest);
            exit(if set.within(&of) { 0 } else { 1 });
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
