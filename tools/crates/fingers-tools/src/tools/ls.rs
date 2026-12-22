//! `ls`: the names in a folder.

use std::ffi::{CString, OsStr};
use std::io;
use std::os::unix::ffi::OsStrExt;

use icu_collator::options::CollatorOptions;
use icu_collator::{Collator, CollatorBorrowed};
use rustix::fs::FileType;

use super::disk::{Folder, text_of};
use super::stop::Failure;
use super::{Site, listing};
use crate::args::LsArgs;
use crate::protocol::ToolOutput;
use crate::search_format::{DEFAULT_ENTRIES, ResultLimit, format_entries};
use crate::text::{fill, frozen};

struct Entry {
    name: CString,
    /// The name as the answer shows it.
    text: String,
    /// What the order goes by.
    key: String,
    kind: FileType,
}

pub(super) fn run(args: &LsArgs<'_>, site: &Site<'_>) -> Result<ToolOutput, Failure> {
    let path = site.start(args.path)?;
    let named = path.named.display();
    let folder = Folder::open(&path.real).map_err(|error| {
        let text = match error.kind() {
            io::ErrorKind::NotFound => fill(frozen!("ls/error_path.txt"), &[("path", &named)]),
            io::ErrorKind::NotADirectory => fill(frozen!("ls/error_not_directory.txt"), &[("path", &named)]),
            _ => not_read(&error, &path.named),
        };
        Failure::Told(text)
    })?;
    let mut entries = entries_of(&folder, site, &path.named)?;
    sort(&mut entries);

    let mut stopped = Ok(());
    let shown = entries.iter().filter_map(|entry| {
        // A link has to be followed to know what it leads to. One that leads nowhere is left out.
        let is_folder = match entry.kind {
            FileType::Symlink | FileType::Unknown => folder.has_folder(&entry.name).ok()?,
            kind => kind.is_dir(),
        };
        let slash = if is_folder { "/" } else { "" };
        Some(format!("{}{slash}", entry.text))
    });
    let shown = shown.map_while(|entry| {
        stopped = site.stop.check();
        stopped.is_ok().then_some(entry)
    });
    let limits = &site.request.limits;
    let found = format_entries(
        ResultLimit::new(args.limit, DEFAULT_ENTRIES),
        limits.max_bytes.get() as usize,
        shown,
    );
    stopped?;
    Ok(listing(found))
}

fn entries_of(folder: &Folder, site: &Site<'_>, named: &std::path::Path) -> Result<Vec<Entry>, Failure> {
    let failed = |error: io::Error| Failure::Told(not_read(&error, named));
    let mut entries = Vec::new();
    for entry in folder.list().map_err(failed)? {
        site.stop.check()?;
        let entry = entry.map_err(|error| failed(error.into()))?;
        let name = entry.file_name();
        if [c".", c".."].contains(&name) {
            continue;
        }
        let text = OsStr::from_bytes(name.to_bytes()).to_string_lossy().into_owned();
        entries.push(Entry {
            name: name.to_owned(),
            key: text.to_lowercase(),
            text,
            kind: entry.file_type(),
        });
    }
    Ok(entries)
}

fn not_read(error: &io::Error, named: &std::path::Path) -> String {
    let message = text_of(error, "scandir", Some(named));
    fill(frozen!("ls/error_read.txt"), &[("message", &message)])
}

/// Sorts like a dictionary, without a difference between upper and lower case: the root order of Unicode.
fn sort(entries: &mut [Entry]) {
    // The data of the root order is a part of the program. Without it the order of the characters would remain.
    let collator: Option<CollatorBorrowed<'static>> =
        Collator::try_new(Default::default(), CollatorOptions::default()).ok();
    entries.sort_by(|a, b| {
        let by_key = match &collator {
            Some(collator) => collator.compare(&a.key, &b.key),
            None => a.key.cmp(&b.key),
        };
        by_key.then_with(|| a.text.cmp(&b.text))
    });
}
