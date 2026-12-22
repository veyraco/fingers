//! Recognises the pictures that a model can look at, by their first bytes.
//!
//! The name of a file says nothing here: a text file called `a.png` is read as text.

use std::ops::Range;

use crate::text::{fill, frozen};

/// How many of the first bytes decide.
pub(super) const HEAD_BYTES: usize = 4100;

/// What the note says when a picture is larger than the call allows. The old tool said it when it could not make the
/// picture small enough.
pub(super) const TOO_LARGE: &str = "[Image omitted: could not be resized below the inline image size limit.]";

/// What the note says for a format that no model takes. The old tool said it when it could not convert the picture.
pub(super) const NO_INLINE_FORMAT: &str =
    "[Image omitted: could not be converted to a supported inline image format.]";

const PNG_SIGNATURE: &[u8] = b"\x89PNG\r\n\x1a\n";

/// A format that `read` recognises.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum Format {
    Jpeg,
    Png,
    Gif,
    Webp,
    /// No model takes it, and this library converts nothing.
    Bmp,
}

impl Format {
    /// The media type of the format.
    pub(super) fn media_type(self) -> &'static str {
        match self {
            Self::Jpeg => "image/jpeg",
            Self::Png => "image/png",
            Self::Gif => "image/gif",
            Self::Webp => "image/webp",
            Self::Bmp => "image/bmp",
        }
    }

    /// Finds the format of a file from its first bytes. `None` means that the file is read as text.
    pub(super) fn of(head: &[u8]) -> Option<Self> {
        let head = &head[..head.len().min(HEAD_BYTES)];
        if head.starts_with(b"\xff\xd8\xff") {
            // The fourth byte f7 is lossless JPEG, which nothing shows.
            (head.get(3) != Some(&0xf7)).then_some(Self::Jpeg)
        } else if head.starts_with(PNG_SIGNATURE) {
            (is_png(head) && !is_animated(head)).then_some(Self::Png)
        } else if head.starts_with(b"GIF87a") || head.starts_with(b"GIF89a") {
            Some(Self::Gif)
        } else if head.starts_with(b"RIFF") && has(head, 8, b"WEBP") {
            Some(Self::Webp)
        } else {
            is_bmp(head).then_some(Self::Bmp)
        }
    }
}

/// The text beside a picture that the model gets.
pub(super) fn note(format: Format) -> String {
    fill(
        frozen!("read/image_note.txt"),
        &[("mime_type", &format.media_type())],
    )
}

/// The text in place of a picture that the model does not get.
pub(super) fn note_without(format: Format, reason: &str) -> String {
    fill(
        frozen!("read/image_note_failed.txt"),
        &[("mime_type", &format.media_type()), ("message", &reason)],
    )
}

fn has(bytes: &[u8], at: usize, text: &[u8]) -> bool {
    bytes.get(at..).is_some_and(|rest| rest.starts_with(text))
}

/// The first chunk is a header of the right size.
fn is_png(head: &[u8]) -> bool {
    big_endian(head, PNG_SIGNATURE.len()) == Some(13) && has(head, 12, b"IHDR")
}

/// A PNG with an animation has the chunk `acTL` before its picture data.
fn is_animated(head: &[u8]) -> bool {
    let mut at = PNG_SIGNATURE.len();
    while let Some(length) = big_endian(head, at) {
        if has(head, at + 4, b"acTL") {
            return true;
        }
        if has(head, at + 4, b"IDAT") {
            return false;
        }
        // The length, the name and the check sum around the data have 4 bytes each.
        at = at.saturating_add(length as usize).saturating_add(12);
    }
    false
}

/// `BM` alone also starts many texts, so the numbers of the header have to make sense.
fn is_bmp(head: &[u8]) -> bool {
    if !head.starts_with(b"BM") {
        return false;
    }
    let long = |at| little_endian(head, at..at + 4);
    let short = |at| little_endian(head, at..at + 2);
    let (Some(file_size), Some(pixels_at), Some(header_size)) = (long(2), long(10), long(14)) else {
        return false;
    };
    let fits = u64::from(pixels_at) >= 14 + u64::from(header_size)
        && (file_size == 0 || (file_size >= 26 && pixels_at < file_size));
    let colours_at = match header_size {
        12 => 22,
        40..=124 => 26,
        _ => return false,
    };
    fits && short(colours_at) == Some(1) && matches!(short(colours_at + 2), Some(1 | 4 | 8 | 16 | 24 | 32))
}

fn big_endian(bytes: &[u8], at: usize) -> Option<u32> {
    let number = bytes.get(at..)?.first_chunk::<4>()?;
    Some(u32::from_be_bytes(*number))
}

fn little_endian(bytes: &[u8], range: Range<usize>) -> Option<u32> {
    let number = bytes.get(range)?;
    Some(
        number
            .iter()
            .rev()
            .fold(0, |sum, &byte| (sum << 8) | u32::from(byte)),
    )
}

#[cfg(test)]
mod tests {
    use proptest::prelude::*;

    use super::*;

    fn png(chunks: &[&[u8]]) -> Vec<u8> {
        let mut file = PNG_SIGNATURE.to_vec();
        for name in std::iter::once(&b"IHDR"[..]).chain(chunks.iter().copied()) {
            let data = if name == b"IHDR" { 13_u32 } else { 8 };
            file.extend(data.to_be_bytes());
            file.extend(name);
            file.extend(vec![0; data as usize + 4]);
        }
        file
    }

    fn bmp(header_size: u32, bits: u16) -> Vec<u8> {
        let mut file = b"BM".to_vec();
        file.extend(200_u32.to_le_bytes());
        file.extend([0; 4]);
        file.extend((14 + header_size).to_le_bytes());
        file.extend(header_size.to_le_bytes());
        file.extend(vec![0; if header_size == 12 { 4 } else { 8 }]);
        file.extend(1_u16.to_le_bytes());
        file.extend(bits.to_le_bytes());
        file
    }

    #[test]
    fn the_first_bytes_decide_the_format() {
        let found = [
            (b"\xff\xd8\xff\xe0".to_vec(), Some(Format::Jpeg)),
            (b"\xff\xd8\xff\xf7".to_vec(), None),
            (png(&[b"IDAT"]), Some(Format::Png)),
            (png(&[b"acTL", b"IDAT"]), None),
            (png(&[b"IDAT", b"acTL"]), Some(Format::Png)),
            (PNG_SIGNATURE.to_vec(), None),
            (b"GIF89a".to_vec(), Some(Format::Gif)),
            (b"RIFF\0\0\0\0WEBPVP8 ".to_vec(), Some(Format::Webp)),
            (b"RIFF\0\0\0\0WAVE".to_vec(), None),
            (bmp(40, 24), Some(Format::Bmp)),
            (bmp(12, 8), Some(Format::Bmp)),
            (bmp(40, 7), None),
            (b"BMW builds cars, and this is only a text.".to_vec(), None),
        ];
        for (head, format) in found {
            assert_eq!(Format::of(&head), format, "{head:?}");
        }
    }

    proptest! {
        #[test]
        fn no_file_breaks_the_check(
            start in prop_oneof![Just(PNG_SIGNATURE), Just(&b"BM"[..]), Just(&b"RIFF"[..]), Just(&b""[..])],
            rest in any::<Vec<u8>>(),
        ) {
            let _ = Format::of(&[start, &rest].concat());
        }
    }
}
