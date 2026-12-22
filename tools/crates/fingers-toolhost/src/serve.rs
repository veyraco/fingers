//! The loop that reads requests and writes answers.
//!
//! It runs one call at a time and keeps no results, which is enough while every call answers at once with
//! "not implemented". Calls side by side, a working `cancel` and stored results by id come with job FX-23.

use std::io::{self, BufRead, Read, Write};

use fingers_tools::protocol::{CallId, MAX_REQUEST_BYTES, MAX_UPDATE_BYTES, Request, Response};
use fingers_tools::{CancelToken, PathPolicy, Sink, ToolOutput, ToolRequest, run};

/// Serves requests until `close` or the end of the input.
///
/// Invariants:
///
/// - Every `exec` gets exactly one result under its id. A line that is no request gets exactly one fault.
/// - No input ends the loop early or stops the process, and no line makes it hold more than
///   [`MAX_REQUEST_BYTES`] and one line feed.
/// - An answer is flushed before the next request is read.
///
/// # Errors
///
/// Returns the first error of the two streams. There is nobody left to answer then.
pub(crate) fn serve(
    input: &mut impl BufRead,
    output: &mut impl Write,
    policy: &PathPolicy,
) -> io::Result<()> {
    let mut answers = Answers {
        output,
        line: Vec::new(),
    };
    let mut line = Vec::new();
    loop {
        let request = match read_line(input, &mut line)? {
            Line::Complete => Request::from_line(&line).map_err(|error| error.to_string()),
            Line::TooLong => Err(format!("a request has at most {MAX_REQUEST_BYTES} bytes")),
            Line::CutOff => Err("the input ended inside a request".to_owned()),
            Line::End => return Ok(()),
        };
        match request {
            Ok(Request::Exec(call)) => execute(&call, policy, &mut answers)?,
            // Calls run one after the other, so no call can be running here.
            Ok(Request::Cancel { .. }) => {}
            Ok(Request::Close) => return Ok(()),
            Err(reason) => answers.send(&Response::fault(reason))?,
        }
    }
}

/// The answer of a call whose working folder is relative. The folder of the host's process never completes it.
const RELATIVE_CWD: &str = "cwd is not an absolute path";

/// Runs one call and sends its updates and its result. A call with a relative working folder does not run.
fn execute(call: &ToolRequest, policy: &PathPolicy, answers: &mut Answers<'_, impl Write>) -> io::Result<()> {
    let mut updates = Updates {
        id: &call.id,
        answers,
        failed: None,
    };
    let output = if call.cwd.is_absolute() {
        run(call, policy, &CancelToken::new(), &mut updates)
    } else {
        ToolOutput::error(RELATIVE_CWD)
    };
    if let Some(error) = updates.failed {
        return Err(error);
    }
    answers.send(&Response::Result {
        id: Some(call.id.clone()),
        output,
    })
}

/// The outgoing stream with the buffer of the line that is being written.
struct Answers<'a, W> {
    output: &'a mut W,
    line: Vec<u8>,
}

impl<W: Write> Answers<'_, W> {
    /// Writes one message as one line and flushes it.
    fn send(&mut self, response: &Response) -> io::Result<()> {
        self.line.clear();
        response.write_line(&mut self.line)?;
        self.output.write_all(&self.line)?;
        self.output.flush()
    }
}

/// Sends the output of a running call as updates. After a failed write it stays silent and keeps the error.
struct Updates<'a, 'b, W> {
    id: &'a CallId,
    answers: &'a mut Answers<'b, W>,
    failed: Option<io::Error>,
}

impl<W: Write> Sink for Updates<'_, '_, W> {
    fn update(&mut self, chunk: &[u8]) {
        for part in chunk.chunks(MAX_UPDATE_BYTES) {
            if self.failed.is_some() {
                return;
            }
            let update = Response::Update {
                id: self.id.clone(),
                chunk: part.to_vec(),
            };
            self.failed = self.answers.send(&update).err();
        }
    }
}

/// What [`read_line`] found.
#[derive(Debug, PartialEq, Eq)]
enum Line {
    /// A line, now in the buffer without its line feed.
    Complete,
    /// A line over [`MAX_REQUEST_BYTES`]. It was skipped.
    TooLong,
    /// Bytes after the last line feed. They may be half a request, so they are never run.
    CutOff,
    /// Nothing is left.
    End,
}

/// Reads the next line into `line` and never stores more of it than the limit.
fn read_line(input: &mut impl BufRead, line: &mut Vec<u8>) -> io::Result<Line> {
    line.clear();
    let limit = MAX_REQUEST_BYTES + 1;
    let read = Read::take(&mut *input, limit as u64).read_until(b'\n', line)?;
    if line.last() == Some(&b'\n') {
        line.pop();
        return Ok(Line::Complete);
    }
    if read == limit {
        input.skip_until(b'\n')?;
        return Ok(Line::TooLong);
    }
    Ok(if read == 0 { Line::End } else { Line::CutOff })
}

#[cfg(test)]
mod tests {
    use fingers_tools::args::TOOL_NAMES;
    use fingers_tools::{NOT_IMPLEMENTED, Status};
    use proptest::prelude::*;

    use super::*;

    /// Serves `input` and returns the answers as pairs of id and text. A fault has the empty id.
    fn answers(input: &str) -> Vec<(String, String)> {
        served(input.as_bytes())
            .into_iter()
            .map(|answer| match answer {
                Response::Result { id, output } => {
                    assert_eq!(output.status, Status::Error);
                    (id.map(String::from).unwrap_or_default(), output.text)
                }
                Response::Update { .. } => panic!("no tool sends updates yet"),
            })
            .collect()
    }

    fn served(mut input: &[u8]) -> Vec<Response> {
        let policy = PathPolicy::new("/workspace", Vec::new()).unwrap();
        let mut output = Vec::new();
        serve(&mut input, &mut output, &policy).unwrap();
        messages(&output)
    }

    fn messages(output: &[u8]) -> Vec<Response> {
        assert!(output.is_empty() || output.ends_with(b"\n"));
        let text = std::str::from_utf8(output).unwrap();
        text.lines()
            .map(|line| serde_json::from_str(line).unwrap())
            .collect()
    }

    fn exec(id: &str, tool: &str) -> String {
        let limits = r#"{"maxBytes":51200,"maxLines":2000,"timeoutMs":120000,"maxImageBytes":3750000}"#;
        format!(
            r#"{{"v":1,"op":"exec","id":"{id}","tool":"{tool}","args":{{}},"cwd":"/workspace","limits":{limits}}}"#
        )
    }

    fn not_implemented(id: &str) -> (String, String) {
        (id.to_owned(), NOT_IMPLEMENTED.to_owned())
    }

    #[test]
    fn every_tool_answers_that_it_is_not_implemented() {
        let input: String = TOOL_NAMES.iter().map(|tool| exec(tool, tool) + "\n").collect();
        assert_eq!(answers(&input), TOOL_NAMES.map(not_implemented));
    }

    #[test]
    fn a_relative_folder_is_an_error_under_the_id_of_the_call_and_no_fault() {
        let relative = |id, folder| exec(id, "ls").replace("/workspace", folder);
        let input = format!(
            "{}\n{}\n{}\n",
            relative("a", "src"),
            relative("b", ""),
            exec("c", "ls")
        );
        let refused = |id: &str| (id.to_owned(), RELATIVE_CWD.to_owned());
        assert_eq!(
            answers(&input),
            [refused("a"), refused("b"), not_implemented("c")]
        );
    }

    #[test]
    fn close_ends_the_host_and_a_cancel_of_an_unknown_call_has_no_answer() {
        let cancel = r#"{"v":1,"op":"cancel","id":"b"}"#;
        let close = r#"{"v":1,"op":"close"}"#;
        let input = format!("{cancel}\n{}\n{close}\n{}\n", exec("a", "ls"), exec("b", "ls"));
        assert_eq!(answers(&input), [not_implemented("a")]);
        assert!(answers("").is_empty());
    }

    #[test]
    fn a_broken_request_is_a_fault_without_its_id_and_the_next_one_is_served() {
        let newer = exec("a", "ls").replace(r#""v":1"#, r#""v":2"#);
        let input = format!("{newer}\n\n{}\n", exec("b", "ls"));
        let found = answers(&input);
        assert_eq!(found.len(), 3);
        assert_eq!(found[0].0, "");
        assert!(
            found[0].1.starts_with("protocol fault: version 2"),
            "{}",
            found[0].1
        );
        assert_eq!(found[1].0, "");
        assert_eq!(found[2], not_implemented("b"));
    }

    #[test]
    fn a_request_without_its_line_feed_is_never_run() {
        let fault = (
            String::new(),
            "protocol fault: the input ended inside a request".to_owned(),
        );
        assert_eq!(answers(&exec("a", "bash")), [fault]);
    }

    #[test]
    fn a_line_over_the_limit_is_skipped_and_one_at_the_limit_is_served() {
        let mut at_limit = exec("a", "ls");
        at_limit.push_str(&" ".repeat(MAX_REQUEST_BYTES - at_limit.len()));
        let input = format!("{at_limit}\n{at_limit} \n{}\n", exec("b", "ls"));
        let too_long = (
            String::new(),
            "protocol fault: a request has at most 4194304 bytes".to_owned(),
        );
        assert_eq!(
            answers(&input),
            [not_implemented("a"), too_long, not_implemented("b")]
        );
    }

    #[test]
    fn a_fault_stays_short_when_the_request_was_long() {
        // Every character has two bytes, and the limit of the reason falls inside one.
        let name = "\u{e9}".repeat(512 * 1024);
        let input = format!(r#"{{"v":1,"op":"close","{name}":1}}"#) + "\n";
        let policy = PathPolicy::new("/workspace", Vec::new()).unwrap();
        let mut output = Vec::new();
        serve(&mut input.as_bytes(), &mut output, &policy).unwrap();
        assert!(output.len() <= 1024, "{} bytes", output.len());
        let found = answers(&input);
        assert_eq!(found.len(), 1);
        assert_eq!(found[0].0, "");
        assert!(found[0].1.starts_with("protocol fault: unknown field `\u{e9}"));
    }

    /// Takes a number of writes and then fails, like a pipe whose reader is gone.
    struct Pipe {
        left: usize,
        calls: usize,
    }

    impl Write for Pipe {
        fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
            self.calls += 1;
            self.left = self.left.checked_sub(1).ok_or(io::ErrorKind::BrokenPipe)?;
            Ok(bytes.len())
        }

        fn flush(&mut self) -> io::Result<()> {
            Ok(())
        }
    }

    #[test]
    fn after_a_failed_write_no_more_updates_are_sent() {
        let id = CallId::try_from("a".to_owned()).unwrap();
        let mut pipe = Pipe { left: 1, calls: 0 };
        let mut answers = Answers {
            output: &mut pipe,
            line: Vec::new(),
        };
        let mut updates = Updates {
            id: &id,
            answers: &mut answers,
            failed: None,
        };
        for _ in 0..4 {
            updates.update(b"x");
        }
        assert_eq!(updates.failed.unwrap().kind(), io::ErrorKind::BrokenPipe);
        assert_eq!(pipe.calls, 2);
    }

    proptest! {
        #[test]
        fn any_line_that_is_no_request_gets_one_fault(input in any::<Vec<u8>>(), breaks in any::<Vec<u8>>()) {
            // Random bytes hold few line feeds, so some are put between two random parts.
            let input = [input, vec![b'\n'; breaks.len() % 4], breaks].concat();
            let lines = input.split_inclusive(|&byte| byte == b'\n').count();
            let found = served(&input);
            prop_assert_eq!(found.len(), lines);
            for answer in found {
                let is_fault = matches!(answer, Response::Result { id: None, .. });
                prop_assert!(is_fault);
            }
        }

        #[test]
        fn updates_carry_every_byte_in_order(chunk in any::<Vec<u8>>(), repeat in 0_usize..2_000) {
            let chunk = chunk.repeat(repeat);
            let id = CallId::try_from("a".to_owned()).unwrap();
            let mut output = Vec::new();
            let mut answers = Answers { output: &mut output, line: Vec::new() };
            Updates { id: &id, answers: &mut answers, failed: None }.update(&chunk);
            let mut received = Vec::new();
            for message in messages(&output) {
                let Response::Update { chunk, .. } = message else { panic!("not an update") };
                prop_assert!((1..=MAX_UPDATE_BYTES).contains(&chunk.len()));
                received.extend(chunk);
            }
            prop_assert_eq!(received, chunk);
        }
    }
}
