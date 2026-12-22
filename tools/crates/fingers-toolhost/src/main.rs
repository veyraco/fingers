//! `fingers-toolhost`: the tools of Fingers behind `toolhost.v1` on standard input and output.
//!
//! The program that starts it chooses the workspace by choosing the working folder of the process, and the closed
//! folders in it with `--protect`. No message can change either. `tools/PROTOCOL.md` describes the messages.
//!
//! Exit status: 0 after `close` or the end of the input, 1 when the streams or the workspace fail, 2 for a wrong
//! command line.

#![forbid(unsafe_code)]

mod ledger;
mod outbox;
mod serve;

use std::error::Error;
use std::ffi::OsString;
use std::path::PathBuf;
use std::process::ExitCode;
use std::{env, io};

use fingers_tools::PathPolicy;

const USAGE: &str = "usage: fingers-toolhost [--protect <path>]...
Serves toolhost.v1 on standard input and output for the current folder.

  --protect <path>  a folder that no file tool may touch, absolute or relative to the current folder";

fn main() -> ExitCode {
    let Some(protected) = protected(env::args_os().skip(1)) else {
        eprintln!("{USAGE}");
        return ExitCode::from(2);
    };
    match host(&protected) {
        Ok(()) => ExitCode::SUCCESS,
        Err(error) => {
            eprintln!("fingers-toolhost: {error}");
            ExitCode::FAILURE
        }
    }
}

/// The closed folders of the command line, or `None` when it has anything else.
fn protected(mut args: impl Iterator<Item = OsString>) -> Option<Vec<PathBuf>> {
    let mut paths = Vec::new();
    while let Some(arg) = args.next() {
        let path = args
            .next()
            .filter(|path| arg == "--protect" && !path.is_empty())?;
        paths.push(path.into());
    }
    Some(paths)
}

fn host(protected: &[PathBuf]) -> Result<(), Box<dyn Error>> {
    // The system reports the current folder with symbolic links resolved, as the policy asks.
    let policy = PathPolicy::from_disk(&env::current_dir()?, protected)?;
    let policy = with_shell_name(policy);
    serve::serve(
        &mut io::stdin().lock(),
        &mut io::stdout(),
        &|request, cancel, sink| fingers_tools::run(request, &policy, cancel, sink),
    )?;
    Ok(())
}

/// Lets calls name the workspace as the shell of the user does, when that name leads through a symbolic link.
fn with_shell_name(policy: PathPolicy) -> PathPolicy {
    let name = env::var_os("PWD").map(PathBuf::from).filter(|name| {
        name != policy.workspace() && name.canonicalize().is_ok_and(|real| real == policy.workspace())
    });
    // A name that the policy does not take, such as one with dots, is only not known then.
    name.and_then(|name| policy.clone().with_workspace_alias(name).ok())
        .unwrap_or(policy)
}

#[cfg(test)]
mod tests {
    use std::io::{BufReader, Write};
    use std::thread;
    use std::time::{Duration, Instant};

    use super::*;

    /// The host with the real tools: a command is stopped by a message and not by its own end.
    #[test]
    fn a_running_command_is_stopped_within_two_seconds() {
        // The tests run in the folder of this crate. Nothing is written into it.
        let workspace = env::current_dir().unwrap();
        let exec = serde_json::json!({
            "v": 1, "op": "exec", "id": "a", "tool": "bash", "args": {"command": "echo on; sleep 30; echo off"},
            "cwd": workspace,
            "limits": {"maxBytes": 51200, "maxLines": 2000, "timeoutMs": 120_000, "maxImageBytes": 3_750_000},
        });
        let (input, mut requests) = io::pipe().unwrap();
        let client = thread::spawn(move || {
            writeln!(requests, "{exec}").unwrap();
            thread::sleep(Duration::from_millis(500));
            writeln!(requests, r#"{{"v":1,"op":"cancel","id":"a"}}"#).unwrap();
            Instant::now()
        });
        let policy = PathPolicy::from_disk(&workspace, &[]).unwrap();
        let mut output = Vec::new();
        serve::serve(
            &mut BufReader::new(input),
            &mut output,
            &|request, cancel, sink| fingers_tools::run(request, &policy, cancel, sink),
        )
        .unwrap();
        assert!(client.join().unwrap().elapsed() < Duration::from_secs(2));
        let last = output
            .trim_ascii_end()
            .rsplit(|&byte| byte == b'\n')
            .next()
            .unwrap();
        let answer: serde_json::Value = serde_json::from_slice(last).unwrap();
        assert_eq!(answer["text"], "on\n\n\nCommand aborted");
        assert_eq!(answer["details"]["exitCode"], 137);
    }

    #[test]
    fn the_command_line_names_closed_folders_and_nothing_else() {
        let parse = |args: &[&str]| protected(args.iter().map(OsString::from));
        assert_eq!(parse(&[]), Some(vec![]));
        assert_eq!(
            parse(&["--protect", ".git", "--protect", "/x"]),
            Some(vec![".git".into(), "/x".into()])
        );
        for wrong in [
            &["--protect"][..],
            &["--protect", ""],
            &[".git"],
            &["--help", "x"],
        ] {
            assert_eq!(parse(wrong), None, "{wrong:?}");
        }
    }
}
