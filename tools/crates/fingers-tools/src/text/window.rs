//! The lines of a window, picked from a file that is read in pieces.

use super::decode::Decoder;
use super::notes::{ReadWindow, SelectedLines, lines_between};
use super::truncate::{TextLimits, truncate_head};

/// Takes the bytes of a text file piece by piece and keeps only what an answer of `read` can show.
///
/// Invariants:
///
/// - It holds at most the byte limit of the answer, a few bytes and one decoded piece, whatever the size of the file
///   and of its lines.
/// - What it selects is what [`SelectedLines::of`] selects from the whole text, except that `total_lines` and
///   `total_bytes` of `shown` count only the kept part.
#[derive(Clone, Debug)]
pub struct WindowReader<'a> {
    window: ReadWindow<'a>,
    limits: TextLimits,
    /// The number of the first line of the window, from 0.
    first: usize,
    /// The line feeds of the file so far.
    line_feeds: usize,
    decoder: Decoder,
    /// The text of the last piece, kept only for its memory.
    piece: String,
    /// The start of the window.
    kept: String,
    first_line_bytes: usize,
    first_line_ended: bool,
}

impl<'a> WindowReader<'a> {
    /// Starts before the first byte of the file.
    pub fn new(window: ReadWindow<'a>, limits: TextLimits) -> Self {
        Self {
            window,
            limits,
            first: window.first(),
            line_feeds: 0,
            decoder: Decoder::with_mark(),
            piece: String::new(),
            kept: String::new(),
            first_line_bytes: 0,
            first_line_ended: false,
        }
    }

    /// Takes the next bytes of the file. They may end inside a character.
    pub fn append(&mut self, bytes: &[u8]) {
        let mut rest = bytes;
        // A line feed is never a part of another character, so lines can be skipped before they are decoded.
        while self.line_feeds < self.first {
            let Some(at) = rest.iter().position(|&byte| byte == b'\n') else {
                return;
            };
            self.line_feeds += 1;
            rest = &rest[at + 1..];
        }
        self.line_feeds += rest.iter().filter(|&&byte| byte == b'\n').count();
        if self.has_enough() {
            return;
        }
        let mut piece = std::mem::take(&mut self.piece);
        piece.clear();
        self.decoder.decode(rest, &mut piece);
        self.keep(&piece);
        self.piece = piece;
    }

    /// Ends the file. A character that never got its last bytes becomes one U+FFFD.
    pub fn finish(&mut self) {
        let mut last = String::new();
        self.decoder.finish(&mut last);
        self.keep(&last);
    }

    /// The lines of the window within the limits.
    pub fn selected(&self) -> SelectedLines<'_> {
        let total_lines = self.line_feeds + 1;
        let lines = self.window.lines_of(total_lines);
        let count = lines.end.saturating_sub(lines.start);
        SelectedLines {
            total_lines,
            first_line_bytes: if count == 0 { 0 } else { self.first_line_bytes },
            shown: truncate_head(lines_between(&self.kept, 0, count), self.limits),
        }
    }

    /// Nothing that comes can change the answer, apart from the number of lines.
    ///
    /// Two bytes over the limit are needed: one may be a line feed that ends the last line that fits, and the other
    /// proves that something follows it.
    fn has_enough(&self) -> bool {
        self.first_line_ended && self.is_full()
    }

    fn is_full(&self) -> bool {
        self.kept.len() >= self.limits.max_bytes.saturating_add(2)
    }

    fn keep(&mut self, piece: &str) {
        if !self.first_line_ended {
            let end = piece.find('\n');
            self.first_line_ended = end.is_some();
            self.first_line_bytes += end.unwrap_or(piece.len());
        }
        if !self.is_full() {
            self.kept.push_str(piece);
        }
    }
}

#[cfg(test)]
mod tests {
    use proptest::collection::vec;
    use proptest::prelude::*;

    use super::*;

    fn number() -> impl Strategy<Value = Option<f64>> {
        prop_oneof![
            Just(None),
            (-4_i32..12).prop_map(|n| Some(f64::from(n))),
            (-40_i32..120).prop_map(|n| Some(f64::from(n) / 10.0)),
        ]
    }

    proptest! {
        #[test]
        fn a_file_in_pieces_gives_the_lines_of_the_whole_file(
            pieces in vec(
                vec(prop_oneof![3 => Just(b'\n'), 4 => Just(b'a'), 1 => Just(0xe2), 1 => Just(0x82), 1 => Just(0xac),
                    1 => any::<u8>()], 0..14),
                0..8,
            ),
            mark in any::<bool>(),
            offset in number(),
            limit in number(),
            max_lines in 1_usize..6,
            max_bytes in 1_usize..20,
        ) {
            let mut pieces = pieces;
            if mark {
                pieces.insert(0, "\u{feff}".into());
            }
            let window = ReadWindow { path: "a.txt", offset, limit };
            let limits = TextLimits { max_lines, max_bytes };
            let mut reader = WindowReader::new(window, limits);
            pieces.iter().for_each(|piece| reader.append(piece));
            reader.finish();
            let found = reader.selected();

            let whole = pieces.concat();
            let whole = String::from_utf8_lossy(&whole);
            let expected = SelectedLines::of(&whole, &window, limits);
            prop_assert_eq!(found.total_lines, expected.total_lines);
            prop_assert_eq!(found.first_line_bytes, expected.first_line_bytes);
            prop_assert_eq!(found.shown.content, expected.shown.content);
            prop_assert_eq!(found.shown.cut_by, expected.shown.cut_by);
            prop_assert_eq!(found.shown.shown_lines, expected.shown.shown_lines);
            prop_assert_eq!(found.shown.first_line_too_long, expected.shown.first_line_too_long);
        }
    }

    #[test]
    fn a_large_file_leaves_little_in_memory() {
        let limits = TextLimits {
            max_lines: 10,
            max_bytes: 100,
        };
        let window = ReadWindow {
            path: "a.txt",
            offset: Some(3.0),
            limit: None,
        };
        let mut reader = WindowReader::new(window, limits);
        for _ in 0..10_000 {
            reader.append(b"one line of the file\n");
        }
        reader.finish();
        assert!(reader.kept.len() < 200);
        assert_eq!(reader.selected().total_lines, 10_001);
    }
}
