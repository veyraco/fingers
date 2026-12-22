//! The host of the tools: reads requests, runs calls side by side and answers each one when it is done.

use std::collections::VecDeque;
use std::io::{self, BufRead, Read, Write};
use std::panic::{AssertUnwindSafe, catch_unwind};
use std::sync::{Condvar, Mutex, MutexGuard, PoisonError};
use std::thread::{Builder, Scope, ScopedJoinHandle, scope};

use fingers_tools::protocol::{CallId, MAX_REQUEST_BYTES, Request, Response};
use fingers_tools::{CancelToken, Sink, ToolOutput, ToolRequest};

use crate::ledger::{Admission, Ledger};
use crate::outbox::{AnswerLine, Outbox, line_of};

/// How many calls run at once. The protocol promises at least 10.
const MAX_RUNNING: usize = 16;

/// How many calls wait for their turn, and how many bytes of arguments they have together.
const MAX_WAITING: usize = 256;
const MAX_WAITING_BYTES: usize = 64 * 1024 * 1024;

/// The answer for a finished call whose result is not kept any more.
const RESULT_DROPPED: &str = include_str!("../../../../conformance/texts/engine/tool_result_dropped.txt");

/// The answer when too many calls wait. The call did not run and may be sent again.
const TOO_MANY_CALLS: &str = include_str!("../../../../conformance/texts/engine/tool_calls_waiting.txt");

/// What runs a call. The host does not know the tools, so its tests can bring their own.
pub(crate) type Tools<'a> = dyn Fn(&ToolRequest, &CancelToken, &mut dyn Sink) -> ToolOutput + Sync + 'a;

/// Serves requests until `close` or the end of the input.
///
/// Invariants:
///
/// - Every `exec` line gets exactly one result under its id, and a call runs at most once, see [`Ledger`]. A line that
///   is no request, or that uses the id of another call, gets exactly one fault.
/// - No input ends the loop early or stops the process, and no line makes it hold more than [`MAX_REQUEST_BYTES`] and
///   one line feed. A tool that panics fails its own call only.
/// - The loop never waits for a tool, so it sees a `cancel` at any time. A call that still waits for its turn is
///   answered at once.
/// - When this function returns, no call runs and every answer is written.
///
/// # Errors
///
/// Returns the first error of the two streams. There is nobody left to answer then. After a failed write the open calls
/// are stopped, and the function returns with the next line or the end of the input.
pub(crate) fn serve(
    input: &mut impl BufRead,
    output: &mut (impl Write + Send),
    tools: &Tools<'_>,
) -> io::Result<()> {
    let host = Host {
        tools,
        ledger: Mutex::default(),
        queue: Mutex::default(),
        queue_changed: Condvar::new(),
        outbox: Outbox::default(),
    };
    scope(|scope| {
        let host = &host;
        let writer = start(scope, move || {
            let written = host.outbox.write_to(output);
            if written.is_err() {
                host.ledger().cancel_all();
            }
            written
        })?;
        let workers: io::Result<Vec<_>> = (0..MAX_RUNNING)
            .map(|_| start(scope, move || host.work()))
            .collect();
        let read = workers.and_then(|workers| {
            let read = host.read(input);
            host.stop();
            // A worker catches the panics of its tools, so there is nothing to learn from its end.
            workers.into_iter().for_each(|worker| drop(worker.join()));
            read
        });
        // Also when not all workers started: the others must not wait for ever.
        host.stop();
        host.outbox.close();
        let written = writer
            .join()
            .unwrap_or_else(|_| Err(io::Error::other("the writer of the answers failed")));
        written.and(read)
    })
}

fn start<'scope, T: Send + 'scope>(
    scope: &'scope Scope<'scope, '_>,
    work: impl FnOnce() -> T + Send + 'scope,
) -> io::Result<ScopedJoinHandle<'scope, T>> {
    Builder::new().spawn_scoped(scope, work)
}

/// A call that has to run.
struct Task {
    request: ToolRequest,
    cancel: CancelToken,
}

/// The calls that wait for a worker, the oldest first.
#[derive(Default)]
struct Queue {
    tasks: VecDeque<Task>,
    bytes: usize,
    is_closed: bool,
}

impl Queue {
    fn take(&mut self, index: usize) -> Option<Task> {
        let task = self.tasks.remove(index)?;
        self.bytes -= task.request.args.text().len();
        Some(task)
    }
}

struct Host<'a> {
    tools: &'a Tools<'a>,
    ledger: Mutex<Ledger>,
    queue: Mutex<Queue>,
    queue_changed: Condvar,
    outbox: Outbox,
}

impl Host<'_> {
    /// Reads requests to their end.
    fn read(&self, input: &mut impl BufRead) -> io::Result<()> {
        let mut line = Vec::new();
        while !self.outbox.is_broken() {
            let request = match read_line(input, &mut line)? {
                Line::Complete => Request::from_line(&line).map_err(|error| error.to_string()),
                Line::TooLong => Err(format!("a request has at most {MAX_REQUEST_BYTES} bytes")),
                Line::CutOff => Err("the input ended inside a request".to_owned()),
                Line::End => return Ok(()),
            };
            match request {
                Ok(Request::Exec(request)) => self.exec(request),
                Ok(Request::Cancel { id }) => self.cancel(&id),
                Ok(Request::Close) => return Ok(()),
                Err(reason) => self.outbox.result(line_of(&Response::fault(reason))),
            }
        }
        Ok(())
    }

    fn exec(&self, request: ToolRequest) {
        // The guard must not live on: running a call and sending its answer both take time.
        let admission = self.ledger().admit(&request);
        match admission {
            Admission::New(cancel) => {
                if let Some(Task { request, .. }) = self.wait_for_turn(Task { request, cancel }) {
                    self.ledger().forget(&request.id);
                    self.outbox
                        .result(answer(&request.id, ToolOutput::error(TOO_MANY_CALLS)));
                }
            }
            Admission::Joined => {}
            Admission::Stored(line) => self.outbox.result(line),
            Admission::Dropped => {
                self.outbox
                    .result(answer(&request.id, ToolOutput::error(RESULT_DROPPED)));
            }
            Admission::Conflict => {
                let reason = format!("the id {} belongs to another call", request.id);
                self.outbox.result(line_of(&Response::fault(reason)));
            }
        }
    }

    /// Hands a call to the workers. A call that finds no room comes back.
    fn wait_for_turn(&self, task: Task) -> Option<Task> {
        let mut queue = self.queue();
        let bytes = queue.bytes + task.request.args.text().len();
        if queue.tasks.len() >= MAX_WAITING || bytes > MAX_WAITING_BYTES {
            return Some(task);
        }
        queue.bytes = bytes;
        queue.tasks.push_back(task);
        self.queue_changed.notify_one();
        None
    }

    fn cancel(&self, id: &CallId) {
        self.ledger().cancel(id);
        let waiting = {
            let mut queue = self.queue();
            let index = queue.tasks.iter().position(|task| task.request.id == *id);
            index.and_then(|index| queue.take(index))
        };
        // No worker may be free for a long time. A cancelled tool does nothing but say so.
        if let Some(task) = waiting {
            self.run(&task);
        }
    }

    /// Stops the open calls and lets the workers end after the last one.
    fn stop(&self) {
        self.ledger().cancel_all();
        self.queue().is_closed = true;
        self.queue_changed.notify_all();
    }

    /// Runs one call after the other.
    fn work(&self) {
        while let Some(task) = self.next() {
            self.run(&task);
        }
    }

    fn next(&self) -> Option<Task> {
        let mut queue = self.queue();
        loop {
            if let Some(task) = queue.take(0) {
                return Some(task);
            }
            if queue.is_closed {
                return None;
            }
            queue = self
                .queue_changed
                .wait(queue)
                .unwrap_or_else(PoisonError::into_inner);
        }
    }

    /// Runs a call and answers every line that asked for it.
    fn run(&self, Task { request, cancel }: &Task) {
        let mut updates = Updates {
            id: &request.id,
            outbox: &self.outbox,
        };
        // A tool shares nothing with other calls that it could leave half changed.
        let output = catch_unwind(AssertUnwindSafe(|| (self.tools)(request, cancel, &mut updates)))
            .unwrap_or_else(|_| ToolOutput::error(failed(&request.tool)));
        let line = answer(&request.id, output);
        let askers = self.ledger().finish(&request.id, line.clone());
        (0..askers).for_each(|_| self.outbox.result(line.clone()));
    }

    fn ledger(&self) -> MutexGuard<'_, Ledger> {
        self.ledger.lock().unwrap_or_else(PoisonError::into_inner)
    }

    fn queue(&self) -> MutexGuard<'_, Queue> {
        self.queue.lock().unwrap_or_else(PoisonError::into_inner)
    }
}

/// The answer of a tool that panicked. The model reads the same words when a call fails in the engine (DV-15).
fn failed(tool: &str) -> String {
    include_str!("../../../../conformance/texts/engine/tool_internal_error.txt").replace("{{name}}", tool)
}

fn answer(id: &CallId, output: ToolOutput) -> AnswerLine {
    line_of(&Response::Result {
        id: Some(id.clone()),
        output,
    })
}

/// Sends the output of a running call as updates.
struct Updates<'a> {
    id: &'a CallId,
    outbox: &'a Outbox,
}

impl Sink for Updates<'_> {
    fn update(&mut self, chunk: &[u8]) {
        self.outbox.update(self.id, chunk);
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
pub(crate) mod tests {
    use std::io::{BufReader, PipeReader, PipeWriter, pipe};
    use std::sync::atomic::{AtomicUsize, Ordering};
    use std::sync::{Arc, Barrier};
    use std::thread::{self, JoinHandle};
    use std::time::{Duration, Instant};

    use fingers_tools::Status;
    use proptest::prelude::*;

    use super::*;

    fn exec(id: &str, tool: &str) -> String {
        let limits = r#"{"maxBytes":51200,"maxLines":2000,"timeoutMs":120000,"maxImageBytes":3750000}"#;
        format!(
            r#"{{"v":1,"op":"exec","id":"{id}","tool":"{tool}","args":{{}},"cwd":"/workspace","limits":{limits}}}"#
        )
    }

    fn cancel(id: &str) -> String {
        format!(r#"{{"v":1,"op":"cancel","id":"{id}"}}"#)
    }

    const CLOSE: &str = r#"{"v":1,"op":"close"}"#;

    /// The request of [`exec`] with the tool `ls`.
    pub(crate) fn request(id: &str) -> ToolRequest {
        match Request::from_line(exec(id, "ls").as_bytes()).unwrap() {
            Request::Exec(request) => request,
            other => panic!("not a call: {other:?}"),
        }
    }

    /// Stands in for the tools. The name of the tool says what it does.
    #[derive(Default)]
    struct Fake {
        runs: AtomicUsize,
    }

    impl Fake {
        fn run(&self, request: &ToolRequest, cancel: &CancelToken, sink: &mut dyn Sink) -> ToolOutput {
            let run = self.runs.fetch_add(1, Ordering::SeqCst);
            match request.tool.as_str() {
                // Tells the runs apart.
                "ls" => ToolOutput::ok(format!("run {run}")),
                "bash" => {
                    sink.update(b"started");
                    while !cancel.is_cancelled() {
                        thread::sleep(Duration::from_millis(1));
                    }
                    ToolOutput::error("stopped")
                }
                "write" => panic!("a defect"),
                other => ToolOutput::error(other),
            }
        }
    }

    /// Serves an input that is known as a whole. The calls may end in any order.
    fn served(mut input: &[u8]) -> Vec<Response> {
        let fake = Fake::default();
        let mut output = Vec::new();
        serve(&mut input, &mut output, &|request, cancel, sink| {
            fake.run(request, cancel, sink)
        })
        .unwrap();
        assert!(output.is_empty() || output.ends_with(b"\n"));
        let lines = output.split_inclusive(|&byte| byte == b'\n');
        lines.map(|line| serde_json::from_slice(line).unwrap()).collect()
    }

    /// The results of an input as pairs of id and text, sorted. A fault has the empty id.
    fn answers(input: &str) -> Vec<(String, String)> {
        let mut answers: Vec<_> = served(input.as_bytes()).into_iter().filter_map(result).collect();
        answers.sort();
        answers
    }

    fn result(answer: Response) -> Option<(String, String)> {
        match answer {
            Response::Result { id, output } => Some((id.map(String::from).unwrap_or_default(), output.text)),
            Response::Update { .. } => None,
        }
    }

    /// A host with a client that speaks to it step by step.
    struct Session {
        requests: Option<PipeWriter>,
        answers: BufReader<PipeReader>,
        fake: Arc<Fake>,
        host: JoinHandle<io::Result<()>>,
    }

    impl Session {
        fn start() -> Self {
            let (input, requests) = pipe().unwrap();
            let (answers, mut output) = pipe().unwrap();
            let fake = Arc::new(Fake::default());
            let tools = fake.clone();
            let host = thread::spawn(move || {
                serve(
                    &mut BufReader::new(input),
                    &mut output,
                    &|request, cancel, sink| tools.run(request, cancel, sink),
                )
            });
            Self {
                requests: Some(requests),
                answers: BufReader::new(answers),
                fake,
                host,
            }
        }

        fn send(&mut self, line: &str) {
            let requests = self.requests.as_mut().unwrap();
            requests.write_all(format!("{line}\n").as_bytes()).unwrap();
        }

        fn next(&mut self) -> Option<Response> {
            let mut line = String::new();
            self.answers.read_line(&mut line).unwrap();
            (!line.is_empty()).then(|| serde_json::from_str(&line).unwrap())
        }

        fn next_result(&mut self) -> (String, String) {
            loop {
                if let Some(result) = result(self.next().unwrap()) {
                    return result;
                }
            }
        }

        /// Starts a call that runs until it is stopped.
        fn start_long_call(&mut self, id: &str) {
            self.send(&exec(id, "bash"));
            assert!(matches!(self.next(), Some(Response::Update { id: of, .. }) if of.as_str() == id));
        }

        /// Reads the rest and waits for the host.
        fn end(mut self) -> Vec<(String, String)> {
            let mut rest: Vec<_> = std::iter::from_fn(|| self.next()).filter_map(result).collect();
            rest.sort();
            self.host.join().unwrap().unwrap();
            rest
        }
    }

    fn pair(id: &str, text: &str) -> (String, String) {
        (id.to_owned(), text.to_owned())
    }

    #[test]
    fn the_same_call_runs_once_and_every_line_gets_the_result() {
        let mut session = Session::start();
        session.send(&exec("a", "ls"));
        assert_eq!(session.next_result(), pair("a", "run 0"));
        // Finished: the stored result, also when only the limits changed.
        session.send(&exec("a", "ls").replace("51200", "100"));
        assert_eq!(session.next_result(), pair("a", "run 0"));

        // Still running: both lines are answered at its end.
        session.start_long_call("b");
        session.send(&exec("b", "bash"));
        session.send(&exec("c", "ls"));
        assert_eq!(session.next_result(), pair("c", "run 2"));
        session.send(&cancel("b"));
        assert_eq!(session.next_result(), pair("b", "stopped"));
        assert_eq!(session.next_result(), pair("b", "stopped"));
        assert_eq!(session.fake.runs.load(Ordering::SeqCst), 3);
        session.send(CLOSE);
        assert!(session.end().is_empty());
    }

    #[test]
    fn another_call_under_a_known_id_is_a_fault_and_leaves_the_first_alone() {
        let mut session = Session::start();
        session.start_long_call("a");
        session.send(&exec("a", "ls"));
        let fault = pair("", "protocol fault: the id a belongs to another call");
        assert_eq!(session.next_result(), fault);
        session.send(&cancel("a"));
        assert_eq!(session.next_result(), pair("a", "stopped"));
        session.send(CLOSE);
        assert!(session.end().is_empty());
    }

    #[test]
    fn ten_calls_run_side_by_side() {
        // Every call waits until all ten have started.
        let together = Barrier::new(10);
        let input: String = (0..10).map(|n| exec(&format!("c{n}"), "ls") + "\n").collect();
        let mut output = Vec::new();
        serve(&mut input.as_bytes(), &mut output, &|_, _, _| {
            together.wait();
            ToolOutput::ok("met")
        })
        .unwrap();
        assert_eq!(output.iter().filter(|&&byte| byte == b'\n').count(), 10);
    }

    #[test]
    fn a_cancelled_call_is_answered_soon_also_when_it_still_waits() {
        let mut session = Session::start();
        for n in 0..MAX_RUNNING {
            session.start_long_call(&format!("busy-{n}"));
        }
        session.send(&exec("waiting", "bash"));
        let asked = Instant::now();
        session.send(&cancel("waiting"));
        assert_eq!(session.next_result(), pair("waiting", "stopped"));
        session.send(&cancel("busy-3"));
        assert_eq!(session.next_result(), pair("busy-3", "stopped"));
        assert!(asked.elapsed() < Duration::from_secs(2));
        // The end of the input stops the others and answers them.
        session.requests = None;
        assert_eq!(session.end().len(), MAX_RUNNING - 1);
    }

    #[test]
    fn a_cancel_is_not_remembered_for_a_later_call() {
        let input = format!("{}\n{}\n", cancel("a"), exec("b", "ls"));
        assert_eq!(answers(&input), [pair("b", "run 0")]);
        let mut session = Session::start();
        session.send(&cancel("a"));
        session.send(&exec("a", "ls"));
        assert_eq!(session.next_result(), pair("a", "run 0"));
        session.send(&cancel("a"));
        session.send(&exec("a", "ls"));
        assert_eq!(session.next_result(), pair("a", "run 0"));
        session.send(CLOSE);
        assert!(session.end().is_empty());
    }

    #[test]
    fn close_stops_and_answers_the_open_calls_and_reads_nothing_more() {
        let mut session = Session::start();
        session.start_long_call("a");
        session.start_long_call("b");
        session.send(CLOSE);
        assert_eq!(session.end(), [pair("a", "stopped"), pair("b", "stopped")]);

        let input = format!("{CLOSE}\n{}\n", exec("a", "ls"));
        assert!(answers(&input).is_empty());
        assert!(answers("").is_empty());
    }

    #[test]
    fn a_call_without_room_is_refused_and_may_come_again() {
        let mut session = Session::start();
        for n in 0..MAX_RUNNING {
            session.start_long_call(&format!("busy-{n}"));
        }
        for n in 0..MAX_WAITING {
            session.send(&exec(&format!("waiting-{n}"), "ls"));
        }
        session.send(&exec("last", "ls"));
        let refused = "Too many tool calls are waiting. The call was not run.";
        assert_eq!(session.next_result(), pair("last", refused));
        session.send(&cancel("busy-0"));
        for _ in 0..=MAX_WAITING {
            session.next_result();
        }
        session.send(&exec("last", "ls"));
        let (id, text) = session.next_result();
        assert!(id == "last" && text.starts_with("run "), "{id}: {text}");
        session.send(CLOSE);
        assert_eq!(session.end().len(), MAX_RUNNING - 1);
    }

    #[test]
    fn a_call_whose_result_was_dropped_is_answered_and_does_not_run_again() {
        let mut session = Session::start();
        // The host keeps 256 results, and the oldest one goes first.
        for n in 0..257 {
            session.send(&exec(&format!("c{n}"), "ls"));
            session.next_result();
        }
        session.send(&exec("c0", "ls"));
        let dropped = "The result of this call is no longer available. The call was not run again.";
        assert_eq!(session.next_result(), pair("c0", dropped));
        session.send(&exec("c1", "ls"));
        assert_eq!(session.next_result(), pair("c1", "run 1"));
        assert_eq!(session.fake.runs.load(Ordering::SeqCst), 257);
        session.send(CLOSE);
        assert!(session.end().is_empty());
    }

    #[test]
    fn a_tool_that_panics_fails_its_own_call_only() {
        let input = format!("{}\n{}\n", exec("a", "write"), exec("b", "read"));
        let failed = pair("a", "Tool write failed: internal error.");
        assert_eq!(answers(&input), [failed, pair("b", "read")]);
    }

    #[test]
    fn updates_come_before_the_result() {
        let messages = served(format!("{}\n", exec("a", "bash")).as_bytes());
        // The end of the input may stop the call before it says anything, but nothing follows its result.
        let (last, updates) = messages.split_last().unwrap();
        assert!(matches!(last, Response::Result { output, .. } if output.status == Status::Error));
        assert!(updates.iter().all(|one| matches!(one, Response::Update { .. })));
    }

    /// A client that is gone.
    struct Broken;

    impl Write for Broken {
        fn write(&mut self, _: &[u8]) -> io::Result<usize> {
            Err(io::ErrorKind::BrokenPipe.into())
        }

        fn flush(&mut self) -> io::Result<()> {
            Ok(())
        }
    }

    #[test]
    fn a_client_that_is_gone_stops_the_calls_and_ends_the_host() {
        let input = format!("{}\n{}\n", exec("a", "bash"), exec("b", "bash"));
        let fake = Fake::default();
        let ended = serve(&mut input.as_bytes(), &mut Broken, &|request, cancel, sink| {
            fake.run(request, cancel, sink)
        });
        assert_eq!(ended.unwrap_err().kind(), io::ErrorKind::BrokenPipe);
    }

    #[test]
    fn a_broken_request_is_a_fault_without_its_id_and_the_next_one_is_served() {
        let newer = exec("a", "ls").replace(r#""v":1"#, r#""v":2"#);
        let input = format!("{newer}\n\n{}\n", exec("b", "ls"));
        let found = answers(&input);
        assert_eq!(found.len(), 3);
        assert_eq!(found[2], pair("b", "run 0"));
        let faults = &found[..2];
        assert!(faults.iter().all(|(id, _)| id.is_empty()));
        assert!(
            faults
                .iter()
                .any(|(_, text)| text.starts_with("protocol fault: version 2"))
        );
    }

    #[test]
    fn a_request_without_its_line_feed_is_never_run() {
        let fault = pair("", "protocol fault: the input ended inside a request");
        assert_eq!(answers(&exec("a", "bash")), [fault]);
    }

    #[test]
    fn a_line_over_the_limit_is_skipped_and_one_at_the_limit_is_served() {
        let mut at_limit = exec("a", "read");
        at_limit.push_str(&" ".repeat(MAX_REQUEST_BYTES - at_limit.len()));
        let input = format!("{at_limit}\n{at_limit} \n{}\n", exec("b", "read"));
        let too_long = pair("", "protocol fault: a request has at most 4194304 bytes");
        assert_eq!(answers(&input), [too_long, pair("a", "read"), pair("b", "read")]);
    }

    #[test]
    fn a_fault_stays_short_when_the_request_was_long() {
        // Every character has two bytes, and the limit of the reason falls inside one.
        let name = "\u{e9}".repeat(512 * 1024);
        let input = format!(r#"{{"v":1,"op":"close","{name}":1}}"#) + "\n";
        let mut output = Vec::new();
        serve(&mut input.as_bytes(), &mut output, &|_, _, _| ToolOutput::ok("")).unwrap();
        assert!(output.len() <= 1024, "{} bytes", output.len());
        let found = answers(&input);
        assert_eq!(found.len(), 1);
        assert_eq!(found[0].0, "");
        assert!(found[0].1.starts_with("protocol fault: unknown field `\u{e9}"));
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
    }
}
