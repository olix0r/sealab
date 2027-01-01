//! The start of a task whose socket the Runner bound: the tether takes the one
//! delivery of the Linker on it, as a server of `sealab.olix0r.net/connect/v1`
//! does, and holds the client's connection when the Linker says `SWITCHED`.
//!
//! The listening socket is one that the tether inherits. It binds nothing, and
//! closes the socket with the delivery, before it confines itself.

#![forbid(unsafe_code)]

use crate::seat::say;
use crate::sys;
use crate::wire::{accept_record, refuse_record, Connect, CONNECT_MOST, SWITCHED};
use socket2::Socket;
use std::os::fd::{AsFd, OwnedFd};
use std::time::{Duration, Instant};

/// How long a start waits for its delivery, and then for `SWITCHED`.
const LINKER_WAIT: Duration = Duration::from_secs(10);

/// How long at most the tether keeps the client of a delivery that it refused,
/// for the Linker to end the delivery.
const REFUSED_WAIT: Duration = Duration::from_secs(2);

/// Takes the client's connection from the delivery on `listener`, and answers
/// it with the task's `id`. It gives the connection, and what the Linker has
/// read from it.
pub fn take(listener: OwnedFd, id: &str) -> Result<(OwnedFd, Vec<u8>), String> {
    let until = Instant::now() + LINKER_WAIT;
    let listener = Socket::from(listener);
    loop {
        wait(listener.as_fd(), until)?;
        let delivery: OwnedFd = match listener.accept() {
            Ok((delivery, _)) => delivery.into(),
            Err(error) if error.kind() == std::io::ErrorKind::Interrupted => continue,
            Err(error) => return Err(format!("cannot take a delivery: {error}")),
        };
        wait(delivery.as_fd(), until)?;
        // A delivery that breaks the protocol closes, and the next one counts.
        let Some((connect, client)) = read(&delivery) else {
            say("the Linker sent a delivery that the tether does not take");
            continue;
        };
        if connect.name != b"task" || connect.rest != b"/Run" {
            let record = refuse_record("not_found", "this server runs one task, at /Run");
            let _ = sys::send(delivery.as_fd(), &record, &[]);
            // The Linker answers the client on a descriptor of its own, and
            // under gVisor a close here shuts the connection down for the
            // Linker too. So the client closes after the delivery ends.
            let _ = wait(delivery.as_fd(), until.min(Instant::now() + REFUSED_WAIT));
            continue;
        }
        sys::send(delivery.as_fd(), &accept_record(id), &[])
            .map_err(|error| format!("cannot accept the delivery: {error}"))?;
        wait(delivery.as_fd(), until)?;
        let mut record = [0; 2];
        return match sys::recv(delivery.as_fd(), &mut record) {
            Ok((1, _)) if record[0] == SWITCHED => Ok((client, connect.early)),
            // The client's connection closes here, with no byte.
            _ => Err("the delivery ended with no SWITCHED".to_string()),
        };
    }
}

/// The `CONNECT` that waits at `delivery`, with its one descriptor.
fn read(delivery: &OwnedFd) -> Option<(Connect, OwnedFd)> {
    let mut record = vec![0; CONNECT_MOST];
    let (length, mut passed) = sys::recv(delivery.as_fd(), &mut record).ok()?;
    let connect = Connect::decode(&record[..length]).ok()?;
    let client = passed.pop()?;
    passed.is_empty().then_some((connect, client))
}

/// Waits until `socket` has something, to `until` at most.
fn wait(socket: std::os::fd::BorrowedFd<'_>, until: Instant) -> Result<(), String> {
    loop {
        let left = until.saturating_duration_since(Instant::now());
        if left.is_zero() {
            let wait = LINKER_WAIT.as_secs();
            return Err(format!("no Linker delivered the client within {wait} s"));
        }
        let [ready] = sys::wait_readable([Some(socket)], Some(left))
            .map_err(|error| format!("cannot wait for a Linker: {error}"))?;
        if ready {
            return Ok(());
        }
    }
}
