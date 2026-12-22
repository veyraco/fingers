//! `fingers-toolhost`: the tools of Fingers behind `toolhost.v1` on standard input and output.
//!
//! The program that starts it chooses the workspace by choosing the working folder of the process. There are no
//! flags, and no message can move the workspace. `tools/PROTOCOL.md` describes the messages.
//!
//! Exit status: 0 after `close` or the end of the input, 1 when the streams or the workspace fail, 2 for a wrong
//! command line.

#![forbid(unsafe_code)]

mod serve;

use std::error::Error;
use std::process::ExitCode;
use std::{env, io};

use fingers_tools::PathPolicy;

fn main() -> ExitCode {
    if env::args_os().len() > 1 {
        eprintln!(
            "usage: fingers-toolhost\nServes toolhost.v1 on standard input and output for the current folder."
        );
        return ExitCode::from(2);
    }
    match host() {
        Ok(()) => ExitCode::SUCCESS,
        Err(error) => {
            eprintln!("fingers-toolhost: {error}");
            ExitCode::FAILURE
        }
    }
}

fn host() -> Result<(), Box<dyn Error>> {
    // The system reports the current folder with symbolic links resolved, as the policy asks.
    let policy = PathPolicy::new(env::current_dir()?, Vec::new())?;
    serve::serve(&mut io::stdin().lock(), &mut io::stdout().lock(), &policy)?;
    Ok(())
}
