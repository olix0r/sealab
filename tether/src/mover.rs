//! The mover: it copies bytes between the two sockets of an opening, and
//! datagrams between the two sockets of a flow, and reports each close to the
//! opener. It inspects no byte, makes no socket and names no address.
//!
//! An opening costs two threads, one for each direction. A flow costs one.

#![forbid(unsafe_code)]

use crate::confine::{self, Who};
use crate::flow::{self, Limits, Watch};
use crate::join::join_on;
use crate::pool::Pool;
use crate::sys;
use crate::wire::{Chan, FromMover, Move, Moved, ToMover};
use socket2::Socket;
use std::collections::BTreeMap;
use std::io::{self, Write};
use std::net::TcpStream;
use std::sync::atomic::Ordering;
use std::sync::{Arc, Mutex};
use std::thread;

/// One flow that the mover holds.
struct Held {
    watch: Arc<Watch>,
    task: Arc<Socket>,
    /// True when a peer opened the flow, and false when the task did.
    inward: bool,
}

/// The flows that the mover holds, by the opener's number. The map is
/// ordered: a map with a hash asks the kernel for a random key, and the
/// mover's list has no such call.
type Flows = Mutex<BTreeMap<u64, Held>>;

fn lock(flows: &Flows) -> std::sync::MutexGuard<'_, BTreeMap<u64, Held>> {
    flows
        .lock()
        .unwrap_or_else(|poisoned| poisoned.into_inner())
}

/// Ends the flow that has moved no datagram for the longest time, among the
/// flows of one side. Its report follows. False says that there is none.
///
/// A flow leaves the map before its report, under the same lock. So a flow
/// that this call finds has not reported, and its report says `replaced`.
fn evict(flows: &Flows, inward: bool) -> bool {
    let flows = lock(flows);
    let oldest = flows
        .values()
        .filter(|held| held.inward == inward && !held.watch.stop.load(Ordering::SeqCst))
        .min_by_key(|held| held.watch.last());
    if let Some(held) = oldest {
        held.watch.replaced.store(true, Ordering::SeqCst);
        flow::end(&held.watch, &held.task);
    }
    oldest.is_some()
}

/// Moves the bytes of each pair and the datagrams of each flow that the
/// opener passes, until the opener is gone. A record with no two sockets is
/// a close with nothing moved.
pub fn serve(opener: Chan) -> io::Result<()> {
    serve_with(opener, Limits::default())
}

/// `serve` with these limits. It ends each flow as it returns.
pub fn serve_with(opener: Chan, limits: Limits) -> io::Result<()> {
    let flows: Arc<Flows> = Arc::default();
    let served = read_opener(Arc::new(opener), &flows, limits);
    for held in lock(&flows).values() {
        flow::end(&held.watch, &held.task);
    }
    served
}

fn read_opener(opener: Arc<Chan>, flows: &Arc<Flows>, limits: Limits) -> io::Result<()> {
    // The two threads of a pair come from here, and stay for the next pair.
    let pool = Pool::new(64 * 1024);
    while let Some((bytes, mut fds)) = opener.recv()? {
        // A record that does not decode comes from an opener that is wrong.
        // The descriptors that came with it close here.
        let (id, flow) = match ToMover::decode(&bytes) {
            Ok(ToMover::Pair(Move { id })) => (id, None),
            Ok(ToMover::Flow { id, by_task }) => (id, Some(by_task)),
            Ok(ToMover::Evict { inward }) => {
                let none = FromMover::NoFlow { inward }.encode();
                if !evict(flows, inward) && opener.send_plain(&none).is_err() {
                    return Ok(());
                }
                continue;
            }
            Ok(ToMover::End { id }) => {
                // A flow that ended by itself has reported already.
                if let Some(held) = lock(flows).get(&id) {
                    flow::end(&held.watch, &held.task);
                }
                continue;
            }
            Err(_) => continue,
        };
        let report = Arc::clone(&opener);
        let nothing = Moved {
            id,
            up: 0,
            down: 0,
            reset: true,
            replaced: false,
        };
        let (Some(far), Some(task)) = (fds.pop(), fds.pop()) else {
            // A report that does not leave says that the opener is gone:
            // the end of a run, and no error.
            if opener.send_plain(&nothing.encode()).is_err() {
                return Ok(());
            }
            continue;
        };
        let started = if let Some(by_task) = flow {
            let (task, far) = (Arc::new(Socket::from(task)), Socket::from(far));
            let watch = Arc::new(Watch::new());
            lock(flows).insert(
                id,
                Held {
                    watch: Arc::clone(&watch),
                    task: Arc::clone(&task),
                    inward: !by_task,
                },
            );
            let held = Arc::clone(flows);
            let started = thread::Builder::new().stack_size(64 * 1024).spawn(move || {
                let flowed = flow::copy(&task, &far, by_task, &watch, limits);
                // The sockets close before the report: the opener counts
                // the flow as gone when it reads the report.
                lock(&held).remove(&id);
                let replaced = watch.replaced.load(Ordering::SeqCst);
                drop((task, far));
                let _ = report.send_plain(
                    &Moved {
                        id,
                        up: flowed.up,
                        down: flowed.down,
                        reset: false,
                        replaced,
                    }
                    .encode(),
                );
            });
            if started.is_err() {
                lock(flows).remove(&id);
            }
            started.map(drop)
        } else {
            let (task, far) = (TcpStream::from(task), TcpStream::from(far));
            let second = Arc::clone(&pool);
            pool.run(Box::new(move || {
                let joined = join_on(task, far, |job| second.run(job).is_ok());
                let _ = report.send_plain(
                    &Moved {
                        id,
                        up: joined.up,
                        down: joined.down,
                        reset: joined.reset,
                        replaced: false,
                    }
                    .encode(),
                );
            }))
        };
        // With no thread for it, the two sockets closed with the closure.
        if started.is_err() && opener.send_plain(&nothing.encode()).is_err() {
            return Ok(());
        }
    }
    Ok(())
}

/// The process: `sealab-tether mover OPENER READY`.
pub fn main(args: &[String], confined: bool) -> Result<(), String> {
    let fd = |at: usize| -> Result<_, String> {
        let number = args
            .get(at)
            .and_then(|text| text.parse().ok())
            .ok_or("the mover takes two descriptors")?;
        sys::inherited(number).map_err(|e| format!("descriptor {number}: {e}"))
    };
    let opener = Chan::from_fd(fd(0)?);
    let mut ready = std::fs::File::from(fd(1)?);
    sys::die_with_parent().map_err(|e| e.to_string())?;
    sys::raise_nofile().map_err(|e| format!("the limit of descriptors: {e}"))?;
    confine::enter(Who::Mover, &[], confined)?;
    ready.write_all(b"m").map_err(|e| e.to_string())?;
    drop(ready);
    serve(opener).map_err(|e| e.to_string())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::join::tests::pair;
    use crate::join::{prepare, reset};
    use std::io::Read;
    use std::os::fd::AsFd;

    fn moved(chan: &Chan) -> Moved {
        Moved::decode(&chan.recv().unwrap().unwrap().0).unwrap()
    }

    #[test]
    fn a_pair_moves_and_its_close_is_reported() {
        let (opener, mover) = Chan::pair().unwrap();
        thread::spawn(move || serve(mover));
        let (mut task, inner_task) = pair();
        let (inner_far, mut far) = pair();
        prepare(&inner_task);
        prepare(&inner_far);
        opener
            .send_with(
                &Move { id: 7 }.encode(),
                &[inner_task.as_fd(), inner_far.as_fd()],
            )
            .unwrap();
        // The opener keeps neither socket.
        drop((inner_task, inner_far));
        task.write_all(b"ping").unwrap();
        let mut buf = [0u8; 4];
        far.read_exact(&mut buf).unwrap();
        far.write_all(b"pong!").unwrap();
        drop(far);
        let mut rest = Vec::new();
        task.read_to_end(&mut rest).unwrap();
        assert_eq!((&buf[..], &rest[..]), (&b"ping"[..], &b"pong!"[..]));
        drop(task);
        assert_eq!(
            moved(&opener),
            Moved {
                id: 7,
                up: 4,
                down: 5,
                reset: false,
                replaced: false
            }
        );
        // A reset of one side is a reset in the report.
        let (task, inner_task) = pair();
        let (inner_far, mut far) = pair();
        prepare(&inner_task);
        prepare(&inner_far);
        opener
            .send_with(
                &Move { id: 8 }.encode(),
                &[inner_task.as_fd(), inner_far.as_fd()],
            )
            .unwrap();
        drop((inner_task, inner_far));
        reset(task);
        assert_eq!(
            far.read(&mut buf).unwrap_err().kind(),
            io::ErrorKind::ConnectionReset
        );
        let report = moved(&opener);
        assert_eq!((report.id, report.reset), (8, true));
    }

    #[test]
    fn a_flow_moves_and_the_one_that_rests_longest_ends_on_an_order() {
        use crate::flow::tests::pair as udp_pair;
        use std::time::Duration;
        let (opener, mover) = Chan::pair().unwrap();
        thread::spawn(move || serve(mover));
        let mut outer = Vec::new();
        for id in [1u64, 2, 3] {
            let (task, inner_task) = udp_pair();
            let (far, inner_far) = udp_pair();
            opener
                .send_with(
                    &ToMover::Flow { id, by_task: true }.encode(),
                    &[inner_task.as_fd(), inner_far.as_fd()],
                )
                .unwrap();
            outer.push((task, far));
            thread::sleep(Duration::from_millis(60));
        }
        let mut buf = [0u8; 16];
        // Flow 1 moves a datagram each way after the others started: flow 2
        // now rests longest.
        let (task, far) = &outer[0];
        task.send(b"ping").unwrap();
        assert_eq!(far.recv(&mut buf).unwrap(), 4);
        far.send(b"pong!").unwrap();
        assert_eq!(task.recv(&mut buf).unwrap(), 5);
        opener
            .send(&ToMover::Evict { inward: false }.encode())
            .unwrap();
        assert_eq!(
            moved(&opener),
            Moved {
                id: 2,
                up: 0,
                down: 0,
                reset: false,
                replaced: true
            }
        );
        // The next order ends flow 3, and then flow 1 with its count.
        opener
            .send(&ToMover::Evict { inward: false }.encode())
            .unwrap();
        assert_eq!(moved(&opener).id, 3);
        opener
            .send(&ToMover::Evict { inward: false }.encode())
            .unwrap();
        assert_eq!(
            moved(&opener),
            Moved {
                id: 1,
                up: 4,
                down: 5,
                reset: false,
                replaced: true
            }
        );
        // An order with no flow left gets an answer, and so does an order
        // for the other side. A flow with one socket closes at once.
        for inward in [false, true] {
            opener.send(&ToMover::Evict { inward }.encode()).unwrap();
            let answer = FromMover::decode(&opener.recv().unwrap().unwrap().0);
            assert_eq!(answer, Ok(FromMover::NoFlow { inward }));
        }
        let (_task, inner_task) = udp_pair();
        opener
            .send_with(
                &ToMover::Flow {
                    id: 4,
                    by_task: false,
                }
                .encode(),
                &[inner_task.as_fd()],
            )
            .unwrap();
        assert_eq!((moved(&opener).id, true), (4, true));
        // An order for one flow ends that flow, and none in its place.
        let mut outer = Vec::new();
        for id in [5u64, 6] {
            let (task, inner_task) = udp_pair();
            let (far, inner_far) = udp_pair();
            let flow = ToMover::Flow { id, by_task: true }.encode();
            opener
                .send_with(&flow, &[inner_task.as_fd(), inner_far.as_fd()])
                .unwrap();
            outer.push((task, far));
        }
        for id in [99, 6] {
            opener.send(&ToMover::End { id }.encode()).unwrap();
        }
        let ended = moved(&opener);
        assert_eq!((ended.id, ended.replaced), (6, false));
    }

    #[test]
    fn a_mover_that_loses_the_opener_ends_its_flows() {
        use crate::flow::tests::pair as udp_pair;
        let (opener, mover) = Chan::pair().unwrap();
        let served = thread::spawn(move || serve(mover));
        let (_task, inner_task) = udp_pair();
        let (_far, inner_far) = udp_pair();
        opener
            .send_with(
                &ToMover::Flow {
                    id: 1,
                    by_task: true,
                }
                .encode(),
                &[inner_task.as_fd(), inner_far.as_fd()],
            )
            .unwrap();
        // The opener sends no more, and still reads the reports.
        let opener_end = socket2::SockRef::from(&opener);
        opener_end.shutdown(std::net::Shutdown::Write).unwrap();
        opener_end
            .set_read_timeout(Some(std::time::Duration::from_secs(10)))
            .unwrap();
        assert!(served.join().unwrap().is_ok());
        assert_eq!(moved(&opener).id, 1);
    }

    #[test]
    fn a_record_with_no_pair_closes_at_once() {
        let (opener, mover) = Chan::pair().unwrap();
        let served = thread::spawn(move || serve(mover));
        let (task, inner_task) = pair();
        opener.send(b"\xff\xff").unwrap();
        opener.send(&Move { id: 1 }.encode()).unwrap();
        opener
            .send_with(&Move { id: 2 }.encode(), &[inner_task.as_fd()])
            .unwrap();
        drop(inner_task);
        for id in [1, 2] {
            assert_eq!(
                moved(&opener),
                Moved {
                    id,
                    up: 0,
                    down: 0,
                    reset: true,
                    replaced: false
                }
            );
        }
        // The one socket that came closed in the mover.
        let mut task = task;
        assert_eq!(task.read(&mut [0u8; 1]).unwrap(), 0);
        // The mover ends when the opener is gone.
        drop(opener);
        assert!(served.join().unwrap().is_ok());
    }
}
