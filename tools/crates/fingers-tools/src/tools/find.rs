//! `find`: the files and folders whose name or path matches a pattern.

use std::borrow::Cow;
use std::path::{Path, PathBuf};

use globset::{GlobBuilder, GlobSet, GlobSetBuilder};
use ignore::overrides::Override;

use super::cursor;
use super::stop::Failure;
use super::walk::{WalkOptions, below, is_folder, walk};
use super::{Site, page};
use crate::args::FindArgs;
use crate::protocol::ToolOutput;
use crate::search_format::{DEFAULT_PATHS, ResultLimit, format_paths};

pub(super) fn run(args: &FindArgs<'_>, site: &Site<'_>) -> Result<ToolOutput, Failure> {
    let start = site.start(args.path)?;
    // The recorded answers hold the words of `fd`, the program that the old tool called.
    if !start.real.is_dir() {
        return Err(Failure::Told(format!(
            "[fd error]: Search path '{}' is not a directory.\n[fd error]: No valid search paths given.",
            start.named.display()
        )));
    }
    let pattern = Pattern::new(args.pattern, &start.named)
        .map_err(|error| Failure::Told(format!("[fd error]: {error}")))?;
    let in_repository = start.real.ancestors().any(|folder| folder.join(".git").exists());
    // An empty cursor is none.
    let after = args.after.filter(|after| !after.is_empty());
    let options = WalkOptions {
        own_ignore_file: ".fdignore",
        require_git: in_repository,
        overrides: Override::empty(),
        after: after.map(str::to_owned),
    };

    let mut stopped = Ok(());
    let found = walk(site, &start.real, options)?.map_while(|entry| {
        stopped = site.stop.check();
        stopped.is_ok().then_some(entry)
    });
    // A folder that cannot be read has no entries, like for `fd`. The walk begins with the start itself.
    let paths = found
        .filter_map(Result::ok)
        .filter(|entry| entry.depth() > 0)
        .filter_map(|entry| {
            let path = below(&start.real, entry.path());
            let is_behind = after.is_none_or(|row| cursor::compare(path, row).is_gt());
            (is_behind && pattern.matches(path)).then(|| {
                let slash = if is_folder(&entry) { "/" } else { "" };
                format!("{}{slash}", path.display())
            })
        });
    let limit = ResultLimit::new(args.limit, DEFAULT_PATHS);
    let found = format_paths(limit, site.request.limits.max_bytes.get() as usize, paths);
    stopped?;
    Ok(page(found, after))
}

/// A pattern of `find`.
///
/// - Without a slash it is about the name, in any folder.
/// - With one it is about the path from the start of the search, or about the whole path when it is absolute.
/// - Without a capital letter it ignores case.
struct Pattern {
    /// `None` matches everything: the empty pattern.
    globs: Option<GlobSet>,
    subject: Subject,
}

enum Subject {
    Name,
    PathBelowStart,
    /// The start of the search as the call named it. An absolute pattern is written with that name.
    WholePath(PathBuf),
}

impl Pattern {
    fn new(written: &str, start: &Path) -> Result<Self, globset::Error> {
        let mut pattern = written;
        while let Some(rest) = pattern.strip_prefix("./") {
            pattern = rest;
        }
        let glob = GlobBuilder::new(pattern)
            .literal_separator(true)
            .case_insensitive(pattern == pattern.to_lowercase())
            .build()?;
        let globs = GlobSetBuilder::new().add(glob).build()?;
        Ok(Self {
            globs: (!pattern.is_empty()).then_some(globs),
            subject: if pattern.starts_with('/') {
                Subject::WholePath(start.to_owned())
            } else if pattern.contains('/') {
                Subject::PathBelowStart
            } else {
                Subject::Name
            },
        })
    }

    /// Checks an entry by its path from the start of the search.
    fn matches(&self, path: &Path) -> bool {
        let subject = match &self.subject {
            Subject::Name => Cow::Borrowed(Path::new(path.file_name().unwrap_or_default())),
            Subject::PathBelowStart => Cow::Borrowed(path),
            Subject::WholePath(start) => Cow::Owned(start.join(path)),
        };
        self.globs
            .as_ref()
            .is_none_or(|globs| globs.is_match(subject.as_ref()))
    }
}
