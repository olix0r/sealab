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
        loop {
            let Some((_, worker)) = self.idle().1.pop() else {
                break;
            };
            match worker.send(job) {
                Ok(()) => return Ok(()),
                // The thread ended in this moment.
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
                    self.idle().1.retain(|(other, _)| *other != number);
                    // No thread finds this one now. A job that came before
                    // that moment still runs here.
                    match jobs.try_recv() {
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
}
