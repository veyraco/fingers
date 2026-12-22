//! Replaces texts in the content of a file, and shows the change.
//!
//! All edits of a call are matched against the content as it was, never against each other's result. A call does
//! all of its edits or none.
//!
//! The matching works on the content with line feeds only and without its byte order mark, because a model sees
//! neither. The result keeps both, and every line that no edit touches keeps its bytes.

mod diff;
mod endings;
mod fuzzy;
mod line_diff;

use std::borrow::Cow;
use std::ops::Range;

use self::fuzzy::fold;
use crate::args::Replacement;
use crate::text::{fill, frozen};

const BYTE_ORDER_MARK: &str = "\u{feff}";

/// A file after its edits.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Edited {
    /// The new content of the file.
    pub content: String,
    /// What the model sees.
    pub text: String,
    /// The changed lines with 4 lines around them, at most [`MAX_DIFF_BYTES`](crate::protocol::MAX_DIFF_BYTES).
    pub diff: String,
    /// `diff` was cut at a line end.
    pub diff_truncated: bool,
    /// The first line that changed, counted from 1 in the new content.
    pub first_changed_line: Option<usize>,
}

/// Why a call cannot be done. Its text is the answer for the model.
#[derive(Clone, Debug, PartialEq, Eq, thiserror::Error)]
#[error("{0}")]
pub struct EditError(String);

/// A range of a content and the text that takes its place.
#[derive(Clone, Debug, PartialEq, Eq)]
struct Splice {
    range: Range<usize>,
    text: String,
}

/// Does all `edits` on `original`, the content of the file that the call names `path`.
///
/// An old text must occur exactly once. When it does not occur as it is, it is searched again with the small
/// differences that a model does not see left out: space at the end of a line, and the form of quotes, dashes,
/// spaces and compatible characters. The lines such an edit touches are written in that simple form.
///
/// # Errors
///
/// There is no edit, an old text is empty, is not there or is there more than once, two edits overlap, or nothing
/// would change.
pub fn apply_edits(original: &str, edits: &[Replacement<'_>], path: &str) -> Result<Edited, EditError> {
    let (mark, body) = match original.strip_prefix(BYTE_ORDER_MARK) {
        Some(body) => (BYTE_ORDER_MARK, body),
        None => ("", original),
    };
    let content = with_line_feeds(body);
    let splices = find_all(&content, edits, path)?;
    let changed = splice(&content, 0, &splices);
    if changed == *content {
        return Err(EditError(fill(
            one_or_many(
                edits,
                frozen!("edit/error_no_change_single.txt"),
                frozen!("edit/error_no_change.txt"),
            ),
            &[("path", &path)],
        )));
    }
    let shown = diff::show(&content, &changed, &splices);
    let new_body = match content {
        // Without a carriage return the content is the file itself.
        Cow::Borrowed(_) => changed,
        Cow::Owned(_) => endings::splice_original(body, &splices),
    };
    Ok(Edited {
        content: mark.to_owned() + &new_body,
        text: fill(
            frozen!("edit/success.txt"),
            &[("count", &edits.len()), ("path", &path)],
        ),
        diff: shown.text,
        diff_truncated: shown.truncated,
        first_changed_line: shown.first_changed_line,
    })
}

/// The text with every line end written as a line feed. A carriage return alone is a line end too.
fn with_line_feeds(text: &str) -> Cow<'_, str> {
    if text.contains('\r') {
        text.replace("\r\n", "\n").replace('\r', "\n").into()
    } else {
        text.into()
    }
}

/// The texts of errors differ for a call with one edit, which needs no number.
fn one_or_many<'a>(edits: &[Replacement<'_>], one: &'a str, many: &'a str) -> &'a str {
    if edits.len() == 1 { one } else { many }
}

/// Finds the place of every edit in `content`, and returns them in the order of the file.
fn find_all(content: &str, edits: &[Replacement<'_>], path: &str) -> Result<Vec<Splice>, EditError> {
    if edits.is_empty() {
        return Err(EditError(frozen!("edit/error_no_edits.txt").to_owned()));
    }
    let edit_error = |one, many, index: usize, count: usize| {
        let template = one_or_many(edits, one, many);
        EditError(fill(
            template,
            &[("path", &path), ("index", &index), ("count", &count)],
        ))
    };
    let old_texts: Vec<_> = edits.iter().map(|edit| with_line_feeds(edit.old_text)).collect();
    if let Some(index) = old_texts.iter().position(|old| old.is_empty()) {
        let (one, many) = (
            frozen!("edit/error_empty_single.txt"),
            frozen!("edit/error_empty.txt"),
        );
        return Err(edit_error(one, many, index, 0));
    }

    let folded = fold(content);
    let folded_texts: Vec<_> = old_texts.iter().map(|old| fold(old)).collect();
    // One edit that matches only in the folded content moves all of them there.
    let needs_folding = old_texts
        .iter()
        .zip(&folded_texts)
        .any(|(old, folded_old)| !content.contains(&**old) && folded.contains(folded_old));
    let base = if needs_folding { folded.as_str() } else { content };

    let mut found = Vec::with_capacity(edits.len());
    for (index, (old, folded_old)) in old_texts.iter().zip(&folded_texts).enumerate() {
        let exact = base.find(&**old).map(|start| start..start + old.len());
        let place = exact.or_else(|| {
            let start = folded.find(folded_old).filter(|_| needs_folding)?;
            Some(start..start + folded_old.len())
        });
        let Some(place) = place else {
            let (one, many) = (
                frozen!("edit/error_not_found_single.txt"),
                frozen!("edit/error_not_found.txt"),
            );
            return Err(edit_error(one, many, index, 0));
        };
        // Always counted in the folded content: an edit must not depend on differences nobody sees.
        let count = occurrences(&folded, folded_old);
        if count > 1 {
            let (one, many) = (
                frozen!("edit/error_duplicate_single.txt"),
                frozen!("edit/error_duplicate.txt"),
            );
            return Err(edit_error(one, many, index, count));
        }
        found.push((index, place));
    }

    found.sort_by_key(|(_, place)| place.start);
    for pair in found.windows(2) {
        let [(first, before), (second, after)] = pair else {
            continue;
        };
        if before.end > after.start {
            let values: [(&str, &dyn std::fmt::Display); 3] =
                [("first_index", first), ("second_index", second), ("path", &path)];
            return Err(EditError(fill(frozen!("edit/error_overlap.txt"), &values)));
        }
    }
    let splices = found.into_iter().map(|(index, range)| {
        let text = with_line_feeds(edits[index].new_text).into_owned();
        Splice { range, text }
    });
    if needs_folding {
        widen_to_lines(content, &folded, splices)
    } else {
        Ok(splices.collect())
    }
}

/// How often `old` is in `folded`, not counting overlaps.
///
/// An old text of spaces only is empty after folding. It has no place of its own then, and the count is that of the
/// gaps between the UTF-16 code units, as it always was.
fn occurrences(folded: &str, old: &str) -> usize {
    if old.is_empty() {
        folded.encode_utf16().count().saturating_sub(1)
    } else {
        folded.matches(old).count()
    }
}

/// Turns splices of the folded content into splices of the content itself.
///
/// Each one grows to the whole lines it touches, and these lines are taken from the folded content. So all other
/// lines keep their text. Folding never adds or joins lines, which is why the numbers of the lines fit.
fn widen_to_lines(
    content: &str,
    folded: &str,
    splices: impl Iterator<Item = Splice>,
) -> Result<Vec<Splice>, EditError> {
    let (lines, folded_lines) = (line_ranges(content), line_ranges(folded));
    // The one exception: a last line of spaces without a line feed is gone after folding.
    if lines.len() != folded_lines.len() {
        return Err(EditError(OTHER_LINE_COUNT.to_owned()));
    }
    let mut groups: Vec<(Range<usize>, Vec<Splice>)> = Vec::new();
    for splice in splices {
        let first = folded_lines.partition_point(|line| line.end <= splice.range.start);
        let last = folded_lines
            .partition_point(|line| line.end < splice.range.end)
            .max(first);
        if last >= lines.len() {
            return Err(EditError(OUTSIDE_THE_CONTENT.to_owned()));
        }
        match groups.last_mut() {
            Some((touched, group)) if first < touched.end => {
                touched.end = touched.end.max(last + 1);
                group.push(splice);
            }
            _ => groups.push((first..last + 1, vec![splice])),
        }
    }
    let widened = groups.into_iter().map(|(touched, group)| {
        let whole = |lines: &[Range<usize>]| lines[touched.start].start..lines[touched.end - 1].end;
        let folded_range = whole(&folded_lines);
        Splice {
            range: whole(&lines),
            text: splice(&folded[folded_range.clone()], folded_range.start, &group),
        }
    });
    Ok(widened.collect())
}

// Two errors of the old code that `conformance/texts/` does not hold. Only odd contents reach them.
const OTHER_LINE_COUNT: &str =
    "Cannot preserve unchanged lines because the base content has a different line count.";
const OUTSIDE_THE_CONTENT: &str = "Replacement range is outside the base content.";

/// The range of every line with its line feed.
fn line_ranges(text: &str) -> Vec<Range<usize>> {
    let mut start = 0;
    let lines = text.split_inclusive('\n').map(|line| {
        let range = start..start + line.len();
        start = range.end;
        range
    });
    lines.collect()
}

/// Puts the new texts into `part`, which starts at `offset` of the content the ranges belong to. The splices are in
/// order and do not overlap.
fn splice(part: &str, offset: usize, splices: &[Splice]) -> String {
    let mut result = String::with_capacity(part.len());
    let mut from = 0;
    for splice in splices {
        result.push_str(&part[from..splice.range.start - offset]);
        result.push_str(&splice.text);
        from = splice.range.end - offset;
    }
    result.push_str(&part[from..]);
    result
}

#[cfg(test)]
mod tests;
