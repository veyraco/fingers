//! Puts edits that were found in the text with plain line feeds into the file with its own line ends.

use super::Splice;

/// Applies `splices` of the text with line feeds only to `original`, the same text with its own line ends.
///
/// Everything outside the replaced ranges keeps its bytes. A line feed of a new text gets the line end of the line
/// in which its range starts. With all line ends written as line feeds again, the result is the edited text.
pub(super) fn splice_original(original: &str, splices: &[Splice]) -> String {
    let mut offsets = Offsets {
        original,
        pairs: 0,
        next_pair: original.find("\r\n"),
    };
    let mut result = String::with_capacity(original.len());
    let mut from = 0;
    for splice in splices {
        let start = offsets.in_original(splice.range.start);
        push(&mut result, &original[from..start]);
        match line_end_at(original, start) {
            "\n" => push(&mut result, &splice.text),
            line_end => push(&mut result, &splice.text.replace('\n', line_end)),
        }
        from = offsets.in_original(splice.range.end);
    }
    push(&mut result, &original[from..]);
    result
}

/// Appends a part. A carriage return before the seam and a line feed behind it are two line ends and would become
/// one, so the first one is completed to a pair of its own.
fn push(result: &mut String, part: &str) {
    if result.ends_with('\r') && part.starts_with('\n') {
        result.push('\n');
    }
    result.push_str(part);
}

/// Finds places in the original. Only a pair of carriage return and line feed is shorter in the text with line
/// feeds, by one byte. The places must be asked for in rising order.
struct Offsets<'a> {
    original: &'a str,
    /// The number of pairs before the last place.
    pairs: usize,
    next_pair: Option<usize>,
}

impl Offsets<'_> {
    fn in_original(&mut self, offset: usize) -> usize {
        while let Some(pair) = self.next_pair.filter(|pair| pair - self.pairs < offset) {
            self.pairs += 1;
            let behind = pair + 2;
            self.next_pair = self.original[behind..].find("\r\n").map(|at| behind + at);
        }
        offset + self.pairs
    }
}

/// The line end of the line at `offset`, or of the line before when the last line has none. A carriage return alone
/// counts only in a file without any line feed; elsewhere it is more likely a character inside a line.
fn line_end_at(text: &str, offset: usize) -> &'static str {
    let bytes = text.as_bytes();
    let is_line_feed = |byte: &u8| *byte == b'\n';
    let behind = bytes[offset..]
        .iter()
        .position(is_line_feed)
        .map(|at| offset + at);
    match behind.or_else(|| bytes[..offset].iter().rposition(is_line_feed)) {
        Some(at) if at > 0 && bytes[at - 1] == b'\r' => "\r\n",
        Some(_) => "\n",
        None if bytes.contains(&b'\r') => "\r",
        None => "\n",
    }
}
