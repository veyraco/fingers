//! What the host knows about the calls it was given, so that none of them runs twice.

use std::collections::{HashMap, VecDeque};

use fingers_tools::protocol::CallId;
use fingers_tools::{CancelToken, ToolRequest};
use sha2::{Digest, Sha256};

use crate::outbox::AnswerLine;

/// How many results are kept.
const MAX_STORED_RESULTS: usize = 256;

/// How many bytes the kept results have together. The largest answer fits eight times.
const MAX_STORED_BYTES: usize = 64 * 1024 * 1024;

/// All calls since the start of the host, by id.
///
/// Invariants:
///
/// - An id runs at most once, also after its result was dropped. For that every id is remembered with 32 bytes until
///   the host ends; only the results are limited.
/// - The newest results are kept. The oldest one is dropped first.
#[derive(Default)]
pub(crate) struct Ledger {
    calls: HashMap<CallId, Call>,
    /// The ids of the kept results, the oldest first.
    stored: VecDeque<CallId>,
    stored_bytes: usize,
}

struct Call {
    fingerprint: Fingerprint,
    state: State,
}

enum State {
    /// The call waits or runs.
    Open {
        cancel: CancelToken,
        /// How many lines asked for the result.
        askers: usize,
    },
    /// The call ended with this line.
    Done(AnswerLine),
    /// The call ended, and its result was dropped.
    Dropped,
}

/// What to do with an `exec` line.
#[derive(Debug)]
pub(crate) enum Admission {
    /// The call is new. It runs with this token.
    New(CancelToken),
    /// The call is open. Its end will answer this line too.
    Joined,
    /// The call has ended with this line.
    Stored(AnswerLine),
    /// The call has ended, and nobody knows its result any more.
    Dropped,
    /// The id belongs to another call.
    Conflict,
}

impl Ledger {
    /// Takes note of an `exec` line.
    pub(crate) fn admit(&mut self, request: &ToolRequest) -> Admission {
        let fingerprint = Fingerprint::of(request);
        let Some(call) = self.calls.get_mut(&request.id) else {
            let cancel = CancelToken::new();
            let state = State::Open {
                cancel: cancel.clone(),
                askers: 1,
            };
            let call = Call { fingerprint, state };
            self.calls.insert(request.id.clone(), call);
            return Admission::New(cancel);
        };
        if call.fingerprint != fingerprint {
            return Admission::Conflict;
        }
        match &mut call.state {
            State::Open { askers, .. } => {
                *askers += 1;
                Admission::Joined
            }
            State::Done(line) => Admission::Stored(line.clone()),
            State::Dropped => Admission::Dropped,
        }
    }

    /// Forgets a call that never ran, so that it can be asked for again.
    pub(crate) fn forget(&mut self, id: &CallId) {
        self.calls.remove(id);
    }

    /// Keeps the result of an open call. Returns how many lines wait for it.
    pub(crate) fn finish(&mut self, id: &CallId, line: AnswerLine) -> usize {
        let Some(call) = self.calls.get_mut(id) else {
            return 0;
        };
        let State::Open { askers, .. } = call.state else {
            return 0;
        };
        self.stored_bytes += line.len();
        self.stored.push_back(id.clone());
        call.state = State::Done(line);
        self.drop_oldest();
        askers
    }

    /// Asks an open call to stop. A finished or unknown one is not touched, and nothing is remembered.
    pub(crate) fn cancel(&self, id: &CallId) {
        if let Some(Call {
            state: State::Open { cancel, .. },
            ..
        }) = self.calls.get(id)
        {
            cancel.cancel();
        }
    }

    /// Asks every open call to stop.
    pub(crate) fn cancel_all(&self) {
        self.calls.keys().for_each(|id| self.cancel(id));
    }

    fn drop_oldest(&mut self) {
        while self.stored.len() > MAX_STORED_RESULTS || self.stored_bytes > MAX_STORED_BYTES {
            let Some(call) = self.stored.pop_front().and_then(|id| self.calls.get_mut(&id)) else {
                return;
            };
            if let State::Done(line) = std::mem::replace(&mut call.state, State::Dropped) {
                self.stored_bytes -= line.len();
            }
        }
    }
}

/// What makes two lines with one id the same call: the tool, the bytes of its arguments and the working folder.
#[derive(Clone, Copy, PartialEq, Eq)]
struct Fingerprint([u8; 32]);

impl Fingerprint {
    fn of(request: &ToolRequest) -> Self {
        let parts = [
            request.tool.as_bytes(),
            request.args.text().as_bytes(),
            request.cwd.as_os_str().as_encoded_bytes(),
        ];
        let mut hash = Sha256::new();
        for part in parts {
            // With the lengths in front, no two calls give the same bytes.
            hash.update((part.len() as u64).to_le_bytes());
            hash.update(part);
        }
        Self(hash.finalize().into())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::serve::tests::request;

    fn line(bytes: usize) -> AnswerLine {
        vec![b'x'; bytes].into()
    }

    /// Runs a call to its end.
    fn end(ledger: &mut Ledger, id: &str, bytes: usize) {
        assert!(matches!(ledger.admit(&request(id)), Admission::New(_)));
        assert_eq!(ledger.finish(&request(id).id, line(bytes)), 1);
    }

    #[test]
    fn a_call_is_the_same_when_tool_arguments_and_folder_are() {
        let mut ledger = Ledger::default();
        let first = request("a");
        assert!(matches!(ledger.admit(&first), Admission::New(_)));
        let mut again = request("a");
        again.limits.timeout_ms = std::num::NonZeroU32::MIN;
        again.search_form = fingers_tools::SearchForm::Lines;
        assert!(matches!(ledger.admit(&again), Admission::Joined));
        let mut others = [request("a"), request("a"), request("a")];
        others[0].tool = "find".to_owned();
        others[1].args = serde_json::from_str(r#"{ }"#).unwrap();
        others[2].cwd = "/workspace/src".into();
        for other in others {
            assert!(matches!(ledger.admit(&other), Admission::Conflict));
        }
        // Both lines that asked for the call are answered.
        assert_eq!(ledger.finish(&first.id, line(3)), 2);
        assert!(matches!(ledger.admit(&first), Admission::Stored(kept) if kept.len() == 3));
    }

    #[test]
    fn the_oldest_results_are_dropped_and_their_calls_never_run_again() {
        let mut ledger = Ledger::default();
        for n in 0..=MAX_STORED_RESULTS {
            end(&mut ledger, &format!("by-number-{n}"), 1);
        }
        assert!(matches!(
            ledger.admit(&request("by-number-0")),
            Admission::Dropped
        ));
        assert!(matches!(
            ledger.admit(&request("by-number-1")),
            Admission::Stored(_)
        ));

        end(&mut ledger, "large-1", MAX_STORED_BYTES / 2);
        end(&mut ledger, "large-2", MAX_STORED_BYTES / 2);
        assert_eq!(ledger.stored_bytes, MAX_STORED_BYTES);
        assert!(matches!(
            ledger.admit(&request("by-number-9")),
            Admission::Dropped
        ));
        end(&mut ledger, "small", 1);
        assert!(matches!(ledger.admit(&request("large-1")), Admission::Dropped));
        assert!(matches!(ledger.admit(&request("large-2")), Admission::Stored(_)));
        // Another call under the id of a dropped one is still another call.
        let mut other = request("large-1");
        other.tool = "find".to_owned();
        assert!(matches!(ledger.admit(&other), Admission::Conflict));
    }

    #[test]
    fn a_cancel_reaches_open_calls_only() {
        let mut ledger = Ledger::default();
        ledger.cancel(&request("a").id);
        let Admission::New(first) = ledger.admit(&request("a")) else {
            panic!("the call is new")
        };
        assert!(!first.is_cancelled());
        let Admission::New(second) = ledger.admit(&request("b")) else {
            panic!("the call is new")
        };
        ledger.cancel(&request("a").id);
        assert!(first.is_cancelled() && !second.is_cancelled());
        ledger.cancel_all();
        assert!(second.is_cancelled());
    }
}
