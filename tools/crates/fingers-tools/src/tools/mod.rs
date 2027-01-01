//! The seven tools on a real disk and with real processes.
//!
//! Invariants of the tools that name a file:
//!
//! - The path of a call is decided by the [`PathPolicy`] first. The file is then opened by its real path, part by
//!   part, each one relative to the handle of the folder before it and without following a link. A link that
//!   someone puts in the way after the decision makes the call fail; it never leads it somewhere else.
//! - Only regular files are read and written. A pipe or a device could hold a call for ever.
//! - Every loop over a file, a folder or a search asks [`Stop`] in between, so a call ends soon after its time is over
//!   or it is cancelled.
//! - A cancelled or late `edit` or `write` has changed the file completely or not at all, because no stop is asked for
//!   once it has begun to write. Only a disk that fails can leave a half.

mod bash;
mod cursor;
mod disk;
mod edit;
mod find;
mod grep;
#[cfg(test)]
mod guard_tests;
mod image;
mod lock;
mod ls;
#[cfg(test)]
mod output_tests;
mod outputs;
mod read;
#[cfg(test)]
mod scratch;
mod stop;
#[cfg(test)]
mod tests;
#[cfg(test)]
mod vectors;
mod walk;
mod write;

use std::io;
use std::path::{Path, PathBuf};

pub(crate) use self::outputs::Kept;
pub use self::outputs::{OutputFile, OutputFolder, OutputPlaceError};
use self::stop::{Failure, Stop};
use crate::args::ToolCall;
use crate::policy::{AllowedPath, PathPolicy, Place, Refusal, Spelling};
use crate::protocol::{ContentHash, Details, ToolOutput, ToolRequest};
use crate::search_format::Listing;
use crate::{CancelToken, Guard, HostVariables, Sink};

/// The answer of a call whose working folder is relative. The folder of the host's process never completes it.
const RELATIVE_CWD: &str = "cwd is not an absolute path";

/// Runs one call. `home` is the folder that `~` means, and `variables`, `guard` and `output` are for the command of
/// `bash`.
pub(crate) fn run(
    request: &ToolRequest,
    policy: &PathPolicy,
    home: &Path,
    variables: HostVariables,
    guard: &Guard,
    output: &OutputFile,
    cancel: &CancelToken,
    sink: &mut dyn Sink,
) -> ToolOutput {
    if !request.cwd.is_absolute() {
        return ToolOutput::error(RELATIVE_CWD);
    }
    let call = match request.call() {
        Ok(call) => call,
        Err(error) => return ToolOutput::error(error.to_string()),
    };
    let cwd = match policy.resolve_folder(&request.cwd, |path| path.canonicalize()) {
        Ok(cwd) => cwd,
        Err(refusal) => return ToolOutput::error(refusal.to_string()),
    };
    let site = Site {
        policy,
        cwd,
        home,
        request,
        stop: Stop::new(cancel, request.limits.timeout_ms),
    };
    let answer = match call {
        // A command that was stopped still shows its output, so it writes these answers itself.
        ToolCall::Bash(args) => return bash::run(&args, &site, variables, guard, output, sink),
        ToolCall::Read(args) => read::run(&args, &site),
        ToolCall::Edit(args) => edit::run(&args, &site),
        ToolCall::Write(args) => write::run(&args, &site),
        ToolCall::Grep(args) => grep::run(&args, &site),
        ToolCall::Find(args) => find::run(&args, &site),
        ToolCall::Ls(args) => ls::run(&args, &site),
    };
    answer.unwrap_or_else(|failure| ToolOutput::error(failure.to_string()))
}

/// Where a call runs, and what may end it early.
struct Site<'a> {
    policy: &'a PathPolicy,
    cwd: AllowedPath,
    home: &'a Path,
    request: &'a ToolRequest,
    stop: Stop<'a>,
}

impl Site<'_> {
    /// The files that `path` may mean, in the order to try them. There is at least one.
    fn files(
        &self,
        path: &str,
        spelling: Spelling,
        real_path: impl Fn(&Path) -> io::Result<PathBuf>,
    ) -> Result<Vec<AllowedPath>, Failure> {
        self.stop.check()?;
        let place = Place {
            cwd: &self.cwd.named,
            home: self.home,
        };
        Ok(self.policy.resolve(path, spelling, place, real_path)?)
    }

    /// The one file that `path` names.
    fn file(&self, path: &str) -> Result<AllowedPath, Failure> {
        first(self.files(path, Spelling::Exact, |path| path.canonicalize())?)
    }

    /// The file or folder that a search starts at. A missing or empty path means the working folder.
    fn start(&self, path: Option<&str>) -> Result<AllowedPath, Failure> {
        self.file(path.filter(|path| !path.is_empty()).unwrap_or("."))
    }
}

fn first(files: Vec<AllowedPath>) -> Result<AllowedPath, Failure> {
    Ok(files.into_iter().next().ok_or(Refusal::Invalid)?)
}

/// The facts about a file that a call read or left behind.
fn file_facts(hash: ContentHash, bytes: u64) -> Details {
    Details {
        content_hash: Some(hash),
        bytes: Some(bytes),
        ..Details::default()
    }
}

/// What `grep`, `find` and `ls` say when nothing stands behind the row of `after`.
const NO_MORE: &str = include_str!("../../../../../conformance/texts/engine/no_more_results.txt");

/// The answer of a page: [`listing`], and with a cursor that nothing follows it says so.
fn page(mut found: Listing, after: Option<&str>) -> ToolOutput {
    if after.is_some() && found.bytes == 0 {
        NO_MORE.clone_into(&mut found.text);
    }
    listing(found)
}

/// The answer of `grep`, `find` and `ls`.
fn listing(found: Listing) -> ToolOutput {
    ToolOutput {
        truncated: found.truncated,
        details: Details {
            bytes: Some(found.bytes as u64),
            ..Details::default()
        },
        ..ToolOutput::ok(found.text)
    }
}
