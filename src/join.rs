//! The copy loop: two TCP sockets joined, one thread for each direction.

#![forbid(unsafe_code)]

use socket2::SockRef;
use std::io::{ErrorKind, Read, Write};
use std::net::{Shutdown, TcpStream};
use std::sync::atomic::{AtomicBool, Ordering};
use std::time::Duration;

/// How a joined pair ended.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Joined {
    /// Bytes from the task to the far side.
    pub up: u64,
    /// Bytes from the far side to the task.
    pub down: u64,
    /// True when one side broke, and the other got a reset for it.
    pub reset: bool,
}

/// Closes a socket with a reset in place of an orderly end.
pub fn reset(stream: TcpStream) {
    let _ = SockRef::from(&stream).set_linger(Some(Duration::ZERO));
    drop(stream);
}

/// Copies from `from` to `to` until `from` ends. An end becomes an end of that
/// direction on `to`. An error marks the pair as broken and wakes the other thread.
fn pump(mut from: &TcpStream, mut to: &TcpStream, broken: &AtomicBool) -> u64 {
    let mut buf = vec![0u8; 64 * 1024];
    let mut total = 0u64;
    loop {
        let failed = match from.read(&mut buf) {
            Ok(0) => {
                // A read that `shutdown` woke also gives 0. That is no end of the peer.
                if !broken.load(Ordering::SeqCst) {
                    let _ = to.shutdown(Shutdown::Write);
                }
                return total;
            }
            Ok(n) => match to.write_all(&buf[..n]) {
                Ok(()) => {
                    total += n as u64;
                    false
                }
                Err(_) => true,
            },
            Err(e) if e.kind() == ErrorKind::Interrupted => false,
            Err(_) => true,
        };
        if failed {
            broken.store(true, Ordering::SeqCst);
            // The other thread sleeps in a read of one of these sockets, or its
            // write fails on the socket that broke. `SHUT_RD` sends no packet.
            let _ = from.shutdown(Shutdown::Read);
            let _ = to.shutdown(Shutdown::Read);
            return total;
        }
    }
}

/// Sets on a socket what the copy loop needs of it. The opener calls this
/// before it passes a pair: the mover's filter permits the option of a reset
/// and no other.
pub fn prepare(stream: &TcpStream) {
    // Urgent data stays in the stream, in its place.
    let _ = SockRef::from(stream).set_out_of_band_inline(true);
    let _ = stream.set_nodelay(true);
    // A limit of time on a socket would end a connection that rests.
    let _ = stream.set_read_timeout(None);
    let _ = stream.set_write_timeout(None);
}

/// Joins the task's socket and the far socket, and returns when both directions
/// have ended. It reads and writes bytes and inspects none. Both sockets are
/// prepared.
pub fn join(task: TcpStream, far: TcpStream) -> Joined {
    let broken = AtomicBool::new(false);
    let (up, down) = std::thread::scope(|scope| {
        let up = std::thread::Builder::new()
            .stack_size(64 * 1024)
            .spawn_scoped(scope, || pump(&task, &far, &broken));
        let Ok(up) = up else {
            broken.store(true, Ordering::SeqCst);
            return (0, 0);
        };
        let down = pump(&far, &task, &broken);
        (up.join().unwrap_or(0), down)
    });
    let was_reset = broken.load(Ordering::SeqCst);
    if was_reset {
        reset(task);
        reset(far);
    }
    Joined {
        up,
        down,
        reset: was_reset,
    }
}

#[cfg(test)]
pub mod tests {
    use super::*;
    use std::net::TcpListener;
    use std::thread;

    /// Two ends of one TCP connection over loopback.
    pub fn pair() -> (TcpStream, TcpStream) {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let a = TcpStream::connect(listener.local_addr().unwrap()).unwrap();
        let (b, _) = listener.accept().unwrap();
        for s in [&a, &b] {
            s.set_read_timeout(Some(Duration::from_secs(20))).unwrap();
        }
        (a, b)
    }

    /// The task's end, the far end, and the thread that joins the two between.
    fn joined() -> (TcpStream, TcpStream, thread::JoinHandle<Joined>) {
        let (task, inner_task) = pair();
        let (inner_far, far) = pair();
        for s in [&inner_task, &inner_far] {
            prepare(s);
        }
        (
            task,
            far,
            thread::spawn(move || join(inner_task, inner_far)),
        )
    }

    fn read_all(mut from: &TcpStream) -> Vec<u8> {
        let mut out = Vec::new();
        from.read_to_end(&mut out).unwrap();
        out
    }

    #[test]
    fn bytes_pass_each_way() {
        let (mut task, mut far, handle) = joined();
        task.write_all(b"ping").unwrap();
        let mut buf = [0u8; 4];
        far.read_exact(&mut buf).unwrap();
        assert_eq!(&buf, b"ping");
        far.write_all(b"pong").unwrap();
        task.read_exact(&mut buf).unwrap();
        assert_eq!(&buf, b"pong");
        drop(task);
        assert_eq!(read_all(&far), b"");
        drop(far);
        assert_eq!(
            handle.join().unwrap(),
            Joined {
                up: 4,
                down: 4,
                reset: false
            }
        );
    }

    #[test]
    fn the_task_ends_its_direction_first() {
        let (mut task, mut far, handle) = joined();
        task.write_all(b"request").unwrap();
        task.shutdown(Shutdown::Write).unwrap();
        // The far side reads the end, and its own direction stays open.
        assert_eq!(read_all(&far), b"request");
        let big = vec![7u8; 1 << 20];
        far.write_all(&big).unwrap();
        far.shutdown(Shutdown::Write).unwrap();
        assert_eq!(read_all(&task), big);
        assert_eq!(
            handle.join().unwrap(),
            Joined {
                up: 7,
                down: 1 << 20,
                reset: false
            }
        );
    }

    #[test]
    fn the_far_side_ends_its_direction_first() {
        let (mut task, mut far, handle) = joined();
        far.write_all(b"banner").unwrap();
        far.shutdown(Shutdown::Write).unwrap();
        assert_eq!(read_all(&task), b"banner");
        let big = vec![9u8; 1 << 20];
        let writer = thread::spawn(move || {
            task.write_all(&big).unwrap();
            task.shutdown(Shutdown::Write).unwrap();
            task
        });
        assert_eq!(read_all(&far).len(), 1 << 20);
        let _task = writer.join().unwrap();
        assert_eq!(
            handle.join().unwrap(),
            Joined {
                up: 1 << 20,
                down: 6,
                reset: false
            }
        );
    }

    #[test]
    fn a_reset_of_the_task_resets_the_far_side() {
        let (mut task, mut far, handle) = joined();
        task.write_all(b"x").unwrap();
        let mut buf = [0u8; 1];
        far.read_exact(&mut buf).unwrap();
        reset(task);
        assert_eq!(
            far.read(&mut buf).unwrap_err().kind(),
            ErrorKind::ConnectionReset
        );
        assert!(handle.join().unwrap().reset);
    }

    #[test]
    fn a_reset_of_the_far_side_resets_the_task() {
        let (mut task, mut far, handle) = joined();
        far.write_all(b"x").unwrap();
        let mut buf = [0u8; 1];
        task.read_exact(&mut buf).unwrap();
        reset(far);
        assert_eq!(
            task.read(&mut buf).unwrap_err().kind(),
            ErrorKind::ConnectionReset
        );
        assert!(handle.join().unwrap().reset);
    }

    #[test]
    fn a_reset_after_a_half_close_still_passes() {
        let (task, mut far, handle) = joined();
        task.shutdown(Shutdown::Write).unwrap();
        let mut buf = [0u8; 1];
        assert_eq!(far.read(&mut buf).unwrap(), 0);
        reset(task);
        // No thread reads the task's side now. The far side learns of the reset when it writes into it.
        let wrote = (0..200).try_for_each(|_| {
            thread::sleep(Duration::from_millis(5));
            far.write_all(&[0u8; 1024])
        });
        assert!(wrote.is_err());
        assert!(handle.join().unwrap().reset);
    }

    #[test]
    fn urgent_data_stays_in_the_stream() {
        let (task, mut far, handle) = joined();
        let sock = SockRef::from(&task);
        sock.send(b"ab").unwrap();
        sock.send_out_of_band(b"c").unwrap();
        sock.send(b"de").unwrap();
        drop(task);
        SockRef::from(&far).set_out_of_band_inline(true).unwrap();
        let mut out = Vec::new();
        far.read_to_end(&mut out).unwrap();
        assert_eq!(out, b"abcde");
        drop(far);
        assert_eq!(handle.join().unwrap().up, 5);
    }
}
