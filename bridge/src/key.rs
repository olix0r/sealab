//! The file of the secret key.

use std::{
    fs::{File, OpenOptions},
    io::{self, Read, Write},
    os::unix::fs::{OpenOptionsExt, PermissionsExt},
    path::Path,
};

use iroh::SecretKey;

use crate::Error;

/// Reads the secret key of the file, and makes the file first, with mode
/// 0600, when it is absent. No error of this function holds a byte of the
/// file: an error goes to a log.
pub fn load(path: &Path) -> Result<SecretKey, Error> {
    let name = path.display();
    let mut file = match File::open(path) {
        Ok(file) => file,
        Err(e) if e.kind() == io::ErrorKind::NotFound => return make(path),
        Err(e) => return Err(format!("open the key file {name}: {e}").into()),
    };
    // The mode is read from the open file, so it is the mode of the bytes that are read.
    let meta = file
        .metadata()
        .map_err(|e| format!("read the mode of the key file {name}: {e}"))?;
    let mode = meta.permissions().mode() & 0o777;
    if !meta.is_file() {
        return Err(format!("the key file {name} is no regular file").into());
    }
    if mode & 0o077 != 0 {
        return Err(format!(
            "the key file {name} has mode {mode:04o}, which lets the group or others use it: give it mode 0600"
        )
        .into());
    }
    let mut text = String::new();
    let no_key = |bytes| {
        format!(
            "the key file {name} holds no key: it has {bytes} bytes, and a key that this program makes has 64"
        )
    };
    file.read_to_string(&mut text)
        .map_err(|_| no_key(meta.len()))?;
    text.trim().parse().map_err(|_| no_key(meta.len()).into())
}

/// Makes the key file, with mode 0600. It writes the file under another name
/// and renames it into place, so that a stop at any moment leaves the whole
/// key or no key file.
fn make(path: &Path) -> Result<SecretKey, Error> {
    let name = path.display();
    let file = path
        .file_name()
        .ok_or(format!("the key file {name} has no file name"))?;
    let pending = path.with_file_name(format!(".{}.pending", file.to_string_lossy()));
    let key = SecretKey::generate();
    let hex: String = key.to_bytes().iter().map(|b| format!("{b:02x}")).collect();
    let made = (|| -> io::Result<()> {
        // A start that stopped leaves this name.
        let _ = std::fs::remove_file(&pending);
        let mut file = OpenOptions::new()
            .write(true)
            .create_new(true)
            .mode(0o600)
            .open(&pending)?;
        file.write_all(hex.as_bytes())?;
        file.sync_all()?;
        std::fs::rename(&pending, path)
    })();
    made.map_err(|e| format!("make the key file {name}: {e}"))?;
    Ok(key)
}
