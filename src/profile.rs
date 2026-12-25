//! The task's seccomp profile: what `rasta run` gives podman in each run,
//! before each word of the command.
//!
//! The profile is `examples/podman/seccomp.json`. `tests/profile.rs` states
//! what it holds, and why.

#![forbid(unsafe_code)]

use std::ffi::OsString;
use std::io::Write;
use std::os::unix::fs::OpenOptionsExt;
use std::path::{Path, PathBuf};

const PROFILE: &str = include_str!("../examples/podman/seccomp.json");

/// The profile, on a machine that it serves.
pub fn text(machine: &str) -> Result<&'static str, String> {
    match machine {
        "x86_64" | "aarch64" => Ok(PROFILE),
        _ => Err(format!(
            "rasta has a seccomp profile for a task on x86_64 and on aarch64, and this machine is \"{machine}\""
        )),
    }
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

    #[test]
    fn two_machines_have_a_profile() {
        for machine in ["x86_64", "aarch64"] {
            assert!(text(machine).is_ok());
        }
        for machine in ["riscv64", "x86", "arm", ""] {
            let error = text(machine).unwrap_err();
            assert!(error.contains("x86_64") && !error.contains('\n'), "{error}");
        }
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
