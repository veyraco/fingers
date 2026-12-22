//! `read`: a part of a text file, or a picture.

use std::fs::File;
use std::io;

use rustix::fs::OFlags;

use super::disk::{open, read_pieces, text_of};
use super::image::{self, Format};
use super::stop::Failure;
use super::{Site, file_facts};
use crate::args::ReadArgs;
use crate::policy::{AllowedPath, Spelling};
use crate::protocol::{Image, ToolOutput};
use crate::text::{ReadWindow, TextLimits, WindowReader, read_text};

/// What is kept of the file while it is read.
enum Kept<'a> {
    /// The lines that the answer can show.
    Text(WindowReader<'a>),
    /// The whole picture, as long as it is small enough to be sent.
    Picture(Format, Option<Vec<u8>>),
}

/// Reads the file once from start to end. The hash and the number of lines need all of it, but no more of it stays in
/// memory than the answer can show.
pub(super) fn run(args: &ReadArgs<'_>, site: &Site<'_>) -> Result<ToolOutput, Failure> {
    let files = site.files(args.path, Spelling::Variants, |path| path.canonicalize())?;
    let mut file = open_first(&files)?;
    let limits = TextLimits::from(&site.request.limits);
    let max_image_bytes = site.request.limits.max_image_bytes.get() as usize;
    let window = ReadWindow {
        path: args.path,
        offset: args.offset,
        limit: args.limit,
    };

    let mut kept = None;
    let (hash, bytes) = read_pieces(&mut file, &site.stop, |piece| {
        // The first piece is longer than the head of a picture, or it is the whole file.
        let kept = kept.get_or_insert_with(|| match Format::of(piece) {
            Some(format) => Kept::Picture(format, (format != Format::Bmp).then(Vec::new)),
            None => Kept::Text(WindowReader::new(window, limits)),
        });
        match kept {
            Kept::Text(reader) => reader.append(piece),
            Kept::Picture(_, picture) => match picture {
                Some(data) if data.len() + piece.len() <= max_image_bytes => data.extend_from_slice(piece),
                _ => *picture = None,
            },
        }
    })?;

    let output = match kept.unwrap_or_else(|| Kept::Text(WindowReader::new(window, limits))) {
        Kept::Text(mut reader) => {
            reader.finish();
            let shown = read_text(&window, &reader.selected(), limits)?;
            ToolOutput {
                truncated: shown.truncated,
                ..ToolOutput::ok(shown.text)
            }
        }
        Kept::Picture(format, Some(data)) if image::is_sendable(format, &data) => ToolOutput {
            images: vec![Image {
                media_type: format.media_type().to_owned(),
                data,
            }],
            ..ToolOutput::ok(image::note(format))
        },
        Kept::Picture(Format::Bmp, None) => {
            ToolOutput::ok(image::note_without(Format::Bmp, image::NO_INLINE_FORMAT))
        }
        Kept::Picture(format, _) => ToolOutput {
            truncated: true,
            ..ToolOutput::ok(image::note_without(format, image::TOO_LARGE))
        },
    };
    Ok(ToolOutput {
        details: file_facts(hash, bytes),
        ..output
    })
}

/// Opens the first of the files that exists.
fn open_first(files: &[AllowedPath]) -> Result<File, Failure> {
    let mut missing = None;
    for path in files {
        match open(&path.real, OFlags::RDONLY) {
            Ok(file) => return Ok(file),
            // The answer names the file as the model wrote it, so the first error counts.
            Err(error) if error.kind() == io::ErrorKind::NotFound => {
                missing.get_or_insert((error, &path.named));
            }
            Err(error) if error.kind() == io::ErrorKind::IsADirectory => {
                return Err(Failure::Told(text_of(&error, "read", None)));
            }
            Err(error) => return Err(Failure::Told(text_of(&error, "access", Some(&path.named)))),
        }
    }
    let text = missing.map(|(error, named)| text_of(&error, "access", Some(named)));
    Err(Failure::Told(text.unwrap_or_default()))
}
