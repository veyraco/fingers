//! The processes of one command, as `/proc` shows them.
//!
//! Invariants:
//!
//! - A command of `bash` gets the variable [`MARK`] with the id of its call, and every program it starts inherits it,
//!   also one that leaves the process group with `setsid`. Ids must differ between the commands that one user runs
//!   beside each other on a machine, or one call takes the processes of another for its own.
//! - The host and process 1 are never named, whatever they hold.
//! - A process that cleared its environment and left the group is not found. Only the end of the sandbox ends it.
//! - Without `/proc`, as on macOS, nothing is found here, and the process group is all that a call ends.

use std::fs;
use std::time::{Duration, Instant};

use rustix::process::{Pid, Signal, kill_process};

/// The variable that names the call of a command.
pub(crate) const MARK: &str = "VEYRA_CALL";

/// How often the processes of a stopped command are looked for, and how long that may take in all.
const ROUNDS: u32 = 3;
const LONGEST_END: Duration = Duration::from_millis(500);
/// How long a killed process gets to leave before the next look.
const PAUSE: Duration = Duration::from_millis(10);

/// The entry of the environment that marks the processes of one call.
#[derive(Clone, Debug)]
pub(crate) struct Mark(Vec<u8>);

impl Mark {
    pub(crate) fn new(call: &str) -> Self {
        Self(format!("{MARK}={call}").into_bytes())
    }

    fn is_on(&self, pid: i32) -> bool {
        fs::read(format!("/proc/{pid}/environ"))
            .is_ok_and(|all| all.split(|&byte| byte == 0).any(|entry| entry == self.0))
    }

    /// The processes that still run and hold the mark or belong to `group`.
    pub(crate) fn processes(&self, group: Option<i32>) -> Vec<i32> {
        let Ok(entries) = fs::read_dir("/proc") else {
            return Vec::new();
        };
        let own = i32::try_from(std::process::id()).unwrap_or(0);
        entries
            .flatten()
            .filter_map(|entry| entry.file_name().to_str()?.parse::<i32>().ok())
            .filter(|&pid| pid > 1 && pid != own)
            .filter(|&pid| running_group(pid).is_some_and(|of_pid| group == Some(of_pid) || self.is_on(pid)))
            .collect()
    }

    /// Ends every process that holds the mark, in a few rounds: one of them may have started another in between.
    pub(crate) fn end(&self) {
        let deadline = Instant::now() + LONGEST_END;
        for round in 0..ROUNDS {
            let found = self.processes(None);
            // A first look that finds nothing is repeated: a program that is being replaced shows no environment.
            if found.is_empty() && round > 0 {
                return;
            }
            for pid in found {
                self.kill(pid);
            }
            if Instant::now() >= deadline {
                return;
            }
            std::thread::sleep(PAUSE);
        }
    }

    /// Kills one process that was seen with the mark. The handle holds on to the process, so its number cannot pass to
    /// another one between the second look and the signal.
    #[cfg(target_os = "linux")]
    fn kill(&self, pid: i32) {
        use rustix::io::Errno;
        use rustix::process::{PidfdFlags, pidfd_open, pidfd_send_signal};

        let Some(id) = Pid::from_raw(pid) else {
            return;
        };
        // A kill fails when the process has ended, and then there is nothing to do.
        match pidfd_open(id, PidfdFlags::empty()) {
            Ok(handle) if self.is_on(pid) => {
                let _ = pidfd_send_signal(&handle, Signal::KILL);
            }
            // A kernel without these handles.
            Err(Errno::NOSYS) if self.is_on(pid) => {
                let _ = kill_process(id, Signal::KILL);
            }
            _ => {}
        }
    }

    #[cfg(not(target_os = "linux"))]
    fn kill(&self, pid: i32) {
        if let Some(id) = Pid::from_raw(pid).filter(|_| self.is_on(pid)) {
            let _ = kill_process(id, Signal::KILL);
        }
    }
}

/// The process group of `pid`, unless the process has ended and only waits to be collected.
fn running_group(pid: i32) -> Option<i32> {
    let stat = fs::read_to_string(format!("/proc/{pid}/stat")).ok()?;
    // The name of the program stands in brackets and may hold anything, so the fields are counted behind it.
    let mut fields = stat.rsplit_once(')')?.1.split_ascii_whitespace();
    let state = fields.next()?;
    let group = fields.nth(1)?.parse().ok()?;
    (!matches!(state, "Z" | "X")).then_some(group)
}

/// The resident memory of a process in bytes, and zero when it cannot be read.
pub(crate) fn resident_bytes(pid: i32) -> u64 {
    let path = format!("/proc/{pid}/status");
    field(&path, "VmRSS:").unwrap_or(0).saturating_mul(1024)
}

/// The bytes that a process and its collected children have written, and zero when it cannot be read.
pub(crate) fn written_bytes(pid: i32) -> u64 {
    field(&format!("/proc/{pid}/io"), "wchar:").unwrap_or(0)
}

/// The number behind `name` in a file of `/proc`.
fn field(path: &str, name: &str) -> Option<u64> {
    number(&fs::read_to_string(path).ok()?, name)
}

/// The number behind `name` in the text of such a file.
pub(crate) fn number(text: &str, name: &str) -> Option<u64> {
    text.lines().find_map(|line| {
        line.strip_prefix(name)?
            .split_ascii_whitespace()
            .next()?
            .parse()
            .ok()
    })
}
