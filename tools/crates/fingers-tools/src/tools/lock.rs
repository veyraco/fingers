//! One change of a file at a time.

use std::collections::BTreeSet;
use std::path::{Path, PathBuf};
use std::sync::{Condvar, Mutex, MutexGuard, PoisonError};
use std::time::Duration;

use super::stop::{Failure, Stop};

/// The files that an `edit` or a `write` of this process is changing, by their real path.
static BUSY: Mutex<BTreeSet<PathBuf>> = Mutex::new(BTreeSet::new());
static FREED: Condvar = Condvar::new();

/// How long a waiting call sleeps before it looks whether it has to stop.
const TICK: Duration = Duration::from_millis(50);

/// The right to change one file. Two edits of a file at once would lose the first one's work.
#[derive(Debug)]
pub(super) struct Held(PathBuf);

/// Waits until no other call changes the file at `real`.
///
/// It covers the calls of this process. A command of `bash` and other programs do not ask it.
pub(super) fn hold(real: &Path, stop: &Stop<'_>) -> Result<Held, Failure> {
    let mut busy = files();
    while busy.contains(real) {
        stop.check()?;
        busy = FREED
            .wait_timeout(busy, TICK)
            .unwrap_or_else(PoisonError::into_inner)
            .0;
    }
    busy.insert(real.to_owned());
    Ok(Held(real.to_owned()))
}

impl Drop for Held {
    fn drop(&mut self) {
        files().remove(&self.0);
        FREED.notify_all();
    }
}

/// A set of paths is never left half changed, so a panic elsewhere does not spoil it.
fn files() -> MutexGuard<'static, BTreeSet<PathBuf>> {
    BUSY.lock().unwrap_or_else(PoisonError::into_inner)
}
