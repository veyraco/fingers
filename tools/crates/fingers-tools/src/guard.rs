//! What keeps the commands of one sandbox from filling its memory or its disk.
//!
//! A host makes one [`Guard`] for the sandbox and runs every call through [`Guard::run`]. Without it, or with limits
//! that are not set, nothing here does anything.
//!
//! Invariants:
//!
//! - Only a running command of `bash` is ever ended, with everything it started: never the host, and never what a
//!   finished call left behind.
//! - A command is not ended before it has run for [`LOOK_EVERY`], so a short one that frees space can always run.
//! - One command at a time: while one is being ended, no second one is chosen.
//! - The exit code of another call never changes.
//! - Only whole outputs that this guard saw written are ever removed, the oldest of finished calls first, never that
//!   of a running one.
//!
//! The commands look by turns: whichever running one finds that [`LOOK_EVERY`] has passed looks for all of them. So
//! no thread of its own is needed, and nothing is measured while no command runs.

use std::collections::{HashMap, VecDeque};
use std::fs;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};
use std::time::{Duration, Instant};

use crate::processes::{self, Mark};
use crate::tools::{self, Kept};
use crate::{CancelToken, HostVariables, OutputFile, PathPolicy, Sink, ToolOutput, ToolRequest};

/// How often the memory and the disk are looked at.
const LOOK_EVERY: Duration = Duration::from_secs(1);

/// The limits of a sandbox. A limit that is `None` does not exist, and so does every limit of the default.
#[derive(Clone, Debug, Default)]
pub struct GuardLimits {
    /// The most bytes that the file with one whole output holds. The first bytes stay, the command goes on, and its
    /// result says that the file was cut.
    pub output_bytes: Option<u64>,
    /// The most bytes that the files with whole outputs hold together. Above it the oldest ones of finished calls are
    /// removed.
    pub all_outputs_bytes: Option<u64>,
    /// The free memory below which the command that uses the most is ended.
    pub free_memory: Option<MemoryFloor>,
    /// How full a disk may be before space is made.
    pub disk: Option<DiskLimit>,
}

/// The least free memory: a share of all of it, and never less than a number of bytes.
#[derive(Clone, Copy, Debug)]
pub struct MemoryFloor {
    /// The share of all memory in percent.
    pub percent: u8,
    /// The bytes that stay free also when the share is less.
    pub bytes: u64,
}

impl MemoryFloor {
    fn is_reached(self, memory: Space) -> bool {
        let share = memory.total / 100 * u64::from(self.percent);
        memory.free < share.max(self.bytes)
    }
}

/// When a disk is full: first the oldest whole outputs are removed, then the command that writes the most is ended.
#[derive(Clone, Debug)]
pub struct DiskLimit {
    /// The used share in percent from which on a disk is full.
    pub percent: u8,
    /// A folder on each disk that is watched, such as the workspace and the folder for temporary files.
    pub folders: Vec<PathBuf>,
}

impl DiskLimit {
    fn is_reached(&self, space: Space) -> bool {
        let used = u128::from(space.total.saturating_sub(space.free));
        space.total > 0 && used * 100 >= u128::from(space.total) * u128::from(self.percent)
    }
}

/// An amount of memory or of disk, and how much of it is free, in bytes.
#[derive(Clone, Copy, Debug)]
pub struct Space {
    /// All of it.
    pub total: u64,
    /// What a program can still get.
    pub free: u64,
}

/// Reads how full the machine is. A value that cannot be read ends nothing.
pub trait Meter: Send + Sync {
    /// The memory of the sandbox. The file cache, which the system gives up when asked, counts as free.
    fn memory(&self) -> Option<Space>;
    /// The disk that holds `folder`, as a program without special rights sees it.
    fn disk(&self, folder: &Path) -> Option<Space>;
}

/// The meter of Linux: `/proc/meminfo` and `statvfs`.
struct System;

impl Meter for System {
    fn memory(&self) -> Option<Space> {
        space_of(&fs::read_to_string("/proc/meminfo").ok()?)
    }

    fn disk(&self, folder: &Path) -> Option<Space> {
        let stats = rustix::fs::statvfs(folder).ok()?;
        let used = stats.f_blocks.saturating_sub(stats.f_bfree);
        Some(Space {
            total: used.saturating_add(stats.f_bavail).saturating_mul(stats.f_frsize),
            free: stats.f_bavail.saturating_mul(stats.f_frsize),
        })
    }
}

/// The memory that the text of `/proc/meminfo` shows.
fn space_of(meminfo: &str) -> Option<Space> {
    let read = |name| processes::number(meminfo, name).map(|kib| kib.saturating_mul(1024));
    let total = read("MemTotal:").filter(|total| *total > 0)?;
    Some(Space {
        total,
        free: read("MemAvailable:")?,
    })
}

/// The limits of one sandbox and what its calls hold of them. Clones share both.
#[derive(Clone)]
pub struct Guard(Arc<Shared>);

struct Shared {
    limits: GuardLimits,
    meter: Box<dyn Meter>,
    state: Mutex<State>,
}

#[derive(Default)]
struct State {
    looked: Option<Instant>,
    next: u64,
    running: HashMap<u64, Running>,
    /// The whole outputs of finished calls and their sizes, the oldest first.
    finished: VecDeque<(Kept, u64)>,
}

struct Running {
    mark: Mark,
    group: Option<i32>,
    since: Instant,
    /// The bytes in the file with its whole output.
    output: u64,
    ended: Option<Excess>,
}

/// What a command was ended for.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(crate) enum Excess {
    Memory,
    Disk,
}

impl Default for Guard {
    /// A guard without limits.
    fn default() -> Self {
        Self::new(GuardLimits::default())
    }
}

impl Guard {
    /// A guard that measures this machine.
    pub fn new(limits: GuardLimits) -> Self {
        Self::with_meter(limits, Box::new(System))
    }

    /// A guard that asks `meter`, for a host whose sandbox shows its memory or disk elsewhere.
    pub fn with_meter(limits: GuardLimits, meter: Box<dyn Meter>) -> Self {
        Self(Arc::new(Shared {
            limits,
            meter,
            state: Mutex::default(),
        }))
    }

    /// The same as [`run_with_variables`](crate::run_with_variables), under the limits of this guard.
    pub fn run(
        &self,
        request: &ToolRequest,
        policy: &PathPolicy,
        variables: HostVariables,
        cancel: &CancelToken,
        sink: &mut dyn Sink,
    ) -> ToolOutput {
        let output = OutputFile::default();
        self.run_keeping(request, policy, variables, &output, cancel, sink)
    }

    /// The same as [`run`](Self::run), for a host that says where a command keeps its whole output: see
    /// [`OutputFolder`](crate::OutputFolder). The limits of the files with whole outputs count these files too.
    pub fn run_keeping(
        &self,
        request: &ToolRequest,
        policy: &PathPolicy,
        variables: HostVariables,
        output: &OutputFile,
        cancel: &CancelToken,
        sink: &mut dyn Sink,
    ) -> ToolOutput {
        // Without a home `~` leads out of every workspace, so such a path is refused.
        let home = std::env::home_dir().unwrap_or_else(|| "/".into());
        tools::run(request, policy, &home, variables, self, output, cancel, sink)
    }

    /// Notes a command that is about to start.
    pub(crate) fn enter(&self, mark: Mark) -> Ticket {
        let mut state = self.state();
        state.next += 1;
        let number = state.next;
        let running = Running {
            mark,
            group: None,
            since: Instant::now(),
            output: 0,
            ended: None,
        };
        state.running.insert(number, running);
        Ticket {
            guard: self.clone(),
            number,
            saved: None,
        }
    }

    fn state(&self) -> MutexGuard<'_, State> {
        // Nothing here panics between two changes that belong together, so the state is good after a panic too.
        self.0.state.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Whether whole outputs can ever be removed, and so have to be remembered.
    fn removes_outputs(&self) -> bool {
        self.0.limits.all_outputs_bytes.is_some() || self.0.limits.disk.is_some()
    }

    fn look(&self, state: &mut State) {
        let GuardLimits {
            free_memory, disk, ..
        } = &self.0.limits;
        if free_memory.is_none() && disk.is_none() {
            return;
        }
        if state.looked.is_some_and(|at| at.elapsed() < LOOK_EVERY) {
            return;
        }
        state.looked = Some(Instant::now());

        let full = disk.as_ref().is_some_and(|limit| self.make_space(state, limit));

        if state.running.values().any(|running| running.ended.is_some()) {
            return;
        }
        let short = free_memory.is_some_and(|floor| {
            let memory = self.0.meter.memory();
            memory.is_some_and(|memory| floor.is_reached(memory))
        });
        let excess = match (short, full) {
            (true, _) => Excess::Memory,
            (false, true) => Excess::Disk,
            (false, false) => return,
        };
        let most = state
            .running
            .values_mut()
            .filter(|running| running.since.elapsed() >= LOOK_EVERY)
            .map(|running| (usage(running, excess), running))
            .filter(|(used, _)| *used > 0)
            .max_by_key(|(used, _)| *used);
        if let Some((_, running)) = most {
            running.ended = Some(excess);
        }
    }

    /// Removes whole outputs of finished calls, the oldest first, while a watched disk is full. Says whether one still
    /// is when none is left.
    fn make_space(&self, state: &mut State, limit: &DiskLimit) -> bool {
        let is_full = |folder: &PathBuf| {
            let space = self.0.meter.disk(folder);
            space.is_some_and(|space| limit.is_reached(space))
        };
        let mut still_full = false;
        for folder in &limit.folders {
            while is_full(folder) {
                let Some((file, _)) = state.finished.pop_front() else {
                    still_full = true;
                    break;
                };
                file.remove();
            }
        }
        still_full
    }

    /// Removes the oldest outputs of finished calls until all fit.
    fn keep_in_total(&self, state: &mut State) {
        let Some(limit) = self.0.limits.all_outputs_bytes else {
            return;
        };
        let running: u64 = state.running.values().map(|running| running.output).sum();
        let mut total = state.finished.iter().fold(running, |sum, (_, bytes)| sum + bytes);
        while total > limit {
            let Some((file, bytes)) = state.finished.pop_front() else {
                return;
            };
            file.remove();
            total -= bytes;
        }
    }
}

/// How much of `excess` the processes of a command account for.
fn usage(running: &Running, excess: Excess) -> u64 {
    let processes = running.mark.processes(running.group);
    match excess {
        Excess::Memory => processes.into_iter().map(processes::resident_bytes).sum(),
        Excess::Disk => {
            let written: u64 = processes.into_iter().map(processes::written_bytes).sum();
            // Not every system counts the writes of a process, and the file with the output is known here.
            written.max(running.output)
        }
    }
}

/// The place of one running command in its guard. Dropping it ends the watch over the command.
pub(crate) struct Ticket {
    guard: Guard,
    number: u64,
    saved: Option<Kept>,
}

impl Ticket {
    /// The most bytes that the file with the whole output may hold.
    pub(crate) fn output_bytes(&self) -> Option<u64> {
        self.guard.0.limits.output_bytes
    }

    /// Names the process group of the command, once it runs.
    pub(crate) fn started(&self, group: i32) {
        if let Some(running) = self.guard.state().running.get_mut(&self.number) {
            running.group = Some(group);
        }
    }

    /// Notes that `file` with the whole output holds `bytes` now.
    pub(crate) fn wrote(&mut self, file: &Kept, bytes: u64) {
        if !self.guard.removes_outputs() {
            return;
        }
        let mut state = self.guard.state();
        if self.saved.as_ref() != Some(file) {
            // The file is new. An older one of the same name is gone, and must not take this one with it.
            state.finished.retain(|(older, _)| older != file);
            self.saved = Some(file.clone());
        }
        if let Some(running) = state.running.get_mut(&self.number) {
            running.output = bytes;
        }
        self.guard.keep_in_total(&mut state);
    }

    /// Notes that there is no file with the whole output after all.
    pub(crate) fn lost(&mut self) {
        if self.saved.take().is_some()
            && let Some(running) = self.guard.state().running.get_mut(&self.number)
        {
            running.output = 0;
        }
    }

    /// Looks at the machine when it is time, and says what this command has to end for.
    pub(crate) fn look(&self) -> Option<Excess> {
        let mut state = self.guard.state();
        self.guard.look(&mut state);
        state.running.get(&self.number)?.ended
    }
}

impl Drop for Ticket {
    fn drop(&mut self) {
        let mut state = self.guard.state();
        let output = state.running.remove(&self.number).map(|running| running.output);
        if let (Some(file), Some(bytes)) = (self.saved.take(), output) {
            state.finished.push_back((file, bytes));
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_floor_of_memory_is_the_share_and_never_less_than_the_bytes() {
        let floor = MemoryFloor {
            percent: 10,
            bytes: 150,
        };
        let short = |total, free| floor.is_reached(Space { total, free });
        assert!(short(1_000, 149));
        assert!(!short(1_000, 150));
        assert!(short(10_000, 999));
        assert!(!short(10_000, 1_000));
    }

    #[test]
    fn memory_that_cannot_be_read_ends_nothing() {
        let read = |text| space_of(text).map(|space| (space.total, space.free));
        assert_eq!(
            read("MemTotal:  8 kB\nMemFree:  1 kB\nMemAvailable:  3 kB\n"),
            Some((8_192, 3_072))
        );
        assert_eq!(read("MemTotal:  8 kB\nMemFree:  1 kB\n"), None);
        assert_eq!(read("MemTotal:  8 kB\nMemAvailable:  many kB\n"), None);
        assert_eq!(read("MemAvailable:  3 kB\n"), None);
    }

    #[test]
    fn a_disk_is_full_from_its_share_on() {
        let limit = DiskLimit {
            percent: 85,
            folders: Vec::new(),
        };
        let full = |free| limit.is_reached(Space { total: 100, free });
        assert!(full(15));
        assert!(!full(16));
    }
}
