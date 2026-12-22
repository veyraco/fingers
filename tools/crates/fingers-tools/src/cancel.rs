//! The stop signal of a running call.

use std::sync::Arc;
use std::sync::atomic::{AtomicBool, Ordering};

/// Tells a running tool to stop. Clones share one signal.
///
/// The signal goes one way: a cancelled token stays cancelled. A token belongs to one call and is never reused.
/// Reading it costs one atomic load, so a search can check it for every file.
#[derive(Clone, Debug, Default)]
pub struct CancelToken(Arc<AtomicBool>);

impl CancelToken {
    /// Returns a token that is not cancelled.
    pub fn new() -> Self {
        Self::default()
    }

    /// Asks the call to stop. Calling it again changes nothing.
    pub fn cancel(&self) {
        self.0.store(true, Ordering::Release);
    }

    /// Reports whether the call was asked to stop.
    pub fn is_cancelled(&self) -> bool {
        self.0.load(Ordering::Acquire)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_cancel_reaches_every_clone_and_no_other_call() {
        let host = CancelToken::new();
        let tool = host.clone();
        let other = CancelToken::new();
        assert!(!tool.is_cancelled());
        host.cancel();
        host.cancel();
        assert!(tool.is_cancelled());
        assert!(!other.is_cancelled());
    }
}
