//! Replaces texts in the content of a file, and shows the change.
//!
//! All edits of a call are matched against the content as it was, never against each other's result. A call does
//! all of its edits or none.
//!
//! The matching works on the content with line feeds only and without its byte order mark, because a model sees
//! neither. The result keeps both, and every byte outside the places that the edits found. That holds for a loose
//! match too: the simple form of the content only finds the place, and the new text goes into the content itself.

mod diff;
mod endings;
mod fuzzy;
mod line_diff;

use std::borrow::Cow;
use std::ops::Range;

use self::fuzzy::{fold, place_of};
use crate::args::Replacement;
use crate::text::{count_line_feeds, fill, frozen};

const BYTE_ORDER_MARK: &str = "\u{feff}";

/// The errors for a loose match that begins or ends inside one character. The old code had no such error.
const INSIDE_SINGLE: &str =
    include_str!("../../../../../conformance/texts/engine/edit_inside_character_single.txt");
const INSIDE: &str = include_str!("../../../../../conformance/texts/engine/edit_inside_character.txt");
/// A character with very many marks is not shown in full.
const SHOWN_CHARS: usize = 32;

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
/// spaces and compatible characters. Only the place that is found this way is replaced: what stands beside it, on
/// the same line too, keeps its characters. Spaces at a line end are part of the place only when it goes on to the
/// next line.
///
/// # Errors
///
/// There is no edit, an old text is empty, is not there or is there more than once, a loose match begins or ends
/// inside one character, two edits overlap, or nothing would change.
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

    let folded = Folded::new(content);
    let mut found = Vec::with_capacity(edits.len());
    for (index, old) in old_texts.iter().enumerate() {
        let not_found = || {
            let (one, many) = (
                frozen!("edit/error_not_found_single.txt"),
                frozen!("edit/error_not_found.txt"),
            );
            edit_error(one, many, index, 0)
        };
        let folded_old = fold(old);
        let exact = content.find(&**old).map(|start| start..start + old.len());
        if exact.is_none() && !folded.text.contains(&folded_old) {
            return Err(not_found());
        }
        // Always counted in the folded content: an edit must not depend on differences nobody sees.
        let count = occurrences(&folded.text, &folded_old);
        if count > 1 {
            let (one, many) = (
                frozen!("edit/error_duplicate_single.txt"),
                frozen!("edit/error_duplicate.txt"),
            );
            return Err(edit_error(one, many, index, count));
        }
        let place = match exact {
            Some(place) => place,
            None => {
                // The old text as it is keeps its own space at a line end.
                let loose = folded.text.find(&**old).map(|start| start..start + old.len());
                let loose = loose.or_else(|| {
                    let start = folded.text.find(&folded_old).filter(|_| !folded_old.is_empty())?;
                    Some(start..start + folded_old.len())
                });
                folded.place(loose.ok_or_else(not_found)?).map_err(|there| {
                    let there: String = content[there].chars().take(SHOWN_CHARS).collect();
                    let template = one_or_many(edits, INSIDE_SINGLE, INSIDE);
                    EditError(fill(
                        template,
                        &[("path", &path), ("index", &index), ("there", &there)],
                    ))
                })?
            }
        };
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
    Ok(splices.collect())
}

/// The simple form of a content, in which loose matches are searched. It has the same lines as the content.
struct Folded<'a> {
    content: &'a str,
    text: String,
}

impl Folded<'_> {
    fn new(content: &str) -> Folded<'_> {
        Folded {
            content,
            text: fold(content),
        }
    }

    /// The range of the content that the range `found` of the simple form stands for. The error is the range of
    /// the character inside which `found` begins or ends.
    fn place(&self, found: Range<usize>) -> Result<Range<usize>, Range<usize>> {
        // A match that begins with a line end leaves the spaces in front of it where they are.
        let start = self.offset(found.start, self.text[found.start..].starts_with('\n'))?;
        Ok(start..self.offset(found.end, false)?)
    }

    fn offset(&self, at: usize, line_end: bool) -> Result<usize, Range<usize>> {
        let before = &self.text[..at];
        let line_start = before.rfind('\n').map_or(0, |feed| feed + 1);
        let number = count_line_feeds(before);
        let mut start = 0;
        let mut lines = self.content.split('\n');
        for line in lines.by_ref().take(number) {
            start += line.len() + 1;
        }
        let line = lines.next().unwrap_or_default();
        if line_end {
            return Ok(start + line.len());
        }
        let folded_line = self.text[line_start..].split('\n').next().unwrap_or_default();
        match place_of(line, folded_line, at - line_start) {
            Ok(place) => Ok(start + place),
            Err(there) => Err(start + there.start..start + there.end),
        }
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
