//! The limits that the gate and the opener share, or that depend on each
//! other. The build checks each relation.

#![forbid(unsafe_code)]

use crate::opener::{LOOKUP_WAIT, MAX_QUESTIONS};
use std::time::Duration;

/// How long a task has to send its ClientHello.
pub const GATE_HELLO_WAIT: Duration = Duration::from_secs(10);
/// How long the gate has for the hello.
pub const OPENER_HELLO_WAIT: Duration = Duration::from_secs(15);
// Else the opener refuses a connection for want of a hello while the gate
// still looks for it.
const _: () = assert!(GATE_HELLO_WAIT.as_millis() < OPENER_HELLO_WAIT.as_millis());

/// How long the task has to accept a connection of a peer.
pub const GATE_IN_WAIT: Duration = Duration::from_secs(10);
/// How long the gate has to connect to the task for a peer.
pub const OPENER_IN_WAIT: Duration = Duration::from_secs(12);
// Else the opener resets a peer while the gate's connect to the task can
// still succeed.
const _: () = assert!(GATE_IN_WAIT.as_millis() < OPENER_IN_WAIT.as_millis());

/// How long a connection, and a question, waits for the opener's word. An
/// answer that a full queue dropped never comes, and the entry ends here.
pub const GATE_CONNECTION_AGE: Duration = Duration::from_secs(60);
pub const GATE_QUESTION_AGE: Duration = Duration::from_secs(30);
// The sum holds the timed waits of the opener for one connection:
// `OPENER_HELLO_WAIT` for the hello, and then `LOOKUP_WAIT` for a name that the
// map lacks. Else the gate resets a connection that the opener still decides.
const _: () = assert!(
    GATE_CONNECTION_AGE.as_millis() > OPENER_HELLO_WAIT.as_millis() + LOOKUP_WAIT.as_millis()
);
// A question takes one lookup. Else the gate forgets a question whose answer
// is on the way, and the task gets none.
const _: () = assert!(GATE_QUESTION_AGE.as_millis() > LOOKUP_WAIT.as_millis());

/// The most openings between the gate's record and the mover's close, and the
/// most connections, and the most questions, that wait in the gate at one time.
/// A gate that asks for more gets refusals.
pub const MAX_CONNECTIONS: usize = 4096;
/// The descriptors of a process beside those of its openings: its own
/// sockets, and one socket for each question that waits.
const SPARE: u64 = MAX_QUESTIONS as u64 + 64;

/// The most openings at one time that a process with this limit of open
/// descriptors holds. An opening costs the mover two descriptors, and the
/// opener two until the mover has them.
pub fn openings(limit: u64) -> usize {
    MAX_CONNECTIONS.min((limit.saturating_sub(SPARE) / 2) as usize)
}
