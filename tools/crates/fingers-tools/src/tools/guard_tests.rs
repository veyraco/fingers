//! The limits of a sandbox and the end of every process of a command, with real processes.
//!
//! What is read from `/proc` is Linux's alone, so most of this runs there. The memory and the disk are not filled: a
//! meter says how full they are, when a test arms it.

use std::fs;
use std::path::PathBuf;
use std::sync::Arc;
use std::sync::atomic::{AtomicBool, AtomicU32, Ordering};
use std::thread;
use std::time::{Duration, Instant};

use serde_json::{Value, json};

use super::scratch::{NoSink, Scratch};
use crate::protocol::{Status, ToolOutput};
use crate::{CancelToken, DiskLimit, Guard, GuardLimits, HostVariables, MemoryFloor, Meter, Space};

const MEMORY_ENDED: &str = "The command used too much memory and was ended.";
const DISK_ENDED: &str = "The disk was nearly full and the command was ended.";
const STILL_RUNNING: &str = "Processes of this command that still run: ";

/// Starts a process in a session of its own, which writes its number into `child`.
const ESCAPE: &str = "setsid sh -c 'echo $$ > child; exec sleep 30' >/dev/null 2>&1 &";

fn bash(scratch: &Scratch, guard: &Guard, args: Value, cancel: &CancelToken) -> ToolOutput {
    let request = scratch.request("bash", args);
    let variables = HostVariables::default();
    guard.run(&request, &scratch.policy(), variables, cancel, &mut NoSink)
}

fn run(scratch: &Scratch, guard: &Guard, command: &str) -> ToolOutput {
    bash(scratch, guard, json!({ "command": command }), &CancelToken::new())
}

/// Waits for a file of the workspace and returns its number.
fn number(scratch: &Scratch, name: &str) -> i32 {
    let path = scratch.workspace().join(name);
    let asked = Instant::now();
    loop {
        if let Ok(number) = fs::read_to_string(&path).unwrap_or_default().trim().parse() {
            return number;
        }
        assert!(asked.elapsed() < Duration::from_secs(10), "no {name}");
        thread::sleep(Duration::from_millis(10));
    }
}

/// Whether the process still runs. One that has ended and waits to be collected does not.
fn runs(pid: i32) -> bool {
    fs::read_to_string(format!("/proc/{pid}/stat"))
        .is_ok_and(|stat| !stat.rsplit_once(')').unwrap().1.trim_start().starts_with('Z'))
}

/// Ends a process that a test left running on purpose. Its number is the one it wrote itself.
fn end(pid: i32) {
    let pid = rustix::process::Pid::from_raw(pid).unwrap();
    let _ = rustix::process::kill_process(pid, rustix::process::Signal::KILL);
}

fn gone(pid: i32) -> bool {
    let asked = Instant::now();
    while runs(pid) && asked.elapsed() < Duration::from_secs(2) {
        thread::sleep(Duration::from_millis(10));
    }
    !runs(pid)
}

#[cfg(target_os = "linux")]
#[test]
fn a_command_that_ends_by_time_ends_what_left_its_group() {
    let scratch = Scratch::new();
    let args = json!({"command": format!("{ESCAPE} sleep 30"), "timeout": 1});
    let asked = Instant::now();
    let output = bash(&scratch, &Guard::default(), args, &CancelToken::new());
    assert!(asked.elapsed() < Duration::from_secs(4), "{:?}", asked.elapsed());
    assert_eq!(output.status, Status::Error);
    assert!(gone(number(&scratch, "child")));
}

#[cfg(target_os = "linux")]
#[test]
fn a_cancelled_command_ends_what_left_its_group() {
    let scratch = Scratch::new();
    let cancel = CancelToken::new();
    thread::scope(|scope| {
        let command = json!({"command": format!("{ESCAPE} sleep 30")});
        let call = scope.spawn(|| bash(&scratch, &Guard::default(), command, &cancel));
        let child = number(&scratch, "child");
        cancel.cancel();
        assert_eq!(call.join().unwrap().status, Status::Error);
        assert!(gone(child));
    });
}

#[cfg(target_os = "linux")]
#[test]
fn a_command_that_ended_by_itself_leaves_its_processes_and_says_how_many() {
    let scratch = Scratch::new();
    let output = run(
        &scratch,
        &Guard::default(),
        &format!("{ESCAPE} sleep 30 >/dev/null 2>&1 & echo $! > second; sleep 0.3"),
    );
    let pids = [number(&scratch, "child"), number(&scratch, "second")];
    assert_eq!(output.status, Status::Ok);
    assert!(
        output.text.ends_with(&format!("{STILL_RUNNING}2")),
        "{}",
        output.text
    );
    assert!(pids.into_iter().all(runs));

    // Another call, with another mark, ends by time: what the first one left is not its business.
    let args = json!({"command": "sleep 30", "timeout": 0.5});
    bash(&scratch, &Guard::default(), args, &CancelToken::new());
    assert!(pids.into_iter().all(runs));
    pids.into_iter().for_each(end);

    let quiet = run(&scratch, &Guard::default(), "echo done");
    assert_eq!(quiet.text, "done\n");
}

#[test]
fn a_command_gets_the_id_of_its_call_and_no_host_variable_takes_its_place() {
    let scratch = Scratch::new();
    let request = scratch.request("bash", json!({"command": "printf %s \"$VEYRA_CALL\""}));
    let variables = HostVariables::new([("VEYRA_CALL", "other")]).unwrap();
    let cancel = CancelToken::new();
    let output = Guard::default().run(&request, &scratch.policy(), variables, &cancel, &mut NoSink);
    assert_eq!(output.text, request.id.as_str());
}

/// A command whose output is `bytes` bytes of one letter, long enough for a file of its own.
fn letters(bytes: usize) -> String {
    format!("head -c {bytes} /dev/zero | tr '\\0' a")
}

fn held(path: &str) -> Option<u64> {
    fs::metadata(path).ok().map(|file| file.len())
}

#[test]
fn without_limits_the_file_holds_the_whole_output() {
    let scratch = Scratch::new();
    let output = run(&scratch, &Guard::default(), &letters(300_000));
    assert_eq!(output.status, Status::Ok);
    assert_eq!(held(&output.full), Some(300_000));
    assert!(!output.text.contains("saved file"), "{}", output.text);
    let _ = fs::remove_file(output.full);
}

#[test]
fn a_file_keeps_the_first_bytes_and_the_command_goes_on() {
    let scratch = Scratch::new();
    let guard = Guard::new(GuardLimits {
        output_bytes: Some(102_400),
        ..GuardLimits::default()
    });
    let output = run(&scratch, &guard, &format!("{}; touch later", letters(300_000)));
    assert_eq!(output.status, Status::Ok);
    assert!(scratch.workspace().join("later").exists());
    assert_eq!(held(&output.full), Some(102_400));
    assert_eq!(output.details.bytes, Some(300_000));
    let cut = "The saved file holds only the first 100.0KB of the output.";
    assert!(output.text.contains(cut), "{}", output.text);
    let _ = fs::remove_file(output.full);
}

#[test]
fn above_the_total_the_oldest_outputs_go() {
    let scratch = Scratch::new();
    let guard = Guard::new(GuardLimits {
        all_outputs_bytes: Some(250_000),
        ..GuardLimits::default()
    });
    let files: Vec<String> = (0..3)
        .map(|_| run(&scratch, &guard, &letters(100_000)).full)
        .collect();
    let kept: Vec<_> = files.iter().map(|path| held(path)).collect();
    assert_eq!(kept, [None, Some(100_000), Some(100_000)]);
    files.iter().for_each(|path| {
        let _ = fs::remove_file(path);
    });
}

/// Says that memory or a disk is full as often as it is armed to.
#[derive(Clone, Default)]
struct Armed {
    memory: Arc<AtomicU32>,
    disk: Arc<AtomicU32>,
    /// While it is set, the disk is full as long as this file exists.
    full_with: Arc<std::sync::Mutex<Option<PathBuf>>>,
    asked: Arc<AtomicBool>,
}

impl Armed {
    fn take(left: &AtomicU32) -> Option<Space> {
        let full = left
            .try_update(Ordering::SeqCst, Ordering::SeqCst, |left| left.checked_sub(1))
            .is_ok();
        let free = if full { 0 } else { 100 };
        Some(Space { total: 100, free })
    }
}

impl Meter for Armed {
    fn memory(&self) -> Option<Space> {
        Self::take(&self.memory)
    }

    fn disk(&self, _: &std::path::Path) -> Option<Space> {
        self.asked.store(true, Ordering::SeqCst);
        if let Some(file) = self.full_with.lock().unwrap().as_ref() {
            let free = if file.exists() { 0 } else { 100 };
            return Some(Space { total: 100, free });
        }
        Self::take(&self.disk)
    }
}

fn watched(scratch: &Scratch, meter: &Armed) -> Guard {
    let limits = GuardLimits {
        free_memory: Some(MemoryFloor {
            percent: 10,
            bytes: 1,
        }),
        disk: Some(DiskLimit {
            percent: 85,
            folders: vec![scratch.workspace()],
        }),
        ..GuardLimits::default()
    };
    Guard::with_meter(limits, Box::new(meter.clone()))
}

/// Runs a command that holds or wrote much beside one that does not, arms the meter once both are old enough, and
/// returns both answers.
#[cfg(target_os = "linux")]
fn side_by_side(arm: impl Fn(&Armed)) -> (ToolOutput, ToolOutput) {
    let scratch = Scratch::new();
    let meter = Armed::default();
    let guard = watched(&scratch, &meter);
    thread::scope(|scope| {
        let large = "x=$(head -c 30000000 /dev/zero | tr '\\0' a); echo 1 > large; sleep 30; : $x";
        let large = scope.spawn(|| run(&scratch, &guard, large));
        let small = "echo 1 > small; sleep 4; echo done";
        let small = scope.spawn(|| run(&scratch, &guard, small));
        number(&scratch, "large");
        number(&scratch, "small");
        thread::sleep(Duration::from_millis(1_100));
        arm(&meter);
        (large.join().unwrap(), small.join().unwrap())
    })
}

#[cfg(target_os = "linux")]
#[test]
fn short_of_memory_the_command_that_uses_the_most_is_ended() {
    let (large, small) = side_by_side(|meter| meter.memory.store(1, Ordering::SeqCst));
    assert_eq!(large.status, Status::Error);
    assert!(large.text.contains(MEMORY_ENDED), "{}", large.text);
    assert_eq!((small.status, small.text.as_str()), (Status::Ok, "done\n"));
}

#[cfg(target_os = "linux")]
#[test]
fn on_a_full_disk_the_command_that_wrote_the_most_is_ended() {
    let (large, small) = side_by_side(|meter| meter.disk.store(1, Ordering::SeqCst));
    assert_eq!(large.status, Status::Error);
    assert!(large.text.contains(DISK_ENDED), "{}", large.text);
    assert_eq!((small.status, small.text.as_str()), (Status::Ok, "done\n"));
}

#[test]
fn on_a_full_disk_old_outputs_go_first() {
    let scratch = Scratch::new();
    let meter = Armed::default();
    let guard = watched(&scratch, &meter);
    let old = run(&scratch, &guard, &letters(100_000)).full;
    let young = run(&scratch, &guard, &letters(100_000)).full;
    *meter.full_with.lock().unwrap() = Some(PathBuf::from(&old));
    meter.asked.store(false, Ordering::SeqCst);

    let output = run(&scratch, &guard, "sleep 1.5; echo done");
    assert!(meter.asked.load(Ordering::SeqCst));
    assert_eq!((output.status, output.text.as_str()), (Status::Ok, "done\n"));
    assert_eq!((held(&old), held(&young)), (None, Some(100_000)));
    let _ = fs::remove_file(young);
}
