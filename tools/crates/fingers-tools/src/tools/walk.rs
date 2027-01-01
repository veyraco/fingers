//! Goes through the folders for `grep` and `find`.

use std::io;
use std::path::{Path, PathBuf};

use ignore::overrides::Override;
use ignore::{DirEntry, Error, Walk, WalkBuilder};

use super::Site;
use super::cursor::is_passed_folder;
use super::stop::Failure;

/// The ignore files of Git and of both programs. Their own names, `.rgignore` and `.fdignore`, come on top.
const IGNORE_FILES: [&str; 3] = [".gitignore", ".ignore", ".git/info/exclude"];

/// How a search goes through the folders.
pub(super) struct WalkOptions {
    /// The ignore file that only this tool reads.
    pub(super) own_ignore_file: &'static str,
    /// `.gitignore` counts only inside a Git repository.
    pub(super) require_git: bool,
    /// Names that are searched, or left out, whatever the ignore files say.
    pub(super) overrides: Override,
    /// The row of a cursor, a path from the start. Folders that stand wholly before it are not read.
    pub(super) after: Option<String>,
}

/// Starts at the folder `root`, a path that the policy allowed.
///
/// Invariants of the walk:
///
/// - It follows no link, and leaves out every closed file and folder.
/// - It honours the ignore files like `rg` and `fd`, those of the folders above `root` included. It does not read the
///   settings of Git in the home of the user: what a search finds depends on the project alone.
/// - The entries come sorted by name as an answer shows it, folder by folder. Two equal searches give the same
///   answer, and the part of a long list that is shown is always its start, or the start behind the row of a cursor.
/// - It holds the names of the folders on the way to the current one, never the whole tree.
pub(super) fn walk(site: &Site<'_>, root: &Path, options: WalkOptions) -> Result<Walk, Failure> {
    let names = [IGNORE_FILES.as_slice(), &[options.own_ignore_file]].concat();
    if let Some(file) = root.ancestors().find_map(|folder| no_ignore_file(folder, &names)) {
        return Err(Failure::Told(format!("not a regular file: {}", file.display())));
    }
    let closed = site.policy.protected().to_vec();
    let mut builder = WalkBuilder::new(root);
    builder
        .current_dir(root)
        .hidden(false)
        .follow_links(false)
        .git_global(false)
        .require_git(options.require_git)
        .overrides(options.overrides)
        .add_custom_ignore_filename(options.own_ignore_file);
    let (start, after) = (root.to_owned(), options.after);
    builder
        .sort_by_file_name(|a, b| {
            a.to_string_lossy()
                .cmp(&b.to_string_lossy())
                .then_with(|| a.cmp(b))
        })
        .filter_entry(move |entry| {
            let path = entry.path();
            !closed.iter().any(|closed| path.starts_with(closed))
                && (!is_folder(entry)
                    || !after
                        .as_deref()
                        .is_some_and(|row| is_passed_folder(below(&start, path), row))
                        && no_ignore_file(path, &names).is_none())
        });
    Ok(builder.build())
}

/// The first ignore file of a folder that is a pipe or a device. The library would open it and could wait for ever.
fn no_ignore_file(folder: &Path, names: &[&str]) -> Option<PathBuf> {
    names.iter().map(|name| folder.join(name)).find(|path| {
        path.metadata()
            .is_ok_and(|found| !found.is_file() && !found.is_dir())
    })
}

pub(super) fn is_folder(entry: &DirEntry) -> bool {
    entry.file_type().is_some_and(|kind| kind.is_dir())
}

/// The path of a file or folder below `root`, as an answer shows it.
pub(super) fn below<'a>(root: &Path, path: &'a Path) -> &'a Path {
    path.strip_prefix(root).unwrap_or(path)
}

/// What the walk could not read, and why. `None` for an entry that is gone by now, and for a line of an ignore file
/// that is no pattern: neither says anything about the result.
pub(super) fn unreadable(error: Error) -> Option<(PathBuf, io::Error)> {
    let mut path = PathBuf::new();
    let mut error = error;
    loop {
        error = match error {
            Error::WithDepth { err, .. } => *err,
            Error::WithPath { path: named, err } => {
                path = named;
                *err
            }
            Error::Io(error) if error.kind() == io::ErrorKind::NotFound => return None,
            Error::Io(error) => return Some((path, error)),
            _ => return None,
        }
    }
}
