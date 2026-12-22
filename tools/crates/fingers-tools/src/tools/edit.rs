//! `edit`: replaces texts in a file.

use std::io;

use rustix::fs::OFlags;

use super::disk::{code_of, hash_of, open, read_pieces, replace_content, text_of, told};
use super::lock::hold;
use super::stop::Failure;
use super::{Site, file_facts};
use crate::args::EditArgs;
use crate::edit::apply_edits;
use crate::protocol::{Details, ToolOutput};
use crate::text::{fill, frozen};

/// The answer for a file that is not UTF-8. As text it would lose every such byte, also far from the edit.
/// `docs/notes/proposal-FX-23-4.md` proposes the text and the refusal.
const NOT_UTF8: &str =
    "Could not edit file: {{path}}. The file is not valid UTF-8 text. The file was not changed.";

pub(super) fn run(args: &EditArgs<'_>, site: &Site<'_>) -> Result<ToolOutput, Failure> {
    let path = site.file(args.path)?;
    // From reading to writing nobody else may change the file, or the other change would be lost.
    let _held = hold(&path.real, &site.stop)?;
    let mut file =
        open(&path.real, OFlags::RDWR).map_err(|error| Failure::Told(not_opened(&error, args.path)))?;
    let mut original = Vec::new();
    read_pieces(&mut file, &site.stop, |piece| original.extend_from_slice(piece))?;
    let text =
        std::str::from_utf8(&original).map_err(|_| Failure::Told(fill(NOT_UTF8, &[("path", &args.path)])))?;
    let edited = apply_edits(text, &args.edits, args.path)?;
    site.stop.check()?;
    let content = edited.content.as_bytes();
    replace_content(&mut file, content).map_err(|error| told(&error, "write", None))?;
    Ok(ToolOutput {
        details: Details {
            diff: Some(edited.diff),
            diff_truncated: edited.diff_truncated,
            first_changed_line: edited.first_changed_line.map(|line| line as u64),
            ..file_facts(hash_of(content), content.len() as u64)
        },
        ..ToolOutput::ok(edited.text)
    })
}

fn not_opened(error: &io::Error, path: &str) -> String {
    if error.kind() == io::ErrorKind::IsADirectory {
        return text_of(error, "read", None);
    }
    let reason = match code_of(error) {
        Some(code) => fill(frozen!("edit/error_code.txt"), &[("code", &code)]),
        None => error.to_string(),
    };
    fill(
        frozen!("edit/error_access.txt"),
        &[("path", &path), ("error", &reason)],
    )
}
