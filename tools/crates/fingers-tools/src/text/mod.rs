//! What the tools do with text before a model sees it: cut it, count it, decode it, and say what was left out.
//!
//! Sizes are bytes of UTF-8. A cut falls between lines or, where one line alone is too long, between characters.
//! It never splits a character. A text that `conformance/texts/tools/` holds is taken from there, byte for byte.
//!
//! Nothing here reads a file or starts a process.

mod accumulator;
mod ansi;
#[cfg(test)]
pub(crate) mod corpus;
mod decode;
mod notes;
mod number;
mod template;
mod truncate;
mod window;

pub use accumulator::Accumulator;
pub use ansi::{split_unfinished_ansi, strip_ansi};
pub use decode::join_ends;
pub use notes::{
    NO_OUTPUT, OffsetAfterEnd, ReadText, ReadWindow, SelectedLines, append_status, read_text, shell_text,
};
pub use number::format_size;
pub use truncate::{
    CutBy, MAX_LINE_UNITS, TextLimits, Truncation, slice_head, slice_tail, truncate_head, truncate_line,
    truncate_tail,
};
pub use window::WindowReader;

pub(crate) use number::ScriptNumber;
pub(crate) use template::{fill, frozen};
pub(crate) use truncate::count_line_feeds;
