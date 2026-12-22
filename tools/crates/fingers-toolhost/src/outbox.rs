//! The way of the answers to the client: one queue, and one thread that writes it.

use std::collections::VecDeque;
use std::io::{self, Write};
use std::sync::{Arc, Condvar, Mutex, MutexGuard, PoisonError};

use fingers_tools::protocol::{CallId, MAX_UPDATE_BYTES, Response};

/// How many bytes of updates wait for a slow client. What comes on top is left out.
const MAX_WAITING_UPDATES: usize = 1024 * 1024;

/// How many bytes of results wait for a slow client. The next one waits with its call.
const MAX_WAITING_RESULTS: usize = 64 * 1024 * 1024;

/// One line of the protocol with its line feed. Whoever keeps it shares the bytes.
pub(crate) type AnswerLine = Arc<[u8]>;

/// Writes a message as a line.
pub(crate) fn line_of(response: &Response) -> AnswerLine {
    let mut line = Vec::new();
    // Plain texts and numbers are always valid JSON, and memory takes every write.
    let _ = response.write_line(&mut line);
    line.into()
}

/// Takes the messages of all calls and puts them into one stream.
///
/// Invariants:
///
/// - Messages leave in the order they came. A call that sends its updates before its result has them in that order on
///   the stream.
/// - Every line is written whole and flushed.
/// - A result is never left out while the stream works. An update may be.
/// - The memory for messages that wait is limited, however slowly the client reads.
#[derive(Default)]
pub(crate) struct Outbox {
    waiting: Mutex<Waiting>,
    changed: Condvar,
}

#[derive(Default)]
struct Waiting {
    lines: VecDeque<Message>,
    update_bytes: usize,
    result_bytes: usize,
    is_closed: bool,
    /// The stream failed. Nobody reads the rest.
    is_broken: bool,
}

enum Message {
    Update(AnswerLine),
    Result(AnswerLine),
}

impl Outbox {
    /// Sends a piece of the output of a running call, in parts that the protocol allows. It never waits.
    pub(crate) fn update(&self, id: &CallId, chunk: &[u8]) {
        for part in chunk.chunks(MAX_UPDATE_BYTES) {
            // Without room the line is not even made. No more than one piece of each call goes over the limit.
            if self.waiting().update_bytes >= MAX_WAITING_UPDATES {
                return;
            }
            let line = line_of(&Response::Update {
                id: id.clone(),
                chunk: part.to_vec(),
            });
            let mut waiting = self.waiting();
            if waiting.is_broken {
                return;
            }
            waiting.update_bytes += line.len();
            waiting.lines.push_back(Message::Update(line));
            self.changed.notify_all();
        }
    }

    /// Sends a result or a fault. It waits while too many are on their way.
    pub(crate) fn result(&self, line: AnswerLine) {
        let mut waiting = self.waiting();
        while waiting.result_bytes >= MAX_WAITING_RESULTS && !waiting.is_broken {
            waiting = self.wait(waiting);
        }
        if !waiting.is_broken {
            waiting.result_bytes += line.len();
            waiting.lines.push_back(Message::Result(line));
            self.changed.notify_all();
        }
    }

    /// Ends [`write_to`](Self::write_to) after the last message.
    pub(crate) fn close(&self) {
        self.waiting().is_closed = true;
        self.changed.notify_all();
    }

    /// Reports whether the stream failed.
    pub(crate) fn is_broken(&self) -> bool {
        self.waiting().is_broken
    }

    /// Writes the messages as they come, until the outbox is closed and empty.
    ///
    /// # Errors
    ///
    /// Returns the first error of the stream. After it every message is dropped.
    pub(crate) fn write_to(&self, output: &mut impl Write) -> io::Result<()> {
        while let Some(line) = self.next() {
            if let Err(error) = output.write_all(&line).and_then(|()| output.flush()) {
                let mut waiting = self.waiting();
                *waiting = Waiting {
                    is_broken: true,
                    is_closed: waiting.is_closed,
                    ..Waiting::default()
                };
                drop(waiting);
                self.changed.notify_all();
                return Err(error);
            }
        }
        Ok(())
    }

    fn next(&self) -> Option<AnswerLine> {
        let mut waiting = self.waiting();
        loop {
            match waiting.lines.pop_front() {
                Some(Message::Update(line)) => {
                    waiting.update_bytes -= line.len();
                    return Some(line);
                }
                Some(Message::Result(line)) => {
                    waiting.result_bytes -= line.len();
                    self.changed.notify_all();
                    return Some(line);
                }
                None if waiting.is_closed => return None,
                None => {
                    // An idle host gives back the memory of a busy hour.
                    waiting.lines = VecDeque::new();
                    waiting = self.wait(waiting);
                }
            }
        }
    }

    fn waiting(&self) -> MutexGuard<'_, Waiting> {
        self.waiting.lock().unwrap_or_else(PoisonError::into_inner)
    }

    fn wait<'a>(&self, waiting: MutexGuard<'a, Waiting>) -> MutexGuard<'a, Waiting> {
        self.changed.wait(waiting).unwrap_or_else(PoisonError::into_inner)
    }
}

#[cfg(test)]
mod tests {
    use fingers_tools::ToolOutput;
    use proptest::prelude::*;

    use super::*;

    fn id() -> CallId {
        CallId::try_from("a".to_owned()).unwrap()
    }

    fn result(text: &str) -> AnswerLine {
        line_of(&Response::Result {
            id: Some(id()),
            output: ToolOutput::ok(text),
        })
    }

    fn written(outbox: &Outbox) -> Vec<Response> {
        outbox.close();
        let mut output = Vec::new();
        outbox.write_to(&mut output).unwrap();
        let lines = output.split_inclusive(|&byte| byte == b'\n');
        lines.map(|line| serde_json::from_slice(line).unwrap()).collect()
    }

    #[test]
    fn a_slow_client_loses_updates_and_no_result() {
        let outbox = Outbox::default();
        let piece = [b'x'; MAX_UPDATE_BYTES];
        for _ in 0..1_000 {
            outbox.update(&id(), &piece);
        }
        let waiting = outbox.waiting().update_bytes;
        assert!(
            waiting < MAX_WAITING_UPDATES + 2 * MAX_UPDATE_BYTES,
            "{waiting} bytes"
        );
        outbox.result(result("done"));
        let messages = written(&outbox);
        assert!(messages.len() > 1);
        let (last, updates) = messages.split_last().unwrap();
        assert!(matches!(last, Response::Result { output, .. } if output.text == "done"));
        assert!(updates.iter().all(|one| matches!(one, Response::Update { .. })));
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
    fn after_a_failed_write_nothing_more_is_sent_and_nobody_waits() {
        let outbox = Outbox::default();
        (0..4).for_each(|_| outbox.update(&id(), b"x"));
        let mut pipe = Pipe { left: 1, calls: 0 };
        let error = outbox.write_to(&mut pipe).unwrap_err();
        assert_eq!(error.kind(), io::ErrorKind::BrokenPipe);
        assert_eq!(pipe.calls, 2);
        assert!(outbox.is_broken());
        outbox.waiting().result_bytes = MAX_WAITING_RESULTS;
        outbox.result(result("nobody reads this"));
        outbox.update(&id(), b"x");
        assert!(outbox.waiting().lines.is_empty());
    }

    proptest! {
        #[test]
        fn updates_carry_every_byte_in_order(chunk in any::<Vec<u8>>(), repeat in 0_usize..2_000) {
            let chunk = chunk.repeat(repeat);
            let outbox = Outbox::default();
            outbox.update(&id(), &chunk);
            let mut received = Vec::new();
            for message in written(&outbox) {
                let Response::Update { chunk, .. } = message else { panic!("not an update") };
                prop_assert!((1..=MAX_UPDATE_BYTES).contains(&chunk.len()));
                received.extend(chunk);
            }
            prop_assert_eq!(received, chunk);
        }
    }
}
