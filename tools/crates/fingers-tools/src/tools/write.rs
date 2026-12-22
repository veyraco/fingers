//! `write`: creates a file or replaces all of it.

use std::io;
use std::path::{Path, PathBuf};

use rustix::fs::OFlags;
use rustix::io::Errno;

use super::disk::{Folder, hash_of, replace_content, told};
use super::lock::hold;
use super::stop::Failure;
use super::{Site, file_facts, first};
use crate::args::WriteArgs;
use crate::policy::{AllowedPath, Spelling};
use crate::protocol::ToolOutput;
use crate::text::fill;

/// `conformance/texts/tools/write/success.txt` should hold this text and holds only the word `text`, so it is taken
/// from the recorded answers of `conformance/tools/write.json`.
const SUCCESS: &str = "Successfully wrote to {{path}}";

pub(super) fn run(args: &WriteArgs<'_>, site: &Site<'_>) -> Result<ToolOutput, Failure> {
    let path = first(site.files(args.path, Spelling::Exact, real_path)?)?;
    let _held = hold(&path.real, &site.stop)?;
    // From here on something changes, so nothing stops the call any more.
    site.stop.check()?;
    let folder = parent_of(&path)?;
    let opening = |error: &io::Error| told(error, "open", Some(&path.named));
    // Without TRUNCATE: a file that turns out to be a pipe or a device is not touched.
    let name = Path::new(path.real.file_name().unwrap_or_default());
    let mut file = folder
        .file(name, OFlags::WRONLY | OFlags::CREATE)
        .map_err(|error| opening(&error))?;
    let content = args.content.as_bytes();
    replace_content(&mut file, content).map_err(|error| told(&error, "write", None))?;
    Ok(ToolOutput {
        details: file_facts(hash_of(content), content.len() as u64),
        ..ToolOutput::ok(fill(SUCCESS, &[("path", &args.path)]))
    })
}

/// Like [`Path::canonicalize`], but a path below a file is only a path that does not exist. The policy then checks the
/// file, and making the folder says what is wrong.
fn real_path(path: &Path) -> io::Result<PathBuf> {
    path.canonicalize().map_err(|error| match error.kind() {
        io::ErrorKind::NotADirectory => io::ErrorKind::NotFound.into(),
        _ => error,
    })
}

/// Opens the folder of the file, and makes it first when it is missing.
fn parent_of(path: &AllowedPath) -> Result<Folder, Failure> {
    let (Some(real), Some(named)) = (path.real.parent(), path.named.parent()) else {
        return Err(told(&Errno::ISDIR.into(), "open", Some(&path.named)));
    };
    Folder::open_or_make(real).map_err(|error| {
        // Node.js reports a file in the place of the folder as existing, and one further up as no folder.
        let is_file = error.kind() == io::ErrorKind::NotADirectory && real.symlink_metadata().is_ok();
        let error = if is_file { Errno::EXIST.into() } else { error };
        told(&error, "mkdir", Some(named))
    })
}
