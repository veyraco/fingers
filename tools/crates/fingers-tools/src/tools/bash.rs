//! `bash`: runs a command in a shell and shows the end of its output.
//!
//! Invariants:
//!
//! - The shell leads a process group of its own. When the call is stopped, the whole group is killed, and then every
//!   process that holds the mark of the call ([`crate::processes`]), so a program that left the group with `setsid`
//!   ends too.
//! - After a command that ended by itself nothing is ended, so a server that was started on purpose stays. The answer
//!   says how many processes of the command still run.
//! - A command is stopped by its time, by a cancel, or by the [`Guard`](crate::Guard) of its sandbox.
//! - The shell is not waited for before the group is dead. Until then the system keeps its process number, so the kill
//!   can never hit a group that is not ours.
//! - The command gets only the variables of [`PASSED_VARIABLES`], the [`HostVariables`] of its call, and `PWD`. That
//!   alone does not hide the environment of the host: on Linux a command of the same user can read it below `/proc`.
//!   `fingers-toolhost` closes that way when it starts; another host has to do the same. Nothing hides it from root, so
//!   no host may be started with secrets in it. In the same way a command can read what another one got that runs at the
//!   same time.
//! - The memory does not grow with the output. From the moment an answer cannot show all of it, the complete output
//!   goes to a file, which the guard of the sandbox may cut or remove.

use std::collections::hash_map::RandomState;
use std::env;
use std::ffi::OsStr;
use std::fs::{File, OpenOptions};
use std::hash::{BuildHasher, Hasher};
use std::io::{self, PipeReader, Read, Write};
use std::os::unix::fs::OpenOptionsExt;
use std::os::unix::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::time::{Duration, Instant};

use rustix::event::{PollFd, PollFlags, Timespec, poll};
use rustix::io::Errno;
use rustix::process::{Pid, Signal, WaitId, WaitIdOptions, kill_process_group, waitid};

use super::Site;
use super::disk::text_of;
use crate::args::BashArgs;
use crate::guard::{Excess, Ticket};
use crate::processes::{MARK, Mark};
use crate::protocol::{Details, MAX_UPDATE_BYTES, Status, ToolOutput};
use crate::text::{
    Accumulator, NO_OUTPUT, ScriptNumber, TextLimits, append_status, fill, format_size, frozen, shell_text,
};
use crate::{Guard, HostVariables, Sink};

/// The variables that a command gets from the environment of the host. Everything that begins with `LC_` comes on top.
///
/// They say who the user is, where programs are and how to write text. None of them holds a secret. What else a command
/// should know, the host gives with each call: see [`HostVariables`].
const PASSED_VARIABLES: [&str; 10] = [
    "HOME", "LANG", "LANGUAGE", "LOGNAME", "PATH", "SHELL", "TERM", "TMPDIR", "TZ", "USER",
];

/// The largest `timeout` of a call: the longest timer of the old program.
const MAX_TIMEOUT_SECONDS: f64 = 2_147_483.647;

/// How long the loop sleeps before it looks at the call and the shell again.
const TICK: Duration = Duration::from_millis(20);
/// The same once the output is closed. As a rule the shell ends in the same moment, and nobody should wait for the tick.
const SHORT_TICK: Duration = Duration::from_millis(2);
/// How long the output of processes in the background is awaited after the shell has ended. Every piece starts it anew.
const QUIET: Duration = Duration::from_millis(100);
/// How long the end of a killed command is awaited.
const LAST_WORDS: Duration = Duration::from_millis(500);

/// What stands in the place of the path when the complete output could not be written.
const NOT_SAVED: &str = include_str!("../../../../../conformance/texts/engine/output_not_saved.txt");
/// Says that the file with the whole output holds only its start.
const FILE_CUT: &str = include_str!("../../../../../conformance/texts/engine/output_file_cut.txt");
/// The end of a command that the guard chose for the memory, or for the disk.
const ENDED_MEMORY: &str = include_str!("../../../../../conformance/texts/engine/command_ended_memory.txt");
const ENDED_DISK: &str = include_str!("../../../../../conformance/texts/engine/command_ended_disk.txt");
/// Says how many processes of a command that ended are still there.
const STILL_RUNNING: &str =
    include_str!("../../../../../conformance/texts/engine/processes_still_running.txt");

pub(super) fn run(
    args: &BashArgs<'_>,
    site: &Site<'_>,
    variables: HostVariables,
    guard: &Guard,
    sink: &mut dyn Sink,
) -> ToolOutput {
    let limit = match time_limit(args.timeout, site.request.limits.timeout_ms.get()) {
        Ok(limit) => limit,
        Err(text) => return ToolOutput::error(text),
    };
    let mark = Mark::new(site.request.id.as_str());
    let ticket = guard.enter(mark.clone());
    let mut output = Output::new(TextLimits::from(&site.request.limits), ticket, sink);
    if site.stop.is_cancelled() {
        return output.answer(&End::Cancelled, None, 0);
    }
    let shell = Shell::find();
    if !site.cwd.real.is_dir() {
        return ToolOutput::error(fill(
            frozen!("bash/error_cwd_missing.txt"),
            &[("cwd", &site.cwd.named.display()), ("shell_name", &shell.name)],
        ));
    }
    let started = Group::start(&shell.program, args.command, variables, mark, site);
    let (mut group, reader) = match started {
        Ok(started) => started,
        Err(error) => return ToolOutput::error(text_of(&error, "spawn", Some(&shell.program))),
    };
    output.ticket.started(group.id.as_raw_nonzero().get());
    let end = follow(&mut group, &reader, &mut output, site, limit);
    if !matches!(end, End::Finished) {
        group.kill();
        read_last_words(&reader, &mut output);
    }
    // Counted before the shell is taken back: until then the number of the group is ours.
    let left = match end {
        End::Finished => {
            group.left_running();
            0
        }
        _ => 0,
    };
    let exit_code = group.wait();
    output.finish();
    output.answer(&end, exit_code, left)
}

/// How long the command may run: what the model asks for, but never longer than the caller of the tool allows.
fn time_limit(asked: Option<f64>, limit_ms: u32) -> Result<Duration, String> {
    let allowed = Duration::from_millis(limit_ms.into());
    match asked {
        None => Ok(allowed),
        Some(seconds) if seconds > MAX_TIMEOUT_SECONDS => Err(fill(
            frozen!("bash/error_timeout_maximum.txt"),
            &[("max_timeout_seconds", &ScriptNumber(MAX_TIMEOUT_SECONDS))],
        )),
        Some(seconds) if seconds > 0.0 => Ok(allowed.min(Duration::from_secs_f64(seconds))),
        Some(_) => Err(frozen!("bash/error_timeout_invalid.txt").to_owned()),
    }
}

/// The program that runs the commands.
struct Shell {
    program: PathBuf,
    name: &'static str,
}

impl Shell {
    fn find() -> Self {
        let usual = PathBuf::from("/bin/bash");
        let on_path = || {
            let path = env::var_os("PATH")?;
            env::split_paths(&path)
                .map(|folder| folder.join("bash"))
                .find(|program| program.is_file())
        };
        match usual.is_file().then_some(usual).or_else(on_path) {
            Some(program) => Self {
                program,
                name: "bash",
            },
            None => Self {
                program: PathBuf::from("sh"),
                name: "sh",
            },
        }
    }
}

/// How a command ended.
enum End {
    /// The shell ended, and its output with it.
    Finished,
    /// The call was cancelled.
    Cancelled,
    /// The guard of the sandbox chose this command.
    Guarded(Excess),
    /// The time was over. `shell` holds the exit code of the shell and how long it ran, when it had ended before and
    /// only processes in the background still wrote.
    OutOfTime {
        limit: Duration,
        shell: Option<(i32, Duration)>,
    },
}

/// Reads the output until the command ends or has to end.
fn follow(
    group: &mut Group,
    reader: &PipeReader,
    output: &mut Output<'_>,
    site: &Site<'_>,
    limit: Duration,
) -> End {
    let started = site.stop.started();
    let mut is_open = true;
    let mut last_sign = Instant::now();
    loop {
        if site.stop.is_cancelled() {
            return End::Cancelled;
        }
        if let Some(excess) = output.ticket.look() {
            return End::Guarded(excess);
        }
        let left = limit.saturating_sub(started.elapsed());
        if left.is_zero() {
            let shell = group
                .ended
                .and_then(|(code, at)| Some((code?, at.saturating_duration_since(started))));
            return End::OutOfTime { limit, shell };
        }
        if group.ended.is_none() && group.look() {
            last_sign = Instant::now();
        }
        let has_ended = group.ended.is_some();
        if has_ended && (!is_open || last_sign.elapsed() >= QUIET) {
            return End::Finished;
        }
        let nap = TICK.min(left);
        if !is_open {
            std::thread::sleep(nap.min(SHORT_TICK));
        } else if is_ready(reader, nap) {
            is_open = output.read_from(reader);
            last_sign = Instant::now();
        }
    }
}

/// Reads what a killed command had already written.
fn read_last_words(reader: &PipeReader, output: &mut Output<'_>) {
    let killed = Instant::now();
    while killed.elapsed() < LAST_WORDS && is_ready(reader, QUIET) && output.read_from(reader) {}
}

/// Waits until there is something to read, or the end of the output.
fn is_ready(reader: &PipeReader, longest: Duration) -> bool {
    let longest = Timespec::try_from(longest).ok();
    let mut wanted = [PollFd::new(reader, PollFlags::IN)];
    // An error, such as a signal in between, only means to look again.
    poll(&mut wanted, longest.as_ref()).is_ok_and(|ready| ready > 0)
}

/// A shell and everything it started.
struct Group {
    shell: Child,
    id: Pid,
    mark: Mark,
    /// The exit code of the shell, and when it was noticed. There is no code when the system has taken the shell back
    /// already, which happens when the host was started by a program that ignores the end of its children.
    ended: Option<(Option<i32>, Instant)>,
    is_over: bool,
}

impl Group {
    /// Starts the shell. `variables` ends here, so this library keeps no copy while the command runs.
    fn start(
        shell: &Path,
        command: &str,
        variables: HostVariables,
        mark: Mark,
        site: &Site<'_>,
    ) -> io::Result<(Self, PipeReader)> {
        // One pipe for both outputs keeps their pieces in the order they were written.
        let (reader, writer) = io::pipe()?;
        let shell = Command::new(shell)
            .arg("-c")
            .arg(command)
            .current_dir(&site.cwd.real)
            .env_clear()
            .envs(env::vars_os().filter(|(name, _)| is_passed(name)))
            // After the passed ones: a later variable takes the place of an earlier one of the same name.
            .envs(variables.into_pairs())
            // Last, so no variable of the host takes its place.
            .env(MARK, site.request.id.as_str())
            // The shell takes it when it names the same folder, and then shows the name the call used.
            .env("PWD", &site.cwd.named)
            .stdin(Stdio::null())
            .stdout(writer.try_clone()?)
            .stderr(writer)
            .process_group(0)
            .spawn()?;
        let id = Pid::from_child(&shell);
        let group = Self {
            shell,
            id,
            mark,
            ended: None,
            is_over: false,
        };
        Ok((group, reader))
    }

    /// Looks whether the shell has ended, without taking its process number back.
    fn look(&mut self) -> bool {
        let options = WaitIdOptions::EXITED | WaitIdOptions::NOHANG | WaitIdOptions::NOWAIT;
        let code = match waitid(WaitId::Pid(self.id), options) {
            Ok(None) | Err(Errno::INTR) => return false,
            Ok(Some(status)) => {
                let by_signal = status.terminating_signal().map(|signal| 128 + signal);
                status.exit_status().or(by_signal)
            }
            Err(_) => None,
        };
        self.ended = Some((code, Instant::now()));
        true
    }

    fn kill(&mut self) {
        // Without the shell the number of the group may belong to somebody else by now.
        if !matches!(self.ended, Some((None, _))) {
            // It fails when all of them have ended, and then there is nothing to do.
            let _ = kill_process_group(self.id, Signal::KILL);
        }
        // What left the group.
        self.mark.end();
    }

    /// How many processes of the command are still there.
    fn left_running(&self) -> usize {
        let group = (!matches!(self.ended, Some((None, _)))).then(|| self.id.as_raw_nonzero().get());
        self.mark.processes(group).len()
    }

    /// Takes the shell back from the system and returns its exit code. After a kill this ends too: a shell that the
    /// system cannot end is left behind.
    fn wait(&mut self) -> Option<i32> {
        let asked = Instant::now();
        while self.ended.is_none() && !self.look() && asked.elapsed() < LAST_WORDS {
            std::thread::sleep(TICK);
        }
        self.is_over = true;
        // `ended` holds the code, so only the process number is given back here.
        let _ = self.shell.try_wait();
        self.ended.and_then(|(code, _)| code)
    }
}

impl Drop for Group {
    /// A call that ends in any other way leaves nothing running.
    fn drop(&mut self) {
        if !self.is_over {
            self.kill();
            self.wait();
        }
    }
}

fn is_passed(name: &OsStr) -> bool {
    name.to_str()
        .is_some_and(|name| PASSED_VARIABLES.contains(&name) || name.starts_with("LC_"))
}

/// The output of a command: its end in memory and, when it is long, all of it in a file.
struct Output<'a> {
    limits: TextLimits,
    shown: Accumulator,
    complete: Complete,
    ticket: Ticket,
    sink: &'a mut dyn Sink,
    buffer: Vec<u8>,
}

/// The file with the complete output, or with its start when the guard sets a size.
struct Saved {
    file: File,
    path: PathBuf,
    bytes: u64,
    /// The most that it holds.
    most: u64,
    is_cut: bool,
}

/// Where the complete output is.
enum Complete {
    /// Still in memory, because an answer can show all of it.
    InMemory(Vec<u8>),
    InFile(Saved),
    /// The file could not be written.
    Lost,
}

impl<'a> Output<'a> {
    fn new(limits: TextLimits, ticket: Ticket, sink: &'a mut dyn Sink) -> Self {
        Self {
            limits,
            shown: Accumulator::new(limits),
            complete: Complete::InMemory(Vec::new()),
            ticket,
            sink,
            buffer: vec![0; MAX_UPDATE_BYTES],
        }
    }

    /// Takes the next piece. Returns `false` at the end of the output.
    fn read_from(&mut self, mut reader: &PipeReader) -> bool {
        let read = match reader.read(&mut self.buffer) {
            Ok(read) => read,
            Err(error) => return error.kind() == io::ErrorKind::Interrupted,
        };
        let piece = &self.buffer[..read];
        if !piece.is_empty() {
            self.sink.update(piece);
            self.shown.append(piece);
            self.complete.append(piece);
            self.save_if_long();
            self.tell_size();
        }
        read > 0
    }

    fn finish(&mut self) {
        self.shown.finish();
        self.save_if_long();
        self.tell_size();
    }

    fn save_if_long(&mut self) {
        if let Complete::InMemory(bytes) = &self.complete
            && self.shown.is_over_limit()
        {
            let most = self.ticket.output_bytes().map_or(u64::MAX, |_| u64::MAX);
            self.complete = Complete::save(bytes, most);
        }
    }

    fn tell_size(&mut self) {
        match &self.complete {
            Complete::InFile(saved) => self.ticket.wrote(&saved.path, saved.bytes),
            Complete::Lost => self.ticket.lost(),
            Complete::InMemory(_) => {}
        }
    }

    fn answer(&self, end: &End, exit_code: Option<i32>, left: usize) -> ToolOutput {
        let (full, in_note) = match &self.complete {
            Complete::InFile(saved) => {
                let path = saved.path.display().to_string();
                (path.clone(), path)
            }
            _ => (String::new(), NOT_SAVED.to_owned()),
        };
        let shown = self.shown.snapshot();
        let text = |if_empty| {
            let last_line = self.shown.last_line_bytes();
            shell_text(&shown, last_line, if_empty, self.limits, &in_note)
        };
        let (status, text) = match (end, exit_code) {
            (End::Finished, Some(0)) => (Status::Ok, text(NO_OUTPUT)),
            (End::Finished, code) => (Status::Error, append_status(&text(NO_OUTPUT), &exit_text(code))),
            (End::Cancelled, _) => {
                let status = frozen!("bash/status_aborted.txt");
                (Status::Error, append_status(&text(""), status))
            }
            (End::Guarded(excess), _) => {
                let status = match excess {
                    Excess::Memory => ENDED_MEMORY,
                    Excess::Disk => ENDED_DISK,
                };
                (Status::Error, append_status(&text(""), status))
            }
            (End::OutOfTime { limit, shell }, _) => (
                Status::Error,
                append_status(&text(""), &time_text(*limit, *shell)),
            ),
        };
        let text = self.with_notes(text, left);
        ToolOutput {
            status,
            truncated: shown.cut_by.is_some(),
            full,
            details: Details {
                bytes: Some(self.shown.raw_bytes() as u64),
                exit_code,
                ..Details::default()
            },
            ..ToolOutput::ok(text)
        }
    }
}

impl Output<'_> {
    /// `text` with what there is to say about the file and about processes that stayed.
    fn with_notes(&self, mut text: String, left: usize) -> String {
        if let Complete::InFile(saved) = &self.complete
            && saved.is_cut
        {
            let held = format_size(usize::try_from(saved.most).unwrap_or(usize::MAX));
            text = append_status(&text, &fill(FILE_CUT, &[("saved", &held)]));
        }
        if left > 0 {
            text = append_status(&text, &fill(STILL_RUNNING, &[("count", &left)]));
        }
        text
    }
}

fn exit_text(code: Option<i32>) -> String {
    match code {
        Some(code) => fill(frozen!("bash/status_exit_code.txt"), &[("exit_code", &code)]),
        None => frozen!("bash/status_no_exit_code.txt").to_owned(),
    }
}

fn time_text(limit: Duration, shell: Option<(i32, Duration)>) -> String {
    let mut text = fill(
        frozen!("bash/status_timeout.txt"),
        &[("timeout_seconds", &ScriptNumber(limit.as_secs_f64()))],
    );
    if let Some((code, ran)) = shell {
        let seconds = (ran.as_secs_f64() * 10.0).round() / 10.0;
        text += &fill(
            frozen!("bash/status_timeout_shell_exit.txt"),
            &[("exit_code", &code), ("after_seconds", &ScriptNumber(seconds))],
        );
    }
    text
}

impl Saved {
    /// Writes as much of `piece` as the file may still take.
    fn append(&mut self, piece: &[u8]) -> io::Result<()> {
        let room = usize::try_from(self.most - self.bytes).unwrap_or(usize::MAX);
        let taken = &piece[..piece.len().min(room)];
        self.is_cut |= taken.len() < piece.len();
        self.file.write_all(taken)?;
        self.bytes += taken.len() as u64;
        Ok(())
    }
}

impl Complete {
    fn append(&mut self, piece: &[u8]) {
        match self {
            Self::InMemory(bytes) => bytes.extend_from_slice(piece),
            Self::InFile(saved) => {
                if saved.append(piece).is_err() {
                    // A part of the output under the name of all of it would mislead. A leftover file does no harm.
                    let _ = std::fs::remove_file(&saved.path);
                    *self = Self::Lost;
                }
            }
            Self::Lost => {}
        }
    }

    /// Moves the output into a new file that only the user of the host can read, and that holds at most `most` bytes.
    fn save(bytes: &[u8], most: u64) -> Self {
        // The keys of the hasher are random, so nobody can guess the name. `create_new` fails if it exists, also as
        // a link.
        let name = RandomState::new().build_hasher().finish();
        let path = env::temp_dir().join(format!("fingers-bash-{name:016x}.log"));
        let file = OpenOptions::new()
            .write(true)
            .create_new(true)
            .mode(0o600)
            .open(&path);
        match file {
            Ok(file) => {
                let mut complete = Self::InFile(Saved {
                    file,
                    path,
                    bytes: 0,
                    most,
                    is_cut: false,
                });
                complete.append(bytes);
                complete
            }
            Err(_) => Self::Lost,
        }
    }
}
