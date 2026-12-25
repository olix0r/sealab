//! The copy loop: two TCP sockets joined, one thread for each direction.

#![forbid(unsafe_code)]

use crate::pool::Job;
use crate::sys::{self, Waited};
use socket2::SockRef;
use std::io::{ErrorKind, Read};
use std::net::{Shutdown, TcpStream};
use std::os::fd::AsFd;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{mpsc, Arc};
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

/// How often a thread that waits to write asks whether the pair broke.
const LOOK: Duration = Duration::from_secs(1);

/// Writes each byte of `bytes` to `to`. While `to` takes no byte, it watches
/// `from`: a far side that reads nothing must not hold the pair after the
/// task reset its socket, and the same holds the other way. A plain write
/// sleeps through such a reset, and no call of another thread wakes it.
fn write_all(from: &TcpStream, to: &TcpStream, mut bytes: &[u8], broken: &AtomicBool) -> bool {
    let mut watched = Some(from);
    while !bytes.is_empty() {
        match SockRef::from(to).send_with_flags(bytes, libc::MSG_DONTWAIT | libc::MSG_NOSIGNAL) {
            Ok(sent) => bytes = &bytes[sent..],
            Err(e) if e.kind() == ErrorKind::Interrupted => {}
            Err(e) if e.kind() == ErrorKind::WouldBlock => {
                if broken.load(Ordering::SeqCst) {
                    return false;
                }
                match sys::wait_to_write(to.as_fd(), watched.map(AsFd::as_fd), LOOK) {
                    Ok(Waited::Broken) | Err(_) => return false,
                    // The peer of `from` ended its direction, and this side
                    // ended the other. The kernel reports that state at each
                    // wait from now on, so this thread watches it no more.
                    Ok(Waited::Closed) => watched = None,
                    Ok(Waited::Ready | Waited::Nothing) => {}
                }
            }
            Err(_) => return false,
        }
    }
    true
}

/// Copies from `from` to `to` until `from` ends. An end becomes an end of that
/// direction on `to`. An error marks the pair as broken and wakes the other thread.
fn pump(from: &TcpStream, to: &TcpStream, broken: &AtomicBool) -> u64 {
    // A thread of a pool pumps one pair after the other with one buffer.
    BUFFER.with_borrow_mut(|buf| {
        if buf.is_empty() {
            buf.resize(64 * 1024, 0);
        }
        pump_with(from, to, broken, buf)
    })
}

thread_local! {
    static BUFFER: std::cell::RefCell<Vec<u8>> = const { std::cell::RefCell::new(Vec::new()) };
}

fn pump_with(mut from: &TcpStream, to: &TcpStream, broken: &AtomicBool, buf: &mut [u8]) -> u64 {
    let mut total = 0u64;
    loop {
        let failed = match from.read(buf) {
            Ok(0) => {
                // A read that `shutdown` woke also gives 0. That is no end of the peer.
                if !broken.load(Ordering::SeqCst) {
                    let _ = to.shutdown(Shutdown::Write);
                }
                return total;
            }
            Ok(n) if write_all(from, to, &buf[..n], broken) => {
                total += n as u64;
                false
            }
            Ok(_) => true,
            Err(e) if e.kind() == ErrorKind::Interrupted => false,
            Err(_) => true,
        };
        if failed {
            broken.store(true, Ordering::SeqCst);
            // The other thread sleeps in a read of one of these sockets, or
            // waits to write and looks at `broken` within `LOOK`. `SHUT_RD`
            // sends no packet.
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
#[cfg(test)]
pub fn join(task: TcpStream, far: TcpStream) -> Joined {
    join_on(task, far, |job| {
        std::thread::Builder::new()
            .stack_size(64 * 1024)
            .spawn(job)
            .is_ok()
    })
}

/// As `join`. `start` runs the job of one direction on another thread, and
/// says whether it did. This thread does the other direction.
pub fn join_on(task: TcpStream, far: TcpStream, start: impl FnOnce(Job) -> bool) -> Joined {
    let (task, far) = (Arc::new(task), Arc::new(far));
    let broken = Arc::new(AtomicBool::new(false));
    let (done, up) = mpsc::channel();
    let other = (Arc::clone(&task), Arc::clone(&far), Arc::clone(&broken));
    let started = start(Box::new(move || {
        let (task, far, broken) = other;
        let moved = pump(&task, &far, &broken);
        // This thread lets go of the sockets before it reports, so the
        // thread that joins holds them alone, and closes them.
        drop((task, far, broken));
        let _ = done.send(moved);
    }));
    let (up, down) = if started {
        let down = pump(&far, &task, &broken);
        (up.recv().unwrap_or(0), down)
    } else {
        broken.store(true, Ordering::SeqCst);
        (0, 0)
    };
    let was_reset = broken.load(Ordering::SeqCst);
    if was_reset {
        for stream in [&task, &far] {
            let _ = SockRef::from(&**stream).set_linger(Some(Duration::ZERO));
        }
    }
    // The sockets close here, with a reset when the pair broke.
    drop((task, far));
    Joined {
        up,
        down,
        reset: was_reset,
    }
}

#[cfg(test)]
pub mod tests {
    use super::*;
    use std::io::Write;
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

    /// Writes until the far side's buffers and the pair's buffers are full.
    fn fill(mut from: &TcpStream) {
        from.set_nonblocking(true).unwrap();
        let block = [0u8; 64 * 1024];
        let mut still = 0;
        while still < 20 {
            match from.write(&block) {
                // A part of the block counts as much as the whole.
                Ok(_written) => still = 0,
                Err(_) => {
                    still += 1;
                    thread::sleep(Duration::from_millis(10));
                }
            }
        }
        from.set_nonblocking(false).unwrap();
    }

    /// The pair ends within this time, on a thread that reports it.
    fn ends(handle: thread::JoinHandle<Joined>) -> Joined {
        let (sender, ended) = std::sync::mpsc::channel();
        thread::spawn(move || sender.send(handle.join().unwrap()));
        ended
            .recv_timeout(Duration::from_secs(5))
            .expect("the pair does not end")
    }

    #[test]
    fn a_reset_ends_a_pair_whose_other_side_reads_nothing() {
        // The far side reads nothing, and the task resets.
        let (task, mut far, handle) = joined();
        fill(&task);
        reset(task);
        assert!(ends(handle).reset);
        let mut sink = vec![0u8; 1 << 20];
        let end = loop {
            match far.read(&mut sink) {
                Ok(0) => break None,
                Ok(_) => {}
                Err(error) => break Some(error.kind()),
            }
        };
        assert_eq!(end, Some(ErrorKind::ConnectionReset));
        // The task reads nothing, and the far side resets.
        let (_task, far, handle) = joined();
        fill(&far);
        reset(far);
        assert!(ends(handle).reset);
    }

    #[test]
    fn a_side_that_reads_late_gets_each_byte() {
        // The task sends more than the buffers hold, and ends its direction.
        // The far side starts to read after that, and gets each byte.
        let (mut task, far, handle) = joined();
        let writer = thread::spawn(move || {
            task.write_all(&vec![5u8; 8 << 20]).unwrap();
            task.shutdown(Shutdown::Write).unwrap();
            task
        });
        thread::sleep(Duration::from_millis(1500));
        assert_eq!(read_all(&far).len(), 8 << 20);
        let task = writer.join().unwrap();
        drop(far);
        assert_eq!(read_all(&task), b"");
        let joined = ends(handle);
        assert_eq!((joined.up, joined.reset), (8 << 20, false));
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
