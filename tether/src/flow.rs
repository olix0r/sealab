//! The copy loop of a UDP flow: two connected sockets, and one thread.
//!
//! Each datagram of one socket goes to the other, whole and as it is. The
//! loop names no address: it calls `recv` and `send` alone, and the kernel
//! knows the peer of each socket.

#![forbid(unsafe_code)]

use crate::sys;
use crate::wire::MAX_DATAGRAM;
use socket2::Socket;
use std::io::ErrorKind;
use std::os::fd::AsFd;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::time::{Duration, Instant};

/// A flow ends after this time with no datagram.
pub const IDLE: Duration = Duration::from_secs(30);
/// A flow on which both sides have sent ends after this time with no datagram.
pub const IDLE_BOTH: Duration = Duration::from_secs(300);
/// How often a flow that rests asks whether the mover ends it.
const LOOK: Duration = Duration::from_secs(1);

/// The times after which a flow with no datagram ends.
#[derive(Clone, Copy, Debug)]
pub struct Limits {
    pub idle: Duration,
    pub idle_both: Duration,
    pub look: Duration,
}

impl Default for Limits {
    fn default() -> Limits {
        Limits {
            idle: IDLE,
            idle_both: IDLE_BOTH,
            look: LOOK,
        }
    }
}

/// What the mover knows of a flow while it lives.
pub struct Watch {
    start: Instant,
    /// The moment of the last datagram, in milliseconds after `start`.
    last: AtomicU64,
    /// Set by the mover: the flow ends at its next look.
    pub stop: AtomicBool,
    /// Set by the mover before `stop`, when another flow replaces this one.
    pub replaced: AtomicBool,
}

/// Ends a flow now. The flow's thread sleeps in a wait on its two sockets.
/// An end of the reading direction of one wakes it, sends no packet, and
/// names no address.
pub fn end(watch: &Watch, task: &Socket) {
    watch.stop.store(true, Ordering::SeqCst);
    let _ = task.shutdown(std::net::Shutdown::Read);
}

impl Watch {
    pub fn new() -> Watch {
        Watch {
            start: Instant::now(),
            last: AtomicU64::new(0),
            stop: AtomicBool::new(false),
            replaced: AtomicBool::new(false),
        }
    }

    /// The moment of the last datagram. An earlier moment is a longer rest.
    pub fn last(&self) -> Instant {
        self.start + Duration::from_millis(self.last.load(Ordering::Relaxed))
    }

    fn touch(&self) {
        self.last
            .store(self.start.elapsed().as_millis() as u64, Ordering::Relaxed);
    }
}

/// How a flow ended.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Flowed {
    /// Bytes of payload from the task to the far side, and back.
    pub up: u64,
    pub down: u64,
}

/// Moves each datagram that waits on `from` to `to`. It gives the bytes that
/// it moved, and whether it moved a datagram.
///
/// A datagram that `to` does not take is lost, as a datagram is on any
/// network. An error of `from` is the kernel's word of an earlier send, such
/// as an ICMP error of the far side: it ends no flow.
///
/// `watch` records a datagram before it leaves. So the mover counts each
/// datagram that has arrived when it looks for the flow that rested longest.
fn drain(from: &Socket, to: &Socket, buf: &mut [u8], watch: &Watch) -> (u64, bool) {
    let (mut bytes, mut moved) = (0, false);
    // A bound, so that one direction under load does not starve the other.
    for _ in 0..64 {
        match sys::recv_now(from.as_fd(), buf) {
            Ok(len) => {
                watch.touch();
                let sent = to.send_with_flags(&buf[..len], libc::MSG_DONTWAIT | libc::MSG_NOSIGNAL);
                if sent.is_ok() {
                    bytes += len as u64;
                }
                moved = true;
            }
            Err(error) if error.kind() == ErrorKind::WouldBlock => break,
            Err(_) => {}
        }
    }
    (bytes, moved)
}

/// Copies datagrams each way between the task's socket and the far socket,
/// one datagram at a time, until the flow has rested for its limit or the
/// mover stops it. Both sockets are connected. `by_task` says which side
/// sent the first datagram of the flow, which moved before this call.
pub fn copy(task: &Socket, far: &Socket, by_task: bool, watch: &Watch, limits: Limits) -> Flowed {
    let mut flowed = Flowed { up: 0, down: 0 };
    let mut buf = vec![0u8; MAX_DATAGRAM];
    let (mut task_sent, mut far_sent) = (by_task, !by_task);
    watch.touch();
    loop {
        if watch.stop.load(Ordering::SeqCst) {
            return flowed;
        }
        let limit = match task_sent && far_sent {
            true => limits.idle_both,
            false => limits.idle,
        };
        let rested = watch.last().elapsed();
        if rested >= limit {
            return flowed;
        }
        let wait = (limit - rested).min(limits.look);
        let Ok((from_task, from_far)) = sys::wait_to_read(task.as_fd(), far.as_fd(), wait) else {
            return flowed;
        };
        if from_task {
            let (bytes, moved) = drain(task, far, &mut buf, watch);
            flowed.up += bytes;
            if moved {
                task_sent = true;
            }
        }
        if from_far {
            let (bytes, moved) = drain(far, task, &mut buf, watch);
            flowed.down += bytes;
            if moved {
                far_sent = true;
            }
        }
    }
}

#[cfg(test)]
pub mod tests {
    use super::*;
    use std::net::UdpSocket;
    use std::sync::Arc;
    use std::thread;

    /// Two connected UDP sockets over loopback: an outer end and an inner end.
    pub fn pair() -> (UdpSocket, Socket) {
        let (outer, inner) = (
            UdpSocket::bind("127.0.0.1:0").unwrap(),
            UdpSocket::bind("127.0.0.1:0").unwrap(),
        );
        outer.connect(inner.local_addr().unwrap()).unwrap();
        inner.connect(outer.local_addr().unwrap()).unwrap();
        outer
            .set_read_timeout(Some(Duration::from_secs(10)))
            .unwrap();
        (outer, inner.into())
    }

    fn short() -> Limits {
        Limits {
            idle: Duration::from_millis(400),
            idle_both: Duration::from_millis(1500),
            look: Duration::from_millis(50),
        }
    }

    #[test]
    fn datagrams_pass_each_way_whole() {
        let (task, inner_task) = pair();
        let (far, inner_far) = pair();
        let (inner_task, watch) = (Arc::new(inner_task), Arc::new(Watch::new()));
        let (held, seen) = (Arc::clone(&inner_task), Arc::clone(&watch));
        let flow = thread::spawn(move || copy(&held, &inner_far, true, &seen, Limits::default()));
        let mut buf = vec![0u8; MAX_DATAGRAM + 1];
        // Each datagram keeps its bounds: an empty one, a small one, and the
        // longest that loopback carries in one piece.
        let big = vec![0xa7u8; 60_000];
        for datagram in [&b""[..], b"one", &big] {
            task.send(datagram).unwrap();
            let len = far.recv(&mut buf).unwrap();
            assert_eq!(&buf[..len], datagram);
            far.send(datagram).unwrap();
            let len = task.recv(&mut buf).unwrap();
            assert_eq!(&buf[..len], datagram);
        }
        // Two datagrams stay two.
        task.send(b"ab").unwrap();
        task.send(b"cd").unwrap();
        assert_eq!(far.recv(&mut buf).unwrap(), 2);
        assert_eq!(far.recv(&mut buf).unwrap(), 2);
        end(&watch, &inner_task);
        let flowed = flow.join().unwrap();
        assert_eq!((flowed.up, flowed.down), (60_003 + 4, 60_003));
    }

    #[test]
    fn a_flow_ends_when_it_rests_and_later_when_both_sides_have_sent() {
        // One side alone sends: the short limit. The side that opened the
        // flow has sent, and its next datagram changes nothing.
        let (task, inner_task) = pair();
        let (_far, inner_far) = pair();
        task.send(b"x").unwrap();
        let started = Instant::now();
        let flowed = copy(&inner_task, &inner_far, true, &Watch::new(), short());
        let took = started.elapsed();
        assert_eq!((flowed.up, flowed.down), (1, 0));
        assert!(
            took >= Duration::from_millis(400) && took < Duration::from_millis(1400),
            "{took:?}"
        );
        // The same for a flow that a peer opened, when the peer sends again.
        let (_task, inner_task) = pair();
        let (far, inner_far) = pair();
        far.send(b"x").unwrap();
        let started = Instant::now();
        let flowed = copy(&inner_task, &inner_far, false, &Watch::new(), short());
        assert_eq!((flowed.up, flowed.down), (0, 1));
        assert!(started.elapsed() < Duration::from_millis(1400));
        // Both sides have sent: the long limit, counted from the last
        // datagram. The task opened the flow, and the far side answers.
        for by_task in [true, false] {
            let (task, inner_task) = pair();
            let (far, inner_far) = pair();
            match by_task {
                true => far.send(b"yy").unwrap(),
                false => task.send(b"yy").unwrap(),
            };
            let started = Instant::now();
            let flowed = copy(&inner_task, &inner_far, by_task, &Watch::new(), short());
            let took = started.elapsed();
            assert_eq!(flowed.up + flowed.down, 2);
            assert!(
                took >= Duration::from_millis(1500) && took < Duration::from_secs(5),
                "{took:?}"
            );
        }
    }

    #[test]
    fn the_mover_ends_a_flow_that_sleeps_at_once() {
        let (task, inner_task) = pair();
        let (_far, inner_far) = pair();
        let (inner_task, watch) = (Arc::new(inner_task), Arc::new(Watch::new()));
        let (held, seen) = (Arc::clone(&inner_task), Arc::clone(&watch));
        // A look each minute: the flow sleeps, and nothing but the end wakes it.
        let limits = Limits {
            look: Duration::from_secs(60),
            ..Limits::default()
        };
        let flow = thread::spawn(move || copy(&held, &inner_far, true, &seen, limits));
        task.send(b"x").unwrap();
        thread::sleep(Duration::from_millis(200));
        let started = Instant::now();
        end(&watch, &inner_task);
        assert_eq!(flow.join().unwrap().up, 1);
        assert!(started.elapsed() < Duration::from_secs(5));
    }

    #[test]
    fn a_far_side_that_is_gone_ends_no_flow() {
        // The far socket's peer is closed: the kernel reports "connection
        // refused" on the far socket after a send. The flow lives on, and
        // moves the next datagram of a new far side on the same port.
        let (task, inner_task) = pair();
        let (far, inner_far) = pair();
        let at = far.local_addr().unwrap();
        let back = inner_far.local_addr().unwrap().as_socket().unwrap();
        drop(far);
        let watch = Arc::new(Watch::new());
        let seen = Arc::clone(&watch);
        let flow =
            thread::spawn(move || copy(&inner_task, &inner_far, true, &seen, Limits::default()));
        task.send(b"lost").unwrap();
        thread::sleep(Duration::from_millis(200));
        let far = UdpSocket::bind(at).unwrap();
        far.connect(back).unwrap();
        far.set_read_timeout(Some(Duration::from_secs(10))).unwrap();
        task.send(b"found").unwrap();
        let mut buf = [0u8; 16];
        let len = far.recv(&mut buf).unwrap();
        assert_eq!(&buf[..len], b"found");
        watch.stop.store(true, Ordering::SeqCst);
        flow.join().unwrap();
    }
}
