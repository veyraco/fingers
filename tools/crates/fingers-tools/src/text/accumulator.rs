//! The output of a command, kept in bounded memory while it arrives.

use super::decode::Decoder;
use super::truncate::{CutBy, TextLimits, Truncation, count_line_feeds, truncate_tail};

/// Takes the output of a command piece by piece and can always show its end.
///
/// It keeps only the last part of the text, at most a small multiple of the byte limit whatever the size of the
/// output, and counts the rest. It does no input or output itself: from the moment [`is_over_limit`] is true, its
/// owner has to keep the raw bytes in a file, the ones from before included.
///
/// Terminal codes and carriage returns stay in the text.
///
/// [`is_over_limit`]: Self::is_over_limit
#[derive(Clone, Debug)]
pub struct Accumulator {
    limits: TextLimits,
    decoder: Decoder,
    /// The end of the text.
    tail: String,
    /// `tail` starts where a line starts.
    tail_starts_a_line: bool,
    raw_bytes: usize,
    text_bytes: usize,
    line_feeds: usize,
    last_line_bytes: usize,
}

impl Accumulator {
    /// Starts with no output.
    pub fn new(limits: TextLimits) -> Self {
        Self {
            limits,
            decoder: Decoder::default(),
            tail: String::new(),
            tail_starts_a_line: true,
            raw_bytes: 0,
            text_bytes: 0,
            line_feeds: 0,
            last_line_bytes: 0,
        }
    }

    /// Takes the next bytes. They may end inside a character.
    pub fn append(&mut self, chunk: &[u8]) {
        self.raw_bytes += chunk.len();
        // A large piece is taken in parts, so that it cannot make the tail large.
        for part in chunk.chunks(self.kept_bytes()) {
            let before = self.tail.len();
            self.decoder.decode(part, &mut self.tail);
            self.count_from(before);
        }
    }

    /// Ends the output. A character that never got its last bytes becomes one U+FFFD.
    pub fn finish(&mut self) {
        let before = self.tail.len();
        self.decoder.finish(&mut self.tail);
        self.count_from(before);
    }

    /// The end of the output within the limits, with the counts of the whole output.
    pub fn snapshot(&self) -> Truncation<&str> {
        let whole_lines = match self.tail.split_once('\n') {
            // When the tail is only the end of one long line, that end is what there is to show.
            Some((_, rest)) if !self.tail_starts_a_line && !rest.is_empty() => rest,
            _ => &self.tail,
        };
        let mut shown = truncate_tail(whole_lines, self.limits);
        let over_bytes = self.text_bytes > self.limits.max_bytes;
        let is_cut = over_bytes || self.total_lines() > self.limits.max_lines;
        shown.cut_by = is_cut.then(|| {
            let by_total = if over_bytes { CutBy::Bytes } else { CutBy::Lines };
            shown.cut_by.unwrap_or(by_total)
        });
        shown.total_lines = self.total_lines();
        shown.total_bytes = self.text_bytes;
        shown
    }

    /// The output is larger than what a result shows, as raw bytes or as text.
    pub fn is_over_limit(&self) -> bool {
        self.raw_bytes.max(self.text_bytes) > self.limits.max_bytes
            || self.total_lines() > self.limits.max_lines
    }

    /// The size of the last line, or 0 when a line feed has ended it.
    pub fn last_line_bytes(&self) -> usize {
        self.last_line_bytes
    }

    /// The number of raw bytes so far.
    pub fn raw_bytes(&self) -> usize {
        self.raw_bytes
    }

    fn total_lines(&self) -> usize {
        self.line_feeds + usize::from(self.last_line_bytes > 0)
    }

    /// How much of the tail survives when it is shortened. Twice the byte limit, so that the part of a line at its
    /// start can be dropped and enough is left.
    fn kept_bytes(&self) -> usize {
        self.limits.max_bytes.saturating_mul(2).max(1)
    }

    /// Counts the text that was appended behind the first `before` bytes of the tail, then shortens the tail.
    fn count_from(&mut self, before: usize) {
        let added = &self.tail[before..];
        self.text_bytes += added.len();
        match added.rfind('\n') {
            Some(last) => {
                self.line_feeds += count_line_feeds(added);
                self.last_line_bytes = added.len() - last - 1;
            }
            None => self.last_line_bytes += added.len(),
        }
        let kept = self.kept_bytes();
        if self.tail.len() > kept.saturating_mul(2) {
            let start = self.tail.ceil_char_boundary(self.tail.len() - kept);
            self.tail_starts_a_line = self.tail.as_bytes()[start - 1] == b'\n';
            self.tail.drain(..start);
        }
    }
}

#[cfg(test)]
mod tests {
    use proptest::collection::vec;
    use proptest::prelude::*;
    use serde_json::json;

    use super::*;
    use crate::text::{corpus, join_ends};

    #[test]
    fn every_vector_of_an_output_gives_the_recorded_answer() {
        for vector in corpus::vectors("output") {
            let id = vector["id"].as_str().unwrap();
            let expected = &vector["expect"];
            let chunks: Vec<_> = vector["chunks"]
                .as_array()
                .unwrap()
                .iter()
                .map(corpus::bytes)
                .collect();
            let mut output = Accumulator::new(corpus::text_limits(vector.get("options")));
            chunks.iter().for_each(|chunk| output.append(chunk));
            output.finish();

            let shown = output.snapshot();
            assert_eq!(shown.content, corpus::text(&expected["content"]), "{id}");
            corpus::assert_counters(&shown, &expected["truncation"], id);
            assert_eq!(
                json!(output.last_line_bytes()),
                expected["last_line_bytes"],
                "{id}"
            );
            assert_eq!(json!(output.is_over_limit()), expected["file_written"], "{id}");

            let Some(taken) = vector.get("read_full") else {
                continue;
            };
            let (whole, taken) = (chunks.concat(), taken.as_u64().unwrap() as usize);
            let full = if whole.len() <= taken {
                String::from_utf8(whole).unwrap()
            } else {
                let (head, rest) = whole.split_at(taken / 2);
                let tail = &whole[whole.len() - (taken - taken / 2)..];
                join_ends(head, tail, (rest.len() - tail.len()) as u64)
            };
            assert_eq!(full, corpus::text(&expected["full"]["content"]), "{id}");
        }
    }

    #[test]
    fn the_memory_does_not_grow_with_the_output() {
        let limits = TextLimits {
            max_lines: 2_000,
            max_bytes: 50 * 1024,
        };
        let line = "a line of the output of a long build\n";
        let chunk = line.repeat(64 * 1024 / line.len());
        let mut output = Accumulator::new(limits);
        while output.raw_bytes() < 50_000_000 {
            output.append(chunk.as_bytes());
            assert!(output.tail.capacity() < 16 * limits.max_bytes);
        }
        // A single large piece keeps no more.
        output.append(chunk.repeat(100).as_bytes());
        assert!(output.tail.capacity() < 16 * limits.max_bytes);
        let shown = output.snapshot();
        assert_eq!(shown.total_bytes, output.raw_bytes());
        assert_eq!(shown.total_lines, output.raw_bytes() / line.len());
        assert_eq!(
            shown.content,
            line.repeat(limits.max_bytes / line.len()).trim_end()
        );
    }

    proptest! {
        #[test]
        fn the_counts_do_not_depend_on_the_pieces(
            pieces in vec("[ab€\n]{0,9}", 0..12),
            max_lines in 1..6_usize,
            max_bytes in 1..12_usize,
        ) {
            let limits = TextLimits { max_lines, max_bytes };
            let mut output = Accumulator::new(limits);
            pieces.iter().for_each(|piece| output.append(piece.as_bytes()));
            output.finish();
            let whole = pieces.concat();
            let expected = truncate_tail(&whole, limits);
            let shown = output.snapshot();
            prop_assert_eq!(shown.total_bytes, expected.total_bytes);
            prop_assert_eq!(shown.total_lines, expected.total_lines);
            prop_assert_eq!(shown.cut_by.is_some(), expected.cut_by.is_some());
            // The last line feed is kept when the lines behind a dropped long line fit whole.
            prop_assert_eq!(shown.content.trim_end_matches('\n'), expected.content.trim_end_matches('\n'));
            if whole.len() <= 4 * max_bytes {
                prop_assert_eq!(shown, expected);
            }
        }
    }
}
