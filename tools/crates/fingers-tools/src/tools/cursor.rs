//! The cursor `after` of `grep`, `find` and `ls`: the last row that the page before showed.
//!
//! Invariants:
//!
//! - Nothing is stored. A page is what stands behind the row in the order of the search, so a file that comes or goes
//!   between two calls skips and repeats no other row.
//! - The order of paths is the one of the walk: part by part, not by the bytes of the whole path. A folder `a` with
//!   what is in it comes before `a-b` and `a.txt`.
//! - A name that is not UTF-8 is compared as the answer shows it, and the walk sorts it the same way. Two such names
//!   that show the same are one place.

use std::borrow::Cow;
use std::cmp::Ordering;
use std::ffi::OsStr;
use std::path::Path;

/// The parts of a row, as the model gave it.
fn parts(row: &str) -> impl Iterator<Item = Cow<'_, str>> {
    row.split('/')
        .filter(|part| !part.is_empty() && *part != ".")
        .map(Cow::Borrowed)
}

/// Where `path`, relative to the start of the search, stands against the row.
pub(super) fn compare(path: &Path, row: &str) -> Ordering {
    path.iter().map(OsStr::to_string_lossy).cmp(parts(row))
}

/// Everything in `folder` stands before the row, so the walk does not go in.
pub(super) fn is_passed_folder(folder: &Path, row: &str) -> bool {
    let holds_row = || {
        let deep = folder.iter().count();
        folder
            .iter()
            .map(OsStr::to_string_lossy)
            .eq(parts(row).take(deep))
    };
    compare(folder, row).is_lt() && !holds_row()
}

/// The path and the line of a cursor of `grep`, written `path:line`. `None` for a row without a line number, and for
/// a whole row of an answer whose text ends like one.
pub(super) fn path_and_line(row: &str) -> Option<(&str, u64)> {
    let (path, line) = row.rsplit_once(':')?;
    if is_shown_row(path) {
        return None;
    }
    Some((path, line.parse().ok()?))
}

/// A row of a line as an answer shows it begins with `<line>: ` after its indent, or has `:<line>: ` in it. A row
/// around a match has `-` in place of both colons.
fn is_shown_row(path: &str) -> bool {
    [(": ", ':'), ("- ", '-')].into_iter().any(|(end, mark)| {
        path.match_indices(end).any(|(at, _)| {
            let before = &path[..at];
            let head = before.trim_end_matches(|c: char| c.is_ascii_digit());
            head.len() < before.len() && (head.ends_with(mark) || head.trim_start().is_empty())
        })
    })
}
