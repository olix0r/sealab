//! Threads that stay for the next job. A new thread costs the kernel a
//! stack and a clone, which is most of the work of a short connection.
//!
//! A pool bounds nothing: its caller bounds the jobs that run at one time,
//! and the pool has one thread for each. A thread with no job for a time ends.

#![forbid(unsafe_code)]

use std::io;
use std::sync::mpsc::{self, Sender};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::Duration;

pub type Job = Box<dyn FnOnce() + Send + 'static>;

/// How long a thread waits for its next job.
const IDLE: Duration = Duration::from_secs(2);

/// The count of threads so far, and each thread that waits with its number.
type Idle = (u64, Vec<(u64, Sender<Job>)>);

pub struct Pool {
    stack: usize,
    idle_for: Duration,
    /// The threads that wait for a job, each with its number. The last one
    /// that came takes the next job: its stack is still in the cache.
    idle: Mutex<Idle>,
}

impl Pool {
    /// A pool of threads with this size of stack.
    pub fn new(stack: usize) -> Arc<Pool> {
        Pool::with(stack, IDLE)
    }

    fn with(stack: usize, idle_for: Duration) -> Arc<Pool> {
        Arc::new(Pool {
            stack,
            idle_for,
            idle: Mutex::default(),
        })
    }

    fn idle(&self) -> std::sync::MutexGuard<'_, Idle> {
        self.idle
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
    }

    /// Runs `job` on a thread that waits, or on a new one. The error says
    /// that the kernel gave no thread, and the job is dropped.
    pub fn run(self: &Arc<Self>, mut job: Job) -> io::Result<()> {
        // A thread that is no longer in the list waits for the job of the
        // caller that took it out, however late the job comes.
        let worker = self.idle().1.pop();
        if let Some((_, worker)) = worker {
            match worker.send(job) {
                Ok(()) => return Ok(()),
                // No thread of the list is gone, so this is no way to lose
                // a job: a new thread gets it.
                Err(mpsc::SendError(back)) => job = back,
            }
        }
        let me = Arc::clone(self);
        thread::Builder::new()
            .stack_size(self.stack)
            .spawn(move || me.work(job))
            .map(drop)
    }

    /// Does `first`, and then each job that comes within the time.
    fn work(&self, first: Job) {
        first();
        let (sender, jobs) = mpsc::channel::<Job>();
        let number = {
            let mut idle = self.idle();
            idle.0 += 1;
            idle.0
        };
        loop {
            self.idle().1.push((number, sender.clone()));
            match jobs.recv_timeout(self.idle_for) {
                Ok(job) => job(),
                Err(_) => {
                    // The list says whether a job is on its way: a caller of
                    // `run` takes this thread out of the list, and then sends.
                    let mut idle = self.idle();
                    let before = idle.1.len();
                    idle.1.retain(|(other, _)| *other != number);
                    let ends = idle.1.len() < before;
                    drop(idle);
                    if ends {
                        return;
                    }
                    match jobs.recv() {
                        Ok(job) => job(),
                        Err(_) => return,
                    }
                }
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::HashSet;

    #[test]
    fn a_thread_stays_for_the_next_job_and_ends_with_none() {
        let pool = Pool::with(64 * 1024, Duration::from_millis(300));
        let (sender, ids) = mpsc::channel();
        let job = |sender: &Sender<thread::ThreadId>| -> Job {
            let sender = sender.clone();
            Box::new(move || sender.send(thread::current().id()).unwrap())
        };
        // Jobs one after the other run on one thread.
        let mut seen = HashSet::new();
        for _ in 0..50 {
            pool.run(job(&sender)).unwrap();
            seen.insert(ids.recv().unwrap());
            // The thread says that it waits a moment after its job.
            while pool.idle().1.is_empty() {
                thread::yield_now();
            }
        }
        assert_eq!(seen.len(), 1);
        // Jobs at one time run on a thread each.
        let (hold, held) = mpsc::channel::<()>();
        let held = Arc::new(Mutex::new(held));
        for _ in 0..8 {
            let (sender, held) = (sender.clone(), Arc::clone(&held));
            pool.run(Box::new(move || {
                sender.send(thread::current().id()).unwrap();
                let _ = held.lock().unwrap().recv();
            }))
            .unwrap();
        }
        let at_once: HashSet<_> = (0..8).map(|_| ids.recv().unwrap()).collect();
        assert_eq!(at_once.len(), 8);
        drop(hold);
        // With no job for the time, each thread ends.
        thread::sleep(Duration::from_millis(1200));
        assert!(pool.idle().1.is_empty());
        pool.run(job(&sender)).unwrap();
        assert!(!at_once.contains(&ids.recv().unwrap()));
    }

    #[test]
    fn a_job_that_comes_after_the_wait_of_its_thread_runs() {
        // `run` takes a thread out of the list, and then sends the job. This
        // test stands between the two for longer than the thread waits.
        let pool = Pool::with(64 * 1024, Duration::from_millis(20));
        let (sender, ran) = mpsc::channel();
        for round in 0..5 {
            let first = sender.clone();
            pool.run(Box::new(move || first.send(round).unwrap()))
                .unwrap();
            assert_eq!(ran.recv().unwrap(), round);
            let worker = loop {
                let taken = pool.idle().1.pop();
                if let Some((_, worker)) = taken {
                    break worker;
                }
                // The thread is not in the list yet, or it ended by itself.
                pool.run(Box::new(|| {})).unwrap();
                thread::sleep(Duration::from_millis(1));
            };
            thread::sleep(Duration::from_millis(60));
            let late = sender.clone();
            let sent = worker.send(Box::new(move || late.send(100 + round).unwrap()));
            assert!(sent.is_ok(), "the thread ended with a job on its way");
            let got = ran.recv_timeout(Duration::from_secs(10));
            assert_eq!(got, Ok(100 + round));
        }
        // With no job on its way, each thread still ends.
        thread::sleep(Duration::from_millis(300));
        assert!(pool.idle().1.is_empty());
    }
}
