//! What the tests of `log`, of `run` and of the seat share.

use std::fs::{self, File};
use std::os::fd::AsRawFd;
use std::os::unix::fs::MetadataExt;
use std::os::unix::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::Command;

pub const KEEP: usize = 64 * 1024;
/// The least that one free gives back.
const FREE: u64 = 64 * 1024;

/// A directory of one test, which goes with it.
pub struct Dir(pub PathBuf);

impl Dir {
    pub fn new(test: &str) -> Dir {
        let path =
            std::env::temp_dir().join(format!("sealab-tether-{}-{test}", std::process::id()));
        fs::create_dir(&path).unwrap();
        Dir(path)
    }

    pub fn join(&self, name: &str) -> PathBuf {
        self.0.join(name)
    }
}

impl Drop for Dir {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

/// `length` bytes of every value, in an order with no short period.
pub fn bytes(length: usize, seed: u64) -> Vec<u8> {
    let mut state = seed;
    (0..length)
        .map(|_| {
            state = state.wrapping_mul(6364136223846793005).wrapping_add(1);
            (state >> 56) as u8
        })
        .collect()
}

/// The first byte of data of the file.
pub fn first_data(file: &Path) -> u64 {
    let file = File::open(file).unwrap();
    // SAFETY: the call takes no pointer.
    let at = unsafe { libc::lseek(file.as_raw_fd(), 0, libc::SEEK_DATA) };
    u64::try_from(at).unwrap()
}

/// The file holds the last `KEEP` bytes of `all`, and takes no more room than
/// its bound.
pub fn holds_the_end(file: &Path, all: &[u8]) {
    let text = fs::read(file).unwrap();
    assert_eq!(text.len(), all.len());
    assert!(
        text[text.len() - KEEP..] == all[all.len() - KEEP..],
        "the last bytes differ"
    );
    let meta = fs::metadata(file).unwrap();
    let block = meta.blksize();
    let cut = (all.len() - KEEP) as u64;
    let first = first_data(file);
    assert!(first <= cut, "{first} is past {cut}");
    assert!(first + FREE + block >= cut, "{first} is far below {cut}");
    assert!(meta.blocks() * 512 <= KEEP as u64 + FREE + block);
}

/// The count of the seccomp filters of a process.
pub fn filters(process: &str) -> u32 {
    let status = fs::read_to_string(format!("/proc/{process}/status")).unwrap();
    let count = status
        .lines()
        .find_map(|line| line.strip_prefix("Seccomp_filters:"));
    count.unwrap().trim().parse().unwrap()
}

/// Makes `command` run as on a kernel with no Landlock: a filter, which the
/// program and its children inherit, gives `ENOSYS` for a new rule set.
pub fn without_landlock(command: &mut Command) -> &mut Command {
    let insn = |code: u32, jf, k| libc::sock_filter {
        code: code as u16,
        jt: 0,
        jf,
        k,
    };
    let mut filter = [
        // The number of the call.
        insn(libc::BPF_LD | libc::BPF_W | libc::BPF_ABS, 0, 0),
        insn(
            libc::BPF_JMP | libc::BPF_JEQ | libc::BPF_K,
            1,
            libc::SYS_landlock_create_ruleset as u32,
        ),
        insn(
            libc::BPF_RET | libc::BPF_K,
            0,
            libc::SECCOMP_RET_ERRNO | libc::ENOSYS as u32,
        ),
        insn(libc::BPF_RET | libc::BPF_K, 0, libc::SECCOMP_RET_ALLOW),
    ];
    // SAFETY: the closure calls `prctl` alone, which is async-signal-safe, and
    // the kernel reads the filter that the closure owns.
    unsafe {
        command.pre_exec(move || {
            let program = libc::sock_fprog {
                len: filter.len() as u16,
                filter: filter.as_mut_ptr(),
            };
            if libc::prctl(libc::PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) != 0
                || libc::prctl(libc::PR_SET_SECCOMP, libc::SECCOMP_MODE_FILTER, &program) != 0
            {
                return Err(std::io::Error::last_os_error());
            }
            Ok(())
        })
    }
}
