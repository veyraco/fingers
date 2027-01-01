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

/// The path and the line of a row of `grep`, written `path:line`. A row without a number means the whole file.
pub(super) fn path_and_line(row: &str) -> (&str, Option<u64>) {
    match row.rsplit_once(':') {
        Some((path, line)) => match line.parse() {
            Ok(line) => (path, Some(line)),
            Err(_) => (row, None),
        },
        None => (row, None),
    }
}
