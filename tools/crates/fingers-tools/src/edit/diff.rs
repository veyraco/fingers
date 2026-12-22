//! Shows an edit to a person: the changed lines with their numbers and a few lines around them.

use std::ops::Range;

use super::Splice;
use super::line_diff::{Change, diff_lines};
use crate::protocol::MAX_DIFF_BYTES;
use crate::text::count_line_feeds;

/// The unchanged lines shown on each side of a change.
const CONTEXT: usize = 4;
/// The unchanged lines compared on each side of an edit. Well above the ones shown, so that a change is lined up as
/// it would be in the whole file.
const MARGIN: usize = 32;

/// The changed lines of a file.
pub(super) struct Shown {
    pub(super) text: String,
    pub(super) truncated: bool,
    /// Counted from 1 in the new content.
    pub(super) first_changed_line: Option<usize>,
}

/// Compares only the lines around the `splices` that turn `old` into `new`, so the time follows the size of the
/// change and not that of the file.
pub(super) fn show(old: &str, new: &str, splices: &[Splice]) -> Shown {
    let most_lines = count_line_feeds(old).max(count_line_feeds(new)) + 1;
    let mut sheet = Sheet {
        text: String::new(),
        number_width: most_lines.to_string().len(),
        ends_with_gap: false,
        is_full: false,
    };
    let mut first_changed_line = None;
    for window in windows(old, splices) {
        let old_lines: Vec<_> = old[window.old].split_inclusive('\n').collect();
        let new_lines: Vec<_> = new[window.new].split_inclusive('\n').collect();
        let runs = diff_lines(&old_lines, &new_lines);
        // The next line on each side, from 0 in the window.
        let (mut old_at, mut new_at) = (0, 0);
        for (index, run) in runs.iter().enumerate() {
            let old_number = window.old_line + old_at + 1;
            let new_number = window.new_line + new_at + 1;
            if run.change != Change::Kept {
                first_changed_line.get_or_insert(new_number);
            }
            match run.change {
                Change::Removed => {
                    sheet.lines('-', old_number, &old_lines[old_at..][..run.lines]);
                    old_at += run.lines;
                }
                Change::Added => {
                    sheet.lines('+', new_number, &new_lines[new_at..][..run.lines]);
                    new_at += run.lines;
                }
                Change::Kept => {
                    // Two runs of kept lines never touch, so every neighbour is a change.
                    let behind_change = if index > 0 { CONTEXT.min(run.lines) } else { 0 };
                    let (first, rest) = old_lines[old_at..][..run.lines].split_at(behind_change);
                    let before_change = if index + 1 < runs.len() {
                        CONTEXT.min(rest.len())
                    } else {
                        0
                    };
                    let left_out = rest.len() - before_change;
                    sheet.lines(' ', old_number, first);
                    if left_out > 0 && runs.len() > 1 {
                        sheet.gap();
                    }
                    sheet.lines(' ', old_number + behind_change + left_out, &rest[left_out..]);
                    old_at += run.lines;
                    new_at += run.lines;
                }
            }
        }
    }
    Shown {
        text: sheet.text,
        truncated: sheet.is_full,
        first_changed_line,
    }
}

/// The text of a diff while it is written.
///
/// It takes whole lines up to [`MAX_DIFF_BYTES`]. The first one that does not fit ends it.
struct Sheet {
    text: String,
    number_width: usize,
    ends_with_gap: bool,
    is_full: bool,
}

impl Sheet {
    /// Writes neighbouring lines, the first one with the number `number`.
    fn lines(&mut self, sign: char, number: usize, lines: &[&str]) {
        let width = self.number_width;
        for (number, line) in (number..).zip(lines) {
            if self.is_full {
                return;
            }
            let line = line.strip_suffix('\n').unwrap_or(line);
            self.write(&format!("{sign}{number:>width$} {line}"));
            self.ends_with_gap = false;
        }
    }

    /// Marks left out lines. Two neighbouring windows leave out the lines between them together, with one mark.
    fn gap(&mut self) {
        if !self.ends_with_gap {
            self.write(&format!(" {:width$} ...", "", width = self.number_width));
            self.ends_with_gap = true;
        }
    }

    fn write(&mut self, row: &str) {
        let line_feed = if self.text.is_empty() { "" } else { "\n" };
        self.is_full |= self.text.len() + line_feed.len() + row.len() > MAX_DIFF_BYTES;
        if !self.is_full {
            self.text.push_str(line_feed);
            self.text.push_str(row);
        }
    }
}

/// Matching whole lines of the old and the new content around one or more edits.
struct Window {
    old: Range<usize>,
    new: Range<usize>,
    /// The number of lines before the window.
    old_line: usize,
    new_line: usize,
}

/// The windows of all splices in the order of the file. Two that touch become one.
fn windows(old: &str, splices: &[Splice]) -> Vec<Window> {
    let mut windows: Vec<Window> = Vec::new();
    // What the splices so far removed and added, in bytes and in lines. A place behind them moves by the difference.
    let (mut removed, mut added) = (0, 0);
    let (mut removed_lines, mut added_lines) = (0, 0);
    // Lines are counted up to here.
    let (mut counted_to, mut lines) = (0, 0);
    for splice in splices {
        let around = lines_around(old, &splice.range);
        let removed_before = removed;
        let added_before = added;
        removed += splice.range.len();
        added += splice.text.len();
        match windows.last_mut() {
            Some(last) if around.start <= last.old.end => {
                last.old.end = last.old.end.max(around.end);
                last.new.end = last.old.end + added - removed;
            }
            _ => {
                lines += count_line_feeds(&old[counted_to..around.start]);
                counted_to = around.start;
                windows.push(Window {
                    new: around.start + added_before - removed_before..around.end + added - removed,
                    old_line: lines,
                    new_line: lines + added_lines - removed_lines,
                    old: around,
                });
            }
        }
        removed_lines += count_line_feeds(&old[splice.range.clone()]);
        added_lines += count_line_feeds(&splice.text);
    }
    windows
}

/// The lines that `range` touches with [`MARGIN`] lines on each side.
fn lines_around(text: &str, range: &Range<usize>) -> Range<usize> {
    let before = text[..range.start].rmatch_indices('\n').nth(MARGIN);
    let start = before.map_or(0, |(at, _)| at + 1);
    // A range that ends with a line feed does not touch the line behind it.
    let last_touched = range.end.saturating_sub(1).max(range.start);
    let mut behind = text
        .bytes()
        .enumerate()
        .skip(last_touched)
        .filter(|(_, byte)| *byte == b'\n');
    let end = behind.nth(MARGIN).map_or(text.len(), |(at, _)| at + 1);
    start..end
}
