//! Writes what `grep`, `find` and `ls` found: the lines of the answer, the limits, and the notices about them.
//!
//! The functions take the results one after the other and keep only what the answer can show, so a search with
//! millions of results needs no more memory than a small one. Everything behind the byte limit is only counted.

use std::ops::ControlFlow;

use crate::protocol::SearchForm;
use crate::text::{MAX_LINE_UNITS, TextLimits, fill, format_size, frozen, truncate_head, truncate_line};

/// The notices that say there is more, and how the next page is asked for.
const MORE_MATCHES: &str = include_str!("../../../../../conformance/texts/engine/more_matches.txt");
const MORE_RESULTS: &str = include_str!("../../../../../conformance/texts/engine/more_results.txt");
const MORE_ENTRIES: &str = include_str!("../../../../../conformance/texts/engine/more_entries.txt");

/// The number of matches `grep` shows when the call names none.
pub const DEFAULT_MATCHES: u32 = 100;
/// The number of paths `find` shows when the call names none.
pub const DEFAULT_PATHS: u32 = 1_000;
/// The number of entries `ls` shows when the call names none.
pub const DEFAULT_ENTRIES: u32 = 500;

/// How many results an answer shows: a whole number, at least 1.
///
/// It stays a floating-point number because a model may ask for any, and the notice repeats it.
#[derive(Clone, Copy, Debug, PartialEq)]
pub struct ResultLimit(f64);

impl ResultLimit {
    /// The limit that a call asks for. A fraction is rounded down, and anything below 1 means 1.
    pub fn new(asked: Option<f64>, default: u32) -> Self {
        Self(asked.unwrap_or(default.into()).floor().max(1.0))
    }

    fn is_reached(self, results: usize) -> bool {
        results as f64 >= self.0
    }
}

/// The number of lines around a match that a call asks for. A fraction is rounded down, and anything below 1 means
/// none.
pub fn context_lines(asked: Option<f64>) -> u64 {
    // The cast drops the fraction and stays inside the range of the type.
    asked.unwrap_or(0.0) as u64
}

/// The answer of a search.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Listing {
    /// What the model sees.
    pub text: String,
    /// A limit left something out: results, bytes, or the end of a long line.
    pub truncated: bool,
    /// The size of the results that were gathered, before the byte limit cut them. A full page ends the search, so it
    /// is no size of all results. 0 when there are none.
    pub bytes: usize,
}

/// How an answer of `grep` is written.
#[derive(Clone, Copy, Debug, PartialEq)]
pub struct MatchFormat {
    /// Where the path of a file stands.
    pub form: SearchForm,
    /// The number of lines around a match, see [`context_lines`].
    pub context: u64,
    /// The largest number of matches. The lines around them do not count.
    pub limit: ResultLimit,
    /// The largest size of the lines in bytes. The notices come on top.
    pub max_bytes: usize,
}

/// A line of a file that a search found.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct FoundLine<'a> {
    /// The file, as the answer names it.
    pub path: &'a str,
    /// The number of the line, from 1.
    pub number: u64,
    /// The line. One line end behind it is not shown; a carriage return inside is.
    pub text: &'a str,
    /// The line matches. Otherwise it stands next to one that does.
    pub is_match: bool,
}

/// Collects the lines of a search with `grep`.
///
/// The lines arrive file by file, and in a file by their number, each once, with the lines around a match among
/// them.
#[derive(Clone, Debug)]
pub struct MatchList {
    format: MatchFormat,
    rows: Rows,
    /// The file of the last written line.
    file: Option<String>,
    matches: usize,
    /// From the last match within the limit on: the number of the last line that belongs to it.
    context_end: Option<u64>,
    /// One more match came after the limit.
    left_out_matches: bool,
    cut_lines: bool,
}

impl MatchList {
    /// Starts with no lines.
    pub fn new(format: MatchFormat) -> Self {
        Self {
            format,
            rows: Rows::new(format.max_bytes),
            file: None,
            matches: 0,
            context_end: None,
            left_out_matches: false,
            cut_lines: false,
        }
    }

    /// Takes the next line. `Break` means that no later line changes the answer.
    ///
    /// Only a match past the limit proves that something is left out. So the search goes on behind the last match
    /// it shows, until there is one. A match among the lines around the last one is shown as one of them.
    pub fn push(&mut self, line: FoundLine<'_>) -> ControlFlow<()> {
        let Some(context_end) = self.context_end else {
            self.write(line, line.is_match);
            self.matches += usize::from(line.is_match);
            if line.is_match && self.format.limit.is_reached(self.matches) {
                self.context_end = Some(line.number.saturating_add(self.format.context));
            }
            return self.go_on(true);
        };
        let belongs_to_last = self.file.as_deref() == Some(line.path) && line.number <= context_end;
        if belongs_to_last {
            self.write(line, false);
        }
        self.left_out_matches |= line.is_match;
        let more_to_show = belongs_to_last && line.number < context_end;
        self.go_on(!self.left_out_matches || more_to_show)
    }

    /// A page that is full in bytes ends the search, once it has a match to go on behind.
    fn go_on(&self, wanted: bool) -> ControlFlow<()> {
        if wanted && !(self.matches > 0 && self.rows.is_full()) {
            ControlFlow::Continue(())
        } else {
            ControlFlow::Break(())
        }
    }

    /// Writes the answer.
    pub fn finish(self) -> Listing {
        if self.matches == 0 {
            return empty(frozen!("grep/no_matches.txt"));
        }
        let count = self.matches + usize::from(self.left_out_matches);
        let cut_lines = self.cut_lines.then(|| {
            fill(
                frozen!("grep/note_lines_truncated.txt"),
                &[("grep_max_line_chars", &MAX_LINE_UNITS)],
            )
        });
        self.rows.finish(
            (MORE_MATCHES, count, self.left_out_matches),
            frozen!("grep/note_bytes.txt"),
            cut_lines,
            frozen!("grep/notices_frame.txt"),
        )
    }

    fn write(&mut self, line: FoundLine<'_>, as_match: bool) {
        let text = line.text.strip_suffix('\n').unwrap_or(line.text);
        let text = text.strip_suffix('\r').unwrap_or(text);
        let (text, was_cut) = truncate_line(text, MAX_LINE_UNITS);
        self.cut_lines |= was_cut;
        let is_new_file = self.file.as_deref() != Some(line.path);
        if is_new_file {
            self.file = Some(line.path.to_owned());
        }
        let number = line.number;
        let row = match self.format.form {
            SearchForm::Grouped => {
                if is_new_file {
                    self.rows.push(line.path);
                }
                let mark = if as_match { ':' } else { '-' };
                format!("  {number}{mark} {text}")
            }
            SearchForm::Lines => {
                let row = if as_match {
                    frozen!("grep/line_match.txt")
                } else {
                    frozen!("grep/line_context.txt")
                };
                fill(
                    row,
                    &[
                        ("relative_path", &line.path),
                        ("line_number", &number),
                        ("text", &text),
                    ],
                )
            }
        };
        self.rows.push(&row);
    }
}

/// Writes the answer of `grep` for all lines at once, see [`MatchList`].
pub fn format_matches<'a>(format: MatchFormat, lines: impl IntoIterator<Item = FoundLine<'a>>) -> Listing {
    let mut list = MatchList::new(format);
    // `Break` only says that the rest is not needed.
    let _ = lines.into_iter().try_for_each(|line| list.push(line));
    list.finish()
}

/// Writes the answer of `find`: `paths` in their order, one on each line.
///
/// It reads at most one path more than `limit` allows. That one proves that something is left out.
pub fn format_paths(
    limit: ResultLimit,
    max_bytes: usize,
    paths: impl IntoIterator<Item = impl AsRef<str>>,
) -> Listing {
    let texts = NameTexts {
        none: frozen!("find/no_files.txt"),
        more: MORE_RESULTS,
        bytes: frozen!("find/note_bytes.txt"),
        frame: frozen!("find/notices_frame.txt"),
    };
    format_names(texts, limit, max_bytes, paths)
}

/// Writes the answer of `ls`: `entries` in their order, one on each line. A folder has a slash behind its name.
///
/// It reads at most one entry more than `limit` allows. That one proves that something is left out.
pub fn format_entries(
    limit: ResultLimit,
    max_bytes: usize,
    entries: impl IntoIterator<Item = impl AsRef<str>>,
) -> Listing {
    let texts = NameTexts {
        none: frozen!("ls/empty.txt"),
        more: MORE_ENTRIES,
        bytes: frozen!("ls/note_bytes.txt"),
        frame: frozen!("ls/notices_frame.txt"),
    };
    format_names(texts, limit, max_bytes, entries)
}

struct NameTexts {
    none: &'static str,
    more: &'static str,
    bytes: &'static str,
    frame: &'static str,
}

fn format_names(
    texts: NameTexts,
    limit: ResultLimit,
    max_bytes: usize,
    names: impl IntoIterator<Item = impl AsRef<str>>,
) -> Listing {
    let mut rows = Rows::new(max_bytes);
    let (mut seen, mut left_out) = (0, false);
    // One name past the page proves that there is more, whether the page ends by results or by bytes.
    for (shown, name) in names.into_iter().enumerate() {
        seen = shown + 1;
        left_out = limit.is_reached(shown);
        if left_out {
            break;
        }
        rows.push(name.as_ref());
        if rows.is_full() {
            break;
        }
    }
    if rows.bytes == 0 {
        return empty(texts.none);
    }
    rows.finish((texts.more, seen, left_out), texts.bytes, None, texts.frame)
}

/// The answer when there is nothing.
fn empty(text: &str) -> Listing {
    Listing {
        text: text.to_owned(),
        truncated: false,
        bytes: 0,
    }
}

/// The lines of an answer, kept up to the first one over the byte limit and counted from there on.
#[derive(Clone, Debug)]
struct Rows {
    text: String,
    /// The size of all rows, with one line feed for each.
    bytes: usize,
    max_bytes: usize,
}

impl Rows {
    fn new(max_bytes: usize) -> Self {
        Self {
            text: String::new(),
            bytes: 0,
            max_bytes,
        }
    }

    fn push(&mut self, row: &str) {
        // Joined, the rows have one line feed less than `bytes`. The first row over the limit is kept, so that the
        // cut in `finish` sees that there is one.
        if self.bytes <= self.max_bytes.saturating_add(1) {
            if self.bytes > 0 {
                self.text.push('\n');
            }
            self.text.push_str(row);
        }
        self.bytes += row.len() + 1;
    }

    /// The rows are over the byte limit: no later row can be shown.
    fn is_full(&self) -> bool {
        self.bytes > self.max_bytes.saturating_add(1)
    }

    /// Cuts the rows at the byte limit and adds the notices in their fixed order: more results, bytes, long lines.
    ///
    /// `more` is the notice for a next page, the number of results that are known to be there, and whether the result
    /// limit left one out. A page with no row has no next page to go on from.
    fn finish(
        self,
        (more, count, left_out): (&str, usize, bool),
        byte_limit: &str,
        cut_lines: Option<String>,
        frame: &str,
    ) -> Listing {
        let limits = TextLimits {
            max_lines: usize::MAX,
            max_bytes: self.max_bytes,
        };
        let shown = truncate_head(&self.text, limits);
        let byte_limit = shown
            .cut_by
            .map(|_| fill(byte_limit, &[("max_size", &format_size(self.max_bytes))]));
        let has_next = (left_out || shown.cut_by.is_some()) && !shown.content.is_empty();
        let more = has_next.then(|| fill(more, &[("count", &count)]));
        let notices: Vec<_> = [more, byte_limit, cut_lines].into_iter().flatten().collect();
        let mut text = shown.content.to_owned();
        if !notices.is_empty() {
            text += &fill(frame, &[("notices", &notices.join(". "))]);
        }
        Listing {
            text,
            truncated: !notices.is_empty(),
            bytes: self.bytes.saturating_sub(1),
        }
    }
}

#[cfg(test)]
mod tests;
