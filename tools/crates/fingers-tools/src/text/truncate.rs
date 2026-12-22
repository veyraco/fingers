//! Cuts a text to a number of lines and bytes, whichever limit comes first.

use std::borrow::Cow;

use super::template::{fill, frozen};
use crate::protocol::Limits;

/// The longest line a search result shows, in UTF-16 code units, the unit in which the limit was first set.
pub const MAX_LINE_UNITS: usize = 500;

/// How much text a result may show. Both numbers are at least 1.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct TextLimits {
    /// The largest number of lines.
    pub max_lines: usize,
    /// The largest number of bytes.
    pub max_bytes: usize,
}

impl From<&Limits> for TextLimits {
    fn from(limits: &Limits) -> Self {
        Self {
            max_lines: limits.max_lines.get() as usize,
            max_bytes: limits.max_bytes.get() as usize,
        }
    }
}

/// The limit that cut a text.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum CutBy {
    /// The number of lines.
    Lines,
    /// The number of bytes.
    Bytes,
}

/// What is left of a text, and how much there was.
///
/// A line feed ends a line, so a text that ends with one has no empty last line. A text that was not cut keeps its
/// last line feed; one that was cut does not end with one.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Truncation<T> {
    /// The text to show.
    pub content: T,
    /// The limit that cut it, or `None` when `content` is the whole text.
    pub cut_by: Option<CutBy>,
    /// The number of lines of the whole text.
    pub total_lines: usize,
    /// The size of the whole text in bytes.
    pub total_bytes: usize,
    /// The number of lines in `content`.
    pub shown_lines: usize,
    /// `content` is only the end of the last line, because that line alone is over the byte limit. Only a tail.
    pub last_line_partial: bool,
    /// The first line alone is over the byte limit, so `content` is empty. Only a head.
    pub first_line_too_long: bool,
}

impl<'a> Truncation<&'a str> {
    /// The text with nothing left out. When it is over a limit, the error is its number of lines.
    fn whole(text: &'a str, limits: TextLimits) -> Result<Self, usize> {
        let total_lines = count_lines(text);
        if total_lines > limits.max_lines || text.len() > limits.max_bytes {
            return Err(total_lines);
        }
        Ok(Self {
            content: text,
            cut_by: None,
            total_lines,
            total_bytes: text.len(),
            shown_lines: total_lines,
            last_line_partial: false,
            first_line_too_long: false,
        })
    }
}

/// The number of lines, without an empty one after the last line feed.
fn count_lines(text: &str) -> usize {
    let open_line = !text.is_empty() && !text.ends_with('\n');
    count_line_feeds(text) + usize::from(open_line)
}

/// The number of line feeds.
pub(crate) fn count_line_feeds(text: &str) -> usize {
    text.bytes().filter(|&byte| byte == b'\n').count()
}

/// The text without the line feed that ends its last line.
fn without_last_line_feed(text: &str) -> &str {
    text.strip_suffix('\n').unwrap_or(text)
}

/// Keeps the first lines of a text. It never shows a part of a line: when the first line alone is over the byte
/// limit, it shows nothing.
pub fn truncate_head(text: &str, limits: TextLimits) -> Truncation<&str> {
    let total_lines = match Truncation::whole(text, limits) {
        Ok(whole) => return whole,
        Err(total_lines) => total_lines,
    };
    let mut cut_by = CutBy::Lines;
    let mut end = 0;
    let mut shown_lines = 0;
    for line in without_last_line_feed(text).split('\n').take(limits.max_lines) {
        let line_feed = usize::from(shown_lines > 0);
        if end + line_feed + line.len() > limits.max_bytes {
            cut_by = CutBy::Bytes;
            break;
        }
        end += line_feed + line.len();
        shown_lines += 1;
    }
    Truncation {
        content: &text[..end],
        cut_by: Some(cut_by),
        total_lines,
        total_bytes: text.len(),
        shown_lines,
        last_line_partial: false,
        first_line_too_long: shown_lines == 0,
    }
}

/// Keeps the last lines of a text. When the last line alone is over the byte limit, it shows the end of that line.
pub fn truncate_tail(text: &str, limits: TextLimits) -> Truncation<&str> {
    let total_lines = match Truncation::whole(text, limits) {
        Ok(whole) => return whole,
        Err(total_lines) => total_lines,
    };
    let end = without_last_line_feed(text).len();
    let mut cut_by = CutBy::Lines;
    let mut start = end;
    let mut shown_lines = 0;
    let mut last_line_partial = false;
    // The end of the line to look at next.
    let mut line_end = end;
    while shown_lines < limits.max_lines {
        let line_start = text[..line_end].rfind('\n').map_or(0, |at| at + 1);
        if end - line_start > limits.max_bytes {
            cut_by = CutBy::Bytes;
            if shown_lines == 0 {
                start = text.ceil_char_boundary(end - limits.max_bytes);
                shown_lines = 1;
                last_line_partial = true;
            }
            break;
        }
        start = line_start;
        shown_lines += 1;
        match line_start.checked_sub(1) {
            Some(line_feed) => line_end = line_feed,
            None => break,
        }
    }
    // With both limits reached the line limit is named. For the end of one long line that takes a limit of one line.
    if shown_lines == limits.max_lines {
        cut_by = CutBy::Lines;
    }
    Truncation {
        content: &text[start..end],
        cut_by: Some(cut_by),
        total_lines,
        total_bytes: text.len(),
        shown_lines,
        last_line_partial,
        first_line_too_long: false,
    }
}

/// Cuts one line at `max_units` UTF-16 code units and marks the cut. Reports whether it did.
pub fn truncate_line(line: &str, max_units: usize) -> (Cow<'_, str>, bool) {
    let head = slice_head(line, max_units);
    if head.len() == line.len() {
        return (Cow::Borrowed(line), false);
    }
    let marked = fill(frozen!("grep/line_truncated.txt"), &[("head", &head)]);
    (Cow::Owned(marked), true)
}

/// The start of a text, at most `max_units` UTF-16 code units long. A character that does not fit whole is left out.
pub fn slice_head(text: &str, max_units: usize) -> &str {
    let mut units = 0;
    for (at, character) in text.char_indices() {
        units += character.len_utf16();
        if units > max_units {
            return &text[..at];
        }
    }
    text
}

/// The end of a text, at most `max_units` UTF-16 code units long. A character that does not fit whole is left out.
pub fn slice_tail(text: &str, max_units: usize) -> &str {
    let mut units = 0;
    for (at, character) in text.char_indices().rev() {
        units += character.len_utf16();
        if units > max_units {
            return &text[at + character.len_utf8()..];
        }
    }
    text
}

#[cfg(test)]
mod tests {
    use proptest::prelude::*;
    use serde_json::json;

    use super::*;
    use crate::text::{corpus, format_size};

    #[test]
    fn every_vector_of_a_cut_gives_the_recorded_answer() {
        for vector in corpus::vectors("truncate") {
            let id = vector["id"].as_str().unwrap();
            let expected = &vector["expect"]["result"];
            let args = vector["args"].as_array().unwrap();
            let call = vector["call"].as_str().unwrap();
            if call == "formatSize" {
                assert_eq!(format_size(args[0].as_u64().unwrap() as usize), *expected, "{id}");
                continue;
            }
            let text = corpus::text(&args[0]);
            let units = |default| args.get(1).map_or(default, |n| n.as_u64().unwrap() as usize);
            match call {
                "truncateHead" | "truncateTail" => {
                    let cut = if call == "truncateHead" {
                        truncate_head
                    } else {
                        truncate_tail
                    };
                    let shown = cut(&text, corpus::text_limits(args.get(1)));
                    assert_eq!(shown.content, corpus::text(&expected["content"]), "{id}");
                    corpus::assert_counters(&shown, expected, id);
                }
                "truncateLine" => {
                    let (line, cut) = truncate_line(&text, units(MAX_LINE_UNITS));
                    assert_eq!(line, corpus::text(&expected["text"]), "{id}");
                    assert_eq!(json!(cut), expected["wasTruncated"], "{id}");
                }
                "sliceHead" => assert_eq!(slice_head(&text, units(0)), corpus::text(expected), "{id}"),
                "sliceTail" => assert_eq!(slice_tail(&text, units(0)), corpus::text(expected), "{id}"),
                other => panic!("{id}: unknown function {other}"),
            }
        }
    }

    proptest! {
        /// Slicing at a wrong place would panic, so building the result proves that no character is split.
        #[test]
        fn a_cut_keeps_whole_lines_within_both_limits(
            text in "([aé€😀]{0,6}\n?){0,12}",
            max_lines in 1..8_usize,
            max_bytes in 1..40_usize,
        ) {
            let limits = TextLimits { max_lines, max_bytes };
            let head = truncate_head(&text, limits);
            let tail = truncate_tail(&text, limits);
            for cut in [&head, &tail] {
                prop_assert!(cut.content.len() <= max_bytes);
                prop_assert!(cut.shown_lines <= max_lines);
                prop_assert_eq!(cut.cut_by.is_none(), cut.content == text);
                prop_assert_eq!(cut.total_lines, text.lines().count());
            }
            prop_assert!(text.starts_with(head.content));
            prop_assert!(without_last_line_feed(&text).ends_with(tail.content) || tail.content == text);
            if head.cut_by.is_some() && !head.first_line_too_long {
                prop_assert_eq!(text.as_bytes()[head.content.len()], b'\n');
            }
        }
    }
}
