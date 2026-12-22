//! What ends a call before its work is done, and the answer it gets then.

use std::num::NonZeroU32;
use std::time::{Duration, Instant};

use crate::CancelToken;
use crate::edit::EditError;
use crate::policy::Refusal;
use crate::text::{OffsetAfterEnd, ScriptNumber, fill, frozen};

/// Tells a tool when to stop: its call was cancelled, or the time its caller gave it is over.
#[derive(Debug)]
pub(super) struct Stop<'a> {
    cancel: &'a CancelToken,
    started: Instant,
    limit: Duration,
}

impl<'a> Stop<'a> {
    /// Starts the time of a call.
    pub(super) fn new(cancel: &'a CancelToken, limit_ms: NonZeroU32) -> Self {
        Self {
            cancel,
            started: Instant::now(),
            limit: Duration::from_millis(limit_ms.get().into()),
        }
    }

    /// Fails when the call has to end. It costs little, so a loop asks it for every file and every piece of one.
    pub(super) fn check(&self) -> Result<(), Failure> {
        if self.is_cancelled() {
            Err(Failure::Cancelled)
        } else if self.started.elapsed() >= self.limit {
            Err(Failure::OutOfTime(self.limit))
        } else {
            Ok(())
        }
    }

    /// Reports whether someone cancelled the call.
    pub(super) fn is_cancelled(&self) -> bool {
        self.cancel.is_cancelled()
    }

    /// When the call began.
    pub(super) fn started(&self) -> Instant {
        self.started
    }
}

/// What a tool other than `bash` answers when its time is over. It always means that no file was changed.
fn out_of_time(limit: &Duration) -> String {
    fill(
        include_str!("../../../../../conformance/texts/engine/tool_timeout.txt"),
        &[("timeout_seconds", &ScriptNumber(limit.as_secs_f64()))],
    )
}

/// Why a call has no result. Its text is the answer for the model.
#[derive(Debug, thiserror::Error)]
pub(super) enum Failure {
    /// The call was cancelled.
    #[error("{}", frozen!("common/aborted.txt"))]
    Cancelled,
    /// The time of the caller is over.
    #[error("{}", out_of_time(.0))]
    OutOfTime(Duration),
    /// The path is not allowed.
    #[error(transparent)]
    Refused(#[from] Refusal),
    /// The edits do not fit the file.
    #[error(transparent)]
    Edit(#[from] EditError),
    /// The file has fewer lines.
    #[error(transparent)]
    Offset(#[from] OffsetAfterEnd),
    /// Anything else that a tool has a text for.
    #[error("{0}")]
    Told(String),
}
