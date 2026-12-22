//! Recognises the pictures that a model can look at, by their first bytes, and reads their size.
//!
//! The name of a file says nothing here: a text file called `a.png` is read as text. No picture is decoded. The size
//! comes out of the header, and anybody can write that file, so every read is checked against its length.

use std::ops::Range;

use crate::text::{fill, frozen};

/// How many of the first bytes decide.
pub(super) const HEAD_BYTES: usize = 4100;

/// What the note says when a picture has too many bytes or pixels, or a size that cannot be read. The old tool said it
/// when it could not make the picture small enough.
pub(super) const TOO_LARGE: &str = frozen!("read/image_omitted_size.txt");

/// What the note says for a format that no model takes. The old tool said it when it could not convert the picture.
pub(super) const NO_INLINE_FORMAT: &str = frozen!("read/image_omitted_format.txt");

/// The longest side of a picture that is sent, in pixels. The Claude API refuses a larger one, and because a picture
/// stays in the conversation, it would refuse every later request of the run too (DV-62).
const MAX_SIDE: u32 = 8_000;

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

/// Reports whether both sides of a picture are within the limit. A side of zero and a size that cannot be read are not.
pub(super) fn is_sendable(format: Format, file: &[u8]) -> bool {
    let Some(sides) = size(format, file) else {
        return false;
    };
    sides.iter().all(|side| (1..=MAX_SIDE).contains(side))
}

/// The width and the height of a picture in pixels, as its header says them.
fn size(format: Format, file: &[u8]) -> Option<[u32; 2]> {
    match format {
        Format::Jpeg => jpeg_size(file),
        // The chunk `IHDR` comes first.
        Format::Png => Some([big_endian(file, 16)?, big_endian(file, 20)?]),
        // The logical screen.
        Format::Gif => Some([little_endian(file, 6..8)?, little_endian(file, 8..10)?]),
        Format::Webp => webp_size(file),
        // It is never sent.
        Format::Bmp => None,
    }
}

/// Goes from segment to segment to the first frame header. Every step moves forward, so the search ends.
fn jpeg_size(file: &[u8]) -> Option<[u32; 2]> {
    let mut rest = file.strip_prefix(b"\xff\xd8")?;
    loop {
        // At least one ff stands before the number of a marker, and any number of them may.
        rest = rest.strip_prefix(b"\xff")?;
        let number_at = rest.iter().position(|&byte| byte != 0xff)?;
        let marker = rest[number_at];
        rest = &rest[number_at + 1..];
        match marker {
            // These have no length.
            0x01 | 0xd0..=0xd7 => continue,
            // No marker, or the start, the end or a scan of a picture: no frame header can follow.
            0x00 | 0xd8..=0xda => return None,
            _ => {}
        }
        // The length counts its own two bytes.
        let length = big_endian_short(rest, 0)? as usize;
        let (segment, after) = rest.split_at_checked(length)?;
        if length < 2 {
            return None;
        }
        // c4, c8 and cc lie between the numbers of the frame headers and are none.
        if matches!(marker, 0xc0..=0xcf) && !matches!(marker, 0xc4 | 0xc8 | 0xcc) {
            // After the length comes one byte with the precision, and the height stands before the width.
            return Some([big_endian_short(segment, 5)?, big_endian_short(segment, 3)?]);
        }
        rest = after;
    }
}

/// The first chunk says which of the three kinds the file is. Its data begin at byte 20.
fn webp_size(file: &[u8]) -> Option<[u32; 2]> {
    match file.get(12..16)? {
        // Three bytes about the frame and a start code. The two highest bits of a side ask for scaling.
        b"VP8 " if has(file, 23, b"\x9d\x01\x2a") => {
            let side = |range| Some(little_endian(file, range)? & 0x3fff);
            Some([side(26..28)?, side(28..30)?])
        }
        // A signature, and then 14 bits for each side less one.
        b"VP8L" if has(file, 20, b"\x2f") => {
            let sides = little_endian(file, 21..25)?;
            Some([(sides & 0x3fff) + 1, ((sides >> 14) & 0x3fff) + 1])
        }
        // Four bytes of flags, and then 24 bits for each side less one.
        b"VP8X" => {
            let side = |range| Some(little_endian(file, range)? + 1);
            Some([side(24..27)?, side(27..30)?])
        }
        _ => None,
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

fn big_endian_short(bytes: &[u8], at: usize) -> Option<u32> {
    let number = bytes.get(at..)?.first_chunk::<2>()?;
    Some(u16::from_be_bytes(*number).into())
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

    /// The start of a WebP file, up to the data of its first chunk.
    fn webp(chunk: &[u8; 4], data: &[&[u8]]) -> Vec<u8> {
        [b"RIFF\0\0\0\0WEBP".as_slice(), chunk, &[0; 4], &data.concat()].concat()
    }

    /// A segment of a JPEG with its marker and its length.
    fn segment(marker: u8, data: &[u8]) -> Vec<u8> {
        let length = data.len() as u16 + 2;
        [[0xff, marker].as_slice(), &length.to_be_bytes(), data].concat()
    }

    /// The data of a frame header.
    fn frame(width: u32, height: u32) -> Vec<u8> {
        let (width, height) = ((width as u16).to_be_bytes(), (height as u16).to_be_bytes());
        [[8].as_slice(), &height, &width, &[1, 1, 0x11, 0]].concat()
    }

    /// One picture of each kind. Each file ends with the last byte of the header that says the size.
    fn pictures(width: u32, height: u32) -> [(&'static str, Format, Vec<u8>); 6] {
        let [short_width, short_height] = [width, height].map(|side| (side as u16).to_le_bytes());
        let [less_width, less_height] = [width - 1, height - 1].map(u32::to_le_bytes);
        let bits = (width - 1) | ((height - 1) << 14);
        let png = [
            PNG_SIGNATURE,
            b"\0\0\0\x0dIHDR",
            &width.to_be_bytes(),
            &height.to_be_bytes(),
        ];
        let jpeg = [
            b"\xff\xd8".to_vec(),
            segment(0xe1, &[0xff; 65_533]),
            segment(0xc2, &frame(width, height)),
        ];
        let lossy = [b"\0\0\0\x9d\x01\x2a".as_slice(), &short_width, &short_height];
        let gif = [b"GIF89a".as_slice(), &short_width, &short_height];
        let lossless = [b"\x2f".as_slice(), &bits.to_le_bytes()];
        let extended = [b"\0\0\0\0".as_slice(), &less_width[..3], &less_height[..3]];
        [
            ("png", Format::Png, png.concat()),
            ("jpeg", Format::Jpeg, jpeg.concat()),
            ("gif", Format::Gif, gif.concat()),
            ("webp, lossy", Format::Webp, webp(b"VP8 ", &lossy)),
            ("webp, lossless", Format::Webp, webp(b"VP8L", &lossless)),
            ("webp, extended", Format::Webp, webp(b"VP8X", &extended)),
        ]
    }

    #[test]
    fn a_picture_is_sent_up_to_8000_pixels_on_each_side() {
        for (width, height, is_sent) in [
            (1, 1, true),
            (8_000, 1, true),
            (3, 8_000, true),
            (8_000, 8_000, true),
            (8_001, 1, false),
            (1, 8_001, false),
        ] {
            for (kind, format, file) in pictures(width, height) {
                assert_eq!(size(format, &file), Some([width, height]), "{kind}");
                assert_eq!(is_sendable(format, &file), is_sent, "{kind} {width} x {height}");
            }
        }
    }

    #[test]
    fn a_picture_whose_header_is_cut_is_not_sent() {
        for (kind, format, file) in pictures(5, 7) {
            for end in 0..file.len() {
                assert!(!is_sendable(format, &file[..end]), "{kind} with {end} bytes");
            }
            assert!(is_sendable(format, &file), "{kind}");
        }
    }

    #[test]
    fn a_picture_without_a_size_is_not_sent() {
        let gif = |sides: [u8; 4]| [b"GIF89a".as_slice(), &sides].concat();
        assert!(!is_sendable(Format::Gif, &gif([0, 0, 1, 0])));
        assert!(!is_sendable(Format::Gif, &gif([1, 0, 0, 0])));
        // A frame that builds on others has no size, and so has a chunk of another kind.
        assert!(!is_sendable(Format::Webp, &webp(b"VP8 ", &[&[1; 10]])));
        assert!(!is_sendable(Format::Webp, &webp(b"VP8L", &[&[0; 5]])));
        assert!(!is_sendable(Format::Webp, &webp(b"ICCP", &[&[1; 10]])));
    }

    #[test]
    fn the_size_of_a_jpeg_is_in_its_first_frame_header() {
        let size_after = |parts: &[&[u8]]| {
            let start = [b"\xff\xd8".as_slice(), &parts.concat()].concat();
            size(Format::Jpeg, &[start, segment(0xc0, &frame(5, 7))].concat())
        };
        let found = Some([5, 7]);
        assert_eq!(size_after(&[]), found);
        // Filling, markers without a length, and tables whose numbers lie between those of the frame headers.
        assert_eq!(size_after(&[b"\xff\xff\xff"]), found);
        assert_eq!(size_after(&[b"\xff\x01\xff\xd0\xff\xff\xd7"]), found);
        for table in [0xc4, 0xc8, 0xcc, 0xdb, 0xfe] {
            assert_eq!(size_after(&[&segment(table, &frame(1, 1))]), found, "{table:x}");
        }
        // A later frame header does not count.
        assert_eq!(size_after(&[&segment(0xcf, &frame(9_000, 1))]), Some([9_000, 1]));
        // A length that is too short, a scan or the end before a frame header, and bytes between two segments.
        for broken in [
            &b"\xff\xe0\0\0"[..],
            b"\xff\xe0\0\x01",
            b"\xff\xda",
            b"\xff\xd9",
            b"\xff\0",
            b"\0",
        ] {
            assert_eq!(size_after(&[broken]), None, "{broken:x?}");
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

        #[test]
        fn no_file_breaks_the_search_for_its_size(
            kind in 0..6_usize,
            kept in any::<prop::sample::Index>(),
            // Markers are rare among random bytes, so many of these are one.
            rest in prop::collection::vec(prop_oneof![Just(0xff_u8), Just(0_u8), 0xc0..=0xe1_u8, any::<u8>()], 0..200),
        ) {
            let (_, format, file) = pictures(5, 7)[kind].clone();
            let file = [&file[..kept.index(file.len())], &rest].concat();
            for format in [format, Format::Jpeg, Format::Png, Format::Gif, Format::Webp, Format::Bmp] {
                let _ = is_sendable(format, &file);
            }
            let _ = is_sendable(Format::Jpeg, &[b"\xff\xd8".as_slice(), &rest].concat());
        }
    }
}
