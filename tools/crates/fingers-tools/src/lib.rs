//! The seven tools of Veyra Fingers: `bash`, `read`, `edit`, `write`, `grep`, `find` and `ls`.
//!
//! The tools run beside the files, in a process of their own, never inside the engine. Two programs link this
//! library: `fingers-toolhost`, the child process of the command line, and a sandbox runner. Both speak
//! `toolhost.v1`, which `tools/PROTOCOL.md` describes and [`protocol`] implements.
//!
//! Invariants of every tool:
//!
//! - [`run`] always returns an answer. A failing tool is a [`ToolOutput`] with [`Status::Error`], not a panic and
//!   not an `Err`.
//! - [`ToolOutput::text`] is exactly what the model sees. Whoever carries it changes nothing.
//! - A tool touches only what its [`PathPolicy`] allows. The policy is set when the host starts, and no message
//!   can widen it.
//! - A command gets only the variables that `tools/bash.rs` names, the [`HostVariables`] of its call, and `VEYRA_CALL`
//!   with the id of the call. No message and no argument of a model can add one.
//! - A command that is stopped ends with everything it started. The limits of memory and disk exist only for a host
//!   that sets them with a [`Guard`].
//! - The whole output of a long command goes into a new file of its own, in the folder for temporary files or where the
//!   host says with an [`OutputFolder`]. No link that a command lays can lead it elsewhere.
//! - A tool opens no network connection. What a command of `bash` does is the business of the sandbox around it.
//!
//! What a model sees is the same as in the recorded calls of `conformance/tools/`, except where
//! `conformance/DEVIATIONS.md` names a difference. The parts that need no disk and no process are public, because other
//! programs show the same texts:
//!
//! - [`text`]: cutting, counting and decoding, and the notes of `read` and `bash`.
//! - [`edit`]: finding the texts to replace, and the diff.
//! - [`search_format`]: the answers of `grep`, `find` and `ls`.
//! - [`policy`]: which file a path means, and whether a call may use it.

#![forbid(unsafe_code)]

pub mod args;
mod cancel;
pub mod edit;
mod guard;
pub mod policy;
mod processes;
pub mod protocol;
#[cfg(test)]
mod protocol_document;
pub mod search_format;
pub mod text;
mod tools;
pub mod variables;

pub use cancel::CancelToken;
pub use guard::{DiskLimit, Guard, GuardLimits, MemoryFloor, Meter, Space};
pub use policy::PathPolicy;
pub use protocol::{Args, Image, Limits, SearchForm, Status, ToolOutput, ToolRequest};
pub use tools::{OutputFile, OutputFolder, OutputPlaceError};
pub use variables::HostVariables;

/// Receives the output of a running command piece by piece.
///
/// The pieces are for a person who watches. The model sees only the result, so a sink may drop pieces, and it
/// reports no error: a watcher who went away must not stop the command.
pub trait Sink {
    /// Takes the next raw bytes of the output. A piece may end inside a character.
    fn update(&mut self, chunk: &[u8]);
}

/// Runs one tool call to its end and returns its answer.
///
/// The call ends early when `cancel` is set or when the time limit of the request is over. In both cases the
/// answer is an error that says so. This function does not know earlier calls: keeping results by id, so that
/// nothing runs twice, is the task of the host.
///
/// Calls may run side by side, also on the same file: two changes of one file wait for each other.
///
/// It is [`run_with_variables`] with an empty list.
pub fn run(
    request: &ToolRequest,
    policy: &PathPolicy,
    cancel: &CancelToken,
    sink: &mut dyn Sink,
) -> ToolOutput {
    run_with_variables(request, policy, HostVariables::default(), cancel, sink)
}

/// The same as [`run`], for a host that sets `variables` for the commands of this call.
///
/// Only `bash` starts a program, so the other tools do not read the list. In particular `~` in the path of a file tool
/// stays the home of the host, also when the list holds another `HOME`.
///
/// A variable of the list wins over the one of the same name that a command gets from the environment of the host. The
/// list is dropped as soon as the shell has started; its memory is not overwritten. No log, error or answer shows
/// anything of it by itself. A command can print what it was given: a host that sets a secret has to look for it in the
/// output.
pub fn run_with_variables(
    request: &ToolRequest,
    policy: &PathPolicy,
    variables: HostVariables,
    cancel: &CancelToken,
    sink: &mut dyn Sink,
) -> ToolOutput {
    Guard::default().run(request, policy, variables, cancel, sink)
}
