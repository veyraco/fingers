//! The Rust twin of the benchmark `bench/lang`: the turn kernel of the engine in Rust, on the input that the
//! Go program wrote (FG4, FG5, GR248).
//!
//! `bench/lang/main.go` says what is measured and starts this program:
//!
//! ```text
//! lang-twin -case <name> -input <folder> [-window 20s] [-cores 4] [-round 1] [-commit <id>] [-machine <text>]
//! ```
//!
//! It prints one line of JSON, in the form the Go program prints. It holds the kernel and nothing more: no
//! part of it is meant to become an engine.

mod kernel;
mod load;
mod reader;
mod seal;
mod zstd;

use std::collections::HashMap;
use std::path::Path;
use std::process::ExitCode;
use std::time::Duration;

use kernel::{HISTORY_KB, Input, Kernel};
use load::{LOADS, measure_operations};

/// What can go wrong. A benchmark only prints it.
pub type Failure = Box<dyn std::error::Error + Send + Sync>;

fn main() -> ExitCode {
    match run() {
        Ok(()) => ExitCode::SUCCESS,
        Err(failure) => {
            eprintln!("lang-twin: {failure}");
            ExitCode::FAILURE
        }
    }
}

fn run() -> Result<(), Failure> {
    let words: Vec<String> = std::env::args().skip(1).collect();
    let mut flags = HashMap::new();
    for pair in words.chunks(2) {
        match pair {
            [name, value] if name.starts_with('-') => flags.insert(name.as_str(), value.as_str()),
            _ => return Err("usage: lang-twin -case <name> -input <folder>".into()),
        };
    }
    let flag = |name: &str, default: &'static str| flags.get(name).copied().unwrap_or(default);

    let name = flag("-case", "");
    let input = Input::read(Path::new(flag("-input", "")))?;
    if name == "check" {
        return kernel::check(input);
    }

    let window: u64 = flag("-window", "20s").trim_end_matches('s').parse()?;
    let cores: usize = flag("-cores", "4").parse()?;
    let round: u32 = flag("-round", "1").parse()?;
    let (hash, events, body) = (input.hash.clone(), input.stream_events(), input.body.len());
    let kernel = Kernel::random(input);
    let period = Duration::from_secs(window);
    let (runs, history, wait, metrics) = if name == "operations" {
        (1, HISTORY_KB, 0, measure_operations(&kernel, period)?)
    } else {
        let load = LOADS
            .iter()
            .find(|load| load.name == name)
            .ok_or("there is no such case")?;
        (
            load.runs,
            load.history_kb,
            load.wait.as_millis(),
            load.measure(kernel, period, cores)?,
        )
    };
    println!(
        "{{\"bench\":\"lang\",\"commit\":\"{}\",\"machine\":\"{}\",\"go\":\"\",\"rust\":\"{}\",\"params\":{{\
         \"language\":\"rust\",\"case\":\"{name}\",\"round\":{round},\"cores\":{cores},\"runs\":{runs},\
         \"history_kb\":{history},\"wait_ms\":{wait},\"window_s\":{window},\"input_sha256\":\"{hash}\",\
         \"stream_events\":{events},\"body_bytes\":{body},\"memory\":\"system allocator\"}},\
         \"metrics\":{metrics}}}",
        flag("-commit", "unknown"),
        flag("-machine", "unknown"),
        env!("CARGO_PKG_RUST_VERSION"),
    );
    Ok(())
}
